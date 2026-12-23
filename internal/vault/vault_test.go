package vault

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// limit is far more than any test needs.
const limit = 30 * time.Second

func newContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	t.Cleanup(cancel)
	return ctx
}

func newKey(first byte) []byte {
	key := bytes.Repeat([]byte{0xa5}, keySize)
	key[0], key[keySize-1] = first, 0 // a zero must survive everywhere
	return key
}

func wantKey(t *testing.T, s Source, name string, want []byte) {
	t.Helper()
	got, err := s.Get(newContext(t), name)
	if err != nil {
		t.Fatalf("Get(%s): %v", name, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("Get(%s) = %x, want %x", name, got, want)
	}
}

func wantError(t *testing.T, s Source, name string, want error) {
	t.Helper()
	if key, err := s.Get(newContext(t), name); !errors.Is(err, want) || key != nil {
		t.Fatalf("Get(%s) = %d bytes, %v; want the error %v", name, len(key), err, want)
	}
}

// testSource checks what every Source promises. Nothing may be stored under the two names.
func testSource(t *testing.T, s Source, name, other string) {
	t.Helper()
	wantError(t, s, name, ErrNotFound)
	if err := s.Delete(newContext(t), name); !errors.Is(err, ErrNotFound) {
		t.Errorf("Delete without a key: %v, want ErrNotFound", err)
	}
	if err := s.Put(newContext(t), name, []byte("short")); err == nil {
		t.Error("Put took a key with 5 bytes")
	}
	wantError(t, s, name, ErrNotFound)

	if err := s.Put(newContext(t), name, newKey(1)); err != nil {
		t.Fatalf("Put: %v", err)
	}
	wantKey(t, s, name, newKey(1))
	wantError(t, s, other, ErrNotFound)

	err := s.Put(newContext(t), name, newKey(2))
	if err == nil || !strings.Contains(err.Error(), "not replaced") {
		t.Errorf("Put over another key: %v, want an error that says so", err)
	}
	wantKey(t, s, name, newKey(1))

	if err := s.Put(newContext(t), other, newKey(3)); err != nil {
		t.Fatalf("Put of a second key: %v", err)
	}
	if err := s.Delete(newContext(t), name); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	wantError(t, s, name, ErrNotFound)
	wantKey(t, s, other, newKey(3))
	if err := s.Delete(newContext(t), other); err != nil {
		t.Fatalf("Delete of the second key: %v", err)
	}
}

func TestDecode(t *testing.T) {
	text, err := encode(newKey(7))
	if err != nil {
		t.Fatal(err)
	}
	for _, copied := range []string{string(text), string(text) + "\n", " " + strings.ToUpper(string(text)) + "\r\n"} {
		if key, err := decode([]byte(copied)); err != nil || !bytes.Equal(key, newKey(7)) {
			t.Errorf("decode(%q) = %x, %v", copied, key, err)
		}
	}
	const wrong = "correct horse battery staple"
	for _, bad := range []string{"", "\n", wrong, string(text[2:]), string(text) + "00", string(text[:62]) + "zz"} {
		key, err := decode([]byte(bad))
		if err == nil || key != nil {
			t.Errorf("decode(%q) = %x, %v; want an error", bad, key, err)
		} else if strings.Contains(err.Error(), "zz") || strings.Contains(err.Error(), wrong) {
			t.Errorf("the error repeats the text: %v", err)
		}
	}
}
