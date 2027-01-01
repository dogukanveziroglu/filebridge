package copies

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// step is one of ours, which state.db has counted and the store has heard of.
func (b *bench) step(s Step) {
	b.Helper()
	b.generation++
	s.Generation = b.generation
	if err := b.Follow("c_nas", b.generation, []Step{s}); err != nil {
		b.Fatal(err)
	}
}

func came(entries ...wire.Entry) map[string]wire.Entry {
	all := map[string]wire.Entry{}
	for _, e := range entries {
		all[e.Path] = e
	}
	return all
}

// As long as the store has not followed, nobody gets anything that a step can have changed, and an answer that was on its way during a step is not taken for
// one from after it.
func TestGenerations(t *testing.T) {
	b := newBench(t)
	old := list(file("docs/a", "a"), file("docs/b", "b"))
	b.saw("docs", "", old)
	b.saw("other", "", list(file("other/x", "x")))
	b.caught("docs/a", "a")
	b.caught("other/x", "x")
	before := time.Now()
	b.generation = 2 // a step has ended, and nobody has told the store yet
	b.wantNoList("before it has heard of the step", "docs", "")
	b.wantNoCopy("before it has heard of the step", "docs/a")
	if _, err := b.Open(1, 2); !errors.Is(err, ErrGone) {
		t.Errorf("opened: %v", err)
	}
	b.saw("new", "", list(file("new/y", "y"))) // which was asked after it
	b.wantList("of what was asked after the step", "new", "", list(file("new/y", "y")))
	if err := b.Follow("c_nas", 2, []Step{{Generation: 2, Gone: []string{"docs/b"}}}); err != nil {
		t.Fatal(err)
	}
	b.wantList("after the step", "docs", "", list(file("docs/a", "a")))
	b.wantList("after the step", "new", "", list(file("new/y", "y")))
	b.wantCopy("after the step", "docs/a", "a")
	b.generation = 1
	b.wantNoList("for somebody who has missed the step", "docs", "")
	for folder, want := range map[string]wire.Listing{"docs": list(file("docs/a", "a")), "other": list(file("other/z", "z"))} {
		if err := b.Saw(nas(folder), "", map[string]wire.Listing{"docs": old, "other": want}[folder], before, 1); err != nil {
			t.Error(err)
		}
		b.generation = 2
		b.wantList("after a late answer", folder, "", want)
		b.generation = 1
	}
	b.again()
	b.generation = 2
	b.wantList("after a restart", "docs", "", list(file("docs/a", "a")))
	if err := b.Saw(nas("other"), "", list(), time.Now(), 1); err != nil { // now nobody knows what the steps were
		t.Error(err)
	}
	b.wantList("after an answer from before unknown steps", "other", "", list(file("other/z", "z")))
	// The same news twice, and one from long ago.
	for range 2 {
		if err := b.Follow("c_nas", 2, []Step{{Generation: 2, Gone: []string{"docs/a"}}, {Generation: 1, Gone: []string{"other"}}}); err != nil {
			t.Error(err)
		}
	}
	b.wantList("after the news once more", "docs", "", list(file("docs/a", "a")))
	if g, isKnown, err := b.Generation("c_nas"); g != 2 || !isKnown || err != nil {
		t.Errorf("the generation is %d: %v", g, err)
	}
	if _, isKnown, err := b.Generation("c_new"); isKnown || err != nil {
		t.Errorf("a connection of which nothing is here: %v", err)
	}
}

// If steps are missing, or if state.db is older than the store, nothing of before is given out, and no copy before a list has shown its version again.
func TestGaps(t *testing.T) {
	for name, after := range map[string]struct {
		generation int64
		steps      []Step
	}{
		"a gap at first":          {5, []Step{{Generation: 4}, {Generation: 5}}},
		"a gap in between":        {5, []Step{{Generation: 3}, {Generation: 5}}},
		"a gap at last":           {5, []Step{{Generation: 3}, {Generation: 4}}},
		"no steps":                {5, nil},
		"an older state.db":       {1, nil},
		"an older one with steps": {1, []Step{{Generation: 1}, {Generation: 2}}},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			b.generation = 2
			docs := list(file("docs/a", "a"), file("docs/b", "b"))
			b.saw("docs", "", docs)
			b.caught("docs/a", "a")
			b.caught("docs/b", "b")
			b.generation = after.generation
			if after.generation > 2 {
				b.saw("new", "", list(file("new/y", "y")))
			}
			if err := b.Follow("c_nas", after.generation, after.steps); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				b.wantNoList("after that", "docs", "")
				b.wantNoCopy("after that", "docs/a")
				if after.generation > 2 {
					b.wantList("after that", "new", "", list(file("new/y", "y")))
				}
				b.again()
			}
			b.saw("docs", "", list(file("docs/a", "a"), file("docs/b", "other")))
			if c := b.wantCopy("after a list", "docs/a", "a"); c.IsFirm {
				t.Error("it is firm, although a step can have put another file there")
			}
			b.wantNoCopy("after a list with another version", "docs/b")
			b.wantSum()
		})
	}
}

// What our own steps change is in the lists at once, or the file that somebody has saved last would be missing after a restart without a network.
func TestSteps(t *testing.T) {
	type state struct {
		lists  map[string]string // the names in each folder that is known
		copies map[string]string
	}
	lists := map[string]string{"": "[docs pics]", "docs": "[a b sub]", "docs/sub": "[deep]", "docs/sub/deep": "[x]", "docs-2": "[z]", "pics": "[p]"}
	copies := map[string]string{"docs/a": "a", "docs/b": "b", "docs/sub/deep/x": "x", "docs-2/z": "z", "pics/p": "p"}
	change := func(from, to map[string]string) map[string]string {
		all := map[string]string{}
		for k, v := range from {
			all[k] = v
		}
		for k, v := range to {
			if all[k] = v; v == "" {
				delete(all, k)
			}
		}
		return all
	}
	for _, test := range []struct {
		name   string
		step   Step
		lists  map[string]string // what is other than before; "" is gone
		copies map[string]string
		firm   map[string]bool
	}{
		{name: "a file was saved", step: Step{Came: came(file("docs/new", "new"))}, lists: map[string]string{"docs": "[a b sub new]"}},
		{name: "a file was saved over another one", step: Step{Came: came(file("docs/a", "longer"))}, copies: map[string]string{"docs/a": ""}},
		{name: "a file was saved with the same size and time", step: Step{Came: came(file("docs/a", "a"))}, copies: map[string]string{"docs/a": ""}},
		{name: "a file has another time", step: Step{Came: came(named(file("docs/c", "b"), "docs/a")), Same: []string{"docs/a"}}, firm: map[string]bool{"docs/a": false}},
		{name: "a file has other rights", step: Step{Came: came(file("docs/a", "a")), Same: []string{"docs/a"}}, firm: map[string]bool{"docs/a": true}},
		{name: "a file has another time, and is another one", step: Step{Came: came(file("docs/a", "longer")), Same: []string{"docs/a"}}, copies: map[string]string{"docs/a": ""}},
		{name: "a folder is where a file was", step: Step{Came: came(folderEntry("docs/a"))}, copies: map[string]string{"docs/a": ""}},
		{name: "a file was deleted", step: Step{Gone: []string{"docs/a"}}, lists: map[string]string{"docs": "[b sub]"}, copies: map[string]string{"docs/a": ""}},
		{name: "a folder was deleted", step: Step{Gone: []string{"docs/sub"}}, lists: map[string]string{"docs": "[a b]", "docs/sub": "", "docs/sub/deep": ""}, copies: map[string]string{"docs/sub/deep/x": ""}},
		{name: "a folder was made", step: Step{Came: came(folderEntry("docs/new"))}, lists: map[string]string{"docs": "[a b sub new]"}},
		{name: "a folder has come back", step: Step{Came: came(folderEntry("docs/sub"))}, lists: map[string]string{"docs/sub": "", "docs/sub/deep": ""}, copies: map[string]string{"docs/sub/deep/x": ""}},
		{name: "a file has another name", step: Step{Moved: []Move{{"docs/a", "docs/c"}}, Came: came(file("docs/c", "a"))},
			lists: map[string]string{"docs": "[b sub c]"}, copies: map[string]string{"docs/a": "", "docs/c": "a"}, firm: map[string]bool{"docs/c": true}},
		{name: "a file has another name and another time", step: Step{Moved: []Move{{"docs/a", "docs/c"}}, Came: came(named(file("docs/c", "b"), "docs/c"))},
			lists: map[string]string{"docs": "[b sub c]"}, copies: map[string]string{"docs/a": "", "docs/c": "a"}, firm: map[string]bool{"docs/c": false}},
		{name: "a file has the name of another one", step: Step{Moved: []Move{{"docs/a", "pics/p"}}, Came: came(file("pics/p", "a"))},
			lists: map[string]string{"docs": "[b sub]"}, copies: map[string]string{"docs/a": "", "pics/p": "a"}},
		{name: "a file has another name, and nobody has looked", step: Step{Moved: []Move{{"docs/a", "pics/q"}}},
			lists: map[string]string{"docs": "[b sub]", "pics": ""}, copies: map[string]string{"docs/a": "", "pics/q": "a"}},
		{name: "a folder has another name", step: Step{Moved: []Move{{"docs", "texts/old"}}, Came: came(folderEntry("texts/old"))},
			lists:  map[string]string{"": "[pics]", "docs": "", "docs/sub": "", "docs/sub/deep": "", "texts/old": "[a b sub]", "texts/old/sub": "[deep]", "texts/old/sub/deep": "[x]"},
			copies: map[string]string{"docs/a": "", "docs/b": "", "docs/sub/deep/x": "", "texts/old/a": "a", "texts/old/b": "b", "texts/old/sub/deep/x": "x"}, firm: map[string]bool{"texts/old/a": true}},
		{name: "a person has changed a file", step: Step{Touched: []string{"docs/a"}}, lists: map[string]string{"docs": ""}, firm: map[string]bool{"docs/a": false, "docs/b": true}},
		{name: "a person has changed a folder", step: Step{Touched: []string{"docs/sub"}}, lists: map[string]string{"docs": "", "docs/sub": "", "docs/sub/deep": ""}, firm: map[string]bool{"docs/sub/deep/x": false, "docs/b": true}},
		{name: "a person has put a file somewhere", step: Step{Touched: []string{"docs/new"}, Came: came(file("docs/new", "new"))}, lists: map[string]string{"docs": "[a b sub new]"}},
		{name: "something has happened elsewhere", step: Step{Gone: []string{"doc", "docs/su", "docs/sub/deep/y"}, Came: came(file("films/f", "f"))}},
		{name: "nothing", step: Step{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			b := newBench(t)
			b.saw("", "", list(folderEntry("docs"), folderEntry("pics")))
			b.saw("docs", "", list(file("docs/a", "a"), file("docs/b", "b"), folderEntry("docs/sub")))
			b.saw("docs/sub", "", list(folderEntry("docs/sub/deep")))
			b.saw("docs/sub/deep", "", list(file("docs/sub/deep/x", "x")))
			b.saw("docs-2", "", list(file("docs-2/z", "z")))
			b.saw("pics", "", list(file("pics/p", "p")))
			for path, content := range copies {
				b.caught(path, content)
			}
			b.step(test.step)
			want := state{change(lists, test.lists), change(copies, test.copies)}
			for range 2 {
				for _, folder := range []string{"", "docs", "docs/sub", "docs/sub/deep", "docs-2", "pics", "texts", "texts/old", "texts/old/sub", "texts/old/sub/deep", "films"} {
					l, _, ok := b.List(nas(folder), "", b.generation)
					if got := namesOf(l); ok != (want.lists[folder] != "") || ok && got != want.lists[folder] {
						t.Errorf("%q has %s (%t), want %s", folder, got, ok, want.lists[folder])
					}
					for _, e := range l.Entries {
						if e.Path != join(folder, e.Name) || !l.Complete {
							t.Errorf("%q has %+v", folder, e)
						}
					}
				}
				for _, path := range []string{"docs/a", "docs/b", "docs/c", "docs/new", "docs/sub/deep/x", "docs-2/z", "pics/p", "pics/q", "texts/old/a", "texts/old/b", "texts/old/sub/deep/x"} {
					content, isHere := want.copies[path]
					if !isHere {
						b.wantNoCopy("after that", path)
						continue
					}
					c := b.wantCopy("after that", path, content)
					if isFirm, isSaid := test.firm[path]; isSaid && c.IsFirm != isFirm {
						t.Errorf("%q is firm: %t", path, c.IsFirm)
					}
					if _, name := split(path); c.Listed.Name != name || c.Now.Path != path {
						t.Errorf("%q is %+v and %+v", path, c.Listed, c.Now)
					}
				}
				b.wantSum()
				b.again()
			}
		})
	}
}

func named(e wire.Entry, path string) wire.Entry {
	_, e.Name = split(path)
	e.Path = path
	return e
}

// A folder that nobody may list still answers for single names, also after our own steps. And what nobody has ever asked is not known because of them.
func TestStepsWithoutAList(t *testing.T) {
	b := newBench(t)
	b.saw("home", "ada", wire.Listing{Entries: []wire.Entry{folderEntry("home/ada")}})
	b.saw("home", "bob", wire.Listing{})
	b.step(Step{Gone: []string{"home/ada"}, Came: came(folderEntry("home/bob"), folderEntry("home/eve"))})
	b.wantList("after the step", "home", "ada", wire.Listing{})
	b.wantList("after the step", "home", "bob", wire.Listing{Entries: []wire.Entry{folderEntry("home/bob")}})
	b.wantNoList("after the step", "home", "eve")
	b.wantNoList("after the step", "home", "")
	// An answer that was asked for after the step knows more, also if the store hears of the step later.
	b.generation++
	b.saw("docs", "", list(file("docs/b", "b"), file("docs/c", "c")))
	if err := b.Follow("c_nas", b.generation, []Step{{Generation: b.generation, Came: came(file("docs/a", "a")), Gone: []string{"docs/b"}}}); err != nil {
		t.Fatal(err)
	}
	b.wantList("after a step from before it", "docs", "", list(file("docs/b", "b"), file("docs/c", "c")))
	// And if somebody asks right after a step, that counts before what the step has said.
	b.step(Step{Came: came(file("docs/a", "a"))})
	b.wantList("after the next step", "docs", "", list(file("docs/b", "b"), file("docs/c", "c"), file("docs/a", "a")))
	b.saw("docs", "", list(file("docs/a", "by others")))
	b.wantList("after the next list", "docs", "", list(file("docs/a", "by others")))
}

// A late answer about a folder in which nothing of ours has happened meanwhile is as good as any, or the list of a busy connection would never be stored.
func TestLateAnswerBesideOtherSteps(t *testing.T) {
	b := newBench(t)
	b.saw("docs", "", list())
	began, generation := time.Now(), b.generation
	for i := range 2 * mostSteps {
		b.step(Step{Came: came(file(fmt.Sprintf("busy/%d", i), "x"))})
		if i == 10 || i == mostSteps+50 {
			if err := b.Saw(nas("docs"), "", list(file("docs/a", fmt.Sprint(i))), began, generation); err != nil {
				t.Fatal(err)
			}
		}
	}
	b.wantList("after that", "docs", "", list(file("docs/a", "10"))) // the second one is from before more steps than anybody remembers
	if n := len(b.steps["c_nas"]); n != mostSteps {
		t.Errorf("%d steps are in memory", n)
	}
	// The same for a file that somebody reads meanwhile.
	e, now := file("docs/a", "text"), time.Now()
	c := b.Catch(Caught{At: nas("docs/a"), Listed: e, First: Sight{e, now, now}, Now: e, From: now, Generation: b.generation})
	d := b.Catch(Caught{At: nas("docs/b"), Listed: file("docs/b", "text"), First: Sight{e, now, now}, Now: e, From: now, Generation: b.generation})
	b.step(Step{Came: came(file("docs/b", "text"))})
	for _, c := range []*Catch{c, d} {
		c.Add(0, []byte("text"))
		c.Whole(time.Now(), Sight{e, time.Now(), time.Now()})
		<-c.Over()
	}
	b.wantCopy("after a step beside it", "docs/a", "text")
	b.wantNoCopy("after a step at its place", "docs/b")
}

// A refusal is no outage: what was stored is not given out any more, and neither is what comes late from before it.
func TestForget(t *testing.T) {
	b := newBench(t)
	fill := func() {
		b.saw("", "", list(folderEntry("docs"), folderEntry("pics")))
		b.saw("docs", "", list(file("docs/a", "a")))
		b.saw("docs/sub", "", list(file("docs/sub/x", "x")))
		b.saw("pics", "", list(file("pics/p", "p")))
		b.caught("docs/a", "a")
		b.caught("docs/sub/x", "x")
		b.caught("pics/p", "p")
	}
	fill()
	before := time.Now()
	if err := b.Forget(nas("docs")); err != nil {
		t.Fatal(err)
	}
	if err := b.Saw(nas("docs"), "", list(file("docs/a", "a")), before, b.generation); err != nil {
		t.Error(err)
	}
	for range 2 {
		b.wantNoList("after the refusal", "docs", "")
		b.wantNoList("after the refusal", "docs/sub", "")
		b.wantNoCopy("after the refusal", "docs/a")
		b.wantNoCopy("after the refusal", "docs/sub/x")
		b.wantList("after the refusal", "pics", "", list(file("pics/p", "p")))
		b.wantCopy("after the refusal", "pics/p", "p")
		b.again()
	}
	b.saw("docs", "", list(file("docs/a", "a")))
	if c := b.wantCopy("when it is open again", "docs/a", "a"); !c.IsFirm {
		t.Error("it is not firm any more")
	}
	b.wantNoCopy("when only the folder above it has shown itself", "docs/sub/x")
	// The connection leads to another place by now, with the same files.
	fill()
	if err := b.Forget(nas("")); err != nil {
		t.Fatal(err)
	}
	b.wantNoList("at the new place", "", "")
	b.wantNoCopy("at the new place", "pics/p")
	b.saw("pics", "", list(file("pics/p", "other")))
	b.wantNoCopy("at a new place with another version", "pics/p")
	// Nobody may list a folder, and what is below it is open.
	fill()
	if err := b.ForgetList(nas("docs")); err != nil {
		t.Fatal(err)
	}
	b.wantNoList("without the right to list it", "docs", "")
	b.wantList("without the right to list the folder above", "docs/sub", "", list(file("docs/sub/x", "x")))
	b.wantSum()
	if err := b.Erase(nas("")); err != nil {
		t.Fatal(err)
	}
	if all, err := b.Connections(); err != nil || len(all) > 0 || len(b.files()) > 0 || b.sum != 0 {
		t.Errorf("after the connection was deleted, %v, %v and %d bytes are left: %v", all, b.files(), b.sum, err)
	}
}

// A list that could not be stored makes the one before it worthless: a program has seen the new one.
func TestListThatCannotBeStored(t *testing.T) {
	b := newBench(t)
	b.saw("docs", "", list(file("docs/a", "a")))
	b.saw("docs", "b", wire.Listing{})
	b.saw("home", "ada", wire.Listing{Entries: []wire.Entry{folderEntry("home/ada")}})
	failure := errors.New("the disk has an error")
	fails := func(err error) { b.beforeChanges(func() error { return err }) }
	fails(failure)
	before := time.Now()
	for _, only := range []string{"", "b"} {
		if err := b.Saw(nas("docs"), only, list(), time.Now(), 1); !errors.Is(err, failure) {
			t.Errorf("stored: %v", err)
		}
	}
	if err := b.Saw(nas("home"), "ada", wire.Listing{}, time.Now(), 1); !errors.Is(err, failure) {
		t.Errorf("stored: %v", err)
	}
	fails(nil)
	b.wantNoList("after that", "docs", "")
	b.wantNoList("after that", "home", "ada")
	if err := b.Saw(nas("docs"), "", list(file("docs/a", "a")), before, 1); err != nil { // from before the one that is lost
		t.Error(err)
	}
	b.wantNoList("after an older one", "docs", "")
	now, generation := time.Now(), b.generation
	b.step(Step{Gone: []string{"docs/x"}})
	if err := b.Saw(nas("docs"), "", list(file("docs/x", "x")), now, generation); err != nil { // from before the step, so it is not stored
		t.Error(err)
	}
	b.wantNoList("after one that has missed a step", "docs", "")
	b.saw("docs", "", list(file("docs/c", "c")))
	b.wantList("after the next one", "docs", "", list(file("docs/c", "c")))
	if len(b.unsure) != 1 {
		t.Errorf("%v are not sure", b.unsure)
	}
}

// Also if the disk does not take it, a refusal holds for as long as the store is open.
func TestRefusalThatCannotBeStored(t *testing.T) {
	b := newBench(t)
	b.saw("", "", list(folderEntry("docs"), folderEntry("pics")))
	b.saw("docs", "", list(file("docs/a", "a")))
	b.saw("pics", "", list(file("pics/p", "p")))
	b.caught("docs/a", "a")
	b.caught("pics/p", "p")
	failure := errors.New("the disk has an error")
	fails := func(err error) { b.beforeChanges(func() error { return err }) }
	wantNothing := func(when string) {
		t.Helper()
		b.wantNoList(when, "docs", "")
		b.wantNoCopy(when, "docs/a")
		if _, err := b.Open(1, b.generation); !errors.Is(err, ErrGone) {
			t.Errorf("%s it was opened: %v", when, err)
		}
		b.wantList(when, "pics", "", list(file("pics/p", "p")))
		b.wantCopy(when, "pics/p", "p")
	}
	fails(failure)
	if err := b.Forget(nas("docs")); !errors.Is(err, failure) {
		t.Errorf("forgotten: %v", err)
	}
	if err := b.Keep([]wire.Location{nas("docs")}); !errors.Is(err, failure) || b.keeps(nas("docs/a")) {
		t.Errorf("kept: %v", err)
	}
	wantNothing("after the refusal")
	fails(nil)
	wantNothing("when the disk works again")
	if err := b.Forget(nas("docs")); err != nil {
		t.Error(err)
	}
	wantNothing("after the next refusal")
	b.saw("docs", "", list(file("docs/a", "a")))
	b.wantList("when it is open again", "docs", "", list(file("docs/a", "a")))
	b.again()
	b.wantCopy("when it is open again", "docs/a", "a")
}
