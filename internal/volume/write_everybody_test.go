package volume

import (
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Where the system does not say which program asks, what one of them has read, all have read. So what somebody else has saved since is not replaced, whoever
// saves over it.
func TestWriteByEverybody(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		all := Everybody(time.Now().Add(-time.Hour))
		for _, name := range []string{"read", "read again", "never read"} {
			b.put(name, "one").mtime = new(time.Now().Add(-3 * time.Hour))
		}
		b.is("the first", b.readsAs(all, "read"), "one")
		b.is("the second", b.readsAs(all, "read again"), "one")
		for _, name := range []string{"read", "read again", "never read"} {
			b.put(name, "theirs").mtime = new(time.Now().Add(-2 * time.Hour))
		}
		time.Sleep(time.Minute)
		b.is("the new one", b.readsAs(all, "read again"), "theirs")
		for _, name := range []string{"read", "read again", "never read"} {
			b.saves(all, name, "mine")
		}
		time.Sleep(changes.Settle)
		sent := b.send()
		if !strings.Contains(strings.Join(sent, "\n"), "read (conflict ") || len(sent) != 3 {
			t.Errorf("sent are %q", sent)
		}
		b.is("what somebody else has saved since", b.at("read"), "theirs")
		b.is("what was read again", b.at("read again"), "mine")
		b.is("what nobody has read", b.at("never read"), "mine")
	})
}

// After a crash nobody knows what programs have read. For all of them together that cannot count for every file, or each one that somebody saves anew would be a
// conflict. An old file is the one that they have read.
func TestWriteByEverybodyAfterACrash(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		all := Everybody(time.Now().Add(-100 * time.Hour))
		b.put("old", "one").mtime = new(time.Now().Add(-90 * time.Hour))
		b.put("new", "theirs").mtime = new(time.Now().Add(-time.Hour))
		if err := b.common.writes.hasNotSeen(wire.Location{Connection: "c_1"}); err != nil {
			t.Fatal(err)
		}
		b.saves(all, "old", "mine")
		b.saves(all, "new", "mine")
		time.Sleep(changes.Settle)
		b.send()
		b.is("an old file", b.at("old"), "mine")
		b.is("one that was changed not long ago", b.at("new"), "theirs")
	})
}

// People give two files each other's names in the window, or do something in a folder. A program that then gives one of them another name means what is there.
// What one saves over the other is a conflict, because nobody knows whether it has read it since.
func TestWriteByEverybodyAfterAStepOfPeople(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		all := Everybody(time.Now().Add(-time.Hour))
		files := []string{"d/a", "d/b", "e/a", "e/b"}
		for _, name := range files {
			b.put(name, name).mtime = new(time.Now().Add(-2 * time.Hour))
		}
		for _, name := range files {
			b.is(name, b.readsAs(all, name), name)
			b.saves(all, name, name)
		}
		time.Sleep(changes.Settle)
		b.send()
		for _, folder := range []string{"d/", "e/"} {
			b.set(func() { b.files[folder+"a"], b.files[folder+"b"] = b.files[folder+"b"], b.files[folder+"a"] })
		}
		time.Sleep(time.Second)
		b.told(b.byPeople("d/a", "d/b", "e"))
		time.Sleep(time.Minute)
		b.renames(all, "d/a", "d/c", "")
		b.renames(all, "e/a", "e/c", "")
		b.saves(all, "d/b", "mine")
		b.is("e/b", b.readsAs(all, "e/b"), "e/a")
		b.saves(all, "e/b", "mine")
		time.Sleep(changes.Settle)
		b.send()
		for name, want := range map[string]string{"d/c": "d/b", "d/b": "d/a", "e/c": "e/b", "e/b": "mine"} {
			b.is(name, b.at(name), want)
		}
	})
}

// However many files they have opened, nothing of that counts for all other files.
func TestWritePairsOfEverybody(t *testing.T) {
	t.Parallel()
	p, all := newPairs(), Everybody(time.Unix(1000, 0))
	p.runs = func(int) bool { return false }
	at := func(i int) wire.Location { return wire.Location{Connection: "c_1", Path: fmt.Sprint(i)} }
	for i := range mostPairs + mostDropped + 2 {
		p.sees(all, at(i), pair{})
	}
	if p.canHaveLost(all, at(-1), nil) || p.of(all, at(mostPairs+mostDropped+1)) == nil || len(p.dropped) > mostDropped {
		t.Errorf("%d are known, and of %d is only known that they were there", p.recent.Len(), len(p.dropped))
	}
	again := newPairs()
	again.loads(p.all(), nil)
	if again.of(Everybody(time.Unix(1005, 0)), at(mostPairs+mostDropped+1)) == nil || again.of(Everybody(time.Unix(9000, 0)), at(mostPairs+mostDropped+1)) != nil {
		t.Error("the next engine takes them for others, or those since the next start of the computer for the same ones")
	}
}

// A front can hear only after Create with which rights a program has made a file, and asks for some names all the time.
func TestWriteRightsAfterCreate(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		root := b.folder("")
		for name, mode := range map[string]fs.FileMode{"open": 0o644, "private": 0o600} {
			if _, isHere := b.Writable.Here(root, name); isHere {
				t.Errorf("%s is there", name)
			}
			f, err := b.Writable.Create(b.Context(), root, name, Access{Write: true, IsNew: true, Mode: 0o600}, program(1))
			if err != nil {
				t.Fatal(err)
			}
			b.writes(f, "text", 0)
			if err := f.Made(mode); err != nil {
				t.Error(err)
			}
			if n, isHere := b.Writable.Here(root, name); !isHere || n.Size != 4 || n.Mode != mode {
				t.Errorf("%s is %+v, %v", name, n, isHere)
			}
			f.Close()
		}
		time.Sleep(changes.Settle)
		b.send()
		b.is("who may read the private one", b.files["private"].mode, fs.FileMode(0o600))
		if mode := b.files["open"].mode; mode&0o044 != 0o044 {
			t.Errorf("the open one has the mode %o", mode)
		}
		time.Sleep(time.Minute)
		if n, isHere := b.Writable.Here(root, "open"); isHere {
			t.Errorf("what was sent is still only here: %+v", n)
		}
	})
}
