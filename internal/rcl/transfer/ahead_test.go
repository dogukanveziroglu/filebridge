package transfer

import (
	"errors"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"
)

type closing struct {
	io.Reader
	closed *atomic.Int32
}

func (c closing) Close() error { c.closed.Add(1); return nil }

// drops gives a few bytes each second.
type drops struct{ left int }

func (d *drops) Read(p []byte) (int, error) {
	if d.left == 0 {
		return 0, io.EOF
	}
	time.Sleep(time.Second)
	n := min(len(p), 1000, d.left)
	d.left -= n
	return n, nil
}

func TestAhead(t *testing.T) {
	content, most := bytesOf(20_000_000), func() int { return math.MaxInt }
	for name, in := range map[string]io.Reader{
		"at once": strings.NewReader(content), "with its end": iotest.DataErrReader(strings.NewReader(content)), "in halves": iotest.HalfReader(strings.NewReader(content)),
	} {
		var closed atomic.Int32
		a := newAhead(closing{in, &closed}, most)
		if got, err := io.ReadAll(a); err != nil || string(got) != content {
			t.Errorf("%s: %d bytes, %v", name, len(got), err)
		}
		if n, err := a.Read(make([]byte, 1)); n != 0 || err != io.EOF {
			t.Errorf("%s: after the end: %d, %v", name, n, err)
		}
		if a.Close() != nil || a.Close() != nil || closed.Load() != 1 {
			t.Errorf("%s: it was closed %d times", name, closed.Load())
		}
	}
	// A limit that comes and goes, and changes: the parts are of all sizes, and blocks are used again.
	random := rand.New(rand.NewPCG(7, 7))
	uneven := newAhead(io.NopCloser(strings.NewReader(content)), func() int {
		if random.IntN(3) == 0 {
			return math.MaxInt
		}
		return 1 + random.IntN(40_000)
	})
	if got, err := io.ReadAll(struct{ io.Reader }{uneven}); err != nil || string(got) != content {
		t.Errorf("with a limit that changes: %d bytes, %v", len(got), err)
	}
	_ = uneven.Close()
	broken := errors.New("broken")
	a := newAhead(io.NopCloser(io.MultiReader(strings.NewReader("abc"), iotest.ErrReader(broken))), most)
	if got, err := io.ReadAll(a); string(got) != "abc" || !errors.Is(err, broken) {
		t.Errorf("a broken file: %q, %v", got, err)
	}
	_ = a.Close()
	a = newAhead(io.NopCloser(strings.NewReader(content)), most) // nobody takes it
	if err := a.Close(); err != nil {
		t.Error(err)
	}
	if _, err := a.Read(make([]byte, 10)); err == nil {
		t.Error("a closed one gives something")
	}
	synctest.Test(t, func(t *testing.T) {
		a := newAhead(io.NopCloser(&drops{300_000}), most)
		defer a.Close()
		for all, part := 0, make([]byte, 1<<20); ; {
			begun := time.Now()
			n, err := a.Read(part)
			if all += n; err == io.EOF && all == 300_000 {
				break
			} else if err != nil {
				t.Fatal(err)
			}
			if waited := time.Since(begun); waited > time.Second {
				t.Fatalf("the target has heard nothing for %v after %d bytes", waited, all)
			}
		}
	})
}

// What has come from the source goes to the target, also if nothing more comes for a while.
func TestTargetGetsWhatIsThere(t *testing.T) {
	const size, first = 3_000_000, 700_000
	content := bytesOf(size)
	var arrived atomic.Int64
	isOver := make(chan struct{})
	from := webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet {
			return false
		}
		w.Header().Set("Content-Length", "3000000")
		_, _ = io.WriteString(w, content[:first])
		_ = http.NewResponseController(w).Flush()
		select {
		case <-isOver:
		case <-r.Context().Done():
			return true
		}
		_, _ = io.WriteString(w, content[first:])
		return true
	})
	from.write("film", content)
	to := webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPut {
			r.Body = struct {
				io.Reader
				io.Closer
			}{io.TeeReader(r.Body, counts{io.Discard, &arrived}), r.Body}
		}
		return false
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		copyTo(t, New(runtime), from.at("film"), to.at("film"))
	}()
	defer func() { t.Logf("%d bytes have arrived", arrived.Load()) }()
	eventually(t, "all that has come goes on to the target", func() bool { return arrived.Load() >= first-largePart-8<<10 }) // the rest is a part that is not full yet
	close(isOver)
	<-done
	to.wantFile(t, "film", content)
}
