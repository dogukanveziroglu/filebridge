//go:build unix

package acceptance

import (
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator/testvault"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests open the vault that the program of Cryptomator has made, at a real server and with the real program. They compare with what the package
// cryptomator reads there, and see that nothing at the server has changed afterwards.

// atServer is everything in a folder that a change at a server would change.
func atServer(t *testing.T, folder string) map[string]string {
	t.Helper()
	all := map[string]string{}
	err := filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err == nil {
			all[path] = fmt.Sprint(info.Mode(), info.Size(), info.ModTime().UnixNano())
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return all
}

// serverWithTheirVault has it in the folder "vault".
func serverWithTheirVault(t *testing.T) (server *testssh.Server, folder string, plain map[string]string) {
	t.Helper()
	tr, err := testvault.Unzip("../cryptomator/testdata/theirs.zip")
	if err != nil {
		t.Fatal(err)
	}
	folder = t.TempDir()
	if err := tr.WriteDisk(filepath.Join(folder, "vault")); err != nil {
		t.Fatal(err)
	}
	if plain, err = tr.Plain(testvault.TheirPassphrase); err != nil {
		t.Fatal(err)
	}
	return testssh.Start(t, testssh.Config{Dir: folder}), folder, plain
}

// inFolder compares a folder of this computer with what is in a vault. withLinks says that links are there too.
func inFolder(t *testing.T, folder string, plain map[string]string, withLinks bool) {
	t.Helper()
	seen := 0
	err := filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == folder {
			return err
		}
		seen++
		name, _ := filepath.Rel(folder, path)
		got := "folder"
		if !d.IsDir() {
			content, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			got = "file " + string(content)
		}
		if got != plain[name] {
			t.Errorf("%q has %d bytes, want %d", name, len(got), len(plain[name]))
		}
		return nil
	})
	want := len(plain)
	if !withLinks {
		for _, is := range plain {
			if strings.HasPrefix(is, "link") {
				want--
			}
		}
	}
	if err != nil || seen != want {
		t.Errorf("there are %d things, %v; want %d", seen, err, want)
	}
}

// TestVolumeOfAVault is what somebody does with one on the command line and in a mounted folder.
func TestVolumeOfAVault(t *testing.T) {
	t.Parallel()
	e, home := startAtHome(t)
	server, folder, plain := serverWithTheirVault(t)
	before := atServer(t, folder)
	e.secrets = append(e.secrets, testvault.TheirPassphrase)
	nas := e.addTrusted(server)

	_, errOut, code := e.run("wrong\n", "encrypt", nas+":vault", "--secret", "password", "--label", "Photos")
	if code != 1 || !strings.Contains(errOut, "not the passphrase") {
		t.Errorf("with a wrong passphrase: code %d, %s", code, errOut)
	}
	out, errOut, code := e.run(testvault.TheirPassphrase+"\n", "encrypt", nas+":vault", "--secret", "password", "--label", "Photos")
	if code != 0 {
		t.Fatalf("encrypt: code %d, %s%s", code, out, errOut)
	}
	vault := e.connectionNamed("Photos")
	if out, _, _ := e.run("", "connections"); !strings.Contains(out, "open") || !strings.Contains(out, "VAULT") {
		t.Errorf("the connections: %s", out)
	}
	if out, errOut, code := e.run("", "ls", "Photos:deep"); code != 0 || !strings.Contains(out, "file") || strings.Contains(out, "c9r") {
		t.Errorf("ls: code %d, %s%s", code, out, errOut)
	}
	if out, errOut, code := e.run("", "cat", "Photos:deep/file"); code != 0 || out != strings.TrimPrefix(plain["deep/file"], "file ") {
		t.Errorf("cat: code %d, %q, %s", code, out, errOut)
	}
	copied := filepath.Join(home, "copied")
	if err := os.Mkdir(copied, 0o755); err != nil {
		t.Fatal(err)
	}
	out, errOut, _ = e.run("", "cp", "Photos:", copied)
	inFolder(t, copied, plain, false)
	if strings.Contains(out+errOut, "c9r") {
		t.Errorf("cp names something at the server: %s%s", out, errOut)
	}
	for _, refused := range [][]string{{"mkdir", "Photos:new"}, {"touch", "Photos:new"}, {"rm", "Photos:deep"}, {"mv", "Photos:deep", nas + ":"}, {"rename", "Photos:deep", "x"}, {"cp", copied + "/empty", "Photos:"},
		{"mkdir", nas + ":vault/new"}, {"rm", nas + ":vault/d"}, {"cp", "--unencrypted", copied + "/empty", nas + ":vault"}} {
		if out, errOut, code := e.run("", refused...); code != 1 || !strings.Contains(errOut, "only reads") {
			t.Errorf("%v: code %d, %s%s", refused, code, out, errOut)
		}
	}

	// Programs read all of it, and can change nothing. What systems put everywhere stays away too. The file has the rights 600, and for these the chmod of macOS is
	// content without asking anybody.
	v := e.mounted(vault.ID, "--name", "Photos")
	inFolder(t, v.Place, plain, false)
	if got := sh(t, v, `cd "$M"
		for what in "touch new" "touch .DS_Store" "touch Thumbs.db" "mkdir x" "rm -f one\ byte" "mv deep y" "echo a >>one\ byte" "chmod 640 one\ byte" "touch one\ byte"; do
			(eval "$what") 2>/dev/null && echo "$what WORKS"
		done
		ls -a | grep -E '^(new|\.DS_Store|Thumbs.db|x|y)$'; true`); got != "" {
		t.Errorf("programs change something: %s", got)
	}
	if got := sh(t, v, `tail -c 5 "$M/a part and a byte" | cksum; dd if="$M/a part and a byte" bs=1 skip=32760 2>/dev/null | cksum`); strings.Count(got, "\n") != 2 {
		t.Errorf("from the middle: %s", got)
	}

	// A second one of the same vault, beside it.
	if out, errOut, code := e.run("", "mount", "Photos:deep", "--name", "Deep"); code != 0 {
		t.Fatalf("mount: code %d, %s%s", code, out, errOut)
	}
	all := e.volumes()
	deep := all[slices.IndexFunc(all, func(v wire.Volume) bool { return v.Path == "deep" })]
	inside := map[string]string{}
	for name, is := range plain {
		if rest, isIn := strings.CutPrefix(name, "deep/"); isIn {
			inside[rest] = is
		}
	}
	inFolder(t, deep.Place, inside, false)

	// A program that has a file open keeps the vault open, until somebody says that it does not matter. The other volume is there again then.
	reads := func(in wire.Volume, file string) (ends func()) {
		t.Helper()
		c := programAt(in, `exec 3<"$M/`+file+`"; echo ready; read x`)
		typed, err := c.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		ready, err := c.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		if _, err := ready.Read(make([]byte, 10)); err != nil {
			t.Fatal(err)
		}
		return func() { _ = typed.Close(); _ = c.Wait() }
	}
	isRefused := func(where string) {
		t.Helper()
		if _, errOut, code := e.run("", "lock", "Photos"); code != 1 || !strings.Contains(errOut, "--anyway") {
			t.Errorf("lock while a program reads in %s: code %d, %s", where, code, errOut)
		}
		e.until(v, wire.VolumeOn)
		e.until(deep, wire.VolumeOn)
		inFolder(t, v.Place, plain, false)
		inFolder(t, deep.Place, inside, false)
	}
	ends := reads(deep, "file")
	isRefused("the second volume")
	ends()
	ends = reads(v, "a part and a byte")
	isRefused("the first volume")
	if out, errOut, code := e.run("", "lock", "--anyway", "Photos"); code != 0 {
		t.Errorf("lock anyway: code %d, %s%s", code, out, errOut)
	}
	ends()
	e.until(v, wire.VolumeOff)
	e.until(deep, wire.VolumeOff)
	if err := e.do(http.MethodDelete, "/v1/volumes/"+deep.ID, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, errOut, code := e.run("", "ls", "Photos:"); code != 1 || !strings.Contains(errOut, "unlock "+vault.ID) {
		t.Errorf("ls in a locked vault: code %d, %s", code, errOut)
	}
	// It stays locked in the next engine, although the passphrase is saved.
	if code := e.stop(syscall.SIGTERM); code != 0 {
		t.Fatalf("the engine ended with code %d", code)
	}
	e.launch()
	if out, _, _ := e.run("", "connections"); !strings.Contains(out, "locked") {
		t.Errorf("the connections: %s", out)
	}
	if _, errOut, code := e.run(testvault.TheirPassphrase+"\n", "unlock", "Photos", "--no-save"); code != 0 {
		t.Fatalf("unlock: code %d, %s", code, errOut)
	}
	e.until(v, wire.VolumeOn) // the lock has taken it away, and the unlock brings it back, also in the next engine
	v = e.mounted(vault.ID, "--at-start")
	inFolder(t, v.Place, plain, false)

	// Without a saved passphrase, the folder is there after the next start, and programs may not read in it before somebody unlocks the vault.
	if err := e.process.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-e.done
	e.launch()
	e.until(v, wire.VolumeWaiting)
	if got := sh(t, v, `ls "$M" 2>&1; true`); !strings.Contains(strings.ToLower(got), "permission denied") {
		t.Errorf("a program reads in a locked vault: %s", got)
	}
	if _, errOut, code := e.run(testvault.TheirPassphrase+"\n", "unlock", "Photos"); code != 0 {
		t.Fatalf("unlock: code %d, %s", code, errOut)
	}
	e.until(v, wire.VolumeOn)
	inFolder(t, v.Place, plain, false)
	if after := atServer(t, folder); !maps.Equal(before, after) {
		t.Errorf("something at the server has changed:\n%v\n%v", before, after)
	}
	for line := range strings.Lines(readFile(t, e.log)) {
		if strings.Contains(line, copied[1:]) { // what a copy makes in a plain folder has plain names there
			continue
		}
		for name := range plain {
			if name = filepath.Base(name); len(name) > 8 && strings.Contains(line, name) {
				t.Errorf("the log has the name %q: %s", name, line)
			}
		}
	}
}

// TestSeveralVaults opens two vaults at one server and one on this computer, side by side. While the server is away, its vaults can be locked and unlocked
// all the same, and a wrong passphrase is a wrong one.
func TestSeveralVaults(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	e := start(t, "HOME="+home)
	secrets := map[string]string{"first": "a passphrase of the first", "second": "a passphrase of the second", "here": "a passphrase of the third"}
	at := map[string]string{"here": "local:" + strings.TrimPrefix(filepath.Join(home, "here"), "/")}
	folder := t.TempDir()
	for name, passphrase := range secrets {
		e.secrets = append(e.secrets, passphrase)
		v, err := testvault.New(passphrase)
		if err != nil {
			t.Fatal(err)
		}
		if err := v.Put("letters/to "+name, "Dear "+name); err != nil {
			t.Fatal(err)
		}
		into := filepath.Join(folder, name)
		if name == "here" {
			into = filepath.Join(home, name)
		}
		if err := v.WriteDisk(into); err != nil {
			t.Fatal(err)
		}
	}
	reads := func(when, name string) {
		t.Helper()
		if out, errOut, code := e.run("", "cat", name+":letters/to "+name); code != 0 || out != "Dear "+name {
			t.Errorf("%s, %s: code %d, %q, %s", when, name, code, out, errOut)
		}
	}
	t.Run("with a server", func(t *testing.T) { // which ends with it
		nas := e.addTrusted(testssh.Start(t, testssh.Config{Dir: folder}))
		at["first"], at["second"] = nas+":first", nas+":second"
		for name, passphrase := range secrets {
			if out, errOut, code := e.run(passphrase+"\n", "encrypt", at[name], "--secret", "password", "--label", name); code != 0 {
				t.Fatalf("encrypt %s: code %d, %s%s", name, code, out, errOut)
			}
		}
		for name := range secrets {
			reads("open", name)
		}
		if _, errOut, code := e.run("", "lock", "first"); code != 0 {
			t.Fatalf("lock: code %d, %s", code, errOut)
		}
		if _, errOut, code := e.run("", "ls", "first:"); code != 1 || !strings.Contains(errOut, "unlock") {
			t.Errorf("ls in a locked vault: code %d, %s", code, errOut)
		}
		reads("beside a locked one", "second")
		reads("beside a locked one", "here")
	})
	if _, errOut, code := e.run("wrong\n", "unlock", "first"); code != 1 || !strings.Contains(errOut, "not the passphrase") {
		t.Errorf("a wrong passphrase without the server: code %d, %s", code, errOut)
	}
	if _, errOut, code := e.run(secrets["first"]+"\n", "unlock", "first"); code != 0 {
		t.Errorf("unlock without the server: code %d, %s", code, errOut)
	}
	if _, errOut, code := e.run("", "ls", "first:"); code != 1 || strings.Contains(errOut, "unlock") {
		t.Errorf("ls without the server: code %d, %s", code, errOut)
	}
	if _, errOut, code := e.run("", "lock", "second"); code != 0 {
		t.Errorf("lock without the server: code %d, %s", code, errOut)
	}
	reads("without the server", "here")
}

// TestVaultOnRealServers copies all of their vault from Samba, an SSH server and those for FTP and WebDAV. Each of them says in its own way that
// something is not there, that a folder is no file, and which files are hidden.
func TestVaultOnRealServers(t *testing.T) {
	atEveryRealServer(t, func(t *testing.T, p *place, _ realServer) {
		tr, err := testvault.Unzip("../cryptomator/testdata/theirs.zip")
		if err != nil {
			t.Fatal(err)
		}
		plain, err := tr.Plain(testvault.TheirPassphrase)
		if err != nil {
			t.Fatal(err)
		}
		p.secrets = append(p.secrets, testvault.TheirPassphrase)
		if err := tr.WriteDisk(filepath.Join(p.root, "vault")); err != nil {
			t.Fatal(err)
		}
		before := atServer(t, filepath.Join(p.root, "vault"))
		if out, errOut, code := p.run(testvault.TheirPassphrase+"\n", "encrypt", p.connection+":vault", "--secret", "password", "--label", "Photos"); code != 0 {
			t.Fatalf("encrypt: code %d, %s%s", code, out, errOut)
		}
		here := t.TempDir()
		out, errOut, _ := p.run("", "cp", "Photos:", here)
		if inFolder(t, here, plain, false); t.Failed() {
			t.Logf("cp says: %s%s", out, errOut)
		}
		for _, none := range []string{"Photos:nothing", "Photos:deep/nothing", "Photos:one byte/nothing"} {
			if out, errOut, code := p.run("", "cat", none); code != 1 || strings.Contains(out+errOut, "c9r") {
				t.Errorf("cat %s: code %d, %s%s", none, code, out, errOut)
			}
		}
		if after := atServer(t, filepath.Join(p.root, "vault")); !maps.Equal(before, after) {
			t.Error("something at the server has changed")
		}
	})
}
