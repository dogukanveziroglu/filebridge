//go:build unix

package engine

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// That this computer has trusted a server is there after a restart, also for a copy of the connection, and goes with the connection. A new
// connection to the same server begins without it.
func TestTrustedServersAreRemembered(t *testing.T) {
	n := newShownNAS(t)
	for _, id := range []string{"c_one", "c_two"} {
		if err := n.store.Add(store.Connection{ID: id, Label: id, Type: "local", Root: n.home}); err != nil {
			t.Fatal(err)
		}
	}
	const at = "nas.example:443"
	for _, step := range []struct {
		key     string
		isFirst bool
	}{{"first", true}, {"first", false}, {"second", false}} {
		if got := n.trusted.Trusts("c_one", at, step.key); got != step.isFirst {
			t.Errorf("%s: the first one %t", step.key, got)
		}
	}
	made, err := n.Copy(t.Context(), "c_one", wire.NewCopy{Label: "again"})
	if err != nil {
		t.Fatal(err)
	}
	restart := func() {
		t.Helper()
		if err := n.realCore.Close(); err != nil {
			t.Fatal(err)
		}
		if err := n.start(); err != nil {
			t.Fatal(err)
		}
	}
	want := func(id, address, key string) {
		t.Helper()
		if got := n.trusted.KeyAt(id, address); got != key {
			t.Errorf("%s at %s: %q and not %q", id, address, got, key)
		}
	}
	restart()
	want("c_one", at, "second")
	want(made.Connection.ID, at, "second")
	want("c_two", at, "")
	want("c_one", "nas.example:5006", "")

	if err := n.Delete("c_one", false); err != nil {
		t.Fatal(err)
	}
	if n.trusted.Trusts("c_one", at, "third") { // an answer that was on its way
		t.Error("a deleted connection comes back")
	}
	want("c_one", at, "")
	restart()
	want("c_one", at, "")
	want(made.Connection.ID, at, "second")
}

// Behind one address, many computers can answer in turn, each with a key of its own. Then the disk is written once a minute, and has the last key in
// the end.
func TestTrustedKeysThatTakeTurns(t *testing.T) {
	folder := t.TempDir()
	db, err := state.Open(folder)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	known, err := openTrusted(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 200 {
		known.Trusts("c_1", "nas.example:443", string(rune('a'+i%7)))
		if i == 0 {
			known.saving.Wait()
		}
	}
	known.saving.Wait()
	if early, err := openTrusted(t.Context(), db); err != nil || early.KeyAt("c_1", "nas.example:443") != "a" {
		t.Errorf("the disk was written again within a minute (%v)", err)
	}
	known.close()
	again, err := openTrusted(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	var all []byte // with what is still in the log of the database
	for _, end := range []string{"", "-wal"} {
		content, err := os.ReadFile(filepath.Join(folder, "state.db"+end))
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, content...)
	}
	if !bytes.Contains(all, []byte("trusted_servers")) || !bytes.Contains(all, []byte("c_1")) || bytes.Contains(all, []byte("nas.example")) {
		t.Error("the address stands in the database, which is not encrypted, or this looks at the wrong place")
	}
	if got, want := again.KeyAt("c_1", "nas.example:443"), known.KeyAt("c_1", "nas.example:443"); got != want || want == "" {
		t.Errorf("%q is on the disk, and %q counts", got, want)
	}
}
