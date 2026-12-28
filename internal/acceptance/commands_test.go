//go:build unix

package acceptance

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// cp runs the command in a folder. All its files have to arrive.
func (e *engine) cp(folder string, args ...string) {
	e.t.Helper()
	c := e.command(append([]string{"cp"}, args...)...)
	c.Dir = folder
	c.Env = append(c.Env[:len(c.Env):len(c.Env)], "PWD="+folder)
	if out, err := c.CombinedOutput(); err != nil {
		e.t.Errorf("cp %q: %v\n%s", args, err, out)
	}
}

// The engine writes a control character as a symbol, and a real symbol with a quote sign. Both
// names are next to each other here, so a file that is taken for the other one is noticed.
func TestNamesThatTheEngineWritesInAnotherWay(t *testing.T) {
	t.Parallel()
	e := start(t)
	source := t.TempDir()
	names := []string{"a‛b", "a‛‛b", "‛", "␀", "‛␀", "／", "‛／", "␠", "．", "．．", "．a"}
	for c := rune(1); c < ' '; c++ {
		names = append(names, string(c), string('␀'+c), "x"+string(c)+string('␀'+c))
	}
	names = append(names, "\x7f", "␡", "\x7f␡", "␊\n\n␊")
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(source, name), fmt.Appendf(nil, "this is %q", name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want := readTree(t, source)
	folder := filepath.Join(t.TempDir(), "line\nbreak␊symbol")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	e.cp(source, append(names, folder)...)
	wantTree(t, folder, want)
	wantTree(t, source, want)
}

func TestCopyOfWhatALinkLeadsTo(t *testing.T) {
	t.Parallel()
	e := start(t)
	source, target := t.TempDir(), t.TempDir()
	err := errors.Join(
		os.Mkdir(filepath.Join(source, "docs"), 0o700),
		os.WriteFile(filepath.Join(source, "docs", "a.txt"), []byte("content"), 0o600),
		os.Symlink("docs", filepath.Join(source, "link")),
		os.Symlink(target, filepath.Join(source, "there")),
	)
	if err != nil {
		t.Fatal(err)
	}
	e.cp(source, "link/", "there")
	want := tree{}
	for path, text := range readTree(t, filepath.Join(source, "docs")) {
		want["docs/"+path] = text
	}
	want["docs/"] = ""
	wantTree(t, target, want)
}

// Only the engine can delete what a cancelled copy has left at a server, and only as long as it
// knows the connection.
func TestConnectionWithAnUnfinishedCopy(t *testing.T) {
	t.Parallel()
	for _, returns := range []bool{true, false} {
		t.Run(fmt.Sprintf("the server comes back %t", returns), func(t *testing.T) {
			t.Parallel()
			e := start(t)
			source, _ := folder(t, 40)
			server, h := hookedServer(t)
			h.set(func() { h.write = slowly })
			from, to := e.add("local", source, nil), e.addTrusted(server)
			id := e.copy("", wire.Location{Connection: to}, wire.Location{Connection: from})
			e.halfWay(id, 5)
			// Between two files, only the marker is there.
			for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(time.Millisecond) {
				unfinished := 0
				for name := range server.Tree("/") {
					if strings.Contains(name, "fb-") {
						unfinished++
					}
				}
				if unfinished > 1 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("no copy is on its way")
				}
			}
			if returns {
				server.Freeze()
			} else {
				server.Close()
			}
			e.transfer(http.MethodPost, id, "/cancel")

			remove := func() error { return e.do(http.MethodDelete, "/v1/connections/"+to, nil, nil) }
			if e := wantCode(t, remove(), wire.CodeInUse); !strings.Contains(e.Message, " at the target") {
				t.Errorf("the message is %q", e.Message)
			}
			if !returns {
				if out, errOut, code := e.run("", "connections", "rm", "--force", to); code != 0 {
					t.Errorf("with force: code %d, %s%s", code, out, errOut)
				}
				if _, err := e.list(to, ""); wire.CodeOf(err) != wire.CodeNotFound {
					t.Errorf("after the removal: %v", err)
				}
				return
			}
			// It does not matter whether the transfer is still in the list.
			if err := e.do(http.MethodDelete, "/v1/transfers/"+id, nil, nil); err != nil {
				t.Fatal(err)
			}
			if _, errOut, code := e.run("", "connections", "rm", to); code != 1 || !strings.Contains(errOut, "force") {
				t.Errorf("without the transfer: code %d, %s", code, errOut)
			}
			server.Unfreeze()
			for deadline := time.Now().Add(60 * time.Second); remove() != nil; time.Sleep(20 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatalf("still in use: %v", remove())
				}
			}
			for name := range server.Tree("/") {
				if strings.Contains(name, "fb-") {
					t.Errorf("%s is left", name)
				}
			}
		})
	}
}

func TestClearTheListOfTransfers(t *testing.T) {
	t.Parallel()
	e := start(t)
	source, target := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "a.txt"), []byte("content"), 0o600); err != nil {
		t.Fatal(err)
	}
	from, to := e.add("local", source, nil), wire.Location{Connection: e.add("local", target, nil)}
	begin := func(onConflict, path string) string {
		id := e.copy(onConflict, to, wire.Location{Connection: from, Path: path})
		e.finished(id)
		return id
	}
	begin("", "a.txt")
	skipped := begin(wire.Skip, "a.txt")
	renamed := begin("", "a.txt")
	failed := begin("", "missing")
	if got := e.transfer(http.MethodGet, skipped, ""); got.Files.Skipped != 1 {
		t.Errorf("not skipped: %+v", got)
	}
	if got := e.transfer(http.MethodGet, renamed, ""); len(got.Warnings) != 1 {
		t.Errorf("no warning: %+v", got)
	}
	if out, errOut, code := e.run("", "transfers", "clear"); code != 0 || out != "Removed from the list: 2\n" {
		t.Errorf("code %d, %s%s", code, out, errOut)
	}
	var left []wire.Transfer
	if err := e.do(http.MethodGet, "/v1/transfers", nil, &left); err != nil {
		t.Fatal(err)
	}
	if len(left) != 2 || left[0].ID != failed || left[1].ID != renamed {
		t.Errorf("left are %+v, want %s and %s", left, failed, renamed)
	}
	if names := readTree(t, target); len(names) != 2 {
		t.Errorf("the target has %v", names)
	}
}
