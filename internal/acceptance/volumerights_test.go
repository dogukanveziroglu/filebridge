//go:build linux

package acceptance

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// What programs have made private stays private at the server, at every moment, also in the copy of a conflict. What everybody could read
// before, and start, stays like that too, because the folder shows who can do what at the server.
func TestVolumeKeepsRights(t *testing.T) {
	t.Parallel()
	for name, connect := range map[string]func(e *engine, dir string) string{
		"SFTP": onServer, "an encrypted folder": inEncryptedFolder, "with readable names": inReadableFolder,
		"SFTP with OpenSSH": func(e *engine, dir string) string {
			program := openSSH()
			if program == "" {
				e.t.Skip("the program of OpenSSH for files is not installed")
			}
			return e.addTrustedWith(startDiskServer(e.t, dir, program).options())
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			keepsRights(t, connect)
		})
	}
}

func keepsRights(t *testing.T, connect func(e *engine, dir string) string) {
	e, home := startToSave(t)
	dir, source := t.TempDir(), t.TempDir()
	connection := connect(e, dir)
	write := func(path string, mode fs.FileMode, text string) {
		t.Helper()
		if err := errors.Join(plain.MkdirAll(filepath.Dir(path), 0o755), plain.WriteFile(path, []byte(text), 0o600), plain.Chmod(path, mode)); err != nil {
			t.Fatal(err)
		}
	}
	conflicts := []string{"key.conflict"}
	write(filepath.Join(dir, "key.shut"), 0, "a secret\n")
	// At the end, somebody looks at all files of an encrypted folder, see newVault, and only root can read one with this mode.
	t.Cleanup(func() { _ = plain.Chmod(filepath.Join(dir, "key.shut"), 0o600) })
	if _, err := plain.ReadFile(filepath.Join(dir, "key.shut")); err == nil { // only for root, and then its server can do that too
		conflicts = append(conflicts, "key.shut")
	}
	for path, mode := range map[string]fs.FileMode{"key.vim": 0o600, "key.sed": 0o600, "key.append": 0o600, "key.conflict": 0o600, "key.over": 0o644,
		"page.vim": 0o644, "page.over": 0o644, "run.sh": 0o755} {
		text := "a page\n"
		if strings.HasPrefix(path, "key") && mode == 0o600 {
			text = "a secret\n"
		}
		write(filepath.Join(dir, path), mode, text)
	}
	write(filepath.Join(source, "closed/inside"), 0o644, "a page\n")
	if err := os.Chmod(filepath.Join(source, "closed"), 0o700); err != nil {
		t.Fatal(err)
	}

	// Somebody else at the server looks all the time.
	end, ended := make(chan struct{}), make(chan struct{})
	defer func() { close(end); <-ended }()
	go func() {
		defer close(ended)
		said := map[string]bool{}
		for {
			select {
			case <-end:
				return
			case <-time.After(time.Millisecond):
			}
			_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return nil
				}
				f, err := os.Open(path)
				if err != nil {
					return nil
				}
				defer func() { _ = f.Close() }()
				text, _ := io.ReadAll(f)
				// The content first, and then the mode of the same file. The name can have another one by then: an empty file that everybody can
				// open comes and goes before the one for the content.
				info, err := f.Stat()
				if err == nil && info.Mode().Perm()&0o077 != 0 && hasSecret(path, text) && !said[path] {
					said[path] = true
					t.Errorf("everybody can read %s, which has %v", path, info.Mode())
				}
				return nil
			})
		}
	}()

	v := e.mounted(connection, "--name", "NAS", "--write")
	const conflict = `cd "$M" && python3 -c '
import sys
files = [open(name, "r+") for name in sys.argv[1:]]
for f in files: f.read()
print("open", flush=True); sys.stdin.readline()
for f in files: f.write("another secret\n"); f.close()' "$@"`
	edits := programAt(v, conflict, conflicts...)
	in, err := edits.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := edits.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := edits.Start(); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(out).ReadString('\n'); line != "open\n" {
		t.Fatalf("the editor says %q: %v", line, err)
	}
	for i, name := range conflicts {
		write(filepath.Join(dir, name), []fs.FileMode{0o600, 0}[i], "a secret of somebody else\n")
	}
	io.WriteString(in, "\n")
	wantEnd(t, edits, "the editor", time.Minute)

	hasVim := false
	if _, err := exec.LookPath("vim"); err == nil {
		hasVim = true
	}
	script := `cd "$M" && export HOME="$2" && umask 022 &&
		if [ -n "$3" ]; then for f in key.vim page.vim run.sh; do vim -u NONE -N -n -es -c "set backup backupcopy=no" -c '$s/$/ and more/' -c wq "$f"; done; fi
		sed -i 's/$/ and more/' key.sed && echo 'one more secret' >>key.append &&
		(umask 077; echo 'a secret' >key.new; mkdir hidden; echo 'a secret' >hidden/key) &&
		(umask 777; echo 'a secret' >key.none; mkdir none) && echo 'a page' >page.new &&
		python3 -c '
import os, tempfile
for name, text in ("key.over", "a secret\n"), ("page.over", "a page\n"):
    f, temporary = tempfile.mkstemp(dir="."); os.write(f, text.encode())
    if name == "page.over": os.fchmod(f, os.stat(name).st_mode)
    os.close(f); os.replace(temporary, name)' &&
		cp -rp "$1/closed" . && stat -c '%a %n' key.sed key.new page.new page.over run.sh`
	want := "600 key.sed\n600 key.new\n644 page.new\n644 page.over\n755 run.sh\n"
	if got := sh(t, v, script, source, home, map[bool]string{true: "vim"}[hasVim]); got != want {
		t.Errorf("the programs say:\n%s\nwant:\n%s", got, want)
	}
	if left := e.sent(); len(left) > 0 {
		t.Fatalf("this was not sent: %+v", left)
	}
	// All of it is at the server by now, and a person closes one, and opens another.
	if got := sh(t, v, `cd "$M" && echo page >later && chmod 755 run.sh`); got != "" {
		t.Error(got)
	}
	e.sent()
	if got := sh(t, v, `cd "$M" && chmod 600 later && chmod g+w page.new && chmod o+rx hidden && stat -c '%a %n' later page.new hidden closed`); got != "600 later\n664 page.new\n775 hidden\n770 closed\n" {
		t.Error(got)
	}

	modes := map[string]fs.FileMode{"key.vim": 0o600, "key.sed": 0o600, "key.append": 0o600, "key.conflict": 0o600, "key.new": 0o600, "key.over": 0o600,
		"page.vim": 0o644, "page.new": 0o664, "page.over": 0o644, "run.sh": 0o755, "hidden": 0o755, "closed": 0o700, "closed/inside": 0o644, "later": 0o600, "hidden/key": 0o600, "key.none": 0o600, "none": 0o700}
	var copies []string
	if all, err := plain.ReadDir(dir); err != nil {
		t.Error(err)
	} else {
		for _, one := range all {
			if strings.HasPrefix(one.Name(), "key (conflict") {
				copies = append(copies, one.Name())
			}
		}
	}
	if len(copies) != len(conflicts) {
		t.Errorf("the copies of the conflicts are %v", copies)
	}
	for _, name := range copies {
		modes[name] = 0o600
	}
	for name, want := range modes {
		info, err := plain.Lstat(filepath.Join(dir, name))
		if err != nil {
			t.Error(err)
		} else if info.Mode().Perm() != want {
			t.Errorf("at the server, %s has the mode %o, want %o", name, info.Mode().Perm(), want)
		}
	}
	var changes []wire.Change
	if changes = e.unsent(); len(changes) != 0 {
		t.Errorf("this is left: %+v", changes)
	}
}

// hasSecret reports whether the content of a file on the disk of a server has one, also under a key.
func hasSecret(path string, text []byte) bool {
	if v, _, ok := vaultOf(path); ok {
		if in, err := v.key.Open(io.NopCloser(bytes.NewReader(text))); err == nil {
			text, _ = io.ReadAll(in)
		}
	}
	return bytes.Contains(text, []byte("secret"))
}

// Over WebDAV nobody can say who may read a file, and some SFTP servers keep no permissions. So all is saved as ever, tar and cp -p end
// without an error, and the folder does not say that something is private.
func TestVolumeWithoutRights(t *testing.T) {
	t.Parallel()
	// The folders belong to nobody. If one is there already, cp -p asks for an access list for it, and the kernel refuses that by itself. So it has
	// copied everything then, and ends with 1 and without a word.
	const saves = `cd "$M" && (umask 077; echo secret >key; mkdir hidden; echo secret >hidden/key) && echo page >page && chmod 600 page &&
		{ cp -rp "$1/closed" . || [ "$2 $(cp -rp "$1/closed" . 2>&1)" = "again " ]; } && tar -C "$1" -cf - closed | tar --no-same-owner -xf - 2>&1; echo $?`
	const shows = `cd "$M" && stat -c '%a %n' key hidden page closed closed/inside hidden/key`
	for name, serves := range map[string]func(t *testing.T, e *engine, root string) (connection string){
		"WebDAV": func(t *testing.T, e *engine, root string) string {
			return e.add("webdav", "", map[string]string{"url": startDavServer(t, root).URL, "user": "me", "pass": "dav-pass-1"})
		},
		"SFTP": func(t *testing.T, e *engine, root string) string {
			program := openSSH()
			if program == "" {
				t.Skip("the program of OpenSSH for files is not installed")
			}
			// It gives all new files the same permissions, says yes to every change of them, and does nothing.
			return e.addTrustedWith(testssh.Start(t, testssh.Config{Dir: root, Program: program, OnRequest: func(packet []byte) testssh.Fate {
				const open, setstat, fsetstat, permissions = 3, 9, 10, 4
				switch packet[4] {
				case open: // a mode is at the end
					if at := len(packet) - 8; binary.BigEndian.Uint32(packet[at:]) == permissions {
						binary.BigEndian.PutUint32(packet[at+4:], 0o666)
					}
				case setstat, fsetstat:
					packet[13+binary.BigEndian.Uint32(packet[9:])+3] &^= permissions
				}
				return testssh.Fate{}
			}}).Options())
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, _ := startToSave(t)
			source, root := t.TempDir(), t.TempDir()
			err := errors.Join(os.Mkdir(filepath.Join(source, "closed"), 0o700), os.WriteFile(filepath.Join(source, "closed/inside"), []byte("page"), 0o600))
			if err != nil {
				t.Fatal(err)
			}
			v := e.mounted(serves(t, e, root), "--name", "Other", "--write")
			for _, when := range []string{"new", "again"} {
				if when == "again" {
					sh(t, v, `cd "$M" && rm -r hidden`)
				}
				if got := sh(t, v, saves, source, when); got != "0\n" {
					t.Errorf("%s, the programs say: %s", when, got)
				}
				if left := e.sent(); len(left) > 0 {
					t.Fatalf("this was not sent: %+v", left)
				}
				want := "644 key\n775 hidden\n644 page\n775 closed\n644 closed/inside\n644 hidden/key\n"
				if got := sh(t, v, shows); got != want {
					t.Errorf("%s, the folder shows:\n%s\nwant:\n%s", when, got, want)
				}
			}
			for path, text := range map[string]string{"key": "secret\n", "hidden/key": "secret\n", "page": "page\n", "closed/inside": "page"} {
				if got, err := os.ReadFile(filepath.Join(root, path)); string(got) != text {
					t.Errorf("%s has %q: %v", path, got, err)
				}
			}
		})
	}
}
