package rcl

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/store"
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
	const limit = time.Second
	r, s := testRuntime(t, func(l *limits) { l.call, l.transfer = limit/10, limit })
	trustedServer(t, s, "c_1", testssh.Config{})
	openInTime(t, r, "c_1")
	// lasts returns after how long a call with these signs of life ends, and its error.
	lasts := func(fn func(ctx context.Context)) (time.Duration, error) {
		// If the limit does not work, this ends the call, with another error.
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		begin := time.Now() // before the clock of Use, which the function can come after
		err := r.Use(ctx, []string{"c_1"}, func(ctx context.Context, _ []*Backend) error {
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
			for begin, last := time.Now(), time.Now(); time.Since(begin) < 2*limit; {
				time.Sleep(limit / 100)
				if ctx.Err() != nil {
					// On a very slow computer, that can be right.
					if silent := time.Since(last); silent < limit {
						t.Errorf("busy: ended %v after a sign of life", silent)
					}
					return
				}
				last = time.Now()
				Progress(ctx)
			}
		}, limit},
		"patient":           {func(ctx context.Context) { Patience(ctx, 2*limit) }, 3 * limit},
		"no longer patient": {func(ctx context.Context) { Patience(ctx, time.Hour); Progress(ctx) }, limit},
	} {
		wg.Go(func() {
			d, err := lasts(test.fn)
			if err != errNoProgress {
				t.Errorf("%s: %v", name, err)
			}
			if d < test.least {
				t.Errorf("%s: ended after %v, want at least %v", name, d, test.least)
			}
		})
	}
	wg.Wait()
	Progress(t.Context()) // outside of Use, both do nothing
	Patience(t.Context(), time.Hour)
}

// openInTime opens a connection with the usual time limit in a test with a short one. A sign-in can take longer than that on a slow computer,
// and each attempt that nobody waits for any more is for nothing. As in limited, nothing else may call r meanwhile.
func openInTime(t *testing.T, r *Runtime, id string) {
	t.Helper()
	r.mu.Lock()
	short := r.limits.call
	r.limits.call = defaultLimits.call
	if g := r.generations[id]; g != nil && g.opening != nil {
		g.opening.started = time.Time{} // an attempt of an earlier call has had its time
	}
	r.mu.Unlock()
	err := openOnly(r, id)
	r.mu.Lock()
	r.limits.call = short
	r.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
}

// A server may be silent for longer while it lists a folder for the queue, but not for the user.
func TestFolderThatTakesLong(t *testing.T) {
	const limit = 300 * time.Millisecond
	r, s := testRuntime(t, func(l *limits) { l.call = limit })
	server := trustedServer(t, s, "c_1", testssh.Config{OnList: func(string) { time.Sleep(3 * limit) }})
	server.Mkdir("/big")
	server.WriteFile("/big/a", "A")
	openInTime(t, r, "c_1")
	_, err := r.List(t.Context(), "c_1", "big")
	wantCode(t, err, wire.CodeRemoteTimeout)
	openInTime(t, r, "c_1") // the next call would open it again, because that one has got no answer
	if listing, err := r.List(Unhurried(t.Context()), "c_1", "big"); err != nil || len(listing.Entries) != 1 {
		t.Errorf("in the background: %+v, %v", listing, err)
	}
	err = r.UseSoon(t.Context(), "c_1", func(ctx context.Context, b *Backend) error {
		names, _, err := b.NamesIn(ctx, "big")
		if err == nil && !slices.Equal(names, []string{"a"}) {
			err = fmt.Errorf("the names are %q", names)
		}
		return err
	})
	if err != nil {
		t.Errorf("for a step of the queue: %v", err)
	}
	err = r.UseSoon(t.Context(), "c_1", func(ctx context.Context, _ *Backend) error {
		<-ctx.Done()
		return ctx.Err()
	})
	wantCode(t, err, wire.CodeRemoteTimeout)
}

// A server can compute a hash for longer than an API call may take. That is no reason to
// replace the backend for others.
func TestSilentTransferIsNotStuck(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := trustedServer(t, s, "c_1", testssh.Config{})
	openInTime(t, r, "c_1")
	err := r.Use(t.Context(), []string{"c_1"}, func(context.Context, []*Backend) error {
		r.mu.Lock()
		for c := range r.generations["c_1"].current.calls {
			c.since = c.since.Add(-2 * r.limits.call) // as if it had waited that long
		}
		r.mu.Unlock()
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

// onItsDrive returns where the backends have a folder of this computer.
func onItsDrive(t *testing.T, r *Runtime, dir string) (connection, path string) {
	t.Helper()
	at, err := r.OnDrive(wire.Location{Connection: wire.LocalID, Path: strings.TrimPrefix(filepath.ToSlash(dir), "/")})
	if err != nil {
		t.Fatal(err)
	}
	return at.Connection, at.Path
}

func TestFlush(t *testing.T) {
	r, _ := testRuntime(t, nil)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "file"), []byte("content"), 0o600); err != nil {
		t.Fatal(err)
	}
	disk, folder := onItsDrive(t, r, dir)
	err := r.Use(t.Context(), []string{disk}, func(_ context.Context, b []*Backend) error {
		if err := b[0].Flush(folder + "/gone"); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a missing file: %v", err)
		}
		return errors.Join(b[0].Flush(folder), b[0].Flush(folder+"/file"))
	})
	if err != nil {
		t.Error(err)
	}
}

// A file system without the call to bring something to the disk is no failure. Each system says it with another number.
func TestDisksThatCannotFlush(t *testing.T) {
	for number, want := range map[syscall.Errno]bool{
		syscall.EINVAL: true, syscall.ENOSYS: true, syscall.ENOTSUP: true, syscall.EIO: false, syscall.ENOSPC: false,
		1: runtime.GOOS == "windows", // ERROR_INVALID_FUNCTION, and EPERM elsewhere
	} {
		if got := hasNoSync(&os.PathError{Op: "sync", Path: "file", Err: number}); got != want {
			t.Errorf("%d (%v): %t, want %t", number, number, got, want)
		}
	}
	if hasNoSync(nil) {
		t.Error("no error counts as a disk without the call")
	}
	if runtime.GOOS == "darwin" {
		return // it says something else about a device
	}
	f, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Sync(); err == nil {
		t.Error("a device can be brought to the disk, so this shows nothing")
	}
	if err := Sync(f); err != nil {
		t.Errorf("a device: %v", err)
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
	disk, folder := onItsDrive(t, r, dir)
	folder += "/"
	err := r.Use(t.Context(), []string{disk, "c_memory"}, func(_ context.Context, b []*Backend) error {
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

// Some file systems, such as NFS, have no call that refuses a name that is taken.
func TestRenameWithoutTheCall(t *testing.T) {
	dir := t.TempDir()
	at := func(name string) string { return filepath.Join(dir, name) }
	write(t, dir, "from", "taken", "folder/", "folder/x", "empty/")
	if err := os.Symlink("nowhere", at("link")); err != nil {
		t.Fatal(err)
	}
	rename := func(from, to string) error {
		return renameWith(func(string, string) error { return errors.ErrUnsupported }, at(from), at(to))
	}
	for _, from := range []string{"from", "folder"} {
		for _, to := range []string{"taken", "empty", "link"} {
			if err := rename(from, to); !errors.Is(err, os.ErrExist) {
				t.Errorf("%s to %s: %v", from, to, err)
			}
		}
	}
	intoItself := syscall.EINVAL
	if runtime.GOOS == "windows" {
		intoItself = 87 // ERROR_INVALID_PARAMETER
	}
	for from, want := range map[string]struct {
		to  string
		err error
	}{
		"gone": {"new", os.ErrNotExist}, "from": {"gone/new", os.ErrNotExist}, "folder": {"folder/new", intoItself},
	} {
		if err := rename(from, want.to); !errors.Is(err, want.err) {
			t.Errorf("%s to %s: got error %v, want %v", from, want.to, err, want.err)
		}
	}
	for _, name := range []string{"from", "folder"} {
		if err := rename(name, "new-"+name); err != nil {
			t.Error(err)
		}
	}
}

func TestLook(t *testing.T) {
	r, s := testRuntime(t, nil)
	dir := t.TempDir()
	write(t, dir, "folder/", "folder/file", "file")
	for name, to := range map[string]string{"link": "folder", "dead": "nowhere"} {
		if err := os.Symlink(to, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	trustedServer(t, s, "c_sftp", testssh.Config{Dir: dir})
	_ = s.Add(store.Connection{ID: "c_disk", Type: "local", Root: dir})
	_ = s.Add(store.Connection{ID: "c_follows", Type: "local", Root: dir, Options: map[string]string{"copy_links": "true"}})
	_ = s.Add(store.Connection{ID: "c_translates", Type: "local", Root: dir, Options: map[string]string{"links": "true"}})
	for id, want := range map[string]map[string]wire.EntryKind{
		"c_disk":       {"folder": wire.Folder, "file": wire.File, "folder/file": wire.File, "link": wire.Link, "dead": wire.Link},
		"c_follows":    {"folder": wire.Folder, "file": wire.File, "link": wire.Folder, "dead": wire.Link},
		"c_translates": {"file": wire.File, "link": wire.Link},
		"c_sftp":       {"folder": wire.Folder, "file": wire.File, "folder/file": wire.File, "link": wire.Folder, "dead": wire.Link},
	} {
		err := r.Use(t.Context(), []string{id}, func(ctx context.Context, b []*Backend) error {
			for path, kind := range want {
				e, err := b[0].Look(ctx, path)
				if err != nil || e.Kind != kind || e.Path != path || e.Name != path[strings.LastIndex(path, "/")+1:] {
					t.Errorf("%s, %s: %+v, %v", id, path, e, err)
				}
				if kind == wire.File && (e.Size == nil || e.MTime == nil) {
					t.Errorf("%s, %s: %+v", id, path, e)
				}
			}
			for _, path := range []string{"gone", "gone/file", "folder/gone"} {
				if _, err := b[0].Look(ctx, path); wire.CodeOf(err) != wire.CodePathNotFound {
					t.Errorf("%s, %s: %v", id, path, err)
				}
			}
			if _, err := b[0].Look(ctx, strings.Repeat("n", 256)); id != "c_sftp" && (wire.CodeOf(err) != wire.CodePathNotFound || !errors.Is(err, syscall.ENAMETOOLONG)) {
				t.Errorf("%s, a name that is too long: %v", id, err)
			}
			// The listing shows a name that is not on the disk.
			if _, err := b[0].Look(ctx, "dead"+fs.LinkSuffix); id == "c_translates" && wire.CodeOf(err) != wire.CodeRemoteError {
				t.Errorf("%s: %v", id, err)
			}
			names, isAll, err := b[0].NamesIn(ctx, "")
			slices.Sort(names)
			if want := []string{"dead", "file", "folder", "link"}; id != "c_translates" && (!slices.Equal(names, want) || isAll == (id == "c_follows")) {
				t.Errorf("%s: %q, %t, %v", id, names, isAll, err)
			}
			return nil
		})
		if err != nil {
			t.Errorf("%s: %v", id, err)
		}
	}
}

// A new version of a file takes the place of the old one while somebody looks at it, or opens it. For a moment nothing has the name, and right after the server
// has said so, the new one has it. That is no file that cannot be opened.
func TestLookWhileAFileIsReplaced(t *testing.T) {
	r, s := testRuntime(t, nil)
	var server *testssh.Server
	var isReplaced atomic.Bool
	var asked atomic.Int64
	server = trustedServer(t, s, "c_sftp", testssh.Config{OnStat: func(path string) {
		if path == "/file" && asked.Add(1) == 2 && isReplaced.Load() {
			server.WriteFile("/file", "new")
		}
	}, OnList: func(string) {
		if isReplaced.Load() {
			server.WriteFile("/file", "new")
		}
	}})
	err := r.Use(t.Context(), []string{"c_sftp"}, func(ctx context.Context, b []*Backend) error {
		for _, how := range []string{"look", "find"} {
			for _, replaces := range []bool{false, true} {
				isReplaced.Store(replaces)
				asked.Store(0)
				var e wire.Entry
				var err error
				if how == "look" {
					e, err = b[0].Look(ctx, "file")
				} else {
					_, e, err = b[0].Find(ctx, "file")
				}
				switch {
				case !replaces && wire.CodeOf(err) != wire.CodePathNotFound:
					t.Errorf("%s, before it is there: %+v, %v", how, e, err)
				case replaces && (err != nil || e.Kind != wire.File || e.Size == nil || *e.Size != 3):
					t.Errorf("%s, while it is replaced: %+v, %v", how, e, err)
				}
			}
			server.Remove("/file")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A name that no list shows counts as none. TestShortNamesOfWindows tries it with real ones.
func TestLookAtAShortName(t *testing.T) {
	r, s := testRuntime(t, nil)
	dir := t.TempDir()
	write(t, dir, "long name.txt", "LONGNA~1.TXT")
	_ = s.Add(store.Connection{ID: "c_disk", Type: "local", Root: dir})
	was := lookForLongName
	defer func() { lookForLongName = was }()
	lookForLongName = func(path string) string {
		if filepath.Base(path) == "LONGNA~1.TXT" {
			return "long name.txt"
		}
		return ""
	}
	err := r.Use(t.Context(), []string{"c_disk"}, func(ctx context.Context, b []*Backend) error {
		if e, err := b[0].Look(ctx, "LONGNA~1.TXT"); wire.CodeOf(err) != wire.CodeBadRequest || !errors.As(err, new(ShortName)) || !strings.Contains(err.Error(), `"LONGNA~1.TXT" is the short name that Windows has given to "long name.txt"`) {
			t.Errorf("got %+v, %v", e, err)
		}
		if _, err := b[0].Look(ctx, "long name.txt"); err != nil {
			t.Error(err)
		}
		return nil
	})
	if err != nil {
		t.Error(err)
	}
}

// Nobody may look at what the links lead to, but they can be moved and deleted all the same.
func TestLookAtLinksToDeniedFiles(t *testing.T) {
	if os.Geteuid() == 0 || runtime.GOOS == "windows" {
		t.Skip("no folder is closed for root, and on Windows a mode closes none")
	}
	r, s := testRuntime(t, nil)
	dir := t.TempDir()
	write(t, dir, "closed/", "closed/file", "open")
	for _, name := range []string{"file", "gone"} {
		if err := os.Symlink("closed/"+name, filepath.Join(dir, "to "+name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(dir, "closed"), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, "closed"), 0o700) })
	trustedServer(t, s, "c_sftp", testssh.Config{Dir: dir})
	_ = r.Use(t.Context(), []string{"c_sftp"}, func(ctx context.Context, b []*Backend) error {
		for _, path := range []string{"to file", "to gone"} {
			if e, err := b[0].Look(ctx, path); err != nil || e.Kind != wire.Link || e.Path != path {
				t.Errorf("%s: %+v, %v", path, e, err)
			}
		}
		// The list of the closed folder is refused as well.
		if _, err := b[0].Look(ctx, "closed/file"); b[0].CodeOf(err) != wire.CodeRemoteDenied {
			t.Error(err)
		}
		return nil
	})
}

// Everything in the folder leads nowhere, so there is nothing to list, but the names are known.
func TestLookAmongDeadLinks(t *testing.T) {
	r, s := testRuntime(t, nil)
	dir := t.TempDir()
	if err := os.Symlink("nowhere", filepath.Join(dir, "dead")); err != nil {
		t.Fatal(err)
	}
	trustedServer(t, s, "c_sftp", testssh.Config{Dir: dir})
	_ = r.Use(t.Context(), []string{"c_sftp"}, func(ctx context.Context, b []*Backend) error {
		if e, err := b[0].Look(ctx, "dead"); err != nil || e.Kind != wire.Link {
			t.Errorf("%+v, %v", e, err)
		}
		if _, err := b[0].Look(ctx, "gone"); wire.CodeOf(err) != wire.CodePathNotFound {
			t.Error(err)
		}
		if names, isAll, err := b[0].NamesIn(ctx, ""); err != nil || !isAll || !slices.Equal(names, []string{"dead"}) {
			t.Errorf("%q, %t, %v", names, isAll, err)
		}
		return nil
	})
	_, err := r.Stat(t.Context(), "c_sftp", "dead")
	wantCode(t, err, wire.CodeRemoteError)
	if l, err := r.List(t.Context(), "c_sftp", ""); err != nil || l.Complete || len(l.Entries) != 0 || len(l.Warnings) != 1 {
		t.Errorf("the list is %+v, %v", l, err)
	}
}
