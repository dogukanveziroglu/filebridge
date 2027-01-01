package nfsfront

import (
	"errors"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/teststate"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The service of the volumes over this front: what a person does with a volume, from the first try to a crash of the engine.
func TestServiceOverTheFront(t *testing.T) {
	root, state := t.TempDir(), t.TempDir()
	if err := errors.Join(os.Mkdir(filepath.Join(root, "docs"), 0o700), os.WriteFile(filepath.Join(root, "docs", "a.txt"), []byte("from the server"), 0o600)); err != nil {
		t.Fatal(err)
	}
	to := overSFTP(t, testssh.Config{Dir: root})
	b := newMacBench(t)
	b.Parts = usual
	var last *socket
	b.Serve = func(l net.Listener, h nfs3.Handler, log *slog.Logger) Server {
		last = l.(*socket)
		return usual.Serve(l, h, log)
	}
	var c *mountedClient
	b.mountsLikeMacOS(func(now *mountedClient) { c = now })
	ctx, home := t.Context(), filepath.Join(b.home, "filebridge")
	start := func() (*volume.Service, func()) {
		t.Helper()
		db, err := teststate.Open(state)
		if err != nil {
			t.Fatal(err)
		}
		mounts := filepath.Join(state, "mounts.json")
		left, err := volume.CleanUp(ctx, db, mounts, b.front)
		if err != nil || len(left) > 0 {
			t.Errorf("a crash has left %+v, %v", left, err)
		}
		s, err := volume.Open(ctx, volume.Config{DB: db, Files: to.files, Gates: to.gates, Front: b.front, Logger: b.log, Folder: home, Mounts: mounts, Left: left,
			Shown: shownOnAMac, Listed: rcl.PathFromDisk, Label: func(string) (string, error) { return "NAS", nil }})
		if err != nil {
			t.Fatal(err)
		}
		return s, func() { _ = db.Close() }
	}
	// is looks at the state, which can come a moment later.
	is := func(s *volume.Service, id string, want wire.VolumeState) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			v, err := s.Get(ctx, id)
			if err == nil && v.State == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("it is %s, %+v, %v, and not %s", v.State, v.Reason, err, want)
			}
		}
	}
	reads := func() {
		t.Helper()
		v, err := c.open("docs", "a.txt")
		if err != nil {
			t.Fatal(err)
		}
		defer c.close(v)
		text := make([]byte, 100)
		if n, err := c.read(v, text, 0); err != nil || string(text[:n]) != "from the server" {
			t.Errorf("a program reads %q, %v", text[:n], err)
		}
	}

	s, crash := start()
	if _, err := s.Create(ctx, wire.NewVolume{Connection: to.id}); wire.CodeOf(err) != wire.CodeCannotWrite {
		t.Errorf("a volume to save in: %v", err)
	}
	if _, err := os.Lstat(home); err == nil {
		t.Error("there is a folder for it")
	}
	v, err := s.Create(ctx, wire.NewVolume{Connection: to.id, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	place := filepath.Join(home, "NAS")
	if v, err = s.Mount(ctx, v.ID); err != nil || v.Place != place {
		t.Fatalf("got %+v, %v", v, err)
	}
	is(s, v.ID, wire.VolumeOn)
	reads()
	wantModeOf(t, place, volume.Closed)

	b.mac.programs = []wire.Program{{PID: 7, Name: "sleep"}}
	b.mac.busy = func() bool { return true }
	if _, err := s.Unmount(ctx, v.ID, false); wire.CodeOf(err) != wire.CodeInUse || !strings.Contains(err.Error(), "sleep (7)") {
		t.Errorf("an unmount while a program uses it: %v", err)
	}
	reads()
	if _, err := s.Unmount(ctx, v.ID, true); err != nil {
		t.Error(err)
	}
	is(s, v.ID, wire.VolumeOff)

	if _, err := s.Mount(ctx, v.ID); err != nil {
		t.Fatal(err)
	}
	reads()
	b.mac.busy = nil
	if err := b.mac.unmount(place, false); err != nil { // somebody else, such as Finder
		t.Fatal(err)
	}
	is(s, v.ID, wire.VolumeOff)

	if _, err := s.Mount(ctx, v.ID); err != nil {
		t.Fatal(err)
	}
	crash()
	old := c
	b.mac.pids[os.Getpid()] = false // as if this process were another one that has gone
	last.Listener.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = last.Listener.Close() // the system does that for it
	s, _ = start()
	b.mac.pids[os.Getpid()] = true
	is(s, v.ID, wire.VolumeOn)
	if c == old {
		t.Error("nobody has mounted it again")
	}
	reads()
	if all, _ := b.mac.table(); len(all) != 1 {
		t.Errorf("mounted are %+v", all)
	}
	if err := s.Close(ctx); err != nil {
		t.Error(err)
	}
	if all, _ := b.mac.table(); len(all) != 0 {
		t.Errorf("after the end of the engine there are %+v", all)
	}
}
