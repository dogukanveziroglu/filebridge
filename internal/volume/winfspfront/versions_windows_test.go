package winfspfront

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/dogukanveziroglu/filebridge/internal/testaccess"
)

// opensFile opens a file as another program does.
func opensFile(t *testing.T, path string, access uint32) windows.Handle {
	t.Helper()
	const all = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	h, err := windows.CreateFile(windows.StringToUTF16Ptr(path), access, all, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return h
}

// intoMemory takes a file into the memory of this process, and looks at its first letter.
func intoMemory(t *testing.T, h windows.Handle) (view uintptr) {
	t.Helper()
	section, err := windows.CreateFileMapping(h, nil, windows.PAGE_READONLY, 0, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(section)
	if view, err = windows.MapViewOfFile(section, windows.FILE_MAP_READ, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	var first [1]byte
	var n uintptr
	if err := windows.ReadProcessMemory(windows.CurrentProcess(), view, &first[0], 1, &n); err != nil {
		t.Fatal(err)
	}
	return view
}

const mapper = `
import mmap, sys
with open(sys.argv[1], 'rb') as f, mmap.mmap(f.fileno(), 0, access=mmap.ACCESS_READ) as m:
    text = m[:]
    print(len(text), sorted(set(text.decode())))
`

// For Windows, all that have one path open have one file. So whatever a program still has of the old version, another one that opens the new version gets
// all of that and nothing else, or hears that it cannot have it now: also its size, and also if it takes the file into its memory.
func TestNewVersionWhileTheOldOneIsOpen(t *testing.T) {
	const old, now = 1000, 9000
	for _, test := range []struct {
		name string
		has  func(t *testing.T, path string) (gives func()) // what a program has of the old version, and how it gives that back
		// waits says that nobody can have the new version before that.
		waits bool
	}{
		{"it has only asked for the size", func(t *testing.T, path string) func() {
			h := opensFile(t, path, windows.FILE_READ_ATTRIBUTES)
			return func() { windows.CloseHandle(h) }
		}, false},
		{"it has the file open", func(t *testing.T, path string) func() {
			h := opensFile(t, path, windows.GENERIC_READ)
			var n uint32
			if err := windows.ReadFile(h, make([]byte, 2*old), &n, nil); err != nil || n != old { // or the next one goes on with what was asked for here
				t.Errorf("%d bytes, %v", n, err)
			}
			return func() { windows.CloseHandle(h) }
		}, true},
		{"it has the file in its memory", func(t *testing.T, path string) func() {
			h := opensFile(t, path, windows.GENERIC_READ)
			view := intoMemory(t, h)
			windows.CloseHandle(h)
			return func() { windows.UnmapViewOfFile(view) }
		}, true},
		{"it has given everything back", func(t *testing.T, path string) func() { // but Windows keeps the memory of a file
			h := opensFile(t, path, windows.GENERIC_READ)
			view := intoMemory(t, h)
			windows.CloseHandle(h)
			windows.UnmapViewOfFile(view)
			return func() {}
		}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := newServer()
			s.put("v.txt", strings.Repeat("o", old))
			_, at := mount(t, s)
			path, folder := at+"v.txt", t.TempDir()
			gives := test.has(t, path)
			isGiven := false
			defer func() {
				if !isGiven {
					gives()
				}
			}()
			script := filepath.Join(folder, "mapper.py")
			if err := os.WriteFile(script, []byte(mapper), 0o600); err != nil {
				t.Fatal(err)
			}
			s.set(func() {
				s.files["v.txt"] = file{size: now, text: strings.Repeat("N", now), mtime: mtime.Add(time.Hour)}
			})
			isNew := func(when string) {
				t.Helper()
				if text, code := run(t, "python", script, path); code != 0 || text != fmt.Sprintf("%d ['N']", now) {
					t.Errorf("%s: in the memory of a program it is %s", when, text)
				}
				for i, c := range [][]string{{"cmd", "/c", "copy", path, "TO"}, {"robocopy", at[:2] + `\.`, "TO", "v.txt", "/R:0", "/NJH", "/NJS"}} {
					to := filepath.Join(folder, fmt.Sprintf("%s%d", when, i))
					if err := os.Mkdir(to, 0o700); err != nil {
						t.Fatal(err)
					}
					for k := range c {
						c[k] = strings.ReplaceAll(c[k], "TO", to)
					}
					run(t, c[0], c[1:]...)
					info, err := os.Stat(filepath.Join(to, "v.txt"))
					if err != nil || info.Size() != now || !info.ModTime().Equal(mtime.Add(time.Hour)) {
						t.Errorf("%s: %s has made %v, %v", when, c[0], info, err)
					}
				}
				if text, err := os.ReadFile(path); err != nil || string(text) != strings.Repeat("N", now) {
					t.Errorf("%s: %d bytes, %v", when, len(text), err)
				}
			}
			if test.waits {
				if text, err := os.ReadFile(path); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
					t.Errorf("the new version has %d bytes, %v", len(text), err)
				}
				if info, err := os.Stat(path); err != nil || info.Size() != now {
					t.Errorf("a look: %v, %v", info, err)
				}
				gives()
				isGiven = true
			}
			isNew("then")
		})
	}
}

// A program that asks for every right that it can get can read, and cannot change its memory of the file, which nobody would send to the server.
func TestProgramThatWantsAllItCanGet(t *testing.T) {
	_, at := mount(t, someFiles())
	if err := testaccess.LikePeople(); err != nil { // an administrator can have the rights for backups and what they bring back, which are more than all others
		t.Fatal(err)
	}
	for _, access := range []uint32{windows.MAXIMUM_ALLOWED, windows.MAXIMUM_ALLOWED | windows.GENERIC_READ} {
		h := opensFile(t, at+"a.txt", access)
		text := make([]byte, 100)
		var n uint32
		if err := windows.ReadFile(h, text, &n, nil); err != nil || string(text[:n]) != "text of a.txt\r\n" {
			t.Errorf("%#x: %q, %v", access, text[:n], err)
		}
		if _, err := windows.CreateFileMapping(h, nil, windows.PAGE_READWRITE, 0, 0, nil); !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			t.Errorf("%#x: memory that can be changed: %v", access, err)
		}
		windows.CloseHandle(h)
	}
	const everything = windows.FILE_FLAG_BACKUP_SEMANTICS // which a folder needs
	h, err := windows.CreateFile(windows.StringToUTF16Ptr(at+"docs"), windows.MAXIMUM_ALLOWED, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, everything, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	var names [512]uint64 // Windows wants 8 bytes for the beginning of each
	if err := windows.GetFileInformationByHandleEx(h, windows.FileIdBothDirectoryInfo, (*byte)(unsafe.Pointer(&names)), uint32(unsafe.Sizeof(names))); err != nil {
		t.Errorf("the list of a folder: %v", err)
	}
}
