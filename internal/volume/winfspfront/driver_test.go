package winfspfront

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	ofServers "github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// saving is a volume in which programs of Windows write, with everything that is there but Windows itself. In place of that is the driver below, which asks
// what WinFsp asks, in the same order (*read*, src/dll/fsop.c and src/sys), so the rules can be tried on every system.
type saving struct {
	*testing.T
	*programs
	to     *reach
	server *testssh.Server
	root   string // the folder of the server, on this computer

	// calls is held during each call of the driver, and by whoever takes the drive away.
	calls sync.RWMutex
	mu    sync.Mutex
	back  []string          // the paths whose memory Windows was asked to give back
	sends func()            // what it sends then
	nodes map[string]*fcb   // what programs have open, by the folded path
	who   map[int]*somebody // by the number of the process
}

// fcb is what the driver has of a path that is open.
type fcb struct {
	handles   int
	isPending bool // it is deleted with its last handle
}

// somebody is a program.
type somebody struct {
	mu sync.Mutex
	is end
}

func (s *somebody) ends(how end) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.is = how
}

func newSaving(t *testing.T, config testssh.Config, files map[string]string) *saving {
	t.Helper()
	config.Dir = t.TempDir()
	s := &saving{T: t, root: config.Dir, nodes: map[string]*fcb{}, who: map[int]*somebody{}}
	for name, text := range files {
		s.put(name, text, time.Now().Add(-time.Hour))
	}
	s.to = overSFTP(t, config)
	s.server = s.to.server
	s.mount(s.to.writes(t, ""))
	return s
}

func (s *saving) mount(v volume.View) {
	s.programs = newPrograms("v_test", v, slog.New(slog.NewTextHandler(s.Output(), &slog.HandlerOptions{Level: slog.LevelWarn})), func(path string, _ bool) bool {
		s.mu.Lock()
		s.back = append(s.back, path)
		sends := s.sends
		s.mu.Unlock()
		if sends != nil {
			sends()
		}
		return true
	})
	s.Cleanup(s.programs.goesAway)
}

// comesBack takes the drive away by force and shows it once more. As WinFsp does it, it waits for the calls that are at work, and nobody hears of the files that were
// open any more.
func (s *saving) comesBack(v volume.View, patience time.Duration) {
	old := s.programs
	old.lets(patience)
	old.cancel()
	s.calls.Lock()
	defer s.calls.Unlock()
	old.goesAway()
	s.nodes = map[string]*fcb{}
	s.mount(v)
}

// put is what somebody else does at the server.
func (s *saving) put(name, text string, at time.Time) {
	s.Helper()
	full := filepath.Join(s.root, name)
	if err := errors.Join(os.MkdirAll(filepath.Dir(full), 0o700), os.WriteFile(full, []byte(text), 0o600), os.Chtimes(full, at, at)); err != nil {
		s.Fatal(err)
	}
}

// filesIn returns the files of a folder on this computer with their content, and "" for a folder. The trash of filebridge does not count.
func filesIn(t *testing.T, root string) map[string]string {
	t.Helper()
	all := map[string]string{}
	err := filepath.WalkDir(root, func(at string, d fs.DirEntry, err error) error {
		if err != nil || at == root {
			return err
		}
		name, _ := filepath.Rel(root, at)
		name = filepath.ToSlash(name)
		if d.IsDir() && ofServers.IsTrash(d.Name()) {
			return fs.SkipDir
		}
		if d.IsDir() {
			all[name+"/"] = ""
			return nil
		}
		text, err := os.ReadFile(at)
		all[name] = string(text)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return all
}

func (s *saving) wantServer(want map[string]string) {
	s.Helper()
	if left := s.to.sent(s.T); len(left) > 0 {
		s.Errorf("not sent: %+v", left)
	}
	if got := filesIn(s.T, s.root); !maps.Equal(got, want) {
		s.Errorf("the server has %.300q, want %.300q", got, want)
	}
}

// inTrash returns what is in the trash of the server.
func (s *saving) inTrash() (all []string) {
	s.Helper()
	_ = filepath.WalkDir(s.root, func(at string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.Contains(filepath.ToSlash(at), "/"+ofServers.Trash) {
			text, _ := os.ReadFile(at)
			all = append(all, string(text))
		}
		return nil
	})
	slices.Sort(all)
	return all
}

// handle is one of a program.
type handle struct {
	s        *saving
	p        *programs // of the drive that it is on
	o        *opened
	key      uintptr
	node     *fcb
	at       string
	off      int64
	isPOSIX  bool // it deletes what it has open as DeleteFile of Windows 10 does it
	isClosed bool
}

// somebody returns how a program is, by its number.
func (s *saving) somebody(pid int) *somebody {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.who[pid] == nil {
		s.who[pid] = &somebody{}
	}
	return s.who[pid]
}

func (s *saving) program(pid int) *program {
	is := s.somebody(pid)
	return &program{pid: uint32(pid), Program: volume.Program{PID: pid, Start: time.Unix(int64(pid), 0)}, is: func() end {
		is.mu.Lock()
		defer is.mu.Unlock()
		return is.is
	}}
}

// openFor is CreateFile. path has slashes, and how is one of the ways above.
func (s *saving) openFor(pid int, name string, access, how, options uint32) (*handle, error) {
	s.calls.RLock()
	defer s.calls.RUnlock()
	at := `\` + strings.ReplaceAll(name, "/", `\`)
	q := question{at: at, access: access, options: how<<24 | options, by: s.program(pid), shares: sharesReads | sharesWrites | sharesDeletions}
	ctx := context.Background()
	isThere := func() (bool, error) { // GetSecurityByName
		_, _, isBelow, err := s.look(ctx, at)
		if err != nil && (isBelow || wire.CodeOf(err) != wire.CodePathNotFound) {
			return false, err
		}
		return err == nil, nil
	}
	is, err := true, error(nil)
	if how != makesNew {
		if is, err = isThere(); err != nil {
			return nil, err
		}
	}
	var o *opened
	isCreated := how == makesNew || !is
	switch {
	case isCreated && (how == opensOld || how == overwrites):
		return nil, fs.ErrNotExist
	case isCreated:
		o, _, err = s.creates(q)
	default:
		o, _, err = s.opens(q)
	}
	if err != nil {
		return nil, err
	}
	o.access, o.shares = q.access, q.shares
	h := &handle{s: s, p: s.programs, o: o, at: at, key: s.keep(o, at)}
	if o.wantsContent() && !s.makesRoom(o) {
		s.closes(h.key)
		return nil, errBusy
	}
	if options&goesAtClose != 0 {
		if err := s.marks(o); err != nil {
			s.closes(h.key)
			return nil, err
		}
	}
	s.mu.Lock()
	n := s.nodes[folded(at)]
	if n == nil {
		n = &fcb{}
		s.nodes[folded(at)] = n
	}
	isPending := n.isPending
	if !isPending {
		n.handles++
	}
	h.node = n
	s.mu.Unlock()
	if isPending {
		s.closes(h.key)
		return nil, errLeaves
	}
	if q.empties() && !isCreated {
		if err := s.overwrites(o); err != nil {
			s.closes(h.key)
			s.lost(h)
			return nil, err
		}
	}
	h.isPOSIX = true
	return h, nil
}

// lost takes a handle out of what the driver has.
func (s *saving) lost(h *handle) (isLast bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h.node.handles--
	if h.node.handles > 0 {
		return false
	}
	for key, n := range s.nodes {
		if n == h.node {
			delete(s.nodes, key)
		}
	}
	return true
}

// errGone is what the driver says itself when the drive has gone.
var errGone = errors.New("the drive has gone")

// enters is before each call. After it, leave ends the call, unless there is an error.
func (h *handle) enters() (leave func(), err error) {
	h.s.calls.RLock()
	if h.p != h.s.programs {
		h.s.calls.RUnlock()
		return nil, errGone
	}
	return h.s.calls.RUnlock, nil
}

func (h *handle) puts(text string, off int64, isFromMemory bool) (int, error) {
	leave, err := h.enters()
	if err != nil {
		return 0, err
	}
	defer leave()
	return h.p.write(h.o, []byte(text), off, isFromMemory)
}

func (h *handle) write(text string) error {
	n, err := h.puts(text, h.off, false)
	h.off += int64(n)
	return err
}

func (h *handle) writeAt(text string, off int64) error {
	_, err := h.puts(text, off, false)
	return err
}

// fromMemory is a write of Windows, for what the program has changed in its memory of the file.
func (h *handle) fromMemory(text string, off int64) error {
	_, err := h.puts(text, off, true)
	return err
}

func (h *handle) readAll() (string, error) {
	leave, err := h.enters()
	if err != nil {
		return "", err
	}
	defer leave()
	var all []byte
	for part := make([]byte, 32<<10); ; {
		n, err := h.s.read(h.o, part, int64(len(all)))
		all = append(all, part[:n]...)
		if err == io.EOF || err == nil && n == 0 {
			return string(all), nil
		} else if err != nil {
			return string(all), err
		}
	}
}

func (h *handle) size() int64 {
	n, _ := h.s.node(h.key)
	return n.Size
}

// remove is SetFileInformationByHandle with FileDispositionInfo.
func (h *handle) remove(isIt bool) error {
	leave, err := h.enters()
	if err != nil {
		return err
	}
	defer leave()
	if err := h.s.deletes(h.o, isIt); err != nil {
		return err
	}
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	h.node.isPending = isIt
	return nil
}

func (h *handle) rename(to string, isOver bool) error {
	at := `\` + strings.ReplaceAll(to, "/", `\`)
	leave, err := h.enters()
	if err != nil {
		return err
	}
	defer leave()
	if err := h.s.renames(h.o, h.at, at, isOver); err != nil {
		return err
	}
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	for key, n := range maps.Clone(h.s.nodes) {
		if rest, isIt := under(key, folded(h.at)); isIt {
			delete(h.s.nodes, key)
			h.s.nodes[folded(at)+rest] = n
		}
	}
	h.at = at
	return nil
}

// close is CloseHandle, or what the system does when a program has ended.
func (h *handle) close() {
	h.cleanUp()
	h.release()
}

// cleanUp is the first half of it. The second one comes when nobody has the file in his memory any more.
func (h *handle) cleanUp() {
	if h.isClosed {
		return
	}
	h.isClosed = true
	leave, err := h.enters()
	if err != nil {
		return
	}
	defer leave()
	h.s.mu.Lock()
	h.node.isPending = h.node.isPending || h.o.goes
	isDeleted := h.node.isPending && (h.isPOSIX || h.node.handles == 1)
	h.s.mu.Unlock()
	h.p.cleanUp(h.o, isDeleted)
	h.s.lost(h)
	if isDeleted { // whoever still has it open goes on with something that has no name
		h.s.mu.Lock()
		defer h.s.mu.Unlock()
		if h.s.nodes[folded(h.at)] == h.node {
			delete(h.s.nodes, folded(h.at))
		}
	}
}

func (h *handle) release() {
	if leave, err := h.enters(); err == nil {
		defer leave()
		h.p.closes(h.key)
	}
}

// These are what a program does with one call.

const usual = readsData | writesData

// saves writes a file as a shell does it.
func (s *saving) saves(name, text string) {
	s.Helper()
	if err := s.savesAs(1, name, text); err != nil {
		s.Errorf("%s: %v", name, err)
	}
}

func (s *saving) savesAs(pid int, name, text string) error {
	h, err := s.openFor(pid, name, writesData, overwritesOrMakes, 0)
	if err != nil {
		return err
	}
	defer h.close()
	return h.write(text)
}

func (s *saving) reads(pid int, name string) (string, error) {
	h, err := s.openFor(pid, name, readsData, opensOld, 0)
	if err != nil {
		return "", err
	}
	defer h.close()
	return h.readAll()
}

// remove is DeleteFile and RemoveDirectory.
func (s *saving) remove(pid int, name string) error {
	h, err := s.openFor(pid, name, deletes, opensOld, 0)
	if err != nil {
		return err
	}
	defer h.close()
	return h.remove(true)
}

// rename is MoveFileEx.
func (s *saving) rename(pid int, from, to string, isOver bool) error {
	h, err := s.openFor(pid, from, deletes, opensOld, 0)
	if err != nil {
		return err
	}
	defer h.close()
	return h.rename(to, isOver)
}

func (s *saving) mkdir(name string) error {
	h, err := s.openFor(1, name, readsData, makesNew, isForAFolder)
	if err == nil {
		h.close()
	}
	return err
}

func (s *saving) setsTime(name string, at time.Time) error {
	h, err := s.openFor(1, name, 0x100, opensOld, 0)
	if err != nil {
		return err
	}
	defer h.close()
	return s.setTime(h.o, at)
}

// lists returns the paths, the sizes and the times of everything below a folder. A time of today is "now".
func (s *saving) lists(folder string) (all []string, err error) {
	h, err := s.openFor(1, folder, readsData, opensOld, 0)
	if err != nil {
		return nil, err
	}
	defer h.close()
	for _, item := range h.o.names.all {
		full, n := path.Join(folder, item.Name), item.Node
		if n.Kind == wire.Folder {
			below, err := s.lists(full)
			if err != nil {
				return nil, err
			}
			all = append(append(all, full+"/"), below...)
			continue
		}
		all = append(all, lineOf(full, s.writes.Now(n).Size, *s.writes.Now(n).MTime))
	}
	return all, nil
}

func lineOf(name string, size int64, at time.Time) string {
	when := "now"
	if at.Unix() < 1600000000 {
		when = fmt.Sprint(at.Unix())
	}
	return fmt.Sprintf("%s %d %s", name, size, when)
}
