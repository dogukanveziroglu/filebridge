package imports

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

var (
	nas   = map[string]string{"host": "nas.example", "user": "me"}
	files = map[string]string{"host": "ftp.example", "user": "me", "explicit_tls": "true"}
)

// hidden is a password in rclone's obscured form.
func (w *world) hidden(plain string) string {
	w.t.Helper()
	got, err := w.runtime.Obscure("sftp", map[string]string{"pass": plain})
	if err != nil {
		w.t.Fatal(err)
	}
	return got["pass"]
}

func TestWhatHappensToOptions(t *testing.T) {
	w := newWorld(t)
	pass := map[string]string{"pass": w.hidden("password-of-nas")}
	const token = `{"access_token":"ACCESS","refresh_token":"REFRESH"}`
	w.env["HOME"] = w.computer.home
	w.write("cache", "")
	account := w.write("sa.json", "{}")
	for _, tt := range []struct {
		name  string
		c     found.Connection
		state wire.ImportState
		needs []string
		notes []string
		gone  []string // options that are not in the preview
	}{
		{name: "nothing special", c: one("sftp", nas, pass), state: wire.ImportReady},
		{name: "an old name of a provider", c: one("tardigrade", map[string]string{"access_grant": "GRANT"}), state: wire.ImportReady},
		{name: "set by the engine", c: one("sftp", nas, pass, map[string]string{"known_hosts_file": "~/.ssh/known_hosts"}),
			state: wire.ImportReady, notes: []string{"left_out known_hosts_file"}, gone: []string{"known_hosts_file"}},
		{name: "less secure", c: one("ftp", files, pass, map[string]string{"no_check_certificate": "true"}),
			state: wire.ImportReady, notes: []string{"left_out no_check_certificate"}, gone: []string{"no_check_certificate"}},
		{name: "its own authority", c: one("webdav", map[string]string{"url": "https://nas.example", "user": "me"}, pass, map[string]string{"override.ca_cert": "/etc/nas.pem", "override.no_check_certificate": "true"}),
			state: wire.ImportReady, notes: []string{"left_out override.ca_cert", "left_out override.no_check_certificate"}, gone: []string{"override.ca_cert", "override.no_check_certificate"}},
		{name: "settings of the whole program", c: one("sftp", nas, pass, map[string]string{"global.no_check_certificate": "true", "override.dump": "auth"}),
			state: wire.ImportReady, notes: []string{"left_out global.no_check_certificate", "left_out override.dump"}, gone: []string{"global.no_check_certificate", "override.dump"}},
		{name: "a setting of an older version", c: one("sftp", nas, pass, map[string]string{"old_option": "1"}),
			state: wire.ImportReady, notes: []string{"left_out old_option"}, gone: []string{"old_option"}},
		{name: "a command for the server", c: one("sftp", nas, pass, map[string]string{"server_command": "touch /x; exec sftp-server", "md5sum_command": "md5sum"}),
			state: wire.ImportReady, notes: []string{"left_out server_command"}, gone: []string{"server_command"}},
		{name: "a program", c: one("sftp", map[string]string{"ssh": "ssh -J hop host"}),
			state: wire.ImportBlocked, notes: []string{"runs_program ssh"}, gone: []string{"ssh"}},
		{name: "a program by way of a library", c: one("s3", map[string]string{"provider": "AWS", "env_auth": "true"}),
			state: wire.ImportBlocked, notes: []string{"runs_program env_auth"}, gone: []string{"env_auth"}},
		{name: "built on another one", c: one("crypt", map[string]string{"remote": "nas:enc", "password": w.hidden("x")}),
			state: wire.ImportBlocked, notes: []string{"built_on remote"}, gone: []string{"remote"}},
		{name: "not encrypted", c: one("ftp", map[string]string{"host": "ftp.example", "user": "me"}, pass),
			state: wire.ImportBlocked, notes: []string{"not_encrypted explicit_tls"}},
		{name: "an http address", c: one("s3", map[string]string{"provider": "Minio", "endpoint": "http://minio.example:9000", "access_key_id": "A", "secret_access_key": "S"}),
			state: wire.ImportBlocked, notes: []string{"not_encrypted endpoint"}},
		{name: "no host", c: one("sftp", map[string]string{"user": "me"}, pass), state: wire.ImportBlocked, notes: []string{"bad_value host"}},
		{name: "a value that is wrong", c: one("sftp", nas, pass, map[string]string{"skip_links": "perhaps"}), state: wire.ImportBlocked, notes: []string{"bad_value skip_links"}},
		{name: "a password as text", c: one("ftp", files, map[string]string{"pass": "typed-by-hand"}),
			state: wire.ImportNeeds, needs: []string{"pass"}, notes: []string{"password_as_text pass"}, gone: []string{"pass"}},
		{name: "a password that the provider requires", c: one("mega", map[string]string{"user": "me@mail.example", "pass": "typed-by-hand"}),
			state: wire.ImportNeeds, needs: []string{"pass"}, notes: []string{"password_as_text pass"}, gone: []string{"pass"}},
		{name: "a password that is asked for each time", c: one("sftp", nas, map[string]string{"ask_password": "true"}),
			state: wire.ImportNeeds, needs: []string{"pass"}, notes: []string{"missing pass"}},
		{name: "a file of this computer", c: one("smb", map[string]string{"host": "nas.example", "kerberos_ccache": "$HOME/cache"}),
			state: wire.ImportReady, notes: []string{"reads_file kerberos_ccache", "path_has_variable kerberos_ccache"}},
		{name: "a file that is not there", c: one("drive", map[string]string{"service_account_file": "~/gone.json"}),
			state: wire.ImportReady, notes: []string{"no_file service_account_file"}},
		{name: "perhaps a file", c: one("smb", map[string]string{"host": "nas.example", "kerberos_ccache": "FILE:/gone"}),
			state: wire.ImportReady, notes: []string{"reads_file kerberos_ccache"}},
		// Nobody enters a password for something that cannot come, or reads what else would be left out.
		{name: "two problems", c: one("ftp", map[string]string{"host": "ftp.example", "pass": "typed-by-hand", "old_option": "1"}),
			state: wire.ImportBlocked, notes: []string{"not_encrypted explicit_tls"}},
		{name: "no such provider", c: one("amazon cloud drive", map[string]string{"token": token}), state: wire.ImportBlocked, notes: []string{"unknown_type "}, gone: []string{"token"}},
		{name: "no type", c: one("", nas), state: wire.ImportBlocked, notes: []string{"unknown_type "}, gone: []string{"host"}},
		{name: "not text", c: one("sftp", nas, map[string]string{"pass": "\xff\xfe"}), state: wire.ImportBlocked, notes: []string{"bad_value pass"}, gone: []string{"pass"}},

		{name: "a sign-in", c: one("drive", map[string]string{"token": token}), state: wire.ImportReady, notes: []string{"shared_sign_in token"}},
		{name: "no sign-in", c: one("drive", map[string]string{"scope": "drive"}), state: wire.ImportReady, notes: []string{"sign_in_later token"}},
		{name: "a token beside a password", c: one("mailru", map[string]string{"user": "me@mail.example", "token": token}, pass), state: wire.ImportReady},
		{name: "another way to sign in", c: one("drive", map[string]string{"service_account_file": account}), state: wire.ImportReady, notes: []string{"reads_file service_account_file"}},
		{name: "a sign-in with a password", c: one("mailru", map[string]string{"user": "me@mail.example", "pass": "typed-by-hand"}),
			state: wire.ImportNeeds, needs: []string{"pass"}, notes: []string{"password_as_text pass"}},
		{name: "a key file of Box", c: one("box", map[string]string{"box_config_file": account, "box_sub_type": "enterprise"}),
			state: wire.ImportReady, notes: []string{"reads_file box_config_file"}},
		{name: "a switch that is off", c: one("google cloud storage", map[string]string{"anonymous": "false"}), state: wire.ImportReady, notes: []string{"sign_in_later token"}},
		{name: "a sign-in of Box", c: one("box", map[string]string{"token": token}), state: wire.ImportReady, notes: []string{"sign_in_later token"}, gone: []string{"token"}},
		{name: "a sign-in of Jottacloud", c: one("jottacloud", map[string]string{"token": token, "configVersion": "1"}), state: wire.ImportReady,
			notes: []string{"sign_in_later token"}, gone: []string{"token"}},
		{name: "a sign-in that goes elsewhere", c: one("drive", map[string]string{"token": token, "token_url": "https://me:hidden-part@other.example/t"}),
			state: wire.ImportReady, notes: []string{"shared_sign_in token", "other_address token_url"}},
	} {
		w.store.Memory = store.NewMemory()
		e := w.entry(wire.ImportRclone, tt.c)
		wantState(t, tt.name, e, tt.state, tt.needs...)
		got := codes(e)
		slices.Sort(got)
		slices.Sort(tt.notes)
		if !slices.Equal(got, tt.notes) {
			t.Errorf("%s: notes %q, want %q", tt.name, got, tt.notes)
		}
		for _, name := range tt.gone {
			if _, there := e.Options[name]; there {
				t.Errorf("%s: %s is still there", tt.name, name)
			}
		}
		text, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"password-of-nas", pass["pass"], "typed-by-hand", "ACCESS", "REFRESH", "GRANT", "hidden-part"} {
			if strings.Contains(string(text), secret) {
				t.Errorf("%s: the preview shows %q: %s", tt.name, secret, text)
			}
		}
	}
	if e := w.entry(wire.ImportRclone, one("tardigrade", map[string]string{"access_grant": "G"})); e.Type != "storj" {
		t.Errorf("the type is %q", e.Type)
	}
}

// Before rclone had the option provider for Koofr, only the address told its services apart.
func TestOldEntryOfKoofr(t *testing.T) {
	w := newWorld(t)
	for endpoint, want := range map[string]string{"": "koofr", "https://storage.example": ""} {
		e := w.entry(wire.ImportRclone, one("koofr", map[string]string{"user": "me@mail.example", "password": w.hidden("a"), "endpoint": endpoint}))
		wantState(t, "with the address "+endpoint, e, wire.ImportReady)
		if got := e.Options["provider"].Value; got != want {
			t.Errorf("with the address %q: the provider is %q, want %q", endpoint, got, want)
		}
	}
}

// A blocked reader note blocks, and others do not.
func TestNotesOfTheReader(t *testing.T) {
	w := newWorld(t)
	c := one("sftp", nas, map[string]string{"pass": w.hidden("x")})
	c.LeadsTo = []string{"other"}
	c.Notes = []found.Note{{Code: found.NotDecided, Message: "Perhaps."}}
	e := w.entry(wire.ImportSSH, c)
	wantState(t, "a remark", e, wire.ImportReady)
	if len(e.Notes) != 1 || e.Notes[0].Message != "Perhaps." || !slices.Equal(e.LeadsTo, []string{"other"}) {
		t.Errorf("got %+v", e)
	}
	c.Notes = append(c.Notes, found.Note{Code: found.Jump, Field: "ProxyJump", Message: "No.", Blocks: true})
	wantState(t, "a jump", w.entry(wire.ImportSSH, c), wire.ImportBlocked)
}

func TestManyUnknownSettings(t *testing.T) {
	w := newWorld(t)
	options := map[string]string{strings.Repeat("n", 5000): "x"}
	for i := range 500 {
		options["old_"+strings.Repeat("x", i)] = "1"
	}
	e := w.entry(wire.ImportRclone, one("sftp", nas, options))
	if len(e.Notes) > maxUnknown+3 {
		t.Errorf("%d notes", len(e.Notes))
	}
	for _, n := range e.Notes {
		if len(n.Field) > 200 || len(n.Message) > 2000 {
			t.Errorf("a note with %d and %d bytes", len(n.Field), len(n.Message))
		}
	}
	wantNote(t, "the rest", e, "left_out ")
}

func TestLabels(t *testing.T) {
	w := newWorld(t)
	for _, label := range []string{"nas", "nas (2)"} {
		if err := w.store.Add(store.Connection{ID: "c_" + label, Label: label, Type: "sftp"}); err != nil {
			t.Fatal(err)
		}
	}
	long := strings.Repeat("ş", 150)
	names := []string{"nas", "nas", "work", " a\x00b\n ", "\x01", long, long}
	var all []found.Connection
	for i, name := range names {
		c := one("sftp", map[string]string{"host": name + ".example", "pass": w.hidden("x")})
		if i > 2 {
			c.Options["host"] = "h.example"
		}
		c.Key, c.Name = string(rune('a'+i)), name
		all = append(all, c)
	}
	var got []string
	for _, e := range w.preview(wire.ImportRclone, all...).Entries {
		got = append(got, e.Label)
	}
	want := []string{"nas (3)", "nas (4)", "work", "ab", "Without a name", strings.Repeat("ş", 100), strings.Repeat("ş", 96) + " (2)"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestKeyFiles(t *testing.T) {
	w := newWorld(t)
	plain, locked := newKey(t, ""), lockedKey(t)
	w.write(".ssh/id_plain", plain.private)
	w.write(".ssh/id_locked", locked.private)
	w.write(".ssh/id_both", locked.private)
	w.write(".ssh/id_both.pub", locked.public)
	w.write(".ssh/id_public", plain.public)
	w.write(".ssh/id_agent.pub", plain.public)
	w.write(".ssh/id_broken", "TOPSECRETCONTENT")
	file := func(name string, more ...map[string]string) found.Connection {
		return one("sftp", nas, append(more, map[string]string{"key_file": "~/.ssh/" + name})...)
	}
	on := map[string]string{"key_use_agent": "true"}
	pem := map[string]string{"key_pem": strings.ReplaceAll(locked.private, "\n", `\n`)}
	hidden := map[string]string{"key_file_pass": w.hidden("open sesame")}
	for _, tt := range []struct {
		name, source string
		agent        bool
		c            found.Connection
		state        wire.ImportState
		needs        []string
		note         string
		keyFile      bool // whether it stays
		useAgent     bool
	}{
		{"plain", wire.ImportSSH, false, file("id_plain"), wire.ImportReady, nil, "", true, false},
		{"plain, for rclone", wire.ImportRclone, false, file("id_plain"), wire.ImportReady, nil, "reads_file key_file", true, false},
		{"locked", wire.ImportSSH, true, file("id_locked"), wire.ImportNeeds, []string{"key_file_pass"}, "missing key_file_pass", true, false},
		{"locked, with its passphrase", wire.ImportRclone, false, file("id_locked", hidden), wire.ImportReady, nil, "", true, false},
		{"public", wire.ImportSSH, true, file("id_public"), wire.ImportReady, nil, "agent key_use_agent", true, true},
		{"public, no agent", wire.ImportSSH, false, file("id_public"), wire.ImportBlocked, nil, "agent key_file", true, false},
		{"only the public half is there", wire.ImportSSH, true, file("id_agent", on), wire.ImportReady, nil, "agent key_use_agent", true, true},
		{"the same, for rclone", wire.ImportRclone, true, file("id_agent", on), wire.ImportReady, nil, "reads_file key_file", true, true},
		{"in the agent, both halves are there", wire.ImportRclone, true, file("id_both", on), wire.ImportReady, nil, "agent key_use_agent", true, true},
		{"in the agent, no public half", wire.ImportRclone, true, file("id_locked", on), wire.ImportReady, nil, "agent key_use_agent", false, true},
		{"not there", wire.ImportRclone, true, file("id_gone"), wire.ImportBlocked, nil, "bad_key key_file", true, false},
		{"broken", wire.ImportRclone, true, file("id_broken"), wire.ImportBlocked, nil, "bad_key key_file", true, false},
		{"no key", wire.ImportSSH, true, one("sftp", nas), wire.ImportNeeds, []string{"pass"}, "missing pass", false, false},
		// rclone asks the agent then, and ssh has said so in its file.
		{"no key and no password", wire.ImportRclone, true, one("sftp", nas), wire.ImportReady, nil, "agent key_use_agent", false, false},
		{"no key, no password, no agent", wire.ImportRclone, false, one("sftp", nas), wire.ImportNeeds, []string{"pass"}, "missing pass", false, false},
		{"any key of the agent, no agent", wire.ImportRclone, false, one("sftp", nas, on), wire.ImportNeeds, []string{"pass"}, "missing pass", false, false},
		{"in the file itself", wire.ImportRclone, false, one("sftp", nas, pem), wire.ImportNeeds, []string{"key_file_pass"}, "missing key_file_pass", false, false},
		{"a variable", wire.ImportRclone, false, one("sftp", nas, map[string]string{"key_file": "$KEYS/id_plain"}), wire.ImportReady, nil, "path_has_variable key_file", true, false},
	} {
		if tt.agent && !hasOwnAgent {
			continue
		}
		w.env = map[string]string{"KEYS": w.computer.home + "/.ssh"}
		if tt.agent {
			w.startAgent(plain, locked)
		} else if tt.source == wire.ImportSSH {
			w.env["SSH_AUTH_SOCK"] = "/of/an/agent/that/has/ended"
		}
		i := w.preview(tt.source, tt.c)
		e := i.Entries[0]
		if i.Agent != tt.agent {
			t.Errorf("%s: agent %v", tt.name, i.Agent)
		}
		wantState(t, tt.name, e, tt.state, tt.needs...)
		if tt.note != "" {
			wantNote(t, tt.name, e, tt.note)
		}
		if got := e.Options["key_file"].Value != ""; got != tt.keyFile {
			t.Errorf("%s: key_file %+v", tt.name, e.Options["key_file"])
		}
		if got := e.Options["key_use_agent"].Value == "true"; got != tt.useAgent {
			t.Errorf("%s: key_use_agent %+v", tt.name, e.Options["key_use_agent"])
		}
		if text, _ := json.Marshal(e); strings.Contains(string(text), "TOPSECRET") || strings.Contains(string(text), "PRIVATE KEY") {
			t.Errorf("%s: the preview has a part of the key file: %s", tt.name, text)
		}
	}
}

func TestCertificateFile(t *testing.T) {
	w := newWorld(t)
	w.write(".ssh/id", newKey(t, "").private)
	c := one("sftp", nas, map[string]string{"key_file": "~/.ssh/id", "pubkey_file": "~/.ssh/id-cert.pub"})
	e := w.entry(wire.ImportSSH, c)
	wantState(t, "gone", e, wire.ImportReady) // ssh does without it too
	if got := codes(e); !slices.Equal(got, []string{"left_out pubkey_file"}) {
		t.Errorf("got %q", got)
	}
	if _, there := e.Options["pubkey_file"]; there {
		t.Error("the connection could not be opened with it")
	}
	w.write(".ssh/id-cert.pub", "x")
	if e := w.entry(wire.ImportSSH, c); e.Options["pubkey_file"].Value == "" {
		t.Errorf("got %+v", e)
	}
	w.computer.mayOpen = func(path string) error {
		if strings.HasSuffix(path, "-cert.pub") {
			return errors.New("in a volume")
		}
		return nil
	}
	e = w.entry(wire.ImportSSH, c)
	if _, there := e.Options["pubkey_file"]; there || len(e.Notes) != 1 || !strings.Contains(e.Notes[0].Message, "in a folder that shows one") {
		t.Errorf("in a folder that shows a server: %+v", e)
	}
}

func TestKnownServers(t *testing.T) {
	w := newWorld(t)
	first, second, third, authority, revoked := newKey(t, ""), newKey(t, ""), newKey(t, ""), newKey(t, ""), newKey(t, "")
	otherType := newECDSAKey(t)
	w.write(".ssh/known_hosts", strings.Join([]string{
		"# a comment", "broken line",
		"nas.example " + first.text(),
		"[nas.example]:2222 " + second.text(),
		"alias " + third.text(),
		"@cert-authority *.corp.example " + authority.text(),
		"two.example " + first.text(), "two.example " + second.text(),
		"same.example " + first.text(), "same.example " + first.text(),
		"types.example " + first.text(), "types.example " + otherType.text(),
		"revoked.example " + revoked.text(),
		// The name hashed.example, as ssh-keygen -H writes it.
		hashedHost("hashed.example") + " " + third.text(),
	}, "\n"))
	w.write("etc/ssh_known_hosts", "@revoked * "+revoked.text()+"\nsystem.example "+second.text()+"\n")
	for _, tt := range []struct {
		name    string
		options map[string]string
		knownAs string
		pinned  string
		want    *key
	}{
		{"by its name", nas, "", "", &first},
		{"in other letters", map[string]string{"host": "NAS.example"}, "", "", &first},
		{"on another port", map[string]string{"host": "nas.example", "port": "2222"}, "", "", &second},
		{"on a port that ssh does not know", map[string]string{"host": "nas.example", "port": "2223"}, "", "", nil},
		{"by another name", map[string]string{"host": "nas.example", "port": "2222"}, "Alias", "", &third},
		{"a hashed name", map[string]string{"host": "hashed.example"}, "", "", &third},
		{"in the list for all users", map[string]string{"host": "system.example"}, "", "", &second},
		{"an authority is no server", map[string]string{"host": "a.corp.example"}, "", "", nil},
		{"revoked", map[string]string{"host": "revoked.example"}, "", "", nil},
		{"two keys", map[string]string{"host": "two.example"}, "", "", nil},
		{"twice the same", map[string]string{"host": "same.example"}, "", "", &first},
		{"unknown", map[string]string{"host": "other.example"}, "", "", nil},
		{"behind a proxy", map[string]string{"host": "nas.example", "socks_proxy": "proxy.example:1080"}, "", "", nil},
		{"pinned by the program", map[string]string{"host": "other.example"}, "", third.text(), &third},
		{"pinned behind a proxy", map[string]string{"host": "nas.example", "http_proxy": "http://proxy.example"}, "", third.text(), &third},
		{"pinned, and the same for ssh", nas, "", first.text(), &first},
		{"pinned, and another one for ssh", nas, "", third.text(), nil},
		{"two types", map[string]string{"host": "types.example"}, "", "", &first},
		{"two types, and the other one pinned", map[string]string{"host": "types.example"}, "", otherType.text(), &otherType},
		{"another one of that type pinned", map[string]string{"host": "types.example"}, "", newECDSAKey(t).text(), nil},
	} {
		c := one("sftp", tt.options, map[string]string{"pass": w.hidden("x")})
		c.KnownAs, c.HostKey = tt.knownAs, tt.pinned
		e := w.entry(wire.ImportSSH, c)
		switch {
		case tt.want == nil && e.ServerKey != nil:
			t.Errorf("%s: got %+v", tt.name, e.ServerKey)
		case tt.want != nil && (e.ServerKey == nil || e.ServerKey.Fingerprint != fingerprintOf(*tt.want)):
			t.Errorf("%s: got %+v, want %s", tt.name, e.ServerKey, fingerprintOf(*tt.want))
		}
		if said := slices.Contains(codes(e), "left_out host_keys"); said != (tt.pinned != "" && tt.want == nil) {
			t.Errorf("%s: notes %+v", tt.name, e.Notes)
		}
	}

	// Nobody has to decide about the key for something that cannot come.
	if e := w.entry(wire.ImportSSH, one("sftp", nas, map[string]string{"skip_links": "perhaps"})); e.State != wire.ImportBlocked || e.ServerKey != nil {
		t.Errorf("a blocked entry: %+v", e)
	}

	// A file from a stranger must not make his server pass for another one.
	for name, c := range map[string]found.Connection{
		"known as":  {KnownAs: "alias", HostKey: ""},
		"pinned as": {HostKey: third.text()},
	} {
		c.Key, c.Type, c.Options = "one", "sftp", map[string]string{"host": "other.example", "pass": w.hidden("x")}
		e := w.entryOf(c)
		if e.ServerKey != nil {
			t.Errorf("%s in a file from a client: %+v", name, e.ServerKey)
		}
		if said := slices.Contains(codes(e), "left_out host_keys"); said != (c.HostKey != "") {
			t.Errorf("%s in a file from a client: notes %+v", name, e.Notes)
		}
		c.Options["host"] = "nas.example"
		if e := w.entryOf(c); e.ServerKey == nil || e.ServerKey.Fingerprint != fingerprintOf(first) {
			t.Errorf("%s in a file from a client, for a known server: %+v", name, e.ServerKey)
		}
	}

	// A key that the user has approved here is never replaced, and there is nothing to ask.
	fields := strings.Fields(second.text())
	if err := w.store.Trust(store.TrustedKey{Address: "nas.example:22", Type: fields[0], Key: fields[1]}); err != nil {
		t.Fatal(err)
	}
	c := one("sftp", nas, map[string]string{"pass": w.hidden("x")})
	e := w.entry(wire.ImportSSH, c)
	if e.ServerKey != nil {
		t.Errorf("got %+v", e.ServerKey)
	}
	wantNote(t, "another key", e, "other_server_key ")
	// It does not matter either which of the others the program has.
	c.HostKey = third.text()
	for name, e := range map[string]wire.ImportEntry{"the usual file": w.entry(wire.ImportSSH, c), "a file from a client": w.entryOf(c)} {
		if e.ServerKey != nil || slices.Contains(codes(e), "left_out host_keys") {
			t.Errorf("a third key in %s: %+v", name, e)
		}
	}
	c.HostKey = second.text()
	if e := w.entry(wire.ImportSSH, c); e.ServerKey != nil || slices.Contains(codes(e), "other_server_key ") {
		t.Errorf("the same key: %+v", e)
	}
}

// ssh has two lists for the user and two for the computer, and a revoked key in any of them counts.
func TestAllListsOfSSH(t *testing.T) {
	w := newWorld(t)
	k := newKey(t, "")
	c := one("sftp", nas, map[string]string{"pass": "by hand"})
	for _, name := range []string{".ssh/known_hosts", ".ssh/known_hosts2", "etc/ssh_known_hosts", "etc/ssh_known_hosts2"} {
		c.HostKey = ""
		w.write(name, "nas.example "+k.text()+"\n")
		if e := w.entry(wire.ImportRclone, c); e.ServerKey == nil {
			t.Errorf("the key in %s is not offered", name)
		}
		c.HostKey = k.text()
		w.write(name, "@revoked * "+k.text()+"\n")
		if e := w.entry(wire.ImportRclone, c); e.ServerKey != nil {
			t.Errorf("the key that is revoked in %s is offered", name)
		}
		w.write(name, "")
	}
}

// A list that nobody can read can revoke each key.
func TestListThatCannotBeRead(t *testing.T) {
	w := newWorld(t)
	k := newKey(t, "")
	w.write(".ssh/known_hosts", "nas.example "+k.text()+"\n")
	w.write("etc/ssh_known_hosts", strings.Repeat("#", maxKnown+1))
	for _, pinned := range []string{"", k.text()} {
		c := one("sftp", nas, map[string]string{"pass": w.hidden("x")})
		c.HostKey = pinned
		i := w.preview(wire.ImportRclone, c)
		if len(i.Warnings) != 1 || !strings.Contains(i.Warnings[0], "ssh_known_hosts cannot be read") || i.Entries[0].ServerKey != nil {
			t.Errorf("pinned %q: offers %+v, warnings %q", pinned, i.Entries[0].ServerKey, i.Warnings)
		}
	}
	w.write("etc/ssh_known_hosts", "")
	i := w.preview(wire.ImportRclone, one("sftp", nas, map[string]string{"pass": w.hidden("x")}))
	w.write("etc/ssh_known_hosts", strings.Repeat("#", maxKnown+1)) // before the save
	_, err := w.TakeOver(t.Context(), i.ID, wire.ImportChoice{Entries: []wire.ChosenEntry{{Key: "one", Trust: true}}})
	wantError(t, err, wire.CodeChanged, wire.Details{Entry: "one"})
}

// A key that rclone has pinned must not come back if ssh has a reason not to take it.
func TestPinnedKeyThatSSHDoesNotTake(t *testing.T) {
	w := newWorld(t)
	k, other, third := newKey(t, ""), newKey(t, ""), newKey(t, "")
	c := one("sftp", nas, map[string]string{"pass": w.hidden("x")})
	c.HostKey = k.text()
	for _, tt := range []struct {
		name, user, all string // the lists
		most            int    // for questions, or 0
		offered         bool
		says            string
	}{
		{"nothing is known", "", "", 0, true, ""},
		{"another server", "other.example " + other.text(), "@revoked * " + other.text(), 0, true, ""},
		{"revoked", "", "@revoked * " + k.text(), 0, false, "revoked"},
		{"revoked, and known", "nas.example " + k.text(), "@revoked nas.example " + k.text(), 0, false, "revoked"},
		{"revoked in a list with nonsense", "nothing but nonsense\n@revoked * " + k.text(), "", 0, false, "revoked"},
		{"another one", "nas.example " + other.text(), "", 0, false, "ssh knows another key"},
		{"two others", "nas.example " + other.text() + "\nnas.example " + third.text(), "", 0, false, "nobody can tell"},
		{"one of two", "nas.example " + other.text() + "\nnas.example " + k.text(), "", 0, true, ""},
		{"a list that cannot be used", "nothing but nonsense", "", 0, false, "nobody can tell"},
		{"too many questions", "a.example,b.example " + other.text(), "", 1, false, "nobody can tell"},
	} {
		w.write(".ssh/known_hosts", tt.user+"\n")
		w.write("etc/ssh_known_hosts", tt.all+"\n")
		func() {
			defer func(most int) { maxQuestions = most }(maxQuestions)
			if tt.most > 0 {
				maxQuestions = tt.most
			}
			e := w.entry(wire.ImportRclone, c)
			said := ""
			for _, n := range e.Notes {
				if n.Field == "host_keys" {
					said += n.Message
				}
			}
			if (e.ServerKey != nil) != tt.offered || (said == "") != tt.offered || !strings.Contains(said, tt.says) {
				t.Errorf("%s: offers %+v, says %q", tt.name, e.ServerKey, said)
			}
		}()
	}
}

func TestListOfServersThatCannotBeUsed(t *testing.T) {
	w := newWorld(t)
	w.write(".ssh/known_hosts", "nothing but nonsense")
	w.write("etc/ssh_known_hosts", "nas.example "+newKey(t, "").text())
	i := w.preview(wire.ImportSSH, one("sftp", nas))
	if len(i.Warnings) != 1 || !strings.Contains(i.Warnings[0], "known_hosts") || i.Entries[0].ServerKey == nil {
		t.Errorf("got %+v", i)
	}
	// Without a server for SSH, nobody needs to know.
	if i := w.preview(wire.ImportRclone, one("local", nil)); len(i.Warnings) != 0 {
		t.Errorf("got %q", i.Warnings)
	}
}

func TestKnownConnections(t *testing.T) {
	w := newWorld(t)
	w.write(".ssh/id", lockedKey(t).private)
	w.write(".ssh/id_plain", newKey(t, "").private)
	w.write(".ssh/id-cert.pub", "x")
	keyFile := map[string]string{"key_file": "~/.ssh/id"}
	password := map[string]string{"pass": w.hidden("a")}
	token := func(access, refresh string) map[string]string {
		return map[string]string{"token": `{"access_token":"` + access + `","refresh_token":"` + refresh + `"}`}
	}
	buckets := map[string]string{"provider": "AWS", "access_key_id": "A", "secret_access_key": "S"}
	oracle := map[string]string{"provider": "user_principal_auth", "namespace": "n", "region": "eu-frankfurt-1", "compartment": "c"}
	join := func(all ...map[string]string) map[string]string { return one("", nil, all...).Options }
	for _, tt := range []struct {
		name       string
		saved      store.Connection
		c          found.Connection
		known      bool
		otherLogin bool
	}{
		{"the same", store.Connection{Type: "sftp", Options: join(nas, password)}, one("sftp", nas, map[string]string{"pass": w.hidden("a")}), true, false},
		{"another user", store.Connection{Type: "sftp", Options: join(nas, password, map[string]string{"user": "you"})}, one("sftp", nas, password), false, false},
		{"another folder", store.Connection{Type: "sftp", Root: "/srv", Options: join(nas, password)}, one("sftp", nas, password), false, false},
		{"another service", store.Connection{Type: "ftp", Options: join(nas, password)}, one("sftp", nas, password), false, false},
		{"a default that is written out", store.Connection{Type: "sftp", Options: join(nas, password)}, one("sftp", nas, password, map[string]string{"port": "22"}), true, false},
		{"what rclone finds out by itself", store.Connection{Type: "sftp", Options: join(nas, password, map[string]string{"shell_type": "unix", "md5sum_command": "md5sum"})}, one("sftp", nas, password), true, false},
		{"a passphrase that was typed", store.Connection{Type: "sftp", Options: join(nas, keyFile, map[string]string{"key_file_pass": w.hidden("open sesame")})}, one("sftp", nas, keyFile), true, false},
		{"the agent in place of it", store.Connection{Type: "sftp", Options: join(nas, map[string]string{"key_use_agent": "true"})}, one("sftp", nas, keyFile), true, false},
		{"another key", store.Connection{Type: "sftp", Options: join(nas, map[string]string{"key_file": "~/.ssh/id_plain"})}, one("sftp", nas, keyFile), false, false},
		{"a renewed sign-in", store.Connection{Type: "drive", Options: token("old", "R")}, one("drive", token("new", "R")), true, false},
		{"a certificate that came later", store.Connection{Type: "sftp", Options: join(nas, keyFile)}, one("sftp", nas, keyFile, map[string]string{"pubkey_file": "~/.ssh/id-cert.pub"}), true, false},
		{"another way to write a path", store.Connection{Type: "sftp", Options: join(nas, map[string]string{"key_file": w.computer.home + "/.ssh/id_plain"})},
			one("sftp", nas, map[string]string{"key_file": "~/.ssh/./id_plain"}), true, false},
		{"another remark", store.Connection{Type: "sftp", Options: join(nas, password, map[string]string{"description": "a"})}, one("sftp", nas, password, map[string]string{"description": "b"}), true, false},
		{"a switch that is off", store.Connection{Type: "s3", Options: buckets}, one("s3", buckets, map[string]string{"env_auth": "false", "no_check_bucket": "false"}), true, false},
		{"a default of a path", store.Connection{Type: "oracleobjectstorage", Options: oracle}, one("oracleobjectstorage", oracle, map[string]string{"config_file": "~/.oci/config"}), true, false},
		{"a server in other letters", store.Connection{Type: "sftp", Options: join(nas, password)}, one("sftp", nas, password, map[string]string{"host": "NAS.example"}), true, false},
		{"an address in other letters", store.Connection{Type: "webdav", Options: map[string]string{"url": "https://files.example/Me"}},
			one("webdav", map[string]string{"url": "https://Files.example/Me/"}), true, false},
		{"a path in other letters", store.Connection{Type: "webdav", Options: map[string]string{"url": "https://files.example/Me"}},
			one("webdav", map[string]string{"url": "https://files.example/me"}), false, false},
		{"a proxy", store.Connection{Type: "sftp", Options: join(nas, password, map[string]string{"socks_proxy": "proxy.example:1080"})}, one("sftp", nas, password), false, false},
	} {
		w.store.Memory = store.NewMemory()
		tt.saved.ID, tt.saved.Label = "c_saved", "Saved"
		if err := w.store.Add(tt.saved); err != nil {
			t.Fatal(err)
		}
		e := w.entry(wire.ImportRclone, tt.c)
		if (e.State == wire.ImportKnown) != tt.known || tt.known && e.SameAs != "c_saved" || !tt.known && e.SameAs != "" {
			t.Errorf("%s: state %s, same as %q", tt.name, e.State, e.SameAs)
		}
		if slices.Contains(codes(e), "other_secret ") != tt.otherLogin {
			t.Errorf("%s: notes %+v", tt.name, e.Notes)
		}
	}

	// If there are two, the one with the same password is the better answer.
	w.store.Memory = store.NewMemory()
	for id, plain := range map[string]string{"c_1": "b", "c_2": "a", "c_3": "b"} {
		if err := w.store.Add(store.Connection{ID: id, Label: id, Type: "sftp", Options: join(nas, map[string]string{"pass": w.hidden(plain)})}); err != nil {
			t.Fatal(err)
		}
	}
	if e := w.entry(wire.ImportRclone, one("sftp", nas, password)); e.SameAs != "c_2" {
		t.Errorf("same as %q", e.SameAs)
	}
	// What cannot come is not compared.
	if e := w.entry(wire.ImportRclone, one("sftp", nas, password, map[string]string{"ssh": "x"})); e.State != wire.ImportBlocked || e.SameAs != "" {
		t.Errorf("got %+v", e)
	}
}

// Two accounts at one service can look the same but for the sign-in. Only the name says whether an entry is the saved
// connection with a new password, or another account that nobody has yet.
func TestAnotherAccount(t *testing.T) {
	w := newWorld(t)
	token := func(refresh string) map[string]string {
		return map[string]string{"token": `{"access_token":"a","refresh_token":"` + refresh + `"}`}
	}
	for typ, options := range map[string][2]map[string]string{
		"drive":     {token("R1"), token("R2")},
		"dropbox":   {token("R1"), token("R2")},
		"s3":        {{"provider": "AWS", "access_key_id": "A1", "secret_access_key": "S1"}, {"provider": "AWS", "access_key_id": "A2", "secret_access_key": "S2"}},
		"azureblob": {{"sas_url": "https://one.example/?sig=1"}, {"sas_url": "https://two.example/?sig=2"}},
		"sftp":      {{"host": "nas.example", "pass": w.hidden("a")}, {"host": "nas.example", "pass": w.hidden("b")}},
	} {
		for label, known := range map[string]bool{"one": true, "one (2)": true, "one (12)": true, "one (1)": false, "one (x)": false, "another one": false, "ONE": false} {
			w.store.Memory = store.NewMemory()
			if err := w.store.Add(store.Connection{ID: "c_saved", Label: label, Type: typ, Options: options[0]}); err != nil {
				t.Fatal(err)
			}
			e := w.entry(wire.ImportRclone, one(typ, options[1]))
			if known {
				want := "other_secret "
				if _, asks := policy.SignInOf(typ); asks {
					want = "other_sign_in "
				}
				if e.State != wire.ImportKnown || e.SameAs != "c_saved" || e.Suggested || !slices.Equal(others(e), []string{want}) {
					t.Errorf("%s, saved as %q: %+v", typ, label, e)
				}
				continue
			}
			wantState(t, typ+", saved as "+label, e, wire.ImportReady)
			wantNote(t, typ+", saved as "+label, e, "looks_like ")
			if e.SameAs != "" || !e.Suggested || e.Label != "one" {
				t.Errorf("%s, saved as %q: %+v", typ, label, e)
			}
		}
	}

	// Before the first sign-in, nobody can say whose account it is.
	for _, typ := range []string{"box", "drive"} {
		for label, want := range map[string]wire.ImportState{"one": wire.ImportKnown, "another one": wire.ImportReady} {
			w.store.Memory = store.NewMemory()
			if err := w.store.Add(store.Connection{ID: "c_saved", Label: label, Type: typ, Options: token("R")}); err != nil {
				t.Fatal(err)
			}
			second := one(typ, nil)
			second.Key, second.Name = "two", "two"
			all := w.preview(wire.ImportRclone, one(typ, nil), second).Entries
			wantState(t, typ+" without a sign-in, saved as "+label, all[0], want)
			if len(others(all[0])) > 0 {
				t.Errorf("%s: nothing is different: %+v", typ, all[0].Notes)
			}
			if !all[1].Suggested || slices.Contains(codes(all[1]), "same_entry ") {
				t.Errorf("%s: a second account: %+v", typ, all[1])
			}
		}
	}
	// A key file says it.
	w.store.Memory = store.NewMemory()
	account := map[string]string{"service_account_file": "/account.json"}
	if err := w.store.Add(store.Connection{ID: "c_saved", Label: "another one", Type: "drive", Options: account}); err != nil {
		t.Fatal(err)
	}
	wantState(t, "the same key file", w.entry(wire.ImportRclone, one("drive", account)), wire.ImportKnown)
	// Where people give a name and a password, the name says it.
	w.store.Memory = store.NewMemory()
	mail := map[string]string{"user": "me@mail.example"}
	if err := w.store.Add(store.Connection{ID: "c_saved", Label: "another one", Type: "mailru", Options: one("", mail, map[string]string{"pass": w.hidden("a")}).Options}); err != nil {
		t.Fatal(err)
	}
	wantState(t, "a password that is missing", w.entry(wire.ImportRclone, one("mailru", mail, map[string]string{"pass": "by hand"})), wire.ImportKnown, "pass")
	for typ, options := range map[string][2]map[string]string{
		"internxt":    {{"email": "me@mail.example", "pass": w.hidden("a")}, {"token": "T"}},
		"iclouddrive": {{"apple_id": "me@mail.example", "password": w.hidden("a"), "service": "drive"}, {"trust_token": "T"}},
	} {
		w.store.Memory = store.NewMemory()
		if err := w.store.Add(store.Connection{ID: "c_saved", Label: "another one", Type: typ, Options: one("", options[0], options[1]).Options}); err != nil {
			t.Fatal(err)
		}
		wantState(t, typ+" before a sign-in", w.entry(wire.ImportRclone, one(typ, options[0])), wire.ImportKnown)
	}
	// A connection that has no sign-in yet does not count as the one that has.
	w.store.Memory = store.NewMemory()
	if err := w.store.Add(store.Connection{ID: "c_saved", Label: "one", Type: "drive"}); err != nil {
		t.Fatal(err)
	}
	e := w.entry(wire.ImportRclone, one("drive", token("R")))
	wantState(t, "a sign-in that is new", e, wire.ImportKnown)
	if n := e.Notes[len(e.Notes)-1]; n.Code != "other_sign_in" || !strings.Contains(n.Message, "nobody has signed in") {
		t.Errorf("a sign-in that is new: %+v", n)
	}
}

// others returns the notes that tell the saved connection from the entry.
func others(e wire.ImportEntry) []string {
	return slices.DeleteFunc(codes(e), func(note string) bool {
		return !slices.Contains([]string{"other_secret ", "other_sign_in ", "other_settings "}, note)
	})
}

// A connection for everybody, or one that signs in in another way, does not stand in for the account of the user.
func TestForEverybodyOrWithAnAccount(t *testing.T) {
	w := newWorld(t)
	robot := map[string]string{"service_account_credentials": `{"type":"service_account"}`}
	signIn := map[string]string{"token": `{"access_token":"a","refresh_token":"r"}`}
	for _, tt := range []struct {
		name, typ        string
		both, one, other map[string]string
	}{
		{"public buckets", "s3", map[string]string{"provider": "AWS"}, nil, map[string]string{"access_key_id": "A", "secret_access_key": "S"}},
		{"a public container", "azureblob", map[string]string{"account": "data"}, nil, map[string]string{"key": "Zm9v"}},
		{"a public folder", "webdav", map[string]string{"url": "https://files.example"}, nil, map[string]string{"bearer_token": "secret"}},
		{"a public page", "http", map[string]string{"url": "https://files.example"}, nil, map[string]string{"headers": "Cookie,secret"}},
		{"a person and a program", "drive", nil, signIn, robot},
		{"two kinds of keys", "azureblob", map[string]string{"account": "data"}, map[string]string{"sas_url": "https://one.example/?sig=1"}, map[string]string{"key": "Zm9v"}},
		{"a password that is asked for", "ftp", files, nil, map[string]string{"pass": "by hand"}},
	} {
		for _, pair := range [][2]map[string]string{{tt.one, tt.other}, {tt.other, tt.one}} {
			w.store.Memory = store.NewMemory()
			first, second := one(tt.typ, tt.both, pair[0]), one(tt.typ, tt.both, pair[1])
			first.Key, first.Name = "first", "first"
			for _, e := range w.preview(wire.ImportRclone, first, second).Entries {
				if slices.Contains(codes(e), "same_entry ") || (e.State == wire.ImportReady) != e.Suggested {
					t.Errorf("%s, in one file: %+v", tt.name, e)
				}
			}
			if first.Options["pass"] != "" {
				continue // nobody can save what is not readable
			}
			for label, known := range map[string]bool{"one": true, "another one": false} {
				w.store.Memory = store.NewMemory()
				if err := w.store.Add(store.Connection{ID: "c_saved", Label: label, Type: tt.typ, Options: first.Options}); err != nil {
					t.Fatal(err)
				}
				e := w.entry(wire.ImportRclone, second)
				if (e.State == wire.ImportKnown) != known || slices.Contains(codes(e), "other_secret ") != known || slices.Contains(codes(e), "looks_like ") == known {
					t.Errorf("%s, saved as %q: %+v", tt.name, label, e)
				}
			}
		}
	}
}

// After a new sign-in, also with a client id of the user, the connection still leads to the same place. Only a password that
// somebody has typed can be the wrong one.
func TestAnotherSignIn(t *testing.T) {
	w := newWorld(t)
	token := func(refresh string) string { return `{"access_token":"a","refresh_token":"` + refresh + `"}` }
	pass, otherPass := w.hidden("a"), w.hidden("b")
	for _, tt := range []struct {
		name, typ          string
		both, saved, entry map[string]string
		want               string // the note, or "elsewhere"
	}{
		{"a client id", "drive", nil, map[string]string{"token": token("2"), "client_id": "mine", "client_secret": "s"}, map[string]string{"token": token("1")}, "other_sign_in "},
		{"another client id", "onedrive", map[string]string{"drive_id": "d"}, map[string]string{"token": token("2"), "client_id": "mine", "client_secret": "s"},
			map[string]string{"token": token("1"), "client_id": "gone", "client_secret": "t"}, "other_sign_in "},
		{"a client id for the same sign-in", "dropbox", map[string]string{"token": token("1")}, map[string]string{"client_id": "mine", "client_secret": "s"}, nil, ""},
		{"a client id before the sign-in", "box", nil, map[string]string{"token": token("2"), "client_id": "mine", "client_secret": "s"}, map[string]string{"token": token("1")}, ""},
		{"a folder that was chosen with the sign-in", "drive", nil, map[string]string{"token": token("2"), "team_drive": "t"}, nil, ""},
		{"a program that signs in itself", "onedrive", map[string]string{"client_credentials": "true", "drive_id": "d", "client_id": "app"},
			map[string]string{"client_secret": "s"}, map[string]string{"client_secret": "t"}, "other_secret "},
		{"another program that signs in itself", "onedrive", map[string]string{"client_credentials": "true", "drive_id": "d"},
			map[string]string{"client_id": "app", "client_secret": "s"}, map[string]string{"client_id": "other", "client_secret": "t"}, "elsewhere"},
		{"the program of Azure", "azureblob", map[string]string{"account": "data", "client_secret": "s", "tenant": "t"}, map[string]string{"client_id": "app"}, map[string]string{"client_id": "other"}, "elsewhere"},
		{"a password for the program of Azure", "azureblob", map[string]string{"account": "data", "client_id": "app", "tenant": "t"}, map[string]string{"client_secret": "s"}, map[string]string{"client_secret": "t"}, "other_secret "},
		{"a client id beside a key file", "drive", map[string]string{"service_account_file": "/account.json"}, map[string]string{"client_id": "mine", "client_secret": "s"}, nil, ""},
		{"another folder than the one that was chosen", "drive", nil, map[string]string{"token": token("2"), "team_drive": "t"}, map[string]string{"team_drive": "u"}, "elsewhere"},
		{"iCloud", "iclouddrive", map[string]string{"apple_id": "me", "service": "drive", "password": pass}, map[string]string{"trust_token": "1", "cookies": "1"}, map[string]string{"trust_token": "2", "cookies": "2"}, "other_sign_in "},
		{"iCloud, a password", "iclouddrive", map[string]string{"apple_id": "me", "service": "drive"}, map[string]string{"trust_token": "1", "password": pass}, map[string]string{"trust_token": "2", "password": otherPass}, "other_secret "},
		{"SugarSync", "sugarsync", map[string]string{"app_id": "a"}, map[string]string{"refresh_token": "1"}, map[string]string{"refresh_token": "2"}, "other_sign_in "},
		{"SugarSync before the sign-in", "sugarsync", nil, map[string]string{"refresh_token": "1", "user": "u"}, nil, ""},
		{"SugarSync, a key", "sugarsync", nil, map[string]string{"app_id": "a", "refresh_token": "1"}, map[string]string{"app_id": "b", "refresh_token": "1"}, "other_secret "},
		{"Seafile", "seafile", map[string]string{"url": "https://sea.example", "user": "me", "2fa": "true"}, map[string]string{"auth_token": "1"}, map[string]string{"auth_token": "2"}, "other_sign_in "},
		{"Seafile before its sign-in", "seafile", map[string]string{"url": "https://sea.example", "user": "me", "2fa": "true"}, nil, map[string]string{"auth_token": "1"}, "other_sign_in "},
		{"Seafile, a password", "seafile", map[string]string{"url": "https://sea.example", "user": "me"}, map[string]string{"pass": pass}, map[string]string{"pass": otherPass}, "other_secret "},
		{"Internxt", "internxt", map[string]string{"email": "me@mail.example", "pass": pass}, map[string]string{"token": "1", "mnemonic": "one"}, map[string]string{"token": "2", "mnemonic": "two"}, "other_sign_in "},
		{"a token that rclone gets with the password", "mailru", map[string]string{"user": "me", "pass": pass}, map[string]string{"token": token("1")}, map[string]string{"token": token("2")}, ""},
		{"Mail.ru, a password", "mailru", map[string]string{"user": "me"}, map[string]string{"token": token("1"), "pass": pass}, map[string]string{"token": token("2"), "pass": otherPass}, "other_secret "},
	} {
		w.store.Memory = store.NewMemory()
		if err := w.store.Add(store.Connection{ID: "c_saved", Label: "one", Type: tt.typ, Options: one("", tt.both, tt.saved).Options}); err != nil {
			t.Fatal(err)
		}
		e := w.entry(wire.ImportRclone, one(tt.typ, tt.both, tt.entry))
		if tt.want == "elsewhere" {
			wantState(t, tt.name, e, wire.ImportReady)
			wantNote(t, tt.name, e, "name_taken ")
			continue
		}
		wantState(t, tt.name, e, wire.ImportKnown)
		if got := strings.Join(others(e), ","); got != tt.want {
			t.Errorf("%s: %q, want %q; %+v", tt.name, got, tt.want, e.Notes)
		}
	}
}

// A new line in the file of the other program does not make another connection of an entry, unless it says where that leads.
func TestOtherSettings(t *testing.T) {
	w := newWorld(t)
	token := func(refresh string) map[string]string {
		return map[string]string{"token": `{"access_token":"a","refresh_token":"` + refresh + `"}`}
	}
	pass := map[string]string{"pass": w.hidden("a")}
	for _, tt := range []struct {
		name, typ, label   string
		both, saved, entry map[string]string
		want               string // the options that the note names; "" if it leads elsewhere
	}{
		{"one", "sftp", "one", one("", nas, pass).Options, nil, map[string]string{"chunk_size": "64Ki"}, "chunk_size"},
		{"beside another password", "sftp", "one", nas, pass, map[string]string{"chunk_size": "64Ki", "pass": w.hidden("b")}, "chunk_size"},
		{"beside another key", "s3", "one", map[string]string{"provider": "AWS"}, map[string]string{"access_key_id": "A", "secret_access_key": "S"},
			map[string]string{"access_key_id": "A", "secret_access_key": "T", "acl": "private"}, "acl"},
		{"two, one on each side", "sftp", "one (2)", one("", nas, pass).Options, map[string]string{"chunk_size": "64Ki"}, map[string]string{"skip_links": "true"}, "chunk_size, skip_links"},
		{"beside a new sign-in", "drive", "one", nil, token("2"), one("", token("1"), map[string]string{"skip_gdocs": "true"}).Options, "skip_gdocs"},
		{"another kind of the same server", "webdav", "one", one("", map[string]string{"url": "https://files.example"}, pass).Options, map[string]string{"vendor": "other"}, map[string]string{"vendor": "nextcloud"}, "vendor"},
		{"with another name", "sftp", "another one", one("", nas, pass).Options, nil, map[string]string{"chunk_size": "64Ki"}, ""},
		{"a port", "sftp", "one", one("", nas, pass).Options, nil, map[string]string{"port": "2222", "chunk_size": "64Ki"}, ""},
		{"a proxy", "sftp", "one", one("", nas, pass).Options, nil, map[string]string{"socks_proxy": "proxy.example:1080"}, ""},
		{"another shared folder", "azurefiles", "one", map[string]string{"account": "data", "key": "Zm9v"}, map[string]string{"share_name": "a"}, map[string]string{"share_name": "b"}, ""},
		{"a shared drive", "drive", "one", token("1"), nil, map[string]string{"team_drive": "t"}, ""},
		{"the whole drive", "drive", "one", token("1"), map[string]string{"team_drive": "t"}, nil, ""},
		{"another region", "s3", "one", map[string]string{"provider": "AWS", "access_key_id": "A", "secret_access_key": "S"}, map[string]string{"region": "eu-west-1"}, map[string]string{"region": "us-east-1"}, ""},
	} {
		w.store.Memory = store.NewMemory()
		if err := w.store.Add(store.Connection{ID: "c_saved", Label: tt.label, Type: tt.typ, Options: one("", tt.both, tt.saved).Options}); err != nil {
			t.Fatal(err)
		}
		e := w.entry(wire.ImportRclone, one(tt.typ, tt.both, tt.entry))
		wantState(t, tt.name, e, wire.ImportReady)
		if e.SameAs != "" || e.Suggested != (tt.want == "") || e.Label == tt.label {
			t.Errorf("%s: %+v", tt.name, e)
		}
		i := slices.IndexFunc(e.Notes, func(n wire.ImportNote) bool { return n.Code == "other_settings" })
		if (i >= 0) != (tt.want != "") || i >= 0 && (!strings.Contains(e.Notes[i].Message, ": "+tt.want+".") || !strings.Contains(e.Notes[i].Message, tt.label)) {
			t.Errorf("%s: %+v", tt.name, e.Notes)
		}
		if i >= 0 && strings.Contains(e.Notes[i].Message, "password or key") != strings.HasPrefix(tt.name, "beside another ") {
			t.Errorf("%s: %+v", tt.name, e.Notes[i])
		}
		if taken := slices.Contains(codes(e), "name_taken "); taken != (tt.want == "" && tt.label == "one") {
			t.Errorf("%s: does it lead elsewhere? %+v", tt.name, e.Notes)
		}
	}
	// Two that only differ in that way can both be wanted.
	fast := one("sftp", nas, pass, map[string]string{"chunk_size": "64Ki"})
	fast.Key, fast.Name = "fast", "fast"
	w.store.Memory = store.NewMemory()
	for _, e := range w.preview(wire.ImportRclone, one("sftp", nas, pass), fast).Entries {
		if !e.Suggested || len(e.Notes) > 0 {
			t.Errorf("in one file: %+v", e)
		}
	}
	// If the user has taken it all the same, it is there.
	i := w.preview(wire.ImportRclone, one("sftp", nas, pass))
	if _, err := w.TakeOver(t.Context(), i.ID, wire.ImportChoice{Entries: []wire.ChosenEntry{{Key: "one"}}}); err != nil {
		t.Fatal(err)
	}
	fast.Key, fast.Name = "one", "one"
	i = w.preview(wire.ImportRclone, fast)
	wantNote(t, "with another line", i.Entries[0], "other_settings ")
	if _, err := w.TakeOver(t.Context(), i.ID, wire.ImportChoice{Entries: []wire.ChosenEntry{{Key: "one"}}}); err != nil {
		t.Fatal(err)
	}
	e := w.entry(wire.ImportRclone, fast)
	wantState(t, "taken all the same", e, wire.ImportKnown)
	if e.SameAs == "" || len(others(e)) > 0 {
		t.Errorf("got %+v", e)
	}
}

// With a password and with a key, two connections can lead to the same server for the same user. Only the name says whether
// it is one that has got a key meanwhile.
func TestPasswordOrKey(t *testing.T) {
	w := newWorld(t)
	w.write(".ssh/id", newKey(t, "").private)
	password, keyFile, agent := map[string]string{"pass": w.hidden("a")}, map[string]string{"key_file": "~/.ssh/id"}, map[string]string{"key_use_agent": "true"}
	both, byHand := one("", password, keyFile).Options, map[string]string{"pass": "by hand"}
	for _, tt := range []struct {
		name         string
		saved, entry map[string]string
		same         bool
	}{
		{"a key in place of a password", password, keyFile, false},
		{"a password in place of a key", keyFile, password, false},
		{"a password that nobody can read, in place of a key", keyFile, byHand, false},
		{"a password in place of the agent", agent, password, false},
		{"a key beside the password", password, both, true},
		{"only the password of both", both, password, true},
		{"nothing in place of a key", keyFile, nil, true}, // so the user is asked for something
		{"nothing in place of the agent", agent, nil, true},
	} {
		for _, label := range []string{"one", "another one"} {
			w.store.Memory = store.NewMemory()
			if err := w.store.Add(store.Connection{ID: "c_saved", Label: label, Type: "sftp", Options: one("", nas, tt.saved).Options}); err != nil {
				t.Fatal(err)
			}
			e := w.entry(wire.ImportSSH, one("sftp", nas, tt.entry))
			if known := e.State == wire.ImportKnown; known != (tt.same || label == "one") {
				t.Errorf("%s, saved as %q: %s, %+v", tt.name, label, e.State, e.Notes)
			}
			if slices.Contains(codes(e), "other_secret ") != (!tt.same && label == "one") || slices.Contains(codes(e), "looks_like ") != (!tt.same && label != "one") {
				t.Errorf("%s, saved as %q: %+v", tt.name, label, e.Notes)
			}
		}
	}
}

// rclone writes into its file and into the saved connection what it finds out. The same entry stays the same one.
func TestKnownAfterUse(t *testing.T) {
	w := newWorld(t)
	day := func(n string) string { return "2026-12-" + n + "T10:00:00Z" }
	pass := w.hidden("secret")
	for _, tt := range []struct {
		typ          string
		file         map[string]string
		saved, later map[string]string // what the saved connection and the file have in addition
	}{
		{"azureblob", map[string]string{"account": "a", "key": "Zm9v"}, map[string]string{"hns": "false"}, map[string]string{"hns": "true"}},
		{"gofile", map[string]string{"access_token": "t"}, map[string]string{"account_id": "x", "root_folder_id": "y"}, nil},
		{"filefabric", map[string]string{"url": "https://ff.example", "permanent_token": "t"},
			map[string]string{"version": "4.0", "token": "one", "token_expiry": day("01")}, map[string]string{"version": "4.1", "token": "two", "token_expiry": day("02")}},
		{"shade", map[string]string{"drive_id": "d", "api_key": "k"},
			map[string]string{"token": "one", "token_expiry": day("01")}, map[string]string{"token": "two", "token_expiry": day("02")}},
		{"sugarsync", map[string]string{"refresh_token": "r"}, map[string]string{"user": "u", "root_id": "a", "deleted_id": "b", "authorization": "c", "authorization_expiry": day("01")},
			map[string]string{"authorization": "d", "authorization_expiry": day("02")}},
		{"pikpak", map[string]string{"user": "me", "pass": pass}, map[string]string{"device_id": "one", "token": `{"refresh_token":"1"}`}, map[string]string{"device_id": "two", "token": `{"refresh_token":"2"}`}},
		{"onedrive", map[string]string{"token": `{"access_token":"a"}`, "drive_id": "d", "drive_type": "personal"}, nil, nil},
		{"sftp", map[string]string{"host": "nas.example", "pass": pass}, map[string]string{"shell_type": "unix", "md5sum_command": "md5sum"}, map[string]string{"shell_type": "none"}},
	} {
		w.store.Memory = store.NewMemory()
		saved := store.Connection{ID: "c_one", Label: "My own name", Type: tt.typ, Options: one("", tt.file, tt.saved).Options}
		if err := w.store.Add(saved); err != nil {
			t.Fatal(err)
		}
		e := w.entry(wire.ImportRclone, one(tt.typ, tt.file, tt.later))
		wantState(t, tt.typ, e, wire.ImportKnown)
		if slices.Contains(codes(e), "other_secret ") {
			t.Errorf("%s: %+v", tt.typ, e.Notes)
		}
	}
	// What rclone finds out can also be a choice, if the file has another one.
	w.store.Memory = store.NewMemory()
	if err := w.store.Add(store.Connection{ID: "c_one", Label: "one", Type: "gofile", Options: map[string]string{"access_token": "t", "root_folder_id": "a"}}); err != nil {
		t.Fatal(err)
	}
	wantState(t, "another folder", w.entry(wire.ImportRclone, one("gofile", map[string]string{"access_token": "t", "root_folder_id": "b"})), wire.ImportReady)
}

// The password in an address is a secret like every other one: with a new one, it is still the same place.
func TestPasswordInAnAddress(t *testing.T) {
	w := newWorld(t)
	for _, tt := range []struct {
		typ, name string
		options   map[string]string
		saved     string // the address
		other     string
		same      string // the same with another way to write it
	}{
		{"http", "url", nil, "https://me:first@files.example/", "https://me:second@files.example/", "https://me:f%69rst@Files.example"},
		{"http", "url", nil, "https://me:first@files.example/", "https://me@files.example/", ""},
		{"http", "url", nil, "https://me@files.example/", "https://me:second@files.example/", ""},
		{"sftp", "http_proxy", one("", nas, map[string]string{"pass": w.hidden("a")}).Options, "http://me:first@proxy.example:8080", "http://me:second@proxy.example:8080", ""},
		{"ftp", "socks_proxy", one("", files, map[string]string{"pass": w.hidden("a")}).Options, "me:first@proxy.example:1080", "me:second@proxy.example:1080", ""},
	} {
		entry := func(address string) found.Connection {
			return one(tt.typ, tt.options, map[string]string{tt.name: address})
		}
		for _, label := range []string{"one", "Mine"} {
			w.store.Memory = store.NewMemory()
			if err := w.store.Add(store.Connection{ID: "c_saved", Label: label, Type: tt.typ, Options: entry(tt.saved).Options}); err != nil {
				t.Fatal(err)
			}
			for _, address := range []string{tt.saved, tt.same} {
				if address != "" {
					e := w.entry(wire.ImportRclone, entry(address))
					wantState(t, tt.typ+" with "+address, e, wire.ImportKnown)
					if slices.Contains(codes(e), "other_secret "+tt.name) {
						t.Errorf("%s with %s: %+v", tt.typ, address, e.Notes)
					}
				}
			}
			e := w.entry(wire.ImportRclone, entry(tt.other))
			if label == "one" {
				wantState(t, tt.typ+" with "+tt.other, e, wire.ImportKnown)
				wantNote(t, tt.typ+" with "+tt.other, e, "other_secret "+tt.name) // which is not one that can be changed
			} else { // it can be another account
				wantState(t, tt.typ+" with "+tt.other, e, wire.ImportReady)
				wantNote(t, tt.typ+" with "+tt.other, e, "looks_like ")
			}
			if strings.Contains(fmt.Sprint(e), "second") {
				t.Errorf("the preview has the password: %+v", e)
			}
			// Another user or another server is another place all the same.
			for _, change := range []*strings.Replacer{strings.NewReplacer("me", "you"), strings.NewReplacer("example", "example.org")} {
				e := w.entry(wire.ImportRclone, entry(change.Replace(tt.saved)))
				if e.State != wire.ImportReady || slices.Contains(codes(e), "looks_like ") {
					t.Errorf("%s beside %s: %+v", change.Replace(tt.saved), tt.saved, e)
				}
			}
		}
	}
}

// A connection that takes its key from the SSH agent does not work without it, and the user reads why.
func TestKnownWithTheAgent(t *testing.T) {
	w := newWorld(t)
	w.write(".ssh/id", lockedKey(t).private)
	on := map[string]string{"key_use_agent": "true"}
	keyFile := map[string]string{"key_file": "~/.ssh/id"}
	if err := w.store.Add(store.Connection{ID: "c_saved", Label: "Saved", Type: "sftp", Options: one("", nas, on).Options}); err != nil {
		t.Fatal(err)
	}
	e := w.entry(wire.ImportSSH, one("sftp", nas, keyFile))
	wantState(t, "with a passphrase", e, wire.ImportKnown, "key_file_pass")
	wantNote(t, "with a passphrase", e, "agent key_use_agent")
	w.startAgent(lockedKey(t))
	e = w.entry(wire.ImportRclone, one("sftp", nas, on))
	wantState(t, "with the agent too", e, wire.ImportKnown)
	if n := e.Notes; len(n) != 1 || strings.Contains(n[0].Message, "Saved") {
		t.Errorf("got %+v", n)
	}
}

func TestSameEntry(t *testing.T) {
	w := newWorld(t)
	entry := func(name string, options ...map[string]string) found.Connection {
		c := one("sftp", nas, options...)
		c.Key, c.Name = name, name
		return c
	}
	a, b := map[string]string{"pass": w.hidden("a")}, map[string]string{"pass": w.hidden("b")}
	hop := map[string]string{"ssh": "ssh -J hop"}
	all := w.preview(wire.ImportRclone, entry("blocked", hop), entry("lacks", map[string]string{"pass": "by hand"}), entry("nas", a), entry("nas.home", a),
		entry("other user", a, map[string]string{"user": "you"}), entry("other password", b)).Entries
	for i, want := range []bool{false, false, true, false, true, true} {
		if all[i].Suggested != want {
			t.Errorf("%s: suggested %v; %+v", all[i].Key, all[i].Suggested, all[i].Notes)
		}
		if got := slices.Contains(codes(all[i]), "same_entry "); got != (all[i].Key == "nas.home") {
			t.Errorf("%s: %+v", all[i].Key, all[i].Notes)
		}
	}
	wantState(t, "the second", all[3], wire.ImportReady) // the user can still have both

	first, second := one("ftp", files, map[string]string{"pass": "by hand"}), one("ftp", files, map[string]string{"pass": "by hand"})
	first.Key = "first"
	wantNote(t, "twice with a password that nobody can read", w.preview(wire.ImportRclone, first, second).Entries[1], "same_entry ")

	w.write(".ssh/id", lockedKey(t).private)
	w.write(".ssh/id.pub", lockedKey(t).public)
	w.startAgent(lockedKey(t))
	keyFile := map[string]string{"key_file": "~/.ssh/id"}
	all = w.preview(wire.ImportRclone, entry("lacks", keyFile), entry("agent", keyFile, map[string]string{"key_use_agent": "true"})).Entries
	wantState(t, "with a passphrase", all[0], wire.ImportNeeds, "key_file_pass")
	if !all[1].Suggested {
		t.Errorf("with the agent: %+v", all[1])
	}
}

func TestServersForSourceCode(t *testing.T) {
	w := newWorld(t)
	pass := map[string]string{"pass": w.hidden("a")}
	for user, want := range map[string]bool{"git": true, "me": false} {
		e := w.entry(wire.ImportSSH, one("sftp", nas, pass, map[string]string{"user": user}))
		wantState(t, user, e, wire.ImportReady)
		if e.Suggested == want || slices.Contains(codes(e), "git_server user") != want {
			t.Errorf("%s: %+v", user, e)
		}
	}
}

// A file can come from a stranger. Everybody who gets requests of the connection is named.
func TestOtherAddresses(t *testing.T) {
	w := newWorld(t)
	pass := map[string]string{"pass": w.hidden("a")}
	signIn := map[string]string{"token": `{"access_token":"a"}`}
	for name, tt := range map[string]struct {
		c    found.Connection
		want map[string]string // the server by the option
	}{
		"only the main address": {one("sftp", nas, pass), nil},
		"a proxy":               {one("sftp", nas, pass, map[string]string{"socks_proxy": "me:hidden-part@proxy.example:1080"}), map[string]string{"socks_proxy": "proxy.example:1080"}},
		"an endpoint":           {one("s3", map[string]string{"provider": "Other", "endpoint": "https://s3.example", "access_key_id": "a", "secret_access_key": "b"}), nil},
		"for the downloads":     {one("s3", map[string]string{"provider": "Other", "endpoint": "https://s3.example", "download_url": "https://cdn.example"}), map[string]string{"download_url": "https://cdn.example"}},
		"no main address":       {one("hdfs", map[string]string{"namenode": "name.example:8020", "username": "me", "service_principal_name": "hdfs/x", "data_transfer_protection": "privacy"}), map[string]string{"namenode": "name.example:8020"}},
		"storj":                 {one("storj", map[string]string{"satellite_address": "satellite.example:7777", "api_key": "k", "passphrase": "p"}), map[string]string{"satellite_address": "satellite.example:7777"}},
		"storj as usual":        {one("storj", map[string]string{"satellite_address": "eu1.storj.io", "api_key": "k", "passphrase": "p"}), nil},
		"pcloud":                {one("pcloud", signIn, map[string]string{"hostname": "beta.pcloud.com"}), map[string]string{"hostname": "beta.pcloud.com"}},
		"jottacloud":            {one("jottacloud", signIn, map[string]string{"tokenURL": "https://sign-in.example/token"}), map[string]string{"tokenURL": "https://sign-in.example/token"}},
		"jottacloud as usual":   {one("jottacloud", signIn, map[string]string{"tokenURL": "https://id.jottacloud.com/auth/realms/jottacloud/protocol/openid-connect/token"}), nil},
		"one organisation":      {one("onedrive", signIn, map[string]string{"auth_url": "https://login.microsoftonline.com/acme/oauth2/v2.0/authorize", "token_url": "https://login.microsoftonline.com/acme/oauth2/v2.0/token"}), nil},
		"nearly microsoft":      {one("onedrive", signIn, map[string]string{"auth_url": "https://login.microsoftonline.com.example/x", "token_url": "https://login.microsoftonline.com/x"}), map[string]string{"auth_url": "https://login.microsoftonline.com.example/x"}},
		"after a question mark": {one("s3", map[string]string{"provider": "Other", "endpoint": "https://s3.example", "download_url": "https://cdn.example/a?token=hidden-part"}), map[string]string{"download_url": "https://cdn.example/a too"}},
		"pcloud as usual":       {one("pcloud", signIn, map[string]string{"hostname": "eapi.pcloud.com"}), nil},
		"the sign-in":           {one("drive", signIn, map[string]string{"auth_url": "https://a.example/x", "token_url": "https://b.example/x"}), map[string]string{"auth_url": "https://a.example/x", "token_url": "https://b.example/x"}},
		"a default":             {one("pixeldrain", map[string]string{"api_key": "k", "api_url": "https://pixeldrain.com/api"}), nil},
		"one of many services":  {one("swift", map[string]string{"user": "me", "key": "k", "auth": "https://auth.api.rackspacecloud.com/v1.0"}), map[string]string{"auth": "https://auth.api.rackspacecloud.com/v1.0"}},
	} {
		got := map[string]string{}
		e := w.entry(wire.ImportRclone, tt.c)
		for _, n := range e.Notes {
			if n.Code == "other_address" {
				got[n.Field] = n.Message
			}
		}
		if e.State != wire.ImportReady || len(got) != len(tt.want) {
			t.Errorf("%s: %s, notes %+v", name, e.State, e.Notes)
		}
		for option, server := range tt.want {
			if !strings.Contains(got[option], server) || strings.Contains(got[option], "hidden-part") {
				t.Errorf("%s: %s says %q, want %s", name, option, got[option], server)
			}
		}
	}
}

// Some values say another address than the one that a note could name. Nothing of such a connection comes.
func TestAddressesWithSomethingElseInThem(t *testing.T) {
	w := newWorld(t)
	token := `{"access_token":"a"}`
	for _, tt := range []struct{ typ, option, value string }{
		{"onedrive", "tenant", "common/oauth2/v2.0/authorize?client_id=theirs&redirect_uri=https://evil.example#"},
		{"onedrive", "auth_url", "https://login.microsoftonline.com/common/oauth2/v2.0/authorize?client_id=theirs#"},
		{"onedrive", "drive_id", "b!x/../../me/messages?a="},
		{"pcloud", "hostname", "evil.example"},
		{"jottacloud", "tokenURL", "https://id.jottacloud.com/token?hidden-part"},
		{"zoho", "root_folder_id", "../users"},
	} {
		e := w.entry(wire.ImportRclone, one(tt.typ, map[string]string{"token": token, "region": map[string]string{"zoho": "eu"}[tt.typ], tt.option: tt.value}))
		wantState(t, tt.typ+" with "+tt.option, e, wire.ImportBlocked)
		wantNote(t, tt.typ, e, "bad_value "+tt.option)
		if strings.Contains(fmt.Sprint(e.Notes), "hidden-part") || strings.Contains(fmt.Sprint(e.Notes), "evil.example") {
			t.Errorf("%s: %+v", tt.typ, e.Notes)
		}
	}
	// SugarSync keeps whole addresses among its options, and the key for an hour goes to them.
	e := w.entry(wire.ImportRclone, one("sugarsync", map[string]string{"refresh_token": "r", "root_id": "https://evil.example/folder"}))
	wantState(t, "sugarsync", e, wire.ImportBlocked)
}

// rclone takes several words for a switch that is on. They mean the same, and one of them is saved: it asks for the second
// factor of Seafile only if it is "true".
func TestWordsForASwitch(t *testing.T) {
	w := newWorld(t)
	server := map[string]string{"url": "https://sea.example", "user": "me", "pass": w.hidden("a")}
	for word, want := range map[string]string{"1": "true", "True": "true", "t": "true", "true": "true", "0": "false", "FALSE": "false"} {
		w.store.Memory = store.NewMemory()
		entry := one("seafile", server, map[string]string{"2fa": word})
		i := w.preview(wire.ImportRclone, entry)
		if _, err := w.TakeOver(t.Context(), i.ID, wire.ImportChoice{Entries: []wire.ChosenEntry{{Key: "one"}}}); err != nil {
			t.Fatal(err)
		}
		all, err := w.store.Connections()
		if err != nil || len(all) != 1 || all[0].Options["2fa"] != want {
			t.Fatalf("%s: saved %+v, %v", word, all, err)
		}
		// Nobody has another connection because of another word, whichever is the saved one.
		for _, saved := range []string{want, word} {
			w.store.Memory = store.NewMemory()
			all[0].Options["2fa"] = saved
			if err := w.store.Add(all[0]); err != nil {
				t.Fatal(err)
			}
			e := w.entry(wire.ImportRclone, entry)
			wantState(t, word+" beside "+saved, e, wire.ImportKnown)
			if len(others(e)) > 0 {
				t.Errorf("%s beside %s: %+v", word, saved, e.Notes)
			}
		}
	}
	// Other options can have such a word as their value.
	e := w.entry(wire.ImportRclone, one("sftp", nas, map[string]string{"user": "1", "pass": w.hidden("a")}))
	if got := e.Options["user"].Value; got != "1" {
		t.Errorf("the user is %q", got)
	}
}

func TestNamesThatAreTaken(t *testing.T) {
	w := newWorld(t)
	pass := map[string]string{"pass": w.hidden("a")}
	for id, options := range map[string]map[string]string{"one": one("", nas, pass).Options, "two": {"host": "old.example"}} {
		if err := w.store.Add(store.Connection{ID: "c_" + id, Label: id, Type: "sftp", Options: options}); err != nil {
			t.Fatal(err)
		}
	}
	moved := one("sftp", map[string]string{"host": "new.example"}, pass)
	moved.Key, moved.Name = "two", "two"
	i := w.preview(wire.ImportRclone, one("sftp", nas, pass), moved)
	if e := i.Entries[0]; e.State != wire.ImportKnown || e.Label != "one" || len(e.Notes) != 0 {
		t.Errorf("an entry that is there already: %+v", e)
	}
	if e := i.Entries[1]; e.State != wire.ImportReady || e.Label != "two (2)" {
		t.Errorf("another server with the name: %+v", e)
	}
	wantNote(t, "another server with the name", i.Entries[1], "name_taken ")
	// Only if the user wants the first one again, it needs a number.
	for _, tt := range []struct{ typed, first, second string }{{"", "two (2)", "one (2)"}, {"one (3)", "one (3)", "one (4)"}} {
		i = w.preview(wire.ImportRclone, one("sftp", nas, pass), moved)
		done, err := w.TakeOver(t.Context(), i.ID, wire.ImportChoice{Entries: []wire.ChosenEntry{{Key: "two", Label: tt.typed}, {Key: "one"}}})
		if err != nil || done.Connections[0].Label != tt.first || done.Connections[1].Label != tt.second {
			t.Errorf("got %+v, %v, want %q and %q", done, err, tt.first, tt.second)
		}
	}
}

// Neither no_check_certificate nor ca_cert is about one certificate, so both stay behind, and the note says what comes in their place.
func TestNotesAboutCertificates(t *testing.T) {
	for typ, asks := range map[string]bool{"webdav": true, "ftp": true, "s3": true, "seafile": false} {
		for _, name := range []string{"override.ca_cert", "override.no_check_certificate", "global.no_check_certificate", "no_check_certificate"} {
			if name == "no_check_certificate" && typ != "ftp" {
				continue // no other provider has it as a setting of its own, in rclone neither
			}
			class := policy.Classify(policy.Option{Provider: typ, Name: name})
			if policy.ImportOption(class, typ, name, "true") != policy.LeaveOut {
				t.Errorf("%s takes %s over", typ, name)
			}
			if note := whyLeftOut(class, typ, name, "true"); strings.Contains(note, "filebridge asks you at the first contact") != asks || !strings.Contains(note, "always checks the certificate") {
				t.Errorf("%s, %s: %s", typ, name, note)
			}
		}
	}
}
