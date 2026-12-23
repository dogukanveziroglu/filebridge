package engine

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// passed is what ownFiles lets through. It notes the calls that change something.
type passed struct {
	queue.Files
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
}

// at is a place in the connection that is always there.
func at(path string) wire.Location { return wire.Location{Connection: wire.LocalID, Path: path[1:]} }

// newDisk starts rclone. The four folders of the engine are the standard ones below the home folder, but
// that for connections is a link into another folder, as programs for such files make it.
func newDisk(t *testing.T) *disk {
	t.Helper()
	if os.PathSeparator != '/' {
		t.Skip("there is no connection to the local disk here")
	}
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
		d.connections.Add(store.Connection{ID: "c_shares", Type: "smb"}),
		d.connections.Add(store.Connection{ID: "c_share", Type: "smb", Root: "/music/"}),
	); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", d.home)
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
	d.files = newOwnFiles(d.passed, d.connections, d.runtime, func() []string { return d.places })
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
		{wire.Location{Connection: "c_server", Path: config[1:]}, false},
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
		err := d.files.Move(t.Context(), queue.Move{Connection: wire.LocalID, From: path[1:], To: filepath.Join(d.home, "docs", "x")[1:]})
		if calls := d.calls(); stays {
			wantRefused(t, path, err)
			if len(calls) > 0 {
				t.Errorf("%s was moved", path)
			}
		} else if err != nil || !slices.Equal(calls, []string{"move"}) {
			t.Errorf("%s: %v, %q", path, err, calls)
		}
		err = d.files.refused(t.Context(), "sources", wire.LocalID, []string{filepath.Join(d.folder, "docs")[1:], path[1:]}, false)
		if e, ok := errors.AsType[*wire.Error](err); ok != stays || stays && (e.Code != wire.CodeBadRequest || e.Details.Field != "sources") {
			t.Errorf("%s: refused at once with %v", path, err)
		}
	}
	// Through another connection to the same disk.
	wantRefused(t, "c_home", d.files.Move(t.Context(), queue.Move{Connection: "c_home", From: ".config", To: "docs/x"}))
	if err := d.files.Move(t.Context(), queue.Move{Connection: "c_server", From: d.home[1:], To: "x"}); err != nil {
		t.Errorf("a server was refused: %v", err)
	}
}

// Another program moves the places while the engine runs.
func TestPlacesThatWereMoved(t *testing.T) {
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
		wantRefused(t, path, d.files.Move(t.Context(), queue.Move{Connection: wire.LocalID, From: path[1:], To: fine[1:] + "x"}))
	}
	// The next engine would take what is there for its own.
	for _, path := range []string{
		d.places[0], filepath.Join(d.places[0], "connections.sealed"),
		filepath.Join(d.home, "dotfiles", "filebridge"), filepath.Join(d.home, "dotfiles", "FileBridge", "x"), d.keyFile,
	} {
		wantRefused(t, path, d.files.Move(t.Context(), queue.Move{Connection: wire.LocalID, From: fine[1:], To: path[1:]}))
	}
	if err := errors.Join(os.Remove(filepath.Join(d.home, ".config", "filebridge")), os.Remove(filepath.Join(d.home, ".config"))); err != nil {
		t.Fatal(err)
	}
	wantRefused(t, "the folder above", d.files.Move(t.Context(), queue.Move{Connection: wire.LocalID, From: fine[1:], To: filepath.Join(d.home, ".config")[1:]}))
	for _, path := range []string{filepath.Join(d.home, "dotfiles", "filebridge2"), filepath.Join(d.home, ".configs"), d.keyFile + ".txt"} {
		if err := d.files.Move(t.Context(), queue.Move{Connection: wire.LocalID, From: fine[1:], To: path[1:]}); err != nil {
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
	own := queue.Move{Connection: wire.LocalID, From: d.home[1:], To: d.folder[1:] + "/x", Again: true}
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

func TestLogOfRclone(t *testing.T) {
	const link = "Can't follow symlink without -L/--copy-links"
	say := func(level slog.Level) string {
		var out bytes.Buffer
		log := slog.New(calmer{slog.NewTextHandler(&out, &slog.HandlerOptions{Level: level})}).With("group", "a").WithGroup("b")
		log.Debug("details")
		log.Info("Copied (new)")
		log.Log(t.Context(), rcloneNotice, link)
		log.Log(t.Context(), rcloneNotice, "a notice")
		log.Error("an error")
		return out.String()
	}
	normal := say(slog.LevelInfo)
	if strings.Count(normal, "\n") != 2 || !strings.Contains(normal, "a notice") || !strings.Contains(normal, "an error") {
		t.Errorf("the log has %s", normal)
	}
	if all := say(slog.LevelDebug); strings.Count(all, "\n") != 5 {
		t.Errorf("the log for debugging has %s", all)
	}
}
