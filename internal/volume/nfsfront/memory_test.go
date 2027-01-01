package nfsfront

import (
	"cmp"
	"context"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// memory is a view of files in memory.
type memory struct {
	mu     sync.Mutex
	files  map[string]*thingInMemory // by path
	silent map[string]chan struct{}
	fails  map[string]error
	asked  []string // each question: "look", "list", "open" or "read", and the path
	reads  []int64  // the position of each
	open   int
	space  wire.Space
	puts   int
}

type thingInMemory struct {
	node volume.Node
	text string
	lost error // for a folder of which something is missing
}

func newMemory(files ...string) *memory {
	m := &memory{files: map[string]*thingInMemory{}, silent: map[string]chan struct{}{}, fails: map[string]error{}}
	m.files[""] = &thingInMemory{node: volume.Node{Kind: wire.Folder, File: "root"}}
	for _, f := range files {
		m.put(f, "content of "+f)
	}
	return m
}

// put makes a file with a new version. A path with a slash at the end is a folder.
func (m *memory) put(name, text string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.puts++
	at := time.Date(2026, 12, 24, 18, 0, m.puts, 0, time.UTC)
	for dir := path.Dir(strings.TrimSuffix(name, "/")); dir != "."; dir = path.Dir(dir) {
		if m.files[dir] == nil {
			m.files[dir] = &thingInMemory{node: volume.Node{Path: dir, File: "folder " + dir, Kind: wire.Folder, MTime: &at}}
		}
	}
	if dir, ok := strings.CutSuffix(name, "/"); ok {
		m.files[dir] = &thingInMemory{node: volume.Node{Path: dir, File: "folder " + dir, Kind: wire.Folder, MTime: &at}}
		return
	}
	version := at.String()
	m.files[name] = &thingInMemory{text: text, node: volume.Node{
		Path: name, File: name + "\x00" + version, Kind: wire.File, Size: int64(len(text)), MTime: &at, Version: version,
	}}
}

func (m *memory) change(name string, how func(*thingInMemory)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := *m.files[name]
	how(&now)
	m.files[name] = &now
}

func (m *memory) remove(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.files, name)
}

// hold makes the server silent about a question, until the result is called.
func (m *memory) hold(question string) (release func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	silent := make(chan struct{})
	m.silent[question] = silent
	return sync.OnceFunc(func() { m.answer(question) })
}

// answer ends what hold has begun.
func (m *memory) answer(question string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if silent := m.silent[question]; silent != nil {
		delete(m.silent, question)
		close(silent)
	}
}

func (m *memory) fail(question string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fails[question] = err
}

// everything is a question for fail that means all of them.
const everything = "everything"

func (m *memory) ask(ctx context.Context, question string) error {
	m.mu.Lock()
	m.asked = append(m.asked, question)
	silent, err := m.silent[question], cmp.Or(m.fails[question], m.fails[everything])
	m.mu.Unlock()
	if silent != nil {
		select {
		case <-silent:
		case <-ctx.Done():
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

func (m *memory) Root() volume.Node { return m.files[""].node }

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
	if t == nil {
		return nil, wire.Errorf(wire.CodePathNotFound, "there is no %s", file.Path)
	}
	isSame := rough(t.node.Version) == rough(file.Version)
	if file.IsUnmeasured() && isSame {
		measured := *t
		measured.node.Size, measured.node.Version = int64(len(t.text)), "whole "+rough(file.Version)
		measured.node.File = file.Path + "\x00" + measured.node.Version
		m.files[file.Path] = &measured
		return nil, wire.Errorf(wire.CodeChanged, "the size is known by now")
	}
	if !isSame {
		return nil, wire.Errorf(wire.CodeChanged, "%s is another file", file.Path)
	}
	m.open++
	return &memoryReader{m, file.Path, t}, nil
}

func (m *memory) Space(ctx context.Context) wire.Space {
	m.ask(ctx, "space")
	return m.space
}

// rough is a version without what says whether somebody has found out the size.
func rough(version string) string {
	return strings.TrimPrefix(strings.TrimPrefix(version, "unknown "), "whole ")
}

type memoryReader struct {
	m  *memory
	at string
	*thingInMemory
}

func (r *memoryReader) ReadAt(ctx context.Context, p []byte, off int64) (int, error) {
	r.m.mu.Lock()
	r.m.reads = append(r.m.reads, off)
	isSame := r.m.files[r.at] != nil && rough(r.m.files[r.at].node.Version) == rough(r.node.Version)
	r.m.mu.Unlock()
	if err := r.m.ask(ctx, "read "+r.at); err != nil {
		return 0, err
	}
	if !isSame {
		return 0, wire.Errorf(wire.CodeChanged, "%s is another file", r.at)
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

var ours = &nfs3.Caller{UID: uint32(os.Getuid())}

// mount is a handler that a test asks directly.
type mount struct {
	*testing.T
	*handler
	top nfs3.Handle
}

func mounted(t *testing.T, v volume.View) *mount {
	t.Helper()
	h, path := NewHandler(v, volume.Mount{Volume: "v_test", Name: "NAS"})
	m := &mount{T: t, handler: h.(*handler)}
	t.Cleanup(func() { m.handler.Close() })
	var err error
	if m.top, err = m.handler.Mount(t.Context(), ours, path); err != nil {
		t.Fatal(err)
	}
	return m
}

// find looks for something name by name, as the client does.
func (m *mount) find(path string) (nfs3.Lookup, error) {
	found := nfs3.Lookup{Handle: m.top}
	for name := range strings.SplitSeq(path, "/") {
		var err error
		if found, err = m.handler.Lookup(m.Context(), found.Handle, name); err != nil {
			return found, err
		}
	}
	return found, nil
}

func (m *mount) must(path string) nfs3.Lookup {
	m.Helper()
	found, err := m.find(path)
	if err != nil {
		m.Fatalf("%s: %v", path, err)
	}
	return found
}

func (m *mount) stat(h nfs3.Handle) *nfs3.Attr {
	m.Helper()
	a, err := m.handler.GetAttr(m.Context(), h)
	if err != nil {
		m.Fatal(err)
	}
	return a
}

// want compares the error of a call.
func (m *mount) want(what string, err, want error) {
	m.Helper()
	if err != want {
		m.Errorf("%s: got %v, want %v", what, err, want)
	}
}

// forgetsLists is what happens when nobody has needed one for a while.
func (m *mount) forgetsLists() {
	m.mu.Lock()
	defer m.mu.Unlock()
	clear(m.lists.by)
	m.lists.names = 0
}

func (m *mount) read(h nfs3.Handle, off uint64, count uint32) (string, error) {
	r, err := m.handler.Read(m.Context(), h, off, count)
	return string(r.Data), err
}

// names lists a folder in parts, as the client does.
func (m *mount) names(dir nfs3.Handle, isPlus bool, most int) (all []nfs3.Entry, err error) {
	var cookie uint64
	var verifier nfs3.Verifier
	for {
		l, err := m.handler.ReadDir(m.Context(), dir, cookie, verifier, isPlus, most)
		if err != nil {
			return all, err
		}
		if len(l.Entries) == 0 && !l.IsEnd {
			m.Fatal("a part of a list has nothing, and says that there is more")
		}
		all = append(all, l.Entries...)
		if l.IsEnd {
			return all, nil
		}
		cookie, verifier = all[len(all)-1].Cookie, l.Verifier
	}
}

// inBubble is a test with the clock of synctest.
func inBubble(test func(t *testing.T)) func(t *testing.T) {
	return func(t *testing.T) { synctest.Test(t, test) }
}
