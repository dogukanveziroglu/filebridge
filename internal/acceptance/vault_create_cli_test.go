//go:build unix

package acceptance

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"
	"github.com/dogukanveziroglu/filebridge/internal/cryptomator/testvault"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// TestCreateVaultCLI creates a vault without saving the passphrase. The keys can be backed up even after
// a restart, when the vault is locked. The backup and the passphrase together open a copy of the files.
func TestCreateVaultCLI(t *testing.T) {
	e := start(t)
	e.secrets = append(e.secrets, vaultPassword)
	root, outside := t.TempDir(), t.TempDir()
	server := e.add("local", root, nil)
	create := func(folder, backup string) (string, string, int) {
		return e.run(vaultPassword+"\n", "encrypt", server+":"+folder, "--new-vault", "--label", "Photos",
			"--no-save", "--secret", "password", "--backup", backup, "--json")
	}
	first := filepath.Join(outside, "first.zip")
	put(t, root, map[string]string{"taken/.hidden": "keep this", "empty/": ""})
	before := atServer(t, root)
	for _, folder := range []string{"missing", "taken"} {
		if _, _, code := create(folder, first); code == 0 {
			t.Errorf("created a vault in %q", folder)
		}
	}
	if _, err := os.Stat(first); !os.IsNotExist(err) || !maps.Equal(before, atServer(t, root)) {
		t.Fatal("a refused creation wrote to disk")
	}
	out, errOut, code := create("empty", first)
	var made wire.Created
	if code != 0 || errOut != "" || json.Unmarshal([]byte(out), &made) != nil || made.ID == "" || made.Recovery != nil ||
		made.Type != "cryptomator" || made.Vault == nil || made.Vault.Locked || made.Vault.Pending || made.Vault.Remembered {
		t.Fatalf("creating the vault failed or exposed the recovery information, code %d: %s", code, errOut)
	}
	dir := filepath.Join(root, "empty")
	checkVaultBackup(t, first, dir)
	if _, _, code := e.run(vaultPassword+"\n", "unlock", made.ID, "--finish-new"); code == 0 {
		t.Error("finished an already complete vault")
	}
	put(t, outside, map[string]string{"letter.txt": "Dear reader"})
	if _, why, code := e.run("", "cp", filepath.Join(outside, "letter.txt"), made.ID+":"); code != 0 {
		t.Fatalf("cp: %d, %s", code, why)
	}
	e.stop(os.Interrupt)
	e.launch()
	if c := e.connectionNamed("Photos"); c.Vault == nil || !c.Vault.Locked || c.Vault.Remembered {
		t.Fatal("the vault did not stay locked after restart")
	}
	second := filepath.Join(outside, "second.zip")
	if out, why, code := e.run("", "connections", "recovery", made.ID, "--backup", second, "--json"); code != 0 || out != "" || why != "" {
		t.Fatalf("key backup: %d, %s", code, why)
	}
	tr := vaultOnDisk(t, dir)
	maps.Copy(tr, checkVaultBackup(t, second, dir))
	if plain, err := tr.Plain(vaultPassword); err != nil || plain["letter.txt"] != "file Dear reader" {
		t.Fatalf("the backed-up key files cannot open the copied letter: %v", err)
	}
	if _, why, code := e.run(vaultPassword+"\n", "unlock", made.ID, "--no-save"); code != 0 {
		t.Fatalf("unlock: %d, %s", code, why)
	}
	if out, why, code := e.run("", "cat", "Photos:letter.txt"); code != 0 || out != "Dear reader" {
		t.Fatalf("cat: %d, %s", code, why)
	}
}

// TestVaultBackupCLI opens the vault of the Cryptomator program and backs up exactly its key files.
func TestVaultBackupCLI(t *testing.T) {
	e := start(t)
	e.secrets = append(e.secrets, testvault.TheirPassphrase)
	root := t.TempDir()
	tr, err := testvault.Unzip("../cryptomator/testdata/theirs.zip")
	if err != nil {
		t.Fatal(err)
	}
	if err := tr.WriteDisk(root); err != nil {
		t.Fatal(err)
	}
	before := atServer(t, root)
	if _, why, code := e.run(testvault.TheirPassphrase+"\n", "encrypt", root, "--secret", "password", "--label", "Photos"); code != 0 || strings.Contains(why, "only reads") {
		t.Fatalf("open: %d, %s", code, why)
	}
	if out, _, code := e.run("", "connections", "recovery", "Photos", "--json"); code == 0 || out != "" {
		t.Error("accepted a vault backup without a file")
	}
	to := filepath.Join(t.TempDir(), "photos.zip")
	if _, why, code := e.run("", "connections", "recovery", "Photos", "--backup", to); code != 0 {
		t.Fatalf("backup: %d, %s", code, why)
	}
	checkVaultBackup(t, to, root)
	if !maps.Equal(before, atServer(t, root)) {
		t.Error("opening the vault or backing up its keys changed the original")
	}
}

func checkVaultBackup(t *testing.T, name, dir string) testvault.Tree {
	t.Helper()
	if info, err := os.Stat(name); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the backup is absent or readable by others: %v", err)
	}
	backup, err := testvault.Unzip(name)
	if err != nil || len(backup) != 2 {
		t.Fatalf("expected two key files: %v", err)
	}
	for _, file := range []string{cryptomator.KeyFile, cryptomator.ConfigFile} {
		data, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil || len(data) == 0 || !bytes.Equal(backup[file], data) {
			t.Errorf("the copy of %s differs: %v", file, err)
		}
	}
	return backup
}
