package transfer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/fs/hash"
	"github.com/rclone/rclone/fs/object"
)

// The backend "teststore" is a wrapper around memory for what no real one does on demand.
type testStore struct {
	fs.Fs
	features fs.Features
	ids      bool
	*storeHooks
}

type storeHooks struct {
	mu sync.Mutex
	// nearEnd runs before the store has the last 100 kB of an upload.
	nearEnd func(f fs.Fs, name string)
	// store can change the data of an upload before it is stored.
	store func(data []byte)
	// after runs when an upload has ended, and can replace its error.
	after func(f fs.Fs, name string, err error) error
	last  map[string]string // the ids, by path
}

var storeHooksOf sync.Map // by the name of the connection

func init() {
	fs.Register(&fs.RegInfo{Name: "teststore", Description: "test", Options: fs.Options{
		{Name: "visible", Default: false}, // shows half-written files
		{Name: "bare", Default: false},    // has neither hashes nor ids
		{Name: "ids", Default: false},
	}, NewFs: func(ctx context.Context, name, root string, m configmap.Mapper) (fs.Fs, error) {
		f, err := fs.NewFs(ctx, ":memory:"+root)
		if err != nil {
			return nil, err
		}
		isOn := func(option string) bool { value, _ := m.Get(option); return value == "true" }
		s := &testStore{Fs: f, features: *f.Features(), ids: isOn("ids"), storeHooks: &storeHooks{last: map[string]string{}}}
		s.features.PartialUploads, s.features.SlowHash = isOn("visible"), isOn("bare")
		s.features.PutStream = nil // and Copy stays, because chunker needs it
		storeHooksOf.Store(name, s.storeHooks)
		return s, nil
	}})
}

func (s *testStore) Features() *fs.Features { return &s.features }

// withID is an object with an id, which is another one for each upload.
type withID struct {
	fs.Object
	id string
}

func (o withID) ID() string { return o.id }

func (s *testStore) object(o fs.Object, err error) (fs.Object, error) {
	if err != nil || !s.ids {
		return o, err
	}
	return withID{o, s.last[o.Remote()]}, nil
}

func (s *testStore) NewObject(ctx context.Context, path string) (fs.Object, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.object(s.Fs.NewObject(ctx, path))
}

func (s *testStore) Put(ctx context.Context, in io.Reader, src fs.ObjectInfo, options ...fs.OpenOption) (fs.Object, error) {
	data := make([]byte, max(src.Size()-100_000, 0))
	if _, err := io.ReadFull(in, data); err != nil {
		return nil, err
	}
	if s.nearEnd != nil {
		s.nearEnd(s.Fs, src.Remote())
	}
	rest, err := io.ReadAll(in)
	if err != nil {
		return nil, err
	}
	data = append(data, rest...)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.store != nil {
		s.store(data)
	}
	o, err := s.Fs.Put(ctx, bytes.NewReader(data), src, options...)
	s.last[src.Remote()] = fmt.Sprint(number.Add(1))
	o, err = s.object(o, err)
	if s.after != nil {
		err = s.after(s.Fs, src.Remote(), err)
		s.last[src.Remote()] += " or later"
	}
	return o, err
}

func openTestStore(t testing.TB, options map[string]string) (*target, *storeHooks) {
	t.Helper()
	g := memory(t) // for a name that is free
	root, err := connections.Connection(g.id)
	if err != nil {
		t.Fatal(err)
	}
	g = throughRclone(t, connect(t, "teststore", root.Root, options))
	g.wantNone(t, "x") // opens it
	hooks, _ := storeHooksOf.Load(g.id)
	return g, hooks.(*storeHooks)
}

// The engine ends after an upload went directly to its final name, and before it has said so.
func TestInterruptedDirectUpload(t *testing.T) {
	t.Parallel()
	source := localDisk(t)
	content, other := text(1000), text(1000)
	source.write("a", content)
	s3 := s3Bucket(t, nil, nil)
	mem := memory(t)

	t.Run("with a marker", func(t *testing.T) {
		u := newUpload(t, New(runtime), source.at("a"), s3.at("a"))
		if _, err := New(runtime).Upload(t.Context(), u, ignore); err != nil {
			t.Fatal(err)
		}
		// It is complete, and its source may be gone, so the marker is no reason to delete it.
		discard := func() {
			t.Helper()
			if err := New(runtime).Discard(t.Context(), u); err != nil {
				t.Error(err)
			}
		}
		discard()
		s3.wantFile(t, "a", content)
		// The next attempt has another id, and sees that the copy is there already.
		next := u
		next.Item += "x"
		for _, u := range []queue.Upload{next, u} {
			if r, err := New(runtime).Upload(t.Context(), u, ignore); err != nil || !r.Committed || r.Verified != "hash:md5" {
				t.Errorf("%+v, %v", r, err)
			}
		}
		// The user has changed the file since, with a program that keeps the marker.
		name := filepath.Join(s3.root, "a")
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		s3.write("a", other)
		if err := os.Chtimes(name, info.ModTime(), info.ModTime()); err != nil { // or the server forgets the marker
			t.Fatal(err)
		}
		if marked := withBackend(t, s3.id, func(b *rcl.Backend) bool {
			o, err := lookAt(t.Context(), b, "a")
			if err != nil || o == nil {
				return false
			}
			marked, err := isMarked(t.Context(), b, o, u.Item)
			return marked && err == nil
		}); !marked {
			t.Fatal("the marker is gone, so this tests nothing")
		}
		discard()
		_, err = New(runtime).Upload(t.Context(), next, ignore)
		wantExists(t, err)
		s3.wantFile(t, "a", other)
	})
	t.Run("without", func(t *testing.T) {
		u := newUpload(t, New(runtime), source.at("a"), mem.at("a"))
		if _, err := New(runtime).Upload(t.Context(), u, ignore); err != nil {
			t.Fatal(err)
		}
		// It is complete, and nobody knows whose it is.
		if err := New(runtime).Discard(t.Context(), u); err != nil {
			t.Error(err)
		}
		mem.wantFile(t, "a", content)
		var steps []queue.Progress
		if r, err := New(runtime).Upload(t.Context(), u, func(p queue.Progress) { steps = append(steps, p) }); err != nil || !r.Committed || r.Verified != "readback" {
			t.Errorf("%+v, %v", r, err)
		}
		if len(steps) < 2 || steps[0].State != wire.ItemCopying || steps[len(steps)-1].State != wire.ItemVerifying {
			t.Errorf("no answer from the source before the comparison: %+v", steps)
		}
		mem.write("a", other)
		if _, err := New(runtime).Upload(t.Context(), u, ignore); err != queue.ErrExists {
			t.Errorf("%v", err)
		}
		if err := New(runtime).Discard(t.Context(), u); err != nil {
			t.Error(err)
		}
		mem.wantFile(t, "a", other)
	})
}

// What an upload does about a bad file under its final name, in a store without markers.
func TestFailedDirectUpload(t *testing.T) {
	t.Parallel()
	source := localDisk(t)
	content, other := text(1000), text(1000)
	source.write("a", content)
	replace := func(content string) func(f fs.Fs, name string, err error) error {
		return func(f fs.Fs, name string, err error) error {
			o, findErr := f.NewObject(context.Background(), name)
			if findErr == nil {
				findErr = o.Update(context.Background(), strings.NewReader(content), fs.NewOverrideRemote(o, name))
			}
			return errors.Join(err, findErr)
		}
	}
	for name, options := range map[string]map[string]string{
		"whole files":        nil,
		"visible":            {"visible": "true"},
		"visible and unsure": {"visible": "true", "bare": "true"},
		"unsure":             {"bare": "true"},
		"ids":                {"ids": "true"},
	} {
		t.Run(name, func(t *testing.T) {
			to, hooks := openTestStore(t, options)
			files := New(runtime)
			copyTo(t, files, source.at("a"), to.at("good"))
			to.wantFile(t, "good", content)

			// Somebody replaces the file, or the store breaks it. Without a proof that it is
			// ours, it stays.
			u := newUpload(t, files, source.at("a"), to.at("a"))
			hooks.after = replace(other)
			if _, err := files.Upload(t.Context(), u, ignore); !errors.Is(err, errDiffers) {
				t.Errorf("%v", err)
			}
			to.wantFile(t, "a", other)
			hooks.after = nil
			err := files.Discard(t.Context(), u)
			if options["bare"] != "" {
				wantCode(t, err, wire.CodeRemoteError) // somebody has to look at it
			} else if err != nil {
				t.Error(err)
			}
			to.wantFile(t, "a", other)
			if _, err := files.Upload(t.Context(), u, ignore); err != queue.ErrExists {
				t.Errorf("%v", err)
			}

			// The store itself breaks the file.
			u = newUpload(t, files, source.at("a"), to.at("broken"))
			hooks.store = func(data []byte) { data[500] ^= 1 }
			if _, err := files.Upload(t.Context(), u, ignore); !errors.Is(err, errDiffers) {
				t.Errorf("%v", err)
			}
			hooks.store = nil
			if options["bare"] == "" {
				to.wantNone(t, "broken")
			} else if _, ok := to.read("broken"); !ok {
				t.Error("deleted without a proof")
			}

			// The source changes meanwhile. The copy is a good one of the old version, and only
			// an id tells it from the same copy made by somebody else.
			source.write("b", content)
			u = newUpload(t, files, source.at("b"), to.at("b"))
			hooks.store = func([]byte) {
				source.write("b", other)
				later := time.Now().Add(time.Hour)
				if err := os.Chtimes(filepath.Join(source.root, "b"), later, later); err != nil {
					t.Error(err)
				}
			}
			if _, err := files.Upload(t.Context(), u, ignore); !errors.Is(err, errChanged) {
				t.Errorf("%v", err)
			}
			hooks.store = nil
			err = files.Discard(t.Context(), u)
			if options["ids"] != "" {
				to.wantNone(t, "b")
				if err != nil {
					t.Error(err)
				}
			} else {
				to.wantFile(t, "b", content)
				wantCode(t, err, wire.CodeRemoteError)
			}

			// The source is deleted meanwhile, so this may be the last copy.
			source.write("last", content)
			u = newUpload(t, files, source.at("last"), to.at("last"))
			hooks.store = func([]byte) {
				if err := os.Remove(filepath.Join(source.root, "last")); err != nil {
					t.Error(err)
				}
			}
			_, err = files.Upload(t.Context(), u, ignore)
			wantCode(t, err, wire.CodePathNotFound)
			hooks.store = nil
			wantCode(t, files.Discard(t.Context(), u), wire.CodeRemoteError)
			to.wantFile(t, "last", content)

			// The answer to the upload is lost.
			u = newUpload(t, files, source.at("a"), to.at("c"))
			hooks.after = func(fs.Fs, string, error) error { return io.ErrUnexpectedEOF }
			if _, err := files.Upload(t.Context(), u, ignore); err == nil {
				t.Error("no error")
			}
			hooks.after = nil
			to.wantFile(t, "c", content)
			if r, err := files.Upload(t.Context(), u, ignore); err != nil || !r.Committed {
				t.Errorf("%+v, %v", r, err)
			}
		})
	}
}

// S3 can refuse an upload if the name has been taken since the engine has looked.
func TestConditionalUpload(t *testing.T) {
	t.Parallel()
	source := localDisk(t)
	for name, size := range map[string]int{"small": 1000, "in parts": 11 << 20} {
		content, other := text(size), text(500)
		source.write(name, content)
		var before, after func(root string, w http.ResponseWriter, r *http.Request) bool // whether it has answered
		var mu sync.Mutex
		to := s3Bucket(t, map[string]string{"upload_cutoff": "5Mi", "chunk_size": "5Mi"}, func(root string, next http.Handler, w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			before, after := before, after
			mu.Unlock() // the engine may ask something else before this request has ended
			// The request that makes the object appear.
			last := r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/a") && !r.URL.Query().Has("partNumber") ||
				r.Method == http.MethodPost && r.URL.Query().Has("uploadId")
			if last && before != nil && before(root, w, r) {
				return
			}
			if last && after != nil {
				next.ServeHTTP(discardResponse{http.Header{}}, r)
				after(root, w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
		set := func(change func()) {
			mu.Lock()
			defer mu.Unlock()
			change()
		}
		// theirs is a file of somebody else that appears as a whole, also if the same request comes twice.
		dir := t.TempDir()
		theirs := func(root string) {
			from, err := os.CreateTemp(dir, "")
			if err == nil {
				_, err = from.WriteString(other)
				err = errors.Join(err, from.Close(), os.Rename(from.Name(), filepath.Join(root, "a")))
			}
			if err != nil {
				t.Error(err)
			}
		}
		files := New(runtime)
		u := newUpload(t, files, source.at(name), to.at("a"))

		t.Run(name+", taken meanwhile", func(t *testing.T) {
			set(func() {
				before = func(root string, _ http.ResponseWriter, _ *http.Request) bool { theirs(root); return false }
			})
			_, err := files.Upload(t.Context(), u, ignore)
			wantExists(t, err)
			to.wantFile(t, "a", other)
			if err := files.Discard(t.Context(), u); err != nil {
				t.Error(err)
			}
			to.wantFile(t, "a", other)
		})
		set(func() { before = nil })
		if err := os.Remove(filepath.Join(to.root, "a")); err != nil {
			t.Fatal(err)
		}
		t.Run(name+", answer lost", func(t *testing.T) {
			set(func() {
				after = func(string, http.ResponseWriter, *http.Request) bool {
					set(func() { after = nil })
					panic(http.ErrAbortHandler) // closes the connection
				}
			})
			// rclone asks again after some requests. Then the server refuses, because the
			// file is there already.
			var r queue.Receipt
			retry(t, func() (err error) { r, err = files.Upload(t.Context(), u, ignore); return err })
			if !r.Committed || after != nil {
				t.Errorf("%+v", r)
			}
			to.wantFile(t, "a", content)
		})
		if err := os.Remove(filepath.Join(to.root, "a")); err != nil {
			t.Fatal(err)
		}
		t.Run(name+", conditions unknown", func(t *testing.T) {
			var refused atomic.Int64
			set(func() {
				before = func(_ string, w http.ResponseWriter, r *http.Request) bool {
					if r.Header.Get("If-None-Match") == "" {
						return false
					}
					refused.Add(1)
					w.WriteHeader(http.StatusNotImplemented)
					_, _ = io.WriteString(w, `<Error><Code>NotImplemented</Code></Error>`)
					return true
				}
			})
			r, err := files.Upload(t.Context(), u, ignore)
			if err != nil || !r.Committed || refused.Load() == 0 {
				t.Errorf("%+v, %v, refused %d times", r, err, refused.Load())
			}
			to.wantFile(t, "a", content)

			// The second try needs another look at the name.
			unknown := before
			set(func() {
				before = func(root string, w http.ResponseWriter, r *http.Request) bool {
					if !unknown(root, w, r) {
						return false
					}
					theirs(root)
					return true
				}
			})
			if err := os.Remove(filepath.Join(to.root, "a")); err != nil {
				t.Fatal(err)
			}
			_, err = files.Upload(t.Context(), u, ignore)
			wantExists(t, err)
			to.wantFile(t, "a", other)
		})
	}
}

type discardResponse struct{ header http.Header }

func (d discardResponse) Header() http.Header       { return d.header }
func (discardResponse) Write(p []byte) (int, error) { return len(p), nil }
func (discardResponse) WriteHeader(int)             {}

// Wrappers do not say everything about what is below them.
func TestWrappers(t *testing.T) {
	t.Parallel()
	source := localDisk(t)
	content := text(100_000)
	source.write("a", content)
	base, _ := sftpServer(t, testssh.Config{HasSums: true})
	mem, s3 := memory(t), s3Bucket(t, nil, nil)
	bucket, err := connections.Connection(s3.id)
	if err != nil {
		t.Fatal(err)
	}
	memRoot, err := connections.Connection(mem.id)
	if err != nil {
		t.Fatal(err)
	}
	crypt := func(remote string) *target {
		return throughRclone(t, connect(t, "crypt", "", map[string]string{"remote": remote, "password": obscure.MustObscure("crypt-pass-1")}))
	}
	for name, test := range map[string]struct {
		to     *target
		direct bool
		folder string
	}{
		"crypt over sftp":     {crypt(base.id + ":/crypt"), false, ""},
		"crypt over s3":       {crypt(s3.id + ":" + bucket.Root), true, ""},
		"chunker over s3":     {throughRclone(t, connect(t, "chunker", "", map[string]string{"remote": s3.id + ":" + bucket.Root + "/chunks", "chunk_size": "30k"})), true, ""},
		"chunker over sftp":   {throughRclone(t, connect(t, "chunker", "", map[string]string{"remote": base.id + ":/chunks", "chunk_size": "30k"})), false, ""},
		"crypt over memory":   {crypt(mem.id + ":" + memRoot.Root + "/crypt"), true, ""},
		"chunker over memory": {throughRclone(t, connect(t, "chunker", "", map[string]string{"remote": mem.id + ":" + memRoot.Root + "/chunks", "chunk_size": "30k"})), true, ""},
		"compress over sftp":  {throughRclone(t, connect(t, "compress", "", map[string]string{"remote": base.id + ":/compressed"})), false, ""},
		"combine": {throughRclone(t, connect(t, "combine", "", map[string]string{
			"upstreams": "sftp=" + base.id + ":/combined memory=" + mem.id + ":" + memRoot.Root,
		})), false, "sftp/"},
	} {
		t.Run(name, func(t *testing.T) {
			files := New(runtime)
			for _, folder := range []string{"crypt", "chunks", "compressed", "combined"} {
				if err := files.MakeFolder(t.Context(), base.at(folder)); err != nil {
					t.Fatal(err)
				}
			}
			u := newUpload(t, files, source.at("a"), test.to.at(test.folder+"a"))
			r, err := files.Upload(t.Context(), u, ignore)
			if err != nil {
				t.Fatal(err)
			}
			if r.Verified != "readback" || r.Committed != test.direct {
				t.Errorf("receipt %+v", r)
			}
			if err := files.Commit(t.Context(), u, r); err != nil {
				t.Fatal(err)
			}
			test.to.wantFile(t, test.folder+"a", content)
			u.Item += "x"
			_, err = files.Upload(t.Context(), u, ignore)
			if err == nil && test.direct {
				return // it is the same content, whoever has put it there
			}
			wantExists(t, err)
		})
	}
}

// Hashes that a client can have sent prove nothing. Everything that is not in the list is
// read back.
func TestServerHash(t *testing.T) {
	t.Parallel()
	server, _ := sftpServer(t, testssh.Config{HasSums: true})
	for _, test := range []struct {
		id   string
		want hash.Type
	}{
		{server.id, hash.MD5},
		{s3Bucket(t, nil, nil).id, hash.MD5},
		{localDisk(t).id, hash.None},
		{memory(t).id, hash.None}, // it has an MD5, but it is not in the list
		{connect(t, "hasher", "", map[string]string{"remote": server.id + ":"}), hash.None},
		{connect(t, "alias", "", map[string]string{"remote": server.id + ":"}), hash.MD5},
	} {
		c, err := connections.Connection(test.id)
		if err != nil {
			t.Fatal(err)
		}
		if got := withBackend(t, test.id, serverHash); got != test.want {
			t.Errorf("%s: %v, want %v", c.Type, got, test.want)
		}
		if c.Type == "hasher" {
			runtime.Invalidate(c.ID)
		}
	}
}

// Most object stores cannot refuse an upload when it ends, and what S3 can refuse is not always
// the object that gets the name. An upload can last for hours, so the engine looks at the name
// again before it sends the last bytes.
func TestNameIsTakenDuringUpload(t *testing.T) {
	t.Parallel()
	source := localDisk(t)
	source.write("a", text(11<<20)) // rclone would read ahead in a file of this size
	store, _ := openTestStore(t, nil)
	var take func(root string) // stores another file, once
	var stored string          // the name of that file
	var completed atomic.Int64 // requests that would make our own file appear there
	bucket := s3Bucket(t, map[string]string{"upload_cutoff": "5Mi", "chunk_size": "5Mi", "upload_concurrency": "1"}, func(root string, next http.Handler, w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && r.ContentLength > 1000 { // a part of the file
			take(root)
		}
		if part := r.URL.Query().Has("partNumber"); strings.HasSuffix(r.URL.Path, "/"+stored) &&
			(r.Method == http.MethodPut && !part || r.Method == http.MethodPost && r.URL.Query().Has("uploadId")) {
			completed.Add(1)
		}
		next.ServeHTTP(w, r)
	})
	rootOf := func(g *target) string {
		c, err := connections.Connection(g.id)
		if err != nil {
			t.Fatal(err)
		}
		return g.id + ":" + c.Root
	}
	files := New(runtime)
	for _, base := range []*target{store, bucket} {
		for _, test := range []struct {
			wrapper, stored string
			options         map[string]string
		}{
			{"", "a", nil},
			{"crypt", "a.bin", map[string]string{"password": obscure.MustObscure("crypt-pass-1"), "filename_encryption": "off"}},
			{"chunker", "a", map[string]string{"chunk_size": "1Mi"}},
			{"compress", "a", nil},
		} {
			id, name := base.id, fmt.Sprintf("%s over %s", test.wrapper, base.id)
			if test.wrapper != "" {
				options := map[string]string{"remote": rootOf(base)}
				maps.Copy(options, test.options)
				id = connect(t, test.wrapper, "", options)
			}
			_, err := files.Names(t.Context(), wire.Location{Connection: id}) // a wrapper opens the store again
			if test.wrapper == "compress" {
				// It would delete the other file, whatever the engine does.
				wantCode(t, err, wire.CodeOptionDenied)
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			stored = test.stored
			var once sync.Once
			take = func(root string) {
				once.Do(func() {
					if err := os.WriteFile(filepath.Join(root, test.stored), []byte("other"), 0o600); err != nil {
						t.Error(err)
					}
				})
			}
			hooks, _ := storeHooksOf.Load(store.id)
			hooks.(*storeHooks).nearEnd = func(f fs.Fs, _ string) {
				once.Do(func() {
					time.Sleep(50 * time.Millisecond) // time to read ahead
					info := object.NewStaticObjectInfo(test.stored, time.Now(), 5, true, nil, nil)
					if _, err := f.Put(context.Background(), strings.NewReader("other"), info); err != nil {
						t.Error(err)
					}
				})
			}
			u := newUpload(t, files, source.at("a"), wire.Location{Connection: id, Path: "a"})
			if _, err := files.Upload(t.Context(), u, ignore); err != queue.ErrExists {
				t.Errorf("%s: %v", name, err)
			}
			if err := files.Discard(t.Context(), u); err != nil {
				t.Errorf("%s: %v", name, err)
			}
			base.wantFile(t, test.stored, "other")
			// The server has not even had to refuse anything, and it has no part of our file.
			if listing, err := files.List(t.Context(), base.at("")); err != nil || len(listing.Entries) != 1 {
				t.Errorf("%s: the target has %+v, %v", name, listing.Entries, err)
			}
			if n := completed.Load(); n != 0 {
				t.Errorf("%s: %d requests for our own file", name, n)
			}
			if err := removeFrom(t, base, test.stored); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func removeFrom(t *testing.T, g *target, path string) error {
	return withBackend(t, g.id, func(b *rcl.Backend) error {
		o, err := b.Fs.NewObject(t.Context(), path)
		if err != nil {
			return err
		}
		return o.Remove(t.Context())
	})
}

// What this process has seen right after an upload is what it may delete, and nothing else.
func TestDiscardAfterUpload(t *testing.T) {
	t.Parallel()
	source := localDisk(t)
	content := text(1000)
	for _, meanwhile := range []string{"nothing", "file changed", "source deleted"} {
		source.write("a", content)
		var stored atomic.Int64 // when, in seconds
		to := s3Bucket(t, nil, func(_ string, next http.Handler, w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodHead:
				// As from Amazon for an upload in parts: no hash, and the time of the upload.
				answer := httptest.NewRecorder()
				next.ServeHTTP(answer, r)
				maps.Copy(w.Header(), answer.Header())
				if answer.Code == http.StatusOK {
					w.Header().Set("ETag", `"0123456789abcdef0123456789abcdef-3"`)
					w.Header().Set("Last-Modified", time.Unix(stored.Load(), 0).UTC().Format(http.TimeFormat))
				}
				w.WriteHeader(answer.Code)
			case http.MethodGet:
				w.WriteHeader(http.StatusForbidden) // so the copy cannot be proven
			default:
				next.ServeHTTP(w, r)
			}
		})
		stored.Store(1_700_000_000)
		files := New(runtime)
		u := newUpload(t, files, source.at("a"), to.at("a"))
		if _, err := files.Upload(t.Context(), u, ignore); err == nil {
			t.Fatal("not proven, but no error")
		}
		to.wantFile(t, "a", content)
		switch meanwhile {
		case "file changed":
			stored.Add(1)
		case "source deleted":
			if err := os.Remove(filepath.Join(source.root, "a")); err != nil {
				t.Fatal(err)
			}
		}
		err := files.Discard(t.Context(), u)
		if meanwhile == "source deleted" {
			wantCode(t, err, wire.CodeRemoteError)
		} else if err != nil {
			t.Error(err)
		}
		if meanwhile == "nothing" {
			to.wantNone(t, "a")
		} else {
			to.wantFile(t, "a", content)
		}
	}
}

// Some servers describe the same file in another way each time. If the copy is an old version,
// nobody may take it for a good one, and somebody has to know that it is still there.
func TestBadCopyThatLooksDifferent(t *testing.T) {
	t.Parallel()
	source := localDisk(t)
	content := text(1000)
	source.write("a", content)
	var stored atomic.Int64
	stored.Store(1_700_000_000)
	to := s3Bucket(t, nil, func(_ string, next http.Handler, w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			next.ServeHTTP(w, r)
			if r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/a") { // and not the bucket
				source.write("a", content+"more")
			}
			return
		}
		answer := httptest.NewRecorder()
		next.ServeHTTP(answer, r)
		maps.Copy(w.Header(), answer.Header())
		if answer.Code == http.StatusOK {
			w.Header().Set("Last-Modified", time.Unix(stored.Add(1), 0).UTC().Format(http.TimeFormat))
		}
		w.WriteHeader(answer.Code)
	})
	files := New(runtime)
	u := newUpload(t, files, source.at("a"), to.at("a"))
	if _, err := files.Upload(t.Context(), u, ignore); !errors.Is(err, errChanged) {
		t.Fatalf("got %v, want errChanged", err)
	}
	for range 2 { // the queue asks again after a pause
		wantCode(t, files.Discard(t.Context(), u), wire.CodeRemoteError)
	}
	to.wantFile(t, "a", content)
}

// A store has all of an encrypted empty file before anybody looks for its end. So the last look at the name comes before that, or
// it finds the new file itself.
func TestEmptyFileIntoAnEncryptedStore(t *testing.T) {
	t.Parallel()
	const theirs = "of somebody else"
	store, f := storeWithFront(t, nil)
	f.server.Set(func(w *s3test.Switches) { w.IgnoresNew = true })
	to := encrypted(t, store)
	from, files := localDisk(t), New(runtime)
	from.write("empty", "")
	copyTo(t, files, from.at("empty"), to.at("docs/new"))
	to.wantFile(t, "docs/new", "")

	looks := 0
	f.set(func(r *http.Request) mishap {
		if r.Method == http.MethodHead && strings.HasSuffix(r.URL.Path, "/docs/late.bin") {
			if looks++; looks == 2 {
				f.server.Put("x/docs/late.bin", theirs)
			}
		}
		return noMishap
	})
	_, err := files.Upload(t.Context(), newUpload(t, files, from.at("empty"), to.at("docs/late")), ignore)
	wantExists(t, err)
	if got := f.server.Objects()["x/docs/late.bin"]; got != theirs || looks < 2 {
		t.Errorf("after %d looks there is %q", looks, got)
	}

	// A program writes the first line during a look. What the store has got then goes again.
	for look := 1; ; look++ {
		from.write("log", "")
		name, looks := fmt.Sprint("docs/log ", look), 0
		f.set(func(r *http.Request) mishap {
			if r.Method == http.MethodHead && strings.HasSuffix(r.URL.Path, name+".bin") {
				if looks++; looks == look {
					from.write("log", "the first line")
				}
			}
			return noMishap
		})
		u := newUpload(t, files, from.at("log"), to.at(name))
		_, err := files.Upload(t.Context(), u, ignore)
		if looks < look {
			if look <= 2 {
				t.Errorf("there were only %d looks", looks)
			}
			break
		}
		if err == nil {
			t.Errorf("look %d: an old version was copied", look)
		}
		if err := files.Discard(t.Context(), u); err != nil {
			t.Error(err)
		}
		if got, isThere := f.server.Objects()["x/"+name+".bin"]; isThere {
			t.Errorf("look %d: %q is left", look, got)
		}
	}
}

// encrypted is a connection that encrypts what is in the files of a store, but not their names: they only end with ".bin".
func encrypted(t testing.TB, store *target) *target {
	t.Helper()
	c, err := connections.Connection(store.id)
	if err != nil {
		t.Fatal(err)
	}
	return throughRclone(t, connect(t, "crypt", "", map[string]string{
		"remote": store.id + ":" + c.Root + "/x", "password": obscure.MustObscure("crypt-pass-1"), "filename_encryption": "off",
	}))
}
