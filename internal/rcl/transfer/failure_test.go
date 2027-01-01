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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rclone/rclone/fs/config/obscure"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The names in a folder of a target, as the queue would see them.
func (g *target) names(t testing.TB) []string {
	t.Helper()
	l, err := New(runtime).List(context.Background(), g.at(""))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range l.Entries {
		names = append(names, e.Name)
	}
	return names
}

func (g *target) wantNames(t testing.TB, want ...string) {
	t.Helper()
	if got := g.names(t); !slices.Equal(got, want) {
		t.Errorf("the target has %q, want %q", got, want)
	}
}

// hooks are the functions of a testssh.Config, to be set after the server has started.
type hooks struct {
	mu      sync.Mutex
	write   func(path string, offset int64, data []byte) error
	command func(method, path, target string, do func() error) error
}

func (h *hooks) set(change func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	change()
}

// With a wrong password, the queue must learn from the error which connection it is about. To ask
// both would send the password once more.
func TestUploadNamesTheConnectionThatDoesNotOpen(t *testing.T) {
	good := localDisk(t)
	good.write("a", "a")
	_, server := sftpServer(t, testssh.Config{})
	options := server.Options()
	options["pass"] = obscure.MustObscure("not-the-password")
	bad := &target{id: connect(t, "sftp", "/", options)}
	for _, way := range [][2]*target{{good, bad}, {bad, good}} {
		u := queue.Upload{Item: "i", Source: way[0].at("a"), Target: way[1].at("b")}
		_, err := New(runtime).Upload(t.Context(), u, ignore)
		wantCode(t, err, wire.CodeRemoteAuthFailed)
		if known := (*queue.ConnectionError)(nil); !errors.As(err, &known) || known.Connection != bad.id {
			t.Errorf("from %s to %s: %#v does not name %s", way[0].id, way[1].id, err, bad.id)
		}
	}
}

func hookedSFTP(t testing.TB, hasSums bool) (*target, *testssh.Server, *hooks) {
	h := &hooks{}
	to, server := sftpServer(t, testssh.Config{HasSums: hasSums,
		OnWrite: func(path string, offset int64, data []byte) error {
			h.mu.Lock()
			write := h.write
			h.mu.Unlock()
			if write == nil {
				return nil
			}
			return write(path, offset, data)
		},
		OnCommand: func(method, path, target string, do func() error) error {
			h.mu.Lock()
			command := h.command
			h.mu.Unlock()
			if command == nil {
				return do()
			}
			return command(method, path, target, do)
		},
	})
	return to, server, h
}

// A server that stores something else must never be believed, whatever it can compute.
func TestCorruptedOnTheServer(t *testing.T) {
	t.Parallel()
	source := localDisk(t)
	content := text(100_000)
	source.write("a", content)
	corrupt := func(_ string, offset int64, data []byte) error {
		if offset <= 50_000 && 50_000 < offset+int64(len(data)) {
			data[50_000-offset] ^= 1
		}
		return nil
	}
	for _, hasSums := range []bool{false, true} {
		to, _, h := hookedSFTP(t, hasSums)
		h.set(func() { h.write = corrupt })
		// The hasher backend remembers the hash of what it has sent.
		hasher := *to
		hasher.id = connect(t, "hasher", "", map[string]string{"remote": to.id + ":", "hashes": "md5"})
		for name, to := range map[string]*target{"sftp": to, "hasher": &hasher} {
			files := New(runtime)
			u := newUpload(t, files, source.at("a"), to.at("a"))
			_, err := files.Upload(t.Context(), u, ignore)
			if wantCode(t, err, wire.CodeRemoteError); !errors.Is(err, errDiffers) {
				t.Errorf("%s, sums %v: %v", name, hasSums, err)
			}
			to.wantNames(t) // it has cleaned up
		}
		// rclone has a data race if its database is still open when the program ends.
		runtime.Invalidate(hasher.id)
		h.set(func() { h.write = nil })
		copyTo(t, New(runtime), source.at("a"), to.at("a"))
	}
}

func TestCorruptedObject(t *testing.T) {
	t.Parallel()
	source := localDisk(t)
	source.write("a", text(1000))
	var after atomic.Pointer[func(name string)]
	to := s3Bucket(t, nil, func(root string, next http.Handler, w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r)
		if do := after.Load(); r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/a") && do != nil {
			(*do)(filepath.Join(root, "a"))
		}
	})
	files := New(runtime)
	u := newUpload(t, files, source.at("a"), to.at("a"))
	change := func(name string) {
		info, err := os.Stat(name)
		if err == nil {
			err = os.WriteFile(name, []byte(text(1000)), 0o600)
		}
		if err == nil {
			err = os.Chtimes(name, info.ModTime(), info.ModTime()) // or the server forgets the marker
		}
		if err != nil {
			t.Error(err)
		}
	}
	after.Store(&change)
	if _, err := files.Upload(t.Context(), u, ignore); !errors.Is(err, errDiffers) {
		t.Errorf("%v", err)
	}
	to.wantNames(t) // it does not stay under the final name

	// Somebody replaces the file before it is proven.
	replace := func(name string) {
		if err := os.WriteFile(name, []byte("other"), 0o600); err != nil {
			t.Error(err)
		}
	}
	after.Store(&replace)
	if _, err := files.Upload(t.Context(), u, ignore); !errors.Is(err, errDiffers) {
		t.Errorf("%v", err)
	}
	after.Store(nil)
	if err := files.Discard(t.Context(), u); err != nil {
		t.Error(err)
	}
	to.wantFile(t, "a", "other")
}

// The disk of the server is full, or the connection breaks at some point.
func TestInterruptedUpload(t *testing.T) {
	t.Parallel()
	source := localDisk(t)
	content := text(3 << 20)
	source.write("a", content)
	direct, directServer, directHooks := hookedSFTP(t, true)
	behind, behindServer, behindHooks := hookedSFTP(t, true)
	gate := putBehind(t, behind.id)
	full := errors.New("no space left on device")
	for name, test := range map[string]struct {
		fail func() error
		code wire.Code
	}{
		"full disk":          {func() error { return full }, wire.CodeRemoteError},
		"cut off":            {func() error { directServer.DropConnections(); return full }, wire.CodeRemoteUnreachable},
		"cut off on the way": {func() error { gate.DropConnections(); return full }, wire.CodeRemoteUnreachable},
	} {
		to, server, h := direct, directServer, directHooks
		if strings.HasSuffix(name, "on the way") {
			to, server, h = behind, behindServer, behindHooks
		}
		for _, at := range []int64{0, 1 << 20, 3<<20 - 1} {
			files := New(runtime)
			u := newUpload(t, files, source.at("a"), to.at("a"))
			h.set(func() {
				h.write = func(_ string, offset int64, data []byte) error {
					if offset+int64(len(data)) > at {
						return test.fail()
					}
					return nil
				}
			})
			_, err := files.Upload(t.Context(), u, ignore)
			if wire.CodeOf(err) != test.code {
				t.Errorf("%s at %d: %v", name, at, err)
			}
			h.set(func() { h.write = nil })
			to.wantNone(t, "a")
			// Another process, after a crash, knows only the upload.
			files = New(runtime)
			for range 2 {
				retry(t, func() error { return files.Discard(t.Context(), u) })
			}
			to.wantNames(t)
			// And without Discard, the next attempt has the same temporary name.
			server.WriteFile("/"+partial(u), "half")
			r, err := files.Upload(t.Context(), u, ignore)
			if err != nil {
				t.Fatal(err)
			}
			if err := files.Commit(t.Context(), u, r); err != nil {
				t.Fatal(err)
			}
			to.wantFile(t, "a", content)
			server.Remove("/a")
		}
	}
}

// retry repeats a call that may be retried, as the queue does.
func retry(t testing.TB, call func() error) {
	t.Helper()
	for range 20 {
		err := call()
		if err == nil {
			return
		}
		if !wire.CodeOf(err).Retryable() {
			t.Fatal(err)
		}
	}
	t.Fatal("it never works")
}

// A call that has ended for the queue can still be at work. Neither its file nor a second
// attempt may suffer from that.
func TestCancelledUpload(t *testing.T) {
	t.Parallel()
	source := localDisk(t)
	content := text(3 << 20)
	source.write("a", content)
	to, _, h := hookedSFTP(t, false)
	files := New(runtime)
	u := newUpload(t, files, source.at("a"), to.at("a"))

	reached, goOn := make(chan struct{}), make(chan struct{})
	once := sync.OnceFunc(func() { close(reached) })
	h.set(func() {
		h.write = func(_ string, offset int64, _ []byte) error {
			if offset > 1<<20 {
				once()
				<-goOn
			}
			return nil
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	var reports atomic.Int64
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, err := files.Upload(ctx, u, func(queue.Progress) { reports.Add(1) })
		if err == nil {
			t.Error("a cancelled upload has succeeded")
		}
	}()
	<-reached
	cancel()
	<-ended // although the server still hangs
	discarded := make(chan error, 1)
	go func() { discarded <- files.Discard(t.Context(), u) }()
	select {
	case err := <-discarded:
		t.Fatalf("Discard did not wait for the upload: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	short, cancelShort := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancelShort()
	if err := files.Discard(short, u); err == nil {
		t.Error("Discard says that nothing is left, while the server still writes")
	}
	h.set(func() { h.write = nil })
	close(goOn)
	if err := <-discarded; err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	to.wantNames(t)
	givesAllBack(t, files)
	if reports.Load() == 0 {
		t.Error("no progress was reported")
	}
}

// Commit is interrupted, refused, or somebody else is quicker.
func TestCommit(t *testing.T) {
	t.Parallel()
	source := localDisk(t)
	content, other := text(1000), text(1000)
	source.write("a", content)
	to, server, h := hookedSFTP(t, true)
	files := New(runtime)
	uploaded := func(t *testing.T) (queue.Upload, queue.Receipt) {
		t.Helper()
		h.set(func() { h.command = nil })
		for _, name := range to.names(t) {
			if name != "folder" {
				server.Remove("/" + name)
			}
		}
		u := newUpload(t, files, source.at("a"), to.at("a"))
		r, err := files.Upload(t.Context(), u, ignore)
		if err != nil {
			t.Fatal(err)
		}
		return u, r
	}
	onRename := func(fn func(do func() error) error) {
		h.set(func() {
			h.command = func(method, path, target string, do func() error) error {
				if method == "Rename" {
					return fn(do)
				}
				t.Errorf("%s %s %s", method, path, target) // nothing is deleted, or replaced
				return do()
			}
		})
	}

	t.Run("answer lost", func(t *testing.T) {
		u, r := uploaded(t)
		onRename(func(do func() error) error {
			defer server.DropConnections()
			return do()
		})
		retry(t, func() error { return files.Commit(t.Context(), u, r) })
		to.wantNames(t, "a")
		to.wantFile(t, "a", content)
		if err := New(runtime).Commit(t.Context(), u, r); err != nil { // after a crash
			t.Error(err)
		}
	})
	t.Run("question lost", func(t *testing.T) {
		u, r := uploaded(t)
		lost := false
		onRename(func(do func() error) error {
			if !lost {
				lost = true
				server.DropConnections()
				return errors.New("lost")
			}
			return do()
		})
		retry(t, func() error { return files.Commit(t.Context(), u, r) })
		to.wantNames(t, "a")
	})
	t.Run("rename refused", func(t *testing.T) {
		u, r := uploaded(t)
		onRename(func(func() error) error { return errors.New("not supported") })
		wantCode(t, files.Commit(t.Context(), u, r), wire.CodeRemoteError)
		to.wantNames(t, partial(u))
		h.set(func() { h.command = nil })
		if err := files.Discard(t.Context(), u); err != nil {
			t.Fatal(err)
		}
		to.wantNames(t)
	})
	t.Run("name taken before", func(t *testing.T) {
		u, r := uploaded(t)
		onRename(func(do func() error) error { t.Error("renamed"); return do() })
		server.WriteFile("/a", other)
		wantExists(t, files.Commit(t.Context(), u, r))
		to.wantNames(t, "a", partial(u))
		to.wantFile(t, "a", other)
		// The queue chooses another name and goes on with the same data.
		h.set(func() { h.command = nil })
		u.Target.Path = "a (2)"
		if err := files.Commit(t.Context(), u, r); err != nil {
			t.Fatal(err)
		}
		to.wantNames(t, "a", "a (2)")
		to.wantFile(t, "a (2)", content)
	})
	t.Run("name taken in the last moment", func(t *testing.T) {
		u, r := uploaded(t)
		u.Target.Path = "b"
		onRename(func(do func() error) error {
			server.WriteFile("/b", other)
			return do()
		})
		wantExists(t, files.Commit(t.Context(), u, r))
		to.wantFile(t, "b", other)
		to.wantFile(t, partial(u), content)
		server.Remove("/" + partial(u))
	})
	t.Run("copy deleted", func(t *testing.T) {
		u, r := uploaded(t)
		u.Target.Path = "c"
		server.Remove("/" + partial(u))
		wantCode(t, files.Commit(t.Context(), u, r), wire.CodeRemoteError)
		server.WriteFile("/c", other) // it has the right size
		wantExists(t, files.Commit(t.Context(), u, r))
		to.wantFile(t, "c", other)
	})
	t.Run("copy changed", func(t *testing.T) {
		u, r := uploaded(t)
		u.Target.Path = "d"
		server.WriteFile("/"+partial(u), "short")
		wantCode(t, files.Commit(t.Context(), u, r), wire.CodeRemoteError)
		to.wantNone(t, "d")
	})
	t.Run("copy damaged later", func(t *testing.T) {
		for name, later := range map[string]func(u queue.Upload) *Files{
			"new process": func(queue.Upload) *Files { return New(runtime) },
			"long wait": func(u queue.Upload) *Files {
				files.items[u.Item].proven = wallClock().Add(-time.Hour)
				return files
			},
			"clock set back": func(u queue.Upload) *Files {
				files.items[u.Item].proven = wallClock().Add(time.Hour)
				return files
			},
		} {
			u, r := uploaded(t)
			if err := later(u).Commit(t.Context(), u, r); err != nil {
				t.Errorf("%s: %v", name, err)
			}
			to.wantFile(t, "a", content)
			u, r = uploaded(t)
			// The server has lost power before the data was on its disk.
			server.WriteFile("/"+partial(u), strings.Repeat("\x00", len(content)))
			wantCode(t, later(u).Commit(t.Context(), u, r), wire.CodeRemoteError)
			to.wantNames(t, partial(u))
			h.set(func() { h.command = nil })
			if err := files.Discard(t.Context(), u); err != nil {
				t.Error(err)
			}
			to.wantNames(t)
			if files.items[u.Item] != nil {
				t.Errorf("%s: the upload is still remembered", name)
			}
		}
	})
	t.Run("name taken by a folder", func(t *testing.T) {
		u, r := uploaded(t)
		u.Target.Path = "folder"
		server.Mkdir("/" + u.Target.Path)
		wantExists(t, files.Commit(t.Context(), u, r))
		h.set(func() { h.command = nil })
		if _, err := files.Upload(t.Context(), u, ignore); err != queue.ErrExists {
			t.Error(err)
		}
	})
}

// With this option, rclone would make a hard link, and a later change of one file would
// change both.
func TestCopyWithinOneConnection(t *testing.T) {
	t.Parallel()
	to, server, h := hookedSFTP(t, true)
	c, err := connections.Connection(to.id)
	if err != nil {
		t.Fatal(err)
	}
	c.Options["copy_is_hardlink"] = "true"
	to.id = connect(t, "sftp", "/", c.Options)
	h.set(func() {
		h.command = func(method, path, target string, do func() error) error {
			if method == "Link" {
				t.Errorf("%s is a link to %s", target, path)
			}
			return do()
		}
	})
	content := text(1000)
	server.WriteFile("/a", content)
	copyTo(t, New(runtime), to.at("a"), to.at("b"))
	server.WriteFile("/a", text(1000))
	to.wantFile(t, "b", content)
}

// The local disk shows links to nowhere as nothing, and a server for WebDAV is asked by
// rclone to replace what has the name.
func TestNothingIsReplaced(t *testing.T) {
	t.Parallel()
	source := localDisk(t)
	content := text(1000)
	source.write("a", content)
	files := New(runtime)

	disk := localDisk(t)
	link := filepath.Join(disk.root, "a")
	if err := os.Symlink("nowhere", link); err != nil {
		t.Fatal(err)
	}
	u := newUpload(t, files, source.at("a"), disk.at("a"))
	r, err := files.Upload(t.Context(), u, ignore)
	if err != nil {
		t.Fatal(err)
	}
	wantExists(t, files.Commit(t.Context(), u, r))
	if to, err := os.Readlink(link); err != nil || to != "nowhere" {
		t.Errorf("the link is now %q, %v", to, err)
	}
	if err := files.Discard(t.Context(), u); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(disk.root); len(entries) != 1 {
		t.Errorf("%v", entries)
	}

	for _, folder := range []bool{false, true} {
		dav := webDAV(t, func(root string, _ http.ResponseWriter, r *http.Request) bool {
			if r.Method != "MOVE" {
				return false
			}
			name, err := filepath.Join(root, "a"), error(nil)
			if folder {
				if err = os.Mkdir(name, 0o700); err == nil {
					name = filepath.Join(name, "precious")
				}
			}
			if err == nil {
				err = os.WriteFile(name, []byte("other"), 0o600)
			}
			if err != nil {
				t.Error(err)
			}
			return false
		})
		u := newUpload(t, files, source.at("a"), dav.at("a"))
		r, err := files.Upload(t.Context(), u, ignore)
		if err != nil {
			t.Fatal(err)
		}
		wantExists(t, files.Commit(t.Context(), u, r))
		if folder {
			dav.wantFile(t, "a/precious", "other")
		} else {
			dav.wantFile(t, "a", "other")
		}
		dav.wantFile(t, partial(u), content)
	}
}

// The source is another file than the one in the listing, or becomes one.
func TestSourceChanges(t *testing.T) {
	t.Parallel()
	to, _, h := hookedSFTP(t, false)
	files := New(runtime)
	old, changed := text(3<<20), text(3<<20)
	for name, source := range map[string]*target{
		"local": localDisk(t), "webdav": webDAV(t, nil), "s3": s3Bucket(t, nil, nil), "memory": memory(t),
	} {
		later := time.Now().Add(-time.Hour)
		write := func(content string) {
			if source.root == "" {
				source.write(name, content)
				time.Sleep(20 * time.Millisecond) // a time of just now counts as none, and the clock of Windows stands still for some milliseconds
				return
			}
			// Never shorter in between: a server would send less than it has promised, which looks like a lost connection.
			file, err := os.OpenFile(filepath.Join(source.root, name), os.O_WRONLY|os.O_CREATE, 0o600)
			if err != nil {
				t.Error(err)
				return
			}
			_, err = file.WriteString(content)
			if err := errors.Join(err, file.Truncate(int64(len(content))), file.Close()); err != nil {
				t.Error(err)
			}
			later = later.Add(2 * time.Second) // a WebDAV server tells no fractions
			if err := os.Chtimes(filepath.Join(source.root, name), later, later); err != nil {
				t.Error(err)
			}
		}
		try := func(t *testing.T, before, during string) {
			t.Helper()
			write(old)
			u := newUpload(t, files, source.at(name), to.at(name))
			if before != "" {
				write(before)
			}
			change := sync.OnceFunc(func() { write(during) })
			h.set(func() {
				h.write = func(string, int64, []byte) error {
					if during != "" {
						change()
					}
					return nil
				}
			})
			if _, err := files.Upload(t.Context(), u, ignore); !errors.Is(err, errChanged) {
				t.Errorf("got error %v", err)
			}
			to.wantNames(t)
		}
		t.Run(name+" before", func(t *testing.T) {
			try(t, changed+"more", "")
			// A listing of S3 has no times, so there the new version is copied.
			if name != "s3" {
				try(t, changed, "")
			}
		})
		t.Run(name+" during", func(t *testing.T) { try(t, "", changed) })
	}

	source := localDisk(t)
	_, err := files.Upload(t.Context(), queue.Upload{Item: "gone", Source: source.at("gone"), Target: to.at("gone")}, ignore)
	wantCode(t, err, wire.CodePathNotFound)
	source.write("folder/a", "a")
	_, err = files.Upload(t.Context(), queue.Upload{Item: "folder", Source: source.at("folder"), Target: to.at("folder")}, ignore)
	wantCode(t, err, wire.CodeRemoteError)
}

// The source gets another size after half of it was read. A reader that says that this is
// the end makes an object store keep what it has under the final name.
func TestSourceGetsAnotherSize(t *testing.T) {
	t.Parallel()
	const size = 200_000
	for what, changed := range map[string]string{"shorter": text(size * 3 / 4), "longer": text(size * 5 / 4)} {
		disk, _ := sftpServer(t, testssh.Config{})
		for name, to := range map[string]*target{"sftp": disk, "memory": memory(t), "s3": s3Bucket(t, nil, nil), "local": localDisk(t)} {
			t.Run(what+" to "+name, func(t *testing.T) {
				var server *testssh.Server
				change := sync.OnceFunc(func() { server.WriteFile("/a", changed) })
				from, server := sftpServer(t, testssh.Config{OnRead: func(_ string, offset int64) error {
					if offset >= size/2 {
						change()
					}
					return nil
				}})
				server.WriteFile("/a", text(size))
				files := New(runtime)
				if err := files.MakeFolder(t.Context(), to.at("")); err != nil { // the bucket
					t.Fatal(err)
				}
				u := newUpload(t, files, from.at("a"), to.at(what))
				if _, err := files.Upload(t.Context(), u, ignore); !errors.Is(err, errChanged) {
					t.Errorf("%v", err)
				}
				if err := files.Discard(t.Context(), u); err != nil {
					t.Error(err)
				}
				to.wantNames(t)
				copyTo(t, files, from.at("a"), to.at(what))
				to.wantFile(t, what, changed)
			})
		}
	}
}

// A WebDAV server can lock a new file for a moment, or be busy. That must not cost an attempt. rclone sends
// a MOVE only once, see keepTarget, so Commit sends it again, after a look.
func TestCommitOnABusyServer(t *testing.T) {
	t.Parallel()
	source := localDisk(t)
	source.write("a", "A")
	const always = 100
	for status, want := range map[int]struct{ bad, moves int32 }{
		http.StatusLocked: {1, 2}, http.StatusTooManyRequests: {1, 2}, http.StatusInternalServerError: {2, 3},
		http.StatusServiceUnavailable: {always, mostRenames}, http.StatusForbidden: {always, 1}, 0: {1, 2},
	} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			t.Parallel()
			var moves atomic.Int32
			to := webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool {
				if r.Method != "MOVE" || moves.Add(1) > want.bad {
					return false
				}
				if status == 0 {
					panic(http.ErrAbortHandler)
				}
				w.WriteHeader(status)
				return true
			})
			files := New(runtime)
			u := newUpload(t, files, source.at("a"), to.at("a"))
			r, err := files.Upload(t.Context(), u, ignore)
			if err != nil {
				t.Fatal(err)
			}
			err = files.Commit(t.Context(), u, r)
			if n := moves.Load(); n != want.moves {
				t.Errorf("%d requests were sent, want %d", n, want.moves)
			}
			if want.bad != always {
				if err != nil {
					t.Error(err)
				}
				wantTree(t, to.root, map[string]string{"a": "A"})
				return
			}
			if err == nil {
				t.Error("it has its name although the server has refused that")
			}
			wantTree(t, to.root, map[string]string{partial(u): "A"}) // the next call can go on
		})
	}
}

// Between two requests, the server has done the first one after all, or somebody else has the name.
func TestCommitLooksBeforeItSendsAgain(t *testing.T) {
	t.Parallel()
	source := localDisk(t)
	source.write("a", "A")
	for name, content := range map[string]string{"done": "A", "taken": "other"} {
		var moves atomic.Int32
		to := webDAV(t, func(root string, w http.ResponseWriter, r *http.Request) bool {
			if r.Method != "MOVE" {
				return false
			}
			moves.Add(1)
			if name == "done" {
				serve(root, r)
			} else if err := os.WriteFile(filepath.Join(root, "a"), []byte(content), 0o600); err != nil {
				t.Error(err)
			}
			w.WriteHeader(http.StatusGatewayTimeout)
			return true
		})
		files := New(runtime)
		u := newUpload(t, files, source.at("a"), to.at("a"))
		r, err := files.Upload(t.Context(), u, ignore)
		if err != nil {
			t.Fatal(err)
		}
		if err := files.Commit(t.Context(), u, r); name == "done" && err != nil || name == "taken" && err != queue.ErrExists {
			t.Errorf("%s: %v", name, err)
		}
		if n := moves.Load(); n != 1 {
			t.Errorf("%s: %d requests were sent", name, n)
		}
		to.wantFile(t, "a", content)
	}
}

// Another program makes a file right before the rename. That no look can show, so the
// system itself has to refuse.
func TestRenameOnDiskReplacesNothing(t *testing.T) {
	t.Parallel()
	disk := localDisk(t)
	if err := runtime.Use(t.Context(), []string{disk.id}, func(ctx context.Context, b []*rcl.Backend) error {
		for i := range 3000 {
			from, to := "fb-i1.partial", fmt.Sprintf("a%d", i)
			disk.write(from, "copy")
			o, err := lookAt(ctx, b[0], from)
			if err != nil {
				return err
			}
			made := make(chan bool)
			go func() {
				f, err := os.OpenFile(filepath.Join(disk.root, to), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
				if err == nil {
					_, err = f.WriteString("other")
					err = errors.Join(err, f.Close())
				}
				made <- err == nil
			}()
			time.Sleep(time.Duration(i%50) * time.Microsecond) // they meet at another point each time
			err = rename(ctx, b[0], o, from, to)
			if <-made {
				if err != queue.ErrExists {
					return fmt.Errorf("round %d: got error %v, want ErrExists", i, err)
				}
				disk.wantFile(t, to, "other")
			} else if err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Error(err)
	}
}

// A server refuses to delete a temporary file, or does nothing, and rclone says that it is gone. Then the
// queue would forget a file that stays there for ever.
func TestDiscardLooksWhetherItIsGone(t *testing.T) {
	t.Parallel()
	var other atomic.Int32 // requests to the other address
	answers := func(status int) *target {
		return webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool {
			switch {
			case r.URL.Path == "/other":
				other.Add(1)
				return true
			case r.Method != "DELETE":
				return false
			}
			w.Header().Set("Location", "/other")
			w.WriteHeader(status)
			return true
		})
	}
	files := New(runtime)
	source := localDisk(t)
	source.write("a", "A")
	for name, to := range map[string]*target{
		"ftp": ftpServer(t, ftpConfig{keeps: true}), "204": answers(http.StatusNoContent), "207": answers(http.StatusMultiStatus),
		"302": answers(http.StatusFound), "307": answers(http.StatusTemporaryRedirect),
	} {
		u := newUpload(t, files, source.at("a"), to.at("a"))
		if _, err := files.Upload(t.Context(), u, ignore); err != nil {
			t.Fatal(err)
		}
		err := files.Discard(t.Context(), u)
		if wire.CodeOf(err) != wire.CodeRemoteError || !strings.Contains(err.Error(), "fb-"+u.Item+".partial") {
			t.Errorf("%s: got error %v, but the file is still there", name, err)
		}
	}
	if other.Load() != 0 {
		t.Errorf("%d requests went to the other address", other.Load())
	}
}

// A program saves a file in a store under the name of a copy that is taken back, right before the request that deletes it. That file stays: in a bucket
// without versions, nobody could bring it back.
func TestDiscardLeavesWhatSomebodyHasJustSaved(t *testing.T) {
	t.Parallel()
	source := localDisk(t)
	source.write("a", text(1000))
	to, server := objectStore(t, nil)
	var deletions atomic.Int32
	server.FailAtOnce(func(r s3test.Request) s3test.Fault { // the last bytes of the file come only after other requests
		switch r.Operation {
		case "PutObject":
			sent, err := io.ReadAll(r.HTTP.Body) // or the change could come while the file is still being read, and then nothing gets there
			if err != nil {
				t.Error(err)
			}
			r.HTTP.Body = io.NopCloser(bytes.NewReader(sent))
			source.write("a", text(2000)) // so the copy is outdated before it is there
		case "DeleteObject", "DeleteObjects":
			deletions.Add(1)
			server.Put("a", "somebody else's")
		}
		return s3test.None
	})
	files := New(runtime)
	u := newUpload(t, files, source.at("a"), to.at("a"))
	if _, err := files.Upload(t.Context(), u, ignore); !errors.Is(err, errChanged) {
		t.Errorf("%v", err)
	}
	if err := files.Discard(t.Context(), u); err != nil {
		t.Error(err)
	}
	if n := deletions.Load(); n != 1 {
		t.Errorf("%d requests to delete the copy, want 1", n)
	}
	to.wantFile(t, "a", "somebody else's")
}
