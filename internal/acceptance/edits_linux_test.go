package acceptance

import (
	"bufio"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
)

// Somebody edits a file on real servers: Samba, vsftpd and ProFTPD.
func TestEditOnRealServers(t *testing.T) {
	atEveryRealServer(t, func(t *testing.T, p *place, _ realServer) { editing(t, p) })
}

// "filebridge edit" at a terminal: while the editor is open, somebody else saves the file, and the command asks which version stays.
func TestEditAtATerminal(t *testing.T) {
	t.Parallel()
	for answer, want := range map[string]struct{ text, said string }{
		"mine":   {"mine", "The server has what you have saved."},
		"b":      {"theirs", "The server has what you have saved."}, // both; the first letter is enough
		"theirs": {"theirs", "Nothing was changed."},                // in the editor, which has opened the version of the server
		"keep":   {"theirs", "only on this computer now"},
	} {
		t.Run(answer, func(t *testing.T) {
			t.Parallel()
			e, dir := start(t), t.TempDir()
			put(t, dir, map[string]string{"plan.txt": "first", "beside": "b"})
			id := e.addTrusted(testssh.Start(t, testssh.Config{Dir: dir}))
			home, bin := t.TempDir(), t.TempDir()
			editor := filepath.Join(bin, "editor")
			if err := os.WriteFile(editor, []byte("#!/bin/sh\nif [ -e '"+bin+"/again' ]; then cp \"$1\" '"+bin+"/again'; sleep 4; exit; fi\n"+
				"touch '"+bin+"/again'\nprintf theirs >'"+filepath.Join(dir, "plan.txt")+"'\nprintf mine >\"$1\"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			user, program := terminal(t)
			c := e.command("edit", id+":plan.txt")
			c.Env = append(slices.Clone(e.env), "EDITOR="+editor, "VISUAL=", "HOME="+home)
			c.Stdin, c.Stdout, c.Stderr = program, program, program
			if err := c.Start(); err != nil {
				t.Fatal(err)
			}
			said := make(chan string, 1)
			go func() {
				var all strings.Builder
				isAnswered := false
				for r := bufio.NewReader(user); ; {
					b, err := r.ReadByte()
					if err != nil {
						break
					}
					all.WriteByte(b)
					if !isAnswered && strings.HasSuffix(all.String(), "Your choice: ") {
						isAnswered = true
						time.Sleep(100 * time.Millisecond)
						_, _ = user.WriteString(answer + "\n")
					}
				}
				said <- all.String()
			}()
			isLate := time.AfterFunc(time.Minute, func() { _ = c.Process.Kill() }) // or nobody would read what it has said
			err := c.Wait()
			isLate.Stop()
			program.Close()
			text := <-said
			if err != nil || !strings.Contains(text, "was changed at the server while you edited it") || !strings.Contains(text, want.said) {
				t.Errorf("it has ended with %v and said:\n%s", err, text)
			}
			files := readFiles(t, dir)
			if files["plan.txt"] != want.text {
				t.Errorf("the server has %q", files)
			}
			isThere := map[string]bool{
				"b":      slices.ContainsFunc(slices.Collect(maps.Keys(files)), func(name string) bool { return strings.HasPrefix(name, "plan (conflict ") && files[name] == "mine" }),
				"mine":   slices.Contains(trashed(t, dir), "theirs"),
				"keep":   readFiles(t, home)["plan.txt"] == "mine",
				"theirs": strings.Contains(first(e.run("", "unsent")), "was deleted before it was sent") && readFiles(t, bin)["again"] == "theirs",
			}[answer]
			if !isThere {
				t.Errorf("the other version is nowhere: %q", files)
			}
		})
	}
}

func first(out, _ string, _ int) string { return out }
