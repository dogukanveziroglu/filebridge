package transfer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A new engine finds the temporary file of the one before it. Only the same content gets the name. Everything else stays as it is, and the file is made beside it.
func TestNewFileWithSavedItem(t *testing.T) {
	const item = "abcdefghijklmnopqrstuvwxyz"
	const content = "expected bytes"
	for label, found := range map[string]string{"complete": content, "truncated": "expected", "same size": "different data"} {
		t.Run(label, func(t *testing.T) {
			disk := localDisk(t)
			to := disk.at("planned")
			temp := partial(queue.Upload{Item: item, Target: to})
			disk.write(temp, found)
			before, err := os.Stat(filepath.Join(disk.root, temp))
			if err != nil {
				t.Fatal(err)
			}
			_ = os.SameFile(before, before) // Windows reads the file id when it is first compared
			_, err = New(runtime).NewFile(queue.WithNewFileItem(t.Context(), item), to, []byte(content))
			if err != nil {
				t.Fatal(err)
			}
			if found != content {
				wantTree(t, disk.root, map[string]string{temp: found, "planned": content})
				return
			}
			disk.wantNone(t, temp)
			disk.wantFile(t, "planned", content)
			if after, err := os.Stat(filepath.Join(disk.root, "planned")); err != nil || !os.SameFile(before, after) {
				t.Errorf("the verified temporary file was not used: %v", err)
			}
		})
	}
}

// Another program can take the temporary name after the last look, before the server opens it for writing.
func TestSavedNewFileAndACollision(t *testing.T) {
	const item = "abcdefghijklmnopqrstuvwxyz"
	dir := t.TempDir()
	name := partial(queue.Upload{Item: item, Target: wire.Location{Path: "planned"}})
	var placed atomic.Bool
	to := trusted(t, testssh.Config{Dir: dir, Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
		if packet[4] == 3 && bytes.Contains(packet, []byte(name)) && placed.CompareAndSwap(false, true) {
			if err := os.WriteFile(filepath.Join(dir, name), []byte("belongs to another program"), 0o600); err != nil {
				t.Error(err)
			}
		}
		return testssh.Fate{}
	}})
	_, err := New(runtime).NewFile(queue.WithNewFileItem(t.Context(), item), to.at("planned"), []byte("expected bytes"))
	if !placed.Load() || err != nil {
		t.Fatalf("collision happened %t, result %v", placed.Load(), err)
	}
	wantTree(t, to.root, map[string]string{name: "belongs to another program", "planned": "expected bytes"})
}

// STOR replaces a name and an incomplete list may have hidden it. A name from a previous try is unsafe here.
func TestSavedNewFileOnFTP(t *testing.T) {
	const item = "abcdefghijklmnopqrstuvwxyz"
	name := partial(queue.Upload{Item: item, Target: wire.Location{Path: "planned"}})
	var stored atomic.Bool
	to := ftpServer(t, ftpConfig{before: func(command, argument string) string {
		if command == "STOR" {
			stored.Store(true)
			if filepath.Base(argument) == name {
				t.Error("STOR would replace the file of an earlier attempt")
			}
		}
		return ""
	}})
	_, err := New(runtime).NewFile(queue.WithNewFileItem(t.Context(), item), to.at("planned"), []byte("expected bytes"))
	if err != nil || !stored.Load() {
		t.Fatalf("sent %t, error %v", stored.Load(), err)
	}
	to.wantFile(t, "planned", "expected bytes")
}

func TestSavedNewFileOnWebDAV(t *testing.T) {
	const item = "abcdefghijklmnopqrstuvwxyz"
	name := partial(queue.Upload{Item: item, Target: wire.Location{Path: "planned"}})
	var sent, removed atomic.Bool
	to := webDAV(t, func(dir string, w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/"+name {
			return false
		}
		switch r.Method {
		case http.MethodPut:
			if !sent.Swap(true) {
				if err := os.WriteFile(filepath.Join(dir, name), []byte("another program"), 0o600); err != nil {
					t.Error(err)
				}
			}
			if r.Header.Get("If-None-Match") != "*" {
				t.Error("the server was asked to replace an existing temporary file")
			}
			w.WriteHeader(http.StatusPreconditionFailed)
			return true
		case http.MethodDelete:
			removed.Store(true)
		}
		return false
	})
	_, err := New(runtime).NewFile(queue.WithNewFileItem(t.Context(), item), to.at("planned"), []byte("expected bytes"))
	if err != nil || !sent.Load() || removed.Load() {
		t.Fatalf("sent %t, removed %t, error %v", sent.Load(), removed.Load(), err)
	}
	wantTree(t, to.root, map[string]string{name: "another program", "planned": "expected bytes"})
}

// The server has the temporary file, and nobody has heard of it. The next try finds it, and nothing is sent twice.
func TestSavedNewFileAfterALostAnswer(t *testing.T) {
	const item = "abcdefghijklmnopqrstuvwxyz"
	var sent atomic.Int32
	to := webDAV(t, func(dir string, _ http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPut {
			return false
		}
		sent.Add(1)
		content, err := io.ReadAll(r.Body)
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, r.URL.Path), content, 0o600)
		}
		if err != nil {
			t.Error(err)
		}
		panic(http.ErrAbortHandler)
	})
	ctx := queue.WithNewFileItem(t.Context(), item)
	if _, err := New(runtime).NewFile(ctx, to.at("planned"), []byte("expected bytes")); err == nil {
		t.Fatal("the lost answer was not noticed")
	}
	if _, err := New(runtime).NewFile(ctx, to.at("planned"), []byte("expected bytes")); err != nil {
		t.Errorf("the next try: %v", err)
	}
	wantTree(t, to.root, map[string]string{"planned": "expected bytes"})
	if n := sent.Load(); n != 1 {
		t.Errorf("sent %d times", n)
	}
}

func TestNewFile(t *testing.T) {
	t.Parallel()
	places := everyPlace(t)
	places["real apache"] = func(t *testing.T) (*target, string) { return realApache(t).target, "" }
	for name, place := range places {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			to, folder := place(t)
			files := New(runtime)
			at := func(path string) string { return folder + path }
			kept := map[string]string{"papers/taken.txt": "precious", "papers/folder/x": "in a folder"}
			if err := files.MakeFolder(t.Context(), to.at(at("papers/folder"))); err != nil {
				t.Fatal(err)
			}
			for path, content := range kept {
				to.write(at(path), content)
			}
			for _, path := range []string{"papers/yeni dosya – ığüşöç İ.txt", "papers/no ending", "first"} {
				entry, err := files.NewFile(t.Context(), to.at(at(path)), nil)
				if err != nil || entry.Path != at(path) || entry.Name != nameOf(path) || entry.Kind != wire.File || entry.Size == nil || *entry.Size != 0 {
					t.Errorf("%s: got %+v, %v", path, entry, err)
				}
				to.wantFile(t, at(path), "")
			}
			head := []byte("what an encrypted file begins with")
			if entry, err := files.NewFile(t.Context(), to.at(at("papers/head")), head); err != nil || entry.Path != at("papers/head") || entry.Size == nil || *entry.Size != int64(len(head)) {
				t.Errorf("with content: got %+v, %v", entry, err)
			}
			to.wantFile(t, at("papers/head"), string(head))
			if err := second(files.NewFile(t.Context(), to.at(at("papers/head")), head)); err != queue.ErrExists {
				t.Errorf("with content, and a file with the name: got error %v, want ErrExists", err)
			}
			if err := second(files.NewFile(t.Context(), to.at(at("papers/taken.txt")), nil)); err != queue.ErrExists {
				t.Errorf("a file with the name: got error %v, want ErrExists", err)
			}
			if err := second(files.NewFile(t.Context(), to.at(at("papers/no ending")), nil)); err != queue.ErrExists {
				t.Errorf("an empty file with the name: got error %v, want ErrExists", err)
			}
			if name != "memory" && name != "crypt over s3" && name != "compress over sftp" { // see queue.Files
				for _, content := range [][]byte{nil, head} {
					if err := second(files.NewFile(t.Context(), to.at(at("papers/folder")), content)); err == nil {
						t.Errorf("a folder has the name of a new file with %d bytes, and nobody has said so", len(content))
					}
				}
			}
			for path, content := range kept {
				to.wantFile(t, at(path), content)
			}
			isStore := withBackend(t, to.id, hasVirtualFolders)
			if err := second(files.NewFile(t.Context(), to.at(at("gone/new")), nil)); !isStore && err == nil {
				t.Error("there is a file in a folder that is not there")
			}
			listing, err := files.List(t.Context(), to.at(at("papers")))
			if err != nil {
				t.Fatal(err)
			}
			got := []string{}
			for _, e := range listing.Entries {
				got = append(got, e.Name)
			}
			slices.Sort(got)
			if want := []string{"folder", "head", "no ending", "taken.txt", "yeni dosya – ığüşöç İ.txt"}; !slices.Equal(got, want) {
				t.Errorf("the folder has %q, want %q", got, want)
			}
		})
	}
}

// Two windows ask for the same file. Only one of them hears that it has made it.
func TestNewFileTwiceAtOnce(t *testing.T) {
	t.Parallel()
	places := everyPlace(t)
	for _, name := range []string{"disk", "OpenSSH", "smb", "webdav", "ftp", "real vsftpd", "s3", "memory", "crypt over s3", "crypt over sftp", "chunker over webdav"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			to, folder := places[name](t)
			files := New(runtime)
			for i := range 5 {
				at, answers := to.at(fmt.Sprint(folder, "new ", i)), make(chan error, 4)
				for range cap(answers) {
					go func() { answers <- second(files.NewFile(t.Context(), at, nil)) }()
				}
				made := 0
				for range cap(answers) {
					if err := <-answers; err == nil {
						made++
					} else if err != queue.ErrExists {
						t.Errorf("got error %v, want ErrExists", err)
					}
				}
				if made != 1 {
					t.Errorf("%d callers have made the file", made)
				}
				to.wantFile(t, at.Path, "")
			}
			if listing, err := files.List(t.Context(), to.at(strings.TrimSuffix(folder, "/"))); err != nil || len(listing.Entries) != 5 {
				t.Errorf("there is %+v, %v", listing.Entries, err)
			}
		})
	}
}

// While the server works on a new file, somebody asks for a file or a folder with the same name. A file and a folder have two keys in
// a store, and not every server keeps the condition for a new one.
func TestNewFileWhileAnotherIsMade(t *testing.T) {
	t.Parallel()
	file := func(ctx context.Context, files *Files, at wire.Location) error {
		return second(files.NewFile(ctx, at, nil))
	}
	folder := func(ctx context.Context, files *Files, at wire.Location) error { return files.NewFolder(ctx, at) }
	for name, test := range map[string]struct {
		one, other  func(ctx context.Context, files *Files, at wire.Location) error
		isEncrypted bool
	}{
		"a folder":                      {file, folder, false},
		"a file, and first a folder":    {folder, file, false},
		"another file":                  {file, file, false},
		"another one, behind a wrapper": {file, file, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			to, f := storeWithFront(t, nil)
			f.server.Set(func(w *s3test.Switches) { w.IgnoresNew = true })
			if test.isEncrypted {
				to = encrypted(t, to)
			}
			files, at := New(runtime), to.at("new")
			var isSent atomic.Bool
			answer := make(chan error, 1)
			f.answering(func(_ http.ResponseWriter, r *http.Request) bool {
				if r.Method != http.MethodPut || isSent.Swap(true) {
					return false
				}
				go func() { answer <- test.other(t.Context(), files, at) }()
				eventually(t, "the second call", func() bool {
					files.mu.Lock()
					defer files.mu.Unlock()
					i := files.items[idOfName(at.Connection, at.Path)]
					return len(answer) > 0 || i != nil && i.calls > 1
				})
				return false
			})
			if err := test.one(t.Context(), files, at); err != nil {
				t.Errorf("the first call: %v", err)
			}
			wantExists(t, <-answer)
			if all := f.server.Objects(); len(all) != 1 {
				t.Errorf("there is %q", all)
			}
		})
	}
}

// A link that leads nowhere has its name, and what it leads to stays away.
func TestNewFileOverADeadLink(t *testing.T) {
	t.Parallel()
	for name, place := range map[string]func(t testing.TB) *target{
		"disk": localDisk, "openssh": func(t testing.TB) *target { return openSSH(t, nil) }, "samba": func(t testing.TB) *target { return smbShare(t, "data", nil) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			to, files := place(t), New(runtime)
			link(t, to.root, "dead link", "nothing here")
			if _, err := files.NewFile(t.Context(), to.at("dead link"), nil); err != queue.ErrExists {
				t.Errorf("got error %v, want ErrExists", err)
			}
			if at, err := os.Readlink(filepath.Join(to.root, "dead link")); err != nil || at != "nothing here" {
				t.Errorf("the link leads to %q, %v", at, err)
			}
			to.wantNone(t, "nothing here")
		})
	}
}

// Somebody makes a file with the name after every look at it, right before the server gets the last request.
func TestNewFileThatSomebodyMakesInBetween(t *testing.T) {
	t.Parallel()
	const theirs = "of somebody else"
	places := map[string]func(t *testing.T, write func()) *target{
		"openssh": func(t *testing.T, write func()) *target {
			const open = 3
			to := trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
				if packet[4] == open {
					write()
				}
				return testssh.Fate{}
			}})
			return to
		},
		"webdav": func(t *testing.T, write func()) *target {
			return webDAV(t, func(_ string, _ http.ResponseWriter, r *http.Request) bool {
				if r.Method == "MOVE" {
					write()
				}
				return false
			})
		},
		"s3": func(t *testing.T, write func()) *target {
			to, f := storeWithFront(t, nil)
			f.set(func(r *http.Request) mishap {
				if r.Method == http.MethodPut {
					write()
				}
				return noMishap
			})
			return to
		},
	}
	for name, place := range places {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var to *target
			to = place(t, func() { to.write("late", theirs) })
			files := New(runtime)
			if _, err := files.NewFile(t.Context(), to.at("late"), nil); err != queue.ErrExists {
				t.Errorf("got error %v, want ErrExists", err)
			}
			to.wantFile(t, "late", theirs)
			if listing, err := files.List(t.Context(), to.at("")); err != nil || len(listing.Entries) != 1 {
				t.Errorf("something is left: %+v, %v", listing.Entries, err)
			}
		})
	}
}

// The answer to the last request is lost, and somebody writes into the new file before anybody looks. It is theirs then, and nobody hears
// of a damaged copy.
func TestNewFileThatSomebodyFillsAtOnce(t *testing.T) {
	t.Parallel()
	const theirs = "of somebody else"
	var to *target
	to = webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool {
		if r.Method != "MOVE" {
			return false
		}
		if err := os.Rename(filepath.Join(to.root, filepath.FromSlash(r.URL.Path)), filepath.Join(to.root, "new")); err != nil {
			t.Error(err)
		}
		to.write("new", theirs)
		w.WriteHeader(http.StatusBadGateway)
		return true
	})
	if _, err := New(runtime).NewFile(t.Context(), to.at("new"), nil); err != queue.ErrExists {
		t.Errorf("got error %v, want ErrExists", err)
	}
	to.wantFile(t, "new", theirs)
}

// Also an empty one of somebody else is no part of our own.
func TestNewFileBesideAnotherEmptyOne(t *testing.T) {
	t.Parallel()
	var to *target
	to = webDAV(t, func(_ string, _ http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPut {
			to.write("late", "")
		}
		return false
	})
	if err := second(New(runtime).NewFile(t.Context(), to.at("late"), nil)); err != queue.ErrExists {
		t.Errorf("got error %v, want ErrExists", err)
	}
	wantTree(t, to.root, map[string]string{"late": ""})
}

// An SFTP server that does not know the word for a new file opens the old one. A server for S3 can refuse the condition, or not
// look at it.
func TestNewFileAtSimpleServers(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	const open, create, exclusive = 3, 0x08, 0x20
	to := trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
		if packet[4] != open {
			return testssh.Fate{}
		}
		name := 9 + 4 + int(packet[12]) + 3 // the number of the request comes first, and then the path with its length
		if packet[name]&create != 0 {
			packet[name] &^= exclusive
		}
		return testssh.Fate{}
	}})
	to.write("taken", "precious")
	link(t, to.root, "dead link", "nothing here")
	for _, name := range []string{"taken", "dead link"} {
		if _, err := files.NewFile(t.Context(), to.at(name), nil); err != queue.ErrExists {
			t.Errorf("without the word, %s: got error %v, want ErrExists", name, err)
		}
	}
	to.wantNone(t, "nothing here")
	to.wantFile(t, "taken", "precious")
	if _, err := files.NewFile(t.Context(), to.at("new"), nil); err != nil {
		t.Errorf("without the word: %v", err)
	}
	to.wantFile(t, "new", "")

	store, f := storeWithFront(t, nil)
	f.server.Put("taken", "precious")
	f.answering(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("If-None-Match") != "" {
			say(w, http.StatusNotImplemented, "NotImplemented")
			return true
		}
		return false
	})
	if _, err := files.NewFile(t.Context(), store.at("new.txt"), nil); err != nil {
		t.Errorf("without the condition: %v", err)
	}
	wantExists(t, second(files.NewFile(t.Context(), store.at("taken"), nil)))
	f.answering(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("If-None-Match") != "" {
			f.server.Put("late", "of somebody else")
			say(w, http.StatusNotImplemented, "NotImplemented")
			return true
		}
		return false
	})
	wantExists(t, second(files.NewFile(t.Context(), store.at("late"), nil)))
	if made := f.server.Versions()["new.txt"]; len(made) != 1 || !strings.HasPrefix(made[0].Header.Get("Content-Type"), "text/plain") {
		t.Errorf("got %+v", made)
	}
	wantObjects(t, f.server, map[string]string{"new.txt": "", "taken": "precious", "late": "of somebody else"})
}

// A new file costs what every other file of the connection costs. The marker of a folder has the usual class.
func TestNewFileHasTheClassOfTheConnection(t *testing.T) {
	t.Parallel()
	to, server := objectStore(t, map[string]string{"storage_class": "STANDARD_IA"})
	files, from := New(runtime), localDisk(t)
	from.write("empty", "")
	copyTo(t, files, from.at("empty"), to.at("copied"))
	if err := errors.Join(second(files.NewFile(t.Context(), to.at("new"), nil)), files.NewFolder(t.Context(), to.at("folder"))); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"copied": "STANDARD_IA", "new": "STANDARD_IA", "folder/": ""} {
		if made := server.Versions()[key]; len(made) != 1 || made[0].Header.Get("X-Amz-Storage-Class") != want {
			t.Errorf("%s: got %+v, want the class %q", key, made, want)
		}
	}
}

func second[T any](_ T, err error) error { return err }

// The connection breaks off at any request, before or after the server has done it. The caller learns whether a file may be there,
// and never that there is one that is not.
func TestNewFileWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	for _, fate := range []testssh.Fate{{Lost: true}, {Mute: true}} {
		var left atomic.Int64
		left.Store(-1)
		to := trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func([]byte) testssh.Fate {
			if left.Load() >= 0 && left.Add(-1) < 0 {
				return fate
			}
			return testssh.Fate{}
		}})
		to.write("taken", "precious")
		files, failed := New(runtime), 0
		for request := int64(0); ; request++ {
			left.Store(request)
			name := "new " + string(rune('a'+request))
			_, err := files.NewFile(t.Context(), to.at(name), nil)
			isBroken := left.Swap(-1) < 0
			if err == nil || errors.Is(err, queue.ErrExists) {
				to.wantFile(t, name, "") // ErrExists: what the first of two requests has made
			}
			if errors.Is(err, queue.ErrExists) {
				t.Errorf("%+v, request %d: the new file itself is in the way", fate, request)
			}
			if err != nil {
				failed++
			}
			if !isBroken {
				break
			}
		}
		if failed == 0 {
			t.Errorf("%+v: no request was lost, so this test proves nothing", fate)
		}
		to.wantFile(t, "taken", "precious")
	}

	store, f := storeWithFront(t, nil)
	files := New(runtime)
	f.set(func(r *http.Request) mishap {
		if r.Method == http.MethodPut {
			return answerLost
		}
		return noMishap
	})
	if err := second(files.NewFile(t.Context(), store.at("new"), nil)); err == nil || err == queue.ErrExists || errors.As(err, new(*queue.Refused)) {
		t.Errorf("a store whose answer is lost: got %v", err)
	}
	wantObjects(t, f.server, map[string]string{"new": ""})
	f.set(func(r *http.Request) mishap { return answerLost })
	if err := second(files.NewFile(t.Context(), store.at("other"), nil)); !errors.As(err, new(*queue.Refused)) {
		t.Errorf("a store that says nothing before the file was sent: got %v", err)
	}

	// The caller hears that nothing has happened while the call still waits for an answer. When that comes, nothing is sent any more.
	for n := 1; ; n++ {
		ctx, cancel := context.WithCancel(t.Context())
		var left, sent atomic.Int64
		left.Store(int64(n))
		goOn := make(chan struct{})
		f.set(func(r *http.Request) mishap {
			if r.Method == http.MethodPut {
				sent.Add(1)
			} else if left.Add(-1) == 0 {
				cancel()
				<-goOn
			}
			return noMishap
		})
		err := second(files.NewFile(ctx, store.at("late"), nil))
		isEarly := left.Load() <= 0 && sent.Load() == 0
		close(goOn)
		time.Sleep(20 * time.Millisecond)
		cancel()
		if isEarly && (!errors.As(err, new(*queue.Refused)) || sent.Load() > 0) {
			t.Errorf("given up at question %d: got %v, and %d files were sent", n, err, sent.Load())
		}
		if !isEarly {
			if n == 1 {
				t.Error("no question came before the file, so this proves nothing")
			}
			break
		}
	}
	wantObjects(t, f.server, map[string]string{"new": "", "late": ""})
}

// The store has the file, and then it refuses one of the looks at it. An empty file with the name is what the caller wants, so
// it stays.
func TestNewFileThatNobodyCanSee(t *testing.T) {
	t.Parallel()
	store, f := storeWithFront(t, nil)
	to, files, failed := encrypted(t, store), New(runtime), 0
	for refused := 1; ; refused++ {
		name, looks, isThere := fmt.Sprint("new ", refused), 0, false
		f.answering(func(w http.ResponseWriter, r *http.Request) bool {
			switch {
			case !strings.HasSuffix(r.URL.Path, name+".bin"):
			case r.Method == http.MethodPut:
				isThere = true
			case isThere:
				if looks++; looks == refused {
					w.WriteHeader(http.StatusForbidden)
					return true
				}
			}
			return false
		})
		if err := second(files.NewFile(t.Context(), to.at(name), nil)); err == queue.ErrExists {
			t.Errorf("look %d: the new file itself is in the way", refused)
		} else if err != nil {
			failed++
		}
		f.answering(nil)
		to.wantFile(t, name, "")
		if looks < refused {
			break
		}
	}
	if failed == 0 || len(files.items) > 0 {
		t.Errorf("%d calls have failed, and the engine keeps %d uploads in mind", failed, len(files.items))
	}
}

// Where the file goes to its name with a rename, nothing with another name stays after a refusal.
func TestNewFileLeavesNothing(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	var requests atomic.Int64
	to := webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool {
		if r.Method == "MOVE" {
			requests.Add(1)
			w.WriteHeader(http.StatusForbidden)
			return true
		}
		return false
	})
	if err := second(files.NewFile(t.Context(), to.at("new"), nil)); wire.CodeOf(err) != wire.CodeRemoteDenied || requests.Load() == 0 {
		t.Errorf("got %v after %d renames", err, requests.Load())
	}
	wantTree(t, to.root, map[string]string{})
	// Nor if the caller gives up in the middle of it.
	for _, method := range []string{"PUT", "MOVE"} {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		to := webDAV(t, func(_ string, _ http.ResponseWriter, r *http.Request) bool {
			if r.Method == method {
				cancel()
			}
			return false
		})
		if err := second(files.NewFile(ctx, to.at("new"), nil)); err == nil || ctx.Err() == nil {
			t.Errorf("given up at %s: got %v", method, err)
		}
		// Nobody asks for it again, so the engine does not keep it in mind either.
		eventually(t, "the end of the work after "+method, func() bool {
			files.mu.Lock()
			defer files.mu.Unlock()
			return len(files.items) == 0
		})
		for path := range tree(t, to.root) {
			if path != "new" {
				t.Errorf("given up at %s: %q is left", method, path)
			}
		}
	}
	// Nor what the server has damaged: nobody could open an encrypted file with such a head.
	to = webDAV(t, func(_ string, _ http.ResponseWriter, r *http.Request) bool {
		if r.Method == "PUT" {
			r.Body = io.NopCloser(bytes.NewReader(make([]byte, r.ContentLength)))
		}
		return false
	})
	if err := second(files.NewFile(t.Context(), to.at("new"), []byte("head"))); !errors.Is(err, queue.ErrDamaged) && wire.CodeOf(err) != wire.CodeRemoteError {
		t.Errorf("a damaged head: got %v", err)
	}
	wantTree(t, to.root, map[string]string{})
	server, _ := objectStore(t, map[string]string{"versions": "true"})
	if err := second(files.NewFile(t.Context(), server.at("new"), nil)); wire.CodeOf(err) != wire.CodeCannotMove || !strings.Contains(err.Error(), "or empty files") {
		t.Errorf("with an option in the way: got %v", err)
	}
	// One with content is an upload like all others, and only a folder with the name keeps it from being made.
	server, _ = objectStore(t, map[string]string{"directory_bucket": "true"})
	server.write("folder/x", "in it")
	for name, want := range map[string]error{"new": nil, "folder": queue.ErrExists} {
		if err := second(files.NewFile(t.Context(), server.at(name), []byte("head"))); err != want {
			t.Errorf("%q with an option in the way, and with content: got %v, want %v", name, err, want)
		}
	}
}
