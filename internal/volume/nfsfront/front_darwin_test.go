package nfsfront

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/text/unicode/norm"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests mount on a real Mac, as a user without more rights: FILEBRIDGE_TEST_MOUNTS=1 go test -v -run TestMac ./internal/volume/nfsfront
//
// They also log what macOS does and how long it takes, because hardly anybody who works on this has one.

// shelf is a view in memory. The names of its files are their paths.
type shelf struct {
	mu    sync.Mutex
	files map[string]string
	asked []string                        // the names that somebody has looked for
	slow  func(ctx context.Context) error // before each read
}

var shelfTime = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

func newShelf(files map[string]string) *shelf { return &shelf{files: files} }

func (s *shelf) Root() volume.Node {
	return volume.Node{File: "top", Kind: wire.Folder, Version: "1", MTime: &shelfTime}
}

func (s *shelf) node(path string) (volume.Node, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if text, ok := s.files[path]; ok {
		version := fmt.Sprintf("%x", sha256.Sum256([]byte(text)))
		return volume.Node{Path: path, File: path + "\n" + version, Kind: wire.File, Size: int64(len(text)), MTime: &shelfTime, Version: version}, true
	}
	for name := range s.files {
		if strings.HasPrefix(name, path+"/") {
			return volume.Node{Path: path, File: path, Kind: wire.Folder, Version: "1", MTime: &shelfTime}, true
		}
	}
	return volume.Node{}, false
}

func (s *shelf) Look(_ context.Context, folder volume.Node, name string) (volume.Node, error) {
	s.mu.Lock()
	s.asked = append(s.asked, name)
	s.mu.Unlock()
	for _, form := range []string{name, norm.NFD.String(name)} { // the server has it in its own, and Shown has made one of both
		if n, ok := s.node(strings.TrimPrefix(folder.Path+"/"+form, "/")); ok {
			return n, nil
		}
	}
	return volume.Node{}, wire.Errorf(wire.CodePathNotFound, "there is no %q", name)
}

func (s *shelf) List(_ context.Context, folder volume.Node) (all []volume.Named, err error) {
	s.mu.Lock()
	names := map[string]bool{}
	for path := range s.files {
		if rest, ok := strings.CutPrefix("/"+path, strings.TrimSuffix("/"+folder.Path, "/")+"/"); ok {
			name, _, _ := strings.Cut(rest, "/")
			names[name] = true
		}
	}
	s.mu.Unlock()
	for name := range names {
		if n, ok := s.node(strings.TrimPrefix(folder.Path+"/"+name, "/")); ok {
			all = append(all, volume.Named{Name: Shown(name), Node: n}) // as the core has them for this front
		}
	}
	slices.SortFunc(all, func(a, b volume.Named) int { return strings.Compare(a.Name, b.Name) })
	return all, nil
}

func (s *shelf) Open(_ context.Context, file volume.Node) (volume.Reader, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return &shelfReader{s, strings.NewReader(s.files[file.Path])}, nil
}

func (s *shelf) Space(context.Context) wire.Space {
	total, free := int64(1<<40), int64(1<<39)
	return wire.Space{Total: &total, Free: &free}
}

type shelfReader struct {
	shelf *shelf
	text  *strings.Reader
}

func (r *shelfReader) ReadAt(ctx context.Context, p []byte, off int64) (int, error) {
	r.shelf.mu.Lock()
	slow := r.shelf.slow
	r.shelf.mu.Unlock()
	if slow != nil {
		if err := slow(ctx); err != nil {
			return 0, err
		}
	}
	return r.text.ReadAt(p, off)
}

func (r *shelfReader) Close() error { return nil }

func macFront(t *testing.T) *front {
	testssh.NeedMounts(t)
	return New(slog.New(slog.NewTextHandler(t.Output(), nil))).(*front)
}

// macPlace is a closed folder for a volume. Whatever is mounted there goes with the test, before its folder does.
func macPlace(t *testing.T, name string) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	at := filepath.Join(home, name)
	if err := os.Mkdir(at, volume.Closed); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Unmount(at, unix.MNT_FORCE) })
	return at
}

func mountOnMac(t *testing.T, f *front, v volume.View, at string) *macMount {
	t.Helper()
	begin := time.Now()
	m, err := f.Mount(v, volume.Mount{Volume: "v_1", Name: filepath.Base(at), Place: at, IsOurs: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("mounted after %v", time.Since(begin))
	return m.(*macMount)
}

// says runs a script with $M as the volume and returns what it prints, and how long it took.
func says(t *testing.T, at, script string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	c := exec.CommandContext(ctx, "sh", append([]string{"-c", script, "sh"}, args...)...)
	c.Env = append(os.Environ(), "M="+at, "LC_ALL=en_US.UTF-8")
	c.WaitDelay = time.Second
	begin := time.Now()
	out, err := c.CombinedOutput()
	t.Logf("%s\n(%v, %v)\n%s", script, time.Since(begin), err, bytes.ToValidUTF8(out[:min(len(out), 4000)], []byte("?")))
	return string(out)
}

// Programs read what the server has, and nothing can be changed.
func TestMacReads(t *testing.T) {
	t.Parallel()
	f := macFront(t)
	large := strings.Repeat("0123456789abcdef", 4<<20) // 64 MiB
	many := map[string]string{"hello.txt": "hello\n", "docs/a.txt": "one", "docs/deep/b.txt": "two", "empty": "", "large": large, "a name, with a comma": "x"}
	for i := range 2000 {
		many[fmt.Sprintf("many/%04d", i)] = "x"
	}
	at := macPlace(t, "NAS")
	m := mountOnMac(t, f, newShelf(many), at)
	if got := m.Places(); !slices.Equal(got, []string{at}) || m.Number() == 0 {
		t.Errorf("it is at %q, number %d", got, m.Number())
	}
	params := says(t, at, `mount | grep -F "$M"; nfsstat -m "$M"`)
	_, now, _ := strings.Cut(params, "Current mount parameters")
	for _, want := range []string{"soft", "intr", "mutejukebox", "locallocks", "noquota", "nonegnamecache", "dumbtimer", "timeo=240", "retrans=2", "deadtimeout=1", "ticotsord", "rsize=131072", "readahead=8",
		"dsize=65536", "acregmax=1", "acdirmax=1"} {
		if !strings.Contains(strings.NewReplacer("\n", ",", ":", ",", " ", ",").Replace(now)+",", ","+want+",") {
			t.Errorf("macOS does not go by %s", want)
		}
	}
	if got := says(t, at, `cat "$M/hello.txt" "$M/docs/a.txt" "$M/docs/deep/b.txt" "$M/empty" "$M/a name, with a comma"`); got != "hello\nonetwox" {
		t.Errorf("cat: %q", got)
	}
	begin := time.Now()
	file, err := os.Open(filepath.Join(at, "large"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.New()
	n, err := io.Copy(sum, file)
	file.Close()
	if want := sha256.Sum256([]byte(large)); err != nil || !bytes.Equal(sum.Sum(nil), want[:]) {
		t.Errorf("64 MiB: %d bytes, %v, and they are not the same", n, err)
	}
	t.Logf("64 MiB took %v", time.Since(begin))
	says(t, at, `ls -la@ "$M"; stat -f '%Sp %Su %Sg %i %z %Sm %N' "$M" "$M/docs" "$M/hello.txt"; df -h "$M"; mdutil -s "$M"`)
	if got := says(t, at, `ls "$M/many" | wc -l; find "$M" -type f | wc -l`); strings.Join(strings.Fields(got), " ") != fmt.Sprintf("2000 %d", len(many)) {
		t.Errorf("the lists have %s", got)
	}
	// The right to write is there, because a copy of the folder gets the same rights, and somebody has to be able to delete that.
	// If a look has taken longer than a moment, as on a Mac that stands still, the last list speaks, and then only the second is right, see attrOfOld.
	if info, err := os.Stat(filepath.Join(at, "hello.txt")); err != nil || !info.ModTime().Truncate(time.Second).Equal(shelfTime) || info.Mode() != 0o600 {
		t.Errorf("hello.txt: %v, %v", info, err)
	}
	for what, err := range map[string]error{
		"a new file": os.WriteFile(filepath.Join(at, "new"), nil, 0o600), "a new folder": os.Mkdir(filepath.Join(at, "new"), 0o700), "a deletion": os.Remove(filepath.Join(at, "hello.txt")),
		"a rename": os.Rename(filepath.Join(at, "hello.txt"), filepath.Join(at, "b")), "chmod": os.Chmod(filepath.Join(at, "hello.txt"), 0o600),
	} {
		if !errors.Is(err, syscall.EROFS) {
			t.Errorf("%s: %v", what, err)
		}
	}
	// Locks work between the programs here, which office programs and databases need also to read.
	if locked, err := os.Open(filepath.Join(at, "hello.txt")); err != nil {
		t.Error(err)
	} else {
		if err := unix.Flock(int(locked.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
			t.Errorf("a lock: %v", err)
		}
		locked.Close()
	}
	if err := m.Unmount(false); err != nil {
		t.Error(err)
	}
	wantClosedSoon(t, "gone", m.Gone())
	wantClosedSoon(t, "ended", m.Ended())
	wantModeOf(t, at, volume.Closed)
	if got := says(t, at, `ls "$M"`); !strings.Contains(got, "Permission denied") {
		t.Errorf("afterwards the folder says %s", got)
	}
}

func TestMacUnmountWhileInUse(t *testing.T) {
	t.Parallel()
	f := macFront(t)
	at := macPlace(t, "NAS")
	m := mountOnMac(t, f, newShelf(map[string]string{"docs/a": strings.Repeat("a", 1<<20)}), at)
	c := exec.Command("sh", "-c", `cd "$1" && exec sleep 1000 <a`, "sh", filepath.Join(at, "docs"))
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer c.Process.Kill()
	time.Sleep(time.Second)
	begin := time.Now()
	err := m.Unmount(false)
	e, _ := errors.AsType[*wire.Error](err)
	if wire.CodeOf(err) != wire.CodeInUse || e.Details == nil || !slices.Contains(e.Details.Programs, wire.Program{PID: c.Process.Pid, Name: "sleep"}) {
		t.Errorf("got %v", err)
	}
	t.Logf("the answer took %v: %v", time.Since(begin), err)
	open, err := os.Open(filepath.Join(at, "docs", "a"))
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	begin = time.Now()
	if err := m.Unmount(true); err != nil {
		t.Errorf("with force: %v", err)
	}
	wantClosedSoon(t, "gone", m.Gone())
	t.Logf("with force it took %v", time.Since(begin))
	// What README.md says about it.
	if n, err := io.ReadAll(open); err == nil {
		t.Errorf("a program that had a file open reads %d bytes and no error", len(n))
	} else {
		t.Logf("a program that had a file open gets: %v", err)
	}
	// It can be there again at once.
	if err := mountOnMac(t, f, newShelf(map[string]string{"b": "new"}), at).Unmount(false); err != nil {
		t.Logf("the second one: %v", err)
	}
}

// "diskutil unmount" is what Finder does for "Eject". If the folder is deleted right after it, the front can ask nobody
// any more whether it is covered.
func TestMacSomebodyElseUnmounts(t *testing.T) {
	t.Parallel()
	const deletes = "umount and rmdir"
	for name, script := range map[string]string{"umount": `umount "$M"`, "diskutil": `diskutil unmount "$M"`, deletes: `umount "$M" && rmdir "$M"`} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := macFront(t)
			at := macPlace(t, "NAS")
			m := mountOnMac(t, f, newShelf(map[string]string{"a": "a"}), at)
			for range 5 { // the system can look into a new disk for a moment
				if says(t, at, script); len(m.Places()) == 0 {
					break
				}
				time.Sleep(time.Second)
			}
			begin := time.Now()
			wantClosedSoon(t, "gone", m.Gone())
			t.Logf("the front has noticed it after %v", time.Since(begin))
			wantClosedSoon(t, "ended", m.Ended())
			if name != deletes {
				wantModeOf(t, at, volume.Closed)
			}
		})
	}
}

// The table does not have a mount any more as soon as somebody begins to unmount it, also if a program is in the way in the end. That are moments, so the front
// looks at it all the time here. If it closed its server then, the folder would be dead, and everybody would wait who looks at the place.
func TestMacWhileSomebodyUnmounts(t *testing.T) {
	t.Parallel()
	f := macFront(t)
	f.every = 0
	at := macPlace(t, "NAS")
	var longest time.Duration
	var without atomic.Int64
	for round := range 6 {
		m := mountOnMac(t, f, newShelf(map[string]string{"a": "a", "b": "b"}), at)
		go func() {
			for {
				select {
				case <-m.Gone():
					return
				default:
				}
				if l, _, err := m.line(); err == nil && l == nil {
					if covered, err := f.os.isCovered(m.below); err == nil && covered {
						without.Add(1)
					}
				}
			}
		}()
		open, err := os.Open(filepath.Join(at, "a"))
		if err != nil {
			t.Fatal(err)
		}
		for range 300 {
			if err := unix.Unmount(at, 0); err != syscall.EBUSY {
				t.Fatalf("round %d: an unmount while a program has a file open: %v", round, err)
			}
			if text, err := os.ReadFile(filepath.Join(at, "b")); string(text) != "b" || err != nil || len(m.Places()) != 1 {
				t.Fatalf("round %d: after an unmount in vain, a program reads %q, %v, and it is at %q", round, text, err, m.Places())
			}
		}
		open.Close()
		began := time.Now()
		for try := 0; ; try++ { // the system can look into it for a moment
			if round%2 == 0 {
				err = m.Unmount(false)
			} else if err = unix.Unmount(at, 0); err == nil { // somebody else
				wantClosedSoon(t, "gone", m.Gone())
			}
			if err == nil {
				break
			}
			if try == 10 {
				t.Fatalf("round %d: %v", round, err)
			}
			time.Sleep(200 * time.Millisecond)
		}
		_, err = os.Lstat(at)
		took := time.Since(began)
		longest = max(longest, took)
		if err != nil || took > 5*time.Second {
			t.Errorf("round %d: the place is free after %v, %v", round, took, err)
		}
		wantClosedSoon(t, "ended", m.Ended())
	}
	t.Logf("an unmount and a look at the place took %v at most, and %d times the table did not have a mount that was there", longest, without.Load())
}

// TestMacOtherEngine is not a test but the other process of the next one: it mounts, says so, and waits for its end.
func TestMacOtherEngine(t *testing.T) {
	at := os.Getenv("FILEBRIDGE_TEST_OTHER_ENGINE")
	if at == "" {
		t.Skip("only for TestMacDeadEngine")
	}
	v, _ := manyFolders()
	if os.Getenv("FILEBRIDGE_TEST_OTHER_ENGINE_HAS") == "" {
		v = newMemory()
		v.put("a", "a")
		v.put("b", strings.Repeat("b", 1<<20))
	}
	m := mountOnMac(t, macFront(t), v, at)
	fmt.Printf("\nmounted %d\n", m.Number())
	time.Sleep(5 * time.Minute)
}

// startOtherEngine lets another process mount manyFolders.
func startOtherEngine(t *testing.T, at string) *exec.Cmd {
	t.Helper()
	other := exec.Command(os.Args[0], "-test.run=^TestMacOtherEngine$", "-test.v")
	other.Env = append(os.Environ(), "FILEBRIDGE_TEST_OTHER_ENGINE="+at, "FILEBRIDGE_TEST_OTHER_ENGINE_HAS=folders")
	out, err := other.StdoutPipe()
	if err == nil {
		err = other.Start()
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = other.Process.Kill()
		_ = other.Wait()
	})
	for lines := bufio.NewScanner(out); lines.Scan(); {
		if strings.HasPrefix(lines.Text(), "mounted ") {
			return other
		}
	}
	t.Fatal("the other engine has not mounted anything")
	return nil
}

// An engine that was killed leaves its mount. The next one takes that away at once, without a question to it, and programs that wait there go on. As long as
// the other engine is alive, or only stands still, its mount stays.
func TestMacDeadEngine(t *testing.T) {
	t.Parallel()
	f := macFront(t)
	for _, byNumber := range []bool{false, true} {
		at := macPlace(t, "NAS")
		other := exec.Command(os.Args[0], "-test.run=^TestMacOtherEngine$", "-test.v")
		other.Env = append(os.Environ(), "FILEBRIDGE_TEST_OTHER_ENGINE="+at)
		out, err := other.StdoutPipe()
		if err == nil {
			err = other.Start()
		}
		if err != nil {
			t.Fatal(err)
		}
		defer other.Process.Kill()
		var number uint32
		for lines := bufio.NewScanner(out); number == 0 && lines.Scan(); {
			_, _ = fmt.Sscanf(lines.Text(), "mounted %d", &number)
		}
		if number == 0 {
			t.Fatal("the other engine has not mounted anything")
		}
		_ = other.Process.Signal(syscall.SIGSTOP)
		if err := f.CleanUp(at, 0); wire.CodeOf(err) != wire.CodeInUse {
			t.Errorf("while the other engine stands still: %v", err)
		}
		_ = other.Process.Signal(syscall.SIGCONT)
		if err := f.CleanUp(at, 0); wire.CodeOf(err) != wire.CodeInUse {
			t.Errorf("while the other engine is alive: %v", err)
		}
		reader := exec.Command("sh", "-c", `while cat "$1/b" >/dev/null && ls "$1" >/dev/null; do :; done`, "sh", at)
		if err := reader.Start(); err != nil {
			t.Fatal(err)
		}
		_ = other.Process.Kill()
		_ = other.Wait()
		place := at
		if byNumber {
			place = "/nowhere"
		} else {
			number = 0
		}
		begin := time.Now()
		if err := f.CleanUp(place, number); err != nil {
			t.Errorf("after its end: %v", err)
		}
		took := time.Since(begin)
		t.Logf("the dead mount has gone after %v", took)
		if took > 3*time.Second { // the limit at the start of an engine, which goes on without it then
			t.Logf("that is longer than an engine waits at its start")
		}
		if all, err := f.os.table(); err != nil || slices.ContainsFunc(all, func(l line) bool { return l.at == at }) {
			t.Errorf("the table still has it: %v", err)
		}
		begin = time.Now()
		_ = reader.Wait()
		t.Logf("a program that has read there has ended after %v", time.Since(begin))
		wantModeOf(t, at, volume.Closed)
		if err := mountOnMac(t, f, newShelf(map[string]string{"a": "new"}), at).Unmount(true); err != nil {
			t.Error(err)
		}
	}
}

// A server far away can be slow for longer than macOS waits for one that is dead. The program gets its file all the same, and the mount stays. By itself macOS
// goes by how fast the last answers were, so many fast ones come first: without the option dumbtimer, the slow one would be an error after half a second.
func TestMacSlowServer(t *testing.T) {
	t.Parallel()
	f := macFront(t)
	at := macPlace(t, "NAS")
	s := newShelf(map[string]string{"a": "slow, but right", "b": "b"})
	for i := range 500 {
		s.files[fmt.Sprintf("fast/%03d", i)] = "fast"
	}
	m := mountOnMac(t, f, s, at)
	for range 5 {
		says(t, at, `cat "$M"/fast/* | wc -c; ls -l "$M/fast" | wc -l; sleep 1.5`)
	}
	const slow = 25 * time.Second
	isThere := time.Now().Add(slow)
	s.mu.Lock()
	s.slow = func(ctx context.Context) error {
		select {
		case <-time.After(time.Until(isThere)):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.mu.Unlock()
	if got := says(t, at, `ls "$M"; cat "$M/a"`); got != "a\nb\nfast\nslow, but right" {
		t.Errorf("a program gets %q", got)
	}
	if len(m.Places()) != 1 {
		t.Error("macOS has taken it for dead")
	}
	if err := m.Unmount(true); err != nil {
		t.Error(err)
	}
}

// What a program gets when a file or a folder is another one than macOS remembers, and when something is wrong at the server.
func TestMacProgramsHearOfIt(t *testing.T) {
	t.Parallel()
	f := macFront(t)
	at := macPlace(t, "NAS")
	const large = 8 << 20
	v := newMemory("docs/a.txt", "folder/one", "gap/1", "gap/2", "gap/3", "loop/x", "away/x")
	v.put("docs/open", strings.Repeat("old ", large/4))
	v.put("docs/letter", "a letter whose size nobody knows")
	v.change("docs/letter", func(is *thingInMemory) { is.node.Size, is.node.Version = 0, "unknown "+is.node.Version })
	v.change("gap", func(is *thingInMemory) { is.lost = wire.Errorf(wire.CodeRemoteError, "something is missing") })
	v.fail("look loop", volume.ErrLeadsBack)
	v.fail("list loop", volume.ErrLeadsBack)
	v.fail("list away", wire.Errorf(wire.CodeRemoteUnreachable, "nobody is there"))
	m := mountOnMac(t, f, v, at)
	in := func(name string) string { return filepath.Join(at, filepath.FromSlash(name)) }

	t.Run("a file that nobody has open", func(t *testing.T) {
		for i := range 2 {
			_, err := os.ReadFile(in("docs/a.txt"))
			want := fmt.Sprintf("version %d is longer or shorter: %s", i, strings.Repeat("x", 9-3*i))
			v.put("docs/a.txt", want)
			time.Sleep(readFor + 2*time.Second) // before that, the front takes it for a file that is being read
			if got, err2 := os.ReadFile(in("docs/a.txt")); err != nil || err2 != nil || string(got) != want {
				t.Errorf("got %q, %v, %v", got, err, err2)
			}
		}
	})
	t.Run("a file that a program has open", func(t *testing.T) {
		file, err := os.Open(in("docs/open"))
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		part := make([]byte, 64<<10)
		if _, err := io.ReadFull(file, part); err != nil {
			t.Fatal(err)
		}
		v.put("docs/open", strings.Repeat("NEW ", large/4))
		time.Sleep(2500 * time.Millisecond)
		rest, err := io.ReadAll(file)
		if err == nil {
			t.Errorf("no error, after %d bytes of the old one", len(rest))
		}
		if i := bytes.Index(rest, []byte("NEW")); i >= 0 || bytes.IndexByte(rest, 0) >= 0 {
			t.Errorf("it gets something else from byte %d on", i)
		}
		t.Logf("it gets %d bytes more of the old one, and then %v", len(rest), err)
		if got, err := os.ReadFile(in("docs/open")); err != nil || string(got) != strings.Repeat("NEW ", large/4) {
			t.Errorf("the next program gets %d bytes, %v", len(got), err)
		}
	})
	t.Run("a file without a size", func(t *testing.T) {
		if got := says(t, at, `cp "$M/docs/letter" "$1/copy" && cat "$1/copy"`, t.TempDir()); got != "a letter whose size nobody knows" {
			t.Errorf("the copy has %q", got)
		}
	})
	t.Run("a list with a gap", func(t *testing.T) {
		for _, script := range []string{`ls "$M/gap"`, `find "$M/gap" -type f`, `rsync -a "$M/gap/" "$1/"`, `cp -R "$M/gap" "$1/"`} {
			got := says(t, at, script+`; echo "code $?"`, t.TempDir())
			if strings.HasSuffix(got, "code 0\n") {
				t.Errorf("%s takes it for whole", script)
			}
		}
		if got := says(t, at, `cat "$M/gap/1"`); got != "content of gap/1" {
			t.Errorf("its files can still be opened, and one has %q", got)
		}
	})
	t.Run("a new name in a folder whose time stays", func(t *testing.T) {
		says(t, at, `ls "$M/folder"`)
		v.put("folder/two", "2")
		time.Sleep(3 * time.Second)
		if got := says(t, at, `ls "$M/folder"`); got != "one\ntwo\n" {
			t.Errorf("the list has %q", got)
		}
		// Somebody reads only the beginning, and macOS keeps that.
		if folder, err := os.Open(in("folder")); err != nil {
			t.Error(err)
		} else {
			_, _ = folder.Readdirnames(1)
			folder.Close()
		}
		v.put("folder/three", "3")
		time.Sleep(3 * time.Second)
		if got := says(t, at, `ls "$M/folder"`); got != "one\nthree\ntwo\n" {
			t.Errorf("then the list has %q", got)
		}
	})
	t.Run("the words of the errors", func(t *testing.T) {
		for script, want := range map[string]string{`ls "$M/loop"`: "Too many levels of symbolic links", `ls "$M/away"`: "Host is down", `cat "$M/nothing"`: "No such file or directory"} {
			if got := says(t, at, script); !strings.Contains(got, want) {
				t.Errorf("%s says %q", script, got)
			}
		}
	})
	t.Run("root", func(t *testing.T) {
		if out, err := exec.Command("sudo", "-n", "true").CombinedOutput(); err != nil {
			t.Skipf("nobody can be root here without a password: %s", out)
		}
		if got := says(t, at, `sudo -n ls "$M"; sudo -n cat "$M/docs/a.txt"`); strings.Count(got, "Permission denied") != 2 {
			t.Errorf("root gets %q", got)
		}
	})
	// Only for the log: does Finder ask for the rights of every file that it shows? A document of Google would be fetched for that.
	t.Run("a window of Finder", func(t *testing.T) {
		if os.Getenv("CI") == "" {
			t.Skip("it would open a window here")
		}
		v.put("docs/second letter", "another one")
		v.change("docs/second letter", func(is *thingInMemory) { is.node.Size, is.node.Version = 0, "unknown "+is.node.Version })
		v.mu.Lock()
		before := len(v.asked)
		v.mu.Unlock()
		says(t, at, `open "$M/docs"; sleep 10; osascript -e 'tell application "Finder" to close every window'`)
		v.mu.Lock()
		defer v.mu.Unlock()
		counts := map[string]int{}
		for _, question := range v.asked[before:] {
			counts[question]++
		}
		t.Logf("a window of docs makes these calls: %v", counts)
	})
	if err := m.Unmount(true); err != nil {
		t.Error(err)
	}
}

// While the server of one volume says nothing, others still hear at once what is mounted there and which program uses their folder. lsof looks at everything
// that is mounted on this Mac, and did not end then.
func TestMacOtherVolumeIsSilent(t *testing.T) {
	t.Parallel()
	f := macFront(t)
	at, silentAt := macPlace(t, "NAS"), macPlace(t, "silent")
	m := mountOnMac(t, f, newShelf(map[string]string{"docs/a": "a"}), at)
	v := newMemory("docs/a")
	silent := mountOnMac(t, f, v, silentAt)
	says(t, silentAt, `ls "$M" "$M/docs"`)
	for _, question := range []string{"list ", "look docs", "list docs"} {
		defer v.hold(question)()
	}
	stands := exec.Command("sh", "-c", `cd "$1" && exec sleep 1000`, "sh", filepath.Join(at, "docs"))
	if err := stands.Start(); err != nil {
		t.Fatal(err)
	}
	defer stands.Process.Kill()
	time.Sleep(3 * time.Second)
	// It is silent all the time, so one good answer says that nobody waits for it, also if the Mac stands still in some of the tries.
	isHeld := true
	for try := 0; try < 6 && isHeld; try++ {
		began := time.Now()
		all := f.os.users(at)
		_, err := os.Stat(silentAt)
		took := time.Since(began)
		t.Logf("%v, and a look at the other one says %v, after %v", all, err, took)
		isHeld = !slices.Contains(all, wire.Program{PID: stands.Process.Pid, Name: "sleep"}) || err != nil || took > 4*time.Second
		time.Sleep(5 * time.Second)
	}
	if isHeld {
		t.Error("a volume whose server is silent holds others up")
	}
	_ = stands.Process.Kill()
	_ = stands.Wait()
	if err := errors.Join(m.Unmount(true), silent.Unmount(true)); err != nil {
		t.Error(err)
	}
}

// silence is a server that has no answer about a file as long as it is not nil, as one that is dead.
type silence struct {
	nfs3.Handler
	until *atomic.Pointer[chan struct{}]
}

func (s silence) GetAttr(ctx context.Context, h nfs3.Handle) (*nfs3.Attr, error) {
	if until := s.until.Load(); until != nil {
		<-*until
	}
	return s.Handler.GetAttr(ctx, h)
}

// silentServer mounts a folder with the file docs/a. falls makes its server say nothing any more, and answers ends that.
func silentServer(t *testing.T) (at string, m *macMount, falls, answers func()) {
	t.Helper()
	var until atomic.Pointer[chan struct{}]
	f := macFront(t)
	f.Handler = func(v volume.View, m volume.Mount) (nfs3.Handler, string) {
		h, path := NewHandler(v, m)
		return silence{h, &until}, path
	}
	at = macPlace(t, "silent")
	m = mountOnMac(t, f, newShelf(map[string]string{"docs/a": "a"}), at)
	goesOn := make(chan struct{})
	answers = sync.OnceFunc(func() { until.Store(nil); close(goesOn) })
	t.Cleanup(answers)
	return at, m, func() {
		until.Store(&goesOn)
		time.Sleep(2 * time.Second) // so long, the client goes by what it knows
	}, answers
}

// waitsIn starts a program with a folder as $1. Nobody waits for its end.
func waitsIn(t *testing.T, script, folder string) (c *exec.Cmd, tells func()) {
	t.Helper()
	c = exec.Command("sh", "-c", script, "sh", folder)
	in, err := c.StdinPipe()
	if err == nil {
		err = c.Start()
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = c.Process.Kill(), c.Wait() })
	return c, func() { _, _ = io.WriteString(in, "go on\n") }
}

// More programs than somebody asks about side by side have a file open at a server that does not answer. Whoever unmounts another folder hears all the same which
// program is in the way there, and sooner than the core gives up.
func TestMacManyWaitForASilentServer(t *testing.T) { // alone, because others want to know who has their files open
	f := macFront(t)
	silentAt, silent, falls, answers := silentServer(t)
	at := macPlace(t, "NAS")
	m := mountOnMac(t, f, newShelf(map[string]string{"docs/a": "a"}), at)
	for range 2 * mostAtOnce {
		waitsIn(t, `exec 3<"$1/docs/a"; exec sleep 1000`, silentAt)
	}
	stands, _ := waitsIn(t, `cd "$1/docs" && exec sleep 1000`, at)
	time.Sleep(2 * time.Second)
	falls()
	began := time.Now()
	err := m.Unmount(false)
	took := time.Since(began)
	t.Logf("%v, after %v", err, took)
	inTheWay := wire.Program{PID: stands.Process.Pid, Name: "sleep"}
	e, _ := errors.AsType[*wire.Error](err)
	if wire.CodeOf(err) != wire.CodeInUse || e.Details == nil || !slices.Contains(e.Details.Programs, inTheWay) || took > 9*time.Second {
		t.Errorf("after %v: %v", took, err)
	}
	began = time.Now() // nobody asks about the others once more
	if all, took := f.os.users(at), time.Since(began); !slices.Contains(all, inTheWay) || took > usersLimit/2 {
		t.Errorf("the next look finds %v, after %v", all, took)
	}

	// The same programs say nothing about a file of this computer either. That is no yes, or nobody could ever end an edit. And it hides nobody who has the file.
	disk := t.TempDir()
	file := filepath.Join(disk, "copy")
	if err := os.WriteFile(file, []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(file)
	if err != nil {
		t.Fatal(err)
	}
	stat := info.Sys().(*syscall.Stat_t)
	if is, isUnsure := HasWriter(uint32(stat.Dev), stat.Ino); is || !isUnsure {
		t.Errorf("nobody has the file open, and some do not answer: %v, unsure %v", is, isUnsure)
	}
	waitsIn(t, `exec 3>>"$1/copy"; exec sleep 1000`, disk)
	is, isUnsure := false, false
	for end := time.Now().Add(10 * time.Second); !is && time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		is, isUnsure = HasWriter(uint32(stat.Dev), stat.Ino)
	}
	if !is || isUnsure {
		t.Errorf("a program has it open for writing: %v, unsure %v", is, isUnsure)
	}
	answers()
	if err := errors.Join(m.Unmount(true), silent.Unmount(true)); err != nil {
		t.Error(err)
	}
}

// manyFolders is a view with a list for each of some folders, and what a program sees of it.
func manyFolders() (v *memory, whole string) {
	var files, names []string
	for i := range 6 {
		if i == 3 { // a name for which nobody asks the server, see isOfSystem
			files, names = append(files, "d3/.hidden"), append(names, "./d3/.hidden\n")
		}
		for j := range 3 {
			files = append(files, fmt.Sprintf("d%d/f%d", i, j))
			names = append(names, fmt.Sprintf("./d%d/f%d\n", i, j))
		}
	}
	return newMemory(files...), strings.Join(names, "")
}

// The server loses its lists, and is back, while programs go through the folders all the time. A program may see everything, or hear of an error. Those that
// use fts(3) do not hear of one that comes with the list, and rsync --delete emptied a mirror like that.
func TestMacFolderWithoutAList(t *testing.T) {
	t.Parallel()
	f := macFront(t)
	at := macPlace(t, "NAS")
	v, whole := manyFolders()
	m := mountOnMac(t, f, v, at)
	mirror := t.TempDir()
	scripts := map[string]string{
		"find":  `cd / && find "$M" -type f | sed "s:^$M:.:" | sort; exit ${PIPESTATUS[0]}`,
		"rsync": `rsync -rt --delete "$M/" "$1/" >/dev/null 2>&1; code=$?; cd "$1" && find . -type f | sort; exit $code`,
		"cp":    `rm -rf "$1" && mkdir "$1" && cp -R "$M/" "$1/" 2>/dev/null; code=$?; cd "$1" && find . -type f | sort; exit $code`,
		"python": `/usr/bin/python3 -c 'import os,sys
def go(at):
    for n in sorted(os.listdir(os.environ["M"] + at[1:])):
        p = at + "/" + n
        go(p) if n[0] == "d" else print(p)
go(".")' 2>/dev/null`,
	}
	if other := "/opt/homebrew/bin/rsync"; exists(other) {
		scripts["rsync of Homebrew"] = strings.Replace(scripts["rsync"], "rsync", other, 1)
	}
	var stop atomic.Bool
	var all sync.WaitGroup
	for name, script := range scripts {
		all.Go(func() {
			to := filepath.Join(mirror, name)
			if err := os.Mkdir(to, 0o700); err != nil {
				t.Error(err)
			}
			seen, errs, wrong := 0, 0, 0
			for !stop.Load() {
				c := exec.CommandContext(t.Context(), "bash", "-c", script, "bash", to)
				c.Env = append(os.Environ(), "M="+at, "LC_ALL=C")
				out, err := c.Output()
				switch isMirror := strings.HasPrefix(name, "rsync"); {
				case err == nil && string(out) == whole:
					seen++
				case err != nil && (!isMirror || string(out) == whole): // a mirror has to stay
					errs++
				default:
					if wrong++; wrong < 5 {
						t.Errorf("%s at %s: %v, and it has %q", name, time.Now().Format("05.000"), err, out)
					}
				}
			}
			t.Logf("%s: %d times all, %d times an error, %d times wrong", name, seen, errs, wrong)
			if seen == 0 || errs == 0 {
				t.Errorf("%s: that says nothing", name)
			}
		})
	}
	time.Sleep(2 * time.Second)
	away := wire.Errorf(wire.CodeRemoteError, "the disk has gone")
	ofOne := []string{"list d3", "look d3/f0", "look d3/f1", "look d3/f2"}
	for _, round := range []struct {
		what      string
		questions []string
		isSilent  bool
		lasts     time.Duration
	}{
		{"everything", []string{everything}, false, 15 * time.Second},
		{"one folder", ofOne, false, 15 * time.Second},
		{"everything for longer than the client remembers a yes", []string{everything}, false, 100 * time.Second},
		{"one folder says nothing", ofOne, true, 15 * time.Second},
		{"one folder, once more", ofOne, false, 15 * time.Second},
		{"one folder has a gap", nil, false, 15 * time.Second},
	} {
		t.Logf("%s: from %s on for %v", round.what, time.Now().Format("05.000"), round.lasts)
		if round.questions == nil {
			v.change("d3", func(is *thingInMemory) { is.lost = away })
			v.remove("d3/.hidden")
		}
		for _, question := range round.questions {
			if round.isSilent {
				v.hold(question)
			} else {
				v.fail(question, away)
			}
		}
		time.Sleep(round.lasts / 2)
		// The folder above has another list, so the client forgets the names in it and looks for them again.
		v.change("d4", func(is *thingInMemory) { is.node.File += "+" })
		time.Sleep(round.lasts / 2)
		for _, question := range round.questions {
			if round.isSilent {
				v.answer(question)
			} else {
				v.fail(question, nil)
			}
		}
		if round.questions == nil {
			v.put("d3/.hidden", "x")
			v.change("d3", func(is *thingInMemory) { is.lost = nil })
		}
		time.Sleep(5 * time.Second)
	}
	stop.Store(true)
	all.Wait()
	if err := m.Unmount(true); err != nil {
		t.Error(err)
	}
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

// While one program waits for a server that says nothing, the others must not get what the client remembers from long ago (nfs_use_cache).
func TestMacWhileAnotherProgramWaits(t *testing.T) {
	t.Parallel()
	f := macFront(t)
	at := macPlace(t, "NAS")
	v := newMemory("docs/a", "docs/silent", "docs/b")
	m := mountOnMac(t, f, v, at)
	if got := says(t, at, `cat "$M/docs/a"; ls "$M/docs"`); got != "content of docs/aa\nb\nsilent\n" {
		t.Fatalf("got %q", got)
	}
	release := v.hold("open docs/silent")
	defer release()
	waits := exec.Command("cat", filepath.Join(at, "docs", "silent"))
	if err := waits.Start(); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	time.Sleep(12 * time.Second) // so long after a read, the front looks whether the file is another one
	v.put("docs/a", "the new content")
	v.put("docs/c", "")
	time.Sleep(3 * time.Second)
	for time.Since(began) < 80*time.Second {
		if got := says(t, at, `cat "$M/docs/a"; ls "$M/docs"`); got != "the new contenta\nb\nc\nsilent\n" {
			t.Errorf("after %v, another program gets %q", time.Since(began), got)
		}
		time.Sleep(3 * time.Second)
	}
	err := waits.Wait()
	t.Logf("the program that waits has ended after %v: %v", time.Since(began), err)
	// The client asks twice: once in advance, whose error nobody hears, and then for the program (read, nfs_bioread).
	if took := time.Since(began); err == nil || took < 80*time.Second || took > 100*time.Second {
		t.Errorf("the program that waits: %v, after %v", err, took)
	}
	if err := m.Unmount(true); err != nil {
		t.Error(err)
	}
}

// An engine that stands still, and one that was killed: how long programs wait, and what they take the folders for. A new one comes all the time, because the
// client opens folders with what it remembers as soon as it takes the server for dead, and then it has no list for them.
func TestMacEngineThatStandsStill(t *testing.T) {
	t.Parallel()
	f := macFront(t)
	for _, signal := range []syscall.Signal{syscall.SIGSTOP, syscall.SIGKILL} {
		t.Run(signal.String(), func(t *testing.T) {
			t.Parallel()
			at := macPlace(t, "NAS")
			_, whole := manyFolders()
			other := startOtherEngine(t, at)
			var mu sync.Mutex
			var seen, errs, wrong int
			var longest time.Duration
			began := time.Now()
			look := func() {
				since := time.Since(began).Round(time.Millisecond)
				c := exec.CommandContext(t.Context(), "bash", "-c", `find "$M" -type f 2>&1 | sed "s:^$M:.:" | sort; exit ${PIPESTATUS[0]}`)
				c.Env = append(os.Environ(), "M="+at, "LC_ALL=C")
				out, err := c.Output()
				took := time.Since(began) - since
				mu.Lock()
				defer mu.Unlock()
				longest = max(longest, took)
				switch {
				case err != nil:
					errs++
				case string(out) == whole:
					seen++
				default:
					wrong++
					t.Errorf("find takes a folder for empty: begun after %v, for %v, and it has %q", since, took, out)
				}
			}
			for range 5 {
				look()
			}
			_ = other.Process.Signal(signal)
			began = time.Now()
			var all sync.WaitGroup
			for ; ; time.Sleep(300 * time.Millisecond) { // each is some processes, and a user can have only so many
				lines, err := f.os.table()
				if err == nil && !slices.ContainsFunc(lines, func(l line) bool { return l.at == at }) {
					t.Logf("the mount has gone after %v", time.Since(began))
					break
				}
				if time.Since(began) > 100*time.Second {
					t.Error("the mount stays")
					break
				}
				all.Go(look)
			}
			all.Wait()
			t.Logf("find: %d times all, %d times an error, %d times wrong, and the longest took %v", seen, errs, wrong, longest)
			_ = other.Process.Kill()
			_ = f.CleanUp(at, 0)
		})
	}
}

// The system tells everybody the handle of the folder that is mounted: NFS_MOUNTINFO asks for no right (read, nfs_vfs_sysctl), and "nfsstat -m -v" prints it.
// With a port of 127.0.0.1, another user read the files with it (tried). So nobody else may come to the server.
func TestMacTellsEverybodyTheHandle(t *testing.T) {
	t.Parallel()
	f := macFront(t)
	at := macPlace(t, "NAS")
	m := mountOnMac(t, f, newShelf(map[string]string{"a": "a secret"}), at)
	if !regexp.MustCompile(`fh 32 [0-9a-f]{64}`).MatchString(says(t, at, `nfsstat -m -v "$M"`)) {
		t.Log("nfsstat does not say the handle any more")
	}
	l, _, err := m.line()
	if err != nil || l == nil {
		t.Fatal(l, err)
	}
	if !isHeard(l.socket) {
		t.Fatalf("nobody listens at %s", l.socket)
	}
	if info, err := os.Lstat(filepath.Dir(l.socket)); err != nil || !f.os.isMine(info) {
		t.Errorf("the folder of the socket counts as one of another user: %v, %v", info, err)
	}
	if out, err := exec.Command("sudo", "-n", "-u", "nobody", "true").CombinedOutput(); err != nil {
		t.Skipf("nobody can be another user here without a password: %s", out)
	}
	const connects = `/usr/bin/perl -MSocket -e 'socket(S, AF_UNIX, SOCK_STREAM, 0); connect(S, sockaddr_un($ARGV[0])) or die "$!\n"; print "connected\n"' "$1" 2>&1`
	if got := says(t, at, connects, l.socket); got != "connected\n" {
		t.Errorf("this user does not come to the server: %s", got)
	}
	if got := says(t, at, "sudo -n -u nobody "+connects, l.socket); !strings.Contains(got, "Permission denied") {
		t.Errorf("another user comes to the server: %s", got)
	}
	if err := m.Unmount(false); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Dir(l.socket)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the folder of the socket after the unmount: %v", err)
	}
}

// cutter is a listener whose connections a test can cut.
type cutter struct {
	net.Listener
	mu    sync.Mutex
	conns []net.Conn
}

func (c *cutter) Accept() (net.Conn, error) {
	conn, err := c.Listener.Accept()
	if err == nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.conns = append(c.conns, conn)
	}
	return conn, err
}

// If a connection ends, such as that of a client that has not taken its answers for a while, the system comes to the same socket again.
func TestMacConnectsAgain(t *testing.T) {
	t.Parallel()
	f := macFront(t)
	var c *cutter
	serve := f.Serve
	f.Serve = func(l net.Listener, h nfs3.Handler, log *slog.Logger) Server {
		c = &cutter{Listener: l}
		return serve(c, h, log)
	}
	at := macPlace(t, "NAS")
	m := mountOnMac(t, f, newShelf(map[string]string{"a": "one", "b": "two"}), at)
	for _, name := range []string{"a", "b"} {
		c.mu.Lock()
		n := len(c.conns)
		for _, conn := range c.conns {
			_ = conn.Close()
		}
		c.conns = nil
		c.mu.Unlock()
		if want := map[string]string{"a": "one", "b": "two"}[name]; says(t, at, `cat "$M/$1"`, name) != want || n == 0 {
			t.Errorf("after the end of %d connections, a program does not get %s", n, name)
		}
	}
	if err := m.Unmount(true); err != nil {
		t.Error(err)
	}
}

func TestMacFolderAboveIsRenamed(t *testing.T) {
	t.Parallel()
	f := macFront(t)
	home := filepath.Dir(macPlace(t, "NAS"))
	above := filepath.Join(home, "servers")
	at := filepath.Join(above, "NAS")
	if err := errors.Join(os.Mkdir(above, 0o700), os.Mkdir(at, volume.Closed)); err != nil {
		t.Fatal(err)
	}
	m := mountOnMac(t, f, newShelf(map[string]string{"a": "a"}), at)
	if err := os.Rename(above, above+" 2"); err != nil {
		t.Skipf("macOS does not allow it: %v", err)
	}
	now := filepath.Join(above+" 2", "NAS")
	if got := m.Places(); !slices.Equal(got, []string{now}) {
		all, err := f.os.table()
		t.Errorf("it is at %q, want %q; the table: %+v, %v", got, now, all[len(all)-1], err)
	}
	if err := m.Unmount(false); err != nil {
		t.Error(err)
		_ = unix.Unmount(now, unix.MNT_FORCE)
	}
	wantModeOf(t, now, volume.Closed)
}

// In which form macOS asks for a name that programs write in two. The handler has to find the file for both.
func TestMacNamesInTwoForms(t *testing.T) {
	t.Parallel()
	f := macFront(t)
	at := macPlace(t, "NAS")
	const nfc, nfd = "caf\u00e9", "cafe\u0301"
	s := newShelf(map[string]string{nfc: "composed"})
	other := newShelf(map[string]string{nfd: "decomposed"})
	for form, one := range map[string]*shelf{"NFC": s, "NFD": other} {
		m := mountOnMac(t, f, one, at)
		for asked, name := range map[string]string{"NFC": nfc, "NFD": nfd} {
			text, err := os.ReadFile(filepath.Join(at, name))
			t.Logf("the server has %s, a program asks for %s: %q, %v", form, asked, text, err)
			if err != nil {
				t.Errorf("the server has %s, a program asks for %s: %v", form, asked, err)
			}
		}
		one.mu.Lock()
		t.Logf("the server has %s, and the handler has asked it for %+q", form, one.asked)
		one.mu.Unlock()
		if err := m.Unmount(true); err != nil {
			t.Error(err)
		}
	}
}

func TestMacRefusesAPlace(t *testing.T) {
	t.Parallel()
	f := macFront(t)
	const at = "/Users/Shared" // it is there, and of root
	if info, err := os.Lstat(at); err != nil || f.os.isMine(info) {
		t.Errorf("a folder of root counts as one of this user: %v, %v", info, err)
	}
	for _, isOurs := range []bool{false, true} {
		m, err := f.Mount(newShelf(nil), volume.Mount{Volume: "v_1", Name: "NAS", Place: at, IsOurs: isOurs})
		if err == nil {
			t.Errorf("a folder of root: mounted, and unmounted with %v", m.Unmount(true))
		} else if wire.CodeOf(err) != wire.CodeBadRequest || !strings.Contains(err.Error(), "is not the one that filebridge has made") {
			t.Errorf("a folder of root: %v", err)
		}
	}
	// Two at one place would hide each other.
	place := macPlace(t, "NAS")
	first := mountOnMac(t, f, newShelf(map[string]string{"a": "a"}), place)
	if _, err := f.Mount(newShelf(nil), volume.Mount{Volume: "v_2", Name: "NAS", Place: place, IsOurs: true}); err == nil || !strings.Contains(err.Error(), "Something else is mounted at") {
		t.Errorf("a second one at the same place: %v", err)
	}
	if err := first.Unmount(true); err != nil {
		t.Error(err)
	}
	if info, err := os.Lstat(place); err != nil || info.Mode() != fs.ModeDir {
		t.Errorf("the folder is %v, %v", info, err)
	}
}
