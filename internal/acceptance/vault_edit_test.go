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
			} else if way == "disk" && os.Geteuid() != 0 { // nobody can delete the copy at the end, and it can still be read
				folder := filepath.Dir(copy.File)
				if err := os.Chmod(folder, 0o500); err != nil {
					t.Fatal(err)
				}
				ended, err := e.endEdit(copy.ID)
				_, out, code := e.run("", "lock", vault)
				if chmodErr := os.Chmod(folder, 0o700); chmodErr != nil {
					t.Fatal(chmodErr)
				}
				if err != nil || ended.Copy != copy.File {
					t.Errorf("the end: %+v, %v", ended, err)
				}
				if code == 0 || !strings.Contains(out, copy.File) || !strings.Contains(out, "lock --anyway") {
					t.Errorf("lock beside a copy that stays: %d, %s", code, out)
				}
				if _, out, code := e.run("", "lock", "--anyway", vault); code != 0 {
					t.Errorf("lock anyway: %d, %s", code, out)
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

// A readable copy was opened through an alias, and nobody could delete it at the end. The alias is deleted after that, so nobody knows any more where the copy is
// from. Whoever locks the vault still hears of it.
func TestVaultCopyWithoutItsAlias(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the rights of a folder keep root from nothing")
	}
	e, root := start(t), t.TempDir()
	const passphrase = "a vault without its alias"
	e.secrets = append(e.secrets, passphrase)
	v, err := testvault.New(passphrase)
	if err == nil {
		err = v.Put("letters/file.txt", "a letter")
	}
	if err == nil {
		err = v.WriteDisk(filepath.Join(root, "vault"))
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, out, code := e.run(passphrase+"\n", "encrypt", e.add("local", root, nil)+":vault", "--secret", "password", "--label", "Photos"); code != 0 {
		t.Fatalf("encrypt: %d, %s", code, out)
	}
	vault := e.connectionNamed("Photos").ID
	alias, err := e.create(wire.NewConnection{Label: "Letters", Type: "alias", BuildsOn: []wire.Reference{{Connection: vault, Path: "letters"}}})
	if err != nil {
		t.Fatal(err)
	}
	copy := e.edit(wire.Location{Connection: alias.ID, Path: "file.txt"}, true)
	folder := filepath.Dir(copy.File)
	if err := os.Chmod(folder, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(folder, 0o700) })
	if ended, err := e.endEdit(copy.ID); err != nil || ended.Copy != copy.File {
		t.Fatalf("the end: %+v, %v", ended, err)
	}
	if err := e.do(http.MethodDelete, "/v1/connections/"+alias.ID, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, out, code := e.run("", "lock", vault); code == 0 || !strings.Contains(out, copy.File) || !strings.Contains(out, "lock --anyway") || strings.Contains(out, alias.ID) {
		t.Errorf("lock beside a copy of a deleted alias: %d, %s", code, out)
	}
	if _, out, code := e.run("", "lock", "--anyway", vault); code != 0 {
		t.Errorf("lock anyway: %d, %s", code, out)
	}
}
