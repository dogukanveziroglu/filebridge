// Package testvault makes and reads whole vaults of Cryptomator in memory, for tests of other packages. It uses only the package cryptomator, so a
// test that compares with it does not believe what the engine finds.
package testvault

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/aes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"

	"golang.org/x/crypto/scrypt"
)

// TheirPassphrase opens testdata/theirs.zip of the package cryptomator, which the program of Cryptomator has written.
const TheirPassphrase = "correct horse b\u00e4ttery"

// Tree is a folder at a server: the content of files by their paths, and nil for a folder.
type Tree map[string][]byte

// Read implements cryptomator.Files.
func (tr Tree) Read(_ context.Context, path string, most int64) ([]byte, error) {
	content, is := tr[path]
	switch {
	case !is || content == nil:
		return nil, fs.ErrNotExist
	case int64(len(content)) > most:
		return nil, errors.New("too long")
	}
	return content, nil
}

// Create implements cryptomator.Files, and Replace and MakeFolder do too.
func (tr Tree) Create(_ context.Context, path string, content []byte) error {
	tr[path] = append([]byte{}, content...)
	return nil
}

// Replace is Create.
func (tr Tree) Replace(ctx context.Context, path string, _, content []byte) error {
	return tr.Create(ctx, path, content)
}

// MakeFolder also makes those above.
func (tr Tree) MakeFolder(_ context.Context, path string) error {
	for i, c := range path + "/" {
		if c == '/' {
			tr[path[:i]] = nil
		}
	}
	return nil
}

// Names lists a folder.
func (tr Tree) Names(folder string) (names []string) {
	for path := range tr {
		if rest, is := strings.CutPrefix(path, folder+"/"); is && !strings.Contains(rest, "/") {
			names = append(names, rest)
		}
	}
	slices.Sort(names)
	return names
}

// Unzip reads an archive.
func Unzip(path string) (Tree, error) {
	z, err := zip.OpenReader(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = z.Close() }()
	tr := Tree{}
	for _, f := range z.File {
		name := strings.TrimSuffix(f.Name, "/")
		if f.FileInfo().IsDir() {
			tr[name] = nil
			continue
		}
		in, err := f.Open()
		if err != nil {
			return nil, err
		}
		content, err := io.ReadAll(in)
		if err := errors.Join(err, in.Close()); err != nil {
			return nil, err
		}
		tr[name] = append([]byte{}, content...)
	}
	return tr, nil
}

// WriteDisk writes all of it into a folder of this computer.
func (tr Tree) WriteDisk(root string) error {
	for _, name := range slices.Sorted(maps.Keys(tr)) {
		path, err := filepath.Join(root, filepath.FromSlash(name)), error(nil)
		if tr[name] == nil {
			err = os.MkdirAll(path, 0o755)
		} else {
			err = os.WriteFile(path, tr[name], 0o644)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// Vault is one that a test makes.
type Vault struct {
	Tree
	*cryptomator.Vault
}

// New makes an empty one.
func New(passphrase string) (*Vault, error) {
	tr := Tree{}
	v, err := cryptomator.Create(context.Background(), tr, cryptomator.NewVault{Passphrase: passphrase})
	return &Vault{tr, v}, err
}

// Put makes a file, and Folder a folder, each with those above it. Link makes a link.
func (v *Vault) Put(path, content string) error {
	in, name, err := v.above(path)
	if err != nil {
		return err
	}
	sealed, err := v.SealSmall([]byte(content))
	if err != nil {
		return err
	}
	return v.entry(in, name, cryptomator.ContentFile, sealed)
}

// Link makes a link.
func (v *Vault) Link(path, to string) error {
	in, name, err := v.above(path)
	if err != nil {
		return err
	}
	sealed, err := v.SealSmall([]byte(to))
	if err != nil {
		return err
	}
	return v.entry(in, name, cryptomator.LinkFile, sealed)
}

func (v *Vault) above(path string) (cryptomator.Folder, string, error) {
	i := strings.LastIndexByte(path, '/')
	if i < 0 {
		return v.Root(), path, nil
	}
	in, err := v.Folder(path[:i])
	return in, path[i+1:], err
}

// Folder returns a folder, and makes what is missing of it.
func (v *Vault) Folder(path string) (cryptomator.Folder, error) {
	if path == "" {
		return v.Root(), nil
	}
	in, name, err := v.above(path)
	if err != nil {
		return in, err
	}
	entry, err := Entry(in, name)
	if err != nil {
		return in, err
	}
	if id, is := v.Tree[entry+"/"+cryptomator.DirFile]; is {
		return v.Vault.Folder(id)
	}
	f := v.NewFolder()
	place, err := f.Path()
	if err != nil {
		return f, err
	}
	backup, err := f.Backup()
	if err != nil {
		return f, err
	}
	_ = v.MakeFolder(context.Background(), place)
	v.Tree[place+"/"+cryptomator.BackupFile] = backup
	return f, v.entry(in, name, cryptomator.DirFile, []byte(f.ID()))
}

// Entry returns where the entry with a name is.
func Entry(in cryptomator.Folder, name string) (string, error) {
	place, err := in.Path()
	if err != nil {
		return "", err
	}
	stored, err := in.Name(name)
	return place + "/" + stored.Stored, err
}

func (v *Vault) entry(in cryptomator.Folder, name, what string, content []byte) error {
	entry, err := Entry(in, name)
	if err != nil {
		return err
	}
	stored, _ := in.Name(name)
	if !stored.IsShort() && what == cryptomator.ContentFile {
		v.Tree[entry] = content
		return nil
	}
	v.Tree[entry] = nil
	v.Tree[entry+"/"+what] = content
	if stored.IsShort() {
		v.Tree[entry+"/"+cryptomator.NameFile] = []byte(stored.Long)
	}
	return nil
}

// Plain returns what a person sees in a vault: "folder", "link to …" or "file …" with its content, by the paths.
func (tr Tree) Plain(passphrase string) (map[string]string, error) {
	v, err := cryptomator.Open(context.Background(), tr, passphrase)
	if err != nil {
		return nil, err
	}
	return tr.PlainWith(v)
}

// PlainWith is Plain for somebody who has the keys.
func (tr Tree) PlainWith(v *cryptomator.Vault) (map[string]string, error) {
	all := map[string]string{}
	var read func(f cryptomator.Folder, above string) error
	read = func(f cryptomator.Folder, above string) error {
		place, err := f.Path()
		if err != nil {
			return err
		}
		for _, stored := range tr.Names(place) {
			if stored == cryptomator.BackupFile {
				continue
			}
			entry := place + "/" + stored
			name, err := f.Open(stored, tr[entry+"/"+cryptomator.NameFile])
			if err != nil {
				return fmt.Errorf("%s: %w", entry, err)
			}
			path := above + name.Name
			kind, content := cryptomator.File, tr[entry]
			if content == nil {
				if kind, err = cryptomator.KindOf(tr.Names(entry)); err != nil {
					return fmt.Errorf("%s: %w", entry, err)
				}
				content = tr[entry+"/"+cryptomator.ContentFile]
			}
			switch kind {
			case cryptomator.Directory:
				in, err := v.Folder(tr[entry+"/"+cryptomator.DirFile])
				if err != nil {
					return err
				}
				all[path] = "folder"
				if err := read(in, path+"/"); err != nil {
					return err
				}
			case cryptomator.Link:
				to, err := v.OpenSmall(tr[entry+"/"+cryptomator.LinkFile])
				if err != nil {
					return err
				}
				all[path] = "link to " + string(to)
			default:
				plain, err := v.OpenSmall(content)
				if err != nil {
					return fmt.Errorf("%s: %w", entry, err)
				}
				all[path] = "file " + string(bytes.Clone(plain))
			}
		}
		return nil
	}
	return all, read(v.Root(), "")
}

// Older makes a vault of format 7 out of one of format 8 with the older cipher: without ConfigFile, and with a version in KeyFile that its keys prove.
// The app has written that until 2021.
func (tr Tree) Older(passphrase string) error {
	var k struct {
		Version    int    `json:"version"`
		Salt       []byte `json:"scryptSalt"`
		Cost       int    `json:"scryptCostParam"`
		Block      int    `json:"scryptBlockSize"`
		Content    []byte `json:"primaryMasterKey"`
		MAC        []byte `json:"hmacMasterKey"`
		VersionMAC []byte `json:"versionMac"`
	}
	if err := json.Unmarshal(tr[cryptomator.KeyFile], &k); err != nil {
		return err
	}
	with, err := scrypt.Key([]byte(passphrase), k.Salt, k.Cost, k.Block, 1, 32)
	if err != nil {
		return err
	}
	block, err := aes.NewCipher(with)
	if err != nil {
		return err
	}
	// RFC 3394, "Key Unwrap", index based.
	a, r := bytes.Clone(k.MAC[:8]), bytes.Clone(k.MAC[8:])
	n := len(r) / 8
	for j := 5; j >= 0; j-- {
		for i := n; i >= 1; i-- {
			both := binary.BigEndian.AppendUint64(nil, binary.BigEndian.Uint64(a)^uint64(n*j+i))
			both = append(both, r[8*i-8:8*i]...)
			block.Decrypt(both, both)
			copy(a, both[:8])
			copy(r[8*i-8:], both[8:])
		}
	}
	if !bytes.Equal(a, bytes.Repeat([]byte{0xa6}, 8)) {
		return errors.New("that is not the passphrase")
	}
	k.Version = 7
	version := hmac.New(sha256.New, r)
	version.Write([]byte{0, 0, 0, 7})
	k.VersionMAC = version.Sum(nil)
	if tr[cryptomator.KeyFile], err = json.Marshal(k); err != nil {
		return err
	}
	delete(tr, cryptomator.ConfigFile)
	return nil
}
