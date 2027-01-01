//go:build unix

package acceptance

import (
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The first script of README.md, as cron runs it: silent if all is well, and otherwise it says what is wrong and ends with 1. No night stands in the way of
// the next one, also if the server stands still in the middle of a file and comes back during the day, or is not there at all.
func TestCopyEveryNight(t *testing.T) {
	t.Parallel()
	readme := readFile(t, "../../README.md")
	_, script, isThere := strings.Cut(readme, "#!/bin/sh\n# Copies what is new")
	script, _, isWhole := strings.Cut(script, "\n```")
	if !isThere || !isWhole || strings.Count(script, " 4h ") != 1 {
		t.Fatal("README.md has another script")
	}
	e := start(t)
	to, line := behindACable(e)
	if err := e.do(http.MethodPatch, "/v1/connections/"+to.connection, map[string]string{"label": "NAS"}, nil); err != nil {
		t.Fatal(err)
	}
	home, bin := t.TempDir(), t.TempDir()
	if err := os.Symlink(program, filepath.Join(bin, "filebridge")); err != nil {
		t.Fatal(err)
	}
	put(t, home, map[string]string{"Documents/one.txt": noise(300_000), "Documents/two.txt": noise(300_000)})
	put(t, to.root, map[string]string{"laptop/": ""})
	run := func(limit string) (out string, code int) {
		c := e.command()
		c.Path, c.Args = "/bin/sh", []string{"sh", "-c", "#" + strings.Replace(script, " 4h ", " "+limit+" ", 1)}
		c.Env = append(c.Env, "HOME="+home, "PATH="+bin+":/usr/bin:/bin")
		said, _ := c.CombinedOutput()
		return string(said), c.ProcessState.ExitCode()
	}
	night := func(when, limit string, code int, texts ...string) {
		t.Helper()
		out, got := run(limit)
		if got != code || len(texts) == 0 && out != "" {
			t.Errorf("%s: the script ended with %d, want %d:\n%s", when, got, code, out)
		}
		wantTexts(t, when, out, texts...)
	}
	sent := 0
	line.mu.Lock()
	line.seen = func(_ net.Conn, some []byte) { // which has the lock
		if sent += len(some); sent > 100_000 {
			line.frozen, line.seen = make(chan struct{}), nil
		}
	}
	line.mu.Unlock()
	night("it stands still in the middle of a file", "4s", 1, "THE TIME WAS OVER, and something is missing:", "gave up after 4 seconds; the transfer was ")
	line.mu.Lock()
	line.seen = nil // a slow computer has not come so far
	line.mu.Unlock()
	line.setFrozen(false)
	// The half of a file goes as soon as the engine asks the server again, and until then the place is in use, as README.md says. Every other night comes later.
	for end := time.Now().Add(time.Minute); ; time.Sleep(200 * time.Millisecond) {
		out, code := run("2m")
		if code == 0 && out == "" {
			break
		}
		if wantTexts(t, "it is back", out, "THE BACKUP HAS FAILED (1):", "another transfer still works with it"); t.Failed() || time.Now().After(end) {
			t.Fatalf("the script ended with %d:\n%s", code, out)
		}
	}
	for _, name := range []string{"one.txt", "two.txt"} {
		if readFile(t, filepath.Join(to.root, "laptop/Documents", name)) != readFile(t, filepath.Join(home, "Documents", name)) {
			t.Errorf("%s is another one at the server", name)
		}
	}
	line.setCut(true)
	night("it is off", "3s", 1, "THE TIME WAS OVER, and something is missing:", "gave up after 3 seconds; the transfer was ")
	line.setCut(false)
	// Somebody has paused everything and forgets it. Each night says so, and what the first one has begun goes on by itself after that.
	put(t, home, map[string]string{"Documents/three.txt": noise(300_000)})
	e.pause()
	waiting := func() string {
		t.Helper()
		var all []wire.Transfer
		if err := e.do(http.MethodGet, "/v1/transfers", nil, &all); err != nil {
			t.Fatal(err)
		}
		left := slices.DeleteFunc(all, func(tr wire.Transfer) bool {
			return tr.State == wire.TransferFinished || tr.State == wire.TransferCancelled
		})
		if len(left) != 1 || left[0].Target == nil || *left[0].Target != to.at("laptop") {
			t.Fatalf("expected only the backup of Documents to wait, got %+v", left)
		}
		return left[0].ID
	}
	night("a pause", "2m", 1, "EVERYTHING IS PAUSED, so the backup waits.")
	id := waiting()
	night("the night after it", "2m", 1, "EVERYTHING IS PAUSED, so the backup waits.")
	if next := waiting(); next != id {
		t.Fatalf("another night replaced the waiting backup %s with %s", id, next)
	}
	e.goesOnWithAll()
	// The name can be there while the engine still checks the copy. Only when that ends is the place free for the next night.
	e.complete(id)
	if readFile(t, filepath.Join(to.root, "laptop/Documents/three.txt")) != readFile(t, filepath.Join(home, "Documents/three.txt")) {
		t.Error("three.txt is another one at the server after the pause")
	}
	if err := os.Symlink("one.txt", filepath.Join(home, "Documents/link.txt")); err != nil {
		t.Fatal(err)
	}
	night("with a link", "2m", 0, "The backup is there, but something was left out:\nskipped: ", "link.txt")
}
