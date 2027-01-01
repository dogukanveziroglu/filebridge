package volume

import (
	"cmp"
	"context"
	"io"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// coreServer is a server in memory. It does what Files promises, and with synctest its time only passes when nobody has anything to do.
type coreServer struct {
	mu    sync.Mutex
	files map[string]*coreFile // by the whole path; a folder has no data
	room  Room
	// delay is how long each request takes, and speed how many bytes come in a second, if it is not 0.
	delay time.Duration
	speed int64
	lost  map[string]string      // the reason why a list is not complete, by its folder
	skips func(path string) bool // what is missing in such a list, or nil
	dead  map[string]bool        // paths of links that lead nowhere
	fails map[string]error       // by path, for everything about it
	// isEarly says that lists show the folder as it was when they were asked for, and not when they are there.
	isEarly bool
	// hangs has the paths, with everything below them, that do not answer until thaw. "" is all of the server.
	hangs map[string]chan struct{}
	down  error
	drops int  // so many requests lose their connection
	isFTP bool // it never says for certain that something is missing

	looked        func(path, text string) // hears of each answer to Look; can be nil
	underway      func(call string)       // happens while an answer to Look or List is on its way, such as "list docs"; can be nil
	calls         []string
	streams, most int // at the moment, and at one time
	lists, listed int
	together      int   // the most streams and lists at one time
	stored        int64 // what all streams have in store
	knowsNoModes  bool
	space         wire.Space
}

type coreFile struct {
	data   []byte
	kind   wire.EntryKind
	mtime  *time.Time
	listed *time.Time // what lists say in place of it
	rough  *time.Time // the same, if the server says itself that this is not mtime
	says   *int64     // the same for the size
	noSize bool
	mode   fs.FileMode
}

func newCoreServer() *coreServer {
	return &coreServer{files: map[string]*coreFile{"": {kind: wire.Folder}}, room: Room{Connection: "c_1", Streams: 8, Lists: 4}, lost: map[string]string{}, dead: map[string]bool{}, fails: map[string]error{}, hangs: map[string]chan struct{}{}}
}

// put writes a file and the folders above it. A path that ends with / is a folder.
func (s *coreServer) put(path, data string) *coreFile {
	s.mu.Lock()
	defer s.mu.Unlock()
	old := time.Now().Add(-time.Hour - 7*time.Second) // and no full minute, see isYoung
	for i, char := range path {
		if char == '/' && s.files[path[:i]] == nil {
			s.files[path[:i]] = &coreFile{kind: wire.Folder, mtime: &old}
		}
	}
	if strings.HasSuffix(path, "/") {
		return s.files[strings.TrimSuffix(path, "/")]
	}
	f := &coreFile{kind: wire.File, data: []byte(data), mtime: &old}
	s.files[path] = f
	return f
}

func (s *coreServer) set(change func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change()
}

// goes takes away everything at a path. What was a link to it stays behind, if isLink is true.
func (s *coreServer) goes(path string, isLink bool) (back func()) {
	taken := map[string]*coreFile{}
	s.set(func() {
		for at, f := range s.files {
			if isIn(at, path) {
				taken[at] = f
				delete(s.files, at)
			}
		}
		if delete(s.dead, path); isLink {
			s.dead[path] = true
		}
	})
	return func() {
		s.set(func() {
			delete(s.dead, path)
			for at, f := range taken {
				s.files[at] = f
			}
		})
	}
}

func (s *coreServer) freeze(path string) { s.set(func() { s.hangs[path] = make(chan struct{}) }) }
func (s *coreServer) thaw(path string) {
	s.set(func() {
		close(s.hangs[path])
		delete(s.hangs, path)
	})
}

// count returns how many requests have begun with a text.
func (s *coreServer) count(prefix string) (n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, call := range s.calls {
		if strings.HasPrefix(call, prefix) {
			n++
		}
	}
	return n
}

// answers waits until the server would say something about a path, for as long as rcl does.
func (s *coreServer) answers(ctx context.Context, path string, limit time.Duration) error {
	s.mu.Lock()
	delay, down, isLost := s.delay, s.down, s.drops > 0
	if isLost {
		s.drops--
	}
	var hangs chan struct{}
	for at, until := range s.hangs {
		if at == "" || path == at || strings.HasPrefix(path, at+"/") {
			hangs = until
		}
	}
	s.mu.Unlock()
	switch {
	case isLost:
		return wire.Errorf(wire.CodeRemoteUnreachable, "the connection was lost")
	case down != nil:
		return down
	}
	timer := time.NewTimer(limit)
	defer timer.Stop()
	if hangs != nil {
		select {
		case <-hangs:
		case <-timer.C:
			return wire.Errorf(wire.CodeRemoteTimeout, "no answer")
		case <-ctx.Done():
			return wire.Errorf(wire.CodeRemoteTimeout, "%w", ctx.Err())
		}
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return wire.Errorf(wire.CodeRemoteTimeout, "%w", ctx.Err())
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fails[path]
}

func (s *coreServer) answered(call string) {
	s.mu.Lock()
	underway := s.underway
	s.mu.Unlock()
	if underway != nil {
		underway(call)
	}
}

func (s *coreServer) entry(path string, f *coreFile, isList bool) wire.Entry {
	_, name := split(path)
	e := wire.Entry{Name: name, Path: path, Kind: f.kind, MTime: f.mtime, Mode: uint32(f.mode)}
	if isList && f.listed != nil {
		e.MTime = cmp.Or(f.listed, e.MTime)
		if f.listed.IsZero() {
			e.MTime = nil
		}
	}
	if e.Listed = f.rough; isList && f.rough != nil {
		e.MTime = nil
	}
	if size := int64(len(f.data)); f.kind == wire.File && !f.noSize {
		if e.Size = &size; isList {
			e.Size = cmp.Or(f.says, e.Size)
		}
	} else if isList {
		e.Size = f.says
	}
	return e
}

const coreUnhurried = 150 * time.Second

func (s *coreServer) List(ctx context.Context, at wire.Location) (wire.Listing, error) {
	s.set(func() {
		s.calls = append(s.calls, "list "+at.Path)
		s.lists++
		s.listed, s.together = max(s.listed, s.lists), max(s.together, s.streams+s.lists)
	})
	defer s.set(func() { s.lists-- })
	early, earlyErr := s.listing(at)
	if err := s.answers(ctx, at.Path, coreUnhurried); err != nil {
		return wire.Listing{}, err
	}
	defer s.answered("list " + at.Path)
	if s.isEarly {
		return early, earlyErr
	}
	return s.listing(at)
}

func (s *coreServer) listing(at wire.Location) (wire.Listing, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch f := s.files[at.Path]; {
	case f == nil:
		return wire.Listing{}, missing(at.Path)
	case f.kind != wire.Folder:
		return wire.Listing{}, wire.Errorf(wire.CodeNotAFolder, "%q is a file", at.Path)
	}
	l := wire.Listing{Lost: s.lost[at.Path], Complete: s.lost[at.Path] == ""}
	for path, f := range s.files {
		if dir, _ := split(path); path != "" && dir == at.Path && (l.Lost == "" || s.skips == nil || !s.skips(path)) {
			l.Entries = append(l.Entries, s.entry(path, f, true))
		}
	}
	for path := range s.dead {
		if dir, name := split(path); dir == at.Path {
			l.Complete, l.Dead = false, append(l.Dead, name)
		}
	}
	slices.SortFunc(l.Entries, func(a, b wire.Entry) int { return cmp.Compare(a.Name, b.Name) })
	return l, nil
}

func (s *coreServer) Look(ctx context.Context, at wire.Location) (wire.Entry, error) {
	s.set(func() { s.calls = append(s.calls, "look "+at.Path) })
	if err := s.answers(ctx, at.Path, answerLimit); err != nil {
		return wire.Entry{}, err
	}
	defer s.answered("look " + at.Path)
	s.mu.Lock()
	defer s.mu.Unlock()
	if f := s.files[at.Path]; f != nil {
		if s.looked != nil {
			s.looked(at.Path, string(f.data))
		}
		return s.entry(at.Path, f, false), nil
	}
	if s.dead[at.Path] {
		return wire.Entry{Path: at.Path, Kind: wire.Link}, nil
	}
	if s.isFTP {
		return wire.Entry{}, wire.Errorf(wire.CodeRemoteError, "%w", wire.Unseen("nobody can tell whether it exists"))
	}
	return wire.Entry{}, missing(at.Path)
}

func (s *coreServer) Space(ctx context.Context, at wire.Location) (wire.Space, error) {
	s.set(func() { s.calls = append(s.calls, "space "+at.Path) })
	if err := s.answers(ctx, at.Path, answerLimit); err != nil {
		return wire.Space{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.space, nil
}

func (s *coreServer) Room(at wire.Location) Room {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.room
}

func (s *coreServer) Whole(ctx context.Context, at wire.Location, most int64) ([]byte, wire.Entry, error) {
	s.set(func() { s.calls = append(s.calls, "whole "+at.Path) })
	if err := s.answers(ctx, at.Path, answerLimit); err != nil {
		return nil, wire.Entry{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.files[at.Path]
	switch {
	case f == nil:
		return nil, wire.Entry{}, missing(at.Path)
	case int64(len(f.data)) > most:
		return nil, s.entry(at.Path, f, false), ErrTooLarge
	}
	return f.data, s.entry(at.Path, f, false), nil
}

// Open has the version of the file that was there at that moment, as a server on which files are replaced and not written to.
func (s *coreServer) Open(ctx context.Context, at wire.Location, seen wire.Entry, from int64) (Stream, wire.Entry, error) {
	s.set(func() {
		s.calls = append(s.calls, "open "+at.Path)
		s.streams++
		s.most, s.together = max(s.most, s.streams), max(s.together, s.streams+s.lists)
	})
	isOpen := false
	defer func() {
		if !isOpen {
			s.set(func() { s.streams-- })
		}
	}()
	if err := s.answers(ctx, at.Path, answerLimit); err != nil {
		return nil, wire.Entry{}, err
	}
	s.mu.Lock()
	f := s.files[at.Path]
	if f == nil {
		defer s.mu.Unlock()
		if s.dead[at.Path] {
			return nil, wire.Entry{Path: at.Path, Kind: wire.Link}, wire.Errorf(wire.CodeChanged, "it is a link by now")
		}
		return nil, wire.Entry{}, missing(at.Path)
	}
	now := s.entry(at.Path, f, false)
	data := f.data
	s.mu.Unlock()
	isRough := seen.Listed == nil && now.Listed != nil && seen.MTime != nil && now.Listed.Equal(*seen.MTime) // a line of a list
	if now.Size == nil || *now.Size != *seen.Size || now.MTime != nil && seen.MTime != nil && !now.MTime.Equal(*seen.MTime) && !isRough {
		return nil, now, wire.Errorf(wire.CodeChanged, "it has changed")
	}
	isOpen = true
	is := &coreStream{server: s, path: at.Path, data: data[from:], missing: len(data[from:]), parts: make(chan []byte, 3), rests: make(chan struct{}), told: make(chan struct{}), closed: make(chan struct{}), more: make(chan struct{})}
	begun := make(chan struct{})
	go is.run(begun)
	<-begun
	return is, now, nil
}

// coreStream is a Stream with parts of 256 KiB and room for four of them, with the one that somebody reads.
type coreStream struct {
	server              *coreServer
	path                string
	data                []byte
	parts               chan []byte
	err                 error // when rests is closed
	rests, told, closed chan struct{}
	more                chan struct{} // somebody wants more than the first part
	rest, end, wants    sync.Once
	mu                  sync.Mutex // for these
	left                []byte
	missing             int // how much of data nobody has read yet
	isEmptied           bool
}

func (s *coreStream) run(begun chan struct{}) {
	err := io.EOF
	for i := 0; len(s.data) > 0; i++ {
		part := s.data[:min(len(s.data), 256<<10)]
		if i > 0 {
			ctx, cancel := context.WithCancel(context.Background())
			stop := make(chan struct{})
			go func() {
				select {
				case <-s.closed:
				case <-stop:
				}
				cancel()
			}()
			failed := s.server.answers(ctx, s.path, answerLimit)
			close(stop)
			if failed != nil {
				err = failed
				break
			}
		}
		if speed := s.server.speed; speed > 0 {
			time.Sleep(time.Duration(int64(len(part)) * int64(time.Second) / speed))
		}
		select {
		case <-s.told: // before anything else
			err = ErrRests
		default:
		}
		if err != io.EOF {
			break
		}
		idle := time.NewTimer(2 * time.Second)
		select {
		case s.parts <- part:
			s.server.set(func() { s.server.stored += int64(len(part)) })
			s.data = s.data[len(part):]
		case <-idle.C:
			err = ErrRests
		case <-s.told:
			err = ErrRests
		case <-s.closed:
			err = io.ErrClosedPipe
		}
		if i == 0 {
			close(begun)
			begun = nil
			if len(s.data) > 0 {
				select {
				case <-s.more:
				case <-idle.C:
					err = ErrRests
				case <-s.told:
					err = ErrRests
				case <-s.closed:
					err = io.ErrClosedPipe
				}
			}
		}
		idle.Stop()
		if err != io.EOF {
			break
		}
	}
	if begun != nil {
		close(begun)
	}
	s.err = err
	s.server.set(func() { s.server.streams-- })
	close(s.rests)
}

func (s *coreStream) Read(p []byte) (int, error) {
	s.mu.Lock()
	part := s.left
	s.mu.Unlock()
	if len(part) == 0 {
		select {
		case <-s.closed:
			return 0, io.ErrClosedPipe
		case part = <-s.parts:
		default:
			s.wants.Do(func() { close(s.more) })
			select {
			case part = <-s.parts:
			case <-s.rests:
				select {
				case part = <-s.parts:
				default:
					return 0, s.err
				}
			case <-s.closed:
				return 0, io.ErrClosedPipe
			}
		}
	}
	s.mu.Lock()
	n := copy(p, part)
	s.server.set(func() { s.server.stored -= int64(n) })
	if s.left = part[n:]; s.isEmptied {
		s.empty()
	}
	s.missing -= n
	isLast := s.missing == 0
	s.mu.Unlock()
	if isLast { // whoever has the last byte finds the connection back, however the goroutines run
		<-s.rests
	}
	return n, nil
}

// empty forgets what is left. The caller holds mu.
func (s *coreStream) empty() {
	s.isEmptied = true
	s.server.set(func() { s.server.stored -= int64(len(s.left)) })
	s.left = nil
}

func (s *coreStream) Rest()                  { s.rest.Do(func() { close(s.told) }) }
func (s *coreStream) Rests() <-chan struct{} { return s.rests }

func (s *coreStream) Close() error {
	s.end.Do(func() {
		close(s.closed)
		go func() {
			<-s.rests
			s.mu.Lock()
			defer s.mu.Unlock()
			s.empty()
			for {
				select {
				case part := <-s.parts:
					s.server.set(func() { s.server.stored -= int64(len(part)) })
				default:
					return
				}
			}
		}()
	})
	return nil
}

// coreGates is a gate that a test shuts, with the time limit of Ask.
type coreGates struct {
	mu      sync.Mutex
	reason  *wire.ErrorPayload
	heard   []error
	changed []func()
}

func (g *coreGates) shut(reason *wire.ErrorPayload) {
	g.mu.Lock()
	g.reason = reason
	changed := g.changed
	g.mu.Unlock()
	for _, tell := range changed {
		tell()
	}
}

func (g *coreGates) Ask(ctx context.Context, at wire.Location, call func(ctx context.Context) error) error {
	if reason := g.Shut(at); reason != nil {
		return &wire.Error{Code: reason.Code, Message: reason.Message}
	}
	done := make(chan error, 1)
	go func() {
		err := call(context.Background())
		if err != nil && wire.CodeOf(err) == wire.CodeRemoteUnreachable {
			err = call(context.Background())
		}
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(answerLimit):
		return errNoAnswer
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *coreGates) Heard(at wire.Location, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.heard = append(g.heard, err)
}

func (g *coreGates) Keep(at wire.Location) func() { return func() {} }

func (g *coreGates) Shut(at wire.Location) *wire.ErrorPayload {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.reason
}

func (g *coreGates) Watch(changed func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.changed = append(g.changed, changed)
}

// coreBench is a volume of everything at a server in memory.
type coreBench struct {
	*testing.T
	*coreServer
	gates  *coreGates
	common *Common
	View
	warnings []string
}

func newCoreBench(t *testing.T, path string) *coreBench {
	b := &coreBench{T: t, coreServer: newCoreServer(), gates: &coreGates{}}
	b.common = NewCommon(b.coreServer, b.gates)
	b.View = b.view(path)
	if time.Now().Year() == 2000 { // the clock of synctest
		t.Cleanup(func() {
			b.common.Close()
			b.set(func() {
				for _, hangs := range b.hangs {
					close(hangs)
				}
				clear(b.hangs)
			})
			time.Sleep(time.Hour) // nothing may be left then
			b.common.mu.Lock()
			defer b.common.mu.Unlock()
			b.isFiled()
			b.set(func() {
				if b.streams != 0 || b.lists != 0 || b.stored != 0 || len(b.common.streams) != 0 || b.common.stored != 0 {
					t.Errorf("%d streams, %d lists and %d bytes are left, and %d streams of the volume with %d bytes", b.streams, b.lists, b.stored, len(b.common.streams), b.common.stored)
				}
			})
		})
	}
	return b
}

// isFiled checks that the lists and pairs that are found by their places are those that are remembered. The caller holds the lock.
func (b *coreBench) isFiled() {
	c, lists := b.common, 0
	for at, all := range c.listed {
		for l := range all {
			if lists++; l.at != at || c.lists[l.key] != l {
				b.Errorf("the list of %v is found at %v", l.at, at)
			}
		}
		if len(all) == 0 {
			b.Errorf("%v has no lists, and is remembered all the same", at)
		}
	}
	if lists != len(c.lists) {
		b.Errorf("%d of %d lists are found by their places", lists, len(c.lists))
	}
	if c.writes == nil {
		return
	}
	p, pairs := &c.writes.pairs, 0
	for spot := p.recent.Front(); spot != nil; spot = spot.Next() {
		if key := spot.Value.(*pair).key; p.known[key.at][key.programKey] != spot {
			b.Errorf("what a program has seen at %v is not found there", key.at)
		}
	}
	for at, all := range p.known {
		if pairs += len(all); len(all) == 0 {
			b.Errorf("nobody has seen %v, and it is remembered all the same", at)
		}
	}
	if pairs != p.recent.Len() {
		b.Errorf("%d of %d pairs are found by their places", pairs, p.recent.Len())
	}
}

func (b *coreBench) view(path string) View {
	shown := func(name string) string { return strings.ReplaceAll(name, "␊", "\n") }
	return NewView(b.common, wire.Location{Connection: "c_1", Path: path}, shown, func(text string) {
		b.set(func() { b.warnings = append(b.warnings, text) })
	})
}

// find looks for something name by name, as the kernel does.
func (b *coreBench) find(path string) (Node, error) {
	node := b.Root()
	for name := range strings.SplitSeq(path, "/") {
		var err error
		if node, err = b.View.Look(b.Context(), node, name); err != nil {
			return Node{}, err
		}
	}
	return node, nil
}

func (b *coreBench) mustFind(path string) Node {
	b.Helper()
	node, err := b.find(path)
	if err != nil {
		b.Fatalf("%s: %v", path, err)
	}
	return node
}

// names lists a folder.
func (b *coreBench) names(path string) (all []string, err error) {
	node := b.Root()
	if path != "" {
		if node, err = b.find(path); err != nil {
			return nil, err
		}
	}
	list, err := b.View.List(b.Context(), node)
	for _, n := range list {
		all = append(all, n.Name)
	}
	return all, err
}

// content reads a file like a program: with one more try after changed, as the kernel makes it.
func (b *coreBench) content(path string) (string, error) {
	for try := 0; ; try++ {
		node, err := b.find(path)
		if err != nil {
			return "", err
		}
		r, err := b.View.Open(b.Context(), node)
		if err != nil && wire.CodeOf(err) == wire.CodeChanged && try == 0 {
			continue
		}
		if err != nil {
			return "", err
		}
		defer r.Close()
		return b.all(r)
	}
}

// all reads an open file from its start to its end.
func (b *coreBench) all(r Reader) (string, error) {
	all, err := io.ReadAll(&coreCursor{b.Context(), r, 0})
	return string(all), err
}

// coreCursor reads one part after the other.
type coreCursor struct {
	ctx context.Context
	Reader
	off int64
}

func (c *coreCursor) Read(p []byte) (int, error) {
	n, err := c.ReadAt(c.ctx, p, c.off)
	c.off += int64(n)
	return n, err
}

func (b *coreBench) reads(path, want string) {
	b.Helper()
	if got, err := b.content(path); err != nil || got != want {
		b.Errorf("%s has %d bytes %.40q and not %d bytes %.40q, %v", path, len(got), got, len(want), want, err)
	}
}

// inBubble is a test with the clock of synctest, for t.Run.
func inBubble(test func(t *testing.T)) func(t *testing.T) {
	return func(t *testing.T) { synctest.Test(t, test) }
}

func isCode(err error, code wire.Code) bool { return err != nil && wire.CodeOf(err) == code }

var errCoreDown = wire.Errorf(wire.CodeRemoteUnreachable, "nobody is there")

// errCoreLost is what the library for SFTP says of a line that has broken, and that is no end of a file.
var errCoreLost = wire.Errorf(wire.CodeRemoteUnreachable, "connection lost: %w", io.EOF)
