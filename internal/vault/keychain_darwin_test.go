package vault

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// This test uses the real keychain of the user, under a random name, so it only runs on
// request. CI does that.
func TestKeychain(t *testing.T) {
	if os.Getenv("FILEBRIDGE_TEST_KEYCHAIN") != "1" {
		t.Skip("FILEBRIDGE_TEST_KEYCHAIN=1 is not set")
	}
	if kind := System().Kind(); kind != "keychain" {
		t.Errorf("the kind is %q", kind)
	}
	k := keychain{service: "filebridge-test-" + strings.ToLower(rand.Text())}
	t.Cleanup(func() {
		for _, name := range []string{"key", "ключ", "damaged"} {
			if err := k.remove(name); err != nil && !errors.Is(err, ErrNotFound) {
				t.Errorf("an entry of the test is still in the keychain: %s, %s: %v", k.service, name, err)
			}
		}
	})
	testSource(t, k, "key", "ключ")

	// An entry with something else in it is there, so it is not missing.
	if err := k.add("damaged", []byte("not a key")); err != nil {
		t.Fatal(err)
	}
	if key, err := k.Get(newContext(t), "damaged"); err == nil || key != nil || errors.Is(err, ErrNotFound) {
		t.Errorf("Get of a damaged entry = %d bytes, %v; want another error than ErrNotFound", len(key), err)
	}
}

func TestStatusError(t *testing.T) {
	for status, want := range map[int32]error{
		0:      nil,
		-128:   ErrLocked, // the user has pressed Cancel
		-25293: ErrLocked, // the password was wrong
		-25308: ErrLocked, // nobody can be asked
		-25315: ErrLocked,
		-25300: ErrNotFound,
		-25291: ErrUnavailable,
		-25294: ErrUnavailable,
		-25307: ErrUnavailable,
	} {
		if err := statusError(status, "name"); err != want {
			t.Errorf("status %d: %v, want %v", status, err, want)
		}
	}
	for status, want := range map[int32]string{-25299: "not replaced", -34018: "security error -34018"} {
		if err := statusError(status, "name"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("status %d: %v, want an error with %q", status, err, want)
		}
	}
}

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
