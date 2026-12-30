package volume

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// TestWriteAtEachMoment lets two programs do something with the same names at the same time. The first one stands still at one of its moments, once at
// each: it waits for its turn or for the disk, or something is written down and memory does not know it yet, see writes.moment. Just then the second one
// comes, and gets as far as it can. What both of them hear, and what is there afterwards, has to be what one of the orders gives in which nobody comes in
// the middle of a call of the kernel. Or one of them hears that the file is busy or another one, and nothing of what it wanted has happened.
//
// FILEBRIDGE_MODEL_RUNS is the number of pairs of steps beside those that have found something once, and FILEBRIDGE_MODEL_FIRST is as for TestWriteModel.
// With 0, it goes through all of them, which takes some minutes.
func TestWriteAtEachMoment(t *testing.T) {
	t.Parallel()
	runs, err := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_RUNS"), "20"))
	if err != nil {
		t.Fatal(err)
	}
	first, err := strconv.ParseUint(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_FIRST"), "0"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	var all, known []momentPair
	for _, was := range momentStates {
		for _, one := range momentSteps {
			for _, other := range momentSteps {
				p := momentPair{was, one, other}
				if all = append(all, p); slices.Contains(momentFinds, p.String()) {
					known = append(known, p)
				}
			}
		}
	}
	if len(known) != len(momentFinds) {
		t.Errorf("only %d of the %d pairs that have found something are there", len(known), len(momentFinds))
	}
	if random := rand.New(rand.NewPCG(first, 0)); runs > 0 {
		for _, i := range random.Perm(len(all))[:min(runs, len(all))] {
			if !slices.Contains(momentFinds, all[i].String()) {
				known = append(known, all[i])
			}
		}
		all = known
	}
	for _, p := range all {
		t.Run(p.String(), func(t *testing.T) {
			t.Parallel()
			p.compare(t)
		})
	}
}

// momentFinds are the pairs that have found a fault.
var momentFinds = []string{
	"saved: save, kill", "saved: utimes, kill", // half of a file went aside while somebody waited for the file
	"sent: save, read", "sent: save, append", "sent: save new, save new", // an empty file that was just being made was missing
	"saved: append, remove", "saved: read, editor", "saved: save, give up", "sent: save, editor", // the file went while somebody opened it
	"sent: save, remove",                              // what was written to a deleted file got the name of a conflict
	"sent: save new, rename", "sent: save new, mkdir", // and so did a new file, although nobody else had one there
	"sent: editor, editor new",                                             // two programs gave one file another name, and both had done it
	"saved again: editor, give up", "saved again: editor, retry elsewhere", // a file took the place of one that people had just taken away
	"sent: save new, remove", "sent: editor new, remove", // a new file waited for its neighbour, which had just been deleted
	"open: rename, append",                       // the kernel looked twice, and both times the file was still there
	"sent: remove, other", "sent: rename, other", // a file had come to a place that another one had just left, and was missing in its folder
	"sent: rename, back",                         // and one that had just got its name and gone again was still there
	"open: save, utimes", "open: append, utimes", // the file had another time at the server than what was saved then had begun with
	"saved: remove, other",       // a change was deleted, and the file that got its name in that moment was missing in its folder
	"open: rename over, save",    // the file was still there and could not be opened, until the program that gave it another name had its answer
	"saved again: other, editor", // what had just been replaced was the base of the next one, so that was in conflict with nobody
	"sent: other, chmod",         // the new file had the size of the old one
	"open: rsync, rename over",   // "File exists" at a place that its file was just leaving
}

// momentStates are what d/a is before: a file at the server, one of a program here that was not sent, that beside the older one at the server, and one
// that was sent and that a program still has open.
var momentStates = []string{"sent", "saved", "saved again", "open"}

type momentPair struct {
	was        string
	one, other momentStep
}

func (p momentPair) String() string { return p.was + ": " + p.one.name + ", " + p.other.name }

// momentStep is what a program does. begins opens what the program has open before, and returns the step itself, which says what the program hears.
// nil: this cannot be.
type momentStep struct {
	name   string
	begins func(p *momentProgram) func() string
}

type momentProgram struct {
	*writeBench
	w  Writable
	by Program
	// rests is called between two calls of the kernel.
	rests func()
	open  []File
}

// answerOf is an answer as text. No program may hear of an internal error, so that one has all of it.
func answerOf(err error) string {
	switch code := wire.CodeOf(err); {
	case err == nil:
		return "yes"
	case errors.Is(err, errors.ErrUnsupported): // such as the time of a file that is at the server by now
		return "no"
	case code == wire.CodeInternal:
		return err.Error()
	default:
		return string(code)
	}
}

// momentOpens opens a file, reads it or writes to it, and closes it.
func momentOpens(name, path string, how Access, text string) momentStep {
	return momentStep{name, func(p *momentProgram) func() string {
		return func() string {
			f, err := p.opensIn(p.w, p.by, path, how)
			if err != nil {
				return "the open: " + answerOf(err)
			}
			defer f.Close()
			p.rests()
			if text == "" {
				got, err := p.all(f)
				return got + ", " + answerOf(err)
			}
			_, _, err = f.Write(p.Context(), []byte(text), AtEnd)
			p.rests()
			err = cmp.Or(err, f.Flush())
			p.rests()
			return answerOf(err)
		}
	}}
}

// momentGoesOn does something with a file that the program has open and has written to.
func momentGoesOn(name string, do func(p *momentProgram, f File) error) momentStep {
	return momentStep{name, func(p *momentProgram) func() string {
		f, err := p.opensIn(p.w, p.by, "d/a", toAppend)
		if err == nil {
			_, _, err = f.Write(p.Context(), []byte("+open"), AtEnd)
		}
		if err != nil {
			p.coreBench.Error(err)
			return nil
		}
		p.open = append(p.open, f)
		return func() string { return answerOf(do(p, f)) }
	}}
}

// momentName does something with a name. The kernel has looked for the folder before, and perhaps for the name.
func momentName(name, path string, isThere bool, do func(p *momentProgram, folder Node, name string, n Node) error) momentStep {
	return momentStep{name, func(p *momentProgram) func() string {
		return func() string {
			folder, name, err := p.folderIn(p.w, path)
			var n Node
			if err == nil && isThere {
				n, err = p.w.Look(p.Context(), folder, name)
			}
			p.rests()
			if err == nil {
				err = do(p, folder, name, n)
			}
			return answerOf(err)
		}
	}}
}

// momentRenames gives something another name. text is what the program has saved there before, or empty.
func momentRenames(name, from, to, text string) momentStep {
	step := momentName(name, from, false, func(p *momentProgram, folder Node, name string, _ Node) error {
		target, newName, err := p.folderIn(p.w, to)
		if err != nil {
			return err
		}
		return p.w.Rename(p.Context(), folder, name, target, newName, false, p.by)
	})
	return momentStep{name, func(p *momentProgram) func() string {
		if text != "" {
			p.saves(p.by, from, text)
		}
		return step.begins(p)
	}}
}

// momentPeople is what somebody does with the change of d/a that was not sent.
func momentPeople(name string, do func(u *Unsent, ctx context.Context, id string, version int64) error) momentStep {
	return momentStep{name, func(p *momentProgram) func() string {
		u := &Unsent{told: p.common.writes.told, service: &Service{cfg: Config{DB: p.db, Gates: &serviceGates{shut: map[string]*wire.ErrorPayload{}},
			Logger: slog.New(slog.DiscardHandler), Writing: p.writing()}}}
		all, err := u.List(p.Context())
		if err != nil {
			p.coreBench.Error(err)
		}
		i := slices.IndexFunc(all, func(c wire.Change) bool { return c.Path == "d/a" })
		if i < 0 {
			return nil
		}
		return func() string { return answerOf(do(u, p.Context(), all[i].ID, all[i].Version)) }
	}}
}

// momentTime is the time that a program gives a file.
var momentTime = time.Date(1999, 5, 1, 0, 0, 0, 0, time.UTC)

var momentSteps = []momentStep{
	momentOpens("read", "d/a", toRead, ""),
	momentOpens("append", "d/a", toAppend, "+line"),
	momentOpens("save", "d/a", toSave, "all"),
	momentOpens("save new", "d/n", toSave, "new"),
	momentGoesOn("write", func(p *momentProgram, f File) error {
		_, _, err := f.Write(p.Context(), []byte("+more"), AtEnd)
		return err
	}),
	momentGoesOn("empty", func(p *momentProgram, f File) error { return f.Truncate(p.Context(), 0) }),
	momentGoesOn("close", func(p *momentProgram, f File) error { return cmp.Or(f.Flush(), f.Close()) }),
	momentGoesOn("kill", func(p *momentProgram, f File) error {
		f.Abandon(nil)
		return nil
	}),
	momentName("remove", "d/a", false, func(p *momentProgram, folder Node, name string, _ Node) error {
		return p.w.Remove(p.Context(), folder, name, p.by)
	}),
	momentRenames("rename", "d/a", "d/n", ""),
	momentRenames("rename over", "d/a", "d/b", ""),
	momentRenames("editor", "d/tmp", "d/a", "edited"),
	momentRenames("editor new", "d/tmp", "d/n", "edited"),
	momentRenames("other", "d/b", "d/a", ""),
	momentRenames("back", "d/n", "d/a", ""),
	momentRenames("folder", "d", "e", ""),
	momentName("mkdir", "d/n", false, func(p *momentProgram, folder Node, name string, _ Node) error {
		_, err := p.w.MakeFolder(p.Context(), folder, name, 0o755, p.by)
		return err
	}),
	momentName("chmod", "d/a", true, func(p *momentProgram, _ Node, _ string, n Node) error {
		return p.w.SetMode(p.Context(), n, 0o600, p.by)
	}),
	momentName("utimes", "d/a", true, func(p *momentProgram, _ Node, _ string, n Node) error {
		return p.w.SetTime(p.Context(), n, momentTime, p.by)
	}),
	momentName("utimes b", "d/b", true, func(p *momentProgram, _ Node, _ string, n Node) error {
		return p.w.SetTime(p.Context(), n, momentTime, p.by)
	}),
	momentName("rsync", "d/b", true, func(p *momentProgram, folder Node, name string, n Node) error { // if it needs longer for d/b than the queue waits
		if err := p.w.SetTime(p.Context(), n, momentTime, p.by); err != nil {
			return err
		}
		p.rests()
		return p.w.Rename(p.Context(), folder, name, folder, "a", false, p.by)
	}),
	{"send", func(p *momentProgram) func() string {
		err := p.db.Write(p.Context(), func(tx *sql.Tx) error { // and nothing else is sent in the same moment
			c, _, err := changes.At(tx, wire.Location{Connection: "c_1", Path: "d/a"})
			return cmp.Or(err, changes.Hurry(tx, c.N))
		})
		if err != nil {
			p.coreBench.Error(err)
		}
		return func() string {
			_, err := p.sends()
			return answerOf(err)
		}
	}},
	momentPeople("give up", func(u *Unsent, ctx context.Context, id string, version int64) error {
		return u.GiveUp(ctx, id, version)
	}),
	momentPeople("retry elsewhere", func(u *Unsent, ctx context.Context, id string, _ int64) error {
		_, err := u.Retry(ctx, id, wire.RetryChange{Path: "d/n"})
		if isCode(err, wire.CodeNotFound) {
			return nil // it was sent before the answer, or never there
		}
		return err
	}),
	momentPeople("send now", func(u *Unsent, ctx context.Context, id string, _ int64) error {
		_, err := u.Send(ctx, id)
		return err
	}),
}

// momentOrder says when the two of them do their steps.
type momentOrder string

const (
	oneAlone, otherAlone momentOrder = "the first alone", "the second alone"
	oneThenOther         momentOrder = "one after the other"
	otherThenOne         momentOrder = "the other way round"
	atRestOfOne          momentOrder = "the second between two calls of the first"
	atRestOfOther        momentOrder = "the first between two calls of the second"
	atMomentOfOne        momentOrder = "the second at a moment of the first"
)

// momentEnd is what both have heard, and what is there afterwards. count is how many rests or moments there were.
type momentEnd struct {
	one, other, is string
	count          int
	cannotBe       bool
}

func (p momentPair) compare(t *testing.T) {
	first := p.run(t, oneThenOther, 0)
	if first.cannotBe {
		return
	}
	orders := []momentEnd{first, p.run(t, otherThenOne, 0)}
	for _, order := range []momentOrder{atRestOfOne, atRestOfOther} {
		for n := 1; ; n++ {
			end := p.run(t, order, n)
			if end.count < n {
				break
			}
			orders = append(orders, end)
		}
	}
	// refuses reports whether one of them has heard that nothing of what it wanted has happened, and that is so. For an open, the kernel has looked twice
	// already, so that must not hear once more that it is another file.
	refuses := func(step momentStep, answer, is string, alone momentOrder) bool {
		could := []string{string(wire.CodeInUse), string(wire.CodeChanged), string(wire.CodeExists), string(wire.CodePathNotFound), string(wire.CodeNotFound),
			"the open: " + string(wire.CodeInUse), "the open: " + string(wire.CodeExists), "the open: " + string(wire.CodePathNotFound)}
		if !slices.Contains(could, answer) {
			return false
		}
		if step.name != "rsync" {
			return is == p.run(t, alone, 0).is
		}
		if answer == string(wire.CodeExists) { // it wants the name that a file has
			return false
		}
		half := p // the file can have its new time by then
		for _, step := range []*momentStep{&half.one, &half.other} {
			if step.name == "rsync" {
				*step = momentSteps[slices.IndexFunc(momentSteps, func(s momentStep) bool { return s.name == "utimes b" })]
			}
		}
		return is == p.run(t, alone, 0).is || is == half.run(t, oneThenOther, 0).is || is == half.run(t, otherThenOne, 0).is
	}
	for n := 1; ; n++ {
		end := p.run(t, atMomentOfOne, n)
		if end.count < n {
			break
		}
		isOne := slices.ContainsFunc(orders, func(o momentEnd) bool { return o.one == end.one && o.other == end.other && o.is == end.is })
		if isOne || refuses(p.one, end.one, end.is, otherAlone) || refuses(p.other, end.other, end.is, oneAlone) {
			continue
		}
		t.Errorf("at moment %d they hear %q and %q, and then there is\n%s\nbut one of these can be:", n, end.one, end.other, end.is)
		for _, o := range orders {
			t.Logf("%q and %q\n%s", o.one, o.other, o.is)
		}
	}
}

// run lets both do their steps, or one of them.
func (p momentPair) run(t *testing.T, order momentOrder, n int) (end momentEnd) {
	synctest.Test(t, func(t *testing.T) {
		b := newWriteBench(t)
		b.isExact = true
		for path, text := range map[string]string{"d/a": "sent", "d/b": "b"} {
			if path != "d/a" || p.was != "saved" {
				b.put(path, text).mode = 0o644
			}
		}
		nobody := func() {}
		nine := &momentProgram{b, b.Writable, program(9), nobody, nil}
		if p.was != "sent" {
			b.saves(nine.by, "d/a", "saved")
		}
		if p.was == "open" {
			nine.open = append(nine.open, b.mustOpen(nine.by, "d/a", toChange))
			time.Sleep(changes.Settle)
			b.send()
		}
		one, other := &momentProgram{b, b.Writable, program(1), nobody, nil}, &momentProgram{b, b.volume(""), program(2), nobody, nil}
		does, comes := p.one.begins(one), p.other.begins(other)
		if end.cannotBe = does == nil || comes == nil; end.cannotBe {
			for _, does := range []func() string{does, comes} {
				if does != nil {
					does()
				}
			}
			closesAll(one, other, nine)
			return
		}
		time.Sleep(time.Millisecond)
		first := func() { end.one = does() }
		second := func() { end.other = comes() }
		// inBetween lets somebody do all of his step at the n-th call of what it returns.
		inBetween := func(do func()) func() {
			return func() {
				if end.count++; end.count == n {
					time.Sleep(time.Millisecond)
					do()
					time.Sleep(time.Millisecond)
				}
			}
		}
		switch order {
		case oneAlone:
			first()
		case otherAlone:
			second()
		case oneThenOther:
			first()
			time.Sleep(time.Millisecond)
			second()
		case otherThenOne:
			second()
			time.Sleep(time.Millisecond)
			first()
		case atRestOfOne:
			one.rests = inBetween(second)
			first()
		case atRestOfOther:
			other.rests = inBetween(first)
			second()
		case atMomentOfOne:
			ended := make(chan bool)
			var mu sync.Mutex
			isCounting := true
			b.common.writes.moment = func() {
				time.Sleep(time.Nanosecond) // nothing happens at the same time as something else
				mu.Lock()
				isNow := isCounting && end.count+1 == n
				if isCounting {
					end.count++
				}
				isCounting = isCounting && !isNow
				mu.Unlock()
				if !isNow {
					return
				}
				go func() {
					defer close(ended)
					second()
				}()
				select {
				case <-ended:
				case <-time.After(time.Second / 2): // it waits for something that the first one has
				}
			}
			first()
			mu.Lock()
			isCounting = false
			hasBegun := end.count == n
			mu.Unlock()
			if hasBegun {
				<-ended
			}
		}
		time.Sleep(time.Millisecond)
		end.is = b.afterwards(one, other, nine)
	})
	return end
}

// closesAll ends both programs, and returns what they hear. It is no error to close a file twice.
func closesAll(all ...*momentProgram) (text []string) {
	for _, p := range all {
		for _, f := range p.open {
			text = append(text, "closed: "+answerOf(f.Flush()))
			f.Close()
		}
	}
	return text
}

// noteOfConflict is what the name of a conflict has more than the one before it.
var noteOfConflict = regexp.MustCompile(` \(conflict [^)]*\)`)

// afterwards returns what programs find in both volumes, and what is at the server and in the list when everything was closed and sent.
func (b *writeBench) afterwards(one, other *momentProgram, all ...*momentProgram) string {
	var seen []string
	finds := func(w Writable) (found []string) {
		folders, err := w.List(b.Context(), w.Root())
		if err != nil {
			b.coreBench.Error(err)
		}
		for _, folder := range folders {
			files, err := w.List(b.Context(), folder.Node)
			if err != nil {
				b.coreBench.Error(err)
			}
			for _, n := range files {
				path := join(folder.Name, n.Name)
				if n.Kind == wire.Folder {
					found = append(found, path+"/")
					continue
				}
				f, err := b.opensIn(w, program(8), path, toRead)
				got := ""
				if err == nil {
					got, err = b.all(f)
					f.Close()
				}
				if err != nil || int64(len(got)) != n.Size {
					got += fmt.Sprintf(", %s, and the list says %d bytes", answerOf(err), n.Size)
				}
				found = append(found, path+"="+got)
			}
		}
		slices.Sort(found)
		return found
	}
	if seen = finds(one.w); !slices.Equal(seen, finds(other.w)) {
		b.coreBench.Errorf("one volume has %q, and the other one %q", seen, finds(other.w))
	}
	seen = append(seen, closesAll(append(all, one, other)...)...)
	err := b.db.Read(b.Context(), func(tx *sql.Tx) error {
		waiting, err := changes.Unsent(tx, "")
		for _, c := range waiting {
			folder, _ := split(c.At.Path)
			for _, name := range c.Neighbours { // without them, the queue takes the folder for another one, and sends nothing there
				if !strings.HasPrefix(name, changes.WasTaken) && b.at(join(folder, name)) == "(nothing)" {
					b.coreBench.Errorf("%s waits for %s, which has gone", c.At.Path, name)
				}
			}
		}
		return err
	})
	if err != nil {
		b.coreBench.Error(err)
	}
	time.Sleep(changes.Settle + time.Second)
	for range 3 {
		b.send()
		time.Sleep(changes.Longest)
	}
	var server []string
	b.set(func() {
		for path, f := range b.files {
			if f.kind == wire.File {
				server = append(server, fmt.Sprintf("the server: %s=%s, %o, its own time: %t", path, f.data, f.mode, f.mtime.Equal(momentTime)))
			}
		}
	})
	for path, text := range b.trash {
		server = append(server, "the trash: "+path+"="+text)
	}
	files := b.spool.Files()
	err = b.db.Read(b.Context(), func(tx *sql.Tx) error {
		rows, err := changes.All(tx)
		for _, c := range rows {
			server = append(server, fmt.Sprintf("%s: %s=%s", c.State, c.At.Path, files[c.Whole]))
			delete(files, c.Whole)
		}
		return err
	})
	if err != nil || len(files) > 0 {
		b.coreBench.Errorf("%d files of the spool are left, %v", len(files), err)
	}
	slices.Sort(server)
	return noteOfConflict.ReplaceAllString(strings.Join(append(seen, server...), "\n"), " (conflict)")
}
