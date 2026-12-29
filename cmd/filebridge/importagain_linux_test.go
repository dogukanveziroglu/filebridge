package main

import (
	"crypto/ed25519"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// A script imports the same file every week. Another sign-in or another setting in it must not save anything twice, and must
// not look like an error.
func TestImportEveryWeek(t *testing.T) {
	_, f := startCloudEngine(t)
	conf := filepath.Join(t.TempDir(), "rclone.conf")
	const pass = "WE4eweW3wtbxd1IQImX6WcP3-Gu5lJE" // "hunter2" as rclone writes it
	for _, one := range []struct{ typ, rest, name, old, renewed string }{
		{"dropbox", "", "token", `{"access_token":"a","refresh_token":"old-one"}`, `{"access_token":"b","refresh_token":"new-one"}`},
		{"iclouddrive", "apple_id = me@example.org\npassword = " + pass + "\n", "trust_token", "old-trust-token", "new-trust-token"},
		{"sugarsync", "", "refresh_token", "https://api.sugarsync.com/app-authorization/old", "https://api.sugarsync.com/app-authorization/new"},
	} {
		run := func(value, more, take string) result {
			t.Helper()
			content := "[" + one.typ + "]\ntype = " + one.typ + "\n" + one.rest + one.name + " = " + value + "\n" + more
			if err := os.WriteFile(conf, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			r := f.run(t, "", append([]string{"import", "rclone", conf}, strings.Fields(take)...)...)
			if r.code != exitOK {
				t.Errorf("%s: %+v", one.typ, r)
			}
			return r
		}
		only := "--only " + one.typ
		contains(t, one.typ, run(one.old, "", only).out, "Imported 1 connection")
		again := run(one.renewed, "", only)
		contains(t, one.typ, again.out+again.errOut, "with another sign-in than in the file", "connections sign-in c_", "Nothing was imported")
		const setting = "encoding = Slash\n"
		settings := run(one.old, setting, "--all")
		contains(t, one.typ, settings.out+settings.errOut, "ready, but only by name", "encoding", "Nothing was imported")
		contains(t, one.typ, run(one.old, setting, only).out, "Imported 1 connection")
	}
	if ids := f.connections(t); len(ids) != 6 {
		t.Errorf("there are %q", ids)
	}
}

// The file has no password for a server, and somebody has entered it here. So nothing in the file can be the newer one.
func TestImportEveryWeekWithoutAPassword(t *testing.T) {
	for typ, options := range map[string]string{
		"webdav": "url = https://dav.example.org\nvendor = other\nuser = me\n", "smb": "host = nas.example\nuser = me\n",
	} {
		t.Run(typ, func(t *testing.T) {
			_, f := startCloudEngine(t)
			content := "[nas]\ntype = " + typ + "\n" + options
			if r := f.importText(t, content, "--only", "nas"); r.code != exitOK {
				t.Fatalf("%+v", r)
			}
			if r := f.run(t, "hunter2\n", "connections", "change", f.connections(t)[0], "--secret", "pass"); r.code != exitOK {
				t.Fatalf("%+v", r)
			}
			if r := f.importText(t, content, "--only", "nas"); r.code != exitOK {
				t.Errorf("a week later: %+v", r)
			}
		})
	}
}

// A connection without a sign-in, and a file that has one meanwhile.
func TestImportOfASignInThatWasMissing(t *testing.T) {
	cloud, f := startCloudEngine(t)
	const content = "[work]\ntype = onedrive\ndrive_id = d\ndrive_type = personal\n"
	f.importText(t, content, "--only", "work")
	r := f.importText(t, content+"token = "+cloud.Token(true, false)+"\n", "--only", "work")
	contains(t, "the import", r.out+r.errOut, "nobody has signed in to it yet", "with another sign-in than in the file. If one does not work, sign in again:\n  work: ", "!normal", `!\x0a`)
}

// A server that somebody has added with its password. Meanwhile ssh uses a key with a passphrase there.
func TestImportOfAKeyForAPassword(t *testing.T) {
	_, f := startCloudEngine(t)
	folder := t.TempDir()
	_, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKeyWithPassphrase(private, "", []byte("open sesame"))
	if err != nil {
		t.Fatal(err)
	}
	key, conf := filepath.Join(folder, "id"), filepath.Join(folder, "config")
	if err := errors.Join(os.WriteFile(key, pem.EncodeToMemory(block), 0o600),
		os.WriteFile(conf, []byte("Host nas\n  HostName nas.example\n  User me\n  IdentityFile "+key+"\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	f.run(t, "hunter2\n", "connections", "add", "sftp", "--label", "nas", "-o", "host=nas.example", "-o", "user=me", "--secret", "pass")
	before := f.connections(t)
	r := f.run(t, "", "import", "ssh", conf, "--only", "nas")
	command := regexp.MustCompile(`(?m)^  nas: the file has a key for it, .*: (filebridge .* connections rm \w+)$`).FindStringSubmatch(r.errOut)
	if r.code != exitError || command == nil || strings.Contains(r.errOut, "--secret") {
		t.Fatalf("%+v", r)
	}
	if r := f.follow(t, "", command[1]); r.code != exitOK {
		t.Errorf("%+v", r)
	}
	if r := f.run(t, "open sesame\n", "import", "ssh", conf, "--only", "nas", "--secret", "nas:key_file_pass"); r.code != exitOK {
		t.Errorf("%+v", r)
	}
	if after := f.connections(t); len(after) != 1 || after[0] == before[0] {
		t.Errorf("there were %q, and there are %q", before, after)
	}
}
