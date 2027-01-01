package engine

import (
	"bytes"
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

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// passed is what ownFiles lets through. It notes the calls that change something.
type passed struct {
	servers
	calls *[]string
	move  error // the answer of Move
}

func (p passed) note(call string) {
	if p.calls != nil {
		*p.calls = append(*p.calls, call)
	}
}

func (passed) List(context.Context, wire.Location) (wire.Listing, error) { return wire.Listing{}, nil }
func (passed) MakeFolder(context.Context, wire.Location) error           { return nil }
func (passed) Mark(context.Context, queue.Upload) error                  { return nil }
func (passed) Upload(context.Context, queue.Upload, func(queue.Progress)) (queue.Receipt, error) {
	return queue.Receipt{}, nil
}
func (p passed) Move(_ context.Context, m queue.Move) error {
	if m.Ask {
		p.note("ask")
	} else {
		p.note("move")
	}
	return p.move
}
func (passed) CanMove(context.Context, wire.Location, wire.EntryKind) error { return nil }
func (p passed) TrashFolder(_ context.Context, folder wire.Location, operation string) (string, error) {
	return folder.Path + "/" + operation, nil
}
func (p passed) Tidy(context.Context, wire.Location) { p.note("tidy") }

// disk is a computer with a home folder and an engine.
type disk struct {
	home, folder string // without links
	keyFile      string
	places       []string
	connections  store.Store
	runtime      *rcl.Runtime
	files        *ownFiles
	passed       passed
	uses         *uses
	trusted      *trusted
}

// at is a place in the connection that is always there.
func at(path string) wire.Location {
	return wire.Location{Connection: wire.LocalID, Path: inBuiltIn(path)}
}

// inBuiltIn is a full path of this computer as that connection has it.
func inBuiltIn(path string) string { return strings.TrimPrefix(filepath.ToSlash(path), "/") }

// fullPath is the opposite of inBuiltIn.
func fullPath(path string) string { return filepath.FromSlash(names.OnThisComputer(path)) }

// withLineBreaks is a path on the disk. The engine writes ␊ for a line break in a name, and on a disk of Windows it is that too.
func withLineBreaks(path string) string {
	if os.PathSeparator == '\\' {
		return path
	}
	return strings.ReplaceAll(path, "␊", "\n")
}

// notOnWindows skips a test of something that is otherwise there.
func notOnWindows(t *testing.T, why string) {
	t.Helper()
	if os.PathSeparator == '\\' {
		t.Skip(why)
	}
}

const heldOpen = "nobody can move or delete a folder there as long as the engine holds it"

// newDisk starts rclone. The four folders of the engine are the standard ones below the home folder, but
// that for connections is a link into another folder, as programs for such files make it.
func newDisk(t *testing.T) *disk {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	d := &disk{home: filepath.Join(base, "people", "me"), folder: filepath.Join(base, "other"), connections: store.NewMemory(), passed: passed{calls: new([]string)}}
	d.keyFile = filepath.Join(d.folder, "keys", "key")
	config := filepath.Join(d.home, ".config", "filebridge")
	d.places = []string{config, filepath.Join(d.home, ".local", "state", "filebridge"), filepath.Join(d.home, ".cache", "filebridge"),
		filepath.Join(d.folder, "run"), d.keyFile, "", filepath.Join(d.folder, "never", "there")}
	for _, dir := range append(d.places[1:4:4], filepath.Join(d.home, "dotfiles", "filebridge", "below"), filepath.Dir(config),
		filepath.Dir(d.keyFile), filepath.Join(d.home, "docs"), filepath.Join(d.folder, "docs", "deep")) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(
		os.Symlink("../dotfiles/filebridge", config),
		os.WriteFile(filepath.Join(config, "connections.sealed"), []byte("secret"), 0o600),
		os.WriteFile(d.keyFile, []byte("key"), 0o600),
		os.WriteFile(filepath.Join(d.folder, "docs", "a.txt"), nil, 0o600),
		os.Symlink(d.folder, filepath.Join(d.home, "link to other")),
		os.Symlink(base, filepath.Join(d.folder, "link to base")),
		os.Symlink(config, filepath.Join(d.folder, "link to config")),
		os.Symlink(d.home, filepath.Join(d.folder, "link to home")),
		os.Symlink("nowhere", filepath.Join(d.folder, "dead link")),
		d.connections.Add(store.Connection{ID: "c_home", Type: "local", Root: d.home}),
		d.connections.Add(store.Connection{ID: "c_server", Type: "sftp", Root: "/"}),
		d.connections.Add(store.Connection{ID: "c_way", Label: "gate", Type: "ssh"}),
		d.connections.Add(store.Connection{ID: "c_shares", Type: "smb"}),
		d.connections.Add(store.Connection{ID: "c_share", Type: "smb", Root: "/music/"}),
	); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", d.home)
	t.Setenv("USERPROFILE", d.home) // the name of the same on Windows
	d.runtime, err = rcl.Start(rcl.Config{ConfigDir: config, CacheDir: d.places[2], Store: d.connections,
		Logger: slog.New(slog.DiscardHandler), Redactor: redact.New()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := d.runtime.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	db, err := state.Open(t.TempDir())
	if err == nil {
		d.uses, err = openUses(t.Context(), db)
	}
	if err == nil {
		d.trusted, err = openTrusted(t.Context(), db)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		d.uses.close()
		d.trusted.close()
		_ = db.Close()
	})
	d.files = newOwnFiles(d.passed, d.connections, d.runtime, func() []string { return d.places })
	d.files.patience = time.Minute // a slow computer gives the same answers
	t.Cleanup(d.files.close)       // or nobody could delete the folders on Windows
	return d
}

func (d *disk) calls() []string {
	calls := *d.passed.calls
	*d.passed.calls = nil
	return calls
}

// wantRefused checks an answer of Move: whoever asks has to know that nothing has happened.
func wantRefused(t *testing.T, what any, err error) {
	t.Helper()
	if refused, ok := errors.AsType[*queue.Refused](err); !ok || wire.CodeOf(refused) != wire.CodeBadRequest {
		t.Errorf("%v: got %v, want a refusal", what, err)
	}
}

// Each step asks where links lead. As long as a disk does not answer, only the first one waits for it, and a slow answer counts for a while. The
// engine does not wait for it when it stops.
func TestNobodyWaitsTwiceForALink(t *testing.T) {
	d := newDisk(t)
	link, there := at(filepath.Join(d.home, "link to other", "docs")), at(filepath.Join(d.folder, "docs"))
	known := func() (found leads, ok bool) {
		value, ok := d.files.slow.Load(link)
		if ok {
			found = value.(leads)
		}
		return found, ok
	}
	// The question stops there, as at a network drive whose server is off. On a slow computer it has not even begun when nobody waits any more.
	d.files.shown.mu.Lock()
	isSilent := false
	for wait := time.Millisecond; !isSilent && wait < 10*time.Second; wait *= 2 {
		ctx, cancel := context.WithTimeout(t.Context(), wait)
		if got := d.files.withoutLinks(ctx, link); got != link {
			t.Errorf("got %+v", got)
		}
		cancel()
		_, isSilent = known()
	}
	if !isSilent {
		d.files.shown.mu.Unlock()
		t.Fatal("nobody remembers that the disk is silent")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for _, silent := range []wire.Location{link, {Connection: link.Connection, Path: link.Path + "/deep/er"}} {
		if got := d.files.withoutLinks(ctx, silent); got != silent || ctx.Err() != nil {
			t.Errorf("got %+v, %v", got, ctx.Err())
		}
	}
	time.Sleep(time.Second) // so the answer to each of these questions is a slow one
	d.files.shown.mu.Unlock()
	for end := time.Now().Add(time.Minute); ; time.Sleep(time.Millisecond) {
		if found, ok := known(); ok && found.to == there && !found.until.IsZero() {
			break
		} else if time.Now().After(end) {
			t.Fatalf("the disk has answered, and nobody knows it: %+v, %v", found, ok)
		}
	}
	if got := d.files.withoutLinks(t.Context(), link); got != there {
		t.Errorf("got %+v", got)
	}

	other := at(filepath.Join(d.folder, "docs", "deep"))
	d.files.shown.mu.Lock()
	defer d.files.shown.mu.Unlock()
	for _, isSilent := d.files.slow.Load(other); !isSilent; _, isSilent = d.files.slow.Load(other) {
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		d.files.withoutLinks(ctx, other)
		cancel()
	}
	stopping, cancelStop := context.WithTimeout(t.Context(), time.Minute)
	defer cancelStop()
	if err := d.runtime.Close(stopping); err != nil {
		t.Errorf("a disk does not answer: %v", err)
	}
}

func TestOptionUsesTheParentOfTheLinkTarget(t *testing.T) {
	notOnWindows(t, "Windows resolves parent components before following links")
	d := newDisk(t)
	inside := d.places[0]
	outside := filepath.Join(d.folder, "docs")
	for _, test := range []struct {
		link, target string
		own          bool
	}{
		{outside, inside, true},
		{inside, outside, false},
	} {
		if err := os.MkdirAll(filepath.Join(test.target, "child"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(test.target, "example"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(test.target, "child"), filepath.Join(test.link, "there")); err != nil {
			t.Fatal(err)
		}
		t.Chdir(test.link)
		for _, path := range []string{"there/../example", test.link + "/there/../example"} {
			err := d.files.mayName(path)
			if test.own && wire.CodeOf(err) != wire.CodeBadRequest || !test.own && err != nil {
				t.Errorf("path %q in %q, engine file %t: %v", path, test.link, test.own, err)
			}
		}
	}
}

// Nothing is copied or moved from the folders of the engine or to them, whatever they are called.
func TestOwnFiles(t *testing.T) {
	d := newDisk(t)
	fine := at(filepath.Join(d.folder, "docs", "a.txt"))
	config, state := d.places[0], d.places[1]
	for _, test := range []struct {
		at  wire.Location
		own bool
	}{
		{at(config), true},
		{at(filepath.Join(config, "connections.sealed")), true},
		{at(filepath.Join(d.home, "dotfiles", "filebridge")), true},
		{at(filepath.Join(d.home, "dotfiles", "filebridge", "below", "new")), true},
		{at(filepath.Join(d.folder, "run", "engine.json")), true},
		{at(filepath.Join(state, "not", "there", "yet")), true},
		{at(d.places[2]), true},
		{at(d.keyFile), true},
		{at(filepath.Join(d.folder, "link to config", "connections.sealed")), true},
		{at(filepath.Join(d.folder, "link to config", "new")), true},
		{at(filepath.Join(d.folder, "link to config")), true},
		{at(filepath.Join(d.home, "link to other", "keys", "key")), true},
		{wire.Location{Connection: "c_home", Path: ".config/filebridge"}, true},
		{wire.Location{Connection: "c_home", Path: "link to other/run/engine.json"}, true},
		{wire.Location{Connection: "c_home"}, false},
		{wire.Location{Connection: "c_home", Path: "docs"}, false},
		{wire.Location{Connection: "c_server", Path: inBuiltIn(config)}, false},
		{at(d.folder), false},
		{at(filepath.Dir(config)), false},
		{at(filepath.Join(d.folder, "dead link")), false},
		{at(filepath.Join(d.folder, "never", "there")), false},
		{at(filepath.Join(d.folder, "keys", "key.txt")), false},
	} {
		_, list := d.files.List(t.Context(), test.at)
		_, from := d.files.Upload(t.Context(), queue.Upload{Source: test.at, Target: fine}, nil)
		_, to := d.files.Upload(t.Context(), queue.Upload{Source: fine, Target: test.at}, nil)
		_, trash := d.files.TrashFolder(t.Context(), test.at, "x")
		for what, err := range map[string]error{
			"List": list, "Upload from": from, "Upload to": to, "TrashFolder": trash,
			"MakeFolder": d.files.MakeFolder(t.Context(), test.at),
			"Mark":       d.files.Mark(t.Context(), queue.Upload{Target: test.at}),
		} {
			if test.own && wire.CodeOf(err) != wire.CodeBadRequest || !test.own && err != nil {
				t.Errorf("%s %+v: %v", what, test.at, err)
			}
		}
		d.calls()
		d.files.Tidy(t.Context(), test.at)
		// What must not leave its place is more than what is ours, such as the home folder.
		if err := d.files.CanMove(t.Context(), test.at, wire.Folder); test.own && wire.CodeOf(err) != wire.CodeBadRequest {
			t.Errorf("CanMove %+v: %v", test.at, err)
		}
		// Its other end is in the same connection.
		other := map[string]string{wire.LocalID: fine.Path, "c_home": "docs/x", "c_server": "x"}[test.at.Connection]
		err := d.files.Move(t.Context(), queue.Move{Connection: test.at.Connection, From: other, To: test.at.Path})
		if calls := d.calls(); test.own {
			wantRefused(t, test.at, err)
			if len(calls) > 0 {
				t.Errorf("%+v: got as far as %q", test.at, calls)
			}
		} else if err != nil || !slices.Equal(calls, []string{"tidy", "move"}) {
			t.Errorf("%+v: %v, %q", test.at, err, calls)
		}
	}
	if err := d.files.MakeFolder(t.Context(), wire.Location{Connection: "c_gone", Path: "a"}); wire.CodeOf(err) != wire.CodeNotFound {
		t.Errorf("a connection that is gone: %v", err)
	}
}

// What the engine needs to find its places stays where it is, and so does the home folder.
func TestWhatHasToStay(t *testing.T) {
	d := newDisk(t)
	base := filepath.Dir(d.folder)
	for path, stays := range map[string]bool{
		// The places, and the folders above them.
		d.places[0]:                                true,
		d.places[1]:                                true,
		filepath.Dir(d.places[1]):                  true,
		filepath.Join(d.home, ".local"):            true,
		filepath.Join(d.home, ".cache"):            true,
		d.keyFile:                                  true,
		filepath.Dir(d.keyFile):                    true,
		d.folder:                                   true,
		filepath.Join(d.places[0], "below"):        true,
		filepath.Join(d.folder, "run", "any"):      true,
		filepath.Join(d.home, "link to other/run"): true,
		// The way to a place has a link in it: both its sides are needed.
		filepath.Join(d.home, ".config"):              true,
		filepath.Join(d.home, "dotfiles"):             true,
		filepath.Join(d.home, "dotfiles/filebridge"):  true,
		filepath.Join(d.folder, "link to config"):     true,
		filepath.Join(d.folder, "link to config/new"): true,
		// The home folder, and what it is in.
		d.home:               true,
		filepath.Dir(d.home): true,
		base:                 true,
		filepath.Join(d.folder, "link to base/people"):    true,
		filepath.Join(d.folder, "link to base/people/me"): true,
		// Everything else. A link that nobody needs goes as a link.
		filepath.Join(d.home, "docs"):            false,
		filepath.Join(d.home, "link to other"):   false,
		filepath.Join(d.folder, "link to base"):  false,
		filepath.Join(d.folder, "link to home"):  false,
		filepath.Join(d.folder, "dead link"):     false,
		filepath.Join(d.folder, "docs"):          false,
		filepath.Join(d.folder, "docs/a.txt"):    false,
		filepath.Join(d.folder, "docs/deep"):     false,
		filepath.Join(d.folder, "docs/gone"):     false,
		filepath.Join(d.home, "link to other/a"): false,
	} {
		d.calls()
		err := d.files.Move(t.Context(), queue.Move{Connection: wire.LocalID, From: inBuiltIn(path), To: inBuiltIn(filepath.Join(d.home, "docs", "x"))})
		if calls := d.calls(); stays {
			wantRefused(t, path, err)
			if len(calls) > 0 {
				t.Errorf("%s was moved", path)
			}
		} else if err != nil || !slices.Equal(calls, []string{"move"}) {
			t.Errorf("%s: %v, %q", path, err, calls)
		}
		err = d.files.refused(t.Context(), "sources", wire.LocalID, []string{inBuiltIn(filepath.Join(d.folder, "docs")), inBuiltIn(path)}, false)
		if e, ok := errors.AsType[*wire.Error](err); ok != stays || stays && (e.Code != wire.CodeBadRequest || e.Details.Field != "sources") {
			t.Errorf("%s: refused at once with %v", path, err)
		}
		if err := d.files.CanMove(t.Context(), wire.Location{Connection: wire.LocalID, Path: inBuiltIn(path)}, wire.Folder); stays != (wire.CodeOf(err) == wire.CodeBadRequest) || !stays && err != nil {
			t.Errorf("%s: whether it can move: %v", path, err)
		}
	}
	// Through another connection to the same disk.
	wantRefused(t, "c_home", d.files.Move(t.Context(), queue.Move{Connection: "c_home", From: ".config", To: "docs/x"}))
	if err := d.files.Move(t.Context(), queue.Move{Connection: "c_server", From: inBuiltIn(d.home), To: "x"}); err != nil {
		t.Errorf("a server was refused: %v", err)
	}
}

// Another program moves the places while the engine runs.
func TestPlacesThatWereMoved(t *testing.T) {
	notOnWindows(t, heldOpen)
	d := newDisk(t)
	away := filepath.Join(d.folder, "docs", "old")
	key := filepath.Join(d.folder, "docs", "old key")
	if err := errors.Join(os.Rename(filepath.Join(d.home, "dotfiles", "filebridge"), away), os.Rename(d.keyFile, key)); err != nil {
		t.Fatal(err)
	}
	fine := filepath.Join(d.folder, "docs", "a.txt")
	for _, path := range []string{away, filepath.Join(away, "connections.sealed"), key} {
		if _, err := d.files.List(t.Context(), at(path)); wire.CodeOf(err) != wire.CodeBadRequest {
			t.Errorf("%s: %v", path, err)
		}
		wantRefused(t, path, d.files.Move(t.Context(), queue.Move{Connection: wire.LocalID, From: inBuiltIn(path), To: inBuiltIn(fine) + "x"}))
	}
	// The next engine would take what is there for its own.
	for _, path := range []string{
		d.places[0], filepath.Join(d.places[0], "connections.sealed"),
		filepath.Join(d.home, "dotfiles", "filebridge"), filepath.Join(d.home, "dotfiles", "FileBridge", "x"), d.keyFile,
	} {
		wantRefused(t, path, d.files.Move(t.Context(), queue.Move{Connection: wire.LocalID, From: inBuiltIn(fine), To: inBuiltIn(path)}))
	}
	if err := errors.Join(os.Remove(filepath.Join(d.home, ".config", "filebridge")), os.Remove(filepath.Join(d.home, ".config"))); err != nil {
		t.Fatal(err)
	}
	wantRefused(t, "the folder above", d.files.Move(t.Context(), queue.Move{Connection: wire.LocalID, From: inBuiltIn(fine), To: inBuiltIn(filepath.Join(d.home, ".config"))}))
	for _, path := range []string{filepath.Join(d.home, "dotfiles", "filebridge2"), filepath.Join(d.home, ".configs"), d.keyFile + ".txt"} {
		if err := d.files.Move(t.Context(), queue.Move{Connection: wire.LocalID, From: inBuiltIn(fine), To: inBuiltIn(path)}); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
}

// A key file can appear while the engine runs, and disappear again. The next file with its number is not
// the key.
func TestKeyFileThatComesLater(t *testing.T) {
	d := newDisk(t)
	late, away := d.places[6], filepath.Join(d.folder, "docs", "away")
	if err := errors.Join(os.Mkdir(filepath.Dir(late), 0o700), os.WriteFile(late, []byte("late"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if err := d.files.check(t.Context(), at(late)); wire.CodeOf(err) != wire.CodeBadRequest {
		t.Errorf("the new key: %v", err)
	}
	if err := os.Rename(late, away); err != nil {
		t.Fatal(err)
	}
	if err := d.files.check(t.Context(), at(away)); wire.CodeOf(err) != wire.CodeBadRequest {
		t.Errorf("the key under another name: %v", err)
	}
	if err := os.WriteFile(away, []byte("something else"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.files.check(t.Context(), at(away)); err != nil {
		t.Errorf("another file: %v", err)
	}
}

// After an answer that got lost, a refusal must not say that nothing has happened.
func TestRefusalAfterALostAnswer(t *testing.T) {
	d := newDisk(t)
	own := queue.Move{Connection: wire.LocalID, From: inBuiltIn(d.home), To: inBuiltIn(d.folder) + "/x", Again: true}
	for _, test := range []struct {
		last    error
		refused bool
	}{
		{nil, false},
		{queue.ErrPartly, false},
		{wire.Errorf(wire.CodeRemoteTimeout, "no answer"), false},
		{queue.ErrNotMoved, true},
	} {
		d.passed.move = test.last
		d.files.files = d.passed
		err := d.files.Move(t.Context(), own)
		if calls := d.calls(); !slices.Equal(calls, []string{"ask"}) {
			t.Errorf("%v: the calls were %q", test.last, calls)
		}
		if test.refused {
			wantRefused(t, test.last, err)
		} else if !errors.Is(err, test.last) {
			t.Errorf("%v: got %v", test.last, err)
		}
	}
	// To ask is always allowed.
	own.Ask, d.passed.move = true, nil
	d.files.files = d.passed
	if err := d.files.Move(t.Context(), own); err != nil {
		t.Error(err)
	}
	// Nobody knows why the connection cannot be used, so it can be another time.
	if err := d.files.Move(t.Context(), queue.Move{Connection: "c_gone", From: "a", To: "b"}); wire.CodeOf(err) != wire.CodeNotFound {
		t.Errorf("a connection that is gone: %v", err)
	} else if _, ok := errors.AsType[*queue.Refused](err); ok {
		t.Error("a connection that is gone counts as a refusal")
	}
}

// eraser stands for what deletes for good. It notes what gets through the checks, and touches nothing.
type eraser struct {
	servers
	asked, erased []queue.Erase
	gone          []string // the things that an earlier call has taken
	err           error    // the answer to a question
}

func (r *eraser) Erase(_ context.Context, e queue.Erase, on queue.Erasing) error {
	if !e.Ask {
		r.erased = append(r.erased, e)
		for _, thing := range e.Things {
			on.Ended(thing.Name, false, nil)
		}
		return nil
	}
	r.asked = append(r.asked, e)
	for _, thing := range e.Things {
		if slices.Contains(r.gone, thing.Name) {
			on.Ended(thing.Name, false, nil)
		}
	}
	return r.err
}

func namesOf(e queue.Erase) (names []string) {
	for _, thing := range e.Things {
		names = append(names, thing.Name)
	}
	return names
}

// erase asks the guard to delete these things in a folder for good, and returns how each one has ended.
func (d *disk) erase(t *testing.T, r *eraser, folder wire.Location, things ...string) (ended map[string]error, err error) {
	t.Helper()
	d.files.files = r
	r.asked, r.erased = nil, nil
	e := queue.Erase{Folder: folder, Operation: filepath.Base(folder.Path), Whole: true}
	for _, name := range things {
		e.Things = append(e.Things, queue.Erased{ID: "i_" + name, Name: name})
	}
	ended = map[string]error{}
	err = d.files.Erase(t.Context(), e, queue.Erasing{Gone: func(int64) {}, Ended: func(name string, partly bool, err error) {
		if _, twice := ended[name]; twice || partly {
			t.Errorf("%q: ended twice, or in part: %v", name, err)
		}
		ended[name] = err
	}})
	return ended, err
}

// Nothing brings back what is deleted for good, so a place of the engine stays wherever another program has
// put it. The other things beside it go all the same.
func TestEraseLeavesPlaces(t *testing.T) {
	notOnWindows(t, heldOpen)
	d := newDisk(t)
	const operation = "2026-12-23_140322_x"
	bin := filepath.Join(d.folder, ".filebridge-trash", operation)
	config, state := d.places[0], d.places[1]
	if err := errors.Join(
		os.MkdirAll(filepath.Join(bin, "docs", "deep"), 0o700),
		os.MkdirAll(filepath.Join(bin, "old", "deep"), 0o700),
		os.WriteFile(filepath.Join(bin, "a.txt"), nil, 0o600),
		os.Symlink(d.home, filepath.Join(bin, "link to home")),
		os.Symlink("nowhere", filepath.Join(bin, "dead link")),
		os.Symlink(state, filepath.Join(bin, "link to state")),
	); err != nil {
		t.Fatal(err)
	}
	fine := []string{"docs", "a.txt", "link to home", "dead link", "gone already"}
	r := &eraser{}
	ended, err := d.erase(t, r, at(bin), fine...)
	if err != nil || len(ended) != len(fine) || len(r.asked) > 0 || len(r.erased) != 1 || !slices.Equal(namesOf(r.erased[0]), fine) || !r.erased[0].Whole {
		t.Errorf("nothing of the engine: %v, %v; asked %+v, erased %+v", ended, err, r.asked, r.erased)
	}

	// The connections go into the trash with the folder above them, and the link to them leads there. The key
	// goes there too, and nothing leads to it any more.
	if err := errors.Join(
		os.Rename(filepath.Join(d.home, "dotfiles"), filepath.Join(bin, "dotfiles")),
		os.Remove(config),
		os.Symlink(filepath.Join(bin, "dotfiles", "filebridge"), config),
		os.Rename(d.keyFile, filepath.Join(bin, "old", "deep", "key")),
	); err != nil {
		t.Fatal(err)
	}
	own := map[string]string{"dotfiles": config, "link to state": state, "old": d.keyFile}
	all := append([]string{"old", "link to state", "dotfiles"}, fine...)
	for _, folder := range []wire.Location{at(bin), {Connection: "c_home", Path: "link to other/.filebridge-trash/" + operation}} {
		ended, err = d.erase(t, r, folder, all...)
		if err != nil || len(ended) != len(all) {
			t.Fatalf("%+v: %v, %v", folder, ended, err)
		}
		for name, err := range ended {
			if place := own[name]; place == "" && err != nil || place != "" && (wire.CodeOf(err) != wire.CodeBadRequest || !strings.Contains(err.Error(), place)) {
				t.Errorf("%q: %v", name, err)
			}
		}
		if len(r.erased) != 1 || !slices.Equal(namesOf(r.erased[0]), fine) || r.erased[0].Whole || r.erased[0].Operation != operation || r.erased[0].Folder != folder {
			t.Errorf("erased %+v", r.erased)
		}
		if len(r.asked) != 1 || !slices.Equal(namesOf(r.asked[0]), all[:3]) {
			t.Errorf("asked %+v", r.asked)
		}
	}

	// An earlier call can have taken something before it was refused, or still be at it.
	r.gone = []string{"old"}
	if ended, err = d.erase(t, r, at(bin), "old", "dotfiles"); err != nil || len(ended) != 2 || ended["old"] != nil || ended["dotfiles"] == nil || len(r.erased) > 0 {
		t.Errorf("one was gone already: %v, %v; erased %+v", ended, err, r.erased)
	}
	r.gone, r.err = nil, queue.ErrAtWork
	// Nothing was touched, neither what may be deleted nor the other one.
	if ended, err = d.erase(t, r, at(bin), "old", "a.txt"); !errors.Is(err, queue.ErrAtWork) || len(ended) != 2 || ended["old"] != err || ended["a.txt"] != err || len(r.erased) > 0 {
		t.Errorf("the last call is still at work: %v, %v; erased %+v", ended, err, r.erased)
	}
	r.gone, r.err = []string{"old"}, wire.Errorf(wire.CodeRemoteUnreachable, "the connection is lost")
	if ended, err = d.erase(t, r, at(bin), "old", "a.txt"); err != r.err || len(ended) != 2 || ended["old"] != nil || ended["a.txt"] != err || len(r.erased) > 0 {
		t.Errorf("one was gone already, and then the connection was lost: %v, %v; erased %+v", ended, err, r.erased)
	}
	r.gone, r.err = nil, wire.Errorf(wire.CodeRemoteError, "something else")
	if ended, err = d.erase(t, r, at(bin), "old", "a.txt"); err != r.err || len(ended) > 0 || len(r.erased) > 0 {
		t.Errorf("no interruption: %v, %v; erased %+v", ended, err, r.erased)
	}
	r.asked, r.err = nil, nil

	// A question deletes nothing, and a server has no places of the engine.
	question := queue.Erase{Folder: at(bin), Things: []queue.Erased{{Name: "dotfiles"}}, Ask: true}
	if err := d.files.Erase(t.Context(), question, queue.Erasing{}); err != nil || len(r.asked) != 1 {
		t.Errorf("a question: %v, asked %+v", err, r.asked)
	}
	if ended, err = d.erase(t, r, wire.Location{Connection: "c_server", Path: inBuiltIn(bin)}, "dotfiles"); err != nil || len(ended) != 1 || len(r.erased) != 1 || !r.erased[0].Whole {
		t.Errorf("a server: %v, %v", ended, err)
	}
	if ended, err = d.erase(t, r, wire.Location{Connection: "c_gone", Path: "x"}, "a"); wire.CodeOf(err) != wire.CodeNotFound || len(ended)+len(r.erased) > 0 {
		t.Errorf("a connection that is gone: %v, %v", ended, err)
	}

	// The folder of the operation itself was exchanged for a link.
	if err := errors.Join(os.Rename(bin, bin+"2"), os.Symlink(d.home, bin)); err != nil {
		t.Fatal(err)
	}
	if ended, err = d.erase(t, r, at(bin), ".local", "docs"); err != nil || ended[".local"] == nil || ended["docs"] != nil {
		t.Errorf("a link to the home folder: %v, %v", ended, err)
	}
}

// One transfer can move a link and the file that it leads to at the same moment.
func TestLinkWhoseEndMoves(t *testing.T) {
	folder := t.TempDir()
	end, other, link := filepath.Join(folder, "a.txt"), filepath.Join(folder, "b.txt"), filepath.Join(folder, "link")
	if err := errors.Join(os.WriteFile(end, nil, 0o600), os.Symlink("a.txt", link)); err != nil {
		t.Fatal(err)
	}
	over := make(chan struct{})
	var moving sync.WaitGroup
	moving.Go(func() {
		for {
			select {
			case <-over:
				return
			default:
				if err := errors.Join(os.Rename(end, other), os.Rename(other, end)); err != nil {
					t.Error(err)
					return
				}
			}
		}
	})
	for range 3000 {
		if err := meansWhatItSays(link); err != nil {
			t.Error(err)
			break
		}
	}
	close(over)
	moving.Wait()
}

func TestOtherPaths(t *testing.T) {
	if os.PathSeparator != '/' {
		t.Skip("only Linux has a table of what is mounted")
	}
	base := t.TempDir()
	in := func(name string) string { return filepath.Join(base, name) }
	// A link stands for the second place of a disk.
	if err := errors.Join(os.MkdirAll(in("a/x/y"), 0o700), os.Symlink("a", in("second")), os.Symlink("a/x", in("third")), os.MkdirAll(in("ab/x"), 0o700)); err != nil {
		t.Skipf("no links here: %v", err)
	}
	table := []mount{{"9", "/", in("a"), "ext4"}, {"1", "/", in("a"), "ext4"}, {"2", "/", base, "ext4"}, {"1", "/", in("second"), "ext4"}, {"1", "/x", in("third"), "ext4"},
		{"1", "/", in("nowhere"), "ext4"}, {"1", "/x/yy", in("ab"), "ext4"}, {"1", "/", in("ab"), "ext4"}, {"9", "/", in("second"), "ext4"}}
	for name, want := range map[string][]string{
		"a/x/y": {in("second/x/y"), in("third/y")}, "a/x": {in("second/x")}, "ab": nil, "a/missing": nil,
	} {
		if got := otherPaths(table, in(name)); !slices.Equal(got, want) {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}
}

// The system does not always say at which other paths something can be found, so an erase looks at everything in
// a folder.
func TestEraseLooksIntoFolders(t *testing.T) {
	d := newDisk(t)
	link := filepath.Join(d.folder, "links", "deep", "link")
	if err := errors.Join(os.MkdirAll(filepath.Dir(link), 0o700), os.Symlink(d.places[1], link)); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ needed, folder, reason string }{
		{d.home, filepath.Dir(d.home), "what the test needs"},
		{link, filepath.Join(d.folder, "links"), "what the test needs"},
		{d.home, filepath.Join(d.home, ".local"), d.places[1]},
		{d.home, filepath.Dir(d.keyFile), d.keyFile},
	} {
		now, err := d.files.look()
		if err != nil {
			t.Fatal(err)
		}
		info, err := os.Lstat(test.needed)
		if err != nil {
			t.Fatal(err)
		}
		now.steps = []step{{info, "what the test needs"}} // and not the folders above
		if err := now.mayLeave(test.folder); err != nil {
			t.Errorf("%s: the folder itself is needed: %v", test.folder, err)
		}
		if err := now.mayErase(t.Context(), test.folder); wire.CodeOf(err) != wire.CodeBadRequest || !strings.Contains(err.Error(), filepath.ToSlash(test.reason)) {
			t.Errorf("%s: %v", test.folder, err)
		}
		if err := now.mayErase(t.Context(), filepath.Join(d.folder, "docs")); err != nil {
			t.Errorf("a folder that nobody needs: %v", err)
		}
	}
}

// Somebody pauses the step while the engine still looks for its places in the things. Then the caller has to hear that
// nothing has happened to them, or nobody could put them back before the server was asked.
func TestEraseEndsWhileItLooksForPlaces(t *testing.T) {
	d := newDisk(t)
	bin := filepath.Join(d.folder, ".filebridge-trash", "2026-12-23_140322_x")
	if err := os.MkdirAll(filepath.Join(bin, "docs"), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r := &eraser{}
	d.files.files = r
	ended := map[string]error{}
	e := queue.Erase{Folder: at(bin), Operation: filepath.Base(bin), Things: []queue.Erased{{ID: "i_1", Name: "docs"}, {ID: "i_2", Name: "gone"}}}
	err := d.files.Erase(ctx, e, queue.Erasing{Ended: func(name string, partly bool, err error) {
		if ended[name] = err; partly {
			t.Errorf("%q: a part is said to be gone", name)
		}
	}})
	if !errors.Is(err, context.Canceled) || len(ended) != 2 || ended["docs"] != err || ended["gone"] != err || len(r.asked)+len(r.erased) > 0 {
		t.Errorf("%v, %v; asked %+v, erased %+v", ended, err, r.asked, r.erased)
	}
}

// Something can be in a folder that nobody may look into. If it belongs to the user, an erase would open it.
func TestEraseWithoutALook(t *testing.T) {
	notOnWindows(t, "a mode closes no folder there")
	if os.Getuid() == 0 {
		t.Skip("for root there are no closed folders")
	}
	d := newDisk(t)
	bin := filepath.Join(d.folder, "filebridge-trash", "2026-12-23_140322_x")
	closed := filepath.Join(bin, "docs", "closed")
	if err := os.MkdirAll(filepath.Join(closed, "deep"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(closed, 0o700) })
	r := &eraser{}
	for mode, isRefused := range map[os.FileMode]bool{0: true, 0o300: true, 0o400: true, 0o500: false, 0o700: false} {
		if err := os.Chmod(closed, mode); err != nil {
			t.Fatal(err)
		}
		ended, err := d.erase(t, r, at(bin), "docs")
		if err != nil || len(ended) != 1 || (wire.CodeOf(ended["docs"]) == wire.CodeBadRequest) != isRefused || (len(r.erased) == 0) != isRefused {
			t.Errorf("with the rights %v: %v, %v", mode, ended, err)
		}
	}
	now, err := d.files.look()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := now.mayErase(ctx, bin); !errors.Is(err, context.Canceled) {
		t.Errorf("after a pause, the search goes on: %v", err)
	}
}

// The user or another program empties ~/.cache while the engine runs. Many disks give the number of a deleted
// folder to the next one, which can be any folder of the user.
func TestFoldersAfterADeletedPlace(t *testing.T) {
	notOnWindows(t, heldOpen)
	d := newDisk(t)
	bin := filepath.Join(d.folder, ".filebridge-trash", "2026-12-23_140322_x")
	cache := d.places[2]
	was := d.files.first[cache]
	if err := errors.Join(os.MkdirAll(bin, 0o700), os.RemoveAll(filepath.Dir(cache))); err != nil {
		t.Fatal(err)
	}
	isOpen := func(folder *os.File) bool {
		info, err := folder.Stat()
		return err == nil && os.SameFile(info, was)
	}
	if !slices.ContainsFunc(d.files.held, isOpen) {
		t.Error("nothing keeps the number of the deleted folder")
	}
	var things []string
	for i := range 20 {
		name := fmt.Sprint("photos ", i)
		if err := os.MkdirAll(filepath.Join(bin, name, "2019"), 0o700); err != nil {
			t.Fatal(err)
		}
		things = append(things, name)
	}
	for _, again := range []bool{false, true} { // the cache folder is made again
		if again {
			if err := os.MkdirAll(cache, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		ended, err := d.erase(t, &eraser{}, at(bin), things...)
		if err != nil || len(ended) != len(things) {
			t.Errorf("%v, %v", ended, err)
		}
		for name, err := range ended {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			if err := d.files.check(t.Context(), at(filepath.Join(bin, name, "2019"))); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
	if err := d.files.check(t.Context(), at(cache)); wire.CodeOf(err) != wire.CodeBadRequest {
		t.Errorf("the new cache folder: %v", err)
	}
}

func TestLogOfRclone(t *testing.T) {
	const link = "Can't follow symlink without -L/--copy-links"
	say := func(level slog.Level) string {
		var out bytes.Buffer
		log := slog.New(calmer{slog.NewTextHandler(&out, &slog.HandlerOptions{Level: level})}).With("group", "a").WithGroup("b")
		log.Debug("details")
		log.Info("Copied (new)")
		log.Log(t.Context(), rcloneNotice, link)
		log.Error("Failed to copy: " + context.Canceled.Error()) // after a pause, or when the engine ends
		log.Log(t.Context(), rcloneNotice, "a notice")
		log.Error("an error")
		return out.String()
	}
	normal := say(slog.LevelInfo)
	if strings.Count(normal, "\n") != 2 || !strings.Contains(normal, "a notice") || !strings.Contains(normal, "an error") {
		t.Errorf("the log has %s", normal)
	}
	if all := say(slog.LevelDebug); strings.Count(all, "\n") != 6 {
		t.Errorf("the log for debugging has %s", all)
	}
}
