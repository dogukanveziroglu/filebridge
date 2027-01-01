//go:build unix

package acceptance

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests are about the pause for everything, "A pause for everything" in docs/design/engine.md, with the whole program over a line that counts. Whoever
// has pressed the button because megabytes cost money believes what the line says and nothing else.

func (e *engine) pause(args ...string) string {
	e.t.Helper()
	out, errOut, code := e.run("", append([]string{"pause"}, args...)...)
	if code != 0 {
		e.t.Fatalf("pause %v: code %d, %s%s", args, code, out, errOut)
	}
	return out
}

func (e *engine) goesOnWithAll() {
	e.t.Helper()
	if out, errOut, code := e.run("", "resume"); code != 0 {
		e.t.Fatalf("resume: code %d, %s%s", code, out, errOut)
	}
}

// isQuiet makes sure that no content goes over a line. What was on its way at the pause may still arrive, and a question about a folder costs a kilobyte.
func (l *countedLine) isQuiet(t *testing.T, when string) {
	t.Helper()
	time.Sleep(time.Second)
	before := l.up.Load() + l.down.Load()
	time.Sleep(3 * time.Second)
	if n := l.up.Load() + l.down.Load() - before; n > 20_000 {
		t.Errorf("%s, %d bytes have gone over the line", when, n)
	}
}

func TestPauseWithTheWholeProgram(t *testing.T) {
	t.Parallel()
	e, _ := startAtHome(t)
	server := testssh.Start(t, testssh.Config{})
	server.Mkdir("/docs")
	server.WriteFile("/docs/old.txt", "old\n")
	server.WriteFile("/docs/large", noise(300_000))
	line, id := e.overCounted(server)
	folder := t.TempDir()
	content, other := noise(12_000_000), noise(200_000)
	for name, text := range map[string]string{"film": content, "other": other} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	here := func(name string) wire.Location {
		return wire.Location{Connection: wire.LocalID, Path: filepath.ToSlash(folder)[1:] + "/" + name}
	}
	v := e.mounted(id, "--write")
	e.limit("--up", "500k") // so that the film is on its way for a while
	film := e.copy(wire.KeepBoth, wire.Location{Connection: id}, here("film"))
	e.isMoving(film)
	if out := e.pause(); !strings.HasPrefix(out, "Everything is paused. Go on with: ") {
		t.Errorf("pause says %q", out)
	}
	line.isQuiet(t, "after the pause")

	// A command of a script does not hang, and says why. Its transfer stays.
	out, errOut, code := e.run("", "cp", filepath.Join(folder, "other"), id+":")
	if code != 6 || !strings.Contains(errOut, "everything is paused, so the transfer waits") {
		t.Errorf("cp in the pause: code %d, %s%s", code, out, errOut)
	}
	// Programs hear nothing of it: they save, read, rename and delete.
	got := sh(t, v, `cd "$M/docs" && echo new >new.txt && cat old.txt && mv old.txt older.txt && cat new.txt && wc -c <large && rm large && ls`)
	if want := "old\nnew\n300000\nnew.txt\nolder.txt\n"; strings.ReplaceAll(got, " ", "") != want {
		t.Errorf("programs in the pause have seen\n%s", got)
	}
	if left := e.unsent(); len(left) != 1 || left[0].Reason == nil || left[0].Reason.Code != wire.CodePaused {
		t.Errorf("not sent: %+v", left)
	}
	if _, isThere := server.ReadFile("/docs/new.txt"); isThere {
		t.Error("the server has what a program has saved in the pause")
	}

	// It outlasts an engine that was killed.
	e.stop(syscall.SIGKILL)
	e.launch()
	line.isQuiet(t, "in the next engine")
	if now := e.transfer(http.MethodGet, film, ""); now.State != wire.TransferWaiting || now.Reason == nil || now.Reason.Code != wire.CodePaused || now.Files.Failed != 0 {
		t.Errorf("the transfer is %+v", now)
	}
	if out, _, _ := e.run("", "status"); !strings.Contains(out, "Paused:  everything; go on with: ") {
		t.Errorf("status says %q", out)
	}

	e.limit("--up", "none")
	e.goesOnWithAll()
	e.complete(film)
	if left := e.sent(); len(left) > 0 {
		t.Errorf("not sent: %+v", left)
	}
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(50 * time.Millisecond) {
		if got, _ := server.ReadFile("/other"); got == other {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("what the command wanted never comes")
		}
	}
	if got, _ := server.ReadFile("/film"); got != content {
		t.Errorf("the film has %d other bytes", len(got))
	}
	if got, _ := server.ReadFile("/docs/new.txt"); got != "new\n" {
		t.Errorf("what a program has saved is %q", got)
	}
}
