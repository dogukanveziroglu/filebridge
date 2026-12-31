package fusefront

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/teststate"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"golang.org/x/sys/unix"
)

// These tests are about the list of the volumes together with real mounts.

// silentFiles is a server that lets everybody in, and never answers anything else.
type silentFiles struct {
	volume.Files
	mu    sync.Mutex
	asked []string
	cut   func() // ends the mount, or nobody could end a program that waits for itself
}

func (f *silentFiles) wait(ctx context.Context, question string) error {
	f.mu.Lock()
	f.asked = append(f.asked, question)
	end := f.cut
	f.mu.Unlock()
	if end != nil {
		end()
	}
	<-ctx.Done()
	return wire.Errorf(wire.CodeRemoteTimeout, "silent")
}

func (f *silentFiles) List(ctx context.Context, at wire.Location) (wire.Listing, error) {
	return wire.Listing{}, f.wait(ctx, "list "+at.Path)
}

func (f *silentFiles) Look(ctx context.Context, at wire.Location) (wire.Entry, error) {
	if at.Path == "" {
		return wire.Entry{Kind: wire.Folder}, nil
	}
	return wire.Entry{}, f.wait(ctx, "look "+at.Path)
}

// Space is asked for by everybody who looks at a mount, also by a front that asks whose it is.
func (f *silentFiles) Space(ctx context.Context, at wire.Location) (wire.Space, error) {
	return wire.Space{}, f.wait(ctx, "space "+at.Path)
}

func (f *silentFiles) Room(at wire.Location) volume.Room {
	return volume.Room{Connection: at.Connection, Streams: 1, Lists: 1}
}

// openGates let every call through.
type openGates struct{}

func (openGates) Ask(ctx context.Context, _ wire.Location, call func(context.Context) error) error {
	limited, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return call(limited)
}
func (openGates) Heard(wire.Location, error)            {}
func (openGates) Keep(wire.Location) func()             { return func() {} }
func (openGates) Shut(wire.Location) *wire.ErrorPayload { return nil }
func (openGates) Watch(func())                          {}

// testService returns the volumes of an engine whose user has a home folder of his own.
func testService(t *testing.T, files volume.Files) (s *volume.Service, home string) {
	t.Helper()
	f := testFront(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	db, err := teststate.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s, err = volume.Open(t.Context(), volume.Config{
		DB: db, Files: files, Gates: openGates{}, Front: f, Logger: slog.New(slog.DiscardHandler), Folder: filepath.Join(home, "filebridge"),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return s, home
}

func createAt(t *testing.T, s *volume.Service, name, place string) wire.Volume {
	t.Helper()
	v, err := s.Create(t.Context(), wire.NewVolume{Connection: "c_1", Name: name, Place: place, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// The user moves folders to a server, and leaves links to them at their old places. One of them was above the place of a volume, and one is the
// usual folder for all. If the engine followed them, it would wait for itself.
func TestLinkIntoAVolumeAboveAnotherPlace(t *testing.T) {
	files := &silentFiles{}
	s, home := testService(t, files)
	in := func(name string) string { return filepath.Join(home, name) }
	if err := errors.Join(os.Mkdir(in("projects"), 0o700), os.Mkdir(in("closed"), volume.Closed),
		os.Mkdir(in("more"), 0o700), os.Mkdir(in("more/other"), volume.Closed)); err != nil {
		t.Fatal(err)
	}
	nas, other, moved := createAt(t, s, "NAS", in("NAS")), createAt(t, s, "other", in("projects/other")), createAt(t, s, "moved", in("moved"))
	if _, err := s.Mount(t.Context(), nas.ID); err != nil {
		t.Fatal(err)
	}
	mounted, err := find(func(e entry) bool { return e.at == nas.Place })
	if err != nil || len(mounted) != 1 {
		t.Fatalf("mounted are %v, %v", mounted, err)
	}
	files.cut = func() { cut(mounted[0].number) }
	if err := errors.Join(os.Remove(other.Place), os.Remove(in("projects")),
		os.Symlink(filepath.Join(nas.Place, "projects"), in("projects")), os.Symlink(filepath.Join(nas.Place, "projects"), in("filebridge")),
		// People can move a folder into another one only if they may write in it.
		os.Chmod(moved.Place, 0o700), os.Rename(moved.Place, in("more/moved")), os.Chmod(in("more/moved"), volume.Closed),
		os.Symlink(filepath.Join(nas.Place, "moved"), moved.Place)); err != nil {
		t.Fatal(err)
	}
	next := in("next")
	for _, test := range []struct {
		what string
		do   func() error
		want string
	}{
		{"a mount", func() error { _, err := s.Mount(t.Context(), other.ID); return err }, "“NAS”"},
		{"a look for the volume of a closed folder", func() error { s.Behind()(in("more/other")); return nil }, ""},
		{"a look for the volume of a closed folder that has left a link", func() error { s.Behind()(in("more/moved")); return nil }, ""},
		{"a look for volumes in a folder", func() error { s.Holds(in("more")); return nil }, ""},
		{"a new volume", func() error {
			_, _ = s.Create(t.Context(), wire.NewVolume{Connection: "c_1", Name: "closed", Place: in("closed"), ReadOnly: true})
			return nil // only root can look into it
		}, ""},
		{"another place", func() error {
			_, err := s.Change(t.Context(), other.ID, wire.VolumeChange{Place: &next})
			return err
		}, ""},
		{"a removal", func() error { return s.Remove(t.Context(), other.ID) }, ""},
	} {
		err := test.do()
		if (err == nil) != (test.want == "") || err != nil && !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v", test.what, err)
		}
		files.mu.Lock()
		if len(files.asked) > 0 {
			t.Errorf("%s: the engine has asked its own mount, so the server got %q", test.what, files.asked)
			files.asked = nil
		}
		files.mu.Unlock()
	}
	// The folder went with the volume, and what is behind the link is not the one of the engine.
	if left, err := os.ReadDir(home); err != nil || slices.ContainsFunc(left, func(e os.DirEntry) bool { return e.Name() == "next" }) {
		t.Errorf("left are %v, %v", left, err)
	}
}

// silence mounts a disk that never answers. wake takes it away, and then everybody who waits for it goes on.
func silence(t *testing.T, disk string) (wake func()) {
	t.Helper()
	device, err := unix.Open(devicePath, unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount("silent", disk, "fuse", 0, fmt.Sprintf("fd=%d,rootmode=40000,user_id=%d,group_id=%d", device, os.Getuid(), os.Getgid())); err != nil {
		unix.Close(device)
		t.Skip("only root of a namespace can mount this: ", err)
	}
	wake = sync.OnceFunc(func() {
		unix.Close(device)
		if err := unix.Unmount(disk, unix.MNT_DETACH); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(wake)
	return wake
}

// One disk does not answer any more, and there are the places of many volumes that are off. Whoever has to do with another disk waits only
// once, and not for each of them. One more volume is mounted, because a way is only looked at if it can lead into one.
func TestSilentDiskOfOtherVolumes(t *testing.T) {
	for what, do := range map[string]func(s *volume.Service, healthy wire.Volume, theirs string) error{
		"a mount": func(s *volume.Service, healthy wire.Volume, _ string) error {
			_, err := s.Mount(context.Background(), healthy.ID)
			return err
		},
		"a look for the volume of a closed folder": func(s *volume.Service, healthy wire.Volume, _ string) error {
			if v, _, ok := s.Behind()(healthy.Place); !ok || v.ID != healthy.ID {
				return fmt.Errorf("got %+v, %v", v, ok)
			}
			return nil
		},
		"a look at the closed folder of somebody else": func(s *volume.Service, _ wire.Volume, theirs string) error {
			if v, _, ok := s.Behind()(theirs); ok {
				return fmt.Errorf("got %+v", v)
			}
			return nil
		},
		"a look for volumes in a folder": func(s *volume.Service, _ wire.Volume, theirs string) error {
			if v, ok := s.Holds(theirs); ok {
				return fmt.Errorf("got %+v", v)
			}
			return nil
		},
	} {
		t.Run(what, func(t *testing.T) {
			s, home := testService(t, &silentFiles{})
			in := func(name string) string { return filepath.Join(home, name) }
			if err := errors.Join(os.Mkdir(in("disk"), 0o700), os.Mkdir(in("here"), 0o700), os.Mkdir(in("theirs"), 0o700),
				os.Mkdir(in("theirs/NAS"), volume.Closed)); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Mount(t.Context(), createAt(t, s, "shown", in("shown")).ID); err != nil {
				t.Fatal(err)
			}
			healthy := createAt(t, s, "healthy", in("here/NAS"))
			createAt(t, s, "NAS", in("disk/NAS"))
			for i := range 10 {
				name := fmt.Sprint("NAS ", i)
				createAt(t, s, name, in("disk/"+name))
			}
			wake := silence(t, in("disk"))
			ended := make(chan error, 1)
			go func() { ended <- do(s, healthy, in("theirs/NAS")) }()
			select {
			case err := <-ended:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(20 * time.Second):
				t.Error("it waits for the silent disk")
				wake()
				<-ended
			}
		})
	}
}

// The disk with the place of a volume does not answer any more. That is just when the user wants another place for it.
func TestAnotherPlaceThanASilentDisk(t *testing.T) {
	s, home := testService(t, &silentFiles{})
	for _, isThere := range []bool{false, true} {
		disk := filepath.Join(home, fmt.Sprint("disk ", isThere))
		if err := os.Mkdir(disk, 0o700); err != nil {
			t.Fatal(err)
		}
		v := createAt(t, s, "NAS", filepath.Join(disk, "NAS"))
		wake := silence(t, disk)
		// Whoever moves many folders asks this for each of them.
		if !isThere {
			begin := time.Now()
			for range 10 {
				if v, ok := s.Holds(filepath.Join(home, "elsewhere")); ok {
					t.Errorf("a folder on another disk holds %+v", v)
				}
			}
			if took := time.Since(begin); took > 20*time.Second {
				t.Errorf("ten looks took %v", took)
			}
		}
		// Usually it has the same name on the other disk.
		next := filepath.Join(home, fmt.Sprint("there ", isThere), "NAS")
		if err := os.Mkdir(filepath.Dir(next), 0o700); err != nil {
			t.Error(err)
		}
		if isThere {
			if err := os.Mkdir(next, 0o700); err != nil {
				t.Error(err)
			}
		}
		if now, err := s.Change(t.Context(), v.ID, wire.VolumeChange{Place: &next}); err != nil || now.Place != next {
			t.Errorf("another place, there %v: %+v, %v", isThere, now, err)
		}
		wake()
		if err := s.Remove(t.Context(), v.ID); err != nil {
			t.Error(err)
		}
	}
}
