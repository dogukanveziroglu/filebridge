//go:build unix

package acceptance

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests do what README.md and the help of the commands say about folders that show a server, and what people do wrong at first.

func serverWith(t *testing.T, files map[string]string) *testssh.Server {
	folder := t.TempDir()
	writeFiles(t, folder, files)
	return testssh.Start(t, testssh.Config{Dir: folder})
}

// The lines for a backup of the home folder leave the server out, whether its folder is mounted or not.
func TestVolumeInABackup(t *testing.T) {
	t.Parallel()
	e, home := startAtHome(t)
	server := serverWith(t, map[string]string{"film.bin": "a film"})
	writeFiles(t, home, map[string]string{"own.txt": "mine", "docs/more.txt": "mine too"})
	want := readTree(t, home)
	v := e.mounted(e.addTrusted(server), "--name", "NAS")
	readme := readFile(t, "../../README.md")
	help, _, _ := e.run("", "mount", "--help")
	for _, state := range []wire.VolumeState{wire.VolumeOn, wire.VolumeOff} {
		if state == wire.VolumeOff {
			if _, errOut, code := e.run("", "unmount", "NAS"); code != 0 {
				t.Fatalf("unmount: code %d, %s", code, errOut)
			}
		}
		for name, line := range map[string]string{
			"rsync": `rsync -a --exclude=/filebridge ~/ BACKUP/`,
			"tar":   `tar --exclude=./filebridge -C ~ -cf BACKUP.tar .`,
		} {
			if !strings.Contains(help, line) || !strings.Contains(readme, line) {
				t.Errorf("README.md or the help does not have the line %s", line)
			}
			target := t.TempDir()
			script := `cd "$1" && HOME=$2 && ` + line
			if name == "tar" {
				script += ` && mkdir BACKUP && tar -C BACKUP -xf BACKUP.tar`
			}
			if got := sh(t, v, script, target, home); got != "" {
				t.Errorf("%s, %s: it says %s", name, state, got)
			}
			wantTree(t, filepath.Join(target, "BACKUP"), want)
		}
	}
}

// Whoever types a wrong path gets one error, and the right one works at the same place after that.
func TestVolumeWithAMistakeInItsPath(t *testing.T) {
	t.Parallel()
	e, home := startAtHome(t)
	server := serverWith(t, map[string]string{"photos/film.bin": "a film"})
	id := e.addTrusted(server)
	place := filepath.Join(home, "pictures")
	for path, want := range map[string]string{"phots": "(path_not_found)", "photos/film.bin": "(not_a_folder)"} {
		out, errOut, code := e.run("", "mount", id+":"+path, place)
		if code != 1 || out != "" || strings.Count(errOut, "\n") != 1 || !strings.Contains(errOut, want) {
			t.Errorf("%s: code %d, %s%s", path, code, out, errOut)
		}
		if _, err := os.Lstat(place); err == nil || len(e.volumes()) != 0 || isMounted(t, home) {
			t.Errorf("%s: something is left: %v, %+v", path, err, e.volumes())
		}
	}
	if _, errOut, code := e.run("", "mount", id+":photos", place); code != 0 {
		t.Fatalf("the right path: code %d, %s", code, errOut)
	}
	if got := sh(t, e.volumes()[0], `cat "$M/film.bin"`); got != "a film" {
		t.Errorf("a program reads %s", got)
	}
}

// A command that is started in the folder is not in its own way. A shell that stays there is, and is the only one that is named.
func TestVolumeUnmountedFromInside(t *testing.T) {
	t.Parallel()
	e, _ := startAtHome(t)
	server := serverWith(t, map[string]string{"docs/a.txt": "a"})
	id := e.addTrusted(server)
	v := e.mounted(id, "--name", "NAS")
	inside := func(script string) string {
		c := programAt(v, `cd "$M/docs" && `+script, program)
		c.Env = append(c.Env, e.env...)
		out, _ := c.CombinedOutput()
		return string(out)
	}
	got := inside(`"$1" unmount NAS; echo "code $?"`)
	// Other tests kill their engines beside this one, and as long as a folder of those does not answer, macOS says nothing about the programs that use it.
	for end := time.Now().Add(time.Minute); isMac && strings.Contains(got, "nobody can say what") && time.Now().Before(end); {
		got = inside(`"$1" unmount NAS; echo "code $?"`)
	}
	wantTexts(t, "a shell that stays", got, "sh (", ") uses this folder. Close it", "A terminal counts too", "code 1")
	if strings.Contains(got, "filebridge (") || e.get(v).State != wire.VolumeOn {
		t.Errorf("a shell that stays: %s, and the folder is %s", got, e.get(v).State)
	}
	if got := inside(`exec "$1" unmount NAS`); got != "Unmounted.\n" || e.get(v).State != wire.VolumeOff {
		t.Errorf("only the command: %s, and the folder is %s", got, e.get(v).State)
	}
}

// The folder .config of a server is called -config here, which looks like an option. The commands that filebridge prints work all the same.
func TestVolumeOfAHiddenFolder(t *testing.T) {
	t.Parallel()
	e, _ := startAtHome(t)
	server := serverWith(t, map[string]string{".config/a.txt": "a"})
	id := e.addTrusted(server)
	if _, errOut, code := e.run("", "mount", id+":.config"); code != 0 {
		t.Fatalf("mount: code %d, %s", code, errOut)
	}
	v := e.volumes()[0]
	if got := sh(t, v, `cat "$M/a.txt"`); got != "a" {
		t.Errorf("a program reads %s", got)
	}
	for _, refused := range [][]string{{"mounts", "rm", v.Place}, {"connections", "rm", id}} {
		_, said, _ := e.run("", refused...)
		_, line, found := strings.Cut(said, "filebridge unmount ")
		if !found {
			t.Fatalf("%v names no command: %s", refused, said)
		}
		line, _, _ = strings.Cut(line, "\n")
		c := programAt(v, `"$1" unmount `+line, program)
		c.Env = append(c.Env, e.env...)
		if out, err := c.CombinedOutput(); err != nil || e.get(v).State != wire.VolumeOff {
			t.Errorf("unmount %s: %v, %s", line, err, out)
		}
		if _, errOut, code := e.run("", "mount", id+":.config"); code != 0 {
			t.Fatalf("once more: code %d, %s", code, errOut)
		}
	}
}

// The engine tries a server that was away only now and then. Whoever types the command once more does not have to wait for that.
func TestVolumeOfAServerThatIsBack(t *testing.T) {
	t.Parallel()
	e, _ := startAtHome(t)
	server := serverWith(t, map[string]string{"a.txt": "a"})
	c := newCable(t, server)
	options := server.Options()
	options["host"], options["port"], _ = net.SplitHostPort(c.Addr().String())
	id := e.addTrustedWith(options)
	v := e.mounted(id)
	c.setCut(true)
	if _, errOut, code := e.run("", "connections", "check", id); code != 1 {
		t.Errorf("a server that is away: code %d, %s", code, errOut)
	}
	sh(t, v, `ls "$M/new"`) // the engine hears of it only from a program
	e.until(v, wire.VolumeWaiting)
	c.setCut(false)
	if out, errOut, code := e.run("", "mount", id); code != 0 || errOut != "" {
		t.Errorf("a server that is back: code %d, %s%s", code, out, errOut)
	}
}

// Whoever has lost the key of the store begins with a new one. The folders are still in the list then, and their names are taken until
// somebody removes them.
func TestVolumeWithANewStore(t *testing.T) {
	t.Parallel()
	e, _ := startAtHome(t)
	server := serverWith(t, map[string]string{"a.txt": "a"})
	v := e.mounted(e.addTrusted(server), "--name", "NAS", "--at-start")
	if code := e.stop(syscall.SIGTERM); code != 0 {
		t.Fatalf("the engine ended with code %d", code)
	}
	for _, name := range []string{e.sealed(), e.sealed() + ".bak"} {
		if err := os.Rename(name, name+".old"); err != nil {
			t.Fatal(err)
		}
	}
	if _, errOut, code := e.run("", "init", "--key-file", e.keyFile+"2"); code != 0 {
		t.Fatalf("init: code %d, %s", code, errOut)
	}
	e.launch()
	v = e.until(v, wire.VolumeOff)
	id := e.addTrusted(server)
	if out, errOut, code := e.run("", "mounts", "rm", "NAS"); code != 0 {
		t.Errorf("mounts rm: code %d, %s%s", code, out, errOut)
	}
	if _, err := os.Lstat(v.Place); err == nil {
		t.Error("the folder is still there")
	}
	if got := sh(t, e.mounted(id, "--name", "NAS"), `cat "$M/a.txt"`); got != "a" {
		t.Errorf("a program reads %s", got)
	}
}
