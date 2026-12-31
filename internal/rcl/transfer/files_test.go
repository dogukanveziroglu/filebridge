package transfer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/fs/hash"
	"github.com/rclone/rclone/fs/object"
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
			if names, err := files.Names(t.Context(), to.at("")); err != nil || names.VirtualFolders || names.ListsLinks != withBackend(t, to.id, (*rcl.Backend).ListsLinks) {
				t.Errorf("%+v, %v", names, err)
			}
		})
	}
	for option, listsLinks := range map[string]bool{"false": true, "true": false} {
		if names, err := files.Names(t.Context(), wire.Location{Connection: connect(t, "local", t.TempDir(), map[string]string{"copy_links": option})}); err != nil || names.ListsLinks != listsLinks {
			t.Errorf("copy_links=%s: %+v, %v", option, names, err)
		}
	}
	for name, to := range map[string]*target{"memory": memory(t), "s3": s3Bucket(t, nil, nil)} {
		for _, path := range []string{"", "one/two", "one/two"} {
			if err := files.MakeFolder(t.Context(), to.at(path)); err != nil {
				t.Errorf("%s: %q: %v", name, path, err)
			}
		}
		if names, err := files.Names(t.Context(), to.at("")); err != nil || !names.VirtualFolders {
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

// rclone writes into its log what it cannot copy. The plain names of an encrypted folder stay out of there.
func TestNameOfASourceInTheLog(t *testing.T) {
	disk, other := localDisk(t), localDisk(t)
	disk.write("letter.txt", "Dear")
	vault := throughRclone(t, connect(t, "crypt", "", map[string]string{"remote": disk.id + ":" + disk.root + "/vault", "password": obscure.MustObscure("crypt-pass-1")}))
	vault.write("letter.txt", "Dear")
	for id, want := range map[string]string{
		disk.id: "letter.txt",
		connect(t, "union", "", map[string]string{"upstreams": vault.id + ": " + other.id + ":" + other.root}): "",
		connect(t, "chunker", "", map[string]string{"remote": vault.id + ":"}):                                 "",
	} {
		if got := withBackend(t, id, func(b *rcl.Backend) string {
			o, _, err := b.Find(t.Context(), "letter.txt")
			if err != nil {
				t.Fatal(err)
			}
			return fmt.Sprint(newSource(t.Context(), o, b, "i1"))
		}); got != want {
			t.Errorf("%s: got %q, want %q", id, got, want)
		}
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
		r := &reading{ReadCloser: io.NopCloser(strings.NewReader(text)), want: 5, hasher: hasher, proof: sha256.New()}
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
		r := &reading{ReadCloser: io.NopCloser(growing{strings.NewReader("12345")}), want: want, hasher: hasher, proof: sha256.New()}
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

// bursting is a file that ends the program of whoever reads it, as rclone does with some damaged files of a compress.
type bursting struct{ *object.MemoryObject }

func (b bursting) Open(context.Context, ...fs.OpenOption) (io.ReadCloser, error) {
	return io.NopCloser(b), nil
}

func (bursting) Read([]byte) (int, error) { panic("slice bounds out of range") }

func TestSourceThatPanics(t *testing.T) {
	s := &source{Object: bursting{object.NewMemoryObject("a", time.Now(), []byte("content"))}, retries: 1, sums: hash.NewHashSet(proof)}
	for _, options := range [][]fs.OpenOption{nil, {&fs.RangeOption{Start: 1, End: 3}}} {
		in, err := s.Open(t.Context(), options...)
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			n, err := in.Read(make([]byte, 5))
			if wantCode(t, err, wire.CodeRemoteError); n != 0 {
				t.Errorf("got %d bytes", n)
			}
		}
	}
}

// brokenFile is a file at a server whose line breaks in the middle of it.
type brokenFile struct {
	*object.MemoryObject
	err error
}

func (f brokenFile) Open(context.Context, ...fs.OpenOption) (io.ReadCloser, error) {
	half := f.Content()[:f.Size()/2]
	return io.NopCloser(io.MultiReader(bytes.NewReader(half), iotest.ErrReader(f.err))), nil
}

// The library for SFTP says "connection lost: EOF" of a line that has broken. That is not the end of a file which is shorter by now.
func TestBrokenLineIsNoEnd(t *testing.T) {
	lost := fmt.Errorf("connection lost: %w", io.EOF)
	s := &source{Object: brokenFile{object.NewMemoryObject("a", time.Now(), []byte("content")), lost}, retries: 1, sums: hash.NewHashSet(proof)}
	in, err := s.Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if text, err := io.ReadAll(in); !errors.Is(err, lost) || string(text) != "con" {
		t.Errorf("got %q, %v", text, err)
	}
}

// A chunker and a compress note the hash of a file beside it, and do not compare it when somebody reads the file.
func TestDamagedSourceWithANote(t *testing.T) {
	t.Parallel()
	files, disk, s3 := New(runtime), localDisk(t), memory(t)
	sftp, _ := sftpServer(t, testssh.Config{}) // which knows no hash
	content := text(100_000)
	sealed := string(password(1).seal([]byte(content), make([]byte, 24)))
	number := regexp.MustCompile(`[0-9a-f]{32}`)
	for _, base := range []*target{disk, sftp} {
		remote := base.id + ":" + base.root + "/"
		chunks := connect(t, "chunker", "", map[string]string{"remote": remote + "chunks", "chunk_size": "30k"})
		small := connect(t, "compress", "", map[string]string{"remote": remote + "small"})
		for _, id := range []string{chunks, small} {
			throughRclone(t, id).write("a", content)
			throughRclone(t, id).write("sealed", sealed)
		}
		both := connect(t, "union", "", map[string]string{"upstreams": chunks + ": " + remote + "small"})
		between := connect(t, "union", "", map[string]string{"upstreams": small + ": " + remote + "none"})
		over := connect(t, "chunker", "", map[string]string{"remote": between + ":"}) // which leaves a small file as it is
		for id, note := range map[string]string{chunks: "chunks/a", small: "small/a.json", both: "chunks/a", over: "small/a.json"} {
			from := throughRclone(t, id)
			copyTo(t, files, from.at("a"), disk.at("good "+id))
			disk.wantFile(t, "good "+id, content)
			u := newUpload(t, files, from.at("sealed"), disk.at("opened "+id))
			u.Turn = turn(1, 0) // as for an encrypted folder on it
			if _, err := files.Upload(t.Context(), u, ignore); err != nil {
				t.Errorf("%s: %v", note, err)
			}
			disk.wantFile(t, partial(u), content)
			before, _ := base.read(note)
			base.write(note, number.ReplaceAllString(before, strings.Repeat("0", 32)))
			runtime.Invalidate(id)
			for _, to := range []*target{disk, s3} {
				for _, seals := range []password{0, 2} {
					u := newUpload(t, files, from.at("a"), to.at("copy"))
					u.Turn = turn(0, seals)
					if seals == 0 {
						u.Turn = nil
					}
					_, err := files.Upload(t.Context(), u, ignore)
					if err == nil || !strings.Contains(err.Error(), "damaged at the source") {
						t.Errorf("%s: got %v", note, err)
					}
					if err := files.Discard(t.Context(), u); err != nil {
						t.Error(err)
					}
					to.wantNone(t, "copy", partial(u))
				}
			}
			base.write(note, before)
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
		{wire.Entry{Size: size(1), MTime: at(0)}, wire.Entry{Size: size(1), MTime: at(stepOfDisk)}, false, true},
		{wire.Entry{Size: size(1), MTime: at(time.Second)}, wire.Entry{Size: size(1), MTime: at(0)}, false, false},
		{wire.Entry{Size: size(1), MTime: at(0), Stamp: "a"}, wire.Entry{Size: size(1), MTime: at(0), Stamp: "b"}, false, false},
		{wire.Entry{Size: size(1), MTime: at(0), Stamp: "a"}, wire.Entry{Size: size(1), MTime: at(0)}, true, true},
	} {
		if got := isSame(disk, test.a, test.b); got != test.disk {
			t.Errorf("%d on disk: %v", i, got)
		}
		if got := isSame(seconds, test.a, test.b); got != test.seconds {
			t.Errorf("%d with seconds: %v", i, got)
		}
	}
}
