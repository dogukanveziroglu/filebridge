package main

import (
	"maps"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// typed runs the program at a terminal at which somebody types something. The terminal keeps the lines until they are asked for.
func (f *fakeEngine) typed(t *testing.T, input string, args ...string) result {
	t.Helper()
	user, program := openTerminal(t)
	if _, err := user.WriteString(input); err != nil {
		t.Fatal(err)
	}
	return runWith(t, program, append([]string{"--home", f.home}, args...)...)
}

// Nobody gets past the password with Enter alone.
func TestNewPasswordAtTheTerminal(t *testing.T) {
	f := startWithVault(t, wire.Look{State: wire.LookEmpty})
	r := f.typed(t, "\nKLMN0\nklmno \n", "encrypt", "c_1:vault")
	if r.code != exitOK || !f.created.MakePassword {
		t.Errorf("%+v, created %+v", r, f.created)
	}
	contains(t, "screen", r.errOut, "\n    "+madePassword+"\n", "Without it, nobody can read the files again", "connections recovery c_new\n")
	if n := strings.Count(r.errOut, "That is not its last group."); n != 2 {
		t.Errorf("%d answers were refused: %s", n, r.errOut)
	}
	contains(t, "standard output, which can go into a log", r.out, "Added c_new (vault)", "!"+madePassword)

	// The folder is there also if somebody closes the window.
	r = f.typed(t, "\x04", "encrypt", "c_1:vault")
	contains(t, "without an answer", r.errOut, "The folder is there all the same. Show its password again with: ", "connections recovery c_new\n")
}

func TestOwnPasswordAtTheTerminal(t *testing.T) {
	f := startWithVault(t, wire.Look{State: wire.LookEmpty})
	r := f.typed(t, "my own password\nmy own passwort\n", "encrypt", "c_1:vault", "--secret", "password")
	if r.code != exitError || f.created != nil {
		t.Errorf("%+v, created %+v", r, f.created)
	}
	contains(t, "two different ones", r.errOut, "two different passwords", "!my own")
	r = f.typed(t, "my own password\nmy own password\n", "encrypt", "c_1:vault", "--secret", "password")
	if r.code != exitOK || !maps.Equal(f.created.Options, map[string]string{"password": "my own password"}) {
		t.Errorf("%+v, created %+v", r, f.created)
	}
	contains(t, "screen", r.out+r.errOut, "!my own", "!"+madePassword)
}

func TestNewVaultAtTheTerminal(t *testing.T) {
	f := startWithVault(t, wire.Look{State: wire.LookEmpty})
	f.recovery = &wire.Recovery{VaultBackup: []byte("protected keys")}
	r := f.typed(t, "a new passphrase\na new passphrasf\n", "encrypt", "c_1:vault", "--new-vault")
	if r.code != exitError || f.created != nil {
		t.Errorf("%+v", r)
	}
	contains(t, "confirmation", r.errOut, "two different passwords", "!a new pass")
	r = f.typed(t, "a new passphrase\na new passphrase\n", "encrypt", "c_1:vault", "--new-vault")
	if r.code != exitOK || f.created == nil || !f.created.NewVault || f.created.Remember == nil || !*f.created.Remember {
		t.Fatalf("%+v", r)
	}
	contains(t, "creation", r.out+r.errOut, "Added c_new", "connections recovery c_new --backup", "!a new pass", "!protected keys")
}

// Somebody types it wrong, remembers that there is a second one, and sees some names before anything is saved.
func TestOpenAnEncryptedFolderAtTheTerminal(t *testing.T) {
	encrypted, wrong := wire.Look{State: wire.LookEncrypted}, wire.Look{State: wire.LookWrong}
	question := fits
	question.Unsure, question.Options = []string{"suffix", "directory_name_encryption"}, map[string]string{"suffix": ".jpg"}
	f := startWithVault(t, encrypted, wrong, wrong, question)
	r := f.typed(t, "one\n\none\ntwo\nno\nno\ny\n", "encrypt", "c_1:vault")
	if want := map[string]string{"password": "one", "password2": "two", "suffix": "none", "directory_name_encryption": "false"}; r.code != exitOK || !maps.Equal(f.created.Options, want) {
		t.Fatalf("%+v, created %+v", r, f.created)
	}
	if last := f.lookedWith[len(f.lookedWith)-1]; last.Password != "one" || last.Password2 != "two" || last.Options != nil {
		t.Errorf("looked with %+v", last)
	}
	contains(t, "screen", r.errOut, "This is not its password, or there is a second one. Nothing was changed.\n", "It fits: 4 names open, such as “letter.txt”.",
		"Names there end with “.jpg”. Has the encryption added that?", "Add this folder to the connections? [y/N]", "!"+madePassword)

	f = startWithVault(t, encrypted, fits)
	if r := f.typed(t, "one\nn\n", "encrypt", "c_1:vault"); r.code != exitError || f.created != nil {
		t.Errorf("%+v, created %+v", r, f.created)
	}

	// If nothing there can say whether it is right, somebody types it twice. And it does not encrypt what is there. A look with a password
	// goes on longer, and can find that there is no file in a hundred folders.
	unknown := wire.Look{State: wire.LookUnknown}
	for state, text := range map[wire.LookState]string{wire.LookUnknown: "looks further before it writes", wire.LookEmpty: "this becomes the password of a new encrypted one"} {
		then := wire.Look{State: state, Entries: 2, Foreign: 2, First: "2024"}
		for _, args := range [][]string{{"encrypt", "c_1:vault"}, {"encrypt", "c_1:vault", "--json", "--secret", "password", "--yes"}} {
			f = startWithVault(t, unknown, then)
			r = f.typed(t, "one\nonne\ny\n", args...)
			if r.code != exitError || f.created != nil {
				t.Errorf("%s: %+v, created %+v", state, r, f.created)
			}
			contains(t, "screen", r.errOut, "password once more", "two different passwords")
			f = startWithVault(t, unknown, then)
			if r = f.typed(t, "one\none\ny\n", args...); r.code != exitOK || f.created == nil || f.created.Options["password"] != "one" {
				t.Errorf("%s: %+v, created %+v", state, r, f.created)
			}
			if len(args) == 2 {
				contains(t, "screen", r.errOut, "To encrypt your own files, give up with Ctrl+C, make a new encrypted folder beside it", text)
			}
		}
	}
	// The same goes for a second password.
	secrets := []string{"encrypt", "c_1:vault", "--yes", "--secret", "password", "--secret", "password2"}
	for input, code := range map[string]int{"one\ntwo\none\ntoo\n": exitError, "one\ntwo\none\ntwo\n": exitOK} {
		f = startWithVault(t, unknown, wire.Look{State: wire.LookEmpty})
		if r = f.typed(t, input, secrets...); r.code != code || (f.created != nil) != (code == exitOK) {
			t.Errorf("%q: %+v, created %+v", input, r, f.created)
		}
		contains(t, "screen", r.errOut, "password2 once more")
	}
	// What can be no new one is refused at once.
	f = startWithVault(t, unknown, wire.Look{State: wire.LookEmpty, Ours: true})
	f.noCreate = wire.Errorf(wire.CodeExists, "The trash still has files")
	contains(t, "screen", f.typed(t, "one\n", "encrypt", "c_1:vault").errOut, "The trash still has files (exists)", "!once more")
}

func TestRemoveAnEncryptedFolderAtTheTerminal(t *testing.T) {
	f := startWithLenses(t)
	r := f.typed(t, "\n", "connections", "rm", "Vault")
	if r.code != exitError || f.deleted != "" {
		t.Errorf("%+v, deleted %q", r, f.deleted)
	}
	contains(t, "question", r.errOut, "Without the password nobody can read them.", "connections recovery c_vault\n", "nothing was removed")
	if r := f.typed(t, "yes\n", "connections", "rm", "Vault"); r.code != exitOK || f.deleted != "c_vault" {
		t.Errorf("%+v, deleted %q", r, f.deleted)
	}
	f = startWithLenses(t)
	f.listed[3].Options = map[string]wire.OptionValue{"no_data_encryption": {Value: "true"}}
	contains(t, "only the names", f.typed(t, "\n", "connections", "rm", "Vault").errOut, "What is in them is not encrypted", "!nobody can read them")
}

func TestRemovePendingVaultAtTheTerminal(t *testing.T) {
	f := startFake(t)
	pending := locked
	pending.Vault = &wire.Vault{Locked: true, Pending: true}
	f.listed = []wire.Connection{pending}
	r := f.typed(t, "\n", "connections", "rm", "Letters", "--force")
	if r.code != exitError || f.deleted != "" {
		t.Fatalf("without confirmation: %+v", r)
	}
	contains(t, "question", r.errOut, "stay in place", "cannot resume", "nothing was removed", "[y/N]")
	r = f.typed(t, "yes\n", "connections", "rm", "Letters", "--force")
	if r.code != exitOK || f.deleted != pending.ID || !f.forced {
		t.Errorf("confirmed: %+v", r)
	}
}
