package queue_test

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/net/webdav"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/transfer"
	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/teststate"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// TestRealBackend checks with real backends what the other tests take for granted, and above all
// takes the disk of a server away at a random moment. rclone makes the missing folders anew on the
// disk below. FILEBRIDGE_DISK_RUNS sets the number of runs of each kind.
func TestRealBackend(t *testing.T) {
	if testing.Short() {
		t.Skip("takes some seconds")
	}
	runs, err := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_DISK_RUNS"), "2"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"HOME", "USERPROFILE"} {
		t.Setenv(name, t.TempDir())
	}
	connections := store.NewMemory()
	runtime, err := rcl.Start(rcl.Config{
		ConfigDir: t.TempDir(), CacheDir: t.TempDir(), Store: connections, Logger: slog.New(slog.DiscardHandler), Redactor: redact.New(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := runtime.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	t.Run("all", func(t *testing.T) { // so that the runtime closes after the parallel ones
		t.Run("damaged", func(t *testing.T) { commitDamaged(t, runtime) })
		t.Run("webdav is away before the last rename", func(t *testing.T) {
			t.Parallel()
			copyWhileAway(t, runtime, connections)
		})
		t.Run("a link in the place of an original", func(t *testing.T) { replaceByALink(t, runtime, connections) })
		t.Run("answer lost over FTP", func(t *testing.T) {
			t.Parallel()
			moveOverFTP(t, runtime, connectServer(t, runtime, connections, "c_lost", "ftp"))
		})
		for _, server := range []string{"sftp", "webdav", "ftp"} {
			t.Run("programs save on "+server, func(t *testing.T) {
				t.Parallel()
				id := "c_saves_" + server
				saveOnServer(t, runtime, id, connectServer(t, runtime, connections, id, server))
			})
			t.Run("parts of a run to "+server, func(t *testing.T) {
				t.Parallel()
				id := "c_parts_" + server
				disk := connectServer(t, runtime, connections, id, server)
				doParts(t, runtime, wire.Location{Connection: id, Path: "usb/backup"}, server, filepath.Join(disk, "backup"))
			})
			t.Run("move between this computer and "+server, func(t *testing.T) {
				t.Parallel()
				id := "c_between_" + server
				moveBetween(t, runtime, id, server, connectServer(t, runtime, connections, id, server))
			})
		}
		t.Run("parts of a run to this computer", func(t *testing.T) {
			t.Parallel()
			disk := filepath.Join(t.TempDir(), "backup")
			doParts(t, runtime, ofBackends(runtime, disk), "disk", disk)
		})
		n := 0
		for _, server := range []string{"sftp", "webdav", "ftp"} {
			for _, earlier := range []bool{false, true} {
				for _, kind := range []string{"files", "folders"} {
					for run := range runs {
						n++
						id := fmt.Sprint("c_", n)
						t.Run(fmt.Sprintf("%s %s earlier=%v %d", server, kind, earlier, run), func(t *testing.T) {
							t.Parallel()
							files := 120
							if server != "sftp" {
								// rclone waits 10 ms after every request to a WebDAV server, and an FTP server
								// needs a new port for every list.
								files = 30
							}
							disk := connectServer(t, runtime, connections, id, server)
							copyAndUnmount(t, runtime, id, disk, files, kind, earlier)
						})
					}
				}
			}
			if server == "ftp" {
				t.Run("ftp names with a dot", func(t *testing.T) {
					t.Parallel()
					copyHiddenFolder(t, runtime, "c_hidden", connectServer(t, runtime, connections, "c_hidden", server))
				})
			}
			t.Run(server+" folder is taken away", func(t *testing.T) {
				t.Parallel()
				id := "c_" + server
				takeFolderAway(t, runtime, id, connectServer(t, runtime, connections, id, server))
			})
		}
	})
}

// ofBackends returns where the backends have a file of this computer. On Windows, that is a connection for each drive, which the engine puts
// between them and the queue.
func ofBackends(runtime *rcl.Runtime, full string) wire.Location {
	at := wire.Location{Connection: wire.LocalID, Path: strings.TrimPrefix(filepath.ToSlash(full), "/")}
	place, err := runtime.OnDrive(at)
	if err != nil {
		return at // whoever uses it hears why
	}
	return place.Location
}

// commitDamaged asks the real backend for the error after which the queue copies a file again.
func commitDamaged(t *testing.T, runtime *rcl.Runtime) {
	files, disk := transfer.New(runtime), t.TempDir()
	at := func(name string) wire.Location {
		return ofBackends(runtime, filepath.Join(disk, name))
	}
	if err := os.WriteFile(filepath.Join(disk, "source"), []byte("content"), 0o600); err != nil {
		t.Fatal(err)
	}
	seen, err := files.Stat(t.Context(), at("source"))
	if err != nil {
		t.Fatal(err)
	}
	for name, damage := range map[string]func(path string) error{"shorter": func(path string) error { return os.Truncate(path, 3) }, "deleted": os.Remove} {
		u := queue.Upload{Item: name, Source: at("source"), Target: at(name), Seen: seen}
		receipt, err := files.Upload(t.Context(), u, func(queue.Progress) {})
		if err != nil {
			t.Fatal(err)
		}
		if err := damage(filepath.Join(disk, "fb-"+name+".partial")); err != nil {
			t.Fatal(err)
		}
		if err := files.Commit(t.Context(), u, receipt); !errors.Is(err, queue.ErrDamaged) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

// copyWhileAway copies a file to a server that starts again between the proof and the last rename, and loses what it has not written
// yet. rclone sends the lost question again, so nobody hears of that. The file has its name then, but does not count as done.
func copyWhileAway(t *testing.T, runtime *rcl.Runtime, connections *store.Memory) {
	base, source := t.TempDir(), t.TempDir()
	write(t, filepath.Join(source, "a"), "content")
	folder := filepath.Join(base, "usb", "backup")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	var isProven, wasAway atomic.Bool
	handler := &webdav.Handler{FileSystem: webdav.Dir(base), LockSystem: webdav.NewMemLS()}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isProven.Load() && r.URL.Path == "/usb/backup/a" && wasAway.CompareAndSwap(false, true) {
			hidden, _ := filepath.Glob(filepath.Join(folder, "fb-*.partial"))
			for _, name := range hidden { // one is the marker of the folder
				if text, err := os.ReadFile(name); err != nil || string(text) == "content" {
					write(t, name, strings.Repeat("\x00", len("content")))
				}
			}
			time.Sleep(11 * time.Second) // no server starts in less than ten
			panic(http.ErrAbortHandler)
		}
		if handler.ServeHTTP(w, r); r.Method == http.MethodGet {
			isProven.Store(true)
		}
	}))
	t.Cleanup(server.Close)
	c := store.Connection{ID: "c_away", Label: "c_away", Type: "webdav", Options: map[string]string{"url": server.URL}}
	var err error
	if c.Options, err = runtime.Prepare(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	if err := connections.Add(c); err != nil {
		t.Fatal(err)
	}
	q := startCopy(t, runtime, c.ID, source, "")
	tr := q.until(t, "finished", isFinished)
	failed, err := q.Items(t.Context(), tr.ID, wire.ItemFailed, "")
	if err != nil || len(failed.Items) != 1 || failed.Items[0].Error.Code != wire.CodeChanged || !wasAway.Load() {
		t.Errorf("got %+v, %+v, %v", tr.Files, failed.Items, err)
	}
	if text, err := os.ReadFile(filepath.Join(folder, "a")); err != nil || string(text) == "content" {
		t.Errorf("the target has %q, %v", text, err)
	}
}

// connectServer adds a connection to a new server with a disk that is mounted at usb.
func connectServer(t *testing.T, runtime *rcl.Runtime, connections *store.Memory, id, kind string) (disk string) {
	base := t.TempDir()
	c := store.Connection{ID: id, Label: id, Type: kind}
	switch kind {
	case "sftp":
		key := testssh.NewKey(t, ssh.KeyAlgoED25519)
		server := testssh.Start(t, testssh.Config{Dir: base, HostKeys: []ssh.Signer{key}})
		err := connections.Trust(store.TrustedKey{
			Address: server.Addr(), Type: key.PublicKey().Type(), Key: base64.StdEncoding.EncodeToString(key.PublicKey().Marshal()),
		})
		if err != nil {
			t.Fatal(err)
		}
		c.Options = server.Options()
	case "webdav":
		server := httptest.NewServer(&webdav.Handler{FileSystem: webdav.Dir(base), LockSystem: webdav.NewMemLS()})
		t.Cleanup(server.Close)
		c.Options = map[string]string{"url": server.URL}
	case "ftp":
		host, port, _ := net.SplitHostPort(startFTP(t, base))
		c.Options = map[string]string{"host": host, "port": port, "user": "u", "pass": "ftp-pass-1"}
	}
	var err error
	if c.Options, err = runtime.Prepare(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	if err := connections.Add(c); err != nil {
		t.Fatal(err)
	}
	disk = filepath.Join(base, "usb")
	if err := os.MkdirAll(filepath.Join(disk, "backup"), 0o700); err != nil {
		t.Fatal(err)
	}
	return disk
}

// real is a queue with real backends and one transfer.
type real struct {
	*queue.Service
	db *state.DB
	id string
}

func (r real) of(tr wire.Transfer) real { return real{r.Service, r.db, tr.ID} }

func openQueue(t *testing.T, runtime *rcl.Runtime) real {
	t.Helper()
	return openQueueWith(t, transfer.New(runtime))
}

func openQueueWith(t *testing.T, files queue.Files) real {
	t.Helper()
	db, err := teststate.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	q, err := queue.Open(db, files, queue.OnePlace{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Close(context.Background()) })
	return real{q, db, ""}
}

// startCopy copies everything in the folder source to usb/backup.
func startCopy(t *testing.T, runtime *rcl.Runtime, connection, source, onConflict string) real {
	t.Helper()
	q := openQueue(t, runtime)
	entries, err := os.ReadDir(source)
	if err != nil {
		t.Fatal(err)
	}
	var from []wire.Location
	for _, entry := range entries {
		from = append(from, ofBackends(runtime, filepath.Join(source, entry.Name())))
	}
	tr, err := q.Create(t.Context(), wire.NewTransfer{Sources: wire.Sources(from...), Target: &wire.Location{Connection: connection, Path: "usb/backup"}, OnConflict: onConflict})
	if err != nil {
		t.Fatal(err)
	}
	return q.of(tr)
}

// moveOverFTP moves a file and loses the answer. Such a server never says for certain that something is
// missing, and the file is at its new place all the same.
func moveOverFTP(t *testing.T, runtime *rcl.Runtime, disk string) {
	write(t, filepath.Join(disk, "lost.txt"), "text")
	q := openQueue(t, runtime)
	tr, err := q.Create(t.Context(), wire.NewTransfer{
		Operation: wire.OperationMove, Sources: wire.Sources(wire.Location{Connection: "c_lost", Path: "usb/lost.txt"}),
		Target: &wire.Location{Connection: "c_lost", Path: "usb/backup"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if tr = q.of(tr).until(t, "finished", isFinished); tr.Files.Done != 1 {
		page, err := q.Items(t.Context(), tr.ID, "", "")
		t.Errorf("got %+v, %v", page, err)
	}
	if text, err := os.ReadFile(filepath.Join(disk, "backup", "lost.txt")); err != nil || string(text) != "text" {
		t.Errorf("%q, %v", text, err)
	}
}

// moveBetween moves a folder to a server and back, puts it back once, and deletes the originals for good where that is
// possible. A folder cannot go from an FTP server, because no list of it is certainly complete, but a file can.
func moveBetween(t *testing.T, runtime *rcl.Runtime, connection, kind, disk string) {
	q, local := openQueue(t, runtime), t.TempDir()
	home := func(name string) wire.Location {
		return ofBackends(runtime, filepath.Join(local, name))
	}
	odd := "docs/\u00e9 '\""
	if os.PathSeparator == '\\' { // where no name can have a "
		odd = "docs/\u00e9 '"
	}
	want := map[string]string{"docs/a.txt": "content of a", "docs/deep/er/b": "content of b", odd: "c"}
	for path, text := range want {
		write(t, filepath.Join(local, "from", path), text)
	}
	write(t, filepath.Join(local, "back", "other"), "other")
	finish := func(tr wire.Transfer, err error) wire.Transfer {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return q.of(tr).until(t, "finished", isFinished)
	}
	has := func(what, folder string, want map[string]string) {
		t.Helper()
		for path, text := range want {
			if got, err := os.ReadFile(filepath.Join(folder, path)); err != nil || string(got) != text {
				t.Errorf("%s: %s is %q, %v", what, path, got, err)
			}
		}
	}
	take := func(source, target wire.Location) wire.Transfer {
		t.Helper()
		return finish(q.Create(t.Context(), wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(source), Target: &target}))
	}
	went := func(what string, tr wire.Transfer) {
		t.Helper()
		if *tr.Originals != (wire.Originals{Total: 1, Done: 1, Bytes: tr.Bytes.Total}) || tr.Files.Done != tr.Files.Total {
			page, err := q.Items(t.Context(), tr.ID, wire.ItemFailed, "")
			t.Fatalf("%s: got %+v, %+v, %q, %v", what, tr.Files, tr.Originals, tr.Warnings, errors.Join(err, reasons(page)))
		}
	}

	first := take(home("from/docs"), wire.Location{Connection: connection, Path: "usb/backup"})
	went("to the server", first)
	has("at the server", filepath.Join(disk, "backup"), want)
	if _, err := os.Stat(filepath.Join(local, "from", "docs")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the original is still there: %v", err)
	}
	finish(q.Restore(t.Context(), first.ID))
	has("put back", filepath.Join(local, "from"), want)

	source := wire.Location{Connection: connection, Path: "usb/backup/docs"}
	if kind == "ftp" {
		tr := take(source, home("back"))
		if page, err := q.Items(t.Context(), tr.ID, wire.ItemFailed, ""); err != nil || len(page.Items) != 1 || page.Items[0].Error.Code != wire.CodeCannotMove {
			t.Errorf("a folder has gone from an FTP server: %+v, %v", page, err)
		}
		source.Path, want = "usb/backup/docs/a.txt", map[string]string{"a.txt": "content of a"}
	}
	second := take(source, home("back"))
	went("from the server", second)
	has("back", filepath.Join(local, "back"), want)
	if kind == "ftp" {
		return
	}
	page, err := q.Trash(t.Context(), wire.TrashFilter{Transfer: &second.ID}, "")
	if err != nil {
		t.Fatal(err)
	}
	erased := finish(q.EraseTrash(t.Context(), wire.EraseTrash{All: &wire.AllTrash{TrashFilter: wire.TrashFilter{Transfer: &second.ID}, Seen: page.Totals.Seen}}))
	if kind == "sftp" { // folders in the trash of a WebDAV server have to be deleted there
		if page, err := q.Items(t.Context(), erased.ID, wire.ItemFailed, ""); erased.Files.Done != 1 {
			t.Errorf("got %+v, %v", erased.Files, errors.Join(err, reasons(page)))
		}
	}
}

// asItIs is a run that finds everything as in its plan.
type asItIs struct{}

func (asItIs) Before(context.Context, int64) error               { return nil }
func (asItIs) After(context.Context, int64, wire.Location) error { return nil }

// doParts makes the folder root, which is disk on this computer, like another one, in the way of a run: with what the lists say, and one part for each
// kind of step. Then the same plan once more finds nothing as it was.
func doParts(t *testing.T, runtime *rcl.Runtime, root wire.Location, kind, disk string) {
	q, local, files := openQueue(t, runtime), t.TempDir(), transfer.New(runtime)
	q.Use(asItIs{})
	a := func(path string) wire.Location {
		return ofBackends(runtime, filepath.Join(local, filepath.FromSlash(path)))
	}
	b := func(path string) wire.Location {
		return wire.Location{Connection: root.Connection, Path: strings.TrimSuffix(root.Path+"/"+path, "/")}
	}
	for path, text := range map[string]string{"same": "1", "new": "2", "docs/deep/new": "3", "changed": "second version", "docs/moved here": "4"} {
		write(t, filepath.Join(local, filepath.FromSlash(path)), text)
	}
	for path, text := range map[string]string{"same": "1", "changed": "first", "moved": "4", "gone": "5", "old/deep/one": "6", "old/two": "7"} {
		write(t, filepath.Join(disk, filepath.FromSlash(path)), text)
	}
	mount, err := files.Folder(t.Context(), root)
	if err != nil || (mount != "") != (kind == "disk") {
		t.Fatalf("the disk is mounted at %q, %v", mount, err)
	}
	inList := func(at wire.Location) wire.Entry { // as a look has it
		t.Helper()
		folder, name := at, at.Path[strings.LastIndexByte(at.Path, '/')+1:]
		folder.Path = strings.TrimSuffix(at.Path[:len(at.Path)-len(name)], "/")
		l, err := files.List(t.Context(), folder)
		for _, e := range l.Entries {
			if e.Name == name {
				return e
			}
		}
		t.Fatalf("%v is not in its list: %v", at, err)
		return wire.Entry{}
	}
	copied := func(key int64, path string, kind wire.EntryKind) queue.Thing {
		return queue.Thing{Key: key, Kind: kind, Source: a(path), Seen: inList(a(path)), Path: b(path).Path}
	}
	goes := func(key int64, path string, kind wire.EntryKind) queue.Thing {
		return queue.Thing{Key: key, Kind: kind, Source: b(path), Seen: inList(b(path))}
	}
	over, moved, old := copied(4, "changed", wire.File), goes(6, "moved", wire.File), inList(b("changed"))
	over.Old, moved.Path = &old, b("docs/moved here").Path
	gone := []queue.Thing{goes(7, "gone", wire.File)}
	if kind != "ftp" { // whose lists do not prove that this was all, so no folder goes there
		gone = append(gone, goes(8, "old", wire.Folder))
	}
	parts := []queue.Part{
		{Operation: wire.OperationCopy, Things: []queue.Thing{copied(1, "docs", wire.Folder), copied(2, "docs/deep", wire.Folder)}},
		{Operation: wire.OperationMove, Things: []queue.Thing{moved}},
		{Operation: wire.OperationCopy, Things: []queue.Thing{copied(3, "new", wire.File), copied(5, "docs/deep/new", wire.File), over}},
		{Operation: wire.OperationDelete, Things: gone},
	}
	do := func(p queue.Part) (results []queue.Result) {
		t.Helper()
		p.Run, p.Target, p.Other, p.Mount = "r_1", root, a(""), mount
		var id string
		err := q.db.Write(t.Context(), func(tx *sql.Tx) (err error) {
			id, err = q.AddPart(tx, p)
			return err
		})
		if q.Told(id); err != nil {
			t.Fatal(err)
		}
		tr, err := q.Get(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		q.of(tr).until(t, "finished", isFinished)
		err = q.db.Write(t.Context(), func(tx *sql.Tx) (err error) {
			results, err = q.TakePart(tx, id)
			return err
		})
		if err != nil || len(results) != len(p.Things) {
			t.Fatalf("got %+v, %v", results, err)
		}
		return results
	}
	content := func() map[string]string {
		all := map[string]string{}
		err := filepath.WalkDir(disk, func(full string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			text, err := os.ReadFile(full)
			path, _ := filepath.Rel(disk, full)
			if path = filepath.ToSlash(path); strings.Contains(path, "filebridge-trash") {
				path = "trash: " + string(text)
			}
			all[path] = string(text)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return all
	}
	for _, p := range parts {
		for _, r := range do(p) {
			if r.State != wire.ItemDone {
				t.Errorf("%d: got %+v, %+v", r.Key, r, r.Error)
			}
			if isFile := r.Key >= 3 && r.Key <= 5; isFile != (r.Source != nil) || isFile != (r.SHA256 != "") || (r.Trash != "") != (r.Key == 4 || r.Key >= 7) {
				t.Errorf("%d: got %+v", r.Key, r)
			}
		}
	}
	want := map[string]string{"same": "1", "new": "2", "docs/deep/new": "3", "changed": "second version", "docs/moved here": "4", "trash: first": "first", "trash: 5": "5"}
	if kind == "ftp" {
		want["old/deep/one"], want["old/two"] = "6", "7"
	} else {
		want["trash: 6"], want["trash: 7"] = "6", "7"
	}
	if got := content(); !maps.Equal(got, want) {
		t.Errorf("the server has %v, want %v", got, want)
	}
	for _, p := range parts[1:] { // the folders are there already, and to make them again is no error
		for _, r := range do(p) {
			if r.State != wire.ItemFailed || r.Error.Code != wire.CodeChanged || r.Trash != "" {
				t.Errorf("%d once more: got %+v, %+v", r.Key, r, r.Error)
			}
		}
	}
	if got := content(); !maps.Equal(got, want) {
		t.Errorf("after the same plan once more, the server has %v, want %v", got, want)
	}
}

// afterCommit are files with which something happens after each copy has got its name.
type afterCommit struct {
	queue.Files
	do func()
}

func (f afterCommit) Commit(ctx context.Context, u queue.Upload, r queue.Receipt) error {
	defer f.do()
	return f.Files.Commit(ctx, u, r)
}

// replaceByALink puts a link to a new version in the place of a file that has just been copied. The file is on this computer,
// and comes through a connection of the user.
func replaceByALink(t *testing.T, runtime *rcl.Runtime, connections *store.Memory) {
	base := t.TempDir()
	app, version := filepath.Join(base, "app"), filepath.Join(base, "releases", "app")
	write(t, app, "version 1")
	write(t, version, "version 2, copied nowhere")
	if err := os.Symlink(version, filepath.Join(base, "link")); err != nil {
		t.Skip(err) // Windows can refuse it
	}
	if err := connections.Add(store.Connection{ID: "c_home", Label: "home", Type: "local", Root: base}); err != nil {
		t.Fatal(err)
	}
	q := openQueueWith(t, afterCommit{transfer.New(runtime), func() {
		if err := os.Rename(filepath.Join(base, "link"), app); err != nil {
			t.Error(err)
		}
	}})
	target := ofBackends(runtime, t.TempDir())
	tr, err := q.Create(t.Context(), wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(wire.Location{Connection: "c_home", Path: "app"}), Target: &target})
	if err != nil {
		t.Fatal(err)
	}
	tr = q.of(tr).until(t, "finished", isFinished)
	page, err := q.Items(t.Context(), tr.ID, wire.ItemFailed, "")
	if err != nil || len(page.Items) != 1 || page.Items[0].Error.Code != wire.CodeChanged {
		t.Errorf("got %+v, %v", tr.Originals, errors.Join(err, reasons(page)))
	}
	if to, err := os.Readlink(app); err != nil || to != version {
		t.Errorf("the link is not at its place: %q, %v", to, err)
	}
}

// reasons are the errors of some items as one.
func reasons(page wire.TransferItems) (all error) {
	for _, it := range page.Items {
		all = errors.Join(all, fmt.Errorf("%s: %s", it.Source.Path, it.Error.Message))
	}
	return all
}

// until waits as long as the transfer goes on: hundreds of tests share the computer and its disk. No number of the transfer
// changes while a hundred folders are chosen, read and made one after the other, so it goes by the items. And if some parts ask
// without a pause, a busy computer has nothing left for the copies. So as long as no file is there, it asks only a tenth of
// the time. After that a test wants to act before the last file is there.
func (r real) until(t *testing.T, what string, ok func(wire.Transfer) bool) wire.Transfer {
	t.Helper()
	last, moved, looked := "", time.Now(), time.Time{}
	for {
		began := time.Now()
		tr, err := r.Get(t.Context(), r.id)
		if err != nil {
			t.Fatal(err)
		}
		if ok(tr) {
			return tr
		}
		if time.Since(looked) > time.Second {
			looked = time.Now()
			if now := r.progress(t); now != last {
				last, moved = now, looked
			}
		}
		if time.Since(moved) > 90*time.Second {
			t.Fatalf("for 90 seconds nothing has happened, and it is not %s: %s, %+v, everything read: %t, %+v, warnings %q\nitems:%s", what, tr.State, tr.Reason, tr.Scanned, tr.Files, tr.Warnings, last)
		}
		pause := 20 * time.Millisecond
		if tr.Files.Done == 0 {
			pause = 100 * time.Millisecond
		}
		time.Sleep(2*time.Millisecond + min(pause, 9*time.Since(began)))
	}
}

// progress is what the items wait for: how many there are of each kind in each state, how often their steps have begun and
// failed, and why.
func (r real) progress(t *testing.T) (all string) {
	t.Helper()
	err := r.db.Read(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT coalesce(group_concat(line, ''), '') FROM (
			SELECT format('%s%d %s in %s, %d begun, %d failed attempts, %s', char(10), count(*), iif(kind = '', 'unknown', kind), state, sum(starts), sum(attempts), coalesce(max(error), 'no error')) AS line
			FROM items GROUP BY kind, state ORDER BY kind, state)`).Scan(&all)
	})
	if err != nil {
		t.Fatal(err)
	}
	return all
}

func isFinished(tr wire.Transfer) bool { return tr.State == wire.TransferFinished }

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// copyAndUnmount takes the disk away in the middle of a copy. With earlier, the disk below has all the
// files already, because the same copy was made once when the right one was missing.
func copyAndUnmount(t *testing.T, runtime *rcl.Runtime, connection, disk string, n int, kind string, earlier bool) {
	source, away, below := t.TempDir(), disk+" away", disk+" below"
	if err := os.Mkdir(below, 0o700); err != nil {
		t.Fatal(err)
	}
	onConflict := wire.KeepBoth
	for i := range n {
		name := fmt.Sprintf("%03d", i)
		if kind == "folders" {
			name = filepath.Join(name, "a.jpg")
		}
		write(t, filepath.Join(source, name), "picture")
		if earlier {
			write(t, filepath.Join(below, "backup", name), "earlier")
		}
	}
	if earlier && kind == "folders" { // all of them are on both disks
		onConflict = wire.Skip
		for i := range n {
			if err := os.Mkdir(filepath.Join(disk, "backup", fmt.Sprintf("%03d", i)), 0o700); err != nil {
				t.Fatal(err)
			}
		}
	}
	r := startCopy(t, runtime, connection, source, onConflict)
	want := int64(1 + rand.IntN(n/2))
	r.until(t, "begun", func(tr wire.Transfer) bool { return tr.Files.Done >= want })
	rename := func(from, to string) {
		t.Helper()
		err := os.Rename(from, to)
		// Windows refuses it as long as the server has a file open there. And in the moment in which there is no disk at all, a file that is just being sent can
		// make its folders again: rclone does so before each file. What it has put there is on no disk that counts here.
		for begin := time.Now(); err != nil && (os.PathSeparator == '\\' || errors.Is(err, fs.ErrExist)) && time.Since(begin) < 20*time.Second; err = os.Rename(from, to) {
			if time.Sleep(time.Millisecond); to == disk && errors.Is(err, fs.ErrExist) && time.Since(begin) > time.Second {
				t.Logf("without a disk, the folder was made again, with %q in it", filesIn(t, to))
				_ = os.RemoveAll(to)
			}
		}
		if err != nil {
			t.Fatalf("%v; there are %q", err, filesIn(t, to))
		}
	}
	rename(disk, away)
	rename(below, disk)
	got := r.until(t, "waiting", func(tr wire.Transfer) bool {
		return tr.State == wire.TransferWaiting && tr.Reason.Code == wire.CodePathNotFound || isFinished(tr)
	})
	time.Sleep(time.Second) // what is on its way
	for _, file := range filesIn(t, disk) {
		if data, err := os.ReadFile(file); err != nil || string(data) != "earlier" {
			t.Errorf("after %d files, %s is on the disk below: %q, %v", want, file, data, err)
		}
	}
	if got.State != wire.TransferWaiting || got.Files.Failed != 0 {
		t.Fatalf("after %d files: %+v", want, got)
	}
	// The disk comes back.
	rename(disk, below)
	rename(away, disk)
	if _, err := r.Resume(t.Context(), r.id); err != nil {
		t.Fatal(err)
	}
	if got = r.until(t, "finished", isFinished); got.Files.Done != int64(n) || len(got.Warnings) != 0 {
		t.Errorf("at the end: %+v", got)
	}
	if files := filesIn(t, disk); len(files) != n {
		t.Errorf("%d files are on the disk", len(files))
	}
}

// takeFolderAway deletes a folder at the target that is not filled yet.
func takeFolderAway(t *testing.T, runtime *rcl.Runtime, connection, disk string) {
	source := t.TempDir()
	for i := range 20 {
		write(t, filepath.Join(source, "a", fmt.Sprintf("%03d", i)), "picture")
	}
	write(t, filepath.Join(source, "z", "last"), "picture")
	r := startCopy(t, runtime, connection, source, wire.KeepBoth)
	r.until(t, "begun", func(tr wire.Transfer) bool { return tr.Files.Done > 0 })
	if err := os.Remove(filepath.Join(disk, "backup", "z")); err != nil {
		t.Fatal(err)
	}
	if got := r.until(t, "finished", isFinished); got.Files.Done != 21 || len(filesIn(t, disk)) != 21 {
		t.Errorf("got %+v", got)
	}
}

// copyHiddenFolder copies a folder that the FTP server does not show. That must not stop the others.
func copyHiddenFolder(t *testing.T, runtime *rcl.Runtime, connection, disk string) {
	source := t.TempDir()
	for _, name := range []string{".vscode/settings.json", "docs/a.md", "src/main.go", "README"} {
		write(t, filepath.Join(source, "proj", name), "text")
	}
	r := startCopy(t, runtime, connection, source, wire.KeepBoth)
	got := r.until(t, "as far as it can be", func(tr wire.Transfer) bool { return tr.Files.Done == 3 && tr.State == wire.TransferWaiting })
	if !strings.Contains(got.Reason.Message, "start with a dot") || len(got.Warnings) != 0 {
		t.Errorf("the reason is %+v, the warnings are %q", got.Reason, got.Warnings)
	}
	if _, err := r.Cancel(t.Context(), r.id); err != nil {
		t.Fatal(err)
	}
	got = r.until(t, "clean", func(tr wire.Transfer) bool { return len(tr.Warnings) == 0 })
	for deadline := time.Now().Add(10 * time.Second); len(filesIn(t, disk)) != 3; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("on the disk there are %q; %+v", filesIn(t, disk), got)
		}
	}
}

func filesIn(t *testing.T, folder string) (files []string) {
	t.Helper()
	err := filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files = append(files, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}
