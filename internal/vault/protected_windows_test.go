package vault

import (
	"bytes"
	"testing"
)

// The data protection of Windows keeps nothing by itself, so this can use the one of whoever runs the tests.
func TestVaultOfWindows(t *testing.T) {
	folder := t.TempDir()
	p, ok := System(folder).(protected)
	if !ok || p.Kind() != "windows" {
		t.Fatalf("the vault is %#v", System(folder))
	}
	testSource(t, p, "key", "key2")
	testFilesOfVault(t, p)
}

// Every byte that somebody changes in the file is found out, or does not matter. What comes back is never another key.
func TestDamagedDataProtection(t *testing.T) {
	text := bytes.Repeat([]byte("ab"), keySize)
	sealed, err := dataProtection{}.protect(text)
	if err != nil {
		t.Fatal(err)
	}
	for i := range sealed {
		bad := bytes.Clone(sealed)
		bad[i] ^= 1
		if got, err := (dataProtection{}).unprotect(bad); err == nil && !bytes.Equal(got, text) {
			t.Errorf("with another byte %d: %q", i, got)
		}
	}
	for _, bad := range [][]byte{nil, []byte("not a key"), sealed[:len(sealed)-1], sealed[:20]} {
		if got, err := (dataProtection{}).unprotect(bad); err != errDamaged || got != nil {
			t.Errorf("%d bytes: %q, %v", len(bad), got, err)
		}
	}
}
