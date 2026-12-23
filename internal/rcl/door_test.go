package rcl

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"golang.org/x/crypto/ssh"
)

func TestUse(t *testing.T) {
	r, s := testRuntime(t, nil)
	s.add("c_1", "memory", nil)
	s.add("c_2", "local", nil)
	s.add("c_bad", "sftp", map[string]string{"host": "127.0.0.1", "port": "1", "user": "x"})
	calls := func(id string) int {
		r.mu.Lock()
		defer r.mu.Unlock()
		return len(r.generations[id].current.calls)
	}
	for _, ids := range [][]string{{"c_1", "c_2"}, {"c_2", "c_1"}, {"c_1", "c_1"}, {"c_2"}} {
		err := r.Use(t.Context(), ids, func(_ context.Context, backends []*Backend) error {
			for i, b := range backends {
				if b.Fs.Name() != ids[i] || calls(ids[i]) == 0 {
					t.Errorf("%v: backend %d is %s with %d calls", ids, i, b.Fs.Name(), calls(ids[i]))
				}
			}
			return nil
		})
		if err != nil {
			t.Error(err)
		}
	}
	// If one cannot be opened, the other is free again.
	err := r.Use(t.Context(), []string{"c_1", "c_bad"}, func(context.Context, []*Backend) error {
		t.Error("called without a backend")
		return nil
	})
	if err == nil {
		t.Error("no error")
	}
	if calls("c_1") != 0 || calls("c_2") != 0 {
		t.Errorf("%d and %d calls are left", calls("c_1"), calls("c_2"))
	}
	broken := errors.New("broken")
	err = r.Use(t.Context(), []string{"c_1"}, func(context.Context, []*Backend) error { return broken })
	if wantCode(t, err, wire.CodeRemoteError); !errors.Is(err, broken) {
		t.Errorf("the cause is lost: %v", err)
	}
}

// The time limit of a transfer is another one than that of an API call.
func TestUseTimeLimit(t *testing.T) {
	const (
		limit   = time.Second
		tooLate = 30 * time.Second // then the limit has not worked
	)
	r, s := testRuntime(t, func(l *limits) { l.call, l.transfer = limit/10, limit })
	trustedServer(t, s, "c_1", testssh.Config{})
	// The first call opens the connection, which can take longer than the short limit. Then the
	// attempt goes on without a caller, and a later call finds it.
	for begin := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		err := r.Use(t.Context(), []string{"c_1"}, func(context.Context, []*Backend) error { return nil })
		if err == nil {
			break
		}
		if time.Since(begin) > time.Minute {
			t.Fatal(err)
		}
	}
	// lasts returns after how long a call with these signs of life ends, and its error.
	lasts := func(fn func(ctx context.Context)) (time.Duration, error) {
		ctx, cancel := context.WithTimeout(t.Context(), tooLate)
		defer cancel()
		begin := time.Now()
		err := r.Use(ctx, []string{"c_1"}, func(ctx context.Context, _ []*Backend) error {
			begin = time.Now()
			fn(ctx)
			<-ctx.Done()
			return ctx.Err()
		})
		return time.Since(begin), err
	}
	var wg sync.WaitGroup
	for name, test := range map[string]struct {
		fn    func(ctx context.Context)
		least time.Duration
	}{
		"silent": {func(context.Context) {}, limit},
		"busy": {func(ctx context.Context) {
			for range 5 {
				time.Sleep(limit / 4)
				Progress(ctx)
			}
		}, 9 * limit / 4},
		"patient":           {func(ctx context.Context) { Patience(ctx, 2*limit) }, 3 * limit},
		"no longer patient": {func(ctx context.Context) { Patience(ctx, time.Hour); Progress(ctx) }, limit},
	} {
		wg.Go(func() {
			d, err := lasts(test.fn)
			if wire.CodeOf(err) != wire.CodeRemoteTimeout {
				t.Errorf("%s: %v", name, err)
			}
			if d < test.least || d >= tooLate {
				t.Errorf("%s: ended after %v, want at least %v and less than %v", name, d, test.least, tooLate)
			}
		})
	}
	wg.Wait()
	Progress(t.Context()) // outside of Use, both do nothing
	Patience(t.Context(), time.Hour)
}

// A server can compute a hash for longer than an API call may take. That is no reason to
// replace the backend for others.
func TestSilentTransferIsNotStuck(t *testing.T) {
	r, s := testRuntime(t, func(l *limits) { l.call = 100 * time.Millisecond })
	server := trustedServer(t, s, "c_1", testssh.Config{})
	err := r.Use(t.Context(), []string{"c_1"}, func(context.Context, []*Backend) error {
		time.Sleep(200 * time.Millisecond)
		return openOnly(r, "c_1")
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := server.Connections(); n != 1 {
		t.Errorf("%d connections", n)
	}
}

// Whichever of the two servers has another key, the user is asked about it.
func TestUseWithAChangedKey(t *testing.T) {
	r, s := testRuntime(t, func(l *limits) { l.reprobe = 0 })
	changed := trustedServer(t, s, "c_changed", testssh.Config{})
	trustedServer(t, s, "c_same", testssh.Config{})
	key := testssh.NewKey(t, ssh.KeyAlgoED25519)
	for _, ids := range [][]string{{"c_changed", "c_same"}, {"c_same", "c_changed"}} {
		_ = openOnly(r, "c_changed")
		changed.SetHostKeys(key)
		changed.DropConnections()
		read := func() error {
			return r.Use(t.Context(), ids, func(ctx context.Context, backends []*Backend) error {
				for _, b := range backends {
					if _, err := b.Fs.List(ctx, ""); err != nil {
						return err
					}
				}
				return nil
			})
		}
		var err error
		eventually(t, "the lost connection is noticed", func() bool {
			err = read()
			return wire.CodeOf(err) != wire.CodeRemoteUnreachable
		})
		challenge := wantChallenge(t, err)
		if challenge.Address != changed.Addr() || challenge.Fingerprint != ssh.FingerprintSHA256(key.PublicKey()) {
			t.Errorf("%+v", challenge)
		}
		if err := r.Answer(t.Context(), challenge.ID, true); err != nil {
			t.Fatal(err)
		}
		if err := read(); err != nil {
			t.Error(err)
		}
		key = testssh.NewKey(t, ssh.KeyAlgoED25519)
	}
}

func TestBackend(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := trustedServer(t, s, "c_sftp", testssh.Config{HasSums: true})
	server.Mkdir("/dir")
	server.WriteFile("/dir/file", "content")
	s.add("c_memory", "memory", nil)
	s.add("c_mixed", "combine", map[string]string{"upstreams": "a=c_sftp:/ b=c_memory:bucket"})
	ids := []string{"c_sftp", "c_memory", "c_mixed"}
	err := r.Use(t.Context(), ids, func(ctx context.Context, backends []*Backend) error {
		sftp, memory, mixed := backends[0], backends[1], backends[2]
		partial := func(f fs.Fs) bool { return f.Features().PartialUploads }
		if !sftp.Any(partial) || memory.Any(partial) || !mixed.Any(partial) {
			t.Error("half-written files are visible in sftp, and in what is built on it")
		}
		if n := sftp.Hashes().Count(); n != 2 {
			t.Errorf("%d hashes", n)
		}

		if o, e, err := sftp.Find(ctx, "dir/file"); err != nil || o.Size() != 7 || e.Name != "file" || e.Path != "dir/file" || *e.Size != 7 {
			t.Errorf("%+v, %v", e, err)
		}
		for path, code := range map[string]wire.Code{
			"dir": wire.CodeRemoteError, "dir/gone": wire.CodePathNotFound, "gone/file": wire.CodePathNotFound,
			"": wire.CodeBadRequest, "../file": wire.CodeBadRequest, "dir/": wire.CodeBadRequest,
		} {
			_, _, err := sftp.Find(ctx, path)
			wantCode(t, err, code)
		}
		for path, code := range map[string]wire.Code{"dir/file": wire.CodeNotAFolder, "gone": wire.CodePathNotFound} {
			wantCode(t, sftp.CheckFolder(ctx, path), code)
		}
		for _, path := range []string{"", "dir"} {
			if err := sftp.CheckFolder(ctx, path); err != nil {
				t.Errorf("%q: %v", path, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Error(err)
	}
}

func TestStat(t *testing.T) {
	r, _ := testRuntime(t, nil)
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "folder"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "folder", "file"), []byte("content"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("nowhere", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	root := func(path string) string { return strings.TrimPrefix(filepath.ToSlash(filepath.Join(dir, path)), "/") }

	if e, err := r.Stat(t.Context(), wire.LocalID, ""); err != nil || e.Kind != wire.Folder || e.Path != "" {
		t.Errorf("%+v, %v", e, err)
	}
	if e, err := r.Stat(t.Context(), wire.LocalID, root("folder")); err != nil || e.Kind != wire.Folder || e.Name != "folder" {
		t.Errorf("%+v, %v", e, err)
	}
	file, err := r.Stat(t.Context(), wire.LocalID, root("folder/file"))
	if err != nil || file.Kind != wire.File || *file.Size != 7 || file.MTime == nil {
		t.Errorf("%+v, %v", file, err)
	}
	if e, err := r.Stat(t.Context(), wire.LocalID, root("link")); err != nil || e.Kind != wire.Link || e.Name != "link" {
		t.Errorf("%+v, %v", e, err)
	}
	listing, err := r.List(t.Context(), wire.LocalID, root("folder"))
	if err != nil || len(listing.Entries) != 1 || listing.Entries[0].Path != file.Path || !listing.Entries[0].MTime.Equal(*file.MTime) {
		t.Errorf("the listing has %+v, %v", listing.Entries, err)
	}
	for path, code := range map[string]wire.Code{
		root("gone"): wire.CodePathNotFound, root("gone/file"): wire.CodePathNotFound,
		root("link/x"): wire.CodeRemoteError, root("folder/file/x"): wire.CodeNotAFolder,
		"a//b": wire.CodeBadRequest, "../x": wire.CodeBadRequest,
	} {
		_, err := r.Stat(t.Context(), wire.LocalID, path)
		if wire.CodeOf(err) != code {
			t.Errorf("%s: %v, want %s", path, err, code)
		}
	}
}

func TestFlush(t *testing.T) {
	r, _ := testRuntime(t, nil)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "file"), []byte("content"), 0o600); err != nil {
		t.Fatal(err)
	}
	folder := strings.TrimPrefix(filepath.ToSlash(dir), "/")
	err := r.Use(t.Context(), []string{wire.LocalID}, func(_ context.Context, b []*Backend) error {
		if err := b[0].Flush(folder + "/gone"); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a missing file: %v", err)
		}
		return errors.Join(b[0].Flush(folder), b[0].Flush(folder+"/file"))
	})
	if err != nil {
		t.Error(err)
	}
}

func TestRenameOnDisk(t *testing.T) {
	r, s := testRuntime(t, nil)
	s.add("c_memory", "memory", nil)
	dir := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("from", "new")
	write("file", "old")
	if err := os.Mkdir(filepath.Join(dir, "folder"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("nowhere", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	folder := strings.TrimPrefix(filepath.ToSlash(dir), "/") + "/"
	err := r.Use(t.Context(), []string{wire.LocalID, "c_memory"}, func(_ context.Context, b []*Backend) error {
		for _, name := range []string{"file", "folder", "link"} {
			if err := b[0].RenameOnDisk(folder+"from", folder+name); !errors.Is(err, os.ErrExist) {
				t.Errorf("%s: %v", name, err)
			}
		}
		if err := b[0].RenameOnDisk(folder+"gone", folder+"new"); !errors.Is(err, os.ErrNotExist) {
			t.Error(err)
		}
		if err := b[1].RenameOnDisk("a", "b"); !errors.Is(err, errors.ErrUnsupported) {
			t.Error(err)
		}
		return b[0].RenameOnDisk(folder+"from", folder+"new")
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"new": "new", "file": "old"} {
		if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != want {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
	if to, err := os.Readlink(filepath.Join(dir, "link")); err != nil || to != "nowhere" {
		t.Errorf("%q, %v", to, err)
	}
}
