package fusefront

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"weak"

	"github.com/hanwen/go-fuse/v2/fs"
	"golang.org/x/sys/unix"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// "Input/output error" says nothing to people, so the log says which step of a program has got it, and why.
func TestLogSaysWhatWasWrong(t *testing.T) {
	var said strings.Builder
	tree := newTree(nil, "v_a")
	tree.log = slog.New(slog.NewTextHandler(&said, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ended, end := context.WithCancel(t.Context())
	end()
	for _, err := range []error{nil, wire.Errorf(wire.CodePathNotFound, "it is gone"), wire.Errorf(wire.CodeRemoteError, "the server says no")} {
		tree.answer(t.Context(), "remove", err)
		tree.answer(ended, "remove", err)
	}
	if got := said.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "operation=remove") || !strings.Contains(got, "the server says no") {
		t.Errorf("the log says %s", got)
	}
}

// What a program gets for each error, and the text that it prints.
func TestErrorsThatProgramsSee(t *testing.T) {
	m := newMemory("folder/a.txt")
	s := mountView(t, m)
	for _, test := range []struct {
		err  error
		want syscall.Errno
		text string
	}{
		{wire.Errorf(wire.CodePathNotFound, "x"), syscall.ENOENT, "No such file or directory"},
		{wire.Errorf(wire.CodeNotAFolder, "x"), syscall.ENOTDIR, "Not a directory"},
		{wire.Errorf(wire.CodeRemoteDenied, "x"), syscall.EACCES, "Permission denied"},
		{wire.Errorf(wire.CodeBadRequest, "x"), syscall.EACCES, "Permission denied"},
		{wire.Errorf(wire.CodeRemoteAuthFailed, "x"), syscall.EACCES, "Permission denied"},
		{wire.Errorf(wire.CodeWrongPassword, "x"), syscall.EACCES, "Permission denied"},
		{wire.Errorf(wire.CodeTrustRequired, "x"), syscall.EACCES, "Permission denied"},
		{wire.Errorf(wire.CodeCodeRequired, "x"), syscall.EACCES, "Permission denied"},
		{wire.Errorf(wire.CodeStoreUninitialised, "x"), syscall.EACCES, "Permission denied"},
		{wire.Errorf(wire.CodeStoreLocked, "x"), syscall.EACCES, "Permission denied"},
		{wire.Errorf(wire.CodeStoreWrongKey, "x"), syscall.EACCES, "Permission denied"},
		{wire.Errorf(wire.CodeStoreDamaged, "x"), syscall.EACCES, "Permission denied"},
		{wire.Errorf(wire.CodeStoreSaveFailed, "x"), syscall.EACCES, "Permission denied"},
		{wire.Errorf(wire.CodeRemoteUnreachable, "x"), syscall.EHOSTDOWN, "Host is down"},
		{wire.Errorf(wire.CodeRemoteTimeout, "x"), syscall.ETIMEDOUT, "Connection timed out"},
		{wire.Errorf(wire.CodeChanged, "x"), syscall.ESTALE, "Stale file handle"},
		{fmt.Errorf("a: %w", volume.ErrLeadsBack), syscall.ELOOP, "Too many levels of symbolic links"},
		{fmt.Errorf("a: %w", volume.ErrTooLarge), syscall.EFBIG, "File too large"},
		{wire.Errorf(wire.CodeEngineStopping, "x"), syscall.ENOTCONN, "Transport endpoint is not connected"},
		{wire.Errorf(wire.CodeRemoteError, "x"), syscall.EIO, "Input/output error"},
		{errors.New("x"), syscall.EIO, "Input/output error"},
	} {
		if errno(test.err) != test.want {
			t.Errorf("%v: got %v", test.err, errno(test.err))
		}
		m.fail("look folder/b", "list folder", "open folder/a.txt", "read folder/a.txt")(test.err)
		for _, program := range []string{"stat $M/folder/b", "ls $M/folder", "cat $M/folder/a.txt"} {
			if got := s.sh(program); !strings.Contains(got, test.text) {
				t.Errorf("%v: %s prints %s", test.err, program, got)
			}
		}
	}
	// The kernel does not pass the reason on when it fills its cache. So a read has one error in all cases.
	m.fail("open folder/a.txt")(nil)
	for _, isWeak := range []bool{false, true} {
		m.put("folder/a.txt", fmt.Sprint("weak: ", isWeak))
		m.change("folder/a.txt", func(a *thing) { a.node.IsWeak = isWeak })
		time.Sleep(remembered)
		m.fail("read folder/a.txt")(wire.Errorf(wire.CodeRemoteUnreachable, "x"))
		s.want(`cat $M/folder/a.txt 2>&1 | grep -o "Input/output error"`, "Input/output error")
		s.want(`dd if=$M/folder/a.txt bs=5 2>&1 | grep -o "Input/output error"`, "Input/output error")
	}
}

// fail makes some questions end with an error.
func (m *memory) fail(questions ...string) func(error) {
	return func(err error) {
		m.mu.Lock()
		defer m.mu.Unlock()
		for _, q := range questions {
			m.fails[q] = err
		}
	}
}

// As with every disk that fails. An error in place of the end is what counts: the program must not go on with zeros.
func TestMappedFileThatCannotBeRead(t *testing.T) {
	m := newMemory("a.txt")
	s := mountView(t, m)
	m.fail("read a.txt")(wire.Errorf(wire.CodeRemoteUnreachable, "x"))
	c := s.command("python3", "-c", `
import mmap, sys
f = open(sys.argv[1], 'rb')
print(mmap.mmap(f.fileno(), 0, prot=mmap.PROT_READ)[0])`, s.at("a.txt"))
	c.Run()
	if how := c.ProcessState.Sys().(syscall.WaitStatus); !how.Signaled() || how.Signal() != syscall.SIGBUS {
		t.Errorf("the program ended with %v", c.ProcessState)
	}
}

// If a reader gives less than the file has, the kernel would fill the rest with zeros.
func TestShortReadIsAnError(t *testing.T) {
	m := newMemory()
	m.put("short", strings.Repeat("x", 5000))
	m.change("short", func(f *thing) { f.text = f.text[:4000] })
	s := mountView(t, m)
	s.want(`cat $M/short 2>&1 >/dev/null | grep -o "Input/output error"`, "Input/output error")
}

// A file is another one after the look. The kernel looks and opens once more by itself, and only once.
func TestFileThatHasChangedSinceTheLook(t *testing.T) {
	m := newMemory("log")
	s := mountView(t, m)
	s.want("stat -c %s $M/log", "14")
	m.put("log", "a line more than before")
	s.want("cat $M/log", "a line more than before")
	if n := m.count("open log"); n != 2 {
		t.Errorf("it was opened %d times", n)
	}
	m.fail("open log")(wire.Errorf(wire.CodeChanged, "again and again"))
	s.want(`cat $M/log 2>&1 | grep -o "Stale file handle"`, "Stale file handle")
	if n := m.count("open log"); n != 4 {
		t.Errorf("it was opened %d times", n)
	}
}

func inodeOf(t *testing.T, file *os.File) uint64 {
	t.Helper()
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	return info.Sys().(*syscall.Stat_t).Ino
}

// A program that has the old version open goes on with that one, and nobody gets a mix.
func TestTwoVersionsOfOneFile(t *testing.T) {
	m := newMemory()
	m.put("v", strings.Repeat("1", 1<<20))
	s := mountView(t, m)
	old, err := os.Open(s.at("v"))
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	first := make([]byte, 10)
	if _, err := old.ReadAt(first, 0); err != nil || string(first) != "1111111111" {
		t.Fatal(string(first), err)
	}
	m.put("v", strings.Repeat("2", 1<<20))
	time.Sleep(remembered)
	now, err := os.Open(s.at("v"))
	if err != nil {
		t.Fatal(err)
	}
	defer now.Close()
	if text, err := io.ReadAll(now); err != nil || string(text) != strings.Repeat("2", 1<<20) {
		t.Error("the new version is not what the server has", err)
	}
	if text, err := io.ReadAll(old); err != nil || string(text) != strings.Repeat("1", 1<<20) {
		t.Error("the old version has bytes of the new one", err)
	}
	if inodeOf(t, old) == inodeOf(t, now) {
		t.Error("both versions have one number")
	}
}

// The kernel keeps the content of a file that nobody can take for another one, and nothing of the others.
func TestWhatTheKernelKeeps(t *testing.T) {
	m := newMemory()
	s := mountView(t, m)
	number := func() string { return s.sh("stat -c %i $M/a") }

	m.put("a", "strong")
	s.want("cat $M/a $M/a; cat $M/a", "strongstrongstrong")
	if n := m.count("read a"); n != 1 {
		t.Errorf("the server was asked %d times for the same content", n)
	}
	strong := number()

	m.put("a", "weak 1")
	m.change("a", func(a *thing) { a.node.IsWeak = true })
	time.Sleep(remembered)
	s.want("cat $M/a", "weak 1")
	private := `python3 -c "
import mmap, sys
f = open(sys.argv[1], 'rb')
for how in mmap.MAP_PRIVATE, mmap.MAP_SHARED:
    try: print(mmap.mmap(f.fileno(), 0, flags=how, prot=mmap.PROT_READ)[:].decode())
    except OSError as e: print(e.strerror)" $M/a`
	s.want(private, "weak 1\nNo such device")
	young := number()

	// Somebody saves once more in the same second. Nobody can tell the two apart, but whoever opens it gets the new content.
	m.change("a", func(a *thing) { a.text = "weak 2" })
	s.want("cat $M/a", "weak 2")

	// Some time later the version is not weak any more, and it is the same one. The pages of the mapping must not come back.
	m.change("a", func(a *thing) { a.node.IsWeak = false })
	time.Sleep(remembered)
	reads := m.count("read a")
	s.want("cat $M/a; cat $M/a", "weak 2weak 2")
	s.want(private, "weak 2\nweak 2")
	if n := m.count("read a") - reads; n != 1 {
		t.Errorf("the server was asked %d times", n)
	}
	if now := number(); now != young || now == strong {
		t.Errorf("the numbers are %s, %s and %s", strong, young, now)
	}
}

// A new file can have the size and the time of the old one, if a program has given it that time. Nobody can tell them apart, but the old
// content must not stay for ever.
func TestNothingIsKeptForEver(t *testing.T) {
	usual := keptFor
	keptFor = 3 * time.Second
	t.Cleanup(func() { keptFor = usual })
	m := newMemory()
	s := mountView(t, m)
	m.put("a", "old")
	s.want("cat $M/a", "old")
	m.change("a", func(a *thing) { a.text = "new" }) // with the same size and time
	time.Sleep(keptFor + remembered)
	s.want("cat $M/a", "new")
}

// A program waits for a page of a file of which nobody can say whether it is still the same. The next one that opens or maps this file must
// not wait behind it: the kernel lets it do so where no signal reaches it.
func TestWeakFileWhileAnotherProgramReadsIt(t *testing.T) {
	m := newMemory("doc")
	m.change("doc", func(d *thing) { d.node.IsWeak = true })
	s := mountView(t, m)
	const mapper = `
import mmap, os, sys
f = os.open(sys.argv[1], os.O_RDONLY)
print("open", flush=True)
sys.stdin.readline()
pages = mmap.mmap(f, 0, flags=mmap.MAP_PRIVATE, prot=mmap.PROT_READ)
print("mapped", flush=True)
sys.stdin.readline()
print(pages[0])`
	type program struct {
		*exec.Cmd
		in  io.Writer
		out *bufio.Reader
	}
	begin := func() (p program) {
		p.Cmd = s.command("python3", "-c", mapper, s.at("doc"))
		p.in, _ = p.StdinPipe()
		out, _ := p.StdoutPipe()
		p.out = bufio.NewReader(out)
		if err := p.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { p.Process.Kill(); p.Wait() })
		return p
	}
	says := func(p program, want string) {
		t.Helper()
		said := make(chan string, 1)
		go func() { line, _ := p.out.ReadString('\n'); said <- line }()
		select {
		case got := <-said:
			if got != want+"\n" {
				t.Errorf("a program says %q, want %q", got, want)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("a program waits before it is %s", want)
		}
	}
	reads, maps := begin(), begin()
	says(reads, "open")
	says(maps, "open")
	defer m.hold("read doc")() // before the programs are ended, or nothing would end them
	io.WriteString(reads.in, "\n")
	says(reads, "mapped")
	io.WriteString(reads.in, "\n")
	<-m.waiting
	io.WriteString(maps.in, "\n")
	says(maps, "mapped")
	says(begin(), "open")
}

// Each look at such a file is a new file for the kernel. It has to give the old ones back, or the engine would keep one for each look.
func TestManyLooksAtAWeakFile(t *testing.T) {
	m := newMemory("doc")
	m.change("doc", func(d *thing) { d.node.IsWeak = true })
	s := mountView(t, m)
	seen, number := map[weak.Pointer[fs.Inode]]bool{}, ""
	for range 300 {
		if _, err := os.Stat(s.at("doc")); err != nil {
			t.Fatal(err)
		}
		seen[weak.Make(s.Mounted.(*mounted).root.GetChild("doc"))] = true
	}
	if len(seen) < 300 {
		t.Fatalf("the kernel has got %d files for 300 looks", len(seen))
	}
	soon(t, "the old ones are forgotten", func() bool {
		runtime.GC()
		left := 0
		for one := range seen {
			if one.Value() != nil {
				left++
			}
		}
		return left <= 1
	})
	// For programs, it is always the same one.
	for range 3 {
		now := s.sh("stat -c %i $M/doc; ls -i $M | cut -d' ' -f1")
		if a, b, _ := strings.Cut(now, "\n"); a != b || number != "" && number != now {
			t.Errorf("the numbers are %s, before they were %s", now, number)
		}
		number = now
	}
}

// Whoever may write at the server can put the settings of a repository there, and git starts the programs that they name.
func TestGitStartsNothing(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	m := newMemory("shared/file")
	s := mountView(t, m)
	mark := filepath.Join(filepath.Dir(s.place), "started")
	m.put("shared/.git/config", "[core]\n\trepositoryformatversion = 0\n\tfsmonitor = echo >"+mark+"; false\n[alias]\n\tgo = !echo >"+mark+"\n")
	m.put("shared/.git/HEAD", "ref: refs/heads/main\n")
	m.put("shared/.git/objects/", "")
	m.put("shared/.git/refs/", "")
	const git = "GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null git -C $M/shared "
	if got := s.sh(git + "status"); !strings.Contains(got, "dubious ownership") || isRunning(mark) {
		t.Errorf("git says %s, and has started a program: %v", got, isRunning(mark))
	}
	if got := s.sh(git + "go"); isRunning(mark) {
		t.Errorf("git says %s, and has started a program", got)
	}
	// Whoever trusts the repository can say so. And without that, this test would prove nothing. Newer versions of git start no monitor
	// in a folder of a network, whoever trusts it.
	if got := s.sh(git + "-c 'safe.directory=*' go"); !isRunning(mark) {
		t.Errorf("git says %s, and has started nothing", got)
	}
}

// A shell that stands in a folder has to know where it is, however often that is looked up. And the time of a folder is the last one.
func TestFolderKeepsItsNumber(t *testing.T) {
	m := newMemory("dir/a", "dir/sub/b")
	s := mountView(t, m)
	folder, err := os.Open(s.at("dir"))
	if err != nil {
		t.Fatal(err)
	}
	defer folder.Close()
	before := inodeOf(t, folder)
	c := s.command("sh", "-c", `cd $M/dir/sub && read go && pwd -P && cat b && cat ../a && [ $(stat -c %i .) = $(stat -c %i $M/dir/sub) ] && echo same`)
	in, _ := c.StdinPipe()
	var out strings.Builder
	c.Stdout, c.Stderr = &out, &out
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	soon(t, "the shell is in the folder", func() bool { return m.count("look dir/sub") > 0 })
	later := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, dir := range []string{"dir", "dir/sub"} {
		m.change(dir, func(d *thing) { d.node.MTime = &later })
	}
	time.Sleep(remembered)
	s.sh("ls -lR $M")
	in.Write([]byte("go\n"))
	c.Wait()
	if want := s.at("dir/sub") + "\ncontent of dir/sub/bcontent of dir/asame\n"; out.String() != want {
		t.Errorf("got %q", out.String())
	}
	time.Sleep(remembered)
	if info, err := folder.Stat(); err != nil || inodeOf(t, folder) != before || !info.ModTime().Equal(later) {
		t.Errorf("the open folder is another one, or still from %s", info.ModTime())
	}
}

// The kernel takes a folder out of its tree after the error of a look, and a shell in it could not say where it is, also when the server is
// back. But every program has to get the error: one that mirrors the volume often asks first whether the folder is there, and with a yes it
// would delete its copies of all that it does not find.
func TestFolderWhileTheServerIsAway(t *testing.T) {
	t.Run("to read", func(t *testing.T) {
		v := &awayOnce{memory: newMemory("dir/sub/b")}
		folderWhileTheServerIsAway(t, v.memory, v, &v.once)
	})
	t.Run("to write", func(t *testing.T) {
		v := &writableAwayOnce{writable: newWritable("dir/sub/b")}
		folderWhileTheServerIsAway(t, v.memory, v, &v.once)
	})
}

func folderWhileTheServerIsAway(t *testing.T, m *memory, v volume.View, once *atomic.Bool) {
	s := mountView(t, v)
	c := s.command("sh", "-c", `cd $M/dir/sub && while read go; do /bin/pwd -P; done 2>&1`)
	in, _ := c.StdinPipe()
	out, err := c.StdoutPipe()
	if err == nil {
		err = c.Start()
	}
	if err != nil {
		t.Fatal(err)
	}
	defer ends(t, c)
	defer in.Close()
	lines := bufio.NewScanner(out)
	standsThere := func(when string) {
		t.Helper()
		io.WriteString(in, "go\n")
		if lines.Scan(); lines.Text() != s.at("dir/sub") {
			t.Errorf("%s: the shell is in %q", when, lines.Text())
		}
	}
	standsThere("at first")
	open, err := os.Open(s.at("dir"))
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	mirrorsKeep := func(when string) {
		t.Helper()
		for how, want := range map[string]string{
			`rsync -rt --delete $M/ mirror/`:            "23",
			`rsync -rt --delete $M/dir/sub mirror/dir/`: "23",
			`[ -d $M/dir/sub ] || exit 9; for f in mirror/dir/sub/*; do [ -e $M/dir/sub/${f##*/} ] || rm $f; done`: "9",
			`to=$PWD/mirror/dir/sub/; cd $M/dir/sub || exit 9; rsync -rt --delete ./ $to`:                          "9",
		} {
			if got := s.sh(`mkdir -p mirror/dir/sub; echo copy >mirror/dir/sub/b; (` + how + `) >/dev/null 2>&1; echo $?; cat mirror/dir/sub/b`); got != want+"\ncopy" {
				t.Errorf("%s: %s\ngot %s", when, how, got)
			}
		}
	}

	fail := m.fail("look dir", "look dir/sub", "list dir", "list dir/sub")
	for err, text := range map[error]string{
		wire.Errorf(wire.CodeRemoteUnreachable, "x"): "Host is down",
		wire.Errorf(wire.CodeRemoteTimeout, "x"):     "Connection timed out",
		wire.Errorf(wire.CodeRemoteAuthFailed, "x"):  "Permission denied",
		wire.Errorf(wire.CodeRemoteDenied, "x"):      "Permission denied",
		wire.Errorf(wire.CodeRemoteError, "x"):       "Input/output error",
	} {
		fail(err)
		time.Sleep(remembered)
		for _, ask := range []string{"stat $M/dir/sub", "ls $M/dir/sub", "stat $M/dir/new", "cat $M/dir/sub/b"} {
			if got := s.sh(ask); !strings.Contains(got, text) {
				t.Errorf("%s: %s", ask, got)
			}
		}
		if _, err := open.Stat(); err == nil {
			t.Errorf("%s: an open folder is there", text)
		}
		mirrorsKeep(text)
		standsThere(text)
		fail(nil)
		s.want(`stat -c %F $M/dir/sub; ls $M/dir/sub`, "directory\nb")
		standsThere("the server is back")
	}

	// Only this folder has a problem, and then only for one look: what was in it is missing when the server is back.
	m.mu.Lock()
	delete(m.files, "dir/sub/b")
	m.mu.Unlock()
	away := wire.Errorf(wire.CodeRemoteUnreachable, "x")
	m.fail("look dir/sub")(away)
	time.Sleep(remembered)
	mirrorsKeep("the list would be empty")
	m.fail("look dir/sub")(nil)
	for took := remembered; took >= remembered; { // later than that, another look says that the folder is there, and that is true
		once.Store(true)
		time.Sleep(remembered)
		begun := time.Now()
		got := s.sh(`mkdir -p two/sub; echo copy >two/sub/b; rsync -rt --delete $M/dir/sub two/ >/dev/null 2>&1; echo $?; cat two/sub/b`)
		if took = time.Since(begun); took < remembered && (got != "23\ncopy" || once.Load()) {
			t.Errorf("the server is back right after the look: %s", got)
		}
	}

	// Who has the folder open gets the error for as long as the server is away, and hears of it that it is back, also if nobody looks at the
	// path.
	fail(away)
	time.Sleep(remembered)
	s.sh(`stat $M/dir/sub`)
	time.Sleep(remembered)
	if _, err := open.Stat(); !errors.Is(err, syscall.EHOSTDOWN) {
		t.Errorf("the open folder, after a while: %v", err)
	}
	fail(nil)
	soon(t, "the open folder is there again", func() bool { _, err := open.Stat(); return err == nil })

	// And one that is certainly gone does not come back when the server goes away.
	gone := wire.Errorf(wire.CodePathNotFound, "x")
	for err, text := range map[error]string{gone: "No such file or directory", away: "Host is down"} {
		m.fail("look dir/sub")(gone)
		time.Sleep(remembered)
		s.sh(`stat $M/dir/sub`)
		m.fail("look dir/sub")(err)
		if got := s.sh(`stat $M/dir/sub`); !strings.Contains(got, text) {
			t.Errorf("a folder that is gone: %s", got)
		}
	}
}

// awayOnce is a server that can be away for a single look at a folder.
type awayOnce struct {
	*memory
	once atomic.Bool
}

func (a *awayOnce) Look(ctx context.Context, folder volume.Node, name string) (volume.Node, error) {
	return lookOnce(ctx, a.memory, &a.once, folder, name)
}

type writableAwayOnce struct {
	writable
	once atomic.Bool
}

func (a *writableAwayOnce) Look(ctx context.Context, folder volume.Node, name string) (volume.Node, error) {
	return lookOnce(ctx, a.writable, &a.once, folder, name)
}

func lookOnce(ctx context.Context, v volume.View, once *atomic.Bool, folder volume.Node, name string) (volume.Node, error) {
	if name == "sub" && once.Swap(false) {
		return volume.Node{}, wire.Errorf(wire.CodeRemoteUnreachable, "x")
	}
	return v.Look(ctx, folder, name)
}

// Nobody has to ask the server for the numbers, and no server can choose them.
func TestNumbers(t *testing.T) {
	a, b := newTree(nil, "v_a"), newTree(nil, "v_b")
	file := volume.Node{Path: "x", File: "x\x001", Kind: wire.File}
	seen := map[uint64]string{}
	for name, got := range map[string]uint64{
		"a file": a.number(file).Ino, "of another volume": b.number(file).Ino,
		"another version": a.number(volume.Node{Path: "x", File: "x\x002", Kind: wire.File}).Ino,
		"a folder":        a.number(volume.Node{Path: "x", File: "x", Kind: wire.Folder}).Ino,
	} {
		if other, ok := seen[got]; ok || got < 2 || got >= 1<<63 {
			t.Errorf("%s has the number %d, as %s", name, got, other)
		}
		seen[got] = name
	}
	young := file
	young.IsWeak = true
	if x, y := a.number(file), a.number(young); x.Ino != y.Ino || x == y {
		t.Errorf("a weak version must have the number of the other one, and not its cache: %v %v", x, y)
	}
}

// Readers that jump make a new request to the server for each jump.
func TestReadsComeInOrder(t *testing.T) {
	m := newMemory()
	s := mountView(t, &inOrder{memory: m, t: t})
	m.put("big", strings.Repeat("0123456789abcdef", 4<<16))
	for _, how := range []string{"cat $M/big", "dd if=$M/big bs=1M status=none", "cp $M/big copy; cat copy", "head -c 4194304 $M/big"} {
		s.want(how+` | sha256sum`, s.sh(`python3 -c "print('0123456789abcdef' * (4 << 16), end='')" | sha256sum`))
		if m.count("read big") == 0 {
			t.Fatal("it was not read")
		}
		m.put("big", strings.Repeat("0123456789abcdef", 4<<16))
		m.change("big", func(b *thing) { b.node.File += how })
		time.Sleep(remembered)
	}
}

type inOrder struct {
	*memory
	t *testing.T
}

func (o *inOrder) Open(ctx context.Context, n volume.Node) (volume.Reader, error) {
	r, err := o.memory.Open(ctx, n)
	return &orderedReader{Reader: r, t: o.t}, err
}

type orderedReader struct {
	volume.Reader
	t    *testing.T
	next int64
}

func (r *orderedReader) ReadAt(ctx context.Context, p []byte, off int64) (int, error) {
	if off != r.next && r.next < 4<<20 {
		r.t.Errorf("a read at %d came after one that ended at %d", off, r.next)
	}
	r.next = off + int64(len(p))
	return r.Reader.ReadAt(ctx, p, off)
}

// The rest of a folder is shown, and then an error. A program that mirrors it must not delete its copy of what is missing.
func TestFolderOfWhichSomethingIsMissing(t *testing.T) {
	m := newMemory("dir/f1", "dir/f2", "dir/f3")
	s := mountView(t, m)
	// For glibc, this error would be the end of the folder.
	m.change("dir", func(d *thing) { d.lost = wire.Errorf(wire.CodePathNotFound, "something is missing") })
	s.want(`ls $M/dir 2>&1 >/dev/null | grep -o "Input/output error"`, "Input/output error")
	m.change("dir", func(d *thing) { d.lost = wire.Errorf(wire.CodeRemoteError, "something is missing") })
	s.want(`ls $M/dir 2>&1 >names | grep -o "Input/output error"; cat names`, "Input/output error\nf1\nf2\nf3")
	s.want(`find $M/dir -type f 2>&1 >names | grep -o "Input/output error"; cat names`, "Input/output error\n$M/dir/f1\n$M/dir/f2\n$M/dir/f3")
	s.want(`python3 -c "import os, sys; os.listdir(sys.argv[1])" $M/dir 2>&1 | tail -1`, "OSError: [Errno 5] Input/output error: '$M/dir'")
	s.want(`cp -r $M/dir copied 2>&1 | grep -o "Input/output error"`, "Input/output error")
	s.want(`mkdir mirror && touch mirror/f1 mirror/f4 && rsync -a --delete $M/dir/ mirror/ >/dev/null 2>&1; echo $?; ls mirror`, "23\nf1\nf2\nf3\nf4")
	// Without the error, the copy would be gone.
	m.change("dir", func(d *thing) { d.lost = nil })
	s.want(rsync+`--delete $M/dir/ mirror/; echo $?; ls mirror`, "0\nf1\nf2\nf3")
	// A folder that cannot be read at all is never an empty one, also for programs that do not look at the error of a read.
	m.fail("list dir")(wire.Errorf(wire.CodeRemoteUnreachable, "x"))
	if _, err := unix.Open(s.at("dir"), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0); err != unix.EHOSTDOWN {
		t.Errorf("the folder can be opened: %v", err)
	}
	s.want(`rsync -a --delete $M/dir/ mirror/ >/dev/null 2>&1; echo $?; ls mirror`, "23\nf1\nf2\nf3")
}

// Who goes back to the start of an open folder gets what is there now, and who goes to another place gets that.
func TestReadingAFolderAgain(t *testing.T) {
	m := newMemory()
	for i := range 3000 { // more than one answer has room for
		m.put(fmt.Sprintf("dir/a file with a long name %04d", i), "")
	}
	s := mountView(t, m)
	folder, err := os.Open(s.at("dir"))
	if err != nil {
		t.Fatal(err)
	}
	defer folder.Close()
	names := func() int {
		all, err := folder.Readdirnames(-1)
		if err != nil {
			t.Fatal(err)
		}
		return len(all)
	}
	if n := names(); n != 3000 {
		t.Errorf("got %d names", n)
	}
	m.put("dir/new", "")
	time.Sleep(remembered)
	folder.Seek(0, io.SeekStart)
	if n := names(); n != 3001 {
		t.Errorf("got %d names after the change", n)
	}
	if lists := m.count("list dir"); lists != 2 {
		t.Errorf("it was listed %d times", lists)
	}
	s.want(`python3 -c "
import os, sys, ctypes
libc = ctypes.CDLL(None, use_errno=True)
libc.opendir.restype = ctypes.c_void_p
libc.readdir.restype = ctypes.c_void_p
libc.telldir.restype = ctypes.c_long
d = ctypes.c_void_p(libc.opendir(os.fsencode(sys.argv[1])))
name = lambda: ctypes.string_at(libc.readdir(d) + 19)
for i in range(2000): name()
at = libc.telldir(d); after = name()
while libc.readdir(d): pass
libc.seekdir(d, ctypes.c_long(at))
print(name() == after)" $M/dir`, "True")
}

// Somebody waits in an empty folder for the first file. He goes back to the start without having left it, and nobody hears of that.
func TestReadingAnEmptyFolderAgain(t *testing.T) {
	m := newMemory("dir/")
	s := mountView(t, m)
	folder, err := os.Open(s.at("dir"))
	if err != nil {
		t.Fatal(err)
	}
	defer folder.Close()
	names := func() ([]string, error) {
		if _, err := folder.Seek(0, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		return folder.Readdirnames(-1)
	}
	if all, err := names(); err != nil || len(all) != 0 {
		t.Errorf("got %q, %v", all, err)
	}
	m.put("dir/new", "")
	time.Sleep(remembered)
	if all, err := names(); err != nil || !slices.Equal(all, []string{"new"}) {
		t.Errorf("after the first file has come: %q, %v", all, err)
	}

	// The folder has gone. For glibc, "not there" would be the end of it, so the program would not hear of an error.
	m.put("full/a", "")
	for _, name := range []string{"empty", "full"} {
		if name == "empty" {
			m.put("empty/", "")
		}
		c := s.command("python3", "-c", `
import ctypes, os, sys
libc = ctypes.CDLL(None, use_errno=True)
libc.opendir.restype = ctypes.c_void_p
libc.readdir.restype = ctypes.c_void_p
d = ctypes.c_void_p(libc.opendir(os.fsencode(sys.argv[1])))
while libc.readdir(d): pass
print("at the end", flush=True)
input()
libc.rewinddir(d)
ctypes.set_errno(0)
print(libc.readdir(d), os.strerror(ctypes.get_errno()))`, s.at(name))
		in, _ := c.StdinPipe()
		out, err := c.StdoutPipe()
		if err == nil {
			err = c.Start()
		}
		if err != nil {
			t.Fatal(err)
		}
		lines := bufio.NewScanner(out)
		lines.Scan()
		m.fail("list " + name)(wire.Errorf(wire.CodePathNotFound, "gone"))
		time.Sleep(remembered)
		io.WriteString(in, "go on\n")
		if lines.Scan(); lines.Text() != "None Input/output error" {
			t.Errorf("%s: %s", name, lines.Text())
		}
		ends(t, c)
	}
}

// Hundreds of files can be open, and what is left open when the folder goes is closed.
func TestManyOpenFiles(t *testing.T) {
	m := newMemory()
	const n = 600
	for i := range n {
		m.put(fmt.Sprint("f", i), fmt.Sprint("content ", i))
	}
	s := mountView(t, m)
	var all []*os.File
	defer func() {
		for _, f := range all {
			f.Close()
		}
	}()
	for i := range n {
		f, err := os.Open(s.at(fmt.Sprint("f", i)))
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, f)
	}
	for i, f := range all {
		if text, err := io.ReadAll(f); err != nil || string(text) != fmt.Sprint("content ", i) {
			t.Fatalf("file %d: %q %v", i, text, err)
		}
	}
	if m.openFiles() != n {
		t.Errorf("%d are open", m.openFiles())
	}
	for _, f := range all[:n/2] {
		f.Close()
	}
	soon(t, "half of them are closed", func() bool { return m.openFiles() == n/2 })
	if err := os.WriteFile(filepath.Join("/sys/fs/fuse/connections", fmt.Sprint(s.Number()), "abort"), []byte("1"), 0); err != nil {
		t.Fatal(err)
	}
	soon(t, "all are closed", func() bool { return m.openFiles() == 0 })
}

type broken struct{ *memory }

func (broken) Look(context.Context, volume.Node, string) (volume.Node, error) { panic("a mistake") }

// A mistake in the core is an error for one program, and not the end of the engine with all its transfers.
func TestPanicInTheCore(t *testing.T) {
	s := mountView(t, broken{newMemory("a")})
	for range 3 {
		s.want(`cat $M/a 2>&1 | grep -o "Input/output error"; ls $M`, "Input/output error\na")
	}
}

// rsync is how a user copies. Without the option, root would also try to give folders to nobody, and some of these tests run as the root of
// a namespace that has only one user.
const rsync = "rsync -a --no-owner "

// Whatever way a program reads a file, it gets what the server has.
func TestContentIsTheSame(t *testing.T) {
	m := newMemory()
	s := mountView(t, m)
	var sums strings.Builder
	for _, isWeak := range []bool{false, true} {
		for _, size := range []int{0, 1, 4095, 4096, 4097, largest - 1, largest, largest + 1, 3<<20 + 17} {
			text := make([]byte, size)
			rand.Read(text)
			name := fmt.Sprint("files/", size, " ", isWeak)
			m.put(name, string(text))
			m.change(name, func(f *thing) { f.node.IsWeak, f.node.Version = isWeak, name })
			fmt.Fprintf(&sums, "%x  ./%s\n", sha256.Sum256(text), filepath.Base(name))
		}
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(s.place), "sums"), []byte(sums.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, script := range map[string]string{
		"sha256sum":   `cp sums "$M.sums" && cd $M/files && sha256sum --quiet -c "$M.sums"`,
		"cp":          `cp -r $M/files cp && cd cp && sha256sum --quiet -c ../sums`,
		"rsync":       rsync + `$M/files/ rsync && cd rsync && sha256sum --quiet -c ../sums`,
		"tar":         `mkdir tar && tar -C $M/files -cf - . | tar -C tar --no-same-owner -xf - && cd tar && sha256sum --quiet -c ../sums`,
		"small steps": `mkdir dd && for f in $M/files/*; do dd status=none bs=1000 if="$f" of="dd/${f##*/}"; done; cd dd && sha256sum --quiet -c ../sums`,
		"mapped memory": `mkdir mmap && python3 -c "
import mmap, os, sys
for name in os.listdir(sys.argv[1]):
    with open(sys.argv[1] + '/' + name, 'rb') as f, open('mmap/' + name, 'wb') as to:
        if os.fstat(f.fileno()).st_size: to.write(mmap.mmap(f.fileno(), 0, flags=mmap.MAP_PRIVATE, prot=mmap.PROT_READ))" $M/files && cd mmap && sha256sum --quiet -c ../sums`,
		"at random": `python3 -c "
import os, random, sys
for name in os.listdir(sys.argv[1]):
    whole = open(sys.argv[1] + '/' + name, 'rb').read()
    f = os.open(sys.argv[1] + '/' + name, os.O_RDONLY)
    for i in range(200):
        at, n = random.randrange(len(whole) + 10), random.randrange(200000)
        if os.pread(f, n, at) != whole[at:at + n]: print('wrong', name, at, n)" $M/files`,
	} {
		t.Run(name, func(t *testing.T) { s.want(script, "") })
	}
}
