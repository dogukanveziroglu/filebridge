package cryptomator

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// server is a folder at a server in memory. A folder is a name with nil.
type server map[string][]byte

func (s server) Read(_ context.Context, path string, most int64) ([]byte, error) {
	content, is := s[path]
	switch {
	case !is:
		return nil, fs.ErrNotExist
	case content == nil:
		return nil, errors.New("is a folder")
	case int64(len(content)) > most:
		return nil, errors.New("too long")
	}
	return bytes.Clone(content), nil
}

func (s server) Create(_ context.Context, path string, content []byte) error {
	if _, is := s[path]; is {
		return fs.ErrExist
	}
	if above := above(path); above != "" {
		if content, is := s[above]; !is || content != nil {
			return fmt.Errorf("%s: %w", above, fs.ErrNotExist)
		}
	}
	s[path] = append([]byte{}, content...)
	return nil
}

func (s server) Replace(_ context.Context, path string, was, content []byte) error {
	if there, is := s[path]; !is || !bytes.Equal(there, was) {
		return errors.New("somebody has changed it")
	}
	s[path] = append([]byte{}, content...)
	return nil
}

func (s server) MakeFolder(_ context.Context, path string) error {
	for i, c := range path + "/" {
		if c == '/' {
			if content := s[path[:i]]; content != nil {
				return fmt.Errorf("%s: %w", path[:i], fs.ErrExist)
			}
			s[path[:i]] = nil
		}
	}
	return nil
}

// above is the folder of a path, with slashes on every system. package path has it too, but there "." is the first one.
func above(path string) string { return path[:max(strings.LastIndexByte(path, '/'), 0)] }

// names lists a folder.
func (s server) names(folder string) (names []string) {
	for path := range s {
		if rest, is := strings.CutPrefix(path, folder+"/"); is && !strings.Contains(rest, "/") {
			names = append(names, rest)
		}
	}
	slices.Sort(names)
	return names
}

func (s server) clone() server { return maps.Clone(s) }

// readDisk takes a folder of this computer into memory, and writeDisk is the way back.
func readDisk(t testing.TB, root string) server {
	t.Helper()
	s := server{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		name, _ := filepath.Rel(root, path)
		if err != nil || name == "." {
			return err
		}
		var content []byte
		if !d.IsDir() {
			if content, err = os.ReadFile(path); content == nil {
				content = []byte{}
			}
		}
		s[filepath.ToSlash(name)] = content
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (s server) writeDisk(t testing.TB, root string) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(s)) {
		path, err := filepath.Join(root, filepath.FromSlash(name)), error(nil)
		if s[name] == nil {
			err = os.MkdirAll(path, 0o755)
		} else {
			err = os.WriteFile(path, s[name], 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// tree is what a person sees: the names with slashes, and a folder, a link or the content of a file for each.
type tree map[string]thing

type thing struct {
	kind    Kind
	content string // of a link, where it leads
}

func (tr tree) diff(other tree) string {
	var all []string
	for _, name := range slices.Sorted(maps.Keys(tr)) {
		if there, is := other[name]; !is {
			all = append(all, fmt.Sprintf("%q is missing", name))
		} else if there != tr[name] {
			all = append(all, fmt.Sprintf("%q is kind %d with %d bytes, want kind %d with %d", name, there.kind, len(there.content), tr[name].kind, len(tr[name].content)))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(other)) {
		if _, is := tr[name]; !is {
			all = append(all, fmt.Sprintf("%q is too much", name))
		}
	}
	return strings.Join(all, "\n")
}

// write puts all of it into a folder of a vault, in the order in which the queue will do it: the place of a folder comes before its entry.
func (tr tree) write(v *Vault, s server, to Folder) error {
	folders := map[string]Folder{"": to}
	for _, path := range slices.Sorted(maps.Keys(tr)) {
		into, is := folders[above(path)]
		if !is {
			return fmt.Errorf("%q has no folder", path)
		}
		one, content := tr[path], []byte(tr[path].content)
		if one.kind == Directory {
			made := v.NewFolder()
			folders[path], content = made, []byte(made.ID())
			place, err := made.Path()
			if err != nil {
				return err
			}
			if err := s.MakeFolder(context.Background(), place); err != nil {
				return err
			}
			backup, err := made.Backup()
			if err != nil {
				return err
			}
			if err := s.Create(context.Background(), place+"/"+BackupFile, backup); err != nil {
				return err
			}
		}
		if err := put(v, s, into, path[strings.LastIndexByte(path, '/')+1:], one.kind, content); err != nil {
			return err
		}
	}
	return nil
}

func put(v *Vault, s server, f Folder, plain string, kind Kind, content []byte) error {
	place, err := f.Path()
	if err != nil {
		return err
	}
	n, err := f.Name(plain)
	if err != nil {
		return err
	}
	entry := place + "/" + n.Stored
	at := place + "/" + n.Content()
	switch kind {
	case Directory:
		at = entry + "/" + DirFile
	case Link:
		at = entry + "/" + LinkFile
	}
	if kind != File || n.IsShort() {
		if err := s.MakeFolder(context.Background(), entry); err != nil {
			return err
		}
	}
	if n.IsShort() {
		if err := s.Create(context.Background(), entry+"/"+NameFile, []byte(n.Long)); err != nil {
			return err
		}
	}
	if kind != Directory {
		if content, err = v.SealSmall(content); err != nil {
			return err
		}
	}
	return s.Create(context.Background(), at, content)
}

// readTree goes through a folder of a vault and everything in it. The second result has what does not open, by its path at the server.
func readTree(v *Vault, s server, f Folder) (tree, map[string]error) {
	all, bad := tree{}, map[string]error{}
	seen := map[string]bool{}
	var into func(f Folder, above string)
	into = func(f Folder, above string) {
		place, err := f.Path()
		if err != nil || seen[f.ID()] || s[place] != nil {
			bad[above] = errors.Join(err, errors.New("has no place, or was there already"))
			return
		}
		seen[f.ID()] = true
		if _, is := s[place]; !is {
			bad[above] = fs.ErrNotExist
			return
		}
		for _, stored := range s.names(place) {
			entry := place + "/" + stored
			if stored == BackupFile {
				if of, err := v.FolderOf(s[entry]); err != nil || of != f {
					bad[entry] = fmt.Errorf("it has the id %q and not %q: %v", of.ID(), f.ID(), err)
				}
				continue
			}
			o, err := f.Open(stored, s[entry+"/"+NameFile])
			if err != nil {
				bad[entry] = err
				continue
			}
			path := above + o.Name
			if o.Added != "" {
				bad[entry] = fmt.Errorf("%q with %q behind it", path, o.Added)
				continue
			}
			kind, at := File, entry
			if s[entry] == nil {
				if kind, err = KindOf(s.names(entry)); err != nil {
					bad[entry] = err
					continue
				}
				at += "/" + map[Kind]string{File: ContentFile, Directory: DirFile, Link: LinkFile}[kind]
			}
			if kind == Directory {
				next, err := v.Folder(s[at])
				if err != nil {
					bad[entry] = err
					continue
				}
				all[path] = thing{kind: Directory}
				into(next, path+"/")
				continue
			}
			content, err := v.OpenSmall(s[at])
			if err != nil {
				bad[entry] = err
				continue
			}
			all[path] = thing{kind, string(content)}
		}
	}
	into(f, "")
	return all, bad
}

// newVaultAt makes a vault in memory. scrypt with the usual cost takes 35 ms, so most tests take the keys as they are.
func newVaultAt(t testing.TB, cipher string) (*Vault, server) {
	t.Helper()
	return vaultWith(t, cipher, random(keySize), random(keySize))
}

// sameVault always has the same keys. Go runs a fuzz test in several processes, and what one has written has to open in another one.
func sameVault(t testing.TB, cipher string) *Vault {
	t.Helper()
	v, _ := vaultWith(t, cipher, bytes.Repeat([]byte{1}, keySize), bytes.Repeat([]byte{2}, keySize))
	return v
}

func vaultWith(t testing.TB, cipher string, content, mac []byte) (*Vault, server) {
	t.Helper()
	k, err := newKeys(content, mac)
	if err != nil {
		t.Fatal(err)
	}
	v, err := newVault(Info{Format: 8, Cipher: cipher, Longest: usualLongest, ID: "of a test"}, k)
	if err != nil {
		t.Fatal(err)
	}
	s := server{}
	place, err := v.Root().Path()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.MakeFolder(t.Context(), place); err != nil {
		t.Fatal(err)
	}
	return v, s
}

// both runs a test with each way to encrypt contents.
func both(t *testing.T, run func(t *testing.T, cipher string)) {
	for _, cipher := range []string{SIVGCM, SIVCTRMAC} {
		t.Run(cipher, func(t *testing.T) { run(t, cipher) })
	}
}

// oneByte gives one byte with each call, as a slow line can.
type oneByte struct{ io.Reader }

func (r oneByte) Read(p []byte) (int, error) { return r.Reader.Read(p[:min(len(p), 1)]) }
