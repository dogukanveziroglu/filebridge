package cryptomator

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
)

// sealed is a stored file with such a content.
func sealed(t testing.TB, v *Vault, plain []byte) []byte {
	t.Helper()
	stored, err := v.SealSmall(plain)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

// noise is a content that does not repeat, so that a part at a wrong place is noticed.
func noise(seed uint64, size int) []byte {
	b, random := make([]byte, size), rand.New(rand.NewPCG(seed, 1))
	for i := range b {
		b[i] = byte(random.Uint32())
	}
	return b
}

var sizes = []int{0, 1, 15, 16, 17, partSize - 1, partSize, partSize + 1, 2*partSize - 1, 2 * partSize, 3*partSize + 1234}

// TestContent reads files of every difficult size from every difficult place on, and compares the sizes with what is really there.
func TestContent(t *testing.T) {
	both(t, func(t *testing.T, cipher string) {
		v, _ := newVaultAt(t, cipher)
		for _, size := range sizes {
			plain := noise(uint64(size), size)
			stored := sealed(t, v, plain)
			if want := v.Stored(int64(size)); want != int64(len(stored)) {
				t.Errorf("%d bytes are %d at the server, and Stored says %d", size, len(stored), want)
			}
			c, err := v.Content(stored[:v.Head()], int64(len(stored)))
			if err != nil {
				t.Fatal(err)
			}
			if c.Size() != int64(size) {
				t.Errorf("%d bytes are said to be %d", size, c.Size())
			}
			for _, from := range append(slices.Clone(sizes), -1, size/2, size) {
				begin := c.Begin(int64(from))
				counted := &counter{r: bytes.NewReader(stored[begin:])}
				got, err := io.ReadAll(iotest.HalfReader(c.Reader(counted, int64(from))))
				want := plain[min(max(from, 0), size):]
				if err != nil || !bytes.Equal(got, want) {
					t.Errorf("%d bytes from %d on: %d bytes, %v", size, from, len(got), err)
				}
				// Only the parts that are needed are asked for.
				if most := v.Stored(int64(len(want))+partSize-1) - v.Head(); counted.n != int64(len(stored))-begin || counted.n > most {
					t.Errorf("%d bytes from %d on: it begins at %d and has read %d of %d bytes", size, from, begin, counted.n, len(stored))
				}
			}
			// One byte with each call, in both directions.
			if size <= partSize+1 {
				seal, err := v.SealLike(stored)
				if err != nil {
					t.Fatal(err)
				}
				again, err := io.ReadAll(seal.Reader(oneByte{bytes.NewReader(plain)}))
				if err != nil || !bytes.Equal(again, stored) {
					t.Errorf("%d bytes with one byte at a time are other ones, %v", size, err)
				}
				got, err := io.ReadAll(c.Reader(oneByte{bytes.NewReader(stored[c.Begin(0):])}, 0))
				if err != nil || !bytes.Equal(got, plain) {
					t.Errorf("%d bytes with one byte at a time: %d bytes, %v", size, len(got), err)
				}
			}
		}
	})
}

type counter struct {
	r io.Reader
	n int64
}

func (c *counter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// TestSizes compares every size around the edges with a file of that size, and looks that no two contents have one stored size.
func TestSizes(t *testing.T) {
	both(t, func(t *testing.T, cipher string) {
		v, _ := newVaultAt(t, cipher)
		next, over := int64(0), int64(v.way.overhead())
		for stored := int64(0); stored < v.Head()+3*(partSize+over)+10; stored++ {
			plain, err := v.Plain(stored)
			if stored == v.Stored(next) {
				if err != nil || plain != next {
					t.Fatalf("%d bytes at the server are %d, %v; want %d", stored, plain, err, next)
				}
				next++
			} else if !errors.Is(err, ErrDamaged) {
				t.Fatalf("no file has %d bytes at the server, and Plain says %d, %v", stored, plain, err)
			}
		}
		if next <= 3*partSize {
			t.Errorf("only %d sizes were found", next)
		}
		for _, size := range []int64{1 << 40, 1<<40 + 12345, 1 << 60} {
			if plain, err := v.Plain(v.Stored(size)); err != nil || plain != size {
				t.Errorf("%d comes back as %d, %v", size, plain, err)
			}
		}
	})
}

// TestEachByteOfAFile changes each byte of a file with three parts, and ends it at each byte. What comes before the damage is given on, and
// never one byte that was not in the file.
func TestEachByteOfAFile(t *testing.T) {
	both(t, func(t *testing.T, cipher string) {
		v, _ := newVaultAt(t, cipher)
		plain := noise(7, 2*partSize+100)
		stored := sealed(t, v, plain)
		read := func(stored []byte, size int64) ([]byte, error) {
			c, err := v.Content(stored, size)
			if err != nil {
				return nil, err
			}
			return io.ReadAll(c.Reader(bytes.NewReader(stored[v.Head():]), 0))
		}
		whole := int64(partSize + v.way.overhead())
		partOf := func(i int) int { // how many bytes come before the part in which stored byte i is
			if int64(i) < v.Head() {
				return 0
			}
			return int((int64(i) - v.Head()) / whole * partSize)
		}
		// Each byte near an edge, and each 97th of the others: all of them take minutes.
		for i := range stored {
			at := (int64(i) - v.Head()) % whole
			if int64(i) >= v.Head() && at > 60 && at < whole-60 && i%97 != 0 && i < len(stored)-200 {
				continue
			}
			changed := bytes.Clone(stored)
			changed[i] ^= 1 << (i % 8)
			got, err := read(changed, int64(len(stored)))
			if !errors.Is(err, ErrDamaged) || !bytes.Equal(got, plain[:partOf(i)]) {
				t.Fatalf("with byte %d changed: %d bytes, %v", i, len(got), err)
			}
			if int64(i) < v.Head() {
				continue
			}
			// The server says the old size, and the file ends before.
			got, err = read(stored[:i], int64(len(stored)))
			if !errors.Is(err, ErrSize) || !bytes.Equal(got, plain[:partOf(i)]) {
				t.Fatalf("ends after %d bytes: %d bytes, %v", i, len(got), err)
			}
			// It says the new size. Only a file that ends where a part does looks whole.
			got, err = read(stored[:i], int64(i))
			if at == 0 {
				if err != nil || !bytes.Equal(got, plain[:partOf(i)]) {
					t.Fatalf("ends with a part, after %d bytes: %d bytes, %v", i, len(got), err)
				}
			} else if !errors.Is(err, ErrDamaged) || !bytes.HasPrefix(plain, got) {
				t.Fatalf("was cut after %d bytes: %d bytes, %v", i, len(got), err)
			}
		}
		if got, err := read(append(bytes.Clone(stored), 'x'), int64(len(stored))); !errors.Is(err, ErrSize) || !bytes.Equal(got, plain) {
			t.Errorf("with a byte behind it: %d bytes, %v", len(got), err)
		}
	})
}

// TestPartsAtAnotherPlace exchanges, repeats and leaves out parts, and takes them from another file and from another vault.
func TestPartsAtAnotherPlace(t *testing.T) {
	both(t, func(t *testing.T, cipher string) {
		v, _ := newVaultAt(t, cipher)
		other, _ := newVaultAt(t, cipher)
		same := bytes.Repeat([]byte("the same in every part and file."), 3*partSize/32)
		one, two, foreign := sealed(t, v, same), sealed(t, v, same), sealed(t, other, same)
		head, size := int(v.Head()), partSize+v.way.overhead()
		h := func(f []byte) []byte { return f[:head] }
		p := func(f []byte, n int) []byte { return f[head+n*size:][:size] }
		for name, parts := range map[string][][]byte{
			"exchanged":                 {h(one), p(one, 1), p(one, 0), p(one, 2)},
			"repeated":                  {h(one), p(one, 0), p(one, 0), p(one, 2)},
			"without the first one":     {h(one), p(one, 1), p(one, 2)},
			"without the middle":        {h(one), p(one, 0), p(one, 2)},
			"a part of another file":    {h(one), p(one, 0), p(two, 1), p(one, 2)},
			"the head of another file":  {h(two), p(one, 0), p(one, 1), p(one, 2)},
			"a part of another vault":   {h(one), p(one, 0), p(foreign, 1), p(one, 2)},
			"the head of another vault": {h(foreign), p(one, 0), p(one, 1), p(one, 2)},
			"a file of another vault":   {foreign},
		} {
			stored := bytes.Join(parts, nil)
			if got, err := v.OpenSmall(stored); !errors.Is(err, ErrDamaged) || !bytes.HasPrefix(same, got) {
				t.Errorf("%s: %d bytes, %v", name, len(got), err)
			}
		}
		// What nobody can notice without a list of their own. The design says so, and so does the package.
		if got, err := v.OpenSmall(bytes.Join([][]byte{h(one), p(one, 0), p(one, 1)}, nil)); err != nil || len(got) != 2*partSize {
			t.Errorf("without its last part: %d bytes, %v", len(got), err)
		}
	})
}

// TestNoNumberTwice looks at the random numbers of heads and parts: a second one with the same key gives the content away.
func TestNoNumberTwice(t *testing.T) {
	both(t, func(t *testing.T, cipher string) {
		v, _ := newVaultAt(t, cipher)
		numbers := func(stored []byte) (all []string) {
			all = append(all, "head "+string(stored[:v.way.nonce]))
			for at := int(v.Head()); at < len(stored); at += partSize + v.way.overhead() {
				all = append(all, "part "+string(stored[at:][:v.way.nonce]))
			}
			return all
		}
		zeros := make([]byte, 4*partSize)
		seen := map[string]bool{}
		for range 3 {
			for _, n := range numbers(sealed(t, v, zeros)) {
				if seen[n] {
					t.Fatalf("%x was used before", n)
				}
				seen[n] = true
			}
		}
		// One upload reads its source twice, and the source changes in between: the part that differs has another number, and the rest is alike.
		seal, err := v.NewSeal()
		if err != nil {
			t.Fatal(err)
		}
		read := func(plain []byte) []byte {
			stored, err := io.ReadAll(seal.Reader(bytes.NewReader(plain)))
			if err != nil {
				t.Fatal(err)
			}
			return stored
		}
		changed := bytes.Clone(zeros)
		changed[partSize+5] = 1
		first, second, third := read(zeros), read(changed), read(zeros)
		if !bytes.Equal(first, third) {
			t.Error("the same content is not the same twice")
		}
		one, two := numbers(first), numbers(second)
		for i := range one {
			if (one[i] == two[i]) != (i != 2) {
				t.Errorf("number %d is the same: %v", i, one[i] == two[i])
			}
		}
		// A shorter one, whose last part is the beginning of one that was there.
		if short := numbers(read(zeros[:partSize+9])); slices.Contains(one, short[2]) {
			t.Error("a shorter part has the number of the longer one")
		}
	})
}

// TestSealLike finds out whether a file at the server has a content, without opening it.
func TestSealLike(t *testing.T) {
	both(t, func(t *testing.T, cipher string) {
		v, _ := newVaultAt(t, cipher)
		plain := noise(3, 2*partSize+1)
		stored := sealed(t, v, plain)
		like, err := v.SealLike(stored[:v.Head()])
		if err != nil {
			t.Fatal(err)
		}
		if again, err := io.ReadAll(like.Reader(bytes.NewReader(plain))); err != nil || !bytes.Equal(again, stored) {
			t.Errorf("the same content is not the same file: %v", err)
		}
		plain[5] ^= 1
		if again, err := io.ReadAll(like.Reader(bytes.NewReader(plain))); err != nil || bytes.Equal(again, stored) {
			t.Errorf("another content is the same file: %v", err)
		}
		if _, err := v.SealLike(stored[:v.Head()-1]); !errors.Is(err, ErrDamaged) {
			t.Errorf("without a whole head: %v", err)
		}
	})
}

var errLine = errors.New("the line is cut")

// TestSourceBreaksOff has sources that end with an error in the middle. None of them may look like a whole file.
func TestSourceBreaksOff(t *testing.T) {
	both(t, func(t *testing.T, cipher string) {
		v, _ := newVaultAt(t, cipher)
		plain := noise(9, 2*partSize)
		stored := sealed(t, v, plain)
		c, err := v.Content(stored, int64(len(stored)))
		if err != nil {
			t.Fatal(err)
		}
		// io.ErrUnexpectedEOF is what net/http says when a connection is cut. io.ReadFull says the same at a usual end. And if rclone opens a source
		// once more and gets no answer, its error has io.EOF in it.
		for _, reason := range []error{errLine, io.ErrUnexpectedEOF, fmt.Errorf("opened once more: %w", io.EOF)} {
			for _, size := range []int{0, 1, 100, partSize, partSize + 1, 2*partSize - 1} {
				once := func(b []byte) io.Reader { return io.MultiReader(bytes.NewReader(b), &failsOnce{reason}) }
				seal, err := v.NewSeal()
				if err != nil {
					t.Fatal(err)
				}
				if _, err := io.ReadAll(seal.Reader(once(plain[:size]))); !errors.Is(err, reason) {
					t.Errorf("a source that breaks off after %d bytes with %q gives a file, %v", size, reason, err)
				}
				got, err := io.ReadAll(c.Reader(once(stored[v.Head():][:size]), 0))
				if !errors.Is(err, reason) || errors.Is(err, ErrSize) || !bytes.HasPrefix(plain, got) {
					t.Errorf("a server that breaks off after %d bytes with %q: %d bytes, %v", size, reason, len(got), err)
				}
			}
			// The error comes together with the last bytes, and never again.
			for _, size := range []int{1, partSize, 2 * partSize} {
				seal, err := v.NewSeal()
				if err != nil {
					t.Fatal(err)
				}
				if _, err := io.ReadAll(seal.Reader(&failsAtTheEnd{plain[:size], reason})); !errors.Is(err, reason) {
					t.Errorf("a source that says %q with its last of %d bytes gives a file, %v", reason, size, err)
				}
			}
			if got, err := io.ReadAll(c.Reader(&failsAtTheEnd{stored[v.Head():], reason}, 0)); !errors.Is(err, reason) || !bytes.HasPrefix(plain, got) {
				t.Errorf("a server that says %q with its last bytes: %d bytes, %v", reason, len(got), err)
			}
		}
		// Whoever looks for the reason reads how much was there.
		if _, err := io.ReadAll(c.Reader(bytes.NewReader(stored[v.Head():v.Head()+100]), 0)); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("ends after %d bytes", v.Head()+100)) {
			t.Errorf("a file that ends after %d bytes: %v", v.Head()+100, err)
		}
		// After an error nothing more comes, also if the source has something.
		r := c.Reader(io.MultiReader(bytes.NewReader(stored[v.Head():][:100]), &failsOnce{errLine}, bytes.NewReader(stored[v.Head()+100:])), 0)
		for range 3 {
			if n, err := r.Read(make([]byte, 10)); n != 0 || !errors.Is(err, errLine) {
				t.Errorf("after an error: %d bytes, %v", n, err)
			}
		}
	})
}

// failsAtTheEnd gives an error with its last bytes, and then the end.
type failsAtTheEnd struct {
	rest []byte
	err  error
}

func (f *failsAtTheEnd) Read(p []byte) (n int, err error) {
	n = copy(p, f.rest)
	if f.rest = f.rest[n:]; len(f.rest) == 0 {
		err, f.err = f.err, io.EOF
	}
	return n, err
}

// failsOnce gives an error, and then the end, as if all had been well.
type failsOnce struct{ err error }

func (f *failsOnce) Read([]byte) (int, error) {
	err := f.err
	f.err = io.EOF
	return 0, err
}

// TestMemoryStaysSmall writes and reads 64 MiB, and looks that a file does not cost more memory because it is large.
func TestMemoryStaysSmall(t *testing.T) {
	both(t, func(t *testing.T, cipher string) {
		v, _ := newVaultAt(t, cipher)
		const size = 64 << 20
		seal, err := v.NewSeal()
		if err != nil {
			t.Fatal(err)
		}
		stored := seal.Reader(io.LimitReader(zeros{}, size))
		head := make([]byte, v.Head())
		if _, err := io.ReadFull(stored, head); err != nil {
			t.Fatal(err)
		}
		c, err := v.Content(head, v.Stored(size))
		if err != nil {
			t.Fatal(err)
		}
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		n, err := io.Copy(io.Discard, c.Reader(stored, 0))
		runtime.ReadMemStats(&after)
		if n != size || err != nil {
			t.Errorf("%d bytes, %v", n, err)
		}
		if used := after.TotalAlloc - before.TotalAlloc; used > 8<<20 {
			t.Errorf("it took %d MiB of memory in all", used>>20)
		}
	})
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// TestEndOfAVeryLargeFile reads the end of a file of 1 TiB, of which only the last part exists.
func TestEndOfAVeryLargeFile(t *testing.T) {
	both(t, func(t *testing.T, cipher string) {
		v, _ := newVaultAt(t, cipher)
		seal, err := v.NewSeal()
		if err != nil {
			t.Fatal(err)
		}
		const size = 1<<40 + 5
		number := seal.number(size/partSize, []byte("last."))
		part := seal.c.box.Seal(bytes.Clone(number), number, []byte("last."), seal.c.place(size/partSize))
		c, err := v.Content(seal.c.head, v.Stored(size))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := io.ReadAll(c.Reader(bytes.NewReader(part), size-3)); err != nil || string(got) != "st." {
			t.Errorf("%q, %v", got, err)
		}
		if begin := c.Begin(size - 3); begin != v.Stored(size)-int64(len(part)) {
			t.Errorf("it begins at %d", begin)
		}
	})
}

// TestPartWithoutContent has what the apps put into the root of a vault, and what they never write anywhere else.
func TestPartWithoutContent(t *testing.T) {
	both(t, func(t *testing.T, cipher string) {
		v, _ := newVaultAt(t, cipher)
		for _, f := range []Folder{v.Root(), v.NewFolder()} {
			stored, err := f.Backup()
			if err != nil {
				t.Fatal(err)
			}
			if want := int(v.Stored(int64(len(f.ID())))); f.ID() != "" && len(stored) != want || f.ID() == "" && len(stored) != want+v.way.overhead() {
				t.Errorf("the backup of the id %q has %d bytes", f.ID(), len(stored))
			}
			if of, err := v.FolderOf(stored); err != nil || of != f {
				t.Errorf("the backup of the id %q has %q, %v", f.ID(), of.ID(), err)
			}
			for i := range stored {
				changed := bytes.Clone(stored)
				changed[i] ^= 4
				if of, err := v.FolderOf(changed); !errors.Is(err, ErrDamaged) {
					t.Fatalf("with byte %d changed it has %q, %v", i, of.ID(), err)
				}
			}
		}
		// Behind a whole part it is damage. cryptomator-cli says that such a file is empty.
		seal, err := v.NewSeal()
		if err != nil {
			t.Fatal(err)
		}
		stored, err := io.ReadAll(seal.Reader(bytes.NewReader(noise(1, partSize))))
		if err != nil {
			t.Fatal(err)
		}
		number := seal.number(1, nil)
		stored = append(stored, seal.c.box.Seal(number, number, nil, seal.c.place(1))...)
		if got, err := v.OpenSmall(stored); !errors.Is(err, ErrDamaged) || len(got) > 0 {
			t.Errorf("behind a whole part: %d bytes, %v", len(got), err)
		}
	})
}

// FuzzContent gives the package any bytes for a file.
func FuzzContent(f *testing.F) {
	vaults := map[bool]*Vault{}
	for _, isGCM := range []bool{true, false} {
		v := sameVault(f, map[bool]string{true: SIVGCM, false: SIVCTRMAC}[isGCM])
		vaults[isGCM] = v
		for _, size := range []int{0, 1, partSize + 1} {
			f.Add(sealed(f, v, noise(1, size)), isGCM, int64(size), int64(size/2))
		}
		seal, err := v.NewSeal()
		if err != nil {
			f.Fatal(err)
		}
		f.Add(append(bytes.Clone(seal.c.head), strings.Repeat("x", 100)...), isGCM, int64(5), int64(1))
	}
	f.Fuzz(func(t *testing.T, stored []byte, isGCM bool, size, from int64) {
		v := vaults[isGCM]
		for _, size := range []int64{size, int64(len(stored))} {
			c, err := v.Content(stored, size)
			if err != nil {
				continue
			}
			begin := c.Begin(from)
			if begin < v.Head() || begin > size {
				t.Fatalf("it begins at %d of %d", begin, size)
			}
			got, err := io.ReadAll(c.Reader(bytes.NewReader(stored[min(begin, int64(len(stored))):]), from))
			if err == nil && int64(len(got)) != c.Size()-min(max(from, 0), c.Size()) {
				t.Fatalf("%d bytes without an error, and the size is %d", len(got), c.Size())
			}
			// Nobody but the vault can have written what opens. A changed file never does, so what opens is one of the seeds, or a head with
			// some of their parts behind it.
			if err == nil && len(got) > 0 && !bytes.Contains(noise(1, partSize+1), got) {
				t.Fatalf("%d bytes that nobody has written", len(got))
			}
		}
	})
}

// BenchmarkContent has the speed of both directions.
func BenchmarkContent(b *testing.B) {
	for _, cipher := range []string{SIVGCM, SIVCTRMAC} {
		v, _ := newVaultAt(b, cipher)
		plain := noise(1, 8<<20)
		stored := sealed(b, v, plain)
		b.Run(fmt.Sprintf("%s/seal", cipher), func(b *testing.B) {
			b.SetBytes(int64(len(plain)))
			for b.Loop() {
				seal, _ := v.NewSeal()
				_, _ = io.Copy(io.Discard, seal.Reader(bytes.NewReader(plain)))
			}
		})
		b.Run(fmt.Sprintf("%s/open", cipher), func(b *testing.B) {
			b.SetBytes(int64(len(plain)))
			for b.Loop() {
				c, _ := v.Content(stored, int64(len(stored)))
				_, _ = io.Copy(io.Discard, c.Reader(bytes.NewReader(stored[v.Head():]), 0))
			}
		})
	}
}
