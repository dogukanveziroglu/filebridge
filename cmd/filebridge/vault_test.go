package main

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

var (
	aVault   = wire.Look{State: wire.LookVault, Format: 8}
	unlocked = wire.Connection{ID: "c_v", Label: "Photos", Type: "cryptomator", BuildsOn: []wire.Reference{{Connection: "c_1", Path: "vault"}}, Vault: &wire.Vault{Remembered: true}}
	locked   = wire.Connection{ID: "c_busy", Label: "Letters", Type: "cryptomator", BuildsOn: []wire.Reference{{Connection: "c_1", Path: "letters"}}, Vault: &wire.Vault{Locked: true}}
	aServer  = wire.Connection{ID: "c_1", Label: "NAS", Type: "sftp"}
)

// The same command that encrypts a folder opens a vault of Cryptomator, and says what of it means nothing there.
func TestEncryptOpensAVault(t *testing.T) {
	for name, test := range map[string]struct {
		input  string
		args   []string
		code   int
		text   string // on the standard error, or on the output if it is ok
		remain bool   // the passphrase is saved
	}{
		"its passphrase":   {"open sesame\n", []string{"--secret", "password"}, exitOK, "Added c_new (vault)", true},
		"not saved":        {"open sesame\n", []string{"--secret", "password", "--no-save"}, exitOK, "unlock --no-save c_new", false},
		"nobody types it":  {"", nil, exitUsage, "--secret password", false},
		"two passwords":    {"a\nb\n", []string{"--secret", "password", "--secret", "password2"}, exitUsage, "only one passphrase", false},
		"a sheet":          {"a\n", []string{"--secret", "password", "--sheet", "sheet.txt"}, exitUsage, "no recovery sheet", false},
		"readable names":   {"a\n", []string{"--secret", "password", "--readable-names"}, exitUsage, "stay encrypted", false},
		"names, not saved": {"a\n", []string{"--secret", "password", "--readable-names", "--no-save"}, exitUsage, "stay encrypted", false},
	} {
		f := startWithVault(t, aVault)
		f.recovery = nil
		r := f.run(t, test.input, append([]string{"encrypt", "c_1:a/vault"}, test.args...)...)
		if r.code != test.code || !strings.Contains(r.out+r.errOut, test.text) || strings.Contains(r.out+r.errOut, "sesame") {
			t.Errorf("%s: %+v", name, r)
		}
		if test.code != exitOK {
			if f.created != nil {
				t.Errorf("%s: created %+v", name, f.created)
			}
			continue
		}
		if n := f.created; n == nil || n.Type != "cryptomator" || !maps.Equal(n.Options, map[string]string{"password": "open sesame"}) || n.MakePassword || n.Remember == nil || *n.Remember != test.remain ||
			!slices.Equal(n.BuildsOn, []wire.Reference{{Connection: "c_1", Path: "a/vault"}}) {
			t.Errorf("%s: created %+v", name, n)
		}
	}

	// "--no-save" is only for a vault: the password of an encrypted folder is always saved, and nobody may believe otherwise.
	f := startWithVault(t, wire.Look{State: wire.LookEmpty})
	if r := f.run(t, "x\n", "encrypt", "c_1:a", "--secret", "password", "--no-save"); r.code != exitUsage || f.created != nil {
		t.Errorf("--no-save without a vault: %+v, created %+v", r, f.created)
	}
}

func TestLockAndUnlock(t *testing.T) {
	f := startFake(t)
	f.listed = []wire.Connection{aServer, unlocked, locked}
	is := func(name string, r result, code int, texts ...string) {
		t.Helper()
		if r.code != code {
			t.Errorf("%s: %+v", name, r)
		}
		contains(t, name, r.out+r.errOut, texts...)
	}
	is("a lock", f.run(t, "", "lock", "Photos"), exitOK, "“Photos” is locked. Unlock it with: ", "unlock c_v")
	is("a lock while somebody reads", f.run(t, "", "lock", "Letters"), exitError, "still reads", "lock --anyway c_busy")
	is("a lock anyway", f.run(t, "", "lock", "--anyway", "Letters"), exitOK, "is locked", "!still reads")
	is("a wrong passphrase", f.run(t, "wrong\n", "unlock", "Photos"), exitError, "not the passphrase", "!wrong\n")
	is("an unlock", f.run(t, "open sesame\n", "unlock", "Photos"), exitOK, "“Photos” is unlocked.", "!sesame")
	is("no vault", f.run(t, "x\n", "unlock", "NAS"), exitUsage, "“NAS” is no vault of Cryptomator")
	is("no vault to lock", f.run(t, "", "lock", "NAS"), exitUsage, "“NAS” is no vault of Cryptomator")
	is("the list", f.run(t, "", "connections"), exitOK, "VAULT", "open", "locked")

	// Without one there is no column for them.
	f.listed = []wire.Connection{aServer}
	is("a list without vaults", f.run(t, "", "connections"), exitOK, "!VAULT")

	// What says that a vault is locked also says how to go on, and with which connection, also through another one.
	f.listed = []wire.Connection{aServer, locked}
	f.noList = wire.Errorf(wire.CodeLocked, "“Letters” is locked.")
	f.noList.(*wire.Error).Details = &wire.Details{Connection: "c_busy"}
	is("a list in a locked vault", f.run(t, "", "ls", "Letters:"), exitError, "is locked", "unlock --no-save c_busy")
}
