//go:build unix

package acceptance

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A program reads two files and saves them much later. Meanwhile somebody else puts a newer version of one there, which keeps its old time, and
// the engine ends, or crashes, or lets programs save there only since then. Their version stays at its place. The other file becomes no
// conflict for nothing, as long as the engine can know what the program has seen.
func TestVolumeWithAProgramThatGoesOn(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		mount   []string
		between func(e *engine, v wire.Volume)
		isKnown bool
	}{
		"another engine": {[]string{"--write", "--at-start"}, func(e *engine, v wire.Volume) {
			if code := e.stop(syscall.SIGTERM); code != 0 {
				t.Errorf("the engine has ended with %d", code)
			}
			e.launch()
		}, true},
		"a crash": {[]string{"--write", "--at-start"}, func(e *engine, v wire.Volume) {
			_ = e.process.Process.Kill()
			<-e.done
			e.launch()
		}, isMac}, // where all programs count as one, a crash makes only those files unknown that somebody has changed since the day before
		"writing is allowed": {nil, func(e *engine, v wire.Volume) {
			for _, args := range [][]string{{"unmount", "NAS"}, {"mount", v.Connection + ":", "--write"}} {
				if out, errOut, code := e.run("", args...); code != 0 {
					t.Fatalf("%q: %s%s", args, out, errOut)
				}
			}
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, _ := startAtHome(t)
			dir := t.TempDir()
			put := func(name, text string, age time.Duration) {
				at := time.Now().Add(-age)
				path := filepath.Join(dir, name)
				if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(path, at, at); err != nil {
					t.Fatal(err)
				}
			}
			put("letter.txt", "Dear Ada\n", 48*time.Hour)
			put("list.txt", "bread\n", 48*time.Hour)
			v := e.mounted(e.addTrusted(testssh.Start(t, testssh.Config{Dir: dir})), append([]string{"--name", "NAS"}, test.mount...)...)
			editor := programAt(v, `python3 -c '
import sys
all = {name: open(name).read() for name in sys.argv[1:]}
print("open", flush=True)
sys.stdin.readline()
for name, text in all.items(): open(name, "w").write(text + "from here\n")
' "$M/letter.txt" "$M/list.txt"`)
			editor.Stderr = os.Stderr
			in, err1 := editor.StdinPipe()
			out, err2 := editor.StdoutPipe()
			if err1 != nil || err2 != nil {
				t.Fatal(err1, err2)
			}
			if err := editor.Start(); err != nil {
				t.Fatal(err)
			}
			if line, err := bufio.NewReader(out).ReadString('\n'); line != "open\n" {
				t.Fatalf("the program says %q: %v", line, err)
			}
			put("letter.txt", "Dear Grace, with a whole day of work\n", time.Hour)
			test.between(e, v)
			e.until(v, wire.VolumeOn)
			if _, err := io.WriteString(in, "\n"); err != nil {
				t.Fatal(err)
			}
			wantEnd(t, editor, "the program", time.Minute)
			if left := e.sent(); len(left) > 0 {
				t.Fatalf("not sent: %+v", left)
			}
			all, conflicts := texts(t, dir), map[string]int{}
			for path, text := range all {
				if before, _, isConflict := strings.Cut(path, " (conflict "); isConflict && strings.HasSuffix(text, "from here\n") {
					conflicts[before]++
				}
			}
			if all["letter.txt"] != "Dear Grace, with a whole day of work\n" || conflicts["letter"] != 1 {
				t.Errorf("the version of somebody else was replaced, or that of the program is gone: %q", all)
			}
			if isReplaced := all["list.txt"] == "bread\nfrom here\n" && conflicts["list"] == 0; isReplaced != test.isKnown {
				t.Errorf("the file that nobody else has changed: %q", all)
			}
		})
	}
}
