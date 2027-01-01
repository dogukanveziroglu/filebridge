package vaults

import (
	"bytes"
	"context"
	"maps"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"
	"github.com/dogukanveziroglu/filebridge/internal/cryptomator/testvault"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const openingPhrase = "the first passphrase"

func creationTable(s store.Store, w *writer) *Table {
	table := New(s, w)
	table.To = func(string) Writes { return w }
	return table
}

func creationPlan(t *testing.T) store.Connection {
	t.Helper()
	w := newWriter(testvault.Tree{}, -1)
	saved, err := creationTable(store.NewMemory(), w).PrepareNew(t.Context(), wire.Location{Connection: "c_nas", Path: base}, openingPhrase, 140)
	must(t, err)
	if !saved.Locked || len(saved.Pending) == 0 || saved.Mark == "" || w.changes != 0 {
		t.Fatal("the key files were not ready before the first write")
	}
	return store.Connection{ID: "c_vault", Label: "New vault", Type: Type, BuildsOn: []wire.Reference{{Connection: "c_nas", Path: base}}, Vault: saved}
}

func TestNewVaultStopsAnywhere(t *testing.T) {
	c := creationPlan(t)
	ctx := t.Context()
	for stop := 0; stop < 100; stop++ {
		s := store.NewMemory()
		must(t, s.Add(c))
		w := newWriter(testvault.Tree{}, stop)
		first := creationTable(s, w)
		err := first.FinishNew(ctx, c.ID, openingPhrase, false)
		if !w.hasEnded {
			must(t, err)
			if stop == 0 {
				t.Fatal("no writes to the server")
			}
			t.Logf("creation was interrupted at %d points", stop)
			return
		}
		if err == nil {
			t.Fatalf("the interruption at %d was not reported", stop)
		}
		if _, published := w.tree[cryptomator.ConfigFile]; published {
			if _, err := w.tree.Plain(openingPhrase); err != nil {
				t.Fatalf("the vault was published too soon at %d: %v", stop, err)
			}
		}
		kept, err := s.Connection(c.ID)
		must(t, err)
		if !first.IsLocked(kept) || !bytes.Equal(kept.Vault.Pending, c.Vault.Pending) || len(kept.Options) != 0 {
			t.Fatalf("the reservation changed at %d", stop)
		}
		w.stop, w.hasEnded = -1, false
		next := creationTable(s, w)
		before := w.changes
		if err := next.Unlock(ctx, c.ID, openingPhrase, false); wire.CodeOf(err) != wire.CodeLocked || w.changes != before {
			t.Fatalf("an ordinary unlock continued creation at %d: %v", stop, err)
		}
		if err := next.FinishNew(ctx, c.ID, openingPhrase, false); err != nil {
			t.Fatalf("cannot finish after %d: %v", stop, err)
		}
		kept, err = s.Connection(c.ID)
		must(t, err)
		if next.IsLocked(kept) || kept.Vault.Locked || len(kept.Vault.Pending) != 0 || len(kept.Options) != 0 ||
			!bytes.Equal(w.tree[cryptomator.KeyFile], c.Vault.Key) || !bytes.Equal(w.tree[cryptomator.ConfigFile], c.Vault.Config) {
			t.Fatalf("the completed vault differs at %d", stop)
		}
		if plain, err := w.tree.Plain(openingPhrase); err != nil || len(plain) != 0 {
			t.Fatalf("the vault cannot be opened at %d: %v", stop, err)
		}
		next.Close()
	}
	t.Fatal("the creation never ended")
}

func TestNewVaultNeedsItsOwnFiles(t *testing.T) {
	c := creationPlan(t)
	for _, what := range []string{"another key", "unexpected file", "foreign partial", "missing step", "incomplete", "second page", "lost", "link", "wrong passphrase", "different root"} {
		t.Run(what, func(t *testing.T) {
			s := store.NewMemory()
			must(t, s.Add(c))
			w := newWriter(testvault.Tree{}, -1)
			table := creationTable(s, w)
			password := openingPhrase
			switch what {
			case "another key":
				w.tree[cryptomator.KeyFile] = []byte("other")
			case "unexpected file":
				w.tree[".hidden"] = []byte("keep")
			case "foreign partial":
				w.tree["fb-abcdefghijklmnopqrstuvwxyz.partial"] = []byte("some other work")
			case "missing step":
				w.tree[cryptomator.ConfigFile] = bytes.Clone(c.Vault.Config)
			case "link":
				w.dead = []string{"link"}
			case "wrong passphrase":
				password = "another passphrase"
			case "different root":
				must(t, s.KeepVault(c.ID, func(v *store.Vault) { v.Pending[0] ^= 1 }))
			}
			table.below = eraseLists{w, func(_ wire.Location, l *wire.Listing) {
				switch what {
				case "incomplete":
					l.Complete = false
				case "second page":
					l.Next = new("more")
				case "lost":
					l.Lost = "not shown"
				}
			}}
			before := maps.Clone(w.tree)
			err := table.FinishNew(t.Context(), c.ID, password, true)
			if err == nil || w.changes != 0 || !maps.EqualFunc(before, w.tree, bytes.Equal) || strings.Contains(err.Error(), password) {
				t.Error("something was written or the passphrase came out")
			}
			if what == "wrong passphrase" && wire.CodeOf(err) != wire.CodeWrongPassword {
				t.Errorf("a wrong passphrase: %v", err)
			}
		})
	}
}

type noNewFile struct{ Writes }

func (noNewFile) NewFile(context.Context, wire.Location, []byte) (wire.Entry, error) {
	return wire.Entry{}, nil // the server says yes without storing the file
}

func TestNewVaultRequiresReadBack(t *testing.T) {
	c := creationPlan(t)
	s := store.NewMemory()
	must(t, s.Add(c))
	w := newWriter(testvault.Tree{}, -1)
	table := creationTable(s, w)
	table.To = func(string) Writes { return noNewFile{w} }
	if err := table.FinishNew(t.Context(), c.ID, openingPhrase, true); wire.CodeOf(err) != wire.CodeChanged {
		t.Fatalf("without a root id: %v", err)
	}
	if _, ok := w.tree[cryptomator.ConfigFile]; ok {
		t.Error("the incomplete vault was published")
	}
	finished := creationTable(s, w)
	must(t, finished.FinishNew(t.Context(), c.ID, openingPhrase, true))
	if err := finished.FinishNew(t.Context(), c.ID, openingPhrase, true); wire.CodeOf(err) != wire.CodeBadRequest {
		t.Fatalf("a completed vault was created again: %v", err)
	}
}

func TestNewVaultMovedWhilePending(t *testing.T) {
	c := creationPlan(t)
	s := store.NewMemory()
	must(t, s.Add(c))
	w := newWriter(testvault.Tree{}, 14) // the master key has been read back, the configuration has not been sent
	if err := creationTable(s, w).FinishNew(t.Context(), c.ID, openingPhrase, false); err == nil || !w.hasEnded {
		t.Fatal("expected an interruption before the last file")
	}
	empty := newWriter(testvault.Tree{}, -1)
	if err := creationTable(s, empty).FinishNew(t.Context(), c.ID, openingPhrase, false); wire.CodeOf(err) != wire.CodeChanged || empty.changes != 0 {
		t.Fatalf("another copy at the old path: %v, %d changes", err, empty.changes)
	}
}

func TestNewVaultInUseAfterLostAnswer(t *testing.T) {
	c := creationPlan(t)
	s := store.NewMemory()
	must(t, s.Add(c))
	w := newWriter(testvault.Tree{}, 17) // config reached the server, the reply did not
	if err := creationTable(s, w).FinishNew(t.Context(), c.ID, openingPhrase, false); err == nil || !w.hasEnded {
		t.Fatal("expected a lost reply after the last file")
	}
	w.stop, w.hasEnded = -1, false
	w.put("masterkey.cryptomator.example.bkup", c.Vault.Key) // another client already uses this vault
	before := w.changes
	must(t, creationTable(s, w).FinishNew(t.Context(), c.ID, openingPhrase, false))
	if w.changes != before {
		t.Fatal("the other client's vault was changed")
	}
}
