package desktop

import (
	"os/exec"
	"path/filepath"
	"syscall"
	"unsafe"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
	"golang.org/x/sys/windows"
)

var assocIsDangerous = windows.NewLazySystemDLL("shlwapi.dll").NewProc("AssocIsDangerous")

// isDangerous asks Windows whether it would warn before it opens a file with this ending from the internet, because that can do anything.
func isDangerous(ending string) bool {
	name, err := windows.UTF16PtrFromString(ending)
	if err != nil {
		return true
	}
	if ending == "." || isText(ending) || assocIsDangerous.Find() != nil {
		return false
	}
	is, _, _ := assocIsDangerous.Call(uintptr(unsafe.Pointer(name)))
	return is != 0
}

// Booted is empty, because Windows has no name for its last start. So no edit ends by itself there.
func Booted() string { return "" }

func openUsual(_ Session, file string) error {
	verb, _ := windows.UTF16PtrFromString("open")
	name, err := windows.UTF16PtrFromString(file)
	if err != nil {
		return err
	}
	folder, err := windows.UTF16PtrFromString(filepath.Dir(file))
	if err != nil {
		return err
	}
	if err := windows.ShellExecute(0, verb, name, nil, folder, windows.SW_SHOWNORMAL); err != nil {
		return wire.Errorf(wire.CodeCannotOpen, "“%s” cannot be opened. Perhaps no program is there for this kind of file. Choose one in the settings of Windows. (%w)", filepath.Base(file), err)
	}
	return nil
}

// openText opens a file in Notepad. The usual program for a batch file would run it.
func openText(on Session, file string) error {
	folder, err := windows.GetSystemDirectory()
	if err != nil {
		return wire.Errorf(wire.CodeCannotOpen, "the text editor cannot be opened: %w", err)
	}
	return run(on, "the text editor", filepath.Join(folder, "notepad.exe"), file)
}

func showFolder(on Session, file string) error {
	folder, err := windows.GetWindowsDirectory()
	if err != nil {
		return wire.Errorf(wire.CodeCannotOpen, "the folder cannot be opened: %w", err)
	}
	c := exec.Command(filepath.Join(folder, "explorer.exe"), filepath.Dir(file))
	c.Env = environment(on)
	if err := c.Start(); err != nil { // it says 1 at its end whatever has happened
		return wire.Errorf(wire.CodeCannotOpen, "the folder cannot be opened: %w", err)
	}
	go func() { _ = c.Wait() }()
	return nil
}

func run(on Session, what, name string, args ...string) error {
	c := exec.Command(name, args...)
	c.Env = environment(on)
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP}
	return start(c, what)
}
