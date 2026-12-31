package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/drops"
	"github.com/dogukanveziroglu/filebridge/internal/jobs"
	"github.com/dogukanveziroglu/filebridge/internal/links"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/transfer"
	"github.com/dogukanveziroglu/filebridge/internal/spool"
	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/testspool"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// openGates are those of servers that all work.
type openGates struct{ volume.Gates }

func (openGates) Watch(func())                          {}
func (openGates) Shut(wire.Location) *wire.ErrorPayload { return nil }

// idleSteps is a queue that sends nothing.
type idleSteps struct{ volume.Steps }

func (idleSteps) Wake()                   {}
func (idleSteps) Tell(func(changes.News)) {}
func (idleSteps) IgnoresCase(context.Context, wire.Location) (bool, error) {
	return false, nil
}

// quietFront is one that nobody asks for a mount.
type quietFront struct{ volume.Front }

// written is a computer on which programs have written in volumes.
type written struct {
	*testing.T
	*disk
	core  *realCore
	db    *state.DB
	spool *testspool.Spool
}

func newWritten(t *testing.T) *written {
	t.Helper()
	w := &written{T: t, disk: newDisk(t), spool: testspool.New()}
	w.core, _, _ = w.disk.core()
	w.disk.files.files = withDrives(transfer.New(w.disk.runtime), w.disk.runtime)
	var err error
	if w.db, err = state.Open(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.db.Close() })
	if w.core.links, err = links.Open(w.db, nil, w.core.using.RLocker()); err != nil {
		t.Fatal(err)
	}
	w.core.volumes, err = w.disk.files.shown.open(func() (*volume.Service, error) {
		return volume.Open(t.Context(), volume.Config{DB: w.db, Files: w.disk.files, Gates: openGates{}, Front: quietFront{}, Logger: slog.New(slog.DiscardHandler),
			Folder: filepath.Join(w.home, "filebridge"), Mounts: filepath.Join(t.TempDir(), "mounts.json"), Shown: rcl.PathToDisk, Listed: rcl.PathFromDisk,
			Label: func(string) (string, error) { return "NAS", nil }, Writing: &volume.Writing{Spool: w.spool, Steps: idleSteps{}}})
	})
	if err != nil {
		t.Fatal(err)
	}
	w.core.drops, w.core.jobs = &drops.Service{}, &jobs.Service{Config: jobs.Config{DB: w.db}}
	return w
}

// saves is a program that saves a file for a connection.
func (w *written) saves(connection, path, text string, at time.Time) (c changes.Change) {
	w.Helper()
	do := func(f func(tx *sql.Tx) error) {
		if err := w.db.Write(w.Context(), f); err != nil {
			w.Fatal(err)
		}
	}
	do(func(tx *sql.Tx) (err error) {
		c, err = changes.Begin(tx, changes.New{Volume: "v_1", At: wire.Location{Connection: connection, Path: path}, File: path, Empty: true})
		return err
	})
	f, err := w.spool.Make(c.Next)
	if err != nil {
		w.Fatal(err)
	}
	f.WriteAt([]byte(text), 0)
	f.SetTime(at)
	f.Close()
	do(func(tx *sql.Tx) error {
		_, err := changes.Whole(tx, c.N, changes.Version{N: c.Next, Size: int64(len(text)), MTime: at}, time.Now())
		return err
	})
	return c
}

// A copy has a free name, the content and the time, and nothing that was there is touched.
func TestSaveUnsentFile(t *testing.T) {
	notOnWindows(t, "no program can save in a volume there yet, so nothing is unsent")
	w := newWritten(t)
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	text := strings.Repeat("0123456789abcdef", 1<<17) // several parts
	c := w.saves("c_server", "work/report.odt", text, at)
	folder := filepath.Join(w.home, "docs")
	if err := os.WriteFile(filepath.Join(folder, "report.odt"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	save := func(to wire.Location) (wire.Entry, error) { return w.core.Changes().Save(t.Context(), c.ID, to) }
	for _, to := range []struct {
		wire.Location
		name string
	}{
		{wire.Location{Connection: wire.LocalID, Path: inBuiltIn(folder)}, "report (2).odt"},
		{wire.Location{Connection: "c_home", Path: "docs"}, "report (3).odt"},
	} {
		entry, err := save(to.Location)
		if err != nil {
			t.Fatal(err)
		}
		if entry.Name != to.name || entry.Path != to.Path+"/"+to.name || entry.Size == nil || *entry.Size != int64(len(text)) || entry.MTime == nil || !entry.MTime.Equal(at) {
			t.Errorf("saved as %+v", entry)
		}
		if got, err := os.ReadFile(filepath.Join(folder, to.name)); err != nil || string(got) != text {
			t.Errorf("%s has %d bytes, %v", to.name, len(got), err)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(folder, "report.odt")); string(got) != "mine" {
		t.Errorf("the file that was there has %q", got)
	}
	if one, err := w.core.Changes().Get(t.Context(), c.ID); err != nil || one.State != wire.ChangeSettling {
		t.Errorf("after the copies the change is %+v, %v", one, err)
	}

	// Whoever may not read the file at the server may not read the copy either.
	err := w.db.Write(t.Context(), func(tx *sql.Tx) error { return changes.SetMode(tx, c.N, changes.NewMode(0o600, changes.ModeMade)) })
	if err != nil {
		t.Fatal(err)
	}
	if entry, err := save(wire.Location{Connection: "c_home", Path: "docs"}); err != nil {
		t.Error(err)
	} else if info, err := os.Stat(filepath.Join(folder, entry.Name)); err != nil || info.Mode() != 0o600 {
		t.Errorf("the copy of a private file has the mode %v: %v", info.Mode(), err)
	}

	// In some folders one can write and not look, and the copy is there all the same.
	blind := filepath.Join(w.home, "blind")
	if err := os.Mkdir(blind, 0o300); err != nil {
		t.Fatal(err)
	}
	entry, err := save(wire.Location{Connection: "c_home", Path: "blind"})
	if err != nil || entry.Path != "blind/report.odt" || entry.Size == nil || *entry.Size != int64(len(text)) {
		t.Errorf("in a folder that nobody can look into: %+v, %v", entry, err)
	}
	if got, err := os.ReadFile(filepath.Join(blind, "report.odt")); err != nil || string(got) != text {
		t.Errorf("the copy there has %d bytes, %v", len(got), err)
	}
	if err := os.Chmod(blind, 0o700); err != nil {
		t.Fatal(err)
	}

	closed := filepath.Join(w.home, "closed")
	if err := os.Mkdir(closed, 0o500); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		to    wire.Location
		code  wire.Code
		field string
		text  string
	}{
		{wire.Location{Connection: "c_server", Path: "docs"}, wire.CodeBadRequest, "connection", "of this computer"},
		{wire.Location{Connection: "c_nobody", Path: "docs"}, wire.CodeBadRequest, "connection", "of this computer"},
		{wire.Location{Connection: wire.LocalID, Path: "../x"}, wire.CodeBadRequest, "path", ""},
		{wire.Location{Connection: "c_home", Path: "nowhere"}, wire.CodePathNotFound, "path", "there is no folder"},
		{wire.Location{Connection: "c_home", Path: "docs/report.odt"}, wire.CodeNotAFolder, "path", "not a folder"},
		{wire.Location{Connection: wire.LocalID, Path: inBuiltIn(w.places[1])}, wire.CodeBadRequest, "path", "belongs to the engine"},
		{wire.Location{Connection: wire.LocalID, Path: inBuiltIn(filepath.Join(w.folder, "link to config"))}, wire.CodeBadRequest, "path", "belongs to the engine"},
		{wire.Location{Connection: "c_home", Path: "closed"}, wire.CodeBadRequest, "path", "may not write"},
	} {
		if test.to.Path == "closed" && os.Geteuid() == 0 {
			continue // root may
		}
		_, err := save(test.to)
		wantField(t, test.to.Path, err, test.code, test.field, test.text)
	}

	// The folder of a volume is no place for it, mounted or not.
	v, err := w.core.volumes.Create(t.Context(), wire.NewVolume{Connection: "c_server", Path: "music", ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	_, err = save(wire.Location{Connection: wire.LocalID, Path: inBuiltIn(v.Place)})
	wantField(t, "in the folder of a volume", err, wire.CodeBadRequest, "path", "choose another one")
	w.leavesNothing()
}

// leavesNothing looks for copies that are not whole.
func (w *written) leavesNothing() {
	w.Helper()
	_ = filepath.WalkDir(w.home, func(path string, _ fs.DirEntry, err error) error {
		if strings.HasSuffix(path, ".partial") {
			w.Errorf("%s is left, %v", path, err)
		}
		return nil
	})
	if w.spool.Opened() != 0 {
		w.Errorf("%d files of the spool stay open", w.spool.Opened())
	}
}

// brokenFile is one that cannot be read to its end, or during which the client goes away.
type brokenFile struct {
	spool.File
	read func() error
}

func (f brokenFile) Size() int64 { return 3 << 20 }
func (f brokenFile) ReadAt(p []byte, off int64) (int, error) {
	if off >= 2<<20 {
		if err := f.read(); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

func TestSaveThatFails(t *testing.T) {
	w := newWritten(t)
	c := w.saves("c_server", "a", "a", time.Now())
	content, err := w.spool.Open(c.Next)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ended := make(chan struct{})
	end := sync.OnceFunc(func() { close(ended) })
	folder := wire.Location{Connection: "c_home", Path: "docs"}
	to := wire.Location{Connection: "c_home", Path: "docs/a"}
	if _, err := w.files.save(t.Context(), brokenFile{content, func() error { return errors.New("a broken disk") }}, folder, to); err == nil {
		t.Error("a copy without its end is whole")
	}
	// Room does not bring back what a full disk has cost.
	lost := brokenFile{content, func() error { return fmt.Errorf("%w: %w", spool.ErrMissing, &spool.FullError{Missing: 1}) }}
	if _, err := w.files.save(t.Context(), lost, folder, to); wire.CodeOf(err) != wire.CodeBadRequest || !strings.Contains(err.Error(), "save it once more in the program") || strings.Contains(err.Error(), "room") {
		t.Errorf("without a part that is lost: %v", err)
	}
	_, err = w.files.save(ctx, brokenFile{content, func() error { cancel(); end(); return nil }}, folder, to)
	if err == nil {
		t.Error("the client is gone, and the copy is there")
	}
	<-ended
	content.Close()
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(time.Millisecond) { // the copy ends after its client
		if left, err := os.ReadDir(filepath.Join(w.home, "docs")); err != nil || len(left) == 0 {
			break
		} else if time.Now().After(end) {
			t.Fatalf("%v are left", left)
		}
	}
	w.leavesNothing()
}

// The disk fails as soon as the copy has its name. Nobody knows whether it would be there after a failure of the power, so it is no copy, and
// the next try does not save a second one beside it. What somebody else has put there meanwhile stays.
func TestSaveOnADiskThatFails(t *testing.T) {
	notOnWindows(t, "no program can save in a volume there yet, so nothing is unsent")
	w := newWritten(t)
	c := w.saves("c_server", "a", "a", time.Now())
	folder := filepath.Join(w.home, "docs")
	flush, isTheirs := w.files.flush, false
	w.files.flush = func(b *rcl.Backend, path string) error {
		if path != "docs" {
			return flush(b, path)
		}
		if isTheirs {
			if err := errors.Join(os.WriteFile(filepath.Join(folder, "b"), []byte("theirs"), 0o600), os.Rename(filepath.Join(folder, "b"), filepath.Join(folder, "a"))); err != nil {
				t.Error(err)
			}
		}
		return errors.New("input/output error")
	}
	for _, isTheirs = range []bool{false, true} {
		if entry, err := w.core.Changes().Save(t.Context(), c.ID, wire.Location{Connection: "c_home", Path: "docs"}); err == nil {
			t.Errorf("it is %+v", entry)
		}
		left, err := os.ReadDir(folder)
		if err != nil || isTheirs != (len(left) == 1) || isTheirs && left[0].Name() != "a" {
			t.Errorf("%v are left, %v", left, err)
		}
	}
	w.leavesNothing()
}

// growing is a file to which a program goes on writing.
type growing struct {
	spool.File
	asked int64
}

func (g *growing) Size() int64                               { g.asked++; return g.asked << 20 }
func (g *growing) Time() time.Time                           { return time.Unix(1<<30+g.asked, 0) }
func (g *growing) ReadAt(p []byte, _ int64) (n int, _ error) { g.asked++; return len(p), nil }

// The answer is about the copy, and not about what the other file has become since.
func TestSaveWhileAProgramWrites(t *testing.T) {
	w := newWritten(t)
	c := w.saves("c_server", "a", "a", time.Now())
	content, err := w.spool.Open(c.Next)
	if err != nil {
		t.Fatal(err)
	}
	defer content.Close()
	made, err := w.files.save(t.Context(), &growing{File: content, asked: 2}, wire.Location{Connection: "c_home", Path: "docs"}, wire.Location{Connection: "c_home", Path: "docs/a"})
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(w.home, "docs", "a")); err != nil || made.Size == nil || *made.Size != info.Size() || made.MTime == nil || !made.MTime.Equal(info.ModTime()) {
		t.Errorf("%d bytes from %v are there, and the answer says %+v, %v", info.Size(), info.ModTime(), made, err)
	}
}

func TestRetryUnsentFile(t *testing.T) {
	w := newWritten(t)
	c := w.saves("c_server", "docs/a", "a", time.Now())
	retry := func(how wire.RetryChange) (wire.Change, error) {
		return w.core.Changes().Retry(t.Context(), c.ID, how)
	}
	for path, text := range map[string]string{"a//b": "empty names", "/a": "", "a/": "empty names", "a/../b": "", ".filebridge-trash/x": "uses itself", "fb-x.partial": "uses itself"} {
		_, err := retry(wire.RetryChange{Path: path})
		wantField(t, path, err, wire.CodeBadRequest, "path", text)
	}
	if one, err := retry(wire.RetryChange{Path: "docs/b"}); err != nil || one.Path != "docs/b" {
		t.Errorf("at another place: %+v, %v", one, err)
	}
	w.disk.withLenses(t)
	_, err := retry(wire.RetryChange{Path: "backup/vault/a"})
	wantField(t, "into an encrypted folder", err, wire.CodeBadRequest, "path", "Use “Vault”")
	// Where several folders are side by side, nothing can be beside them or in the place of one.
	c = w.saves("c_side", "mine/a", "a", time.Now())
	for path, text := range map[string]string{"beside": "choose one of them", "no/one": "choose one of them", "no/one/a": "choose one of them", "music": "stays as it is"} {
		_, err := retry(wire.RetryChange{Path: path})
		wantField(t, path, err, wire.CodeBadRequest, "path", text)
	}
	if one, err := retry(wire.RetryChange{Path: "music/a"}); err != nil || one.Path != "music/a" {
		t.Errorf("in another part: %+v, %v", one, err)
	}
	c = w.saves("c_gone", "x", "x", time.Now())
	if _, err := retry(wire.RetryChange{}); wire.CodeOf(err) != wire.CodeBadRequest || !strings.Contains(err.Error(), "save a copy") {
		t.Errorf("without its connection: %v", err)
	}
}

// Nobody deletes a connection, and with it the only way to the server, while something for it was not sent.
func TestDeleteConnectionWithUnsentFiles(t *testing.T) {
	w := newWritten(t)
	c := w.saves("c_server", "a", "a", time.Now())
	for _, force := range []bool{false, true} {
		err := w.core.Delete("c_server", force)
		e, ok := errors.AsType[*wire.Error](err)
		if !ok || e.Code != wire.CodeInUse || e.Details == nil || !slices.Equal(e.Details.Changes, []string{c.ID}) {
			t.Errorf("with force %v: %v", force, err)
		}
	}
	if err := w.core.Changes().GiveUp(t.Context(), c.ID, c.Next); err != nil {
		t.Fatal(err)
	}
	if err := w.core.Delete("c_server", false); err != nil {
		t.Errorf("after it was given up: %v", err)
	}
}
