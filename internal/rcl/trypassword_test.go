package rcl

import (
	"bytes"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/crypt"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/obscure"
)

// vault is a folder in which rclone itself writes with a password.
type vault struct {
	t      *testing.T
	dir    string
	cipher *crypt.Cipher
}

func newVault(t *testing.T, dir, password string, others ...string) vault {
	t.Helper()
	options := configmap.Simple{"filename_encryption": "standard", "directory_name_encryption": "true", "filename_encoding": "base32", "suffix": ".bin", "password": obscure.MustObscure(password)}
	for i := 0; i < len(others); i += 2 {
		if options[others[i]] = others[i+1]; others[i] == "password2" {
			options[others[i]] = obscure.MustObscure(others[i+1])
		}
	}
	cipher, err := crypt.NewCipher(options)
	if err != nil {
		t.Fatal(err)
	}
	return vault{t, dir, cipher}
}

// write writes a file of a size at a path of the user, and returns where it is.
func (v vault) write(path string, size int) string {
	v.t.Helper()
	in, err := v.cipher.EncryptData(bytes.NewReader(make([]byte, size)))
	if err != nil {
		v.t.Fatal(err)
	}
	stored, err := io.ReadAll(in)
	if err != nil {
		v.t.Fatal(err)
	}
	return writeFile(v.t, filepath.Join(v.dir, v.cipher.EncryptFileName(path)), string(stored))
}

func writeFile(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// addDisk stores a connection to a folder of this computer.
func (s *fakeStore) addDisk(t *testing.T, id, folder string) string {
	t.Helper()
	if err := s.Add(store.Connection{ID: id, Label: id, Type: "local", Root: folder, Options: map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	return id
}

const plainText = "This text is longer than forty-eight bytes, and nobody has encrypted it."

const oneTemporary = "fb-abcdefghijklmnopqrstuvwxyz.partial"

// lookCase is a folder and what a look has to say about it.
type lookCase struct {
	fill     func(t *testing.T, dir string)
	password string            // "right" if it is empty; "-" for none
	options  map[string]string // nil: they have to be found out
	state    wire.LookState
	settings string // found out
	unsure   string
	names    string
	foreign  int64
	ours     bool
}

func right(others ...string) func(t *testing.T, dir string) {
	return func(t *testing.T, dir string) {
		v := newVault(t, dir, "right", others...)
		v.write("letter.txt", 100)
		v.write("photos/one.jpg", 100)
	}
}

// renamed has some files in it, and another program has given one of them another name.
func renamed(front, behind string, files []string, others ...string) func(t *testing.T, dir string) {
	return func(t *testing.T, dir string) {
		v := newVault(t, dir, "right", others...)
		for _, file := range files {
			v.write(file, 100)
		}
		at := v.write("notes.txt", 100)
		if err := os.Rename(at, filepath.Join(dir, front+filepath.Base(at)+behind)); err != nil {
			t.Fatal(err)
		}
	}
}

// readable has files whose names everybody can read, with an ending.
func readable(suffix string, files ...string) func(t *testing.T, dir string) {
	return func(t *testing.T, dir string) {
		for _, file := range files {
			newVault(t, dir, "right", "filename_encryption", "off", "suffix", suffix).write(file, 100)
		}
	}
}

// otherName has a file to which somebody has given a name of their own, and some more in a folder with a readable name.
func otherName(photos int) func(t *testing.T, dir string) {
	return func(t *testing.T, dir string) {
		v := newVault(t, dir, "right", "directory_name_encryption", "false")
		for i := range photos {
			v.write(fmt.Sprintf("photos/%d.jpg", i), 100)
		}
		if err := os.Rename(v.write("letter.txt", 100), filepath.Join(dir, "my letter")); err != nil {
			t.Fatal(err)
		}
	}
}

func emptyFolders(t *testing.T, dir string) {
	for i := range 25 {
		if err := os.Mkdir(filepath.Join(dir, fmt.Sprint(i)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

func lookCases() map[string]lookCase {
	usual := map[string]string{}
	return map[string]lookCase{
		"no folder":          {fill: func(t *testing.T, dir string) { _ = os.Remove(dir) }, state: wire.LookMissing},
		"nothing":            {fill: func(*testing.T, string) {}, state: wire.LookEmpty},
		"only empty folders": {fill: func(t *testing.T, dir string) { _ = os.MkdirAll(filepath.Join(dir, "a", "b"), 0o700) }, state: wire.LookEmpty, foreign: 1},
		"what does not count": {fill: func(t *testing.T, dir string) {
			for _, name := range []string{".DS_Store", "Thumbs.db", "desktop.ini", "._letter.txt"} {
				writeFile(t, filepath.Join(dir, name), plainText)
			}
			_ = os.Mkdir(filepath.Join(dir, ".filebridge-trash"), 0o700)
		}, state: wire.LookEmpty},
		"something in the trash": {fill: func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, ".filebridge-trash", "2026-12-28_140322_abc", "letter.txt"), plainText)
		}, state: wire.LookEmpty, ours: true},
		"plain files":                  {fill: func(t *testing.T, dir string) { writeFile(t, filepath.Join(dir, "letter.txt"), plainText) }, state: wire.LookPlain, foreign: 1},
		"plain files, and nobody asks": {fill: func(t *testing.T, dir string) { writeFile(t, filepath.Join(dir, "letter.txt"), plainText) }, password: "-", state: wire.LookPlain},
		"names like hashes": {fill: func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, strings.Repeat("0123456789abcdef", 4)), plainText)
		}, state: wire.LookPlain, foreign: 1},
		"encrypted, and nobody has asked": {fill: right(), password: "-", state: wire.LookEncrypted},
		"readable, and nobody has asked":  {fill: right("filename_encryption", "off"), password: "-", state: wire.LookEncrypted},

		"the usual settings": {fill: right(), state: wire.LookFits, names: "letter.txt photos"},
		"base64":             {fill: right("filename_encoding", "base64"), state: wire.LookFits, settings: "filename_encoding=base64", names: "letter.txt photos"},
		"long names":         {fill: right("filename_encoding", "base32768"), state: wire.LookFits, settings: "filename_encoding=base32768", names: "letter.txt photos"},
		"readable folders":   {fill: right("directory_name_encryption", "false"), state: wire.LookFits, settings: "directory_name_encryption=false", names: "letter.txt"},
		"obfuscated names":   {fill: right("filename_encryption", "obfuscate"), state: wire.LookFits, settings: "filename_encryption=obfuscate", names: "letter.txt one.jpg photos"},
		"obfuscated names, and readable folders": {fill: right("filename_encryption", "obfuscate", "directory_name_encryption", "false"), state: wire.LookFits,
			settings: "directory_name_encryption=false filename_encryption=obfuscate", names: "letter.txt one.jpg"},
		"readable names":         {fill: right("filename_encryption", "off"), state: wire.LookFits, settings: "filename_encryption=off", names: "letter.txt one.jpg"},
		"with a second password": {fill: right("password2", "salt"), password: "right salt", state: wire.LookFits, names: "letter.txt photos"},
		"the second is missing":  {fill: right("password2", "salt"), state: wire.LookWrong, foreign: 2},
		"no folder in it": {fill: func(t *testing.T, dir string) { newVault(t, dir, "right").write("a.jpg", 100) },
			state: wire.LookFits, unsure: "directory_name_encryption", names: "a.jpg"},
		"endings of their own": {fill: func(t *testing.T, dir string) {
			v := newVault(t, dir, "right", "filename_encryption", "off", "suffix", "none")
			v.write("a.jpg", 100)
			v.write("b.jpg", 200)
		}, state: wire.LookFits, settings: "filename_encryption=off suffix=.jpg", unsure: "suffix", names: "a b"},
		"several endings": {fill: func(t *testing.T, dir string) {
			v := newVault(t, dir, "right", "filename_encryption", "off", "suffix", "none")
			v.write("a.jpg", 100)
			v.write("b.png", 200)
			writeFile(t, filepath.Join(dir, "c.txt"), plainText)
		}, state: wire.LookFits, settings: "filename_encryption=off suffix=none"},

		"one file with the usual ending": {fill: func(t *testing.T, dir string) { // which is a part of its own name
			v := newVault(t, dir, "right", "filename_encryption", "off", "suffix", "none")
			v.write("firmware.bin", 100)
			v.write("readme.txt", 200)
		}, state: wire.LookFits, settings: "filename_encryption=off suffix=none"},

		"files that are called .bin themselves": {fill: readable(".enc", "firmware.bin", "rom.bin"), state: wire.LookFits, settings: "filename_encryption=off suffix=.enc", unsure: "suffix", names: "firmware.bin rom.bin"},
		"parts of a file that is called .bin":   {fill: readable("none", "backup.bin.001", "backup.bin.002"), state: wire.LookFits, settings: "filename_encryption=off suffix=none"},
		"another ending behind the usual one": {fill: func(t *testing.T, dir string) {
			at := newVault(t, dir, "right", "filename_encryption", "off").write("b.jpg", 100)
			_ = os.Rename(at, at+".bak")
			readable(".bin", "a.jpg")(t, dir)
		}, state: wire.LookFits, settings: "filename_encryption=off suffix=.bin", unsure: "suffix", names: "a.jpg", foreign: 1},
		"another ending than the settings say": {fill: readable(".enc", "firmware.bin"), options: map[string]string{"filename_encryption": "off"}, state: wire.LookOther, foreign: 1},

		// A NAS, a disk or a program has these for itself, and the trash and the snapshots have files that were in the encrypted folder.
		"folders of a system": {fill: func(t *testing.T, dir string) {
			v := newVault(t, dir, "right")
			name := filepath.Base(v.write("letter.txt", 100))
			for _, folder := range []string{"@eaDir", "lost+found", "System Volume Information"} {
				_ = os.Mkdir(filepath.Join(dir, folder), 0o700)
			}
			for _, folder := range []string{"#recycle", ".snapshots/daily.0", "$RECYCLE.BIN/S-1-5", "_gsdata_", "~snapshot"} {
				newVault(t, filepath.Join(dir, folder), "right").write("old.txt", 100)
			}
			writeFile(t, filepath.Join(dir, "lost+found", "#"+name), plainText)
		}, state: wire.LookFits, unsure: "directory_name_encryption", names: "letter.txt", foreign: 8},
		"a folder in one of a system, and an empty file": {fill: func(t *testing.T, dir string) { // so the look goes into the trash itself
			newVault(t, dir, "right").write("todo.txt", 0)
			newVault(t, filepath.Join(dir, ".Trash-1000", "files"), "right").write("old.txt", 100)
		}, state: wire.LookFits, unsure: "directory_name_encryption", names: "old.txt todo.txt", foreign: 1},
		"a copy of the folder in a plain one": {fill: func(t *testing.T, dir string) {
			newVault(t, dir, "right").write("letter.txt", 100)
			right()(t, filepath.Join(dir, "old"))
		}, state: wire.LookFits, unsure: "directory_name_encryption", names: "letter.txt", foreign: 1},
		"readable folders, and a file deep inside": {fill: func(t *testing.T, dir string) {
			v := newVault(t, dir, "right", "directory_name_encryption", "false")
			v.write("letter.txt", 100)
			v.write("photos/2026/may/a.jpg", 100)
		}, state: wire.LookFits, settings: "directory_name_encryption=false", names: "letter.txt"},

		"a second copy":                  {fill: renamed("", " (1)", nil), state: wire.LookFits, unsure: "directory_name_encryption", foreign: 1},
		"a copy of another computer":     {fill: renamed("", "-DESKTOP", nil, "filename_encoding", "base64"), state: wire.LookFits, settings: "filename_encoding=base64", unsure: "directory_name_encryption", foreign: 1},
		"a copy with something in front": {fill: renamed("Copy of ", "", nil), state: wire.LookFits, unsure: "directory_name_encryption", foreign: 1},
		"a second copy of a folder": {fill: func(t *testing.T, dir string) {
			v := newVault(t, dir, "right")
			v.write("letter.txt", 100)
			folder := filepath.Dir(v.write("photos/a.jpg", 100))
			_ = os.Rename(folder, folder+" (1)")
		}, state: wire.LookFits, unsure: "directory_name_encryption", names: "letter.txt", foreign: 1},
		"a second copy beside folders": {fill: renamed("", " (1)", []string{"photos/a.jpg"}), state: wire.LookFits, names: "photos", foreign: 1},
		"another name beside folders": {fill: func(t *testing.T, dir string) {
			v := newVault(t, dir, "right")
			v.write("photos/a.jpg", 100)
			_ = os.Rename(v.write("letter.txt", 100), filepath.Join(dir, "my letter"))
		}, state: wire.LookFits, names: "photos", foreign: 1},
		"another name beside readable folders": {fill: otherName(5), state: wire.LookFits, settings: "directory_name_encryption=false", names: "0.jpg 1.jpg 2.jpg 3.jpg 4.jpg", foreign: 1},
		"another name, and the settings are right": {fill: otherName(5), options: map[string]string{"directory_name_encryption": "false"}, state: wire.LookFits,
			settings: "directory_name_encryption=false", names: "0.jpg 1.jpg 2.jpg 3.jpg 4.jpg", foreign: 1},
		"another name, and nothing else in many folders": {fill: func(t *testing.T, dir string) {
			otherName(0)(t, dir)
			emptyFolders(t, dir)
		}, state: wire.LookUnknown, settings: "suffix=none", unsure: "filename_encryption directory_name_encryption", foreign: 26},
		"readable names, and nothing else in many folders": {fill: func(t *testing.T, dir string) {
			readable("none", "a.jpg", "b.png")(t, dir)
			emptyFolders(t, dir)
		}, state: wire.LookFits, settings: "filename_encryption=off suffix=none"},
		"other settings, and nothing else in many folders": {fill: func(t *testing.T, dir string) { // one such name can be by chance, and two are not
			readable("none", "a.jpg", "b.png")(t, dir)
			emptyFolders(t, dir)
		}, options: usual, state: wire.LookOther, foreign: 27},
		"a second copy beside readable folders": {fill: renamed("", " (1)", []string{"photos/a.jpg"}, "directory_name_encryption", "false"), state: wire.LookFits, settings: "directory_name_encryption=false", foreign: 1},
		"a second copy among obfuscated names": {fill: renamed("", " (1)", []string{"photos/a.jpg", "b.jpg"}, "filename_encryption", "obfuscate"),
			state: wire.LookFits, settings: "filename_encryption=obfuscate", names: "a.jpg b.jpg photos", foreign: 1},
		"a second copy among readable names": {fill: renamed("", " (1)", []string{"photos/a.jpg", "b.jpg"}, "filename_encryption", "off"),
			state: wire.LookFits, settings: "filename_encryption=off", names: "a.jpg b.jpg", foreign: 1},
		"a second copy, and the settings are right": {fill: renamed("", " (1)", []string{"photos/a.jpg"}), options: usual, state: wire.LookFits, names: "photos", foreign: 1},
		"a second copy, and the names are readable": {fill: renamed("", " (1)", []string{"photos/a.jpg"}, "filename_encryption", "off"), options: map[string]string{"filename_encryption": "off"},
			state: wire.LookFits, settings: "filename_encryption=off", foreign: 1},
		"a second copy, and the names are obfuscated": {fill: renamed("", " (1)", []string{"photos/a.jpg"}, "filename_encryption", "obfuscate"), options: map[string]string{"filename_encryption": "obfuscate"},
			state: wire.LookFits, settings: "filename_encryption=obfuscate", names: "photos", foreign: 1},

		"another password": {fill: right(), password: "wrong", state: wire.LookWrong, foreign: 2},
		"another password for readable names": {fill: right("filename_encryption", "off"), password: "wrong", options: map[string]string{"filename_encryption": "off"},
			state: wire.LookWrong},
		"only a folder of another password": {fill: func(t *testing.T, dir string) {
			_ = os.Mkdir(filepath.Join(dir, newVault(t, dir, "right").cipher.EncryptDirName("docs")), 0o700)
		}, password: "wrong", state: wire.LookWrong, foreign: 1},
		"only a folder": {fill: func(t *testing.T, dir string) {
			_ = os.Mkdir(filepath.Join(dir, newVault(t, dir, "right").cipher.EncryptDirName("docs")), 0o700)
		}, state: wire.LookFits, names: "docs"},
		"an empty file": {fill: func(t *testing.T, dir string) { newVault(t, dir, "right").write("empty", 0) },
			state: wire.LookFits, names: "empty", unsure: "directory_name_encryption"},
		"an empty file with a readable name": {fill: func(t *testing.T, dir string) {
			newVault(t, dir, "right", "filename_encryption", "off").write("empty", 0)
		},
			options: map[string]string{"filename_encryption": "off"}, state: wire.LookPlain},
		// The name opens, but the only block does not: perhaps by chance, or the file is damaged.
		"only a name": {fill: func(t *testing.T, dir string) {
			name := newVault(t, dir, "right").cipher.EncryptFileName("letter.txt")
			_ = os.Rename(newVault(t, dir, "wrong").write("x", 100), filepath.Join(dir, name))
		}, state: wire.LookWrong},

		"other names than the settings say": {fill: right("filename_encryption", "off"), options: usual, state: wire.LookOther, foreign: 2},
		"another encoding":                  {fill: right("filename_encoding", "base64"), options: usual, state: wire.LookOther, foreign: 2},
		"names that are not readable":       {fill: right(), options: map[string]string{"filename_encryption": "off"}, state: wire.LookOther, foreign: 1},
		"the settings are right":            {fill: right("filename_encoding", "base64"), options: map[string]string{"filename_encoding": "base64"}, state: wire.LookFits, settings: "filename_encoding=base64", names: "letter.txt photos"},
		"only the names are encrypted": {fill: func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, newVault(t, dir, "right").cipher.EncryptFileName("letter.txt")), plainText)
		}, state: wire.LookOther},
		"only the names, and the settings say so": {fill: func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, newVault(t, dir, "right").cipher.EncryptFileName("letter.txt")), plainText)
		}, options: map[string]string{"no_data_encryption": "true"}, state: wire.LookFits, settings: "no_data_encryption=true", names: "letter.txt"},
		"the content too, and the settings deny it": {fill: right(), options: map[string]string{"no_data_encryption": "true"}, state: wire.LookOther},

		"files of others beside them": {fill: func(t *testing.T, dir string) {
			right()(t, dir)
			writeFile(t, filepath.Join(dir, "plain.txt"), plainText)
			writeFile(t, filepath.Join(dir, ".DS_Store"), plainText)
			other := newVault(t, dir, "wrong")
			for i := range 3 {
				other.write(fmt.Sprint("small", i), 60+i)
			}
		}, state: wire.LookFits, names: "letter.txt photos", foreign: 4},
		"a hundred files, and small ones of others": {fill: func(t *testing.T, dir string) {
			v, other := newVault(t, dir, "right", "filename_encryption", "off"), newVault(t, dir, "wrong", "filename_encryption", "off")
			for i := range 100 {
				v.write(fmt.Sprint("photo", i), 1000+i)
			}
			for i := range 25 {
				other.write(fmt.Sprint("small", i), 60+i)
			}
		}, options: map[string]string{"filename_encryption": "off"}, state: wire.LookFits, settings: "filename_encryption=off", names: "photo0 photo1 photo10 photo11 photo12"},
		"many files of others, and ours deeper": {fill: func(t *testing.T, dir string) {
			v, other := newVault(t, dir, "right"), newVault(t, dir, "wrong")
			for i := range 30 {
				other.write(fmt.Sprint("photo", i), 100+i)
			}
			v.write("docs/letter.txt", 100)
		}, state: wire.LookFits, names: "docs letter.txt", foreign: 30},
		"deep inside, beside plain files": {fill: func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, "readme.txt"), plainText)
			newVault(t, filepath.Join(dir, "a", "b", "c"), "right").write("letter.txt", 100)
		}, state: wire.LookFits, names: "letter.txt", foreign: 1, settings: "directory_name_encryption=false"},
		"an unfinished copy": {fill: func(t *testing.T, dir string) {
			_ = os.Rename(newVault(t, dir, "right").write("x", 100), filepath.Join(dir, oneTemporary))
		}, state: wire.LookFits, unsure: "filename_encryption directory_name_encryption", ours: true},
		"an unfinished copy of another password": {fill: func(t *testing.T, dir string) {
			_ = os.Rename(newVault(t, dir, "wrong").write("x", 70_000), filepath.Join(dir, oneTemporary))
		}, state: wire.LookWrong, ours: true},
		"an unfinished copy without a whole block": {fill: func(t *testing.T, dir string) {
			_ = os.Rename(newVault(t, dir, "wrong").write("x", 1000), filepath.Join(dir, oneTemporary))
		}, state: wire.LookEmpty, ours: true},
		"a copy that has just begun": {fill: func(t *testing.T, dir string) {
			begins := filepath.Join(dir, strings.Replace(oneTemporary, ".partial", ".new.partial", 1))
			_ = os.Mkdir(begins, 0o700)
			_ = os.WriteFile(filepath.Join(begins, strings.Replace(oneTemporary, ".partial", ".open", 1)), nil, 0o600)
		}, state: wire.LookEmpty, ours: true},
		"many empty folders": {fill: emptyFolders, state: wire.LookUnknown, foreign: 25},
	}
}

func TestTryPassword(t *testing.T) {
	r, s := testRuntime(t, func(l *limits) { l.growing, l.typed = time.Millisecond, 0 })
	root := t.TempDir()
	s.addDisk(t, "c_disk", root)
	t.Run("all", func(t *testing.T) {
		for what, test := range lookCases() {
			t.Run(what, func(t *testing.T) {
				t.Parallel()
				tryOne(t, r, root, test)
			})
		}
	})
}

func tryOne(t *testing.T, r *Runtime, root string, test lookCase) {
	t.Helper()
	dir, err := os.MkdirTemp(root, "")
	if err != nil {
		t.Fatal(err)
	}
	test.fill(t, dir)
	n := wire.NewLook{Connection: "c_disk", Path: filepath.Base(dir), Password: test.password, Options: test.options}
	if n.Password == "" {
		n.Password = "right"
	} else if n.Password == "-" {
		n.Password = ""
	}
	n.Password, n.Password2, _ = strings.Cut(n.Password, " ")
	before := treeOf(t, dir)
	look, err := r.TryPassword(t.Context(), n)
	var names, settings []string
	for _, name := range look.Names {
		names = append(names, name.Shown)
	}
	for _, name := range slices.Sorted(maps.Keys(look.Options)) {
		settings = append(settings, name+"="+look.Options[name])
	}
	slices.Sort(names)
	if err != nil || look.State != test.state || look.Foreign != test.foreign || look.Ours != test.ours || (look.First != "") != (test.foreign > 0) ||
		strings.Join(names, " ") != test.names || strings.Join(settings, " ") != test.settings || strings.Join(look.Unsure, " ") != test.unsure || look.Password != "" {
		t.Errorf("got %+v, %v; want %+v", look, err, test)
	}
	if after := treeOf(t, dir); after != before {
		t.Error("the look has changed something")
	}
}

func treeOf(t *testing.T, dir string) string {
	t.Helper()
	var all strings.Builder
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err == nil {
			info, _ := os.Lstat(path) // d has what the folder says, which is older on Windows
			fmt.Fprintln(&all, path, info.Size(), info.ModTime())
		}
		return nil
	})
	return all.String()
}

// The password has opened a file already. If the server says nothing about the folders after that, somebody is asked, and it is no error.
func TestFolderThatCannotBeAskedForItsNames(t *testing.T) {
	r, s := testRuntime(t, nil)
	lock := func(calls int) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.locked = calls
	}
	server := trustedServer(t, s, "c_nas", testssh.Config{OnRead: func(string, int64) error { lock(1000); return nil }})
	server.Mkdir("/vault")
	server.Mkdir("/vault/photos")
	stored, err := os.ReadFile(newVault(t, t.TempDir(), "right").write("letter.txt", 100))
	if err != nil {
		t.Fatal(err)
	}
	server.WriteFile("/vault/"+newVault(t, "", "right").cipher.EncryptFileName("letter.txt"), string(stored))
	look, err := r.TryPassword(t.Context(), wire.NewLook{Connection: "c_nas", Path: "vault", Password: "right"})
	lock(0)
	if err != nil || look.State != wire.LookFits || !slices.Equal(look.Unsure, []string{"directory_name_encryption"}) {
		t.Errorf("got %+v, %v", look, err)
	}
}

// Somebody has typed a password and waits. So the look goes on until something there says whether it is right.
func TestTypedPasswordIsTriedEverywhere(t *testing.T) {
	r, s := testRuntime(t, func(l *limits) { l.growing = time.Millisecond })
	root := t.TempDir()
	s.addDisk(t, "c_disk", root)
	v := newVault(t, filepath.Join(root, "vault", "050"), "right", "filename_encryption", "off")
	for i := range 3 * mostLists {
		if err := os.MkdirAll(filepath.Join(root, "vault", fmt.Sprintf("%03d", i)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	look := func(path, password string) wire.Look {
		t.Helper()
		l, err := r.TryPassword(t.Context(), wire.NewLook{Connection: "c_disk", Path: path, Password: password})
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	if l := look("vault", "right"); l.State != wire.LookEmpty {
		t.Errorf("only empty folders: %+v", l)
	}
	v.write("letter.txt", 100)
	for password, want := range map[string]wire.LookState{"right": wire.LookFits, "wrong": wire.LookWrong} {
		if l := look("vault", password); l.State != want || l.Inside != "" {
			t.Errorf("%s: got %+v", password, l)
		}
	}
	// With names that are encrypted, somebody has chosen a folder above the encrypted one.
	hidden := newVault(t, filepath.Join(root, "above", "2026", "Vault"), "right")
	hidden.write("letter.txt", 100)
	hidden.write("photos/a.jpg", 100)
	if l := look("above", "right"); l.State != wire.LookFits || l.Inside != "above/2026/Vault" {
		t.Errorf("above it: %+v", l)
	}
	if l := look("above/2026/Vault", "right"); l.State != wire.LookFits || l.Inside != "" || l.Foreign != 0 {
		t.Errorf("the folder itself: %+v", l)
	}
}

// People write down a password that filebridge has made in small letters, without its hyphens, or with spaces and line breaks.
func TestMadePasswordAsPeopleWriteIt(t *testing.T) {
	r, s := testRuntime(t, func(l *limits) { l.growing = time.Millisecond })
	root := t.TempDir()
	s.addDisk(t, "c_disk", root)
	const made = "K7QM2-XVA2F-ABCDE-FGHIJ-KLMNO"
	newVault(t, root, made).write("letter.txt", 100)
	for typed, isRight := range map[string]bool{made: true, "k7qm2-xva2f-abcde-fghij-klmno": true, "K7QM2XVA2FABCDEFGHIJKLMNO": true, "k7qm2 xva2f abcde fghij klmno": true, "K7QM2-\nXVA2F-\r\nABCDE-\u00a0FGHIJ-\tKLMNO\n": true, "k7qm2-xva2f-abcde-fghij-klmn": false} {
		l, err := r.TryPassword(t.Context(), wire.NewLook{Connection: "c_disk", Password: typed})
		if err != nil || (l.State == wire.LookFits) != isRight || isRight && typed != made && l.Password != made || typed == made && l.Password != "" {
			t.Errorf("%q: %+v, %v", typed, l, err)
		}
	}
}

// What fits is said at once, also if it is not the first thing that was tried: the password in another form than it was typed, or names in
// another encoding than the usual one. As long as there was a folder left to look into, the look went on with nothing until its time was over.
func TestLookEndsWithAnyKeyThatFits(t *testing.T) {
	const made = "K7QM2-XVA2F-ABCDE-FGHIJ-KLMNO"
	for name, test := range map[string]struct {
		typed    string
		settings []string
	}{
		"in small letters":       {typed: "k7qm2 xva2f abcde fghij klmno"},
		"names in another form":  {typed: made, settings: []string{"filename_encoding", "base64"}},
		"with both of them":      {typed: "k7qm2xva2fabcdefghijklmno", settings: []string{"filename_encoding", "base32768"}},
		"as filebridge has made": {typed: made},
	} {
		t.Run(name, func(t *testing.T) {
			const long = 8 * time.Second // with the race detector and one core, the right answer takes less than half of it
			r, s := testRuntime(t, func(l *limits) { l.growing, l.typed = time.Millisecond, long })
			root := t.TempDir()
			s.addDisk(t, "c_disk", root)
			v := newVault(t, root, made, test.settings...)
			v.write("letter.txt", 100)
			v.write("photos/2026/a.jpg", 100)
			begun := time.Now()
			l, err := r.TryPassword(t.Context(), wire.NewLook{Connection: "c_disk", Password: test.typed})
			if err != nil || l.State != wire.LookFits {
				t.Errorf("got %+v, %v", l, err)
			}
			if took := time.Since(begun); took >= long {
				t.Errorf("it has found the password, and went on for %v", took)
			}
		})
	}
}

// Older versions of rclone have changed what somebody had typed, such as ² to 2. Then that is the password.
func TestOldFormOfAPassword(t *testing.T) {
	r, s := testRuntime(t, nil)
	dir := t.TempDir()
	s.addDisk(t, "c_disk", dir)
	newVault(t, dir, "m2 password", "password2", "salt fi").write("letter.txt", 100)
	look, err := r.TryPassword(t.Context(), wire.NewLook{Connection: "c_disk", Password: "m² password", Password2: "salt ﬁ"})
	if err != nil || look.State != wire.LookFits || look.Password != "m2 password" || look.Password2 != "salt fi" {
		t.Errorf("got %+v, %v", look, err)
	}
	if text := r.redactor.String("m² password and m2 password"); strings.Contains(text, "password") && strings.Contains(text, "m") {
		t.Errorf("the log would have %q", text)
	}
	newVault(t, dir, "m² password").write("other.txt", 100)
	look, err = r.TryPassword(t.Context(), wire.NewLook{Connection: "c_disk", Password: "m² password"})
	if err != nil || look.State != wire.LookFits || look.Password != "" {
		t.Errorf("got %+v, %v", look, err)
	}
}
