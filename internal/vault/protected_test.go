package vault

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeProtection turns every byte around, and can be a system that has no keys now, or other ones.
type fakeProtection struct {
	turn  byte
	err   error
	after func() // runs in protect
}

const madeByFake = "fake:"

func (f *fakeProtection) protect(text []byte) ([]byte, error) {
	if f.err != nil {
		return nil, f.err
	}
	if f.after != nil {
		f.after()
	}
	sealed := append([]byte(madeByFake), f.turn)
	for _, b := range text {
		sealed = append(sealed, b^f.turn)
	}
	return sealed, nil
}

func (f *fakeProtection) unprotect(sealed []byte) ([]byte, error) {
	rest, ok := bytes.CutPrefix(sealed, []byte(madeByFake))
	switch {
	case !ok || len(rest) == 0:
		return nil, errDamaged
	case f.err != nil:
		return nil, f.err
	case rest[0] != f.turn:
		return nil, errors.New("wrong state")
	}
	text := bytes.Clone(rest[1:])
	for i := range text {
		text[i] ^= f.turn
	}
	return text, nil
}

func TestProtected(t *testing.T) {
	p := protected{folder: t.TempDir(), system: &fakeProtection{turn: 0x55}}
	testSource(t, p, "key", "key2")
	testFilesOfVault(t, p)
}

// testFilesOfVault checks what the vault of Windows promises about its files.
func testFilesOfVault(t *testing.T, p protected) {
	t.Helper()
	if err := p.Put(newContext(t), "abc", newKey(1)); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(p.folder, "connections.abc.key")
	content, err := os.ReadFile(path)
	if err != nil || p.Path("abc") != path {
		t.Fatalf("the key is at %s: %v", p.Path("abc"), err)
	}
	if text, _ := encode(newKey(1)); bytes.Contains(content, text) || bytes.Contains(content, newKey(1)) {
		t.Error("whoever reads the file has the key")
	}

	// A file that is there is never replaced, whatever is in it: also one that somebody has damaged.
	for name, bad := range map[string][]byte{"empty": nil, "text": []byte("not a key"), "cut": content[:len(content)/2], "too long": bytes.Repeat([]byte("a"), 1<<20)} {
		if err := os.WriteFile(path, bad, 0o600); err != nil {
			t.Fatal(err)
		}
		if key, err := p.Get(newContext(t), "abc"); err == nil || key != nil || errors.Is(err, ErrNotFound) || errors.Is(err, ErrLost) || !strings.Contains(err.Error(), path) {
			t.Errorf("%s: Get = %d bytes, %v; want an error with the path", name, len(key), err)
		}
		if err := p.Put(newContext(t), "abc", newKey(2)); err == nil || !strings.Contains(err.Error(), "not replaced") {
			t.Errorf("%s: Put: %v", name, err)
		}
		if now, err := os.ReadFile(path); err != nil || !bytes.Equal(now, bad) {
			t.Errorf("%s: the file was changed: %v", name, err)
		}
	}
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	wantKey(t, p, "abc", newKey(1))

	// The folder can be moved with everything in it.
	moved := protected{folder: filepath.Join(t.TempDir(), "moved"), system: p.system}
	if err := os.CopyFS(moved.folder, os.DirFS(p.folder)); err != nil {
		t.Fatal(err)
	}
	wantKey(t, moved, "abc", newKey(1))

	// Names come from the first line of the store, and that can be damaged.
	for _, name := range []string{"", ".", "..", "../abc", `..\abc`, "abc:stream", "a.b", "ABC", "abc ", "a/b", "é", "a\x00"} {
		wantError(t, p, name, ErrNotFound)
		if err := p.Put(newContext(t), name, newKey(3)); err == nil {
			t.Errorf("Put(%q) has worked", name)
		}
		if err := p.Delete(newContext(t), name); !errors.Is(err, ErrNotFound) {
			t.Errorf("Delete(%q): %v", name, err)
		}
	}
	if entries, err := os.ReadDir(p.folder); err != nil || len(entries) != 1 {
		t.Errorf("the folder has %v, %v", entries, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	wantError(t, p, "abc", ErrNotFound)
}

// The system has one answer for a sign-in without a password and for keys that are gone. Only the first one ends by itself.
func TestProtectedKeysThatAreLockedOrLost(t *testing.T) {
	system := &fakeProtection{turn: 1}
	p := protected{folder: t.TempDir(), system: system}
	if err := p.Put(newContext(t), "abc", newKey(1)); err != nil {
		t.Fatal(err)
	}
	system.err = errors.New("no password")
	wantError(t, p, "abc", ErrLocked)
	if err := p.Put(newContext(t), "def", newKey(2)); !errors.Is(err, ErrLocked) {
		t.Errorf("Put: %v", err)
	}
	if entries, _ := os.ReadDir(p.folder); len(entries) != 1 {
		t.Errorf("a key that could not be stored has left something: %v", entries)
	}
	system.err, system.turn = nil, 2
	wantError(t, p, "abc", ErrLost)
	if err := p.Put(newContext(t), "abc", newKey(2)); err == nil {
		t.Error("the lost key was replaced")
	}
	system.turn = 1 // the old password is back
	wantKey(t, p, "abc", newKey(1))
}

// Somebody else makes the file between the look and the write.
func TestProtectedReplacesNothing(t *testing.T) {
	system := &fakeProtection{turn: 1}
	p := protected{folder: t.TempDir(), system: system}
	system.after = func() { _ = os.WriteFile(p.Path("abc"), []byte("theirs"), 0o600) }
	if err := p.Put(newContext(t), "abc", newKey(1)); err == nil || !strings.Contains(err.Error(), "not replaced") {
		t.Errorf("Put: %v", err)
	}
	if now, err := os.ReadFile(p.Path("abc")); err != nil || string(now) != "theirs" {
		t.Errorf("the file has %q, %v", now, err)
	}
}

// The disk says at the end that it has not kept the file.
func TestProtectedOnABadDisk(t *testing.T) {
	old := syncFolder
	defer func() { syncFolder = old }()
	syncFolder = func(string) error { return errors.New("no room") }
	p := protected{folder: t.TempDir(), system: &fakeProtection{turn: 1}}
	if err := p.Put(newContext(t), "abc", newKey(1)); err == nil || !strings.Contains(err.Error(), "no room") {
		t.Errorf("Put: %v", err)
	}
	wantError(t, p, "abc", ErrNotFound)
}

// In a domain, the system can ask another computer for the keys of the user, and wait for it.
func TestProtectedDoesNotWaitForEver(t *testing.T) {
	system := &fakeProtection{turn: 1}
	p := protected{folder: t.TempDir(), system: system}
	answer := make(chan struct{})
	system.after = func() { <-answer }
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := p.Put(ctx, "abc", newKey(1)); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Put: %v", err)
	}
	close(answer)
	wantKey(t, p, "abc", newKey(1)) // which waits for its turn
}
