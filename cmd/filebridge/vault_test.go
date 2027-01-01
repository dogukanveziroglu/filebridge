package main

import (
	"encoding/base64"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func TestNewVault(t *testing.T) {
	const typed = "keep this passphrase in a safe place"
	f := startWithVault(t, wire.Look{State: wire.LookEmpty})
	f.recovery = &wire.Recovery{VaultBackup: []byte("protected keys")}
	backup := filepath.Join(t.TempDir(), "keys.zip")
	r := f.run(t, typed+"\n", "encrypt", "c_1:a/vault", "--new-vault", "--secret", "password", "--no-save", "--backup", backup, "--json")
	var made wire.Created
	if r.code != exitOK || r.errOut != "" || json.Unmarshal([]byte(r.out), &made) != nil || made.ID != "c_new" || made.Recovery != nil {
		t.Fatalf("%+v", r)
	}
	contains(t, "output", r.out, "!"+typed, "!"+base64.StdEncoding.EncodeToString(f.recovery.VaultBackup))
	if n := f.created; n == nil || !n.NewVault || n.Label != "vault" || n.Type != "cryptomator" ||
		n.Remember == nil || *n.Remember || n.MakePassword || !maps.Equal(n.Options, map[string]string{"password": typed}) ||
		!slices.Equal(n.BuildsOn, []wire.Reference{{Connection: "c_1", Path: "a/vault"}}) {
		t.Errorf("wrong request for a new vault")
	}
	if data, err := os.ReadFile(backup); err != nil || string(data) != string(f.recovery.VaultBackup) {
		t.Errorf("wrong backup: %v", err)
	}
}

func TestNewVaultRefused(t *testing.T) {
	const typed = "keep this passphrase in a safe place"
	for name, look := range map[string]wire.Look{
		"missing":   {State: wire.LookMissing},
		"unknown":   {State: wire.LookUnknown},
		"plain":     {State: wire.LookPlain},
		"encrypted": {State: wire.LookEncrypted},
		"vault":     aVault,
		"trash":     {State: wire.LookEmpty, Ours: true},
		"folder":    {State: wire.LookEmpty, Entries: 1},
	} {
		f := startWithVault(t, look)
		r := f.run(t, typed+"\n", "encrypt", "c_1:vault", "--new-vault", "--secret", "password", "--yes")
		if r.code != exitUsage || f.created != nil || len(f.folders) != 0 {
			t.Errorf("%s: %+v", name, r)
		}
	}
	f := startWithVault(t, wire.Look{State: wire.LookEmpty})
	for _, args := range [][]string{
		{"--new-vault"}, {"--secret", "password", "--new-vault", "--readable-names"},
		{"--secret", "password", "--new-vault", "--sheet", filepath.Join(t.TempDir(), "sheet")},
		{"--secret", "password", "--new-vault", "--secret", "password2"},
		{"--secret", "password", "--new-vault", "--backup", ""},
		{"--secret", "password", "--backup", filepath.Join(t.TempDir(), "keys.zip")},
	} {
		r := f.run(t, typed+"\n", append([]string{"encrypt", "c_1:vault"}, args...)...)
		if r.code != exitUsage || f.created != nil {
			t.Errorf("%v: %+v", args, r)
		}
	}
	r := f.run(t, "🌱1234567890\n", "encrypt", "c_1:vault", "--new-vault", "--secret", "password")
	if r.code == exitOK || f.created != nil {
		t.Errorf("short passphrase: %+v", r)
	}
	contains(t, "short passphrase", r.errOut, "12", "!1234567890")
	f.noLook = wire.Errorf(wire.CodeRemoteError, "cannot see the folder")
	r = f.run(t, typed+"\n", "encrypt", "c_1:vault", "--new-vault", "--secret", "password")
	if r.code != exitError || f.created != nil || len(f.folders) != 0 {
		t.Errorf("unclear: %+v", r)
	}
}

func TestFinishNewVault(t *testing.T) {
	f := startWithVault(t, wire.Look{State: wire.LookEmpty})
	pending := locked
	pending.Vault = &wire.Vault{Locked: true, Pending: true}
	f.listed = []wire.Connection{aServer, pending, unlocked}
	f.noCreate = wire.Errorf(wire.CodeRemoteError, "interrupted")
	f.noCreate.(*wire.Error).Details = &wire.Details{Connection: pending.ID}
	backup := filepath.Join(t.TempDir(), "keys.zip")
	r := f.run(t, "a long passphrase\n", "encrypt", "NAS:letters", "--new-vault", "--secret", "password", "--no-save", "--backup", backup)
	if _, err := os.Stat(backup); r.code != exitError || !os.IsNotExist(err) {
		t.Errorf("interrupted creation: %+v, %v", r, err)
	}
	contains(t, "interrupted creation", r.errOut, "unlock --finish-new --no-save c_busy", "!a long passphrase")
	contains(t, "list", f.run(t, "", "connections").out, "pending")
	r = f.run(t, "open sesame\n", "unlock", "Letters")
	if r.code != exitUsage || f.unlocking != nil {
		t.Errorf("ordinary unlock: %+v", r)
	}
	contains(t, "ordinary unlock", r.errOut, "--finish-new")
	r = f.run(t, "open sesame\n", "unlock", "Photos", "--finish-new")
	if r.code != exitUsage || f.unlocking != nil {
		t.Errorf("no pending creation: %+v", r)
	}
	r = f.run(t, "open sesame\n", "unlock", "Letters", "--finish-new", "--no-save")
	if r.code != exitOK || f.unlocking == nil || *f.unlocking != (wire.Unlock{Password: "open sesame", FinishNew: true}) {
		t.Errorf("finish creation: %+v", r)
	}
	contains(t, "finish creation", r.out+r.errOut, "unlocked", "connections recovery c_busy --backup", "!open sesame")
}

func TestRemovePendingVault(t *testing.T) {
	f := startFake(t)
	pending := locked
	pending.Vault = &wire.Vault{Locked: true, Pending: true}
	f.listed = []wire.Connection{pending, unlocked}
	f.noDelete = &wire.Error{Code: wire.CodeInUse, Message: "the files stay in place and filebridge cannot resume creating the vault", Details: &wire.Details{Connection: pending.ID}}
	r := f.run(t, "", "connections", "rm", "Letters", "--yes")
	if r.code != exitError || f.forced {
		t.Errorf("without force: %+v", r)
	}
	contains(t, "without force", r.errOut, "--finish-new", "connections rm --force", "stay in place", "cannot resume")

	f.deleted = ""
	for _, flags := range [][]string{{"--force"}, {"--force", "--json"}} {
		r := f.run(t, "yes\n", append([]string{"connections", "rm", "Letters"}, flags...)...)
		if r.code != exitUsage || f.deleted != "" {
			t.Errorf("without confirmation: %+v", r)
		}
		contains(t, "without confirmation", r.errOut, "--yes", "stay in place", "cannot resume")
	}
	f.noDelete = wire.Errorf(wire.CodeInUse, "creation is still in progress")
	r = f.run(t, "", "connections", "rm", "Letters")
	if r.code != exitError || f.forced {
		t.Errorf("while creating a vault: %+v", r)
	}
	contains(t, "active", r.errOut, "creation is still in progress", "!connections rm --force", "!--finish-new")
	r = f.run(t, "", "connections", "rm", "Letters", "--force", "--yes")
	if r.code != exitError || !f.forced {
		t.Errorf("while creating a vault: %+v", r)
	}
	contains(t, "active", r.errOut, "creation is still in progress", "!connections rm --force")
	f.noDelete = nil
	r = f.run(t, "", "connections", "rm", "Letters", "--force", "--yes")
	if r.code != exitOK || !f.forced || f.deleted != pending.ID {
		t.Errorf("confirmed: %+v", r)
	}
	contains(t, "confirmed", r.errOut, "stay in place", "cannot resume")
	r = f.run(t, "", "connections", "rm", "Photos")
	if r.code != exitOK || f.forced || f.deleted != unlocked.ID {
		t.Errorf("a complete vault: %+v", r)
	}
	contains(t, "complete", r.errOut, "!cannot resume")
}

func TestVaultBackup(t *testing.T) {
	f := startWithVault(t, wire.Look{State: wire.LookEmpty})
	f.recovery.VaultBackup = []byte("PK\x00\xffprotected files")
	f.listed = []wire.Connection{aServer, unlocked}
	name := filepath.Join(t.TempDir(), "keys.zip")
	export := func(flags ...string) result {
		return f.run(t, "", append([]string{"connections", "recovery", "Photos"}, flags...)...)
	}
	for _, flags := range [][]string{nil, {"--json"}, {"--sheet", name}, {"--backup", ""}, {"--backup", "-"}, {"--backup", name, "--sheet", name}} {
		if r := export(flags...); r.code != exitUsage || r.out != "" {
			t.Errorf("%v: %+v", flags, r)
		}
	}
	if r := f.run(t, "", "connections", "recovery", "NAS", "--backup", name); r.code != exitUsage {
		t.Errorf("not a vault: %+v", r)
	}
	r := export("--backup", name)
	if r.code != exitOK {
		t.Fatalf("%+v", r)
	}
	contains(t, "file only", r.out+r.errOut, filepath.Base(name), "!"+madePassword, "!"+base64.StdEncoding.EncodeToString(f.recovery.VaultBackup))
	if info, err := os.Stat(name); err != nil || !onWindows && info.Mode().Perm() != 0o600 {
		t.Errorf("permissions: %v, %v", info, err)
	}
	want := string(f.recovery.VaultBackup)
	f.recovery.VaultBackup = []byte("changed")
	for _, r := range []result{
		export("--backup", name),
		f.run(t, "a new passphrase\n", "encrypt", "NAS:more", "--new-vault", "--secret", "password", "--backup", name),
	} {
		if data, err := os.ReadFile(name); r.code != exitUsage || f.created != nil || err != nil || string(data) != want {
			t.Errorf("replaced a backup: %+v, %v", r, err)
		}
	}
	name = filepath.Join(t.TempDir(), "later.zip")
	f.recovery.VaultBackup = nil
	if r := export("--backup", name); r.code != exitError {
		t.Errorf("no key files: %+v", r)
	}
	f.recovery.VaultBackup = []byte(want)
	r = export("--backup", name, "--json")
	if data, err := os.ReadFile(name); r.code != exitOK || r.errOut+r.out != "" || err != nil || string(data) != want {
		t.Errorf("JSON: %+v, %v", r, err)
	}
}

func TestVaultBackupOutside(t *testing.T) {
	f := startWithVault(t, wire.Look{State: wire.LookEmpty})
	base, volume := t.TempDir(), t.TempDir()
	photos := unlocked
	photos.BuildsOn = []wire.Reference{{Connection: wire.LocalID, Path: ours(base)}}
	f.listed = []wire.Connection{photos}
	f.volumes.all = []wire.Volume{{ID: "v_1", Connection: photos.ID, Place: volume}}
	for _, dir := range []string{base, volume, f.home, filepath.Join(f.home, "state")} {
		link := filepath.Join(t.TempDir(), "alias")
		places := []string{dir}
		if os.Symlink(dir, link) == nil {
			places = append(places, link)
		}
		for _, place := range places {
			name := filepath.Join(place, "keys.zip")
			r := f.run(t, "", "connections", "recovery", "Photos", "--backup", name)
			if _, err := os.Stat(name); r.code != exitUsage || !os.IsNotExist(err) {
				t.Errorf("%s: %+v, %v", place, r, err)
			}
		}
	}
}

func TestVaultBackupReplacedWhileWaiting(t *testing.T) {
	if onWindows {
		t.Skip("an open file cannot be moved there")
	}
	path := filepath.Join(t.TempDir(), "keys.zip")
	file, err := newRecoveryFile(path, "key backup")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("keep this"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := file.saveVault(&wire.Recovery{VaultBackup: []byte("protected keys")}); err == nil {
		t.Error("the file moved while the command was waiting")
	}
	file.giveUp()
	if data, err := os.ReadFile(path); err != nil || string(data) != "keep this" {
		t.Errorf("the file that took its place was changed: %v", err)
	}
}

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
		if n := f.created; n == nil || n.Type != "cryptomator" || n.NewVault || !maps.Equal(n.Options, map[string]string{"password": "open sesame"}) || n.MakePassword || n.Remember == nil || *n.Remember != test.remain ||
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
