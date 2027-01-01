package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file reads and makes the content of files in encrypted folders. See docs/design/lenses.md, "crypt".

// sealOf returns Place.NewSeal with the error that the queue knows.
func sealOf(p lens.Place) func(begin []byte) (func(plain io.Reader) io.Reader, error) {
	return func(begin []byte) (func(plain io.Reader) io.Reader, error) {
		seal, err := p.NewSeal(begin)
		if errors.Is(err, lens.ErrNoHead) {
			err = queue.ErrExists
		}
		return seal, err
	}
}

// sealNewFile is sealedWith for NewFile. Two encryptions of one content are never alike, and the connection below only gives a temporary file its name if it
// has exactly the bytes that it gets here. So if an earlier try has left a complete one with this content, these are its bytes. Everything else that has
// the temporary name fits no seal, and stays there.
func (t *through) sealNewFile(ctx context.Context, p lens.Place, content []byte) ([]byte, error) {
	item := queue.NewFileItem(ctx)
	if item == "" {
		return sealedWith(p, content)
	}
	temp := p.Location
	i := strings.LastIndexByte(temp.Path, '/') + 1
	temp.Path = temp.Path[:i] + names.Temporary(item, temp.Path[i:])
	left, err := t.own.Look(ctx, temp)
	if err == nil && left.Kind == wire.File && left.Size != nil && *left.Size == p.Stored(int64(len(content))) {
		stored, _, err := t.own.Whole(ctx, temp, *left.Size)
		if err != nil {
			return nil, t.errorAt(ctx, err, p)
		}
		if in, err := p.Open(bytes.NewReader(stored)); err == nil {
			if plain, err := io.ReadAll(in); err == nil && bytes.Equal(plain, content) {
				return stored, nil
			}
		}
	} else if err != nil && wire.CodeOf(err) != wire.CodePathNotFound && !lens.IsUnseen(err) {
		return nil, t.errorAt(ctx, err, p)
	}
	return sealedWith(p, content)
}

// sealedWith returns what the server has of a new small file with this content, which mostly has none.
func sealedWith(p lens.Place, content []byte) ([]byte, error) {
	seal, err := p.NewSeal(nil)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(seal(bytes.NewReader(content)))
}

// failure remembers why a file in an encrypted folder does not open: it is damaged, or its password is wrong. The backend of a target can make
// any other error of that.
type failure struct{ is atomic.Pointer[error] }

func (f *failure) notes(err error) error {
	if errors.Is(err, lens.ErrDamaged) || err != nil && wire.CodeOf(err) == wire.CodeLocked { // somebody can lock a vault meanwhile
		f.is.Store(&err)
	}
	return err
}

// err returns nil if everything has opened.
func (f *failure) err() error {
	if err := f.is.Load(); err != nil {
		return *err
	}
	return nil
}

// open is Place.Open.
func (f *failure) open(p lens.Place, stored io.Reader) (io.Reader, error) {
	plain, err := p.Open(stored)
	return &opened{plain, f}, f.notes(err)
}

type opened struct {
	io.Reader
	failure *failure
}

func (o *opened) Read(p []byte) (int, error) {
	n, err := o.Reader.Read(p)
	return n, o.failure.notes(err)
}

// plainStream is volume.Stream for a file in an encrypted folder. The connection to the server is the one of the stream below.
type plainStream struct {
	volume.Stream
	first   []byte // was there when the file was opened
	content io.Reader
}

// Read implements volume.Stream. A block is only given on when all of it is there and opens. If the stream below rests before that, the next
// one begins with this block, because nobody has got a byte of it.
func (s *plainStream) Read(p []byte) (int, error) {
	if len(s.first) > 0 {
		n := copy(p, s.first)
		s.first = s.first[n:]
		return n, nil
	}
	if len(p) == 0 {
		return 0, nil
	}
	return s.content.Read(p)
}

// heads are the beginnings of the files that were opened last. Nothing opens without the random numbers in them, and a program that jumps in a
// file would need a second request for them each time.
type heads struct {
	mu   sync.Mutex
	last []head // the newest at the end
}

// head is the beginning of one version of a file, as the server has it.
type head struct {
	at    wire.Location
	is    wire.Entry
	begin []byte
}

const mostHeads = 32

func (h *heads) indexOf(at wire.Location) int {
	return slices.IndexFunc(h.last, func(one head) bool { return one.at == at })
}

// of returns the beginning of a file, or nil if nobody knows that of this version. Another one can have the same size and time, and then
// nothing opens.
func (h *heads) of(at wire.Location, seen wire.Entry) []byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	i := h.indexOf(at)
	if i < 0 || seen.MTime == nil || *seen.Size != *h.last[i].is.Size || !seen.MTime.Equal(*h.last[i].is.MTime) {
		return nil
	}
	return h.last[i].begin
}

func (h *heads) keep(at wire.Location, now wire.Entry, begin []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if i := h.indexOf(at); i >= 0 {
		h.last = slices.Delete(h.last, i, i+1)
	} else if len(h.last) == mostHeads {
		h.last = slices.Delete(h.last, 0, 1)
	}
	if now.MTime != nil {
		h.last = append(h.last, head{at, now, begin})
	}
}

// openSealed is Open for a file in an encrypted folder. from is a position in the plain content.
func (t *through) openSealed(ctx context.Context, p lens.Place, seen wire.Entry, from int64) (volume.Stream, wire.Entry, error) {
	seen = *p.Turned(&seen)
	var begin []byte
	if seen.Size != nil && !isAtStart(p, from, *seen.Size) {
		begin = t.heads.of(p.Location, seen)
	}
	for isRepeated := false; ; {
		s, now, err := t.openOnce(ctx, p, seen, from, begin)
		if err == nil {
			return s, shownAt(p, now), nil
		}
		// If it does not open, another file can have got the name since somebody has read its beginning.
		if !errors.Is(err, lens.ErrDamaged) || isRepeated || ctx.Err() != nil {
			return nil, shownAt(p, now), t.errorAt(ctx, err, p)
		}
		isRepeated, begin = true, nil
	}
}

// firstPart returns how much of a file comes with the first bytes of a stream. In an encrypted folder that is less than the stream asks for, because
// only a whole block can be opened. Whoever wants more than that gets a lot more from the server.
func (t *through) firstPart(ctx context.Context, at wire.Location) int64 {
	const step = 16 << 10
	size := int64(volume.FirstPart)
	if p, err := t.Below(ctx, at, wire.File); err == nil && p.IsSealed() {
		for size > step && p.Upto(size) > volume.FirstPart {
			size -= step
		}
	} else if first, isVault := t.vaults.firstPart(p.Location); err == nil && isVault {
		size = first
	}
	return size
}

// isAtStart reports whether the block with a position comes with the first bytes of a stream that begins at the start of the file. size is
// that at the server.
func isAtStart(p lens.Place, from, size int64) bool {
	return min(p.Upto(from+1), size) <= volume.FirstPart
}

// openOnce begins to read a file at a position. begin is the beginning of the file, or nil. seen is as the server shows it, and so is what
// comes back.
func (t *through) openOnce(ctx context.Context, p lens.Place, seen wire.Entry, from int64, begin []byte) (s volume.Stream, now wire.Entry, err error) {
	defer func() {
		if err != nil && s != nil {
			_ = s.Close()
			s = nil
		}
	}()
	if begin == nil {
		if s, now, err = t.own.Open(ctx, p.Location, seen, 0); err != nil {
			return nil, now, err
		}
		begin = make([]byte, min(p.Head(), *now.Size))
		if _, err = io.ReadFull(s, begin); err != nil {
			return s, now, err
		}
		t.heads.keep(p.Location, now, begin)
		seen = now
	}
	start, open, err := p.Within(begin, from)
	if err != nil {
		return s, now, err
	}
	// The first block has to be in what comes with the open, because the stream can rest after that.
	var stored io.Reader
	if s != nil && isAtStart(p, from, *now.Size) {
		stored = io.MultiReader(bytes.NewReader(begin), s)
		if _, err = io.CopyN(io.Discard, stored, start); err != nil {
			return s, now, err
		}
	} else {
		if s != nil {
			_ = s.Close()
		}
		if s, now, err = t.own.Open(ctx, p.Location, seen, start); err != nil {
			return nil, now, err
		}
		stored = s
	}
	content, err := open(stored)
	if err != nil {
		return s, now, err
	}
	// The first block tells whether it is the right file and the right password.
	first := make([]byte, 64<<10)
	n, err := content.Read(first)
	if err != nil && err != io.EOF {
		return s, now, err
	}
	return &plainStream{s, first[:n], content}, now, nil
}

// wholeSealed is Whole for a file in an encrypted folder.
func (t *through) wholeSealed(ctx context.Context, p lens.Place, most int64) ([]byte, wire.Entry, error) {
	stored, now, err := t.own.Whole(ctx, p.Location, p.Stored(most))
	var content []byte
	if err == nil {
		var in io.Reader
		if in, err = p.Open(bytes.NewReader(stored)); err == nil {
			content, err = io.ReadAll(in)
		}
	}
	if err != nil {
		return nil, shownAt(p, now), t.errorAt(ctx, err, p)
	}
	return content, shownAt(p, now), nil
}

// hashSealed is SHA256 for a file in an encrypted folder: the hash of its plain content.
func (t *through) hashSealed(ctx context.Context, p lens.Place, seen wire.Entry) (string, error) {
	err := t.own.check(ctx, p.Location)
	hasher := sha256.New()
	if err == nil {
		err = t.content.Read(ctx, p.Location, *p.Turned(&seen), func(stored io.Reader) error {
			in, err := p.Open(stored)
			if err == nil {
				_, err = io.Copy(hasher, in)
			}
			return err
		})
	}
	if err = t.errorAt(ctx, err, p); errors.Is(err, lens.ErrDamaged) {
		err = queue.Unreadable{Err: err}
	}
	if err != nil {
		return "", err // the function may still be running
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}
