package nfs3test

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"testing/synctest"
	"time"
)

func TestSendStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		conn, peer := net.Pipe()
		defer peer.Close()
		c := New(conn)
		defer c.Close()
		send := func() (context.CancelFunc, <-chan error) {
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() {
				_, err := c.Send(ctx, c.Record(NFS, 3, 0, nil, nil))
				done <- err
			}()
			synctest.Wait()
			return cancel, done
		}
		stop := func(cancel context.CancelFunc, done <-chan error) {
			t.Helper()
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Errorf("got %v, want cancellation", err)
				}
			case <-time.After(time.Second):
				t.Fatal("Send did not stop")
			}
		}
		// The peer reads nothing. Give up first on the wait for the writer, then on the write itself.
		cancel, first := send()
		stop(send())
		stop(cancel, first)

		// The client can still write. This time the peer reads the record but never answers.
		cancel, last := send()
		if _, err := c.Send(t.Context(), c.Last()); err == nil {
			t.Error("another call took the place of a pending call")
		}
		if _, err := readRecord(peer); err != nil {
			t.Fatal(err)
		}
		stop(cancel, last)
		c.mu.Lock()
		if len(c.waiting) != 0 {
			t.Errorf("%d calls left after cancellation", len(c.waiting))
		}
		c.mu.Unlock()
		peer.Close()
		<-c.Gone()
		if _, err := c.Send(t.Context(), c.Record(NFS, 3, 0, nil, nil)); err == nil {
			t.Fatal("sent over a closed connection")
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if len(c.waiting) != 0 {
			t.Errorf("%d abandoned calls", len(c.waiting))
		}
	})
}

func TestSendStopsInTheMiddleOfARecord(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		conn, peer := net.Pipe()
		defer peer.Close()
		c := New(conn)
		defer c.Close()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		go func() {
			var mark [4]byte
			if _, err := io.ReadFull(peer, mark[:]); err != nil {
				t.Error(err)
			}
		}()
		if _, err := c.Send(ctx, c.Record(NFS, 3, 0, nil, nil)); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("got %v, want the deadline", err)
		}
		select {
		case <-c.Gone():
		case <-time.After(time.Second):
			t.Error("a partial record still holds the connection")
		}
	})
}

func TestInvalidReplyStatus(t *testing.T) {
	var answer values
	answer.add(uint32(1), uint32(1), uint32(2), uint32(0), uint32(0), uint32(0))
	if _, err := Results(answer); err == nil {
		t.Error("accepted a reply with status 2")
	}
}
