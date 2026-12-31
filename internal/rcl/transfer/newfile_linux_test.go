package transfer

import (
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

// watch returns what has happened in a folder since the last call. A flush opens a file or the folder, whose name is empty. Two events that are
// alike come as one if nothing is between them, so it also says when a file is closed.
func watch(t *testing.T, folder string) func() []string {
	t.Helper()
	in, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(in) })
	if _, err := unix.InotifyAddWatch(in, folder, unix.IN_OPEN|unix.IN_CLOSE|unix.IN_MOVED_TO); err != nil {
		t.Fatal(err)
	}
	return func() (all []string) {
		buffer := make([]byte, 64<<10)
		n, _ := unix.Read(in, buffer)
		for at := 0; at < n; {
			event := (*unix.InotifyEvent)(unsafe.Pointer(&buffer[at]))
			at += unix.SizeofInotifyEvent
			name := unix.ByteSliceToString(buffer[at : at+int(event.Len)])
			at += int(event.Len)
			for bit, what := range map[uint32]string{unix.IN_OPEN: "open ", unix.IN_CLOSE_WRITE: "written ", unix.IN_CLOSE_NOWRITE: "closed ", unix.IN_MOVED_TO: "named "} {
				if event.Mask&bit != 0 {
					all = append(all, what+name)
				}
			}
		}
		return all
	}
}

// After a power failure, a name without its content would be a file that nobody can open.
func TestNewFileSurvivesAPowerFailure(t *testing.T) {
	files, disk := New(runtime), localDisk(t)
	happened := watch(t, disk.root)
	for name, content := range map[string][]byte{"plain": nil, "sealed": password(1).seal(nil, make([]byte, 24))} {
		if _, err := files.NewFile(t.Context(), disk.at(name), content); err != nil {
			t.Fatal(err)
		}
		opened, isNamed, isFlushed := 0, false, false
		all := happened()
		for _, event := range all {
			switch {
			case strings.HasPrefix(event, "written "):
				opened, isNamed = 0, event == "written "+name
			case event == "named "+name:
				isNamed = true
			case event == "open ":
				isFlushed = isNamed
			case strings.HasPrefix(event, "open ") && strings.HasSuffix(event, ".partial"):
				opened++
			}
		}
		if !isFlushed {
			t.Errorf("%s: nobody has flushed the folder after the file got its name: %q", name, all)
		}
		if content != nil && opened < 3 { // once for that, once to read it back, and once to see that it is still the one that was written
			t.Errorf("%s: nobody has flushed the file: %q", name, all)
		}
	}
}
