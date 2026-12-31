package store

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// An older engine does not know what a vault is, and would lose what is kept of it. The backup copy has nothing with which somebody could try passphrases
// of a vault whose connection is gone.
func TestVaultsInTheStore(t *testing.T) {
	s := newStore(t)
	begins := func(what, path string, version int) {
		t.Helper()
		if line, _, _ := strings.Cut(string(load(t, path)), "\n"); !strings.HasPrefix(line, fmt.Sprintf(`{"format":"filebridge-store","version":%d,`, version)) {
			t.Errorf("%s: want version %d, got %s", what, version, line)
		}
	}
	must(t, s.Add(Connection{ID: "c_1", Label: "NAS", Type: "sftp", Options: map[string]string{"host": "nas"}, Certificates: []Certificate{{Address: "nas:443", Content: []byte{1}}}}))
	kept := Vault{Mark: "one", Config: []byte("config"), Key: []byte("key")}
	must(t, s.Add(Connection{ID: "c_2", Label: "Photos", Type: "cryptomator", Options: map[string]string{"password": "secret"}, Vault: kept}))
	begins("with a vault", s.path(), 6)
	begins("the copy without it", s.path()+backup, 5)

	must(t, s.KeepVault("c_2", func(v *Vault) { v.Locked, v.Unmounted = true, []string{"v_1"} }))
	begins("the copy after a lock", s.path()+backup, 5)
	s.reopen()
	kept.Locked, kept.Unmounted = true, []string{"v_1"}
	c, err := s.Connection("c_2")
	if err != nil || !reflect.DeepEqual(c.Vault, kept) {
		t.Fatalf("%+v, %v", c.Vault, err)
	}
	c.Vault.Key[0], c.Vault.Unmounted[0] = 'K', "v_2"
	if c, _ := s.Connection("c_2"); string(c.Vault.Key) != "key" || c.Vault.Unmounted[0] != "v_1" {
		t.Error("whoever reads a connection can change what is kept of its vault")
	}
	if err := s.KeepVault("c_3", func(*Vault) {}); err == nil {
		t.Error("something is kept of a connection that is not there")
	}

	must(t, s.Delete("c_2"))
	begins("without a vault", s.path(), 5)
	if c, err := s.copy().Connection("c_2"); err != nil || !c.Vault.isEmpty() || c.Options["password"] != "" {
		t.Errorf("the copy has %+v, %v", c, err)
	}
}
