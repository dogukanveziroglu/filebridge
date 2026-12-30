package queue

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Each row of the table "When a change is sent" in docs/design/volumes.md, section 11.
func TestSendTable(t *testing.T) {
	const later = 90 * time.Second
	for _, test := range []struct {
		name       string
		base       func(p *programs) *changes.Base
		before     func(v *server) // what somebody else does between the opening and the sending
		neighbours []string
		text       string // what the program saves, if that is not "mine"
		want       map[string]string
		list       []string // what is left in the list
		reads      int      // how often the content at the server is read, to compare it
	}{
		{name: "nothing and nothing", want: map[string]string{"docs/a.txt": "mine"}, before: func(v *server) { delete(v.files, "docs/a.txt") }},
		{name: "nothing and something", want: map[string]string{"docs/a.txt": "old!", "docs/CONFLICT": "mine"}, reads: 1},
		{name: "nothing and something else of another size", before: func(v *server) { v.files["docs/a.txt"].text = "longer" },
			want: map[string]string{"docs/a.txt": "longer", "docs/CONFLICT": "mine"}},
		{name: "nothing and exactly this content", text: "old!", want: map[string]string{"docs/a.txt": "old!"}, reads: 1},
		{name: "a version and the same", base: opened, want: map[string]string{"docs/a.txt": "mine", "trash: docs/a.txt": "old!"}},
		{name: "a version and nothing, with a neighbour", base: opened, neighbours: []string{"x", "b.txt"}, before: func(v *server) { delete(v.files, "docs/a.txt") },
			want: map[string]string{"docs/a.txt": "mine"}},
		{name: "a version and nothing, without neighbours", base: opened, before: func(v *server) { delete(v.files, "docs/a.txt") },
			want: map[string]string{}, list: []string{"queued docs/a.txt, waits: path_not_found"}},
		{name: "a version and another size", base: opened, before: func(v *server) { v.files["docs/a.txt"].text = "of somebody else" },
			want: map[string]string{"docs/a.txt": "of somebody else", "docs/CONFLICT": "mine"}},
		{name: "a version and another time, without a hash", base: opened, before: touched, want: map[string]string{"docs/a.txt": "old!", "docs/CONFLICT": "mine"}, reads: 1},
		{name: "a version and another time, with the same content", base: read, before: touched, want: map[string]string{"docs/a.txt": "mine", "trash: docs/a.txt": "old!"}, reads: 1},
		{name: "a version and another time, with another content", base: read, before: func(v *server) { touched(v); v.files["docs/a.txt"].text = "his!" },
			want: map[string]string{"docs/a.txt": "his!", "docs/CONFLICT": "mine"}, reads: 2},
		{name: "a weak version with the same content", base: weak(read), want: map[string]string{"docs/a.txt": "mine", "trash: docs/a.txt": "old!"}, reads: 1},
		{name: "a weak version with another content", base: weak(read), before: func(v *server) { v.files["docs/a.txt"].text = "his!" },
			want: map[string]string{"docs/a.txt": "his!", "docs/CONFLICT": "mine"}, reads: 2},
		{name: "a weak version without a hash", base: weak(opened), want: map[string]string{"docs/a.txt": "mine", "trash: docs/a.txt": "old!"}},
		{name: "a version and no time", base: read, before: func(v *server) { v.noTime = map[string]bool{"docs/a.txt": true} },
			want: map[string]string{"docs/a.txt": "mine", "trash: docs/a.txt": "old!"}, reads: 1},
		{name: "a version and no time, without a hash", base: opened, before: func(v *server) { v.noTime = map[string]bool{"docs/a.txt": true} },
			want: map[string]string{"docs/a.txt": "mine", "trash: docs/a.txt": "old!"}},
		{name: "a version and a folder", base: opened, before: func(v *server) { delete(v.files, "docs/a.txt"); v.put("docs/a.txt/", "") },
			want: map[string]string{"docs/a.txt/": "", "docs/CONFLICT": "mine"}},
		{name: "a version and a link", base: opened, before: func(v *server) { delete(v.files, "docs/a.txt"); v.others["docs/a.txt"] = string(wire.Link) },
			want: map[string]string{"docs/CONFLICT": "mine"}},
		{name: "unknown and something", base: unknownBase, want: map[string]string{"docs/a.txt": "old!", "docs/CONFLICT": "mine"}, reads: 1},
		{name: "unknown and nothing", base: unknownBase, neighbours: []string{"b.txt"}, before: func(v *server) { delete(v.files, "docs/a.txt") },
			want: map[string]string{"docs/a.txt": "mine"}},
		{name: "a new file, and none of its neighbours is there", neighbours: []string{"x", "y"}, before: func(v *server) { delete(v.files, "docs/a.txt") },
			want: map[string]string{}, list: []string{"queued docs/a.txt, waits: path_not_found"}},
		{name: "a conflict, and none of its neighbours is there", neighbours: []string{"x", "y"}, want: map[string]string{"docs/a.txt": "old!"},
			list: []string{"queued docs/a.txt, waits: path_not_found"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := withPrograms(t)
				v := p.files.servers[there]
				v.put("docs/a.txt", "old!")
				v.put("docs/b.txt", "beside")
				var base *changes.Base
				if test.base != nil {
					base = test.base(p)
				}
				if test.before != nil {
					p.files.set(func() { test.before(v) })
				}
				text := test.text
				if text == "" {
					text = "mine"
				}
				p.save("docs/a.txt", text, base, test.neighbours...)
				time.Sleep(later)
				test.want["docs/"], test.want["docs/b.txt"] = "", "beside"
				if test.want["docs/CONFLICT"] != "" {
					delete(test.want, "docs/CONFLICT")
					test.want[p.conflictOf("docs/a")] = "mine"
				}
				p.wantServer("afterwards", test.want)
				p.wantList("afterwards", test.list...)
				if n := p.files.count("sha256"); n != test.reads {
					t.Errorf("the content was read %d times, want %d", n, test.reads)
				}
				if test.list == nil {
					p.settled()
				}
				p.tidyAtLast(t)
			})
		})
	}
}

// conflictOf returns the name of a file for a version that could not have its own.
func (p *programs) conflictOf(name string) (conflict string) {
	p.files.set(func() {
		for path := range p.files.servers[there].files {
			if strings.HasPrefix(path, name+" (conflict ") {
				conflict = path
			}
		}
	})
	return conflict
}

func opened(p *programs) *changes.Base { return p.base("docs/a.txt") }

func read(p *programs) *changes.Base {
	base := opened(p)
	base.SHA256 = "old!"
	return base
}

func weak(of func(p *programs) *changes.Base) func(p *programs) *changes.Base {
	return func(p *programs) *changes.Base {
		base := of(p)
		base.IsWeak = true
		return base
	}
}

func unknownBase(*programs) *changes.Base { return &changes.Base{Unknown: true} }

func touched(v *server) { v.files["docs/a.txt"].mtime = time.Unix(5000, 0) }

// The user has said that the folder is the right one. And a folder that comes back needs nobody.
func TestSendWaitsForItsFolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		v := p.files.servers[there]
		v.put("docs/", "")
		change := p.save("docs/a.txt", "mine", nil, "b.txt")
		time.Sleep(time.Hour)
		p.wantList("without its neighbour", "queued docs/a.txt, waits: path_not_found")
		if tries := p.files.count("has"); tries > 30 {
			t.Errorf("%d questions in an hour", tries)
		}
		p.do(func(tx *sql.Tx) error { return changes.Retry(tx, change, nil, false, true, time.Now()) })
		p.steps.Wake()
		p.settled()
		p.wantServer("forced", map[string]string{"docs/": "", "docs/a.txt": "mine"})

		p.save("photos/b.jpg", "picture", nil)
		time.Sleep(10 * time.Minute)
		p.wantList("without its folder", "queued photos/b.jpg, waits: path_not_found")
		p.files.set(func() { v.put("photos/", "") })
		p.settled()
		p.wantServer("with its folder", map[string]string{"docs/": "", "docs/a.txt": "mine", "photos/": "", "photos/b.jpg": "picture"})
		p.tidyAtLast(t)
	})
}

// The name of the first conflict in this minute is taken at the server. The user reads once which file somebody else has changed, and what
// the version of the program is called at last.
func TestSendSecondConflictInAMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		first, second := conflictName("letter.txt"), changes.ConflictName("letter.txt", time.Now(), 2)
		p.put(there, "letter.txt", "of somebody else")
		p.put(there, first, "of Ada")
		p.save("letter.txt", "of Grace", nil)
		p.settled()
		p.wantServer("two conflicts", map[string]string{"letter.txt": "of somebody else", first: "of Ada", second: "of Grace"})
		want := fmt.Sprintf("Somebody else can have changed \"letter.txt\" meanwhile, so what a program has saved there is called %q now.", second)
		if got := p.work().Warnings; !slices.Equal(got, []string{want}) {
			t.Errorf("the user reads %q, want %q", got, want)
		}
		p.tidyAtLast(t)
	})
}

// The connection is lost while a version gets the name of a conflict, and somebody else takes that name. In the next try the version gets
// another name for the same file, and not a conflict of a conflict.
func TestSendConflictOnceMore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		first := conflictName("letter.txt")
		p.put(there, "letter.txt", "of somebody else")
		isFirst := true
		p.files.before("commit c_1:"+first, func() error {
			if !isFirst {
				return nil
			}
			isFirst = false
			p.put(there, first, "of Ada")
			return errUnreachable
		})
		p.save("letter.txt", "of Grace", nil)
		p.settled()
		p.wantList("nothing waits")
		isThere := false
		for path, d := range p.files.servers[there].files {
			if d.text != "of Grace" {
				continue
			}
			isThere = true
			if !strings.HasPrefix(path, "letter (conflict ") || strings.Count(path, "conflict") != 1 {
				t.Errorf("the version of the program is called %q", path)
			}
			want := fmt.Sprintf("Somebody else can have changed \"letter.txt\" meanwhile, so what a program has saved there is called %q now.", path)
			if got := p.work().Warnings; !slices.Equal(got, []string{want}) {
				t.Errorf("the user reads %q, want %q", got, want)
			}
		}
		if !isThere {
			t.Error("the version of the program is not there")
		}
		p.tidyAtLast(t)
	})
}

// The server goes away right after a version has got the name of a conflict, before anything was sent, and the program saves the next one.
// The user hears of the conflict all the same, and once.
func TestSendNextVersionAfterAConflict(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.files.servers[there].put("a.txt/", "")
		down := func(err error) { p.files.set(func() { p.files.servers[there].down = err }) }
		isFirst := true
		p.files.before("", func() error {
			if isFirst && p.count("SELECT count(*) FROM changes WHERE path LIKE 'a (conflict%'") == 1 {
				isFirst = false
				down(errUnreachable)
			}
			return nil
		})
		p.save("a.txt", "one", nil)
		time.Sleep(3 * time.Second)
		conflict := conflictName("a.txt")
		time.Sleep(time.Minute)
		p.save(conflict, "two", nil)
		time.Sleep(time.Minute)
		down(nil)
		p.settled()
		p.wantServer("in the end", map[string]string{"a.txt/": "", conflict: "two"})
		want := fmt.Sprintf("Somebody else can have changed \"a.txt\" meanwhile, so what a program has saved there is called %q now.", conflict)
		if w := p.work(); w.Volume.Conflicts != 1 || !slices.Equal(w.Warnings, []string{want}) {
			t.Errorf("the transfer is %+v with %+v", w, w.Volume)
		}
		p.save(conflict, "three", &changes.Base{Version: 2})
		p.settled()
		if w := p.work(); w.Volume.Conflicts != 1 || len(w.Warnings) != 1 {
			t.Errorf("after one more version, the transfer is %+v with %+v", w, w.Volume)
		}
		p.tidyAtLast(t)
	})
}

// A program saves again under the old name after a conflict: that replaces its own file, and the other one stays.
func TestSendAgainAfterAConflict(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		v := p.files.servers[there]
		v.put("a.txt", "old")
		base := p.base("a.txt")
		p.files.set(func() { v.files["a.txt"].text = "of somebody else" })
		p.save("a.txt", "one", base)
		time.Sleep(3 * time.Second)
		conflict := conflictName("a.txt")
		p.settled()
		p.wantServer("the conflict", map[string]string{"a.txt": "of somebody else", conflict: "one"})
		if w := p.work(); w.Volume.Conflicts != 1 || w.Volume.Sent != 1 || w.Volume.Name != "NAS" || len(w.Warnings) != 1 || w.State != wire.TransferFinished {
			t.Errorf("the transfer is %+v with %+v", w, w.Volume)
		}
		p.save("a.txt", "two", &changes.Base{Version: 1})
		p.settled()
		p.wantServer("saved again", map[string]string{"a.txt": "of somebody else", conflict: "two", "trash: " + conflict: "one"})
		if w := p.work(); w.Volume.Conflicts != 1 || w.Volume.Sent != 2 || len(w.Warnings) != 1 {
			t.Errorf("nobody else has changed anything since, and the transfer is %+v with %+v", w, w.Volume)
		}

		// Somebody has deleted the file of the conflict: nothing of ours is there, and the name has another version.
		p.files.set(func() { delete(v.files, conflict) })
		time.Sleep(time.Hour)
		p.save("a.txt", "three", &changes.Base{Version: 2})
		time.Sleep(3 * time.Second)
		second := conflictName("a.txt")
		p.settled()
		p.wantServer("without the conflict", map[string]string{"a.txt": "of somebody else", second: "three", "trash: " + conflict: "one"})
		p.tidyAtLast(t)
	})
}

// A program puts the file aside, as a backup, and somebody else saves at its name. The editor knows only its last version, and the next one
// does not go to the backup. After that conflict it goes on in its own file, also if there was no room for the whole name.
func TestSendBesideABackup(t *testing.T) {
	for _, name := range []string{"a.txt", strings.Repeat("ü", 120) + ".txt"} {
		synctest.Test(t, func(t *testing.T) {
			p := withPrograms(t)
			saves := func(text string, seen int64) { // in what is there now, and that is another file each time
				var c changes.Change
				p.do(func(tx *sql.Tx) (err error) {
					c, err = changes.Begin(tx, changes.New{Volume: theVolume, At: at(there, name), File: "f_" + text, Base: &changes.Base{Version: seen}, Empty: true})
					return err
				})
				p.whole(c.N, c.Next, text)
				p.settled()
			}
			p.save(name, "mine", nil)
			p.settled()
			if err := p.renames(name, "old.txt"); err != nil {
				t.Fatal(err)
			}
			p.put(there, name, "his!!")
			saves("next", 1)
			conflict := ""
			p.files.set(func() {
				for path, d := range p.files.servers[there].files {
					if d.text == "next" {
						conflict = path
					}
				}
			})
			p.wantServer("beside a backup", map[string]string{name: "his!!", "old.txt": "mine", conflict: "next"})
			saves("last", 2)
			p.wantServer("its own file", map[string]string{name: "his!!", "old.txt": "mine", conflict: "last", "trash: " + conflict: "next"})
			p.tidyAtLast(t)
		})
	}
}

// A program stops a sending on a slow disk, and the queue is just about to give the version the name of a conflict. The program goes on with
// the file at its place, so the queue leaves it there.
func TestSendIsStoppedBeforeAConflict(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		isFirst := true
		p.files.before("upload c_1:a.txt", func() error {
			if !isFirst {
				return nil
			}
			isFirst = false
			go p.do(func(tx *sql.Tx) error { // as stopSending does it
				time.Sleep(5 * time.Second)
				_, err := stopOne(tx, 1) // the first change
				return err
			})
			time.Sleep(time.Second)
			return ErrExists // for a folder that is gone by now
		})
		p.save("a.txt", "mine", nil)
		time.Sleep(changes.Settle + 6*time.Second)
		p.wantList("after the stop", "settling a.txt")
		p.settled()
		p.wantServer("afterwards", map[string]string{"a.txt": "mine"})
		p.tidyAtLast(t)
	})
}

// Whoever saves while the last version is sent loses nothing: the newer one replaces our own.
func TestSaveWhileItIsSent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		isSaved := false
		p.files.before("put c_1:a.txt", func() error {
			if !isSaved {
				isSaved = true
				p.save("a.txt", "the newer one", nil)
			}
			return nil
		})
		change := p.save("a.txt", "the first one", nil)
		p.opens(change)
		time.Sleep(time.Minute)
		p.wantServer("afterwards", map[string]string{"a.txt": "the newer one", "trash: a.txt": "the first one"})
		p.wantList("as long as a program has it open", "open a.txt")
		p.closes(change)
		p.settled()
		p.tidyAtLast(t)
	})
}

// A program that saves again within two seconds costs no upload, and one that saves every second is sent after a minute all the same.
func TestSettlesFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		change := int64(0)
		for i := range 90 {
			change = p.save("a.txt", strings.Repeat("x", i+1), nil)
			p.opens(change) // or the next save would be one of a program that knows nothing of this file
			time.Sleep(time.Second)
			if n := p.files.count("commit") + p.files.count("replace"); i < 58 && n != 0 || i > 65 && n == 0 {
				t.Fatalf("%d uploads after %d seconds", n, i+1)
			}
		}
		time.Sleep(time.Minute)
		p.closes(change)
		p.settled()
		if n := p.files.count("commit") + p.files.count("replace"); n > 3 {
			t.Errorf("%d uploads", n)
		}
		p.files.set(func() {
			if got := p.files.servers[there].files["a.txt"].text; len(got) != 90 {
				t.Errorf("the server has %d bytes", len(got))
			}
		})
	})
}

// An outage costs no attempt. A refusal does, and at the end the change is in the list with its content. If only the name is refused, that is
// no reason to send all of it again.
func TestSendOutageAndRefusal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		v := p.files.servers[there]
		p.files.set(func() { v.down = errUnreachable })
		p.save("a.txt", "mine", nil)
		time.Sleep(time.Hour)
		p.wantList("in the outage", "queued a.txt, waits: remote_unreachable")
		p.files.set(func() { v.down = nil })
		p.settled()
		p.wantServer("after the outage", map[string]string{"a.txt": "mine"})

		p.files.failing("upload c_1:b.txt", 100, wire.Errorf(wire.CodeRemoteDenied, "no"))
		change := p.save("b.txt", "refused", nil)
		p.settled()
		p.wantList("refused", "failed b.txt: remote_denied")
		if w := p.work(); w.Files.Failed != 0 || w.Files.Total != 1 {
			t.Errorf("the transfer has %+v", w.Files)
		}
		p.files.set(func() { p.files.hook = nil })
		p.do(func(tx *sql.Tx) error { return changes.Retry(tx, change, nil, false, false, time.Now()) })
		p.steps.Wake()
		p.settled()
		p.wantServer("tried again", map[string]string{"a.txt": "mine", "b.txt": "refused"})

		p.files.failing("commit c_1:c.txt", 100, wire.Errorf(wire.CodeRemoteError, "not now"))
		p.save("c.txt", "without a name", nil)
		p.settled()
		p.wantList("without its name", "failed c.txt: remote_error")
		if n := p.files.count("upload c_1:c.txt"); n != 1 {
			t.Errorf("it was sent %d times", n)
		}
		p.wantServer("nothing is left of it", map[string]string{"a.txt": "mine", "b.txt": "refused"})
		p.tidyAtLast(t)
	})
}

// A connection that cannot replace files says so at once.
func TestSendWithoutRenames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.files.set(func() { p.files.servers[there].noMove = true })
		p.save("a.txt", "mine", nil)
		time.Sleep(4 * time.Second)
		p.wantList("at once", "failed a.txt: cannot_move")
		p.settled()
		p.wantServer("afterwards", map[string]string{})
	})
}

// Another transfer works at the place, and the step waits for it. In the other order, the other one is refused.
func TestSendInTheWay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		v := p.files.servers[there]
		v.put("docs/a.txt", "old")
		p.save("docs/a.txt", "mine", p.base("docs/a.txt"))
		for what, n := range map[string]wire.NewTransfer{
			"a rename above":      {Operation: wire.OperationMove, Sources: wire.Sources(at(there, "docs")), Target: new(at(there, "")), Name: "old"},
			"a deletion":          {Operation: wire.OperationDelete, Sources: wire.Sources(at(there, "docs/a.txt"))},
			"a copy from it":      {Sources: wire.Sources(at(there, "docs")), Target: new(at(here, ""))},
			"a copy to its place": {Sources: wire.Sources(at(here, "docs")), Target: new(at(there, "")), OnConflict: wire.Replace},
		} {
			_, err := p.Create(t.Context(), n)
			p.wantCode(what, err, wire.CodeInUse)
			p.wantWords(what, err, "a program has saved", "in a mounted folder")
		}
		p.wantWords("a step of a program", work{id: "t_1", isAsked: true}.errInTheWay(at(there, "docs"), false), "a program in a mounted folder")
		p.settled()
		p.wantServer("sent", map[string]string{"docs/": "", "docs/a.txt": "mine", "trash: docs/a.txt": "old"})

		// The change is older than the transfer, and waits because the server is away. Nothing else can show both orders: with a
		// change, Create refuses.
		p.put(there, "docs/b.txt", "beside")
		tr := p.create("", at(here, ""), at(there, "docs"))
		p.Pause(t.Context(), tr.ID)
		p.save("docs/a.txt", "again", p.base("docs/a.txt")) // it may be read meanwhile
		time.Sleep(3 * time.Second)
		p.mu.Lock()
		p.news = nil
		p.mu.Unlock()
		time.Sleep(time.Minute)
		p.mu.Lock()
		if len(p.news) != 0 {
			t.Errorf("the same is told again and again: %+v", p.news)
		}
		p.mu.Unlock()
		p.wantList("as long as it is read", "queued docs/a.txt, waits: in_use")
		p.do(func(tx *sql.Tx) error {
			c, _, err := changes.At(tx, at(there, "docs/a.txt"))
			if err != nil {
				return err
			}
			step, err := changes.StepOf(tx, c)
			if step.Reason == nil || step.Reason.Details == nil || step.Reason.Details.Transfer != tr.ID {
				t.Errorf("the reason does not name the transfer: %+v", step.Reason)
			}
			return err
		})
		p.Resume(t.Context(), tr.ID)
		p.finish(tr.ID)
		p.settled()
		p.wantList("afterwards")
		p.tidyAtLast(t)
	})
}

func (b *bench) put(connection, path, text string) {
	b.files.set(func() { b.files.servers[connection].put(path, text) })
}

// The engine crashes at the first call of a sending, then in another run at the second one, and so on. Each version is at the server
// afterwards, exactly once, and the one before it in the trash.
func TestSendCrash(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		old  bool // the file was there
		his  bool // somebody else has changed it
	}{{"new", false, false}, {"replaced", true, false}, {"conflict", true, true}} {
		run := func(t *testing.T, point string) (points []string) {
			synctest.Test(t, func(t *testing.T) {
				p := withPrograms(t)
				v := p.files.servers[there]
				v.put("docs/", "")
				want := map[string]string{"docs/": ""}
				var base *changes.Base
				if test.old {
					v.put("docs/a.txt", "old")
					base, want["trash: docs/a.txt"] = p.base("docs/a.txt"), "old"
				}
				if test.his {
					v.files["docs/a.txt"].text = "his own"
					delete(want, "trash: docs/a.txt")
					want["docs/a.txt"] = "his own"
				}
				crashed := p.crashAt(point, &points)
				private := changes.NewMode(0o600, changes.ModeMade) // also after a crash, nobody else may read it
				p.files.set(func() { p.files.mode = private })
				change := p.save("docs/a.txt", "mine", base)
				p.do(func(tx *sql.Tx) error { return changes.SetMode(tx, change, private) })
				if point != "" {
					select {
					case <-crashed:
						p.crashes()
					case <-time.After(time.Minute):
						t.Fatalf("the point %s was not reached", point)
					}
				}
				p.settled()
				name := "docs/a.txt"
				p.files.set(func() {
					for path := range v.files {
						if strings.HasPrefix(path, "docs/a (conflict") {
							name = path
						}
					}
				})
				want[name] = "mine"
				if test.his && name == "docs/a.txt" {
					t.Error("there is no file for the conflict")
				}
				p.wantServer("after a crash at "+point, want)
				p.wantList("after a crash at " + point)
				p.tidyAtLast(t)
			})
			return points
		}
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			points := run(t, "")
			if len(points) < 8 {
				t.Errorf("only %d points", len(points))
			}
			for _, point := range points {
				t.Run(point, func(t *testing.T) {
					t.Parallel()
					run(t, point)
				})
			}
		})
	}
}

// Every call can end without an answer, before or after the server has done it.
func TestSendWithoutAnswers(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"put c_1", "upload c_1", "after upload c_1", "look c_1", "trash c_1", "after trash c_1", "first c_1", "after first c_1", "second c_1", "after second c_1", "after replace c_1", "after commit c_1"} {
		for times := 1; times <= 2; times++ {
			synctest.Test(t, func(t *testing.T) {
				p := withPrograms(t)
				p.put(there, "a.txt", "old")
				p.files.failing(step, times, errBadLuck)
				p.save("a.txt", "mine", p.base("a.txt"))
				p.save("b.txt", "new", nil)
				p.settled()
				list := p.list()
				if len(list) > 0 {
					t.Errorf("%s, %d times: left are %q", step, times, list)
				}
				p.wantServer(step, map[string]string{"a.txt": "mine", "b.txt": "new", "trash: a.txt": "old"})
				p.tidyAtLast(t)
			})
		}
	}
}

// Somebody else does something with the file while it is sent, at each moment. Their version keeps its name, or what they have deleted
// comes back, because ours is newer. Ours is there exactly once, and nothing else is in the trash than what it was to replace.
func TestSendMeanwhile(t *testing.T) {
	t.Parallel()
	for _, isNew := range []bool{false, true} {
		for _, point := range []string{"put c_1", "after upload c_1", "look c_1:marker", "commit c_1", "rename c_1", "replace c_1", "first c_1", "after first c_1", "second c_1"} {
			for _, action := range []string{"saves", "deletes", "makes a folder"} {
				t.Run(fmt.Sprint(point, " ", action, " ", isNew), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						p := withPrograms(t)
						v := p.files.servers[there]
						v.put("b.txt", "beside")
						var base *changes.Base
						if !isNew {
							v.put("a.txt", "old")
							base = p.base("a.txt")
						}
						isReached := false
						p.once(point, func() {
							isReached = true
							delete(v.files, "a.txt")
							switch action {
							case "saves":
								v.files["a.txt"] = &data{text: "his own", mtime: time.Now()}
							case "makes a folder":
								v.put("a.txt/", "")
							}
						})
						p.save("a.txt", "mine", base, "b.txt")
						p.settled()
						if !isReached {
							return // a new file is never replaced, and an old one gets no Commit
						}
						// Between the last look of Replace and the rename, no server compares. The user hears of that.
						isLast := point == "first c_1" && action != "deletes"
						ours, theirs := "", ""
						p.files.set(func() {
							for path, d := range v.files {
								switch {
								case isLast && isInTrash(path):
								case d.text == "mine" && ours != "", isInTrash(path) && d.text != "old":
									t.Errorf("%s has %s", path, d.text)
								case d.text == "mine":
									ours = path
								case d.text == "his own":
									theirs = path
								}
							}
							if action == "makes a folder" && !isLast && !v.folders["a.txt"] {
								t.Error("the folder is gone")
							}
						})
						if isLast {
							if w := p.work().Warnings; ours != "a.txt" || len(w) != 1 || !strings.Contains(w[0], "in the moment in which it was replaced") {
								t.Errorf("ours is at %q, and the user hears %q", ours, w)
							}
							return
						}
						if isOwn := action == "deletes"; ours == "" || isOwn != (ours == "a.txt") || action == "saves" && theirs != "a.txt" {
							t.Errorf("ours is at %q, theirs at %q", ours, theirs)
						}
						p.wantList("afterwards")
						p.tidyAtLast(t)
					})
				})
			}
		}
	}
}

// What a server can answer when the new version is to take the place of the old one.
func TestSendAnswers(t *testing.T) {
	refused := func(isLasting bool) error {
		return &Refused{Err: wire.Errorf(wire.CodeRemoteDenied, "nobody may do that"), Lasting: isLasting}
	}
	const old, mine = "old", "mine"
	sent := map[string]string{"a.txt": mine, "trash: a.txt": old, "new": mine}
	for _, test := range []struct {
		name, call string
		times      int
		err        error
		want       map[string]string
		list       []string
	}{
		{"at work for a while", "replace c_1", 10, wire.Errorf(wire.CodeRemoteTimeout, "%w", ErrAtWork), sent, nil},
		{"at work with a new one", "commit c_1", 10, wire.Errorf(wire.CodeRemoteTimeout, "%w", ErrAtWork), sent, nil},
		{"refused for good", "second c_1", 100, refused(true), map[string]string{"a.txt": old, "new": mine}, []string{"failed a.txt: remote_denied"}},
		{"refused each time", "second c_1", 100, refused(false), map[string]string{"a.txt": old, "new": mine}, []string{"failed a.txt: remote_denied"}},
		{"refused once", "second c_1", 1, refused(false), sent, nil},
		{"a new one is refused", "rename c_1:new", 100, refused(true), map[string]string{"a.txt": mine, "trash: a.txt": old}, []string{"failed new: remote_denied"}},
		{"no trash", "trash c_1", 100, ErrCannotMove, map[string]string{"a.txt": old, "new": mine}, []string{"failed a.txt: cannot_move"}},
		{"nobody knows, again and again", "after first c_1", 5, errBadLuck, sent, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := withPrograms(t)
				p.put(there, "a.txt", old)
				p.files.failing(test.call, test.times, test.err)
				p.save("a.txt", mine, p.base("a.txt"))
				p.save("new", mine, nil)
				p.settled()
				p.wantServer("afterwards", test.want)
				p.wantList("afterwards", test.list...)
				if inTrash := len(p.trash(there)); inTrash != strings.Count(fmt.Sprint(test.want), "trash: ") {
					t.Errorf("the list of the trash has %d entries", inTrash)
				}
				p.tidyAtLast(t)
			})
		})
	}
}

// Somebody deletes the copy while it is complete and has no name yet. It is sent again, also to a server that never says for certain that
// something is missing.
func TestSendAgainWithoutTheCopy(t *testing.T) {
	for _, isVague := range []bool{false, true} {
		for _, point := range []string{"look c_1:marker", "commit c_1", "replace c_1"} {
			synctest.Test(t, func(t *testing.T) {
				p := withPrograms(t)
				v := p.files.servers[there]
				p.files.set(func() { v.noHas, v.vague = isVague, isVague })
				p.put(there, "a.txt", "old")
				p.once(point, func() {
					maps.DeleteFunc(v.files, func(path string, _ *data) bool { return strings.HasSuffix(path, ".partial") })
				})
				p.save("a.txt", "mine", p.base("a.txt"))
				p.save("new", "mine", nil)
				p.settled()
				p.wantServer(point, map[string]string{"a.txt": "mine", "new": "mine", "trash: a.txt": "old"})
				p.wantList(point)
				p.tidyAtLast(t)
			})
		}
	}
}

// The disk of the server goes away as soon as all of a copy is there, and before it has its name. The copy has time until the disk is back, and is not sent
// once more.
func TestSendWaitsForTheDiskWithTheCopy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		v := p.files.servers[there]
		v.below = &server{files: map[string]*data{}, folders: map[string]bool{"": true}, others: map[string]string{}}
		p.put(there, "docs/beside.txt", "beside")
		p.once("look c_1:docs/marker", v.swapDisk)
		p.save("docs/a.txt", "mine", nil, "beside.txt")
		time.Sleep(time.Hour)
		if p.files.is(func() bool { return v.swaps != 1 }) {
			t.Fatal("the disk is still there, so this proves nothing")
		}
		p.files.set(v.swapDisk)
		p.settled()
		p.wantServer("with the disk", map[string]string{"docs/": "", "docs/beside.txt": "beside", "docs/a.txt": "mine"})
		p.wantList("with the disk")
		if n := p.files.count("upload c_1:docs/a.txt"); n != 1 {
			t.Errorf("it was sent %d times", n)
		}
		p.tidyAtLast(t)
	})
}

// The engine ends while it sends a version, and there is a newer one already. The next engine begins with that one, before the volumes listen. They
// hear all the same that nobody needs the file of the first one any more, or it would take up room until the engine after that.
func TestSendTellsLaterWhichFilesCanGo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		reached := make(chan bool)
		hangs := sync.OnceFunc(func() {
			reached <- true
			time.Sleep(time.Hour)
		})
		p.files.before("put c_1", func() error { hangs(); return nil })
		p.files.before("discard c_1", func() error { time.Sleep(time.Minute); return nil }) // of the copy that was not complete, before the newer version goes
		p.save("a.txt", "older", nil)
		<-reached
		p.save("a.txt", "newer", nil)
		inSpool := func() (n int) {
			p.files.set(func() { n = len(p.files.servers[wire.SpoolID].files) })
			return n
		}
		if n := inSpool(); n != 2 {
			t.Fatalf("%d files are in the spool while the older version is on its way", n)
		}
		p.crash()
		time.Sleep(time.Second)
		p.follow()
		p.settled()
		time.Sleep(time.Second)
		p.wantServer("afterwards", map[string]string{"a.txt": "newer"})
		if n := inSpool(); n != 0 {
			t.Errorf("%d files stay in the spool, and nobody needs them", n)
		}
		p.tidyAtLast(t)
	})
}

// The folder in the trash is gone when it is needed: with the folder around it, for example, or because somebody has emptied the trash.
func TestSendMakesTheTrashAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		v := p.files.servers[there]
		p.put(there, "a.txt", "old")
		p.once("replace c_1", func() {
			for path := range v.folders {
				if isInTrash(path) {
					delete(v.folders, path)
				}
			}
		})
		p.save("a.txt", "mine", p.base("a.txt"))
		p.settled()
		p.wantServer("afterwards", map[string]string{"a.txt": "mine", "trash: a.txt": "old"})
		p.tidyAtLast(t)
	})
}

// A server can say yes to every change of permissions and do nothing. So the queue looks who can read what was not for everybody, or the
// folder would show that it is private. But if somebody else has just put another file there, its permissions say nothing about ours.
func TestSentSaysWhoMayReadIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.files.set(func() {
			p.files.servers[there].mode = 0o644
			p.files.hook = func(_ context.Context, call string) error {
				if call == "after commit "+there+":taken" {
					p.put(there, "taken", "that of somebody else")
				}
				return nil
			}
		})
		for _, name := range []string{"key", "taken"} {
			private := p.save(name, "mine", nil)
			p.do(func(tx *sql.Tx) error { return changes.SetMode(tx, private, changes.NewMode(0o600, changes.ModeMade)) })
		}
		p.save("page", "mine", nil)
		p.settled()
		p.mu.Lock()
		defer p.mu.Unlock()
		modes := map[string]uint32{}
		for _, news := range p.news {
			for at, came := range news.Came {
				modes[at.Path] = came.Mode
			}
		}
		if len(modes) != 3 || modes["key"] != 0o644 || modes["page"] != 0 || modes["taken"] != 0 { // for that one, nobody has to know it
			t.Errorf("the queue tells %v", modes)
		}
	})
}

// The server loses a part of a version after it has got its name, and nobody hears how the rename has ended. Nobody can tell what is there
// then from the file of somebody else, so it stays. What the program has saved arrives beside it, also after a crash.
func TestSendDamagedUnderItsName(t *testing.T) {
	for _, then := range []string{"it goes on", "a crash"} {
		synctest.Test(t, func(t *testing.T) {
			p := withPrograms(t)
			v, hasFailed := p.files.servers[there], make(chan bool, 1)
			p.put(there, "docs/b.txt", "beside")
			p.files.failing("after commit c_1:docs/a.txt", 1, errUnreachable)
			p.once("after commit c_1:docs/a.txt", func() {
				v.files["docs/a.txt"].text = "damaged"
				hasFailed <- true
			})
			p.save("docs/a.txt", "mine", nil, "b.txt")
			<-hasFailed
			if then == "a crash" {
				p.crashes()
			}
			p.settled()
			name := p.conflictOf("docs/a")
			p.wantServer(then, map[string]string{"docs/": "", "docs/b.txt": "beside", "docs/a.txt": "damaged", name: "mine"})
			p.wantList(then)
			p.tidyAtLast(t)
		})
	}
}

// As in TestOneOfTwoTriesCannotReadTheNewVersion: if one of the last two tries says that the version can have its name, the other one takes
// nothing back. What the program has saved is still on this computer, whatever they say.
func TestSendOneOfTwoTriesCannotReadIt(t *testing.T) {
	last := len(retryPauses) + 2
	for unproven, want := range map[int]wire.Code{last - 1: wire.CodeChanged, last: wire.CodeChanged, 0: wire.CodeRemoteError} {
		synctest.Test(t, func(t *testing.T) {
			p := withPrograms(t)
			p.put(there, "a.txt", "old")
			calls, err := 0, error(wire.Errorf(wire.CodeRemoteDenied, "nobody may look at it"))
			p.files.before("sha256 c_1:a.txt", func() error { return err })
			p.files.before("after replace c_1:a.txt", func() error {
				calls++
				if calls == unproven {
					return Unproven{err}
				}
				return err
			})
			change := p.save("a.txt", "mine", p.base("a.txt"))
			p.settled()
			var c changes.Change
			p.do(func(tx *sql.Tx) (err error) { c, err = changes.Get(tx, change); return err })
			if c.State != wire.ChangeFailed || c.Error == nil || c.Error.Code != want || calls != last {
				t.Errorf("call %d of %d says that it can have its name: got %+v with %+v", unproven, calls, c, c.Error)
			}
			if got := p.files.servers[wire.SpoolID].files; len(got) != 1 {
				t.Errorf("the spool has %d files", len(got))
			}
		})
	}
}

// A server damages each copy as soon as it has its name. That ends, with one file at the server for each try, and this computer keeps what
// the program has saved.
func TestSendToAServerThatDamagesEverything(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		v := p.files.servers[there]
		p.files.before("after commit c_1", func() error {
			p.files.mu.Lock()
			defer p.files.mu.Unlock()
			for _, d := range v.files {
				d.text = "damaged"
			}
			return errUnreachable
		})
		p.save("a.txt", "mine", nil)
		p.settled()
		if list := p.list(); len(list) != 1 || !strings.HasPrefix(list[0], "failed ") {
			t.Errorf("afterwards, the list has %q", list)
		}
		sent, mine := 0, 0
		p.files.set(func() {
			sent = len(v.files)
			for _, d := range p.files.servers[wire.SpoolID].files {
				if d.text == "mine" {
					mine++
				}
			}
		})
		if sent > len(retryPauses)+1 || mine != 1 {
			t.Errorf("the server has %d files, and the spool has %d times what was saved", sent, mine)
		}
	})
}
