//go:build unix

package acceptance

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator/testvault"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The same file is open twice: in a mounted folder and as an edit. What the edit has saved is in the folder at once, and neither takes away what
// the other one has not seen.
func TestVolumeBesideAnEdit(t *testing.T) {
	t.Parallel()
	e, _ := startAtHome(t)
	dir := t.TempDir()
	put(t, dir, map[string]string{"plan.txt": "first", "beside": "b"})
	id := onServer(e, dir)
	v := e.mounted(id, "--name", "NAS", "--write")
	inFolder := filepath.Join(v.Place, "plan.txt")
	reads := func(want string) {
		t.Helper()
		var got []byte
		var err error
		for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
			if got, err = os.ReadFile(inFolder); err == nil && string(got) == want {
				return
			}
		}
		t.Errorf("the folder has %q, %v, want %q", got, err, want)
	}
	reads("first")
	is := e.edit(wire.Location{Connection: id, Path: "plan.txt"}, false)
	empty := filepath.Join(e.dirs.Root, "Open files", "empty")
	if err := os.Mkdir(empty, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, errOut, code := e.run("", "mount", id, empty); code == 0 || !strings.Contains(errOut, "keeps its own files") {
		t.Errorf("a server was mounted among the copies: %s%s", out, errOut)
	}
	e.untilSent(is.ID, save(t, is.File, "by the edit"))
	reads("by the edit")

	save(t, inFolder, "by a program in the folder")
	if left := e.sent(); len(left) > 0 {
		t.Fatalf("not sent: %+v", left)
	}
	const mine = "by the edit, which has not seen that"
	saved := save(t, is.File, mine)
	asks := e.untilEdit(is.ID, "asking", func(is wire.Edit) bool { return is.Question == wire.QuestionChanged && is.Theirs != nil })
	if got, err := os.ReadFile(filepath.Join(dir, "plan.txt")); err != nil || string(got) != "by a program in the folder" {
		t.Errorf("without a question, the server has %q, %v", got, err)
	}
	// The programs in the folder have closed the file, and so nothing keeps the answer up, also on a Mac, where nobody is told of that.
	answer := wire.EditAnswer{Question: wire.QuestionChanged, Choice: wire.ChoiceMine, Seen: asks.Theirs}
	if err := e.do(http.MethodPost, "/v1/edits/"+is.ID+"/answer", answer, nil); err != nil {
		t.Fatalf("the answer %q: %v", answer.Choice, err)
	}
	e.untilSent(is.ID, saved)
	reads(mine)

	// A program in the folder gives the file another name while the edit has it open, and deletes it.
	if err := os.Rename(inFolder, filepath.Join(v.Place, "renamed.txt")); err != nil {
		t.Fatal(err)
	}
	after := save(t, is.File, "after the rename")
	now := e.untilEdit(is.ID, "sent or asking", func(is wire.Edit) bool {
		return is.State == wire.EditAsks || is.State == wire.EditOpen && is.SentAt != nil && is.SentAt.After(after)
	})
	files := readFiles(t, dir)
	if now.State == wire.EditOpen && files["renamed.txt"] != "after the rename" || now.State == wire.EditAsks && files["renamed.txt"] != "by the edit, which has not seen that" {
		t.Errorf("after a rename: %+v, and the server has %q", now, files)
	}
	for _, text := range []string{"first", "by the edit", "by a program in the folder"} {
		if !slices.Contains(trashed(t, dir), text) {
			t.Errorf("%q is gone", text)
		}
	}
}

// Where a save could replace nothing, a file is not opened to edit, and nothing is fetched. It can be read all the same.
func TestEditWhereNothingCanBeReplaced(t *testing.T) {
	t.Parallel()
	for name, connect := range map[string]func(e *engine) (id, file, content string){
		"an object store": func(e *engine) (string, string, string) {
			b := inBucket(e, nil)
			b.put("home/a.txt", "home/b.txt")
			return b.connection, "home/a.txt", "this is home/a.txt"
		},
		"a vault in an object store": func(e *engine) (string, string, string) {
			tr, err := testvault.Unzip("../cryptomator/testdata/theirs.zip")
			if err != nil {
				e.t.Fatal(err)
			}
			plain, err := tr.Plain(testvault.TheirPassphrase)
			if err != nil {
				e.t.Fatal(err)
			}
			b := inBucket(e, nil)
			for path, content := range tr {
				if content != nil {
					b.inside.Put("vault/"+path, string(content))
				}
			}
			e.secrets = append(e.secrets, testvault.TheirPassphrase)
			if _, errOut, code := e.run(testvault.TheirPassphrase+"\n", "encrypt", b.connection+":vault", "--secret", "password", "--label", "Photos"); code != 0 {
				e.t.Fatal(errOut)
			}
			var all []wire.Connection
			if err := e.do(http.MethodGet, "/v1/connections", nil, &all); err != nil {
				e.t.Fatal(err)
			}
			for _, file := range slices.Sorted(maps.Keys(plain)) {
				if text, isFile := strings.CutPrefix(plain[file], "file "); isFile {
					return all[slices.IndexFunc(all, func(c wire.Connection) bool { return c.Label == "Photos" })].ID, file, text
				}
			}
			return "", "", ""
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := start(t)
			id, file, content := connect(e)
			err := e.do(http.MethodPost, "/v1/edits", wire.NewEdit{Connection: id, Path: file}, nil)
			if wire.CodeOf(err) != wire.CodeCannotWrite {
				t.Errorf("to edit %q: %v", file, err)
			}
			if left := readFiles(t, e.dirs.Root); slices.ContainsFunc(slices.Collect(maps.Keys(left)), func(path string) bool { return strings.HasPrefix(path, "Open files/") }) {
				t.Error("something was fetched")
			}
			is := e.edit(wire.Location{Connection: id, Path: file}, true)
			if text, err := os.ReadFile(is.File); err != nil || string(text) != content {
				t.Errorf("the copy to read has %.40q, %v", text, err)
			}
			if _, err := e.endEdit(is.ID); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestSaveAnEditInAnSFTPVault(t *testing.T) {
	t.Parallel()
	e := start(t)
	server, folder, want := serverWithTheirVault(t)
	e.secrets = append(e.secrets, testvault.TheirPassphrase)
	if _, out, code := e.run(testvault.TheirPassphrase+"\n", "encrypt", e.addTrusted(server)+":vault", "--secret", "password", "--label", "Photos"); code != 0 {
		t.Fatal(out)
	}
	name := "-begins like an option"
	if !strings.HasPrefix(want[name], "file ") {
		t.Fatal("missing test file")
	}
	copy := e.edit(wire.Location{Connection: e.connectionNamed("Photos").ID, Path: name}, false)
	if copy.ReadOnly || !copy.IsEncrypted {
		t.Fatal("the writable copy has no warning about local storage")
	}
	e.untilSent(copy.ID, save(t, copy.File, "edited on this computer"))
	if _, err := e.endEdit(copy.ID); err != nil {
		t.Fatal(err)
	}
	want[name] = "file edited on this computer"
	got, err := vaultOnDisk(t, filepath.Join(folder, "vault")).Plain(testvault.TheirPassphrase)
	if err != nil || !maps.Equal(got, want) {
		t.Fatalf("the vault does not have exactly the edited files: %v", err)
	}
}

// Somebody gives up before the copy is here: nothing of it stays. And a server whose key nobody knows is no reason to wait for a window that never comes.
func TestEditGivenUpWhileItIsFetched(t *testing.T) {
	t.Parallel()
	e, dir := start(t), t.TempDir()
	put(t, dir, map[string]string{"film.bin": strings.Repeat("0123456789abcdef", 200<<20/16), "beside": "b"})
	server := testssh.Start(t, testssh.Config{Dir: dir})
	unknown := e.add("sftp", "", server.Options())
	for _, isReadOnly := range []bool{false, true} {
		err := e.do(http.MethodPost, "/v1/edits", wire.NewEdit{Connection: unknown, Path: "film.bin", ReadOnly: isReadOnly}, nil)
		wantChallenge(t, err)
	}
	id := e.addTrusted(server)
	for i := range 4 {
		var is wire.Edit
		if err := e.do(http.MethodPost, "/v1/edits", wire.NewEdit{Connection: id, Path: "film.bin"}, &is); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Duration(i) * 60 * time.Millisecond)
		if _, err := e.endEdit(is.ID); err != nil {
			t.Errorf("after %d ms: %v", i*60, err)
		}
	}
	var all wire.Edits
	if err := e.do(http.MethodGet, "/v1/edits", nil, &all); err != nil || len(all.Edits)+len(all.Strays) != 0 {
		t.Errorf("open are %+v, %v", all, err)
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		left, err := os.ReadDir(filepath.Join(e.dirs.Root, "Open files"))
		if err == nil && len(left) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Errorf("%v is left, %v", left, err)
			break
		}
	}
	for _, missing := range []string{"nothing", "."} {
		if err := e.do(http.MethodPost, "/v1/edits", wire.NewEdit{Connection: id, Path: missing}, nil); err == nil {
			t.Errorf("%q was opened", missing)
		}
	}
}

// Somebody gives the file another name on the screens, or deletes it, while it is open. A save is never put at a place of which nobody knows, and is not lost.
func TestEditWhilePeopleMoveTheFile(t *testing.T) {
	t.Parallel()
	for _, step := range []wire.Operation{wire.OperationMove, wire.OperationDelete} {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			e, dir := start(t), t.TempDir()
			put(t, dir, map[string]string{"d/plan.txt": "first", "d/beside": "b"})
			id := e.addTrusted(testssh.Start(t, testssh.Config{Dir: dir}))
			at := wire.Location{Connection: id, Path: "d/plan.txt"}
			is := e.edit(at, false)
			e.untilSent(is.ID, save(t, is.File, "second"))
			n := wire.NewTransfer{Operation: step, Sources: wire.Sources(at)}
			if step == wire.OperationMove {
				n.Target, n.Name = &wire.Location{Connection: id, Path: "d"}, "other.txt"
			}
			var done wire.Transfer
			if err := e.do(http.MethodPost, "/v1/transfers", n, &done); err != nil {
				t.Fatal(err)
			}
			e.finished(done.ID)
			save(t, is.File, "third")
			e.untilEdit(is.ID, "asking", func(is wire.Edit) bool { return is.Question == wire.QuestionGone })
			files := readFiles(t, dir)
			if _, isThere := files["d/plan.txt"]; isThere || step == wire.OperationMove && files["d/other.txt"] != "second" {
				t.Errorf("before the answer, the server has %q", files)
			}
			// As long as it is open and not at the server, nothing else gets its place.
			var made wire.Entry
			if err := e.do(http.MethodPost, "/v1/connections/"+id+"/files", wire.NewFile{Path: "d/plan.txt"}, &made); wire.CodeOf(err) != wire.CodeInUse || !strings.Contains(err.Error(), "open in a program") {
				t.Errorf("a new file at its place: %v", err)
			}
			e.answerEdit(is.ID, wire.EditAnswer{Question: wire.QuestionGone, Choice: wire.ChoiceMine})
			e.untilEdit(is.ID, "sent", func(is wire.Edit) bool { return is.State == wire.EditOpen })
			if files := readFiles(t, dir); files["d/plan.txt"] != "third" {
				t.Errorf("after the answer, the server has %q", files)
			}
		})
	}
}

// A save in a copy that is only to read is nowhere else. No list says that the servers have everything.
func TestUnsentInACopyToRead(t *testing.T) {
	t.Parallel()
	e, dir := start(t), t.TempDir()
	put(t, dir, map[string]string{"a.txt": "first"})
	id := e.addTrusted(testssh.Start(t, testssh.Config{Dir: dir}))
	is := e.edit(wire.Location{Connection: id, Path: "a.txt"}, true)
	if out, errOut, code := e.run("", "unsent"); code != 0 || !strings.Contains(out, "The servers have everything") {
		t.Errorf("before the save: %d, %s%s", code, out, errOut)
	}
	if err := errors.Join(os.Chmod(is.File, 0o600), os.WriteFile(is.File, []byte("only here"), 0o600)); err != nil {
		t.Fatal(err)
	}
	e.untilEdit(is.ID, "asking", func(is wire.Edit) bool { return is.Question == wire.QuestionReadOnly })
	if out, errOut, code := e.run("", "unsent"); code != 0 || strings.Contains(out, "The servers have everything") || !strings.Contains(out, "a.txt is open in a program") {
		t.Errorf("after it: %d, %s%s", code, out, errOut)
	}
}

// A program saves a thousand times in a minute. The last save arrives, no half of one ever does, and there are few uploads.
func TestEditWithManySaves(t *testing.T) {
	t.Parallel()
	e, dir := start(t), t.TempDir()
	put(t, dir, map[string]string{"a.txt": "first", "beside": "b"})
	id := e.addTrusted(testssh.Start(t, testssh.Config{Dir: dir}))
	is := e.edit(wire.Location{Connection: id, Path: "a.txt"}, false)
	content := func(n int) string { return strings.Repeat(fmt.Sprintf("save %04d\n", n), 2000) }
	for n := range 400 {
		if n%2 == 0 {
			save(t, is.File, content(n))
		} else if err := os.WriteFile(is.File+".tmp", []byte(content(n)), 0o600); err != nil {
			t.Fatal(err)
		} else if err := os.Rename(is.File+".tmp", is.File); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	e.untilEdit(is.ID, "sent", func(is wire.Edit) bool { return is.State == wire.EditOpen && is.SentAt != nil })
	if got, err := os.ReadFile(filepath.Join(dir, "a.txt")); err != nil || string(got) != content(399) {
		t.Errorf("the server has %.20q, %v", got, err)
	}
	old := trashed(t, dir)
	for _, text := range old {
		if text != "first" && (len(text) != len(content(0)) || strings.Count(text, text[:10]) != 2000) {
			t.Errorf("the trash has a part of a save, or a mix: %d bytes, %.20q", len(text), text)
		}
	}
	if len(old) > 10 {
		t.Errorf("%d versions were sent", len(old))
	}
}

// "filebridge open" with programs of this test in the place of those of a desktop: what is opened, and what is not.
func TestOpenCommand(t *testing.T) {
	t.Parallel()
	dir, desk := t.TempDir(), t.TempDir()
	said := filepath.Join(desk, "said")
	bin := filepath.Join(desk, "bin")
	programs := map[string]string{
		"xdg-open": `[ "$#" = 1 ] && printf 'open|%s\n' "$1" >>"$OPEN_LOG"`,
		"xdg-mime": `case "$2:$3" in filetype:*) echo image/jpeg ;; default:*) echo my.desktop ;; esac`,
		"edit":     `[ "$#" = 1 ] && printf 'edit|%s\n' "$1" >>"$OPEN_LOG"`,
	}
	if isMac {
		bin = filepath.Dir(program) // see writeOverlay
		programs = map[string]string{"open": `case "$#:$1" in
			1:/*) printf 'open|%s\n' "$1" >>"$OPEN_LOG" ;;
			2:-t) printf 'edit|%s\n' "$2" >>"$OPEN_LOG" ;;
			*) exit 1 ;;
		esac`}
	}
	for name, script := range programs {
		put(t, bin, map[string]string{name: "#!/bin/sh\n" + script + "\n"})
		if err := os.Chmod(filepath.Join(bin, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	put(t, desk, map[string]string{"share/applications/my.desktop": "[Desktop Entry]\nExec=" + filepath.Join(bin, "edit") + " %f\n"})
	e := start(t)
	put(t, dir, map[string]string{"photo $(x).jpg": "\xff\xd8\xff", "page.html": "<script>", "setup.exe": "MZ\x90\x00", "photo.jpg": "MZ\x90\x00\x03", "Notes.desktop": "[Desktop Entry]\nExec=touch hacked"})
	id := e.addTrusted(testssh.Start(t, testssh.Config{Dir: dir}))
	run := func(args ...string) (string, int) {
		c := e.command(args...)
		c.Env = append(slices.Clone(e.env), "OPEN_LOG="+said, "DISPLAY=:none", "WAYLAND_DISPLAY=", "XDG_DATA_DIRS="+filepath.Join(desk, "share"), "XDG_DATA_HOME="+desk, "INVOCATION_ID=", "PATH="+bin+":"+os.Getenv("PATH"))
		out, _ := c.CombinedOutput()
		return string(out), c.ProcessState.ExitCode()
	}
	opened := 0
	for name, want := range map[string]string{"photo $(x).jpg": "open|", "page.html": "edit|", "Notes.desktop": "edit|", "setup.exe": "", "photo.jpg": ""} {
		refused := "filebridge starts none"
		if isMac && name == "page.html" {
			want, refused = "", "TextEdit would show this page"
		}
		if want != "" {
			opened++
		}
		_ = os.Remove(said)
		out, code := run("open", id+":"+name)
		got, _ := os.ReadFile(said)
		isRight := want == "" && len(got) == 0 && code == 1 && strings.Contains(out, refused) ||
			want != "" && code == 0 && strings.HasPrefix(string(got), want) && strings.HasSuffix(strings.TrimSpace(string(got)), "/"+name)
		if !isRight {
			t.Errorf("%s: code %d, started %q: %s", name, code, got, out)
		}
	}
	var all wire.Edits
	if err := e.do(http.MethodGet, "/v1/edits", nil, &all); err != nil || len(all.Edits) != opened {
		t.Errorf("open are %+v, %v: a copy of a program is left, or one is missing", all, err)
	}
	out, code := run("open", "--read", id+":photo $(x).jpg")
	if code != 0 || !strings.Contains(out, "Opened to read") {
		t.Errorf("open --read: %d, %s", code, out)
	}
	c := e.command("open", id+":photo $(x).jpg")
	c.Env = append(slices.Clone(e.env), "SSH_CONNECTION=test")
	if out, _ := c.CombinedOutput(); c.ProcessState.ExitCode() != 1 || !strings.Contains(string(out), "there is no desktop here") {
		t.Errorf("without a desktop: %d, %s", c.ProcessState.ExitCode(), out)
	}
}
