package rcl

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type sharedTestConn struct {
	answersSoFar func() uint32
	probes       atomic.Int32
	cuts         atomic.Int32
	release      chan struct{}
}

func (c *sharedTestConn) answers() uint32 { return c.answersSoFar() }
func (c *sharedTestConn) cut()            { c.cuts.Add(1) }
func (c *sharedTestConn) probe() {
	c.probes.Add(1)
	<-c.release
}

// The file is closed after the timer fires but before the last count is available.
func TestSharedSFTPLateTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		counting, resume := make(chan struct{}), make(chan struct{})
		c := &sharedTestConn{release: make(chan struct{})}
		defer close(c.release)
		counted := 0
		c.answersSoFar = func() uint32 {
			if counted++; counted == 1+int(silentTogether/looksTogether) {
				close(counting)
				<-resume
			}
			return 0
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := cutIfSilent(ctx, c)
		cancel()
		<-counting
		done()
		close(resume)
		synctest.Wait()
		if c.cuts.Load() != 0 {
			t.Error("a closed file cut the connection of another reader")
		}
	})
}

// Getwd stalls but other requests keep getting answers. Even a second reader needs no second probe.
func TestSharedSFTPSingleProbe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var replies atomic.Uint32
		c := &sharedTestConn{answersSoFar: replies.Load, release: make(chan struct{})}
		defer close(c.release)
		ctx, cancel := context.WithCancel(t.Context())
		done := cutIfSilent(ctx, c)
		cancel()
		synctest.Wait()
		for range 3 {
			replies.Add(1)
			time.Sleep(silentTogether)
			synctest.Wait()
		}
		done()
		defer cutIfSilent(ctx, c)()
		synctest.Wait()
		if got := c.probes.Load(); got != 1 || c.cuts.Load() != 0 {
			t.Fatalf("while others got answers: %d probes, %d cuts", got, c.cuts.Load())
		}
		replies.Add(1)
		c.release <- struct{}{}
		synctest.Wait()
		time.Sleep(silentTogether)
		synctest.Wait()
		if got := c.probes.Load(); got != 2 {
			t.Errorf("after the first probe returned: %d probes, want 2", got)
		}
		time.Sleep(silentTogether)
		synctest.Wait()
		if got := c.cuts.Load(); got != 1 {
			t.Errorf("after the server stopped answering: %d cuts, want 1", got)
		}
	})
}

// An answer that was on its way comes right after the end of the file. The silence begins with it, and not only when the first one was over:
// whoever wants the connection meanwhile waits 30 seconds for it.
func TestSharedSFTPLateAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var replies atomic.Uint32
		c := &sharedTestConn{answersSoFar: replies.Load, release: make(chan struct{})}
		defer close(c.release)
		ctx, cancel := context.WithCancel(t.Context())
		defer cutIfSilent(ctx, c)()
		cancel()
		synctest.Wait()
		time.Sleep(time.Millisecond)
		replies.Add(1)
		time.Sleep(silentTogether - 2*time.Millisecond)
		synctest.Wait()
		if c.cuts.Load() != 0 {
			t.Error("the connection was cut before the server was silent for long enough")
		}
		time.Sleep(looksTogether + 2*time.Millisecond)
		synctest.Wait()
		if c.cuts.Load() != 1 {
			t.Error("the connection is still there, although the server has been silent for long enough")
		}
	})
}
