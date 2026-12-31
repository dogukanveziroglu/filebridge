package cryptomator

import (
	"archive/zip"
	"bytes"
	"cmp"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// readMount is readTree for a folder that a program shows.
func readMount(t *testing.T, root string) tree {
	t.Helper()
	all := tree{}
	err := filepath.WalkDir(root, func(at string, d fs.DirEntry, err error) error {
		name, _ := filepath.Rel(root, at)
		if err != nil || name == "." {
			return err
		}
		switch {
		case d.IsDir():
			all[name] = thing{kind: Directory}
		case d.Type() == fs.ModeSymlink:
			to, err := os.Readlink(at)
			all[name] = thing{Link, to}
			return err
		default:
			content, err := os.ReadFile(at)
			all[name] = thing{File, string(content)}
			return err
		}
		return nil
	})
	if err != nil {
		t.Error(err)
	}
	return all
}

// writeMount writes with the calls of an ordinary program.
func (tr tree) writeMount(t *testing.T, root string) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(tr)) {
		var err error
		switch at := filepath.Join(root, name); tr[name].kind {
		case Directory:
			err = os.Mkdir(at, 0o755)
		case Link:
			err = os.Symlink(tr[name].content, at)
		default:
			err = os.WriteFile(at, []byte(tr[name].content), 0o644)
		}
		if err != nil {
			t.Errorf("%q: %v", name, err)
		}
	}
}

// theirProgram skips a test if there is none. It is under the AGPL, so nothing here is built with it or downloads it.
func theirProgram(t *testing.T) string {
	t.Helper()
	program := os.Getenv("CRYPTOMATOR_CLI")
	if program == "" || runtime.GOOS != "linux" {
		t.Skip("CRYPTOMATOR_CLI is not the path of the program cryptomator-cli, or this is not Linux")
	}
	return program
}

// theirs runs cryptomator-cli with a vault, calls use with the folder in which it shows it, and ends it. It returns what the program has said.
func theirs(t *testing.T, vault, passphrase string, use func(mount string)) string {
	t.Helper()
	program := theirProgram(t)
	mount := t.TempDir()
	var said bytes.Buffer
	run := exec.Command(program, "unlock", "--password:stdin", "--mounter=org.cryptomator.frontend.fuse.mount.LinuxFuseMountProvider",
		"--mountPoint="+mount, vault)
	run.Stdin, run.Stdout, run.Stderr = strings.NewReader(passphrase+"\n"), &said, &said
	if err := run.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- run.Wait() }()
	isMounted := func() bool {
		all, _ := os.ReadFile("/proc/self/mounts")
		return strings.Contains(string(all), " "+mount+" ")
	}
	for begun := time.Now(); !isMounted(); time.Sleep(50 * time.Millisecond) {
		select {
		case <-ended:
			return said.String()
		default:
		}
		if time.Since(begun) > 40*time.Second {
			_ = run.Process.Kill()
			<-ended
			t.Fatalf("it shows nothing after 40 seconds:\n%s", said.String())
		}
	}
	use(mount)
	_ = run.Process.Signal(os.Interrupt)
	select {
	case <-ended:
	case <-time.After(30 * time.Second):
		_ = run.Process.Kill()
		<-ended
		t.Error("it did not end")
	}
	if isMounted() {
		_ = exec.Command("fusermount3", "-u", mount).Run()
		t.Error("its folder was still there")
	}
	return said.String()
}

// TestWithTheirProgram opens a vault of ours with the program cryptomator-cli, looks at every file, lets it write the same things once more and
// change some, and reads all of that with this package. CRYPTOMATOR_KEEP is a folder for the vault, to look at it afterwards.
//
//	CRYPTOMATOR_CLI=/path/to/cryptomator-cli go test -run TestWithTheirProgram -v ./internal/cryptomator
func TestWithTheirProgram(t *testing.T) {
	theirProgram(t)
	for _, c := range []config{
		{Format: 8, Longest: usualLongest, Cipher: SIVGCM, ID: "for GCM"},
		{Format: 8, Longest: usualLongest, Cipher: SIVCTRMAC, ID: "for CTRMAC"},
		{Format: 8, Longest: 50, Cipher: SIVGCM, ID: "for short names"},
	} {
		t.Run(strings.ReplaceAll(c.ID, " ", "-"), func(t *testing.T) { withTheirProgram(t, c) })
	}
}

func withTheirProgram(t *testing.T, c config) {
	s := server{}
	k, err := newKeys(random(keySize), random(keySize))
	if err != nil {
		t.Fatal(err)
	}
	v, err := newVault(token{config: c}.info(), k)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.create(t.Context(), s, NewVault{Passphrase: theirPassphrase, Welcome: true}, c); err != nil {
		t.Fatal(err)
	}
	ours := everything()
	if err := ours.write(v, s, v.Root()); err != nil {
		t.Fatal(err)
	}
	ours[WelcomeName] = thing{File, WelcomeText}
	disk := os.Getenv("CRYPTOMATOR_KEEP")
	if disk == "" {
		disk = t.TempDir()
	} else {
		disk = filepath.Join(disk, path.Base(t.Name()))
	}
	s.writeDisk(t, disk)

	want := maps.Clone(ours)
	said := theirs(t, disk, theirPassphrase, func(mount string) {
		if diff := ours.diff(readMount(t, mount)); diff != "" {
			t.Errorf("their program reads our vault like this:\n%s", diff)
		}
		if err := os.Mkdir(filepath.Join(mount, "theirs"), 0o755); err != nil {
			t.Fatal(err)
		}
		want["theirs"] = thing{kind: Directory}
		written := everything()
		written.writeMount(t, filepath.Join(mount, "theirs"))
		for name, one := range written {
			want[path.Join("theirs", name)] = one
		}
		do := func(what string, err error) {
			if err != nil {
				t.Errorf("%s: %v", what, err)
			}
		}
		at := func(name string) string { return filepath.Join(mount, filepath.FromSlash(name)) }
		do("a name in the other form", os.WriteFile(at("theirs/u\u0308mlaut decomposed"), []byte("NFD"), 0o644))
		want["theirs/\u00fcmlaut decomposed"] = thing{File, "NFD"}
		// It changes files that we have written: one byte in the middle, some at the end, and a shorter one.
		f, err := os.OpenFile(at("large.bin"), os.O_WRONLY, 0)
		do("open", err)
		_, err = f.WriteAt([]byte("CHANGED"), 1<<20+5)
		do("write", err)
		do("close", f.Close())
		content := []byte(ours["large.bin"].content)
		copy(content[1<<20+5:], "CHANGED")
		want["large.bin"] = thing{File, string(content)}
		f, err = os.OpenFile(at("a part"), os.O_WRONLY|os.O_APPEND, 0)
		do("open", err)
		_, err = f.WriteString("more")
		do("append", err)
		do("close", f.Close())
		want["a part"] = thing{File, ours["a part"].content + "more"}
		do("truncate", os.Truncate(at("two parts"), partSize))
		want["two parts"] = thing{File, ours["two parts"].content[:partSize]}
		// Moves and deletions in our folders.
		do("rename", os.Rename(at("deep/deeper/deeper"), at("empty folder/moved")))
		for name, one := range maps.Clone(want) {
			if rest, is := strings.CutPrefix(name, "deep/deeper/deeper"); is {
				delete(want, name)
				want["empty folder/moved"+rest] = one
			}
		}
		do("remove", os.RemoveAll(at("deep/deeper")))
		delete(want, "deep/deeper")
		delete(want, "deep/deeper/file")
	})
	t.Logf("their program says:\n%s", said)

	after := readDisk(t, disk)
	again, err := Open(t.Context(), after, theirPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	got, bad := readTree(again, after, again.Root())
	if diff := want.diff(got); diff != "" {
		t.Errorf("we read what their program has written like this:\n%s", diff)
	}
	for entry, err := range bad {
		t.Errorf("%s: %v", entry, err)
	}

	// With another passphrase from us, their program opens it too.
	if err := ChangePassphrase(t.Context(), after, theirPassphrase, "another one"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(disk, KeyFile), after[KeyFile], 0o644); err != nil {
		t.Fatal(err)
	}
	theirs(t, disk, "another one", func(mount string) {
		if diff := want.diff(readMount(t, mount)); diff != "" {
			t.Errorf("after a new passphrase their program reads:\n%s", diff)
		}
	})
}

// theirVaults are those that their program fills with files, and of which testdata has one each. The first one it has also made itself. It cannot
// make one with the older cipher, so there the two key files are from this package.
var theirVaults = []struct {
	name, cipher string
	has          tree
}{
	{"theirs", SIVGCM, some(func(name string, size int) bool { return size <= partSize+5 && strings.Count(name, "/") < 5 })},
	{"older", SIVCTRMAC, some(func(name string, size int) bool { return size < partSize-1 && len(name) < 140 || size == partSize+1 })},
}

// some is a part of everything that is small enough for testdata.
func some(takes func(name string, size int) bool) tree {
	some := tree{}
	for name, one := range everything() {
		if takes(name, len(one.content)) {
			some[name] = one
		}
	}
	return some
}

// TestTheirVault lets their program make a vault and fill it, and reads it. The folders in CRYPTOMATOR_KEEP are what testdata has.
func TestTheirVault(t *testing.T) {
	program := theirProgram(t)
	for _, one := range theirVaults {
		t.Run(one.name, func(t *testing.T) {
			disk := filepath.Join(cmp.Or(os.Getenv("CRYPTOMATOR_KEEP"), t.TempDir()), one.name)
			if one.cipher == SIVGCM {
				create := exec.Command(program, "create", "--password:stdin", disk)
				create.Stdin = strings.NewReader(theirPassphrase + "\n")
				if said, err := create.CombinedOutput(); err != nil {
					t.Fatalf("%v\n%s", err, said)
				}
			} else {
				v, s := newVaultAt(t, one.cipher)
				key, err1 := v.keys.write(theirPassphrase, noVersion, nil)
				said, err2 := writeConfig(config{Format: 8, Longest: usualLongest, Cipher: one.cipher, ID: newID()}, v.keys)
				if err := errors.Join(err1, err2); err != nil {
					t.Fatal(err)
				}
				s[KeyFile], s[ConfigFile] = key, said
				s.writeDisk(t, disk)
			}
			theirs(t, disk, theirPassphrase, func(mount string) {
				one.has.writeMount(t, mount)
				if err := os.WriteFile(filepath.Join(mount, "u\u0308mlaut decomposed"), []byte("NFD"), 0o644); err != nil {
					t.Error(err)
				}
			})
			compareTheirs(t, readDisk(t, disk), one.cipher, one.has)
		})
	}
}

// TestVaultOfTheirs reads the vaults that cryptomator-cli 0.7.1 has filled in TestTheirVault, so that every computer compares with them.
func TestVaultOfTheirs(t *testing.T) {
	for _, one := range theirVaults {
		t.Run(one.name, func(t *testing.T) {
			s := readZip(t, "testdata/"+one.name+".zip")
			compareTheirs(t, s, one.cipher, one.has)
			// The program keeps a copy of ConfigFile, and it has the name that we would give it.
			copies := 0
			for name, content := range s {
				if strings.HasSuffix(name, ".bkup") {
					copies++
					if want := BackupName(ConfigFile, content); name != want {
						t.Errorf("a copy is called %s, and we would call it %s", name, want)
					}
				}
			}
			if copies != 1 {
				t.Errorf("there are %d copies", copies)
			}
		})
	}
}

func readZip(t *testing.T, path string) server {
	t.Helper()
	file, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	s := server{}
	for _, f := range file.File {
		name := strings.TrimSuffix(f.Name, "/")
		if f.FileInfo().IsDir() {
			s[name] = nil
			continue
		}
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(r)
		if err := errors.Join(err, r.Close()); err != nil {
			t.Fatal(err)
		}
		s[name] = append([]byte{}, content...)
	}
	return s
}

func compareTheirs(t *testing.T, s server, cipher string, has tree) {
	t.Helper()
	v, err := Open(t.Context(), s, theirPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	got, bad := readTree(v, s, v.Root())
	want := maps.Clone(has)
	want["\u00fcmlaut decomposed"] = thing{File, "NFD"}
	if diff := want.diff(got); diff != "" || len(bad) > 0 {
		t.Errorf("we read what their program has made like this:\n%s\n%v", diff, bad)
	}
	if i := v.Info(); i.Format != 8 || i.Cipher != cipher || i.Longest != usualLongest || i.ID == "" {
		t.Errorf("it says %+v", i)
	}
}
