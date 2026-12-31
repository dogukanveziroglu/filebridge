package nfsfront

import (
	"cmp"
	"encoding/binary"
	"os"
	"slices"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The kernel tells which files a program has open, and lsof asks it the same. That program takes 40 times as long (tried), and while a server of any mount does
// not answer, it never ends: the kernel asks each file for its attributes. Here that holds up only the look at the program that has such a file.
//
// The structures are those of sys/proc_info.h, which only gets longer.
const (
	listOfPrograms, aboutProgram, aboutFile = 1, 2, 3 // what proc_info can be asked for (PROC_INFO_CALL_LISTPIDS, …_PIDINFO, …_PIDFDINFO)
	ofUser                                  = 4       // PROC_UID_ONLY
	itsFiles                                = 1       // PROC_PIDLISTFDS
	whichFile                               = 1       // PROC_PIDFDVNODEINFO
	isFile                                  = 1       // PROX_FDTYPE_VNODE

	itsMemory  = 8 // PROC_PIDREGIONPATHINFO
	itsFolders = 9 // PROC_PIDVNODEPATHINFO
	itsName    = 3 // PROC_PIDTBSDINFO

	fileSize = 176      // struct vnode_fdinfo
	mountAt  = 24 + 144 // pvi.vi_fsid

	partSize     = 1272     // struct proc_regionwithpathinfo
	addressAt    = 80       // prp_prinfo.pri_address, and its size after that
	partsMountAt = 96 + 144 // prp_vip.vip_vi.vi_fsid
	mostParts    = 100_000  // of the memory of a program

	foldersSize = 2 * 1176 // struct proc_vnodepathinfo: where the program stands, and what it takes for the root
	standsAt    = 144      // pvi_cdir.vip_vi.vi_fsid
	nameSize    = 136      // struct proc_bsdinfo
	shortNameAt = 48       // pbi_comm, and after 16 bytes a longer one with 32

	mostAtOnce = 8 // programs that are asked about side by side
)

// procInfo is proc_info(2).
func procInfo(call, pid, flavor int, arg uint64, b []byte) (int, error) {
	n, _, e := syscall.Syscall6(syscall.SYS_PROC_INFO, uintptr(call), uintptr(pid), uintptr(flavor), uintptr(arg), uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)))
	if e != 0 {
		return 0, e
	}
	return int(n), nil
}

// ofThisUser returns the numbers of all programs of this user but this one.
func ofThisUser() (pids []int) {
	list := make([]byte, 64<<10)
	n, err := procInfo(listOfPrograms, ofUser, os.Geteuid(), 0, list)
	if err != nil {
		return nil
	}
	for ; n >= 4; n -= 4 {
		if pid := int(binary.NativeEndian.Uint32(list[n-4:])); pid != 0 && pid != os.Getpid() {
			pids = append(pids, pid)
		}
	}
	return pids
}

// filesOf returns the open files of a program, or an error if it has ended or is just ending.
func filesOf(pid int) ([]int, error) {
	list := make([]byte, 8<<10)
	for {
		n, err := procInfo(aboutProgram, pid, itsFiles, 0, list)
		if err != nil {
			return nil, err
		}
		if n == len(list) { // there can be more
			list = make([]byte, 4*len(list))
			continue
		}
		var all []int
		for ; n >= 8; n -= 8 {
			if one := list[n-8:]; binary.NativeEndian.Uint32(one[4:]) == isFile {
				all = append(all, int(int32(binary.NativeEndian.Uint32(one))))
			}
		}
		return all, nil
	}
}

// eachProgram looks at all programs of this user, several side by side. It is false if that takes longer than limit: then it goes on with nobody waiting.
func eachProgram(limit time.Duration, look func(pid int)) bool {
	all := ofThisUser()
	pids := make(chan int, len(all))
	for _, pid := range all {
		pids <- pid
	}
	close(pids)
	var looks sync.WaitGroup
	for range mostAtOnce {
		looks.Go(func() {
			for pid := range pids {
				look(pid)
			}
		})
	}
	done := make(chan struct{})
	go func() { looks.Wait(); close(done) }()
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-done:
		return len(all) > 0
	case <-timer.C:
		return false
	}
}

// usersOf returns the programs that have something of a mount open, stand in it, or have it in their memory.
func usersOf(mount uint32, limit time.Duration) (all []wire.Program) {
	var mu sync.Mutex
	isOf := func(b []byte, at int) bool { return binary.NativeEndian.Uint32(b[at:]) == mount }
	eachProgram(limit, func(pid int) {
		if !uses(pid, isOf) {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		all = append(all, wire.Program{PID: pid, Name: nameOf(pid)})
	})
	mu.Lock()
	defer mu.Unlock()
	all = slices.Clone(all)
	slices.SortFunc(all, func(a, b wire.Program) int { return a.PID - b.PID })
	return all
}

func uses(pid int, isOf func(b []byte, at int) bool) bool {
	folders, info := make([]byte, foldersSize), make([]byte, fileSize)
	if n, err := procInfo(aboutProgram, pid, itsFolders, 0, folders); err == nil && n == foldersSize && isOf(folders, standsAt) {
		return true
	}
	files, _ := filesOf(pid)
	for _, fd := range files {
		if n, err := procInfo(aboutFile, pid, whichFile, uint64(fd), info); err == nil && n == fileSize && isOf(info, mountAt) {
			return true
		}
	}
	isMapped := false
	eachPart(pid, func(part []byte) bool {
		isMapped = isOf(part, partsMountAt)
		return !isMapped
	})
	return isMapped
}

func nameOf(pid int) string {
	b := make([]byte, nameSize)
	if n, err := procInfo(aboutProgram, pid, itsName, 0, b); err != nil || n < nameSize {
		return "?"
	}
	return cmp.Or(unix.ByteSliceToString(b[shortNameAt+16:shortNameAt+48]), unix.ByteSliceToString(b[shortNameAt:shortNameAt+16]), "?")
}

// eachPart goes through the memory of a program, part by part.
func eachPart(pid int, look func(part []byte) (goesOn bool)) {
	part := make([]byte, partSize)
	var at uint64
	for range mostParts {
		if n, err := procInfo(aboutProgram, pid, itsMemory, at, part); err != nil || n < partSize || !look(part) {
			return
		}
		next := binary.NativeEndian.Uint64(part[addressAt:]) + binary.NativeEndian.Uint64(part[addressAt+8:])
		if next <= at {
			return
		}
		at = next
	}
}
