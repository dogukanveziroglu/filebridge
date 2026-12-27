package transfer

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/hash"
)

func withBackend[T any](t testing.TB, id string, fn func(*rcl.Backend) T) (result T) {
	t.Helper()
	if err := runtime.Use(t.Context(), []string{id}, func(_ context.Context, b []*rcl.Backend) error {
		result = fn(b[0])
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestMakeFolder(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	disk := localDisk(t)
	sftp, _ := sftpServer(t, testssh.Config{})
	for name, to := range map[string]*target{"local": disk, "sftp": sftp, "webdav": webDAV(t, nil)} {
		t.Run(name, func(t *testing.T) {
			for range 2 {
				for _, path := range []string{"", "one", "one/two/three", "one/two"} {
					if err := files.MakeFolder(t.Context(), to.at(path)); err != nil {
						t.Fatalf("%q: %v", path, err)
					}
				}
			}
			for _, path := range []string{"one", "one/two", "one/two/three"} {
				if e, err := files.Stat(t.Context(), to.at(path)); err != nil || e.Kind != wire.Folder {
					t.Errorf("%q: %+v, %v", path, e, err)
				}
			}
			to.write("one/file", "x")
			for _, path := range []string{"one/file", "one/file/below"} {
				wantCode(t, files.MakeFolder(t.Context(), to.at(path)), wire.CodeNotAFolder)
			}
			for _, path := range []string{"../out", "/one", "one//two", "one/"} {
				wantCode(t, files.MakeFolder(t.Context(), to.at(path)), wire.CodeBadRequest)
			}
			if names, err := files.Names(t.Context(), to.id); err != nil || names.VirtualFolders || names.ListsLinks != withBackend(t, to.id, (*rcl.Backend).ListsLinks) {
				t.Errorf("%+v, %v", names, err)
			}
		})
	}
	for option, listsLinks := range map[string]bool{"false": true, "true": false} {
		if names, err := files.Names(t.Context(), connect(t, "local", t.TempDir(), map[string]string{"copy_links": option})); err != nil || names.ListsLinks != listsLinks {
			t.Errorf("copy_links=%s: %+v, %v", option, names, err)
		}
	}
	for name, to := range map[string]*target{"memory": memory(t), "s3": s3Bucket(t, nil, nil)} {
		for _, path := range []string{"", "one/two", "one/two"} {
			if err := files.MakeFolder(t.Context(), to.at(path)); err != nil {
				t.Errorf("%s: %q: %v", name, path, err)
			}
		}
		if names, err := files.Names(t.Context(), to.id); err != nil || !names.VirtualFolders {
			t.Errorf("%s: %+v, %v", name, names, err)
		}
	}
}

// The root of a connection is missing when its disk is not mounted. Everything that would
// be written then would be on another disk.
func TestMissingRoot(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	disk := localDisk(t)
	disk.write("a", "content")
	for _, root := range []string{"gone", "gone/deeper"} {
		to := onDisk(t, connect(t, "local", filepath.Join(disk.root, root), nil), filepath.Join(disk.root, root))
		wantCode(t, files.MakeFolder(t.Context(), to.at("")), wire.CodeRemoteError)
		wantCode(t, files.MakeFolder(t.Context(), to.at("one")), wire.CodeRemoteError)
		u := newUpload(t, files, disk.at("a"), to.at("a"))
		_, err := files.Upload(t.Context(), u, ignore)
		wantCode(t, err, wire.CodeRemoteError)
		wantCode(t, files.Commit(t.Context(), u, queue.Receipt{}), wire.CodeRemoteError)
		if err := files.Discard(t.Context(), u); err != nil {
			t.Errorf("Discard, although nothing was uploaded: %v", err)
		}
		// Another process does not know that. The copy may be on the disk that is away.
		wantCode(t, New(runtime).Discard(t.Context(), u), wire.CodeRemoteError)
	}
	if entries, _ := os.ReadDir(disk.root); len(entries) != 1 {
		t.Errorf("made %v", entries)
	}
	// If only a folder is gone, the rest of the disk can be seen.
	u := newUpload(t, files, disk.at("a"), disk.at("gone/a"))
	_, err := files.Upload(t.Context(), u, ignore)
	wantCode(t, err, wire.CodePathNotFound)
	if err := files.Discard(t.Context(), u); err != nil {
		t.Error(err)
	}
}

func TestNames(t *testing.T) {
	for path, want := range map[string]string{
		"a.txt":            "fb-i1.partial",
		"b/c/a.txt":        "b/c/fb-i1.partial",
		".htaccess":        ".fb-i1.partial",
		"b/.c/.htaccess":   "b/.c/.fb-i1.partial",
		"b//" /* in S3 */ : "b//fb-i1.partial",
	} {
		if got := partial(queue.Upload{Item: "i1", Target: wire.Location{Path: path}}); got != want {
			t.Errorf("%q: %q, want %q", path, got, want)
		}
	}
	files, disk := New(runtime), localDisk(t)
	disk.write("a", "content")
	for _, item := range []string{"", "a/b", "..", "a.b", strings.Repeat("a", 65)} {
		u := queue.Upload{Item: item, Source: disk.at("a"), Target: disk.at("b")}
		_, err := files.Upload(t.Context(), u, ignore)
		wantCode(t, err, wire.CodeInternal)
		wantCode(t, files.Discard(t.Context(), u), wire.CodeInternal)
	}
	for _, path := range []string{"", "../b", "/b", "b/", "a//b"} {
		u := queue.Upload{Item: "i1", Source: disk.at("a"), Target: disk.at(path)}
		_, err := files.Upload(t.Context(), u, ignore)
		wantCode(t, err, wire.CodeBadRequest)
		wantCode(t, files.Commit(t.Context(), u, queue.Receipt{}), wire.CodeBadRequest)
		wantCode(t, files.Discard(t.Context(), u), wire.CodeBadRequest)
		u = queue.Upload{Item: "i1", Source: disk.at(path), Target: disk.at("b")}
		_, err = files.Upload(t.Context(), u, ignore)
		wantCode(t, err, wire.CodeBadRequest)
	}
}

// crypt, for example, reads a local file a second time, to know its hash before the upload.
// What counts is what the target was given.
func TestSourceIsReadTwice(t *testing.T) {
	disk := localDisk(t)
	disk.write("a", "content")
	err := runtime.Use(t.Context(), []string{disk.id, disk.id}, func(ctx context.Context, b []*rcl.Backend) error {
		o, _, err := b[0].Find(ctx, "a")
		if err != nil {
			return err
		}
		src := newSource(ctx, o, b[1], "i1")
		if _, err := src.content(); err == nil {
			t.Error("the content of a file that nobody has read")
		}
		upload, err := src.Open(ctx)
		if err != nil {
			return err
		}
		second, err := src.Open(ctx)
		if err != nil {
			return err
		}
		if _, err := io.ReadAll(second); err != nil {
			return err
		}
		if _, err := src.content(); err == nil {
			t.Error("the upload has not read it yet")
		}
		if _, err := io.ReadAll(upload); err != nil {
			return err
		}
		got, err := src.content()
		if err != nil || got.size != 7 || got.sums[proof] != "ed7002b439e9ac845f22357d822bac1444730fbdb6016d3ec9432297b9ec9f73" {
			t.Errorf("%+v, %v", got, err)
		}
		return errors.Join(upload.Close(), second.Close())
	})
	if err != nil {
		t.Error(err)
	}
}

// With the last byte that it was promised, a server has a whole file. So the target must not get
// that byte before it is clear that no more follow.
func TestSourceWithMoreThanItsSize(t *testing.T) {
	for text, want := range map[string]error{"12345": nil, "123456": errChanged, "1234": errChanged} {
		hasher, err := hash.NewMultiHasherTypes(hash.NewHashSet(proof))
		if err != nil {
			t.Fatal(err)
		}
		r := &reading{ReadCloser: io.NopCloser(strings.NewReader(text)), want: 5, hasher: hasher}
		got := make([]byte, 5)
		n, err := io.ReadFull(r, got)
		if err != want || want != nil && n >= 5 {
			t.Errorf("%q: %d bytes, %v", text, n, err)
		}
	}
}

// growing is a file that somebody goes on writing after each time that its end was read.
type growing struct{ *strings.Reader }

func (g growing) Read(p []byte) (int, error) {
	n, err := g.Reader.Read(p)
	if err != nil {
		g.Reset("more")
	}
	return n, err
}

// The HTTP library looks for the end once more when the target has everything. What it finds then must not end an upload whose file
// stands there under its final name.
func TestSourceThatGrowsAfterItsEnd(t *testing.T) {
	for _, want := range []int64{5, -1} {
		hasher, err := hash.NewMultiHasherTypes(hash.NewHashSet(proof))
		if err != nil {
			t.Fatal(err)
		}
		r := &reading{ReadCloser: io.NopCloser(growing{strings.NewReader("12345")}), want: want, hasher: hasher}
		if text, err := io.ReadAll(r); err != nil || string(text) != "12345" {
			t.Errorf("got %q, %v", text, err)
		}
		if n, err := r.Read(make([]byte, 10)); n != 0 || err != io.EOF {
			t.Errorf("after the end: %d bytes, %v", n, err)
		}
		if r.size != 5 {
			t.Errorf("%d bytes count", r.size)
		}
	}
}

func TestIsSame(t *testing.T) {
	size := func(n int64) *int64 { return &n }
	at := func(d time.Duration) *time.Time {
		t := time.Unix(1_000_000, 0).Add(d)
		return &t
	}
	disk := withBackend(t, localDisk(t).id, func(b *rcl.Backend) *rcl.Backend { return b }).Fs
	sftp, _ := sftpServer(t, testssh.Config{})
	seconds := withBackend(t, sftp.id, func(b *rcl.Backend) *rcl.Backend { return b }).Fs
	for i, test := range []struct {
		a, b          wire.Entry
		disk, seconds bool
	}{
		{wire.Entry{}, wire.Entry{Size: size(1), MTime: at(0)}, true, true},
		{wire.Entry{Size: size(1)}, wire.Entry{Size: size(2)}, false, false},
		{wire.Entry{Size: size(1), MTime: at(0)}, wire.Entry{Size: size(1), MTime: at(0)}, true, true},
		{wire.Entry{Size: size(1), MTime: at(0)}, wire.Entry{Size: size(1), MTime: at(1)}, false, true},
		{wire.Entry{Size: size(1), MTime: at(time.Second)}, wire.Entry{Size: size(1), MTime: at(0)}, false, false},
	} {
		if got := isSame(disk, test.a, test.b); got != test.disk {
			t.Errorf("%d on disk: %v", i, got)
		}
		if got := isSame(seconds, test.a, test.b); got != test.seconds {
			t.Errorf("%d with seconds: %v", i, got)
		}
	}
}
