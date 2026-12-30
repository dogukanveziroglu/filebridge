package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/config/obscure"
	"golang.org/x/net/webdav"
)

// davServer does what the sources of a real server say about links and about DELETE. The rest is done by the
// server of Go. Apache is mod_dav_fs, repos.c, mod_dir.c and request.c. Nextcloud is
// lib/private/Files/Storage/Local.php and apps/files_trashbin/lib/Storage.php.
type davServer struct {
	*target
	t    testing.TB
	kind string
	// base has everything that a test may delete: what the server shows is in base/served, and what links
	// lead to in base/outside.
	base string
	// version is that of a Nextcloud. mounts are the things there that it has from somebody else.
	version string
	mounts  map[string]string
	// isOther makes another module of Apache serve the folder, while that for the disk is only loaded.
	isOther bool
	// hook can answer a request itself. do lets the server do what it was asked for.
	hook func(w http.ResponseWriter, r *http.Request, do http.HandlerFunc) (isAnswered bool)

	// isClosed makes it lose every request.
	isClosed atomic.Bool

	mu      sync.Mutex
	changes []string // all requests that can change something
}

const (
	davOperation = "2026-12-23_140322_k3v9"
	davTrash     = "docs/.filebridge-trash/" + davOperation
	davPrefix    = "/remote.php/dav" // where a Nextcloud has it
	// checks is a header that the test server gives to a request that asks whose a file is.
	checks = "X-Checks"
)

func newDAVServer(t testing.TB, serve func(s *davServer, w http.ResponseWriter, r *http.Request)) *davServer {
	t.Helper()
	s := &davServer{t: t, base: t.TempDir(), version: "34.0.0.12"}
	for _, name := range []string{"served/" + davTrash, "outside/sub"} {
		folder(t, s.base, name)
	}
	root := filepath.Join(s.base, "served")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { s.answer(serve, w, r) }))
	t.Cleanup(server.Close)
	s.target = onDisk(t, connect(t, "webdav", "", map[string]string{"url": server.URL + davPrefix, "vendor": "other"}), root)
	s.write("docs/keep", "K")
	for name, text := range map[string]string{"precious": "P", "sub/deep": "D"} {
		if err := os.WriteFile(filepath.Join(s.base, "outside", name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func (s *davServer) answer(serve func(s *davServer, w http.ResponseWriter, r *http.Request), w http.ResponseWriter, r *http.Request) {
	if s.isClosed.Load() {
		panic(http.ErrAbortHandler)
	}
	switch r.Method {
	case "OPTIONS", "GET", "HEAD":
	case "PROPFIND":
		question, _ := io.ReadAll(r.Body)
		if r.Body = http.NoBody; strings.Contains(string(question), "mount-type") {
			r.Header.Set(checks, "yes")
		}
	default:
		s.mu.Lock()
		s.changes = append(s.changes, r.Method+" "+strings.TrimPrefix(r.URL.Path, davPrefix+"/"))
		s.mu.Unlock()
	}
	do := func(w http.ResponseWriter, r *http.Request) { serve(s, w, r) }
	if s.hook == nil || !s.hook(w, r, do) {
		do(w, r)
	}
}

// everyDAV runs a test with each kind of server on which files can be deleted for good.
func everyDAV(t *testing.T, test func(t *testing.T, s *davServer)) {
	for name, serve := range map[string]func(s *davServer, w http.ResponseWriter, r *http.Request){"apache": serveApache, "nextcloud": serveNextcloud} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newDAVServer(t, serve)
			s.kind = name
			test(t, s)
		})
	}
}

// take does something to a file that a server was asked to delete. It fails the test if that is anything but a file
// in the folder of the operation, or outside of the folders of the test.
func (s *davServer) take(path string, how func(path string) error) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return err // also if two requests have come at the same time
	}
	above, aboveErr := filepath.EvalSymlinks(filepath.Dir(path))
	trash, trashErr := filepath.EvalSymlinks(filepath.Join(s.root, davTrash))
	base, baseErr := filepath.EvalSymlinks(s.base)
	if err := errors.Join(err, aboveErr, trashErr, baseErr); err != nil || info.IsDir() || above != trash ||
		!strings.HasPrefix(above, base+string(filepath.Separator)) {
		s.t.Errorf("%s would be deleted: %v", path, err)
		panic(http.ErrAbortHandler)
	}
	return how(path)
}

func (s *davServer) onDisk(r *http.Request) string {
	return filepath.Join(s.root, filepath.FromSlash(strings.TrimPrefix(r.URL.Path, davPrefix)))
}

// serveGo is the server of Go, which shows what links lead to.
func serveGo(s *davServer, w http.ResponseWriter, r *http.Request) {
	handler := &webdav.Handler{Prefix: davPrefix, FileSystem: webdav.Dir(s.root), LockSystem: webdav.NewMemLS()}
	handler.ServeHTTP(w, r)
}

const davApacheMark = "<http://apache.org/dav/propset/fs/1>"

func serveApache(s *davServer, w http.ResponseWriter, r *http.Request) {
	path := s.onDisk(r)
	info, err := os.Stat(path) // it follows the link that an address names
	_, linkErr := os.Lstat(path)
	switch {
	case r.Method == "OPTIONS":
		w.Header().Add("DAV", "1,2")
		w.Header().Add("DAV", davApacheMark)
	case err != nil && linkErr == nil:
		w.WriteHeader(http.StatusForbidden) // a link that leads nowhere
	case err == nil && info.IsDir() && !strings.HasSuffix(r.URL.Path, "/"):
		w.Header().Set("Location", "http://"+r.Host+r.URL.EscapedPath()+"/")
		w.WriteHeader(http.StatusMovedPermanently)
	case r.Header.Get(checks) != "" && err == nil:
		text := ""
		if !info.IsDir() && !s.isOther {
			text = `<executable xmlns="http://apache.org/dav/props/">F</executable>`
		}
		answerCheck(w, r, info, text)
	case r.Method == "DELETE" && err != nil:
		w.WriteHeader(http.StatusNotFound)
	case r.Method == "DELETE":
		if s.take(path, os.Remove) != nil {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		handler := &webdav.Handler{Prefix: davPrefix, FileSystem: withoutLinks{webdav.Dir(s.root)}, LockSystem: webdav.NewMemLS()}
		handler.ServeHTTP(w, r)
	}
}

// withoutLinks leaves links out of the lists of folders.
type withoutLinks struct{ webdav.Dir }

func (d withoutLinks) OpenFile(ctx context.Context, name string, flag int, perm os.FileMode) (webdav.File, error) {
	f, err := d.Dir.OpenFile(ctx, name, flag, perm)
	if err != nil {
		return nil, err
	}
	return fileWithoutLinks{f}, nil
}

type fileWithoutLinks struct{ webdav.File }

func (f fileWithoutLinks) Readdir(count int) ([]fs.FileInfo, error) {
	entries, err := f.File.Readdir(count)
	return slices.DeleteFunc(entries, func(e fs.FileInfo) bool { return e.Mode()&fs.ModeSymlink != 0 }), err
}

func serveNextcloud(s *davServer, w http.ResponseWriter, r *http.Request) {
	path := s.onDisk(r)
	info, err := os.Stat(path)
	switch {
	case r.URL.Path == "/status.php":
		_, _ = fmt.Fprintf(w, `{"installed":true,"version":%q}`, s.version)
	case r.Method == "OPTIONS":
		w.Header().Set("DAV", "1, 3, extended-mkcol, nextcloud-checksum-update")
	case r.Header.Get(checks) != "" && err == nil:
		answerCheck(w, r, info, `<mount-type xmlns="http://nextcloud.org/ns">`+s.mounts[filepath.Base(path)]+`</mount-type>`)
	case r.Method == "DELETE" && err != nil:
		w.WriteHeader(http.StatusNotFound)
	case r.Method == "DELETE":
		how := os.Remove
		if strings.HasPrefix(s.version, "28.") || r.Header.Get("X-NC-Skip-Trashbin") != "true" {
			folder(s.t, s.base, "trash-of-nextcloud")
			how = func(path string) error {
				return os.Rename(path, filepath.Join(s.base, "trash-of-nextcloud", filepath.Base(path)))
			}
		}
		if s.take(path, how) != nil {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		serveGo(s, w, r)
	}
}

func answerCheck(w http.ResponseWriter, r *http.Request, info fs.FileInfo, prop string) {
	if info.IsDir() {
		prop += "<d:resourcetype><d:collection/></d:resourcetype>"
	} else {
		prop += fmt.Sprintf("<d:resourcetype/><d:getcontentlength>%d</d:getcontentlength>", info.Size())
	}
	prop += "<d:getlastmodified>" + info.ModTime().UTC().Format(http.TimeFormat) + "</d:getlastmodified>"
	w.WriteHeader(http.StatusMultiStatus)
	_, _ = fmt.Fprintf(w, `<d:multistatus xmlns:d="DAV:"><d:response><d:href>%s</d:href><d:propstat><d:prop>%s</d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`, r.URL.EscapedPath(), prop)
}

// erased is what an Erase has said.
type erased struct {
	err    error
	ended  map[string]error
	partly map[string]bool
	gone   int64
}

// thing describes what is in the trash, as the list of the trash would.
func (s *davServer) thing(name string) queue.Erased {
	s.t.Helper()
	t := queue.Erased{ID: "e1", Name: name, Kind: wire.Folder}
	info, err := os.Stat(filepath.Join(s.root, davTrash, name))
	if err == nil && !info.IsDir() {
		size, mtime := info.Size(), info.ModTime()
		t.Kind, t.Size, t.MTime = wire.File, &size, &mtime
	}
	return t
}

func (s *davServer) things(names ...string) (things []queue.Erased) {
	s.t.Helper()
	for _, name := range names {
		things = append(things, s.thing(name))
	}
	return things
}

// longStarted returns files of an engine that a server has answered so long ago that nobody waits for a request of the one
// before it.
func longStarted(to *target) *Files {
	files := New(runtime)
	files.heard[to.id] = time.Now().Add(-goesOnFor)
	return files
}

// forget makes it five minutes since a request to delete a file has got no answer.
func (s *davServer) forget(files *Files, name string) {
	files.items[idOfName(s.id, davTrash)].lost[name] = time.Now().Add(-goesOnFor)
}

// erase calls Erase. Whatever goes wrong in it, only what belongs to the test can be deleted, see take.
func (s *davServer) erase(ctx context.Context, files *Files, ask bool, things ...queue.Erased) erased {
	s.t.Helper()
	var mu sync.Mutex
	got, before := erased{ended: map[string]error{}, partly: map[string]bool{}}, inFolder(filepath.Join(s.root, davTrash))
	err := files.Erase(ctx, queue.Erase{Folder: s.at(davTrash), Operation: davOperation, Things: things, Ask: ask}, queue.Erasing{
		Gone: func(things int64) {
			mu.Lock()
			defer mu.Unlock()
			got.gone = things
		},
		Ended: func(name string, partly bool, err error) {
			mu.Lock()
			defer mu.Unlock()
			if _, isTwice := got.ended[name]; isTwice {
				s.t.Errorf("%s has ended twice", name)
			}
			if got.ended[name], got.partly[name] = err, partly; err != nil {
				return
			}
			if _, err := os.Lstat(filepath.Join(s.root, davTrash, name)); err == nil {
				s.t.Errorf("%s is there, and the engine says that it is gone", name)
			}
		},
	})
	mu.Lock()
	defer mu.Unlock()
	takeUntouched(s.t, filepath.Join(s.root, davTrash), before, got.ended, err)
	return erased{err, maps.Clone(got.ended), maps.Clone(got.partly), got.gone}
}

func (s *davServer) sent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.changes)
}

// wantSent fails unless exactly the deletions of these files were sent, and nothing else that changes something.
func (s *davServer) wantSent(names ...string) {
	s.t.Helper()
	var want []string
	for _, name := range names {
		want = append(want, "DELETE "+davTrash+"/"+name)
	}
	if got := s.sent(); !slices.Equal(got, want) {
		s.t.Errorf("sent %q, want %q", got, want)
	}
}

// wantGone fails unless exactly these things are said to be gone, and nothing else is said.
func (e erased) wantGone(t testing.TB, names ...string) {
	t.Helper()
	if e.err != nil {
		t.Errorf("error: %v", e.err)
	}
	if got := slices.Sorted(maps.Keys(e.ended)); !slices.Equal(got, slices.Sorted(slices.Values(names))) {
		t.Errorf("%q have ended, want %q", got, names)
	}
	for name, err := range e.ended {
		if err != nil || e.partly[name] {
			t.Errorf("%s: %v, partly %v", name, err, e.partly[name])
		}
	}
}

// wantStays fails unless a thing is said to be there as a whole, with this code and these words.
func (e erased) wantStays(t testing.TB, name string, code wire.Code, words string) {
	t.Helper()
	if err := e.ended[name]; e.err != nil || e.partly[name] || err == nil || wire.CodeOf(err) != code || !strings.Contains(err.Error(), words) {
		t.Errorf("%s: %v, partly %v, want %s and %q; error of the call: %v", name, err, e.partly[name], code, words, e.err)
	}
}

// without returns a tree without some paths and what is below them.
func without(all map[string]string, paths ...string) map[string]string {
	all = maps.Clone(all)
	maps.DeleteFunc(all, func(name, _ string) bool {
		return slices.ContainsFunc(paths, func(path string) bool { return name == path || strings.HasPrefix(name, path+"/") })
	})
	return all
}

func served(names ...string) (paths []string) {
	for _, name := range names {
		paths = append(paths, "served/"+davTrash+"/"+name)
	}
	return paths
}

func TestEraseOnWebDAV(t *testing.T) {
	needsDiskOfUnix(t)
	t.Parallel()
	everyDAV(t, func(t *testing.T, s *davServer) {
		names := []string{"a.txt", "ü & 100% ?#.txt", "fb-e1.partial", " %2F;+"}
		for _, name := range append(names, "not chosen") {
			s.write(davTrash+"/"+name, name)
		}
		before, things, files := tree(t, s.base), s.things(names...), longStarted(s.target)
		got := s.erase(t.Context(), files, false, things...)
		got.wantGone(t, names...)
		if got.gone != int64(len(names)) {
			t.Errorf("%d things are gone", got.gone)
		}
		s.wantSent(names...)
		wantTree(t, s.base, without(before, served(names...)...))
		// Again, as after a crash before the result was written down.
		got = s.erase(t.Context(), files, false, things...)
		got.wantGone(t, names...)
		if got.gone != 0 {
			t.Errorf("%d things are gone since the call has begun", got.gone)
		}
		s.erase(t.Context(), files, true, things...).wantGone(t, names...)
		s.wantSent(names...)
	})
}

// A folder can be a link, or have one or another disk in it, and the server would empty what is there.
func TestEraseKeepsFoldersOnWebDAV(t *testing.T) {
	t.Parallel()
	everyDAV(t, func(t *testing.T, s *davServer) {
		s.write(davTrash+"/photos/sub/1.jpg", "1")
		folder(t, s.root, davTrash+"/empty")
		link(t, s.root, davTrash+"/photos/link", filepath.Join(s.base, "outside"))
		s.write(davTrash+"/file", "F")
		before := tree(t, s.base)
		got := s.erase(t.Context(), New(runtime), false, s.things("photos", "empty", "file")...)
		for _, name := range []string{"photos", "empty"} {
			got.wantStays(t, name, wire.CodeCannotErase, "another disk")
			got.wantStays(t, name, wire.CodeCannotErase, `Delete it on the server itself, in "`+davTrash+`"`)
		}
		if len(got.ended) != 3 || got.ended["file"] != nil || got.gone != 1 {
			t.Errorf("%+v", got)
		}
		s.wantSent("file")
		wantTree(t, s.base, without(before, served("file")...))
		// None of them is gone, and nobody has to wait: also the engine before a crash has not asked for a folder.
		s.erase(t.Context(), New(runtime), true, s.things("photos", "empty")...).wantGone(t)
	})
}

func TestEraseLinksOnWebDAV(t *testing.T) {
	t.Parallel()
	everyDAV(t, func(t *testing.T, s *davServer) {
		s.write("docs/v1/a", "A")
		for name, to := range map[string]string{"folder": s.base + "/outside", "file": s.base + "/outside/precious", "current": "v1"} {
			link(t, s.root, davTrash+"/"+name, to)
		}
		s.write(davTrash+"/other", "O")
		before, things := tree(t, s.base), s.things("folder", "file", "current", "other")
		s.erase(t.Context(), longStarted(s.target), true, things...).wantGone(t) // none of them
		got := s.erase(t.Context(), longStarted(s.target), false, things...)
		if len(got.ended) != 4 || got.ended["other"] != nil {
			t.Errorf("%+v", got)
		}
		if s.kind == "nextcloud" {
			// It takes away the link to the file. The list shows the other one as a folder.
			got.wantStays(t, "folder", wire.CodeCannotErase, "symbolic link")
			got.wantStays(t, "current", wire.CodePathNotFound, "leads nowhere")
			if got.ended["file"] != nil {
				t.Errorf("%+v", got)
			}
			s.wantSent("file", "other")
			wantTree(t, s.base, without(before, served("file", "other")...))
			return
		}
		for _, name := range []string{"folder", "file", "current"} { // "current" leads nowhere from the trash
			got.wantStays(t, name, wire.CodeCannotErase, "symbolic link")
		}
		s.wantSent("other")
		wantTree(t, s.base, without(before, served("other")...))
	})
}

// Nobody may ask for one of the things, because it is a link to a folder that is closed now. The others are
// reported all the same.
func TestEraseBesideAClosedLinkOnWebDAV(t *testing.T) {
	t.Parallel()
	everyDAV(t, func(t *testing.T, s *davServer) {
		s.write(davTrash+"/a", "A")
		s.write(davTrash+"/b", "B")
		s.hook = func(w http.ResponseWriter, r *http.Request, _ http.HandlerFunc) bool {
			isClosed := strings.Contains(r.URL.Path, "/closed")
			if isClosed {
				w.WriteHeader(http.StatusForbidden)
			}
			return isClosed
		}
		things := s.things("closed", "a", "b")
		got := s.erase(t.Context(), longStarted(s.target), false, things...)
		got.wantStays(t, "closed", wire.CodeCannotErase, "symbolic link")
		if len(got.ended) != 3 || got.ended["a"] != nil || got.ended["b"] != nil {
			t.Errorf("%+v", got)
		}
		s.erase(t.Context(), longStarted(s.target), true, things...).wantGone(t, "a", "b")
	})
}

// Nobody can tell from outside what these servers do with links.
func TestEraseOnUnknownWebDAV(t *testing.T) {
	t.Parallel()
	header := func(name, value string) func(w http.ResponseWriter, r *http.Request, do http.HandlerFunc) bool {
		return func(w http.ResponseWriter, r *http.Request, do http.HandlerFunc) bool {
			w.Header().Set(name, value)
			do(w, r)
			return true
		}
	}
	refuse := func(status int) func(w http.ResponseWriter, r *http.Request, do http.HandlerFunc) bool {
		return func(w http.ResponseWriter, r *http.Request, _ http.HandlerFunc) bool {
			if r.Method == "OPTIONS" {
				w.WriteHeader(status)
			}
			return r.Method == "OPTIONS"
		}
	}
	for name, test := range map[string]struct {
		serve   func(s *davServer, w http.ResponseWriter, r *http.Request)
		hook    func(w http.ResponseWriter, r *http.Request, do http.HandlerFunc) bool
		version string
	}{
		"go":                {serve: serveGo},
		"rclone":            {serve: serveGo, hook: header("Server", "rclone/v1.76.1")},
		"sabre":             {serve: serveGo, hook: header("X-Sabre-Version", "4.6.0")},
		"refuses OPTIONS":   {serve: serveGo, hook: refuse(http.StatusMethodNotAllowed)},
		"redirects OPTIONS": {serve: serveGo, hook: refuse(http.StatusFound)},
		// It would only put the file into its own trash, and say nothing about it.
		"nextcloud 28": {serve: serveNextcloud, version: "28.0.14.1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newDAVServer(t, test.serve)
			s.hook, s.version = test.hook, test.version
			s.write(davTrash+"/a", "A")
			s.write(davTrash+"/folder/b", "B")
			link(t, s.root, davTrash+"/dead", "nowhere")
			before, things := tree(t, s.base), append(s.things("a", "folder"), queue.Erased{ID: "e1", Name: "dead", Kind: wire.File})
			got := s.erase(t.Context(), longStarted(s.target), false, things...)
			wantCode(t, got.err, wire.CodeCannotErase)
			if len(got.ended) != 0 {
				t.Errorf("%+v", got)
			}
			// No request was ever sent, also not by the engine before this one. So nobody waits for its end, and what the
			// server does not show does not count as gone.
			for _, files := range []*Files{longStarted(s.target), New(runtime)} {
				s.erase(t.Context(), files, true, things...).wantGone(t)
				s.erase(t.Context(), files, true).wantGone(t)
			}
			s.wantSent()
			wantTree(t, s.base, before)
		})
	}
	// This says nothing about the server.
	s := newDAVServer(t, serveApache)
	s.hook = refuse(http.StatusServiceUnavailable)
	s.write(davTrash+"/a", "A")
	wantCode(t, s.erase(t.Context(), New(runtime), false, s.thing("a")).err, wire.CodeRemoteUnreachable)
}

// The server is known, but does not say of these files that they are on its own disk.
func TestEraseWhatIsElsewhereOnWebDAV(t *testing.T) {
	t.Parallel()
	everyDAV(t, func(t *testing.T, s *davServer) {
		s.isOther = true
		s.mounts = map[string]string{"shared": "shared", "external": "external"}
		names := []string{"shared", "external"}
		for _, name := range append(names, "own") {
			s.write(davTrash+"/"+name, name)
		}
		before := tree(t, s.base)
		got := s.erase(t.Context(), New(runtime), false, s.things("shared", "external", "own")...)
		if s.kind == "nextcloud" {
			s.wantSent("own")
			before = without(before, served("own")...)
		} else {
			s.wantSent()
			names = append(names, "own")
		}
		for _, name := range names {
			got.wantStays(t, name, wire.CodeCannotErase, "own disk")
		}
		if len(got.ended) != 3 {
			t.Errorf("%+v", got)
		}
		wantTree(t, s.base, before)
	})
}

// Another account that may write into the folder has put a link in the place of the trash. There is a file
// with the name of a deleted one where it leads to.
func TestEraseThroughALinkOnApache(t *testing.T) {
	t.Parallel()
	for _, name := range []string{davTrash, "docs/.filebridge-trash"} {
		s := newDAVServer(t, serveApache)
		victim := filepath.Join(s.base, "outside/of/somebody")
		folder(t, victim, davOperation)
		for _, path := range []string{"a", davOperation + "/a"} {
			if err := os.WriteFile(filepath.Join(victim, path), []byte("A"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Rename(filepath.Join(s.root, name), filepath.Join(s.base, "aside")); err != nil {
			t.Fatal(err)
		}
		link(t, s.root, name, victim)
		before := tree(t, s.base)
		got := s.erase(t.Context(), New(runtime), false, s.thing("a"))
		wantCode(t, got.err, wire.CodeChanged)
		if len(got.ended) != 0 {
			t.Errorf("%+v", got)
		}
		s.wantSent()
		wantTree(t, s.base, before)
	}
}

// The same, but only after the first deletion.
func TestEraseThroughANewLinkOnApache(t *testing.T) {
	t.Parallel()
	s := newDAVServer(t, serveApache)
	s.write(davTrash+"/a", "A")
	s.write(davTrash+"/b", "B")
	victim := filepath.Join(s.base, "outside/of/somebody")
	folder(t, victim, davOperation)
	mine := filepath.Join(victim, davOperation, "b")
	if err := os.WriteFile(mine, []byte("B"), 0o600); err != nil {
		t.Fatal(err)
	}
	a, b := s.thing("a"), s.thing("b")
	b.MTime = nil
	s.hook = func(w http.ResponseWriter, r *http.Request, do http.HandlerFunc) bool {
		if r.Method != "DELETE" {
			return false
		}
		// The engine looks again, because the answer is lost.
		do(nowhereToWrite{}, r)
		trash := filepath.Join(s.root, "docs/.filebridge-trash")
		if err := errors.Join(os.Rename(trash, filepath.Join(s.base, "aside")), os.Symlink(victim, trash)); err != nil {
			t.Error(err)
		}
		panic(http.ErrAbortHandler)
	}
	got := s.erase(t.Context(), New(runtime), false, a, b)
	if got.err == nil || wire.CodeOf(got.err) == wire.CodeChanged || len(got.ended) != 0 {
		t.Errorf("%+v", got)
	}
	s.wantSent("a")
	if text, err := os.ReadFile(mine); err != nil || string(text) != "B" {
		t.Errorf("%q, %v", text, err)
	}
}

func TestEraseOnlyTheThingsOnWebDAV(t *testing.T) {
	t.Parallel()
	everyDAV(t, func(t *testing.T, s *davServer) {
		for _, name := range []string{"size", "time", "was a folder", "folder/x", "right"} {
			s.write(davTrash+"/"+name, "text")
		}
		size, earlier := int64(5), time.Now().Add(-time.Hour)
		other, older, file, dir := s.thing("size"), s.thing("time"), s.thing("was a folder"), s.thing("folder")
		other.Size, older.MTime, file.Kind, dir.Kind = &size, &earlier, wire.Folder, wire.File
		before := tree(t, s.base)
		got := s.erase(t.Context(), New(runtime), false, other, older, file, dir, s.thing("right"))
		if len(got.ended) != 5 || got.ended["right"] != nil {
			t.Errorf("%+v", got)
		}
		for _, thing := range []queue.Erased{other, older, file, dir} {
			got.wantStays(t, thing.Name, wire.CodeChanged, "something else")
		}
		wantTree(t, s.base, without(before, served("right")...))
	})
}

// Somebody exchanges a file while the one before it is deleted. The list is older than that.
func TestEraseOnlyTheThingsAtTheLastMomentOnWebDAV(t *testing.T) {
	t.Parallel()
	exchange := map[string]func(s *davServer, path string) error{ // Apache says nothing about a folder without a slash
		"another size": func(s *davServer, _ string) error { s.write(davTrash+"/b", "another text"); return nil },
		"another time": func(_ *davServer, path string) error {
			return os.Chtimes(path, time.Time{}, time.Now().Add(-time.Hour))
		},
		"without a time": func(_ *davServer, path string) error { return os.Chtimes(path, time.Time{}, time.Unix(0, 0)) },
		"a folder":       func(_ *davServer, path string) error { return errors.Join(os.Remove(path), os.Mkdir(path, 0o700)) },
	}
	for what, change := range exchange {
		everyDAV(t, func(t *testing.T, s *davServer) {
			s.write(davTrash+"/a", "A")
			s.write(davTrash+"/b", "B")
			b := s.thing("b")
			s.hook = func(w http.ResponseWriter, r *http.Request, do http.HandlerFunc) bool {
				if r.Method != "DELETE" {
					return false
				}
				do(w, r)
				if err := change(s, filepath.Join(s.root, davTrash, "b")); err != nil {
					t.Error(err)
				}
				return true
			}
			got := s.erase(t.Context(), New(runtime), false, s.thing("a"), b)
			if err, hasEnded := got.ended["a"]; !hasEnded || err != nil {
				t.Errorf("%s: %+v", what, got)
			}
			if err := got.ended["b"]; err == nil || got.partly["b"] || wire.CodeOf(err) != wire.CodeChanged && what != "a folder" {
				t.Errorf("%s: %+v", what, got)
			}
			s.wantSent("a")
		})
	}
}

// A name that leads to another folder would delete something else.
func TestEraseOnlyInTheFolderOnWebDAV(t *testing.T) {
	t.Parallel()
	everyDAV(t, func(t *testing.T, s *davServer) {
		s.write(davTrash+"/a", "A")
		s.write(davTrash+"/sub/a", "A")
		before := tree(t, s.base)
		for _, name := range []string{"sub/a", "../a", "../../keep", "..", ".", "", "sub/"} {
			got := s.erase(t.Context(), New(runtime), false, s.thing("a"), queue.Erased{ID: "e1", Name: name, Kind: wire.File})
			if got.err == nil || len(got.ended) != 0 {
				t.Errorf("%q: %+v", name, got)
			}
		}
		s.wantSent()
		wantTree(t, s.base, before)
	})
}

func TestEraseWithoutTheFolderOnWebDAV(t *testing.T) {
	t.Parallel()
	everyDAV(t, func(t *testing.T, s *davServer) {
		files := New(runtime)
		thing := queue.Erased{ID: "e1", Name: "a", Kind: wire.File}
		s.erase(t.Context(), files, false, thing).wantGone(t, "a") // only the thing is missing
		if err := os.Remove(filepath.Join(s.root, davTrash)); err != nil {
			t.Fatal(err)
		}
		for _, ask := range []bool{false, true} {
			got := s.erase(t.Context(), files, ask, thing)
			wantCode(t, got.err, wire.CodePathNotFound)
			if len(got.ended) != 0 {
				t.Errorf("ask %v: %+v", ask, got)
			}
		}
	})
}

// takeDisk makes the disk with the folder go away before a request is answered.
func (s *davServer) takeDisk(isIt func(r *http.Request) bool) {
	s.hook = func(_ http.ResponseWriter, r *http.Request, _ http.HandlerFunc) bool {
		if isIt(r) {
			if err := os.Rename(filepath.Join(s.root, "docs"), filepath.Join(s.base, "disk")); err != nil {
				s.t.Error(err)
			}
			folder(s.t, s.root, "docs")
		}
		return false
	}
}

// The disk goes away after a deletion. Everything seems to be gone then, but this error does not say that
// nothing has happened.
func TestEraseWhenTheDiskGoesOnWebDAV(t *testing.T) {
	t.Parallel()
	isLast := map[string]func(r *http.Request) bool{
		"before the look": func(r *http.Request) bool { return r.Method == "DELETE" && strings.HasSuffix(r.URL.Path, "/b") },
		// The look is over, and does not show c. That is the moment in which the engine asks for it.
		"after the look": func(r *http.Request) bool { return r.Method == "PROPFIND" && strings.HasSuffix(r.URL.Path, "/c") },
	}
	for when, isIt := range isLast {
		everyDAV(t, func(t *testing.T, s *davServer) {
			s.write(davTrash+"/a", "A")
			s.write(davTrash+"/b", "B")
			s.takeDisk(isIt)
			got := s.erase(t.Context(), New(runtime), false, s.thing("a"), s.thing("b"), queue.Erased{ID: "e1", Name: "c", Kind: wire.File})
			wantCode(t, got.err, wire.CodeRemoteError)
			if len(got.ended) != 0 {
				t.Errorf("%s: %+v", when, got)
			}
		})
	}
}

// The list does not show a thing. While the engine asks for it by its name, the disk goes away.
func TestEraseAsksForTheFolderLastOnWebDAV(t *testing.T) {
	t.Parallel()
	everyDAV(t, func(t *testing.T, s *davServer) {
		s.write(davTrash+"/a", "A")
		s.takeDisk(func(r *http.Request) bool { return r.Method == "PROPFIND" && strings.HasSuffix(r.URL.Path, "/b") })
		got := s.erase(t.Context(), New(runtime), true, queue.Erased{ID: "e1", Name: "b", Kind: wire.File})
		wantCode(t, got.err, wire.CodePathNotFound)
		if len(got.ended) != 0 {
			t.Errorf("%+v", got)
		}
	})
}

// The server gives an error status for an entry of the folder, which can be any of the things, or lists two
// with the same name.
func TestEraseWithAStrangeListOnWebDAV(t *testing.T) {
	t.Parallel()
	everyDAV(t, func(t *testing.T, s *davServer) {
		s.write(davTrash+"/a", "A")
		entry := func(address, status string) string {
			return `<response><href>` + address + `</href><propstat><prop><resourcetype/></prop><status>HTTP/1.1 ` + status + `</status></propstat></response>`
		}
		list := func(second string) {
			s.hook = func(w http.ResponseWriter, r *http.Request, _ http.HandlerFunc) bool {
				path := r.URL.EscapedPath()
				if r.Method != "PROPFIND" || r.Header.Get("Depth") != "1" || !strings.HasSuffix(path, davOperation+"/") {
					return false
				}
				w.WriteHeader(http.StatusMultiStatus)
				_, _ = io.WriteString(w, `<multistatus xmlns="DAV:">`+entry(path, "200 OK")+entry(path+"a", "200 OK")+entry(path+"a", second)+`</multistatus>`)
				return true
			}
		}
		list("403 Forbidden")
		got := s.erase(t.Context(), New(runtime), false, s.thing("a"))
		if got.err == nil || !strings.Contains(got.err.Error(), "403 Forbidden") || len(got.ended) != 0 {
			t.Errorf("with a gap: %+v", got)
		}
		list("200 OK")
		s.erase(t.Context(), New(runtime), false, s.thing("a")).wantStays(t, "a", wire.CodeCannotErase, "twice")
		s.wantSent()
		s.wantFile(t, davTrash+"/a", "A")
	})
}

// What a server answers to a request without doing it. Only a look decides whether a file is gone, and the
// others go all the same.
func TestEraseRefusedOnWebDAV(t *testing.T) {
	t.Parallel()
	everyDAV(t, func(t *testing.T, s *davServer) {
		var status atomic.Int32
		s.hook = func(w http.ResponseWriter, r *http.Request, _ http.HandlerFunc) bool {
			if r.Method != "DELETE" || !strings.HasSuffix(r.URL.Path, "/file") {
				return false
			}
			w.WriteHeader(int(status.Load()))
			_, _ = io.WriteString(w, `<error xmlns="DAV:"><message>the reason</message></error>`)
			return true
		}
		for _, want := range []int{200, 204, 207, 301, 302, 403, 404, 409, 423, 500, 501, 507} {
			s.write(davTrash+"/file", "F")
			s.write(davTrash+"/last", "L")
			status.Store(int32(want))
			got := s.erase(t.Context(), longStarted(s.target), false, s.things("file", "last")...)
			if got.err != nil || len(got.ended) != 2 || got.ended["last"] != nil || got.gone != 1 {
				t.Fatalf("%d: %+v", want, got)
			}
			words := "the reason"
			if want == 200 || want == 204 {
				words = "still shows it"
			}
			if err := got.ended["file"]; err == nil || !strings.Contains(err.Error(), words) {
				t.Errorf("%d: %v", want, err)
			}
			if hasRefused := slices.Contains([]int{301, 302, 403, 404, 409, 423, 501}, want); got.partly["file"] == hasRefused {
				t.Errorf("%d: partly %v", want, got.partly["file"])
			}
			if want == 403 {
				wantCode(t, got.ended["file"], wire.CodeRemoteDenied)
			}
			s.wantFile(t, davTrash+"/file", "F")
		}
	})
}

// The file is gone, but somebody has put another one there before the engine looks. It must not look as if the old
// one could be put back.
func TestEraseWithANewFileInTheSamePlaceOnWebDAV(t *testing.T) {
	t.Parallel()
	everyDAV(t, func(t *testing.T, s *davServer) {
		s.write(davTrash+"/a", "A")
		s.hook = func(w http.ResponseWriter, r *http.Request, do http.HandlerFunc) bool {
			if r.Method != "DELETE" {
				return false
			}
			do(w, r)
			s.write(davTrash+"/a", "another")
			return true
		}
		if got := s.erase(t.Context(), New(runtime), false, s.thing("a")); got.err != nil || got.ended["a"] == nil || !got.partly["a"] || got.gone != 0 {
			t.Errorf("%+v", got)
		}
	})
}

// After these answers no other request would fare better, and nothing is said about any thing.
func TestEraseStopsOnWebDAV(t *testing.T) {
	t.Parallel()
	for status, code := range map[int]wire.Code{
		401: wire.CodeRemoteAuthFailed, 429: wire.CodeRemoteUnreachable, 503: wire.CodeRemoteUnreachable,
		502: wire.CodeRemoteTimeout, 504: wire.CodeRemoteTimeout, 505: wire.CodeRemoteTimeout, 524: wire.CodeRemoteTimeout,
	} {
		for _, method := range []string{"DELETE", "PROPFIND"} {
			if status == 505 && method == "PROPFIND" {
				continue // that only says something about this file
			}
			everyDAV(t, func(t *testing.T, s *davServer) {
				s.write(davTrash+"/a", "A")
				s.write(davTrash+"/b", "B")
				s.hook = func(w http.ResponseWriter, r *http.Request, _ http.HandlerFunc) bool {
					isIt := r.Method == method && strings.HasSuffix(r.URL.Path, "/a")
					if isIt {
						w.WriteHeader(status)
					}
					return isIt
				}
				got := s.erase(t.Context(), New(runtime), false, s.thing("a"), s.thing("b"))
				wantCode(t, got.err, code)
				if len(got.ended) != 0 {
					t.Errorf("%d: %+v", status, got)
				}
				if method == "DELETE" {
					s.wantSent("a")
				} else {
					s.wantSent()
				}
				s.wantFile(t, davTrash+"/a", "A")
				s.wantFile(t, davTrash+"/b", "B")
			})
		}
	}
}

// A gateway answers like that although the server behind it has deleted the file. Then only a look says what has become of it: it is gone, and the
// call goes on.
func TestEraseThatIsDoneInSpiteOfAnErrorOnWebDAV(t *testing.T) {
	t.Parallel()
	for _, status := range []int{429, 500, 502, 503, 504} {
		everyDAV(t, func(t *testing.T, s *davServer) {
			s.write(davTrash+"/a", "A")
			s.write(davTrash+"/b", "B")
			s.hook = func(w http.ResponseWriter, r *http.Request, do http.HandlerFunc) bool {
				if r.Method == "DELETE" {
					do(nowhereToWrite{}, r)
					w.WriteHeader(status)
				}
				return r.Method == "DELETE"
			}
			s.erase(t.Context(), New(runtime), false, s.things("a", "b")...).wantGone(t, "a", "b")
			// Without a look, nothing is said about the one that was asked for, and the other one was not touched.
			s.write(davTrash+"/a", "A")
			s.write(davTrash+"/b", "B")
			things, hook := s.things("a", "b"), s.hook
			s.hook = func(w http.ResponseWriter, r *http.Request, do http.HandlerFunc) bool {
				hasDone := hook(w, r, do)
				if hasDone {
					s.isClosed.Store(true)
				}
				return hasDone
			}
			got := s.erase(t.Context(), New(runtime), false, things...)
			s.isClosed.Store(false)
			if said := slices.Collect(maps.Keys(got.partly)); !queue.WasInterrupted(t.Context(), got.err) || !slices.Equal(said, []string{"b"}) || got.partly["b"] {
				t.Errorf("%d: %+v", status, got) // see takeUntouched
			}
		})
	}
}

// The text of a server can repeat the login or be a whole page, and the queue writes these errors to its
// database.
func TestEraseHidesSecretsOnWebDAV(t *testing.T) {
	t.Parallel()
	everyDAV(t, func(t *testing.T, s *davServer) {
		const secret = "dav-pass-7Q"
		old, _ := connections.Connection(s.id)
		options := maps.Clone(old.Options)
		options["user"], options["pass"] = "u", obscure.MustObscure(secret)
		s.id = connect(t, "webdav", "", options)
		s.write(davTrash+"/a", "A")
		s.hook = func(w http.ResponseWriter, r *http.Request, _ http.HandlerFunc) bool {
			if r.Method == "DELETE" {
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, "<html>You are u with "+secret+"<br>"+strings.Repeat("x", 300_000))
			}
			return r.Method == "DELETE"
		}
		err := s.erase(t.Context(), New(runtime), false, s.thing("a")).ended["a"]
		if err == nil || strings.Contains(err.Error(), secret) || len(err.Error()) > 3000 || !strings.Contains(err.Error(), "You are") {
			t.Errorf("%.300v", err)
		}
	})
}

// An answer gets lost. What the engine says about that depends on what has become of this one file.
func TestEraseAfterALostAnswerOnWebDAV(t *testing.T) {
	t.Parallel()
	everyDAV(t, func(t *testing.T, s *davServer) {
		var isLost, isDone atomic.Bool
		s.hook = func(w http.ResponseWriter, r *http.Request, do http.HandlerFunc) bool {
			switch {
			case r.Method != "DELETE":
				return false
			case isDone.Load():
				do(nowhereToWrite{}, r)
			case !isLost.Load():
				w.WriteHeader(http.StatusForbidden)
				return true
			}
			// The look that comes after it fails too.
			s.isClosed.Store(true)
			panic(http.ErrAbortHandler)
		}
		lose := func(files *Files) {
			t.Helper()
			wantCode(t, s.erase(t.Context(), files, false, s.things("a", "b")...).err, wire.CodeRemoteUnreachable)
			s.isClosed.Store(false)
		}
		s.write(davTrash+"/a", "A")
		s.write(davTrash+"/b", "B")
		files := longStarted(s.target)
		isLost.Store(true)
		lose(files)
		if got := s.erase(t.Context(), files, true, s.things("a", "b")...); !errors.Is(got.err, queue.ErrAtWork) || len(got.ended) != 0 {
			t.Errorf("the server can still be at it: %+v", got)
		}
		s.erase(t.Context(), files, true, s.thing("b")).wantGone(t) // nobody has asked for that one

		// The next call is refused. That says nothing about the first request, so a has no end yet.
		isLost.Store(false)
		got := s.erase(t.Context(), files, false, s.things("a", "b")...)
		if _, hasEnded := got.ended["a"]; !errors.Is(got.err, queue.ErrAtWork) || hasEnded || wire.CodeOf(got.ended["b"]) != wire.CodeRemoteDenied {
			t.Errorf("%+v", got)
		}
		s.forget(files, "a")
		s.erase(t.Context(), files, true, s.things("a", "b")...).wantGone(t)
		if got := s.erase(t.Context(), files, false, s.things("a", "b")...); got.err != nil || len(got.ended) != 2 {
			t.Errorf("%+v", got)
		}

		// The server has done it. So no request is open, and the rest can go on at once.
		isDone.Store(true)
		a := s.thing("a")
		lose(files)
		s.erase(t.Context(), files, true, a, s.thing("b")).wantGone(t, "a")
	})
}

// Somebody empties the trash, and cancels that. If this engine has sent all requests, and each has got its answer, nothing is at
// work, also if the engine or the connection is new. What is left can be put back at once.
func TestEraseCancelledOnWebDAV(t *testing.T) {
	t.Parallel()
	everyDAV(t, func(t *testing.T, s *davServer) {
		s.write(davTrash+"/a", "A")
		s.write(davTrash+"/b", "B")
		files, things := New(runtime), s.things("a", "b")
		ctx, cancel := context.WithCancel(t.Context())
		s.hook = func(w http.ResponseWriter, r *http.Request, do http.HandlerFunc) bool {
			if r.Method == "DELETE" {
				cancel()
			}
			return false
		}
		if got := s.erase(ctx, files, false, things...); got.err == nil {
			t.Error("it has not ended early")
		}
		s.hook = nil
		s.wantSent("a")
		s.erase(t.Context(), files, true, things...).wantGone(t, "a")
		givesAllBack(t, files)

		// The next engine cannot know what was sent. One that has asked goes on without a guess.
		files = New(runtime)
		if got := s.erase(t.Context(), files, true, things[1]); !errors.Is(got.err, queue.ErrAtWork) {
			t.Errorf("%+v", got)
		}
		s.hook = func(w http.ResponseWriter, r *http.Request, _ http.HandlerFunc) bool {
			if r.Method == "DELETE" {
				w.WriteHeader(http.StatusLocked)
			}
			return r.Method == "DELETE"
		}
		if got := s.erase(t.Context(), files, false, things[1]); !errors.Is(got.err, queue.ErrAtWork) {
			t.Errorf("%+v", got)
		}
		s.erase(t.Context(), New(runtime), false, things[1]).wantStays(t, "b", wire.CodeRemoteError, "423 Locked")
	})
}

// A request that has never reached the server means nothing.
func TestEraseWhenTheServerGoesOnWebDAV(t *testing.T) {
	t.Parallel()
	everyDAV(t, func(t *testing.T, s *davServer) {
		s.write(davTrash+"/a", "A")
		files := longStarted(s.target)
		var front *httptest.Server
		front = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Connection", "close")
			s.answer(map[string]func(*davServer, http.ResponseWriter, *http.Request){"apache": serveApache, "nextcloud": serveNextcloud}[s.kind], w, r)
			if r.Header.Get(checks) != "" { // the last question before the deletion
				_ = front.Listener.Close()
			}
		}))
		defer front.Close()
		s.id = connect(t, "webdav", "", map[string]string{"url": front.URL + davPrefix, "vendor": "other"})
		wantCode(t, s.erase(t.Context(), files, false, s.thing("a")).err, wire.CodeRemoteUnreachable)
		if last := files.items[idOfName(s.id, davTrash)]; last != nil && last.late.isOpen() {
			t.Errorf("the engine waits for a request that nobody has got: %+v", last)
		}
		s.wantSent()
		s.wantFile(t, davTrash+"/a", "A")
	})
}

// interruptions are what can happen to a request on its way. Each does what it stands for and returns true.
var interruptions = map[string]func(w http.ResponseWriter, r *http.Request, do http.HandlerFunc, stop func()){
	"lost request": func(http.ResponseWriter, *http.Request, http.HandlerFunc, func()) { panic(http.ErrAbortHandler) },
	"lost answer": func(_ http.ResponseWriter, r *http.Request, do http.HandlerFunc, _ func()) {
		do(nowhereToWrite{}, r)
		panic(http.ErrAbortHandler)
	},
	"gateway without the server": func(w http.ResponseWriter, _ *http.Request, _ http.HandlerFunc, _ func()) {
		w.WriteHeader(http.StatusBadGateway)
	},
	"gateway that gives up": func(w http.ResponseWriter, r *http.Request, do http.HandlerFunc, _ func()) {
		do(nowhereToWrite{}, r)
		w.WriteHeader(http.StatusGatewayTimeout)
	},
	"stop before": func(w http.ResponseWriter, r *http.Request, do http.HandlerFunc, stop func()) {
		stop()
		do(w, r)
	},
	"stop, and nothing done": func(_ http.ResponseWriter, _ *http.Request, _ http.HandlerFunc, stop func()) {
		stop()
		panic(http.ErrAbortHandler)
	},
}

// Whatever happens to any of the requests, also to a question, the next calls go on, also those of an engine that
// has started again. In the end every file that was chosen is gone, and nothing else.
func TestEraseInterruptedOnWebDAV(t *testing.T) {
	t.Parallel()
	for name, interrupt := range interruptions {
		for _, isCrash := range []bool{false, true} {
			everyDAV(t, func(t *testing.T, s *davServer) {
				for at, isOver := int32(1), false; !isOver; at++ {
					for _, name := range []string{"a", "b", "not chosen"} {
						s.write(davTrash+"/"+name, name)
					}
					things, before := s.things("a", "b"), tree(t, s.base)
					ctx, stop := context.WithCancel(t.Context())
					var number atomic.Int32
					s.hook = func(w http.ResponseWriter, r *http.Request, do http.HandlerFunc) bool {
						if number.Add(1) != at {
							return false
						}
						interrupt(w, r, do, stop)
						return true
					}
					files := New(runtime)
					for calls := 1; len(things) > 0; calls++ {
						got := s.erase(ctx, files, false, things...)
						for thing, err := range got.ended {
							if err != nil {
								t.Errorf("%s at %d: %s: %v", name, at, thing, err)
							}
						}
						things = slices.DeleteFunc(things, func(t queue.Erased) bool { _, hasEnded := got.ended[t.Name]; return hasEnded })
						if got.err == nil != (len(things) == 0) || calls > 9 {
							t.Fatalf("%s at %d, call %d: %+v", name, at, calls, got)
						}
						ctx = t.Context()
						if isCrash {
							files = New(runtime)
						}
					}
					wantTree(t, s.base, without(before, served("a", "b")...))
					isOver = number.Load() < at
					stop()
				}
			})
		}
	}
}

// atWork makes a server that deletes a file only after release. isAnswered says whether it answers then, or a
// gateway has long given up. Meanwhile the file is locked.
func (s *davServer) atWork(t *testing.T, isAnswered bool) (deletes *atomic.Int32, release func()) {
	t.Helper()
	deletes, wait := &atomic.Int32{}, make(chan bool)
	var server sync.WaitGroup
	release = sync.OnceFunc(func() { close(wait) })
	s.hook = func(w http.ResponseWriter, r *http.Request, do http.HandlerFunc) bool {
		switch {
		case r.Method != "DELETE":
			return false
		case deletes.Add(1) > 1:
			select {
			case <-wait:
				return false
			default:
			}
			w.WriteHeader(http.StatusLocked)
			return true
		case isAnswered:
			<-wait
			do(w, r)
			return true
		}
		r = r.Clone(context.WithoutCancel(r.Context()))
		server.Go(func() {
			<-wait
			do(nowhereToWrite{}, r)
		})
		w.WriteHeader(http.StatusGatewayTimeout)
		return true
	}
	t.Cleanup(func() {
		release()
		server.Wait()
	})
	return deletes, release
}

// until returns a context that ends as soon as ok does not object any more.
func until(t *testing.T, ok func() bool) context.Context {
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		for ctx.Err() == nil && !ok() {
			time.Sleep(time.Millisecond)
		}
		cancel()
	}()
	return ctx
}

// The answer to a deletion can take longer than a call. It goes on, the next calls wait for it, and nobody
// sends it again.
func TestEraseOutlivesItsCallOnWebDAV(t *testing.T) {
	t.Parallel()
	everyDAV(t, func(t *testing.T, s *davServer) {
		s.write(davTrash+"/first", "X")
		s.write(davTrash+"/second", "Y")
		deletes, release := s.atWork(t, true)
		files, things := longStarted(s.target), s.things("first", "second")
		waiting := func() int {
			files.mu.Lock()
			defer files.mu.Unlock()
			return files.items[idOfName(s.id, davTrash)].calls - 1
		}
		isSent := until(t, func() bool { return deletes.Load() > 0 })
		if got := s.erase(isSent, files, false, things...); got.err == nil || errors.Is(got.err, queue.ErrAtWork) || len(got.ended) != 0 {
			t.Errorf("%+v", got)
		}
		for _, ask := range []bool{true, false} {
			// The call before this one leaves a moment after it has ended for its caller.
			eventually(t, "nobody waits any more", func() bool { return waiting() == 0 })
			if got := s.erase(until(t, func() bool { return waiting() > 0 }), files, ask, things...); !errors.Is(got.err, queue.ErrAtWork) || wire.CodeOf(got.err) != wire.CodeRemoteTimeout || len(got.ended) != 0 {
				t.Errorf("ask %v: %+v", ask, got)
			}
		}
		release()
		s.erase(t.Context(), files, true, things...).wantGone(t, "first") // the second one was not sent any more
		s.wantSent("first")
		s.erase(t.Context(), files, false, things[1]).wantGone(t, "second")
	})
}

// A gateway answers for a server that goes on. For some time nobody says that the deletion is over, and that the
// file is locked says only that the server is at it.
func TestEraseBehindASlowGateway(t *testing.T) {
	t.Parallel()
	everyDAV(t, func(t *testing.T, s *davServer) {
		s.write(davTrash+"/a", "A")
		s.write(davTrash+"/b", "B")
		_, release := s.atWork(t, false)
		files, things := longStarted(s.target), s.things("a", "b")
		if got := s.erase(t.Context(), files, false, things...); wire.CodeOf(got.err) != wire.CodeRemoteTimeout || errors.Is(got.err, queue.ErrAtWork) || len(got.ended) != 0 {
			t.Errorf("at once: %+v", got)
		}
		for what, files := range map[string]*Files{"later": files, "after a crash": New(runtime)} {
			for _, ask := range []bool{true, false, true} {
				if got := s.erase(t.Context(), files, ask, things...); !errors.Is(got.err, queue.ErrAtWork) || len(got.ended) != 0 {
					t.Errorf("%s, ask %v: %+v", what, ask, got)
				}
			}
			// Without things, it is only about the server.
			if got := s.erase(t.Context(), files, true); !errors.Is(got.err, queue.ErrAtWork) {
				t.Errorf("%s, without things: %v", what, got.err)
			}
		}

		// After five minutes, somebody else must have locked it.
		s.forget(files, "a")
		s.erase(t.Context(), files, true, things...).wantGone(t) // none of them
		s.erase(t.Context(), files, true).wantGone(t)
		got := s.erase(t.Context(), files, false, things[0])
		got.wantStays(t, "a", wire.CodeRemoteError, "423 Locked")

		release()
		eventually(t, "the server deletes the file", func() bool { _, isThere := s.read(davTrash + "/a"); return !isThere })
		s.erase(t.Context(), New(runtime), false, things...).wantGone(t, "a", "b")
		s.erase(t.Context(), New(runtime), true).wantGone(t) // nothing is there that a request could be about
	})
}

// goesOn makes a server that is behind a gateway which gives up at once. It deletes the files only after release.
func (s *davServer) goesOn(t *testing.T) (release func()) {
	t.Helper()
	wait := make(chan struct{})
	var server sync.WaitGroup
	s.hook = func(w http.ResponseWriter, r *http.Request, do http.HandlerFunc) bool {
		if r.Method != "DELETE" {
			return false
		}
		r = r.Clone(context.WithoutCancel(r.Context()))
		server.Go(func() {
			<-wait
			do(nowhereToWrite{}, r)
		})
		w.WriteHeader(http.StatusGatewayTimeout)
		return true
	}
	release = sync.OnceFunc(func() {
		close(wait)
		server.Wait()
	})
	t.Cleanup(release)
	return release
}

// The server can still be at work on each request without an answer, and not only on the last one. The engine before
// this one can have sent the first of them.
func TestEraseAfterTwoLostAnswersOnWebDAV(t *testing.T) {
	t.Parallel()
	for _, isCrash := range []bool{false, true} {
		everyDAV(t, func(t *testing.T, s *davServer) {
			for _, name := range []string{"a", "b", "c"} {
				s.write(davTrash+"/"+name, name)
			}
			release := s.goesOn(t)
			files, a, b := longStarted(s.target), s.thing("a"), s.thing("b")
			wantCode(t, s.erase(t.Context(), files, false, a).err, wire.CodeRemoteTimeout)
			if isCrash {
				files = New(runtime)
				if got := s.erase(t.Context(), files, true, a); !errors.Is(got.err, queue.ErrAtWork) { // which comes first, see queue.Erase
					t.Errorf("the first question after a crash: %+v", got)
				}
			}
			wantCode(t, s.erase(t.Context(), files, false, b).err, wire.CodeRemoteTimeout)
			for _, things := range [][]queue.Erased{{a}, {b}, nil} {
				if got := s.erase(t.Context(), files, true, things...); !errors.Is(got.err, queue.ErrAtWork) || len(got.ended) != 0 {
					t.Errorf("after a crash %v: a question about %d things: %+v", isCrash, len(things), got)
				}
			}
			if !isCrash {
				s.erase(t.Context(), files, true, s.thing("c")).wantGone(t) // nobody has asked for that one
			}
			release()
			s.erase(t.Context(), files, true, a, b).wantGone(t, "a", "b")
		})
	}
}

// The engine knows of a request without an answer, and gets another refusal instead of what it wants to know. That says
// nothing about the request.
func TestEraseAfterALostAnswerAndARefusalOnWebDAV(t *testing.T) {
	t.Parallel()
	for what, isIt := range map[string]func(r *http.Request) bool{
		"what it is": func(r *http.Request) bool { return r.Method == "OPTIONS" || r.URL.Path == "/status.php" },
		"the list":   func(r *http.Request) bool { return r.Method == "PROPFIND" && r.Header.Get("Depth") == "1" },
		"the file":   func(r *http.Request) bool { return r.Header.Get(checks) != "" },
		"the second": func(r *http.Request) bool { return r.Method == "DELETE" },
	} {
		everyDAV(t, func(t *testing.T, s *davServer) {
			s.write(davTrash+"/a", "A")
			s.write(davTrash+"/b", "B")
			release := s.goesOn(t)
			files, a, b := longStarted(s.target), s.thing("a"), s.thing("b")
			wantCode(t, s.erase(t.Context(), files, false, a).err, wire.CodeRemoteTimeout)
			var status atomic.Int32
			s.hook = func(w http.ResponseWriter, r *http.Request, _ http.HandlerFunc) bool {
				isRefused := status.Load() != 0 && isIt(r)
				if isRefused {
					w.WriteHeader(int(status.Load()))
				}
				return isRefused
			}
			for _, refusal := range []int{403, 404} {
				status.Store(int32(refusal))
				for _, ask := range []bool{true, false} {
					got := s.erase(t.Context(), files, ask, a)
					if !errors.Is(got.err, queue.ErrAtWork) || len(got.ended) != 0 {
						t.Errorf("%s, %d, ask %v: %+v", what, refusal, ask, got)
					}
				}
				if got := s.erase(t.Context(), files, true); !errors.Is(got.err, queue.ErrAtWork) {
					t.Errorf("%s, %d, without things: %v", what, refusal, got.err)
				}
				if got := s.erase(t.Context(), files, false, b); errors.Is(got.err, queue.ErrAtWork) {
					t.Errorf("%s, %d, for another file: %v", what, refusal, got.err)
				}
			}
			// This one has to reach the user, or the engine would send a wrong password again and again.
			if status.Store(401); what != "the file" {
				wantCode(t, s.erase(t.Context(), files, false, a).err, wire.CodeRemoteAuthFailed)
			}
			status.Store(0)
			release()
			s.erase(t.Context(), files, true, a).wantGone(t, "a")
		})
	}
}

// Apache refuses to delete a file, and somebody puts a link in its place, which it does not list. So the list
// says nothing about the name.
func TestEraseWhenAFileBecomesALinkOnApache(t *testing.T) {
	t.Parallel()
	s := newDAVServer(t, serveApache)
	s.write(davTrash+"/a", "A")
	s.hook = func(w http.ResponseWriter, r *http.Request, _ http.HandlerFunc) bool {
		if r.Method != "DELETE" {
			return false
		}
		if err := os.Remove(filepath.Join(s.root, davTrash, "a")); err != nil {
			t.Error(err)
		}
		link(t, s.root, davTrash+"/a", "nowhere")
		w.WriteHeader(http.StatusForbidden)
		return true
	}
	s.erase(t.Context(), longStarted(s.target), false, s.thing("a")).wantStays(t, "a", wire.CodeCannotErase, "symbolic link")
}

// Between two looks at the folder there are many deletions, and each look sees all of them.
func TestEraseManyOnWebDAV(t *testing.T) {
	t.Parallel()
	everyDAV(t, func(t *testing.T, s *davServer) {
		var things []queue.Erased
		var names []string
		for i := range 2*looksAfter + 1 {
			name := fmt.Sprintf("%04d", i)
			s.write(davTrash+"/"+name, "X")
			things, names = append(things, queue.Erased{ID: "e" + name, Name: name, Kind: wire.File}), append(names, name)
		}
		var looks atomic.Int32
		s.hook = func(_ http.ResponseWriter, r *http.Request, _ http.HandlerFunc) bool {
			if r.Method == "PROPFIND" && strings.HasSuffix(r.URL.Path, davOperation+"/") && r.Header.Get("Depth") == "1" {
				looks.Add(1)
			}
			return false
		}
		got := s.erase(t.Context(), New(runtime), false, things...)
		got.wantGone(t, names...)
		if n := looks.Load(); n != 4 || got.gone != int64(len(names)) {
			t.Errorf("%d looks, %d things", n, got.gone)
		}
	})
}

// A server that lets nobody see the folder any more has answered too. So the wait for a lost request has an end, and then the
// user hears of the refusal.
func TestEraseStopsWaitingForAServerThatRefuses(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
		everyDAV(t, func(t *testing.T, s *davServer) {
			s.write(davTrash+"/a", "A")
			var isRefused atomic.Bool
			s.hook = func(w http.ResponseWriter, r *http.Request, _ http.HandlerFunc) bool {
				switch {
				case r.Method == "DELETE":
					isRefused.Store(true)
					w.WriteHeader(http.StatusGatewayTimeout)
				case isRefused.Load() && r.Method == "PROPFIND":
					w.WriteHeader(status)
				default:
					return false
				}
				return true
			}
			files, a := longStarted(s.target), s.thing("a")
			wantCode(t, s.erase(t.Context(), files, false, a).err, wire.CodeRemoteTimeout)
			if got := s.erase(t.Context(), files, true, a); !errors.Is(got.err, queue.ErrAtWork) {
				t.Errorf("%d: %+v", status, got)
			}
			if since := files.items[idOfName(s.id, davTrash)].lost["a"]; since.IsZero() {
				t.Errorf("%d: the wait has not begun", status)
			}
			s.forget(files, "a")
			if got := s.erase(t.Context(), files, true, a); got.err == nil || errors.Is(got.err, queue.ErrAtWork) {
				t.Errorf("%d: %+v", status, got)
			}
		})
	}
}
