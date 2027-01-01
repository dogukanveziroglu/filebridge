package rcl

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/memory"
	"github.com/rclone/rclone/backend/webdav"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/accounting"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/fs/object"
	"github.com/rclone/rclone/lib/encoder"
)

// The backends below are opened directly and not through the registry, because the
// guard of a Runtime from another test may still be installed there.

// listingContext returns a context as Do makes it: with its own statistics group and
// no default time for folders.
func listingContext(t *testing.T) context.Context {
	ctx, ci := fs.AddConfig(t.Context())
	ci.DefaultTime = fs.Time{}
	return accounting.WithStatsGroup(ctx, t.Name())
}

func open(t *testing.T, ctx context.Context, newFs newFsFunc, root string, options configmap.Simple) fs.Fs {
	t.Helper()
	if options == nil {
		options = configmap.Simple{}
	}
	f, err := newFs(ctx, "test", root, options)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func write(t *testing.T, root string, files ...string) {
	t.Helper()
	for _, name := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if strings.HasSuffix(name, "/") {
			if err := os.MkdirAll(path, 0o700); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.WriteFile(path, []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func names(l wire.Listing) []string {
	list := []string{}
	for _, e := range l.Entries {
		list = append(list, e.Name)
	}
	return list
}

func TestCheckPath(t *testing.T) {
	for _, path := range []string{"", "a", "a/b", "...", "a/..b", "a//b", "a/", " ", "Türkçe", "a\xffb", "a:b,c", "a／b", "‛．‛．", "．．．", "a．．", `a\b`} {
		if err := CheckPath(path); err != nil {
			t.Errorf("CheckPath(%q): %v", path, err)
		}
	}
	for _, path := range []string{"/", "/a", ".", "..", "a/..", "../a", "a/./b", "a\x00b", "．．", "a/．．", "．/a", "..／a", "a／..", "a／..／b", `..\other`, `a\..\b`} {
		if err := CheckPath(path); err == nil {
			t.Errorf("CheckPath(%q) accepts it", path)
		} else {
			wantCode(t, err, wire.CodeBadRequest)
		}
	}
}

func TestListLocalFolder(t *testing.T) {
	ctx, root := listingContext(t), t.TempDir()
	odd := "a, b: c.txt"
	if runtime.GOOS == "windows" { // where the colon would make a hidden part of a file
		odd = "a, b; c.txt"
	}
	write(t, root, "sub/", "sub/b.txt", "sub/"+odd, "sub/deep/")
	modified := time.Date(2020, 2, 3, 4, 5, 6, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(root, "sub", "b.txt"), modified, modified); err != nil {
		t.Fatal(err)
	}
	f := open(t, ctx, local.NewFs, root, nil)

	l, err := listFolder(ctx, f, "sub")
	if err != nil {
		t.Fatal(err)
	}
	if !l.Complete || len(l.Warnings) != 0 || l.Warnings == nil || l.Next != nil {
		t.Errorf("complete %v, warnings %q, next %v", l.Complete, l.Warnings, l.Next)
	}
	if got, want := names(l), []string{odd, "b.txt", "deep"}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	file, folder := l.Entries[1], l.Entries[2]
	if file.Kind != wire.File || file.Path != "sub/b.txt" || file.PathB64 != "" || file.Size == nil || *file.Size != 4 {
		t.Errorf("file: %+v", file)
	}
	if file.MTime == nil || !file.MTime.Equal(modified) || file.MTime.Location() != time.UTC {
		t.Errorf("file: modified %v, want %v", file.MTime, modified)
	}
	if folder.Kind != wire.Folder || folder.Path != "sub/deep" || folder.Size != nil || folder.MTime == nil {
		t.Errorf("folder: %+v", folder)
	}

	if l, err = listFolder(ctx, f, "sub/deep"); err != nil || !l.Complete || l.Entries == nil || len(l.Entries) != 0 {
		t.Errorf("empty folder: %+v, %v", l, err)
	}
}

func TestNameThatIsNotUTF8(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the file system refuses such names")
	}
	ctx, root := listingContext(t), t.TempDir()
	write(t, root, "sub/", "sub/bad\xff")
	l, err := listFolder(ctx, open(t, ctx, local.NewFs, root, nil), "sub")
	if err != nil || len(l.Entries) != 1 {
		t.Fatalf("%+v, %v", l, err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(l.Entries[0].PathB64)
	if err != nil || string(raw) != "sub/bad\xff" {
		t.Errorf("path_b64 is %q (%q), %v", l.Entries[0].PathB64, raw, err)
	}
}

func TestMissingFolder(t *testing.T) {
	ctx, root := listingContext(t), t.TempDir()
	write(t, root, "sub/", "file.txt")
	f := open(t, ctx, local.NewFs, root, nil)
	tests := []struct {
		path string
		want wire.Code
	}{
		{"nothing", wire.CodePathNotFound},
		{"sub/nothing", wire.CodePathNotFound},
		{"nothing/below/it", wire.CodePathNotFound},
		{"sub/" + strings.Repeat("a", 300), wire.CodePathNotFound}, // too long for the disk
		{"file.txt", wire.CodeNotAFolder},
		{"file.txt/below", wire.CodeNotAFolder},
		{"sub/", wire.CodeBadRequest},
		{"sub//deep", wire.CodeBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			_, err := listFolder(ctx, f, tt.path)
			wantCode(t, err, tt.want)
		})
	}

	// An unmounted disk looks like this.
	gone := open(t, ctx, local.NewFs, filepath.Join(root, "gone"), nil)
	for _, path := range []string{"", "sub", "sub/deep"} {
		_, err := listFolder(ctx, gone, path)
		wantCode(t, err, wire.CodeRemoteError)
	}
}

// The local backend only writes to its log that it leaves these out.
func TestLocalLinksAndSpecialFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs symbolic links")
	}
	ctx, root := listingContext(t), t.TempDir()
	write(t, root, "sub/", "sub/file.txt", "sub/folder/")
	badNames := true
	for name, target := range map[string]string{"to-file": "file.txt", "to-folder": "folder", "nowhere": "gone", "bad\xff": "gone"} {
		err := os.Symlink(target, filepath.Join(root, "sub", name))
		if runtime.GOOS == "darwin" && !utf8.ValidString(name) && err != nil {
			badNames = false // the disks of macOS take only names in UTF-8
		} else if err != nil {
			t.Fatal(err)
		}
	}
	socket, err := net.Listen("unix", filepath.Join(root, "sub", "socket"))
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()

	list := func(options configmap.Simple, path string) wire.Listing {
		t.Helper()
		l, err := listFolder(ctx, open(t, ctx, local.NewFs, root, options), path)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	kinds := func(l wire.Listing) map[string]wire.EntryKind {
		all := map[string]wire.EntryKind{}
		for _, e := range l.Entries {
			if e.Path != "sub/"+e.Name || (e.PathB64 != "") == utf8.ValidString(e.Path) {
				t.Errorf("entry %+v", e)
			}
			all[e.Name] = e.Kind
		}
		return all
	}
	const file, folder, link, special = wire.File, wire.Folder, wire.Link, wire.Special
	bad := encoder.OS.ToStandardName("bad\xff")
	want := map[string]wire.EntryKind{
		"file.txt": file, "folder": folder, "to-file": link, "to-folder": link, "nowhere": link, "socket": special,
	}
	if badNames {
		want[bad] = link
	}
	l := list(nil, "sub")
	if !l.Complete || len(l.Entries) != len(want) || !maps.Equal(kinds(l), want) {
		t.Errorf("got %+v", l)
	}
	// Following a link stays possible, and an empty folder behind one is no error.
	if l := list(nil, "sub/to-folder"); !l.Complete || len(l.Entries) != 0 {
		t.Errorf("a folder behind a link: %+v", l)
	}

	want["to-file"], want["to-folder"] = file, folder
	if l := list(configmap.Simple{"copy_links": "true"}, "sub"); l.Complete || l.Unseen || !maps.Equal(kinds(l), want) {
		t.Errorf("with links that are followed: %+v", l)
	}
	want = map[string]wire.EntryKind{
		"file.txt": file, "folder": folder, "to-file.rclonelink": file, "to-folder.rclonelink": file, "nowhere.rclonelink": file,
		"socket": special,
	}
	if badNames {
		want[bad+".rclonelink"] = file
	}
	if l := list(configmap.Simple{"links": "true"}, "sub"); !l.Complete || !maps.Equal(kinds(l), want) {
		t.Errorf("with links as files: %+v", l)
	}
}

// The local backend calls a link "not found" if it cannot open the target, which can be a disk
// that is not mounted.
func TestLinkThatCannotBeOpened(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs symbolic links")
	}
	ctx, root := listingContext(t), t.TempDir()
	write(t, root, "locked/", "locked/folder/", "sub/", "disk/", "disk/deep/")
	links := map[string]string{
		"dead": "nowhere", "sub/dead": "nowhere", "sub/／": "nowhere", "circle": "circle", "locked-target": "locked/folder", "usb": "disk",
	}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	f := open(t, ctx, local.NewFs, root, nil)
	if l, err := listFolder(ctx, f, "usb/deep"); err != nil || !l.Complete {
		t.Errorf("a link that works: %+v, %v", l, err)
	}
	if err := os.Rename(filepath.Join(root, "disk"), filepath.Join(root, "unmounted")); err != nil {
		t.Fatal(err)
	}
	paths := map[string]wire.Code{
		"dead": wire.CodeRemoteError, "sub/dead": wire.CodeRemoteError, "circle": wire.CodeRemoteError,
		"usb": wire.CodeRemoteError, "usb/deep": wire.CodeRemoteError, "usb/deep/nothing": wire.CodeRemoteError,
		"sub/‛／": wire.CodeRemoteError, // how rclone writes the full-width slash
		"sub/x":  wire.CodePathNotFound,
	}
	if os.Geteuid() != 0 { // permissions do not apply to root
		if err := os.Chmod(filepath.Join(root, "locked"), 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(filepath.Join(root, "locked"), 0o700) })
		paths["locked-target"], paths["locked-target/below"] = wire.CodeRemoteDenied, wire.CodeRemoteDenied
	}
	for path, want := range paths {
		if _, err := listFolder(ctx, f, path); wire.CodeOf(err) != want {
			t.Errorf("%s: got %v, want %s", path, err, want)
		}
	}
}

// rclone reads the names of a local folder first and then looks at each. What it does not
// find then, it takes for deleted.
func TestFolderMovedWhileItIsRead(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows moves no folder in which somebody has something open")
	}
	ctx, root := listingContext(t), t.TempDir()
	const files = 3000
	write(t, root, "here/", "here/folder/")
	for i := range files {
		write(t, root, fmt.Sprintf("here/folder/%d", i))
	}
	f := open(t, ctx, local.NewFs, root, nil)
	here, there := filepath.Join(root, "here"), filepath.Join(root, "there")
	start := time.Now()
	if l, err := listFolder(ctx, f, "here/folder"); err != nil || len(l.Entries) != files {
		t.Fatalf("%d entries, %v", len(l.Entries), err)
	}
	const steps = 50
	step := time.Since(start) / steps
	failed := 0
	for i := range steps {
		moved := make(chan error)
		go func() {
			time.Sleep(time.Duration(i) * step)
			moved <- os.Rename(here, there)
		}()
		l, err := listFolder(ctx, f, "here/folder")
		if err != nil {
			failed++
		} else if len(l.Entries) != files {
			t.Errorf("%d of %d entries, complete %t", len(l.Entries), files, l.Complete)
		}
		if err := errors.Join(<-moved, os.Rename(there, here)); err != nil {
			t.Fatal(err)
		}
	}
	if failed == 0 {
		t.Error("the folder was never moved in time, so this test proves nothing")
	}
}

// rclone shows a link on an SFTP server as a small file if it cannot look at the target.
func TestSFTPLinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs symbolic links")
	}
	r, s := testRuntime(t, nil)
	root := t.TempDir()
	write(t, root, "file.txt", "disk/", "disk/deep/", "locked/", "locked/folder/")
	for name, target := range map[string]string{"usb": "disk", "link.txt": "file.txt"} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	trustedServer(t, s, "c_ssh", testssh.Config{Dir: root})
	list := func(path string) (wire.Listing, error) { return r.List(t.Context(), "c_ssh", path) }
	want := []string{"disk", "file.txt", "link.txt", "locked", "usb"}
	if l, err := list(""); err != nil || !l.Complete || !slices.Equal(names(l), want) || l.Entries[4].Kind != wire.Folder {
		t.Errorf("links that work: %+v, %v", l, err)
	}
	if l, err := list("usb"); err != nil || !l.Complete || len(l.Entries) != 1 {
		t.Errorf("a folder behind a link: %+v, %v", l, err)
	}

	if err := os.Rename(filepath.Join(root, "disk"), filepath.Join(root, "unmounted")); err != nil {
		t.Fatal(err)
	}
	want = []string{"file.txt", "link.txt", "locked", "unmounted"}
	if l, err := list(""); err != nil || l.Complete || l.Lost != "" || !slices.Equal(names(l), want) || !strings.Contains(l.Warnings[0], "1 entries") {
		t.Errorf("with a dead link: %+v, %v", l, err)
	}
	for _, path := range []string{"usb", "usb/deep"} {
		_, err := list(path)
		wantCode(t, err, wire.CodeRemoteError)
	}

	if os.Geteuid() == 0 {
		return // permissions do not apply to root
	}
	if err := errors.Join(
		os.Remove(filepath.Join(root, "usb")),
		os.Symlink("locked/folder", filepath.Join(root, "usb")),
		os.Chmod(filepath.Join(root, "locked"), 0),
	); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(root, "locked"), 0o700) })
	if l, err := list(""); err != nil || l.Complete || l.Lost != "" || !slices.Equal(names(l), want) {
		t.Errorf("with a link to a folder that cannot be opened: %+v, %v", l, err)
	}
	_, err := list("usb")
	wantCode(t, err, wire.CodeRemoteDenied)
}

func TestUnreadableFolder(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a user that file permissions apply to")
	}
	ctx, root := listingContext(t), t.TempDir()
	write(t, root, "locked/", "locked/deep/", "names-only/", "names-only/a.txt")
	for name, mode := range map[string]os.FileMode{"locked": 0, "names-only": 0o400} {
		path := filepath.Join(root, name)
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(path, 0o700) })
	}
	f := open(t, ctx, local.NewFs, root, nil)
	for _, path := range []string{"locked", "locked/deep", "locked/nothing", "names-only"} {
		_, err := listFolder(ctx, f, path)
		if code := wire.CodeOf(err); err == nil || code != wire.CodeRemoteDenied {
			t.Errorf("%s: got %v, want remote_denied", path, err)
		}
	}
	// The errors above are not blamed on the next listing in the same group.
	if l, err := listFolder(ctx, f, ""); err != nil || !l.Complete || len(l.Entries) != 2 {
		t.Errorf("root: %+v, %v", l, err)
	}
}

func TestPartlyReadableFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs symbolic links")
	}
	ctx, root := listingContext(t), t.TempDir()
	write(t, root, "some/", "some/good.txt", "none/")
	for _, name := range []string{"some/dangling", "none/dangling"} {
		if err := os.Symlink("nowhere", filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	f := open(t, ctx, local.NewFs, root, configmap.Simple{"copy_links": "true"})
	l, err := listFolder(ctx, f, "some")
	if err != nil || l.Complete || len(l.Warnings) != 1 || !slices.Equal(names(l), []string{"dangling", "good.txt"}) {
		t.Errorf("some: %+v, %v", l, err)
	}
	_, err = listFolder(ctx, f, "none")
	wantCode(t, err, wire.CodeRemoteError)
}

// The guard sets strict_names on every crypt backend.
func TestCryptWithWrongPassword(t *testing.T) {
	r, s := testRuntime(t, nil)
	root := t.TempDir()
	for _, password := range []string{"right", "wrong"} {
		s.add("c_"+password, "crypt", map[string]string{"remote": root, "password": obscure.MustObscure(password)})
	}
	err := r.use(t.Context(), "c_right", func(ctx context.Context, f fs.Fs) error {
		return errors.Join(f.Mkdir(ctx, "one"), f.Mkdir(ctx, "two"), f.Mkdir(ctx, "two/three"))
	})
	if err != nil {
		t.Fatal(err)
	}
	if l, err := r.List(t.Context(), "c_right", ""); err != nil || !l.Complete || !slices.Equal(names(l), []string{"one", "two"}) {
		t.Errorf("right password: %+v, %v", l, err)
	}
	_, err = r.List(t.Context(), "c_right", "four")
	wantCode(t, err, wire.CodePathNotFound)

	_, err = r.List(t.Context(), "c_wrong", "")
	if e := wantCode(t, err, wire.CodeRemoteError); !strings.Contains(e.Message, "2 undecryptable") {
		t.Errorf("the message does not say how many names there are: %s", e.Message)
	}
	_, err = r.List(t.Context(), "c_wrong", "one")
	wantCode(t, err, wire.CodeRemoteError)
}

func TestObjectStore(t *testing.T) {
	ctx := listingContext(t)
	f := open(t, ctx, memory.NewFs, "", nil)
	info := object.NewStaticObjectInfo("bucket/sub/file.txt", time.Unix(1e9, 0), 4, true, nil, nil)
	if _, err := f.Put(ctx, strings.NewReader("data"), info); err != nil {
		t.Fatal(err)
	}
	l, err := listFolder(ctx, f, "bucket")
	if err != nil || len(l.Entries) != 1 || l.Entries[0].Kind != wire.Folder || l.Entries[0].MTime != nil {
		t.Errorf("bucket: %+v, %v", l, err)
	}
	// Folders are only prefixes, so a missing one is empty.
	if l, err = listFolder(ctx, f, "bucket/nothing"); err != nil || !l.Complete || len(l.Entries) != 0 {
		t.Errorf("missing prefix: %+v, %v", l, err)
	}
	_, err = listFolder(ctx, f, "bucket/sub/file.txt")
	wantCode(t, err, wire.CodeNotAFolder)
	_, err = listFolder(ctx, f, "nothing")
	wantCode(t, err, wire.CodePathNotFound)
	_, err = listFolder(ctx, open(t, ctx, memory.NewFs, "nothing", nil), "")
	wantCode(t, err, wire.CodeRemoteError)
	// This backend answers for sub instead.
	_, err = listFolder(ctx, f, "bucket//sub")
	wantCode(t, err, wire.CodeBadRequest)
}

// TestHTTPFolders uses a server for which rclone takes a folder for a file.
func TestHTTPFolders(t *testing.T) {
	r, s := testRuntime(t, nil)
	root := t.TempDir()
	write(t, root, "empty/", "file.txt")
	refuseHead := false
	pages := http.FileServer(http.Dir(root))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if refuseHead && r.Method == http.MethodHead {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		pages.ServeHTTP(w, r)
	}))
	defer server.Close()
	s.add("c_http", "http", map[string]string{"url": server.URL})
	err := r.use(t.Context(), "c_http", func(ctx context.Context, f fs.Fs) error {
		if _, err := f.NewObject(ctx, "empty"); err != nil {
			t.Errorf("rclone knows now that a folder is no file (%v): isFile can be simpler", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	list := func(path string) (wire.Listing, error) { return r.List(t.Context(), "c_http", path) }
	if l, err := list("empty"); err != nil || l.Complete || len(l.Entries) != 0 || !l.FollowsLinks {
		t.Errorf("empty: %+v, %v", l, err)
	}
	s.add("c_behind", "alias", map[string]string{"remote": "c_http:"})
	if l, err := r.List(t.Context(), "c_behind", "empty"); err != nil || !l.FollowsLinks {
		t.Errorf("behind another connection: %+v, %v", l, err)
	}
	_, err = list("file.txt")
	wantCode(t, err, wire.CodeNotAFolder)
	_, err = list("nothing")
	wantCode(t, err, wire.CodeRemoteError) // an index page proves nothing

	// Now rclone leaves the file out and reports no error.
	refuseHead = true
	l, err := list("")
	if err != nil || l.Complete || len(l.Warnings) != 1 || !slices.Equal(names(l), []string{"empty"}) {
		t.Errorf("without HEAD: %+v, %v", l, err)
	}
}

// TestWebDAVFile uses a server that answers a question about the contents of a file
// with the file itself. rclone makes an empty folder of that.
func TestWebDAVFile(t *testing.T) {
	const answer = `<multistatus xmlns="DAV:">%s</multistatus>`
	const file = `<response><href>/file.txt</href><propstat><status>HTTP/1.1 200 OK</status><prop><getcontentlength>4</getcontentlength></prop></propstat></response>`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusMultiStatus)
		fmt.Fprintf(w, answer, file)
	}))
	defer server.Close()
	ctx := listingContext(t)
	f := open(t, ctx, webdav.NewFs, "", configmap.Simple{"url": server.URL, "vendor": "other"})
	if entries, err := f.List(ctx, "file.txt"); err != nil || len(entries) != 0 {
		t.Errorf("rclone answers %v, %v now: the check for empty folders may not be needed", entries, err)
	}
	_, err := listFolder(ctx, f, "file.txt")
	wantCode(t, err, wire.CodeNotAFolder)
	l, err := listFolder(ctx, f, "")
	if err != nil || len(l.Entries) != 1 || l.Entries[0].MTime != nil {
		t.Errorf("a file without a time: %+v, %v", l, err)
	}
}

// The folder above has to confirm that a path is a file. If it cannot, an empty listing
// proves nothing.
func TestFileThatTheFolderAboveDoesNotConfirm(t *testing.T) {
	ctx := listingContext(t)
	var above error
	f := &fakeFs{files: []string{"closed/file"}, list: func(dir string) (fs.DirEntries, error) {
		if dir == "closed" {
			return nil, above
		}
		return nil, nil
	}}
	for name, err := range map[string]error{"cannot be read": os.ErrPermission, "does not have it": nil} {
		above = err
		l, err := listFolder(ctx, f, "closed/file")
		if wire.CodeOf(err) != wire.CodeRemoteError {
			t.Errorf("the folder above %s: %+v, %v", name, l, err)
		}
	}
	if l, err := listFolder(ctx, f, "closed/folder"); err != nil || !l.Complete {
		t.Errorf("an empty folder: %+v, %v", l, err)
	}
}

// TestBucketInAnotherRegion is about connections whose root is above the buckets. rclone
// lists a bucket as empty when S3 says that it is in another region.
// A server that refuses to say what a path is must not make a file an empty folder.
func TestFileThatTheServerDoesNotDescribe(t *testing.T) {
	status := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Depth") != "1" {
			w.WriteHeader(status)
			return
		}
		w.WriteHeader(http.StatusMultiStatus)
		fmt.Fprintf(w, `<multistatus xmlns="DAV:">%s</multistatus>`, davMember("/file.txt", "200 OK"))
	}))
	defer server.Close()
	ctx := listingContext(t)
	f := open(t, ctx, webdav.NewFs, "", configmap.Simple{"url": server.URL, "vendor": "other"})
	for _, status = range []int{http.StatusForbidden, http.StatusInternalServerError} {
		if l, err := listFolder(ctx, f, "file.txt"); err == nil {
			t.Errorf("status %d: %+v", status, l)
		}
	}
}

func TestBucketInAnotherRegion(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		switch {
		case bucket == "far":
			w.WriteHeader(http.StatusMovedPermanently)
			if r.Method != http.MethodHead {
				fmt.Fprint(w, `<Error><Code>PermanentRedirect</Code><Message>use another endpoint</Message></Error>`)
			}
		case key != "":
			w.WriteHeader(http.StatusNotFound)
		case bucket == "moved" && r.URL.Query().Has("marker"):
			w.WriteHeader(http.StatusMovedPermanently)
			fmt.Fprint(w, `<Error><Code>PermanentRedirect</Code></Error>`)
		case bucket == "moved":
			fmt.Fprint(w, `<ListBucketResult><IsTruncated>true</IsTruncated>`+
				`<Contents><Key>a.txt</Key><Size>1</Size></Contents></ListBucketResult>`)
		default:
			fmt.Fprint(w, `<ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>`)
		}
	}))
	defer server.Close()
	s.add("c_s3", "s3", map[string]string{
		"provider": "Other", "endpoint": server.URL, "access_key_id": "key-id-1", "secret_access_key": "key-secret-1",
	})
	err := r.use(t.Context(), "c_s3", func(ctx context.Context, f fs.Fs) error {
		if entries, err := f.List(ctx, "far"); err != nil || len(entries) != 0 {
			t.Errorf("rclone answers %v, %v now: the watcher may not need to look for this", entries, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"far", "far/folder"} {
		_, err := r.List(t.Context(), "c_s3", path)
		if e := wantCode(t, err, wire.CodeRemoteError); !strings.Contains(e.Message, "another region") {
			t.Errorf("%s: %v", path, e)
		}
	}
	withS3(t, r, "c_s3", func(ctx context.Context, b *Backend) {
		if _, err := b.Locate(ctx, "far/a"); err != errOtherRegion {
			t.Errorf("a file: %v", err)
		}
		if _, err := b.Locate(ctx, "near/a"); err != nil {
			t.Errorf("a file beside it: %v", err)
		}
	})
	// The same on the second page.
	if l, err := r.List(t.Context(), "c_s3", "moved"); err != nil || l.Complete || !slices.Equal(names(l), []string{"a.txt"}) {
		t.Errorf("moved: %+v, %v", l, err)
	}
	for _, path := range []string{"near", "near/folder"} {
		if l, err := r.List(t.Context(), "c_s3", path); err != nil || !l.Complete || len(l.Entries) != 0 || l.FollowsLinks {
			t.Errorf("%s: %+v, %v", path, l, err)
		}
	}
}

// fakeFs is a backend with switches. The listing uses no other methods.
type fakeFs struct {
	fs.Fs
	features  fs.Features
	precision time.Duration
	list      func(dir string) (fs.DirEntries, error)
	files     []string
}

func (f *fakeFs) Features() *fs.Features   { return &f.features }
func (f *fakeFs) Precision() time.Duration { return f.precision }
func (f *fakeFs) String() string           { return "fake" }

func (f *fakeFs) List(_ context.Context, dir string) (fs.DirEntries, error) { return f.list(dir) }

func (f *fakeFs) NewObject(_ context.Context, remote string) (fs.Object, error) {
	if slices.Contains(f.files, remote) {
		return &fakeObject{remote: remote}, nil
	}
	return nil, fs.ErrorObjectNotFound
}

type fakeObject struct {
	fs.Object
	remote  string
	size    int64
	modTime func() time.Time
}

func (o *fakeObject) Remote() string { return o.remote }
func (o *fakeObject) String() string { return o.remote }
func (o *fakeObject) Size() int64    { return o.size }

func (o *fakeObject) ModTime(context.Context) time.Time {
	if o.modTime == nil {
		return time.Time{}
	}
	return o.modTime()
}

func files(remotes ...string) fs.DirEntries {
	var entries fs.DirEntries
	for _, remote := range remotes {
		entries = append(entries, &fakeObject{remote: remote})
	}
	return entries
}

func TestUnknownSizeAndTime(t *testing.T) {
	ctx := listingContext(t)
	fixed := time.Date(2030, 1, 2, 3, 4, 5, 0, time.FixedZone("", 3600)) // in the future on purpose
	var early time.Time                                                  // set by the backend while it lists
	var modTime func() time.Time
	f := &fakeFs{precision: time.Second, list: func(string) (fs.DirEntries, error) {
		early = time.Now()
		for !time.Now().Round(0).After(early.Round(0)) { // the clock of Windows stands still for some milliseconds
			time.Sleep(time.Millisecond)
		}
		return fs.DirEntries{&fakeObject{remote: "doc", size: -1, modTime: modTime}}, nil
	}}
	at := func(v time.Time) func() time.Time { return func() time.Time { return v } }
	tests := []struct {
		name      string
		modTime   func() time.Time
		precision time.Duration
		want      bool
	}{
		{"real time", at(fixed), time.Second, true},
		{"real time of a server that cannot set one", at(fixed), fs.ModTimeNotSupported, true},
		{"none", at(time.Time{}), time.Second, false},
		{"start of 1970", at(time.Unix(0, 0)), time.Second, false},
		{"current time", time.Now, time.Second, false},
		{"changed during the listing", func() time.Time { return early }, time.Second, true},
		{"made up during the listing", func() time.Time { return early }, fs.ModTimeNotSupported, false},
	}
	for _, tt := range tests {
		modTime, f.precision = tt.modTime, tt.precision
		l, err := listFolder(ctx, f, "")
		if err != nil || len(l.Entries) != 1 {
			t.Fatalf("%s: %+v, %v", tt.name, l, err)
		}
		if e := l.Entries[0]; e.Size != nil || (e.MTime != nil) != tt.want {
			t.Errorf("%s: size %v, time %v", tt.name, e.Size, e.MTime)
		}
	}

	// Asking would cost a request for each file.
	f.features.SlowModTime = true
	modTime = func() time.Time { t.Error("ModTime was called"); return fixed }
	if l, err := listFolder(ctx, f, ""); err != nil || l.Entries[0].MTime != nil {
		t.Errorf("slow times: %+v, %v", l, err)
	}
}

// Whoever looks at a file right after it was written gets its time. On Windows, that can be the time of now.
func TestTimeOfAFileThatWasJustWritten(t *testing.T) {
	r, s := testRuntime(t, nil)
	dir := t.TempDir()
	_ = s.Add(store.Connection{ID: "c_disk", Type: "local", Root: dir})
	err := r.Use(t.Context(), []string{"c_disk"}, func(ctx context.Context, b []*Backend) error {
		for i := range 300 {
			write(t, dir, "file")
			if _, e, err := b[0].Find(ctx, "file"); err != nil || e.MTime == nil {
				return fmt.Errorf("try %d: %+v, %w", i, e, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Error(err)
	}
}

func TestUnusableNames(t *testing.T) {
	ctx := listingContext(t)
	var entries fs.DirEntries
	f := &fakeFs{list: func(string) (fs.DirEntries, error) { return entries, nil }}

	entries = files("sub/ok", "sub", "sub/..", "sub/.", "../up", "elsewhere/x", "sub/a/b", "subway", "sub/", "sub/a\x00")
	l, err := listFolder(ctx, f, "sub")
	if err != nil || l.Complete || l.Lost == "" || !l.Unseen || !slices.Equal(names(l), []string{"ok"}) {
		t.Errorf("%+v, %v", l, err)
	}
	if len(l.Warnings) != 1 || !strings.Contains(l.Warnings[0], "8 entries") {
		t.Errorf("warnings %q", l.Warnings)
	}

	entries = files("sub/..")
	_, err = listFolder(ctx, f, "sub")
	wantCode(t, err, wire.CodeRemoteError)

	// Only the folder itself: that is an empty folder.
	entries = files("sub")
	if l, err = listFolder(ctx, f, "sub"); err != nil || !l.Complete || len(l.Entries) != 0 {
		t.Errorf("%+v, %v", l, err)
	}
}

// With some values of the option "encoding", rclone turns look-alike characters into dots
// and slashes, and would leave the root of the connection.
func TestPathStaysBelowTheRoot(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := trustedServer(t, s, "c_ssh", testssh.Config{})
	for _, dir := range []string{"/home", "/other"} {
		server.Mkdir(dir)
		server.WriteFile(dir+"/file.txt", "x")
	}
	c, _ := s.Connection("c_ssh")
	c.Root, c.Options["encoding"] = "/home", "None"
	_ = s.Add(c)
	if l, err := r.List(t.Context(), "c_ssh", ""); err != nil || !slices.Equal(names(l), []string{"file.txt"}) {
		t.Fatalf("%+v, %v", l, err)
	}
	for _, path := range []string{"．．", "．．/other", "..／other", "x／..／..／other"} {
		l, err := r.List(t.Context(), "c_ssh", path)
		if err == nil {
			t.Errorf("%s: %+v", path, l)
			continue
		}
		wantCode(t, err, wire.CodeBadRequest)
	}
}

// With these values rclone would take a character in a name for a separator, and ask for a
// folder outside of the root. The checks of the path do not see it: a slash is a real
// character in the names of some services, and only SMB separates with a backslash.
func TestEncodingKeepsSeparators(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := ftpServer(t, map[string]string{"/etc": "-rw-r--r--    1 0        0             209 Dec 01  2020 outside.txt\r\n"})
	host, port, _ := net.SplitHostPort(server.Addr().String())
	s.add("c_ftp", "ftp", map[string]string{
		"host": host, "port": port, "user": "u", "pass": obscure.MustObscure("ftp-pass-1"), "encoding": "Ctl",
	})
	if l, err := r.List(t.Context(), "c_ftp", "／etc"); err == nil && len(l.Entries) > 0 {
		t.Errorf("outside of the root: %+v", l)
	}

	for provider, names := range map[string][]string{"ftp": {"/etc", ".."}, "smb": {`..\other`, "/etc", ".."}} {
		ri, err := fs.Find(provider)
		if err != nil {
			t.Fatal(err)
		}
		for _, value := range []string{"None", "Raw", "Ctl", "Slash,Dot,Ctl"} {
			options := configmap.Simple{"host": "localhost", "encoding": value}
			managed, err := r.check(t.Context(), &opening{}, provider, ri.Options, options)
			if err != nil {
				t.Fatal(err)
			}
			var used encoder.MultiEncoder
			if err := used.Set(managed["encoding"]); err != nil {
				t.Fatal(err)
			}
			for _, name := range names {
				if got := used.Encode(name); got == name {
					t.Errorf("%s with encoding=%s sends the name %q as it is", provider, value, name)
				}
			}
		}
	}
	_, err := keepInside("Nonsense", encoder.EncodeSlash)
	wantCode(t, err, wire.CodeOptionInvalid)
}

func TestEmptySegments(t *testing.T) {
	ctx := listingContext(t)
	f := &fakeFs{list: func(dir string) (fs.DirEntries, error) {
		return fs.DirEntries{&fakeObject{remote: dir + "/x"}, fs.NewDir(dir+"/", time.Time{})}, nil
	}}
	f.features.DoubleSlash = true
	for _, dir := range []string{"sub", "sub/", "sub//deep"} {
		l, err := listFolder(ctx, f, dir)
		if err != nil || !l.Complete || len(l.Entries) != 2 || l.Entries[0].Path != dir+"/" || l.Entries[1].Name != "x" {
			t.Errorf("%q: %+v, %v", dir, l, err)
		}
	}
	f.features = fs.Features{BucketBased: true} // smb says so too and has real folders
	_, err := listFolder(ctx, f, "sub/")
	wantCode(t, err, wire.CodeBadRequest)
}

func TestListingInParts(t *testing.T) {
	restarts := 0
	ctx := context.WithValue(listingContext(t), progressKey{}, func() { restarts++ })
	broken := errors.New("broken")
	var fail error
	f := &fakeFs{}
	f.features.ListP = func(_ context.Context, dir string, callback fs.ListRCallback) error {
		for _, part := range []string{"b", "a"} {
			if err := callback(files(part)); err != nil {
				return err
			}
		}
		return fail
	}
	l, err := listFolder(ctx, f, "")
	if err != nil || !slices.Equal(names(l), []string{"a", "b"}) {
		t.Errorf("%+v, %v", l, err)
	}
	if restarts != 2 { // once for each part
		t.Errorf("the time limit was started again %d times", restarts)
	}
	fail = broken
	_, err = listFolder(ctx, f, "")
	if wantCode(t, err, wire.CodeRemoteError); !errors.Is(err, broken) {
		t.Errorf("the cause is lost: %v", err)
	}
}

// The server has to answer before the time limit starts again. Otherwise a slow opening
// and a slow listing would each get the full time.
func TestNoAnswerIsNoProgress(t *testing.T) {
	ctx := context.WithValue(listingContext(t), progressKey{}, func() { t.Error("the time limit was started again") })
	f := &fakeFs{list: func(string) (fs.DirEntries, error) { return nil, errors.New("no answer") }}
	if _, err := listFolder(ctx, f, ""); err == nil {
		t.Error("no error")
	}
}

// TestNotFoundNeedsProof covers parents that cannot prove that a folder is missing.
func TestNotFoundNeedsProof(t *testing.T) {
	ctx := listingContext(t)
	tests := []struct {
		name   string
		parent func() (fs.DirEntries, error)
		want   wire.Code
	}{
		{"without the name", func() (fs.DirEntries, error) { return files("other"), nil }, wire.CodePathNotFound},
		{"empty", func() (fs.DirEntries, error) { return nil, nil }, wire.CodePathNotFound},
		{"with a file", func() (fs.DirEntries, error) { return files("sub"), nil }, wire.CodeNotAFolder},
		{"with the folder", func() (fs.DirEntries, error) {
			return fs.DirEntries{fs.NewDir("sub", time.Time{})}, nil
		}, wire.CodeRemoteError},
		{"missing root", func() (fs.DirEntries, error) { return nil, fs.ErrorDirNotFound }, wire.CodeRemoteError},
		{"unreadable", func() (fs.DirEntries, error) { return nil, os.ErrPermission }, wire.CodeRemoteDenied},
		{"broken", func() (fs.DirEntries, error) { return nil, io.EOF }, wire.CodeRemoteError},
		{"incomplete", func() (fs.DirEntries, error) {
			_ = accounting.Stats(ctx).Error(errors.New("one name was lost"))
			return files("other"), nil
		}, wire.CodeRemoteError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeFs{list: func(dir string) (fs.DirEntries, error) {
				if dir == "" {
					return tt.parent()
				}
				return nil, fs.ErrorDirNotFound
			}}
			_, err := listFolder(ctx, f, "sub")
			wantCode(t, err, tt.want)
		})
	}
}

// TestFailingBackend makes sure that an error is never an empty folder.
func TestFailingBackend(t *testing.T) {
	ctx := listingContext(t)
	f := &fakeFs{list: func(string) (fs.DirEntries, error) { return files("x"), io.ErrUnexpectedEOF }}
	for _, dir := range []string{"", "sub"} {
		_, err := listFolder(ctx, f, dir)
		wantCode(t, err, wire.CodeRemoteError)
	}
}
