package rcl

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/pace"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/fs/object"
	"github.com/rclone/rclone/fs/operations"
)

// inBubble returns a Runtime without rclone, for a call with a clock of the test.
func inBubble(l limits) (r *Runtime, c *call) {
	r = &Runtime{pacer: pace.New(), limits: l}
	r.running, r.stop = context.WithCancelCause(context.Background())
	b := &backend{fs: nil, generation: &generation{}, opening: &opening{}, calls: map[*call]bool{}, unused: time.NewTimer(time.Hour)}
	c = &call{backend: b, since: time.Now(), limit: l.transfer}
	b.calls[c] = true
	r.work.Add(1)
	return r, c
}

// Whoever waits for a limit is not a server that says nothing. But a server that says nothing in between is noticed as before.
func TestLimitIsNoSilence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, c := inBubble(limits{call: 30 * time.Second, transfer: 10 * time.Minute})
		r.pacer.Set(0, 10_000)
		ctx, cancel := withIdleLimit(context.Background(), r.limits.transfer)
		defer cancel()
		began := time.Now()
		err := r.run(ctx, []*call{c}, func(ctx context.Context) error {
			n, err := io.Copy(io.Discard, Comes(ctx, io.NopCloser(io.LimitReader(endless{}, 30_000_000)))) // 50 minutes, all from one answer
			if n != 30_000_000 && err == nil {
				err = errors.New("not all has come")
			}
			return err
		})
		if took := time.Since(began); err != nil || took < 45*time.Minute {
			t.Errorf("it took %v, %v", took, err)
		}
		r, c = inBubble(limits{call: 30 * time.Second, transfer: 10 * time.Minute})
		r.pacer.Set(0, 10_000)
		ctx, cancel = withIdleLimit(context.Background(), r.limits.transfer)
		defer cancel()
		began = time.Now()
		err = r.run(ctx, []*call{c}, func(ctx context.Context) error {
			silent := io.MultiReader(io.LimitReader(endless{}, 600_000), until{ctx}) // a minute, and then nothing
			_, err := io.Copy(io.Discard, Comes(ctx, io.NopCloser(silent)))
			return err
		})
		if took := time.Since(began); !errors.Is(err, errNoProgress) || took < 10*time.Minute || took > 12*time.Minute {
			t.Errorf("a server that says nothing any more: after %v, %v", took, err)
		}
	})
}

// rclone opens a file again after an error. The end of a call is none.
func TestEndOfACallIsNoBrokenConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := pace.New()
		p.Set(0, 10_000)
		why := errors.New("paused")
		ctx, pause := context.WithCancelCause(pace.WithFlow(t.Context(), p.Flow(pace.Who{})))
		o := &counting{MemoryObject: object.NewMemoryObject("film", time.Now(), nil)}
		in, err := operations.Open(ctx, Paced(o))
		if err != nil {
			t.Fatal(err)
		}
		time.AfterFunc(time.Minute, func() { pause(why) })
		if n, err := io.Copy(io.Discard, io.LimitReader(in, 10_000_000)); !errors.Is(err, why) || n < 500_000 {
			t.Errorf("%d bytes, %v", n, err)
		}
		if _ = in.Close(); o.opened != 1 || o.closed != 1 {
			t.Errorf("it was opened %d times and closed %d times", o.opened, o.closed)
		}
	})
}

// counting is a file at a server without an end.
type counting struct {
	*object.MemoryObject // no fs.Object, because that is what a lens has
	opened, closed       int
}

func (c *counting) Open(context.Context, ...fs.OpenOption) (io.ReadCloser, error) {
	c.opened++
	return struct {
		io.Reader
		io.Closer
	}{endless{}, c}, nil
}

func (c *counting) Close() error { c.closed++; return nil }

func (c *counting) Fs() fs.Info { return away{c.MemoryObject.Fs()} } // that of an object in memory is on this computer

type away struct{ fs.Info }

func (away) Features() *fs.Features { return &fs.Features{} }

type endless struct{}

func (endless) Read(p []byte) (int, error) { return len(p), nil }

type until struct{ ctx context.Context }

func (u until) Read([]byte) (int, error) { <-u.ctx.Done(); return 0, u.ctx.Err() }

// OneDrive gets a file in parts, each of which rclone collects before it sends it. They count when they are sent, and only once.
func TestPartsOfAServiceKeepTheLimit(t *testing.T) {
	const size = 12_000_000
	r, s := testRuntime(t, nil)
	var came, asked atomic.Int64
	serveAll(t, func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		item := map[string]any{"id": "drive1!2", "name": "film", "size": size, "file": map[string]any{}, "parentReference": map[string]any{"driveId": "drive1", "id": "root1"}, "value": []any{}}
		switch {
		case strings.HasSuffix(r.URL.Path, "/createUploadSession"):
			item = map[string]any{"uploadUrl": "https://sn3302.up.1drv.com/up/1"}
		case strings.HasPrefix(r.URL.Path, "/up/"):
			if came.Add(n) < size {
				answerJSON(w, http.StatusAccepted, `{}`)
				return
			}
		default:
			asked.Add(n)
		}
		text, _ := json.Marshal(item)
		answerJSON(w, http.StatusOK, string(text))
	})
	options := oneDrive(youngToken)
	maps.Copy(options, map[string]string{"chunk_size": "5Mi"})
	id := s.add("c_1", "onedrive", options)
	r.pacer.Set(1<<30, 1<<30)
	if err := r.Use(t.Context(), []string{id}, func(ctx context.Context, b []*Backend) error {
		ctx, sending := b[0].Sending(ctx, false)
		if sending.Leaves != nil {
			t.Error("nobody sees the requests of OneDrive")
		}
		if _, err := b[0].Fs.Put(ctx, io.LimitReader(endless{}, size), object.NewStaticObjectInfo("film", time.Now(), size, true, nil, nil)); err != nil {
			return err
		}
		return sending.Done(size)
	}); err != nil {
		t.Fatal(err)
	}
	if up := r.pacer.Passed(pace.Up); came.Load() != size || up != size {
		t.Errorf("%d bytes have come, %d have kept the limit, and %d were questions", came.Load(), up, asked.Load())
	}
}

// The library for Koofr does not say for which upload a request is. The limit of a transfer holds there all the same, and that for everything only once.
func TestLimitOfATransferToKoofr(t *testing.T) {
	const size = 1_000_000
	r, s := testRuntime(t, nil)
	var came atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n, _ := io.Copy(io.Discard, r.Body); strings.HasSuffix(r.URL.Path, "/files/put") {
			came.Add(n)
			answerJSON(w, http.StatusOK, `{"name":"film","type":"file","size":1000000}`)
			return
		}
		answerJSON(w, http.StatusOK, `{"mounts":[{"id":"m1","isPrimary":true}],"files":[],"name":"","type":"dir"}`)
	}))
	t.Cleanup(server.Close)
	id := s.add("c_1", "koofr", map[string]string{"provider": "other", "endpoint": server.URL, "user": "me", "password": obscure.MustObscure("x")})
	own := pace.New()
	own.Set(1<<30, 1<<30)
	r.pacer.Set(1<<30, 1<<30)
	if err := r.Use(pace.With(t.Context(), pace.Who{Own: own}), []string{id}, func(ctx context.Context, b []*Backend) error {
		ctx, sending := b[0].Sending(ctx, false)
		in := io.NopCloser(io.LimitReader(endless{}, size))
		if sending.Leaves != nil {
			in = sending.Leaves(in)
		}
		if _, err := b[0].Fs.Put(ctx, in, object.NewStaticObjectInfo("film", time.Now(), size, true, nil, nil)); err != nil {
			return err
		}
		return sending.Done(size)
	}); err != nil {
		t.Fatal(err)
	}
	if all, mine := r.pacer.Passed(pace.Up), own.Passed(pace.Up); came.Load() < size || mine != size || all < size || all > came.Load() {
		t.Errorf("%d bytes have come, %d have kept the limit of the transfer, and %d that for everything", came.Load(), mine, all)
	}
}

// If a backend sends content where nobody looks, the limit holds all the same, and from the next file on it holds while the file is read.
func TestHiddenRequests(t *testing.T) {
	r, s := testRuntime(t, nil)
	id := s.add("c_1", "webdav", map[string]string{"url": "http://127.0.0.1:1", "vendor": "other"})
	r.pacer.Set(1<<30, 1<<30)
	_ = r.Use(t.Context(), []string{id}, func(ctx context.Context, b []*Backend) error {
		_, first := b[0].Sending(ctx, false)
		if first.Leaves != nil || first.Done(1_000_000) != nil || r.pacer.Passed(pace.Up) != 1_000_000 {
			t.Errorf("%d bytes have kept the limit", r.pacer.Passed(pace.Up))
		}
		ctx, next := b[0].Sending(ctx, false)
		if next.Leaves == nil {
			t.Error("the next file does not wait")
			return nil
		}
		if _, err := io.Copy(io.Discard, next.Leaves(io.NopCloser(io.LimitReader(endless{}, 500_000)))); err != nil || next.Done(500_000) != nil || r.pacer.Passed(pace.Up) != 1_500_000 {
			t.Errorf("%d bytes have kept the limit, %v", r.pacer.Passed(pace.Up), err)
		}
		if ctx.Value(countedKey{}) == nil {
			t.Error("its requests would count again")
		}
		return nil
	})
}

// Not every upload of which nobody has seen the content is hidden: some services have the content already, and a small file can look like a question. If
// one of them changed how all others count, the limit would not hold for what a service gets in parts, or at once.
func TestWhatIsNotHidden(t *testing.T) {
	const large = 1_000_000
	for _, test := range []struct {
		provider        string
		size            int64
		waits, isHidden bool
	}{{"jottacloud", large, false, false}, {"mailru", large, false, false}, {"kdrive", 20_000, true, false}, {"kdrive", large, true, true}} {
		r := &Runtime{pacer: pace.New()}
		r.pacer.Set(1<<30, 1<<30)
		b := &Backend{opening: &opening{}}
		r.paceRequests(b.opening, test.provider, nowhere{})
		b.opening.sending.isHidden.Store(false) // as with a client that was found
		ctx, sending := b.Sending(r.withFlow(t.Context()), false)
		if err := sending.Done(test.size); err != nil {
			t.Fatal(err)
		}
		if waited := r.pacer.Passed(pace.Up); waited != 0 != test.waits || test.waits && waited != test.size {
			t.Errorf("%s with %d bytes: %d have kept the limit", test.provider, test.size, waited)
		}
		if _, next := b.Sending(ctx, false); (next.Leaves != nil) != test.isHidden {
			t.Errorf("%s with %d bytes: the next file counts while it is read: %v", test.provider, test.size, next.Leaves != nil)
		}
	}
}

// nowhere is a server that nobody has.
type nowhere struct{ fs.Fs }

func (nowhere) Features() *fs.Features { return &fs.Features{} }

// The end of a new object is read only after the last look at its name. Then it goes, and does not wait for its turn: somebody else could get the
// name meanwhile. An object store other than S3 gets what is read at once, see Sending.
func TestNothingWaitsAfterTheLastLook(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &Runtime{pacer: pace.New()}
		r.pacer.Set(10_000, 0)
		for range 3 { // others, with more than there is room for
			go func() { _ = r.pacer.Flow(pace.Who{IsAwaited: true}).Take(t.Context(), pace.Up, 1<<30, nil) }()
		}
		const size = 20_000
		var looked, left time.Time
		body := &looksLast{left: size, look: func() { looked = time.Now() }}
		send := roundTrip(func(req *http.Request) (*http.Response, error) {
			n, err := io.Copy(io.Discard, io.LimitReader(req.Body, req.ContentLength))
			left = time.Now()
			if n != size {
				t.Errorf("%d bytes were sent", n)
			}
			_ = req.Body.Close()
			return nil, err
		})
		req, _ := http.NewRequestWithContext(r.withFlow(t.Context()), http.MethodPut, "https://store.example/new", body)
		req.ContentLength = size
		began := time.Now()
		var sent atomic.Int64
		if _, err := (&pacedRequests{next: send, r: r, sent: &sent}).RoundTrip(req); err != nil || sent.Load() != size {
			t.Errorf("%d bytes, %v", sent.Load(), err)
		}
		if took := left.Sub(began); took < 2*time.Second {
			t.Errorf("20 kB took %v with 10 kB/s", took)
		}
		if waited := left.Sub(looked); waited > 0 {
			t.Errorf("the last bytes went %v after the look", waited)
		}
	})
}

// looksLast runs look before it gives its last bytes.
type looksLast struct {
	left int
	look func()
}

func (l *looksLast) Read(p []byte) (int, error) {
	if l.left == 0 {
		return 0, io.EOF
	}
	n := min(len(p), l.left)
	if l.left -= n; l.left == 0 {
		l.look()
	}
	return n, nil
}

func TestStoresOtherThanS3CountWhileTheyRead(t *testing.T) {
	b := &Backend{opening: &opening{}}
	b.opening.sending.goesOut.Store(true)
	for _, isLast := range []bool{true, false} {
		ctx, sending := b.Sending(t.Context(), isLast)
		if (sending.Leaves != nil) != isLast || (ctx.Value(countedKey{}) != nil) != isLast {
			t.Errorf("with isLast %v: %+v", isLast, sending)
		}
	}
}

// Go sends a request once more if the server has closed the connection right before, and a server can answer before it has got all of a request.
// What goes over the line keeps the limit each time, and nobody waits with what nobody needs any more.
func TestBodyThatGoesTwiceOrNotToTheEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const size = 100_000
		var sent atomic.Int64
		r := &Runtime{pacer: pace.New()}
		r.pacer.Set(size/2, 0)
		send := func(next roundTrip) (took time.Duration) {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, "https://x.example/film", strings.NewReader(strings.Repeat("x", size)))
			if err != nil {
				t.Fatal(err)
			}
			began := time.Now()
			if _, err := (&pacedRequests{next: next, r: r, sent: &sent}).RoundTrip(req); err != nil {
				t.Error(err)
			}
			return time.Since(began)
		}
		took := send(func(req *http.Request) (*http.Response, error) {
			again, err := req.GetBody()
			for _, body := range []io.ReadCloser{req.Body, again} {
				n, readErr := io.Copy(io.Discard, body)
				if err = errors.Join(err, readErr, body.Close()); n != size {
					t.Errorf("%d bytes were sent", n)
				}
			}
			return nil, err
		})
		if took < 3*time.Second || sent.Load() != 2*size || r.pacer.Passed(pace.Up) != 2*size {
			t.Errorf("twice %d bytes took %v, %d were sent and %d have kept the limit", size, took, sent.Load(), r.pacer.Passed(pace.Up))
		}
		took = send(func(req *http.Request) (*http.Response, error) {
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				_, _ = io.Copy(io.Discard, req.Body)
			}()
			time.Sleep(time.Second)
			synctest.Wait()
			err := req.Body.Close()
			<-ended
			return nil, err
		})
		if took != time.Second {
			t.Errorf("a request that nobody needed after a second has ended after %v", took)
		}
	})
}

func TestQuestions(t *testing.T) {
	for _, one := range []struct {
		method, kind string
		length       int64
		want         bool
	}{
		{"PROPFIND", "", 300, true}, {"POST", "application/json", 200, true}, {"POST", "application/xml", 900, true}, {"POST", "application/x-www-form-urlencoded", 80, true},
		{"PATCH", "application/json; charset=UTF-8", 80, true},
		{"PUT", "application/json", 200, false}, // a small file with that name
		{"POST", "application/octet-stream", 200, false}, {"POST", "application/json", 1 << 20, false}, {"POST", "multipart/related; boundary=x", -1, false},
	} {
		req, _ := http.NewRequest(one.method, "https://x.example/", http.NoBody)
		req.Header.Set("Content-Type", one.kind)
		if req.ContentLength = one.length; isQuestion(req) != one.want {
			t.Errorf("%s %q with %d bytes: %v", one.method, one.kind, one.length, !one.want)
		}
	}
}
