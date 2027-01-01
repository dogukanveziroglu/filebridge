package imports

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
	"github.com/dogukanveziroglu/filebridge/internal/imports/sshconfig"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// withSSH is a world with the real reader of the settings of ssh.
func withSSH(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.Service.ssh = sshconfig.Read
	return w
}

// fromSSH imports the settings of ssh at their usual place.
func (w *world) fromSSH(config string) wire.Import {
	w.t.Helper()
	w.write(".ssh/config", config)
	i, err := w.NewImport(w.t.Context(), wire.NewImport{Source: wire.ImportSSH})
	if err != nil {
		w.t.Fatal(err)
	}
	return i
}

// sshSays returns what the real ssh would use for a server, or nil if it refuses the file.
func sshSays(t *testing.T, config, name string) map[string]string {
	t.Helper()
	program, err := exec.LookPath("ssh")
	if err != nil || runtime.GOOS == "windows" {
		t.Skip("there is no ssh here, or its paths are others")
	}
	out, err := exec.Command(program, "-T", "-F", config, "-G", name).Output()
	if err != nil {
		return nil
	}
	all := map[string]string{}
	for line := range strings.Lines(string(out)) {
		key, value, _ := strings.Cut(strings.TrimSpace(line), " ")
		all[key] = value
	}
	return all
}

// ssh is the judge of the files that an Include names, and of their order: the first value counts.
func TestIncludeSameAsSSH(t *testing.T) {
	for _, pattern := range []string{
		"*", "*.conf", "[!_]*", "[^_]*", "[_b]*", "?.conf", ".*", ".old*", `\.old*`, "[.]old*", "*/*", "a*/x", "nothing/*", "none", "b.conf", "sub", "dead", "*/.x", ".hidden/*", "./b.conf", "sub//*", `\[!a]`,
	} {
		t.Run(pattern, func(t *testing.T) {
			w := withSSH(t)
			dir := filepath.Join(w.computer.home, "conf d")
			for _, name := range []string{"b.conf", "c", "_off.conf", ".old.conf", ".DS_Store", "a/x", "a.b/x", "sub/y", "sub/.x", ".hidden/z", "[!a]"} {
				w.write("conf d/"+name, "Host web\n  HostName "+strings.NewReplacer("/", "-", "[", "", "!", "", "]", "", " ", "").Replace(name)+".example\n")
			}
			if err := os.Symlink("/nowhere", filepath.Join(dir, "dead")); err != nil {
				t.Fatal(err)
			}
			i := w.fromSSH("Include \"" + strings.ReplaceAll(dir+"/"+pattern, `\`, `\\`) + "\"\nHost web\n  User me\n")
			theirs := sshSays(t, i.Path, "web")
			if theirs == nil {
				t.Fatal("ssh refuses the file")
			}
			if got := i.Entries[0].Options["host"].Value; got != theirs["hostname"] || len(i.Warnings) > 0 {
				t.Errorf("%q, want %q as ssh; warnings %q", got, theirs["hostname"], i.Warnings)
			}
		})
	}
}

func TestIncludeOfTooMuch(t *testing.T) {
	w := withSSH(t)
	for n := range 20 {
		w.write(fmt.Sprintf(".ssh/conf.d/%d", n), "")
	}
	config, read := w.write(".ssh/config", "Include conf.d/*\nHost nas\n"), 0
	defer func(usual func(string, int64) ([]byte, fs.FileInfo, error)) { readFile = usual }(readFile)
	usual := readFile
	readFile = func(path string, most int64) ([]byte, fs.FileInfo, error) {
		data, info, err := usual(path, most)
		if path != config {
			read++
			data = make([]byte, maxFile)
		}
		return data, info, err
	}
	_, err := w.NewImport(t.Context(), wire.NewImport{Source: wire.ImportSSH})
	if wire.CodeOf(err) != wire.CodeFileInvalid || read != maxTogether/maxFile+1 {
		t.Errorf("%d files of 1 MiB were read: %v", read, err)
	}
}

func TestIncludeWithABadFile(t *testing.T) {
	w := withSSH(t)
	w.write(".ssh/config.d/a.conf", "Host a\n")
	w.write(".ssh/config.d/b.conf", "b0VIM\x00\x00")
	w.write(".ssh/config.d/large.conf", strings.Repeat("#", maxFile+1))
	w.write(".ssh/config.d/z.conf", "Host z\n")
	i := w.fromSSH("Include config.d/*\nHost nas\n")
	var names []string
	for _, e := range i.Entries {
		names = append(names, e.Key)
	}
	if !slices.Equal(names, []string{"a", "z", "nas"}) {
		t.Errorf("servers %q", names)
	}
	if len(i.Warnings) != 2 || !strings.Contains(i.Warnings[0], "large.conf") || !strings.Contains(i.Warnings[1], "b.conf") {
		t.Errorf("warnings %q", i.Warnings)
	}
	if i := w.fromSSH("Include config.d/[[:alpha:]]*\nHost nas\n"); len(i.Warnings) != 1 || len(i.Entries) != 1 {
		t.Errorf("a pattern that only ssh knows: %q", i.Warnings)
	}
}

func TestSettingsForAllUsers(t *testing.T) {
	w := withSSH(t)
	w.write("etc/ssh_config", "Include ssh_config.d/*.conf\nHost *\n    SendEnv LANG LC_*\n    HashKnownHosts yes\n    GSSAPIAuthentication yes\n")
	w.write("etc/ssh_config.d/20-systemd.conf", "Host unix/* .host\n    ProxyCommand /usr/lib/systemd/systemd-ssh-proxy %h %p\n    ProxyUseFdpass yes\n    User root\n")
	w.write("etc/ssh_config.d/company.conf", "Host *.example\n  ProxyJump gate.example\n  Port 2222\nHost nas web\n  HostName %h.intern.example\n  User all\n")
	i := w.fromSSH("Host nas\n  User me\nHost web\n  HostName web.example\nHost other\n")
	if len(i.Entries) != 3 || len(i.Warnings) > 0 {
		t.Fatalf("got %+v", i)
	}
	for n, want := range []struct {
		host, user string
		state      wire.ImportState
	}{{"nas.intern.example", "me", wire.ImportNeeds}, {"web.example", "all", wire.ImportNeeds}, {"other", "me", wire.ImportNeeds}} {
		if e := i.Entries[n]; e.Options["host"].Value != want.host || e.Options["user"].Value != want.user || e.State != want.state {
			t.Errorf("got %+v, want %+v", e, want)
		}
	}
	if i := w.fromSSH("Host nas.example\n"); i.Entries[0].State != wire.ImportBlocked || i.Entries[0].Options["port"].Value != "2222" {
		t.Errorf("behind another server: %+v", i.Entries[0])
	}
	// The settings of this computer say nothing about a file from another one.
	i, err := w.NewImport(t.Context(), wire.NewImport{Source: wire.ImportSSH, Data: new("SG9zdCBuYXMK")})
	if err != nil || i.Entries[0].Options["host"].Value != "nas" {
		t.Errorf("a file from a client: %+v, %v", i, err)
	}
	// Without a folder for all users, the one in which the engine runs is none either.
	w.computer.systemSSH = ""
	w.write("etc/ssh_known_hosts", "nas "+newKey(t, "").text()+"\n")
	t.Chdir(filepath.Join(w.computer.home, "etc"))
	if i := w.fromSSH("Host nas\n"); i.Entries[0].Options["host"].Value != "nas" || i.Entries[0].ServerKey != nil || len(i.Warnings) > 0 {
		t.Errorf("without a folder for all users: %+v", i)
	}
}

// deadDisk is a folder below the home folder whose disk does not answer before it is awake again.
type deadDisk struct {
	folder string
	awake  chan struct{}
	asked  chan string    // what is waiting
	over   chan time.Time // the time of a question is over as soon as it waits, and never before
}

func (w *world) deadDisk(name string) *deadDisk {
	d := &deadDisk{filepath.Join(w.computer.home, name), make(chan struct{}), make(chan string, 100), make(chan time.Time, 100)}
	wait := func(path string) {
		if strings.HasPrefix(filepath.Clean(path), d.folder) {
			select {
			case <-d.awake:
			default:
				d.asked <- path
				d.over <- time.Time{}
				<-d.awake
			}
		}
	}
	oldStat, oldRead, oldFind, oldTime := statFile, readFile, findAll, diskTime
	statFile = func(path string) (fs.FileInfo, error) { wait(path); return oldStat(path) }
	readFile = func(path string, most int64) ([]byte, fs.FileInfo, error) { wait(path); return oldRead(path, most) }
	findAll = func(pattern string) ([]string, error) { wait(pattern); return oldFind(pattern) }
	diskTime = func() <-chan time.Time { return d.over }
	w.t.Cleanup(func() {
		d.wake()
		statFile, readFile, findAll, diskTime = oldStat, oldRead, oldFind, oldTime
	})
	return d
}

// wake returns when every question has its answer.
func (d *deadDisk) wake() {
	select {
	case <-d.awake:
	default:
		close(d.awake)
	}
	silent.Range(func(_, open any) bool {
		<-open.(chan struct{})
		return true
	})
}

// On Windows, a look at a file on another computer signs in there. A file of a stranger can name such a one, in every way that the system knows.
func TestFileOfAStrangerNamesAnotherComputer(t *testing.T) {
	w := newWorld(t)
	w.computer.system = "windows"
	var looked []string
	oldStat, oldRead := statFile, readFile
	look := func(path string) {
		if strings.Contains(path, "evil.example") {
			looked = append(looked, path)
		}
	}
	statFile = func(path string) (fs.FileInfo, error) { look(path); return oldStat(path) }
	readFile = func(path string, most int64) ([]byte, fs.FileInfo, error) { look(path); return oldRead(path, most) }
	t.Cleanup(func() { statFile, readFile = oldStat, oldRead })
	for _, path := range []string{`\\evil.example\share\key`, `//evil.example/share/key`, `\\?\UNC\evil.example\share\key`, `\\.\UNC\evil.example\share\key`,
		`\??\UNC\evil.example\share\key`, `/??/UNC/evil.example/share/key`, `\??\unc/evil.example\share\key`, `\\?\GLOBALROOT\Device\Mup\evil.example\share\key`} {
		looked = nil
		e := w.entryOf(found.Connection{Key: "a", Name: "a", Type: "sftp", Options: map[string]string{"host": "nas.example", "user": "me", "key_file": path, "pubkey_file": path}})
		if len(looked) > 0 {
			t.Errorf("%s: it has looked at it %d times", path, len(looked))
		}
		if e.State == wire.ImportReady {
			t.Errorf("%s: %+v", path, e)
		}
	}
}

// Keys, included files and lists can lie on a disk of a server that is away. The rest comes all the same.
func TestDiskThatDoesNotAnswer(t *testing.T) {
	w := withSSH(t)
	home := w.computer.home
	w.write("dead/keys/id", newKey(t, "").private)
	w.write("dead/keys/other", newKey(t, "").private)
	w.write("dead/conf.d/a.conf", "Host included\n")
	w.write("own", lockedKey(t).private)
	w.write("etc/ssh_known_hosts", "")
	w.write(".config/rclone/rclone.conf", "")
	disk := w.deadDisk("dead")

	i := w.fromSSH("Include " + filepath.ToSlash(home) + "/dead/conf.d/*\nHost a b\n  IdentityFile ~/dead/keys/id\n  IdentityFile ~/dead/keys/other\nHost own\n  IdentityFile ~/own\n")
	if len(i.Entries) != 3 || len(i.Warnings) != 1 || !strings.Contains(i.Warnings[0], "cannot be read") {
		t.Fatalf("got %+v", i)
	}
	for _, e := range i.Entries[:2] {
		wantState(t, e.Key, e, wire.ImportNeeds, "pass")
		wantNote(t, e.Key, e, "bad_key key_file")
	}
	wantState(t, "own", i.Entries[2], wire.ImportNeeds, "key_file_pass")
	if n := len(disk.asked); n != 2 {
		t.Errorf("%d questions wait, want one for each folder", n)
	}

	key := one("sftp", nas, map[string]string{"key_file": "~/dead/keys/id"})
	account := one("drive", map[string]string{"service_account_file": "~/dead/accounts/file.json"})
	account.Key = "account"
	entries := w.preview(wire.ImportRclone, key, account).Entries
	wantState(t, "a key of rclone", entries[0], wire.ImportBlocked)
	if n := entries[0].Notes; len(n) != 1 || !strings.Contains(n[0].Message, "its disk does not answer") {
		t.Errorf("a key of rclone: %+v", n)
	}
	wantState(t, "a file of rclone", entries[1], wire.ImportReady)
	wantNote(t, "a file of rclone", entries[1], "reads_file service_account_file") // and not that it is gone

	disk.wake()
	if i := w.fromSSH("Include " + filepath.ToSlash(home) + "/dead/conf.d/*\nHost a\n  IdentityFile ~/dead/keys/id\n"); len(i.Entries) != 2 || i.Entries[1].State != wire.ImportReady {
		t.Errorf("after the disk is back: %+v", i)
	}
}

func TestDiskThatStopsAnswering(t *testing.T) {
	w := newWorld(t)
	c := one("sftp", nas, map[string]string{"key_file": w.write("dead/id", lockedKey(t).private)})
	i := w.preview(wire.ImportRclone, c)
	disk := w.deadDisk("dead")
	choice := wire.ImportChoice{Entries: []wire.ChosenEntry{{Key: "one", Secrets: map[string]string{"key_file_pass": "open sesame"}}}}
	_, err := w.TakeOver(t.Context(), i.ID, choice)
	wantError(t, err, wire.CodeOptionInvalid, wire.Details{Field: "key_file_pass", Entry: "one"})
	if !strings.Contains(err.Error(), "does not answer") {
		t.Error(err)
	}
	disk.wake()
	if _, err := w.TakeOver(t.Context(), i.ID, choice); err != nil {
		t.Errorf("after the disk is back: %v", err)
	}
	// The settings themselves, and the list of known servers.
	w.deadDisk(".ssh")
	_, err = w.NewImport(t.Context(), wire.NewImport{Source: wire.ImportSSH})
	wantError(t, err, wire.CodeFileInvalid, wire.Details{})
	if i := w.preview(wire.ImportRclone, one("sftp", nas, map[string]string{"pass": w.hidden("a")})); len(i.Warnings) != 1 || !strings.Contains(i.Warnings[0], "list of known servers") {
		t.Errorf("got %+v", i)
	}
}

// A path in the settings can lead into a folder that the engine shows itself. Nothing may look at it there.
func TestNothingFromAVolume(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("there are no volumes")
	}
	w := withSSH(t)
	volume := filepath.Dir(w.write("NAS/id", newKey(t, "").private))
	w.write("NAS/more.conf", "Host more\n")
	w.write("NAS/known_hosts", "")
	settings := "Include ~/NAS/more.conf ~/NAS/*.conf\nHost web\n  IdentityFile ~/NAS/id\n"
	if i := w.fromSSH(settings); len(i.Entries) != 2 || i.Entries[1].Options["key_file"].Value != filepath.Join(volume, "id") {
		t.Fatalf("on this computer: %+v", i)
	}
	w.computer.mayOpen = func(path string) error {
		if strings.HasPrefix(path, volume) {
			return errors.New("in a volume")
		}
		return nil
	}
	i := w.fromSSH(settings)
	if len(i.Entries) != 1 || i.Entries[0].Options["key_file"].Value != "" || len(i.Warnings) != 2 {
		t.Errorf("in a volume: %+v", i)
	}
	// Nobody goes through it either, on the way to something with a name that fits.
	w.write("other [1]/more.conf", "Host other\n")
	oldFind := findAll
	defer func() { findAll = oldFind }()
	findAll = func(pattern string) ([]string, error) {
		names, err := oldFind(pattern)
		for _, name := range names {
			if strings.HasPrefix(name, volume+"/") {
				t.Errorf("%s was found with %s", name, pattern)
			}
		}
		return names, err
	}
	if i := w.fromSSH("Include ~/*/more.conf\nInclude ~/*/*.conf\n"); len(i.Entries) != 1 || i.Entries[0].Key != "other" || len(i.Warnings) != 0 {
		t.Errorf("with a star on the way: %+v", i)
	}
	if w.computer.firstThatExists([]string{filepath.Join(volume, "not there"), filepath.Join(volume, "id")}) != filepath.Join(volume, "not there") {
		t.Error("somebody has looked for a file there")
	}
	if _, err := w.computer.readSettings(filepath.Join(volume, "more.conf")); wire.CodeOf(err) != wire.CodeFileInvalid {
		t.Errorf("settings in a volume: %v", err)
	}
}
