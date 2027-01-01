package nfsfront

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// newSending is a volume with a file that a program has saved, and that is on its way to the server until somebody calls goes.
func newSending(t *testing.T, text string) (s *saving, goes func()) {
	t.Helper()
	hasCome, mayGo := make(chan struct{}, 1000), make(chan struct{})
	s = newSaving(t, testssh.Config{Links: testssh.Honest, OnWrite: func(string, int64, []byte) error {
		hasCome <- struct{}{}
		<-mayGo
		return nil
	}}, nil)
	s.saves("plan", text)
	<-hasCome
	return s, func() {
		t.Helper()
		close(mayGo)
		if left := s.to.sent(t); len(left) != 0 || s.atServer("plan") != text {
			t.Fatalf("not sent: %+v", left)
		}
	}
}

// newPaused is newSending with a program that has read the first part of the file before the server had it, and makes a pause. By now all was sent, and the name is free.
func newPaused(t *testing.T, text string) (s *saving, f *opened, begin string) {
	t.Helper()
	s, goes := newSending(t, text)
	s.forgets()
	f = s.opens(2, "plan", "r")
	begin, err := f.read(len(text)/8, 0)
	s.must(err)
	goes()
	s.isFree("plan")
	return s, f, begin
}

// readsOn reads the rest.
func (f *opened) readsOn(begin string) (all string, err error) {
	rest, err := f.read(1<<20, uint64(len(begin)))
	return begin + rest, err
}

// theSpool has the files for versions, whoever needs them.
func theSpool(t *testing.T) (all map[string]bool) {
	t.Helper()
	all = map[string]bool{}
	files, err := os.ReadDir(filepath.Join(servers.home, "spool"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		all[f.Name()] = true
	}
	return all
}

// moreThan returns how many files have come to the spool since. Those of a test before this one can still go meanwhile.
func moreThan(t *testing.T, before map[string]bool) (n int) {
	t.Helper()
	for name := range theSpool(t) {
		if !before[name] {
			n++
		}
	}
	return n
}

// Somebody else saves as many bytes in the second in which our version came to the server, and nobody can tell the two apart. But a program that has read a part of the
// first one must not get the rest of the other one.
func TestReadOnAfterAPause(t *testing.T) {
	t.Parallel()
	text := strings.Repeat("a", 64<<10)
	s, f, begin := newPaused(t, text)
	info, err := os.Stat(filepath.Join(s.root, "plan"))
	s.must(err)
	s.put("plan", strings.ToUpper(text), info.ModTime())
	if all, err := f.readsOn(begin); err != nil || all != text {
		t.Errorf("the program has %d and %d bytes of two versions, %v", strings.Count(all, "a"), strings.Count(all, "A"), err)
	}
	s.must(f.close())
}

// A film that was just copied into the folder does not end because the server goes away.
func TestReadOnWithoutTheServer(t *testing.T) {
	t.Parallel()
	text := strings.Repeat("a", 64<<10)
	s, f, begin := newPaused(t, text)
	s.server.Close()
	if all, err := f.readsOn(begin); err != nil || all != text {
		t.Errorf("the program has %d bytes, %v", len(all), err)
	}
	s.must(f.close())
}

// The program goes on after somebody has done something with the file. It never gets the old content for the new time.
func TestReadOnAfterAChange(t *testing.T) {
	text, next := strings.Repeat("a", 64<<10), strings.Repeat("b", 64<<10)
	for name, test := range map[string]struct {
		does func(s *saving)
		want string
		err  error
	}{
		"saved again":       {func(s *saving) { s.saves("plan", next) }, text[:8<<10] + next[8<<10:], nil}, // as on a disk: it is the same file
		"saved and sent":    {func(s *saving) { s.saves("plan", next); s.to.sent(s.T) }, text[:8<<10] + next[8<<10:], nil},
		"another name":      {func(s *saving) { s.must(s.rename("plan", "other")) }, text, nil},
		"deleted":           {func(s *saving) { s.must(s.remove("plan")) }, text, nil},
		"replaced":          {func(s *saving) { s.saves("new", next); s.must(s.rename("new", "plan")) }, text, nil},
		"by somebody else":  {func(s *saving) { s.put("plan", next+"c", time.Now().Add(-time.Minute)) }, text, nil},
		"begun in this way": {func(s *saving) { f := s.opens(1, "plan", "w"); s.must(f.close()) }, text, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, f, begin := newPaused(t, text)
			test.does(s)
			all, err := f.readsOn(begin)
			if err != test.err || all != test.want {
				t.Errorf("the program has %d of the first and %d bytes of the next version, %v", strings.Count(all, "a"), strings.Count(all, "b"), err)
			}
			s.must(f.close())
			s.to.sent(t)
		})
	}
}

// With two folders of the same server, a name is free when nobody in either of them has just read the file.
func TestNameIsFreeWhenBothFoldersRest(t *testing.T) {
	t.Parallel()
	text := "by a program in the folder"
	s, goes := newSending(t, text)
	other := &saving{T: t, root: s.root, to: s.to, server: s.server}
	other.mount(s.to.writesBeside(t, nil, ""))
	s.forgets()
	s.wants("plan", text)
	other.wants("plan", text)
	goes()
	for end := time.Now().Add(hereFor + time.Second); time.Now().Before(end); time.Sleep(hereFor / 8) { // somebody reads in one of them all the time
		other.forgets()
		other.wants("plan", text)
		if err := servers.db.Read(t.Context(), func(tx *sql.Tx) error {
			_, isHeld, err := changes.At(tx, wire.Location{Connection: s.to.id, Path: "plan"})
			if err == nil && !isHeld {
				t.Error("the name is free, and a program reads the file")
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	s.isFree("plan")
}

// The content that a reader keeps goes with the mount.
func TestReaderThatRestsGoesWithTheMount(t *testing.T) { // not beside others: it counts what is on the disk
	newSaving(t, testssh.Config{}, map[string]string{"first": "so that there is a spool, also if no other test ran before"})
	before := theSpool(t)
	s, _, _ := newPaused(t, strings.Repeat("a", 64<<10))
	if n := moreThan(t, before); n != 1 {
		t.Errorf("%d more files with the content", n)
	}
	s.h.Close()
	if n := moreThan(t, before); n != 0 {
		t.Errorf("%d files are left", n)
	}
}

// slowFile is a file of which the core says late that it is open, and whose end has to wait for whoever writes it.
type slowFile struct {
	volume.File
	closes, isClosed chan struct{}
}

func (f *slowFile) Close() error {
	<-f.closes
	defer close(f.isClosed)
	return f.File.Close()
}

type slowFiles struct {
	volume.Writable
	opens chan struct{}
	file  *slowFile
}

func (v *slowFiles) OpenFor(ctx context.Context, file volume.Node, how volume.Access, by volume.Program) (volume.File, error) {
	<-v.opens
	f, err := v.Writable.OpenFor(context.WithoutCancel(ctx), file, how, by)
	v.file.File = f
	return v.file, err
}

// The client has given up a file before it was open. To close it can have to wait, and nobody else in the folder may wait for that.
func TestFileThatIsOpenTooLate(t *testing.T) {
	t.Parallel()
	s := newSaving(t, testssh.Config{}, map[string]string{"plan": "a plan", "other": "another one"})
	slow := &slowFiles{s.h.writes, make(chan struct{}), &slowFile{closes: make(chan struct{}), isClosed: make(chan struct{})}}
	s.h.writes = slow
	root := s.h.root.handle
	plan, err := s.h.Lookup(t.Context(), root, "plan")
	s.must(err)
	heard := make(chan error, 1)
	go func() { _, err := s.h.Read(t.Context(), plan.Handle, 0, 6); heard <- err }()
	for isOpening := false; !isOpening; time.Sleep(time.Millisecond) {
		s.h.mu.Lock()
		if f := s.h.files.by[plan.Handle]; f != nil {
			f.close(nfs3.ErrStale)
			isOpening = true
		}
		s.h.mu.Unlock()
	}
	s.wantError("whoever wanted to read it", <-heard, nfs3.ErrStale)
	close(slow.opens)
	time.Sleep(100 * time.Millisecond)
	found := make(chan error, 1)
	go func() { _, err := s.h.Lookup(t.Context(), root, "other"); found <- err }()
	select {
	case err := <-found:
		s.must(err)
	case <-time.After(5 * time.Second):
		t.Error("somebody waits who wants something else")
	}
	close(slow.file.closes)
	<-slow.file.isClosed
}

// A read that comes while the mount goes does not open a file that nobody would close. Its content can be on this computer, and then no server says no.
func TestReadWhileTheMountGoes(t *testing.T) {
	t.Parallel()
	s, goes := newSending(t, "a plan")
	s.forgets()
	plan, err := s.h.Lookup(t.Context(), s.h.root.handle, "plan")
	s.must(err)
	is, err := s.h.thing(t.Context(), plan.Handle)
	s.must(err)
	s.h.Close()
	began := time.Now()
	_, err = s.h.reads(t.Context(), is, plan.Handle, 0, 6)
	s.wantError("a read after the end", err, notConnected)
	s.h.mu.Lock()
	if took := time.Since(began); took > time.Second || len(s.h.files.by) != 0 {
		t.Errorf("after %v, %d files are open", took, len(s.h.files.by))
	}
	s.h.mu.Unlock()
	goes()
}
