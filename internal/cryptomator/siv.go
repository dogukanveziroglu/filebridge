package cryptomator

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/subtle"
	"encoding/binary"
	"errors"
)

// This file has the two ways to encrypt that the standard library does not have: AES-SIV for names and the ids of folders, and the key wrap
// for the two master keys. Both are written from their RFCs, and the tests have the examples of those.

// errSealed is for what does not open. What it means, only the caller knows.
var errSealed = errors.New("does not open with this key")

// siv is AES-SIV (RFC 5297). The same text with the same key always gives the same bytes. That is meant so: a name has to be found again.
type siv struct {
	mac, ctr cipher.Block
	k1, k2   [aes.BlockSize]byte // of the CMAC, RFC 4493 section 2.3
}

// newSIV takes two keys: the first one for the S2V part and the second one for the encryption, in the order of the RFC.
func newSIV(mac, ctr []byte) (*siv, error) {
	s := &siv{}
	var err error
	if s.mac, err = aes.NewCipher(mac); err != nil {
		return nil, err
	}
	if s.ctr, err = aes.NewCipher(ctr); err != nil {
		return nil, err
	}
	s.mac.Encrypt(s.k1[:], s.k1[:])
	double(&s.k1)
	s.k2 = s.k1
	double(&s.k2)
	return s, nil
}

// double multiplies by x in the field of the RFC (section 2.3). It takes the same time for every block.
func double(b *[aes.BlockSize]byte) {
	high, low := binary.BigEndian.Uint64(b[:8]), binary.BigEndian.Uint64(b[8:])
	carry := high >> 63
	binary.BigEndian.PutUint64(b[:8], high<<1|low>>63)
	binary.BigEndian.PutUint64(b[8:], low<<1^carry*0x87)
}

// cmac is AES-CMAC (RFC 4493) over a text. last is xored into its last 16 bytes, which S2V needs for a long text.
func (s *siv) cmac(text []byte, last *[aes.BlockSize]byte) (sum [aes.BlockSize]byte) {
	from := len(text) - aes.BlockSize // where last begins. It is only given for a text of 16 bytes or more
	at := func(i int) byte {
		if last != nil && i >= from {
			return text[i] ^ last[i-from]
		}
		return text[i]
	}
	i := 0
	for ; len(text)-i > aes.BlockSize; i += aes.BlockSize {
		for j := range sum {
			sum[j] ^= at(i + j)
		}
		s.mac.Encrypt(sum[:], sum[:])
	}
	rest, key := len(text)-i, &s.k1
	for j := range rest {
		sum[j] ^= at(i + j)
	}
	if rest < aes.BlockSize {
		sum[rest] ^= 0x80
		key = &s.k2
	}
	subtle.XORBytes(sum[:], sum[:], key[:])
	s.mac.Encrypt(sum[:], sum[:])
	return sum
}

// s2v is the function of that name (RFC 5297, section 2.4).
func (s *siv) s2v(plain []byte, with [][]byte) [aes.BlockSize]byte {
	d := s.cmac(make([]byte, aes.BlockSize), nil)
	for _, a := range with {
		double(&d)
		sum := s.cmac(a, nil)
		subtle.XORBytes(d[:], d[:], sum[:])
	}
	if len(plain) >= aes.BlockSize {
		return s.cmac(plain, &d)
	}
	double(&d)
	for i, b := range plain {
		d[i] ^= b
	}
	d[len(plain)] ^= 0x80
	return s.cmac(d[:], nil)
}

// xor encrypts and decrypts: both are the same in CTR.
func (s *siv) xor(to, from []byte, v [aes.BlockSize]byte) {
	v[8] &= 0x7f
	v[12] &= 0x7f
	cipher.NewCTR(s.ctr, v[:]).XORKeyStream(to, from)
}

// seal encrypts a text. What stands in with is not in the result, but the text only opens with the same.
func (s *siv) seal(plain []byte, with ...[]byte) []byte {
	v := s.s2v(plain, with)
	sealed := make([]byte, aes.BlockSize+len(plain))
	copy(sealed, v[:])
	s.xor(sealed[aes.BlockSize:], plain, v)
	return sealed
}

func (s *siv) open(sealed []byte, with ...[]byte) ([]byte, error) {
	if len(sealed) < aes.BlockSize {
		return nil, errSealed
	}
	v := [aes.BlockSize]byte(sealed)
	plain := make([]byte, len(sealed)-aes.BlockSize)
	s.xor(plain, sealed[aes.BlockSize:], v)
	if again := s.s2v(plain, with); subtle.ConstantTimeCompare(again[:], v[:]) != 1 {
		clear(plain)
		return nil, errSealed
	}
	return plain, nil
}

// wrapped is by how much a key grows when it is wrapped, and wrapCheck what has to come out in front of it (RFC 3394, section 2.2.3.1).
const wrapped = 8

var wrapCheck = [wrapped]byte{0xA6, 0xA6, 0xA6, 0xA6, 0xA6, 0xA6, 0xA6, 0xA6}

// wrap wraps a key of 16, 24 or 32 bytes with another one (RFC 3394, section 2.2.1).
func wrap(with, key []byte) ([]byte, error) {
	block, err := aes.NewCipher(with)
	if err != nil {
		return nil, err
	}
	out := append(wrapCheck[:len(wrapCheck):len(wrapCheck)], key...)
	var b [aes.BlockSize]byte
	defer clear(b[:])
	for t := range uint64(6 * len(key) / 8) {
		r := out[8+8*(int(t)%(len(key)/8)):][:8]
		copy(b[:8], out)
		copy(b[8:], r)
		block.Encrypt(b[:], b[:])
		binary.BigEndian.PutUint64(out, binary.BigEndian.Uint64(b[:8])^(t+1))
		copy(r, b[8:])
	}
	return out, nil
}

// unwrap is the way back (section 2.2.2). errSealed: another key has wrapped it, or it was changed.
func unwrap(with, sealed []byte) ([]byte, error) {
	block, err := aes.NewCipher(with)
	if err != nil {
		return nil, err
	}
	if len(sealed) < 3*wrapped || len(sealed)%8 != 0 {
		return nil, errSealed
	}
	out := append([]byte(nil), sealed...)
	n := len(sealed)/8 - 1
	var b [aes.BlockSize]byte
	defer clear(b[:])
	for t := uint64(6 * n); t > 0; t-- {
		r := out[8+8*(int(t-1)%n):][:8]
		binary.BigEndian.PutUint64(b[:8], binary.BigEndian.Uint64(out)^t)
		copy(b[8:], r)
		block.Decrypt(b[:], b[:])
		copy(out, b[:8])
		copy(r, b[8:])
	}
	if subtle.ConstantTimeCompare(out[:wrapped], wrapCheck[:]) != 1 {
		clear(out)
		return nil, errSealed
	}
	return out[wrapped:], nil
}
