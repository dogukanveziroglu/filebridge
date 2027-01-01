//go:build unix

package acceptance

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests open files of servers in programs of this computer, and save them. See docs/design/browser.md, section 3, "Files that are open in a program".

// edit opens a file and waits for its copy.
func (e *engine) edit(at wire.Location, isReadOnly bool) wire.Edit {
	e.t.Helper()
	var is wire.Edit
	if err := e.do(http.MethodPost, "/v1/edits", wire.NewEdit{Connection: at.Connection, Path: at.Path, ReadOnly: isReadOnly}, &is); err != nil {
		e.t.Fatal(err)
	}
	return e.untilEdit(is.ID, "here", func(is wire.Edit) bool { return is.File != "" })
}

func (e *engine) untilEdit(id, what string, is func(wire.Edit) bool) wire.Edit {
	e.t.Helper()
	var now wire.Edit
	for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if err := e.do(http.MethodGet, "/v1/edits/"+id, nil, &now); err != nil {
			e.t.Fatalf("the edit is not %s: %v", what, err)
		}
		if is(now) {
			return now
		}
	}
	e.t.Fatalf("the edit is never %s: %+v %+v", what, now, now.Reason)
	return now
}

// untilSent waits until the server has what was saved after a moment.
func (e *engine) untilSent(id string, after time.Time) wire.Edit {
	e.t.Helper()
	return e.untilEdit(id, "sent", func(is wire.Edit) bool {
		return is.State == wire.EditOpen && is.SentAt != nil && is.SentAt.After(after)
	})
}

func (e *engine) answerEdit(id string, a wire.EditAnswer) wire.Edit {
	e.t.Helper()
	var is wire.Edit
	if err := e.do(http.MethodPost, "/v1/edits/"+id+"/answer", a, &is); err != nil {
		e.t.Fatalf("the answer %q: %v", a.Choice, err)
	}
	return is
}

func (e *engine) endEdit(id string) (ended wire.EndedEdit, err error) {
	return ended, e.do(http.MethodDelete, "/v1/edits/"+id, nil, &ended)
}

func save(t *testing.T, file, text string) time.Time {
	t.Helper()
	now := time.Now()
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return now
}

// editing is all that somebody does with a file in a day.
func editing(t *testing.T, p *place) {
	put(t, p.root, map[string]string{"docs/Bütçe 1.txt": "first", "docs/beside": "b"})
	of := func(name string) string {
		text, err := plain.ReadFile(p.disk(name))
		if err != nil {
			t.Error(err)
		}
		return string(text)
	}
	const name = "docs/Bütçe 1.txt"
	is := p.edit(p.at(name), false)
	if text, err := os.ReadFile(is.File); err != nil || string(text) != "first" || filepath.Base(is.File) != filepath.Base(name) {
		t.Fatalf("the copy %s has %q, %v", is.File, text, err)
	}
	for _, text := range []string{"second, and longer", "third"} {
		p.untilSent(is.ID, save(t, is.File, text))
		if got := of(name); got != text {
			t.Errorf("after a save of %q, the server has %q", text, got)
		}
	}
	var all []wire.Transfer
	if err := p.do(http.MethodGet, "/v1/transfers", nil, &all); err != nil || slices.ContainsFunc(all, func(tr wire.Transfer) bool { return tr.Volume == nil || tr.Volume.ID != wire.EditsID }) {
		t.Errorf("the transfers %+v, %v", all, err)
	}

	// Somebody else, and the answer "mine".
	put(t, p.root, map[string]string{name: "theirs!"})
	save(t, is.File, "fourth")
	asks := p.untilEdit(is.ID, "asking", func(is wire.Edit) bool { return is.Question == wire.QuestionChanged && is.Theirs != nil })
	if got := of(name); got != "theirs!" {
		t.Errorf("without an answer, the server has %q", got)
	}
	if _, err := p.endEdit(is.ID); wire.CodeOf(err) != wire.CodeChanged {
		t.Errorf("the end of what is not at the server: %v", err)
	}
	p.answerEdit(is.ID, wire.EditAnswer{Question: wire.QuestionChanged, Choice: wire.ChoiceMine, Seen: asks.Theirs})
	p.untilEdit(is.ID, "sent", func(is wire.Edit) bool { return is.State == wire.EditOpen })
	if got := of(name); got != "fourth" {
		t.Errorf("after the answer, the server has %q", got)
	}

	// It has gone, and is put there again.
	if err := plain.Remove(p.disk(name)); err != nil {
		t.Fatal(err)
	}
	save(t, is.File, "fifth")
	p.untilEdit(is.ID, "asking", func(is wire.Edit) bool { return is.Question == wire.QuestionGone })
	p.answerEdit(is.ID, wire.EditAnswer{Question: wire.QuestionGone, Choice: wire.ChoiceMine})
	p.untilEdit(is.ID, "sent", func(is wire.Edit) bool { return is.State == wire.EditOpen })
	if got := of(name); got != "fifth" {
		t.Errorf("after the answer, the server has %q", got)
	}
	if ended, err := p.endEdit(is.ID); err != nil || len(ended.Stays) != 0 {
		t.Errorf("the end: %+v, %v", ended, err)
	}
	if _, err := os.Lstat(filepath.Dir(is.File)); err == nil {
		t.Error("the folder of the copy is still there")
	}
	old := trashed(t, p.root)
	for _, text := range []string{"first", "second, and longer", "theirs!"} {
		if !slices.Contains(old, text) {
			t.Errorf("%q is not in the trash, only %q", text, old)
		}
	}
}

// trashed returns the contents of all files in the trashes below a folder. Over FTP, its name has no dot, because some servers would hide it.
func trashed(t *testing.T, root string) (texts []string) {
	t.Helper()
	for path, text := range readFiles(t, root) {
		if strings.Contains(path, "filebridge-trash/") && !strings.HasSuffix(path, "/") {
			texts = append(texts, text)
		}
	}
	return texts
}

func TestEditOverSFTP(t *testing.T) {
	t.Parallel()
	overEverySFTP(t, editing)
}

// Over WebDAV nobody can say who has changed a file but by its size and its time, which has only seconds.
func TestEditOverWebDAV(t *testing.T) {
	t.Parallel()
	e, root := start(t), t.TempDir()
	id := e.add("webdav", "", map[string]string{"url": startDavServer(t, root).URL, "user": "me", "pass": "dav-pass-1"})
	e.secrets = append(e.secrets, "dav-pass-1")
	editing(t, &place{engine: e, root: root, connection: id, remote: true})
}

func TestEditInAnEncryptedFolder(t *testing.T) {
	t.Parallel()
	for name, connect := range map[string]func(e *engine, dir string) string{"hidden names": inEncryptedFolder, "readable names": inReadableFolder} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, source, dir := start(t), t.TempDir(), t.TempDir()
			id := connect(e, dir)
			put(t, source, map[string]string{"secret.txt": "first"})
			e.finished(e.copy("", wire.Location{Connection: id}, wire.Location{Connection: e.add("local", source, nil), Path: "secret.txt"}))
			is := e.edit(wire.Location{Connection: id, Path: "secret.txt"}, false)
			if !is.IsEncrypted {
				t.Error("nobody says that the copy can be read here")
			}
			e.untilSent(is.ID, save(t, is.File, "a second secret"))
			again := e.edit(wire.Location{Connection: id, Path: "secret.txt"}, true)
			if text, err := os.ReadFile(again.File); err != nil || string(text) != "a second secret" {
				t.Errorf("the server has %q, %v", text, err)
			}
			for _, one := range []string{is.ID, again.ID} {
				if _, err := e.endEdit(one); err != nil {
					t.Error(err)
				}
			}
			for path, text := range readFiles(t, e.dirs.Root) {
				if strings.Contains(text, "a second secret") {
					t.Errorf("%s still has it", path)
				}
			}
		})
	}
}

// The engine is killed at any moment, and saves go on meanwhile, also without an engine. At the end the server has the last one. What somebody else has
// saved is there or in the trash, and nothing at the server was ever a part of a file.
func TestEditKilled(t *testing.T) {
	t.Parallel()
	for i := range kills() {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			seed := rand.Uint64()
			t.Logf("seed %d", seed)
			random := rand.New(rand.NewPCG(seed, 0))
			e, dir := start(t), t.TempDir()
			content := func(n int) string { return strings.Repeat(fmt.Sprintf("version %03d\n", n), 20_000) }
			put(t, dir, map[string]string{"a.txt": content(0), "beside": "b"})
			id := e.addTrusted(testssh.Start(t, testssh.Config{Dir: dir}))
			is := e.edit(wire.Location{Connection: id, Path: "a.txt"}, false)
			theirs, last := "", ""
			for n := 1; n <= 6; n++ {
				last = content(n)
				save(t, is.File, last)
				time.Sleep(time.Duration(random.IntN(4000)) * time.Millisecond)
				if n == 4 {
					theirs = content(900)
					put(t, dir, map[string]string{"a.txt": theirs})
				}
				e.stop(syscall.SIGKILL)
				if random.IntN(2) == 0 {
					n++
					last = content(n)
					save(t, is.File, last)
				}
				e.launch()
			}
			if theirs == "" {
				theirs = content(900)
				put(t, dir, map[string]string{"a.txt": theirs})
				last = content(99)
				save(t, is.File, last)
			}
			for done := false; !done; {
				now := e.untilEdit(is.ID, "at rest", func(is wire.Edit) bool {
					return is.State == wire.EditOpen || is.Question == wire.QuestionChanged && is.Theirs != nil
				})
				if now.State == wire.EditOpen {
					time.Sleep(4 * time.Second) // it can have been seen before the last save
					now = e.untilEdit(is.ID, "still", func(is wire.Edit) bool { return is.State == wire.EditOpen || is.State == wire.EditAsks })
					done = now.State == wire.EditOpen
				}
				if !done && now.Theirs != nil {
					_ = e.do(http.MethodPost, "/v1/edits/"+is.ID+"/answer", wire.EditAnswer{Question: wire.QuestionChanged, Choice: wire.ChoiceMine, Seen: now.Theirs}, nil)
				}
			}
			got, err := os.ReadFile(filepath.Join(dir, "a.txt"))
			if err != nil || string(got) != last {
				t.Errorf("the server has %.20q and %d bytes, want %.20q: %v", got, len(got), last, err)
			}
			hasTheirs := false
			for _, text := range trashed(t, dir) {
				if len(text) != len(last) || strings.Count(text, text[:12]) != 20_000 {
					t.Errorf("the trash has a part of a file, or a mix: %d bytes, %.20q", len(text), text)
				}
				hasTheirs = hasTheirs || text == theirs
			}
			if !hasTheirs {
				t.Error("what somebody else has saved is gone")
			}
		})
	}
}

// Two people edit one file from two computers. Nobody's version goes without a question.
func TestEditFromTwoComputers(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	put(t, dir, map[string]string{"plan.txt": "first", "beside": "b"})
	server := testssh.Start(t, testssh.Config{Dir: dir})
	ada, bob := start(t), start(t)
	at := func(e *engine) wire.Location {
		return wire.Location{Connection: e.addTrusted(server), Path: "plan.txt"}
	}
	hers, his := ada.edit(at(ada), false), bob.edit(at(bob), false)
	ada.untilSent(hers.ID, save(t, hers.File, "by Ada"))
	save(t, his.File, "by Bob")
	asks := bob.untilEdit(his.ID, "asking", func(is wire.Edit) bool { return is.Question == wire.QuestionChanged && is.Theirs != nil })
	both := bob.answerEdit(his.ID, wire.EditAnswer{Question: wire.QuestionChanged, Choice: wire.ChoiceBoth})
	both = bob.untilEdit(both.ID, "sent", func(is wire.Edit) bool { return is.State == wire.EditOpen })
	files := readFiles(t, dir)
	if files["plan.txt"] != "by Ada" || files[both.Path] != "by Bob" || asks.Theirs == nil {
		t.Errorf("the server has %q", files)
	}
}

// A file with a name that a shell would take for a command, and with contents that are programs. Nothing of that runs, and only the editor gets it.
func TestEditCommand(t *testing.T) {
	t.Parallel()
	e, dir := start(t), t.TempDir()
	const name = `$(touch hacked); "a' & b.txt`
	put(t, dir, map[string]string{name: "first", "beside": "b", "-o.txt": "first"})
	id := e.addTrusted(testssh.Start(t, testssh.Config{Dir: dir}))
	folder := t.TempDir()
	editor := filepath.Join(folder, "my editor")
	script := "#!/bin/sh\nprintf '%s' \"$1|$2\" >'" + filepath.Join(folder, "got") + "'\nsleep 1\n[ \"$1\" = --no ] || printf second >\"$2\"\n"
	if err := os.WriteFile(editor, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	run := func(editor, file string) (string, int) {
		c := e.command("edit", id+":"+file)
		var out bytes.Buffer
		c.Env, c.Stdout, c.Stderr = append(slices.Clone(e.env), "EDITOR="+editor, "VISUAL="), &out, &out
		_ = c.Run()
		return out.String(), c.ProcessState.ExitCode()
	}
	for _, file := range []string{name, "-o.txt"} {
		out, code := run("'"+editor+"' --wait", file)
		got, _ := os.ReadFile(filepath.Join(folder, "got"))
		if code != 0 || !strings.HasPrefix(string(got), "--wait|/") || !strings.HasSuffix(string(got), "/"+file) {
			t.Errorf("%s: code %d, the editor got %q: %s", file, code, got, out)
		}
		if text, err := os.ReadFile(filepath.Join(dir, file)); err != nil || string(text) != "second" {
			t.Errorf("%s: the server has %q, %v", file, text, err)
		}
	}
	// Nothing was changed, and nobody can be asked: it stays open, and can be ended.
	out, code := run("'"+editor+"' --no", "beside")
	if code != 0 || !strings.Contains(out, "edits stop") {
		t.Errorf("without a change: %d, %s", code, out)
	}
	var all wire.Edits
	if err := e.do(http.MethodGet, "/v1/edits", nil, &all); err != nil || len(all.Edits) != 1 {
		t.Fatalf("open are %+v, %v", all, err)
	}
	if out, errOut, code := e.run("", "edits"); code != 0 || !strings.Contains(out, "beside") {
		t.Errorf("edits: %d, %s%s", code, out, errOut)
	}
	if out, errOut, code := e.run("", "edits", "stop", all.Edits[0].ID); code != 0 {
		t.Errorf("edits stop: %d, %s%s", code, out, errOut)
	}
	if _, err := os.Lstat(filepath.Join(e.outside, "hacked")); err == nil {
		t.Error("the name of a file was run")
	}
	if left := readFiles(t, filepath.Join(e.dirs.Root, "Open files")); len(left) != 0 {
		t.Errorf("copies are left: %q", left)
	}
	// An error of the editor, and a place that cannot be edited.
	if out, code := run("false", "beside"); code != 1 {
		t.Errorf("with an editor that fails: %d, %s", code, out)
	}
	if out, code := run("true", "nothing"); code != 1 || !strings.Contains(out, "nothing") {
		t.Errorf("a file that is not there: %d, %s", code, out)
	}
}

// The engine sends a save while the editor is still open. At its end the command does not say that nothing was changed.
func TestEditCommandAfterASave(t *testing.T) {
	t.Parallel()
	e, dir := start(t), t.TempDir()
	put(t, dir, map[string]string{"plan.txt": "first"})
	id := e.addTrusted(testssh.Start(t, testssh.Config{Dir: dir}))
	c := e.command("edit", id+":plan.txt")
	var out bytes.Buffer
	editor := `f() { printf second >"$1"; while [ "$(cat '` + filepath.Join(dir, "plan.txt") + `')" != second ]; do sleep 0.1; done; sleep 3; }; f`
	c.Env, c.Stdout, c.Stderr = append(slices.Clone(e.env), "EDITOR="+editor, "VISUAL="), &out, &out
	if err := c.Run(); err != nil || !strings.Contains(out.String(), "The server has what you have saved.") {
		t.Errorf("%v: %s", err, out.String())
	}
}

// During a pause for everything nobody reads that a save is on its way, also if the engine is killed meanwhile. After it, the newest one goes there.
func TestEditWhileEverythingIsPaused(t *testing.T) {
	t.Parallel()
	e, dir := start(t), t.TempDir()
	put(t, dir, map[string]string{"plan.txt": "first"})
	id := e.addTrusted(testssh.Start(t, testssh.Config{Dir: dir}))
	is := e.edit(wire.Location{Connection: id, Path: "plan.txt"}, false)
	e.pause()
	isPaused := func(is wire.Edit) bool {
		return is.State == wire.EditWaiting && is.Reason != nil && is.Reason.Code == wire.CodePaused && is.IsUnsent()
	}
	save(t, is.File, "second")
	e.untilEdit(is.ID, "waiting for the end of the pause", isPaused)
	e.stop(syscall.SIGKILL)
	save(t, is.File, "third, without an engine")
	e.launch()
	e.untilEdit(is.ID, "waiting after the start", isPaused)
	if out, errOut, code := e.run("", "edits"); code != 0 || !strings.Contains(out, "everything is paused") {
		t.Errorf("edits: %d, %s%s", code, out, errOut)
	}
	if got := readFiles(t, dir)["plan.txt"]; got != "first" {
		t.Errorf("during the pause, the server has %q", got)
	}
	e.goesOnWithAll()
	e.untilEdit(is.ID, "sent", func(is wire.Edit) bool { return is.State == wire.EditOpen })
	if got := readFiles(t, dir)["plan.txt"]; got != "third, without an engine" {
		t.Errorf("after the pause, the server has %q", got)
	}
}

// A program has the file in a window and does not hold it, as most editors do. Then somebody edits it at a terminal too. The copy of the window stays.
func TestEditCommandBesideAWindow(t *testing.T) {
	t.Parallel()
	e, dir := start(t), t.TempDir()
	put(t, dir, map[string]string{"plan.txt": "first"})
	id := e.addTrusted(testssh.Start(t, testssh.Config{Dir: dir}))
	is := e.edit(wire.Location{Connection: id, Path: "plan.txt"}, false)
	run := func(editor string) (string, int) {
		c := e.command("edit", id+":plan.txt")
		var out bytes.Buffer
		c.Env, c.Stdout, c.Stderr = append(slices.Clone(e.env), "EDITOR="+editor, "VISUAL="), &out, &out
		_ = c.Run()
		return out.String(), c.ProcessState.ExitCode()
	}
	out, code := run(`f() { printf second >"$1"; }; f`)
	if code != 0 || !strings.Contains(out, "The server has what you have saved.") || !strings.Contains(out, "its copy stays") {
		t.Errorf("edit: %d, %s", code, out)
	}
	if got := readFiles(t, dir)["plan.txt"]; got != "second" {
		t.Errorf("when the command has ended, the server has %q", got)
	}
	if out, code := run("false"); code != 1 {
		t.Errorf("with an editor that fails: %d, %s", code, out)
	}
	e.untilSent(is.ID, save(t, is.File, "from the window"))
	if got := readFiles(t, dir)["plan.txt"]; got != "from the window" {
		t.Errorf("after a save in the window, the server has %q", got)
	}
	if _, err := e.endEdit(is.ID); err != nil {
		t.Fatal(err)
	}

	// An editor that hands the file to another program, and that one holds it.
	out, code = run(`f() { printf third >"$1"; exec 9>>"$1"; sleep 16 9>&9 & }; f`)
	if code != 0 || !strings.Contains(out, "a program still has the file open") || !strings.Contains(out, "The server has what you have saved.") {
		t.Errorf("with a program that holds the file: %d, %s", code, out)
	}
	if got := readFiles(t, dir)["plan.txt"]; got != "third" {
		t.Errorf("at the end, the server has %q", got)
	}
}

// Somebody reads the list and answers later. By then the server can have a version that nobody here has seen.
func TestEditAnswerCommand(t *testing.T) {
	t.Parallel()
	e, dir := start(t), t.TempDir()
	put(t, dir, map[string]string{"plan.txt": "first"})
	id := e.addTrusted(testssh.Start(t, testssh.Config{Dir: dir}))
	is := e.edit(wire.Location{Connection: id, Path: "plan.txt"}, false)
	answerIn := func(text string) []string { // the command for "mine", as the list shows it
		for line := range strings.Lines(text) {
			if _, rest, ok := strings.Cut(line, "edits answer "+is.ID+" mine --seen "); ok {
				return []string{"edits", "answer", is.ID, "mine", "--seen", strings.Fields(rest)[0]}
			}
		}
		t.Fatalf("no command for the answer in:\n%s", text)
		return nil
	}
	put(t, dir, map[string]string{"plan.txt": "theirs"})
	save(t, is.File, "mine")
	e.untilEdit(is.ID, "asking", func(is wire.Edit) bool { return is.Question == wire.QuestionChanged && is.Theirs != nil })
	out, _, _ := e.run("", "edits")
	old := answerIn(out)
	const newer = "theirs, and nobody here has seen it"
	put(t, dir, map[string]string{"plan.txt": newer})
	e.untilEdit(is.ID, "asking about the newer one", func(is wire.Edit) bool { return is.Theirs != nil && *is.Theirs.Size == int64(len(newer)) })
	for _, args := range [][]string{old, old[:4]} {
		if out, errOut, code := e.run("", args...); code == 0 || !strings.Contains(errOut, "at the server: 35 B") {
			t.Errorf("%q: %d, %s%s", args, code, out, errOut)
		} else {
			old = answerIn(errOut)
		}
		if got := readFiles(t, dir)["plan.txt"]; got != newer {
			t.Fatalf("a version that nobody has seen was replaced by %q", got)
		}
	}
	if out, errOut, code := e.run("", old...); code != 0 {
		t.Errorf("%q: %d, %s%s", old, code, out, errOut)
	}
	e.untilEdit(is.ID, "sent", func(is wire.Edit) bool { return is.State == wire.EditOpen })
	if got := readFiles(t, dir)["plan.txt"]; got != "mine" || !slices.Contains(trashed(t, dir), newer) {
		t.Errorf("after the answer the server has %q and in the trash %q", got, trashed(t, dir))
	}
}

// A link is no file of its own. The edit is about the file to which it leads, and nothing takes the place of the link.
func TestEditBehindALink(t *testing.T) {
	t.Parallel()
	e, dir, elsewhere := start(t), t.TempDir(), t.TempDir()
	put(t, elsewhere, map[string]string{"out.conf": "outside"})
	put(t, dir, map[string]string{"available/shop.conf": "first", "enabled/shop.conf": "-> ../available/shop.conf", "enabled/twice.conf": "-> shop.conf", "enabled/out.conf": "-> " + elsewhere + "/out.conf",
		"enabled/dead.conf": "-> nothing"})
	id := e.addTrusted(testssh.Start(t, testssh.Config{Dir: dir}))
	for i, name := range []string{"enabled/shop.conf", "enabled/twice.conf"} {
		is := e.edit(wire.Location{Connection: id, Path: name}, false)
		if is.Path != "available/shop.conf" {
			t.Errorf("%s: the edit is about %s", name, is.Path)
		}
		text := fmt.Sprint("version ", i)
		e.untilSent(is.ID, save(t, is.File, text))
		if got, err := os.ReadFile(filepath.Join(dir, "available/shop.conf")); err != nil || string(got) != text {
			t.Errorf("%s: the file has %q, %v", name, got, err)
		}
		if to, err := os.Readlink(filepath.Join(dir, name)); err != nil || to == "" {
			t.Errorf("%s: the link has gone: %v", name, err)
		}
	}
	for _, name := range []string{"enabled/out.conf", "enabled/dead.conf"} {
		err := e.do(http.MethodPost, "/v1/edits", wire.NewEdit{Connection: id, Path: name}, nil)
		if code := wire.CodeOf(err); code != wire.CodeCannotWrite && code != wire.CodePathNotFound {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A file is open, and its connection is to go. Without it, nobody could send what is saved next. So it stays until the files are closed, and what an old window
// saves even after that can be kept. Nobody reads the id of a connection that is gone.
func TestEditWhoseConnectionIsDeleted(t *testing.T) {
	t.Parallel()
	e, dir := start(t), t.TempDir()
	put(t, dir, map[string]string{"a.txt": "first", "b.txt": "b", "other/a.txt": "first"})
	id := e.addTrusted(testssh.Start(t, testssh.Config{Dir: dir}))
	a := e.edit(wire.Location{Connection: id, Path: "a.txt"}, false)
	b := e.edit(wire.Location{Connection: id, Path: "b.txt"}, true)
	err := e.do(http.MethodPatch, "/v1/connections/"+id, wire.ConnectionChange{Root: new("other")}, nil) // where the next save would replace another file
	if refused, _ := errors.AsType[*wire.Error](err); refused == nil || refused.Code != wire.CodeInUse || refused.Details == nil || !refused.Details.SameFiles || refused.Details.Uses == nil ||
		*refused.Details.Uses != (wire.Uses{Edits: 2}) || !strings.Contains(refused.Message, "2 files that are open in programs") {
		t.Errorf("another folder for two open files: %v", err)
	}
	for _, rest := range []string{"", "?force=true"} {
		err := e.do(http.MethodDelete, "/v1/connections/"+id+rest, nil, nil)
		refused, _ := errors.AsType[*wire.Error](err)
		if refused == nil || refused.Code != wire.CodeInUse || refused.Details == nil || !slices.Equal(refused.Details.Edits, []string{a.ID, b.ID}) ||
			!strings.Contains(refused.Message, "2 files of it are open in programs") || strings.Contains(refused.Message, id) {
			t.Errorf("the connection of two open files: %v", err)
		}
	}
	if _, out, code := e.run("", "connections", "rm", id); code == 0 || !strings.Contains(out, "2 files of it are open in programs. Stop editing them first.") || strings.Contains(out, "--force") {
		t.Errorf("the command: %d, %s", code, out)
	}
	save(t, a.File, "second")
	e.untilEdit(a.ID, "sent", func(is wire.Edit) bool { return is.State == wire.EditOpen && is.SentAt != nil })
	c := e.edit(wire.Location{Connection: id, Path: "other/a.txt"}, false)
	for _, is := range []wire.Edit{b, a, c} {
		if _, err := e.endEdit(is.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.do(http.MethodDelete, "/v1/connections/"+id+"?force=true", nil, nil); err != nil {
		t.Fatalf("with no open file, and the old version in the trash there: %v", err)
	}

	e.stop(os.Interrupt) // the next engine looks at once whether a program has saved something after the end
	for file, text := range map[string]string{a.File: "third, in an old window", b.File: "changed, although it was only to read", c.File: ""} {
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		save(t, file, text)
	}
	e.launch()
	for _, back := range []struct {
		wire.Edit
		choices []wire.EditChoice
	}{{a, []wire.EditChoice{wire.ChoiceKeep}}, {b, []wire.EditChoice{wire.ChoiceKeep}}, {c, []wire.EditChoice{wire.ChoiceKeep, wire.ChoiceStop}}} {
		is := e.untilEdit(back.ID, "back", func(is wire.Edit) bool { return is.State == wire.EditAsks })
		if is.Question != wire.QuestionRefused || !slices.Equal(is.Choices, back.choices) || is.Reason == nil || !strings.Contains(is.Reason.Message, "Its connection was deleted") || strings.Contains(is.Reason.Message, id) {
			t.Errorf("a save of %s without a connection: %+v, %+v", is.Path, is, is.Reason)
		}
		if slices.Contains(back.choices, wire.ChoiceStop) {
			if _, err := e.endEdit(is.ID); err != nil {
				t.Errorf("nobody can end an empty copy: %v", err)
			}
			continue
		}
		if _, err := e.endEdit(is.ID); wire.CodeOf(err) != wire.CodeChanged || strings.Contains(err.Error(), "Wait") || strings.Contains(err.Error(), "Send it") || !strings.Contains(err.Error(), "connection") {
			t.Errorf("the end of %s: %v", is.Path, err)
		}
		if _, out, code := e.run("", "edits", "keep", is.ID, t.TempDir()); code != 0 {
			t.Errorf("keeping %s: %d, %s", is.Path, code, out)
		}
	}
}

// A connection does not go as long as a save is only here, and a file of this computer is opened where it is.
func TestEditAndItsConnection(t *testing.T) {
	t.Parallel()
	e, dir := start(t), t.TempDir()
	put(t, dir, map[string]string{"a.txt": "first", "beside": "b"})
	server := testssh.Start(t, testssh.Config{Dir: dir})
	id := e.addTrusted(server)
	is := e.edit(wire.Location{Connection: id, Path: "a.txt"}, false)
	server.Close()
	save(t, is.File, "second")
	e.untilEdit(is.ID, "waiting", func(is wire.Edit) bool { return is.State == wire.EditWaiting && is.Reason != nil && is.IsUnsent() })
	wantCode(t, e.do(http.MethodDelete, "/v1/connections/"+id, nil, nil), wire.CodeInUse)
	old := filepath.Join(filepath.Dir(is.File), "r\xe9sum\xe9\xe8.bak") // an old program has put it there, with a name that is no UTF-8
	if runtime.GOOS == "linux" {
		if err := os.WriteFile(old, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	kept := t.TempDir()
	var ended wire.EndedEdit
	if err := e.do(http.MethodDelete, "/v1/edits/"+is.ID+"?"+url.Values{"connection": {wire.LocalID}, "keep": {strings.TrimPrefix(kept, "/")}}.Encode(), nil, &ended); err != nil {
		t.Fatal(err)
	}
	if text, err := os.ReadFile(ended.File); err != nil || string(text) != "second" || filepath.Dir(ended.File) != kept {
		t.Errorf("kept in %s: %q, %v", ended.File, text, err)
	}
	var err error
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) { // what was being sent has to end
		if err = e.do(http.MethodDelete, "/v1/connections/"+id, nil, nil); err == nil {
			break
		}
	}
	if err != nil {
		t.Errorf("after the end: %v", err)
	}

	local := filepath.Join(dir, "a.txt")
	var here wire.Edit
	if err := e.do(http.MethodPost, "/v1/edits", wire.NewEdit{Connection: wire.LocalID, Path: strings.TrimPrefix(local, "/")}, &here); err != nil || here.File != local || here.ID != "" {
		t.Errorf("a file of this computer: %+v, %v", here, err)
	}

	// The page can have a folder shown if something is left there, and no other one. This client has no desktop.
	stray := filepath.Join(filepath.Dir(filepath.Dir(is.File)), is.ID[:strings.LastIndex(is.ID, "_")]+"_lost")
	if err := os.Mkdir(stray, 0o700); err != nil {
		t.Fatal(err)
	}
	var all wire.Edits
	if err := e.do(http.MethodGet, "/v1/edits", nil, &all); err != nil || !slices.Equal(all.Strays, []string{stray}) || all.HasDesktop {
		t.Errorf("a folder that no edit has: %+v, %v", all, err)
	}
	wantCode(t, e.do(http.MethodPost, "/v1/edits/show", wire.ShowLeft{File: stray}, nil), wire.CodeCannotOpen)
	wantCode(t, e.do(http.MethodPost, "/v1/edits/show", wire.ShowLeft{File: local}, nil), wire.CodeNotFound)
	if runtime.GOOS == "linux" {
		if want := filepath.Join(filepath.Dir(is.File), "r\ufffdsum\ufffd\ufffd.bak"); !slices.Equal(all.Left, []string{want}) {
			t.Fatalf("left is %q, want %q", all.Left, want)
		}
		wantCode(t, e.do(http.MethodPost, "/v1/edits/show", wire.ShowLeft{File: all.Left[0]}, nil), wire.CodeCannotOpen)
	}
}
