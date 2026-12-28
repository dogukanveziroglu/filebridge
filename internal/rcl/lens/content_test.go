package lens

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// edges are sizes and positions at which something can go wrong.
var edges = []int64{0, 1, 15, 16, 17, 31, 32, 33, blockSize - 33, blockSize - 32, blockSize - 17, blockSize - 16, blockSize - 1, blockSize, blockSize + 1, 2*blockSize - 1, 2 * blockSize, 2*blockSize + 1, 3*blockSize + 100}

func content(r *rand.Rand, size int64) []byte {
	all := make([]byte, size)
	for i := range all {
		all[i] = byte(r.Uint32())
	}
	return all
}

func read(t *testing.T, in io.Reader) []byte {
	t.Helper()
	all, err := io.ReadAll(in)
	if err != nil {
		t.Fatal(err)
	}
	return all
}

func sealed(t *testing.T, p Place, begin, plain []byte) []byte {
	t.Helper()
	seal, err := p.NewSeal(begin)
	if err != nil {
		t.Fatal(err)
	}
	first := read(t, seal(bytes.NewReader(plain)))
	if again := read(t, seal(iotest.HalfReader(bytes.NewReader(plain)))); !bytes.Equal(first, again) {
		t.Fatal("two readings for one upload are not alike")
	}
	return first
}

// rclone opens what we seal, and we open what rclone seals, in every size, with one password and with two.
func TestContentAndRclone(t *testing.T) {
	options := settings("a password", "password2", settings("salt")["password"])
	table, _ := withVault(t, options)
	outer, inner := rcloneOf(t, options), rcloneOf(t, settings("inner"))
	one, two := table.must(t, "vault:a", wire.File), table.must(t, "inner:a", wire.File) // written with the key of inner, and then with that of vault
	r := rand.New(rand.NewPCG(1, 2))
	for _, size := range edges {
		plain := content(r, size)
		stored := sealed(t, one, nil, plain)
		if int64(len(stored)) != one.Stored(size) || bytes.Equal(stored, sealed(t, one, nil, plain)) {
			t.Fatalf("%d bytes are %d, or have the same number each time", size, len(stored))
		}
		in, err := outer.DecryptData(io.NopCloser(bytes.NewReader(stored)))
		if err != nil || !bytes.Equal(read(t, in), plain) {
			t.Fatalf("rclone does not open %d bytes: %v", size, err)
		}
		both := sealed(t, two, nil, plain)
		if in, err = outer.DecryptData(io.NopCloser(bytes.NewReader(both))); err == nil {
			in, err = inner.DecryptData(in)
		}
		if err != nil || !bytes.Equal(read(t, in), plain) || int64(len(both)) != two.Stored(size) {
			t.Fatalf("rclone does not open %d bytes with two passwords: %v", size, err)
		}

		// The other way round, and the same number gives the same bytes. rclone chooses it, so this also compares our key with its own.
		out, err := outer.EncryptData(bytes.NewReader(plain))
		if err != nil {
			t.Fatal(err)
		}
		stored = read(t, out)
		opened, err := one.Open(iotest.HalfReader(bytes.NewReader(stored)))
		if err != nil || !bytes.Equal(read(t, opened), plain) {
			t.Fatalf("%d bytes of rclone do not open: %v", size, err)
		}
		if again := sealed(t, one, stored[:min(int64(len(stored)), one.Head())], plain); !bytes.Equal(again, stored) {
			t.Fatalf("%d bytes are not sealed as rclone does it", size)
		}
		if again := sealed(t, two, both[:min(int64(len(both)), two.Head())], plain); !bytes.Equal(again, both) {
			t.Fatalf("%d bytes are not sealed alike with two passwords", size)
		}
	}
}

// The number of a block goes up by one, through all of its bytes, and starts again after the last one.
func TestNumbers(t *testing.T) {
	options := settings("a password")
	rclone, k := rcloneOf(t, options), newKey(t, options)
	plain := content(rand.New(rand.NewPCG(3, 4)), 3*blockSize)
	for _, full := range []int{0, 1, 7, 8, 9, 20, 24} {
		n := number{0: 1, 8: 7, 23: 9}
		for i := range full {
			n[i] = 0xff
		}
		stored := read(t, newSealer(bytes.NewReader(plain), &k.content, n))
		in, err := rclone.DecryptData(io.NopCloser(bytes.NewReader(stored)))
		if err != nil || !bytes.Equal(read(t, in), plain) {
			t.Fatalf("with %d full bytes: %v", full, err)
		}
	}
}

// Whoever begins in the middle gets the same as from the beginning, and reads no block too many.
func TestWithin(t *testing.T) {
	table, _ := withVault(t, settings("a password"))
	r := rand.New(rand.NewPCG(5, 6))
	for _, from := range []string{"vault:a", "inner:a", "nas:a"} {
		p := table.must(t, from, wire.File)
		for _, size := range edges {
			plain := content(r, size)
			stored := sealed(t, p, nil, plain)
			for _, at := range append(slices.Clone(edges), size-1, r.Int64N(size+1)) {
				if at < 0 || at > size {
					continue
				}
				start, open, err := p.Within(stored[:min(int64(len(stored)), p.Head())], at)
				if err != nil || start > int64(len(stored)) {
					t.Fatalf("%s: %d of %d bytes: begin at %d, %v", from, at, size, start, err)
				}
				in, err := open(bytes.NewReader(stored[start:]))
				if err != nil || !bytes.Equal(read(t, in), plain[at:]) {
					t.Fatalf("%s: from %d of %d bytes, something else comes: %v", from, at, size, err)
				}
				if most := p.Stored(size) - p.Stored(at); int64(len(stored))-start > most+3*storedSize {
					t.Fatalf("%s: for %d bytes, %d have to be read", from, size-at, int64(len(stored))-start)
				}
			}
			for _, n := range []int64{0, 1, 100, blockSize, blockSize + 1} { // from the beginning, as for a look
				in, err := p.Open(bytes.NewReader(stored[:min(int64(len(stored)), p.Upto(n))]))
				if err != nil {
					t.Fatal(err)
				}
				got := make([]byte, min(n, size))
				if _, err := io.ReadFull(in, got); err != nil || !bytes.HasPrefix(plain, got) {
					t.Fatalf("%s: the first %d of %d bytes cannot be read: %v", from, n, size, err)
				}
			}
		}
	}
}

func TestDamaged(t *testing.T) {
	table, _ := withVault(t, settings("a password", "pass_bad_blocks", "true")) // rclone would give zeros in place of what is damaged
	p, wrong := table.must(t, "vault:film.mkv", wire.File), Place{Asked: at("vault:film.mkv"), keys: []*Key{newKey(t, settings("another one"))}}
	plain := content(rand.New(rand.NewPCG(7, 8)), 3*blockSize)
	stored := sealed(t, p, nil, plain)
	turned := slices.Clone(stored)
	turned[headSize+storedSize+100] ^= 1
	exchanged := slices.Clone(stored)
	copy(exchanged[headSize:], stored[headSize+storedSize:headSize+2*storedSize])
	for what, test := range map[string]struct {
		p      Place
		stored []byte
		gets   int64
		says   string
	}{
		"a changed bit":              {p, turned, blockSize, "what comes after 65.54 KB cannot be opened"},
		"another order":              {p, exchanged, 0, "nothing in it"},
		"the end is missing":         {p, stored[:len(stored)-1], 2 * blockSize, "what comes after 131.1 KB"},
		"only a tag is left":         {p, stored[:headSize+2*storedSize+tagSize], 2 * blockSize, "what comes after 131.1 KB"},
		"half a head":                {p, stored[:20], 0, "nothing in it"},
		"nothing":                    {p, nil, 0, "nothing in it"},
		"no head":                    {p, plain, 0, "nothing in it"},
		"another password":           {wrong, stored, 0, "nothing in it"},
		"cut at the end of a block":  {p, stored[:headSize+storedSize], blockSize, ""}, // nobody can notice that here, see the design
		"cut at the end of its head": {p, stored[:headSize], 0, ""},
	} {
		in, err := test.p.Open(bytes.NewReader(test.stored))
		var got []byte
		if err == nil {
			got, err = io.ReadAll(in)
		}
		if int64(len(got)) != test.gets || !bytes.HasPrefix(plain, got) {
			t.Errorf("%s: %d bytes come", what, len(got))
		}
		if test.says == "" {
			if err != nil {
				t.Errorf("%s: got %v", what, err)
			}
			continue
		}
		if wire.CodeOf(err) != wire.CodeRemoteError || !errors.Is(err, ErrDamaged) || !strings.Contains(err.Error(), test.says) || !strings.Contains(err.Error(), "“film.mkv”") {
			t.Errorf("%s: got %v", what, err)
		}
	}
	start, open, err := p.Within(turned[:p.Head()], blockSize+7)
	if err == nil {
		_, err = open(bytes.NewReader(turned[start:]))
	}
	if !errors.Is(err, ErrDamaged) || !strings.Contains(err.Error(), "65.54 KB") {
		t.Errorf("from the middle: got %v", err)
	}
	if _, _, err := p.Within(plain[:32], 5); !errors.Is(err, ErrDamaged) {
		t.Errorf("without a head: got %v", err)
	}
	for _, begin := range [][]byte{{}, plain[:32], stored[:31]} {
		if _, err := p.NewSeal(begin); !errors.Is(err, ErrNoHead) {
			t.Errorf("a seal like one of %d bytes: got %v", len(begin), err)
		}
	}
}

// If the source or the server goes away, that is the error, and nobody takes it for the end of the file or for a wrong password.
func TestLostWhileSealing(t *testing.T) {
	table, _ := withVault(t, settings("a password"))
	lost := errors.New("lost")
	for _, from := range []string{"vault:a", "inner:a"} {
		p := table.must(t, from, wire.File)
		plain := content(rand.New(rand.NewPCG(9, 10)), 2*blockSize)
		for _, cause := range []error{lost, io.ErrUnexpectedEOF} {
			seal, err := p.NewSeal(nil)
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(seal(io.MultiReader(bytes.NewReader(plain[:blockSize+10]), iotest.ErrReader(cause))))
			if !errors.Is(err, cause) || int64(len(got)) > p.Stored(blockSize) {
				t.Errorf("%s: %d bytes and %v", from, len(got), err)
			}
			stored := read(t, seal(bytes.NewReader(plain)))
			in, err := p.Open(io.MultiReader(bytes.NewReader(stored[:len(stored)-50]), iotest.ErrReader(cause)))
			if err == nil {
				got, err = io.ReadAll(in)
			}
			if !errors.Is(err, cause) || errors.Is(err, ErrDamaged) || len(got) != blockSize {
				t.Errorf("%s: %d bytes and %v", from, len(got), err)
			}
		}
	}
}

// If only the names are encrypted, the content stays as it is.
func TestOnlyNames(t *testing.T) {
	table, _ := withVault(t, settings("a password", "no_data_encryption", "true"))
	p := table.must(t, "vault:a", wire.File)
	if got := sealed(t, p, nil, []byte("hello")); string(got) != "hello" || p.Head() != 0 || p.Stored(5) != 5 || p.SoFar(3) != 3 || !p.IsSealed() {
		t.Errorf("got %q", got)
	}
	if size, err := p.Plain(33); err != nil || size != 33 {
		t.Errorf("got %d, %v", size, err)
	}
	in, err := p.Open(strings.NewReader("hello"))
	if err != nil || string(read(t, in)) != "hello" {
		t.Error(err)
	}
	inner := table.must(t, "inner:a", wire.File) // the inner one seals all the same
	if got := sealed(t, inner, nil, []byte("hello")); int64(len(got)) != headSize+tagSize+5 || inner.Head() != headSize {
		t.Errorf("got %d bytes", len(got))
	}
}

func TestOpensBlock(t *testing.T) {
	table, _ := withVault(t, settings("a password"))
	p, k, other := table.must(t, "vault:a", wire.File), newKey(t, settings("a password")), newKey(t, settings("another one"))
	for _, size := range []int64{0, 1, 100, blockSize, 2 * blockSize} {
		stored := sealed(t, p, nil, make([]byte, size))
		for _, begin := range [][]byte{stored, stored[:min(int64(len(stored)), headSize+storedSize)]} {
			opens, hasBlock := k.OpensBlock(begin)
			wrong, _ := other.OpensBlock(begin)
			if opens != (size > 0) || hasBlock != (size > 0) || wrong || !HasHead(begin) {
				t.Errorf("%d bytes: %v, %v, and with another key %v", size, opens, hasBlock, wrong)
			}
		}
	}
	for _, begin := range []string{"", "short", strings.Repeat("x", 100)} {
		if opens, hasBlock := k.OpensBlock([]byte(begin)); opens || hasBlock || HasHead([]byte(begin)) {
			t.Errorf("%s: %v, %v", fmt.Sprintf("%.5q", begin), opens, hasBlock)
		}
	}
}
