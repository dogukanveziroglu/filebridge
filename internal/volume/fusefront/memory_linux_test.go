package fusefront

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// memory is a view of files in memory.
type memory struct {
	mu       sync.Mutex
	files    map[string]*thing // by path
	silent   map[string]chan struct{}
	fails    map[string]error
	asked    []string // each question: "look", "list", "open" or "read", and the path
	broken   []string // those that a program has not waited for
	waiting  chan string
	open     int
	space    wire.Space
	room     int64            // of a writable one; 0 is no limit
	longest  int              // of its names, or 0
	isShared bool             // see volume.Writable
	openers  []volume.Program // those that have opened a file, see volume.Noter
}

type thing struct {
	node volume.Node
	text string
	lost error // for a folder of which something is missing

	isHere bool // the content is on this computer, see writable
}

func newMemory(files ...string) *memory {
	m := &memory{files: map[string]*thing{}, silent: map[string]chan struct{}{}, fails: map[string]error{}, waiting: make(chan string, 1000)}
	m.files[""] = &thing{node: volume.Node{Kind: wire.Folder}}
	for _, f := range files {
		m.put(f, "content of "+f)
	}
	return m
}

// put makes a file with a new version. A path with a slash at the end is a folder.
func (m *memory) put(name, text string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	at := time.Date(2026, 12, 24, 18, 0, len(m.asked)%60, 0, time.UTC)
	for dir := path.Dir(strings.TrimSuffix(name, "/")); dir != "."; dir = path.Dir(dir) {
		if m.files[dir] == nil {
			m.files[dir] = &thing{node: volume.Node{Path: dir, File: dir, Kind: wire.Folder, MTime: &at}}
		}
	}
	t := &thing{text: text, node: volume.Node{Kind: wire.File, Size: int64(len(text)), MTime: &at, Version: text[:min(len(text), 100)]}}
	if dir, ok := strings.CutSuffix(name, "/"); ok {
		name, t.node = dir, volume.Node{Kind: wire.Folder, MTime: &at}
	}
	t.node.Path, t.node.File = name, name+"\x00"+t.node.Version
	m.files[name] = t
}

func (m *memory) change(name string, how func(*thing)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := *m.files[name]
	how(&now)
	m.files[name] = &now
}

// hold makes the server silent about a question, until the result is called.
func (m *memory) hold(question string) (release func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	silent := make(chan struct{})
	m.silent[question] = silent
	return sync.OnceFunc(func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		delete(m.silent, question)
		close(silent)
	})
}

func (m *memory) ask(ctx context.Context, question string) error {
	m.mu.Lock()
	m.asked = append(m.asked, question)
	silent, err := m.silent[question], m.fails[question]
	m.mu.Unlock()
	if silent != nil {
		m.waiting <- question
		select {
		case <-silent:
		case <-ctx.Done():
			m.mu.Lock()
			defer m.mu.Unlock()
			m.broken = append(m.broken, question)
			return ctx.Err()
		}
	}
	return err
}

func (m *memory) count(question string) (n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, q := range m.asked {
		if q == question {
			n++
		}
	}
	return n
}

func (m *memory) isBroken(question string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Contains(m.broken, question)
}

func (m *memory) Root() volume.Node { return volume.Node{Kind: wire.Folder} }

func (m *memory) Look(ctx context.Context, folder volume.Node, name string) (volume.Node, error) {
	at := path.Join(folder.Path, name)
	if err := m.ask(ctx, "look "+at); err != nil {
		return volume.Node{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if t := m.files[at]; t != nil {
		return t.node, nil
	}
	return volume.Node{}, wire.Errorf(wire.CodePathNotFound, "there is no %s", at)
}

func (m *memory) List(ctx context.Context, folder volume.Node) (all []volume.Named, err error) {
	if err := m.ask(ctx, "list "+folder.Path); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.files[folder.Path] == nil {
		return nil, wire.Errorf(wire.CodePathNotFound, "there is no %s", folder.Path)
	}
	for at, t := range m.files {
		if at != "" && strings.TrimPrefix(path.Dir(at), ".") == folder.Path {
			all = append(all, volume.Named{Name: path.Base(at), Node: t.node})
		}
	}
	slices.SortFunc(all, func(a, b volume.Named) int { return cmp.Compare(a.Name, b.Name) })
	return all, m.files[folder.Path].lost
}

func (m *memory) Open(ctx context.Context, file volume.Node) (volume.Reader, error) {
	if err := m.ask(ctx, "open "+file.Path); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	t := m.files[file.Path]
	if t == nil || t.node.Version != file.Version {
		return nil, wire.Errorf(wire.CodeChanged, "%s is another file", file.Path)
	}
	m.open++
	return &memoryReader{m, file.Path, t}, nil
}

func (m *memory) Opened(_ context.Context, file volume.Node, r volume.Reader, by volume.Program) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.files[file.Path] != nil && r != nil {
		m.openers = append(m.openers, by)
	}
}

func (m *memory) Space(ctx context.Context) wire.Space {
	m.ask(ctx, "space")
	return m.space
}

type memoryReader struct {
	m  *memory
	at string
	*thing
}

func (r *memoryReader) ReadAt(ctx context.Context, p []byte, off int64) (int, error) {
	if err := r.m.ask(ctx, "read "+r.at); err != nil {
		return 0, err
	}
	n := copy(p, r.text[min(off, int64(len(r.text))):])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (r *memoryReader) Close() error {
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	r.m.open--
	return nil
}

func (m *memory) openFiles() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.open
}

// server is a mount for a test.
type server struct {
	t     *testing.T
	front *front
	place string // $M for the commands
	volume.Mounted
}

func testFront(t *testing.T) *front {
	t.Helper()
	testssh.NeedMounts(t)
	f := newFront(slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelDebug})))
	f.every = 50 * time.Millisecond
	if err := f.Problem(); err != nil {
		t.Skip(err)
	}
	return f
}

// newPlace returns an empty folder as the engine makes it, two levels below the one of the test.
func newPlace(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	place := filepath.Join(dir, "up", "NAS")
	if err := os.MkdirAll(place, 0o700); err != nil {
		t.Fatal(err)
	}
	return place
}

func mountView(t *testing.T, v volume.View) *server {
	t.Helper()
	f := testFront(t)
	return mountAt(t, f, v, volume.Mount{Volume: "v_test", Name: "NAS", Place: newPlace(t), IsOurs: true})
}

func mountAt(t *testing.T, f *front, v volume.View, m volume.Mount) *server {
	t.Helper()
	mounted, err := f.Mount(v, m)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		mounted.Unmount(true)
		os.Chmod(m.Place, 0o700) // so that it can be deleted
		for end := time.Now().Add(20 * time.Second); !isClosed(mounted.Ended()); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("this has never happened: the front has ended\n%s", whatHolds(mounted.Number()))
			}
		}
	})
	return &server{t, f, m.Place, mounted}
}

// whatHolds says what is known of a mount that does not end: how many requests have no answer, which program has the mount in a table of its own or uses something of
// it, and what everybody does here.
func whatHolds(number uint32) string {
	var all strings.Builder
	waiting, err := os.ReadFile(fmt.Sprintf("/sys/fs/fuse/connections/%d/waiting", number))
	fmt.Fprintf(&all, "requests without an answer: %s %v\n", strings.TrimSpace(string(waiting)), err)
	tables, _ := filepath.Glob("/proc/[0-9]*/mountinfo")
	for _, table := range tables {
		if text, err := os.ReadFile(table); err == nil && strings.Contains(string(text), fmt.Sprintf(" 0:%d ", number)) {
			name, _ := os.ReadFile(filepath.Join(filepath.Dir(table), "comm"))
			fmt.Fprintf(&all, "%s, %s, has it in its table\n", table, strings.TrimSpace(string(name)))
		}
	}
	for _, pattern := range []string{"cwd", "root", "exe", "fd/*"} {
		used, _ := filepath.Glob("/proc/[0-9]*/" + pattern)
		for _, one := range used {
			var is unix.Statx_t // which asks nobody, or this would wait for the mount itself
			if unix.Statx(unix.AT_FDCWD, one, unix.AT_STATX_DONT_SYNC, unix.STATX_TYPE, &is) == nil && is.Dev_major == 0 && is.Dev_minor == number {
				name, _ := os.ReadFile(filepath.Join("/proc", strings.Split(one, "/")[2], "comm"))
				fmt.Fprintf(&all, "%s, %s, is something of it\n", one, strings.TrimSpace(string(name)))
			}
		}
	}
	stacks := make([]byte, 1<<20)
	return all.String() + string(stacks[:runtime.Stack(stacks, true)])
}

func isClosed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// soon waits for something that has to happen, however slow the computer is.
func soon(t *testing.T, what string, is func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !is(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("this has never happened: %s", what)
		}
	}
}

// command is a program that uses the mount.
func (s *server) command(name string, args ...string) *exec.Cmd {
	c := exec.CommandContext(s.t.Context(), name, args...)
	c.Dir = filepath.Dir(s.place)
	c.Env = append(os.Environ(), "LC_ALL=C", "M="+s.place)
	return c
}

// sh runs a script and returns what it writes, with $M for the place.
func (s *server) sh(script string) string {
	s.t.Helper()
	var out bytes.Buffer
	c := s.command("sh", "-c", script)
	c.Stdout, c.Stderr = &out, &out
	c.Run()
	return strings.ReplaceAll(strings.TrimSpace(out.String()), s.place, "$M")
}

func (s *server) at(name string) string { return filepath.Join(s.place, name) }

func (s *server) want(script, want string) {
	s.t.Helper()
	if got := s.sh(script); got != want {
		s.t.Errorf("%s\ngot:  %s\nwant: %s", script, got, want)
	}
}
