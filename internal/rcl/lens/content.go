package lens

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/crypt"
	"github.com/rclone/rclone/lib/readers"
	"golang.org/x/crypto/nacl/secretbox"
	"golang.org/x/crypto/scrypt"
)

// This file seals the content of files, and opens it. rclone opens them for us, but its own sealer takes a new random number each time, and
// two readings for one upload have to be alike.

// A file has a head, which is magic and a number, and then blocks, each with a tag.
const (
	magic      = "RCLONE\x00\x00"
	headSize   = int64(len(magic) + len(number{}))
	tagSize    = secretbox.Overhead
	blockSize  = 64 << 10
	storedSize = blockSize + tagSize // of a whole block
)

// number is the random number of a file, which is not secret. Its first block is sealed with it, and each one after that with the next.
type number [24]byte

func (n *number) next() {
	for i := range n {
		if n[i]++; n[i] != 0 {
			return
		}
	}
}

func (n number) head() []byte { return append([]byte(magic), n[:]...) }

// salt is what rclone takes if there is no second password.
var salt = []byte{0xA8, 0x0D, 0xF4, 0x3A, 0x8F, 0xBD, 0x03, 0x08, 0xA7, 0xCA, 0xB8, 0x3E, 0x58, 0x1F, 0x86, 0xB1}

// contentKey is the first part of what rclone makes of the passwords, see Cipher.Key there. The others are for the names.
func contentKey(password, password2 string) (key [32]byte, err error) {
	with := salt
	if password2 != "" {
		with = []byte(password2)
	}
	all, err := scrypt.Key([]byte(password), with, 16384, 8, 1, len(key)+32+16)
	copy(key[:], all)
	return key, err
}

// stored returns the size of a sealed file, and plain that of its content, which is not ok for a size that no file has.
func (k *Key) stored(plain int64) int64 {
	if k.keepsContent {
		return plain
	}
	return headSize + plain + (plain+blockSize-1)/blockSize*tagSize
}

func (k *Key) plain(stored int64) (size int64, ok bool) {
	if k.keepsContent {
		return stored, true
	}
	stored -= headSize
	last := stored % storedSize
	return stored/storedSize*blockSize + max(last-tagSize, 0), stored >= 0 && (last == 0 || last > tagSize)
}

func (k *Key) soFar(stored int64) int64 {
	if k.keepsContent {
		return stored
	}
	stored = max(stored-headSize, 0)
	return stored/storedSize*blockSize + max(stored%storedSize-tagSize, 0)
}

// sealer reads plain content, and returns what is stored of it.
type sealer struct {
	from   io.Reader
	key    *[32]byte
	number number
	block  []byte
	room   []byte // for what is sealed
	rest   []byte // what nobody has read yet
	err    error
}

func newSealer(from io.Reader, key *[32]byte, n number) *sealer {
	return &sealer{from: from, key: key, number: n, block: make([]byte, blockSize), room: make([]byte, 0, storedSize), rest: n.head()}
}

func (s *sealer) Read(p []byte) (int, error) {
	for len(s.rest) == 0 {
		if s.err != nil {
			return 0, s.err
		}
		var n int
		// Unlike io.ReadFull, it leaves the error as it is, and a lost connection never looks like the end of the file.
		if n, s.err = readers.ReadFill(s.from, s.block); n > 0 && (s.err == nil || s.err == io.EOF) {
			s.rest = secretbox.Seal(s.room, s.block[:n], (*[24]byte)(&s.number), s.key)
			s.number.next()
		}
	}
	n := copy(p, s.rest)
	s.rest = s.rest[n:]
	return n, nil
}

// ErrDamaged is in the error of a damaged file, of which something does not open. With a wrong password, that is so for every file.
var ErrDamaged = errors.New("it does not open")

// opened is the plain content of a file from a position on.
type opened struct {
	in   io.Reader
	from Place
	at   int64
}

func (o *opened) Read(p []byte) (int, error) {
	n, err := o.in.Read(p)
	o.at += int64(n)
	return n, o.from.damaged(err, o.at)
}

// damaged returns the error of a reader as the user has to see it. at is the position from which on nothing opens.
func (p Place) damaged(err error, at int64) error {
	if !slices.ContainsFunc([]error{crypt.ErrorEncryptedBadBlock, crypt.ErrorEncryptedFileBadHeader, crypt.ErrorEncryptedFileTooShort, crypt.ErrorEncryptedBadMagic, ErrNoHead}, func(is error) bool { return errors.Is(err, is) }) {
		return err
	}
	what := "nothing in it can be opened"
	if at > 0 {
		what = "what comes after " + amount(at) + " cannot be opened"
	}
	return wire.Errorf(wire.CodeRemoteError, "“%s” is damaged, or was changed on the server: %s%w", p.Asked.Path, what, silent{ErrDamaged})
}

// silent is an error for code, and not for people.
type silent struct{ error }

func (silent) Error() string   { return "" }
func (s silent) Unwrap() error { return s.error }

func amount(size int64) string {
	at, unit := float64(size), 0
	for ; at >= 1000 && unit < 4; unit++ {
		at /= 1000
	}
	return fmt.Sprintf("%.4g %s", at, []string{"bytes", "KB", "MB", "GB", "TB"}[unit])
}

// seals returns the keys that change the content, the outermost first.
func (p Place) seals() []*Key {
	return slices.DeleteFunc(slices.Clone(p.keys), func(k *Key) bool { return k.keepsContent })
}

// Head is how many of the first bytes of a stored file NewSeal and Within need, or all of a smaller one: 32 for one key, and for a folder in
// another encrypted one, 128 KiB more for each other key.
func (p Place) Head() int64 {
	if n := int64(len(p.seals())); n > 0 {
		return headSize + (n-1)*2*blockSize // the head of the outer one is in the first block of the inner one
	}
	return 0
}

// Upto returns how many of the first bytes of a stored file are enough to open that many of the plain ones, or all of a smaller file.
func (p Place) Upto(plain int64) int64 {
	for _, k := range p.seals() {
		plain = k.stored((plain + blockSize - 1) / blockSize * blockSize)
	}
	return plain
}

// Open turns what is stored into the plain content. A block that does not open is remote_error with ErrDamaged, before one byte of it is
// given on. An error of stored stays as it is.
func (p Place) Open(stored io.Reader) (io.Reader, error) {
	keys := p.seals()
	if len(keys) == 0 {
		return stored, nil
	}
	in := io.NopCloser(stored)
	for _, k := range slices.Backward(keys) {
		var err error
		if in, err = k.cipher.DecryptData(in); err != nil {
			return nil, p.damaged(err, 0)
		}
	}
	return &opened{in: in, from: p}, nil
}

// Within says where to begin to read what is stored for the plain content from a position on, and how to open it from there. begin are the
// first Head bytes of the file. After the end of the file, there is nothing to read.
func (p Place) Within(begin []byte, from int64) (start int64, open func(stored io.Reader) (io.Reader, error), err error) {
	keys := p.seals()
	if len(keys) == 0 {
		return from, func(stored io.Reader) (io.Reader, error) { return stored, nil }, nil
	}
	numbers, err := numbersOf(keys, begin)
	if err != nil {
		return 0, nil, p.damaged(err, 0)
	}
	start = from
	positions := make([]int64, len(keys)) // in what each key opens
	for i := range keys {
		positions[i], start = start, headSize+start/blockSize*storedSize
	}
	return start, func(stored io.Reader) (io.Reader, error) {
		in := io.NopCloser(stored)
		for i, k := range slices.Backward(keys) {
			head, behind := numbers[i].head(), in
			opened, err := k.cipher.DecryptDataSeek(context.Background(), func(_ context.Context, offset, limit int64) (io.ReadCloser, error) {
				switch {
				case offset > 0:
					return behind, nil // it begins there
				case limit < 0:
					return io.NopCloser(io.MultiReader(bytes.NewReader(head), behind)), nil
				}
				return io.NopCloser(bytes.NewReader(head)), nil
			}, positions[i], -1)
			if errors.Is(err, io.EOF) || errors.Is(err, crypt.ErrorBadSeek) {
				return bytes.NewReader(nil), nil
			}
			if err != nil {
				return nil, p.damaged(err, from-from%blockSize)
			}
			in = opened
		}
		return &opened{in: in, from: p, at: from}, nil
	}, nil
}

// ErrNoHead means that a file does not begin like an encrypted one.
var ErrNoHead = errors.New("this file is not encrypted")

// numbersOf reads the number of each key from the beginning of a file.
func numbersOf(keys []*Key, begin []byte) ([]number, error) {
	numbers := make([]number, len(keys))
	for i, k := range slices.Backward(keys) {
		if !bytes.HasPrefix(begin, []byte(magic)) || int64(len(begin)) < headSize {
			return nil, ErrNoHead
		}
		copy(numbers[i][:], begin[len(magic):])
		if i == 0 {
			break
		}
		in, err := k.cipher.DecryptData(io.NopCloser(bytes.NewReader(begin)))
		if err != nil {
			return nil, err
		}
		begin, _ = io.ReadAll(in) // the last block can be cut off, and that is the error
	}
	return numbers, nil
}

// NewSeal is that of queue.Turn, but with ErrNoHead for a file that does not begin like an encrypted one. Without a key it changes nothing.
func (p Place) NewSeal(begin []byte) (func(plain io.Reader) io.Reader, error) {
	keys := p.seals()
	numbers := make([]number, len(keys))
	if begin == nil {
		for i := range numbers {
			_, _ = rand.Read(numbers[i][:]) // it never fails
		}
	} else if len(keys) > 0 {
		var err error
		if numbers, err = numbersOf(keys, begin); err != nil {
			return nil, err
		}
	}
	return func(plain io.Reader) io.Reader {
		for i, k := range keys {
			plain = newSealer(plain, &k.content, numbers[i])
		}
		return plain
	}, nil
}

// OpensBlock reports whether the key opens the first block of a file, of which begin has at least the head and that block, or all of a smaller
// one. hasBlock is false if there is none, because the file is empty or does not begin like an encrypted one.
func (k *Key) OpensBlock(begin []byte) (opens, hasBlock bool) {
	if !HasHead(begin) || int64(len(begin)) <= headSize+tagSize {
		return false, false
	}
	in, err := k.cipher.DecryptData(io.NopCloser(bytes.NewReader(begin[:min(len(begin), int(headSize)+storedSize)])))
	if err != nil {
		return false, true
	}
	_, err = in.Read(make([]byte, 1))
	return err == nil, true
}

// HasHead reports whether a file begins like an encrypted one.
func HasHead(begin []byte) bool {
	return int64(len(begin)) >= headSize && bytes.HasPrefix(begin, []byte(magic))
}
