//go:build unix

package acceptance

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"
	"github.com/dogukanveziroglu/filebridge/internal/cryptomator/testvault"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests change what is in vaults of Cryptomator. What is there afterwards is read by the package cryptomator alone, which fails for everything
// that an app would not open.

// inVault makes a vault in a folder of the disk, which a server shows, and returns the connection to it.
func inVault(e *engine, dir string) string {
	e.t.Helper()
	v, err := testvault.New(vaultPassword)
	if err == nil {
		err = v.WriteDisk(dir)
	}
	if err != nil {
		e.t.Fatal(err)
	}
	return e.openedVault(onServer(e, dir)+":", "Vault")
}

// newCryptomatorVault is newVault for a vault of Cryptomator.
func (p *place) newCryptomatorVault(folder string) *place {
	p.t.Helper()
	root := p.disk(folder)
	made, err := testvault.New(vaultPassword)
	if err != nil {
		p.t.Fatal(err)
	}
	defer made.Lock()
	// The surrounding connection may also encrypt names and contents. The fixture must go through its independent disk adapter.
	if err := plain.MkdirAll(root, 0o700); err != nil {
		p.t.Fatal(err)
	}
	for _, name := range slices.Sorted(maps.Keys(made.Tree)) {
		path := filepath.Join(root, name)
		if made.Tree[name] == nil {
			err = plain.MkdirAll(path, 0o700)
		} else {
			err = plain.WriteFile(path, made.Tree[name], 0o600)
		}
		if err != nil {
			p.t.Fatal(err)
		}
	}
	v := *p
	v.root, v.connection = root, p.openedVault(p.connection+":"+folder, folder)
	if c := p.connectionNamed(folder); c.Vault == nil || c.ID != v.connection {
		p.t.Fatal("the test did not open its Cryptomator vault")
	}
	return &v
}

// openedVault returns the connection to a vault with vaultPassword.
func (e *engine) openedVault(at, label string) string {
	e.t.Helper()
	e.secrets = append(e.secrets, vaultPassword)
	if out, errOut, code := e.run(vaultPassword+"\n", "encrypt", at, "--secret", "password", "--label", label); code != 0 {
		e.t.Fatalf("encrypt: code %d, %s%s", code, out, errOut)
	}
	return e.connectionNamed(label).ID
}

func isVault(root string) bool {
	_, err := plain.Stat(filepath.Join(root, cryptomator.ConfigFile))
	return err == nil
}

// vaultOnDisk reads all of a vault into memory.
func vaultOnDisk(t *testing.T, root string) testvault.Tree {
	t.Helper()
	return readVault(t, root, func(string, error) bool { return false })
}

// readVault is vaultOnDisk. isGone says whether something may be missing that was in the list of its folder right before.
func readVault(t *testing.T, root string, isGone func(name string, err error) bool) testvault.Tree {
	t.Helper()
	tr := testvault.Tree{}
	err := plain.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		name, _ := filepath.Rel(root, path)
		if name == "." {
			return err
		}
		var content []byte
		if err == nil && !d.IsDir() {
			content, err = plain.ReadFile(path)
			content = append([]byte{}, content...)
		}
		if isGone(name, err) {
			delete(tr, name)
			return nil
		}
		tr[name] = content
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

// filesInVault is readFiles for a vault: the content of each file, and "" for a folder, whose path ends with a slash.
func filesInVault(t *testing.T, root string) map[string]string {
	t.Helper()
	all := map[string]string{}
	plain, err := vaultOnDisk(t, root).Plain(vaultPassword)
	if err != nil {
		t.Errorf("no app would open this: %v", err)
	}
	for path, is := range plain {
		if content, isFile := strings.CutPrefix(is, "file "); isFile {
			all[path] = content
		} else if is == "folder" {
			all[path+"/"] = ""
		}
	}
	return all
}

// filesMeanwhile is filesInVault while filebridge is in the middle of something, or was killed there: an entry with a long name can have nothing else in
// it for a moment, and the trash is tidied after the end of a transfer.
func filesMeanwhile(t *testing.T, root string) map[string]string {
	t.Helper()
	tr := readVault(t, root, func(name string, err error) bool { return errors.Is(err, os.ErrNotExist) && isInTrash(name) })
	for path, content := range maps.Clone(tr) {
		folder, name := filepath.Split(path)
		if names.IsTemporary(name) {
			delete(tr, path)
		} else if folder = strings.TrimSuffix(folder, "/"); content != nil && name == cryptomator.NameFile && len(slices.DeleteFunc(tr.Names(folder), names.IsTemporary)) == 1 {
			delete(tr, path)
			delete(tr, folder)
		}
	}
	plain, err := tr.Plain(vaultPassword)
	if err != nil {
		t.Errorf("no app would open this: %v", err)
	}
	all := map[string]string{}
	for path, is := range plain {
		if content, isFile := strings.CutPrefix(is, "file "); isFile {
			all[path] = content
		} else {
			all[path+"/"] = ""
		}
	}
	return all
}

// onlyAVault fails if the server can read something in a vault, or has something of filebridge that nobody takes away any more. After each kill, there
// can be the place of a folder to which nothing leads.
func onlyAVault(t *testing.T, root string, kills int, overFTP bool) {
	t.Helper()
	tr := vaultOnDisk(t, root)
	// FTP cannot prove an operation folder empty. Only its encrypted folder id may remain after everything has come back.
	var keys *cryptomator.Vault
	if overFTP {
		var err error
		if keys, err = cryptomator.Open(t.Context(), tr, vaultPassword); err != nil {
			t.Fatal(err)
		}
		defer keys.Lock()
	}
	marker := regexp.MustCompile(`^filebridge-trash(/\d{4}-\d\d-\d\d_\d{6}_[a-z0-9]{28}(/dirid\.c9r)?)?$`)
	stored := regexp.MustCompile(`^(d(/[A-Z2-7]{2}(/[A-Z2-7]{30}(/([\w=-]+\.c9[rs](/(dir|contents|symlink)\.c9r|/name\.c9s)?|dirid\.c9r|new(/(dir\.c9r|name\.c9s))?))?)?)?|(vault|masterkey)\.cryptomator.*|\.filebridge-trash(/steps|/\d{4}-\d\d-\d\d_\d{6}_[a-z0-9]{28}(/.*)?)?)$`)
	places, folders := 0, 1
	for path, content := range tr {
		if overFTP && marker.MatchString(path) {
			if filepath.Base(path) == cryptomator.BackupFile {
				if _, err := keys.FolderOf(content); err != nil {
					t.Errorf("invalid folder id in the trash: %v", err)
				}
			} else if content != nil {
				t.Errorf("expected %q to be a folder", path)
			}
			continue
		}
		if !stored.MatchString(path) {
			t.Errorf("the server has %q", path)
		}
		if content == nil && strings.HasPrefix(path, "d/") && strings.Count(path, "/") == 2 {
			places++
		}
	}
	for path := range filesInVault(t, root) {
		if strings.HasSuffix(path, "/") {
			folders++
		}
	}
	if places < folders || places > folders+kills {
		t.Errorf("there are %d places for %d folders after %d kills", places, folders, kills)
	}
}

// restoreVaultFolderOnFTP checks the refusal on the wire, the actual bytes at the server and both ways back from the trash.
func restoreVaultFolderOnFTP(t *testing.T, v *place, trash []wire.TrashEntry, want map[string]string) map[string]string {
	t.Helper()
	if len(trash) != 1 || trash[0].Holds != 1 {
		t.Fatalf("expected the folder with a replaced file, got %s", inJSON(trash))
	}
	before := vaultOnDisk(t, v.root)
	why := v.notGone(v.erase(trash...), 1, wire.CodeCannotErase)
	if len(why) != 1 || !strings.Contains(why[0], "complete list") {
		t.Errorf("missing reason for keeping the folder: %v", why)
	}
	if !reflect.DeepEqual(before, vaultOnDisk(t, v.root)) {
		t.Fatal("the refused erase changed the vault or its trash")
	}
	restore := func(id string) {
		t.Helper()
		tr, err := v.restoreEntries(id)
		if err != nil {
			t.Fatal(err)
		}
		v.whole(tr.ID, 1)
	}
	restore(trash[0].ID)
	compareTrees(t, "folder restored after the refusal", filesInVault(t, v.root), want)
	old := v.trash()
	if len(old) != 1 || !old[0].Replaced || old[0].Path != "docs/letter.txt" {
		t.Fatalf("expected the old letter, got %s", inJSON(old))
	}
	restore(old[0].ID)
	want[old[0].Path] = "Dear reader"
	return want
}

// TestVaultThroughItsWholeLife does with a vault what TestEncryptedFolderOnRealServers does with an encrypted folder.
func TestVaultThroughItsWholeLife(t *testing.T) {
	lives := func(t *testing.T, p *place) {
		v := p.newCryptomatorVault("Vault")
		wholeLife(t, v, func() map[string]string { return filesInVault(t, v.root) })
		if server := v.typeOfServer(); server != "webdav" {
			onlyAVault(t, v.root, 0, server == "ftp")
		}
	}
	atEveryRealServer(t, func(t *testing.T, p *place, _ realServer) { lives(t, p) })
	t.Run("WebDAV", func(t *testing.T) {
		t.Parallel()
		e, root := start(t), t.TempDir()
		id := e.add("webdav", "", map[string]string{"url": startDavServer(t, root).URL, "user": "me", "pass": "dav-pass-1"})
		lives(t, &place{engine: e, root: root, connection: id, remote: true, untidy: true})
	})
	t.Run("this computer", func(t *testing.T) {
		t.Parallel()
		lives(t, onThisComputer(start(t), t.TempDir()))
	})
}

// Across the boundary a move verifies the copy and leaves the original in the trash of the source. Each side can restore it.
func TestMoveThroughAVault(t *testing.T) {
	t.Parallel()
	e := start(t)
	root := t.TempDir()
	v := &place{engine: e, connection: inVault(e, root), root: root, remote: true}
	from, out := e.here(), e.here()
	name, text := strings.Repeat("long ", 34)+"letter.txt", strings.Repeat("letters\x00", 17500)
	put(t, from.root, map[string]string{name: text})
	move := func(a, b *place) {
		t.Helper()
		tr := e.complete(e.begin(wire.NewTransfer{Operation: wire.OperationMove, Sources: a.sources(name), Target: b.to("")}))
		if tr.Originals == nil || tr.Originals.Done != 1 || tr.InTrash != 1 {
			t.Fatalf("the original was not put in the trash: %s", summary(tr))
		}
	}
	move(from, v)
	want := map[string]string{name: text}
	compareTrees(t, "in the vault", filesInVault(t, root), want)
	if _, err := os.Stat(from.disk(name)); !os.IsNotExist(err) {
		t.Errorf("the source after a move: %v", err)
	}
	move(v, out)
	if got := readFile(t, out.disk(name)); got != text {
		t.Fatal("a different file came out of the vault")
	}
	if l := v.shown(""); len(l) != 0 {
		t.Fatal("the file is still in the vault")
	}
	for _, p := range []*place{from, v} {
		trash := p.trash()
		if len(trash) != 1 {
			t.Fatalf("expected one original in the trash, found %d", len(trash))
		}
		p.putBack(trash...)
	}
	if readFile(t, from.disk(name)) != text {
		t.Fatal("restoring the plain original changed it")
	}
	compareTrees(t, "the restored file", filesInVault(t, root), want)
}

// TestKilledInAVault does it in a vault, where one step of the queue is several at the server.
func TestKilledInAVault(t *testing.T) {
	t.Parallel()
	killedIn(t, func(p *place) *place { return p.newCryptomatorVault("Vault") })
}

// putsInVault writes a file into a vault as an app does it on another computer.
func putsInVault(t *testing.T, root, name, content string, at time.Time) {
	t.Helper()
	before := vaultOnDisk(t, root)
	keys, err := cryptomator.Open(t.Context(), before, vaultPassword)
	if err != nil {
		t.Fatal(err)
	}
	v := &testvault.Vault{Tree: maps.Clone(before), Vault: keys}
	if err := v.Put(name, content); err != nil {
		t.Fatal(err)
	}
	isNew := testvault.Tree{}
	for path, content := range v.Tree {
		if was, isThere := before[path]; !isThere || string(was) != string(content) {
			isNew[path] = content
		}
	}
	if err := isNew.WriteDisk(root); err != nil {
		t.Fatal(err)
	}
	for path, content := range isNew {
		if content != nil {
			if err := os.Chtimes(filepath.Join(root, path), at, at); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// inVaultAt returns where the content of a file is on the disk.
func inVaultAt(t *testing.T, root, name string) string {
	t.Helper()
	tr := vaultOnDisk(t, root)
	keys, err := cryptomator.Open(t.Context(), tr, vaultPassword)
	if err != nil {
		t.Fatal(err)
	}
	folder, last := filepath.Split(name)
	in, err := (&testvault.Vault{Tree: tr, Vault: keys}).Folder(strings.TrimSuffix(folder, "/"))
	if err != nil {
		t.Fatal(err)
	}
	place, err := in.Path()
	if err != nil {
		t.Fatal(err)
	}
	stored, err := in.Name(last)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(root, place, stored.Content())
}
