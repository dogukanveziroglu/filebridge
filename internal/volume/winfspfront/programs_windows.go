package winfspfront

import (
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
)

// programFrom is for the program that opens something. The front keeps a handle to it from then on: as long as it has that, Windows gives the number to nobody
// else, and says how the program has ended. The driver names it only with an open.
func programFrom(pid uint32) *program {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return &program{pid: pid} // the zero value of volume.Program is one that nobody can name
	}
	p := &program{pid: pid, is: func() end { return endOf(h, pid) }, gives: func() { _ = windows.CloseHandle(h) }}
	var began, ended, inKernel, asUser windows.Filetime
	if windows.GetProcessTimes(h, &began, &ended, &inKernel, &asUser) == nil {
		p.Program = volume.Program{PID: int(pid), Start: time.Unix(0, began.Nanoseconds())}
	}
	return p
}

// endOf says how a program is. Windows knows the exit code before it closes what the program has open, and says that the program has ended only after that.
// A program that calls ExitProcess(0) or returns from its main function is done, whether it has closed its files or not. Everything else counts as killed: the
// Task Manager and taskkill end a program with 1, others with -1, and one that crashes has the number of its error. Nobody can tell one of these from a program
// that ends itself with such a number. With 0, somebody else can have ended it too, see wasEnded.
func endOf(h windows.Handle, pid uint32) end {
	const stillActive = 259
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return lives
	}
	r, _ := windows.WaitForSingleObject(h, 0)
	switch hasEnded := r == windows.WAIT_OBJECT_0; {
	case hasEnded && code == 0:
		return hasGone
	case hasEnded:
		return wasKilled
	case code == stillActive:
		return lives
	case code == 0 && !wasEnded(pid):
		return isDone
	}
	return isKilled
}

// wasEnded reports whether a program that is just ending with 0 was ended by another one. All programs of a job end like that if the job goes away. Node.js puts each
// program that it starts into a job, and so does what a virtual environment has in the place of Python: whoever ends that one ends the real one with 0.
//
// A program that ends itself tells its libraries, and Windows notes that in the memory of the program, as long as its files are not closed. Microsoft does not
// describe this place, but it is the same since Windows Vista. If nobody can read it, the program counts as one that has ended itself.
func wasEnded(pid uint32) bool {
	h, err := windows.OpenProcess(windows.PROCESS_VM_READ|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var is windows.PROCESS_BASIC_INFORMATION
	var of32 uintptr // where a program of 32 bits has the same for itself
	if windows.NtQueryInformationProcess(h, windows.ProcessBasicInformation, unsafe.Pointer(&is), uint32(unsafe.Sizeof(is)), nil) != nil ||
		windows.NtQueryInformationProcess(h, windows.ProcessWow64Information, unsafe.Pointer(&of32), uint32(unsafe.Sizeof(of32)), nil) != nil {
		return false
	}
	reads := func(at uintptr, to *byte, size uintptr) bool {
		return windows.ReadProcessMemory(h, at, to, size, nil) == nil
	}
	// These are PEB.Ldr and PEB_LDR_DATA.ShutdownInProgress.
	var libraries uintptr
	var isEnding, isEnding32 byte
	if !reads(uintptr(unsafe.Pointer(is.PebBaseAddress))+0x18, (*byte)(unsafe.Pointer(&libraries)), 8) || !reads(libraries+0x48, &isEnding, 1) {
		return false
	}
	if of32 != 0 {
		var libraries uint32
		if !reads(of32+0xc, (*byte)(unsafe.Pointer(&libraries)), 4) || !reads(uintptr(libraries)+0x28, &isEnding32, 1) {
			return false
		}
	}
	return isEnding == 0 && isEnding32 == 0
}
