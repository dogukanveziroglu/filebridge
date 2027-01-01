package queue

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	system "os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/edits"
	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/spool"
	"github.com/dogukanveziroglu/filebridge/internal/testspool"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has the edits of internal/edits over the real queue. The servers are those of the fake, and the copies are real files, which real programs
// write.

// editBench is an engine with files that are open in programs.
type editBench struct {
	*bench
	edits  *edits.Service
	spool  *testspool.Spool
	folder string            // with the copies
	kept   string            // in which something is kept only here
	boot   string            // which start of this computer it is
	leads  map[string]string // where links lead
	opened []string
	isCut  atomic.Bool  // the connection is deleted
	inUse  atomic.Int64 // the change whose file a program still has open in the mounted folder
	// isWritten takes the place of the question about programs from the next start on, see edits.Config.
	isWritten func(file string) (is, isUnsure bool)
}

// On Windows the temporary disk used for the queue database in CI can be changed by another account.
// Keep just the editor copies under the user's private profile, where home.MakeFolder can protect them.
func editTempDir(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "windows" {
		return t.TempDir()
	}
	base, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(base, "filebridge-edit-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	return dir
}

func newEditBench(t *testing.T) *editBench {
	t.Helper()
	b := &editBench{bench: newBench(t, here, there, wire.SpoolID), spool: testspool.New(), folder: filepath.Join(editTempDir(t), "Open files"), kept: t.TempDir(), boot: "first"}
	b.files.set(func() {
		b.files.hashes = true
		b.files.servers[there].timeStep = time.Nanosecond
		b.files.servers[here].folders["open"] = true
	})
	b.prepare = func() {
		err := b.db.Write(context.Background(), func(tx *sql.Tx) error {
			rows, _, err := changes.Recover(tx, func(n int64) (int64, time.Time, bool) {
				f, err := b.spool.Open(n)
				if err != nil {
					return 0, time.Time{}, false
				}
				defer f.Close()
				return f.Size(), f.Time(), true
			}, time.Now())
			for n := range b.spool.Files() {
				if !slices.Contains(rows, n) {
					_ = b.spool.Delete(n)
				}
			}
			return err
		})
		if err != nil {
			t.Error(err)
		}
	}
	b.starts()
	t.Cleanup(func() { b.ends() })
	return b
}

// fetched is the queue for the edits. The copies arrive at the server of the fake for this computer, and from there on the disk.
type fetched struct {
	*Service
	b *editBench
}

func (f fetched) Create(ctx context.Context, n wire.NewTransfer) (wire.Transfer, error) {
	left, _ := os.ReadDir(filepath.Join(f.b.folder, strings.TrimPrefix(n.Origin, wire.EditOrigin)))
	f.b.files.set(func() {
		f.b.files.servers[here].folders[n.Target.Path] = true
		for _, e := range left { // which the queue finds there
			f.b.files.servers[here].files[n.Target.Path+"/"+e.Name()] = &data{text: "left from before", mtime: time.Now()}
		}
	})
	return f.Service.Create(ctx, n)
}

func (f fetched) From(ctx context.Context, origin string) (wire.Transfer, error) {
	t, err := f.Service.From(ctx, origin)
	if err == nil && t.State == wire.TransferFinished {
		f.b.files.set(func() {
			v := f.b.files.servers[here]
			for path, d := range v.files {
				if rest, isIn := strings.CutPrefix(path, "open/"+strings.TrimPrefix(origin, wire.EditOrigin)+"/"); isIn && !strings.HasSuffix(path, ".partial") {
					file := filepath.Join(f.b.folder, strings.TrimPrefix(origin, wire.EditOrigin), rest)
					if err := os.WriteFile(file, []byte(d.text), 0o600); err != nil {
						f.b.t.Error(err)
					}
					delete(v.files, path)
				}
			}
		})
	}
	return t, err
}

// editServers is what an edit asks a server.
type editServers struct{ *VolumeSteps }

func (e editServers) Look(ctx context.Context, at wire.Location) (wire.Entry, error) {
	return e.Seen(ctx, at)
}
func (editServers) Longest(wire.Location) int { return 255 }

func (b *editBench) starts() {
	b.t.Helper()
	all := sharedSpool{b.spool, b.files, b.files.era}
	b.Steps().Tell(func(news changes.News) { b.hears(all, news) })
	var err error
	b.edits, err = edits.Open(context.Background(), edits.Config{
		DB: b.db, Spool: all, Folder: b.folder, State: "state", Files: editServers{b.Steps()}, Queue: fetched{b.Service, b}, Sending: b.Steps(), Logger: slog.New(slog.DiscardHandler),
		Told: func(news changes.News) { b.hears(all, news) },
		Shut: b.Shut,
		At: func(file string) wire.Location {
			below, err := filepath.Rel(b.folder, file)
			if err != nil {
				b.t.Error(err)
			}
			return at(here, "open/"+filepath.ToSlash(below))
		},
		Check: func(_ context.Context, at wire.Location, isReadOnly bool) (edits.Place, error) {
			if to := b.leads[at.Path]; to != "" && !isReadOnly {
				at.Path = to
			}
			return edits.Place{At: at}, nil
		},
		Knows:  func(string) bool { return !b.isCut.Load() },
		MayUse: func() error { return nil },
		Keep: func(_ context.Context, content spool.File, name string, _ bool, _ wire.Location) (string, error) {
			file := filepath.Join(b.kept, name)
			for n := 2; ; n++ {
				if _, err := os.Lstat(file); err != nil {
					break
				}
				file = filepath.Join(b.kept, fmt.Sprintf("%d %s", n, name))
			}
			text := make([]byte, content.Size())
			if _, err := content.ReadAt(text, 0); err != nil && len(text) > 0 && err.Error() != "EOF" {
				return "", err
			}
			return file, os.WriteFile(file, text, 0o600)
		},
		Booted:    func() string { return b.boot },
		IsWritten: b.isWritten,
	})
	if err != nil {
		b.t.Fatal(err)
	}
}

// hears is what the volumes do with news: a change that nobody needs goes, and the files of the spool too.
func (b *editBench) hears(all sharedSpool, news changes.News) {
	gone := news.Files
	_ = b.db.WriteTogether(func(tx *sql.Tx) error {
		for _, change := range news.Changes {
			if change == b.inUse.Load() {
				continue
			}
			more, err := changes.Left(tx, change)
			if err != nil {
				return err
			}
			gone = append(gone, more...)
		}
		return nil
	})
	for _, n := range gone {
		_ = all.Delete(n)
	}
}

func (b *editBench) ends() {
	if b.edits != nil {
		if err := b.edits.Close(context.Background()); err != nil {
			b.t.Error(err)
		}
		b.edits = nil
	}
}

// crashes ends the engine in the middle, and another one begins.
func (b *editBench) crashes() {
	b.t.Helper()
	b.stops()
	b.starts()
}

// stops ends the engine without another one.
func (b *editBench) stops() {
	b.t.Helper()
	b.ends()
	b.spool.Crash(false)
	b.crash()
}

// opensFile opens a file and waits until its copy is here.
func (b *editBench) opensFile(path string, isReadOnly bool) wire.Edit {
	b.t.Helper()
	e, _, err := b.edits.Create(b.t.Context(), wire.NewEdit{Connection: there, Path: path, ReadOnly: isReadOnly}, func(e wire.Edit) { b.opened = append(b.opened, e.File) })
	if err != nil {
		b.t.Fatal(err)
	}
	// After an outage it waits until somebody has asked the server again.
	e = b.waits(e.ID, "here", func(e wire.Edit) bool {
		return e.File != "" || e.State != wire.EditFetching && e.State != wire.EditWaiting
	})
	if e.File == "" {
		b.t.Fatalf("no copy of %q: %+v, %+v", path, e, e.Reason)
	}
	return e
}

// waits waits until an edit is as it has to be.
func (b *editBench) waits(id, what string, is func(wire.Edit) bool) wire.Edit {
	b.t.Helper()
	for began := time.Now(); ; time.Sleep(time.Second) {
		e, err := b.edits.Get(b.t.Context(), id)
		if err != nil {
			b.t.Fatalf("the edit is not %s: %v", what, err)
		}
		if is(e) {
			return e
		}
		if time.Since(began) > time.Hour {
			b.t.Fatalf("the edit is never %s: %+v %+v", what, e, e.Reason)
		}
	}
}

// is waits for a state, and asks for a question with it.
func (b *editBench) is(id string, state wire.EditState, question wire.EditQuestion) wire.Edit {
	b.t.Helper()
	return b.waits(id, string(state)+" "+string(question), func(e wire.Edit) bool { return e.State == state && e.Question == question })
}

func (b *editBench) answers(id string, a wire.EditAnswer) wire.Edit {
	b.t.Helper()
	e, err := b.edits.Answer(b.t.Context(), id, a, nil)
	if err != nil {
		b.t.Fatalf("the answer %q to %q: %v", a.Choice, a.Question, err)
	}
	return e
}

func (b *editBench) writes(file, text string) {
	b.t.Helper()
	before, _ := os.Stat(file)
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		b.t.Fatal(err)
	}
	// All of this happens in a moment, and the clock of Windows goes in steps. Nobody could tell two saves of the same length apart.
	if now, err := os.Stat(file); err == nil && before != nil && now.ModTime().Equal(before.ModTime()) {
		if err := os.Chtimes(file, time.Time{}, now.ModTime().Add(time.Millisecond)); err != nil {
			b.t.Fatal(err)
		}
	}
}

// server returns what the server has, without the trash, and the contents in there.
func (b *editBench) server() (files map[string]string, trash []string) {
	files = map[string]string{}
	b.files.set(func() {
		for path, d := range b.files.servers[there].files {
			if randomName.MatchString(path) { // a copy that is not whole yet
				continue
			}
			if isInTrash(path) {
				trash = append(trash, d.text)
			} else {
				files[path] = d.text
			}
		}
	})
	slices.Sort(trash)
	return files, trash
}

func (b *editBench) wants(what string, files map[string]string, trash ...string) {
	b.t.Helper()
	got, old := b.server()
	if fmt.Sprint(got) != fmt.Sprint(files) || !slices.Equal(old, trash) {
		b.t.Errorf("%s: the server has %q with %q in the trash, want %q and %q", what, got, old, files, trash)
	}
}

// somebodySaves is another computer.
func (b *editBench) somebodySaves(path, text string) {
	b.files.set(func() { b.files.servers[there].files[path] = &data{text: text, mtime: time.Now().Add(-time.Hour)} })
}

// uploads counts what was sent.
func (b *editBench) uploads() (n int) {
	b.files.set(func() {
		for _, call := range b.files.calls {
			if strings.HasPrefix(call, "upload "+there) {
				n++
			}
		}
	})
	return n
}

func inEditBench(t *testing.T, do func(t *testing.T, b *editBench)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) { do(t, newEditBench(t)) })
}

// ways are how programs save a file. Each leaves what was there before somewhere, or not, and nothing of that is ever sent.
var editorWays = map[string]func(file, text string) error{
	"in place": func(file, text string) error { return os.WriteFile(file, []byte(text), 0o600) },
	"in two steps": func(file, text string) error { // empty for a moment, as with vim and Python
		f, err := os.Create(file)
		if err != nil {
			return err
		}
		time.Sleep(time.Second)
		if _, err := f.WriteString(text[:len(text)/2]); err != nil {
			return err
		}
		time.Sleep(4 * time.Second) // longer than a copy has to look the same
		if _, err := f.WriteString(text[len(text)/2:]); err != nil {
			return err
		}
		return f.Close()
	},
	"by a rename": func(file, text string) error { // as sed -i, LibreOffice and TextEdit
		if err := os.WriteFile(file+".tmp", []byte(text), 0o600); err != nil {
			return err
		}
		return os.Rename(file+".tmp", file)
	},
	"by two renames": func(file, text string) error { // as vim with a backup, and Office
		if err := os.Rename(file, file+"~"); err != nil {
			return err
		}
		time.Sleep(3 * time.Second)
		if err := os.WriteFile(file+".new", []byte(text), 0o600); err != nil {
			return err
		}
		if err := os.Rename(file+".new", file); err != nil {
			return err
		}
		return os.Remove(file + "~")
	},
	"with a backup": func(file, text string) error {
		was, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		if err := os.WriteFile(file+".bak", was, 0o600); err != nil {
			return err
		}
		return os.WriteFile(file, []byte(text), 0o600)
	},
	"gone and made anew": func(file, text string) error {
		if err := os.Remove(file); err != nil {
			return err
		}
		time.Sleep(time.Second)
		return os.WriteFile(file, []byte(text), 0o600)
	},
}

// Windows reports only whether the file is read-only. Its access list says who can use it.
func checkEditMode(t *testing.T, file string, want os.FileMode) {
	t.Helper()
	if runtime.GOOS == "windows" {
		want = map[os.FileMode]os.FileMode{0o600: 0o666, 0o400: 0o444}[want]
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Errorf("%s has mode %v, want %v", file, got, want)
	}
}

// The copies have to be private even on a computer whose temporary disk is shared.
func TestEditPrivateCopy(t *testing.T) {
	inEditBench(t, func(t *testing.T, b *editBench) {
		b.put(there, "a.txt", "first")
		for _, readOnly := range []bool{false, true} {
			e := b.opensFile("a.txt", readOnly)
			if e.State != wire.EditOpen || !fileHas(e.File, "first") {
				t.Fatalf("the copy is not here: %+v, %+v", e, e.Reason)
			}
			for _, name := range []string{b.folder, filepath.Dir(e.File), e.File} {
				if !home.IsClosed(name) {
					t.Errorf("others can use %s", name)
				}
			}
		}
	})
}

func TestEditSaves(t *testing.T) {
	for name, save := range editorWays {
		t.Run(name, func(t *testing.T) {
			inEditBench(t, func(t *testing.T, b *editBench) {
				b.put(there, "docs/report.txt", "first")
				e := b.opensFile("docs/report.txt", false)
				if text, err := os.ReadFile(e.File); err != nil || string(text) != "first" || filepath.Base(e.File) != "report.txt" || e.State != wire.EditOpen {
					t.Fatalf("the copy is %q, %v: %+v", text, err, e)
				}
				checkEditMode(t, e.File, 0o600)
				if !slices.Equal(b.opened, []string{e.File}) {
					t.Errorf("opened %q", b.opened)
				}
				if all, err := b.List(t.Context()); err != nil || len(all) != 0 {
					t.Errorf("a transfer is left: %+v, %v", all, err)
				}
				for _, text := range []string{"a second version", "third"} {
					if err := save(e.File, text); err != nil {
						t.Fatal(err)
					}
					time.Sleep(3 * time.Second)
					b.is(e.ID, wire.EditOpen, "")
					time.Sleep(20 * time.Second)
					if files, _ := b.server(); files["docs/report.txt"] != text {
						t.Fatalf("after the save of %q: %q", text, files)
					}
				}
				b.wants("at the end", map[string]string{"docs/report.txt": "third"}, "a second version", "first")
				if n := b.uploads(); n != 2 {
					t.Errorf("%d uploads, want 2: something was sent that no program has closed", n)
				}
			})
		})
	}
}

// What was only saved, touched, or changed and changed back before it was sent, makes no new version.
func TestEditSendsNothingNew(t *testing.T) {
	inEditBench(t, func(t *testing.T, b *editBench) {
		b.put(there, "a.txt", "first")
		e := b.opensFile("a.txt", false)
		for _, save := range []func() error{
			func() error { return os.WriteFile(e.File, []byte("first"), 0o600) },
			func() error { return editorWays["by a rename"](e.File, "first") },
			func() error { return os.Chtimes(e.File, time.Now(), time.Now()) },
			func() error { return os.Chmod(e.File, 0o644) },
			func() error { return os.WriteFile(e.File+".swp", []byte("of an editor"), 0o600) },
		} {
			if err := save(); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Minute)
		}
		if n := b.uploads(); n != 0 {
			t.Errorf("%d uploads", n)
		}
		b.wants("at the end", map[string]string{"a.txt": "first"})
	})
}

// With sed, vim and Python, as far as this computer has them.
func TestEditByRealPrograms(t *testing.T) {
	for name, line := range map[string][]string{
		"sed":    {"sed", "-i.bak", "s/first/second/", "FILE"}, // a suffix works with both BSD and GNU sed
		"vim":    {"vim", "-u", "NONE", "-i", "NONE", "-es", "-c", "%s/first/second/", "-c", "wq", "FILE"},
		"python": {"python3", "-c", "import sys; f = open(sys.argv[1], 'r+'); text = f.read().replace('first', 'second'); f.seek(0); f.truncate(); f.write(text); f.close()", "FILE"},
		"cp":     {"sh", "-c", `sed s/first/second/ "$1" >"$1.new" && cp "$1.new" "$1"`, "sh", "FILE"},
		"append": {"sh", "-c", `echo more >>"$1"`, "sh", "FILE"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := system.LookPath(line[0]); err != nil {
				t.Skip(err)
			}
			inEditBench(t, func(t *testing.T, b *editBench) {
				b.put(there, "a.txt", "the first line\n")
				e := b.opensFile("a.txt", false)
				args := slices.Clone(line[1:])
				// Git's sed on Windows makes its temporary file in the working directory when given a path with backslashes.
				// The private copy can be on a different drive from the checkout. Save beside it, as an editor would.
				args[len(args)-1] = filepath.Base(e.File)
				cmd := system.Command(line[0], args...)
				cmd.Dir = filepath.Dir(e.File)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("%v: %s", err, out)
				}
				if name == "sed" && !fileHas(e.File+".bak", "the first line\n") {
					t.Error("the backup made by sed does not contain the original")
				}
				want, err := os.ReadFile(e.File)
				if err != nil || string(want) == "the first line\n" {
					t.Fatalf("the program has written %q, %v", want, err)
				}
				time.Sleep(30 * time.Second)
				b.wants("at the end", map[string]string{"a.txt": string(want)}, "the first line\n")
			})
		})
	}
}

// Somebody else has saved the file meanwhile. Nothing is replaced before a person has chosen.
func TestEditAsksForChanged(t *testing.T) {
	inEditBench(t, func(t *testing.T, b *editBench) {
		for _, name := range []string{"mine", "theirs", "both", "keep"} {
			b.put(there, name, "first")
		}
		asks := func(name string) wire.Edit {
			_, before := b.server()
			e := b.opensFile(name, false)
			b.somebodySaves(name, "theirs of "+name)
			b.writes(e.File, "mine of "+name)
			e = b.waits(e.ID, "asking", func(e wire.Edit) bool { return e.Question == wire.QuestionChanged && e.Theirs != nil })
			if *e.Theirs.Size != int64(len("theirs of "+name)) || e.Mine == nil || *e.Mine.Size != int64(len("mine of "+name)) || e.State != wire.EditAsks {
				t.Errorf("%s: asks %+v", name, e)
			}
			if files, trash := b.server(); files[name] != "theirs of "+name || !slices.Equal(trash, before) {
				t.Errorf("%s: the server has %q and %q", name, files, trash)
			}
			return e
		}

		e := asks("mine")
		if _, err := b.edits.End(t.Context(), e.ID, nil); wire.CodeOf(err) != wire.CodeChanged {
			t.Errorf("the end of an edit that is not at the server: %v", err)
		}
		if n := b.uploads(); n != 0 {
			t.Errorf("%d uploads before an answer", n)
		}
		seen := e.Theirs
		b.writes(e.File, "mine, and more") // a save after the question belongs to the answer
		time.Sleep(10 * time.Second)
		b.somebodySaves("mine", "theirs once more")
		if _, err := b.edits.Answer(t.Context(), e.ID, wire.EditAnswer{Question: wire.QuestionGone, Choice: wire.ChoiceMine}, nil); wire.CodeOf(err) != wire.CodeChanged {
			t.Errorf("the answer to another question: %v", err)
		}
		b.answers(e.ID, wire.EditAnswer{Question: wire.QuestionChanged, Choice: wire.ChoiceMine, Seen: seen})
		time.Sleep(10 * time.Second)
		b.somebodySaves("mine", "theirs for the third time")
		time.Sleep(time.Minute) // the engine has looked again by now, and the person has not
		if _, err := b.edits.Answer(t.Context(), e.ID, wire.EditAnswer{Question: wire.QuestionChanged, Choice: wire.ChoiceMine, Seen: seen}, nil); wire.CodeOf(err) != wire.CodeChanged {
			t.Errorf("an answer about a version that is not there any more: %v", err)
		}
		b.somebodySaves("mine", "theirs once more")
		e = b.waits(e.ID, "asking again", func(e wire.Edit) bool {
			return e.Question == wire.QuestionChanged && e.Theirs != nil && *e.Theirs.Size == int64(len("theirs once more"))
		})
		if files, _ := b.server(); files["mine"] != "theirs once more" {
			t.Errorf("a version that nobody has seen was replaced: %q", files)
		}
		b.answers(e.ID, wire.EditAnswer{Question: wire.QuestionChanged, Choice: wire.ChoiceMine, Seen: e.Theirs})
		b.is(e.ID, wire.EditOpen, "")
		if files, trash := b.server(); files["mine"] != "mine, and more" || !slices.Equal(trash, []string{"theirs once more"}) {
			t.Errorf("mine: %q, %q", files, trash)
		}
		b.writes(e.File, "mine, the last")
		time.Sleep(20 * time.Second)
		if files, _ := b.server(); files["mine"] != "mine, the last" {
			t.Errorf("the save after an answer: %q", files)
		}

		e = asks("both")
		b.answers(e.ID, wire.EditAnswer{Question: wire.QuestionChanged, Choice: wire.ChoiceBoth})
		now := b.is(e.ID, wire.EditOpen, "")
		if files, _ := b.server(); files["both"] != "theirs of both" || files[now.Path] != "mine of both" || !strings.HasPrefix(now.Path, "both (conflict ") {
			t.Errorf("both: %q, %q", now.Path, files)
		}
		b.writes(e.File, "mine goes on")
		time.Sleep(20 * time.Second)
		if files, _ := b.server(); files["both"] != "theirs of both" || files[now.Path] != "mine goes on" {
			t.Errorf("the save after both: %q", files)
		}

		e = asks("theirs")
		next := b.answers(e.ID, wire.EditAnswer{Question: wire.QuestionChanged, Choice: wire.ChoiceTheirs})
		if next.ID == e.ID {
			t.Errorf("the copy of a program was written over")
		}
		next = b.is(next.ID, wire.EditOpen, "")
		if text, err := os.ReadFile(next.File); err != nil || string(text) != "theirs of theirs" {
			t.Errorf("theirs: %q, %v", text, err)
		}
		if _, err := os.Lstat(filepath.Dir(e.File)); err == nil {
			t.Errorf("the folder of the old copy is still there")
		}
		b.hasDeleted("mine of theirs")

		e = asks("keep")
		ended, err := b.edits.End(t.Context(), e.ID, new(at(here, "")))
		if text, readErr := os.ReadFile(ended.File); err != nil || readErr != nil || string(text) != "mine of keep" {
			t.Errorf("kept %q: %v, %v", text, err, readErr)
		}
		time.Sleep(time.Minute)
		if files, _ := b.server(); files["keep"] != "theirs of keep" {
			t.Errorf("keep: %q", files)
		}
	})
}

// hasDeleted asks for a content among what can be put back.
func (b *editBench) hasDeleted(text string) {
	b.t.Helper()
	var found []string
	err := b.db.Read(b.t.Context(), func(tx *sql.Tx) error {
		all, err := changes.All(tx)
		for _, c := range all {
			if c.State == wire.ChangeDeleted {
				found = append(found, b.spool.Files()[c.Whole])
			}
		}
		return err
	})
	if err != nil || !slices.Contains(found, text) {
		b.t.Errorf("%q cannot be put back, only %q: %v", text, found, err)
	}
}

// The file is not at its place any more. It is not made again without a question, and if it comes back, as with a disk, all goes on.
func TestEditAsksForGone(t *testing.T) {
	inEditBench(t, func(t *testing.T, b *editBench) {
		b.put(there, "d/a", "first")
		b.put(there, "d/b", "beside")
		e := b.opensFile("d/a", false)
		b.files.set(func() { delete(b.files.servers[there].files, "d/a") })
		b.writes(e.File, "second")
		e = b.is(e.ID, wire.EditAsks, wire.QuestionGone)
		time.Sleep(5 * time.Minute)
		b.wants("before the answer", map[string]string{"d/b": "beside"})
		b.answers(e.ID, wire.EditAnswer{Question: wire.QuestionGone, Choice: wire.ChoiceMine})
		b.is(e.ID, wire.EditOpen, "")
		b.wants("after it", map[string]string{"d/a": "second", "d/b": "beside"})

		was := (*data)(nil)
		b.files.set(func() { was = b.files.servers[there].files["d/a"]; delete(b.files.servers[there].files, "d/a") })
		b.writes(e.File, "third")
		b.is(e.ID, wire.EditAsks, wire.QuestionGone)
		b.files.set(func() { b.files.servers[there].files["d/a"] = was })
		b.is(e.ID, wire.EditOpen, "")
		b.wants("after it has come back", map[string]string{"d/a": "third", "d/b": "beside"}, "second")
	})
}

// On Windows an editor must clear the read-only attribute before replacing the file.
func saveOverReadOnly(t *testing.T, file, text string) {
	t.Helper()
	checkEditMode(t, file, 0o400)
	if runtime.GOOS == "windows" {
		if err := os.Chmod(file, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := editorWays["by a rename"](file, text); err != nil {
		t.Fatal(err)
	}
}

// An empty file, a missing one, and one that was only to read.
func TestEditAsksAboutItsCopy(t *testing.T) {
	inEditBench(t, func(t *testing.T, b *editBench) {
		b.put(there, "a", "first")
		e := b.opensFile("a", false)
		b.writes(e.File, "")
		b.is(e.ID, wire.EditAsks, wire.QuestionEmpty)
		b.writes(e.File, "second") // the question goes by itself
		b.is(e.ID, wire.EditOpen, "")
		b.writes(e.File, "")
		b.is(e.ID, wire.EditAsks, wire.QuestionEmpty)
		b.wants("with an empty copy", map[string]string{"a": "second"}, "first")
		next := b.answers(e.ID, wire.EditAnswer{Question: wire.QuestionEmpty, Choice: wire.ChoiceTheirs})
		e = b.is(next.ID, wire.EditOpen, "")
		b.writes(e.File, "")
		b.is(e.ID, wire.EditAsks, wire.QuestionEmpty)
		b.answers(e.ID, wire.EditAnswer{Question: wire.QuestionEmpty, Choice: wire.ChoiceMine})
		b.is(e.ID, wire.EditOpen, "")
		b.wants("after the answer", map[string]string{"a": ""}, "first", "second")
		b.writes(e.File, "third")
		time.Sleep(20 * time.Second)

		if err := os.Remove(e.File); err != nil {
			t.Fatal(err)
		}
		b.is(e.ID, wire.EditAsks, wire.QuestionMissing)
		next = b.answers(e.ID, wire.EditAnswer{Question: wire.QuestionMissing, Choice: wire.ChoiceAgain})
		e = b.is(next.ID, wire.EditOpen, "")
		if text, err := os.ReadFile(e.File); err != nil || string(text) != "third" {
			t.Errorf("once more: %q, %v", text, err)
		}

		r := b.opensFile("a", true)
		if r.ID == e.ID {
			t.Error("the copy to read is the one to edit")
		}
		saveOverReadOnly(t, r.File, "from a copy to read")
		b.is(r.ID, wire.EditAsks, wire.QuestionReadOnly)
		time.Sleep(time.Minute)
		if files, _ := b.server(); files["a"] != "third" {
			t.Errorf("a copy to read was sent: %q", files)
		}
		if _, err := b.edits.End(t.Context(), r.ID, nil); wire.CodeOf(err) != wire.CodeChanged {
			t.Errorf("the end of a copy to read with a change: %v", err)
		}
		b.answers(r.ID, wire.EditAnswer{Question: wire.QuestionReadOnly, Choice: wire.ChoiceMine})
		b.is(r.ID, wire.EditOpen, "")
		if files, _ := b.server(); files["a"] != "from a copy to read" {
			t.Errorf("after the answer: %q", files)
		}
	})
}

// Somebody answers a question about the copy right after a program has written to it again. What it has saved is nowhere else, so it is not deleted.
func TestEditSavedRightBeforeAnAnswer(t *testing.T) {
	for question, test := range map[wire.EditQuestion]struct {
		choice wire.EditChoice
		harm   func(file string) error
	}{
		wire.QuestionEmpty:   {wire.ChoiceTheirs, func(file string) error { return os.Truncate(file, 0) }},
		wire.QuestionMissing: {wire.ChoiceAgain, os.Remove},
	} {
		t.Run(string(question), func(t *testing.T) {
			inEditBench(t, func(t *testing.T, b *editBench) {
				b.put(there, "a", "first")
				e := b.opensFile("a", false)
				if err := test.harm(e.File); err != nil {
					t.Fatal(err)
				}
				b.is(e.ID, wire.EditAsks, question)
				b.writes(e.File, "the work of a day")
				if _, err := b.edits.Answer(t.Context(), e.ID, wire.EditAnswer{Question: question, Choice: test.choice}, nil); wire.CodeOf(err) != wire.CodeChanged {
					t.Errorf("the answer to a question that is over: %v", err)
				}
				b.is(e.ID, wire.EditOpen, "")
				b.wants("at the end", map[string]string{"a": "the work of a day"}, "first")
			})
		})
	}
}

// The copy is gone, and its last save is not at the server. People read that, and can decide about the save: it is still here.
func TestEditMissingWithASave(t *testing.T) {
	inEditBench(t, func(t *testing.T, b *editBench) {
		b.put(there, "a", "first")
		e := b.opensFile("a", false)
		b.files.set(func() { b.files.servers[there].down = errUnreachable })
		b.writes(e.File, "second")
		b.is(e.ID, wire.EditWaiting, "")
		if err := os.Remove(e.File); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		if now, err := b.edits.Get(t.Context(), e.ID); err != nil || now.State != wire.EditWaiting || now.Reason == nil || !now.IsUnsent() {
			t.Errorf("nobody reads that the save waits: %+v, %v", now, err)
		}
		b.files.set(func() { b.files.servers[there].down = nil })
		b.is(e.ID, wire.EditAsks, wire.QuestionMissing)
		b.wants("with the server", map[string]string{"a": "second"}, "first")

		next := b.answers(e.ID, wire.EditAnswer{Question: wire.QuestionMissing, Choice: wire.ChoiceAgain})
		e = b.is(next.ID, wire.EditOpen, "")
		isDenied := true
		b.files.before("upload "+there, func() error {
			if isDenied {
				return wire.Errorf(wire.CodeRemoteDenied, "permission denied")
			}
			return nil
		})
		b.writes(e.File, "third")
		b.is(e.ID, wire.EditAsks, wire.QuestionRefused)
		if err := os.Remove(e.File); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		isDenied = false
		b.answers(e.ID, wire.EditAnswer{Question: wire.QuestionRefused, Choice: wire.ChoiceRetry})
		b.is(e.ID, wire.EditAsks, wire.QuestionMissing)
		b.wants("after the answer", map[string]string{"a": "third"}, "first", "second")
	})
}

// The end takes the copy away, and nothing else. What a program saves afterwards is found, and never replaces something that it has not seen.
func TestEditEnds(t *testing.T) {
	inEditBench(t, func(t *testing.T, b *editBench) {
		b.put(there, "a", "first")
		e := b.opensFile("a", false)
		b.writes(filepath.Join(filepath.Dir(e.File), "another name"), "save as")
		ended, err := b.edits.End(t.Context(), e.ID, nil)
		if err != nil || len(ended.Stays) != 1 || filepath.Base(ended.Stays[0]) != "another name" {
			t.Errorf("the end: %+v, %v", ended, err)
		}
		if _, err := os.Lstat(e.File); err == nil {
			t.Error("the copy is still there")
		}
		if _, err := b.edits.Get(t.Context(), e.ID); wire.CodeOf(err) != wire.CodeNotFound {
			t.Errorf("the edit is still there: %v", err)
		}
		b.writes(e.File, "saved after the end")
		time.Sleep(2 * time.Minute)
		b.is(e.ID, wire.EditOpen, "")
		b.wants("after the end", map[string]string{"a": "saved after the end"}, "first")

		if _, err := b.edits.End(t.Context(), e.ID, nil); err != nil {
			t.Fatal(err)
		}
		b.somebodySaves("a", "newer")
		b.crashes()
		b.writes(e.File, "an old window")
		time.Sleep(2 * time.Minute)
		b.is(e.ID, wire.EditAsks, wire.QuestionChanged)
		if files, _ := b.server(); files["a"] != "newer" {
			t.Errorf("an old window has replaced a newer version: %q", files)
		}
	})
}

// Nobody can delete the copy at the end. Whoever ends the edit hears that, and it goes as soon as that is possible.
func TestEditWhoseCopyStays(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("here the rights of a folder keep nobody from deleting a file in it")
	}
	inEditBench(t, func(t *testing.T, b *editBench) {
		b.put(there, "a", "first")
		e := b.opensFile("a", false)
		folder := filepath.Dir(e.File)
		if err := os.Chmod(folder, 0o500); err != nil {
			t.Fatal(err)
		}
		ended, err := b.edits.End(t.Context(), e.ID, nil)
		if chmodErr := os.Chmod(folder, 0o700); chmodErr != nil {
			t.Fatal(chmodErr)
		}
		if err != nil || ended.Copy != e.File || len(ended.Stays) != 0 || !fileHas(e.File, "first") {
			t.Errorf("the end: %+v, %v", ended, err)
		}
		time.Sleep(2 * time.Minute)
		if _, err := os.Lstat(folder); err == nil {
			t.Error("the copy is still there")
		}
	})
}

// On a Mac, the system asks each program what it has open, and one with a file at a server that is silent does not answer for days. That holds up no end. But if
// it has the copy open after all, what it saves later is found.
func TestEditBesideAProgramThatDoesNotAnswer(t *testing.T) {
	inEditBench(t, func(t *testing.T, b *editBench) {
		var isSilent, isOpen atomic.Bool
		b.isWritten = func(string) (is, isUnsure bool) { return isOpen.Load(), isSilent.Load() && !isOpen.Load() }
		b.crashes()
		isSilent.Store(true)
		b.put(there, "a", "first")
		e := b.opensFile("a", false)
		b.writes(e.File, "second")
		time.Sleep(20 * time.Second)
		b.is(e.ID, wire.EditOpen, "")
		b.wants("a save beside it", map[string]string{"a": "second"}, "first")

		isOpen.Store(true) // another program, which has answered
		if _, err := b.edits.End(t.Context(), e.ID, nil); wire.CodeOf(err) != wire.CodeInUse || !fileHas(e.File, "second") {
			t.Errorf("the end while a program has the copy open: %v", err)
		}
		isOpen.Store(false)
		ended, err := b.edits.End(t.Context(), e.ID, nil)
		if err != nil || ended.Copy != e.File || !fileHas(e.File, "second") {
			t.Fatalf("the end: %+v, %v", ended, err)
		}
		if _, err := b.edits.Get(t.Context(), e.ID); wire.CodeOf(err) != wire.CodeNotFound {
			t.Errorf("the edit is still there: %v", err)
		}
		time.Sleep(5 * time.Minute)
		if all, err := b.edits.List(t.Context()); err != nil || !slices.Equal(all.Left, []string{e.File}) || !fileHas(e.File, "second") {
			t.Errorf("nobody hears of the copy: %+v, %v", all, err)
		}
		var left []string // what the page finds when it hears that something is over
		b.edits.Subscribe(func(wire.Edit) {}, func(string) {
			all, err := b.edits.List(context.Background())
			if err != nil {
				t.Error(err)
			}
			left = append(left, fmt.Sprint(len(all.Left)))
		})
		if all, err := b.edits.Remaining(t.Context()); err != nil || len(all) != 1 || all[0] != (edits.Copy{At: at(there, "a"), File: e.File}) {
			t.Errorf("the copies that can still be read: %+v, %v", all, err)
		}

		b.writes(e.File, "third") // by the one that did not answer
		time.Sleep(2 * time.Minute)
		b.is(e.ID, wire.EditOpen, "")
		b.wants("a save after the end", map[string]string{"a": "third"}, "first", "second")

		if ended, err = b.edits.End(t.Context(), e.ID, nil); err != nil || ended.Copy != e.File {
			t.Fatalf("the second end: %+v, %v", ended, err)
		}
		isSilent.Store(false)
		time.Sleep(2 * time.Minute)
		if _, err := os.Lstat(filepath.Dir(e.File)); err == nil {
			t.Error("everybody has answered, and the copy is still there")
		}
		if all, err := b.edits.Remaining(t.Context()); err != nil || len(all) != 0 || !slices.Equal(left, []string{"1", "0"}) {
			t.Errorf("after that: %+v, %v, and the page has found %q", all, err, left)
		}
	})
}

// The copy has another name for the moment in which it is deleted, and can still be read there. If a second program saves the file in that moment, both are kept:
// whoever did not answer can still save into the first one, and people find it beside the other.
func TestEditWhoseCopyHasItsOtherName(t *testing.T) {
	inEditBench(t, func(t *testing.T, b *editBench) {
		var second atomic.Pointer[string]
		var remains []edits.Copy
		b.isWritten = func(file string) (is, isUnsure bool) {
			if filepath.Base(file) != ".filebridge-ended" {
				return false, false
			}
			var err error
			if remains, err = b.edits.Remaining(context.Background()); err != nil {
				t.Error(err)
			}
			if text := second.Swap(nil); text != nil {
				b.writes(filepath.Join(filepath.Dir(file), "a.txt"), *text)
				return false, true
			}
			return false, false
		}
		b.crashes()
		b.put(there, "a.txt", "first")
		e := b.opensFile("a.txt", false)
		second.Store(new("of the second window"))
		ended, err := b.edits.End(t.Context(), e.ID, nil)
		if want := (edits.Copy{At: at(there, "a.txt"), File: e.File}); err != nil || !slices.Equal(remains, []edits.Copy{want}) {
			t.Errorf("under its other name, %+v can be read, want %+v: %v", remains, want, err)
		}
		if ended.Copy != e.File || len(ended.Stays) != 1 || !strings.HasPrefix(filepath.Base(ended.Stays[0]), "a (conflict ") || filepath.Ext(ended.Stays[0]) != ".txt" {
			t.Fatalf("the end beside a second window: %+v", ended)
		}
		time.Sleep(2 * time.Minute)
		b.is(e.ID, wire.EditOpen, "")
		b.writes(ended.Stays[0], "of the program that did not answer")
		if _, err := b.edits.End(t.Context(), e.ID, nil); err != nil {
			t.Fatal(err)
		}
		if all, err := b.edits.List(t.Context()); err != nil || !slices.Equal(all.Left, ended.Stays) || !fileHas(ended.Stays[0], "of the program that did not answer") {
			t.Errorf("nobody hears of the other file: %+v, %v", all, err)
		}
		b.wants("at the end", map[string]string{"a.txt": "of the second window"}, "first")
	})
}

// A copy stays for as long as a program does not answer, which can be days. Nobody reads it again and again in that time.
func TestEditWhoseCopyStaysIsReadOnce(t *testing.T) {
	read := func() (n int) {
		text, _ := os.ReadFile("/proc/self/io")
		_, _ = fmt.Sscanf(string(text), "rchar: %d", &n)
		return n
	}
	if read() == 0 {
		t.Skip("only Linux says how much a program has read")
	}
	inEditBench(t, func(t *testing.T, b *editBench) {
		b.isWritten = func(string) (is, isUnsure bool) { return false, true }
		b.crashes()
		const size = 16 << 20
		b.put(there, "a", strings.Repeat("a", size))
		e := b.opensFile("a", false)
		if ended, err := b.edits.End(t.Context(), e.ID, nil); err != nil || ended.Copy != e.File {
			t.Fatalf("the end: %+v, %v", ended, err)
		}
		began := read()
		time.Sleep(20 * time.Minute)
		if n := read() - began; n > 3*size {
			t.Errorf("in 20 minutes, %d MB were read of a copy with %d MB", n>>20, size>>20)
		}
		b.writes(e.File, "saved after the end")
		time.Sleep(2 * time.Minute)
		b.is(e.ID, wire.EditOpen, "")
		if files, _ := b.server(); files["a"] != "saved after the end" {
			t.Error("the save after the end is not at the server")
		}
	})
}

// A change was only in the copy, and somebody has deleted that. Nothing is left that anybody could lose, so people can end the edit. But if the copy comes back,
// its change does too.
func TestEditWhoseChangeIsGone(t *testing.T) {
	for what, test := range map[string]struct {
		isReadOnly bool
		question   wire.EditQuestion
		changes    func(t *testing.T, b *editBench, file string)
	}{
		"only to read": {true, wire.QuestionReadOnly, func(t *testing.T, _ *editBench, file string) { saveOverReadOnly(t, file, "changed") }},
		"a folder that goes on with its save": {false, wire.QuestionChanged, func(t *testing.T, b *editBench, file string) {
			b.files.set(func() { b.files.servers[there].down = errUnreachable })
			b.writes(file, "changed")
			time.Sleep(10 * time.Second)
			b.savesInFolder("from the folder", false)
			b.files.set(func() { b.files.servers[there].down = nil })
		}},
	} {
		for _, isBack := range []bool{false, true} {
			t.Run(fmt.Sprint(what, ", back ", isBack), func(t *testing.T) {
				inEditBench(t, func(t *testing.T, b *editBench) {
					b.put(there, "a", "first")
					e := b.opensFile("a", test.isReadOnly)
					test.changes(t, b, e.File)
					b.is(e.ID, wire.EditAsks, test.question)
					aside := filepath.Join(filepath.Dir(b.folder), "aside") // on the same disk
					if err := os.Rename(e.File, aside); err != nil {
						t.Fatal(err)
					}
					if now := b.is(e.ID, wire.EditAsks, wire.QuestionMissing); !slices.Contains(now.Choices, wire.ChoiceStop) {
						t.Errorf("the choices are %q", now.Choices)
					}
					b.crashes()
					if isBack {
						if err := os.Rename(aside, e.File); err != nil {
							t.Fatal(err)
						}
						b.is(e.ID, wire.EditAsks, test.question)
						if ended, err := b.edits.End(t.Context(), e.ID, &wire.Location{Connection: here}); err != nil || !fileHas(ended.File, "changed") {
							t.Errorf("the change is not back: %+v, %v", ended, err)
						}
						return
					}
					if _, err := b.edits.End(t.Context(), e.ID, nil); err != nil {
						t.Errorf("nobody can end it: %v", err)
					}
					if err := b.edits.ConnectionMayGo(t.Context(), "NAS", there); err != nil {
						t.Error(err)
					}
				})
			})
		}
	}
}

// A program has emptied the copy, and the save before that is not at the server. Whoever keeps it here gets that save: nobody else has it. Without a connection,
// this is the only answer, and an empty copy alone can just be ended.
func TestEditKeepsTheSaveBeforeAnEmptyOne(t *testing.T) {
	inEditBench(t, func(t *testing.T, b *editBench) {
		b.put(there, "a", "first")
		e := b.opensFile("a", false)
		b.files.set(func() { b.files.servers[there].down = errUnreachable })
		b.writes(e.File, "second")
		b.is(e.ID, wire.EditWaiting, "")
		b.writes(e.File, "")
		b.is(e.ID, wire.EditAsks, wire.QuestionEmpty)
		b.isCut.Store(true)
		if now := b.is(e.ID, wire.EditAsks, wire.QuestionRefused); !slices.Equal(now.Choices, []wire.EditChoice{wire.ChoiceKeep}) {
			t.Errorf("without a connection: %+v, %+v", now, now.Reason)
		}
		if _, err := b.edits.End(t.Context(), e.ID, nil); wire.CodeOf(err) != wire.CodeChanged {
			t.Errorf("the end with a save that nobody else has: %v", err)
		}
		ended, err := b.edits.End(t.Context(), e.ID, &wire.Location{Connection: here})
		if err != nil || !fileHas(ended.File, "second") || ended.Copy != "" {
			t.Errorf("kept: %+v, %v", ended, err)
		}
		b.isCut.Store(false)
		b.files.set(func() { b.files.servers[there].down = nil })

		e = b.opensFile("a", false)
		b.writes(e.File, "")
		b.is(e.ID, wire.EditAsks, wire.QuestionEmpty)
		b.isCut.Store(true)
		if now := b.is(e.ID, wire.EditAsks, wire.QuestionRefused); !slices.Equal(now.Choices, []wire.EditChoice{wire.ChoiceKeep, wire.ChoiceStop}) {
			t.Errorf("empty, and without a connection: %+v, %+v", now, now.Reason)
		}
		if _, err := b.edits.End(t.Context(), e.ID, nil); err != nil {
			t.Error(err)
		}
	})
}

// An engine ends in the middle of the end: the copy has the name already that it gets for the moment in which it is deleted.
func TestEditEndsInTheMiddle(t *testing.T) {
	for text, want := range map[string][]string{"first": nil, "what nobody else has": {"a"}} {
		inEditBench(t, func(t *testing.T, b *editBench) {
			b.put(there, "a", "first")
			e := b.opensFile("a", false)
			folder := filepath.Dir(e.File)
			if _, err := b.edits.End(t.Context(), e.ID, nil); err != nil {
				t.Fatal(err)
			}
			b.stops()
			if err := os.Mkdir(folder, 0o700); err != nil {
				t.Fatal(err)
			}
			b.writes(filepath.Join(folder, ".filebridge-ended"), text)
			b.starts()
			time.Sleep(2 * time.Minute)
			left, _ := os.ReadDir(folder)
			var names []string
			for _, entry := range left {
				names = append(names, entry.Name())
			}
			if !slices.Equal(names, want) {
				t.Errorf("with %q, %q is there, want %q", text, names, want)
			}
			if files, _ := b.server(); files["a"] != text {
				t.Errorf("the server has %q, want %q", files["a"], text)
			}
		})
	}
}

// Nobody has to end an edit. But as long as the computer was not started again, a window can still be open.
func TestEditEndsByItself(t *testing.T) {
	inEditBench(t, func(t *testing.T, b *editBench) {
		b.put(there, "a", "first")
		e := b.opensFile("a", false)
		b.exec("UPDATE edits SET used_at = used_at - ?", 8*24*time.Hour.Milliseconds()) // and not a week of looks, which take minutes
		time.Sleep(time.Minute)
		if _, err := b.edits.Get(t.Context(), e.ID); err != nil {
			t.Errorf("it has ended, and a window can be open: %v", err)
		}
		b.stops()
		b.boot = "second"
		b.starts()
		time.Sleep(time.Minute)
		if _, err := b.edits.Get(t.Context(), e.ID); wire.CodeOf(err) != wire.CodeNotFound {
			t.Errorf("it is still open: %v", err)
		}
		if _, err := os.Lstat(e.File); err == nil {
			t.Error("the copy is still there")
		}
	})
}

// Somebody opens the copy again after a start of the computer. A week after the first time, its window is still open, and the copy stays.
func TestEditOpenedAgainStays(t *testing.T) {
	for name, opens := range map[string]func(b *editBench, e wire.Edit){
		"edit": func(b *editBench, e wire.Edit) {
			if again := b.opensFile("a", false); again.ID != e.ID || len(b.opened) != 2 {
				b.t.Errorf("another copy, or no program: %+v, %q", again, b.opened)
			}
		},
		"by a command": func(b *editBench, _ wire.Edit) { // which starts the program itself
			if _, _, err := b.edits.Create(b.t.Context(), wire.NewEdit{Connection: there, Path: "a"}, nil); err != nil {
				b.t.Error(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			inEditBench(t, func(t *testing.T, b *editBench) {
				b.put(there, "a", "first")
				e := b.opensFile("a", false)
				b.exec("UPDATE edits SET used_at = used_at - ?", (7*24*time.Hour - 10*time.Minute).Milliseconds())
				b.stops()
				b.boot = "second"
				b.starts()
				opens(b, e)
				time.Sleep(20 * time.Minute)
				if _, err := b.edits.Get(t.Context(), e.ID); err != nil || !fileHas(e.File, "first") {
					t.Errorf("the copy has gone while its program is open: %v", err)
				}
			})
		})
	}
}

// A save made during a global pause waits even after a restart. A change made
// at the server in the meantime still needs a decision when the pause ends.
func TestEditDuringGlobalPause(t *testing.T) {
	for _, changed := range []bool{false, true} {
		inEditBench(t, func(t *testing.T, b *editBench) {
			const path = "report.txt"
			b.put(there, path, "first")
			e := b.opensFile(path, false)
			b.pausesAll(0)
			b.writes(e.File, "saved here")
			time.Sleep(time.Minute)
			b.wants("while paused", map[string]string{path: "first"})
			b.crashes()
			time.Sleep(time.Minute)
			b.wants("after restart", map[string]string{path: "first"})
			if saved, err := b.edits.Get(t.Context(), e.ID); err != nil || !saved.IsUnsent() {
				t.Fatalf("the saved copy should still be pending: %+v, %v", saved, err)
			}
			if changed {
				b.somebodySaves(path, "saved elsewhere")
			}
			b.goesOnWithAll()
			if changed {
				b.is(e.ID, wire.EditAsks, wire.QuestionChanged)
				b.wants("a decision is needed", map[string]string{path: "saved elsewhere"})
			} else {
				b.is(e.ID, wire.EditOpen, "")
				b.wants("after resume", map[string]string{path: "saved here"}, "first")
			}
		})
	}
}

// The server is away, and the engine ends again and again. What was saved meanwhile arrives.
func TestEditWaitsForTheServer(t *testing.T) {
	inEditBench(t, func(t *testing.T, b *editBench) {
		b.put(there, "a", "first")
		e := b.opensFile("a", false)
		b.files.set(func() { b.files.servers[there].down = errUnreachable })
		for i := range 5 {
			b.writes(e.File, "version "+strconv.Itoa(i))
			time.Sleep(time.Duration(i) * 1500 * time.Millisecond)
			b.crashes()
		}
		b.stops()
		b.writes(e.File, "saved without an engine")
		b.starts()
		time.Sleep(10 * time.Second)
		if e, err := b.edits.Get(t.Context(), e.ID); err != nil || e.State != wire.EditWaiting || e.Reason == nil || !e.IsUnsent() {
			t.Errorf("without the server: %+v, %v", e, err)
		}
		b.files.set(func() { b.files.servers[there].down = nil })
		b.is(e.ID, wire.EditOpen, "")
		b.wants("with the server", map[string]string{"a": "saved without an engine"}, "first")
	})
}

// At a start, the queue can send a save before the volumes and the edits listen. What is left of it does not hold the place of the next save.
func TestEditSentBeforeAnybodyListens(t *testing.T) {
	inEditBench(t, func(t *testing.T, b *editBench) {
		b.put(there, "a", "first")
		e := b.opensFile("a", false)
		b.files.set(func() { b.files.servers[there].down = errUnreachable })
		b.writes(e.File, "second")
		b.is(e.ID, wire.EditWaiting, "")
		b.files.set(func() { b.files.servers[there].down = nil })
		b.stops() // and only the next queue has begun
		time.Sleep(time.Minute)
		b.wants("before anybody listens", map[string]string{"a": "second"}, "first")
		b.starts()
		b.is(e.ID, wire.EditOpen, "")
		b.writes(e.File, "third")
		time.Sleep(20 * time.Second)
		b.is(e.ID, wire.EditOpen, "")
		b.wants("at the end", map[string]string{"a": "third"}, "first", "second")
	})
}

// The same file is open in a mounted folder too, where a program saves. Neither takes away what the other one has not seen.
func TestEditBesideAVolume(t *testing.T) {
	inEditBench(t, func(t *testing.T, b *editBench) {
		b.put(there, "a", "first")
		e := b.opensFile("a", false)
		b.files.set(func() { b.files.servers[there].down = errUnreachable })
		b.savesInFolder("from the folder", false)
		b.writes(e.File, "from the edit")
		b.is(e.ID, wire.EditAsks, wire.QuestionChanged)
		b.files.set(func() { b.files.servers[there].down = nil })
		e = b.waits(e.ID, "asking with what the folder has saved", func(e wire.Edit) bool { return e.Theirs != nil && *e.Theirs.Size == int64(len("from the folder")) })
		b.wants("before the answer", map[string]string{"a": "from the folder"}, "first")
		b.answers(e.ID, wire.EditAnswer{Question: wire.QuestionChanged, Choice: wire.ChoiceMine, Seen: e.Theirs})
		b.is(e.ID, wire.EditOpen, "")
		b.wants("after it", map[string]string{"a": "from the edit"}, "first", "from the folder")

		b.files.set(func() { b.files.servers[there].down = errUnreachable })
		b.writes(e.File, "waits")
		time.Sleep(10 * time.Second)
		b.savesInFolder("the folder goes on with it", false) // it has seen what waits, and replaces that
		b.files.set(func() { b.files.servers[there].down = nil })
		time.Sleep(5 * time.Minute)
		if files, _ := b.server(); files["a"] != "the folder goes on with it" {
			t.Errorf("the server has %q", files)
		}
		b.is(e.ID, wire.EditAsks, wire.QuestionChanged)
	})
}

// asksWhileOpen is for an edit that asks about a save in the mounted folder. That is at the server, but a program there still has the file open.
func (b *editBench) asksWhileOpen() (e wire.Edit, answer wire.EditAnswer) {
	b.t.Helper()
	b.put(there, "a", "first")
	e = b.opensFile("a", false)
	b.savesInFolder("from the folder", true)
	b.writes(e.File, "from the edit")
	e = b.waits(e.ID, "asking about the sent file", func(e wire.Edit) bool {
		return e.Question == wire.QuestionChanged && e.Theirs != nil && e.Theirs.Size != nil && *e.Theirs.Size == int64(len("from the folder"))
	})
	if err := b.db.Read(b.t.Context(), func(tx *sql.Tx) error {
		c, err := changes.Get(tx, b.inUse.Load())
		if err == nil && (c.State != wire.ChangeOpen || c.Whole != 0 || c.Next != 0 || c.Fetched == 0) {
			return fmt.Errorf("the file was not sent and left open: %+v", c)
		}
		return err
	}); err != nil {
		b.t.Fatal(err)
	}
	return e, wire.EditAnswer{Question: wire.QuestionChanged, Choice: wire.ChoiceMine, Seen: e.Theirs}
}

// closesInFolder is for the program that has gone on with the file.
func (b *editBench) closesInFolder() { b.edits.Told(changes.News{Changes: []int64{b.inUse.Swap(0)}}) }

// A Mac does not say when a program closes a file, and so the folder lets go of it a moment later. An answer waits for that.
func TestEditAnswerWaitsForTheFolder(t *testing.T) {
	inEditBench(t, func(t *testing.T, b *editBench) {
		e, answer := b.asksWhileOpen()
		time.AfterFunc(3*time.Second, b.closesInFolder)
		b.answers(e.ID, answer)
		b.is(e.ID, wire.EditOpen, "")
		b.wants("after the answer", map[string]string{"a": "from the edit"}, "first", "from the folder")
	})
}

// While an answer waits for the folder, the person can give it once more or go away, a program can save the copy, and somebody else can save at the server.
func TestEditWhileAnAnswerWaits(t *testing.T) {
	begins := func(ctx context.Context, b *editBench, id string, answer wire.EditAnswer) (heard chan error) {
		heard = make(chan error, 1)
		go func() { _, err := b.edits.Answer(ctx, id, answer, nil); heard <- err }()
		time.Sleep(time.Second)
		return heard
	}
	t.Run("twice", func(t *testing.T) {
		inEditBench(t, func(t *testing.T, b *editBench) {
			e, answer := b.asksWhileOpen()
			one, other := begins(t.Context(), b, e.ID, answer), begins(t.Context(), b, e.ID, answer)
			b.closesInFolder()
			if first, second := <-one, <-other; first != nil || wire.CodeOf(second) != wire.CodeChanged {
				t.Errorf("the two answers: %v, and then %v", first, second)
			}
			b.is(e.ID, wire.EditOpen, "")
			b.wants("after both", map[string]string{"a": "from the edit"}, "first", "from the folder")
		})
	})
	t.Run("given up", func(t *testing.T) {
		inEditBench(t, func(t *testing.T, b *editBench) {
			e, answer := b.asksWhileOpen()
			files := len(b.spool.Files())
			ctx, cancel := context.WithCancel(t.Context())
			heard := begins(ctx, b, e.ID, answer)
			began := time.Now()
			cancel()
			if err := <-heard; !errors.Is(err, context.Canceled) || time.Since(began) > time.Second {
				t.Errorf("whoever goes away hears %v after %v", err, time.Since(began))
			}
			b.closesInFolder()
			time.Sleep(time.Minute)
			b.is(e.ID, wire.EditAsks, wire.QuestionChanged)
			b.wants("without an answer", map[string]string{"a": "from the folder"}, "first")
			if n := len(b.spool.Files()); n > files {
				t.Errorf("%d files of the spool, and %d before the answer", n, files)
			}
			b.answers(e.ID, answer)
			b.is(e.ID, wire.EditOpen, "")
			b.wants("after the next one", map[string]string{"a": "from the edit"}, "first", "from the folder")
		})
	})
	t.Run("saved meanwhile", func(t *testing.T) {
		inEditBench(t, func(t *testing.T, b *editBench) {
			e, answer := b.asksWhileOpen()
			heard := begins(t.Context(), b, e.ID, answer)
			b.writes(e.File, "the newest save")
			time.Sleep(time.Second)
			b.closesInFolder()
			if err := <-heard; err != nil {
				t.Error(err)
			}
			time.Sleep(time.Minute)
			b.is(e.ID, wire.EditOpen, "")
			if files, _ := b.server(); files["a"] != "the newest save" {
				t.Errorf("the server has %q", files)
			}
		})
	})
	t.Run("saved by somebody else", func(t *testing.T) {
		inEditBench(t, func(t *testing.T, b *editBench) {
			e, answer := b.asksWhileOpen()
			heard := begins(t.Context(), b, e.ID, answer)
			b.somebodySaves("a", "by somebody else, and longer")
			b.closesInFolder()
			if err := <-heard; err != nil {
				t.Error(err)
			}
			time.Sleep(time.Minute)
			b.is(e.ID, wire.EditAsks, wire.QuestionChanged)
			b.wants("after the answer", map[string]string{"a": "by somebody else, and longer"}, "first")
		})
	})
}

// After the program in the folder closes the file, the same answer sends the newest save of the edit, and the version that the person saw goes to the trash.
func TestEditAnswerWhileTheFolderHasTheFileOpen(t *testing.T) {
	inEditBench(t, func(t *testing.T, b *editBench) {
		e, answer := b.asksWhileOpen()
		_, err := b.edits.Answer(t.Context(), e.ID, answer, nil)
		if wire.CodeOf(err) != wire.CodeInUse || !strings.Contains(err.Error(), "Close") || !strings.Contains(err.Error(), "last save") {
			t.Errorf("while the file is open: %v", err)
		}
		before := time.Now()
		b.writes(e.File, "the newest save")
		b.waits(e.ID, "asking about the next save too", func(now wire.Edit) bool {
			return now.Question == wire.QuestionChanged && now.Theirs != nil && now.SavedAt != nil && now.SavedAt.After(before)
		})
		b.wants("while open", map[string]string{"a": "from the folder"}, "first")
		b.closesInFolder()
		b.answers(e.ID, answer)
		b.is(e.ID, wire.EditOpen, "")
		b.wants("after the close", map[string]string{"a": "the newest save"}, "first", "from the folder")
	})
}

// What an edit has saved waits, and a program in a mounted folder goes on with it. From then on it is a save of that program: if somebody else has changed
// the file, it gets the name of a conflict, because nobody below the panes knows anything of it.
func TestEditThatAVolumeTakesOver(t *testing.T) {
	inEditBench(t, func(t *testing.T, b *editBench) {
		b.put(there, "a", "first")
		e := b.opensFile("a", false)
		b.files.set(func() { b.files.servers[there].down = errUnreachable })
		b.writes(e.File, "waits")
		time.Sleep(10 * time.Second)
		b.savesInFolder("from the folder", false)
		b.somebodySaves("a", "by somebody else")
		b.files.set(func() { b.files.servers[there].down = nil })
		time.Sleep(5 * time.Minute)
		files, _ := b.server()
		if files["a"] != "by somebody else" || len(files) != 2 || !slices.Contains(slices.Collect(maps.Values(files)), "from the folder") {
			t.Errorf("the server has %q", files)
		}
		b.is(e.ID, wire.EditAsks, wire.QuestionChanged)
	})
}

// Somebody else saves while the save is being sent, or right before it gets its name. That is a question too, and not the name of a conflict.
func TestEditAsksDuringTheUpload(t *testing.T) {
	for _, call := range []string{"upload " + there, "after upload " + there, "trash " + there, "replace " + there} {
		t.Run(call, func(t *testing.T) {
			inEditBench(t, func(t *testing.T, b *editBench) {
				b.put(there, "a", "first")
				e := b.opensFile("a", false)
				isDone := false
				b.files.before(call, func() error {
					if !isDone {
						isDone = true
						b.somebodySaves("a", "by somebody else")
					}
					return nil
				})
				b.writes(e.File, "mine")
				e = b.waits(e.ID, "asking", func(e wire.Edit) bool { return e.Question == wire.QuestionChanged && e.Theirs != nil })
				b.wants("before the answer", map[string]string{"a": "by somebody else"})
				b.answers(e.ID, wire.EditAnswer{Question: wire.QuestionChanged, Choice: wire.ChoiceMine, Seen: e.Theirs})
				b.is(e.ID, wire.EditOpen, "")
				b.wants("after it", map[string]string{"a": "mine"}, "by somebody else")
			})
		})
	}
}

// We have taken the file away ourselves while a save waits, such as with its folder. Everywhere else that means that the save makes it again. Here somebody is asked.
func TestEditOfAFileThatWeHaveTakenAway(t *testing.T) {
	inEditBench(t, func(t *testing.T, b *editBench) {
		b.put(there, "a", "first")
		e := b.opensFile("a", false)
		b.files.set(func() { b.files.servers[there].down = errUnreachable })
		b.writes(e.File, "waits")
		time.Sleep(10 * time.Second)
		if err := b.db.Write(t.Context(), func(tx *sql.Tx) error { return changes.TookAway(tx, at(there, "a")) }); err != nil {
			t.Fatal(err)
		}
		b.files.set(func() { b.files.servers[there].down = nil; delete(b.files.servers[there].files, "a") })
		b.is(e.ID, wire.EditAsks, wire.QuestionGone)
		b.wants("before the answer", map[string]string{})
	})
}

// Somebody answers while a program is in the middle of the next save. What is half there is not sent, and the whole one is.
func TestEditAnsweredDuringASave(t *testing.T) {
	inEditBench(t, func(t *testing.T, b *editBench) {
		b.put(there, "a", "first")
		e := b.opensFile("a", false)
		b.somebodySaves("a", "theirs")
		b.writes(e.File, "mine")
		e = b.waits(e.ID, "asking", func(e wire.Edit) bool { return e.Question == wire.QuestionChanged && e.Theirs != nil })
		go func() {
			if err := editorWays["in two steps"](e.File, "a much longer version than before"); err != nil {
				t.Error(err)
			}
		}()
		time.Sleep(2 * time.Second) // the first half is there
		b.answers(e.ID, wire.EditAnswer{Question: wire.QuestionChanged, Choice: wire.ChoiceMine, Seen: e.Theirs})
		b.is(e.ID, wire.EditOpen, "")
		b.wants("at the end", map[string]string{"a": "a much longer version than before"}, "theirs")
	})
}

// A copy that was only to read, of a link. If it is sent after all, the link stays.
func TestEditSendsACopyToReadBehindALink(t *testing.T) {
	inEditBench(t, func(t *testing.T, b *editBench) {
		b.put(there, "link", "first") // as a server shows it
		b.put(there, "file", "first")
		b.files.set(func() { b.files.servers[there].files["file"].mtime = b.files.servers[there].files["link"].mtime })
		b.leads = map[string]string{"link": "file"}
		e := b.opensFile("link", true)
		saveOverReadOnly(t, e.File, "second")
		b.is(e.ID, wire.EditAsks, wire.QuestionReadOnly)
		b.answers(e.ID, wire.EditAnswer{Question: wire.QuestionReadOnly, Choice: wire.ChoiceMine})
		b.is(e.ID, wire.EditOpen, "")
		b.wants("at the end", map[string]string{"link": "first", "file": "second"}, "first")
	})
}

// A copy to read was changed, and another copy of the file has a save that waits. Nobody is sent to a mounted folder that is not there.
func TestEditSendsACopyToReadBesideAnEdit(t *testing.T) {
	inEditBench(t, func(t *testing.T, b *editBench) {
		b.put(there, "a", "first")
		e, r := b.opensFile("a", false), b.opensFile("a", true)
		b.files.set(func() { b.files.servers[there].down = errUnreachable })
		b.writes(e.File, "second")
		b.is(e.ID, wire.EditWaiting, "")
		saveOverReadOnly(t, r.File, "from a copy to read")
		b.is(r.ID, wire.EditAsks, wire.QuestionReadOnly)
		answer := wire.EditAnswer{Question: wire.QuestionReadOnly, Choice: wire.ChoiceMine}
		if _, err := b.edits.Answer(t.Context(), r.ID, answer, nil); wire.CodeOf(err) != wire.CodeInUse || !strings.Contains(err.Error(), "another copy") {
			t.Errorf("beside a save that waits: %v", err)
		}
		b.files.set(func() { b.files.servers[there].down = nil })
		b.is(e.ID, wire.EditOpen, "")
		b.answers(r.ID, answer)
		asks := b.waits(r.ID, "asking", func(e wire.Edit) bool { return e.Question == wire.QuestionChanged && e.Theirs != nil })
		b.wants("before the answer", map[string]string{"a": "second"}, "first")
		b.answers(r.ID, wire.EditAnswer{Question: wire.QuestionChanged, Choice: wire.ChoiceBoth})
		b.is(asks.ID, wire.EditOpen, "")
		if files, _ := b.server(); files["a"] != "second" || len(files) != 2 {
			t.Errorf("at the end, the server has %q", files)
		}
	})
}

// A save with another name is another file for programs in a mounted folder: two files with one number would be one for the system.
func TestEditWithAnotherNameIsAnotherFile(t *testing.T) {
	inEditBench(t, func(t *testing.T, b *editBench) {
		b.put(there, "a", "first")
		e := b.opensFile("a", false)
		b.writes(e.File, "second")
		time.Sleep(20 * time.Second)
		isDenied := true
		b.files.before("upload "+there, func() error {
			if isDenied {
				return wire.Errorf(wire.CodeRemoteDenied, "permission denied")
			}
			return nil
		})
		b.writes(e.File, "third")
		b.is(e.ID, wire.EditAsks, wire.QuestionRefused)
		isDenied = false
		b.answers(e.ID, wire.EditAnswer{Question: wire.QuestionRefused, Choice: wire.ChoiceBoth})
		b.is(e.ID, wire.EditOpen, "")
		numbers := map[string]string{}
		err := b.db.Read(t.Context(), func(tx *sql.Tx) error {
			sent, err := changes.SentIn(tx, at(there, ""), true)
			for name, f := range sent {
				if other := numbers[f.File]; other != "" {
					t.Errorf("%q and %q are one file", name, other)
				}
				numbers[f.File] = name
			}
			return err
		})
		if err != nil || len(numbers) != 2 {
			t.Errorf("sent are %q, %v", numbers, err)
		}
	})
}

// savesInFolder is a program that saves the file "a" in a mounted folder.
func (b *editBench) savesInFolder(text string, keepOpen bool) {
	b.t.Helper()
	var c changes.Change
	all := sharedSpool{b.spool, b.files, b.files.era}
	var n int64
	err := b.db.Write(b.t.Context(), func(tx *sql.Tx) (err error) {
		var ok bool
		if c, ok, err = changes.At(tx, at(there, "a")); err != nil {
			return err
		}
		if !ok {
			found := b.seenAt("a")
			if c, err = changes.Begin(tx, changes.New{Volume: theVolume, At: at(there, "a"), File: "f", Base: &changes.Base{Size: *found.Size, MTime: found.MTime}}); err != nil {
				return err
			}
		}
		begun, err := changes.Next(tx, c.N, changes.Beginning{Empty: true}, time.Now())
		n = begun.Version
		return err
	})
	if err != nil {
		b.t.Fatal(err)
	}
	f, err := all.Make(n)
	if err == nil {
		_, err = f.Append([]byte(text))
	}
	if err == nil {
		err = f.Sync()
	}
	if err != nil {
		b.t.Fatal(err)
	}
	f.Close()
	if keepOpen {
		b.inUse.Store(c.N)
	}
	var gone []int64
	err = b.db.Write(b.t.Context(), func(tx *sql.Tx) (err error) {
		gone, err = changes.Whole(tx, c.N, changes.Version{N: n, Size: int64(len(text)), MTime: f.Time(), ClosedAt: new(time.Now())}, time.Now())
		return err
	})
	if err != nil {
		b.t.Fatal(err)
	}
	for _, n := range gone {
		_ = all.Delete(n)
	}
	b.Steps().Wake()
}

// seenAt is what the server has.
func (b *editBench) seenAt(path string) (e wire.Entry) {
	b.files.set(func() { e, _ = b.files.servers[there].entry(path) })
	return e
}

// The disk of this computer has no room for a save. It is not lost, people can see it, and it is sent as soon as there is room.
func TestEditWithAFullDisk(t *testing.T) {
	inEditBench(t, func(t *testing.T, b *editBench) {
		b.put(there, "a", "first")
		e := b.opensFile("a", false)
		b.spool.Set(func(s *testspool.Spool) { s.Most = 3 })
		b.writes(e.File, "a long second version")
		now := b.is(e.ID, wire.EditWaiting, "")
		if now.Reason == nil || now.Reason.Code != wire.CodeNoRoom || !now.IsUnsent() {
			t.Errorf("without room: %+v %+v", now, now.Reason)
		}
		if _, err := b.edits.End(t.Context(), e.ID, nil); wire.CodeOf(err) != wire.CodeChanged {
			t.Errorf("the end of a save that nobody has taken: %v", err)
		}
		b.spool.Set(func(s *testspool.Spool) { s.Most = 0 })
		b.is(e.ID, wire.EditOpen, "")
		b.wants("with room", map[string]string{"a": "a long second version"}, "first")

		b.spool.Set(func(s *testspool.Spool) {
			s.Fail = func(call string, _ int64) error {
				if call == "sync" {
					return errors.New("the disk has failed")
				}
				return nil
			}
		})
		b.writes(e.File, "third")
		now = b.is(e.ID, wire.EditWaiting, "")
		if now.Reason == nil || !strings.Contains(now.Reason.Message, "the disk has failed") {
			t.Errorf("with a disk that fails: %+v", now.Reason)
		}
		b.spool.Set(func(s *testspool.Spool) { s.Fail = nil })
		b.is(e.ID, wire.EditOpen, "")
		if files, _ := b.server(); files["a"] != "third" {
			t.Errorf("after that, the server has %q", files)
		}
	})
}

// A program has left a backup beside a copy, and the edit has ended without anybody who could be told of that. The list names the file: the server can
// have it only in an encrypted form.
func TestEditThatLeavesABackup(t *testing.T) {
	inEditBench(t, func(t *testing.T, b *editBench) {
		b.put(there, "a", "first")
		e := b.opensFile("a", false)
		if err := editorWays["with a backup"](e.File, "second"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Second)
		b.is(e.ID, wire.EditOpen, "")
		if all, err := b.edits.List(t.Context()); err != nil || len(all.Left) != 0 {
			t.Errorf("while it is open: %+v, %v", all, err)
		}
		b.somebodySaves("a", "newer")
		next := b.opensFile("a", false)
		if all, err := b.edits.List(t.Context()); err != nil || !slices.Equal(all.Left, []string{e.File + ".bak"}) || len(all.Strays) != 0 || next.ID == e.ID {
			t.Errorf("after its end: %+v, %v", all, err)
		}
	})
}

// "Edit" again is the same copy. If the server has a newer version and nothing was saved here, it is a new one.
func TestEditTwice(t *testing.T) {
	inEditBench(t, func(t *testing.T, b *editBench) {
		b.put(there, "a", "first")
		e := b.opensFile("a", false)
		if again := b.opensFile("a", false); again.ID != e.ID {
			t.Errorf("another copy: %+v", again)
		}
		b.somebodySaves("a", "newer")
		next := b.opensFile("a", false)
		if text, _ := os.ReadFile(next.File); next.ID == e.ID || string(text) != "newer" {
			t.Errorf("the old copy was opened: %q", text)
		}
		b.writes(next.File, "mine")
		if again := b.opensFile("a", false); again.ID != next.ID { // with a save that nobody has seen yet
			t.Errorf("a copy with a save has gone: %+v", again)
		}
		time.Sleep(20 * time.Second)
		b.wants("at the end", map[string]string{"a": "mine"}, "newer")

		// As LibreOffice has it. Without a word, people would take the old version in its window for the newest.
		f, err := os.OpenFile(next.File, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		b.somebodySaves("a", "newest")
		ask := wire.NewEdit{Connection: there, Path: "a"}
		if _, _, err := b.edits.Create(t.Context(), ask, nil); wire.CodeOf(err) != wire.CodeInUse || !strings.Contains(err.Error(), "changed at the server") {
			t.Errorf("with a program that holds the old version: %v", err)
		}
		f.Close()
		if last := b.opensFile("a", false); last.ID == next.ID || !fileHas(last.File, "newest") {
			t.Errorf("after its end: %+v", last)
		}
	})
}

// The server refuses the save. It stays, and a person can try again or keep it here.
func TestEditRefused(t *testing.T) {
	inEditBench(t, func(t *testing.T, b *editBench) {
		b.put(there, "a", "first")
		e := b.opensFile("a", false)
		denied := wire.Errorf(wire.CodeRemoteDenied, "permission denied")
		isDenied := true
		b.files.before("upload "+there, func() error {
			if isDenied {
				return denied
			}
			return nil
		})
		b.writes(e.File, "second")
		now := b.is(e.ID, wire.EditAsks, wire.QuestionRefused)
		if now.Reason == nil || !slices.Contains(now.Choices, wire.ChoiceRetry) {
			t.Errorf("refused: %+v", now)
		}
		isDenied = false
		b.answers(e.ID, wire.EditAnswer{Question: wire.QuestionRefused, Choice: wire.ChoiceRetry})
		b.is(e.ID, wire.EditOpen, "")
		b.wants("at the end", map[string]string{"a": "second"}, "first")
	})
}

// A file that cannot be fetched says why, and can be tried again.
func TestEditThatCannotBeFetched(t *testing.T) {
	inEditBench(t, func(t *testing.T, b *editBench) {
		e, _, err := b.edits.Create(t.Context(), wire.NewEdit{Connection: there, Path: "a"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		e = b.is(e.ID, wire.EditAsks, wire.QuestionRefused)
		if e.Reason.Code != wire.CodePathNotFound || e.IsUnsent() {
			t.Errorf("a missing file: %+v %+v", e, e.Reason)
		}
		b.put(there, "a", "first")
		b.answers(e.ID, wire.EditAnswer{Question: wire.QuestionRefused, Choice: wire.ChoiceAgain})
		e = b.is(e.ID, wire.EditOpen, "")
		if _, err := b.edits.End(t.Context(), e.ID, nil); err != nil {
			t.Error(err)
		}
		e, _, err = b.edits.Create(t.Context(), wire.NewEdit{Connection: there, Path: "nothing"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		b.is(e.ID, wire.EditAsks, wire.QuestionRefused)
		if _, err := b.edits.End(t.Context(), e.ID, nil); err != nil {
			t.Error(err)
		}
		time.Sleep(time.Minute)
		if all, err := os.ReadDir(b.folder); err != nil || len(all) != 0 {
			t.Errorf("something is left: %v, %v", all, err)
		}
	})
}

// A log that grows all the time can be read, and not edited. What is half there from the last try is in nobody's way.
func TestEditOfAFileThatGrows(t *testing.T) {
	inEditBench(t, func(t *testing.T, b *editBench) {
		b.put(there, "log", "line\n")
		n := 0
		b.files.before("look "+there+":log", func() error {
			n++
			b.somebodySaves("log", strings.Repeat("line\n", n))
			return nil
		})
		e, _, err := b.edits.Create(t.Context(), wire.NewEdit{Connection: there, Path: "log"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		e = b.is(e.ID, wire.EditAsks, wire.QuestionRefused)
		if e.Reason.Code != wire.CodeChanged {
			t.Errorf("a file that changes all the time: %+v", e.Reason)
		}
		b.files.set(func() { b.files.hook = nil })
		b.answers(e.ID, wire.EditAnswer{Question: wire.QuestionRefused, Choice: wire.ChoiceAgain})
		e = b.is(e.ID, wire.EditOpen, "")
		if want, _ := b.server(); e.File == "" || !fileHas(e.File, want["log"]) {
			t.Errorf("the copy is not the file: %+v", e)
		}
	})
}

func fileHas(file, text string) bool {
	got, err := os.ReadFile(file)
	return err == nil && string(got) == text
}

// As long as nobody knows what a program has just written, no one reads that all of it is at the server.
func TestEditThatWasJustSaved(t *testing.T) {
	inEditBench(t, func(t *testing.T, b *editBench) {
		b.put(there, "a", "first")
		e := b.opensFile("a", false)
		b.writes(e.File, "second")
		for range 40 {
			time.Sleep(250 * time.Millisecond)
			now, err := b.edits.Get(t.Context(), e.ID)
			if err != nil {
				t.Fatal(err)
			}
			if files, _ := b.server(); now.State == wire.EditOpen && files["a"] != "second" && time.Since(e.CreatedAt) > 2*time.Second+lookedAgain {
				t.Errorf("it is %s, and the server has %q", now.State, files["a"])
			}
		}
		b.is(e.ID, wire.EditOpen, "")

		b.stops()
		b.writes(e.File, "third") // while no engine runs
		b.starts()
		for range 40 {
			now, err := b.edits.Get(t.Context(), e.ID)
			if err != nil {
				t.Fatal(err)
			}
			if files, _ := b.server(); now.State == wire.EditOpen && files["a"] != "third" {
				t.Errorf("after a start it is %s, and the server has %q", now.State, files["a"])
			}
			time.Sleep(250 * time.Millisecond)
		}
		b.is(e.ID, wire.EditOpen, "")
	})
}

// lookedAgain is how long it takes at most until somebody has looked at a copy.
const lookedAgain = time.Second
