package queue

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// putAt is put with a time. The caller holds the lock of the files, or nobody else is there yet.
func (v *server) putAt(path, text string, mtime time.Time) {
	v.put(path, text)
	v.files[path].mtime = mtime
}

// reasons returns what the list of files says about those in a state, by their sources.
func (b *bench) reasons(id string, state wire.ItemState) map[string]string {
	b.t.Helper()
	reasons := map[string]string{}
	for _, it := range b.items(id, state) {
		reasons[it.Source.Path] = it.Error.Message
	}
	return reasons
}

// outside returns the files of a server that are in no trash, without markers.
func (b *bench) outside(connection string) map[string]string {
	all := map[string]string{}
	b.files.set(func() {
		for path, d := range b.files.servers[connection].files {
			if !isInTrash(path) && d.text != markerText {
				all[path] = d.text
			}
		}
	})
	return all
}

// once calls do at the first call with this name.
func (b *bench) once(call string, do func()) {
	isDone := false
	b.files.before(call, func() error {
		b.files.mu.Lock()
		defer b.files.mu.Unlock()
		if !isDone {
			isDone = true
			do()
		}
		return nil
	})
}

// Every file gets its new version, the old ones are in the trash, and what only the target has stays.
func TestReplace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		source, target := b.files.servers[here], b.files.servers[there]
		for path, text := range map[string]string{"d/a": "new a", "d/e/b": "new b", "d/n": "new n", "x": "new x"} {
			source.put(path, text)
		}
		for path, text := range map[string]string{"d/a": "old a", "d/e/b": "old b", "d/other": "other"} {
			target.put(path, text)
		}
		target.putAt("x", "an old x", time.Unix(1234, 5))
		tr := b.finish(b.create(wire.Replace, at(there, ""), at(here, "d"), at(here, "x")).ID)
		if tr.Files != (wire.FileCounts{Total: 4, Done: 4, Replaced: 3}) || len(tr.Warnings) != 0 || tr.InTrash != 0 {
			t.Errorf("got %+v, %q", tr, tr.Warnings)
		}
		b.wantAll(there, map[string]string{
			"d/": "", "d/a": "new a", "d/e/": "", "d/e/b": "new b", "d/n": "new n", "d/other": "other", "x": "new x",
			"d/.filebridge-trash/": "", "d/.filebridge-trash/op/": "", "d/.filebridge-trash/op/a": "old a",
			"d/e/.filebridge-trash/": "", "d/e/.filebridge-trash/op/": "", "d/e/.filebridge-trash/op/b": "old b",
			".filebridge-trash/": "", ".filebridge-trash/op/": "", ".filebridge-trash/op/x": "an old x",
		})
		b.accounts()
		i := slices.IndexFunc(b.trash(there), func(e wire.TrashEntry) bool { return e.Path == "x" })
		if i < 0 {
			t.Fatalf("the trash has %+v", b.trash(there))
		}
		if e := b.trash(there)[i]; !e.Replaced || e.Transfer != tr.ID || *e.Kind != wire.File || *e.Size != 8 || plainPath(e.Place) != ".filebridge-trash/op/x" {
			t.Errorf("got %+v", e)
		}
		if n := b.count("SELECT count(*) FROM trash WHERE path = 'x' AND mtime = '1234 5'"); n != 1 {
			t.Error("the list does not know the time of the old file")
		}

		// The old version comes back beside the new one, and the copy cannot be undone as a whole.
		_, err := b.Restore(t.Context(), tr.ID)
		wantCode(t, err, wire.CodeBadRequest)
		back, err := b.RestoreTrash(t.Context(), []string{b.trash(there)[i].ID})
		if err != nil {
			t.Fatal(err)
		}
		if back = b.finish(back.ID); back.Files.Done != 1 {
			t.Errorf("got %+v", back.Files)
		}
		if got := b.outside(there); got["x"] != "new x" || got["x (2)"] != "an old x" {
			t.Errorf("after the old version came back: %v", got)
		}
		if deleted := b.finish(b.remove(at(there, "x")).ID); deleted.InTrash != 1 || b.trash(there)[0].Replaced {
			t.Errorf("a deleted file counts as replaced: %+v", b.trash(there)[0])
		}
	})
}

// The rules stay the same for a copy of files that nobody has at the target, without one more request.
func TestReplaceNothing(t *testing.T) {
	calls := map[string][]string{}
	for _, rule := range []string{wire.KeepBoth, wire.Replace} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			b.files.servers[here].put("d/a", "a")
			b.files.servers[here].put("d/e/b", "b")
			if tr := b.finish(b.create(rule, at(there, ""), at(here, "d")).ID); tr.Files != (wire.FileCounts{Total: 2, Done: 2}) {
				t.Errorf("got %+v", tr.Files)
			}
			calls[rule] = slices.Sorted(slices.Values(b.files.calls))
		})
	}
	if !slices.Equal(calls[wire.KeepBoth], calls[wire.Replace]) {
		t.Errorf("replace needs the calls\n%q, and keep_both\n%q", calls[wire.Replace], calls[wire.KeepBoth])
	}
}

// Only a file is replaced, and only by a file with the same name. Everything else is left out and says why.
func TestWhatIsNotReplaced(t *testing.T) {
	const leftOut = ", so this folder was left out with everything in it"
	for _, rule := range []string{wire.Replace, wire.Update} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			source, target := b.files.servers[here], b.files.servers[there]
			target.timeStep = time.Second
			for _, path := range []string{"d/folder", "d/link", "d/pipe", "d/file/inside", "d/link to a folder/inside", "d/socket/inside", "d/good", "one/same", "two/same"} {
				source.put(path, "new")
			}
			source.others["d/shortcut"] = "link"
			for _, path := range []string{"d/folder/x", "d/file", "d/shortcut"} {
				target.put(path, "old")
			}
			target.others["d/link"], target.others["d/pipe"] = "link", "special"
			target.others["d/link to a folder"], target.others["d/socket"] = "link", "special"
			tr := b.finish(b.create(rule, at(there, ""), at(here, "d"), at(here, "one/same"), at(here, "two/same")).ID)
			got := b.reasons(tr.ID, wire.ItemSkipped)
			delete(got, "d/shortcut") // see TestLinksAndSpecialFiles
			want := map[string]string{
				"d/folder": `"folder" exists already at the target, and is not a file`,
				"d/link":   `"link" exists already at the target, and is not a file`,
				"d/pipe":   `"pipe" exists already at the target, and is not a file`,
				"d/file":   `"file" exists already at the target, and is a file` + leftOut,
				"two/same": `another file of this transfer has the name "same" at the target already`,
				"d/socket": `"socket" exists already at the target, and is neither a file nor a folder` + leftOut,

				"d/link to a folder": `"link to a folder" exists already at the target, and is a symbolic link` + leftOut,
			}
			if !maps.Equal(got, want) || tr.Files != (wire.FileCounts{Total: 10, Done: 2, Skipped: 8}) || len(tr.Warnings) != 0 {
				t.Errorf("%s: %+v, %q, %q", rule, tr.Files, tr.Warnings, got)
			}
			if len(b.trash(there)) != 0 || b.files.count("trash") != 0 {
				t.Errorf("%s: something is in the trash: %+v", rule, b.trash(there))
			}
		})
	}
}

// A file is not replaced by itself, whether the path says so or only the server knows it. For a whole folder
// one file is enough to find that out.
func TestReplaceByItself(t *testing.T) {
	const again = "is the same file as"
	for _, test := range []struct {
		name           string
		target, source wire.Location
		uploads        int
		text           string
	}{
		{"the same path", at(there, "d"), at(there, "d/x"), 0, "is its own target"},
		{"the folder in its place", at(there, ""), at(there, "d"), 0, "is its own target"},
		{"another connection", at("c_9", ""), at(there, "d"), 1, again},
		{"a link on the way", at(there, "t"), at(there, "shortcut/d"), 1, again},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t, here, there, "c_9")
				b.files.aliases = map[string]wire.Location{"c_9": at(there, "")}
				v := b.files.servers[there]
				for i := range 20 {
					v.put(fmt.Sprintf("d/%02d", i), "old")
				}
				v.put("d/x", "old")
				v.put("t/", "")
				if test.source.Path == "shortcut/d" {
					v.rename("d", "t/d")
					v.links = map[string]string{"shortcut": "t"}
				}
				before := b.outside(there)
				uploads := 0
				b.files.hook = func(_ context.Context, call string) error {
					b.files.mu.Lock()
					defer b.files.mu.Unlock()
					if strings.HasPrefix(call, "after upload") {
						uploads++
					}
					return nil
				}
				tr := b.finish(b.create(wire.Replace, test.target, test.source).ID)
				if tr.Files.Skipped != tr.Files.Total || tr.Files.Total == 0 {
					t.Errorf("got %+v", tr.Files)
				}
				for path, reason := range b.reasons(tr.ID, wire.ItemSkipped) {
					if !strings.Contains(reason, test.text) {
						t.Errorf("%s: %s", path, reason)
					}
				}
				if test.uploads == 0 && uploads != 0 || uploads > workers {
					t.Errorf("%d files were sent to find that out", uploads)
				}
				if after := b.outside(there); !maps.Equal(after, before) {
					t.Errorf("it was %v, and is %v", before, after)
				}
				b.accounts()
			})
		})
	}
}

// Whoever chooses a trash itself gets a copy of it, also into a folder that has one. What is in there
// already stays, or the list of the trash would name something else.
func TestNothingInATrashIsReplaced(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put(".filebridge-trash/2000-01-01_000000_x/a", "another a")
		b.files.servers[there].put(".filebridge-trash/2000-01-01_000000_x/a", "deleted a")
		tr := b.finish(b.create(wire.Replace, at(there, ""), at(here, ".filebridge-trash")).ID)
		if tr.Files != (wire.FileCounts{Total: 1, Skipped: 1}) {
			t.Errorf("got %+v", tr.Files)
		}
		b.wantTree(there, map[string]string{
			".filebridge-trash/": "", ".filebridge-trash/2000-01-01_000000_x/": "", ".filebridge-trash/2000-01-01_000000_x/a": "deleted a",
		})
	})
	replacing := transfer{onConflict: wire.Replace}
	for path, want := range map[string]string{
		"d/x": wire.Replace, "d/X": wire.Replace, "d/x (2)": wire.KeepBoth, "d/.filebridge-trash/op/x": wire.Skip, "d/x／y": wire.KeepBoth,
	} {
		if got := replacing.ruleFor(item{source: at(here, "x"), targetPath: path}); got != want {
			t.Errorf("%s: the rule is %s, want %s", path, got, want)
		}
	}
}

// Where a target ignores case, the file keeps its name as it is written there, and that is no new name. If a
// folder has a name in two spellings, each file goes to its own.
func TestReplaceAnotherSpelling(t *testing.T) {
	for _, test := range []struct {
		name          string
		names         Names
		sources, have []string
		want          map[string]string // the content is the name of the source
		skipped       int
	}{
		{"ignores case", Names{IgnoreCase: true}, []string{"Readme.TXT"}, []string{"README.txt"}, map[string]string{"README.txt": "Readme.TXT"}, 0},
		{"two sources", Names{IgnoreCase: true}, []string{"MAKEFILE", "Makefile"}, []string{"makefile"}, map[string]string{"makefile": "MAKEFILE"}, 1},
		{"two at the target", Names{IgnoreCase: true}, []string{"a", "A"}, []string{"A", "a"}, map[string]string{"a": "a", "A": "A"}, 0},
		{"tells case", Names{}, []string{"a", "A"}, []string{"a"}, map[string]string{"a": "a", "A": "A"}, 0},
		{"nobody knows", Names{IgnoreCase: true, CaseUnknown: true}, []string{"Readme.TXT", "x"}, []string{"README.txt", "x"}, map[string]string{"README.txt": "old", "x": "x"}, 1},
		{"nobody knows, both are there", Names{IgnoreCase: true, CaseUnknown: true}, []string{"a", "A"}, []string{"A", "a"}, map[string]string{"a": "a", "A": "A"}, 0},
		{"nobody knows, two sources", Names{IgnoreCase: true, CaseUnknown: true}, []string{"A", "a"}, []string{"a"}, map[string]string{"a": "a"}, 1},
	} {
		for _, asFolder := range []bool{false, true} {
			t.Run(fmt.Sprint(test.name, asFolder), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					b := newBench(t)
					source, target := b.files.servers[here], b.files.servers[there]
					source.exact, target.exact, target.names = true, len(test.have) > 1 || test.names == Names{}, test.names
					sources, where := []wire.Location{at(here, "d")}, "d/"
					if !asFolder {
						sources, where = nil, ""
					}
					for _, name := range test.sources {
						source.put("d/"+name, name)
						if !asFolder {
							sources = append(sources, at(here, "d/"+name))
						}
					}
					for _, name := range test.have {
						target.put(where+name, "old")
					}
					for range 2 { // the second time changes nothing
						tr := b.finish(b.create(wire.Replace, at(there, ""), sources...).ID)
						if tr.Files.Skipped != int64(test.skipped) || tr.Files.Done != int64(len(test.sources)-test.skipped) || len(tr.Warnings) != 0 {
							t.Errorf("got %+v, %q", tr.Files, tr.Warnings)
						}
						got := map[string]string{}
						for path, text := range b.outside(there) {
							got[strings.TrimPrefix(path, where)] = text
						}
						if !maps.Equal(got, test.want) {
							t.Errorf("got %v, want %v", got, test.want)
						}
					}
					b.accounts()
				})
			})
		}
	}
}

// Two files of the source can have the same name for the server. The reason does not send anybody to the target, where nothing is.
func TestTwoNamesThatMayBeOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		source := b.files.servers[here]
		source.exact = true
		source.put("d/A.txt", "1")
		source.put("d/a.txt", "2")
		b.files.servers[there].names = Names{IgnoreCase: true, CaseUnknown: true}
		tr := b.finish(b.create(wire.Replace, at(there, ""), at(here, "d")).ID)
		if got := b.reasons(tr.ID, wire.ItemSkipped); got["d/a.txt"] != `this transfer has "A.txt", and nobody can tell whether that is the same name for the server` {
			t.Errorf("got %q", got)
		}
	})
}

// A file can have a name like that of a trash. It is not replaced, and the reason is true.
func TestFileWithTheNameOfATrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put("d/filebridge-trash-notes.txt", "new")
		b.files.servers[there].put("d/filebridge-trash-notes.txt", "old")
		tr := b.finish(b.create(wire.Replace, at(there, ""), at(here, "d")).ID)
		if got := b.reasons(tr.ID, wire.ItemSkipped)["d/filebridge-trash-notes.txt"]; !strings.Contains(got, "or has a name like that of one") {
			t.Errorf("got %q", got)
		}
	})
}

// If nobody can tell whether two folders have the same name for the server, no file in the one is replaced
// by one of the other. With skip, nothing is replaced anyway.
func TestFolderOfAnotherSpelling(t *testing.T) {
	for rule, want := range map[string]map[string]string{
		wire.Replace: {"Docs": `the target has "docs", and nobody can tell whether that is the same name for the server`},
		wire.Skip:    {"Docs/x": `"x" exists already at the target, but with another size (3 bytes there, 17 here)`, "docs/x": `"x" exists already at the target`},
	} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			source, v := b.files.servers[here], b.files.servers[there]
			source.exact, v.names = true, Names{IgnoreCase: true, CaseUnknown: true}
			source.put("Docs/x", "of another folder")
			source.put("docs/x", "new")
			v.put("docs/x", "old")
			tr := b.finish(b.create(rule, at(there, ""), at(here, "Docs"), at(here, "docs")).ID)
			if got := b.reasons(tr.ID, wire.ItemSkipped); !maps.Equal(got, want) {
				t.Errorf("%s: %q", rule, got)
			}
			if got := b.outside(there); len(got) != 1 || got["docs/x"] != map[string]string{wire.Replace: "new", wire.Skip: "old"}[rule] {
				t.Errorf("%s: %v", rule, got)
			}
			b.accounts("old")
		})
	}
}

// If the connection cannot have a trash, or gets files directly under their final names, nothing is sent.
func TestCannotReplace(t *testing.T) {
	for name, change := range map[string]func(v *server){
		"no renames":      func(v *server) { v.noMove = true },
		"an object store": func(v *server) { v.names.VirtualFolders, v.direct, v.noMove = true, true, true },
		"no rights":       func(v *server) { v.closed = map[string]bool{"d": true} },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				b.files.servers[here].put("d/a", "new")
				b.files.servers[here].put("d/n", "new n")
				v := b.files.servers[there]
				v.put("d/a", "old")
				change(v)
				tr := b.finish(b.create(wire.Replace, at(there, ""), at(here, "d")).ID)
				if tr.Files != (wire.FileCounts{Total: 2, Done: 1, Failed: 1}) {
					t.Errorf("got %+v", tr.Files)
				}
				want := wire.CodeCannotMove
				if name == "no rights" {
					want = wire.CodeRemoteDenied
				}
				if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Error.Code != want || it.Source.Path != "d/a" {
					t.Errorf("got %+v, %+v", it, it.Error)
				}
				if b.files.count("upload c_1:d/a") != 0 || b.outside(there)["d/a"] != "old" {
					t.Error("the file was sent or replaced")
				}
				b.accounts("old")
			})
		})
	}
}

// Between the plan and the upload, and until the rename, other programs go on working at the target.
func TestReplaceMeanwhile(t *testing.T) {
	put := func(text string) func(v *server) {
		return func(v *server) { delete(v.files, "a"); v.putAt("a", text, time.Unix(500, 0)) }
	}
	for _, test := range []struct {
		name string
		old  string // what has the name when the folder is read
		call string // before which it changes
		do   func(v *server)
		want string // the end of the item
		a    string // what has the name in the end
		kept string // and what is in the trash
	}{
		{"appears before the upload", "", "upload c_1:a", put("theirs"), "done", "new", "theirs"},
		{"appears before the rename", "", "commit c_1:a", put("theirs"), "done", "new", "theirs"},
		{"a folder appears before the upload", "", "upload c_1:a", func(v *server) { v.put("a/", "") }, "skipped", "", ""},
		{"a folder appears before the rename", "", "commit c_1:a", func(v *server) { v.put("a/", "") }, "skipped", "", ""},
		{"goes before the upload", "old", "look c_1:a", func(v *server) { delete(v.files, "a") }, "done", "new", ""},
		{"goes during the upload", "old", "upload c_1:a", func(v *server) { delete(v.files, "a") }, "done", "new", ""},
		{"goes before the rename", "old", "replace c_1:a", func(v *server) { delete(v.files, "a") }, "done", "new", ""},
		{"changes before the rename", "old", "replace c_1:a", put("theirs"), "done", "new", "theirs"},
		{"becomes a folder before the upload", "old", "look c_1:a", func(v *server) { delete(v.files, "a"); v.put("a/", "") }, "skipped", "", ""},
		{"becomes a folder during the upload", "old", "put c_1:a", func(v *server) { delete(v.files, "a"); v.put("a/", "") }, "skipped", "", ""},
		{"becomes a link right before the upload", "old", "upload c_1:a", func(v *server) { delete(v.files, "a"); v.others["a"] = "link" }, "skipped", "", ""},
	} {
		for _, vague := range []bool{false, true} { // as FTP, which never says that something is missing
			for _, rule := range []string{wire.Replace, wire.Update} {
				t.Run(fmt.Sprintf("%s vague=%v %s", test.name, vague, rule), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						b := newBench(t)
						v := b.files.servers[there]
						v.vague, v.noHas, v.timeStep = vague, vague, 1
						b.files.servers[here].putAt("a", "new", time.Unix(9000, 0))
						if test.old != "" {
							v.putAt("a", test.old, time.Unix(400, 0))
						}
						b.once(test.call, func() { test.do(v) })
						tr := b.finish(b.create(rule, at(there, ""), at(here, "a")).ID)
						if it := one(t, b.items(tr.ID, "")); string(it.State) != test.want {
							t.Errorf("got %+v, %+v", it, it.Error)
						}
						if got := b.outside(there)["a"]; got != test.a {
							t.Errorf("a has %q, want %q", got, test.a)
						}
						kept := ""
						b.files.set(func() {
							for _, e := range b.trashRows() {
								kept += v.files[e.place].text
							}
						})
						if kept != test.kept || tr.Files.Replaced != int64(len(b.trashRows())) {
							t.Errorf("in the trash is %q, want %q; %+v", kept, test.kept, tr.Files)
						}
						b.accounts()
						if test.kept == "" && b.files.servers[there].folders[TrashName] && len(b.files.servers[there].closed) == 0 {
							for path := range b.files.servers[there].folders {
								if isOperation(path) {
									t.Errorf("the empty folder %s is left", plainPath(path))
								}
							}
						}
					})
				})
			}
		}
	}
}

// A look says that the name is free and the upload that it is taken, again and again.
func TestNameThatComesAndGoes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		b.files.servers[here].put("a", "new")
		v.put("a", "old")
		set := func(change func()) func() error {
			return func() error { b.files.set(change); return nil }
		}
		b.files.before("look c_1:a", set(func() { delete(v.files, "a") }))
		b.files.before("upload c_1:a", set(func() { v.put("a", "theirs") }))
		tr := b.finish(b.create(wire.Replace, at(there, ""), at(here, "a")).ID)
		if it := one(t, b.items(tr.ID, "")); it.State != wire.ItemSkipped || b.outside(there)["a"] != "theirs" || b.files.count("look") > mostNames+1 {
			t.Errorf("got %+v, %+v after %d looks", it, it.Error, b.files.count("look"))
		}
		b.accounts("theirs")
	})
}

// Somebody makes the file again between the two renames. That file goes to the trash too, but not for ever.
func TestFileThatIsMadeAgain(t *testing.T) {
	for _, times := range []int{1, 3, 1000} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			b.files.servers[here].put("app.state", "new")
			v.put("app.state", "old")
			made := 0
			b.files.before("after first", func() error {
				b.files.mu.Lock()
				defer b.files.mu.Unlock()
				if made < times {
					made++
					v.put("app.state", fmt.Sprint("state ", made))
				}
				return nil
			})
			tr := b.finish(b.create(wire.Replace, at(there, ""), at(here, "app.state")).ID)
			it := one(t, b.items(tr.ID, ""))
			b.accounts("old")
			if times <= mostNames {
				if tr.Files.Replaced != 1 || len(b.trashRows()) != times+1 || b.outside(there)["app.state"] != "new" {
					t.Errorf("%d times: %+v, %d in the trash, %v", times, tr.Files, len(b.trashRows()), b.outside(there))
				}
				return
			}
			if it.State != wire.ItemFailed || !strings.Contains(it.Error.Message, "again and again") || len(b.trashRows()) != mostNames ||
				b.outside(there)["app.state"] != fmt.Sprint("state ", mostNames) {
				t.Errorf("%+v, %+v, %d in the trash, %v", it, it.Error, len(b.trashRows()), b.outside(there))
			}
		})
	}
}

// The engine dies after the second rename, and somebody works with the new file before it runs again. The
// older copy does not take the place of that.
func TestEditedAfterTheCrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		b.files.servers[here].put("a", "new")
		v.put("a", "old")
		crashed := make(chan bool, 1)
		b.once("after second", func() {
			b.files.dead = true
			crashed <- true
		})
		tr := b.create(wire.Replace, at(there, ""), at(here, "a"))
		<-crashed
		b.prepare = func() { b.files.set(func() { v.put("a", "new, and an hour of work") }) }
		b.crash()
		tr = b.finish(tr.ID)
		if it := one(t, b.items(tr.ID, "")); it.State != wire.ItemFailed || it.Error.Code != wire.CodeChanged || !strings.Contains(it.Error.Message, "in the trash") {
			t.Errorf("got %+v, %+v", it, it.Error)
		}
		if got := b.outside(there)["a"]; got != "new, and an hour of work" {
			t.Errorf("a has %q", got)
		}
		b.accounts("old")
	})
}

// If the server refuses the second rename, the old file has its name again. An error that can go away is
// tried again.
func TestSecondRenameIsRefused(t *testing.T) {
	for _, test := range []struct {
		refused *Refused
		times   int // how often the server refuses
		tries   int
		state   wire.ItemState
	}{
		{&Refused{Err: wire.Errorf(wire.CodeInUse, "somebody has it open")}, 2, 3, wire.ItemDone},
		{&Refused{Err: wire.Errorf(wire.CodeInUse, "somebody has it open")}, 100, 3, wire.ItemFailed},
		{&Refused{Err: wire.Errorf(wire.CodeRemoteDenied, "nobody may write here"), Lasting: true}, 100, 1, wire.ItemFailed},
		{&Refused{Err: wire.Errorf(wire.CodeBadRequest, "it belongs to the engine"), Lasting: true}, 100, 1, wire.ItemSkipped},
	} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			b.files.servers[here].put("a", "new")
			b.files.servers[there].put("a", "old")
			b.files.failing("second", test.times, test.refused)
			tr := b.finish(b.create(wire.Replace, at(there, ""), at(here, "a")).ID)
			it := one(t, b.items(tr.ID, ""))
			if it.State != test.state || b.files.count("replace") != test.tries {
				t.Errorf("%v: %+v, %+v after %d calls", test.refused, it, it.Error, b.files.count("replace"))
			}
			b.accounts("old")
			if test.state == wire.ItemDone {
				return
			}
			if !strings.Contains(it.Error.Message, "was not replaced") || it.Error.Code != wire.CodeOf(test.refused) {
				t.Errorf("got %+v", it.Error)
			}
			// Nothing of it is left at the target.
			b.wantAll(there, map[string]string{"a": "old", ".filebridge-trash/": ""})
		})
	}
}

// After three answers that say nothing, somebody only looks. If that says nothing either, the old file is in
// the list, and the text names both places.
func TestNobodyKnowsWhetherItWasReplaced(t *testing.T) {
	const tries = 3
	for _, test := range []struct {
		name  string
		call  string // the calls that fail
		err   error
		times int
		state wire.ItemState
		a     string
		rows  int
	}{
		{"it has not begun", "first", errBadLuck, tries, wire.ItemFailed, "old", 0},
		{"it is done in the end", "after replace", errBadLuck, tries, wire.ItemDone, "new", 1},
		{"it goes on with the next call", "after first", errBadLuck, tries, wire.ItemDone, "new", 1},
		{"nobody knows", "replace", errBadLuck, 100, wire.ItemFailed, "old", 1},
		// This answer has to say where the old file is.
		{"nobody knows, half an answer", "replace", ErrExists, 100, wire.ItemFailed, "old", 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				b.files.servers[here].put("a", "new")
				b.files.servers[there].put("a", "old")
				b.files.failing(test.call, test.times, test.err)
				tr := b.finish(b.create(wire.Replace, at(there, ""), at(here, "a")).ID)
				it := one(t, b.items(tr.ID, ""))
				if it.State != test.state || b.outside(there)["a"] != test.a || len(b.trashRows()) != test.rows {
					t.Errorf("got %+v, %+v, %v, %+v", it, it.Error, b.outside(there), b.trashRows())
				}
				b.accounts("old")
				b.clean(t)
				if test.times == tries {
					return
				}
				if row := b.trashRows()[0]; !row.unclear || !strings.Contains(it.Error.Message, "nobody knows") || !strings.Contains(it.Error.Message, row.place) {
					t.Errorf("got %+v, %+v", row, it.Error)
				}
				// The entry can still be there when the user tries again, and its place is not used once
				// more.
				b.files.set(func() { b.files.hook = nil })
				if _, err := b.Retry(t.Context(), tr.ID); err != nil {
					t.Fatal(err)
				}
				if tr = b.finish(tr.ID); tr.Files != (wire.FileCounts{Total: 1, Done: 1, Replaced: 1}) || len(b.trashRows()) != 2 {
					t.Errorf("tried again: %+v, %+v", tr.Files, b.trashRows())
				}
				b.accounts("old")
			})
		})
	}
}

// Somebody has emptied the trash by hand. The new file has the old place, and must not count as the old
// one that has never left it.
func TestOldVersionThatIsGone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.timeStep = 1
		b.files.servers[here].put("a", "new")
		v.put("a", "old")
		b.files.failing("after replace", 100, errBadLuck)
		b.finish(b.create(wire.Replace, at(there, ""), at(here, "a")).ID)
		entries := b.trash(there)
		if len(entries) != 1 || b.outside(there)["a"] != "new" {
			t.Fatalf("got %+v, %v", entries, b.outside(there))
		}
		b.files.set(func() { delete(v.files, entries[0].Place) })
		back, err := b.RestoreTrash(t.Context(), []string{entries[0].ID})
		if err != nil {
			t.Fatal(err)
		}
		if it := one(t, b.items(b.finish(back.ID).ID, "")); it.State != wire.ItemFailed || it.Error.Code != wire.CodePathNotFound || len(b.trash(there)) != 1 {
			t.Errorf("got %+v, %+v, %+v", it, it.Error, b.trash(there))
		}
	})
}

// The old file is in the trash, and the new one does not get the name, for whatever reason. As long as nothing has the
// name, the copy is not deleted, and the next try finishes it, also after a restart and however long it takes. What
// somebody else has given the name meanwhile goes to the trash too.
func TestCopyWithoutItsName(t *testing.T) {
	for _, vague := range []bool{false, true} { // as FTP, which never says that something is missing
		for _, end := range []string{"it works", "somebody makes the file", "crash"} {
			t.Run(fmt.Sprintf("%s vague=%v", end, vague), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					b := newBench(t)
					v := b.files.servers[there]
					v.vague, v.noHas = vague, vague
					b.files.servers[here].put("a", "new")
					v.put("a", "old")
					b.files.failing("second", 1000, errBadLuck)
					tr := b.create(wire.Replace, at(there, ""), at(here, "a"))
					time.Sleep(time.Hour)
					tr = b.get(tr.ID)
					if tr.State != wire.TransferWaiting || !strings.Contains(tr.Reason.Message, "the new version is complete") || !tr.Reason.Retryable {
						t.Errorf("got %s, %+v", tr.State, tr.Reason)
					}
					// Meanwhile nothing else says where the two files are.
					for _, place := range append(slices.Collect(maps.Keys(b.outside(there))), b.trashRows()[0].place) {
						if !strings.Contains(tr.Reason.Message, place) {
							t.Errorf("%s is not in the reason: %s", place, tr.Reason.Message)
						}
					}
					if n := b.files.count("upload c_1:a"); n != 1 || !slices.Contains(slices.Collect(maps.Values(b.outside(there))), "new") {
						t.Errorf("after %d uploads: %v", n, b.outside(there))
					}
					kept, rows := []string{"old"}, 1
					b.files.set(func() {
						if b.files.hook = nil; end == "somebody makes the file" {
							v.put("a", "made since")
							kept, rows = append(kept, "made since"), 2
						}
					})
					if end == "crash" {
						b.crash()
					}
					if tr = b.finish(tr.ID); tr.Files != (wire.FileCounts{Total: 1, Done: 1, Replaced: 1}) || !maps.Equal(b.outside(there), map[string]string{"a": "new"}) || len(b.trashRows()) != rows {
						t.Errorf("got %+v, %v, %+v", tr.Files, b.outside(there), b.trashRows())
					}
					b.accounts(kept...)
				})
			})
		}
	}
}

// The copy goes away while it waits for its name, or something changes it. Nothing can get the name from it any more, so
// the transfer ends, and its place is free for the next one.
func TestCopyWithoutItsNameIsLost(t *testing.T) {
	for _, vague := range []bool{false, true} {
		for _, what := range []string{"gone", "gone with everything else", "damaged", "gone, and cancelled"} {
			t.Run(fmt.Sprintf("%s vague=%v", what, vague), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					b := newBench(t)
					v := b.files.servers[there]
					v.vague, v.noHas = vague, vague
					// Nobody can take the old file back, because the server does not show it in the trash.
					v.relative, v.names.HidesLinks = map[string]string{"d/a": "d"}, true
					b.files.servers[here].put("d/a", "new")
					v.put("d/a", "old")
					b.files.failing("second", 1000, errBadLuck)
					tr := b.create(wire.Replace, at(there, ""), at(here, "d"))
					time.Sleep(time.Hour)
					copied := slices.Collect(maps.Keys(b.outside(there)))
					if tr = b.get(tr.ID); tr.State != wire.TransferWaiting || len(copied) != 1 {
						t.Fatalf("got %s, %v", tr.State, copied)
					}
					if what == "gone, and cancelled" {
						if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
							t.Fatal(err)
						}
					}
					b.files.set(func() {
						switch what {
						case "gone with everything else":
							v.rename("d", "elsewhere")
						case "damaged":
							v.files[copied[0]].text = "ne"
						default:
							delete(v.files, copied[0])
						}
					})
					time.Sleep(2 * time.Minute)
					tr = b.get(tr.ID)
					said := strings.Join(tr.Warnings, " ")
					if what != "gone, and cancelled" {
						said = b.reasons(tr.ID, wire.ItemFailed)["d/a"]
					}
					if left := b.outside(there); len(left) != 0 && what != "gone with everything else" {
						t.Errorf("%v is left", left)
					}
					row := b.trashRows()[0]
					if tr.Files.Failed != 1 || !row.unclear || !strings.Contains(said, row.place) || !strings.Contains(said, copied[0]) || strings.Contains(said, "complete") {
						t.Errorf("got %s, %+v, %+v: %s", tr.State, tr.Files, row, said)
					}
					if n := b.count("SELECT count(*) FROM uploads WHERE item <> 0"); n != 0 {
						t.Errorf("%d uploads are left", n)
					}
					b.files.set(func() { b.files.hook = nil })
					if tr = b.finish(b.create(wire.Replace, at(there, ""), at(here, "d")).ID); tr.Files.Failed != 0 || b.outside(there)["d/a"] != "new" {
						t.Errorf("the next copy: %+v, %v", tr.Files, b.outside(there))
					}
				})
			})
		}
	}
}

// The copy is no good any more, but the old version is in the trash. So the next try gives that its name back, and then the
// file is copied again.
func TestOldVersionInsteadOfTheCopy(t *testing.T) {
	for _, what := range []string{"gone", "damaged"} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			b.files.servers[here].put("a", "new")
			v.put("a", "old")
			b.files.failing("second", 1000, errBadLuck)
			b.files.failing("back", 1000, errBadLuck)
			tr := b.create(wire.Replace, at(there, ""), at(here, "a"))
			time.Sleep(time.Hour)
			b.files.set(func() {
				for path := range v.files {
					if v.files[path].text != "new" {
						continue
					}
					if v.files[path].text = "ne"; what == "gone" {
						delete(v.files, path)
					}
				}
			})
			b.files.failing("look c_1:.filebridge-trash/op/a", 1, errUnreachable) // which says nothing
			time.Sleep(time.Hour)
			tr = b.get(tr.ID)
			if tr.State != wire.TransferWaiting || strings.Contains(tr.Reason.Message, "complete") || !strings.Contains(tr.Reason.Message, b.trashRows()[0].place) {
				t.Errorf("%s: %s, %+v", what, tr.State, tr.Reason)
			}
			b.files.set(func() { b.files.hook = nil })
			if tr = b.finish(tr.ID); tr.Files != (wire.FileCounts{Total: 1, Done: 1, Replaced: 1}) || !maps.Equal(b.outside(there), map[string]string{"a": "new"}) {
				t.Errorf("%s: %+v, %v", what, tr.Files, b.outside(there))
			}
			b.accounts("old", "new")
		})
	}
}

// Just when somebody looks for such a copy, the disk of the target goes away, or there is no answer. Then the copy is not
// lost, and gets its name later.
func TestCopyWithoutItsNameIsNotLost(t *testing.T) {
	for _, isAway := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.below = newFake(there).servers[there]
			b.files.servers[here].put("a", "new")
			v.put("a", "old")
			v.relative, v.names.HidesLinks = map[string]string{"a": ""}, true // so only the copy counts
			b.files.failing("second", 1000, errBadLuck)
			tr := b.create(wire.Replace, at(there, ""), at(here, "a"))
			time.Sleep(time.Hour)
			isNext := false // the look for the copy comes after that for its name
			b.once("look c_1:a", func() {
				if isNext = true; isAway {
					v.swapDisk()
				}
			})
			b.files.before("has c_1:marker", func() error {
				if !isNext || isAway {
					return nil
				}
				isNext = false
				return errBadLuck
			})
			time.Sleep(time.Hour)
			if tr = b.get(tr.ID); tr.State != wire.TransferWaiting || (tr.Reason.Code == wire.CodePathNotFound) != isAway || strings.Contains(tr.Reason.Message, "is complete") == isAway {
				t.Errorf("away %v: %s, %+v", isAway, tr.State, tr.Reason)
			}
			b.files.set(func() {
				if b.files.hook = nil; isAway {
					v.swapDisk()
				}
			})
			if tr = b.finish(tr.ID); tr.Files != (wire.FileCounts{Total: 1, Done: 1, Replaced: 1}) || b.files.count("upload c_1:a") != 1 {
				t.Errorf("away %v: %+v", isAway, tr.Files)
			}
			b.accounts("old", "new")
		})
	}
}

// Whoever cancels such a transfer wants it to end. Then both versions stay where they are, and the warning says where.
func TestCancelACopyWithoutItsName(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put("a", "new")
		b.files.servers[there].put("a", "old")
		b.files.failing("second", 1000, errBadLuck)
		tr := b.create(wire.Replace, at(there, ""), at(here, "a"))
		time.Sleep(time.Hour)
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour)
		tr = b.get(tr.ID)
		left := b.outside(there)
		for path, text := range left {
			if text != "new" || len(tr.Warnings) != 1 || !strings.Contains(tr.Warnings[0], path) || !strings.Contains(tr.Warnings[0], b.trashRows()[0].place) {
				t.Errorf("%s has %q; %q", path, text, tr.Warnings)
			}
		}
		if n := b.count("SELECT count(*) FROM uploads"); n != 0 || len(left) != 1 || !b.trashRows()[0].unclear {
			t.Errorf("%d uploads are left; %v, %+v", n, left, b.trashRows())
		}
		if err := b.Remove(t.Context(), tr.ID); err != nil {
			t.Error(err)
		}
	})
}

// Somebody has taken the old file away in the middle of a replacement that has got no answers. Nothing has the name
// then, so the copy gets it.
func TestOldFileThatGoesInBetween(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put("a", "new")
		b.files.servers[there].put("a", "old")
		b.files.failing("first", 100, errBadLuck)
		calls := 0
		b.files.before("replace c_1:a", func() error {
			if calls++; calls == 4 { // the last look, after three tries
				b.files.set(func() { delete(b.files.servers[there].files, "a") })
			}
			return nil
		})
		tr := b.create(wire.Replace, at(there, ""), at(here, "a"))
		time.Sleep(time.Minute)
		for path := range b.outside(there) {
			if tr = b.get(tr.ID); tr.Reason == nil || !strings.Contains(tr.Reason.Message, path) || strings.Contains(tr.Reason.Message, "old version") {
				t.Errorf("%s is not in the reason, or something that is not there: %+v", path, tr.Reason)
			}
		}
		if tr = b.finish(tr.ID); tr.Files.Done != 1 || calls != 5 || b.outside(there)["a"] != "new" || b.files.count("upload c_1:a") != 1 {
			t.Errorf("got %+v, %v", tr.Files, b.outside(there))
		}
		b.accounts("new")
	})
}

// If the server refuses to put one file into the trash, the reason is what it has said about this file. Only an error
// that has none is about the connection.
func TestReasonOfARefusedReplacement(t *testing.T) {
	for _, test := range []struct {
		call string
		err  error
		want string
	}{
		{"first c_1:a", wire.Errorf(wire.CodeCannotMove, "it says so and so: %w", ErrCannotMove), "it says so and so"},
		{"upload c_1:a", wire.Errorf(wire.CodeCannotMove, "it says so and so: %w", ErrCannotMove), "it says so and so"},
		{"first c_1:a", ErrCannotMove, "this connection cannot put"},
	} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			for _, name := range []string{"a", "b"} {
				b.files.servers[here].put(name, "new "+name)
				b.files.servers[there].put(name, "old "+name)
			}
			b.files.failing(test.call, 100, test.err)
			tr := b.finish(b.create(wire.Replace, at(there, ""), at(here, "a"), at(here, "b")).ID)
			it := one(t, b.items(tr.ID, wire.ItemFailed))
			if it.Error.Code != wire.CodeCannotMove || !strings.Contains(it.Error.Message, test.want) || strings.Contains(it.Error.Message, "connection") != (test.err == ErrCannotMove) {
				t.Errorf("%s: got %+v", test.call, it.Error)
			}
			if got := b.outside(there); got["a"] != "old a" || got["b"] != "new b" {
				t.Errorf("%s: got %v", test.call, got)
			}
			b.accounts("old a", "old b")
		})
	}
}

// The answer to a rename comes too late, or never. Nothing is done before the server has come to its end,
// and to wait for that costs no attempt.
func TestLateReplace(t *testing.T) {
	for _, step := range []string{"first", "second", "back"} {
		for _, late := range []time.Duration{time.Second, time.Minute, time.Hour} {
			for _, cancel := range []bool{false, true} {
				synctest.Test(t, func(t *testing.T) {
					b := newBench(t)
					v := b.files.servers[there]
					b.files.servers[here].put("a", "new")
					v.put("a", "old")
					if step == "back" {
						b.files.failing("second", 1, &Refused{Err: wire.Errorf(wire.CodeInUse, "somebody has it open")})
					}
					var hasBegun atomic.Bool
					v.lateStep = func(now string) time.Duration {
						if now != step || !hasBegun.CompareAndSwap(false, true) {
							return 0
						}
						return late
					}
					tr := b.create(wire.Replace, at(there, ""), at(here, "a"))
					for !hasBegun.Load() { // a slow disk can need longer for the plan than for one look
						time.Sleep(time.Millisecond)
					}
					if cancel {
						if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
							t.Fatal(err)
						}
					}
					time.Sleep(late + 2*longestPause)
					tr = b.get(tr.ID)
					it := one(t, b.items(tr.ID, ""))
					want, state := "new", wire.ItemDone
					if cancel && step == "back" {
						want, state = "old", wire.ItemCancelled
					}
					if got := b.outside(there)["a"]; got != want || it.State != state || it.Attempts != 0 || len(tr.Warnings) != 0 {
						t.Errorf("%s, %v, cancelled %v: a has %q; %+v, %+v, %q", step, late, cancel, got, it, it.Error, tr.Warnings)
					}
					b.accounts("old")
				})
			}
		}
	}
}

// A cancellation replaces nothing any more, unless the old file is on its way already. Then the new one gets
// the name, because nothing else would have it.
func TestCancelReplace(t *testing.T) {
	for _, test := range []struct {
		call    string // at which the user cancels
		offline bool   // the server is away then
		a       string
	}{
		{"look c_1:a", false, "old"},
		{"trash c_1", false, "old"},
		{"put c_1:a", false, "old"},
		{"after upload c_1:a", false, "old"},
		{"has local", false, "old"}, // the copy is proven, and nothing has happened to the old file
		{"has local", true, "old"},
		{"replace c_1:a", false, "new"}, // from here on it is too late, unless a look says that nothing has happened
		{"first c_1:a", true, "old"},
		{"after first c_1:a", false, "new"},
		{"after first c_1:a", true, "new"},
		{"second c_1:a", true, "new"},
		{"after second c_1:a", true, "new"},
	} {
		for _, crash := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s offline=%v crash=%v", test.call, test.offline, crash), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					b := newBench(t)
					v := b.files.servers[there]
					b.files.servers[here].put("a", "new")
					v.put("a", "old")
					reached, goOn, isDone := make(chan bool), make(chan bool), false
					b.files.before(test.call, func() error {
						b.files.mu.Lock()
						first := !isDone
						isDone = true
						b.files.mu.Unlock()
						if !first {
							return nil
						}
						reached <- true
						<-goOn
						if test.offline || crash {
							return errUnreachable
						}
						return nil
					})
					tr := b.create(wire.Replace, at(there, ""), at(here, "a"))
					<-reached
					if test.offline {
						b.files.set(func() { v.down = errUnreachable })
					}
					if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
						t.Fatal(err)
					}
					goOn <- true
					if crash {
						b.crash()
					}
					time.Sleep(time.Hour)
					b.files.set(func() { v.down = nil })
					time.Sleep(2 * longestPause)
					tr = b.get(tr.ID)
					it := one(t, b.items(tr.ID, ""))
					a, want := test.a, wire.ItemCancelled
					if crash && test.call == "replace c_1:a" {
						a = "old" // the call has done nothing
					}
					if a == "new" {
						want = wire.ItemDone
					}
					if got := b.outside(there)["a"]; got != a || it.State != want || tr.State != wire.TransferCancelled || len(tr.Warnings) != 0 {
						t.Errorf("a has %q; %s, %+v, %+v, %q", got, tr.State, it, it.Error, tr.Warnings)
					}
					if tr.Files.Replaced != tr.Files.Done || len(b.trashRows()) != int(tr.Files.Done) {
						t.Errorf("got %+v, %+v", tr.Files, b.trashRows())
					}
					b.accounts("old")
					b.tidied()
				})
			})
		}
	}
}

// A step has made the folder in the trash and was interrupted, or has got no answer. The next one does not know
// it, and removes it all the same if nothing comes there.
func TestFolderOfAnInterruptedReplacement(t *testing.T) {
	for _, test := range []struct {
		name string
		call string // which gets no answer
		then func(b *bench, id string)
	}{
		{"cancelled at once", "put c_1:a", func(b *bench, id string) { b.Cancel(b.t.Context(), id) }},
		{"cancelled before the next attempt", "put c_1:a", func(b *bench, id string) {
			b.Pause(b.t.Context(), id)
			time.Sleep(time.Minute)
			b.Cancel(b.t.Context(), id)
		}},
		{"newer by now", "put c_1:a", func(b *bench, id string) {
			b.files.set(func() { b.files.servers[there].putAt("a", "old", time.Unix(9500, 0)) })
		}},
		{"nothing has the name any more", "put c_1:a", func(b *bench, id string) {
			b.files.set(func() { delete(b.files.servers[there].files, "a") })
		}},
		{"no answer about the folder, and newer by now", "after trash", func(b *bench, id string) {
			b.files.set(func() { b.files.servers[there].putAt("a", "old", time.Unix(9500, 0)) })
		}},
		{"no answer about the folder, and nothing has the name any more", "after trash", func(b *bench, id string) {
			b.files.set(func() { delete(b.files.servers[there].files, "a") })
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				v := b.files.servers[there]
				v.timeStep = time.Second
				b.files.servers[here].putAt("a", "new", time.Unix(9000, 0))
				v.putAt("a", "old", time.Unix(5000, 0))
				b.files.failing(test.call, 1, errUnreachable)
				tr := b.create(wire.Update, at(there, ""), at(here, "a"))
				time.Sleep(time.Second)
				test.then(b, tr.ID)
				time.Sleep(time.Hour)
				if tr = b.get(tr.ID); tr.State != wire.TransferFinished && tr.State != wire.TransferCancelled || tr.Files.Failed != 0 {
					t.Errorf("it is %s, %+v", tr.State, tr.Files)
				}
				b.accounts()
				b.tidied()
			})
		})
	}
}

// As long as an old file is on its way, the transfer cannot be removed: nobody would know the disk of its
// target any more. The disk below can have the same files, from an earlier copy, and looks as if all was
// done.
func TestRemoveDuringReplace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.below = newFake(there).servers[there]
		v.below.put("a", "new")
		b.files.servers[here].put("a", "new")
		v.put("a", "old")
		b.files.before("after first", func() error {
			b.files.set(func() { v.down = errUnreachable })
			return errUnreachable
		})
		tr := b.create(wire.Replace, at(there, ""), at(here, "a"))
		time.Sleep(time.Minute)
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(longestPause) // the server does not answer the next look either
		place := b.trashRows()[0].place
		var temporary string
		b.files.set(func() {
			for path, d := range v.files {
				if d.text == "new" {
					temporary = path
				}
			}
		})
		if tr = b.get(tr.ID); len(tr.Warnings) != 1 || !strings.Contains(tr.Warnings[0], place) || !strings.Contains(tr.Warnings[0], temporary) {
			t.Errorf("the warnings are %q", tr.Warnings)
		}
		if what, err := b.Unfinished(t.Context(), there); err != nil || !strings.Contains(what, place) {
			t.Errorf("unfinished is %q, %v", what, err)
		}
		if e := wantCode(t, b.Remove(t.Context(), tr.ID), wire.CodeInUse); !strings.Contains(e.Message, place) || !strings.Contains(e.Message, temporary) {
			t.Errorf("got %v", e)
		}
		if entries := b.trash(there); len(entries) != 0 {
			t.Errorf("nobody knows yet that something is in the trash: %+v", entries)
		}
		b.files.set(func() { v.swapDisk(); v.down = nil })
		time.Sleep(time.Hour)
		if b.outside(there)["a"] != "new" || len(b.trash(there)) != 0 {
			t.Errorf("on the disk below: %v", b.outside(there))
		}
		b.files.set(v.swapDisk)
		time.Sleep(time.Hour)
		if tr = b.get(tr.ID); b.outside(there)["a"] != "new" || len(b.trash(there)) != 1 || tr.Files.Replaced != 1 || len(tr.Warnings) != 0 {
			t.Errorf("after the disk came back: %v, %+v, %q", b.outside(there), tr.Files, tr.Warnings)
		}
		b.accounts("old")
		if err := b.Remove(t.Context(), tr.ID); err != nil {
			t.Error(err)
		}
	})
}

// It was cancelled between the two renames, and the file by which the transfer knows its target folder is
// gone. Nobody can say any more that this was on purpose. The two files of the replacement are found nowhere
// else, so they do as well, and the name gets its file.
func TestCancelReplaceWithoutTheMarker(t *testing.T) {
	for _, call := range []string{"first", "after first", "after second"} {
		for _, pause := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s pause=%v", call, pause), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					b := newBench(t)
					v := b.files.servers[there]
					b.files.servers[here].put("a", "new")
					v.put("t/a", "old")
					b.files.failing(call, 1, errUnreachable)
					b.once(call, func() { delete(v.files, v.marker()) })
					tr := b.create(wire.Replace, at(there, "t"), at(here, "a"))
					time.Sleep(10 * time.Minute)
					if got := b.get(tr.ID); got.State != wire.TransferWaiting || got.Reason.Code != wire.CodePathNotFound {
						t.Fatalf("it is %s, %+v", got.State, got.Reason)
					}
					if pause {
						if _, err := b.Pause(t.Context(), tr.ID); err != nil {
							t.Fatal(err)
						}
					}
					if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
						t.Fatal(err)
					}
					time.Sleep(time.Hour)
					want, kept := "new", 1
					if call == "first" {
						want, kept = "old", 0
					}
					if got := b.outside(there)["t/a"]; got != want || len(b.trash(there)) != kept {
						t.Errorf("a has %q, and the trash %+v", got, b.trash(there))
					}
					if n := b.count("SELECT count(*) FROM trash WHERE upload <> 0 OR id IN (SELECT id FROM doubts)"); n != 0 {
						t.Error("nobody knows yet what has happened")
					}
					if err := b.Remove(t.Context(), tr.ID); err != nil {
						t.Error(err)
					}
					time.Sleep(time.Hour)
					b.accounts("old")
					b.finish(b.remove(at(there, "t")).ID)
				})
			})
		}
	}
}

// The target folder never comes back, and the transfer was cancelled. Only the user can know that, and says so
// by taking the transfer from the list. Then the old version is in the list of the trash, and something else can go
// to the same place.
func TestReplaceAtALostTarget(t *testing.T) {
	for _, test := range []struct {
		name string
		call string // after which the folder is lost
		lose func(v *server)
		a    string // what has the name in the new folder
	}{
		{"another disk is mounted there", "replace", func(v *server) { v.swapDisk() }, ""},
		{"another disk after the first rename", "after first", func(v *server) { v.swapDisk() }, ""},
		{"another folder", "after first", func(v *server) { v.rename("usb/t", "usb/elsewhere"); v.put("usb/t/", "") }, ""},
		{"no folder", "after first", func(v *server) { v.rename("usb/t", "usb/elsewhere") }, ""},
		{"somebody has deleted all *.partial", "first", func(v *server) {
			maps.DeleteFunc(v.files, func(path string, _ *data) bool { return strings.HasSuffix(path, ".partial") })
		}, "old"},
	} {
		for _, isServer := range []bool{false, true} {
			if test.name == "no folder" && !isServer {
				continue // this computer says that the right disk is there, so nobody waits
			}
			t.Run(fmt.Sprintf("%s server=%v", test.name, isServer), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					b := newBench(t)
					v := b.mountDisk()
					if isServer {
						v.sayNothing()
					}
					b.files.servers[here].put("a", "new")
					v.put("usb/t/a", "old")
					v.below.put("usb/t/", "")
					b.files.failing(test.call, 1, errUnreachable)
					b.once(test.call, func() { test.lose(v) })
					tr := b.create(wire.Replace, at(there, "usb/t"), at(here, "a"))
					time.Sleep(time.Minute)
					if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
						t.Fatal(err)
					}
					time.Sleep(time.Hour)
					again := wire.NewTransfer{Sources: wire.Sources(at(here, "a")), Target: new(at(there, "usb/t")), OnConflict: wire.Replace}
					_, err := b.Create(t.Context(), again)
					if e := wantCode(t, err, wire.CodeInUse); !strings.Contains(e.Message, "warnings") {
						t.Errorf("got %v", e)
					}
					if tr = b.get(tr.ID); !slices.ContainsFunc(tr.Warnings, func(w string) bool { return strings.Contains(w, "remove the transfer from the list") }) {
						t.Errorf("nobody says what helps: %q", tr.Warnings)
					}
					if err := b.Remove(t.Context(), tr.ID); err != nil {
						t.Fatal(err)
					}
					time.Sleep(time.Hour)
					entries := b.trash(there)
					if len(entries) != 1 || entries[0].Path != "usb/t/a" || !b.trashRows()[0].unclear || b.count("SELECT count(*) FROM uploads") != 0 {
						t.Errorf("the trash has %+v, %+v", entries, b.trashRows())
					}
					if got := b.outside(there)["usb/t/a"]; got != test.a {
						t.Errorf("a has %q", got)
					}
					if test.name == "no folder" {
						b.files.set(func() { v.put("usb/t/", "") })
					}
					tr, err = b.Create(t.Context(), again)
					if err != nil {
						t.Fatal(err)
					}
					if tr = b.finish(tr.ID); tr.Files.Done != 1 || b.outside(there)["usb/t/a"] != "new" {
						t.Errorf("got %+v, %v", tr.Files, b.outside(there))
					}
				})
			})
		}
	}
}

// The user takes such a transfer from the list when the server does not answer, and then everything comes back. Nothing has
// the name, so the copy is still there, and so is the old version.
func TestLostTargetThatComesBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		b.files.servers[here].put("a", "new")
		v.put("t/a", "old")
		b.files.failing("second", 1000, errBadLuck)
		tr := b.create(wire.Replace, at(there, "t"), at(here, "a"))
		time.Sleep(time.Hour)
		b.files.set(func() { v.rename("t", "elsewhere") })
		time.Sleep(time.Minute)
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour)
		b.files.set(func() { v.down = errUnreachable })
		if err := b.Remove(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour)
		b.files.set(func() {
			v.down, b.files.hook = nil, nil
			v.rename("elsewhere", "t")
		})
		time.Sleep(time.Hour)
		rows := b.trashRows()
		if got := slices.Collect(maps.Values(b.outside(there))); !slices.Equal(got, []string{"new"}) || len(rows) != 1 || !rows[0].unclear || v.files[rows[0].place] == nil {
			t.Errorf("got %q, %+v", got, rows)
		}
		if n := b.count("SELECT count(*) FROM uploads"); n != 0 {
			t.Errorf("%d uploads are left", n)
		}
	})
}

// One file is between its two renames and others are half copied when the connection is deleted with force.
// The text before that names the one that has no file now, and its place stays in the warnings.
func TestDeleteTheConnectionDuringReplace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		source, v := b.files.servers[here], b.files.servers[there]
		for _, name := range []string{"1", "2", "3"} {
			source.put("d/"+name, "large")
			b.files.before("put c_1:d/"+name, func() error { time.Sleep(5 * time.Second); return errUnreachable })
		}
		source.put("d/4", "small") // after which it is the turn of the last one
		source.put("d/z", "new")
		v.put("d/z", "old")
		b.files.before("after first c_1:d/z", func() error {
			time.Sleep(3 * time.Second)
			b.files.set(func() { v.down = errUnreachable })
			return errUnreachable
		})
		tr := b.create(wire.Replace, at(there, ""), at(here, "d"))
		time.Sleep(6 * time.Second)
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		place := b.trashRows()[0].place
		if what, err := b.Unfinished(t.Context(), there); err != nil || !strings.Contains(what, place) {
			t.Errorf("unfinished is %q, %v", what, err)
		}
		b.files.set(func() { delete(b.files.servers, there) })
		if err := b.ForgetTrash(t.Context(), there); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			tr = b.get(tr.ID)
			names := func(w string) bool {
				return strings.Contains(w, "whether") && strings.Contains(w, place) && strings.Contains(w, "for the new one, which is complete")
			}
			if !slices.ContainsFunc(tr.Warnings, names) || strings.Contains(strings.Join(tr.Warnings, " "), "before") {
				t.Errorf("the warnings are %q", tr.Warnings)
			}
			if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Source.Path != "d/z" || !strings.Contains(it.Error.Message, place) {
				t.Errorf("got %+v, %+v", it, it.Error)
			}
			time.Sleep(time.Hour)
		}
		if n := b.count("SELECT count(*) FROM uploads") + len(b.trashRows()); n != 0 {
			t.Errorf("%d rows are left", n)
		}
	})
}

// The text about a complete copy that replaces nothing any more must not promise the opposite.
func TestPendingWithoutReplacement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		b.files.servers[here].put("a", "new")
		v.put("a", "old")
		// Somebody removes the folder in the trash, and then the server is away before there is another one.
		b.once("replace", func() {
			maps.DeleteFunc(v.folders, func(path string, _ bool) bool { return isInTrash(path) })
			hook := b.files.hook
			b.files.hook = func(ctx context.Context, call string) error {
				if strings.HasPrefix(call, "trash") {
					b.files.set(func() { v.down = errUnreachable })
				}
				return hook(ctx, call)
			}
		})
		tr := b.create(wire.Replace, at(there, ""), at(here, "a"))
		time.Sleep(time.Minute)
		if n := b.count("SELECT count(*) FROM uploads WHERE item <> 0 AND receipt IS NOT NULL"); n != 1 || len(b.trashRows()) != 0 {
			t.Fatalf("%d uploads are complete, and the trash has %+v", n, b.trashRows())
		}
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		if tr = b.get(tr.ID); len(tr.Warnings) != 1 || !strings.Contains(tr.Warnings[0], "cancelled before") {
			t.Errorf("the warnings are %q", tr.Warnings)
		}
		if err := b.Remove(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		// Without its transfer, nobody knows that it was cancelled.
		if what, err := b.Unfinished(t.Context(), there); err != nil || !strings.Contains(what, "or it is deleted if something else has that") {
			t.Errorf("got %q, %v", what, err)
		}
		b.files.set(func() { v.down = nil; b.files.hook, b.files.calls = nil, nil })
		time.Sleep(time.Hour)
		b.accounts("old")
		if b.outside(there)["a"] != "old" || b.files.count("trash")+b.files.count("replace") != 0 {
			t.Errorf("got %v after %q", b.outside(there), b.files.calls)
		}
	})
}

// The engine can end in the middle of a look at the database. What it has read until then must not be taken for all: without its
// row in the trash, the copy of a cancelled transfer would be deleted, although the old file has gone there already.
func TestReplacementThatIsReadInPart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put("a", "new")
		b.files.servers[there].put("a", "old")
		b.files.failing("second", 1000, errBadLuck)
		tr := b.create(wire.Replace, at(there, ""), at(here, "a"))
		time.Sleep(time.Minute)
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		var u upload
		err := b.db.Read(t.Context(), func(tx *sql.Tx) (err error) {
			u, err = scanUpload(tx.QueryRow("SELECT " + uploadColumns + " FROM uploads WHERE item <> 0"))
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		b.exec("UPDATE trash SET mtime = 'no time'") // so the transfer can be read, and this row cannot
		if row, now, err := b.beginReplace(&run{}, transfer{n: u.transfer}, item{n: u.item}, u); err == nil || row.n != 0 || now.n != 0 || now.state != "" {
			t.Errorf("got the row %+v and the transfer %+v, %v", row, now, err)
		}
		b.exec("UPDATE trash SET mtime = NULL")
		b.files.set(func() { b.files.hook = nil })
		time.Sleep(time.Hour)
		if got := b.outside(there); got["a"] != "new" {
			t.Errorf("got %v", got)
		}
		b.accounts("old")
	})
}

// A complete copy waits for its name, which nothing has. Whoever has removed the reason does not wait for the next try.
func TestResumeWhileTheNameIsFree(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put("a", "new")
		b.files.servers[there].put("a", "old")
		b.files.failing("second", 1000, errBadLuck)
		tr := b.create(wire.Replace, at(there, ""), at(here, "a"))
		time.Sleep(3 * time.Minute)
		for n := b.files.count("replace"); b.files.count("replace") == n; {
			time.Sleep(time.Second)
		}
		b.files.set(func() { b.files.hook = nil })
		if _, err := b.Resume(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		begin := time.Now()
		if tr = b.finish(tr.ID); tr.Files.Replaced != 1 || time.Since(begin) > 5*time.Second {
			t.Errorf("got %+v after %s", tr.Files, time.Since(begin))
		}
	})
}

// It was cancelled, and then the server says why the copy cannot get the name. The old file has it, and
// nothing has failed: nobody wants the copy any more.
func TestRefusedAfterACancellation(t *testing.T) {
	for _, test := range []struct {
		lost, call string // the call without an answer, and the one after the cancellation
		answer     error
		times      int
	}{
		{"after first", "second", &Refused{Err: wire.Errorf(wire.CodeRemoteDenied, "nobody may write here"), Lasting: true}, 1},
		{"first", "replace", wire.Errorf(wire.CodeChanged, "it is not a file any more"), 1},
		{"first", "replace", errBadLuck, 1},
		{"first", "replace", errBadLuck, 2}, // the last look says that nothing has happened
	} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			b.files.servers[here].put("a", "new")
			b.files.servers[there].put("a", "old")
			b.files.failing(test.lost, 1, errBadLuck)
			tr := b.create(wire.Replace, at(there, ""), at(here, "a"))
			time.Sleep(time.Second)
			if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			b.files.failing(test.call, test.times, test.answer)
			time.Sleep(time.Hour)
			if it := one(t, b.items(tr.ID, "")); it.State != wire.ItemCancelled {
				t.Errorf("%v: %+v, %+v", test.answer, it, it.Error)
			}
			b.accounts("old")
			b.wantAll(there, map[string]string{"a": "old", ".filebridge-trash/": ""})
		})
	}
}

// Two attempts have failed, and the third copy is complete when the user cancels. If that is damaged, nothing has
// failed for the third time: nobody wants it any more.
func TestDamagedAfterACancellation(t *testing.T) {
	for rule, call := range map[string]string{wire.KeepBoth: "commit", wire.Replace: "replace"} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			b.files.servers[here].put("a", "new")
			if rule == wire.Replace {
				v.put("a", "old")
			}
			b.files.failing("put", 2, errBadLuck)
			b.files.failing(call, 1, errUnreachable)
			tr := b.create(rule, at(there, ""), at(here, "a"))
			b.until(tr.ID, "complete", func(tr wire.Transfer) bool { return b.files.count(call) == 1 })
			if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			b.files.set(func() { v.damage("new") })
			time.Sleep(time.Hour)
			if it := one(t, b.items(tr.ID, "")); it.State != wire.ItemCancelled || b.get(tr.ID).Files.Failed != 0 {
				t.Errorf("%s: %+v, %+v", rule, it, it.Error)
			}
			if rule == wire.Replace {
				b.accounts("old")
			}
		})
	}
}

// The disk below that of the target has the same files, and somebody has made the folder in the trash there
// too. So the server says that everything is done, and only the marker tells that it is not.
func TestReplacedOnTheWrongDisk(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.below = newFake(there).servers[there]
		v.below.put("a", "new")
		b.files.servers[here].put("a", "new")
		v.put("a", "old")
		b.once("replace", func() {
			maps.Copy(v.below.folders, v.folders)
			v.swapDisk()
		})
		tr := b.create(wire.Replace, at(there, ""), at(here, "a"))
		time.Sleep(time.Hour)
		if tr = b.get(tr.ID); tr.State != wire.TransferWaiting || tr.Files.Done != 0 || b.trashRows()[0].upload == 0 {
			t.Errorf("without the disk: %s, %+v, %+v", tr.State, tr.Files, b.trashRows())
		}
		b.files.set(v.swapDisk)
		if tr = b.finish(tr.ID); tr.Files != (wire.FileCounts{Total: 1, Done: 1, Replaced: 1}) {
			t.Errorf("got %+v", tr.Files)
		}
		b.accounts("old", "new")
	})
}

// The other disk is there only for the one call that replaces the file, and nobody sees that afterwards. Its answer
// must not take the old file from the list of the trash.
func TestWrongDiskForOneCall(t *testing.T) {
	for _, below := range []string{"new", "something else"} { // from an earlier copy
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.below = newFake(there).servers[there]
			v.below.put("a", below)
			b.files.servers[here].put("a", "new")
			v.put("a", "old")
			calls := 0
			b.files.before("replace", func() error {
				b.files.mu.Lock()
				defer b.files.mu.Unlock()
				if calls++; calls == 2 {
					maps.Copy(v.below.folders, v.folders)
					v.swapDisk()
				}
				return nil
			})
			b.files.before("has c_1:marker", func() error {
				b.files.set(func() {
					if v.swaps == 1 {
						v.swapDisk()
					}
				})
				return nil
			})
			b.files.failing("after first", 1, errUnreachable)
			tr := b.finish(b.create(wire.Replace, at(there, ""), at(here, "a")).ID)
			if tr.Files != (wire.FileCounts{Total: 1, Done: 1, Replaced: 1}) || v.swaps != 2 {
				t.Errorf("%q: %+v after %d changes of the disk", below, tr.Files, v.swaps)
			}
			b.accounts("old", "new")
		})
	}
}

// Somebody gives the target folder another name for a while. Nobody can find out anything meanwhile, and
// nothing has failed.
func TestReplaceWithoutTheTargetFolder(t *testing.T) {
	for _, test := range []struct {
		call   string
		answer error
	}{
		{"replace", errBadLuck}, {"first", errBadLuck}, {"after first", errBadLuck}, {"after second", errBadLuck},
		// Then the next try begins with the folder in the trash.
		{"first", &Refused{Err: wire.Errorf(wire.CodeInUse, "somebody has it open")}},
	} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.mountDisk()
			b.files.servers[here].put("a", "new")
			v.put("usb/backup/a", "old")
			isGone := false
			b.files.before(test.call, func() error {
				b.files.mu.Lock()
				defer b.files.mu.Unlock()
				if !isGone {
					isGone = true
					v.rename("usb/backup", "usb/elsewhere")
					return test.answer
				}
				return nil
			})
			tr := b.create(wire.Replace, at(there, "usb/backup"), at(here, "a"))
			time.Sleep(time.Hour)
			if tr = b.get(tr.ID); tr.State != wire.TransferWaiting || tr.Reason.Code != wire.CodePathNotFound || tr.Files.Failed != 0 {
				t.Errorf("%+v: without the folder: %s, %+v, %+v", test, tr.State, tr.Reason, tr.Files)
			}
			b.files.set(func() { v.rename("usb/elsewhere", "usb/backup") })
			if tr = b.finish(tr.ID); tr.Files != (wire.FileCounts{Total: 1, Done: 1, Replaced: 1}) {
				t.Errorf("%+v: %+v, %q", test, tr.Files, b.reasons(tr.ID, wire.ItemFailed))
			}
			b.accounts("old", "new")
		})
	}
}

// The user cancels while the server makes the folder in the trash, right before the old file would go there.
func TestCancelAtTheLastMoment(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		b.files.servers[here].put("a", "new")
		v.put("a", "old")
		b.once("replace", func() {
			maps.DeleteFunc(v.folders, func(path string, _ bool) bool { return isInTrash(path) })
		})
		reached, goOn := make(chan bool), make(chan bool)
		b.files.before("trash", func() error {
			if b.files.count("trash") == 2 {
				reached <- true
				<-goOn
			}
			return nil
		})
		tr := b.create(wire.Replace, at(there, ""), at(here, "a"))
		<-reached
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		goOn <- true
		time.Sleep(time.Hour)
		if n := b.files.count("replace"); n != 1 || b.outside(there)["a"] != "old" || len(b.trashRows()) != 0 {
			t.Errorf("%d calls, %v, %+v", n, b.outside(there), b.trashRows())
		}
		b.accounts("old")
	})
}

// A complete upload gets its name also during a pause, as every copy.
func TestPauseReplace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put("a", "new")
		b.files.servers[there].put("a", "old")
		b.files.failing("replace", 1, errUnreachable)
		tr := b.create(wire.Replace, at(there, ""), at(here, "a"))
		time.Sleep(time.Second)
		if _, err := b.Pause(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		if tr = b.get(tr.ID); tr.State != wire.TransferPaused || tr.Files.Replaced != 1 || b.outside(there)["a"] != "new" {
			t.Errorf("got %s, %+v", tr.State, tr.Files)
		}
		if _, err := b.Resume(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		b.finish(tr.ID)
		b.accounts("old")
	})
}

// Somebody has removed the empty folder in the trash while other files were copied.
func TestFolderInTheTrashGoes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		b.files.servers[here].put("d/a", "new")
		v.put("d/a", "old")
		b.once("replace", func() {
			maps.DeleteFunc(v.folders, func(path string, _ bool) bool { return isInTrash(path) })
		})
		tr := b.finish(b.create(wire.Replace, at(there, ""), at(here, "d")).ID)
		if it := one(t, b.items(tr.ID, "")); it.State != wire.ItemDone || tr.Files.Replaced != 1 || b.files.count("replace") != 2 {
			t.Errorf("got %+v, %+v after %d calls", it, it.Error, b.files.count("replace"))
		}
		b.accounts("old")
	})
}

// A relative link leads nowhere in the trash. A server that does not show it there cannot prove that it is
// not there, so the list has it.
func TestReplacedLinkThatNobodySees(t *testing.T) {
	for _, test := range []struct{ hidesLinks, isRefusing bool }{{false, false}, {true, false}, {false, true}, {true, true}} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			b.files.servers[here].put("a", "new")
			v.put("a", "what the link leads to")
			v.relative, v.names.HidesLinks, v.isRefusing = map[string]string{"a": ""}, test.hidesLinks, test.isRefusing
			if test.isRefusing { // that is no contradiction
				b.files.before("has c_1:.filebridge-trash/op/a", func() error { return errBadLuck })
			}
			tr := b.finish(b.create(wire.Replace, at(there, ""), at(here, "a")).ID)
			if !test.hidesLinks && !test.isRefusing { // then nothing is there
				if len(b.trashRows()) != 0 || tr.Files != (wire.FileCounts{Total: 1, Done: 1}) || len(tr.Warnings) != 0 {
					t.Errorf("got %+v, %q, %+v", tr.Files, tr.Warnings, b.trashRows())
				}
				return
			}
			rows := b.trashRows()
			if len(rows) != 1 || !rows[0].unclear || tr.Files.Replaced != 1 || len(tr.Warnings) != 1 || !strings.Contains(tr.Warnings[0], rows[0].place) {
				t.Errorf("got %+v, %q, %+v", tr.Files, tr.Warnings, rows)
			}
			b.accounts("new")
		})
	}
}

// Somebody deletes the old file during the upload. Nothing was replaced then, also where a link in the trash could be
// hidden.
func TestOldFileGoesDuringTheUpload(t *testing.T) {
	for _, hidesLinks := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			b.files.servers[here].put("a", "new")
			v.put("a", "old")
			v.names.HidesLinks = hidesLinks
			b.once("after upload c_1:a", func() { delete(v.files, "a") })
			tr := b.finish(b.create(wire.Replace, at(there, ""), at(here, "a")).ID)
			if tr.Files != (wire.FileCounts{Total: 1, Done: 1}) || len(tr.Warnings) != 0 || len(b.trashRows()) != 0 || b.outside(there)["a"] != "new" {
				t.Errorf("hides links: %v: %+v, %q, %+v, %v", hidesLinks, tr.Files, tr.Warnings, b.trashRows(), b.outside(there))
			}
		})
	}
}

// What Replace wants to tell the user becomes a warning.
func TestWarningOfReplace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put("a", "new")
		b.files.servers[there].put("a", "old")
		b.files.servers[there].warning = "The new file has other rights."
		tr := b.finish(b.create(wire.Replace, at(there, ""), at(here, "a")).ID)
		if !slices.Equal(tr.Warnings, []string{"The new file has other rights."}) || tr.Files.Replaced != 1 {
			t.Errorf("got %+v, %q", tr.Files, tr.Warnings)
		}
	})
}

// Only a copy replaces, and nothing that it has still to read.
func TestRefusedReplace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		for _, test := range []struct {
			target  wire.Location
			sources []wire.Location
			field   string
		}{
			{at(there, ""), []wire.Location{at(here, "new/docs"), at(there, "docs/x")}, "sources"},
			{at(there, ""), []wire.Location{at(there, "Docs"), at(here, "new/docs")}, "sources"},
			{at(there, "t"), []wire.Location{at(here, ""), at(there, "t/x")}, "sources"},
			// It has another folder of its own name in it, perhaps.
			{at(there, ""), []wire.Location{at(there, "site/site")}, "sources"},
			{at(there, ""), []wire.Location{at(there, "Site/a/site")}, "sources"},
			{at(there, "t"), []wire.Location{at(there, "t/x")}, ""},
			{at(there, ""), []wire.Location{at(here, "new/docs"), at(there, "documents/x")}, ""},
			{at(there, "t"), []wire.Location{at(there, "docs"), at(there, "docs/x")}, ""},
			{at(there, ""), []wire.Location{at(here, "one/x"), at(here, "two/x")}, ""},
		} {
			for _, rule := range []string{wire.Replace, wire.Update, wire.KeepBoth} {
				n := wire.NewTransfer{Sources: wire.Sources(test.sources...), Target: &test.target, OnConflict: rule}
				tr, err := b.Create(t.Context(), n)
				if test.field == "" || rule == wire.KeepBoth {
					if err != nil {
						t.Errorf("%v to %v with %s: %v", test.sources, test.target, rule, err)
						continue
					}
					b.finish(tr.ID)
					continue
				}
				if e := wantCode(t, err, wire.CodeBadRequest); e.Details == nil || e.Details.Field != test.field {
					t.Errorf("%v to %v with %s: %v, %+v", test.sources, test.target, rule, e, e.Details)
				}
			}
		}
		for _, rule := range []string{wire.Replace, wire.Update} {
			_, err := b.Create(t.Context(), wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at(there, "a")), Target: new(at(there, "t")), OnConflict: rule})
			if e := wantCode(t, err, wire.CodeBadRequest); e.Details == nil || e.Details.Field != "on_conflict" {
				t.Errorf("a move with %s: %v", rule, err)
			}
		}
	})
}

// As a safety net, a start of the engine lists every old file that no upload is about any more.
func TestReplacementWithoutItsUpload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put("a", "new")
		b.files.servers[there].put("a", "old")
		b.files.before("after first", func() error {
			b.files.set(func() { b.files.servers[there].down = errUnreachable })
			return errUnreachable
		})
		b.create(wire.Replace, at(there, ""), at(here, "a"))
		time.Sleep(time.Second)
		b.prepare = func() { b.exec("DELETE FROM uploads") }
		b.crash()
		if entries := b.trash(there); len(entries) != 1 || !entries[0].Replaced || !b.trashRows()[0].unclear {
			t.Errorf("the trash has %+v", entries)
		}
	})
}

// exec changes the database behind the back of the queue.
func (b *bench) exec(query string, args ...any) {
	b.t.Helper()
	if err := b.db.Write(context.Background(), func(tx *sql.Tx) error { return exec(tx, sqlf(query, args...)) }); err != nil {
		b.t.Fatal(err)
	}
}

// TestReplaceWithoutTheDisk takes the disk of the target away at every call, for an hour. The disk below has
// the same files as the source, from an earlier copy, so it looks there as if everything was done.
func TestReplaceWithoutTheDisk(t *testing.T) {
	t.Parallel()
	for _, rule := range []string{wire.Replace, wire.Update} {
		for _, isServer := range []bool{false, true} {
			points := replaceAndUnmount(t, rule, isServer, "")
			// Before that, nobody could know that there is another disk.
			points = points[slices.Index(points, "has c_1:usb/marker #1")+1:]
			if len(points) < 20 {
				t.Errorf("only %d points", len(points))
			}
			for _, point := range points {
				t.Run(fmt.Sprintf("%s server=%v %s", rule, isServer, point), func(t *testing.T) {
					t.Parallel()
					replaceAndUnmount(t, rule, isServer, point)
				})
			}
		}
	}
}

func replaceAndUnmount(t *testing.T, rule string, isServer bool, point string) (points []string) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		source, disk := b.files.servers[here], b.mountDisk()
		if isServer {
			disk.sayNothing()
		}
		source.putAt("d/a", "new a", time.Unix(9000, 0))
		source.putAt("d/n", "new n", time.Unix(9000, 0))
		disk.putAt("usb/d/a", "old a", time.Unix(5000, 0))
		disk.timeStep, disk.below.timeStep = time.Second, time.Second
		below := map[string]string{"usb/d/a": "new a", "usb/d/n": "new n"}
		for path, text := range below {
			disk.below.putAt(path, text, time.Unix(9000, 0))
		}
		passed, isGone := map[string]int{}, false
		b.files.hook = func(_ context.Context, call string) error {
			b.files.mu.Lock()
			defer b.files.mu.Unlock()
			passed[call]++
			now := fmt.Sprint(call, " #", passed[call])
			points = append(points, now)
			if now == point {
				disk.swapDisk()
				isGone = true
			}
			return nil
		}
		tr := b.create(rule, at(there, "usb"), at(here, "d"))
		time.Sleep(time.Hour)
		b.files.set(func() {
			if isGone {
				disk.swapDisk()
			}
		})
		if _, err := b.Resume(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		if tr = b.finish(tr.ID); tr.Files != (wire.FileCounts{Total: 2, Done: 2, Replaced: 1}) {
			t.Errorf("without the disk at %s: %+v, %q", point, tr.Files, b.reasons(tr.ID, wire.ItemFailed))
		}
		b.accounts("old a")
		if got := b.outside(there); !maps.Equal(got, map[string]string{"usb/d/a": "new a", "usb/d/n": "new n"}) {
			t.Errorf("without the disk at %s: %v", point, got)
		}
		b.files.set(func() {
			for path, d := range disk.below.files {
				if below[path] != d.text && !strings.HasSuffix(path, ".partial") {
					t.Errorf("without the disk at %s: %s has got %q below it", point, path, d.text)
				}
			}
			for path := range disk.below.folders {
				if isOperation(path) {
					t.Errorf("without the disk at %s: %s is left below it", point, plainPath(path))
				}
			}
		})
		if t.Failed() {
			t.Logf("all calls: %s", strings.Join(b.files.calls, ", "))
		}
	})
	return points
}
