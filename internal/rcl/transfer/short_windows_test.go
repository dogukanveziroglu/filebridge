package transfer

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"golang.org/x/sys/windows"
)

// shortOf returns the second name that Windows has given to a file.
func shortOf(t testing.TB, path string) string {
	t.Helper()
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	text := make([]uint16, windows.MAX_LONG_PATH)
	if _, err := windows.GetShortPathName(name, &text[0], uint32(len(text))); err != nil {
		t.Fatal(err)
	}
	short := filepath.Base(windows.UTF16ToString(text))
	if short == filepath.Base(path) {
		t.Skip("this disk makes no short names")
	}
	return short
}

// A file with a name such as LONGNA~1.TXT has gone since somebody has seen it, and now this is the short name of another one. That can look
// exactly like the first one. It is neither replaced nor renamed, also not after a restart in the middle, and keeps its time.
func TestShortNamesWhereSomethingHasGone(t *testing.T) {
	const theirs = "a long name of somebody else.txt"
	to := localDisk(t)
	for name, make := range map[string]func(s *scene, short string){
		"what is replaced": func(s *scene, short string) { s.u.Target = to.at(s.folder + "/" + short) },
		"what gets the name": func(s *scene, short string) {
			s.u.Source = to.at(s.folder + "/" + short)
			s.u.Seen = *s.old.Seen // so it is the file that somebody has seen
		},
		"what gets the name, after a restart in the middle": func(s *scene, short string) {
			s.u.Source, s.u.Seen, s.u.Again = to.at(s.folder+"/"+short), *s.old.Seen, true
		},
	} {
		s := newOverScene(t, to, "new.txt")
		s.write(theirs, theOld)
		if err := os.Chtimes(s.onDisk(theirs), *s.old.Seen.MTime, *s.old.Seen.MTime); err != nil {
			t.Fatal(err)
		}
		short := shortOf(t, s.onDisk(theirs))
		make(s, short)
		before := s.inFolder(t)
		kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
		if err == nil || kept.Old != nil {
			t.Errorf("%s: %+v, %v", name, kept, err)
		}
		t.Logf("%s: %v", name, err)
		for path, content := range before {
			if s.inFolder(t)[path] != content {
				t.Errorf("%s: %s is not as it was: %q", name, path, s.inFolder(t))
			}
		}
		seen, err := s.files.Look(t.Context(), to.at(s.folder+"/"+theirs))
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.files.SetTime(t.Context(), to.at(s.folder+"/"+short), seen, fileTime.Add(time.Hour)); !errors.As(err, new(rcl.ShortName)) {
			t.Errorf("%s: another time: %v", name, err)
		}
		if info, err := os.Stat(s.onDisk(theirs)); err != nil || !info.ModTime().Equal(*seen.MTime) {
			t.Errorf("%s: it has another time: %v, %v", name, info, err)
		}
	}
}

// A file does not get its own short name: Windows says that it has it then, and gives the long one back.
func TestOwnShortNameAsANewOne(t *testing.T) {
	to := localDisk(t)
	to.write("folder/a long name.txt", "a")
	short := shortOf(t, filepath.Join(to.root, "folder", "a long name.txt"))
	files := New(runtime)
	err := files.Move(t.Context(), queue.Move{Item: "ownshortname", Connection: to.id, From: "folder/a long name.txt", To: "folder/" + short, Kind: wire.File})
	if !errors.Is(err, queue.ErrExists) {
		t.Errorf("got %v, want that the name is taken", err)
	}
	if names, err := os.ReadDir(filepath.Join(to.root, "folder")); err != nil || len(names) != 1 || names[0].Name() != "a long name.txt" {
		t.Errorf("the folder has %v, %v", names, err)
	}
}

// A file that has the name of a device already can get another time, and give its name to another one, or take that. None of this reaches the device.
func TestFilesWithNamesOfDevices(t *testing.T) {
	for _, name := range []string{"aux.txt", "nul", "com1.log"} {
		to := localDisk(t)
		s := newOverScene(t, to, "new.txt")
		at := `\\?\` + s.onDisk(name)
		if err := errors.Join(os.WriteFile(at, []byte(theNew), 0o600), os.Chtimes(at, fileTime, fileTime)); err != nil {
			t.Fatal(err)
		}
		seen, err := s.files.Look(t.Context(), to.at(s.folder+"/"+name))
		if err != nil || seen.Kind != wire.File {
			t.Fatalf("%s: %+v, %v", name, seen, err)
		}
		if _, now, err := s.files.SetTime(t.Context(), to.at(s.folder+"/"+name), seen, fileTime.Add(time.Hour)); err != nil || !now.MTime.Equal(fileTime.Add(time.Hour)) {
			t.Errorf("%s: another time: %+v, %v", name, now, err)
		} else {
			seen = now
		}
		s.u.Source, s.u.Seen = to.at(s.folder+"/"+name), seen
		kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
		if err != nil || kept.Old == nil {
			t.Errorf("%s: %+v, %v", name, kept, err)
		}
		if content, err := os.ReadFile(s.onDisk("a.txt")); err != nil || string(content) != theNew {
			t.Errorf("%s: %q, %v", name, content, err)
		}
		if _, err := os.Lstat(at); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s is still there: %v", name, err)
		}
	}
}
