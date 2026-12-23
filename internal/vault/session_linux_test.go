package vault

import (
	"bytes"
	"encoding/hex"
	"math/big"
	"testing"
)

// The values come from another implementation. The number that both sides have in common begins
// with a zero byte here, which has to stay: otherwise one connection in 256 would fail.
func TestSharedKey(t *testing.T) {
	private, _ := new(big.Int).SetString("1234567890abcdef1234567890abcdef", 16)
	peer, err := hex.DecodeString("" +
		"aa3806aeb9f1913902c2b79a0741e8262d4fa707b91640fdcf9f245d73eb86cd" +
		"99d5d723a3fd689171c49bc3f6ee0a47bca2eaa2042dd3d9ebf67311ef40a395" +
		"fc26d24daa64bad6a74f90b7810de1a2976b2c152130bc7359c366633fd09479" +
		"a81516d91c04f2e95c7275bebaf86018dd2657952dd32d7829bd65120e99e287")
	if err != nil {
		t.Fatal(err)
	}
	key, err := sharedKey(private, peer)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := hex.EncodeToString(key), "3124100bb6e753c8cd167d44572a8c03"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}

	last := new(big.Int).Sub(prime, big.NewInt(1))
	for _, bad := range []*big.Int{new(big.Int), big.NewInt(1), last, prime} {
		if _, err := sharedKey(private, bad.Bytes()); err == nil {
			t.Errorf("the public key %x was accepted", bad)
		}
	}
}

func TestSessionSealsAndOpens(t *testing.T) {
	ours := session{path: "/ours", key: random(16)}
	for n := range 40 {
		text := bytes.Repeat([]byte{'x'}, n)
		sealed := ours.seal(text)
		if n >= 4 && bytes.Contains(sealed.Value, text[:4]) {
			t.Fatalf("%d bytes are not encrypted", n)
		}
		if opened, err := ours.open(sealed); err != nil || !bytes.Equal(opened, text) {
			t.Fatalf("%d bytes came back as %q, %v", n, opened, err)
		}
	}

	good := ours.seal(bytes.Repeat([]byte{'x'}, 64))
	for name, change := range map[string]func(*secret){
		"no value":        func(s *secret) { s.Value = nil },
		"half a block":    func(s *secret) { s.Value = s.Value[:24] },
		"no last block":   func(s *secret) { s.Value = s.Value[:64] }, // it ends with x, not with padding
		"no vector":       func(s *secret) { s.Parameters = nil },
		"half the vector": func(s *secret) { s.Parameters = s.Parameters[:8] },
	} {
		bad := good
		change(&bad)
		if text, err := ours.open(bad); err == nil {
			t.Errorf("%s: opened as %q", name, text)
		}
	}
}
