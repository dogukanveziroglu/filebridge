package imports

import (
	"encoding/base64"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// withKey is a world with the real reader of the settings of ssh, and with a key that can be used as it is.
func withKey(t *testing.T) *world {
	t.Helper()
	w := withSSH(t)
	w.write(".ssh/id_ed25519", newKey(t, "").private)
	return w
}

func entryNamed(t *testing.T, i wire.Import, key string) wire.ImportEntry {
	t.Helper()
	at := slices.IndexFunc(i.Entries, func(e wire.ImportEntry) bool { return e.Key == key })
	if at < 0 {
		t.Fatalf("no entry %q in %+v", key, i.Entries)
	}
	return i.Entries[at]
}

// take takes some entries over and returns what is stored under each label.
func (w *world) take(i wire.Import, chosen ...wire.ChosenEntry) (map[string]store.Connection, error) {
	w.t.Helper()
	_, err := w.TakeOver(w.t.Context(), i.ID, wire.ImportChoice{Entries: chosen})
	all := map[string]store.Connection{}
	for _, c := range w.stored() {
		all[c.Label] = c
	}
	return all, err
}

const chain = "Host inner\nHostName 192.0.2.5\nProxyJump middle\nHost middle\nProxyJump you@gate.example:2222\n"

// Whoever takes a server also takes those on the way there. All of them are saved at once, or none.
func TestTakeOverWithTheWay(t *testing.T) {
	w := withKey(t)
	i := w.fromSSH(chain)
	const outer = "you@gate.example:2222"
	var order []string
	for _, e := range i.Entries {
		order = append(order, e.Key)
		wantState(t, e.Key, e, wire.ImportReady)
		if !e.Suggested {
			t.Errorf("%s is not suggested", e.Key)
		}
	}
	if want := []string{outer, "middle", "inner"}; !slices.Equal(order, want) {
		t.Fatalf("entries %q, want %q", order, want)
	}
	inner := entryNamed(t, i, "inner")
	if !slices.Equal(inner.LeadsTo, []string{"middle"}) || i.Entries[0].Type != "ssh" || i.Entries[1].Type != "sftp" {
		t.Errorf("got %+v", i.Entries)
	}
	if n := inner.Notes[0]; n != (wire.ImportNote{Code: "jump", Field: "jump", Message: "It is reached through “middle”, which comes along with it."}) {
		t.Errorf("note %+v", n)
	}

	w.store.err = wire.Errorf(wire.CodeStoreSaveFailed, "the disk is full")
	if all, err := w.take(i, wire.ChosenEntry{Key: "inner"}); wire.CodeOf(err) != wire.CodeStoreSaveFailed || len(all) > 0 {
		t.Fatalf("got %v, %v", all, err)
	}
	w.store.err = nil
	all, err := w.take(i, wire.ChosenEntry{Key: "inner"})
	if err != nil || len(all) != 3 {
		t.Fatalf("got %v, %v", all, err)
	}
	if all["inner"].Options["jump"] != all["middle"].ID || all["middle"].Options["jump"] != all[outer].ID || all[outer].Options["jump"] != "" {
		t.Errorf("they do not lead to each other: %+v", all)
	}

	// The second time, everything is there. The saved one stands in if somebody takes only the last one again.
	i = w.fromSSH(chain)
	for _, e := range i.Entries {
		wantState(t, e.Key+" again", e, wire.ImportKnown)
		if all[e.Key].ID != e.SameAs {
			t.Errorf("%s is the same as %s, want %s", e.Key, e.SameAs, all[e.Key].ID)
		}
	}
	if n := entryNamed(t, i, "inner").Notes[0]; n.Message != "It is reached through “middle”, which is there already." {
		t.Errorf("note %+v", n)
	}
	again, err := w.take(i, wire.ChosenEntry{Key: "inner"})
	if err != nil || len(again) != 4 || again["inner (2)"].Options["jump"] != all["middle"].ID {
		t.Errorf("got %+v, %v", again, err)
	}
}

func TestChosenWay(t *testing.T) {
	w := withKey(t)
	const config = "Host gate\nHost a\nProxyJump gate\nHost b\nProxyJump gate\n"
	// The order in which a client names them does not matter, and one server is enough for all behind it.
	all, err := w.take(w.fromSSH(config), wire.ChosenEntry{Key: "a"}, wire.ChosenEntry{Key: "gate", Label: "The gate"}, wire.ChosenEntry{Key: "b"})
	if err != nil || len(all) != 3 || all["a"].Options["jump"] != all["The gate"].ID || all["b"].Options["jump"] != all["The gate"].ID {
		t.Fatalf("got %+v, %v", all, err)
	}
	// A second one that the user wants is the way of what comes with it.
	all, err = w.take(w.fromSSH(config), wire.ChosenEntry{Key: "gate"}, wire.ChosenEntry{Key: "a"})
	if err != nil || all["a (2)"].Options["jump"] != all["gate"].ID {
		t.Errorf("got %+v, %v", all, err)
	}
	// A connection that was removed after the preview cannot stand in.
	i := w.fromSSH(config)
	for _, c := range w.stored() {
		if err := w.store.Delete(c.ID); err != nil {
			t.Fatal(err)
		}
	}
	all, err = w.take(i, wire.ChosenEntry{Key: "b"})
	if err != nil || len(all) != 2 || all["b"].Options["jump"] != all["gate"].ID {
		t.Errorf("got %+v, %v", all, err)
	}
}

// If something is missing for a server on the way, the error names that one.
func TestWayThatLacksSomething(t *testing.T) {
	w := withKey(t)
	w.write(".ssh/locked", lockedKey(t).private)
	i := w.fromSSH("Host gate\nIdentityFile ~/.ssh/locked\nHost middle\nProxyJump gate\nHost inner\nProxyJump middle\n")
	wantState(t, "gate", entryNamed(t, i, "gate"), wire.ImportNeeds, "key_file_pass")
	for _, name := range []string{"middle", "inner"} {
		e := entryNamed(t, i, name)
		wantState(t, name, e, wire.ImportReady)
		if e.Suggested {
			t.Errorf("%s is suggested, and nobody can take it without the passphrase of gate", name)
		}
	}
	all, err := w.take(i, wire.ChosenEntry{Key: "inner"})
	wantError(t, err, wire.CodeOptionInvalid, wire.Details{Entry: "gate", Field: "key_file_pass"})
	if len(all) > 0 {
		t.Errorf("saved %+v", all)
	}
	all, err = w.take(i, wire.ChosenEntry{Key: "inner"}, wire.ChosenEntry{Key: "gate", Secrets: map[string]string{"key_file_pass": "open sesame"}})
	if err != nil || len(all) != 3 {
		t.Errorf("got %+v, %v", all, err)
	}
}

func TestWayThatIsBlocked(t *testing.T) {
	w := withKey(t)
	i := w.fromSSH("Host gate\nPort http\nHost inner\nProxyJump gate\nHost last\nProxyJump inner\n")
	for _, name := range []string{"inner", "last"} {
		e := entryNamed(t, i, name)
		wantState(t, name, e, wire.ImportBlocked)
		if len(e.Notes) != 1 || e.Notes[0].Code != "jump" || !strings.HasSuffix(e.Notes[0].Message, "which cannot be taken over.") {
			t.Errorf("%s: notes %+v", name, e.Notes)
		}
	}
	_, err := w.take(i, wire.ChosenEntry{Key: "inner"})
	wantError(t, err, wire.CodeOptionDenied, wire.Details{Entry: "inner"})
}

// Without its way, a server must never be taken as one that is reached directly.
func TestEntryWithoutItsWay(t *testing.T) {
	w := newWorld(t)
	for name, through := range map[string]string{"missing": "other", "a circle": "one"} {
		c := one("sftp", nas, map[string]string{"pass": w.hidden("x")})
		c.Through = through
		wantState(t, name, w.entry(wire.ImportSSH, c), wire.ImportBlocked)
	}
}

// Two ways are the same if they lead over the same servers with the same names of users, whatever the ids are.
func TestSameWay(t *testing.T) {
	const config = "Host gate\nHostName gate.example\nHost inner\nProxyJump gate\n"
	key := map[string]string{"user": "me"}
	save := func(w *world, id, typ string, options ...map[string]string) {
		t.Helper()
		c := store.Connection{ID: id, Label: "saved " + id, Type: typ, Options: maps.Clone(key)}
		for _, some := range options {
			maps.Copy(c.Options, some)
		}
		c.Options["key_file"] = "~/.ssh/id_ed25519"
		if err := w.store.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	jump := func(id string) map[string]string { return map[string]string{"jump": id} }
	host := func(name string) map[string]string { return map[string]string{"host": name} }
	for _, tt := range []struct {
		name        string
		save        func(w *world)
		gate, inner string // the ids of those that are the same
	}{
		{"nothing", func(*world) {}, "", ""},
		{"both", func(w *world) {
			save(w, "c_1", "sftp", host("GATE.example"), map[string]string{"shell_type": "unix"})
			save(w, "c_2", "sftp", host("inner"), jump("c_1"))
		}, "c_1", "c_2"},
		{"over a server without files", func(w *world) {
			save(w, "c_1", "ssh", host("gate.example"), map[string]string{"port": "22"})
			save(w, "c_2", "sftp", host("inner"), jump("c_1"))
		}, "", "c_2"},
		{"directly", func(w *world) { save(w, "c_2", "sftp", host("inner")) }, "", ""},
		{"over another server", func(w *world) {
			save(w, "c_1", "sftp", host("other.example"))
			save(w, "c_2", "sftp", host("inner"), jump("c_1"))
		}, "", ""},
		{"over the same server as somebody else", func(w *world) {
			save(w, "c_1", "sftp", host("gate.example"), map[string]string{"user": "you"})
			save(w, "c_2", "sftp", host("inner"), jump("c_1"))
		}, "", ""},
		{"over one more server", func(w *world) {
			save(w, "c_0", "ssh", host("other.example"))
			save(w, "c_1", "sftp", host("gate.example"), jump("c_0"))
			save(w, "c_2", "sftp", host("inner"), jump("c_1"))
		}, "", ""},
		{"over one that is gone", func(w *world) { save(w, "c_2", "sftp", host("inner"), jump("c_9")) }, "", ""},
		{"in a circle", func(w *world) {
			save(w, "c_1", "sftp", host("gate.example"), jump("c_2"))
			save(w, "c_2", "sftp", host("inner"), jump("c_1"))
		}, "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := withKey(t)
			tt.save(w)
			i := w.fromSSH(config)
			if gate, inner := entryNamed(t, i, "gate"), entryNamed(t, i, "inner"); gate.SameAs != tt.gate || inner.SameAs != tt.inner {
				t.Errorf("gate is %q and inner %q, want %q and %q", gate.SameAs, inner.SameAs, tt.gate, tt.inner)
			}
		})
	}

	// A server with files can also be the one that a ProxyJump names without a block of its own, and needs no second connection.
	w := withKey(t)
	save(w, "c_1", "sftp", host("gate.example"), map[string]string{"chunk_size": "64Ki"})
	i := w.fromSSH("Host inner\nProxyJump gate.example\n")
	if e := entryNamed(t, i, "gate.example"); e.Type != "ssh" || e.SameAs != "c_1" {
		t.Errorf("got %+v", e)
	}
	all, err := w.take(i, wire.ChosenEntry{Key: "inner"})
	if err != nil || len(all) != 2 || all["inner"].Options["jump"] != "c_1" {
		t.Errorf("got %+v, %v", all, err)
	}
}

// A saved connection leads to the servers behind it whatever it is for itself. Nobody gets a second one for that, and nobody is asked
// for its passphrase again.
func TestSavedGateway(t *testing.T) {
	const config = "Host gate\nHostName gate.example\nUser me\nIdentityFile ~/.ssh/locked\nHost inner\nProxyJump gate\nHost last\nProxyJump inner\n"
	key := map[string]string{"host": "gate.example", "user": "me", "key_file": "~/.ssh/locked"}
	for _, tt := range []struct {
		name, label string
		typ, root   string
		options     map[string]string // beside key
		uses        bool
	}{
		{"without files", "Bastion", "ssh", "", nil, true},
		{"with its passphrase", "Bastion", "ssh", "", map[string]string{"key_file_pass": "PASS"}, true},
		{"in another folder", "Bastion", "sftp", "/srv", nil, true},
		{"with other settings for files", "Bastion", "sftp", "", map[string]string{"chunk_size": "64Ki", "shell_type": "none"}, true},
		{"with other settings for files and the same name", "gate", "sftp", "", map[string]string{"chunk_size": "64Ki"}, true},
		{"with a password and the same name", "gate", "ssh", "", map[string]string{"key_file": "", "pass": "PASS"}, true},
		{"with a password", "Bastion", "ssh", "", map[string]string{"key_file": "", "pass": "PASS"}, false},
		{"of somebody else", "gate", "ssh", "", map[string]string{"user": "you"}, false},
		{"at another port", "gate", "ssh", "", map[string]string{"port": "2222"}, false},
		{"of another kind", "gate", "ftp", "", map[string]string{"key_file": ""}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := withKey(t)
			w.write(".ssh/locked", lockedKey(t).private)
			c := store.Connection{ID: "c_gate", Label: tt.label, Type: tt.typ, Root: tt.root, Options: maps.Clone(key)}
			maps.Copy(c.Options, tt.options)
			maps.DeleteFunc(c.Options, func(_, value string) bool { return value == "" })
			for name, value := range c.Options {
				if value == "PASS" {
					c.Options[name] = w.hidden("open sesame")
				}
			}
			if err := w.store.Add(c); err != nil {
				t.Fatal(err)
			}
			i := w.fromSSH(config)
			inner, last := entryNamed(t, i, "inner"), entryNamed(t, i, "last")
			if inner.Suggested != tt.uses || last.Suggested != tt.uses {
				t.Errorf("suggested: inner %v, last %v", inner.Suggested, last.Suggested)
			}
			if got := inner.Notes[0].Message == "It is reached through “"+tt.label+"”, which is there already."; got != tt.uses {
				t.Errorf("note %q", inner.Notes[0].Message)
			}
			all, err := w.take(i, wire.ChosenEntry{Key: "last"})
			if !tt.uses {
				wantError(t, err, wire.CodeOptionInvalid, wire.Details{Entry: "gate", Field: "key_file_pass"})
				return
			}
			if err != nil || len(all) != 3 || all["inner"].Options["jump"] != "c_gate" || all["last"].Options["jump"] != all["inner"].ID {
				t.Errorf("got %+v, %v", all, err)
			}
			for _, e := range w.fromSSH(config).Entries {
				if e.Key != "gate" {
					wantState(t, e.Key+" again", e, wire.ImportKnown)
				}
			}
		})
	}
}

// Clients take the servers on the way along that an entry names. They must not do that for one in whose place a saved one leads there.
func TestSavedGatewayInThePlaceOfAnEntry(t *testing.T) {
	w := withKey(t)
	const config = "Host gate\nHostName gate.example\nUser me\nHost inner\nProxyJump gate\n"
	save := func(id string) {
		t.Helper()
		if err := w.store.Add(store.Connection{ID: id, Label: "Bastion", Type: "ssh", Options: map[string]string{"host": "gate.example", "user": "me", "key_file": "~/.ssh/id_ed25519"}}); err != nil {
			t.Fatal(err)
		}
	}
	save("c_1")
	i := w.fromSSH(config)
	wantState(t, "gate", entryNamed(t, i, "gate"), wire.ImportReady)
	if inner := entryNamed(t, i, "inner"); len(inner.LeadsTo) > 0 {
		t.Errorf("inner names %q", inner.LeadsTo)
	}
	// Somebody can want the files of that server too, and that changes nothing for the way.
	all, err := w.take(i, wire.ChosenEntry{Key: "gate"}, wire.ChosenEntry{Key: "inner"})
	if err != nil || len(all) != 3 || all["gate"].Type != "sftp" || all["inner"].Options["jump"] != "c_1" {
		t.Errorf("got %+v, %v", all, err)
	}

	// If the saved one is gone when the user says yes, the entry comes along after all.
	remove := func() {
		t.Helper()
		for _, c := range w.stored() {
			if err := w.store.Delete(c.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	remove()
	save("c_2")
	i = w.fromSSH(config)
	remove()
	all, err = w.take(i, wire.ChosenEntry{Key: "inner"})
	if err != nil || len(all) != 2 || all["inner"].Options["jump"] != all["gate"].ID {
		t.Errorf("got %+v, %v", all, err)
	}
}

// The reader and the rules for connections have the same limit, or a preview would show what nobody can save.
func TestLongestWay(t *testing.T) {
	w := withKey(t)
	all, err := w.take(w.fromSSH("Host inner\nProxyJump a,b,c,d,e,f,g,h,i,j\n"), wire.ChosenEntry{Key: "inner"})
	if err != nil || len(all) != 11 {
		t.Errorf("%d connections, %v", len(all), err)
	}
}

// Whoever reads a file again compares the ways: a password that was typed for a server must not go to the one that has its address
// behind another gate. The names of the entries do not say it, because a saved connection can stand in for one.
func TestWayInThePreview(t *testing.T) {
	w := withKey(t)
	wayOf := func(gate, jump string) string {
		t.Helper()
		return entryNamed(t, w.fromSSH("Host gate\nUser me\nHostName "+gate+"\nHost middle\nUser you\nHost inner\nHostName 192.0.2.5\nProxyJump "+jump+"\n"), "inner").Way
	}
	ways := func() []string {
		t.Helper()
		return []string{
			wayOf("a.example", "none"), wayOf("a.example", "gate"), wayOf("b.example", "gate"), wayOf("a.example", "you@gate"), wayOf("a.example", "gate,middle"),
			wayOf("a.example\nProxyCommand nc -x proxy.example:1080 %h %p", "gate"),
		}
	}
	want := ways()
	if all := slices.Compact(slices.Sorted(slices.Values(want))); len(all) != len(want) || want[0] != "" {
		t.Errorf("these ways are not all different, or the first one is not empty: %q", want)
	}
	for _, host := range []string{"a.example", "b.example"} {
		if err := w.store.Add(store.Connection{ID: "c_" + host, Label: "Bastion", Type: "ssh", Options: map[string]string{"host": host, "user": "me", "key_file": "~/.ssh/id_ed25519"}}); err != nil {
			t.Fatal(err)
		}
	}
	if got := ways(); !slices.Equal(got, want) {
		t.Errorf("over saved connections, the ways are %q, want %q", got, want)
	}
}

// A server without files is compared as one with files: what counts is where it is, and then how one signs in there.
func TestSavedServersOnWays(t *testing.T) {
	for _, tt := range []struct {
		name, label string
		root        string
		options     map[string]string // of the saved connection, beside its address
		state       wire.ImportState
		note        string
	}{
		{"with the agent", "other", "", map[string]string{"key_use_agent": "true"}, wire.ImportKnown, "agent key_use_agent"},
		{"with a password", "git@gate.example", "", map[string]string{"pass": "PASS"}, wire.ImportKnown, "other_secret "},
		{"with a password and another name", "other", "", map[string]string{"pass": "PASS"}, wire.ImportReady, "looks_like "},
		{"with a password beside the key", "other", "", map[string]string{"pass": "PASS", "key_file": "~/.ssh/id_ed25519"}, wire.ImportKnown, ""},
		{"with another key", "git@gate.example", "", map[string]string{"key_file": "/other"}, wire.ImportReady, "name_taken "},
		{"with a folder, which an older engine has taken", "other", "/srv", map[string]string{"key_file": "~/.ssh/id_ed25519"}, wire.ImportKnown, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := withKey(t)
			c := store.Connection{ID: "c_1", Label: tt.label, Type: "ssh", Root: tt.root, Options: maps.Clone(tt.options)}
			c.Options["host"], c.Options["user"] = "gate.example", "git"
			if c.Options["pass"] != "" {
				c.Options["pass"] = w.hidden("x")
			}
			if err := w.store.Add(c); err != nil {
				t.Fatal(err)
			}
			e := entryNamed(t, w.fromSSH("Host inner\nProxyJump git@gate.example\n"), "git@gate.example")
			wantState(t, "the server on the way", e, tt.state)
			if got := strings.Join(codes(e), ", "); got != tt.note {
				t.Errorf("notes %q, want %q", got, tt.note)
			}
		})
	}
}

// Many people write the address of a server in ProxyJump and have a block for it under another name.
func TestWayUnderAnotherName(t *testing.T) {
	w := withKey(t)
	i := w.fromSSH("Host gate\nHostName gate.example\nHost inner\nProxyJump gate.example\nHost last\nProxyJump inner\n")
	e := entryNamed(t, i, "gate.example")
	wantNote(t, "the second name", e, "same_entry ")
	if inner := entryNamed(t, i, "inner"); e.Suggested || !inner.Suggested || !slices.Equal(inner.LeadsTo, []string{"gate"}) {
		t.Errorf("got %+v and %+v", e, inner)
	}
	all, err := w.take(i, wire.ChosenEntry{Key: "last"})
	if err != nil || len(all) != 3 || all["inner"].Options["jump"] != all["gate"].ID {
		t.Errorf("got %+v, %v", all, err)
	}
	// Behind different servers, the same address is not the same server.
	i = w.fromSSH("Host a\nHostName 192.0.2.5\nProxyJump one\nHost b\nHostName 192.0.2.5\nProxyJump two\nHost c\nHostName 192.0.2.5\nHost d\nHostName 192.0.2.5\nProxyJump one\n")
	for name, same := range map[string]bool{"a": false, "b": false, "c": false, "d": true} {
		if e := entryNamed(t, i, name); slices.Contains(codes(e), "same_entry ") != same {
			t.Errorf("%s: %+v", name, e.Notes)
		}
	}
}

// ssh knows a server behind another one by its own name. filebridge has it under its address with the whole way.
func TestKnownServersOnWays(t *testing.T) {
	w := withKey(t)
	first, second, third := newKey(t, ""), newKey(t, ""), newKey(t, "")
	w.write(".ssh/known_hosts", "gate.example "+first.text()+"\n[middle]:2222 "+second.text()+"\nalias "+third.text()+"\n")
	const config = "Host gate\nHostName gate.example\nHost middle\nPort 2222\nProxyJump gate\nHost inner\nHostName 192.0.2.5\nHostKeyAlias alias\nProxyJump middle\nHost unknown\nProxyJump gate\n"
	i := w.fromSSH(config)
	for name, want := range map[string]*wire.ImportKey{
		"gate":    {Address: "gate.example:22", KeyType: "ssh-ed25519", Fingerprint: fingerprintOf(first)},
		"middle":  {Address: "middle:2222 via gate.example:22", KeyType: "ssh-ed25519", Fingerprint: fingerprintOf(second)},
		"inner":   {Address: "192.0.2.5:22 via middle:2222 via gate.example:22", KeyType: "ssh-ed25519", Fingerprint: fingerprintOf(third)},
		"unknown": nil,
	} {
		if got := entryNamed(t, i, name).ServerKey; (got == nil) != (want == nil) || got != nil && *got != *want {
			t.Errorf("%s: %+v, want %+v", name, got, want)
		}
	}
	// Each key is a decision of its own, also for a server that only comes along.
	if _, err := w.take(i, wire.ChosenEntry{Key: "inner", Trust: true}); err != nil {
		t.Fatal(err)
	}
	for address, want := range map[string]bool{"gate.example:22": false, "middle:2222 via gate.example:22": false, "192.0.2.5:22 via middle:2222 via gate.example:22": true, "192.0.2.5:22": false} {
		if _, got, err := w.store.TrustedKey(address); err != nil || got != want {
			t.Errorf("%s is trusted: %v (%v), want %v", address, got, err, want)
		}
	}

	// In a file from a stranger, the server on the way is his. The same name behind it can be any server.
	i, err := w.NewImport(t.Context(), wire.NewImport{Source: wire.ImportSSH, Data: new(base64.StdEncoding.EncodeToString([]byte(config)))})
	if err != nil {
		t.Fatal(err)
	}
	if e := entryNamed(t, i, "gate"); e.ServerKey == nil {
		t.Error("no key for a server that is reached directly")
	}
	for _, name := range []string{"middle", "inner"} {
		if e := entryNamed(t, i, name); e.ServerKey != nil {
			t.Errorf("%s in a file from a client: %+v", name, e.ServerKey)
		}
	}

	// A proxy is something else, also in front of the first server.
	i = w.fromSSH("Host gate.example\nProxyCommand nc -X 5 -x proxy.example:1080 %h %p\nHost middle\nPort 2222\nProxyJump gate.example\n")
	if e := entryNamed(t, i, "gate.example"); e.ServerKey != nil || e.Options["socks_proxy"].Value != "proxy.example:1080" {
		t.Errorf("behind a proxy: %+v", e)
	}
	wantNote(t, "behind a proxy", entryNamed(t, i, "gate.example"), "other_address socks_proxy")
	if e := entryNamed(t, i, "middle"); e.ServerKey == nil || e.ServerKey.Address != "middle:2222 via gate.example:22 via proxy.example:1080" {
		t.Errorf("behind a server behind a proxy: %+v", e.ServerKey)
	}
}

// rclone has neither the setting nor the type, so what stands there is not ours.
func TestOurSettingsInAFileOfRclone(t *testing.T) {
	w := newWorld(t)
	e := w.entry(wire.ImportRclone, one("sftp", nas, map[string]string{"pass": w.hidden("x"), "jump": "c_53swdq2r26vq"}))
	wantState(t, "jump", e, wire.ImportReady)
	wantNote(t, "jump", e, "left_out jump")
	if _, there := e.Options["jump"]; there || strings.Contains(e.Notes[0].Message, "command") {
		t.Errorf("got %+v", e)
	}
	e = w.entry(wire.ImportRclone, found.Connection{Key: "one", Name: "one", Type: "ssh", Options: nas})
	wantState(t, "type ssh", e, wire.ImportBlocked)
	wantNote(t, "type ssh", e, "unknown_type ")
}
