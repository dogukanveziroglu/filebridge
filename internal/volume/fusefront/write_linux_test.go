package fusefront

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
	"golang.org/x/sys/unix"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// mountTwice shows one place through two volumes. The commands have the second one as $N.
func mountTwice(t *testing.T, w writable) *server {
	t.Helper()
	w.isShared = true
	first, second := mountView(t, w), mountView(t, w)
	t.Setenv("N", second.place)
	return first
}

// said returns the questions about writing that have come since the last time, without the program.
func (w writable) said() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var all []string
	for _, q := range w.asked {
		if !strings.HasPrefix(q, "look ") && !strings.HasPrefix(q, "list ") && !strings.Contains(q, " by ") {
			all = append(all, q)
		}
	}
	w.asked = nil
	return strings.Join(all, ", ")
}

// closed waits until no file is open. The kernel tells of the end of an open file a moment later.
func (w writable) closed(t *testing.T) {
	t.Helper()
	soon(t, "all files are closed", func() bool { return w.openFiles() == 0 })
}

// python makes a command of a script. What follows it are its arguments.
func python(script string) string {
	return "python3 -c '\nimport ctypes, fcntl, mmap, os, random, signal, sys, threading, time\n" + script + "' "
}

// differs says how a read is not what it has to be: which one it was, where the first other byte is, what is around it, and how large the file is now.
const differs = `
def differs(i, got, want, size):
    at = next((n for n, (a, b) in enumerate(zip(got, want)) if a != b), min(len(got), len(want)))
    return "read %d has %d bytes, and byte %d is another one: %r in place of %r, the size is %d" % (i, len(got), at, got[max(0, at - 20):at + 40], want[max(0, at - 20):at + 40], size)
`

// mapped maps the file of the first argument, and has closed it already.
const mapped = `
libc = ctypes.CDLL(None, use_errno=True)
libc.mmap.restype, libc.mmap.argtypes = ctypes.c_void_p, [ctypes.c_void_p, ctypes.c_size_t, ctypes.c_int, ctypes.c_int, ctypes.c_int, ctypes.c_long]
f = os.open(sys.argv[1], os.O_RDWR)
page = ctypes.cast(libc.mmap(None, 4096, mmap.PROT_READ | mmap.PROT_WRITE, mmap.MAP_SHARED, f, 0), ctypes.POINTER(ctypes.c_char))
os.close(f)
`

// Which call comes when. The core knows only from these when a version is whole, and who has emptied the file.
func TestWhichCallComesWhen(t *testing.T) {
	kernelNeeds(t, 0) // or a file that was just cut is read twice
	w := newWritable()
	s := mountView(t, w)
	for _, test := range []struct{ script, want string }{
		{"echo a >$M/x", "create x, open x, flush x, write x, flush x, close x"},
		// What empties the file comes together with the open, and not later without a name.
		{"echo a >$M/x", "open x, flush x, write x, flush x, close x"},
		{"echo a >>$M/x", "open x, flush x, write x, flush x, close x"},
		// Each write waits for the disk, if the program wants that.
		{python(`f = os.open(sys.argv[1], os.O_WRONLY | os.O_DSYNC); os.write(f, b"a"); os.write(f, b"b"); os._exit(0)`) + "$M/x",
			"open x, write x, sync x, write x, sync x, flush x, close x"},
		{python(`f = os.open(sys.argv[1], os.O_WRONLY | os.O_SYNC | os.O_APPEND); os.write(f, b"a"); os._exit(0)`) + "$M/x",
			"open x, write x, sync x, flush x, close x"},
		{"cat $M/x", "open x, read x, close x"},
		// Each child closes the file, and only the last one ends it.
		{"(/bin/echo b; /bin/echo c; :) >$M/x", "open x, flush x, write x, flush x, write x, flush x, flush x, close x"},
		{"truncate -s 1 $M/x", "open x, cut x, flush x, close x"},
		{python("os.truncate(sys.argv[1], 0)") + "$M/x", "open x, flush x, close x"},
		{python("os.truncate(sys.argv[1], 9)") + "$M/x", "open x, cut x, flush x, close x"},
		{python(`f = open(sys.argv[1], "w"); f.write("a"); f.flush(); os.fsync(f.fileno()); f.close()`) + "$M/x", "open x, write x, sync x, flush x, close x"},
		// A mapping is a writer after the close of its file, until it goes.
		{python(mapped+`page[0] = b"m"`) + "$M/x", "open x, flush x, read x, write x, close x"},
		{python("d = os.open(sys.argv[1], os.O_RDONLY); os.fsync(d)") + "$M", ""},
		{"mkdir $M/d && mv $M/x $M/d/y && rm $M/d/y && rmdir $M/d", "mkdir d, rename x d/y, remove d/y, remove d"},
	} {
		w.said()
		if got := s.sh(test.script); got != "" && !strings.HasPrefix(test.script, "cat ") {
			t.Errorf("%s says %s", test.script, got)
		}
		w.closed(t)
		if got := w.said(); got != test.want {
			t.Errorf("%s\ngot:  %s\nwant: %s", test.script, got, test.want)
		}
	}
}

// Whatever programs do with a file, they see the same as on a disk: with several open files, also through two volumes, with writes at the end,
// cuts and mappings.
func TestWritingIsAsOnADisk(t *testing.T) {
	const script = `
seed, disk, *mounts = sys.argv[1:]
r = random.Random(int(seed))
print("seed", seed)
class Pair:
    def __init__(p, flags, name):
        p.flags, p.name = flags, name
        p.fds = [os.open(d + "/" + name, flags | os.O_CREAT, 0o600) for d in (disk, r.choice(mounts))]
    def both(p, how):
        a, b = how(p.fds[0]), how(p.fds[1])
        if a != b: sys.exit("%s of %s: the disk says %.80r, and the volume %.80r" % (step, p.name, a, b))
def mapped(fd):
    size = os.fstat(fd).st_size
    if size == 0: return
    m = mmap.mmap(fd, size)
    at = where % size
    old = m[at:at + 5000]
    m[at:at + len(text[:size - at])] = text[:size - at]
    if r2: m.flush()
    m.close()
    return old
names, files = ["a", "b"], []
for n in range(250):
    if len(files) < 4 and (not files or r.random() < 0.3):
        files.append(Pair(r.choice([os.O_RDWR, os.O_RDWR, os.O_RDWR | os.O_TRUNC, os.O_RDWR | os.O_APPEND]), r.choice(names)))
    p = r.choice(files)
    where, text, r2 = r.randrange(40000), bytes([r.randrange(65, 91)]) * r.choice([1, 7, 4096, 5000, 200000]), r.random() < 0.5
    step = r.choice(["pread", "pread", "pread", "pwrite", "pwrite", "append", "cut", "size", "close", "rename"] + (["map"] if len(mounts) == 1 else []))
    if step == "pread": p.both(lambda f: os.pread(f, 300000, where if r2 else 0))
    if step == "pwrite": p.both(lambda f: os.pwrite(f, text, where))
    if step == "append": p.both(lambda f: (os.lseek(f, 0, os.SEEK_END) if len(mounts) == 1 else 0, os.write(f, text) if p.flags & os.O_APPEND or len(mounts) == 1 else 0))
    if step == "cut": p.both(lambda f: os.ftruncate(f, where))
    if step == "size": p.both(lambda f: os.fstat(f).st_size)
    if step == "map": p.both(mapped)
    if step == "close": files.remove(p); p.both(os.close)
    if step == "rename":
        for d in disk, r.choice(mounts): os.rename(d + "/a", d + "/c"); os.rename(d + "/b", d + "/a"); os.rename(d + "/c", d + "/b")
        for q in files: q.name = {"a": "b", "b": "a"}[q.name]
    if len(mounts) > 1: time.sleep(0)
for p in files: p.both(os.close)
for name in names:
    a, b = [open(d + "/" + name, "rb").read() for d in (disk, mounts[0])]
    if a != b: sys.exit("at the end %s has %d bytes on the disk and %d in the volume" % (name, len(a), len(b)))
print("the same")`
	w := newWritable()
	s := mountView(t, w)
	for seed := range 15 {
		s.sh("mkdir -p disk; for d in disk $M; do : >$d/a; : >$d/b; done")
		s.want(python(script)+fmt.Sprint(seed, " disk $M"), fmt.Sprintf("seed %d\nthe same", seed))
	}
	w.closed(t)
	for name, text := range map[string]string{"a": w.text("a"), "b": w.text("b")} {
		if onDisk, err := os.ReadFile(filepath.Join(filepath.Dir(s.place), "disk", name)); err != nil || string(onDisk) != text {
			t.Errorf("%s has %d bytes on the disk and %d in the core", name, len(onDisk), len(text))
		}
	}
}

// Each volume has its own idea of the end of a file. No line of anybody may be lost for that.
func TestTwoVolumesAppend(t *testing.T) {
	w := newWritable()
	s := mountTwice(t, w)
	s.sh(`echo first >$M/log`)
	const lines = 200
	s.sh(`for n in 1 2 3 4; do v=$M; [ $((n % 2)) = 0 ] && v=$N; (i=0; while [ $i -lt ` + fmt.Sprint(lines) + ` ]; do echo "$n-$i"; i=$((i+1)); done >>$v/log) & done; wait`)
	seen := map[string]int{}
	for line := range strings.Lines(w.text("log")) {
		seen[strings.TrimSpace(line)]++
	}
	for n := 1; n <= 4; n++ {
		for i := range lines {
			if line := fmt.Sprintf("%d-%d", n, i); seen[line] != 1 {
				t.Errorf("the line %s is there %d times", line, seen[line])
			}
		}
	}
	if len(seen) != 4*lines+1 {
		t.Errorf("the file has %d different lines", len(seen))
	}
	soon(t, "both volumes show the same file", func() bool { return s.sh("sha256sum <$M/log") == s.sh("sha256sum <$N/log") })
	// Nor what a program appends that has said so only when the file was open, or not any more.
	s.want(python(`
name = sys.argv[1] + "/other"
f = os.open(name, os.O_RDWR | os.O_CREAT)
g = os.open(sys.argv[2] + "/other", os.O_WRONLY | os.O_APPEND)
os.write(f, b"one,")
os.write(g, b"two,")
fcntl.fcntl(f, fcntl.F_SETFL, os.O_APPEND)
os.write(f, b"three,")
os.write(g, b"four,")
fcntl.fcntl(f, fcntl.F_SETFL, 0)
os.pwrite(f, b"ONE", 0)
fcntl.fcntl(g, fcntl.F_SETFL, 0)
os.pwrite(g, b"TWO", 4)
os.fsync(f)`)+`$M $N`, "")
	if got := w.text("other"); got != "ONE,TWO,three,four," {
		t.Errorf("the file has %q", got)
	}
	// Whoever reads at the end of what it has written must not get what the kernel believes to be there.
	soon(t, "both volumes show the whole file", func() bool { return s.sh("cat $M/other") == s.sh("cat $N/other") && s.sh("wc -c <$M/other") == "19" })
	w.closed(t)
}

// A program that has written reads the file as it is. That is more than the kernel believes to know: its line went to another place, or
// somebody else has changed what is beside it, in the same moment and with the same size. One of those that read has it open since before that,
// and gets it from the cache.
func TestReadAfterAWrite(t *testing.T) {
	w := newWritable("log")
	s := mountTwice(t, w)
	s.want(python(differs+`
reader, want, wrong = os.open(sys.argv[1] + "/log", os.O_RDONLY), b"content of log", 0
here, there = [os.open(d + "/log", os.O_RDWR | os.O_APPEND) for d in sys.argv[1:]]
def reads(f):
    got = os.pread(f, len(want) + 100, 0)
    if got == want: return 0
    if not wrong: print(differs(i, got, want, os.fstat(f).st_size))
    return 1
for i in range(3000):
    for f, name in (there, b"there"), (here, b"here"):
        line = b"%s %d\n" % (name, i); os.write(f, line); want += line
    wrong += reads([here, reader][i % 2])
here, there = [os.open(d + "/log", os.O_RDWR) for d in sys.argv[1:]]
want = bytearray(want)
for i in range(3000):
    for f in there, here:
        at = random.randrange(len(want) - 10); os.pwrite(f, b"%010d" % i, at); want[at:at + 10] = b"%010d" % i
    wrong += reads([here, reader][i % 2])
print(wrong)`)+"$M $N", "0")
	// Nor does somebody who reads all the time ever get anything but the beginning of the file, also while others only look at it. The kernel takes
	// the new size first, and forgets the end of the file that it knows a moment later. Whoever gets that has zeros in place of the last lines.
	s.want(python(differs+`
name, got, sizes, isOver = "/other", [], {}, False
open(sys.argv[1] + name, "w").close()
def append(place, who):
    f = os.open(place + name, os.O_WRONLY | os.O_APPEND)
    for i in range(3000): os.write(f, b"%s %d\n" % (who, i))
def read():
    last, f = b"", os.open(sys.argv[1] + name, os.O_RDONLY)
    while not isOver:
        now = os.pread(f, 1 << 20, 0)
        if not now.startswith(last) or b"\0" in now: sizes[len(got)] = os.fstat(f).st_size
        got.append(now)
        last = now
def look():
    while not isOver: os.stat(sys.argv[1] + name)
all = [threading.Thread(target=append, args=[d, n]) for d, n in zip(sys.argv[1:] * 2, [b"a", b"b", b"c", b"d"])] + [threading.Thread(target=t) for t in (read, look, look)]
for t in all: t.start()
for t in all[:4]: t.join()
isOver = True
for t in all: t.join()
whole = os.pread(os.open(sys.argv[1] + name, os.O_RDWR | os.O_APPEND), 1 << 20, 0)
wrong = [i for i, g in enumerate(got) if not whole.startswith(g)]
for i in wrong[:5]: print(differs(i, got[i], whole[:len(got[i])], sizes.get(i, -1)), "and those beside it have", [len(g) for g in got[max(0, i - 2):i + 3]])
print(whole.count(b"\n"), len(wrong))`)+"$M $N", "12000 0")
}

// Whoever opens a file that grows gets it without the cache of the kernel, and has no zeros at its end. And a line that a program appends goes
// through the cache, if nobody can write through another volume: then somebody who had the file open before has none either, or hardly ever.
func TestOpenOfAFileThatGrows(t *testing.T) {
	reads, writes, appends := volume.Access{}, volume.Access{Write: true}, volume.Access{Write: true, Append: true}
	for name, test := range map[string]struct {
		isShared, isHere bool
		isRead           bool // at this moment
		others           []*open
		line             time.Duration // how long ago somebody has added one with an open file of his own
		how              volume.Access
		want             bool
	}{
		"somebody reads":                              {how: reads},
		"somebody reads what is written":              {how: reads, isHere: true, others: []*open{{how: writes}}},
		"somebody reads what another one appends to":  {how: reads, isHere: true, others: []*open{{how: reads}, {how: appends}}, want: true},
		"somebody reads after a line":                 {how: reads, line: 10 * time.Second, want: true},
		"somebody reads long after a line":            {how: reads, line: 2 * time.Minute},
		"somebody writes":                             {how: writes, isHere: true},
		"somebody appends":                            {how: appends, isHere: true},
		"somebody writes while others read":           {how: writes, isHere: true, isRead: true, want: true},
		"somebody appends while others read":          {how: appends, isHere: true, isRead: true},
		"in two volumes, somebody reads":              {how: reads, isShared: true},
		"in two volumes, somebody reads what is here": {how: reads, isShared: true, isHere: true, want: true},
		"in two volumes, somebody writes":             {how: writes, isShared: true, isHere: true},
		"in two volumes, somebody appends":            {how: appends, isShared: true, isHere: true, want: true},
	} {
		w := newWritable("x")
		w.isShared = test.isShared
		x := w.files["x"].node
		i := newTree(w, "v_test").inode(x)
		i.tree.mapsAll.Store(true)
		if test.line > 0 {
			f, err := w.OpenFor(t.Context(), x, appends, volume.Program{})
			if err != nil {
				t.Fatal(err)
			}
			o, _ := i.newOpen(f, appends, volume.Program{})
			o.Release(t.Context())
			i.appended = i.appended.Add(-test.line)
		}
		i.open, x.IsHere = test.others, test.isHere
		if test.isRead {
			i.reads.Add(1)
		}
		if got := i.cache(x, test.how)&fuse.FOPEN_DIRECT_IO != 0; got != test.want {
			t.Errorf("%s: without the cache is %v", name, got)
		}
	}
}

// Somebody has had the file open before it began to grow, and the kernel has its end in the cache. While he reads, nobody else may make the
// kernel take another size. So each answer has a moment for itself.
func TestAnswersAboutAFileThatGrows(t *testing.T) {
	defer func(was time.Duration) { settles = was }(settles)
	settles = 20 * time.Millisecond
	for name, test := range map[string]struct {
		isShared, isOld bool
		how             volume.Access
		want            bool
	}{
		"there is another volume":              {isShared: true, want: true},
		"there is none":                        {},
		"nobody has written":                   {isShared: true, isOld: true},
		"only somebody who writes has it open": {isShared: true, how: volume.Access{Write: true}},
	} {
		w := newWritable("x")
		w.isShared = test.isShared
		x := w.files["x"].node
		f, err := w.OpenFor(t.Context(), x, volume.Access{Write: !test.isOld}, volume.Program{})
		if err != nil {
			t.Fatal(err)
		}
		i := newTree(w, "v_test").inode(x)
		i.open = []*open{{inode: i, how: test.how, file: f}}
		begun, waited := time.Now(), make(chan bool)
		for thread := range uint32(4) {
			go func() {
				waited <- i.takesTurn(fuse.NewContext(t.Context(), &fuse.Caller{Pid: thread + 1}))
			}()
		}
		for range 4 {
			if got := <-waited; got != test.want {
				t.Errorf("%s: it has a moment for itself: %v", name, got)
			}
		}
		if took := time.Since(begun); test.want && took < 3*settles {
			t.Errorf("%s: four answers have gone out within %s", name, took)
		}
	}
}

// Somebody has just looked at a file, and then a program saves it through another volume. Whoever opens it now gets all of it, however it reads.
func TestReadAfterAWriteElsewhere(t *testing.T) {
	w := newWritable("log")
	s := mountTwice(t, w)
	s.want(python(`
here, there = [d + "/log" for d in sys.argv[1:]]
def mapped(f):
    m = mmap.mmap(f, os.fstat(f).st_size, prot=mmap.PROT_READ)
    return m[:]
ways = {"fstat": lambda f: os.read(f, os.fstat(f).st_size), "lseek": lambda f: os.pread(f, os.lseek(f, 0, os.SEEK_END), 0), "mmap": mapped, "read": lambda f: os.read(f, 10000)}
for change in "ab", "wb":
    for name, way in ways.items():
        for i in range(10):
            os.stat(here); open(here, "rb").read()
            with open(there, change) as f: f.write(b"%s %d\n" % (name.encode() * (10 - i), i))
            with open(there, "rb") as f: want = f.read()
            f = os.open(here, os.O_RDONLY)
            got = way(f)
            os.close(f)
            if got != want: print(change, name, i, len(got), "bytes of", len(want))`)+"$M $N", "")
}

// A mapping is written by the kernel, at a time of its own and through any open file, also through one that writes at the end.
func TestMappedFilesAreWritten(t *testing.T) {
	w := newWritable()
	s := mountView(t, w)
	for _, isWeak := range []bool{false, true} {
		w.put("x", strings.Repeat("a", 10000))
		w.change("x", func(x *thing) { x.node.IsWeak = isWeak })
		time.Sleep(remembered)
		s.want(python(`
f, g = os.open(sys.argv[1], os.O_RDWR), os.open(sys.argv[1], os.O_WRONLY | os.O_APPEND)
m = mmap.mmap(f, 10000)
m[5000:5003] = b"map"
os.write(g, b"end")
m[0:3] = b"map"
print(open(sys.argv[1]).read()[:4])
m.flush()
m[9000:9003] = b"map"`)+"$M/x", "mapa")
		w.closed(t)
		text := w.text("x")
		if len(text) != 10003 || text[:4] != "mapa" || text[5000:5004] != "mapa" || text[9000:9004] != "mapa" || text[10000:] != "end" {
			t.Errorf("weak: %v: the file has %d bytes: %.10q %.10q %.10q", isWeak, len(text), text, text[5000:], text[9000:])
		}
	}
	w.put("only", "content")
	s.want(python(`
f = os.open(sys.argv[1], os.O_RDWR | os.O_APPEND)
m = mmap.mmap(f, 7)
m[0:3] = b"map"
m.flush()
os.write(f, b"end")`)+"$M/only", "")
	if got := w.text("only"); got != "maptentend" {
		t.Errorf("the file has %q", got)
	}
	// The same if the file has lost its name, so that nobody can open it once more.
	s.want(python(`
f = os.open(sys.argv[1], os.O_RDWR | os.O_APPEND | os.O_CREAT)
os.write(f, b"content")
m = mmap.mmap(f, 7)
os.unlink(sys.argv[1])
m[0:3] = b"map"
m.flush()
os.write(f, b"end")
fcntl.fcntl(f, fcntl.F_SETFL, 0)
os.pwrite(f, b"C", 3)
print(os.pread(f, 100, 0).decode())
os.close(f)`)+"$M/gone", "mapCentend")
	// Nobody waits for such a write, so its error comes with the next call that does.
	w.fail("write only")(volume.ErrFull)
	s.want(python(`
for way in lambda m, f: m.flush(), lambda m, f: os.fsync(f), lambda m, f: os.close(f):
    f = os.open(sys.argv[1], os.O_RDWR)
    m = mmap.mmap(f, 7)
    m[0:3] = b"MAP"
    try: way(m, f); print("a success")
    except OSError as e: print(e.strerror)`)+"$M/only", strings.TrimSpace(strings.Repeat("No space left on device\n", 3)))
}

// A program that is ended has not said that its file is whole. The core must hear of that, or half a file takes the place of a good one.
func TestHalfAFileIsNotWhole(t *testing.T) {
	w := newWritable()
	s := mountView(t, w)
	write := func(flags, end string) string {
		return python(`f = os.open(sys.argv[1], os.O_RDWR | os.O_CREAT | `+flags+`)
os.write(f, b"half")
`+end) + "$M/x"
	}
	for _, test := range []struct{ name, script, want string }{
		{"KILL", write("os.O_TRUNC", "os.kill(os.getpid(), signal.SIGKILL)"), "abandon"},
		{"TERM", write("os.O_TRUNC", "os.kill(os.getpid(), signal.SIGTERM)"), "abandon"},
		{"a mistake in the program", write("0", "os.abort()"), "abandon"},
		{"KILL while a thread is at work", write("0", "threading.Thread(target=time.sleep, args=[100]).start(); os.kill(os.getpid(), signal.SIGKILL)"), "abandon"},
		// It could be a log, and what was there before is all in it.
		{"KILL of a program that appends", write("os.O_APPEND", "os.kill(os.getpid(), signal.SIGKILL)"), "close"},
		{"KILL of one that appends, and has cut the file before", write("os.O_APPEND", "os.ftruncate(f, 1); os.kill(os.getpid(), signal.SIGKILL)"), "abandon"},
		{"KILL of one that empties the file and appends", write("os.O_APPEND | os.O_TRUNC", "os.kill(os.getpid(), signal.SIGKILL)"), "abandon"},
		{"KILL after the close", write("os.O_TRUNC", "os.close(f); os.kill(os.getpid(), signal.SIGKILL)"), "close"},
		{"KILL without a write", python(`f = os.open(sys.argv[1], os.O_RDWR); os.kill(os.getpid(), signal.SIGKILL)`) + "$M/x", "close"},
		// The kernel does not say who had the last mapping. Then the good file is in the trash.
		{"KILL after the close of a mapped file", python(mapped+`page[0] = b"m"; os.kill(os.getpid(), signal.SIGKILL)`) + "$M/x", "close"},
		{"KILL of a reader", python(`f = open(sys.argv[1]).read(); os.kill(os.getpid(), signal.SIGKILL)`) + "$M/x", "close"},
		{"an exit with an error", write("os.O_TRUNC", "os._exit(1)"), "close"},
		{"another program goes on, and says when it is whole", python(`
r, w = os.pipe()
child = os.fork()
if child == 0: os.read(r, 1); os.write(os.open(sys.argv[1], os.O_RDWR), b"half"); os.kill(os.getpid(), signal.SIGKILL)
f = os.open(sys.argv[1], os.O_RDWR); os.write(f, b"a"); os.write(w, b"x"); os.waitpid(child, 0)
time.sleep(0.2); os.write(f, b"b")`) + "$M/x", "close"},
		// For the core, what the shell has written is whole then, and only the half comes after it.
		{"another program has closed it before, and has it still open", `exec 3<>$M/x; echo a >&3; ` + write("0", "os.kill(os.getpid(), signal.SIGKILL)"), "abandon"},
		{"a child is ended, and the shell goes on", `(` + python(`os.write(1, b"x"); os.kill(os.getpid(), signal.SIGKILL)`) + `; echo rest) >$M/x`, "close"},
	} {
		s.sh("echo good >$M/x")
		w.closed(t)
		w.said()
		s.sh(test.script)
		w.closed(t)
		said := w.said()
		if strings.Contains(said, "abandon x") != (test.want == "abandon") {
			t.Errorf("%s: %s", test.name, said)
		}
	}
}

// The kernel lets go of the file of a killed program only a moment later, and another program can have saved it by then. That one has said
// that its file is whole.
func TestSavedAfterAnotherProgramWasKilled(t *testing.T) {
	was := beforeRelease
	t.Cleanup(func() { beforeRelease, beforeAbandon = was, nil })
	const killed = `
def killer(flags): # before the others open the file, because a child closes what it has got from them
    (r, w), child = os.pipe(), os.fork()
    if child == 0: os.read(r, 1); os.write(os.open(sys.argv[1], os.O_RDWR | flags), b"half"); os.kill(os.getpid(), signal.SIGKILL)
    return lambda: (os.write(w, b"x"), os.waitpid(child, 0))
`
	for name, test := range map[string]struct {
		script      string
		isAbandoned bool
	}{
		"nobody else": {`kill = killer(os.O_TRUNC); kill()`, true},
		"nobody, because the other one was killed too": {`
os.setpgid(0, 0); signal.signal(signal.SIGTERM, signal.SIG_IGN)
(r, w), children = os.pipe(), []
for i in range(2):
    children.append(os.fork())
    if children[i] == 0: signal.signal(signal.SIGTERM, signal.SIG_DFL); os.write(os.open(sys.argv[1], os.O_RDWR), b"half"); os.write(w, b"x"); time.sleep(100)
os.read(r, 1); os.read(r, 1); os.killpg(0, signal.SIGTERM)
for child in children: os.waitpid(child, 0)`, true},
		"by one that had closed it, and writes once more": {`kill = killer(0); f = os.open(sys.argv[1], os.O_RDWR); os.write(f, b"a"); os.close(os.dup(f)); kill(); os.write(f, b"b"); os.close(f)`, false},
		"by one that had not closed it":                   {`kill = killer(0); f = os.open(sys.argv[1], os.O_RDWR); os.write(f, b"a"); kill(); os.close(f)`, false},
		"by one that begins anew":                         {`kill = killer(os.O_TRUNC); kill(); f = os.open(sys.argv[1], os.O_RDWR | os.O_TRUNC); os.write(f, b"whole"); os.close(f)`, false},
		"by one that empties it":                          {`kill = killer(0); kill(); os.truncate(sys.argv[1], 0)`, false},
		// Then half a file would be in what the others get.
		"by one that had closed it, and does nothing more": {`kill = killer(0); f = os.open(sys.argv[1], os.O_RDWR); os.write(f, b"a"); os.close(os.dup(f)); kill(); os.close(f)`, true},
		"by one that adds something to the half":           {`kill = killer(os.O_TRUNC); kill(); f = os.open(sys.argv[1], os.O_RDWR | os.O_APPEND); os.write(f, b"more"); os.close(f)`, true},
	} {
		for _, isDiskSlow := range []bool{false, true} { // then the kernel says it at once, and the core needs long
			t.Run(fmt.Sprintf("%s, slow disk: %t", name, isDiskSlow), func(t *testing.T) {
				w := newWritable("x")
				release := make(chan struct{})
				var held atomic.Int32
				holds := func() {
					held.Add(1)
					<-release
				}
				beforeRelease, beforeAbandon = was, holds
				if !isDiskSlow {
					beforeRelease, beforeAbandon = func(o *open) {
						if o.isLeft.Load() {
							holds()
						}
					}, nil
				}
				s := mountView(t, w)
				s.want(python(killed+test.script)+"$M/x", "")
				soon(t, "all others have closed it", func() bool { n := held.Load(); return n > 0 && w.openFiles() == int(n) })
				close(release)
				w.closed(t)
				if said := w.said(); strings.Contains(said, "abandon x") != test.isAbandoned {
					t.Error(said)
				}
			})
		}
	}
}

// Who writes is a process, whichever of its threads asks, and the same number can be another process later.
func TestWhoAsks(t *testing.T) {
	if programOf(0) != (volume.Program{}) || programOf(1<<30) != (volume.Program{}) {
		t.Error("a program that nobody can see has a number")
	}
	w := newWritable()
	s := mountView(t, w)
	pid := s.sh(python(`
threading.Thread(target=lambda: open(sys.argv[1], "w").close()).start()
print(os.getpid())`) + "$M/x")
	w.mu.Lock()
	if !slices.Contains(w.asked, "open x by "+pid) {
		t.Errorf("the process was %s: %q", pid, w.asked)
	}
	w.mu.Unlock()
	m := newMemory("x") // in which programs can only read
	pid = mountView(t, m).sh(python(`
threading.Thread(target=lambda: open(sys.argv[1]).close()).start()
print(os.getpid())`) + "$M/x")
	m.mu.Lock()
	if len(m.openers) != 1 || fmt.Sprint(m.openers[0].PID) != pid || m.openers[0].Start.IsZero() {
		t.Errorf("the process was %s: %+v", pid, m.openers)
	}
	m.mu.Unlock()

	before := time.Now()
	c := s.command("sleep", "100")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer c.Wait()
	defer c.Process.Kill()
	is := programOf(uint32(c.Process.Pid))
	if is.PID != c.Process.Pid || is.Start.Before(before.Add(-2*tick)) || is.Start.After(time.Now().Add(2*tick)) || is != programOf(uint32(c.Process.Pid)) {
		t.Errorf("the program is %+v, and was started after %s", is, before)
	}
}

// What a program gets for each error, at each step.
func TestErrorsOfWriting(t *testing.T) {
	w := newWritable("x", "x0", "x1", "x2", "x3", "x4", "x5", "x6", "x7", "dir/a", "empty/")
	s := mountView(t, w)
	for _, test := range []struct {
		err  error
		want syscall.Errno
		text string
	}{
		{fmt.Errorf("a: %w", volume.ErrFull), syscall.ENOSPC, "No space left on device"},
		{fmt.Errorf("%w: %w", volume.ErrMissing, volume.ErrFull), syscall.EIO, "Input/output error"},
		{fmt.Errorf("a: %w", volume.ErrName), syscall.EPERM, "Operation not permitted"},
		{fmt.Errorf("a: %w", volume.ErrNotEmpty), syscall.ENOTEMPTY, "Directory not empty"},
		{fmt.Errorf("a: %w", errors.ErrUnsupported), syscall.EOPNOTSUPP, "Operation not supported"},
		{fmt.Errorf("a: %w", volume.ErrElsewhere), syscall.EXDEV, "Invalid cross-device link"},
		{wire.Errorf(wire.CodeInUse, "x"), syscall.EBUSY, "Device or resource busy"},
		{wire.Errorf(wire.CodeExists, "x"), syscall.EEXIST, "File exists"},
		{wire.Errorf(wire.CodeCannotWrite, "x"), syscall.EROFS, "Read-only file system"},
		{wire.Errorf(wire.CodeRemoteTimeout, "x"), syscall.ETIMEDOUT, "Connection timed out"},
	} {
		if errno(test.err) != test.want {
			t.Errorf("%v: got %v", test.err, errno(test.err))
		}
		var script, want strings.Builder
		for n, does := range [][2]string{
			{"create new", `os.open("new", os.O_CREAT | os.O_WRONLY)`}, {"open x0", `os.open("x0", os.O_WRONLY)`}, {"mkdir new", `os.mkdir("new")`},
			{"remove x1", `os.unlink("x1")`}, {"remove empty", `os.rmdir("empty")`}, {"rename x2 y", `os.rename("x2", "y")`},
			{"cut x3", `os.truncate("x3", 3)`}, {"time x4", `os.utime("x4", (1, 1))`}, {"write x5", `os.write(os.open("x5", os.O_WRONLY), b"x")`},
			{"write x5", `os.write(os.open("x5", os.O_WRONLY | os.O_APPEND), b"x")`}, {"sync x6", `os.fsync(os.open("x6", os.O_WRONLY))`},
			// The error of the disk comes with the close, and only there.
			{"flush x7", `os.close(os.open("x7", os.O_WRONLY))`},
		} {
			w.fail(does[0])(test.err)
			fmt.Fprintf(&script, "\ntry: %s\nexcept OSError as e: print(%d, e.strerror)", does[1], n)
			fmt.Fprintf(&want, "%d %s\n", n, test.text)
		}
		s.want(python("os.chdir(sys.argv[1])"+script.String())+"$M", strings.TrimSpace(want.String()))
	}
	w.mu.Lock()
	clear(w.fails)
	w.mu.Unlock()
	// Links, devices and attributes are not there, and what tar and cp set besides is accepted.
	s.want(python(`
os.chdir(sys.argv[1])
for how in (lambda: os.link("x", "l"), lambda: os.symlink("x", "l"), lambda: os.mkfifo("l"), lambda: os.setxattr("x", "user.a", b"1"),
	lambda: os.open(".", os.O_TMPFILE | os.O_WRONLY), lambda: os.posix_fallocate(os.open("x", os.O_WRONLY), 0, 9000), lambda: os.fsync(os.open(".", os.O_RDONLY)),
	lambda: os.utime("dir", (1, 1)), lambda: os.chmod("x", 0o644), lambda: os.chmod("dir", 0o700), lambda: os.chown("x", os.getuid(), os.getgid())):
	try: how(); print("fine")
	except OSError as e: print(e.strerror)
libc = ctypes.CDLL(None, use_errno=True)
print(libc.renameat2(-100, b"x", -100, b"dir", 2), os.strerror(ctypes.get_errno()))
print(libc.renameat2(-100, b"x", -100, b"dir", 1), os.strerror(ctypes.get_errno()))
print(oct(os.stat("dir").st_mode), os.access("x", os.R_OK | os.W_OK), os.access("x", os.X_OK), os.access("dir", os.W_OK | os.X_OK))`)+"$M",
		strings.Repeat("Operation not supported\n", 5)+strings.Repeat("fine\n", 6)+"-1 Invalid argument\n-1 File exists\n0o40770 True False True")
	// The kernel looks first whether a new name is there, but somebody can be faster.
	for question, script := range map[string]string{
		"rename x new": `
libc = ctypes.CDLL(None, use_errno=True)
print(libc.renameat2(-100, b"x", -100, b"new", 1), os.strerror(ctypes.get_errno()), open("new").read())`,
		"create new2": `
try: os.open("new2", os.O_CREAT | os.O_EXCL | os.O_WRONLY)
except OSError as e: print(-1, e.strerror, open("new2").read())`,
	} {
		release := w.hold(question)
		go func() {
			<-w.waiting
			w.put(question[strings.LastIndex(question, " ")+1:], "of somebody else")
			release()
		}()
		s.want(python("os.chdir(sys.argv[1])"+script)+"$M", "-1 File exists of somebody else")
	}
	s.want(`cp /bin/true $M/program && chmod 700 $M/program; $M/program 2>&1 | grep -o "Permission denied"`, "Permission denied")
}

// The kernel insists by itself after one error, and what somebody else has saved would be gone. The program has to be the one who insists.
func TestChangedReachesTheProgram(t *testing.T) {
	w := newWritable("x", "empty/")
	s := mountView(t, w)
	for question, script := range map[string]string{"remove x": "rm $M/x", "rename x y": "mv $M/x $M/y", "remove empty": "rmdir $M/empty"} {
		w.said()
		w.fail(question)(wire.Errorf(wire.CodeChanged, "x"))
		s.want(script+` 2>&1 | grep -o "Device or resource busy"`, "Device or resource busy")
		if n := w.count(question); n != 1 {
			t.Errorf("%s: the core was asked %d times", script, n)
		}
	}
	// For an open it has to insist, because that gets the new file.
	w.said()
	w.fail("create new")(wire.Errorf(wire.CodeChanged, "x"))
	s.want(`(echo x >$M/new) 2>&1 | grep -o "Stale file handle"`, "Stale file handle")
	if n := w.count("create new"); n != 2 {
		t.Errorf("the core was asked %d times", n)
	}
}

// Whatever a program waits for, KILL ends it. Only a close waits for the disk of this computer, and nothing else there can hang.
func TestEndedWriterIsGone(t *testing.T) {
	for question, script := range map[string]string{
		"create new": "echo x >$M/new", "open x": "echo x >$M/x", "write x": "exec /bin/echo x >$M/x", "mkdir new": "exec mkdir $M/new",
		"remove x": "exec rm $M/x", "remove empty": "exec rmdir $M/empty", "rename x y": "exec mv $M/x $M/y", "cut x": "exec truncate -s 3 $M/x",
		"time x": "exec touch -d 2020-01-01 -c $M/x", "own time y": "exec " + python(`f = os.open(sys.argv[1], os.O_RDWR | os.O_CREAT); os.write(f, b"y"); os.utime(f, (5, 5))`) + "$M/y",
	} {
		t.Run(question, func(t *testing.T) {
			t.Parallel()
			w := newWritable("x", "empty/")
			s := mountView(t, w)
			defer w.hold(question)()
			c := s.command("sh", "-c", script)
			if err := c.Start(); err != nil {
				t.Fatal(err)
			}
			<-w.waiting
			c.Process.Kill()
			ends(t, c)
			soon(t, "the core hears of it", func() bool { return w.isBroken(question) })
			w.closed(t)
		})
	}
}

// When the mount has gone, nobody says any more whether a file is whole. The front takes the dead folder away, and can hear only after that
// that nothing is asked any more, because one of the questions still waits for its answer.
func TestFilesOfAMountThatHasGone(t *testing.T) {
	for _, isLate := range []bool{false, true} {
		w := newWritable("read", "written")
		s := mountView(t, w)
		answer := w.hold("look silent")
		c := s.command("sh", "-c", python(`
os.chdir(sys.argv[1])
files = open("read"), open("written", "r+"), open("new", "w")
for f in files[1:]: f.write("half"); f.flush()
# A child has closed this one already, and its shell goes on.
shell = os.open("shell", os.O_CREAT | os.O_WRONLY)
if os.fork() == 0: os.write(shell, b"half"); os.close(shell); os._exit(0)
os.wait()
threading.Thread(target=os.path.exists, args=("silent",)).start()
print("open", flush=True)
time.sleep(1000)`)+"$M")
		out, _ := c.StdoutPipe()
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(out, make([]byte, len("open"))); err != nil {
			t.Fatal(err)
		}
		if question := <-w.waiting; question != "look silent" {
			t.Fatal(question)
		}
		if !isLate {
			answer()
		}
		number := s.Number()
		if !cut(number) {
			t.Fatal("the connection cannot be cut")
		}
		soon(t, "the folder is taken away", func() bool {
			all, err := find(func(e entry) bool { return e.number == number })
			return err == nil && len(all) == 0
		})
		answer()
		w.closed(t)
		if w.count("flush shell") != 1 || w.count("abandon shell") != 1 || w.count("abandon written") != 1 || w.count("abandon new") != 1 || w.count("close written") != 0 {
			t.Errorf("late: %t, asked: %q", isLate, w.asked)
		}
		c.Process.Kill()
		c.Wait()
	}
}

// After an unmount by force, a program goes on with what it has open. Its file is as whole as any other one, also if the mount goes right
// after the last close, before the kernel has said that the file is closed.
func TestUnmountRightAfterASave(t *testing.T) {
	for n := range 40 {
		isForced := n%2 == 0
		w := newWritable("x")
		s := mountView(t, w)
		c := s.command("sh", "-c", python(`
f = os.open(sys.argv[1], os.O_WRONLY | os.O_TRUNC)
print("open", flush=True)
sys.stdin.readline()
os.write(f, b"whole"); os.fsync(f); os.close(f)
print("saved", flush=True)`)+"$M/x")
		in, _ := c.StdinPipe()
		out, _ := c.StdoutPipe()
		said := bufio.NewReader(out)
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		if line, err := said.ReadString('\n'); line != "open\n" {
			t.Fatal(line, err)
		}
		if err := s.Unmount(false); wire.CodeOf(err) != wire.CodeInUse {
			t.Errorf("without force: %v", err)
		}
		if isForced {
			if err := s.Unmount(true); err != nil {
				t.Fatal(err)
			}
		}
		fmt.Fprintln(in)
		if line, err := said.ReadString('\n'); line != "saved\n" {
			t.Fatal(line, err)
		}
		if !isForced {
			soon(t, "it is unmounted", func() bool { return s.Unmount(false) == nil })
		}
		soon(t, "the front has ended", func() bool { return isClosed(s.Ended()) })
		c.Wait()
		if w.text("x") != "whole" || w.count("close x") != 1 || w.count("abandon x") != 0 || w.openFiles() != 0 {
			t.Fatalf("forced: %v: the file has %q: %q", isForced, w.text("x"), w.asked)
		}
	}
}

// The engine is killed while a program writes. What the program has not seen on the disk is an error for it, and never a success.
func TestWriterOfADeadEngine(t *testing.T) {
	f := testFront(t)
	place := newPlace(t)
	e := startEngine(t, place, "FRONT_TEST_WRITES=1")
	s := &server{t: t, front: f, place: place}
	c := s.command("sh", "-c", python(`
files = [os.open(sys.argv[1] + name, os.O_CREAT | os.O_WRONLY) for name in ("/x", "/y", "/z")]
for f in files: os.write(f, b"x")
print("written", flush=True)
sys.stdin.readline()
for does in lambda: os.write(files[0], b"x"), lambda: os.fsync(files[1]), lambda: os.close(files[2]):
    try: does(); print("a success")
    except OSError as e: print(e.strerror)`)+"$M")
	in, _ := c.StdinPipe()
	out, _ := c.StdoutPipe()
	said := bufio.NewReader(out)
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	if line, err := said.ReadString('\n'); line != "written\n" {
		t.Fatal(line, err)
	}
	e.c.Process.Kill()
	<-e.gone
	fmt.Fprintln(in)
	if rest, err := io.ReadAll(said); err != nil || string(rest) != strings.Repeat("Transport endpoint is not connected\n", 3) {
		t.Errorf("the program has got %q", rest)
	}
	c.Wait()
}

// A file that programs write stays the same one for them, whatever happens to it. Otherwise two of them that write to one log would lose
// lines, and SQLite would stop.
func TestFileKeepsItsNumber(t *testing.T) {
	w := newWritable("dir/x", "y")
	s := mountView(t, w)
	number := func(name string) string { return s.sh("stat -c %i $M/" + name) }
	before := number("dir/x")
	kernel := func(name string) uint64 { return w.look(t, s, name).StableAttr().Gen }
	gen := kernel("dir/x")
	for what, does := range map[string]func(){
		"a write":                func() { s.sh("echo more >>$M/dir/x") },
		"a version that is weak": func() { w.change("dir/x", func(x *thing) { x.node.IsWeak = true }) },
		"the same version later": func() { w.change("dir/x", func(x *thing) { x.node.IsWeak = false }) },
	} {
		does()
		time.Sleep(remembered)
		if now := number("dir/x"); now != before || kernel("dir/x") != gen {
			t.Errorf("after %s, the number is %s and was %s", what, now, before)
		}
	}
	folder := number("dir")
	for does, want := range map[string]string{ // the answer to each of them says to the kernel what the file is like
		"chmod 600 $M/dir/x && stat -c %i $M/dir/x":     before,
		"touch $M/dir/x && stat -c %i $M/dir/x":         before,
		"truncate -s 1 $M/dir/x && stat -c %i $M/dir/x": before,
		"chmod 700 $M/dir && stat -c %i $M/dir":         folder,
		"touch $M/dir && stat -c %i $M/dir":             folder,
	} {
		s.want(does, want)
	}
	s.sh("mv $M/dir $M/other && mv $M/other/x $M/z")
	if now := number("z"); now != before {
		t.Errorf("after two renames, the number is %s and was %s", now, before)
	}
	// What somebody else has saved is another file.
	w.put("z", "of somebody else")
	time.Sleep(remembered)
	if now := number("z"); now == before {
		t.Error("the file of somebody else has the same number")
	}
}

// look returns what go-fuse has for something in the volume.
func (w writable) look(t *testing.T, s *server, name string) *fs.Inode {
	t.Helper()
	if _, err := os.Stat(s.at(name)); err != nil {
		t.Fatal(err)
	}
	at := &s.Mounted.(*mounted).root.Inode
	for part := range strings.SplitSeq(name, "/") {
		at = at.GetChild(part)
	}
	return at
}

// The kernel does not say again where a file is when a folder above it has got another name.
func TestFilesBelowARenamedFolder(t *testing.T) {
	w := newWritable("a/b/x", "a/b/deep/y")
	s := mountView(t, w)
	s.want(python(`
os.chdir(sys.argv[1])
inside = os.open("a/b", os.O_RDONLY)
x, y = os.open("a/b/x", os.O_RDWR), os.open("a/b/deep/y", os.O_RDWR)
os.rename("a", "c")
os.rename("c/b", "b")
at = dict(dir_fd=inside)
os.close(os.open("new", os.O_CREAT | os.O_WRONLY, **at))
os.mkdir("folder", **at)
os.rename("x", "deep/x", src_dir_fd=inside, dst_dir_fd=inside)
os.write(x, b"X")
os.unlink("deep/y", **at)
os.write(y, b"Y")
os.close(os.open("deep/x", os.O_RDWR | os.O_APPEND, **at))
os.truncate("b/deep/x", 3)
os.utime("deep/x", (1, 1), **at)
print(sorted(os.listdir(inside)), os.listdir("b/deep"), os.listdir("c"), open("b/deep/x").read(), os.fstat(x).st_size, os.fstat(y).st_size)`)+"$M",
		"['deep', 'folder', 'new'] ['x'] [] Xon 3 21")
	w.closed(t)

	// Two programs at once: one makes files in a folder, and the other one gives the folder above new names all the time.
	s.want(python(`
os.chdir(sys.argv[1])
inside, isOver = os.open("b", os.O_RDONLY), False
def rename():
    now, n = "b", 0
    while not isOver:
        os.rename(now, "m%d" % n); now, n = "m%d" % n, n + 1
    os.rename(now, "b")
renamer = threading.Thread(target=rename); renamer.start()
for i in range(300):
    f = os.open("deep/f%d" % i, os.O_CREAT | os.O_WRONLY, dir_fd=inside); os.write(f, b"%d" % i); os.close(f)
isOver = True
renamer.join()
print(all(open("b/deep/f%d" % i).read() == str(i) for i in range(300)), sorted(os.listdir(".")))`)+"$M", "True ['b', 'c']")
}

// A program has a folder open, the folder above it gets another name, and the server is away for a moment. Afterwards the folder is there again, at its
// new place.
func TestOpenFolderBelowARenamedOne(t *testing.T) {
	w := byPath{newWritable("a/sub/x")}
	s := mountView(t, w)
	above, err := os.Open(s.at("a"))
	if err != nil {
		t.Fatal(err)
	}
	defer above.Close()
	sub, err := os.Open(s.at("a/sub"))
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	if err := os.Rename(s.at("a"), s.at("b")); err != nil {
		t.Fatal(err)
	}
	away := w.fail("look b/sub")
	away(wire.Errorf(wire.CodeRemoteUnreachable, "x"))
	soon(t, "the server is away", func() bool { // for whoever goes on from the open folder, so that nobody looks at the new name of that
		return unix.Fstatat(int(above.Fd()), "sub", new(unix.Stat_t), 0) != nil
	})
	away(nil)
	time.Sleep(remembered)
	soon(t, "the open folder is there again", func() bool { _, err := sub.Stat(); return err == nil })
}

// byPath is a view that goes only by the path of a folder, as the core does.
type byPath struct{ writable }

func (b byPath) Look(ctx context.Context, folder volume.Node, name string) (volume.Node, error) {
	return b.memory.Look(ctx, folder, name)
}

// Another volume moves a folder into the one that was in it. For a moment, the kernel here believes that each of them is in the other one.
func TestFoldersThatChangePlaces(t *testing.T) {
	w := newWritable("a/b/x")
	s := mountTwice(t, w)
	s.want(python(`
here, there = sys.argv[1:]
os.listdir(here + "/a/b")
os.rename(there + "/a/b", there + "/b"); os.rename(there + "/a", there + "/b/a")
for place in "/a/b/a", "/a/b", "/a/b":
    try: os.listdir(here + place)
    except OSError: pass
for place in "/b", "/b/a": open(here + place + "/new", "w").close()
time.sleep(1.1)
print(sorted(os.listdir(here + "/b")), os.listdir(here + "/b/a"))`)+"$M $N", "['a', 'new', 'x'] ['new']")
}

// A folder can be there although the server has said an error, and whoever has opened the one above it before sees that.
func TestFolderThatIsThereAfterAnError(t *testing.T) {
	s := mountView(t, unclear{newWritable()})
	s.want(python(`
above = os.open(sys.argv[1], os.O_RDONLY)
try: os.mkdir(sys.argv[1] + "/new")
except OSError as e: print(e.strerror)
print(os.listdir(above))`)+"$M", "Connection timed out\n['new']")
}

// unclear makes a folder, and has no answer in time.
type unclear struct{ writable }

func (u unclear) MakeFolder(ctx context.Context, folder volume.Node, name string, mode iofs.FileMode, who volume.Program) (volume.Node, error) {
	_, err := u.writable.MakeFolder(ctx, folder, name, mode, who)
	return volume.Node{}, cmp.Or(err, error(wire.Errorf(wire.CodeRemoteTimeout, "no answer")))
}

// The kernel keeps the content of a file, and forgets it as soon as something else is there.
func TestContentThatIsForgotten(t *testing.T) {
	w := newWritable("x")
	s := mountTwice(t, w)
	s.want("cat $M/x $M/x; cat $M/x", strings.Repeat("content of x", 3))
	if n := w.count("read x"); n != 1 {
		t.Errorf("the core was asked %d times for the same content", n)
	}
	open, err := os.Open(s.at("x"))
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	// Another volume writes, with the same size and time. Whoever has the file open sees it too.
	s.sh(`touch -d 2020-01-01 $N/x && cat $M/x && printf CONTENT | dd of=$N/x conv=notrunc status=none && touch -d 2020-01-01 $N/x`)
	soon(t, "the open file shows it", func() bool {
		text := make([]byte, 12)
		_, err := open.ReadAt(text, 0)
		return err == nil && string(text) == "CONTENT of x"
	})
	s.want("cat $M/x", "CONTENT of x")
}

// Somebody waits for the content of a file. Whoever opens it then must not wait behind him where no signal reaches it.
func TestOpenWhileAnotherProgramReads(t *testing.T) {
	t.Cleanup(func() { keptFor = time.Hour })
	for name, is := range map[string]struct {
		isWeak bool
		keeps  time.Duration
	}{"as usual": {false, time.Hour}, "a version that is weak": {true, time.Hour}, "the kernel has had it for too long": {false, 0}} {
		t.Run(name, func(t *testing.T) {
			keptFor = is.keeps
			w := newWritable("x")
			w.change("x", func(x *thing) { x.node.IsWeak = is.isWeak })
			s := mountView(t, w)
			start := func(script string) *exec.Cmd {
				c := s.command("sh", "-c", script)
				if err := c.Start(); err != nil {
					t.Fatal(err)
				}
				return c
			}
			release := w.hold("read x")
			defer release()
			first := start("exec cat $M/x")
			<-w.waiting
			// Those that write come last, because then nobody waits any more.
			for _, how := range []string{"<", "<", "<>", ">>"} {
				c := start("exec 3" + how + `"$M/x"; exec sleep 100`)
				soon(t, "the open with "+how+" has returned", func() bool {
					program, _ := os.Readlink(fmt.Sprintf("/proc/%d/exe", c.Process.Pid))
					return program != "" && !strings.HasSuffix(program, "sh")
				})
				c.Process.Kill()
				ends(t, c)
			}
			release()
			if err := first.Wait(); err != nil {
				t.Error(err)
			}
			w.closed(t)
		})
	}
}

// kernelNeeds gives the kernel more time to take the size of a file that was cut, so that a test does not depend on the speed of the computer.
func kernelNeeds(t *testing.T, long time.Duration) {
	before := takes
	takes = long
	t.Cleanup(func() { takes = before })
}

// The file is shorter already, and the kernel does not know it yet. It would fill what is missing with zeros.
func TestReadWhileAFileIsCut(t *testing.T) {
	kernelNeeds(t, 2*time.Second)
	for script, test := range map[string]struct{ held, want string }{
		"truncate -s 3 $M/x":                         {"has cut x", "con"},
		"exec 3<>$M/x; exec truncate -s 3 /dev/fd/3": {"has cut x", "con"},
		": >$M/x": {"has emptied x", ""},
	} {
		t.Run(script, func(t *testing.T) {
			w := newWritable("x")
			s := mountView(t, w)
			release := w.hold(test.held)
			defer release()
			cuts := s.command("sh", "-c", script)
			if err := cuts.Start(); err != nil {
				t.Fatal(err)
			}
			<-w.waiting
			var got strings.Builder
			reads := s.command("dd", "status=none", "if="+s.at("x"))
			reads.Stdout = &got
			if err := reads.Start(); err != nil {
				t.Fatal(err)
			}
			soon(t, "somebody reads", func() bool { return w.count("read x") > 1 })
			release()
			ends(t, cuts)
			ends(t, reads)
			if got.String() != test.want {
				t.Errorf("the program has read %q", got.String())
			}
		})
	}
}

// A program that saves less than there was before is no reason to wait for whoever reads it afterwards.
func TestReadAfterAShorterSave(t *testing.T) {
	kernelNeeds(t, time.Hour)
	w := newWritable("x")
	s := mountView(t, w)
	// The shell has all of what cat reads before it goes on. cat gives pages away without a copy, and what is cut then is zeros in them.
	s.want(`echo short >$M/x; echo "$(cat $M/x)"; echo s >$M/x; echo "$(cat $M/x)"; exec 3<>$M/x; truncate -s 1 /dev/fd/3; echo "$(cat $M/x)"`, "short\ns\ns")
}

// And whoever changes the file while somebody waits for its content must not wait behind him either. The content is on this computer then,
// and the one who waits gets it as it is at that moment.
func TestWriteWhileAnotherProgramReads(t *testing.T) {
	kernelNeeds(t, 2*time.Second)
	for script, want := range map[string]string{
		"echo more >>$M/x": "content of x", "printf new 1<>$M/x": "content of x|newtent of x", "echo new >$M/x": "|new",
		"truncate -s 3 $M/x": "content of x|con", ": >$M/x": "",
		// Through another volume. The kernel hears of it with the next look.
		"echo more >>$N/x; stat $M/x": "content of x", "printf new 1<>$N/x; cat $M/x": "newtent of x",
	} {
		t.Run(script, func(t *testing.T) {
			t.Parallel()
			w := newWritable("x")
			w.isShared = true
			first, second := mountView(t, w), mountView(t, w)
			release := w.hold("read x")
			var got strings.Builder
			// cat gives pages away without a copy, and what is cut then is zeros in them, as on every disk.
			waits := first.command("dd", "status=none", "bs=1M", "if="+first.at("x"))
			waits.Stdout = &got
			if err := waits.Start(); err != nil {
				t.Fatal(err)
			}
			<-w.waiting
			c := first.command("sh", "-c", script)
			c.Env = append(c.Env, "N="+second.place)
			if err := c.Start(); err != nil {
				t.Fatal(err)
			}
			defer time.AfterFunc(15*time.Second, release).Stop() // or nothing would end them
			ends(t, c)
			ends(t, waits)
			if text := strings.TrimSuffix(strings.TrimSuffix(got.String(), "more\n"), "\n"); !slices.Contains(strings.Split(want, "|"), text) {
				t.Errorf("the one who has waited got %q", got.String())
			}
			if !w.isBroken("read x") {
				t.Error("the one who waits was not told")
			}
		})
	}
}

type reads func(ctx context.Context) (int, error)

func (r reads) ReadAt(ctx context.Context, p []byte, _ int64) (int, error) { return r(ctx) }
func (reads) Close() error                                                 { return nil }

// Somebody writes all the time while others read. An answer that is right counts, whatever has happened meanwhile, and nobody asks for ever.
func TestReadBesideManyWrites(t *testing.T) {
	x := volume.Node{Path: "x", File: "x", Kind: wire.File, Size: 7}
	i := newTree(newWritable(), "v_test").inode(x)
	writes := func() {
		i.tree.mu.Lock()
		defer i.tree.mu.Unlock()
		i.wake()
	}
	for name, test := range map[string]struct {
		answers reads
		want    syscall.Errno
		asked   int
	}{
		"a right answer":      {func(context.Context) (int, error) { writes(); return 7, nil }, 0, 1},
		"the end of the file": {func(context.Context) (int, error) { writes(); return 7, io.EOF }, 0, 1},
		"less than there is":  {func(context.Context) (int, error) { return 3, io.EOF }, syscall.EIO, 4},
		"an error":            {func(context.Context) (int, error) { return 0, errors.New("x") }, syscall.EIO, 1},
		"never an answer":     {func(ctx context.Context) (int, error) { go writes(); <-ctx.Done(); return 0, ctx.Err() }, syscall.EIO, 100},
	} {
		n := 0
		counted := reads(func(ctx context.Context) (int, error) { n++; return test.answers(ctx) })
		_, e := read(t.Context(), i.tree, counted, make([]byte, 7), 0, func() int64 { return 7 }, i)
		if e != test.want || n != test.asked {
			t.Errorf("%s: got %v after %d questions", name, e, n)
		}
	}
}

// What people use, with the ways in which these programs save.
func TestProgramsThatSave(t *testing.T) {
	w := newWritable("old.txt")
	s := mountView(t, w)
	os.MkdirAll(filepath.Join(filepath.Dir(s.place), "from", "deep"), 0o700)
	s.sh(`cd from && seq 1 50000 >numbers && echo a >deep/a && touch -d "2020-02-03 04:05:06" numbers deep/a deep`)
	const isSame = ` && diff -r from "$M/to" && [ $(stat -c %Y $M/to/numbers) = $(stat -c %Y from/numbers) ] && rm -r $M/to && echo same`
	for _, test := range []struct{ program, script, want string }{
		{"cp", `cp -r --preserve=timestamps,mode from $M/to` + isSame, "same"},
		{"cp", `cp -a from $M/to` + isSame, "same"},
		{"tar", `mkdir $M/to && tar -C from -cf - . | tar -C $M/to -xpf -` + isSame, "same"},
		{"rsync", `rsync -a from/ $M/to/ && rsync -a --inplace from/ $M/to/ && [ -z "$(rsync -ai --no-owner --omit-dir-times --no-perms from/ $M/to/)" ]` + isSame, "same"},
		{"mv", `cp -a from copy && mv copy $M/to` + isSame + `; ls copy 2>&1 | grep -o "No such file"`, "same\nNo such file"},
		{"dd", `dd if=from/numbers of=$M/dd bs=1000 conv=fsync status=none && dd if=/dev/zero of=$M/dd bs=1 seek=5 count=1 conv=notrunc status=none && cmp from/numbers $M/dd | wc -l; rm $M/dd`, "1"},
		{"sed", `echo one >$M/s && sed -i s/one/two/ $M/s && cat $M/s && rm $M/s`, "two"},
		{"vim", `echo one >$M/v && vim -u NONE -es -c 'normal ccthree' -c wq $M/v </dev/null; cat $M/v && rm $M/v && ls -A $M`, "three\nold.txt"},
		{"git", `export GIT_CONFIG_GLOBAL=$PWD/gitconfig GIT_CONFIG_SYSTEM=/dev/null && git config --global safe.directory "*" && git config --global user.name a && git config --global user.email a@example.org && git config --global init.defaultBranch main
			git init -q $M/git && cd $M/git && for i in 1 2 3; do echo $i >>f && git add f && git commit -qm $i; done; git gc -q && git fsck 2>&1 && git status --short && git log --oneline | wc -l && cd .. && rm -rf "$M/git"`, "3"},
		{"python3", python(`
import sqlite3
for journal in "DELETE", "WAL":
    name = sys.argv[1] + "/" + journal
    a, b = [sqlite3.connect(name, timeout=20) for _ in range(2)]
    a.execute("PRAGMA journal_mode=" + journal); a.execute("CREATE TABLE t (n)"); a.commit()
    for i in range(20):
        for c in a, b: c.execute("INSERT INTO t VALUES (?)", (i,)); c.commit()
    print(a.execute("SELECT count(*) FROM t").fetchone()[0], b.execute("PRAGMA integrity_check").fetchone()[0])
    a.close(); b.close()
    os.unlink(name)`) + "$M", "40 ok\n40 ok"},
	} {
		t.Run(test.program, func(t *testing.T) {
			if _, err := exec.LookPath(test.program); err != nil {
				t.Skip(err)
			}
			(&server{t, s.front, s.place, s.Mounted}).want(test.script, test.want)
		})
	}
	w.closed(t)
	s.want("ls -A $M", "old.txt")
}

// Several programs do everything at once in two volumes, and somebody else puts new files there. Each of them gets the errors that a disk
// has too, all come to their end, and nothing stays open.
func TestManyProgramsAtOnce(t *testing.T) {
	const script = `
import errno
random.seed(sys.argv[1])
# The last one: the kernel does not let anybody into a folder that is below itself, see TestFoldersThatChangePlaces.
fine = {errno.ENOENT, errno.EEXIST, errno.ENOTDIR, errno.EISDIR, errno.ENOTEMPTY, errno.EBUSY, errno.EINVAL, errno.ESTALE, errno.ELOOP}
files, isMapping = [], sys.argv[3] == "map"
name = lambda: sys.argv[2] + "/" + random.choice(["a", "b", "c", "dir/a", "dir/b", "dir/sub/a", "dir", "dir/sub", "e"])
def some(how):
    if files: how(random.choice(files))
def mapped(f):
    if not isMapping or os.fstat(f).st_size < 10: return
    m = mmap.mmap(f, 10); m[0:3] = b"map"; m.close()
def opens(): files.append(os.open(name(), os.O_RDWR | random.choice([0, os.O_CREAT, os.O_TRUNC | os.O_CREAT, os.O_APPEND | os.O_CREAT, os.O_CREAT | os.O_EXCL])))
def closes():
    if files: os.close(files.pop(random.randrange(len(files))))
where = lambda: random.randrange(9000)
def lists():
    try: os.listdir(name())
    except OSError as e:
        if e.errno != errno.EIO: raise # somebody has removed the folder after its opening, see list.again
all = [opens, opens, closes, closes, lambda: some(mapped), lambda: some(lambda f: os.pread(f, 100000, 0)),
    lambda: some(lambda f: os.pwrite(f, b"x" * random.choice([1, 5000, 200000]), where())), lambda: some(lambda f: os.ftruncate(f, where())),
    lambda: some(os.fsync), lambda: os.truncate(name(), where()), lambda: os.rename(name(), name()), lambda: os.unlink(name()),
    lambda: os.mkdir(name()), lambda: os.rmdir(name()), lists, lambda: os.stat(name()),
    lambda: open(name(), "rb").read(), lambda: os.utime(name()), lambda: some(os.utime)]
wrong = set()
for i in range(1500):
    n = random.randrange(len(all))
    try: all[n]()
    except OSError as e:
        if e.errno not in fine: wrong.add((n, e.strerror))
    except ValueError: pass # a file that was cut cannot be mapped
print("done", *wrong)`
	w := newWritable("a", "dir/sub/a")
	s := mountTwice(t, w)
	isOver, seed := make(chan struct{}), rand.IntN(1e6)
	t.Log("seed", seed)
	go func() {
		for {
			select {
			case <-isOver:
				return
			case <-time.After(time.Duration(rand.IntN(20)) * time.Millisecond):
			}
			name := []string{"a", "b", "e"}[rand.IntN(3)]
			w.mu.Lock()
			isFolder := w.files[name] != nil && w.files[name].node.Kind == wire.Folder
			w.mu.Unlock()
			if !isFolder {
				w.put(name, strings.Repeat("new", rand.IntN(3000)))
			}
		}
	}()
	// Whoever has mapped a file that somebody cuts is ended by the system, as on every disk.
	s.want(fmt.Sprintf(`for i in 1 2 3; do %[1]s %[2]d$i $M no & %[1]s %[2]d$i $N no & done
		(ulimit -c 0; %[1]s %[2]d4 $M map & %[1]s %[2]d4 $N map & wait) >/dev/null 2>&1; wait`, python(script), seed), strings.TrimSpace(strings.Repeat("done\n", 6)))
	close(isOver)
	w.closed(t)
}

// Whoever puts settings into a folder at the server must not start programs here, also not where programs can write.
func TestGitStartsNothingWherePeopleWrite(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil || !hasNobody() {
		t.Skip("there is no git, or no user nobody here")
	}
	s := mountView(t, newWritable())
	if got := s.sh("export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null; git init -q $M/git; git -C $M/git status"); !strings.Contains(got, "dubious ownership") {
		t.Errorf("git says %s", got)
	}
}

// Many programs give a file the time of another one, while they have it open or later.
func TestTimes(t *testing.T) {
	w := newWritable("x")
	s := mountView(t, w)
	s.want(python(`
name = sys.argv[1] + "/new"
f = os.open(name, os.O_CREAT | os.O_WRONLY)
os.write(f, b"x")
os.utime(f, (1, 1234567890.5)); print(os.fstat(f).st_mtime)
os.close(f); print(os.stat(name).st_mtime)`)+"$M", "1234567890.5\n1234567890.5")
	w.closed(t) // which the kernel says only after the program has its answer, and until then the next time goes through the open file too
	s.want(python(`
name = sys.argv[1] + "/new"
os.utime(name, (1, 1000000000)); print(os.stat(name).st_mtime)
print(os.stat(name).st_blocks)`)+"$M", "1000000000.0\n1") // without blocks, it would be a file that has only zeros
	// The first time was set through the file that the program has open.
	if n := w.count("time new"); n != 1 {
		t.Errorf("the core was asked for another time %d times", n)
	}
	// Only the core knows whether the server has the file already, and can give that another time.
	w.fail("time x")(errors.ErrUnsupported)
	s.want(`touch $M/x 2>&1 | grep -o "Operation not supported"; touch -a $M/x && echo "nobody asks for that one"`, "Operation not supported\nnobody asks for that one")
	// Somebody else has saved it. The kernel tries once more after a stale file, and that would be the new one.
	was := w.count("time x")
	w.fail("time x")(wire.Errorf(wire.CodeChanged, "it is another file by now"))
	s.want(python(`
try: os.utime(sys.argv[1] + "/x")
except OSError as e: print(e.strerror)`)+"$M", "Device or resource busy")
	if n := w.count("time x"); n != was+1 {
		t.Errorf("the core was asked %d times for a file that somebody else has saved", n-was)
	}
	w.fail("time x")(nil)
	// What the kernel writes back by itself brings no time: that would be one request more at the server for each file.
	s.want(python(`
import mmap
name = sys.argv[1] + "/mapped"
with open(name, "wb") as f: f.write(b"." * 10000)
with open(name, "r+b") as f:
    with mmap.mmap(f.fileno(), 0) as m: m[5000:5005] = b"mmmmm"
    f.seek(3); f.write(b"w"); f.flush(); os.fsync(f.fileno())
f = os.open(name, os.O_RDONLY); os.unlink(name); os.utime(f, (1, 1000000000)); print("done")`)+"$M", "done") // its name can be that of another file by now
	if n := w.count("time mapped"); n != 0 {
		t.Errorf("the core was asked for %d times that no program has set", n)
	}
}

// Programs see who can use a file at the server, and the core hears with which rights they make one, and what they change. Where nobody
// knows them, others can perhaps read it, and nothing says that they cannot.
func TestRightsThatProgramsSee(t *testing.T) {
	w := newWritable("open", "secret", "script", "unknown", "docs/a", "private/b")
	for name, bits := range map[string]uint32{"open": 0o644, "secret": 0o600, "script": 0o755, "docs": 0o755, "private": 0o700} {
		w.change(name, func(f *thing) { f.node.Mode = iofs.FileMode(bits) })
	}
	s := mountView(t, w)
	s.want(`cd $M && stat -c "%a %n" open secret script unknown docs private`, "644 open\n600 secret\n755 script\n644 unknown\n775 docs\n770 private")
	w.said()
	s.want(`cd $M && umask 077 && echo a >key && mkdir hidden && umask 022 && echo a >usual && mkdir shown && stat -c "%a %n" key usual hidden shown`,
		"600 key\n644 usual\n770 hidden\n775 shown")
	// 0 is a mode like the others, and must not look as if nobody knew it.
	s.want(`cd $M && umask 777 && echo a >dark; mkdir closed; stat -c "%a %n" dark closed`, "600 dark\n770 closed")
	w.closed(t)
	w.said()
	s.want(`cd $M && chmod 640 open && chmod u+x key && chmod 700 docs && stat -c "%a %n" open key docs`, "640 open\n700 key\n770 docs")
	if got := w.said(); got != "mode open 640, mode key 700, mode docs 700" {
		t.Errorf("the core hears %q", got)
	}
	// Every folder shows a group that can do everything, so a program can say that without wanting it.
	s.want(`cd $M && chmod g+r docs && chmod 775 private && chmod 750 docs && chmod o+rx docs && stat -c "%a %n" docs private`, "775 docs\n775 private")
	if got := w.said(); got != "mode docs 700, mode private 755, mode docs 750, mode docs 755" {
		t.Errorf("the core hears %q", got)
	}
	w.fail("mode secret 644")(wire.Errorf(wire.CodeRemoteDenied, "no"))
	if out, err := s.command("chmod", "644", s.at("secret")).CombinedOutput(); err == nil || !strings.Contains(string(out), "ermi") {
		t.Errorf("a server that refuses it: %v, %s", err, out)
	}
	s.want(`stat -c %a $M/secret`, "600")
	// A program copies the content, and the rights through the open file.
	s.want(`cd $M && cp -p script again && stat -c %a again`, "755")
}
