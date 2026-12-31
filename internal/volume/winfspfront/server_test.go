package winfspfront

import (
	"context"
	"encoding/binary"
	"io"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// server is one in memory, for the real core. It implements volume.Files and volume.Gates.
type server struct {
	mu    sync.Mutex
	files map[string]file // by path
	away  bool
	lost  map[string]bool // folders of which something is missing
	read  int64           // how many bytes were asked for
	asked []string        // each question, such as "list docs"
	hears []func()        // want to know when the server goes or comes back, as with the gates of the queue
}

type file struct {
	size    int64
	mtime   time.Time
	text    string
	isFull  bool // each 8 bytes say where they are, for files that are too large for the memory
	isDir   bool
	unsized bool
}

var mtime = time.Date(2026, 5, 4, 3, 2, 1, 0, time.UTC)

func newServer(paths ...string) *server {
	s := &server{files: map[string]file{}, lost: map[string]bool{}}
	for _, p := range paths {
		s.put(p, "text of "+p+"\r\n")
	}
	return s
}

func (s *server) put(name, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
		s.files[dir] = file{isDir: true, mtime: mtime}
	}
	s.files[name] = file{size: int64(len(text)), text: text, mtime: mtime}
}

func (s *server) large(name string, size int64) {
	s.put(name, "")
	s.set(func() { s.files[name] = file{size: size, isFull: true, mtime: mtime} })
}

func (s *server) set(change func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change()
}

// goes takes the server away, or brings it back.
func (s *server) goes(away bool) {
	s.mu.Lock()
	s.away = away
	hears := s.hears
	s.mu.Unlock()
	for _, tell := range hears {
		tell()
	}
}

func (s *server) view() volume.View {
	return volume.NewView(volume.NewCommon(s, s), wire.Location{Connection: "c_1"}, func(name string) string { return name }, func(string) {})
}

func (s *server) asks(question string) error {
	s.asked = append(s.asked, question)
	if s.away {
		return wire.Errorf(wire.CodeRemoteUnreachable, "the server is away")
	}
	return nil
}

func (s *server) entry(p string, f file) wire.Entry {
	e := wire.Entry{Path: p, Name: path.Base(p), Kind: wire.File, Size: &f.size, MTime: &f.mtime}
	if f.isDir {
		e.Kind, e.Size = wire.Folder, nil
	}
	return e
}

func (s *server) List(_ context.Context, at wire.Location) (wire.Listing, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.asks("list " + at.Path); err != nil {
		return wire.Listing{}, err
	}
	if at.Path != "" && !s.files[at.Path].isDir {
		return wire.Listing{}, wire.Errorf(wire.CodePathNotFound, "%s is not there", at.Path)
	}
	l := wire.Listing{Complete: true}
	for _, p := range slices.Sorted(maps.Keys(s.files)) {
		if strings.TrimPrefix(path.Dir(p), ".") == at.Path {
			l.Entries = append(l.Entries, s.entry(p, s.files[p]))
		}
	}
	if s.lost[at.Path] {
		l.Complete, l.Lost = false, "the server could not read some of it"
	}
	return l, nil
}

func (s *server) Look(_ context.Context, at wire.Location) (wire.Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.asks("look " + at.Path); err != nil {
		return wire.Entry{}, err
	}
	f, isThere := s.files[at.Path]
	if !isThere {
		return wire.Entry{}, wire.Errorf(wire.CodePathNotFound, "%s is not there", at.Path)
	}
	return s.entry(at.Path, f), nil
}

func (s *server) Open(_ context.Context, at wire.Location, seen wire.Entry, from int64) (volume.Stream, wire.Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.asks("open " + at.Path); err != nil {
		return nil, wire.Entry{}, err
	}
	f, isThere := s.files[at.Path]
	if !isThere {
		return nil, wire.Entry{}, wire.Errorf(wire.CodePathNotFound, "%s is not there", at.Path)
	}
	now := s.entry(at.Path, f)
	if *now.Size != *seen.Size || !now.MTime.Equal(*seen.MTime) {
		return nil, now, wire.Errorf(wire.CodeChanged, "%s has changed", at.Path)
	}
	return &stream{server: s, file: f, at: from, rests: make(chan struct{})}, now, nil
}

func (s *server) Whole(context.Context, wire.Location, int64) ([]byte, wire.Entry, error) {
	return nil, wire.Entry{}, volume.ErrTooLarge
}

func (s *server) Space(context.Context, wire.Location) (wire.Space, error) {
	total, free := int64(1000<<30), int64(400<<30)
	return wire.Space{Total: &total, Free: &free}, nil
}

func (s *server) Room(wire.Location) volume.Room {
	return volume.Room{Connection: "c_1", Streams: 8, Lists: 4}
}

func (s *server) Ask(ctx context.Context, at wire.Location, call func(context.Context) error) error {
	if reason := s.Shut(at); reason != nil {
		return &wire.Error{Code: reason.Code, Message: reason.Message}
	}
	done := make(chan error, 1)
	go func() { done <- call(context.Background()) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *server) Heard(wire.Location, error) {}
func (s *server) Keep(wire.Location) func()  { return func() {} }

func (s *server) Shut(wire.Location) *wire.ErrorPayload {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.away {
		return nil
	}
	return &wire.ErrorPayload{Code: wire.CodeRemoteUnreachable, Message: "the server is away"}
}

func (s *server) Watch(changed func()) {
	s.set(func() { s.hears = append(s.hears, changed) })
}

// outage is for how long a server has to be away, or the core takes only the folder that somebody has asked for as silent, for half a minute.
const outage = 2100 * time.Millisecond

type stream struct {
	server *server
	file   file
	at     int64
	rests  chan struct{}
	once   sync.Once
}

func (r *stream) Read(p []byte) (n int, err error) {
	r.server.mu.Lock()
	defer r.server.mu.Unlock()
	switch {
	case r.at >= r.file.size:
		r.Rest()
		return 0, io.EOF
	case r.server.away:
		return 0, wire.Errorf(wire.CodeRemoteUnreachable, "the server is away")
	case r.file.isFull:
		n = int(min(int64(len(p)), r.file.size-r.at))
		for i := range p[:n] {
			at := r.at + int64(i)
			var word [8]byte
			if i == 0 || at%8 == 0 {
				binary.LittleEndian.PutUint64(word[:], uint64(at&^7))
				copy(p[i:n], word[at%8:])
			}
		}
	default:
		n = copy(p, r.file.text[r.at:])
	}
	r.at += int64(n)
	r.server.read += int64(n)
	return n, nil
}

func (r *stream) Rest()                  { r.once.Do(func() { close(r.rests) }) }
func (r *stream) Rests() <-chan struct{} { return r.rests }
func (r *stream) Close() error           { r.Rest(); return nil }
