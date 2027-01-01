//go:build unix

package acceptance

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Several programs have the same file open, or go on with one that has lost its name or its place, and some of them are killed. Each sees the
// size and the content of what it has open, and nothing that was saved is lost, mixed with half a file, or open to others.
func TestVolumeWithFilesThatStayOpen(t *testing.T) {
	t.Parallel()
	if isMac {
		t.Skip("macOS tells the engine nothing of an open file, and the scripts are about what Linux tells it. See TestSave… in internal/volume/nfsfront")
	}
	const begin = `
import json, mmap, os, signal, subprocess, sys, time, urllib.request
p, there = [os.environ[root] + "/" + sys.argv[1] for root in ("M", "SERVER")]
r, rw, new, empty = os.O_RDONLY, os.O_RDWR, os.O_RDWR | os.O_CREAT | os.O_EXCL, os.O_WRONLY | os.O_TRUNC
def end(f): return os.lseek(f, 0, os.SEEK_END)
def until(is_so):
    for i in range(600):
        if is_so(): break
        time.sleep(0.05)
def states(): # of what the engine has of this file and the server has not
    ask = urllib.request.Request(os.environ["ENGINE"] + "/v1/changes", headers={"Authorization": "Bearer " + os.environ["TOKEN"]})
    with urllib.request.urlopen(ask) as all: return [c["state"] for c in json.load(all) if c["path"] == sys.argv[1] and c["state"] not in ("deleted", "kept")]
def aside(): until(lambda: "interrupted" in states()) # the kernel lets go of the file of a killed program only a moment later
def killed(does):
    child = os.fork()
    if child == 0: does(); os.kill(os.getpid(), signal.SIGKILL)
    os.waitpid(child, 0); aside()
def writer(first, then): # it does the first thing, and the second one before it is killed by what this returns
    (did, done), (goes, go) = os.pipe(), os.pipe()
    child = os.fork()
    if child == 0: w = first(); os.write(done, b"x"); os.read(goes, 1); then(w); os.kill(os.getpid(), signal.SIGKILL)
    os.read(did, 1)
    return lambda: (os.write(go, b"x"), os.waitpid(child, 0))
def content(path): # or None, also in the moment in which the server has taken the old file away and the new one has not its name yet
    try:
        with open(path) as f: return f.read()
    except FileNotFoundError: return None
def sent(text): until(lambda: content(there) == text and not states())
def says(does):
    try: print(does())
    except OSError as e: print(e.strerror)
`
	hour, young := time.Now().Add(-time.Hour), time.Now().Add(time.Hour) // a version that is not some seconds old is weak
	tests := []struct {
		name, text  string    // of the file at the server, if there is one
		at          time.Time // of that
		script, out string
		atServer    string // what it has at the end, or nothing
		left        int64  // the size of what is interrupted, or 0
	}{
		// Whoever has opened a weak version to read stays with that.
		{"young", "0123456789", young, `
f = os.open(p, r); os.read(f, 100)
w = os.open(p, rw); end(w); os.write(w, b"abc")
print(os.fstat(w).st_size, os.pread(w, 100, 0), end(w)); os.write(w, b"def")`,
			"13 b'0123456789abc' 13\n", "0123456789abcdef", 0},
		{"young and replaced", "0123456789", young, `
f = os.open(p, r); os.read(f, 100)
w = os.open(p, rw); end(w); os.write(w, b"abc")
with open(p + ".tmp", "w") as g: g.write("another one")
os.rename(p + ".tmp", p)
os.write(w, b"d"); os.utime(w, (5, 5)); print(end(w)); os.write(w, b"ef")`,
			"14\n", "another one", 0},
		{"young, and of a killed program", strings.Repeat("o", 1000), young, `
idle = os.open(p, rw); os.pwrite(idle, b"OO", 0); os.close(os.dup(idle))
g = os.open(p, rw); os.pwrite(g, b"N", 0); os.utime(g, (time.time() + 3600,) * 2); os.close(g)
sent("NO" + "o" * 998)
killed(lambda: os.write(os.open(p, empty), b"half"))
f = os.open(p, r)
print(os.fstat(f).st_size, len(open(p).read()))`,
			"1000 1000\n", "NO" + strings.Repeat("o", 998), 4},
		// What a mapping needs, the kernel keeps for everybody, so it is what the other one has written.
		{"young and mapped", strings.Repeat("o", 50_000), young, `
f = os.open(p, r); w = os.open(p, rw); end(w); os.write(w, b"n" * 20_000)
print(mmap.mmap(f, 0, mmap.MAP_PRIVATE, mmap.PROT_READ)[:] == b"o" * 50_000 + b"n" * 20_000, len(os.pread(f, 100_000, 0)), end(w)); os.write(w, b"end")`,
			"True 50000 70000\n", strings.Repeat("o", 50_000) + strings.Repeat("n", 20_000) + "end", 0},
		{"young, mapped, and saved by another program", strings.Repeat("o", 50_000), young, `
f = os.open(p, r); m = mmap.mmap(f, 0, mmap.MAP_PRIVATE, mmap.PROT_READ)
with open(p, "r+") as g: g.write("x" * 50_000 + "end")
to = os.pipe()[1]; says(lambda: os.write(to, m)); print(open(p).read().count("x"), os.stat(p).st_size)`,
			"Bad address\n50000 50003\n", strings.Repeat("x", 50_000) + "end", 0},
		{"of a killed program", strings.Repeat("o", 100_000), hour, `
idle = os.open(p, rw)
killed(lambda: os.write(os.open(p, empty), b"half"))
f = os.open(p, r)
print(os.fstat(f).st_size, len(open(p).read()))`,
			"100000 100000\n", strings.Repeat("o", 100_000), 4},
		{"saved and closed", "old", hour, `
f = os.open(p, rw); os.pwrite(f, b"the good version", 0); os.close(os.dup(f))
killed(lambda: os.write(os.open(p, empty), b"half"))`,
			"", "the good version", 4},
		{"saved after another one was killed", strings.Repeat("o", 10), hour, `
kill = writer(lambda: os.pwrite(os.open(p, rw), b"B", 0), lambda w: None)
f = os.open(p, rw); os.pwrite(f, b"A", 1); os.close(os.dup(f)); kill()
os.pwrite(f, b"A", 2); os.close(f)`,
			"", "BAAooooooo", 0},
		{"new, and of a killed program", "", hour, `
def first(): w = os.open(p, new); os.write(w, b"1" * 100_000); return w
kill = writer(first, lambda w: os.write(w, b"2" * 100_000))
f = os.open(p, r); print(len(os.read(f, 200_000)), os.fstat(f).st_size)
kill(); aside(); time.sleep(1); says(lambda: len(os.read(f, 200_000)))`,
			"100000 100000\nInput/output error\n", "", 200_000},
		{"changed in its place", strings.Repeat("o", 8192), hour, `
killed(lambda: os.pwrite(os.open(p, rw), b"N" * 4096, 0))
print(open(p).read().count("N"))
time.sleep(1.2)
print(open(p).read().count("N"))`,
			"0\n0\n", strings.Repeat("o", 8192), 8192},
		// Whoever has had it open goes along with the half, and must not bring it into what the kernel keeps for all others. It gets an error,
		// or the good file, if the kernel has not forgotten that when it was asked to.
		{"read by another program", strings.Repeat("o", 8192), hour, `
idle = os.open(p, r)
killed(lambda: os.pwrite(os.open(p, rw), b"N" * 4096, 0))
f = open(p); f.read(); os.posix_fadvise(f.fileno(), 0, 0, os.POSIX_FADV_DONTNEED)
try: print(os.pread(idle, 8192, 0).count(b"N"))
except OSError: print(0)
print(open(p).read().count("N"))`,
			"0\n0\n", strings.Repeat("o", 8192), 8192},
		{"without a name", "", hour, `
f = os.open(p, new); os.unlink(p); os.write(f, b"0123456789"); os.utime(f, (5, 5))
print(os.pread(f, 100, 0), end(f), os.lseek(f, 0, os.SEEK_DATA), os.fstat(f).st_mtime); os.lseek(f, 0, os.SEEK_END); os.write(f, b"abc")
print(os.pread(f, 100, 0)); os.fchmod(f, 0o600)
g = os.open(p, new); os.unlink(p); os.write(g, b"0123456789"); print(os.lseek(g, 0, os.SEEK_DATA))`,
			"b'0123456789' 10 0 5.0\nb'0123456789abc'\n0\n", "", 0},
		{"replaced", "", hour, `
w = os.open(p, new); os.write(w, b"0123456789")
with open(p + ".tmp", "w") as f: f.write("another one")
os.rename(p + ".tmp", p); os.fchmod(w, 0o600)
os.write(w, b"abc"); os.utime(w, (5, 5)); print(end(w)); os.write(w, b"def")
os.close(w)`,
			"13\n", "another one", 0},
		// Somebody else puts the file back that was there before a program has changed it. That is not the one that is open.
		{"put back", "the old one", hour, `
at = os.stat(there); w = os.open(p, rw); end(w); os.write(w, b", and more"); os.close(w); sent("the old one, and more")
f = os.open(p, rw); os.read(f, 100)
with open(there + ".old", "w") as g: g.write("the old one")
os.utime(there + ".old", ns=(at.st_mtime_ns,) * 2); os.rename(there + ".old", there)
until(lambda: os.stat(p).st_size == 11)
g = os.open(p, rw); time.sleep(1.2)
print(end(g), os.fstat(f).st_size, os.pread(g, 100, 0), os.pread(f, 100, 0)); os.write(g, b", again")`,
			"11 21 b'the old one' b'the old one, and more'\n", "the old one, again", 0},
		{"closed to others", "password=one", hour, `
os.chmod(p, 0o644); f = os.open(p, r); os.chmod(p, 0o600)
print(oct(os.stat(p).st_mode), oct(os.fstat(f).st_mode)); subprocess.run(["sed", "-i", "s/one/two/", p])
sent("password=two"); print(oct(os.stat(there).st_mode))`,
			"0o100600 0o100600\n0o100600\n", "password=two", 0},
		{"made anew", "public", hour, `
f = os.open(p, rw); os.unlink(p); os.umask(0o077)
with open(p, "w") as g: g.write("a secret")
sent("a secret"); says(lambda: os.fchmod(f, 0o644)); print(oct(os.stat(there).st_mode))`,
			"None\n0o100600\n", "a secret", 0},
		{"made by a rename", "public", hour, `
f = os.open(p, r); os.umask(0o077)
with open(p + ".tmp", "w") as g: g.write("a secret")
os.rename(p + ".tmp", p)
sent("a secret"); says(lambda: os.fchmod(f, 0o644)); print(oct(os.stat(there).st_mode))`,
			"None\n0o100600\n", "a secret", 0},
		{"folder made anew", "", hour, `
os.mkdir(p); f = os.open(p, r); os.rmdir(p); os.umask(0o077); os.mkdir(p)
says(lambda: os.fchmod(f, 0o755)); print(oct(os.stat(there).st_mode)); os.rmdir(p)`,
			"None\n0o40700\n", "", 0},
	}
	e, _ := startAtHome(t)
	dir := t.TempDir()
	for _, test := range tests {
		if path := filepath.Join(dir, test.name); test.text != "" {
			if err := errors.Join(os.WriteFile(path, []byte(test.text), 0o600), os.Chtimes(path, test.at, test.at)); err != nil {
				t.Fatal(err)
			}
		}
	}
	v := e.mounted(e.addTrusted(testssh.Start(t, testssh.Config{Dir: dir})), "--name", "NAS", "--write")
	engine := e.runtimeFile()
	for _, test := range tests {
		if got := sh(t, v, `export M SERVER="$3" ENGINE="$4" TOKEN="$5"; exec python3 -c "$1" "$2"`, begin+test.script, test.name, dir, engine.URL, engine.Token); got != test.out {
			t.Errorf("%s:\n%s\nwant:\n%s", test.name, got, test.out)
		}
	}
	left := map[string]int64{}
	for _, c := range e.sent() {
		if left[c.Path] = c.Size; c.State != wire.ChangeInterrupted {
			t.Errorf("a change is %s: %+v", c.State, c.Reason)
		}
	}
	atServer := texts(t, dir)
	for _, test := range tests {
		if got := atServer[test.name]; got != test.atServer {
			t.Errorf("%s: the server has %d bytes: %.30q", test.name, len(got), got)
		}
		if left[test.name] != test.left {
			t.Errorf("%s: %d bytes are interrupted, want %d", test.name, left[test.name], test.left)
		}
		delete(atServer, test.name)
	}
	for name, text := range atServer {
		if !strings.Contains(name, "replaced (conflict ") || text != "0123456789abcdef" {
			t.Errorf("the server has %s with %q", name, text)
		} else if info, err := os.Stat(filepath.Join(dir, name)); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s is not private: %v, %v", name, info, err)
		}
	}
}
