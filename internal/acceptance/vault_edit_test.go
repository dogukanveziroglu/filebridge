//go:build unix

package acceptance

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator/testvault"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// TestVaultCopyInAnEditor opens a readable copy on this computer. Locking the vault cannot revoke that copy.
func TestVaultCopyInAnEditor(t *testing.T) {
	for _, way := range []string{"disk", "alias", "combine", "sftp"} {
		t.Run(way, func(t *testing.T) {
			e := start(t)
			root := t.TempDir()
			const passphrase = "a vault for the editor"
			e.secrets = append(e.secrets, passphrase)
			v, err := testvault.New(passphrase)
			if err != nil {
				t.Fatal(err)
			}
			if err := v.Put("letters/file.txt", "a letter"); err != nil {
				t.Fatal(err)
			}
			if err := v.WriteDisk(filepath.Join(root, "vault")); err != nil {
				t.Fatal(err)
			}
			server := e.add("local", root, nil)
			if way == "sftp" {
				server = overSFTP(e, root, "").connection
			}
			if _, out, code := e.run(passphrase+"\n", "encrypt", server+":vault", "--secret", "password", "--label", "Photos"); code != 0 {
				t.Fatalf("encrypt: %d, %s", code, out)
			}
			vault := e.connectionNamed("Photos").ID
			at := wire.Location{Connection: vault, Path: "letters/file.txt"}
			var unrelated wire.Edit
			if way == "alias" || way == "combine" {
				refs := []wire.Reference{{Connection: vault, Path: "letters"}}
				at.Path = "file.txt"
				if way == "combine" {
					refs[0].Name, at.Path = "Mail", "Mail/file.txt"
					put(t, root, map[string]string{"other/file.txt": "a different file"})
					refs = append(refs, wire.Reference{Connection: server, Path: "other", Name: "Other"})
				}
				c, err := e.create(wire.NewConnection{Label: "Letters", Type: way, BuildsOn: refs})
				if err != nil {
					t.Fatal(err)
				}
				at.Connection = c.ID
				if way == "combine" {
					unrelated = e.edit(wire.Location{Connection: c.ID, Path: "Other/file.txt"}, true)
					if unrelated.IsEncrypted {
						t.Error("a file beside the vault has the warning too")
					}
				}
			}
			copy := e.edit(at, true)
			if copy.ID == "" || !copy.IsEncrypted || !copy.ReadOnly {
				t.Errorf("the local copy has no warning: %+v", copy)
			}
			if way == "disk" {
				e.stop(os.Interrupt)
				e.launch()
			}
			if way == "alias" {
				// An editor may have saved even a copy opened only for reading.
				if err := os.Chmod(copy.File, 0o600); err != nil {
					t.Fatal(err)
				}
				save(t, copy.File, "a local change")
			}
			for _, args := range [][]string{{"lock", vault}, {"lock", "--anyway", vault}} {
				if _, out, code := e.run("", args...); code == 0 || !strings.Contains(out, copy.ID) || strings.Contains(out, "--anyway") {
					t.Errorf("lock with a copy: %d, %s", code, out)
				}
				want := "a letter"
				if way == "alias" {
					want = "a local change"
				}
				if data, err := os.ReadFile(copy.File); err != nil || string(data) != want {
					t.Fatalf("the copy changed: %v", err)
				}
				if e.connectionNamed("Photos").Vault.Locked {
					t.Fatal("the vault was locked with a copy still open")
				}
			}
			if way == "alias" {
				if _, err := e.endEdit(copy.ID); err == nil {
					t.Fatal("the local change was discarded")
				}
				kept := t.TempDir()
				if _, out, code := e.run("", "edits", "keep", copy.ID, kept); code != 0 {
					t.Fatalf("keeping the local change: %d, %s", code, out)
				}
				file := filepath.Join(kept, "file.txt")
				if data, err := os.ReadFile(file); err != nil || string(data) != "a local change" {
					t.Fatalf("the local change was lost: %v", err)
				}
				if info, err := os.Stat(file); err != nil || info.Mode().Perm()&0o077 != 0 {
					t.Errorf("the copy is not private: %v, %v", info, err)
				}
			} else if _, err := e.endEdit(copy.ID); err != nil {
				t.Fatal(err)
			}
			if _, out, code := e.run("", "lock", vault); code != 0 {
				t.Fatalf("lock after closing the copy: %d, %s", code, out)
			}
			err = e.do(http.MethodPost, "/v1/edits", wire.NewEdit{Connection: at.Connection, Path: at.Path, ReadOnly: true}, nil)
			if wire.CodeOf(err) != wire.CodeLocked {
				t.Errorf("a new copy while locked: %v", err)
			}
			if unrelated.ID != "" {
				if _, err := e.endEdit(unrelated.ID); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
