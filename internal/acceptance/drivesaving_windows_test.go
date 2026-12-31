package acceptance

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests let the usual programs of Windows save on the drive of a server, with the whole program. They follow docs/design/volumes.md, sections 11 and
// 13, and do what volumewriting_test.go does on the two other systems.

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

// savedTree is readTree without the trash of filebridge.
func savedTree(t *testing.T, folder string) tree {
	t.Helper()
	all := readTree(t, folder)
	for path := range all {
		for name := range strings.SplitSeq(strings.TrimSuffix(path, "/"), "/") {
			if queue.IsTrash(name) {
				delete(all, path)
			}
		}
	}
	return all
}

// onDisk starts a server for a folder of the disk, and returns the connection to it.
func onDisk(e *engine, dir string) string {
	e.t.Helper()
	return e.add(testssh.Start(e.t, testssh.Config{Dir: dir}).Options())
}

// python writes a script and returns its path.
func python(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "script.py")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// likeADrive does the same random things in a folder of a drive and in one of a disk, and compares after each of them what a program sees. It is likeADisk of
// volumewriting_test.go for Windows: a file that a program has open cannot be renamed or deleted by others there, unless they have said so when they opened it.
const likeADrive = `
import ctypes, msvcrt, os, random, sys, time
from ctypes import wintypes
drive, disk, seed, steps = sys.argv[1], sys.argv[2], int(sys.argv[3]), int(sys.argv[4])
rnd = random.Random(seed)
names = ["a", "b", "c", "d/a", "d/b", "e/a", "e/f/a"]
folders = ["d", "e", "e/f", "g"]
log, open_files = [], []
k = ctypes.WinDLL("kernel32", use_last_error=True)
k.CreateFileW.restype = wintypes.HANDLE
k.CreateFileW.argtypes = (wintypes.LPCWSTR, wintypes.DWORD, wintypes.DWORD, ctypes.c_void_p, wintypes.DWORD, wintypes.DWORD, wintypes.HANDLE)

def both(what, do):
    """do gets the path of the folder and says what a program has seen, or which error it had."""
    got = []
    for root in (drive, disk):
        try: got.append(do(root))
        except OSError as e: got.append("error %s" % (e.winerror or e.errno))
    log.append("%s: %r" % (what, got[0] if len(repr(got[0])) < 80 else "..."))
    if got[0] != got[1]:
        print("seed %d, %s: %.200r, and on a disk %.200r" % (seed, what, got[0], got[1]))
        print("\n".join(log[-25:]))
        sys.exit(1)
    return got[1]

def spelled(path):
    return path.upper() if rnd.randrange(4) == 0 else path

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

def shared(path):
    """opens a file so that others can rename and delete it"""
    h = k.CreateFileW(path, 0xC0000000, 7, None, 3, 0, None)
    if h == wintypes.HANDLE(-1).value: raise ctypes.WinError(ctypes.get_last_error())
    return os.fdopen(msvcrt.open_osfhandle(h, os.O_BINARY | os.O_RDWR), "r+b", buffering=0)

def lets(path):
    # What is written into a file that has lost its name to another one is kept on a drive, under another name.
    for entry in [entry for entry in open_files if entry[0] == path or entry[0].startswith(path + "/")]:
        open_files.remove(entry)
        for f in entry[1]: f.close()

def look(root):
    # A file that takes the place of another one keeps the spelling of that on the drive, and on a disk it brings its own.
    all = []
    for folder, below, files in sorted(os.walk(root)):
        all.append((os.path.relpath(folder, root), sorted(below), sorted((f.lower(), os.stat(os.path.join(folder, f)).st_size, time_of(os.path.join(folder, f))) for f in files)))
    return all

def time_of(path):
    at = int(os.stat(path).st_mtime)
    return at if at < 1600000000 else "now" # nobody has set it

for step in range(steps):
    path, other, folder = rnd.choice(names), rnd.choice(names), rnd.choice(folders)
    data = bytes([97 + step % 26]) * rnd.choice([1, 10, 5000, 200000])
    what = rnd.randrange(20)
    if what < 3: both("write " + path, write(spelled(path), "wb", data))
    elif what == 3: both("append " + path, write(spelled(path), "ab", data))
    elif what == 4: both("write into " + path, write(spelled(path), "r+b", data, rnd.choice([0, 3, 6000])))
    elif what == 5:
        size = rnd.choice([0, 2, 7000])
        both("cut %s to %d" % (path, size), lambda root: os.truncate(os.path.join(root, path), size))
    elif what == 6 and path != other:
        lets(other)
        if both("rename %s to %s" % (path, other), lambda root: os.replace(os.path.join(root, path), os.path.join(root, other))) is None:
            open_files = [(other if name == path else name, files) for name, files in open_files]
    elif what == 7:
        if both("remove " + path, lambda root: os.unlink(os.path.join(root, path))) is None:
            open_files = [("" if name == path else name, files) for name, files in open_files]
    elif what == 8: both("mkdir " + folder, lambda root: os.mkdir(os.path.join(root, folder)))
    elif what == 9: both("rmdir " + folder, lambda root: os.rmdir(os.path.join(root, folder)))
    elif what == 10:
        target = rnd.choice(folders)
        if target != folder and not target.startswith(folder + "/") and not folder.startswith(target + "/"):
            lets(folder)
            isThere = os.path.exists(os.path.join(disk, folder)) and not os.path.exists(os.path.join(disk, target))
            both("rename folder %s to %s" % (folder, target), lambda root: os.rename(os.path.join(root, folder), os.path.join(root, target)) if isThere else None)
    elif what == 16: # the server can have it by now or not
        at = 1500000000 + step
        both("a time for " + path, lambda root: os.utime(os.path.join(root, path), (at, at)))
    elif what in (17, 18): # as many editors save, with a large file or a small one
        at, other, rest = 1500000000 + step, os.path.join(os.path.dirname(path), "~new.tmp"), rnd.choice([0] * 5 + [2.5])
        if both("write %s for %s" % (other, path), write(other, "wb", data)) is None:
            time.sleep(rest)
            both("a time for " + other, lambda root: os.utime(os.path.join(root, other), (at, at)))
            lets(path)
            if both("rename %s to %s" % (other, path), lambda root: os.replace(os.path.join(root, other), os.path.join(root, path))): both("remove " + other, lambda root: os.unlink(os.path.join(root, other)))
    elif what == 19 and path != other: # as copy
        at = 1500000000 + step
        def copy(root):
            with open(os.path.join(root, path), "rb") as a, open(os.path.join(root, other), "wb") as b: b.write(a.read())
            os.utime(os.path.join(root, other), (at, at))
        both("copy %s to %s" % (path, other), copy)
    elif what in (11, 12, 13):
        files = []
        try:
            for root in (drive, disk): files.append(shared(os.path.join(root, path)))
        except OSError:
            if files: print("seed %d: %s could be opened only on the drive" % (seed, path)); sys.exit(1)
            continue
        open_files.append((path, files))
    elif open_files:
        path, files = open_files[rnd.randrange(len(open_files))]
        how = rnd.randrange(5)
        by = {drive: files[0], disk: files[1]}
        if how == 0: both("write into the open %s" % path, lambda root: by[root].write(data))
        elif how == 1: both("read the open %s" % path, lambda root: (by[root].seek(0), by[root].read()))
        elif how == 2: both("size of the open %s" % path, lambda root: (os.fstat(by[root].fileno()).st_size, by[root].seek(0, 2)))
        elif how == 3: both("sync the open %s" % path, lambda root: os.fsync(by[root].fileno()))
        else:
            open_files.remove((path, files))
            both("close %s" % path, lambda root: by[root].close())
        if path == "": continue
    both("read " + path, read(spelled(path)))
    if step % 5 == 0: both("everything", look)
    if rnd.randrange(12) == 0: time.sleep(rnd.random() * 3)
for path, files in open_files:
    for f in files: f.close()
both("everything at the end", look)
`

// A program does random things on the drive of a server and on a disk, and sees the same each time, also the same errors. The server has the same at the end.
func TestSavingOnADriveIsLikeADisk(t *testing.T) {
	needDrives(t)
	first, programs := 1, 6
	for name, to := range map[string]*int{"FILEBRIDGE_MODEL_FIRST": &first, "FILEBRIDGE_MODEL_RUNS": &programs} {
		if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
			*to = n
		}
	}
	e := start(t)
	dir, disk, script := t.TempDir(), t.TempDir(), python(t, likeADrive)
	e.mounted(onDisk(e, dir)+":", "S:", "--write")
	var all sync.WaitGroup
	for seed := first; seed < first+programs; seed++ {
		all.Go(func() {
			name := fmt.Sprint(seed)
			if err := errors.Join(os.Mkdir(`S:\`+name, 0o700), os.Mkdir(filepath.Join(disk, name), 0o700)); err != nil {
				t.Error(err)
				return
			}
			if said, code := says(t, "python", script, `S:\`+name, filepath.Join(disk, name), name, "150"); code != 0 {
				t.Error(said)
			}
		})
	}
	all.Wait()
	if left := e.sent(); len(left) > 0 {
		t.Errorf("not sent: %+v", left)
	}
	want := inLowerCase(readTree(t, disk))
	wantTree(t, "the server at the end", inLowerCase(savedTree(t, dir)), want)
	wantTree(t, "the drive at the end", inLowerCase(readTree(t, `S:\`)), want)
}

func inLowerCase(all tree) tree {
	lower := tree{}
	for name, text := range all {
		lower[strings.ToLower(name)] = text
	}
	return lower
}

// driveSaver saves files with random sizes again and again, by itself or with another program. After each save that has succeeded, it writes name and content
// into a file outside of the drive. It ends with the first error, and says so if nobody has told the engine to end yet.
const driveSaver = `
import ctypes, mmap, os, random, subprocess, sys, time
from ctypes import wintypes
folder, log, me = sys.argv[1:4]
done = open(log, "a")
source = os.path.join(os.path.dirname(log), me + "-source")
os.makedirs(source, exist_ok=True)
with open(os.path.join(source, "end"), "w") as f: f.write("end")
k = ctypes.WinDLL("kernel32", use_last_error=True)
k.CreateFileW.restype = wintypes.HANDLE
k.CreateFileW.argtypes = (wintypes.LPCWSTR, wintypes.DWORD, wintypes.DWORD, ctypes.c_void_p, wintypes.DWORD, wintypes.DWORD, wintypes.HANDLE)

def add(path, line):
    """adds a line in one step: "a" of Python looks where the end is, and writes there after that"""
    h = k.CreateFileW(path, 0x4, 7, None, 4, 0, None)
    if h == wintypes.HANDLE(-1).value: raise ctypes.WinError(ctypes.get_last_error())
    n = wintypes.DWORD()
    isDone = k.WriteFile(wintypes.HANDLE(h), line, len(line), ctypes.byref(n), None)
    error = ctypes.get_last_error()
    k.CloseHandle(wintypes.HANDLE(h))
    if not isDone or n.value != len(line): raise ctypes.WinError(error)

programs = {
    "copy": 'copy /y "{0}" "{1}"',
    "move": 'move /y "{0}" "{1}"',
    "robocopy": 'robocopy "{2}" "{3}" "{4}" /R:0 /W:0',
    "xcopy": 'echo f| xcopy /y /q "{0}" "{1}"',
    "child": '(type "{0}"& cmd /c type "{5}")>"{1}"',
}
i = 0
while True:
    i += 1
    name = "%s-%d.txt" % (me, i)
    text = ("%s %d " % (me, i)) * random.choice([1, 100, 3000]) + "end"
    how = random.choice(["new", "rename", "again", "over", "append", "log", "memory", "flush", *programs])
    if i == 1: how = "new"
    began = time.time()
    path = lambda name: os.path.join(folder, name)
    try:
        if how == "log": # all of them add to one file
            line = "%s %d" % (me, i)
            add(path("log"), (line + "\n").encode())
            done.write("log\n" + line + "\n"); done.flush()
            continue
        if how in ("over", "append", "memory", "flush"):
            name = last
        if how in programs:
            own = os.path.join(source, name)
            with open(own, "w") as f: f.write(text)
            code = subprocess.run(programs[how].format(own, path(name), source, folder.rstrip("\\") + "\\.", name, os.path.join(source, "end")), shell=True, stdin=subprocess.DEVNULL if how != "xcopy" else None, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).returncode
            if code != 0 and not (how == "robocopy" and code == 1): raise OSError("%s ends with %d" % (how, code))
            if how == "child": text += "end"
        elif how == "append":
            more, text = text, whole + text
            with open(path(name), "a") as f: f.write(more)
        elif how == "rename":
            with open(path(name + ".tmp"), "w") as f: f.write(text)
            os.rename(path(name + ".tmp"), path(name))
        elif how == "again":
            with open(path(name), "w") as f: f.write("first end")
            with open(path(name), "w") as f: f.write(text)
        elif how == "memory":
            text = "M" + whole[1:]
            with open(path(name), "r+b") as f, mmap.mmap(f.fileno(), 0) as m: m[0:1] = b"M"; m.flush()
        elif how == "flush":
            with open(path(name), "w") as f: f.write(text); f.flush(); os.fsync(f.fileno())
        else:
            with open(path(name), "w") as f: f.write(text)
    except OSError as error:
        if os.path.exists(os.path.join(os.path.dirname(log), "ending")):
            done.write("perhaps by %s %f %f: %s\n%s\n" % (how, began, time.time(), name, text)); done.flush() # the engine can have done it, and had no time to answer
            sys.exit(0)
        done.write("failed\n%s: %s\n" % (how, error)); done.flush()
        sys.exit(1)
    last, whole = name, text
    done.write("by %s %f %f: %s\n%s\n" % (how, began, time.time(), name, text)); done.flush()
    time.sleep(random.random() * 0.05)
`

// The engine is killed again and again while programs save, or ends in good order. Whatever a program has seen succeed is at the server, whole, or it is in
// the list with all of its content.
func TestSavingOnADriveWhileEnginesAreKilled(t *testing.T) {
	needDrives(t)
	rounds := 8
	if n, err := strconv.Atoi(os.Getenv("FILEBRIDGE_KILLS")); err == nil {
		rounds = n
	}
	e := start(t)
	dir, logs, script := t.TempDir(), t.TempDir(), python(t, driveSaver)
	v := e.mounted(onDisk(e, dir)+":", "S:", "--write", "--at-start")
	saved, perhaps, by := map[string]string{}, map[string]string{}, map[string]string{}
	var added []string // the lines of the log
	for round := range rounds {
		var programs []*exec.Cmd
		var names []string
		for i := range 3 {
			me := fmt.Sprintf("%c%d", 'a'+round, i)
			c := exec.Command("python", script, `S:\`, filepath.Join(logs, me), me)
			if err := c.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { c.Process.Kill() })
			programs, names = append(programs, c), append(names, filepath.Join(logs, me))
		}
		time.Sleep(time.Duration(500+rand.IntN(4000)) * time.Millisecond)
		ending := filepath.Join(logs, "ending")
		if err := os.WriteFile(ending, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		how := "killed"
		if round%2 == 0 {
			e.kill()
		} else {
			how = "ended"
			e.must("engine", "stop")
			e.ends()
		}
		for _, c := range programs {
			ended := make(chan struct{})
			go func() { c.Wait(); close(ended) }()
			select {
			case <-ended:
			case <-time.After(2 * time.Minute):
				t.Error("a program that saves does not end")
				c.Process.Kill()
			}
		}
		if err := os.Remove(ending); err != nil {
			t.Fatal(err)
		}
		for _, log := range names {
			data, err := os.ReadFile(log)
			if err != nil {
				continue // the engine has ended before this program has begun
			}
			lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
			for i := 0; i+1 < len(lines); i += 2 {
				switch name, text := lines[i], lines[i+1]; name {
				case "log":
					added = append(added, text)
				case "failed":
					t.Errorf("a program could not save, although the engine was there: %s", text)
				default:
					name, isUnclear := strings.CutPrefix(name, "perhaps ")
					who, name, _ := strings.Cut(name, ": ")
					if isUnclear {
						perhaps[name] = text
					} else {
						saved[name], by[name] = text, fmt.Sprintf("%s in round %d, whose engine was %s", who, round, how)
					}
				}
			}
		}
		e.launch()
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
		if said, code := e.run("unsent", "save", c.ID, folder); code != 0 {
			t.Errorf("a copy of %s: %s", c.Path, said)
		}
		for _, text := range readTree(t, folder) {
			listed[c.Path] = append(listed[c.Path], text)
		}
	}
	atServer := savedTree(t, dir)
	lost := 0
	for name, text := range saved {
		isThere := atServer[name] == text || perhaps[name] != "" && atServer[name] == perhaps[name]
		for _, other := range listed[name] {
			// Whoever adds something right after a save goes on with that version if nobody has seen yet that it was closed.
			isThere = isThere || other == text || strings.HasPrefix(other, text)
		}
		if !isThere {
			if lost++; lost <= 5 {
				t.Errorf("%s with %d bytes, saved %s, is lost; the server has %d bytes, and the list %d versions", name, len(text), by[name], len(atServer[name]), len(listed[name]))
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
	all := append(listed["log"], atServer["log"])
	for _, line := range added {
		if !slices.ContainsFunc(all, func(log string) bool { return strings.Contains("\n"+log, "\n"+line+"\n") }) {
			t.Errorf("the line %q of the log is lost", line)
		}
	}
	t.Logf("%d saves, %d of them lost, %d lines of a log, %d files in the list", len(saved), lost, len(added), len(listed))
}

// What a killed program has written is in the list with its real size, because people decide by that whether they delete it for good. And it can be sent.
func TestSavingOnADriveWithAKilledProgram(t *testing.T) {
	needDrives(t)
	e := start(t)
	dir := t.TempDir()
	e.mounted(onDisk(e, dir)+":", "S:", "--write")
	before := time.Now().Add(-time.Second)
	says(t, "python", "-c", `import os, subprocess
f = open(r"S:\text", "wb", 0); f.write(b"x" * 5000)
subprocess.run(["taskkill", "/F", "/PID", str(os.getpid())])`)
	left := e.sent()
	if len(left) != 1 || left[0].State != wire.ChangeInterrupted || left[0].Size != 5000 || left[0].Since.Before(before) {
		t.Fatalf("after taskkill, the list has %+v", left)
	}
	wantTexts(t, "the list", e.must("unsent"), "4.9 KiB")
	if got := savedTree(t, dir); len(got) != 0 {
		t.Errorf("the server has a part of a file: %d files", len(got))
	}
	e.must("unsent", "retry", left[0].ID)
	if left := e.sent(); len(left) > 0 {
		t.Errorf("not sent: %+v", left[0])
	}
	if got := savedTree(t, dir)["text"]; len(got) != 5000 {
		t.Errorf("the server has %d bytes", len(got))
	}
}

// waiting is a program that says "open", and goes on after a line.
type waiting struct {
	t   *testing.T
	c   *exec.Cmd
	in  io.Writer
	out *bufio.Reader
	err strings.Builder
}

func waits(t *testing.T, script string) *waiting {
	t.Helper()
	w := &waiting{t: t, c: exec.Command("python", python(t, script))}
	in, err := w.c.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := w.c.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	w.in, w.out, w.c.Stderr = in, bufio.NewReader(out), &w.err
	if err := w.c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.c.Process.Kill() })
	if line, err := w.out.ReadString('\n'); strings.TrimSpace(line) != "open" {
		w.c.Wait()
		t.Fatalf("the program says %q: %v, %s", line, err, w.err.String())
	}
	return w
}

// goesOn returns what it says until its end.
func (w *waiting) goesOn() (said string, code int) {
	w.t.Helper()
	io.WriteString(w.in, "\n")
	rest, _ := io.ReadAll(w.out)
	w.c.Wait()
	return strings.TrimSpace(string(rest)) + w.err.String(), w.c.ProcessState.ExitCode()
}

// What a program saves while somebody else changes the same file, what it deletes, and what it saves while the server is away: all of it is at the server in
// the end, or in its trash.
func TestSavingOnADriveWithSomebodyElseAndAnOutage(t *testing.T) {
	needDrives(t)
	e := start(t)
	dir := t.TempDir()
	c, options := newCable(t, testssh.Start(t, testssh.Config{Dir: dir}))
	atServer := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	atServer("letter.txt", "Dear Ada\n")
	atServer("old.txt", "old\n")
	atServer("diary.txt", "Monday\n")
	id := e.add(options)
	v := e.mounted(id+":", "S:", "--name", "NAS", "--write")

	// An editor has the letter open while somebody else saves it.
	edits := waits(t, `import sys
text = open(r"S:\letter.txt", newline="").read()
print("open", flush=True); sys.stdin.readline()
open(r"S:\letter.txt", "w", newline="").write(text + "from here\n")`)
	atServer("letter.txt", "Dear Grace, from there\n")
	if said, code := edits.goesOn(); code != 0 {
		t.Fatalf("the editor ends with %d: %s", code, said)
	}
	if left := e.sent(); len(left) > 0 {
		t.Fatalf("not sent: %+v", left)
	}
	all, conflict := savedTree(t, dir), ""
	for name, text := range all {
		if strings.HasPrefix(name, "letter (conflict ") && strings.HasSuffix(name, ").txt") && text == "Dear Ada\nfrom here\n" {
			conflict = name
		}
	}
	if conflict == "" || all["letter.txt"] != "Dear Grace, from there\n" || len(all) != 4 {
		t.Fatalf("after a conflict, the server has %q", all)
	}
	wantTexts(t, "the list", e.must("transfers"), "1 under a new name")

	// What a program has deleted comes back.
	if err := os.Remove(`S:\old.txt`); err != nil {
		t.Error(err)
	}
	if _, isThere := savedTree(t, dir)["old.txt"]; isThere {
		t.Error("the server still has what was deleted")
	}
	var some []wire.Transfer
	if err := e.do(http.MethodGet, "/v1/transfers", nil, &some); err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(some, func(t wire.Transfer) bool { return t.Volume != nil })
	if i < 0 {
		t.Fatalf("no transfer is about the drive: %+v", some)
	}
	e.must("transfers", "restore", some[i].ID)
	if savedTree(t, dir)["old.txt"] != "old\n" {
		t.Error("what was deleted has not come back")
	}

	// The cable is out. A program goes on with what it has open, and its save waits, also without the drive and in the next engine. A deletion is an error.
	writes := waits(t, `import os, sys
f = open(r"S:\diary.txt", "ab", 0)
print("open", flush=True); sys.stdin.readline()
f.write(b"Tuesday\n"); os.fsync(f.fileno()); f.close()
try: os.remove(r"S:\old.txt"); print("deleted")
except OSError as e: print(e)`)
	c.cut(true)
	if said, code := writes.goesOn(); code != 0 || strings.Contains(said, "deleted") {
		t.Errorf("a save and a deletion without the server: %d, %s", code, said)
	} else {
		t.Logf("a deletion without the server: %s", said)
	}
	for end := time.Now().Add(time.Minute); ; time.Sleep(100 * time.Millisecond) { // until the queue has asked the server
		if some := e.unsent(); len(some) == 1 && some[0].Path == "diary.txt" && some[0].Reason != nil {
			break
		} else if time.Now().After(end) {
			t.Errorf("without the server, the list has %+v", some)
			break
		}
	}
	if got := readFile(t, `S:\diary.txt`); got != "Monday\nTuesday\n" {
		t.Errorf("without the server, the file has %q", got)
	}
	wantTexts(t, "an unmount", e.must("unmount", "NAS"), "1 file that programs have saved is only on this computer")
	e.fails([]string{"diary.txt"}, "mounts", "rm", "NAS")
	e.kill()
	e.launch()
	if some := e.unsent(); len(some) != 1 || savedTree(t, dir)["diary.txt"] != "Monday\n" {
		t.Errorf("after a crash without the server, the list has %+v", some)
	}
	c.cut(false)
	if left := e.sent(); len(left) > 0 {
		t.Errorf("not sent: %+v", left)
	}
	now := savedTree(t, dir)
	if now["diary.txt"] != "Monday\nTuesday\n" || now["old.txt"] != "old\n" {
		t.Errorf("the server has %q", now)
	}
	_ = v
}

// Two computers change the same files all the time. Whatever one of them has saved is in a file at the server, in one with the name of a conflict, or in the
// trash there.
func TestSavingOnTheDrivesOfTwoComputers(t *testing.T) {
	needDrives(t)
	dir := t.TempDir()
	options := testssh.Start(t, testssh.Config{Dir: dir}).Options()
	script := python(t, `import os, random, sys, time
folder, me, log = sys.argv[1:4]
done = open(log, "w")
end = time.time() + 40
i = 0
while time.time() < end:
    i += 1
    path, line = os.path.join(folder, "file%d.txt" % random.randrange(4)), "%s %d;" % (me, i)
    try:
        how = random.randrange(3)
        try: text = open(path, newline="").read()
        except FileNotFoundError: text = ""
        if how == 0:
            with open(path, "a", newline="") as f: f.write(line)
        elif how == 1:
            with open(path + me, "w", newline="") as f: f.write(text + line)
            os.replace(path + me, path)
        else:
            with open(path, "w", newline="") as f: f.write(text + line)
        done.write(line + "\n"); done.flush()
    except OSError as e: print(e)
    time.sleep(random.random() * 0.3)
`)
	logs := t.TempDir()
	var both sync.WaitGroup
	var engines []*engine
	for i, drive := range []string{"S:", "T:"} {
		e := start(t)
		e.mounted(e.add(options)+":", drive, "--write")
		engines = append(engines, e)
		both.Go(func() { // one at each: among the programs of one computer the last one wins, as on a disk
			me := string(rune('a' + i))
			said, code := says(t, "python", script, drive+`\`, me, filepath.Join(logs, me))
			if t.Logf("%s: %.1500s", me, said); code != 0 {
				t.Errorf("%s ends with %d", me, code)
			}
		})
	}
	both.Wait()
	for _, e := range engines {
		if left := e.sent(); len(left) > 0 {
			t.Errorf("not sent: %+v", left)
		}
	}
	var all strings.Builder
	files, conflicts := 0, 0
	filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			all.WriteString(readFile(t, path) + "\n")
			files++
			if strings.Contains(path, "conflict") {
				conflicts++
			}
		}
		return err
	})
	saves, lost := 0, 0
	entries, _ := os.ReadDir(logs)
	for _, entry := range entries {
		for line := range strings.Lines(strings.ReplaceAll(readFile(t, filepath.Join(logs, entry.Name())), "\r\n", "\n")) {
			if saves++; !strings.Contains(all.String(), strings.TrimSpace(line)) {
				if lost++; lost < 5 {
					t.Errorf("%q is lost", line)
				}
			}
		}
	}
	t.Logf("%d saves, %d lost, in %d files, of which %d are conflicts", saves, lost, files, conflicts)
}

// A mirror from a disk to the drive, and git, go on while the server comes and goes. They hear errors, and once it stays, the next run makes everything right.
func TestSavingOnADriveDuringOutages(t *testing.T) {
	needDrives(t)
	e := start(t)
	dir, source := t.TempDir(), t.TempDir()
	c, options := newCable(t, testssh.Start(t, testssh.Config{Dir: dir}))
	v := e.mounted(e.add(options)+":", "S:", "--write")
	change := func(round int) {
		for i := range 40 {
			at := filepath.Join(source, fmt.Sprintf("%02d", i%7), fmt.Sprintf("file %d.txt", i))
			if rand.IntN(3) == 0 {
				os.Remove(at)
				continue
			}
			if err := errors.Join(os.MkdirAll(filepath.Dir(at), 0o700), os.WriteFile(at, []byte(strings.Repeat(fmt.Sprintf("%d in round %d\r\n", i, round), 1+rand.IntN(3000))), 0o600)); err != nil {
				t.Fatal(err)
			}
		}
	}
	mirror := func(when string) int {
		t.Helper()
		said, code := says(t, "robocopy", source, `S:\copy`, "/MIR", "/R:1", "/W:1", "/NP", "/NJH", "/NDL", "/NFL")
		if code >= 8 {
			t.Logf("%s: %s", when, said)
		}
		return code
	}
	stop, flickers := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(flickers)
		for {
			c.cut(false)
			select {
			case <-stop:
				return
			case <-time.After(time.Duration(500+rand.IntN(2500)) * time.Millisecond):
			}
			c.cut(true)
			time.Sleep(time.Duration(rand.IntN(3000)) * time.Millisecond)
		}
	}()
	failed := 0
	for round := range 6 {
		change(round)
		if mirror(fmt.Sprintf("round %d", round)) >= 8 {
			failed++
		}
	}
	os.Mkdir(`S:\repository`, 0o700)
	git := func(args ...string) (string, int) {
		return says(t, "git", append([]string{"-c", "safe.directory=*", "-c", "core.autocrlf=false", "-c", "user.name=ada", "-c", "user.email=ada@example.org", "-C", `S:\repository`}, args...)...)
	}
	commits := 0
	git("init", "-q")
	for i := range 8 {
		os.WriteFile(`S:\repository\f`, fmt.Appendf(nil, "%d\n", i), 0o600)
		os.Remove(`S:\repository\.git\index.lock`)
		git("add", "f")
		if _, code := git("commit", "-qm", fmt.Sprint(i)); code == 0 {
			commits++
		}
	}
	close(stop)
	<-flickers
	e.until(v, wire.VolumeOn)
	for deadline := time.Now().Add(2 * time.Minute); mirror("at the end") >= 8; time.Sleep(time.Second) {
		if time.Now().After(deadline) {
			t.Fatal("the drive cannot be written to any more")
		}
	}
	if code := mirror("once more"); code != 0 {
		t.Errorf("a mirror right after that has something to do: %d", code)
	}
	if left := e.sent(); len(left) > 0 {
		t.Errorf("not sent: %+v", left)
	}
	wantTree(t, "the mirror at the server", savedTree(t, filepath.Join(dir, "copy")), readTree(t, source))
	if said, code := git("fsck"); code != 0 && commits > 0 {
		t.Errorf("the repository: %s", said)
	}
	if said, _ := git("log", "--format=%s"); len(strings.Fields(said)) < commits {
		t.Errorf("of %d commits, %q are left", commits, said)
	}
	t.Logf("%d of 6 mirrors have ended with an error, and git has made %d of 8 commits", failed, commits)
}

// A drive goes while a program writes: it hears that, or has two seconds to end it. What it has written is in the list.
func TestSavingOnADriveThatGoesByForce(t *testing.T) {
	needDrives(t)
	e := start(t)
	dir := t.TempDir()
	id := onDisk(e, dir)
	v := e.mounted(id+":", "S:", "--name", "NAS", "--write")
	const script = `import sys
f = open(r"S:\%s", "wb", 0); f.write(b"half")
print("open", flush=True); sys.stdin.readline()
try: f.write(b" and the rest"); print("written")
except OSError as e: print(e)
try: f.close(); print("closed")
except OSError as e: print(e)`
	quick, slow := waits(t, fmt.Sprintf(script, "quick")), waits(t, fmt.Sprintf(script, "slow"))
	e.fails([]string{"python"}, "unmount", "NAS")
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		e.run("unmount", "--force", "NAS")
	}()
	time.Sleep(200 * time.Millisecond)
	if said, code := quick.goesOn(); code != 0 || !strings.Contains(said, "written") {
		t.Errorf("a program that ends what it writes: %d, %s", code, said)
	}
	<-gone
	if said, _ := slow.goesOn(); strings.Contains(said, "written") {
		t.Errorf("a program that writes after the drive has gone: %s", said)
	} else {
		t.Logf("a program that writes after the drive has gone: %s", said)
	}
	left := e.sent()
	if len(left) != 1 || left[0].Path != "slow" || left[0].State != wire.ChangeInterrupted || left[0].Size != 4 {
		t.Errorf("the list has %+v", left)
	}
	wantTree(t, "the server", savedTree(t, dir), tree{"quick": "half and the rest"})
	e.must("mount", id+":")
	e.until(v, wire.VolumeOn)
	if err := os.WriteFile(`S:\again`, []byte("again"), 0o600); err != nil {
		t.Error(err)
	}
	e.sent()
	wantTree(t, "the server", savedTree(t, dir), tree{"quick": "half and the rest", "again": "again"})
}

// When the user signs out, Windows asks the window of the engine, and waits until that has ended in good order. This does what Windows does then, as far as
// nobody has to sign out for it.
func TestSavingOnADriveAtTheEndOfASession(t *testing.T) {
	needDrives(t)
	e := start(t)
	dir := t.TempDir()
	v := e.mounted(onDisk(e, dir)+":", "S:", "--write", "--at-start")
	writes := waits(t, `import sys
for i in range(20): open(r"S:\saved %d" % i, "w").write("saved")
f = open(r"S:\open", "wb", 0); f.write(b"half")
print("open", flush=True); sys.stdin.readline()`)
	user32 := windows.NewLazySystemDLL("user32.dll")
	const queryEndSession, endSession = 0x11, 0x16
	asked := 0
	var window uintptr
	for {
		window, _, _ = user32.NewProc("FindWindowExW").Call(0, window, uintptr(unsafe.Pointer(windows.StringToUTF16Ptr("filebridge engine"))), 0)
		if window == 0 {
			break
		}
		var pid uint32
		if windows.GetWindowThreadProcessId(windows.HWND(window), &pid); int(pid) != e.process.Process.Pid {
			continue
		}
		asked++
		send := user32.NewProc("SendMessageW")
		if may, _, _ := send.Call(window, queryEndSession, 0, 0); may != 1 {
			t.Errorf("the engine says no to the end of the session: %d", may)
		}
		began := time.Now()
		send.Call(window, endSession, 1, 0)
		t.Logf("the engine has let Windows wait for %v", time.Since(began))
		break
	}
	if asked == 0 {
		t.Skip("the engine has no window here")
	}
	e.ends()
	writes.goesOn()
	e.launch()
	e.until(v, wire.VolumeOn)
	left := e.sent()
	if len(left) != 1 || left[0].Path != "open" || left[0].State != wire.ChangeInterrupted {
		t.Errorf("the list has %+v", left)
	}
	want := tree{}
	for i := range 20 {
		want[fmt.Sprint("saved ", i)] = "saved"
	}
	wantTree(t, "the server", savedTree(t, dir), want)
}

// Programs save under names that Windows does not like, and under those that only the drive has made. The server gets what is meant.
func TestSavingOnADriveUnderOddNames(t *testing.T) {
	needDrives(t)
	e := start(t)
	server := testssh.Start(t, testssh.Config{})
	for name, text := range map[string]string{"README": "first", "readme": "second", "a:b": "colon", "dot.": "dot"} {
		server.WriteFile("/"+name, text)
	}
	e.mounted(e.add(server.Options())+":", "S:", "--write")
	want := map[string]string{}
	for name, text := range map[string]string{
		`S:\readme (2)`: "2", `S:\a：b`: "a:b", `\\?\S:\dot.`: "dot.", `S:\new：1.txt`: "new:1.txt", `\\?\S:\last. `: "last. ", `\\?\S:\aux`: "aux", `S:\ReadMe`: "ReadMe", `S:\what？`: "what?",
		`S:\ünï ışık`: "ünï ışık", `S:\~$letter.docx`: "stays", `S:\Desktop.ini`: "stays", `S:\thumbs.db`: "stays", `S:\` + strings.Repeat("long", 60): "long",
	} {
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Errorf("%s: %v", name, err)
		} else if got := readFile(t, name); got != text {
			t.Errorf("%s is %q", name, got)
		}
	}
	deep := `\\?\S:` + strings.Repeat(`\a folder with a name that is not short`, 12)
	if err := errors.Join(os.MkdirAll(deep, 0o700), os.WriteFile(deep+`\deep`, []byte("deep"), 0o600)); err != nil {
		t.Errorf("a path of %d letters: %v", len(deep), err)
	} else if got := readFile(t, deep+`\deep`); got != "deep" {
		t.Errorf("at the end of a long path is %q", got)
	}
	want["a folder with a name that is not short/"+strings.Repeat("a folder with a name that is not short/", 11)+"deep"] = "deep"
	if err := os.WriteFile(`S:\a:stream`, []byte("x"), 0o600); err == nil {
		t.Error("a stream beside a file was saved")
	}
	if said, code := says(t, "cmd", "/c", "ren", `S:\what？`, "What？"); code != 0 { // only the spelling
		t.Error(said)
	}
	if left := e.sent(); len(left) > 0 {
		t.Errorf("not sent: %+v", left)
	}
	for name, text := range map[string]string{"README": "ReadMe", "readme": "2", "a:b": "a:b", "dot.": "dot.", "new:1.txt": "new:1.txt", "last. ": "last. ", "aux": "aux", "What?": "what?", "ünï ışık": "ünï ışık",
		strings.Repeat("long", 60): "long"} {
		want[name] = text
	}
	for name, text := range server.Tree("/") {
		if name = strings.TrimPrefix(name, "/"); strings.Contains(name, "trash") || strings.HasSuffix(name, "/") {
			continue
		}
		if want[name] != text {
			t.Errorf("the server has %q with %q", name, text)
		}
		delete(want, name)
	}
	if len(want) > 0 {
		t.Errorf("the server does not have %q", want)
	}
}

// The disk of this computer with what waits to be sent is nearly full. Every program hears that at once, and the good versions stay.
func TestSavingOnADriveWithoutRoom(t *testing.T) {
	needDrives(t)
	disk := filepath.Join(t.TempDir(), "small.vhd")
	diskpart := func(script string) (string, int) {
		t.Helper()
		at := filepath.Join(t.TempDir(), "script.txt")
		if err := os.WriteFile(at, []byte(script), 0o600); err != nil {
			t.Fatal(err)
		}
		return says(t, "diskpart", "/s", at)
	}
	// filebridge leaves 1 GiB of a disk free, so there is room for some 100 MiB.
	if said, code := diskpart(fmt.Sprintf("create vdisk file=\"%s\" maximum=1200 type=expandable\nselect vdisk file=\"%s\"\nattach vdisk\ncreate partition primary\nformat fs=ntfs quick\nassign letter=Q\n", disk, disk)); code != 0 {
		t.Skipf("nobody can make a small disk here: %s", said)
	}
	t.Cleanup(func() { // after the end of the engine
		if said, code := says(t, "powershell", "-NoProfile", "-c", "Dismount-DiskImage -ImagePath '"+disk+"'"); code != 0 {
			t.Error(said)
		}
	})
	e := start(t)
	e.must("engine", "stop")
	e.ends()
	spool := filepath.Join(e.dirs.State, "spool")
	if err := errors.Join(os.RemoveAll(spool), os.Mkdir(`Q:\waits`, 0o700), os.Symlink(`Q:\waits`, spool)); err != nil {
		t.Fatal(err)
	}
	e.launch()
	dir, large := t.TempDir(), filepath.Join(t.TempDir(), "large.bin")
	for _, name := range []string{"good", "other", "third"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("good"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(large, make([]byte, 300<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	e.mounted(onDisk(e, dir)+":", "S:", "--write")
	said, code := says(t, "cmd", "/c", "dir", `S:\`)
	t.Logf("dir ends with %d: %s", code, said)
	small := func() {
		t.Helper()
		if err := os.WriteFile(`S:\small`, []byte("small"), 0o600); err != nil {
			t.Errorf("a small file: %v", err)
		}
	}
	for _, c := range [][]string{
		{"cmd", "/c", "copy", "/y", large, `S:\other`},
		{"robocopy", filepath.Dir(large), `S:\new`, "/R:0", "/W:0", "/NP"},
		{"powershell", "-NoProfile", "-c", `$ErrorActionPreference = "Stop"; Copy-Item "` + large + `" S:\third`},
		{"python", "-c", `
f = open(r"S:\good", "wb", 0)
try:
    while True: f.write(b"x" * (1 << 20))
except OSError as e: print("There is not enough space on the disk" if e.errno == 28 else e); raise SystemExit(1)`},
	} {
		small()
		said, code := says(t, c[0], c[1:]...)
		if code == 0 || c[0] == "robocopy" && code < 8 || !strings.Contains(said, "enough space") {
			t.Errorf("%s, without room: %d, %s", c[0], code, said)
		}
	}
	if left := e.sent(); len(left) != 1 || left[0].State != wire.ChangeIncomplete || left[0].Path != "good" {
		t.Errorf("the list has %+v", left)
	}
	now := savedTree(t, dir)
	if now["good"] != "good" || now["small"] != "small" {
		t.Errorf("the server has %q", now)
	}
	// Those that copy delete the file with which they have begun, as on a disk. What was there is in the trash.
	kept := 0
	filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && readFile(t, path) == "good" {
			kept++
		}
		return nil
	})
	if kept != 3 {
		t.Errorf("of 3 good versions, %d are left", kept)
	}
}
