package fusefront

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// To write all of a large file to the disk of this computer can take long. A program that waits for that is gone as soon as somebody ends
// it, and so is one that is just ending, which no signal reaches any more. The work goes on without it.
func TestEndedSaverIsGone(t *testing.T) {
	const opens = `f = os.open(sys.argv[1], os.O_WRONLY | os.O_APPEND); os.write(f, b"+"); `
	for name, test := range map[string]struct {
		question, script string
		isKilled         bool
	}{
		"in its close":      {"flush x", `os.close(f)`, true},
		"in its fsync":      {"sync x", `os.fsync(f)`, true},
		"in something else": {"flush x", `print("written", flush=True); time.sleep(1000)`, true},
		"by itself":         {"flush x", `os._exit(0)`, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWritable("x")
			s := mountView(t, w)
			release := w.hold(test.question)
			defer release()
			c := s.command("sh", "-c", "exec "+python(opens+test.script)+"$M/x")
			out, _ := c.StdoutPipe()
			if err := c.Start(); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(test.script, "print") {
				if _, err := io.ReadFull(out, make([]byte, len("written"))); err != nil {
					t.Fatal(err)
				}
				c.Process.Kill()
				<-w.waiting
			} else if <-w.waiting; test.isKilled {
				c.Process.Kill()
			}
			ends(t, c)
			release()
			w.closed(t)
			if got := w.text("x"); got != "content of x+" || w.count("abandon x") != 0 {
				t.Errorf("the file has %q, asked: %q", got, w.asked)
			}
		})
	}
}

// While the kernel locks a file or a folder, nobody waits for the disk for long.
func TestLockedWhileTheDiskIsBusy(t *testing.T) {
	was := lockedPatience
	lockedPatience = 200 * time.Millisecond
	t.Cleanup(func() { lockedPatience = was }) // when the mount has gone
	w := newWritable("x", "y")
	w.isShared = true // or the kernel lets go of the file before it asks for the disk, also after a write at the end
	s := mountView(t, w)
	for _, name := range []string{"flush x", "sync y"} {
		defer w.hold(name)()
	}
	begun := time.Now()
	s.want(python(`os.truncate(sys.argv[1], 7); print(open(sys.argv[1]).read())`)+"$M/x", "content")
	s.want(python(`
f = os.open(sys.argv[1], os.O_WRONLY | os.O_APPEND | os.O_SYNC)
try: os.write(f, b"+")
except OSError as e: print(e.strerror)`)+"$M/y", "Connection timed out")
	if took := time.Since(begun); took > 10*time.Second {
		t.Errorf("that took %v", took)
	}
}

// Somebody else can have put a file into a folder a moment ago. The kernel wants to make it then, with the folder locked. It looks once more
// instead, and opens what is there.
func TestCreateOfWhatIsThere(t *testing.T) {
	w := newWritable()
	s := mountView(t, w)
	for name, test := range map[string]struct{ mode, want string }{
		"added":    {"a", "of somebody else, and more"},
		"replaced": {"w", ", and more"},
	} {
		release := w.hold("create " + name)
		go func() {
			<-w.waiting
			w.put(name, "of somebody else")
			release()
		}()
		s.want(python(`
with open(sys.argv[1], sys.argv[2]) as f: f.write(", and more")
print(open(sys.argv[1]).read())`)+"$M/"+name+" "+test.mode, test.want)
		if w.count("create "+name) != 1 || w.count("open "+name) == 0 {
			t.Errorf("asked: %q", w.asked)
		}
	}
	w.closed(t)
}

// A server says in many ways that a name is too long for its disk. Some programs make a shorter one, if they hear that.
func TestNamesThatAreTooLong(t *testing.T) {
	for _, longest := range []int{volume.LongestName, 143} { // the second as in an encrypted folder
		w := newWritable("x")
		w.longest = longest
		s := mountView(t, w)
		var script, want bytes.Buffer
		for name, test := range map[string]struct {
			err  error
			text string
		}{
			strings.Repeat("n", longest):   {wire.Errorf(wire.CodeRemoteError, "the server says 4"), "Input/output error"},
			strings.Repeat("d", longest):   {wire.Errorf(wire.CodeRemoteDenied, "no"), "Permission denied"},
			strings.Repeat("n", longest+1): {wire.Errorf(wire.CodeRemoteError, "the server says 4"), "File name too long"},
			strings.Repeat("d", longest+1): {wire.Errorf(wire.CodeBadRequest, "too long for an encrypted folder"), "File name too long"},
			strings.Repeat("ü", longest/2): {wire.Errorf(wire.CodeBadRequest, "too long: %w", syscall.ENAMETOOLONG), "File name too long"},
		} {
			for question, does := range map[string]string{
				"create " + name:   `open("` + name + `", "w")`,
				"mkdir " + name:    `os.mkdir("` + name + `")`,
				"rename x " + name: `os.rename("x", "` + name + `")`,
			} {
				w.fail(question)(test.err)
				fmt.Fprintf(&script, "\ntry: %s\nexcept OSError as e: print(e.strerror)", does)
				fmt.Fprintln(&want, test.text)
			}
		}
		s.want(python("os.chdir(sys.argv[1])"+script.String())+"$M", strings.TrimSpace(want.String()))
		s.want(python(`print(os.statvfs(sys.argv[1]).f_namemax)`)+"$M", fmt.Sprint(longest))
	}
}

// Programs that ask before they copy hear how much room this computer has for that. How full the server is stays as it is.
func TestRoomToSave(t *testing.T) {
	w := newWritable()
	total, free := int64(4<<40), int64(3<<40)
	w.space, w.room = wire.Space{Total: &total, Free: &free}, 10<<30
	s := mountView(t, w)
	s.want(`df -B 1G --output=size,used,avail $M | tail -1 | tr -s " " | sed "s/^ //"`, "4096 1024 10")
	w.mu.Lock()
	w.room = 5 << 40
	w.mu.Unlock()
	s.want(`df -B 1G --output=size,used,avail $M | tail -1 | tr -s " " | sed "s/^ //"`, "4096 1024 3072")
}
