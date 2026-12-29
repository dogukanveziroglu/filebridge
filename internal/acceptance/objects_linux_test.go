package acceptance

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/dogukanveziroglu/filebridge/internal/s3test"
)

// terminal returns both ends of a new pseudo terminal: what the user types, and what a command gets as its standard input.
func terminal(t *testing.T) (user, program *os.File) {
	t.Helper()
	user, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("no pseudo terminals here: %v", err)
	}
	t.Cleanup(func() { user.Close() })
	var number, locked int32
	for request, arg := range map[uintptr]*int32{syscall.TIOCGPTN: &number, syscall.TIOCSPTLCK: &locked} {
		if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, user.Fd(), request, uintptr(unsafe.Pointer(arg))); errno != 0 {
			t.Fatal(errno)
		}
	}
	program, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", number), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { program.Close() })
	return user, program
}

// asked runs a command at a terminal and answers its question. Without a question it must not wait for an answer.
func (b *bucket) asked(answer string, args ...string) (said string, code int) {
	b.t.Helper()
	user, program := terminal(b.t)
	c, out := b.command(args...), &output{}
	c.Stdin, c.Stdout, c.Stderr = program, out, out
	if err := c.Start(); err != nil {
		b.t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- c.Wait() }()
	hasAnswered := false
	for deadline := time.Now().Add(2 * time.Minute); ; {
		select {
		case err := <-ended:
			if exit, ok := errors.AsType[*exec.ExitError](err); err != nil && !ok {
				b.t.Fatal(err)
			} else if ok {
				return out.String(), exit.ExitCode()
			}
			return out.String(), 0
		case <-time.After(10 * time.Millisecond):
		}
		if !hasAnswered && answer != "" && strings.Contains(out.String(), "[y/N]") {
			hasAnswered = true
			if _, err := user.WriteString(answer + "\n"); err != nil {
				b.t.Fatal(err)
			}
		}
		if time.Now().After(deadline) {
			b.t.Fatalf("%q does not end: %s", args, out)
		}
	}
}

// Before very many copies the commands say how many it are, and nothing happens without a yes. Nobody is asked where nothing is
// copied, and not about a few files.
func TestQuestionBeforeManyCopiesInAnObjectStore(t *testing.T) {
	t.Parallel()
	for _, kind := range kindsOfBuckets[:2] {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			b := inBucket(start(t), func(s *s3test.Switches) {
				if kind.set != nil {
					s.Versions = s3test.Enabled
				}
			})
			for i := range 1200 {
				b.put(fmt.Sprintf("photos/%04d.jpg", i))
			}
			b.put("few/a.txt")
			at := func(path string) string { return b.connection + ":" + path }
			before := b.versions()
			said, code := b.asked("n", "rename", at("photos"), "pictures")
			if code != 1 {
				t.Errorf("after a no: code %d", code)
			}
			wantTexts(t, "the question", said, `"photos" has 1,200 files, `, "This service cannot rename, so it copies every file", "requests, and it can charge for them", "it was not renamed")
			b.wantVersions(before)
			if said, code := b.asked("", "rename", at("few"), "some"); code != 0 || strings.Contains(said, "[y/N]") {
				t.Errorf("a few files: code %d, %s", code, said)
			}
			if said, code := b.asked("y", "rename", at("photos"), "pictures"); code != 0 || !strings.Contains(said, `Renamed to "pictures"`) {
				t.Errorf("after a yes: code %d, %s", code, said)
			}
			answer := "y"
			if kind.set != nil {
				answer = "" // the bucket only hides them
			}
			said, code = b.asked(answer, "rm", at("pictures"))
			if code != 0 || strings.Contains(said, "[y/N]") != (answer != "") {
				t.Errorf("a deletion: code %d, %s", code, said)
			}
			if objects := len(b.objects()); objects != 1 && answer == "" || objects != 1201 && answer != "" {
				t.Errorf("after the deletion are %d objects there", objects)
			}
		})
	}
}
