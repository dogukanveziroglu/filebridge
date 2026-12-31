package queue

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has cases in which the server is slow, or its answers are lost, and programs do the next step between two requests.

// A program deletes a file, and the server takes long to say that it has made the folder in the trash. Meanwhile another program gives a file beside it
// another name whose new version was just about to be sent. That one leaves no empty folder in the trash, but the folder of the deletion stays.
func TestVolumeDeletesWhileASendingEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v := coreBench(t)
		b.put(there, "e/a", "old")
		b.put(there, "e/b", "other")
		b.files.set(func() {
			b.files.hook = func(_ context.Context, call string) error {
				if call == "after trash "+there+":e" {
					time.Sleep(20 * time.Second)
				}
				return nil
			}
		})
		folder, err := v.Look(t.Context(), v.Root(), "e")
		if err != nil {
			t.Fatal(err)
		}
		f := b.opens(v, "e", "a")
		if _, _, err := f.Write(t.Context(), []byte("new"), 0); err != nil {
			t.Fatal(err)
		}
		f.Close()
		time.Sleep(time.Second)
		ended := make(chan error)
		go func() { ended <- v.Remove(t.Context(), folder, "b", volume.Program{PID: 9, Start: time.Now()}) }()
		time.Sleep(2 * time.Second) // the new version waits for the same folder
		if err := b.renames(v, "e", "d", "a"); err != nil {
			t.Errorf("the rename: %v", err)
		}
		if err := <-ended; err != nil || b.files.count("trash "+there+":e") != 1 {
			t.Errorf("the deletion: %v, and it has asked for its folder %d times", err, b.files.count("trash "+there+":e"))
		}
	})
}

// Whoever saves a file as we do puts the old one away and then gives the new one the name, and in between the server has nothing there. A program meets that
// moment: the file is gone, its folder is there, and then so is the file. That is no error, whoever has saved it and whatever the program does with it. But
// what somebody else has saved, and a program that knows the version before has not seen, stays.
func TestVolumeMeetsAFileBetweenItsTwoNames(t *testing.T) {
	for _, who := range []string{"the queue", "somebody", "somebody, and it has read the one before"} {
		for _, step := range []string{"replaces it", "saves it", "deletes it", "renames it", "sets its time", "reads it"} {
			t.Run(fmt.Sprintf("saved by %s, a program %s", who, step), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) { volumeMeets(t, who == "the queue", strings.HasSuffix(who, "before"), step) })
			})
		}
	}
}

func volumeMeets(t *testing.T, isOurs, hasRead bool, step string) {
	b, v := coreBench(t)
	b.put(there, "e/a", "old")
	b.put(there, "e/beside", "beside")
	folder, err := v.Look(t.Context(), v.Root(), "e")
	if err != nil {
		t.Fatal(err)
	}
	p := volume.Program{PID: 7, Start: time.Now()}
	// open does what the system does: if the file is another one by now, it looks once more.
	open := func(name string, how volume.Access) (f volume.File, err error) {
		for range 2 {
			var n volume.Node
			if n, err = v.Look(t.Context(), folder, name); err == nil {
				f, err = v.OpenFor(t.Context(), n, how, p)
			} else if how.Write && wire.CodeOf(err) == wire.CodePathNotFound {
				f, err = v.Create(t.Context(), folder, name, how, p)
			}
			if err == nil || wire.CodeOf(err) != wire.CodeChanged {
				break
			}
		}
		return f, err
	}
	reads := func(name string) error {
		f, err := open(name, volume.Access{})
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = contentOf(t.Context(), f)
		return err
	}
	saves := func(name, text string) error {
		f, err := open(name, volume.Access{Write: true, Empty: true, Mode: 0o644})
		if err != nil {
			return err
		}
		defer f.Close()
		_, _, err = f.Write(t.Context(), []byte(text), 0)
		return errors.Join(err, f.Flush())
	}
	var isBetween, hasMet atomic.Bool
	hasName := make(chan struct{})
	b.files.set(func() {
		b.files.hook = func(_ context.Context, call string) error {
			switch {
			case call == "after first "+there+":e/a": // the queue has put the old one away
				isBetween.Store(true)
				<-hasName
			case call == "look "+there+":e/a" && isBetween.Load() && !hasMet.Load():
				hasMet.Store(true)
				if !isOurs {
					b.files.set(func() { delete(b.files.servers[there].files, "e/a") })
				}
			case call == "look "+there+":e" && hasMet.Load() && isBetween.CompareAndSwap(true, false):
				if !isOurs {
					b.put(there, "e/a", "of somebody")
				}
				close(hasName)
				time.Sleep(time.Second) // until it has that
			}
			return nil
		}
	})
	if hasRead {
		err = reads("a")
	} else if isOurs { // as an editor that saves twice within some seconds
		err = errors.Join(saves("new", "one"), v.Rename(t.Context(), folder, "new", folder, "a", false, p))
	}
	if err = errors.Join(err, saves("new", "two")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(changes.Settle + changes.Settle/4)
	if isOurs != isBetween.Load() {
		t.Fatal("the queue is not at it")
	}
	isBetween.Store(true)
	time.AfterFunc(20*time.Second, func() {
		if isOurs && !hasMet.Load() && isBetween.CompareAndSwap(true, false) { // the program has asked nobody
			close(hasName)
		}
	})
	want := map[string]string{"e/a": "of somebody", "e/new": "two"}
	if isOurs {
		want["e/a"] = "one"
	}
	switch step {
	case "replaces it":
		if err = v.Rename(t.Context(), folder, "new", folder, "a", false, p); !hasRead {
			want = map[string]string{"e/a": "two"}
		}
	case "saves it":
		if err = saves("a", "three"); hasRead {
			want["e/"+changes.ConflictName("a", time.Now().Add(changes.Settle), 1)] = "three"
		} else {
			want["e/a"] = "three"
		}
	case "deletes it":
		if err = v.Remove(t.Context(), folder, "a", p); !hasRead {
			delete(want, "e/a")
		}
	case "renames it":
		if err = v.Rename(t.Context(), folder, "a", folder, "b", false, p); !hasRead {
			want["e/b"] = want["e/a"]
			delete(want, "e/a")
		}
	case "sets its time":
		var n volume.Node
		if n, err = v.Look(t.Context(), folder, "a"); err == nil {
			err = v.SetTime(t.Context(), n, time.Unix(1_500_000_000, 0), p)
		}
	case "reads it":
		err = reads("a")
	}
	if !isOurs && !hasMet.Load() { // nobody has asked the server for it, so nobody else was there
		want["e/a"], hasRead = "old", false
	}
	if hasRead && step != "saves it" {
		if wire.CodeOf(err) != wire.CodeChanged {
			t.Errorf("the program hears %v", err)
		}
	} else if err != nil {
		t.Errorf("the program hears %v", err)
	}
	time.Sleep(time.Minute)
	is := map[string]string{}
	b.files.set(func() {
		for path, d := range b.files.servers[there].files {
			if !isInTrash(path) && path != "e/beside" {
				is[path] = d.text
			}
		}
	})
	if !maps.Equal(is, want) {
		t.Errorf("the server has %q, want %q", is, want)
	}
	if step == "replaces it" && !hasMet.Load() {
		t.Error("the program has not met that moment")
	}
}

// A folder gets another name, and the program that wants that hears nothing of it in time. Meanwhile another program saves a file in it that somebody
// has open. The old folder has gone, so what it has saved goes along, and does not wait there for ever where nobody sees it.
func TestVolumeSavesDuringALateRenameOfTheFolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v := coreBench(t)
		b.put(there, "e/a", "old")
		open := b.opens(v, "e", "a")
		b.files.set(func() {
			b.files.hook = func(_ context.Context, call string) error {
				if call == "move "+there+":e" {
					time.Sleep(40 * time.Second)
				}
				return nil
			}
		})
		ended := make(chan error)
		go func() {
			ended <- v.Rename(t.Context(), v.Root(), "e", v.Root(), "f", false, volume.Program{PID: 8, Start: time.Now()})
		}()
		time.Sleep(time.Second)
		other, err := v.OpenFor(t.Context(), b.looks(v, "e", "a"), volume.Access{Write: true, Empty: true}, volume.Program{PID: 9, Start: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := other.Write(t.Context(), []byte("newer"), 0); err != nil {
			t.Fatal(err)
		}
		other.Close()
		if err := <-ended; wire.CodeOf(err) != wire.CodeRemoteTimeout {
			t.Errorf("the rename: %v", err)
		}
		time.Sleep(time.Hour)
		if text, err := contentOf(t.Context(), open); err != nil || text != "newer" {
			t.Errorf("the open file has %q, %v", text, err)
		}
		open.Close()
		if n := b.looks(v, "f", "a"); n.Size != 5 {
			t.Errorf("programs see %+v", n)
		}
		b.files.set(func() {
			if d := b.files.servers[there].files["f/a"]; d == nil || d.text != "newer" {
				t.Errorf("the server has %+v", d)
			}
		})
		if n := b.count("SELECT count(*) FROM changes"); n != 0 {
			t.Errorf("%d changes wait", n)
		}
	})
}

// While a program gives a file or its folder another name, the server has nothing at the old place, and its answer takes a moment. Whoever has the file
// open goes along, also if another program comes to the old place just then, and nobody hears that it was deleted while it is there under its new name.
func TestVolumeIsBusyDuringARename(t *testing.T) {
	for _, isFolder := range []bool{false, true} {
		for _, isDeletion := range []bool{false, true} {
			t.Run(fmt.Sprintf("folder=%v deletion=%v", isFolder, isDeletion), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) { volumeIsBusy(t, isFolder, isDeletion) })
			})
		}
	}
}

func volumeIsBusy(t *testing.T, isFolder, isDeletion bool) {
	b, v := coreBench(t)
	b.put(there, "e/a", "old")
	folder, err := v.Look(t.Context(), v.Root(), "e")
	if err != nil {
		t.Fatal(err)
	}
	f, n, step, goal := b.opens(v, "e", "a"), b.looks(v, "e", "a"), "after move "+there+":e/a", "d/a"
	if isFolder {
		step, goal = "after move "+there+":e", "f/a"
	}
	b.files.set(func() {
		b.files.hook = func(_ context.Context, call string) error {
			if call == step {
				time.Sleep(10 * time.Second)
			}
			return nil
		}
	})
	ended := make(chan error)
	go func() {
		if isFolder {
			ended <- v.Rename(t.Context(), v.Root(), "e", v.Root(), "f", false, volume.Program{PID: 8, Start: time.Now()})
		} else {
			ended <- b.renames(v, "e", "d", "a")
		}
	}()
	time.Sleep(time.Second)
	writes := func(text string) {
		t.Helper()
		if _, _, err := f.Write(t.Context(), []byte(text), 0); err != nil {
			t.Error(err)
		}
		if err := f.Flush(); err != nil {
			t.Error(err)
		}
	}
	other, text := volume.Program{PID: 9, Start: time.Now()}, "new"
	if isDeletion {
		text = "one"
		writes(text)
		err = v.Remove(t.Context(), folder, "a", other)
	} else {
		_, err = v.OpenFor(t.Context(), n, volume.Access{Write: true, Append: true}, other)
	}
	if wire.CodeOf(err) != wire.CodeInUse {
		t.Errorf("another program hears %v", err)
	}
	if err := <-ended; err != nil {
		t.Error(err)
	}
	if !isDeletion {
		writes(text)
	}
	f.Close()
	time.Sleep(time.Hour)
	b.files.set(func() {
		for path, d := range b.files.servers[there].files {
			if !isInTrash(path) && (path != goal || d.text != text) {
				t.Errorf("the server has %q at %s, want %q at %s", d.text, path, text, goal)
			}
		}
	})
}

// A program saves a file, as most editors do or by emptying it, and the server is slow when it is asked whether the old one is a link. Meanwhile
// another program saves the file, and that is sent, or it gives it another name or deletes it. The first one comes last, so what it has saved is there
// at the end, and has the right name.
func TestVolumeReplacesWhatHasJustChanged(t *testing.T) {
	for _, isRename := range []bool{true, false} {
		for _, other := range []string{"save", "rename", "deletion"} {
			for _, when := range []string{"", "after "} {
				t.Run(fmt.Sprintf("rename=%v %s %sthe answer", isRename, other, when), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) { volumeReplaces(t, isRename, other, when) })
				})
			}
		}
	}
}

func volumeReplaces(t *testing.T, isRename bool, other, when string) {
	b, v := coreBench(t)
	b.put(there, "e/a", "old") // nothing else is in the folder
	folder, err := v.Look(t.Context(), v.Root(), "e")
	if err != nil {
		t.Fatal(err)
	}
	p := volume.Program{PID: 9, Start: time.Now()}
	saves := func(name string) error {
		var f volume.File
		for {
			n, err := v.Look(t.Context(), folder, name)
			how := volume.Access{Write: true, Empty: true, Mode: 0o644}
			if err == nil {
				f, err = v.OpenFor(t.Context(), n, how, p)
			} else {
				f, err = v.Create(t.Context(), folder, name, how, p)
			}
			if code := wire.CodeOf(err); err == nil {
				break
			} else if code != wire.CodeChanged && code != wire.CodePathNotFound { // then the kernel looks again
				return err
			}
		}
		defer f.Close()
		_, _, err := f.Write(t.Context(), []byte("new"), 0)
		return errors.Join(err, f.Flush())
	}
	if isRename {
		if err := saves("a.new"); err != nil {
			t.Fatal(err)
		}
	}
	var links atomic.Int32
	b.files.set(func() {
		b.files.hook = func(_ context.Context, call string) error {
			if call == when+"is link "+there+":e/a" && links.Add(1) == 1 {
				time.Sleep(5 * time.Second)
			}
			return nil
		}
	})
	ended := make(chan error)
	go func() {
		if isRename {
			ended <- v.Rename(t.Context(), folder, "a.new", folder, "a", false, p)
		} else {
			ended <- saves("a")
		}
	}()
	time.Sleep(time.Millisecond)
	want := map[string]string{"e/a": "new"}
	switch other {
	case "save":
		f := b.opens(v, "e", "a")
		_, _, err = f.Write(t.Context(), []byte("other"), 0)
		f.Close()
	case "rename":
		want["d/a"] = "old"
		err = b.renames(v, "e", "d", "a")
	case "deletion":
		err = v.Remove(t.Context(), folder, "a", volume.Program{PID: 8, Start: time.Now()})
	}
	if err != nil {
		t.Error(err)
	}
	if err := <-ended; err != nil {
		t.Errorf("the save: %v", err)
	}
	time.Sleep(time.Hour)
	is := map[string]string{}
	b.files.set(func() {
		for path, d := range b.files.servers[there].files {
			if !isInTrash(path) {
				is[path] = d.text
			}
		}
	})
	if !maps.Equal(is, want) || links.Load() == 0 {
		t.Errorf("the server has %q, want %q", is, want)
	}
}

// A version has its name at the server, and none of the answers has come through. It is not given up as if it had never been sent, or whoever deletes
// the file would find it there again.
func TestVolumeDeletesWhatWasSentUnheard(t *testing.T) {
	for step, before := range map[string]string{"after commit ": "", "after replace ": "old"} {
		t.Run(step, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b, v := coreBench(t)
				if before != "" {
					b.put(there, "e/a", before)
				}
				var lost atomic.Int32
				b.files.set(func() {
					b.files.hook = func(_ context.Context, call string) error {
						if call == step+there+":e/a" && lost.Add(1) <= 10 {
							return errBadLuck
						}
						return nil
					}
				})
				folder, err := v.Look(t.Context(), v.Root(), "e")
				if err != nil {
					t.Fatal(err)
				}
				p := volume.Program{PID: 7, Start: time.Now()}
				var f volume.File
				if before == "" {
					f, err = v.Create(t.Context(), folder, "a", volume.Access{Mode: 0o644}, p)
				} else {
					f, err = v.OpenFor(t.Context(), b.looks(v, "e", "a"), volume.Access{Write: true, Empty: true}, p)
				}
				if err != nil {
					t.Fatal(err)
				}
				if _, _, err := f.Write(t.Context(), []byte("new"), 0); err != nil {
					t.Fatal(err)
				}
				f.Close()
				time.Sleep(time.Hour)
				if n := b.count("SELECT count(*) FROM changes"); n != 0 || lost.Load() == 0 {
					t.Errorf("%d changes wait after %d answers were lost", n, lost.Load())
				}
				if err := v.Remove(t.Context(), folder, "a", p); err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Hour)
				if n, err := v.Look(t.Context(), folder, "a"); wire.CodeOf(err) != wire.CodePathNotFound {
					t.Errorf("after the deletion, programs see %+v, %v", n, err)
				}
				var texts []string
				b.files.set(func() {
					for path, d := range b.files.servers[there].files {
						if !isInTrash(path) {
							t.Errorf("the server has %q at %s", d.text, path)
						}
						texts = append(texts, d.text)
					}
				})
				if slices.Sort(texts); strings.TrimSpace(strings.Join(texts, " ")) != strings.TrimSpace("new "+before) {
					t.Errorf("the trash has %q", texts)
				}
			})
		})
	}
}

// A program deletes a file while the queue sends one version of it after the other, and its look falls between the two renames with which the second one
// gets its name. The file is there for all programs, so nobody may hear that it does not exist.
func TestVolumeDeletesBetweenTwoVersions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v := coreBench(t)
		b.put(there, "e/a", "old")
		folder, err := v.Look(t.Context(), v.Root(), "e")
		if err != nil {
			t.Fatal(err)
		}
		saves := func(text string) {
			t.Helper()
			f := b.opens(v, "e", "a")
			if _, _, err := f.Write(t.Context(), []byte(text), 0); err != nil {
				t.Fatal(err)
			}
			f.Close()
		}
		saves("one")
		isNamed, versions, links := make(chan bool, 10), atomic.Int32{}, atomic.Int32{}
		b.files.set(func() {
			b.files.hook = func(_ context.Context, call string) error {
				switch call {
				case "first " + there + ":e/a":
					isFirst := versions.Add(1) == 1
					if isNamed <- true; isFirst {
						time.Sleep(16 * time.Second) // by then, it has to ask again whether the folder is a link
					}
				case "after first " + there + ":e/a":
					if versions.Load() == 2 {
						time.Sleep(5 * time.Second)
					}
				case "is link " + there + ":e":
					if links.Add(1) > 1 {
						time.Sleep(time.Second)
					}
				}
				return nil
			}
		})
		<-isNamed
		saves("the second")
		<-isNamed
		if err := v.Remove(t.Context(), folder, "a", volume.Program{PID: 9, Start: time.Now()}); err != nil {
			t.Errorf("the deletion: %v", err)
		}
		if versions.Load() < 2 {
			t.Error("the second version was not on its way")
		}
		time.Sleep(time.Hour)
		if _, err := v.Look(t.Context(), folder, "a"); wire.CodeOf(err) != wire.CodePathNotFound {
			t.Errorf("after the deletion: %v", err)
		}
	})
}

// A program deletes a file that another one has open, and nothing else is in the folder. The server has done it, but three requests in a row have no answer.
// What the other one saves meanwhile is a new file, and does not wait for ever for the old one.
func TestVolumeDeletesAFileWithoutAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v := coreBench(t)
		b.put(there, "e/a", "old")
		folder, err := v.Look(t.Context(), v.Root(), "e")
		if err != nil {
			t.Fatal(err)
		}
		f := b.opens(v, "e", "a")
		if _, _, err := f.Write(t.Context(), []byte("one"), 0); err != nil {
			t.Fatal(err)
		}
		var isMute atomic.Bool
		b.files.set(func() {
			b.files.hook = func(_ context.Context, call string) error {
				if isMute.Store(isMute.Load() || strings.HasPrefix(call, "after move")); isMute.Load() {
					return errBadLuck
				}
				return nil
			}
		})
		if err := v.Remove(t.Context(), folder, "a", volume.Program{PID: 9, Start: time.Now()}); err == nil {
			t.Fatal("the deletion has an answer")
		}
		time.Sleep(time.Minute)
		b.files.set(func() { b.files.hook = nil })
		if err := f.Flush(); err != nil {
			t.Fatal(err)
		}
		f.Close()
		other := b.opens(v, "e", "a")
		if _, _, err := other.Write(t.Context(), []byte(" and two"), 3); err != nil {
			t.Fatal(err)
		}
		other.Close()
		time.Sleep(3 * time.Hour)
		if all := b.atServer("e"); all["a"] != "one and two" || len(all) != 1 {
			t.Errorf("the server has %q, and the changes are %q", all, (&programs{bench: b}).list())
		}
	})
}

// A program renames a folder in which another one has a new file open. The server has done it, but three requests in a row have no answer. As soon as the
// server answers again, the queue finds out, and the file goes along, or it would wait for ever for a folder that is not there.
func TestVolumeRenamesAFolderWithoutAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v := coreBench(t)
		b.put(there, "e/a", "a file from before")
		time.Sleep(time.Hour)
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		p, other := volume.Program{PID: 7, Start: time.Now()}, volume.Program{PID: 8, Start: time.Now()}
		e, err := v.Look(t.Context(), v.Root(), "e")
		must(err)
		f, err := v.Create(t.Context(), e, "new", volume.Access{Write: true, Empty: true, Mode: 0o644}, p)
		must(err)
		_, _, err = f.Write(t.Context(), []byte("all of it"), 0)
		must(err)
		var hasMoved, isMute atomic.Bool
		b.files.set(func() {
			b.files.hook = func(_ context.Context, call string) error {
				if strings.HasPrefix(call, "after move") && !hasMoved.Swap(true) {
					isMute.Store(true)
				}
				if isMute.Load() {
					return errBadLuck
				}
				return nil
			}
		})
		if err := v.Rename(t.Context(), v.Root(), "e", v.Root(), "f", false, other); err == nil {
			t.Fatal("the rename has an answer")
		}
		time.Sleep(time.Minute)
		isMute.Store(false)
		must(f.Flush())
		f.Close()
		time.Sleep(3 * time.Hour)
		list := (&programs{bench: b}).list()
		b.files.set(func() {
			if d := b.files.servers[there].files["f/new"]; d == nil || d.text != "all of it" {
				var paths []string
				for path := range b.files.servers[there].files {
					paths = append(paths, path)
				}
				t.Errorf("the server does not have the file, but %q, and the changes are %q", paths, list)
			}
		})
	})
}

// A rename has happened at the server, and its program has waited no longer for the answer. Meanwhile another one has saved the file anew. That stays under
// the old name, and the version before it has the new one: two files, and two numbers.
func TestVolumeHasTwoFilesAfterALateRename(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v := coreBench(t)
		saves := func(f volume.File, text string) {
			t.Helper()
			if _, _, err := f.Write(t.Context(), []byte(text), 0); err != nil {
				t.Fatal(err)
			}
			if err := f.Flush(); err != nil {
				t.Fatal(err)
			}
			f.Close()
		}
		b.put(there, "e/a", "old")
		saves(b.opens(v, "e", "a"), "one")
		time.Sleep(time.Minute)
		before, files := b.looks(v, "e", "a"), []volume.File{b.opens(v, "e", "a"), b.opens(v, "e", "a")}
		b.files.set(func() {
			b.files.hook = func(_ context.Context, call string) error {
				if call == "after move "+there+":e/a" {
					time.Sleep(time.Minute)
				}
				return nil
			}
		})
		ended := make(chan error)
		go func() { ended <- b.renames(v, "e", "d", "a") }()
		for i, f := range files { // the first one goes on in the file that was fetched before the rename
			time.Sleep(time.Second)
			saves(f, []string{"two", "the third"}[i])
		}
		if err := <-ended; err == nil {
			t.Error("the rename has an answer")
		}
		time.Sleep(time.Hour)
		if old, now := b.looks(v, "e", "a"), b.looks(v, "d", "a"); old.File == now.File || old.File != before.File || old.Size != 9 || now.Size != 3 {
			t.Errorf("at the old place is %+v, and at the new one %+v", old, now)
		} else if is := v.Now(old); is.Size != 9 {
			t.Errorf("a moment later, the file at the old place is %+v", is)
		}
	})
}

// Two versions get the name of a conflict in the same minute, and the server has the first one already. The second one gets another name, and programs find
// the first one under its name all the time.
func TestVolumeHidesNoConflict(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v := coreBench(t)
		folder, err := v.Look(t.Context(), v.Root(), "e")
		if err != nil {
			t.Fatal(err)
		}
		b.files.set(func() {
			b.files.hook = func(_ context.Context, call string) error {
				if strings.HasPrefix(call, "commit "+there+":e/a (") {
					time.Sleep(3 * time.Second)
				}
				return nil
			}
		})
		for i, text := range []string{"one", "number two"} {
			b.files.set(func() {
				b.files.servers[there].files["e/a"] = &data{text: strings.Repeat("x", 20+i), mtime: time.Now()}
			})
			time.Sleep(10 * time.Second)
			f, err := v.OpenFor(t.Context(), b.looks(v, "e", "a"), volume.Access{Write: true, Empty: true}, volume.Program{PID: 7 + i, Start: time.Now()})
			if err != nil {
				t.Fatal(err)
			}
			b.files.set(func() {
				b.files.servers[there].files["e/a"] = &data{text: strings.Repeat("y", 30+i), mtime: time.Now()}
			})
			if _, _, err := f.Write(t.Context(), []byte(text), 0); err != nil {
				t.Fatal(err)
			}
			f.Close()
			for range 100 {
				time.Sleep(100 * time.Millisecond)
				all, err := v.List(t.Context(), folder)
				if err != nil {
					t.Fatal(err)
				}
				if i == 1 && !slices.ContainsFunc(all, func(one volume.Named) bool { return one.Size == 3 }) {
					t.Fatalf("programs do not see the first one: %+v", all)
				}
			}
		}
		if all := b.atServer("e"); len(all) != 3 {
			t.Errorf("the server has %q", all)
		}
	})
}

// A program has a file open and has nothing to send. Another one wants to put its own file there, and that is just getting its name at the server, for so
// long that the rename is refused. So the first one has still its place, and what it writes afterwards is the file.
func TestVolumeKeepsItsPlaceAfterARefusedRename(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v := coreBench(t)
		b.put(there, "e/a", "old")
		b.put(there, "e/keep", "beside")
		folder, err := v.Look(t.Context(), v.Root(), "e")
		if err != nil {
			t.Fatal(err)
		}
		writes := func(f volume.File) {
			t.Helper()
			if _, _, err := f.Write(t.Context(), []byte("new"), 0); err != nil {
				t.Fatal(err)
			}
			if err := f.Flush(); err != nil {
				t.Fatal(err)
			}
			f.Close()
		}
		b.files.set(func() {
			b.files.hook = func(_ context.Context, call string) error {
				if call == "commit "+there+":e/a.new" {
					time.Sleep(time.Minute)
				}
				return nil
			}
		})
		open, p := b.opens(v, "e", "a"), volume.Program{PID: 9, Start: time.Now()}
		f, err := v.Create(t.Context(), folder, "a.new", volume.Access{Mode: 0o644}, p)
		if err != nil {
			t.Fatal(err)
		}
		writes(f)
		time.Sleep(5 * time.Second)
		if err := v.Rename(t.Context(), folder, "a.new", folder, "a", false, p); wire.CodeOf(err) != wire.CodeInUse {
			t.Fatalf("the rename: %v", err)
		}
		writes(open)
		time.Sleep(time.Hour)
		if all := b.atServer("e"); all["a"] != "new" || len(all) != 3 {
			t.Errorf("the server has %q", all)
		}
	})
}

// A program deletes a file, and the trash has the name of an earlier version. While the queue looks for another name there, somebody else saves
// the file. The program has never seen that version, so it must not go.
func TestVolumeDeletesOnlyWhatItsProgramHasSeen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v := coreBench(t)
		p := volume.Program{PID: 7, Start: time.Now()}
		folder, err := v.Look(t.Context(), v.Root(), "e")
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		for i, text := range []string{"first", "second"} {
			b.files.set(func() {
				b.files.servers[there].files["e/a"] = &data{text: text, mtime: time.Now()}
				if i == 1 {
					b.files.hook = func(_ context.Context, call string) error {
						if strings.HasPrefix(call, "list "+there+":e/") {
							b.files.set(func() { b.files.servers[there].files["e/a"] = &data{text: "of somebody else", mtime: time.Now()} })
						}
						return nil
					}
				}
			})
			time.Sleep(time.Minute)
			f, err := v.OpenFor(t.Context(), b.looks(v, "e", "a"), volume.Access{}, p)
			if err != nil {
				t.Fatal(err)
			}
			f.Close()
			err = v.Remove(t.Context(), folder, "a", p)
			if i == 1 && wire.CodeOf(err) != wire.CodeChanged {
				t.Errorf("the program hears %v", err)
			}
		}
		if all := b.atServer("e"); all["a"] != "of somebody else" {
			t.Errorf("the server has %q", all)
		}
	})
}
