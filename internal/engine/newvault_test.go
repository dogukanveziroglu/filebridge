//go:build unix

package engine

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/connection"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/vaults"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func TestNewVaultHere(t *testing.T) {
	c, folder := newClientOf(t), t.TempDir()
	const secret = "a private passphrase"
	root := wire.Reference{Connection: wire.LocalID, Path: strings.TrimPrefix(folder, "/")}
	n := wire.NewConnection{Label: "New safe", Type: "cryptomator", Options: map[string]string{"password": secret},
		Remember: new(false), BuildsOn: []wire.Reference{root}}
	// A request to open an absent vault cannot initialize one.
	if code := c.ask("POST", "/v1/connections", n, nil, true); code == "" || len(inTree(t, folder)) != 0 {
		t.Fatal("an open created a vault")
	}
	n.NewVault, n.Options["password"] = true, "too short"
	c.wants("a short passphrase", c.ask("POST", "/v1/connections", n, nil, true), wire.CodeOptionInvalid)
	n.Options["password"] = secret
	other := n
	other.Type = "crypt"
	c.wants("another connection type", c.ask("POST", "/v1/connections", other, nil, true), wire.CodeBadRequest)
	if names, err := os.ReadDir(folder); err != nil || len(names) != 0 {
		t.Fatalf("there was a write: %v, %v", names, err)
	}
	var made wire.Created
	if code := c.ask("POST", "/v1/connections", n, &made, true); code != "" {
		t.Fatalf("creating the vault: %s", code)
	}
	if made.Vault == nil || made.Vault.Locked || made.Vault.Pending || made.Vault.Remembered || !slices.Contains(made.Can, wire.CanVaultWrite) ||
		made.Recovery == nil || len(made.Recovery.VaultBackup) == 0 || made.Recovery.Password != "" || made.Recovery.Sheet != "" {
		t.Fatal("the vault, its write capability or its backup is missing, or the passphrase was saved or returned")
	}
	if files := inVaultNow(t, c.core.files, at(folder), secret); len(files) != 0 {
		t.Fatal("the new vault is not empty")
	}
	inner := n
	inner.Label = "Inner"
	inner.BuildsOn = []wire.Reference{{Connection: made.ID}}
	c.wants("a new vault in a vault", c.ask("POST", "/v1/connections", inner, nil, true), wire.CodeCannotWrite)
	if code := c.ask("POST", "/v1/connections", n, nil, true); code == "" {
		t.Error("a second vault was created at the same place")
	}
	at := "/v1/connections/" + made.ID
	c.wants("finish an existing vault", c.ask("POST", at+"/unlock", wire.Unlock{Password: secret, FinishNew: true}, nil, false), wire.CodeBadRequest)
	c.wants("lock", c.ask("POST", at+"/lock", wire.Lock{}, nil, false), "")
	c.wants("unlock", c.ask("POST", at+"/unlock", wire.Unlock{Password: secret}, nil, false), "")
	c.log.mu.Lock()
	log := c.log.text.String()
	c.log.mu.Unlock()
	if strings.Contains(c.answers.String()+log, secret) {
		t.Error("the passphrase has come out")
	}
}

func TestNewVaultRefusesForeignFiles(t *testing.T) {
	c := newClientOf(t)
	// Once there is a vault, nothing in its folder can be changed past it. So what was deleted there before could neither be put back nor be deleted for good.
	for _, name := range []string{".important", ".filebridge-trash/2026-12-01_101112_abcdefghijkl/letter.txt", "fb-abcdefghijklmnopqrstuvwxyz.partial"} {
		folder := t.TempDir()
		at := filepath.Join(folder, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(at), 0o700), os.WriteFile(at, []byte("only copy"), 0o600)); err != nil {
			t.Fatal(err)
		}
		before := inTree(t, folder)
		n := wire.NewConnection{Label: "New safe", Type: "cryptomator", NewVault: true, Options: map[string]string{"password": "a private passphrase"},
			BuildsOn: []wire.Reference{{Connection: wire.LocalID, Path: strings.TrimPrefix(folder, "/")}}}
		c.wants("a folder with "+name, c.ask("POST", "/v1/connections", n, nil, true), wire.CodeExists)
		if first, _, _ := strings.Cut(name, "/"); !strings.Contains(c.answers.String(), "“"+first+"” is in this one") {
			t.Errorf("nobody says that %s is in the way", first)
		}
		if !maps.Equal(before, inTree(t, folder)) {
			t.Errorf("the folder with %s has changed", name)
		}
	}
}

// A system puts files into a folder when somebody opens it. They are in nobody's way and stay, also if they come while a vault is made.
func TestNewVaultBesideFilesOfASystem(t *testing.T) {
	c, folder := newClientOf(t), t.TempDir()
	junk := []string{".DS_Store", "._Letters", "Thumbs.db", "desktop.ini"}
	for _, name := range junk {
		if err := os.WriteFile(filepath.Join(folder, name), []byte("of a system"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	n := wire.NewConnection{Label: "New safe", Type: "cryptomator", NewVault: true, Options: map[string]string{"password": "a private passphrase"},
		BuildsOn: []wire.Reference{{Connection: wire.LocalID, Path: strings.TrimPrefix(folder, "/")}}}
	var made wire.Created
	c.wants("a folder that Finder has opened", c.ask("POST", "/v1/connections", n, &made, true), "")
	for _, name := range junk {
		if content, err := os.ReadFile(filepath.Join(folder, name)); err != nil || string(content) != "of a system" {
			t.Errorf("%s: %q, %v", name, content, err)
		}
	}
	if files := inVaultNow(t, c.core.files, at(folder), "a private passphrase"); len(files) != 0 {
		t.Errorf("the vault has %v", files)
	}
	other := t.TempDir()
	if err := os.Mkdir(filepath.Join(other, ".DS_Store"), 0o700); err != nil {
		t.Fatal(err)
	}
	n.Label, n.BuildsOn[0].Path = "Other", strings.TrimPrefix(other, "/")
	c.wants("a folder with such a name", c.ask("POST", "/v1/connections", n, nil, true), wire.CodeExists)
}

func newVaultOn(t *testing.T, typ string) (*clientOf, string, wire.NewConnection) {
	t.Helper()
	c := newClientOf(t)
	server := &vaultServer{folder: t.TempDir()}
	base := server.connect(t, c, typ)
	folder := filepath.Join(server.folder, "empty")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	return c, folder, wire.NewConnection{Label: "New safe", Type: "cryptomator", NewVault: true, Options: map[string]string{"password": "a private passphrase"},
		BuildsOn: []wire.Reference{{Connection: base, Path: "empty"}}}
}

func TestNewVaultOnServers(t *testing.T) {
	for _, typ := range []string{"local", "webdav", "sftp"} {
		t.Run(typ, func(t *testing.T) {
			c, folder, n := newVaultOn(t, typ)
			made, err := c.core.Create(t.Context(), n)
			if err != nil || made.Vault == nil || !made.Vault.Remembered || made.Vault.Locked || made.Vault.Pending {
				t.Fatalf("creating the vault: %v", err)
			}
			if _, err := c.core.files.NewFile(t.Context(), wire.Location{Connection: made.ID, Path: "one.txt"}, []byte("only here")); err != nil {
				t.Fatal(err)
			}
			got := inVaultNow(t, c.core.files, at(folder), n.Options["password"])
			if len(got) != 1 || got["one.txt"] != "file only here" {
				t.Fatalf("the new vault: %v", got)
			}
		})
	}
}

func TestNewVaultInAnEncryptedFolder(t *testing.T) {
	c := newClientOf(t)
	ctx := t.Context()
	outer, err := c.core.Create(ctx, wire.NewConnection{Label: "Outer", Type: "crypt", MakePassword: true,
		BuildsOn: []wire.Reference{{Connection: wire.LocalID, Path: strings.TrimPrefix(t.TempDir(), "/")}}})
	if err != nil {
		t.Fatal(err)
	}
	at := wire.Location{Connection: outer.ID, Path: "Photos"}
	if err := c.core.files.MakeFolder(ctx, at); err != nil {
		t.Fatal(err)
	}
	const secret = "another long passphrase"
	made, err := c.core.Create(ctx, wire.NewConnection{Type: "cryptomator", Label: "Inner", NewVault: true,
		Options: map[string]string{"password": secret}, BuildsOn: []wire.Reference{{Connection: outer.ID, Path: at.Path}}})
	if err != nil {
		t.Fatal(err)
	}
	_, info, err := c.core.files.vaults.table.Try(ctx, at, secret)
	if err != nil || info.Longest != 140 {
		t.Fatalf("encrypted name limit %d: %v", info.Longest, err)
	}
	name := strings.Repeat("ş", 94) + ".txt"
	if _, err := c.core.files.NewFile(ctx, wire.Location{Connection: made.ID, Path: name}, []byte("one")); err != nil {
		t.Fatal(err)
	}
	if files := inVaultNow(t, c.core.files, at, secret); len(files) != 1 || files[name] != "file one" {
		t.Fatal("the new file cannot be read through its long name")
	}
}

type afterPreparing struct {
	connection.Vaults
	change func() error
}

func (a afterPreparing) PrepareNew(ctx context.Context, at wire.Location, passphrase string, longest int) (store.Vault, error) {
	v, err := a.Vaults.PrepareNew(ctx, at, passphrase, longest)
	if err == nil {
		err = a.change()
	}
	return v, err
}

func TestNewVaultChecksTheSameFolder(t *testing.T) {
	c, original, n := newVaultOn(t, "local")
	other := t.TempDir()
	if err := os.Mkdir(filepath.Join(other, "empty"), 0o700); err != nil {
		t.Fatal(err)
	}
	c.core.Service.Vaults = afterPreparing{c.core.Service.Vaults, func() error {
		_, err := c.core.Update(t.Context(), n.BuildsOn[0].Connection, wire.ConnectionChange{Root: &other, SameFiles: true})
		return err
	}}
	if _, err := c.core.Create(t.Context(), n); wire.CodeOf(err) != wire.CodeChanged {
		t.Errorf("after a change of the root: %v", err)
	}
	if len(inTree(t, original))+len(inTree(t, other)) != 0 {
		t.Error("the folder of a different connection was used")
	}
}

type duringCreation struct {
	vaults.Writes
	check      func()
	loseAnswer bool
}

func (w duringCreation) NewFile(ctx context.Context, at wire.Location, content []byte) (wire.Entry, error) {
	w.check()
	e, err := w.Writes.NewFile(ctx, at, content)
	if w.loseAnswer && err == nil {
		err = wire.Errorf(wire.CodeRemoteTimeout, "only the answer was lost")
	}
	return e, err
}

func TestNewVaultLosesAnAnswer(t *testing.T) {
	c, folder, n := newVaultOn(t, "local")
	table := c.core.files.vaults.table
	to := table.To
	table.To = func(id string) vaults.Writes {
		return duringCreation{Writes: to(id), loseAnswer: true, check: func() {
			if err := c.core.Service.Delete(id, true); wire.CodeOf(err) != wire.CodeInUse {
				t.Errorf("removed the reservation during a write: %v", err)
			}
		}}
	}
	_, err := c.core.Create(t.Context(), n)
	table.To = to
	failed, ok := errors.AsType[*wire.Error](err)
	if !ok || failed.Code != wire.CodeRemoteTimeout || failed.Details == nil || failed.Details.Connection == "" {
		t.Fatalf("missing connection id after an interruption: %v", err)
	}
	id := failed.Details.Connection
	v, err := c.core.Get(id)
	if err != nil || v.Vault == nil || !v.Vault.Locked || !v.Vault.Pending || slices.Contains(v.Can, wire.CanVaultWrite) {
		t.Fatalf("an interrupted vault is not locked: %v", err)
	}
	if _, err := c.core.Copy(t.Context(), id, wire.NewCopy{Label: "Second creation"}); wire.CodeOf(err) != wire.CodeInUse {
		t.Errorf("a pending creation can be duplicated: %v", err)
	}
	if err := c.core.Delete(id, false); wire.CodeOf(err) != wire.CodeInUse {
		t.Errorf("a pending creation can be discarded without confirmation: %v", err)
	}
	if _, err := c.core.Update(t.Context(), n.BuildsOn[0].Connection, wire.ConnectionChange{Root: new(t.TempDir()), SameFiles: true}); wire.CodeOf(err) != wire.CodeInUse {
		t.Errorf("the server can move while a vault is pending: %v", err)
	}
	with := wire.Unlock{Password: n.Options["password"], Remember: true}
	if _, err := c.core.Unlock(t.Context(), id, with); wire.CodeOf(err) != wire.CodeLocked {
		t.Errorf("ordinary unlock: %v", err)
	}
	with.FinishNew = true
	v, err = c.core.Unlock(t.Context(), id, with)
	if err != nil || v.Vault == nil || v.Vault.Locked || v.Vault.Pending || !v.Vault.Remembered {
		t.Fatalf("finishing creation: %v", err)
	}
	if files := inVaultNow(t, c.core.files, at(folder), with.Password); len(files) != 0 {
		t.Error("the new vault has other files")
	}
}

func TestNewVaultCheckedDuringCreation(t *testing.T) {
	c, _, n := newVaultOn(t, "local")
	table := c.core.files.vaults.table
	to := table.To
	checked := false
	table.To = func(id string) vaults.Writes {
		return duringCreation{Writes: to(id), check: func() {
			if checked {
				return
			}
			checked = true
			if _, err := c.core.Check(t.Context(), id); wire.CodeOf(err) != wire.CodeLocked {
				t.Errorf("a check before the last file: %v", err)
			}
			if reason := c.core.queue.Shut(wire.Location{Connection: id}); reason == nil || reason.Code != wire.CodeLocked {
				t.Errorf("no queue wait during creation: %+v", reason)
			}
		}}
	}
	made, err := c.core.Create(t.Context(), n)
	table.To = to
	if err != nil || !checked {
		t.Fatalf("creating the vault: %v, checked %t", err, checked)
	}
	// Works schedules the next attempt. The gate reopens when that attempt succeeds.
	file := filepath.Join(t.TempDir(), "ready.txt")
	if err := os.WriteFile(file, []byte("ready"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := wire.Location{Connection: made.ID}
	copy := c.finished("copy after a check", wire.NewTransfer{Operation: wire.OperationCopy, Sources: wire.Sources(at(file)), Target: &target})
	if copy.Files.Done != 1 {
		t.Fatalf("the first transfer did not finish: %+v", copy.Files)
	}
	if reason := c.core.queue.Shut(target); reason != nil {
		t.Errorf("the queue is still waiting for the completed vault: %+v", reason)
	}
}

func TestNewVaultWillNotFollowServerLink(t *testing.T) {
	c, folder, n := newVaultOn(t, "sftp")
	other := filepath.Join(filepath.Dir(folder), "elsewhere")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	c.core.Service.Vaults = afterPreparing{c.core.Service.Vaults, func() error {
		return os.Symlink(other, filepath.Join(folder, "d"))
	}}
	if _, err := c.core.Create(t.Context(), n); err == nil {
		t.Error("a vault was made through a link")
	}
	if names, err := os.ReadDir(other); err != nil || len(names) != 0 {
		t.Fatalf("wrote through the link: %v, %v", names, err)
	}
}

func TestNewVaultWillNotFollowChangedParent(t *testing.T) {
	c, folder, n := newVaultOn(t, "sftp")
	n.BuildsOn[0].Path += "/letters"
	other := filepath.Join(filepath.Dir(folder), "elsewhere")
	for _, parent := range []string{folder, other} {
		if err := os.MkdirAll(filepath.Join(parent, "letters"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	c.core.Service.Vaults = afterPreparing{c.core.Service.Vaults, func() error {
		if err := os.Rename(folder, folder+".old"); err != nil {
			return err
		}
		return os.Symlink(other, folder)
	}}
	if _, err := c.core.Create(t.Context(), n); err == nil {
		t.Error("a different folder was used")
	}
	if got, err := os.ReadDir(filepath.Join(other, "letters")); err != nil || len(got) != 0 {
		t.Errorf("created a vault outside the chosen folder: %v, %v", got, err)
	}
}
