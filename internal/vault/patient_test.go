package vault

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// opening is a vault that opens after some looks, and counts what is asked of it before.
type opening struct {
	Source
	after   int64
	looks   atomic.Int64
	tooSoon atomic.Int64
}

func (o *opening) IsOpen(context.Context) bool { return o.looks.Add(1) > o.after }

func (o *opening) Get(context.Context, string) ([]byte, error) {
	if o.looks.Load() <= o.after {
		o.tooSoon.Add(1)
	}
	return nil, ErrNotFound
}

func (o *opening) Put(context.Context, string, []byte) error { return nil }

func TestPatient(t *testing.T) {
	defer func(d time.Duration) { lookAgain = d }(lookAgain)
	lookAgain = time.Millisecond

	o := &opening{after: 5}
	p := Patient(o, time.Minute)
	for range 3 {
		if _, err := p.Get(t.Context(), "key"); err != ErrNotFound {
			t.Errorf("got %v", err)
		}
	}
	if looks, tooSoon := o.looks.Load(), o.tooSoon.Load(); looks != 6 || tooSoon != 0 {
		t.Errorf("%d looks, and %d questions before it was open", looks, tooSoon)
	}
	if _, ok := p.(Looker); !ok {
		t.Error("nobody can look at it any more")
	}

	// A user who signs in without a password is asked in the end.
	o = &opening{after: 1 << 40}
	p = Patient(o, 20*time.Millisecond)
	if _, err := p.Get(t.Context(), "key"); err != ErrNotFound || o.tooSoon.Load() != 1 {
		t.Errorf("got %v, %d questions", err, o.tooSoon.Load())
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	begin := time.Now()
	_ = Patient(&opening{after: 1 << 40}, time.Minute).Put(ctx, "key", nil)
	if took := time.Since(begin); took > 10*time.Second {
		t.Errorf("an engine that ends waited for %v", took)
	}

	if s := Patient(File{}, time.Minute); s != (File{}) {
		t.Errorf("a source that is always open became %T", s)
	}
}
