package vault

import (
	"context"
	"errors"
	"testing"
	"time"
)

// The system can show its question for minutes, and nothing can take it back.
func TestInTurnGivesUpButDoesNotAskTwice(t *testing.T) {
	answered := make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	_, err := inTurn(ctx, func() ([]byte, error) { <-answered; return nil, nil })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, want the end of the time", err)
	}

	asked := false
	ctx, cancel = context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := inTurn(ctx, func() ([]byte, error) { asked = true; return nil, nil }); !errors.Is(err, context.DeadlineExceeded) || asked {
		t.Fatalf("a second question while the first is open: asked %v, %v", asked, err)
	}

	close(answered)
	text, err := inTurn(newContext(t), func() ([]byte, error) { return []byte("text"), nil })
	if err != nil || string(text) != "text" {
		t.Errorf("after the answer: %q, %v", text, err)
	}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := inTurn(ended, func() ([]byte, error) { asked = true; return nil, nil }); !errors.Is(err, context.Canceled) || asked {
		t.Errorf("with a context that has ended: asked %v, %v", asked, err)
	}
}
