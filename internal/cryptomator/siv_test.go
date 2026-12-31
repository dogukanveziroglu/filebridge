package cryptomator

import (
	"bytes"
	"crypto/aes"
	"encoding/hex"
	"errors"
	"math/rand/v2"
	"strings"
	"testing"
)

func unhex(t testing.TB, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(strings.Join(strings.Fields(s), ""))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The examples of RFC 4493, section 4. The key for the rest of AES-SIV does not matter here.
func TestCMAC(t *testing.T) {
	key := unhex(t, "2b7e1516 28aed2a6 abf71588 09cf4f3c")
	text := unhex(t, `6bc1bee2 2e409f96 e93d7e11 7393172a ae2d8a57 1e03ac9c 9eb76fac 45af8e51
		30c81c46 a35ce411 e5fbc119 1a0a52ef f69f2445 df4f9b17 ad2b417b e66c3710`)
	s, err := newSIV(key, key)
	if err != nil {
		t.Fatal(err)
	}
	if want := unhex(t, "fbeed618 35713366 7c85e08f 7236a8de"); !bytes.Equal(s.k1[:], want) {
		t.Errorf("K1 is %x, want %x", s.k1, want)
	}
	if want := unhex(t, "f7ddac30 6ae266cc f90bc11e e46d513b"); !bytes.Equal(s.k2[:], want) {
		t.Errorf("K2 is %x, want %x", s.k2, want)
	}
	for size, want := range map[int]string{
		0:  "bb1d6929 e9593728 7fa37d12 9b756746",
		16: "070a16b4 6b4d4144 f79bdd9d d04a287c",
		40: "dfa66747 de9ae630 30ca3261 1497c827",
		64: "51f0bebf 7e3b9d92 fc497417 79363cfe",
	} {
		if sum := s.cmac(text[:size], nil); !bytes.Equal(sum[:], unhex(t, want)) {
			t.Errorf("the CMAC of %d bytes is %x, want %s", size, sum, want)
		}
	}
}

// The two examples of RFC 5297, appendix A.
func TestSIV(t *testing.T) {
	for _, one := range []struct {
		name, mac, ctr string
		with           []string
		plain, sealed  string
	}{
		{"A.1", "fffefdfc fbfaf9f8 f7f6f5f4 f3f2f1f0", "f0f1f2f3 f4f5f6f7 f8f9fafb fcfdfeff",
			[]string{"10111213 14151617 18191a1b 1c1d1e1f 20212223 24252627"},
			"11223344 55667788 99aabbcc ddee",
			"85632d07 c6e8f37f 950acd32 0a2ecc93 40c02b96 90c4dc04 daef7f6a fe5c"},
		{"A.2", "7f7e7d7c 7b7a7978 77767574 73727170", "40414243 44454647 48494a4b 4c4d4e4f",
			[]string{"00112233 44556677 8899aabb ccddeeff deaddada deaddada ffeeddcc bbaa9988 77665544 33221100",
				"10203040 50607080 90a0", "09f91102 9d74e35b d84156c5 635688c0"},
			"74686973 20697320 736f6d65 20706c61 696e7465 78742074 6f20656e 63727970 74207573 696e6720 5349562d 414553",
			`7bdb6e3b 432667eb 06f4d14b ff2fbd0f cb900f2f ddbe4043 26601965 c889bf17
			dba77ceb 094fa663 b7a3f748 ba8af829 ea64ad54 4a272e9c 485b62a3 fd5c0d`},
	} {
		s, err := newSIV(unhex(t, one.mac), unhex(t, one.ctr))
		if err != nil {
			t.Fatal(err)
		}
		var with [][]byte
		for _, w := range one.with {
			with = append(with, unhex(t, w))
		}
		plain, want := unhex(t, one.plain), unhex(t, one.sealed)
		if sealed := s.seal(plain, with...); !bytes.Equal(sealed, want) {
			t.Errorf("%s is %x, want %x", one.name, sealed, want)
		}
		if back, err := s.open(want, with...); err != nil || !bytes.Equal(back, plain) {
			t.Errorf("%s comes back as %x, %v", one.name, back, err)
		}
		for i := range want {
			changed := bytes.Clone(want)
			changed[i] ^= 1 << (i % 8)
			if back, err := s.open(changed, with...); !errors.Is(err, errSealed) || back != nil {
				t.Errorf("%s with byte %d changed gives %x, %v", one.name, i, back, err)
			}
		}
		if _, err := s.open(want, with[1:]...); !errors.Is(err, errSealed) {
			t.Errorf("%s opens without what it was sealed with: %v", one.name, err)
		}
	}
}

// The examples of RFC 3394, sections 4.3, 4.5 and 4.6: the ones with a key of 256 bits.
func TestWrap(t *testing.T) {
	with := unhex(t, "000102030405060708090A0B0C0D0E0F101112131415161718191A1B1C1D1E1F")
	for _, one := range [][2]string{
		{"00112233445566778899AABBCCDDEEFF", "64E8C3F9CE0F5BA2 63E9777905818A2A 93C8191E7D6E8AE7"},
		{"00112233445566778899AABBCCDDEEFF0001020304050607", "A8F9BC1612C68B3F F6E6F4FBE30E71E4 769C8B80A32CB895 8CD5D17D6B254DA1"},
		{"00112233445566778899AABBCCDDEEFF000102030405060708090A0B0C0D0E0F",
			"28C9F404C4B810F4 CBCCB35CFB87F826 3F5786E2D80ED326 CBC7F0E71A99F43B FB988B9B7A02DD21"},
	} {
		key, want := unhex(t, one[0]), unhex(t, one[1])
		sealed, err := wrap(with, key)
		if err != nil || !bytes.Equal(sealed, want) {
			t.Errorf("%d bytes are wrapped as %x, %v; want %x", len(key), sealed, err, want)
		}
		if back, err := unwrap(with, want); err != nil || !bytes.Equal(back, key) {
			t.Errorf("%d bytes come back as %x, %v", len(key), back, err)
		}
		for i := range want {
			changed := bytes.Clone(want)
			changed[i] ^= 0x10
			if back, err := unwrap(with, changed); !errors.Is(err, errSealed) || back != nil {
				t.Errorf("with byte %d changed it gives %x, %v", i, back, err)
			}
		}
		for _, size := range []int{0, 7, 8, 16, len(want) - 1, len(want) - 8} {
			if back, err := unwrap(with, want[:size]); !errors.Is(err, errSealed) || back != nil {
				t.Errorf("%d of %d bytes give %x, %v", size, len(want), back, err)
			}
		}
	}
}

// Texts of every length around the edges of a block, because the last block is the difficult part of a CMAC.
func TestSIVOfEveryLength(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	key := make([]byte, 64)
	for i := range key {
		key[i] = byte(random.Uint32())
	}
	s, err := newSIV(key[:32], key[32:])
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for size := range 5 * aes.BlockSize {
		plain := bytes.Repeat([]byte{'a'}, size)
		sealed := s.seal(plain, []byte("folder"))
		if back, err := s.open(sealed, []byte("folder")); err != nil || !bytes.Equal(back, plain) {
			t.Fatalf("%d bytes come back as %q, %v", size, back, err)
		}
		if _, err := s.open(sealed, []byte("another")); err == nil {
			t.Fatalf("%d bytes open in another folder", size)
		}
		if other, is := seen[string(sealed[:16])]; is {
			t.Fatalf("%d and %d bytes have the same tag", size, other)
		}
		seen[string(sealed[:16])] = size
	}
}
