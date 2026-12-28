package queue

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"io/fs"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/spool"
	"github.com/dogukanveziroglu/filebridge/internal/testspool"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has the core of a volume over the real queue. The tests of the core alone have a queue that only says what the real one does, and
// where the two differ, they find nothing.

// shownFiles are the servers of the fake for the core of a volume.
type shownFiles struct{ *fakeFiles }

func (f shownFiles) Space(context.Context, wire.Location) (wire.Space, error) {
	return wire.Space{}, nil
}
func (f shownFiles) Room(at wire.Location) volume.Room {
	return volume.Room{Connection: at.Connection, Streams: 4, Lists: 4}
}
func (f shownFiles) text(at wire.Location) (string, wire.Entry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v := f.servers[at.Connection]
	if v.files[at.Path] == nil {
		return "", wire.Entry{}, v.missing(at.Path)
	}
	e, _ := v.entry(at.Path)
	return v.files[at.Path].text, e, nil
}
func (f shownFiles) Whole(_ context.Context, at wire.Location, _ int64) ([]byte, wire.Entry, error) {
	text, e, err := f.text(at)
	return []byte(text), e, err
}
func (f shownFiles) Open(_ context.Context, at wire.Location, seen wire.Entry, from int64) (volume.Stream, wire.Entry, error) {
	text, e, err := f.text(at)
	if err == nil && ((e.Size == nil) != (seen.Size == nil) || e.Size != nil && *e.Size != *seen.Size || seen.MTime != nil && !seen.MTime.Equal(*e.MTime)) {
		err = wire.Errorf(wire.CodeChanged, "it has changed")
	}
	if err != nil {
		return nil, e, err
	}
	rests := make(chan struct{})
	close(rests)
	return shownStream{bytes.NewReader([]byte(text[from:])), rests}, e, nil
}

type shownStream struct {
	*bytes.Reader
	rests chan struct{}
}

func (shownStream) Rest()                    {}
func (s shownStream) Rests() <-chan struct{} { return s.rests }
func (shownStream) Close() error             { return nil }

// sharedSpool is a spool whose files the queue finds at the server of the spool as soon as they are on the disk.
type sharedSpool struct {
	*testspool.Spool
	files *fakeFiles
	era   int // of its engine; after a crash, nothing of that one changes anything
}

func (s sharedSpool) isDead() (is bool) {
	s.files.set(func() { is = s.files.era != s.era })
	return is
}

type sharedFile struct {
	spool.File
	of sharedSpool
	n  int64
}

func (s sharedSpool) is(f spool.File, n int64, err error) (spool.File, error) {
	if err != nil {
		return nil, err
	}
	return sharedFile{f, s, n}, nil
}
func (s sharedSpool) Make(n int64) (spool.File, error) {
	f, err := s.Spool.Make(n)
	return s.is(f, n, err)
}
func (s sharedSpool) Open(n int64) (spool.File, error) {
	f, err := s.Spool.Open(n)
	return s.is(f, n, err)
}
func (s sharedSpool) Copy(ctx context.Context, n, from int64) (spool.File, error) {
	f, err := s.Spool.Copy(ctx, n, from)
	return s.is(f, n, err)
}
func (f sharedFile) Sync() error {
	if f.of.isDead() {
		return errClosed
	}
	text := make([]byte, f.Size())
	if _, err := f.ReadAt(text, 0); err != nil && err != io.EOF {
		return err
	}
	f.of.files.set(func() {
		f.of.files.servers[wire.SpoolID].files[strconv.FormatInt(f.n, 10)] = &data{text: string(text), mtime: f.Time()}
	})
	return f.File.Sync()
}

func (s sharedSpool) Delete(n int64) error {
	if s.isDead() {
		return errClosed
	}
	s.files.set(func() { delete(s.files.servers[wire.SpoolID].files, strconv.FormatInt(n, 10)) })
	return s.Spool.Delete(n)
}

// The core of a volume and the real queue. A program renames a file while its new version, which is complete at the server, is just getting its
// name there. The rename waits for that, and the new version goes along. Programs have to see the size of that one.
func TestVolumeRenamesWhatGetsItsName(t *testing.T) {
	for _, before := range []string{"", "a longer text than the one after it"} {
		for _, step := range []string{"replace", "first", "second", "after second", "after replace"} {
			t.Run(step+" of "+strconv.Itoa(len(before))+" bytes", func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) { volumeRenames(t, step+" "+there+":e/a", before) })
			})
		}
	}
}

// coreBench is a volume over the real queue.
func coreBench(t *testing.T) (*bench, volume.Writable) {
	return coreBenchWith(t, false, func(f shownFiles) volume.Files { return f })
}

// modeBench is coreBench with a server that keeps the permissions of files.
func modeBench(t *testing.T) (*bench, volume.Writable) {
	b, v := coreBenchWith(t, true, func(f shownFiles) volume.Files { return f })
	b.files.set(func() { b.files.servers[there].hasModes = true })
	return b, v
}

func coreBenchWith(t *testing.T, knowsModes bool, over func(shownFiles) volume.Files) (*bench, volume.Writable) {
	b := newBench(t, here, there, wire.SpoolID)
	b.exec("INSERT INTO volumes (id, connection, path, name, name_key, place, ours, read_only, at_start, created_at) VALUES (?, ?, '', 'NAS', 'nas', '/nas', 1, 0, 1, 1)", theVolume, there)
	b.files.set(func() { b.files.hashes, b.files.servers[there].timeStep = true, time.Nanosecond })
	b.put(there, "d/", "")
	b.put(there, "e/", "")
	common := volume.NewCommon(over(shownFiles{b.files}), b.Service)
	t.Cleanup(func() {
		common.Close()
		time.Sleep(2 * time.Second)
	})
	return b, volume.NewWritable(common, &volume.Writing{DB: b.db, Spool: sharedSpool{testspool.New(), b.files, 0}, Steps: b.Steps(), MayWrite: func(wire.Location) error { return nil },
		KnowsModes: func(wire.Location) bool { return knowsModes }, IsKept: func(string) bool { return false }}, theVolume, wire.Location{Connection: there}, func(name string) string { return name }, func(string) {})
}

// contentOf reads all of a small file.
func contentOf(ctx context.Context, f volume.Reader) (string, error) {
	p := make([]byte, 4096)
	n, err := f.ReadAt(ctx, p, 0)
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return string(p[:n]), err
}

// Two programs have a file open, and somebody gives its folder another name. It stays one file for both. And if the place of a file goes to
// another one, what a program writes over its beginning afterwards gets a name of its own each time.
func TestVolumeOpenFiles(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v := coreBench(t)
		p, other := volume.Program{PID: 7, Start: time.Now()}, volume.Program{PID: 8, Start: time.Now()}
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		at := func(folder string) volume.Node {
			t.Helper()
			n, err := v.Look(t.Context(), v.Root(), folder)
			must(err)
			return n
		}
		opens := func(folder, name string, by volume.Program) volume.File {
			t.Helper()
			for {
				n, err := v.Look(t.Context(), at(folder), name)
				var f volume.File
				if err == nil {
					f, err = v.OpenFor(t.Context(), n, volume.Access{Write: true}, by)
				} else {
					f, err = v.Create(t.Context(), at(folder), name, volume.Access{Mode: 0o644}, by)
				}
				if err != nil && wire.CodeOf(err) == wire.CodeChanged {
					continue // as the kernel does it
				}
				must(err)
				return f
			}
		}
		writes := func(f volume.File, text string) {
			t.Helper()
			_, _, err := f.Write(t.Context(), []byte(text), 0)
			must(err)
		}
		saves := func(folder, name, text string, by volume.Program) {
			t.Helper()
			f := opens(folder, name, by)
			writes(f, text)
			must(f.Flush())
			f.Close()
		}
		saves("e", "a", "one", p)
		time.Sleep(time.Minute) // it is at the server
		f := opens("e", "a", p)
		must(v.Rename(t.Context(), v.Root(), "e", v.Root(), "f", false, other))
		saves("f", "a", "other", other)
		if text, err := contentOf(t.Context(), f); err != nil || text != "other" {
			t.Errorf("after a rename of the folder, an open file has %q (%v)", text, err)
		}
		f.Close()
		saves("f", "beside", "b", p)
		time.Sleep(time.Minute)

		for i, text := range []string{"first", "second"} { // in one minute, and the first one is at the server by then
			f := opens("f", "a", p)
			saves("f", "new", "new "+text, other)
			must(v.Rename(t.Context(), at("f"), "new", at("f"), "a", false, other))
			if i == 0 {
				time.Sleep(5 * time.Second)
				must(v.Rename(t.Context(), at("f"), "beside", at("d"), "beside", false, other))
			}
			writes(f, text)
			must(f.Flush())
			all, err := v.List(t.Context(), at("f"))
			must(err)
			all = slices.DeleteFunc(all, func(one volume.Named) bool { return !changes.IsConflict(longestName, one.Name, "a") })
			if len(all) != i+1 {
				t.Errorf("after %d files that have lost their name, programs see %+v", i+1, all)
			}
			f.Close()
			time.Sleep(10 * time.Second)
		}
		time.Sleep(time.Minute)
		var texts []string
		b.files.set(func() {
			for path, d := range b.files.servers[there].files {
				if !isInTrash(path) {
					texts = append(texts, d.text)
				}
			}
		})
		slices.Sort(texts)
		if want := []string{"b", "first", "new second", "secondrst"}; !slices.Equal(texts, want) {
			t.Errorf("the server has %q, want %q", texts, want)
		}
	})
}

func volumeRenames(t *testing.T, step, before string) {
	b, v := coreBench(t)
	p := volume.Program{PID: 7, Start: time.Now()}
	look := func(folder, name string) volume.Node {
		t.Helper()
		above, err := v.Look(t.Context(), v.Root(), folder)
		if name == "" || err != nil {
			return above
		}
		n, err := v.Look(t.Context(), above, name)
		if err != nil {
			t.Fatalf("%s/%s: %v", folder, name, err)
		}
		return n
	}
	close := func(f volume.File, text string) {
		t.Helper()
		if text != "" {
			if _, _, err := f.Write(t.Context(), []byte(text), 0); err != nil {
				t.Fatal(err)
			}
		}
		if err := f.Flush(); err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
	if _, err := v.List(t.Context(), look("d", "")); err != nil { // as os.walk before the rename
		t.Fatal(err)
	}
	f, err := v.Create(t.Context(), look("e", ""), "a", volume.Access{Mode: fs.FileMode(0o644)}, p)
	if err != nil {
		t.Fatal(err)
	}
	close(f, before)
	time.Sleep(time.Minute) // it is at the server
	reached := make(chan bool, 1)
	b.files.set(func() {
		b.files.hook = func(_ context.Context, call string) error {
			if strings.HasPrefix(call, step) && len(reached) == 0 {
				reached <- true
				time.Sleep(3 * time.Second) // a slow server
			}
			return nil
		}
	})
	if f, err = v.OpenFor(t.Context(), look("e", "a"), volume.Access{Write: true, Empty: true}, p); err != nil {
		t.Fatal(err)
	}
	close(f, "yyyyyyyyyy")
	for len(reached) == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if err := v.Rename(t.Context(), look("e", ""), "a", look("d", ""), "b", false, p); err != nil {
		t.Fatalf("the rename: %v", err)
	}
	b.files.mu.Lock()
	b.files.hook = nil
	at := b.files.servers[there].files["d/b"]
	b.files.mu.Unlock()
	if at == nil || at.text != "yyyyyyyyyy" {
		t.Fatalf("the server has %+v", at)
	}
	for _, wait := range []time.Duration{0, time.Second} {
		time.Sleep(wait)
		all, err := v.List(t.Context(), look("d", ""))
		if err != nil || len(all) != 1 {
			t.Fatalf("the list has %d names, %v", len(all), err)
		}
		if n := look("d", "b"); n.Size != 10 || all[0].Size != 10 || v.Now(n).Size != 10 {
			t.Errorf("%v after the rename, a look says %d bytes, the list %d and the node %d; the server has 10", wait, n.Size, all[0].Size, v.Now(n).Size)
		}
	}
}

// Between the two renames with which a new version gets its name, the server has nothing there. If another program deletes the file just then, and the
// question whether it is still there has no answer, nobody can say that the file does not exist: programs see it all the time. If the answer comes
// when the new version has its name, that one is deleted.
func TestVolumeDeletesWhatIsGoneForAMoment(t *testing.T) {
	for _, answer := range []string{"none", "late"} {
		t.Run(answer, func(t *testing.T) { synctest.Test(t, func(t *testing.T) { volumeDeletes(t, answer == "late") }) })
	}
}

func volumeDeletes(t *testing.T, isLate bool) {
	b, v := coreBench(t)
	p := volume.Program{PID: 7, Start: time.Now()}
	folder, err := v.Look(t.Context(), v.Root(), "e")
	if err != nil {
		t.Fatal(err)
	}
	saves := func(text string) volume.File {
		t.Helper()
		f, err := v.Create(t.Context(), folder, "a", volume.Access{Mode: 0o644}, p)
		if wire.CodeOf(err) == wire.CodeChanged || wire.CodeOf(err) == wire.CodeExists {
			var n volume.Node
			if n, err = v.Look(t.Context(), folder, "a"); err == nil {
				f, err = v.OpenFor(t.Context(), n, volume.Access{Write: true, Append: true}, p)
			}
		}
		if err == nil {
			_, _, err = f.Write(t.Context(), []byte(text), volume.AtEnd)
		}
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	saves("one").Close()
	time.Sleep(time.Minute)
	isGone := make(chan bool)
	b.files.set(func() {
		b.files.hook = func(_ context.Context, call string) error {
			switch call {
			case "after first " + there + ":e/a":
				isGone <- true
				time.Sleep(20 * time.Second)
			case "look " + there + ":e/a":
				select {
				case <-isGone:
					if !isLate {
						return errBadLuck
					}
					time.Sleep(20 * time.Second)
				default:
				}
			}
			return nil
		}
	})
	saves("two").Close()
	<-isGone
	f := saves("three")          // so the change stays when the version before it has its name
	time.Sleep(10 * time.Second) // until the server is asked again whether the folder is a link
	go func() { isGone <- true }()
	if err := v.Remove(t.Context(), folder, "a", volume.Program{PID: 8, Start: time.Now()}); err != nil && (isLate || wire.CodeOf(err) == wire.CodePathNotFound) {
		t.Errorf("a file that programs see cannot be deleted: %v", err)
	}
	f.Close()
}

// While a program gives its new file the last name, another one deletes the only file beside it. That one is no sign any more that the folder is the
// right one, so the new file does not wait for it.
func TestVolumeRenamesBesideADeletion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v := coreBench(t)
		b.put(there, "e/beside", "old")
		b.files.set(func() {
			b.files.hook = func(_ context.Context, call string) error {
				switch call {
				case "move " + there + ":e/beside":
					time.Sleep(2 * time.Second)
				case "look " + there + ":e/a":
					time.Sleep(5 * time.Second)
				}
				return nil
			}
		})
		p := volume.Program{PID: 7, Start: time.Now()}
		folder, err := v.Look(t.Context(), v.Root(), "e")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := v.List(t.Context(), folder); err != nil {
			t.Fatal(err)
		}
		f, err := v.Create(t.Context(), folder, "a.new", volume.Access{Mode: 0o644}, p)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := f.Write(t.Context(), []byte("new"), 0); err != nil {
			t.Fatal(err)
		}
		f.Close()
		ended := make(chan error)
		go func() {
			ended <- v.Remove(t.Context(), folder, "beside", volume.Program{PID: 8, Start: time.Now()})
		}()
		synctest.Wait()
		if err := v.Rename(t.Context(), folder, "a.new", folder, "a", false, p); err != nil {
			t.Error(err)
		}
		if err := <-ended; err != nil {
			t.Error(err)
		}
		time.Sleep(time.Hour)
		b.files.set(func() {
			if b.files.servers[there].files["e/a"] == nil {
				t.Error("the new file was not sent")
			}
		})
	})
}

// Two programs save a file one after the other while a third one gives it another name. Both had it open before, so what they write goes along.
func TestVolumeWritesDuringARename(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v := coreBench(t)
		b.put(there, "e/a", "old")
		files := []volume.File{b.opens(v, "e", "a"), b.opens(v, "e", "a")}
		b.files.set(func() {
			b.files.hook = func(_ context.Context, call string) error {
				if call == "move "+there+":e/a" {
					time.Sleep(3 * time.Second)
				}
				return nil
			}
		})
		ended := make(chan error)
		go func() { ended <- b.renames(v, "e", "d", "a") }()
		for i, f := range files {
			time.Sleep(time.Second)
			if _, _, err := f.Write(t.Context(), []byte([]string{"one", "two"}[i]), 0); err != nil {
				t.Fatal(err)
			}
			f.Close()
		}
		if err := <-ended; err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour)
		b.files.set(func() {
			files := b.files.servers[there].files
			if files["e/a"] != nil || files["d/a"] == nil || files["d/a"].text != "two" {
				t.Errorf("the server has %+v at the old place and %+v at the new one", files["e/a"], files["d/a"])
			}
		})
	})
}

// A rename has happened at the server, and its program has waited no longer for the answer. It is the same file for programs all the same, with the time that a
// program has given it.
func TestVolumeKnowsItsFileAfterALateRename(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v := coreBench(t)
		b.files.set(func() { b.files.servers[there].timeStep = time.Second })
		b.put(there, "e/a", "old")
		f := b.opens(v, "e", "a")
		if _, _, err := f.Write(t.Context(), []byte("new"), 0); err != nil {
			t.Fatal(err)
		}
		f.Close()
		time.Sleep(time.Minute)
		before := b.looks(v, "e", "a")
		b.files.set(func() {
			b.files.hook = func(_ context.Context, call string) error {
				if call == "after move "+there+":e/a" {
					time.Sleep(time.Minute)
				}
				return nil
			}
		})
		if err := b.renames(v, "e", "d", "a"); err == nil {
			t.Error("the rename has an answer")
		}
		time.Sleep(time.Hour)
		if now := b.looks(v, "d", "a"); now.File != before.File || !now.MTime.Equal(*before.MTime) {
			t.Errorf("it is %+v, and before it was %+v", now, before)
		}
	})
}

// A program has a file open or has read it, and people put another one in its place that has the same size and the same time, as two files from an archive
// have them. Nothing at the server tells the two apart, and what the program saves then replaces the new one not without a word. But if people have only
// given the file another name and then its own again, or have put it back from the trash, the program goes on with it.
func TestVolumeReplacesNothingThatPeopleHaveBrought(t *testing.T) {
	packed := time.Date(1999, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, program := range []string{
		"has it open", "has saved it and has it open", "has saved it", "has read it", "has read it in the last engine", "writes meanwhile",
	} {
		for people, isOther := range map[string]bool{
			"replace it": true, "delete it, and bring another one": true, "copy another one there": true, "move it away and back": false, "put it back": false,
		} {
			if hasRead := strings.HasPrefix(program, "has read it"); !isOther && hasRead != (people == "put it back") {
				continue // nobody has compared what a program has only read, so in doubt it is another one, and an open file that was deleted has no name
			}
			t.Run(program+", people "+people, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					b, v := coreBench(t)
					time.Sleep(time.Hour)
					puts := func(connection, path, text string) {
						b.put(connection, path, text)
						b.files.set(func() { b.files.servers[connection].files[path].mtime = packed })
					}
					puts(there, "e/a", "mine")
					puts(there, "d/a", "new!")
					puts(here, "a", "new!")
					by := volume.Program{PID: 7, Start: time.Now()}
					opens := func(how volume.Access) volume.File {
						f, err := v.OpenFor(t.Context(), b.looks(v, "e", "a"), how, by)
						if err != nil {
							t.Fatal(err)
						}
						return f
					}
					writes := func(f volume.File, text string, at int64) {
						if _, _, err := f.Write(t.Context(), []byte(text), at); err != nil {
							t.Fatal(err)
						}
					}
					var f volume.File
					switch program {
					case "has read it":
						f = opens(volume.Access{})
						if text, err := contentOf(t.Context(), f); err != nil || text != "mine" {
							t.Fatalf("it reads %q, %v", text, err)
						}
						f.Close()
					case "has read it in the last engine":
						seen := []changes.Seen{{PID: by.PID, Start: by.Start, At: at(there, "e/a"), Base: &changes.Base{Size: 4, MTime: &packed}}}
						if err := b.db.WriteTogether(func(tx *sql.Tx) error { return changes.SaveSeen(tx, seen) }); err != nil {
							t.Fatal(err)
						}
					case "has saved it", "has saved it and has it open":
						f = opens(volume.Access{Write: true, Empty: true})
						writes(f, "mine", 0)
						if err := f.SetTime(t.Context(), packed); err != nil {
							t.Fatal(err)
						}
						f.Close()
						if program == "has saved it" {
							break
						}
						time.Sleep(time.Minute)
						fallthrough
					default:
						f = opens(volume.Access{Write: true})
						if text, err := contentOf(t.Context(), f); err != nil || text != "mine" {
							t.Fatalf("it reads %q, %v", text, err)
						}
					}
					time.Sleep(time.Minute)
					moves := func(from, to string) {
						if program == "writes meanwhile" && to == "e" {
							b.once("after move "+there+":"+from, func() { writes(f, "+", 4) })
						}
						b.finish(b.move(at(there, to), at(there, from)).ID)
					}
					switch people {
					case "replace it":
						if program == "writes meanwhile" {
							b.once("after replace "+there+":e/a", func() { writes(f, "+", 4) })
						}
						b.finish(b.create(wire.Replace, at(there, "e"), at(here, "a")).ID)
					case "copy another one there": // after somebody else has deleted it
						b.files.set(func() { delete(b.files.servers[there].files, "e/a") })
						if program == "writes meanwhile" {
							b.once("after upload "+there+":e/a", func() { writes(f, "+", 4) })
						}
						b.finish(b.create(wire.KeepBoth, at(there, "e"), at(here, "a")).ID)
					case "move it away and back":
						b.finish(b.remove(at(there, "d/a")).ID)
						moves("e/a", "d")
						moves("d/a", "e")
					case "put it back": // from the trash, after another program has deleted it
						folder, err := v.Look(t.Context(), v.Root(), "e")
						if err == nil {
							err = v.Remove(t.Context(), folder, "a", volume.Program{PID: 8, Start: time.Now()})
						}
						if err != nil {
							t.Fatal(err)
						}
						b.finish(b.restoreOne("e/a").ID)
					default:
						b.finish(b.remove(at(there, "e/a")).ID)
						moves("d/a", "e")
					}
					switch program {
					case "writes meanwhile":
						if all := b.atServer("e"); len(all) != 1 {
							t.Errorf("the server has %q", all)
						}
					case "has read it", "has read it in the last engine", "has saved it":
						f = opens(volume.Access{Write: true, Empty: true})
						writes(f, "mine+", 0)
					default:
						writes(f, "+", 4)
					}
					f.Close()
					time.Sleep(time.Hour)
					all := b.atServer("e")
					switch {
					case !isOther && (len(all) != 1 || all["a"] != "mine+"):
						t.Errorf("the server has %q, and nobody has changed the file", all)
					case isOther && (len(all) != 2 || all["a"] != "new!" || !slices.Contains(slices.Collect(maps.Values(all)), "mine+")):
						t.Errorf("the server has %q", all)
					}
				})
			})
		}
	}
}

// looks returns a file in a folder of a volume.
func (b *bench) looks(v volume.Writable, folder, name string) volume.Node {
	b.t.Helper()
	n, err := v.Look(b.t.Context(), v.Root(), folder)
	if err == nil {
		n, err = v.Look(b.t.Context(), n, name)
	}
	if err != nil {
		b.t.Fatal(err)
	}
	return n
}

// opens opens it to write.
func (b *bench) opens(v volume.Writable, folder, name string) volume.File {
	b.t.Helper()
	f, err := v.OpenFor(b.t.Context(), b.looks(v, folder, name), volume.Access{Write: true}, volume.Program{PID: 7, Start: time.Now()})
	if err != nil {
		b.t.Fatal(err)
	}
	return f
}

// renames lets another program give it the same name in another folder.
func (b *bench) renames(v volume.Writable, from, to, name string) error {
	above, err := v.Look(b.t.Context(), v.Root(), from)
	if err != nil {
		return err
	}
	target, err := v.Look(b.t.Context(), v.Root(), to)
	if err != nil {
		return err
	}
	return v.Rename(b.t.Context(), above, name, target, name, false, volume.Program{PID: 8, Start: time.Now()})
}
