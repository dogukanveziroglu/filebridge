package cryptomator

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
)

// This file is about the content of files (security/vault, "File Header Encryption" and "File Content Encryption"). A file has a head, with a
// random number and the key of this file, and then parts of 32 KiB, each with a random number of its own and a tag. A part only opens at its
// place in its file.
//
// What nobody can notice in this format, because nothing in a file says so: that it was cut at the end of a part, if the server says the shorter
// size too; that it is an older version of the whole file; and that it is another whole file of the same vault under this name. For everything
// else there is an error, and what is read never goes on behind it.

const (
	partSize = 32 << 10
	reserved = 8 // bytes in front of the key in a head. They are all 1, and once they were the size, so nobody looks at them
)

// way is one of the two ways to encrypt contents.
type way struct {
	nonce, tag int
	box        func(key, mac []byte) (cipher.AEAD, error)
	// place is what a part is sealed with besides its own number: where it belongs.
	place func(part uint64, head []byte) []byte
}

var ways = map[string]*way{
	SIVGCM: {nonce: 12, tag: 16, box: gcm, place: func(part uint64, head []byte) []byte {
		return append(binary.BigEndian.AppendUint64(nil, part), head...)
	}},
	SIVCTRMAC: {nonce: aes.BlockSize, tag: sha256.Size, box: newCTRMAC, place: func(part uint64, head []byte) []byte {
		return binary.BigEndian.AppendUint64(bytes.Clone(head), part)
	}},
}

func (w *way) head() int     { return w.nonce + reserved + keySize + w.tag }
func (w *way) overhead() int { return w.nonce + w.tag } // of a part

func gcm(key, _ []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// ctrMAC is AES-CTR with an HMAC-SHA256 behind it, over what it is sealed with, the number and the encrypted bytes, in this order.
type ctrMAC struct {
	block cipher.Block
	mac   []byte
}

func newCTRMAC(key, mac []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	return ctrMAC{block, bytes.Clone(mac)}, err
}

func (c ctrMAC) NonceSize() int { return aes.BlockSize }
func (c ctrMAC) Overhead() int  { return sha256.Size }

func (c ctrMAC) sum(nonce, sealed, with []byte) []byte {
	h := hmac.New(sha256.New, c.mac)
	h.Write(with)
	h.Write(nonce)
	h.Write(sealed)
	return h.Sum(nil)
}

func (c ctrMAC) Seal(to, nonce, plain, with []byte) []byte {
	from := len(to)
	to = append(to, plain...)
	cipher.NewCTR(c.block, nonce).XORKeyStream(to[from:], to[from:])
	return append(to, c.sum(nonce, to[from:], with)...)
}

func (c ctrMAC) Open(to, nonce, sealed, with []byte) ([]byte, error) {
	end := len(sealed) - sha256.Size
	if end < 0 || !hmac.Equal(c.sum(nonce, sealed[:end], with), sealed[end:]) {
		return nil, errSealed
	}
	from := len(to)
	to = append(to, sealed[:end]...)
	cipher.NewCTR(c.block, nonce).XORKeyStream(to[from:], to[from:])
	return to, nil
}

// Head is how many bytes of a file have to be read before anything else.
func (v *Vault) Head() int64 { return int64(v.way.head()) }

// Stored returns the size at the server of a file with so many bytes.
func (v *Vault) Stored(plain int64) int64 {
	return v.Head() + plain + (plain+partSize-1)/partSize*int64(v.way.overhead())
}

// Plain returns the size of the content of a stored file. ErrDamaged: no file has this size.
func (v *Vault) Plain(stored int64) (int64, error) {
	over := int64(v.way.overhead())
	rest := stored - v.Head()
	last := rest % (partSize + over)
	if rest < 0 || last > 0 && last <= over {
		return 0, fmt.Errorf("%w: no file of a vault has %d bytes", ErrDamaged, stored)
	}
	return rest/(partSize+over)*partSize + max(last-over, 0), nil
}

// SoFar returns how much of the content is certainly in the first stored bytes of a file.
func (v *Vault) SoFar(stored int64) int64 {
	over := int64(v.way.overhead())
	rest := max(stored-v.Head(), 0)
	return rest/(partSize+over)*partSize + max(rest%(partSize+over)-over, 0)
}

// contentKey is the key of one file, with what belongs to it.
type contentKey struct {
	v    *Vault
	head []byte // as it is at the server
	box  cipher.AEAD
	// numbers is a key for the numbers of the parts, see number.
	numbers []byte
}

func (v *Vault) contentKey(k *keys, head, key []byte) (*contentKey, error) {
	box, err := v.way.box(key, k.mac())
	h := hmac.New(sha256.New, key)
	h.Write([]byte("filebridge: the numbers of the parts"))
	return &contentKey{v, head, box, h.Sum(nil)}, err
}

func (c *contentKey) place(part uint64) []byte { return c.v.way.place(part, c.head[:c.v.way.nonce]) }

// openHead opens the head of a file. It takes the first Head bytes of begin.
func (v *Vault) openHead(begin []byte) (c *contentKey, err error) {
	size := v.way.head()
	if len(begin) < size {
		return nil, fmt.Errorf("%w: the file ends in its head", ErrDamaged)
	}
	head := bytes.Clone(begin[:size])
	err = v.with(func(k *keys) error {
		box, err := v.way.box(k.content(), k.mac())
		if err != nil {
			return err
		}
		plain, err := box.Open(nil, head[:v.way.nonce], head[v.way.nonce:], nil)
		if err != nil {
			return fmt.Errorf("%w: its head does not open", ErrDamaged)
		}
		defer clear(plain)
		c, err = v.contentKey(k, head, plain[reserved:])
		return err
	})
	return c, err
}

// Seal writes the content of one file. Each one has a key of its own, and nobody else can choose it or the numbers of its parts.
type Seal struct {
	quiet
	c *contentKey
}

// NewSeal is for a new content, also if it goes in the place of an old one.
func (v *Vault) NewSeal() (*Seal, error) {
	var c *contentKey
	err := v.with(func(k *keys) error {
		key, nonce := random(keySize), random(v.way.nonce)
		box, err := v.way.box(k.content(), k.mac())
		if err != nil {
			return err
		}
		plain := append(bytes.Repeat([]byte{0xFF}, reserved), key...)
		defer clear(plain)
		defer clear(key)
		c, err = v.contentKey(k, box.Seal(nonce, nonce, plain, nil), key)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &Seal{c: c}, nil
}

// SealLike seals as the file was sealed whose first Head bytes are begin. If this package has written it, the same content gives the same
// bytes, so whoever has not heard how an upload has ended can find out without reading everything back. A file of the apps never comes out the
// same, because their numbers are random.
func (v *Vault) SealLike(begin []byte) (*Seal, error) {
	c, err := v.openHead(begin)
	if err != nil {
		return nil, err
	}
	return &Seal{c: c}, nil
}

// number makes the number of a part out of its place and its content, with a key that only this file has. To whoever does not know that key it
// looks random. If somebody reads the same content twice, for a hash and then for the upload, both times are alike. And if the file has changed
// in between, the parts that differ have different numbers. With random numbers from a list, or with the next one each time, two contents could
// get one number, and with GCM that would give both away.
func (s *Seal) number(part uint64, plain []byte) []byte {
	h := hmac.New(sha256.New, s.c.numbers)
	h.Write(binary.BigEndian.AppendUint64(nil, part))
	h.Write(plain)
	return h.Sum(nil)[:s.c.v.way.nonce]
}

// Reader returns the whole file as the server gets it: the head, and then each part. It can be asked several times.
func (s *Seal) Reader(plain io.Reader) io.Reader {
	return &sealing{s: s, from: plain, out: bytes.Clone(s.c.head)}
}

type sealing struct {
	quiet
	s    *Seal
	from io.Reader
	part uint64
	out  []byte // what is ready
	in   []byte
	room []byte
	err  error

	isLast bool // the source has said that nothing follows
}

func (r *sealing) Read(p []byte) (int, error) {
	for len(r.out) == 0 && r.err == nil {
		r.err = r.next()
	}
	n := copy(p, r.out)
	r.out = r.out[n:]
	if n == 0 && len(p) > 0 {
		return 0, r.err
	}
	return n, nil
}

// readFull is io.ReadFull, but at the end of a source it says io.EOF also after some bytes. Everything else is then an error of the source, as of a
// connection that was cut: io.ErrUnexpectedEOF, one that only has io.EOF in its chain, and one that comes together with the last bytes, because a
// source can say it only once. Otherwise the half of a file could be sealed as if it were all of it.
func readFull(from io.Reader, to []byte) (n int, err error) {
	for n < len(to) && err == nil {
		var more int
		more, err = from.Read(to[n:])
		n += more
	}
	if n == len(to) && err == io.EOF {
		err = nil
	}
	return n, err
}

func (r *sealing) next() error {
	if r.isLast {
		return io.EOF
	}
	v := r.s.c.v
	if r.in == nil {
		r.in, r.room = make([]byte, partSize), make([]byte, 0, partSize+v.way.overhead())
	}
	n, err := readFull(r.from, r.in)
	if err != nil && (n == 0 || err != io.EOF) {
		return err
	}
	r.isLast = err != nil
	return v.with(func(*keys) error {
		number := r.s.number(r.part, r.in[:n])
		r.out = r.s.c.box.Seal(append(r.room[:0], number...), number, r.in[:n], r.s.c.place(r.part))
		r.part++
		return nil
	})
}

// Content is a file at the server whose head was opened.
type Content struct {
	quiet
	c            *contentKey
	stored, size int64
}

// Content opens the head of a file. begin has to have its first Head bytes, or more, and stored is the size of the whole file at the server.
func (v *Vault) Content(begin []byte, stored int64) (*Content, error) {
	size, err := v.Plain(stored)
	if err != nil {
		return nil, err
	}
	c, err := v.openHead(begin)
	if err != nil {
		return nil, err
	}
	return &Content{c: c, stored: stored, size: size}, nil
}

// Size is how many bytes the content has.
func (c *Content) Size() int64 { return c.size }

// Begin says from where on a stored file has to be read for its content from a place on: from the beginning of a part.
func (c *Content) Begin(from int64) int64 {
	from = min(max(from, 0), c.size)
	return min(c.c.v.Head()+from/partSize*int64(partSize+c.c.v.way.overhead()), c.stored)
}

// Reader returns the content from a place on, until its end. stored has to begin where Begin says. Each part is given on after its tag was
// checked. A part that does not open is ErrDamaged, and a file that ends before its size or goes on behind it is ErrSize.
func (c *Content) Reader(stored io.Reader, from int64) io.Reader {
	from = min(max(from, 0), c.size)
	return &opening{c: c, from: stored, part: uint64(from / partSize), left: c.stored - c.Begin(from), skip: int(from % partSize)}
}

type opening struct {
	quiet
	c    *Content
	from io.Reader
	part uint64
	left int64 // how many stored bytes are still to come
	skip int   // how much of the next part nobody has asked for
	in   []byte
	room []byte
	out  []byte
	err  error
}

func (r *opening) Read(p []byte) (int, error) {
	for len(r.out) == 0 && r.err == nil {
		r.err = r.next()
	}
	n := copy(p, r.out)
	r.out = r.out[n:]
	if n == 0 && len(p) > 0 {
		return 0, r.err
	}
	return n, nil
}

func (r *opening) next() error {
	v := r.c.c.v
	if r.left == 0 {
		var more [1]byte
		switch n, err := readFull(r.from, more[:]); {
		case n > 0:
			return fmt.Errorf("the content %w: it goes on behind its end", ErrSize)
		case err != nil: // io.EOF if all is well
			return err
		}
	}
	if r.in == nil {
		r.in, r.room = make([]byte, partSize+v.way.overhead()), make([]byte, 0, partSize)
	}
	in := r.in[:min(int64(len(r.in)), r.left)]
	switch n, err := readFull(r.from, in); {
	case err == io.EOF:
		return fmt.Errorf("the content %w: it ends after %d bytes at the server", ErrSize, r.c.stored-r.left+int64(n))
	case err != nil:
		return err
	}
	return v.with(func(*keys) error {
		plain, err := r.c.c.box.Open(r.room[:0], in[:v.way.nonce], in[v.way.nonce:], r.c.c.place(r.part))
		if err != nil {
			return fmt.Errorf("%w: what comes after %d bytes does not open", ErrDamaged, int64(r.part)*partSize)
		}
		r.out = plain[min(r.skip, len(plain)):]
		r.left -= int64(len(in))
		r.part, r.skip = r.part+1, 0
		return nil
	})
}

// SealSmall encrypts the content of a LinkFile or a BackupFile, which is written like that of every file.
func (v *Vault) SealSmall(text []byte) ([]byte, error) {
	s, err := v.NewSeal()
	if err != nil {
		return nil, err
	}
	return io.ReadAll(s.Reader(bytes.NewReader(text)))
}

// OpenSmall opens a whole file that is already in memory. The apps put a part without content behind the head of the BackupFile of the root, so
// here such a part is no damage. In every other file it is: they do not know the size of one that has it, and show nothing of what is in front.
func (v *Vault) OpenSmall(stored []byte) ([]byte, error) {
	if len(stored) == v.way.head()+v.way.overhead() {
		c, err := v.openHead(stored)
		if err != nil {
			return nil, err
		}
		part := stored[v.way.head():]
		if _, err := c.box.Open(nil, part[:v.way.nonce], part[v.way.nonce:], c.place(0)); err != nil {
			return nil, fmt.Errorf("%w: its only part does not open", ErrDamaged)
		}
		return nil, nil
	}
	c, err := v.Content(stored, int64(len(stored)))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(c.Reader(bytes.NewReader(stored[c.Begin(0):]), 0))
}
