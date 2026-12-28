package transfer

import (
	"errors"
	"net/http"
	system "runtime"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The queue asks this before each file, so it must not cost more than one request.
func TestHas(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	var asked []string
	dav := webDAV(t, func(_ string, _ http.ResponseWriter, r *http.Request) bool {
		asked = append(asked, r.Method+" "+r.Header.Get("Depth")+" "+r.URL.Path)
		return false
	})
	dav.write("dir/file", "content")
	dav.wantFile(t, "dir/file", "content")
	if _, err := files.Names(t.Context(), dav.at("")); err != nil { // opens it
		t.Fatal(err)
	}
	for path, want := range map[string]bool{"": true, "dir": true, "dir/file": true, "gone": false, "gone/file": false} {
		asked = nil
		if got, err := files.Has(t.Context(), dav.at(path)); err != nil || got != want {
			t.Errorf("%q: %t, %v", path, got, err)
		}
		if len(asked) != 1 || asked[0] != "PROPFIND 0 /"+path {
			t.Errorf("%q: asked %q", path, asked)
		}
	}
	for name, to := range map[string]*target{"ftp": ftpServer(t, ftpConfig{}), "memory": memory(t), "s3": s3Bucket(t, nil, nil)} {
		to.write("file", "content")
		if found, err := files.Has(t.Context(), to.at("file")); found || !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("%s: %t, %v", name, found, err)
		}
	}
	_, err := files.Has(t.Context(), wire.Location{Connection: "c_unknown"})
	wantCode(t, err, wire.CodeNotFound)
}

// Folder says yes to every free name in an object store, because a copy can go there. A move has to know more.
func TestHasFolder(t *testing.T) {
	files := New(runtime)
	g, server := objectStore(t, nil)
	for _, key := range []string{"empty/", "docs/deep/a", "file"} {
		server.Put(key, "")
	}
	for path, want := range map[string]bool{"": true, "empty": true, "docs": true, "docs/deep": true, "docs/deep/a": false, "file": false, "doc": false, "gone": false} {
		if got, err := files.HasFolder(t.Context(), g.at(path)); err != nil || got != want {
			t.Errorf("%q: %t, %v", path, got, err)
		}
	}
	if _, err := files.HasFolder(t.Context(), localDisk(t).at("a")); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("on a disk: %v", err)
	}
	whole := connect(t, "s3", "", server.Options())
	for path, want := range map[string]bool{"": true, s3test.Bucket: true, s3test.Bucket + "/docs": true, s3test.Bucket + "/gone": false, "no-bucket": false, "no-bucket/docs": false} {
		if got, err := files.HasFolder(t.Context(), wire.Location{Connection: whole, Path: path}); err != nil || got != want {
			t.Errorf("%q above the buckets: %t, %v", path, got, err)
		}
	}
	server.Set(func(w *s3test.Switches) { w.Denies = []string{"s3:ListBucket"} })
	if found, err := files.HasFolder(t.Context(), g.at("docs")); found || err == nil {
		t.Errorf("without an answer: %t, %v", found, err)
	}
	if found, err := files.HasFolder(t.Context(), wire.Location{Connection: whole, Path: s3test.Bucket}); err != nil || !found {
		t.Errorf("a bucket that this key may not list: %t, %v", found, err)
	}
	g, f := storeWithFront(t, nil)
	f.server.Put("docs/a", "")
	f.answering(func(w http.ResponseWriter, r *http.Request) bool { // a gateway, while the service behind it begins again
		http.Error(w, "404 page not found", http.StatusNotFound)
		return true
	})
	if found, err := files.HasFolder(t.Context(), g.at("docs")); found || err == nil {
		t.Errorf("from a gateway without a service: %t, %v", found, err)
	}
}

// Two names that look the same to rclone, with the same size and time. Each copy has to get the
// content of its own file, and the same name.
func TestNamesStayAsTheyAre(t *testing.T) {
	t.Parallel()
	names := []string{"a‛b", "a‛‛b", "AC／DC", "AC‛／DC", "␊", "\n", "．", "‛．", "␀"}
	switch system.GOOS {
	case "windows":
		t.Skip("such names cannot be on a disk")
	case "linux":
		names = append(names, "bad\xff")
	}
	files := New(runtime)
	source, back := localDisk(t), localDisk(t)
	server, _ := sftpServer(t, testssh.Config{})
	for _, name := range names {
		source.write(name, (name + "          ")[:10])
	}
	for _, step := range [][2]*target{{source, server}, {server, back}} {
		from, to := step[0], step[1]
		listing, err := files.List(t.Context(), from.at(""))
		if err != nil || !listing.Complete || len(listing.Entries) != len(names) {
			t.Fatalf("%d of %d entries: %+v, %v", len(listing.Entries), len(names), listing, err)
		}
		for _, e := range listing.Entries {
			copyTo(t, files, from.at(e.Path), to.at(e.Name))
		}
		for _, name := range names {
			to.wantFile(t, name, (name + "          ")[:10])
		}
	}
}

// The queue has to know how each target writes ／. Otherwise "AC／DC" of the local disk would get
// a quote sign in its name on an object store.
func TestNamesSayHowASlashIsWritten(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	server, _ := sftpServer(t, testssh.Config{})
	for name, test := range map[string]struct {
		to    *target
		slash string
	}{
		"sftp": {server, "‛／"}, "s3": {s3Bucket(t, nil, nil), "／"}, "webdav": {webDAV(t, nil), "／"}, "ftp": {ftpServer(t, ftpConfig{}), "／"},
	} {
		names, err := files.Names(t.Context(), test.to.at(""))
		if err != nil || names.Slash != test.slash {
			t.Errorf("%s: %+v, %v", name, names, err)
		}
		source := localDisk(t)
		source.write("a", "content")
		copyTo(t, files, source.at("a"), test.to.at("AC"+test.slash+"DC"))
		test.to.wantFile(t, "AC／DC", "content") // on the server itself
	}
}
