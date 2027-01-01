//go:build unix

package acceptance

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests let the usual programs save in a folder that shows a server. They follow docs/design/volumes.md, section 11.

// unsent returns what the server does not have yet, without what was deleted and what stays on this computer.
func (e *engine) unsent() (some []wire.Change) {
	e.t.Helper()
	var all []wire.Change
	if err := e.do(http.MethodGet, "/v1/changes", nil, &all); err != nil {
		e.t.Fatal(err)
	}
	for _, c := range all {
		if c.State != wire.ChangeDeleted && c.State != wire.ChangeKept {
			some = append(some, c)
		}
	}
	return some
}

// sent waits until nothing is on its way any more, and returns what needs somebody. A change that a program holds open is on its way.
func (e *engine) sent() (left []wire.Change) {
	e.t.Helper()
	for deadline := time.Now().Add(3 * time.Minute); ; time.Sleep(100 * time.Millisecond) {
		left = nil
		isOnItsWay := false
		for _, c := range e.unsent() {
			switch c.State {
			case wire.ChangeFailed, wire.ChangeIncomplete, wire.ChangeInterrupted:
				left = append(left, c)
			default:
				isOnItsWay = true
			}
		}
		if !isOnItsWay {
			return left
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("something is never sent: %+v", e.unsent())
		}
	}
}

// texts returns the files below a folder, and "" for each folder, without the trash of filebridge.
func texts(t *testing.T, root string) map[string]string {
	t.Helper()
	all := readFiles(t, root)
	for path := range all {
		for name := range strings.SplitSeq(strings.TrimSuffix(path, "/"), "/") {
			if queue.IsTrash(name) {
				delete(all, path)
			}
		}
	}
	return all
}

// gitInAFolder is how git works in the tests: as it does for people, but in a folder that can belong to somebody else.
const gitInAFolder = `GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=safe.directory GIT_CONFIG_VALUE_0='*'`

// programsThatSave are scripts for the folder $M, in which each one has a folder of its own. $S has files to copy. They say the same as in
// a folder on a disk, however often they run.
var programsThatSave = map[string]string{
	"shell": `cd "$M/$N" && echo one >f && (echo two; sh -c 'echo three'; echo four) >>f && { echo a; sh -c 'echo b'; echo c; } >g && : >empty && cat f g && ls`,
	"sed":   `cd "$M/$N" && cp "$S/letter" letter && sed -i s/Ada/Grace/ letter && cat letter && ls`,
	"flock": here(`cd "$M/$N" && flock lock echo locked && flock -s lock echo again && ls`, `cd "$M/$N" && python3 -c '
import fcntl
a, b = open("lock", "w"), open("lock")
for f, how in ((a, fcntl.LOCK_EX), (b, fcntl.LOCK_SH), (a, fcntl.LOCK_UN), (b, fcntl.LOCK_SH)):
    try: fcntl.flock(f, how | fcntl.LOCK_NB); print("locked")
    except OSError as e: print(e.strerror)' && ls`),
	"cp":    `cd "$M/$N" && cp -p "$S/letter" a && cp -rp "$S/tree" . 2>/dev/null; cp a b && stat -c '%s %Y' a tree/one && cat b tree/two/three && ls`,
	"tar":   `cd "$M/$N" && tar -C "$S" -cf - tree | tar --no-same-owner -xf - && find . | sort && stat -c '%Y' tree/one`,
	"rsync": `rsync -rt --delete "$S/tree/" "$M/$N/" && rsync -rt --inplace "$S/letter" "$M/$N/one" && cd "$M/$N" && cat one && find . | sort`,
	"dd": `cd "$M/$N" && dd if="$S/large" of=x bs=64k 2>/dev/null && echo changed | dd of=x bs=1 seek=70000 conv=notrunc 2>/dev/null &&
		python3 -c 'import os; os.truncate("x", 200000); os.truncate("x", 210000)' && sha256sum x && dd if="$S/large" of=y bs=1024k conv=fsync 2>/dev/null && sha256sum y`,
	"mv":     `cd "$M/$N" && mkdir -p d/e && echo 1 >d/e/1 && mv d c && echo 2 >>c/e/1 && mv c/e/1 c/2 && cat c/2 && rmdir c/e && rm -r c && ls`,
	"append": `cd "$M/$N" && rm -f log && for p in a b c; do (for i in $(seq 60); do echo $p $i >>log; done) & done; wait; sort -o log log && cat log`,
	"vim": `cd "$M/$N" && cp "$S/letter" letter && for how in "nobackup nowritebackup" "nobackup writebackup backupcopy=auto" "backup backupcopy=no" "backup backupcopy=yes"; do
		HOME="$H" vim -u NONE -N -n -es -c "set $how" -c '$s/$/ and more/' -c wq letter || echo "vim ends with $?"; cat letter; done; ls`,
	// The server gets the file while somebody has it in his editor. If that finds another time then, it asks whether to go on, and without a person it saves nothing
	// and ends with 0.
	"vim, some seconds later": `cd "$M/$N" && for i in 1 4 7; do (sleep 0.$i; cp "$S/letter" letter$i
		HOME="$H" vim -u NONE -N -n -es -c 'sleep 2700m' -c '$s/$/ and more/' -c wq letter$i || echo "vim ends with $?") & done; wait; cat letter?; ls`,
	"git": `cd "$M/$N" && rm -rf .git f && export HOME="$H" ` + gitInAFolder + ` &&
		git init -q . 2>&1 && for i in 1 2 3; do echo $i >>f && git add f && git -c user.name=ada -c user.email=ada@example.org commit -qm "number $i" || exit; done 2>&1 &&
		git gc -q 2>&1; git log --format=%s && git status --short && git fsck 2>&1 && git show HEAD~1:f && rm -rf .git`,
	"python": `cd "$M/$N" && python3 -c '
import mmap, os
open("a", "w").write("first"); open("a", "w").write("second")
with open("a.tmp", "w") as f:
    f.write("third"); f.flush(); os.fsync(f.fileno())
os.replace("a.tmp", "a")
with open("a", "r+") as f:
    f.seek(2); f.write("X"); f.seek(0); print(f.read())
with open("m", "wb") as f: f.write(b"." * 10000)
with open("m", "r+b") as f:
    with mmap.mmap(f.fileno(), 0) as m: m[5000:5005] = b"mmmmm"
print(open("m", "rb").read()[4998:5007], os.path.getsize("m"), sorted(os.listdir(".")))'`,
	"sqlite": `cd "$M/$N" && rm -f db db-journal && python3 -c '
import sqlite3
c = sqlite3.connect("db"); c.execute("create table t (a)")
for i in range(15): c.execute("insert into t values (?)", (i,)); c.commit()
print(c.execute("select count(*), sum(a) from t").fetchone(), c.execute("pragma integrity_check").fetchone()); c.close()' && rm db && ls`,
}

// Programs that know nothing of filebridge save in the folder of a server as on a disk: they say the same, they find the same afterwards,
// and the server gets the same. That holds for new files, right after a save, and when the server has the files already.
func TestVolumeWithProgramsThatSave(t *testing.T) {
	t.Parallel()
	t.Run("SFTP", func(t *testing.T) {
		t.Parallel()
		programsSave(t, onServer)
	})
	t.Run("an encrypted folder", func(t *testing.T) {
		t.Parallel()
		programsSave(t, inEncryptedFolder)
	})
	t.Run("an encrypted folder with readable names", func(t *testing.T) {
		t.Parallel()
		programsSave(t, inReadableFolder)
	})
	t.Run("a vault of Cryptomator", func(t *testing.T) {
		t.Parallel()
		programsSave(t, inVault)
	})
	t.Run("SFTP with OpenSSH", func(t *testing.T) {
		t.Parallel()
		program := openSSH()
		if program == "" {
			t.Skip("the program of OpenSSH for files is not installed")
		}
		programsSave(t, func(e *engine, dir string) string {
			return e.addTrustedWith(startDiskServer(t, dir, program).options())
		})
	})
}

// onServer starts a server for a folder of the disk, and returns the connection to it.
func onServer(e *engine, dir string) string {
	e.t.Helper()
	return e.addTrusted(testssh.Start(e.t, testssh.Config{Dir: dir}))
}

// inEncryptedFolder does the same for an encrypted folder there, and lets the test read it.
func inEncryptedFolder(e *engine, dir string) string {
	e.t.Helper()
	p := &place{engine: e, root: dir, connection: onServer(e, dir), remote: true}
	return p.newVault("").connection
}

// inReadableFolder does the same for one in which the server sees the names. A file and a folder of one name are two things there.
func inReadableFolder(e *engine, dir string) string {
	e.t.Helper()
	p := &place{engine: e, root: dir, connection: onServer(e, dir), remote: true}
	return p.newVaultWith("", readableNames).connection
}

// withEach runs a test with a server and with encrypted folders there.
func withEach(t *testing.T, test func(t *testing.T, connect func(e *engine, dir string) string)) {
	t.Helper()
	t.Parallel()
	for name, connect := range map[string]func(e *engine, dir string) string{"SFTP": onServer, "an encrypted folder": inEncryptedFolder, "with readable names": inReadableFolder} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test(t, connect)
		})
	}
}

// programsSave runs all of them. connect returns the connection for a folder of the disk.
func programsSave(t *testing.T, connect func(e *engine, dir string) string) {
	e, home := startAtHome(t)
	dir, disk, source := t.TempDir(), t.TempDir(), t.TempDir()
	made := time.Date(2021, 2, 3, 4, 5, 6, 0, time.UTC)
	for path, text := range map[string]string{"letter": "Dear Ada\n", "tree/one": "1\n", "tree/two/three": "3\n", "large": strings.Repeat("0123456789", 30_000)} {
		full := filepath.Join(source, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(full, made, made); err != nil {
			t.Fatal(err)
		}
	}
	v := e.mounted(connect(e, dir), "--name", "NAS", "--write")
	if v.ReadOnly {
		t.Fatalf("mounted as %+v", v)
	}
	run := func(name string, folder string) string {
		c := v
		c.Place = folder
		return sh(t, c, `export N="$1" S="$2" H="$3"; mkdir -p "$M/$N"; `+programsThatSave[name], name, source, home)
	}
	for round, when := range []string{"new files", "right after that", "when the server has them"} {
		if round == 2 {
			if left := e.sent(); len(left) > 0 {
				t.Fatalf("not sent: %+v", left)
			}
			compareTrees(t, "the server", texts(t, dir), texts(t, disk))
		}
		var all sync.WaitGroup
		turns := make(chan struct{}, here(len(programsThatSave), 4)) // a Mac of the CI has three processors. With all at once, vim has heard an error there (seen once)
		for name := range programsThatSave {
			if program, _, _ := strings.Cut(name, ","); program == "vim" {
				if _, err := exec.LookPath(program); err != nil {
					continue
				}
			}
			all.Go(func() {
				turns <- struct{}{}
				defer func() { <-turns }()
				if got, want := run(name, v.Place), run(name, disk); got != want {
					t.Errorf("%s, %s:\n%s\nand on a disk:\n%s", name, when, got, want)
				}
			})
		}
		all.Wait()
		compareTrees(t, "the folder, "+when, texts(t, v.Place), texts(t, disk))
	}
	if left := e.sent(); len(left) > 0 {
		t.Errorf("not sent: %+v", left)
	}
	compareTrees(t, "the server at the end", texts(t, dir), texts(t, disk))
	compareTrees(t, "the folder at the end", texts(t, v.Place), texts(t, disk))
	at := filepath.Join(dir, "tar", "tree", "one")
	if isVault(dir) {
		at = inVaultAt(t, dir, "tar/tree/one")
	}
	if info, err := plain.Stat(at); err != nil || !info.ModTime().Equal(made) {
		t.Errorf("the server has not the time of a file: %v, %v", info, err)
	}
	out, errOut, code := e.run("", "unsent")
	if code != 0 || strings.Contains(out, "queued") {
		t.Errorf("the list at the end: %d, %s%s", code, out, errOut)
	}
}

// saver saves files with random sizes again and again, by itself or with another program. After each save that has succeeded, it writes name
// and content into a file outside of the volume. It ends with the first error, and says so if nobody has told the engine to end yet.
const saver = `
import os, random, shutil, subprocess, sys, time
folder, log, me = sys.argv[1:4]
# As a shell that stands in it. By its whole path, a program with all rights finds the empty folder below, as soon as the volume has gone. That
# can be so already, if this computer is slow, and then it would save there for ever.
os.chdir(folder)
if not os.path.ismount("."): sys.exit(1)
done = open(log, "a")
source = log + ".source"
programs = { # $1 is a file with the text, $2 the new file
    "cp": 'cp -p "$1" "$2"',
    "mv": 'mv "$1" "$2"',
    "rsync": 'rsync -tI "$1" "$2"',
    "dd": 'dd if="$1" of="$2" bs=4k conv=fsync',
    "tar": 'tar -C "$(dirname "$1")" -cf - ' + ('-s "|.*|$2|"' if sys.platform == "darwin" else '--transform "s|.*|$2|"') + ' "$(basename "$1")" | tar --no-same-owner -xf -',
    "child": '{ cat "$1" && sh -c "printf %s end"; } >"$2"',
}
changes = { # of the last file, $1
    "sed": """sed -i 's/end$/by sed end/' "$1" """,
    "vim": """vim -u NONE -N -n -es -c 'set nofixeol' -c '$s/end$/by vim end/' -c wq "$1" """,
}
# When vim starts, it goes to its folder once more by the whole path. If the volume has gone just then, it saves in the empty folder below with all rights,
# and the next engine leaves that alone. Everybody else gets "Permission denied" there.
if not shutil.which("vim") or os.geteuid() == 0: del changes["vim"]
if sys.platform == "darwin": # there a program hears at its close what has not worked
    del changes["sed"] # that of macOS does not look whether its rename has worked
    programs["child"] = """python3 -c 'import os, subprocess, sys
f = open(sys.argv[2], "wb", 0); f.write(open(sys.argv[1], "rb").read())
subprocess.run(["printf", "%s", "end"], stdout=f, check=True); os.fsync(f.fileno()); f.close()' "$1" "$2" """ # a shell does not look at its close

def run(script, *files):
    said = subprocess.run(["sh", "-c", script, "sh", *files], check=True, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, text=True, errors="replace").stderr
    return "" if script == programs["dd"] else " ".join(said.split()) # that one always has something to say

i = 0
while True:
    i += 1
    name = "%s-%d.txt" % (me, i)
    text = ("%s %d " % (me, i)) * random.choice([1, 100, 3000]) + "end"
    how = random.choice(["new", "rename", "again", "over", "append", "log", *programs, *changes])
    if i == 1: how = "new"
    began, said = time.time(), ""
    try:
        if how == "log": # all of them add to one file
            line = "%s %d" % (me, i)
            if sys.platform == "darwin": # whose sync takes no name
                with open("log", "a") as f: f.write(line + "\n")
            else: run('echo "$1" >>log && sync log', line) # a shell does not say that a close has failed, and sync only works if the engine is still there
            done.write("log\n" + line + "\n"); done.flush()
            continue
        if how in ("over", "append") or how in changes:
            name = last
        if how in programs:
            with open(source, "w") as f: f.write(text)
            said = run(programs[how], source, name)
            if how == "child": text += "end"
        elif how in changes:
            text = whole[:-3] + "by %s end" % how
            said = run(changes[how], name)
        elif how == "append":
            more, text = text, whole + text
            with open(name, "a") as f: f.write(more)
        elif how == "rename":
            with open(name + ".tmp", "w") as f: f.write(text)
            os.rename(name + ".tmp", name)
        elif how == "again":
            with open(name, "w") as f: f.write("first end")
            with open(name, "w") as f: f.write(text)
        else:
            with open(name, "w") as f: f.write(text)
    except (OSError, subprocess.CalledProcessError) as error:
        if os.path.exists(os.path.join(os.path.dirname(log), "ending")):
            done.write("perhaps by %s %f %f: %s\n%s\n" % (how, began, time.time(), name, text)); done.flush() # the engine can have done it, and had no time to answer
            sys.exit(0)
        done.write("failed\n%s: %s\n" % (how, error)); done.flush()
        sys.exit(1)
    last, whole = name, text
    if said: # it has heard of an error, and has ended as if all was well
        how += "!"
        done.write("said\n%s of %s: %s\n" % (how, name, said))
    done.write("by %s %f %f: %s\n%s\n" % (how, began, time.time(), name, text)); done.flush()
    time.sleep(random.random() * 0.05)
`

// The engine is killed again and again while programs save, or ends in good order, as at a logout. Whatever a program has seen succeed is at
// the server, whole, or it is in the list with all of its content.
func TestVolumeOfAnEngineKilledWhileProgramsSave(t *testing.T) {
	withEach(t, func(t *testing.T, connect func(e *engine, dir string) string) {
		endsWhileProgramsSave(t, connect, 8, syscall.SIGKILL, syscall.SIGTERM)
	})
}

// The same on a Mac with an engine that only stands still for a while. Elsewhere programs wait until it goes on.
func TestVolumeOfAnEngineStoppedWhileProgramsSave(t *testing.T) {
	if !isMac {
		t.Skip("nobody takes over here")
	}
	aloneOnAMac(t)
	endsWhileProgramsSave(t, onServer, 4, syscall.SIGSTOP)
}

// endsWhileProgramsSave does one of these after the other to an engine, so many times.
func endsWhileProgramsSave(t *testing.T, connect func(e *engine, dir string) string, rounds int, ways ...syscall.Signal) {
	e, home := startAtHome(t)
	dir := t.TempDir()
	v := e.mounted(connect(e, dir), "--name", "NAS", "--write", "--at-start") // or it only comes back after a crash
	saved, perhaps := map[string]string{}, map[string]string{}                // perhaps has the last step of a program, which has ended with an error
	by := map[string]string{}                                                 // with which program each file was saved, and when
	failed := map[string]string{}                                             // the same for perhaps
	overlooks := map[string]bool{}                                            // the files of a program that overlooks an error
	var added []string                                                        // the lines of the log
	for round := range rounds {
		var programs []*exec.Cmd
		var logs []string
		for i := range 3 {
			me := fmt.Sprintf("%c%d", 'a'+round, i)
			c := exec.Command("python3", "-c", saver, v.Place, filepath.Join(home, me), me)
			testssh.EndWithTests(c)
			if err := c.Start(); err != nil {
				t.Fatal(err)
			}
			programs, logs = append(programs, c), append(logs, filepath.Join(home, me))
		}
		time.Sleep(time.Duration(300+rand.IntN(4000)) * time.Millisecond)
		ending := filepath.Join(home, "ending")
		write(t, ending, nil)
		how := ways[round%len(ways)]
		e.process.Process.Signal(how)
		end := time.Now()
		goes := make(chan time.Time, 1)
		go func() {
			for isMac && isMounted(t, v.Place) {
				time.Sleep(20 * time.Millisecond)
			}
			goes <- time.Now()
		}()
		if how != syscall.SIGSTOP {
			select {
			case <-e.done:
			case <-time.After(time.Minute):
				t.Fatalf("the engine does not end after %v", how)
			}
		}
		for _, c := range programs {
			wantEnd(t, c, "a program that saves", 2*time.Minute)
		}
		if how == syscall.SIGSTOP && rand.IntN(2) == 0 { // the folder can still be there
			e.process.Process.Signal(syscall.SIGCONT)
		}
		gone := <-goes
		if err := os.Remove(ending); err != nil {
			t.Fatal(err)
		}
		for _, log := range logs {
			if _, err := os.Stat(log); errors.Is(err, os.ErrNotExist) {
				continue // the engine has ended before this program has begun
			}
			lines := strings.Split(readFile(t, log), "\n")
			for i := 0; i+1 < len(lines); i += 2 {
				switch name, text := lines[i], lines[i+1]; name {
				case "log":
					added = append(added, text)
				case "said":
					t.Logf("a program has ended well, and said: %s", text)
				case "failed":
					t.Errorf("a program could not save, although the engine was there: %s", text)
				default:
					name, isUnclear := strings.CutPrefix(name, "perhaps ")
					who, name, _ := strings.Cut(name, ": ")
					var with string
					var from, to float64
					if _, err := fmt.Sscanf(who, "by %s %f %f", &with, &from, &to); err != nil {
						t.Fatalf("%q: %v", who, err)
					}
					since := func(at float64) time.Duration {
						return time.UnixMilli(int64(at * 1000)).Sub(end).Round(time.Millisecond)
					}
					when := fmt.Sprintf("by %s in round %d from %s to %s after the end of the engine, and the folder had gone after %s",
						with, round, since(from), since(to), gone.Sub(end).Round(time.Millisecond))
					if isUnclear {
						perhaps[name], failed[name] = text, when
					} else {
						saved[name], by[name], overlooks[name] = text, when, isMac && since(to) > 0 && (with == "vim" || strings.HasSuffix(with, "!"))
					}
				}
			}
		}
		if how == syscall.SIGSTOP {
			e.process.Process.Signal(syscall.SIGCONT)
			e.until(v, wire.VolumeOff)
			if err := e.do(http.MethodPost, "/v1/volumes/"+v.ID+"/mount", nil, nil); err != nil {
				t.Fatal(err)
			}
		} else {
			e.launch()
		}
		e.until(v, wire.VolumeOn)
	}
	listed := map[string][]string{}
	copies := t.TempDir()
	for _, c := range e.sent() {
		if c.State != wire.ChangeInterrupted {
			t.Errorf("a change is %s: %+v", c.State, c.Reason)
		}
		folder := filepath.Join(copies, c.ID)
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, errOut, code := e.run("", "unsent", "save", c.ID, folder); code != 0 {
			t.Errorf("a copy of %s: %s", c.Path, errOut)
		}
		for _, text := range readFiles(t, folder) {
			listed[c.Path] = append(listed[c.Path], text)
		}
	}
	atServer := texts(t, dir)
	lost, newer, overlooked := 0, 0, 0
	for name, text := range saved {
		isThere := atServer[name] == text
		// On a Mac the list can have all of that step: the client had sent it, and vim had put its copy of the version before away.
		if last, isUnclear := perhaps[name]; isUnclear && !isThere && (atServer[name] == last || isMac && slices.Contains(listed[name], last)) {
			isThere = true
			newer++
		}
		for _, other := range listed[name] {
			// Whoever adds something right after a save goes on with that version if nobody has seen yet that it was closed. So the list has it with more behind it.
			isThere = isThere || other == text || strings.HasPrefix(other, text) && strings.HasPrefix(failed[name], "by append")
		}
		// While vim saves a file, it can keep the version before under this name, and it heard of an error then.
		if !isThere && strings.HasPrefix(failed[name], "by vim") && slices.Contains(append(listed[name+"~"], atServer[name+"~"]), text) {
			isThere = true
			t.Logf("%s, saved %s, has another name, because it was saved anew %s", name, by[name], failed[name])
		}
		// vim of macOS asks for a full sync, and if that is an error, once more in another way. The client tells an error once, so then all is well for vim. See
		// TestMacErrorIsToldOnce in internal/volume/nfsfront. mv from another disk hears it when it sets the time, says so, and goes on (read: fastcopy).
		if !isThere && overlooks[name] {
			overlooked++
			t.Logf("%s with %d bytes, saved %s, is not there, and the program has overlooked that", name, len(text), by[name])
		} else if !isThere {
			if lost++; lost <= 5 {
				t.Errorf("%s with %d bytes, saved %s, is lost; the server has %d bytes, and the list %d versions", name, len(text), by[name], len(atServer[name]), len(listed[name]))
				if failed[name] != "" {
					t.Logf("%s was saved anew %s, with an error", name, failed[name])
				}
				for other, now := range atServer {
					if now == text || strings.HasPrefix(other, name) {
						t.Logf("the server has %s with %d bytes, the same: %t", other, len(now), now == text)
					}
				}
				for other, versions := range listed {
					for _, now := range versions {
						if now == text || strings.HasPrefix(other, name) {
							t.Logf("the list has %s with %d bytes, the same: %t", other, len(now), now == text)
						}
					}
				}
			}
		}
	}
	for name, text := range atServer {
		if strings.HasSuffix(name, ".txt") && text != "" && !strings.HasSuffix(text, "end") {
			t.Errorf("the server has a part of %s, with %d bytes", name, len(text))
		}
		if strings.Contains(name, "conflict") {
			t.Errorf("a conflict with nobody: %s", name)
		}
	}
	logs := append(listed["log"], atServer["log"])
	for _, line := range added {
		if !slices.ContainsFunc(logs, func(log string) bool { return strings.Contains("\n"+log, "\n"+line+"\n") }) {
			t.Errorf("the line %q of the log is lost", line)
		}
	}
	t.Logf("%d saves, %d of them lost, %d overlooked, %d replaced by a step that had no answer, %d lines of a log, %d files in the list",
		len(saved), lost, overlooked, newer, len(added), len(listed))
}

// likeADisk does the same random things in a folder of a volume and in one of a disk, and compares after each of them what a program sees.
const likeADisk = `
import errno, os, random, sys, time
volume, disk, seed, steps = sys.argv[1], sys.argv[2], int(sys.argv[3]), int(sys.argv[4])
rnd = random.Random(seed)
names = ["a", "b", "c", "d/a", "d/b", "e/a", "e/f/a"]
folders = ["d", "e", "e/f", "g"]
log, open_files = [], []

def both(what, do):
    """do gets the path of the folder and says what a program has seen, or which error it had."""
    got = []
    for root in (volume, disk):
        try: got.append(do(root))
        except OSError as e: got.append(errno.errorcode[e.errno])
    log.append("%s: %r" % (what, got[0] if len(repr(got[0])) < 80 else "..."))
    if got[0] != got[1]:
        print("seed %d, %s: %.200r, and on a disk %.200r" % (seed, what, got[0], got[1]))
        print("\\n".join(log[-25:]))
        sys.exit(1)
    return got[1]

def write(path, mode, data, at=None):
    def do(root):
        with open(os.path.join(root, path), mode) as f:
            if at is not None: f.seek(at)
            f.write(data)
    return do

def read(path):
    def do(root):
        with open(os.path.join(root, path), "rb") as f: return f.read()
    return do

def replace(old, new):
    # What is written into a file that has lost its name to another one is kept in a volume, under another name.
    for entry in [entry for entry in open_files if entry[0] == new]:
        open_files.remove(entry)
        for f in entry[1]: f.close()
    return lambda root: os.rename(os.path.join(root, old), os.path.join(root, new))

def look(root):
    all = []
    for folder, below, files in sorted(os.walk(root)):
        all.append((os.path.relpath(folder, root), sorted(below), sorted((f, os.stat(os.path.join(folder, f)).st_size, time_of(os.path.join(folder, f))) for f in files)))
    return all

def time_of(path):
    at = int(os.stat(path).st_mtime)
    return at if at < 1600000000 else "now" # nobody has set it

for step in range(steps):
    path, other, folder = rnd.choice(names), rnd.choice(names), rnd.choice(folders)
    data = bytes([97 + step % 26]) * rnd.choice([1, 10, 5000, 200000])
    what = rnd.randrange(20)
    if what < 3: both("write " + path, write(path, "wb", data))
    elif what == 3: both("append " + path, write(path, "ab", data))
    elif what == 4: both("write into " + path, write(path, "r+b", data, rnd.choice([0, 3, 6000])))
    elif what == 5:
        size = rnd.choice([0, 2, 7000])
        both("cut %s to %d" % (path, size), lambda root: os.truncate(os.path.join(root, path), size))
    elif what == 6 and path != other:
        if both("rename %s to %s" % (path, other), replace(path, other)) is None:
            open_files = [(other if name == path else name, files) for name, files in open_files]
    elif what == 7: both("remove " + path, lambda root: os.unlink(os.path.join(root, path)))
    elif what == 8: both("mkdir " + folder, lambda root: os.mkdir(os.path.join(root, folder)))
    elif what == 9: both("rmdir " + folder, lambda root: os.rmdir(os.path.join(root, folder)))
    elif what == 10:
        target = rnd.choice(folders)
        if target != folder and not target.startswith(folder + "/"):
            both("rename folder %s to %s" % (folder, target), lambda root: os.rmdir(os.path.join(root, target)) if os.path.isdir(os.path.join(root, target)) and not os.listdir(os.path.join(root, target)) else None)
            isThere = os.path.exists(os.path.join(disk, folder)) and not os.path.exists(os.path.join(disk, target))
            both("rename folder %s to %s" % (folder, target), lambda root: os.rename(os.path.join(root, folder), os.path.join(root, target)) if isThere else None)
            if isThere: open_files = [(target + name[len(folder):] if name.startswith(folder + "/") else name, files) for name, files in open_files]
    elif what == 16: # the server can have it by now or not
        at = 1500000000 + step
        both("a time for " + path, lambda root: os.utime(os.path.join(root, path), (at, at)))
    elif what in (17, 18): # as rsync -t, with a large file or a small one
        at, other, rest = 1500000000 + step, os.path.join(os.path.dirname(path), ".new"), rnd.choice([0] * 5 + [2.5])
        if both("write %s for %s" % (other, path), write(other, "wb", data)) is None:
            time.sleep(rest)
            both("a time for " + other, lambda root: os.utime(os.path.join(root, other), (at, at)))
            if rnd.randrange(6) == 0: time.sleep(2.5)
            if both("rename %s to %s" % (other, path), replace(other, path)): both("remove " + other, lambda root: os.unlink(os.path.join(root, other)))
    elif what == 19 and path != other: # as cp -p
        at = 1500000000 + step
        def copy(root):
            with open(os.path.join(root, path), "rb") as a, open(os.path.join(root, other), "wb") as b: b.write(a.read())
            os.utime(os.path.join(root, other), (at, at))
        both("copy %s to %s" % (path, other), copy)
    elif what == 11:
        at = 1500000000 + step
        def set(root):
            with open(os.path.join(root, path), "wb") as f:
                f.write(data); f.flush(); os.utime(f.fileno(), (at, at))
            return int(os.stat(os.path.join(root, path)).st_mtime)
        both("write %s with a time" % path, set)
    elif what == 12:
        try: files = [open(os.path.join(root, path), "r+b", buffering=0) for root in (volume, disk)]
        except OSError: continue
        open_files.append((path, files))
    elif open_files:
        path, files = open_files[rnd.randrange(len(open_files))]
        how = rnd.randrange(5)
        by = {volume: files[0], disk: files[1]}
        if how == 0: both("write into the open " + path, lambda root: by[root].write(data))
        elif how == 1: both("read the open " + path, lambda root: (by[root].seek(0), by[root].read()))
        elif how == 2: both("size of the open " + path, lambda root: (os.fstat(by[root].fileno()).st_size, by[root].seek(0, 2)))
        elif how == 3: # without a time in between, the kernel knows by itself where the end is
            def add(root):
                f = by[root]
                f.seek(0, 2); f.write(data); os.utime(f.fileno(), (1500000000 + step, 1500000000 + step)); f.seek(0, 2); f.write(b"end")
                return os.fstat(f.fileno()).st_size
            both("add to the open " + path, add)
        else:
            open_files.remove((path, files))
            both("close " + path, lambda root: by[root].close())
    both("read " + path, read(path))
    if step % 5 == 0: both("everything", look)
    if rnd.randrange(12) == 0: time.sleep(rnd.random() * 3)
for path, files in open_files:
    for f in files: f.close()
both("everything at the end", look)
`

// A program does random things in a folder of a server and in one on a disk, and sees the same each time. The server has the same at the
// end. Meanwhile the queue sends what it can, so each thing also meets files that are at the server, or on their way.
func TestVolumeIsLikeADisk(t *testing.T) {
	withEach(t, isLikeADisk)
}

func isLikeADisk(t *testing.T, connect func(e *engine, dir string) string) {
	e, _ := startAtHome(t)
	dir, disk := t.TempDir(), t.TempDir()
	v := e.mounted(connect(e, dir), "--name", "NAS", "--write")
	first, programs := 1, 6
	if text := os.Getenv("FILEBRIDGE_MODEL_FIRST"); text != "" {
		fmt.Sscan(text, &first)
	}
	if text := os.Getenv("FILEBRIDGE_MODEL_RUNS"); text != "" {
		fmt.Sscan(text, &programs)
	}
	for group := first; group < first+programs; group += 6 {
		var all sync.WaitGroup
		for seed := group; seed < min(group+6, first+programs); seed++ {
			all.Go(func() {
				got := sh(t, v, `mkdir "$M/$1" "$2/$1" && exec python3 -c "$3" "$M/$1" "$2/$1" "$1" 150`, fmt.Sprint(seed), disk, likeADisk)
				if got != "" {
					t.Error(got)
				}
			})
		}
		all.Wait()
	}
	if left := e.sent(); len(left) > 0 {
		t.Errorf("not sent: %+v", left)
	}
	compareTrees(t, "the server at the end", texts(t, dir), texts(t, disk))
	compareTrees(t, "the folder at the end", texts(t, v.Place), texts(t, disk))
}

// What a killed program has written is in the list with its real size, because people decide by that whether they delete it for good. And
// it can be sent.
func TestVolumeWithAKilledProgram(t *testing.T) {
	if !isMac { // where other tests kill their engines beside this one, and then nobody can see for some seconds who has a file open
		t.Parallel()
	}
	e, _ := startAtHome(t)
	dir := t.TempDir()
	v := e.mounted(e.addTrustedWith(testssh.Start(t, testssh.Config{Dir: dir}).Options()), "--name", "NAS", "--write")
	before := time.Now().Add(-time.Second)
	sh(t, v, `python3 -c '
import os, signal, sys, time
f = os.open(sys.argv[1], os.O_WRONLY | os.O_CREAT)
os.write(f, b"x" * 5000)
if sys.platform == "darwin": time.sleep(1) # until the engine has seen that this program has the file open
os.kill(os.getpid(), signal.SIGKILL)' "$M/text"; :`)
	left := e.sent()
	if len(left) != 1 || left[0].State != wire.ChangeInterrupted || left[0].Size != 5000 || left[0].Since.Before(before) {
		t.Fatalf("after kill -9, the list has %+v", left)
	}
	if out, _, _ := e.run("", "unsent"); !strings.Contains(out, "5.00 kB") || strings.Contains(out, "volume") {
		t.Errorf("people read %s", out)
	}
	if got := texts(t, dir); len(got) != 0 {
		t.Errorf("the server has a part of a file: %d files", len(got))
	}
	if out, errOut, code := e.run("", "unsent", "retry", left[0].ID); code != 0 {
		t.Fatalf("retry: code %d, %s%s", code, out, errOut)
	}
	if left := e.sent(); len(left) > 0 {
		t.Errorf("not sent: %+v", left[0])
	}
	if got := texts(t, dir)["text"]; len(got) != 5000 {
		t.Errorf("the server has %d bytes", len(got))
	}
}

// After a power failure, the server has the names and the times of some files, and only a part of what was in them. Programs save there again as if
// the files were whole, also in an encrypted folder, where nobody can say any more how long they were. Nobody else has changed them, so nothing is a
// conflict.
func TestVolumeWithDamagedFiles(t *testing.T) {
	withEach(t, func(t *testing.T, connect func(e *engine, dir string) string) {
		e, _ := startAtHome(t)
		dir := t.TempDir()
		v := e.mounted(connect(e, dir), "--name", "NAS", "--write")
		sh(t, v, `cd "$M" && for name in a b c d; do seq 100 >$name; done`)
		if left := e.sent(); len(left) > 0 {
			t.Fatalf("not sent: %+v", left)
		}
		for name, content := range stored(t, dir) {
			if file := filepath.Join(dir, name); len(content) > 40 {
				old := time.Now().Add(-time.Hour)
				if err := errors.Join(os.Truncate(file, 40), os.Chtimes(file, old, old)); err != nil {
					t.Fatal(err)
				}
			}
		}
		var shown int64
		for _, name := range []string{"a", "b", "c", "d"} {
			for deadline := time.Now().Add(time.Minute); ; time.Sleep(100 * time.Millisecond) {
				info, err := os.Stat(filepath.Join(v.Place, name))
				if err != nil {
					t.Fatal(err)
				}
				if shown = info.Size(); shown <= 40 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("%s still has %d bytes in the folder", name, shown)
				}
			}
		}
		if shown == 0 { // it is encrypted, so nobody can read what is left
			if got := sh(t, v, `cd "$M" && (echo more >>d) 2>&1; cat d 2>&1`); strings.Count(got, "Input/output error") != 2 {
				t.Errorf("a program that adds something to a damaged file hears %s", got)
			}
		}
		if got := sh(t, v, `cd "$M" && echo one >a && echo two >b.new && cp b.new b && rm b.new && for i in 1 2; do echo $i >c.new && mv c.new c || exit; done && rm d && ls | grep -v conflict`); got != "a\nb\nc\n" { // see below
			t.Errorf("the programs say %s", got)
		}
		if left := e.sent(); len(left) > 0 {
			t.Errorf("not sent: %+v", left)
		}
		want := map[string]string{"a": "one\n", "b": "two\n", "c": "2\n"}
		if isMac { // all programs count as one, and that has seen the files as they were, so what is there now is from somebody else
			for name, text := range want { // the first one who reads another version can hear that the file is stale
				for end := time.Now().Add(2 * time.Minute); ; time.Sleep(time.Second) { // on a slow Mac, the last list can count for a while
					got := sh(t, v, `cd "$M" && for i in 1 2; do cat "$1" "$1 (conflict "* 2>&1; done`, name)
					if strings.HasSuffix(got, text) {
						break
					}
					if time.Now().After(end) {
						t.Errorf("%s has %q, and the server has %q", name, got, stored(t, dir))
						break
					}
				}
			}
			return
		}
		if got := sh(t, v, `cd "$M" && ls && cat *`); got != "a\nb\nc\none\ntwo\n2\n" {
			t.Errorf("in the folder are %s", got)
		}
		for name, want := range want { // the old ones in the trash do not open
			if got := readFile(t, filepath.Join(dir, name)); got != want {
				t.Errorf("at the server, %s has %q", name, got)
			}
		}
	})
}

// What a program saves while somebody else changes the same file, what it deletes, and what it saves while the server is away: all of it is
// at the server in the end, or in its trash.
func TestVolumeWithSomebodyElseAndAnOutage(t *testing.T) {
	t.Parallel()
	e, _ := startAtHome(t)
	dir := t.TempDir()
	server := testssh.Start(t, testssh.Config{Dir: dir})
	c := newCable(t, server)
	options := server.Options()
	options["host"], options["port"], _ = net.SplitHostPort(c.Addr().String())
	atServer := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	atServer("letter.txt", "Dear Ada\n")
	atServer("old.txt", "old\n")
	atServer("diary.txt", "Monday\n")
	id := e.addTrustedWith(options)
	v := e.mounted(id, "--name", "NAS", "--write")

	// An editor has the letter open while somebody else saves it.
	const editor = `python3 -c '
import sys
path = sys.argv[1]
text = open(path).read()
print("open", flush=True); sys.stdin.readline()
open(path, "w").write(text + "from here\n")' "$M/letter.txt"`
	edits := programAt(v, editor)
	in, err := edits.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := edits.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var problem strings.Builder
	edits.Stderr = &problem
	if err := edits.Start(); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(out).ReadString('\n'); line != "open\n" {
		wantEnd(t, edits, "the editor", time.Minute)
		t.Fatalf("the editor says %q: %v, %s", line, err, problem.String())
	}
	atServer("letter.txt", "Dear Grace, from there\n")
	io.WriteString(in, "\n")
	wantEnd(t, edits, "the editor", time.Minute)
	if left := e.sent(); len(left) > 0 {
		t.Fatalf("not sent: %+v", left)
	}
	all := texts(t, dir)
	conflict := ""
	for name, text := range all {
		if strings.HasPrefix(name, "letter (conflict ") && strings.HasSuffix(name, ").txt") && text == "Dear Ada\nfrom here\n" {
			conflict = name
		}
	}
	if conflict == "" || all["letter.txt"] != "Dear Grace, from there\n" || len(all) != 4 {
		t.Fatalf("after a conflict, the server has %q", all)
	}
	transfer := func() wire.Transfer {
		t.Helper()
		var some []wire.Transfer
		if err := e.do(http.MethodGet, "/v1/transfers", nil, &some); err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(some, func(t wire.Transfer) bool { return t.Volume != nil })
		if i < 0 {
			t.Fatalf("no transfer is about the volume: %+v", some)
		}
		return some[i]
	}
	if now := transfer(); now.Volume.Conflicts != 1 || now.Volume.Sent != 1 || now.Volume.Name != "NAS" || !strings.Contains(strings.Join(now.Warnings, "\n"), conflict) {
		t.Errorf("the transfer is %+v %+v", now, now.Volume)
	}
	if out, _, _ := e.run("", "transfers"); !strings.Contains(out, "1 under a new name") {
		t.Errorf("the list does not say that a file has another name: %s", out)
	}

	// What a program has deleted comes back.
	if got := sh(t, v, `rm "$M/old.txt" && ls "$M"`); strings.Contains(got, "old.txt") {
		t.Errorf("after rm: %s", got)
	}
	if _, isThere := texts(t, dir)["old.txt"]; isThere {
		t.Error("the server still has what was deleted")
	}
	if out, errOut, code := e.run("", "transfers", "restore", transfer().ID); code != 0 {
		t.Errorf("a restore: code %d, %s%s", code, out, errOut)
	}
	if texts(t, dir)["old.txt"] != "old\n" {
		t.Error("what was deleted has not come back")
	}

	// The cable is out. A program goes on with what it has open, and its save waits, also without the folder and in the next engine.
	// Another program does it, because the server is in this process: a sync that waits for that can hold up all of a Go program (tried on a Mac). There nobody
	// hears that a program has opened a file, so what is in it is fetched with the first write.
	writes := programAt(v, `python3 -c '
import os, sys
f = os.open(sys.argv[1], os.O_WRONLY | os.O_APPEND)
if sys.platform == "darwin": os.write(f, b"Tue"); os.fsync(f)
print("open", flush=True); sys.stdin.readline()
os.write(f, b"sday\n" if sys.platform == "darwin" else b"Tuesday\n"); os.fsync(f); os.close(f)' "$M/diary.txt"`)
	if in, err = writes.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	if out, err = writes.StdoutPipe(); err != nil {
		t.Fatal(err)
	}
	problem.Reset()
	writes.Stderr = &problem
	if err := writes.Start(); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(out).ReadString('\n'); line != "open\n" {
		wantEnd(t, writes, "the diary", time.Minute)
		t.Fatalf("the program says %q: %v, %s", line, err, problem.String())
	}
	c.setCut(true)
	io.WriteString(in, "\n")
	wantEnd(t, writes, "the diary", 2*time.Minute)
	if problem.Len() > 0 || !writes.ProcessState.Success() {
		t.Errorf("a save without the server: %s", problem.String())
	}
	for end := time.Now().Add(wholeIn); ; time.Sleep(100 * time.Millisecond) { // until the queue has asked the server
		if some := e.unsent(); len(some) == 1 && some[0].Path == "diary.txt" && some[0].Reason != nil {
			break
		} else if time.Now().After(end) {
			t.Errorf("without the server, the list has %+v", some)
			break
		}
	}
	// On a Mac, that is so for as long as the last list of the folder counts, and the server can have been away for longer by now.
	if got := sh(t, v, `cat "$M/diary.txt"`); got != "Monday\nTuesday\n" && !(isMac && strings.Contains(got, "Host is down")) {
		t.Errorf("without the server, the file has %q", got)
	}
	if _, errOut, code := e.run("", "unmount", "NAS"); code != 0 || !strings.Contains(errOut, "1 file that programs have saved is only on this computer") {
		t.Errorf("an unmount: code %d, %s", code, errOut)
	}
	for _, args := range [][]string{{"mounts", "rm", "NAS"}, {"connections", "rm", id}, {"connections", "rm", id, "--force"}} {
		if _, errOut, code := e.run("", args...); code == 0 || !strings.Contains(errOut, "diary.txt") {
			t.Errorf("%q, while a file waits: code %d, %s", args, code, errOut)
		}
	}
	e.process.Process.Kill()
	<-e.done
	e.launch()
	if some := e.unsent(); len(some) != 1 || texts(t, dir)["diary.txt"] != "Monday\n" {
		t.Errorf("after a crash without the server, the list has %+v", some)
	}
	c.setCut(false)
	if left := e.sent(); len(left) > 0 {
		t.Errorf("not sent: %+v", left)
	}
	if got := texts(t, dir)["diary.txt"]; got != "Monday\nTuesday\n" {
		t.Errorf("the server has %q", got)
	}
	if _, errOut, code := e.run("", "mounts", "rm", "NAS"); code != 0 {
		t.Errorf("the removal: %s", errOut)
	}
}

// Files with one size and one time, as from an archive, take each other's places, also with their folders, and programs change them and read them on.
// In between, people do the same in the window, the engine starts anew, or somebody else puts an old file back. Whatever the order is, and however long
// the system remembers a name, everybody gets what a disk would have. All of it is random. Two of three runs go through an encrypted folder, and there
// people also work past it, with the names that the server has. FILEBRIDGE_MODEL_RUNS sets the number of runs, and FILEBRIDGE_MODEL_FIRST the first one.
func TestVolumeWhereFilesChangePlaces(t *testing.T) {
	t.Parallel()
	first, _ := strconv.Atoi(os.Getenv("FILEBRIDGE_MODEL_FIRST"))
	runs, err := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_RUNS"), "12"))
	if err != nil {
		t.Fatal(err)
	}
	for seed := first; seed < first+runs; seed++ {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			t.Parallel()
			e, _ := startAtHome(t)
			p := &changingPlaces{engine: e, random: rand.New(rand.NewPCG(uint64(seed), 11)), folders: []string{t.TempDir(), t.TempDir()},
				names: []string{"d1/a", "d1/b", "d1/c", "d2/a", "d2/b", "d2/c"}}
			p.connects(seed)
			for i := range p.names {
				p.puts(i)
			}
			v := e.mounted(p.connection, "--name", "NAS", "--write")
			for round := range 3 {
				if round > 0 {
					v = p.meanwhile(v)
				}
				onDisk := v
				onDisk.Place = p.folders[1]
				script := p.script(round)
				if got, want := sh(t, v, script), sh(t, onDisk, script); got != want {
					t.Errorf("round %d: %s\nsays: %q\nand on a disk: %q", round, script, got, want)
				}
				if left := e.sent(); len(left) > 0 {
					t.Fatalf("not sent: %+v", left)
				}
				compareTrees(t, fmt.Sprintf("the server in round %d", round), texts(t, p.folders[0]), texts(t, p.folders[1]))
			}
			if t.Failed() {
				t.Log("in between: ", p.said)
			}
		})
	}
}

// changingPlaces has the same files in a folder of a server and in one of this computer.
type changingPlaces struct {
	*engine
	random     *rand.Rand
	folders    []string // that of the server, and the other one
	names      []string
	connection string
	server     string // the connection on which an encrypted folder is built
	second     string // another connection to the same place, or "", with the folder there and its volume
	part       string
	other      wire.Volume
	said       []string // what was done in between
}

// connects makes the connection: two of three are encrypted folders, and one of four a vault of Cryptomator.
func (p *changingPlaces) connects(seed int) {
	p.t.Helper()
	connect := []func(e *engine, dir string) string{onServer, inEncryptedFolder, inReadableFolder}[seed%3]
	if seed%4 == 3 {
		connect = inVault
	}
	p.connection = connect(p.engine, p.folders[0])
	var is wire.Connection
	if err := p.do(http.MethodGet, "/v1/connections/"+p.connection, nil, &is); err != nil {
		p.t.Fatal(err)
	} else if len(is.BuildsOn) > 0 {
		p.server = is.BuildsOn[0].Connection
	}
}

// puts gives a file its first content and its first time.
func (p *changingPlaces) puts(i int) {
	p.t.Helper()
	packed := time.Date(2021, 2, 3, 4, 5, 6, 0, time.UTC)
	for _, folder := range p.folders {
		if isVault(folder) {
			putsInVault(p.t, folder, p.names[i], fmt.Sprintf("%02d\n", 90+i), packed)
			continue
		}
		full := filepath.Join(folder, p.names[i])
		if err := errors.Join(plain.MkdirAll(filepath.Dir(full), 0o700), plain.WriteFile(full, fmt.Appendf(nil, "%02d\n", 90+i), 0o600), plain.Chtimes(full, packed, packed)); err != nil {
			p.t.Fatal(err)
		}
	}
}

// meanwhile does what no program in the folder does, and returns the volume by then.
func (p *changingPlaces) meanwhile(v wire.Volume) wire.Volume {
	p.t.Helper()
	key, _, isSealed := vaultOf(filepath.Join(p.folders[0], "x"))
	swaps := func(folder, one, two string) {
		isPast := isSealed && folder != "" && p.random.IntN(2) == 0 // the folders can have a trash of the other connection in them, and stay then
		for _, step := range [][2]string{{one, "t"}, {two, one}, {"t", two}} {
			if isPast {
				in := wire.Location{Connection: p.server, Path: key.name("", strings.TrimSuffix(folder, "/"), true)}
				from := wire.Location{Connection: p.server, Path: path.Join(in.Path, key.name(folder, step[0], false))}
				p.complete(p.begin(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(from), Target: &in, Name: key.name(folder, step[1], false), Unencrypted: true}))
			} else if _, errOut, code := p.run("", "rename", p.connection+":"+folder+step[0], step[1]); code != 0 {
				p.t.Fatal(errOut)
			}
			if err := os.Rename(filepath.Join(p.folders[1], folder, step[0]), filepath.Join(p.folders[1], folder, step[1])); err != nil {
				p.t.Fatal(err)
			}
		}
		p.said = append(p.said, fmt.Sprintf("people swap %s%s and %s, past the encrypted folder: %t", folder, one, two, isPast))
		time.Sleep(1100 * time.Millisecond) // so long, the system shows what was there
	}
	isThere := func(name string) bool {
		_, err := os.Lstat(filepath.Join(p.folders[1], name))
		return err == nil
	}
	what := p.random.IntN(4)
	if what == 0 && p.second != "" {
		what = 1 // the folders can have a trash of the other connection in them, too
	}
	switch what {
	case 0:
		swaps("", "d1", "d2")
	case 1:
		folder := []string{"d1/", "d2/"}[p.random.IntN(2)]
		if isThere(folder+"a") && isThere(folder+"b") {
			swaps(folder, "a", "b")
		}
	case 2:
		p.said = append(p.said, "the engine starts anew")
		if code := p.stop(syscall.SIGTERM); code != 0 {
			p.t.Fatalf("the engine ended with code %d", code)
		}
		p.launch()
		v = p.mountedBoth()
		fallthrough // because then nobody remembers which numbers were given
	case 3:
		if i := p.random.IntN(len(p.names)); !isThere(p.names[i]) {
			p.puts(i)
			p.said = append(p.said, "somebody puts "+p.names[i]+" back")
			for _, v := range p.volumes(v) { // which do not hear of that at once
				sh(p.t, v, `for i in $(seq 600); do [ -e "$M/$1" ] && exit; sleep 0.1; done`, p.names[i])
			}
		}
	}
	return v
}

// filesFromAnArchive is the time that all of them have.
const filesFromAnArchive = "2021-02-03 04:05:06 UTC"

// script is what programs do in one round. Most often another one does what changes a file, as if somebody typed it.
func (p *changingPlaces) script(round int) string {
	var script strings.Builder
	say := func(format string, args ...any) { fmt.Fprintf(&script, format+"\n", args...) }
	say(`cd "$M"; exec 2>&1`)
	all := strings.Join(p.names, " ")
	if p.random.IntN(2) == 0 || isMac { // where all programs count as one, what people have done is a change for them until one has read it
		if isMac { // the first one who reads another version can hear that the file is stale
			say("cat %s >/dev/null 2>&1", all)
		}
		say("cat %s", all)
	}
	isOpen, isWriting := false, false
	for number := range 8 {
		if p.random.IntN(4) == 0 {
			say("sleep 1.1") // the system has forgotten all names by then
		}
		one, two := p.names[p.random.IntN(len(p.names))], p.names[p.random.IntN(len(p.names))]
		switch what := p.random.IntN(13); what {
		case 9:
			if isOpen = !isOpen; isOpen {
				say("[ -e %s ] || sh -c 'echo new >%s'; exec 3<%s", one, one, one)
			} else {
				say("echo open; cat <&3; exec 3<&-")
			}
		case 10: // and writes to it when it can have another name, or none
			if isWriting = !isWriting; isWriting {
				say("[ -e %s ] || sh -c 'echo new >%s'; exec 4>>%s", one, one, one)
			} else {
				say("echo late %d >&4; exec 4>&-", number)
			}
		default:
			say("%s", p.step(what, round, number, one, two))
		}
	}
	say("for f in %s; do echo $f; cat $f; done", all)
	return script.String()
}

// step is one step of such a script. what is a random number below 9, or 11, or anything else for a look.
func (p *changingPlaces) step(what, round, number int, one, two string) string {
	both := fmt.Sprintf("[ ! -e %s ] || [ %s = %s ]", one, one, two)
	switch what {
	case 0, 1, 2:
		return fmt.Sprintf("%s || [ ! -e %s ] || { mv %s t; mv %s %s; mv t %s; }", both, two, one, two, one, two)
	case 3:
		return "mv d1 t; mv d2 d1; mv t d2"
	case 4:
		return fmt.Sprintf("%s || { rm -f %s; mv %s %s; }", both, two, one, two)
	case 5:
		return fmt.Sprintf("%s || cp -p %s %s", both, one, two)
	case 6:
		return "rm -f " + one
	case 7:
		return fmt.Sprintf("[ ! -e %s ] || sh -c 'echo %d >>%s'", one, number, one)
	case 8:
		save := fmt.Sprintf("echo %d%d >%s", round, number, one)
		if number%2 == 0 {
			save = "sh -c '" + save + "'"
		} // or the shell does it itself, which has seen other files at this place before
		return fmt.Sprintf("%s; touch -d '%s' %s", save, filesFromAnArchive, one)
	case 11: // most often the server has the file already
		at := []string{filesFromAnArchive, "2022-03-04 05:06:07 UTC"}[number%2]
		return fmt.Sprintf("[ ! -e %s ] || { touch -d '%s' %s; stat -c %%Y %s; }", one, at, one, one) // in seconds: see show in internal/volume/fusefront
	}
	return fmt.Sprintf("cat %s %s", one, two)
}

// Programs of one computer change the same files one after the other, and each of them has seen another version of it. The last one wins, as on a disk, and
// nobody has a conflict with nobody. After each rest, the server has what was saved.
func TestVolumeWithProgramsThatTakeTurns(t *testing.T) {
	t.Parallel()
	for name, script := range map[string]string{
		"a shell and mv": `echo 01 >b; rm b; mv c b; echo 09 >b; mv b free; cat free`,
		"two shells":     `echo 01 >b; rest; sh -c 'echo 02 >b'; rest; echo 03 >b; rest; rm b; mv c b; rest; echo 04 >b; rest; mv b free; cat free`,
		"sed":            `cat a; echo x >a; rest; sed -i s/x/y/ a; rest; echo z >a; rest; sed -i s/z/zz/ a; cat a`,
		"make": `printf 'out: in\n\tcp in out.tmp && mv out.tmp out\n' >Makefile; echo 1 >in; make -s; rest; echo by hand >out; rest; sleep 0.1; echo 2 >in
			make -s; rest; echo by hand again >out; cat out`,
		"git": `export HOME="$PWD" ` + gitInAFolder + `
			git init -qb one g && cd g && git config user.name ada && git config user.email ada@example.org && echo one >f && git add f && git commit -qm 1 &&
			git checkout -qb two && echo two >f && git add f && git commit -qm 2 && rest && git checkout -q one && rest && echo three >f && rest && git stash -q && rest &&
			cat f && echo four >f; git status --short; rm -rf .git`,
		// git writes index.lock first, waits for the editor, and then gives it the name of the index. The server has both by then.
		"git with an editor": `export HOME="$PWD" ` + gitInAFolder + `
			export GIT_EDITOR="sh -c 'sleep $((REST + REST / 3)); echo by hand >\"\$1\"' --"
			git init -q g && cd g && git config user.name ada && git config user.email ada@example.org && echo one >f && git add f && git commit -qm 1 && rest
			for i in 2 3; do echo $i >f; git commit -qa || echo failed; git status --short; done
			git log --format=%s; git fsck; cat f; rm -rf .git`,
		"a download": `(echo one; rest; echo two) >a.part; rest; mv a.part a; cat a; ls; (echo three; rest) >c.part; mv c.part a; cat a; rest; cat a; ls`,
		"python with an old file": `python3 -c '
import os, time
def rest(): time.sleep(float(os.environ["REST"]))
def save(name, text):
    with open(name, "w") as f: f.write(text)
save("large", "old " * 1000000); rest()
old = open("large"); print(old.read(4))
save("large.new", "new " * 1000000); rest()
new = open("large.new"); print(new.read(4))
os.replace("large.new", "large")
print(set(old.read().split()), set(new.read().split()), set(open("large").read().split()), sorted(os.listdir(".")))
rest(); old.seek(3000000); print(old.read(4), os.stat("large").st_ino == os.fstat(new.fileno()).st_ino)
'`,
		"python": `python3 -c '
import os, subprocess, time
def another(does):
    subprocess.run(["sh", "-c", does], check=True)
    time.sleep(float(os.environ["REST"]))
def save(name, text):
    with open(name, "w") as f: f.write(text)
print(open("a").read())
another("echo by another >a")
os.rename("a", "a~"); save("a", "mine"); os.remove("a~")
another("sed -i s/mine/yours/ a")
save("a.tmp", "mine again"); os.replace("a.tmp", "a")
another("echo more >a")
os.remove("a"); save("a", "last"); print(open("a").read())
f = open("c", "r+"); f.read()
another("echo by another >c")
f.seek(0); f.truncate(); f.write("all of it"); f.close(); print(open("c").read())
'`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if program, _, _ := strings.Cut(strings.Replace(name, "python", "python3", 1), " with "); !strings.Contains(name, "shell") && name != "a download" {
				if _, err := exec.LookPath(program); err != nil {
					t.Skip(program, "is not there")
				}
			}
			e, _ := startAtHome(t)
			root, disk := t.TempDir(), t.TempDir()
			for _, folder := range []string{root, disk} {
				put(t, folder, map[string]string{"a": "a of the server\n", "c": "c of the server\n"})
			}
			v := e.mounted(e.addTrustedWith(testssh.Start(t, testssh.Config{Dir: root}).Options()), "--name", "NAS", "--write")
			onDisk := v
			onDisk.Place = disk
			script := `exec 2>&1; cd "$M"; rest() { sleep "$REST"; }; ` + script
			if got, want := sh(t, v, "export REST=3; "+script), sh(t, onDisk, "export REST=0; "+script); got != want {
				t.Errorf("%s\nsays: %s\nand on a disk: %s", script, got, want)
			}
			if left := e.sent(); len(left) > 0 {
				t.Errorf("not sent: %+v", left)
			}
			compareTrees(t, "the server", texts(t, root), texts(t, disk))
		})
	}
}

// Programs work with files that have the character ／ in their names. SFTP servers have a quote sign in front of it in a path, and the others do
// not. In an encrypted folder, the two are two names. Whoever looks at the server finds the names that a disk would have.
func TestVolumeWithASlashInAName(t *testing.T) {
	t.Parallel()
	servers := map[string]func(t *testing.T, e *engine) (connection, root string){
		"SFTP": func(t *testing.T, e *engine) (string, string) {
			root := t.TempDir()
			return e.addTrustedWith(testssh.Start(t, testssh.Config{Dir: root}).Options()), root
		},
		"WebDAV": func(t *testing.T, e *engine) (string, string) {
			root := t.TempDir()
			return e.add("webdav", "", map[string]string{"url": startDavServer(t, root).URL, "user": "me", "pass": "dav-pass-1"}), root
		},
	}
	for name, connect := range map[string]func(e *engine, dir string) string{"an encrypted folder": inEncryptedFolder, "with readable names": inReadableFolder} {
		servers[name] = func(t *testing.T, e *engine) (string, string) {
			root := t.TempDir()
			return connect(e, root), root
		}
	}
	for _, name := range []string{"Samba", "vsftpd", "ProFTPD"} {
		servers[name] = func(_ *testing.T, e *engine) (string, string) {
			p := realServers[name].start(e)
			return p.connection, p.root
		}
	}
	for name, start := range servers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, _ := startAtHome(t)
			connection, root := start(t, e)
			disk := t.TempDir()
			for _, folder := range []string{root, disk} {
				put(t, folder, map[string]string{"docs/1／2.txt": "old\n", "docs/one／": "one\n", "docs/two／": "two\n"})
			}
			v := e.mounted(connection, "--name", "NAS", "--write")
			onDisk := v
			onDisk.Place = disk
			for _, script := range []string{
				`cat 1／2.txt; echo "something longer" >1／2.txt; sleep 1.2; stat -c %s 1／2.txt; cat 1／2.txt`,
				`echo "as editors save" >tmp && mv tmp 1／2.txt; cat 1／2.txt; echo a >3／4.txt; mkdir 5／6 && echo b >5／6/7／8; cat 5／6/7／8`,
				`mv 1／2.txt 1／2.txt~ && echo "as vim does it" >1／2.txt && rm 1／2.txt~; mv 5／6 9／10; rm 3／4.txt; ls; cat 1／2.txt 9／10/7／8`,
				// What a program does right after a rename, before the kernel has looked at the new name once more.
				`mkdir a b && echo in >a/in && echo x >b/x && mv a 1／a && echo new >1／a/new && mkdir 1／a/sub && mv b 1／b && rm -r 1／b; ls; ls 1／a`,
				// On a very slow Mac the first try to delete a file said once that its handle was stale. A person tries it again.
				`mv 1／a 5／a && { rm 5／a/in 2>/dev/null || rm 5／a/in; } && echo more >>5／a/new; mv 1／2.txt 7.txt && mv 7.txt 6／7.txt && echo more >>6／7.txt; ls; ls 5／a; cat 5／a/new 6／7.txt`,
				// Two files with one size and one time swap their names, and no program gets the content of the wrong one.
				`cat one／ two／; mv one／ t && mv two／ one／ && mv t two／; cat one／ two／; sleep 1.2; cat one／ two／`,
				`mv one／ t && mv two／ one／ && mv t two／; echo more >>one／; echo "even more" >>two／; cat one／ two／`,
			} {
				script = `cd "$M/docs"; ` + script
				if got, want := sh(t, v, script), sh(t, onDisk, script); got != want {
					t.Errorf("%s\nsays: %s\nand on a disk: %s", script, got, want)
				}
				if left := e.sent(); len(left) > 0 {
					t.Fatalf("not sent: %+v", left)
				}
				compareTrees(t, "the server", texts(t, root), texts(t, disk))
			}
		})
	}
}
