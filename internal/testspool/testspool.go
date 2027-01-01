// Package testspool is a spool in memory, for tests of those who need one.
package testspool

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/spool"
)

// Spool is a spool in memory. Its fields can be changed with Set.
type Spool struct {
	mu    sync.Mutex
	files map[int64]*content
	open  int

	Most int64                            // how many bytes it can have; 0 is no limit
	Fail func(call string, n int64) error // the error of the next calls, such as "sync" for file 3; can be nil
	Slow func(n int64)                    // called before a file is synced, and can take long, as for one of some GiB; can be nil
}

type content struct {
	data   []byte
	synced []byte // what is there after the power has failed; nil if not even the name is
	at     time.Time
	broken error
	open   int
}

var _ spool.Spool = (*Spool)(nil)

// New returns an empty spool.
func New() *Spool { return &Spool{files: map[int64]*content{}} }

// Set changes something while nobody uses the spool.
func (s *Spool) Set(change func(s *Spool)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(s)
}

// Crash is the end of the engine. If the power has failed too, only what was synced is left.
func (s *Spool) Crash(hasNoPower bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.open = 0
	for n, c := range s.files {
		if hasNoPower && c.synced == nil {
			delete(s.files, n)
			continue
		}
		left := &content{data: slices.Clone(c.data), synced: c.synced, at: c.at} // whoever has the old one open changes nothing any more
		if hasNoPower {
			left.data = slices.Clone(c.synced)
		}
		s.files[n] = left
	}
}

// Files returns the content of every file, by number.
func (s *Spool) Files() map[int64]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	all := map[int64]string{}
	for n, c := range s.files {
		all[n] = string(c.data)
	}
	return all
}

// Opened is how many files are open.
func (s *Spool) Opened() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.open
}

// fails returns the error of a call. The caller holds the lock.
func (s *Spool) fails(call string, n int64) error {
	if s.Fail == nil {
		return nil
	}
	return s.Fail(call, n)
}

// room returns what is left, or less than 0. The caller holds the lock.
func (s *Spool) room() int64 {
	if s.Most == 0 {
		return 1 << 50
	}
	left := s.Most
	for _, c := range s.files {
		left -= int64(len(c.data))
	}
	return left
}

// Make implements spool.Spool.
func (s *Spool) Make(n int64) (spool.File, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.fails("make", n); err != nil {
		return nil, err
	}
	if s.files[n] != nil {
		return nil, fmt.Errorf("file %d: %w", n, fs.ErrExist)
	}
	s.files[n] = &content{at: time.Now()}
	return s.opens(n), nil
}

func (s *Spool) opens(n int64) *file {
	s.open++
	s.files[n].open++
	return &file{spool: s, n: n, content: s.files[n]}
}

// Copy implements spool.Spool.
func (s *Spool) Copy(ctx context.Context, n, from int64) (spool.File, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.fails("copy", n); err != nil {
		return nil, err
	}
	switch old := s.files[from]; {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case old == nil:
		return nil, fmt.Errorf("file %d: %w", from, fs.ErrNotExist)
	case s.files[n] != nil:
		return nil, fmt.Errorf("file %d: %w", n, fs.ErrExist)
	case int64(len(old.data)) > s.room():
		return nil, &spool.FullError{Missing: int64(len(old.data)) - s.room()}
	default:
		s.files[n] = &content{data: slices.Clone(old.data), at: old.at}
	}
	return s.opens(n), nil
}

// Bring implements spool.Spool.
func (s *Spool) Bring(ctx context.Context, n int64, from spool.File) (spool.File, error) {
	data := make([]byte, from.Size())
	if got, err := from.ReadAt(data, 0); got < len(data) {
		return nil, err
	}
	f, err := s.Make(n)
	if err != nil {
		return nil, err
	}
	if err = ctx.Err(); err == nil && len(data) > 0 {
		_, err = f.WriteAt(data, 0)
	}
	if err != nil {
		f.Close()
		_ = s.Delete(n)
		return nil, err
	}
	return f, f.SetTime(from.Time())
}

// Freed implements spool.Spool.
func (s *Spool) Freed(int64) {}

// Open implements spool.Spool.
func (s *Spool) Open(n int64) (spool.File, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.files[n] == nil {
		return nil, fmt.Errorf("file %d: %w", n, fs.ErrNotExist)
	}
	return s.opens(n), nil
}

// Delete implements spool.Spool.
func (s *Spool) Delete(n int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.fails("delete", n); err != nil {
		return err
	}
	delete(s.files, n)
	return nil
}

// Frees implements spool.Spool.
func (s *Spool) Frees(n int64) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.files[n] == nil || s.files[n].open > 0 {
		return 0
	}
	return int64(len(s.files[n].data))
}

// Room implements spool.Spool.
func (s *Spool) Room() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return max(s.room(), 0)
}

// Tidy implements spool.Spool.
func (s *Spool) Tidy(rows []int64, last int64) (aside string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for n := range s.files {
		if n > last {
			aside = "aside"
		}
		if !slices.Contains(rows, n) {
			delete(s.files, n)
		}
	}
	return aside, nil
}

type file struct {
	spool *Spool
	n     int64
	*content
	isClosed bool
}

func (f *file) ReadAt(p []byte, off int64) (int, error) {
	f.spool.mu.Lock()
	defer f.spool.mu.Unlock()
	if off >= int64(len(f.data)) {
		return 0, io.EOF
	}
	n := copy(p, f.data[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (f *file) WriteAt(p []byte, off int64) (int, error) {
	f.spool.mu.Lock()
	defer f.spool.mu.Unlock()
	return len(p), f.write(p, off)
}

func (f *file) Append(p []byte) (off int64, err error) {
	f.spool.mu.Lock()
	defer f.spool.mu.Unlock()
	off = int64(len(f.data))
	return off, f.write(p, off)
}

func (f *file) write(p []byte, off int64) error {
	if err := f.spool.fails("write", f.n); err != nil {
		return err
	}
	if err := f.grow(off + int64(len(p))); err != nil {
		return err
	}
	copy(f.data[off:], p)
	f.at = time.Now()
	return nil
}

func (f *file) grow(size int64) error {
	more := size - int64(len(f.data))
	if more <= 0 {
		return nil
	}
	if more > f.spool.room() {
		return &spool.FullError{Missing: more - f.spool.room()}
	}
	f.data = append(f.data, make([]byte, more)...)
	return nil
}

func (f *file) Truncate(size int64) error {
	f.spool.mu.Lock()
	defer f.spool.mu.Unlock()
	if err := f.spool.fails("write", f.n); err != nil {
		return err
	}
	if err := f.grow(size); err != nil {
		return err
	}
	f.data, f.at = f.data[:size:size], time.Now()
	return nil
}

func (f *file) Size() int64 {
	f.spool.mu.Lock()
	defer f.spool.mu.Unlock()
	return int64(len(f.data))
}

func (f *file) Time() time.Time {
	f.spool.mu.Lock()
	defer f.spool.mu.Unlock()
	return f.at
}

func (f *file) SetTime(at time.Time) error {
	f.spool.mu.Lock()
	defer f.spool.mu.Unlock()
	f.at = at
	return nil
}

func (f *file) Sync() error {
	f.spool.mu.Lock()
	if slow := f.spool.Slow; slow != nil {
		f.spool.mu.Unlock()
		slow(f.n)
		f.spool.mu.Lock()
	}
	defer f.spool.mu.Unlock()
	if f.broken == nil && (f.synced == nil || !bytes.Equal(f.synced, f.data)) { // what is on the disk already stays there
		f.broken = f.spool.fails("sync", f.n)
	}
	if f.broken == nil {
		f.synced = append([]byte{}, f.data...)
	}
	return f.broken
}

func (f *file) Close() error {
	f.spool.mu.Lock()
	defer f.spool.mu.Unlock()
	if !f.isClosed {
		f.isClosed = true
		f.spool.open--
		f.open--
	}
	return nil
}
