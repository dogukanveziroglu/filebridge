package nfsfront

import (
	"cmp"
	"encoding/binary"
	"maps"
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
	forWriting                              = 2       // FWRITE

	itsMemory  = 8 // PROC_PIDREGIONPATHINFO
	itsFolders = 9 // PROC_PIDVNODEPATHINFO
	itsName    = 3 // PROC_PIDTBSDINFO

	fileSize = 176      // struct vnode_fdinfo
	mountAt  = 24 + 144 // pvi.vi_fsid
	flagsAt  = 0        // pfi.fi_openflags
	deviceAt = 24       // pvi.vi_stat.vst_dev
	numberAt = 24 + 8   // pvi.vi_stat.vst_ino

	partSize     = 1272     // struct proc_regionwithpathinfo
	rightsAt     = 0        // prp_prinfo.pri_protection
	addressAt    = 80       // prp_prinfo.pri_address, and its size after that
	partsMountAt = 96 + 144 // prp_vip.vip_vi.vi_fsid
	mappedAt     = 96 + 8   // prp_vip.vip_vi.vi_stat.vst_ino
	mayWriteTo   = 2        // VM_PROT_WRITE
	mostParts    = 100_000  // of the memory of a program

	foldersSize = 2 * 1176 // struct proc_vnodepathinfo: where the program stands, and what it takes for the root
	standsAt    = 144      // pvi_cdir.vip_vi.vi_fsid
	nameSize    = 136      // struct proc_bsdinfo
	shortNameAt = 48       // pbi_comm, and after 16 bytes a longer one with 32
)

// procInfo is proc_info(2).
func procInfo(call, pid, flavor int, arg uint64, b []byte) (int, error) {
	n, _, e := syscall.Syscall6(syscall.SYS_PROC_INFO, uintptr(call), uintptr(pid), uintptr(flavor), uintptr(arg), uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)))
	if e != 0 {
		return 0, e
	}
	return int(n), nil
}

// booted is when this computer was started.
func booted() time.Time {
	at, err := unix.SysctlTimeval("kern.boottime")
	if err != nil {
		return time.Time{}
	}
	return time.Unix(at.Unix())
}

// macPrograms asks the kernel. Every question to it has a limit, see looks: programs that save wait for some of them, and so does everybody else in the folder.
type macPrograms struct {
	mu      sync.Mutex
	queue   int // of the kernel, or 0
	met     map[int]bool
	meeting map[int]int // how often the kernel is just being asked to tell of a program, of which it has not told yet
	told    map[*func(int, bool)]bool

	meetings, files, ones, lists looks
}

// thesePrograms are the same ones for all mounts, because the queue stays for as long as the engine.
var thesePrograms = sync.OnceValue(func() programs { return newMacPrograms() })

func newMacPrograms() *macPrograms {
	return &macPrograms{met: map[int]bool{}, meeting: map[int]int{}, told: map[*func(int, bool)]bool{}}
}

// ofThisUser returns the numbers of all programs of this user but this one.
func ofThisUser() (pids []int) {
	list := make([]byte, 64<<10)
	n, err := procInfo(listOfPrograms, ofUser, os.Geteuid(), 0, list)
	if err != nil {
		return nil
	}
	pids = make([]int, 0, n/4) // an empty list is an answer too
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

// about returns the number of a file that a program has open, and whether it is open for writing.
func about(pid, fd int, info []byte) (number uint64, isWritten bool) {
	if n, err := procInfo(aboutFile, pid, whichFile, uint64(fd), info); err != nil || n < fileSize {
		return 0, false
	}
	return binary.NativeEndian.Uint64(info[numberAt:]), binary.NativeEndian.Uint32(info[flagsAt:])&forWriting != 0
}

// questions are those about all programs, for all mounts.
var questions looks

// eachProgram looks at all programs of this user, several side by side. It is false if nobody can say something about all of them within limit.
func eachProgram(limit time.Duration, look func(pid int)) bool {
	return questions.each(ofThisUser(), limit, look)
}

// writers implements programs.
func (m *macPrograms) writers(numbers map[uint64]bool, limit time.Duration) (map[uint64][]writer, bool) {
	var mu sync.Mutex
	by := map[uint64][]writer{}
	isAll := eachProgram(limit, func(pid int) {
		files, _ := filesOf(pid)
		info := make([]byte, fileSize)
		for _, fd := range files {
			if number, isWritten := about(pid, fd, info); isWritten && numbers[number] {
				mu.Lock()
				by[number] = append(by[number], writer{pid, fd})
				mu.Unlock()
			}
		}
	})
	mu.Lock()
	defer mu.Unlock()
	return maps.Clone(by), !isAll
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

// isWrittenAt reports whether a program has a file of a mount open for writing, or whether nobody can say it in time.
func isWrittenAt(mount uint32) bool {
	is, isUnsure := hasWriter(ofThisUser(), func(info []byte) bool {
		return binary.NativeEndian.Uint32(info[mountAt:]) == mount
	})
	return is || isUnsure
}

var writerLists looks

// HasWriter reports whether a program of this user, including this one, has the given file open for writing. isUnsure: none of those that answer has, and nobody
// can look into another one, such as one with a file at a server that is silent. That can be so for days, and mostly that program has nothing to do with the file.
// The kernel can withhold the files of a protected program.
func HasWriter(device uint32, number uint64) (is, isUnsure bool) {
	pids, ok := answerAbout(&writerLists, 0, ofThisUser)
	if !ok || pids == nil {
		return false, true
	}
	return hasWriter(append(pids, os.Getpid()), func(info []byte) bool {
		return binary.NativeEndian.Uint32(info[deviceAt:]) == device && binary.NativeEndian.Uint64(info[numberAt:]) == number
	})
}

func hasWriter(pids []int, matches func([]byte) bool) (is, isUnsure bool) {
	return questions.finds(pids, looksLimit, func(pid int) bool {
		files, _ := filesOf(pid)
		info := make([]byte, fileSize)
		for _, fd := range files {
			if n, err := procInfo(aboutFile, pid, whichFile, uint64(fd), info); err == nil && n == fileSize &&
				binary.NativeEndian.Uint32(info[flagsAt:])&forWriting != 0 && matches(info) {
				return true
			}
		}
		return false
	})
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

// maps implements programs. If there is no answer, it has closed the file as far as anybody knows.
func (m *macPrograms) maps(pid int, number uint64) bool {
	is, _ := answerAbout(&m.ones, pid, func() bool { return mapsIt(pid, number) })
	return is
}

func mapsIt(pid int, number uint64) (isThere bool) {
	eachPart(pid, func(part []byte) bool {
		isThere = binary.NativeEndian.Uint32(part[rightsAt:])&mayWriteTo != 0 && binary.NativeEndian.Uint64(part[mappedAt:]) == number
		return !isThere
	})
	return isThere
}

// hidden implements programs. A program of somebody else that comes from one of this user, such as sudo and what it starts. The login of a terminal is one too, and
// has no file of it. If there is no answer, it can be any moment until now.
func (m *macPrograms) hidden() time.Time {
	if last, ok := answerAbout(&m.lists, 0, lastHidden); ok {
		return last
	}
	return time.Now()
}

func lastHidden() (last time.Time) {
	all, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return time.Time{}
	}
	user := uint32(os.Geteuid())
	by := make(map[int32]*unix.KinfoProc, len(all))
	for i := range all {
		by[all[i].Proc.P_pid] = &all[i]
	}
	for _, p := range by {
		at := time.Unix(p.Proc.P_starttime.Unix())
		if p.Eproc.Ucred.Uid == user || !at.After(last) || unix.ByteSliceToString(p.Proc.P_comm[:]) == "login" {
			continue
		}
		for above, steps := by[p.Eproc.Ppid], 0; above != nil && above.Proc.P_pid > 1 && steps < len(all); above, steps = by[above.Eproc.Ppid], steps+1 {
			if above.Eproc.Ucred.Uid == user {
				last = at
				break
			}
		}
	}
	return last
}

// writes implements programs. As long as there is no answer, whoever had the file open still has it.
func (m *macPrograms) writes(w writer, number uint64) bool {
	is, ok := answerAbout(&m.ones, w.pid, func() bool {
		if w.fd == isMapped {
			return mapsIt(w.pid, number)
		}
		is, isWritten := about(w.pid, w.fd, make([]byte, fileSize))
		return isWritten && is == number
	})
	return is || !ok
}

// isThere implements programs. The kernel does not know the files of a program any more as soon as that begins to end. One that has become a program of somebody else,
// such as "sudo" in the place of a shell, is still there, although nobody may look into it. And so is one about which there is no answer.
func (m *macPrograms) isThere(pid int) bool {
	err, ok := answerAbout(&m.files, pid, func() error { _, err := filesOf(pid); return err })
	return !ok || err == nil || err == unix.EPERM
}

// isEnding implements programs. The kernel still knows the program then, also if nobody has asked yet how it has ended.
func (m *macPrograms) isEnding(pid int) bool {
	return !m.isThere(pid) && unix.Kill(pid, 0) != unix.ESRCH
}

// meets implements programs. The kernel says how a program ends to everybody who could end it himself. One for which it has no answer in time is met as soon as it has.
func (m *macPrograms) meets() {
	all := ofThisUser()
	m.mu.Lock()
	if m.queue == 0 {
		queue, err := unix.Kqueue()
		if err != nil {
			m.mu.Unlock()
			return
		}
		unix.CloseOnExec(queue)
		m.queue = queue
		go m.listens(queue)
	}
	queue := m.queue
	all = slices.DeleteFunc(all, func(pid int) bool { return m.met[pid] })
	m.mu.Unlock()
	m.meetings.each(all, answersIn, func(pid int) {
		m.mu.Lock()
		m.meeting[pid]++
		m.mu.Unlock()
		what := []unix.Kevent_t{{Ident: uint64(pid), Filter: unix.EVFILT_PROC, Flags: unix.EV_ADD | unix.EV_ONESHOT, Fflags: unix.NOTE_EXIT | unix.NOTE_EXITSTATUS}}
		_, err := unix.Kevent(queue, what, nil, nil)
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.meeting[pid] == 0 { // the kernel has told of its end meanwhile
			return
		}
		if err == nil { // or it has just ended
			m.met[pid] = true
		}
		if m.meeting[pid]--; m.meeting[pid] == 0 {
			delete(m.meeting, pid)
		}
	})
}

// isMet implements programs.
func (m *macPrograms) isMet(pid int) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.met[pid]
}

// hears implements programs.
func (m *macPrograms) hears(told func(pid int, isKilled bool)) (forget func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.told[&told] = true
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		delete(m.told, &told)
	}
}

// listens waits for programs that end.
func (m *macPrograms) listens(queue int) {
	events := make([]unix.Kevent_t, 16)
	for {
		n, err := unix.Kevent(queue, nil, events, nil)
		if err != nil && err != unix.EINTR {
			return
		}
		for _, e := range events[:max(n, 0)] {
			m.mu.Lock()
			delete(m.met, int(e.Ident))
			delete(m.meeting, int(e.Ident))
			all := slices.Collect(maps.Keys(m.told))
			m.mu.Unlock()
			for _, told := range all {
				(*told)(int(e.Ident), unix.WaitStatus(e.Data).Signaled())
			}
		}
	}
}
