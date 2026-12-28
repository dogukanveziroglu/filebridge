//go:build unix

package acceptance

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/rcl/testvault"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The screens make an encrypted folder at a server and open one of rclone; ui/e2e/encrypted.spec.ts.
func TestEncryptedInBrowser(t *testing.T) {
	home := t.TempDir()
	s := startScreens(t, "HOME="+home)
	const password, diary, mistyped = "a password of rclone", "Dear diary", "a passwort of rclone"
	cipher := func(password string) *testvault.Key {
		key, err := testvault.New(password, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	old := cipher(password)
	data, err := old.Seal([]byte(diary))
	if err != nil {
		t.Fatal(err)
	}
	secrets := map[string]string{"letter.txt": "To whom it may concern", "plan.txt": "Nobody must read this"}
	put(t, home, map[string]string{"letter.txt": secrets["letter.txt"]})
	server := overSFTP(s.engine, t.TempDir(), "")
	put(t, server.root, map[string]string{"backup/plan.txt": secrets["plan.txt"], "old/" + old.Name("Günlük.txt", false): string(data), "old/" + old.Name("photos", true) + "/": "",
		"third/" + old.Name("Günlük.txt", false): string(data)})
	// A wrong password comes only with the settings of another program: whoever types one here is told at once.
	conf, options := filepath.Join(t.TempDir(), "rclone.conf"), server.server.options()
	settings := fmt.Sprintf("[nas]\ntype = sftp\nhost = %s\nport = %s\nuser = %s\npass = %s\n[Mistyped]\ntype = crypt\nremote = nas:third\npassword = %s\n",
		options["host"], options["port"], options["user"], obscure(t, options["pass"]), obscure(t, mistyped))
	if err := os.WriteFile(conf, []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, errOut, code := s.run("", "import", "rclone", conf, "--only", "Mistyped"); code != 0 {
		t.Fatalf("the import: code %d\n%s%s", code, out, errOut)
	}

	s.browse("encrypted", map[string]func() any{
		"places": func() any {
			return map[string]string{"home": home[1:], "server": server.connection, "password": password}
		},
		"put-something-else": func() any {
			put(t, server.root, map[string]string{"backup/Vault/notes.txt": "of somebody else"})
			return nil
		},
		"copy-with-a-wrong-password": func() any {
			id := s.copy("", wire.Location{Connection: s.connectionNamed("Mistyped").ID}, wire.Location{Connection: wire.LocalID, Path: home[1:] + "/letter.txt"})
			s.await(id, "waiting", func(tr wire.Transfer) bool { return tr.State == wire.TransferWaiting })
			return id
		},
	})

	if got, err := os.ReadFile(filepath.Join(home, "Günlük.txt")); err != nil || string(got) != diary {
		t.Errorf("the file of rclone came as %q, %v", got, err)
	}
	third := map[string]string{}
	for name, content := range stored(t, filepath.Join(server.root, "third")) {
		plain, err := old.Shown(name, false)
		if err != nil {
			t.Errorf("%q is not encrypted with the right password: %v", name, err)
			continue
		}
		if r, err := old.Open(io.NopCloser(bytes.NewReader(content))); err == nil {
			text, _ := io.ReadAll(r)
			third[plain] = string(text)
		}
	}
	compareTrees(t, "after the right password", third, map[string]string{"Günlük.txt": diary, "letter.txt": "To whom it may concern"})
	// What is at the server opens with the password that the command line shows, and says nothing without it.
	var all []wire.Connection
	if err := s.do(http.MethodGet, "/v1/connections", nil, &all); err != nil {
		t.Fatal(err)
	}
	for _, c := range all {
		if c.Label != "Vault" {
			continue
		}
		answer, err := s.Raw(t.Context(), http.MethodPost, "/v1/connections/"+c.ID+"/recovery", nil)
		if err != nil {
			t.Fatal(err)
		}
		var recovery wire.Recovery
		if err := json.Unmarshal(answer, &recovery); err != nil {
			t.Fatal(err)
		}
		made := cipher(recovery.Password)
		for name, content := range readTree(t, filepath.Join(server.root, "backup", "Vault")) {
			if name == "notes.txt" {
				continue
			}
			plain, err := made.Shown(name, false)
			if want := secrets[plain]; err != nil || want == "" || strings.Contains(content, want) {
				t.Errorf("%q is %q, %v", name, plain, err)
			}
			file, err := os.ReadFile(filepath.Join(server.root, "backup", "Vault", name))
			if err != nil {
				t.Fatal(err)
			}
			opened, err := made.Open(io.NopCloser(bytes.NewReader(file)))
			if err != nil {
				t.Fatal(err)
			}
			if got, err := io.ReadAll(opened); err != nil || string(got) != secrets[plain] {
				t.Errorf("rclone reads %q in %q, %v", got, plain, err)
			}
			delete(secrets, plain)
		}
		if len(secrets) > 0 {
			t.Errorf("not in the encrypted folder: %q", secrets)
		}
		return
	}
	t.Error("there is no Vault")
}
