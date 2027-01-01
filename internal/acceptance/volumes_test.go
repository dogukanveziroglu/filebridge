//go:build unix

package acceptance

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/text/unicode/norm"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests show a server as a folder of this computer, and let the usual programs of the system read there. They follow
// docs/design/volumes.md, sections 1, 4 and 6.

// isMac is for what macOS says and does in another way than Linux. The front is another one there, and NFS has fewer errors than FUSE: a program hears that
// something is wrong, and less often what.
const isMac = runtime.GOOS == "darwin"

// here returns the first of two on Linux, and the second one on a Mac.
func here[T any](linux, mac T) T {
	if isMac {
		return mac
	}
	return linux
}

// isError reports whether an error is the one that programs get on Linux. On a Mac every error will do that is not about a name.
func isError(err, want error) bool {
	return errors.Is(err, want) || isMac && err != nil && !errors.Is(err, fs.ErrNotExist)
}

// asOnLinux are the programs of Linux in terms of those of macOS, for a script. Only those that the scripts use, with what they use of them.
const asOnLinux = `stat() { if [ "$1" = -c ]; then shift; how=$(echo "$1" | /usr/bin/sed 's/%s/%z/; s/%Y/%m/; s/%y/%Sm/; s/%n/%N/; s/%a/%Lp/'); shift; /usr/bin/stat -t '%F %T' -f "$how" "$@"; else /usr/bin/stat "$@"; fi; }
sed() { if [ "$1" = -i ]; then shift; /usr/bin/sed -i '' "$@"; else /usr/bin/sed "$@"; fi; }
sha256sum() { shasum -a 256 "$@"; }
touch() { if [ "$1" = -d ]; then at=$(echo "$2" | /usr/bin/sed -E 's/^([0-9-]{10}) ([0-9:]{8}).*/\1T\2/; s/^([0-9-]{10})$/\1T00:00:00/'); shift 2; /usr/bin/touch -d "$at" "$@"; else /usr/bin/touch "$@"; fi; }
`

// startAtHome runs an engine of a user with a home folder, in which volumes are.
func startAtHome(t *testing.T, env ...string) (e *engine, home string) {
	t.Helper()
	testssh.NeedMounts(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e = start(t, append(env, "HOME="+home)...)
	var about wire.Engine
	if err := e.do(http.MethodGet, "/v1/engine", nil, &about); err != nil {
		t.Fatal(err)
	}
	if about.Volumes.Problem != nil {
		t.Skip(about.Volumes.Problem.Message)
	}
	return e, home
}

// mounted shows a server that the engine knows and returns the volume.
func (e *engine) mounted(connection string, args ...string) wire.Volume {
	e.t.Helper()
	if out, errOut, code := e.run("", append([]string{"mount", connection + ":"}, args...)...); code != 0 {
		e.t.Fatalf("mount: code %d, %s%s", code, out, errOut)
	}
	all := e.volumes()
	return all[slices.IndexFunc(all, func(v wire.Volume) bool { return v.Connection == connection })]
}

func (e *engine) volumes() (all []wire.Volume) {
	e.t.Helper()
	if err := e.do(http.MethodGet, "/v1/volumes", nil, &all); err != nil {
		e.t.Fatal(err)
	}
	return all
}

// until waits until a volume has a state, which has to come by itself.
func (e *engine) until(v wire.Volume, state wire.VolumeState) wire.Volume {
	e.t.Helper()
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(5 * time.Millisecond) {
		if err := e.do(http.MethodGet, "/v1/volumes/"+v.ID, nil, &v); err != nil {
			e.t.Fatal(err)
		}
		if v.State == state {
			return v
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("the volume is never %s: %+v, %+v", state, v, v.Reason)
		}
	}
}

// get is a volume as it is now.
func (e *engine) get(v wire.Volume) wire.Volume {
	e.t.Helper()
	if err := e.do(http.MethodGet, "/v1/volumes/"+v.ID, nil, &v); err != nil {
		e.t.Fatal(err)
	}
	return v
}

// programAt is a script for which $M is the folder of a volume.
func programAt(v wire.Volume, script string, args ...string) *exec.Cmd {
	c := exec.Command("sh", append([]string{"-c", here("", asOnLinux) + script, "sh"}, args...)...)
	c.Env = append(os.Environ(), "M="+v.Place, "LC_ALL="+here("C.UTF-8", "en_US.UTF-8"), "COPYFILE_DISABLE=1") // the last one is for tar on a Mac
	testssh.EndWithTests(c)
	return c
}

// sh runs a script to its end and returns what it prints. Nothing may hang there.
func sh(t *testing.T, v wire.Volume, script string, args ...string) string {
	t.Helper()
	c := programAt(v, script, args...)
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	wantEnd(t, c, script, here(3*time.Minute, 8*time.Minute)) // a Mac waits longer for its disk
	return out.String()
}

// standsIn starts the program sleep in a folder. It goes there by itself: while Go starts a program in a folder, this process can stand still
// until the folder has answered, and the server of the folder is in this process.
func standsIn(t *testing.T, folder string) *exec.Cmd {
	t.Helper()
	c := exec.Command("sh", "-c", `cd "$1" && exec sleep 1000`, "sh", folder)
	testssh.EndWithTests(c)
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	for begin := time.Now(); ; time.Sleep(5 * time.Millisecond) {
		name, _ := os.ReadFile(fmt.Sprintf("/proc/%d/comm", c.Process.Pid))
		if isMac {
			name, _ = exec.Command("ps", "-o", "comm=", "-p", fmt.Sprint(c.Process.Pid)).Output()
		}
		if filepath.Base(strings.TrimSpace(string(name))) == "sleep" {
			return c
		}
		if time.Since(begin) > time.Minute {
			t.Fatalf("no program stands in %s", folder)
		}
	}
}

// wantEnd waits for the end of a program. kill -9 has to end each one, so a program that is still there after that is the worst
// that can happen.
func wantEnd(t *testing.T, c *exec.Cmd, what string, limit time.Duration) {
	t.Helper()
	ended := make(chan struct{})
	go func() {
		c.Wait()
		close(ended)
	}()
	select {
	case <-ended:
		return
	case <-time.After(limit):
		t.Errorf("%s: it has not ended after %v", what, limit)
	}
	c.Process.Kill()
	select {
	case <-ended:
	case <-time.After(time.Minute):
		t.Fatalf("%s: not even kill -9 ends it", what)
	}
}

// isMounted reports whether the system has something at a place or below it.
func isMounted(t *testing.T, place string) bool {
	t.Helper()
	if isMac {
		table, err := exec.Command("mount").Output() // which asks no file system
		if err != nil {
			t.Fatal(err)
		}
		return strings.Contains(string(table), " on "+place)
	}
	return strings.Contains(readFile(t, "/proc/self/mountinfo"), " "+place)
}

// wantClosed checks the folder of a volume that is off. Whoever writes into it would believe that the file is at the server, and whoever
// finds it empty would delete the copies of what is there.
func wantClosed(t *testing.T, v wire.Volume) {
	t.Helper()
	info, err := os.Lstat(v.Place)
	if err != nil || info.Mode() != fs.ModeDir || isMounted(t, v.Place) {
		t.Errorf("the folder of a volume that is off: %v, %v", info, err)
	}
	if os.Getuid() == 0 {
		return // of a namespace, and the mode says nothing to root
	}
	if err := os.WriteFile(filepath.Join(v.Place, "lost"), nil, 0o600); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("a program could write into the folder of a volume that is off: %v", err)
	}
	if _, err := os.ReadDir(v.Place); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("a program could look into the folder of a volume that is off: %v", err)
	}
}

// All programs read the same as at the server, with the names, sizes and times that it has.
func TestVolume(t *testing.T) {
	t.Parallel()
	e, home := startAtHome(t)
	source := t.TempDir()
	makeTree(t, source, 200, 20<<20)
	want := readTree(t, source)
	server := testssh.Start(t, testssh.Config{Dir: source})
	id := e.add("sftp", "", server.Options())
	place := filepath.Join(home, "filebridge", "NAS")

	// Nobody has looked at the key of the server yet. The folder is there all the same, and waits for the answer.
	_, errOut, code := e.run("", "mount", id+":", "--name", "NAS")
	if code != 1 {
		t.Errorf("without an answer about the key, the code is %d", code)
	}
	wantTexts(t, "the command", errOut, "“NAS” is mounted in "+place+" all the same", "trust")
	all := e.volumes()
	if len(all) != 1 {
		t.Fatalf("there are %d volumes", len(all))
	}
	v := all[0]
	got := sh(t, v, `ls "$M"; ls "$M/.."`)
	isAbove := strings.HasSuffix(got, "NAS\n")
	if isMac { // it asks the folder below the mount for "..", and that is closed. An open point of section 12 in docs/design/volumes.md
		isAbove = strings.Contains(got, "NAS/..: Permission denied")
	}
	if !strings.Contains(got, "NAS: Permission denied") && !strings.Contains(got, "NAS': Permission denied") || !isAbove {
		t.Errorf("a program that looks there gets %s", got)
	}
	v = e.until(v, wire.VolumeWaiting)
	if v.Reason.Code != wire.CodeTrustRequired || v.Reason.Details == nil || v.Reason.Details.Challenge == nil {
		t.Fatalf("it waits for %+v", v.Reason)
	}
	if err := e.trust(v.Reason.Details.Challenge, wire.DecisionAccept); err != nil {
		t.Fatal(err)
	}
	e.until(v, wire.VolumeOn)
	out, errOut, code := e.run("", "mount", id+":")
	if code != 0 || out != "“NAS” is in "+place+". Programs can only read there.\n" || len(e.volumes()) != 1 {
		t.Fatalf("the same once more: code %d, %s%s, %+v", code, out, errOut, e.volumes())
	}

	wantTree(t, place, want)
	t.Run("programs", func(t *testing.T) {
		for name, script := range map[string]string{
			"cp": here(`cp -r --preserve=timestamps "$M/." "$1"`, `cp -Rp "$M/." "$1"`),
			// The one that reads can end before the other one has written the zeros behind the last file.
			"tar": `tar -C "$M" -cf - . | { tar -C "$1" --no-same-owner -xf - && cat >/dev/null; }`,
			// -a would ask root to give the folders to nobody. The rsync of macOS cuts a long name for its temporary file in the middle of a letter, and the disk
			// refuses that.
			"rsync": here(`rsync -rt "$M/" "$1/"`, `rsync -rt --inplace "$M/" "$1/"`),
			"cat": `cd "$M" && find . -type d -exec mkdir -p "$1/{}" \; &&
				find . -type f -exec sh -c 'cat "$2" >"$1/$2" && touch -r "$2" "$1/$2"' sh "$1" {} \;`,
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				target := t.TempDir()
				if isMac {
					script += `; chmod -R u+w "$1"` // so that the test can delete the folders, which nobody can change in the volume
				}
				if got := sh(t, v, script, target); got != "" {
					t.Errorf("it says %s", got)
				}
				if name == "tar" && isMac { // it takes letters and accents apart in the names, and the disk takes both for one
					compareTrees(t, target, composed(readTree(t, target)), composed(want))
				} else {
					wantTree(t, target, want)
				}
			})
		}
	})
	if got := sh(t, v, `echo new >"$M/new"; rm -f "$M/large.bin"; mkdir "$M/folder"`); strings.Count(got, "Read-only file system") != 3 {
		t.Errorf("a change: %s", got)
	}
	if got := sh(t, v, `df "$M"`); !strings.Contains(got, place) {
		t.Errorf("df: %s", got)
	}

	// A copy with filebridge comes from the connection, with its proof.
	target := t.TempDir()
	if out, errOut, code := e.run("", "cp", filepath.Join(place, "many"), target); code != 0 {
		t.Errorf("cp: code %d, %s%s", code, out, errOut)
	}
	many := tree{"many/": ""}
	for path, text := range want {
		if strings.HasPrefix(path, "many/") {
			many[path] = text
		}
	}
	wantTree(t, target, many)
	var transfers []wire.Transfer
	if err := e.do(http.MethodGet, "/v1/transfers", nil, &transfers); err != nil || len(transfers) != 1 ||
		!slices.Equal(transfers[0].Sources, []wire.Location{{Connection: id, Path: "many"}}) {
		t.Errorf("the transfer: %+v, %v", transfers, err)
	}

	// Somebody stands in the folder.
	stands := standsIn(t, filepath.Join(place, "many"))
	out, _, _ = e.run("", "mounts")
	wantTexts(t, "the list", out, "NAS", id+":", place, "on")
	_, errOut, code = e.run("", "unmount", "NAS")
	// While the mount of an engine that was killed is still there, as in another test, nobody can say on a Mac which program it is.
	for deadline := time.Now().Add(time.Minute); isMac && strings.Contains(errOut, "nobody can say what") && time.Now().Before(deadline); time.Sleep(time.Second) {
		_, errOut, code = e.run("", "unmount", "NAS")
	}
	wantTexts(t, "an unmount", errOut, fmt.Sprintf("sleep (%d) uses this folder. Close it, or use --force", stands.Process.Pid))
	_, errOut, codeOfRemoval := e.run("", "mounts", "rm", "NAS")
	wantTexts(t, "a removal", errOut, "in_use: “NAS” has to be unmounted first. Use: ", " unmount NAS\n")
	if code != 1 || codeOfRemoval != 1 || e.get(v).State != wire.VolumeOn {
		t.Errorf("codes %d and %d, and it is %s", code, codeOfRemoval, e.get(v).State)
	}
	if _, errOut, code := e.run("", "unmount", "NAS", "--force"); code != 0 {
		t.Errorf("with --force: code %d, %s", code, errOut)
	}
	wantClosed(t, v)
	e.mounted(id)
	wantTree(t, place, want) // beside the old one, which still has its program
	stands.Process.Kill()
	wantEnd(t, stands, "the program that stood there", time.Minute)
	for _, args := range [][]string{{"unmount", place}, {"mounts", "rm", "nas"}} {
		if _, errOut, code := e.run("", args...); code != 0 {
			t.Errorf("%s: code %d, %s", args[0], code, errOut)
		}
	}
	if left := readTree(t, home); len(left) != 1 || len(e.volumes()) != 0 || isMounted(t, home) {
		t.Errorf("after the removal: %v, %+v", left, e.volumes())
	}
}

// composed is a tree with all names in the form in which a letter and its accent are one.
func composed(all tree) tree {
	is := tree{}
	for path, text := range all {
		is[norm.NFC.String(path)] = text
	}
	return is
}

// A server that says nothing costs one program 30 seconds, and all others get an error at once. Nobody has to do anything when it is
// back.
func TestVolumeOfAServerInTrouble(t *testing.T) {
	t.Parallel()
	e, _ := startAtHome(t)
	server := testssh.Start(t, testssh.Config{})
	for i := range 8 {
		server.Mkdir(fmt.Sprintf("/%d", i))
		server.WriteFile(fmt.Sprintf("/%d/file", i), fmt.Sprintf("content of %d\n", i))
	}
	film := strings.Repeat("a film\n", 3<<20/7)
	server.WriteFile("/0/film", film)
	c := newCable(t, server)
	options := server.Options()
	options["host"], options["port"], _ = net.SplitHostPort(c.Addr().String())
	v := e.mounted(e.addTrustedWith(options), "--name", "NAS")
	// What was asked for in the trouble can count as silent for half a minute more. But nothing may ever be wrong.
	readsAgain := func(folders ...int) {
		t.Helper()
		for deadline := time.Now().Add(2 * time.Minute); len(folders) > 0; time.Sleep(50 * time.Millisecond) {
			folders = slices.DeleteFunc(folders, func(i int) bool {
				got, err := os.ReadFile(filepath.Join(v.Place, fmt.Sprint(i), "file"))
				if err == nil && string(got) != fmt.Sprintf("content of %d\n", i) {
					t.Fatalf("folder %d has %q", i, got)
				}
				return err == nil
			})
			if time.Now().After(deadline) {
				t.Fatalf("the folders %v cannot be read", folders)
			}
		}
	}
	readsAgain(0)
	watching, err := os.Open(filepath.Join(v.Place, "0", "film"))
	if err != nil {
		t.Fatal(err)
	}
	defer watching.Close()
	if _, err := io.ReadFull(watching, make([]byte, 7)); err != nil {
		t.Fatal(err)
	}

	server.Freeze()
	seen := make(chan error, 1)
	go func() { // a file that ends in the middle without an error would be the worst
		rest, err := io.ReadAll(watching)
		if !isError(err, syscall.EIO) || !strings.HasPrefix(film[7:], string(rest)) {
			err = fmt.Errorf("%d bytes and %w", len(rest), err)
		} else {
			err = nil
		}
		seen <- err
	}()
	time.Sleep(6 * time.Second) // the list of the folder above is old then
	killed := programAt(v, `exec cat "$M/1/file"`)
	if err := killed.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	killed.Process.Kill()
	wantEnd(t, killed, "a program that was killed", time.Minute)
	begin := time.Now()
	got := sh(t, v, `ls "$M/2"`)
	if took := time.Since(begin); !strings.Contains(got, here("Connection timed out", "ls: ")) || strings.Contains(got, "file\n") || took > here(50*time.Second, 90*time.Second) {
		t.Errorf("the first program gets, after %v: %s", took, got)
	}
	select {
	case err := <-seen:
		if err != nil {
			t.Errorf("a file of which something is missing: %v", err)
		}
	case <-time.After(time.Minute):
		t.Error("a program that reads still waits")
	}
	e.until(v, wire.VolumeWaiting)
	begin = time.Now()
	got = sh(t, v, `for i in 3 4 5; do cat "$M/$i/file"; done; ls -d "$M"; df "$M" >/dev/null`)
	// On a Mac, the folder of the volume is an error for a while too: nobody can tell a look at it from a program that opens it.
	isThere := strings.Contains(got, v.Place+"\n") || isMac && strings.Contains(got, v.Place+": Host is down")
	if took := time.Since(begin); strings.Contains(got, "content") || !isThere || took > 20*time.Second {
		t.Errorf("the next ones get, after %v: %s", took, got)
	}
	out, _, _ := e.run("", "mounts")
	wantTexts(t, "the list", out, "waiting: the server does not answer")
	server.Unfreeze()
	e.until(v, wire.VolumeOn)
	readsAgain(1, 2, 3, 4, 5)

	c.setCut(true)
	time.Sleep(6 * time.Second)
	if got := sh(t, v, `cat "$M/6/file"`); !strings.Contains(got, here("Host is down", "cat: ")) && !strings.Contains(got, here("Connection timed out", "cat: ")) {
		t.Errorf("without a connection: %s", got)
	}
	e.until(v, wire.VolumeWaiting)
	c.setCut(false)
	e.until(v, wire.VolumeOn)
	readsAgain(6, 7)
}

// What somebody changes at the server is soon the same here. Until then programs have the old version, and never a part of each.
func TestVolumeFollowsTheServer(t *testing.T) {
	t.Parallel()
	e, _ := startAtHome(t)
	source := t.TempDir()
	docs := filepath.Join(source, "docs")
	writeFiles(t, docs, map[string]string{"a.txt": "one\n", "b.txt": "b"})
	if err := errors.Join(os.Symlink("a.txt", filepath.Join(docs, "link")), os.Symlink(".", filepath.Join(docs, "back")),
		os.Symlink("nowhere", filepath.Join(docs, "dead"))); err != nil {
		t.Fatal(err)
	}
	server := testssh.Start(t, testssh.Config{Dir: source})
	id := e.addTrusted(server)
	if _, errOut, code := e.run("", "mount", id+":docs"); code != 0 {
		t.Fatal(errOut)
	}
	v := e.volumes()[0]

	// A link is shown as what it leads to. As a link it would lead to a file of this computer.
	if got := sh(t, v, `ls "$M" && test ! -L "$M/link" && cat "$M/link"`); got != "a.txt\nb.txt\nback\nlink\none\n" {
		t.Errorf("the folder has %s", got)
	}
	if got := sh(t, v, `find "$M" -type f | wc -l`); !strings.HasSuffix(got, "3\n") && !strings.HasSuffix(got, " 3\n") || strings.Count(got, here("Too many levels of symbolic links", "/back: ")) != 1 {
		t.Errorf("a search through a link that leads back: %s", got)
	}
	const nothing, broken, closed = "No such file or directory", "Input/output error", "Permission denied"
	// soon runs a script until it prints something. Before that it may only print one of the others.
	soon := func(script, want string, before ...string) {
		t.Helper()
		// On a Mac, the last list can count for as long as the client remembers that it may read the folder, and then for a minute "Permission denied".
		for deadline := time.Now().Add(here(time.Minute, 4*time.Minute)); ; time.Sleep(100 * time.Millisecond) {
			got := strings.ReplaceAll(sh(t, v, script), v.Place, "")
			if strings.Contains(got, want) {
				return
			}
			isOld := slices.ContainsFunc(before, func(old string) bool {
				return got == old || (old == nothing || old == broken || old == closed) && strings.Contains(got, old)
			})
			if !isOld || time.Now().After(deadline) {
				t.Fatalf("%s: got %q, want %q", script, got, want)
			}
		}
	}
	soon(`cat "$M/new"`, nothing)
	writeFiles(t, docs, map[string]string{"new": "just made"})
	soon(`cat "$M/new"`, "just made", nothing)
	writeFiles(t, source, map[string]string{"next": "one\ntwo\n"})
	if err := os.Rename(filepath.Join(source, "next"), filepath.Join(docs, "a.txt")); err != nil {
		t.Fatal(err)
	}
	before := []string{"one\n"}
	if isMac { // the client had the old one, and says so once
		before = append(before, "cat: /a.txt: Stale NFS file handle\n")
	}
	soon(`cat "$M/a.txt"`, "one\ntwo\n", before...)
	if err := os.Remove(filepath.Join(docs, "b.txt")); err != nil {
		t.Fatal(err)
	}
	before = []string{"b"}
	if isMac {
		before = append(before, "cat: /b.txt: Stale NFS file handle\n")
	}
	soon(`cat "$M/b.txt"`, nothing, before...)

	// The folder itself is gone. The volume stays, and never looks like an empty folder, nor like one that somebody has deleted.
	if err := os.Rename(docs, docs+" 2"); err != nil {
		t.Fatal(err)
	}
	before = []string{"a.txt\nback\nlink\nnew\n"}
	if isMac { // where the last list that was whole counts for a minute more, and then nobody else is let in as long as a program can be in the folder
		before = append(before, "a.txt\nb.txt\nback\nlink\nnew\n", closed)
	}
	soon(`ls "$M"`, broken, before...)
	if now := e.get(v); now.State != wire.VolumeOn {
		t.Errorf("without its folder it is %+v", now)
	}
	if err := os.Rename(docs+" 2", docs); err != nil {
		t.Fatal(err)
	}
	soon(`ls "$M"`, "a.txt\nback\nlink\nnew\n", broken, closed)
}

// A mirror of the folder never loses its files because something is missing for a while: not while the volume is off, not after a start of
// the computer, and not when the server has lost the disk, also in the middle of a run.
func TestVolumeInAMirror(t *testing.T) {
	t.Parallel()
	e, home := startAtHome(t)
	source := t.TempDir()
	disk := filepath.Join(source, "disk")
	files := map[string]string{}
	for i := range 12 {
		files[fmt.Sprintf("%02d/deep/file", i)] = fmt.Sprintf("content of %d", i)
	}
	writeFiles(t, disk, files)
	server := testssh.Start(t, testssh.Config{Dir: source})
	if _, errOut, code := e.run("", "mount", e.addTrusted(server)+":disk", "--name", "NAS"); code != 0 {
		t.Fatal(errOut)
	}
	v := e.volumes()[0]
	mirror := t.TempDir()
	// rsync goes into the home folder, as a program that makes a backup of all does.
	run := func(from string) string {
		t.Helper()
		as := ""
		if os.Getuid() == 0 { // of a namespace, and may do everything
			as = "setpriv --bounding-set=-all --inh-caps=-all "
		}
		return sh(t, v, as+`rsync -rt --delete "$1" "$2"; echo "code $?"`, from, mirror)
	}
	kept := func(what string) {
		t.Helper()
		if n := len(readTree(t, filepath.Join(mirror, "filebridge", "NAS"))); n != 3*len(files) {
			t.Errorf("%s: the mirror has %d things, want %d", what, n, 3*len(files))
		}
	}
	if got := run(home + "/"); !strings.HasSuffix(got, "code 0\n") {
		t.Fatalf("the first run: %s", got)
	}
	kept("after the first run")

	if err := os.Rename(disk, disk+" 2"); err != nil {
		t.Fatal(err)
	}
	// As long as the last list counts, rsync finds nothing wrong.
	hasFailed := func(said string) bool {
		return strings.Contains(said, "code 23") || isMac && !strings.HasSuffix(said, "code 0\n") // that one has another rsync
	}
	for deadline := time.Now().Add(time.Minute); !hasFailed(run(home + "/")); time.Sleep(100 * time.Millisecond) {
		kept("right after the disk has gone")
		if time.Now().After(deadline) {
			t.Fatal("rsync does not hear that the disk has gone")
		}
	}
	kept("without the disk")
	if err := os.Rename(disk+" 2", disk); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(time.Minute); !strings.HasSuffix(run(home+"/"), "code 0\n"); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the disk is back, and the folder is not")
		}
	}
	kept("with the disk")

	// The disk goes while rsync is in the folder: it has seen the names, and looks into them one after the other.
	names, err := os.ReadDir(v.Place)
	if err != nil || len(names) != len(files) {
		t.Fatalf("%d names, %v", len(names), err)
	}
	time.Sleep(6 * time.Second)
	if names, err = os.ReadDir(v.Place); err != nil || len(names) != len(files) {
		t.Fatalf("%d names, %v", len(names), err)
	}
	if err := os.Rename(disk, disk+" 2"); err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		// On a Mac, the last list can still count, if the server needs a moment for its answer. But a folder is never empty.
		if all, err := os.ReadDir(filepath.Join(v.Place, name.Name())); !errors.Is(err, syscall.EIO) && !(isMac && err == nil && len(all) == 1) {
			t.Errorf("a folder on the disk that has gone: %d names, %v", len(all), err)
		}
	}
	if err := os.Rename(disk+" 2", disk); err != nil {
		t.Fatal(err)
	}

	if _, errOut, code := e.run("", "unmount", "NAS"); code != 0 {
		t.Fatal(errOut)
	}
	if got := run(home + "/"); !hasFailed(got) {
		t.Errorf("while it is off: %s", got)
	}
	kept("while it is off")
	// A copy of the home folder with filebridge leaves it out, and says so, as it does while it is on.
	said := map[bool]string{}
	for _, isOn := range []bool{false, true} {
		if isOn {
			if _, errOut, code := e.run("", "mount", v.Connection+":disk"); code != 0 {
				t.Fatal(errOut)
			}
		}
		out, errOut, code := e.run("", "cp", filepath.Join(home, "filebridge"), t.TempDir())
		if said[isOn] = fmt.Sprintf("code %d, %s%s", code, out, errOut); code != 4 || !strings.Contains(said[isOn], "“NAS”") {
			t.Errorf("cp while it is on: %v: %s", isOn, said[isOn])
		}
	}
	wantTexts(t, "cp while it is off", said[false], "This is the folder of “NAS”, which is not mounted")
}

// Whenever the engine is killed, all programs end at once, and the next engine brings the volume back.
func TestVolumeOfAKilledEngine(t *testing.T) {
	t.Parallel()
	e, home := startAtHome(t)
	server := testssh.Start(t, testssh.Config{})
	for _, name := range []string{"a", "b", "c"} {
		server.WriteFile("/"+name, strings.Repeat(name, 1<<20))
	}
	v := e.mounted(e.addTrusted(server), "--name", "NAS")
	for round := range here(12, 4) { // a program on a Mac needs some seconds until it knows that the engine is dead
		var readers []*exec.Cmd
		for range 4 {
			c := programAt(v, `while cat "$M"/* >/dev/null && ls -l "$M" >/dev/null; do :; done 2>/dev/null`)
			if err := c.Start(); err != nil {
				t.Fatal(err)
			}
			readers = append(readers, c)
		}
		// And the page Files looks at the folder and at the one above it, and somebody chooses that one for an encrypted folder, which is a look
		// at everything in it. The engine must never wait for itself.
		var pages sync.WaitGroup
		ctx, stop := context.WithCancel(t.Context())
		client := e.Client
		for _, path := range []string{home + "/filebridge", v.Place} {
			pages.Go(func() {
				for ctx.Err() == nil {
					client.Raw(ctx, http.MethodGet, "/v1/connections/local/files?path="+path[1:], nil)
				}
			})
		}
		pages.Go(func() {
			for ctx.Err() == nil {
				client.Raw(ctx, http.MethodPost, "/v1/encryption/look", wire.NewLook{Connection: wire.LocalID, Path: home[1:] + "/filebridge"})
			}
		})
		if round%3 == 1 {
			server.Freeze()
		}
		time.Sleep(time.Duration(rand.IntN(300)) * time.Millisecond)
		err := e.process.Process.Kill()
		stop()
		if err != nil {
			t.Fatalf("round %d: cannot kill the engine: %v", round, err)
		}
		select {
		case <-e.done:
		case <-time.After(time.Minute):
			t.Fatalf("round %d: engine %d does not end", round, e.process.Process.Pid)
		}
		for _, c := range readers {
			wantEnd(t, c, "a program that reads", time.Minute)
		}
		pages.Wait()
		server.Unfreeze()
		e.launch()
		e.until(v, wire.VolumeOn)
		if got := readFile(t, filepath.Join(v.Place, "b")); got != strings.Repeat("b", 1<<20) {
			t.Fatalf("round %d: %d bytes", round, len(got))
		}
	}
}

// The engine is killed at many points of a mount. The folder is never left as one that nobody can use.
func TestVolumeOfAnEngineKilledWhileItMounts(t *testing.T) {
	t.Parallel()
	e, _ := startAtHome(t)
	server := testssh.Start(t, testssh.Config{})
	server.WriteFile("/a", "content")
	v := e.mounted(e.addTrusted(server), "--name", "NAS")
	unmount := func() {
		t.Helper()
		if err := e.do(http.MethodPost, "/v1/volumes/"+v.ID+"/unmount", wire.Unmount{}, nil); err != nil {
			t.Fatal(err)
		}
		time.Sleep(600 * time.Millisecond) // the next mount waits for half a second, and the points shall not be in that
	}
	unmount()
	begin := time.Now()
	if err := e.do(http.MethodPost, "/v1/volumes/"+v.ID+"/mount", nil, nil); err != nil {
		t.Fatal(err)
	}
	took := time.Since(begin)
	points := here(20, 8)
	back := 0
	for n := range points {
		if e.get(v).State != wire.VolumeOff {
			unmount()
		}
		client, answered := e.Client, make(chan struct{})
		go func() {
			client.Raw(t.Context(), http.MethodPost, "/v1/volumes/"+v.ID+"/mount", nil)
			close(answered)
		}()
		time.Sleep(took * time.Duration(n) / time.Duration(points*2/3))
		e.process.Process.Kill()
		<-e.done
		<-answered
		e.launch()
		for slices.Contains([]wire.VolumeState{wire.VolumeStarting, wire.VolumeWaiting}, e.get(v).State) {
			time.Sleep(5 * time.Millisecond)
		}
		switch now := e.get(v); now.State {
		case wire.VolumeOn:
			back++
			if got := readFile(t, filepath.Join(v.Place, "a")); got != "content" {
				t.Errorf("point %d: %q", n, got)
			}
		case wire.VolumeOff:
			if now.Reason != nil {
				t.Errorf("point %d: %+v", n, now.Reason)
			}
			for deadline := time.Now().Add(time.Minute); ; time.Sleep(5 * time.Millisecond) { // nobody waits for the disk
				if info, err := os.Lstat(v.Place); err == nil && info.Mode().Perm() == 0 || time.Now().After(deadline) {
					break
				}
			}
			wantClosed(t, v)
		default:
			t.Errorf("point %d: %+v", n, now)
		}
	}
	if back == 0 || back == points {
		t.Logf("the volume has come back %d times of %d, so not every point was met", back, points)
	}
}

// A wrong password is sent once, however many programs ask. The volume says what it waits for, and goes on by itself as soon as the user
// has typed the right one.
func TestVolumeWithANewPassword(t *testing.T) {
	t.Parallel()
	const wrong = "not-the-password-4711"
	e, _ := startAtHome(t)
	e.secrets = append(e.secrets, wrong)
	server := testssh.Start(t, testssh.Config{})
	server.WriteFile("/a", "content")
	id := e.addTrusted(server)
	v := e.mounted(id, "--name", "NAS")
	if _, err := e.change(id, wire.ConnectionChange{Options: map[string]string{"pass": wrong}}); err != nil {
		t.Fatal(err)
	}
	got := sh(t, v, `for i in $(seq 30); do ls "$M" & done; wait; cat "$M/a"`)
	if !strings.Contains(got, "Permission denied") || strings.Contains(got, "content") {
		t.Errorf("programs get %s", got)
	}
	now := e.until(v, wire.VolumeWaiting)
	if n := server.WrongPasswords(); now.Reason.Code != wire.CodeRemoteAuthFailed || n != 1 {
		t.Errorf("it waits for %+v, and the password was sent %d times", now.Reason, n)
	}
	if out, errOut, code := e.run(testssh.Password+"\n", "connections", "change", id, "--secret", "pass"); code != 0 {
		t.Fatalf("connections change: code %d, %s%s", code, out, errOut)
	}
	e.until(v, wire.VolumeOn)
	if got := sh(t, v, `cat "$M/a"`); got != "content" || server.WrongPasswords() != 1 {
		t.Errorf("after the right one: %s", got)
	}
}

// A connection stays as long as programs can have files of it open, and its folders go with it.
func TestVolumeOfADeletedConnection(t *testing.T) {
	t.Parallel()
	e, home := startAtHome(t)
	server := testssh.Start(t, testssh.Config{})
	server.WriteFile("/a", "content")
	id := e.addTrusted(server)
	v := e.mounted(id, "--name", "NAS")
	for _, args := range [][]string{{"connections", "rm", id}, {"connections", "rm", id, "--force"}} {
		_, errOut, code := e.run("", args...)
		if code != 1 {
			t.Errorf("%v: code %d", args, code)
		}
		wantTexts(t, "the command", errOut, "This computer shows it as a folder. Unmount that first:", "unmount NAS")
	}
	if got := sh(t, v, `cat "$M/a"`); got != "content" {
		t.Errorf("after the refusal: %s", got)
	}
	for _, args := range [][]string{{"unmount", "NAS"}, {"connections", "rm", id}} {
		if _, errOut, code := e.run("", args...); code != 0 {
			t.Errorf("%v: code %d, %s", args, code, errOut)
		}
	}
	if left := readTree(t, home); len(left) != 1 || len(e.volumes()) != 0 {
		t.Errorf("left are %v, %+v", left, e.volumes())
	}
}

// After an end in order nothing is mounted. The next engine brings back what is to be there at each start, also if its server does not
// answer, and after a crash everything that was there.
func TestVolumeAtStart(t *testing.T) {
	t.Parallel()
	e, _ := startAtHome(t)
	server := testssh.Start(t, testssh.Config{})
	server.Mkdir("/docs")
	server.WriteFile("/docs/a", "content")
	id := e.addTrusted(server)
	always := e.mounted(id, "--name", "always", "--at-start")
	if _, errOut, code := e.run("", "mount", id+":docs"); code != 0 {
		t.Fatal(errOut)
	}
	now := e.volumes()[slices.IndexFunc(e.volumes(), func(v wire.Volume) bool { return v.Path == "docs" })]
	if now.Name != "docs" || !strings.HasSuffix(now.Place, "/filebridge/docs") {
		t.Errorf("without a name it is %+v", now)
	}

	if code := e.stop(syscall.SIGTERM); code != 0 {
		t.Errorf("the engine ended with code %d", code)
	}
	wantClosed(t, always)
	wantClosed(t, now)
	server.Freeze()
	e.launch()
	// It is there at once, and nobody says that programs can read there before the server has answered.
	e.until(always, wire.VolumeWaiting)
	if !isMounted(t, always.Place) {
		t.Error("it is not mounted, because its server does not answer")
	}
	server.Unfreeze()
	e.until(always, wire.VolumeOn)
	if got := e.get(now); got.State != wire.VolumeOff || got.Reason != nil {
		t.Errorf("the other one: %+v", got)
	}
	wantClosed(t, now)
	if got := sh(t, always, `cat "$M/docs/a"`); got != "content" {
		t.Errorf("after the start: %s", got)
	}

	if _, errOut, code := e.run("", "mount", id+":docs"); code != 0 {
		t.Fatal(errOut)
	}
	e.stop(syscall.SIGKILL)
	if _, err := os.ReadDir(now.Place); !isError(err, syscall.ENOTCONN) {
		t.Errorf("after the crash: %v", err)
	}
	e.launch()
	for _, v := range []wire.Volume{always, now} {
		e.until(v, wire.VolumeOn)
	}
	if got := sh(t, now, `cat "$M/a"`); got != "content" {
		t.Errorf("after the crash: %s", got)
	}
}
