//go:build unix

package acceptance

import (
	"bufio"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// wholeIn is how long it can take until a file that a program has closed is on its way. While other tests kill their engines, nobody can see on a Mac who has it open,
// because the folders of those do not answer. Then it is whole after a minute in which nobody has written, see unsureFor in internal/volume/nfsfront.
var wholeIn = here(time.Minute, 3*time.Minute)

// openFiles has some files open for writing and says of each step how it went. It takes the next step with each line that it gets. To a file with a "+" before its
// name it only adds something.
const openFiles = `
import os, sys
def says(what, do):
    try: do(); print(what, "is fine", flush=True)
    except OSError as e: print(what, "says", e.strerror, flush=True)
os.chdir(sys.argv[1])
names = sys.argv[2:]
files = [os.open(name.lstrip("+"), os.O_WRONLY | (os.O_APPEND if name[0] == "+" else os.O_CREAT | os.O_TRUNC), 0o644) for name in names]
for name, f in zip(names, files): os.write(f, ("begin of " + name + "\n").encode())
print("open", flush=True)
for line in sys.stdin:
    if line.startswith("write"):
        for name, f in zip(names, files): says("write " + name, lambda: os.write(f, b"end\n"))
    elif line.startswith("sync"):
        for name, f in zip(names, files): says("sync " + name, lambda: os.fsync(f))
    elif line.startswith("time"):
        for name, f in zip(names, files): says("time " + name, lambda: os.utime(f, (1, 1)))
    else:
        for name, f in zip(names, files): says("close " + name, lambda: os.close(f))
        break
`

// openProgram is one that runs openFiles.
type openProgram struct {
	t   *testing.T
	in  io.Writer
	out *bufio.Reader
	c   *exec.Cmd
}

func opensFiles(t *testing.T, v wire.Volume, names ...string) *openProgram {
	t.Helper()
	c := exec.Command("python3", append([]string{"-c", openFiles, v.Place}, names...)...)
	testssh.EndWithTests(c)
	in, err := c.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := c.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	c.Stderr = t.Output()
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	p := &openProgram{t, in, bufio.NewReader(out), c}
	if line := p.line(); line != "open" {
		t.Fatalf("the program says %q", line)
	}
	return p
}

func (p *openProgram) line() string {
	line, _ := p.out.ReadString('\n')
	return strings.TrimSpace(line)
}

// does lets the program take a step with all its files, and returns what it says of them.
func (p *openProgram) does(what string, files int) (said []string) {
	fmt.Fprintln(p.in, what)
	for range files {
		said = append(said, p.line())
	}
	return said
}

// The engine is killed while programs have files open into which they have written, and they close them at different times after that. Nobody hears that all is
// well unless all of it is there. A program that hears of an error somewhere knows enough: macOS tells it once. So the mv of macOS from another disk, which only
// says that it could not set the time, deletes its original (read: fastcopy).
func TestVolumeOfAKilledEngineWithOpenFiles(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		known bool // the engine has seen for a second that the program has the file open
		waits time.Duration
		steps []string
	}{
		"closes at once":                     {true, 0, []string{"close"}},
		"closes at once, and nobody knew it": {false, 0, []string{"close"}},
		"closes after a second":              {false, time.Second, []string{"close"}},
		"closes after five seconds":          {true, 5 * time.Second, []string{"close"}},
		"writes on after a second":           {true, time.Second, []string{"write", "close"}},
		"writes on after twelve seconds":     {true, 12 * time.Second, []string{"write", "close"}},
		"syncs and then closes":              {true, time.Second, []string{"sync", "close"}},
		"sets the time and then closes":      {true, 0, []string{"time", "close"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, _ := startAtHome(t)
			dir := t.TempDir()
			v := e.mounted(e.addTrustedWith(testssh.Start(t, testssh.Config{Dir: dir}).Options()), "--name", "NAS", "--write", "--at-start")
			p := opensFiles(t, v, "a", "b", "c")
			if test.known {
				time.Sleep(time.Second)
			}
			_ = e.process.Process.Kill()
			<-e.done
			killed := time.Now()
			time.Sleep(test.waits)
			heard := map[string]bool{}
			for _, step := range test.steps {
				for i, said := range p.does(step, 3) {
					t.Logf("%s after the engine has ended: %s", time.Since(killed).Round(10*time.Millisecond), said)
					if !strings.HasSuffix(said, "is fine") {
						heard[string(rune('a'+i))] = true
					}
				}
			}
			wantEnd(t, p.c, "the program", time.Minute)
			for isMac && isMounted(t, v.Place) {
				if time.Since(killed) > 30*time.Second {
					t.Fatal("the dead folder stays")
				}
				time.Sleep(20 * time.Millisecond)
			}
			t.Logf("the folder had gone %s after the engine", time.Since(killed).Round(10*time.Millisecond))
			e.launch()
			e.until(v, wire.VolumeOn)
			_, copies := e.leftOvers(t)
			for _, name := range []string{"a", "b", "c"} {
				want := "begin of " + name + "\n"
				if test.steps[0] == "write" {
					want += "end\n"
				}
				if text := texts(t, dir)[name]; !heard[name] && text != want && copies[name] != want {
					t.Errorf("%s: the program has heard of no error, the server has %q, and the list %q", name, text, copies[name])
				}
			}
		})
	}
}

// leftOvers is sent, with the content of what is still in the list by its path. A program whose file is there as a whole may have heard that all is well: the client had
// sent all of it, which it does by itself within five seconds.
func (e *engine) leftOvers(t *testing.T) (left []wire.Change, copies map[string]string) {
	t.Helper()
	left, copies = e.sent(), map[string]string{}
	for _, c := range left {
		folder := t.TempDir()
		if _, errOut, code := e.run("", "unsent", "save", c.ID, folder); code != 0 {
			t.Error(errOut)
		}
		for _, text := range readFiles(t, folder) {
			copies[c.Path] = text
		}
	}
	return left, copies
}

// aloneOnAMac is Parallel elsewhere. While one engine stands still on a Mac, the system lets everybody wait who mounts something, for longer than an engine waits for that
// (tried: mount_nfs had not ended after 10 seconds). There is only one engine on the Mac of a person.
func aloneOnAMac(t *testing.T) {
	if !isMac {
		t.Parallel()
	}
}

// guardOf returns the second process of an engine on a Mac, or 0.
func guardOf(t *testing.T, pid int) int {
	t.Helper()
	out, _ := exec.Command("pgrep", "-P", strconv.Itoa(pid), "-f", "engine guard").Output()
	guard, _ := strconv.Atoi(strings.TrimSpace(string(out)))
	return guard
}

// On a Mac, a second process answers programs when the engine has crashed. It comes with the first folder in which programs can save, ends with the last one and
// with the engine, and comes back if somebody has killed it. The list of processes says what it is. It runs before the others: when their engines have been killed,
// nobody can see for some seconds who has a file open.
func TestVolumeGuard(t *testing.T) {
	if !isMac {
		t.Skip("on Linux the system says to programs that the engine has gone")
	}
	e, _ := startAtHome(t)
	dir := t.TempDir()
	id := e.addTrustedWith(testssh.Start(t, testssh.Config{Dir: dir}).Options())
	e.mounted(id, "--name", "reads")
	engine := e.process.Process.Pid
	if guard := guardOf(t, engine); guard != 0 {
		t.Errorf("process %d answers for folders in which nobody can save", guard)
	}
	v := e.mounted(id, "--name", "NAS", "--write")
	first := guardOf(t, engine)
	if first == 0 {
		t.Fatal("there is no guard")
	}
	about, _ := exec.Command("ps", "-o", "rss=,command=", "-p", strconv.Itoa(first)).CombinedOutput()
	t.Logf("ps says of it: %s", about)
	if !strings.HasSuffix(strings.TrimSpace(string(about)), filepath.Base(program)+" engine guard") {
		t.Errorf("the list of processes has %q", about)
	}
	// Whoever ends all processes of filebridge by their name means the engine.
	_ = syscall.Kill(first, syscall.SIGTERM)
	time.Sleep(200 * time.Millisecond)
	if guard := guardOf(t, engine); guard != first {
		t.Errorf("after a TERM there is %d and not %d", guard, first)
	}
	_ = syscall.Kill(first, syscall.SIGKILL)
	second := 0
	for end := time.Now().Add(20 * time.Second); (second == 0 || second == first) && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		second = guardOf(t, engine)
	}
	if second == 0 || second == first {
		t.Fatal("nobody has started the guard again")
	}
	time.Sleep(time.Second)

	// An engine that stands still has not ended.
	_ = e.process.Process.Signal(syscall.SIGSTOP)
	time.Sleep(3 * time.Second)
	_ = e.process.Process.Signal(syscall.SIGCONT)
	if got := sh(t, v, `echo one >"$M/a" && cat "$M/a"`); got != "one\n" {
		t.Errorf("after a stop, a program says %s", got)
	}
	if left := e.sent(); len(left) > 0 { // or the engine could be killed before it knows that nobody has this file open any more
		t.Errorf("not sent: %+v", left)
	}

	p := opensFiles(t, v, "b")
	time.Sleep(time.Second)
	_ = e.process.Process.Kill()
	<-e.done
	said := p.does("close", 1)
	wantEnd(t, p.c, "the program", time.Minute)
	e.launch()
	engine = e.process.Process.Pid
	left, copies := e.leftOvers(t)
	if len(left) != 1 {
		t.Errorf("in the list are %+v", left)
	}
	if strings.HasSuffix(said[0], "is fine") && copies["b"] != "begin of b\n" {
		t.Errorf("the second guard has let a program believe that %s, and the list has %q", said, copies["b"])
	}

	v = e.mounted(id, "--name", "NAS", "--write")
	third := guardOf(t, engine)
	if third == 0 {
		t.Error("the next engine has no guard")
	}
	if _, errOut, code := e.run("", "unmount", "NAS"); code != 0 {
		t.Error(errOut)
	}
	time.Sleep(time.Second)
	if guard := guardOf(t, engine); guard != 0 {
		t.Errorf("without folders, %d is still there", guard)
	}
	e.mounted(id, "--name", "NAS", "--write")
	last := guardOf(t, engine)
	e.stop(syscall.SIGTERM)
	for end := time.Now().Add(5 * time.Second); syscall.Kill(last, 0) == nil; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("after the end of the engine, its guard %d is still there", last)
		}
	}
}

// The engine stands still while programs have files open, for example because somebody has stopped it. On a Mac, the client would give it up after half a minute,
// and say to some programs that all is well. So the guard takes over before that, each program hears an error, and the engine finds that out when it goes on,
// whether the folder is still there or not. What it has of these files is no version that is whole, so the good ones stay.
func TestVolumeOfAnEngineThatStandsStill(t *testing.T) {
	aloneOnAMac(t)
	for name, test := range map[string]struct {
		files []string
		stops time.Duration // after the last answer of the program
		known bool          // the engine has seen that they are being written, and so they are in the list whatever happens
	}{
		"and goes on when programs have heard it": {[]string{"a", "b", "c"}, 0, true},
		"and goes on when the folder has gone":    {[]string{"a", "b", "c"}, 20 * time.Second, true},
		"and programs add to files":               {[]string{"+a", "+b", "+c"}, 20 * time.Second, false},
	} {
		t.Run(name, func(t *testing.T) {
			aloneOnAMac(t)
			e, _ := startAtHome(t)
			dir := t.TempDir()
			good := map[string]string{"a": "the good a\n", "b": "the good b\n", "c": "the good c\n"}
			put(t, dir, good)
			id := e.addTrustedWith(testssh.Start(t, testssh.Config{Dir: dir}).Options())
			v := e.mounted(id, "--name", "NAS", "--write")
			p := opensFiles(t, v, test.files...)
			if test.known {
				time.Sleep(time.Second)
			}
			wrote := map[string]string{}
			for _, name := range test.files {
				only := strings.TrimPrefix(name, "+")
				wrote[only] = "begin of " + name + "\n"
				if only != name {
					wrote[only] = good[only] + wrote[only]
				}
			}
			began := time.Now()
			_ = e.process.Process.Signal(syscall.SIGSTOP)
			if !isMac { // where programs wait until it goes on
				time.AfterFunc(3*time.Second, func() { _ = e.process.Process.Signal(syscall.SIGCONT) })
			}
			var believes []string
			for i, said := range p.does("close", len(test.files)) {
				t.Logf("%s after the stop: %s", time.Since(began).Round(10*time.Millisecond), said)
				if strings.HasSuffix(said, "is fine") {
					believes = append(believes, strings.TrimPrefix(test.files[i], "+"))
				}
			}
			wantEnd(t, p.c, "the program", 2*time.Minute)
			if !isMac {
				if len(believes) != len(test.files) {
					t.Errorf("only %q could be closed", believes)
				}
				e.sent()
				compareTrees(t, "the server", texts(t, dir), wrote)
				return
			}
			time.Sleep(test.stops)
			_ = e.process.Process.Signal(syscall.SIGCONT)
			var now wire.Volume
			for end := time.Now().Add(2 * time.Minute); now.State != wire.VolumeOff; time.Sleep(100 * time.Millisecond) {
				if now = e.get(v); time.Now().After(end) {
					t.Fatalf("the engine takes the folder for one that is there: %+v", now)
				}
			}
			if now.Reason == nil || !strings.Contains(now.Reason.Message, "stood still") {
				t.Errorf("the reason is %+v", now.Reason)
			}
			left, copies := e.leftOvers(t)
			if test.known && len(left) != len(test.files) {
				t.Errorf("in the list are %+v", left)
			}
			for _, name := range believes {
				if copies[name] != wrote[name] {
					t.Errorf("a program has closed %s and heard of no error, and the list has %q", name, copies[name])
				}
			}
			compareTrees(t, "the server", texts(t, dir), good)
			// And it goes on as before. Its connection to the server has said nothing for longer than that waits, so the first try can be an error.
			v = e.mounted(id, "--name", "NAS", "--write")
			for end := time.Now().Add(2 * time.Minute); ; time.Sleep(time.Second) {
				got := sh(t, v, `echo new >"$M/a" && cat "$M/a"`)
				if got == "new\n" {
					break
				}
				if !strings.Contains(got, "Host is down") || time.Now().After(end) {
					t.Fatalf("after that, a program says %s", got)
				}
			}
			e.sent()
			if got := texts(t, dir)["a"]; got != "new\n" {
				t.Errorf("after that, the server has %q", got)
			}
		})
	}
}
