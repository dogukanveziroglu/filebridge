package queue

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func TestFree(t *testing.T) {
	f := &folder{ignoreCase: true}
	for _, name := range []string{"a.txt", "a (2).txt", ".profile", "Dr. Smith", "v1.2", "b.tar.gz", "\u00e9", "\u0130"} {
		f.add(taken{name: name})
	}
	for _, test := range []struct{ name, kind, want string }{
		{"new.txt", file, "new.txt"},
		{"a.txt", file, "a (3).txt"},
		{"A.TXT", file, "A (3).TXT"},
		{".profile", file, ".profile (2)"},
		{"Dr. Smith", file, "Dr. Smith (2)"},
		{"v1.2", dir, "v1.2 (2)"},
		{"v1.2", file, "v1 (2).2"},
		{"b.tar.gz", file, "b.tar (2).gz"},
		{"e\u0301", file, "e\u0301 (2)"}, // the same letter as two characters
		{"i", file, "i"},                 // not the same as a capital i with a dot
	} {
		if got := f.free(test.name, test.kind); got != test.want {
			t.Errorf("free(%q, %s) = %q, want %q", test.name, test.kind, got, test.want)
		}
	}
	// Most disks refuse a longer one.
	umlauts, chinese := strings.Repeat("\u00fc", 125), strings.Repeat("\u4e2d", 255)
	for _, test := range []struct{ name, kind, want string }{
		{umlauts + ".txt", file, umlauts[:246] + " (2).txt"},
		{strings.Repeat("a", 251) + ".txt", file, strings.Repeat("a", 247) + " (2).txt"},
		{strings.Repeat("a", 247) + ".txt", file, strings.Repeat("a", 247) + " (2).txt"},
		{strings.Repeat("a", 255), dir, strings.Repeat("a", 251) + " (2)"},
		{"a." + strings.Repeat("b", 253), file, "a." + strings.Repeat("b", 249) + " (2)"},
		{chinese, file, chinese[:3*251] + " (2)"}, // where characters count, and not bytes
	} {
		f := &folder{}
		f.add(taken{name: test.name})
		if got := f.free(test.name, test.kind); got != test.want {
			t.Errorf("free(%q, %s) = %q, want %q", test.name, test.kind, got, test.want)
		}
	}
	many := &folder{}
	long, last := strings.Repeat("a", 255), ""
	for range 12 {
		last = many.free(long, file)
		many.add(taken{name: last})
	}
	if last != strings.Repeat("a", 250)+" (12)" {
		t.Errorf("got %q", last)
	}
	if f := (&folder{}); f.free("a", file) != "a" {
		t.Error("no name is free in an empty folder")
	}
}

func TestKey(t *testing.T) {
	for _, test := range []struct {
		a, b       string
		ignoreCase bool
		same       bool
	}{
		{"a", "A", true, true},
		{"a", "A", false, false},
		{"\u00c9", "e\u0301", true, true},
		{"\u00c9", "E\u0301", false, true},
		{"\u03c3", "\u03c2", true, true},        // the two small forms of sigma
		{"stra\u00dfe", "strasse", true, false}, // no file system replaces one letter by two
		{"\xff", "\xfe", false, false},          // not UTF-8
	} {
		if same := key(test.a, test.ignoreCase) == key(test.b, test.ignoreCase); same != test.same {
			t.Errorf("%q and %q are the same: %v, want %v", test.a, test.b, same, test.same)
		}
	}
}

// targets returns where the files of a transfer went, by their source.
func (b *bench) targets(id string) map[string]string {
	all := map[string]string{}
	for _, it := range b.items(id, "") {
		all[it.Source.Path] = string(it.State) + " " + it.Target.Path
	}
	return all
}

func TestConflicts(t *testing.T) {
	for _, test := range []struct {
		name       string
		onConflict string
		names      Names
		source     string // paths, separated by spaces
		target     string
		copy       string
		want       map[string]string
	}{
		{"file", wire.KeepBoth, Names{}, "a.txt", "a.txt", "a.txt", map[string]string{"a.txt": "done a (2).txt"}},
		{"skip file", wire.Skip, Names{}, "a.txt", "a.txt", "a.txt", map[string]string{"a.txt": "skipped a.txt"}},
		{"case matters", wire.KeepBoth, Names{}, "a.txt", "A.txt", "a.txt", map[string]string{"a.txt": "done a.txt"}},
		{"case does not matter", wire.KeepBoth, Names{IgnoreCase: true}, "a.txt", "A.txt", "a.txt", map[string]string{"a.txt": "done a (2).txt"}},
		{"two chosen files", wire.KeepBoth, Names{}, "x/a.txt y/a.txt", "", "x/a.txt y/a.txt",
			map[string]string{"x/a.txt": "done a.txt", "y/a.txt": "done a (2).txt"}},
		{"skip the second of two chosen files", wire.Skip, Names{}, "x/a.txt y/a.txt", "", "x/a.txt y/a.txt",
			map[string]string{"x/a.txt": "done a.txt", "y/a.txt": "skipped a.txt"}},
		{"within a folder", wire.KeepBoth, Names{IgnoreCase: true}, "d/a.txt d/A.txt", "", "d",
			map[string]string{"d/A.txt": "done d/A.txt", "d/a.txt": "done d/a (2).txt"}},
		{"folder", wire.KeepBoth, Names{}, "d.x/a d.x/e/b", "d.x/a", "d.x",
			map[string]string{"d.x/a": "done d.x (2)/a", "d.x/e/b": "done d.x (2)/e/b"}},
		{"skip in a folder", wire.Skip, Names{}, "d/a d/b d/e/a d/e/b", "d/a d/e/b", "d",
			map[string]string{"d/a": "skipped d/a", "d/b": "done d/b", "d/e/a": "done d/e/a", "d/e/b": "skipped d/e/b"}},
		{"skip in a folder with other case", wire.Skip, Names{IgnoreCase: true}, "d/a d/b", "D/A", "d",
			map[string]string{"d/a": "skipped D/A", "d/b": "done D/b"}},
		{"two chosen folders", wire.KeepBoth, Names{}, "x/d/a y/d/a", "", "x/d y/d",
			map[string]string{"x/d/a": "done d/a", "y/d/a": "done d (2)/a"}},
		{"skip with two chosen folders", wire.Skip, Names{IgnoreCase: true}, "x/d/a x/d/s/1 y/D/A y/D/b y/D/S/2", "", "x/d y/D",
			map[string]string{"x/d/a": "done d/a", "x/d/s/1": "done d/s/1", "y/D/A": "skipped d/a", "y/D/b": "done d/b", "y/D/S/2": "done d/s/2"}},
		{"file for a folder", wire.KeepBoth, Names{}, "d/a", "d", "d", map[string]string{"d/a": "done d (2)/a"}},
		{"skip a folder for a file", wire.Skip, Names{}, "d/a", "d", "d", map[string]string{"d": "skipped d"}},
		{"skip a file for a folder", wire.Skip, Names{}, "d", "d/a", "d", map[string]string{"d": "skipped d"}},
		{"a slash that is written in another way", wire.KeepBoth, Names{Slash: "‛／"}, "AC／DC d／e/f", "AC‛／DC", "",
			map[string]string{"AC／DC": "done AC‛／DC (2)", "d／e/f": "done d‛／e/f"}},
		{"skip with a slash that is written in another way", wire.Skip, Names{Slash: "／"}, "AC‛／DC ‛‛／ ‛‛‛／", "AC／DC", "",
			map[string]string{"AC‛／DC": "skipped AC／DC", "‛‛‛／": "done ‛‛／", "‛‛／": "skipped ‛‛／"}},
		{"everything", wire.KeepBoth, Names{}, "a d/b", "a d/c", "",
			map[string]string{"a": "done a (2)", "d/b": "done d (2)/b"}},
		{"skip with everything", wire.Skip, Names{}, "a d/b", "a d/c", "",
			map[string]string{"a": "skipped a", "d/b": "done d/b"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				source, target := b.files.servers[here], b.files.servers[there]
				target.names = test.names
				for path := range strings.FieldsSeq(test.source) {
					source.put(path, "new "+path)
				}
				for path := range strings.FieldsSeq(test.target) {
					target.put(path, "old "+path)
				}
				before := target.tree()
				var sources []wire.Location
				for _, path := range strings.Split(test.copy, " ") {
					sources = append(sources, at(here, path))
				}
				tr := b.finish(b.create(test.onConflict, at(there, ""), sources...).ID)
				got := b.targets(tr.ID)
				if !maps.Equal(got, test.want) {
					t.Errorf("got %v\nwant %v", got, test.want)
				}
				after := target.tree()
				for path, text := range before {
					if after[path] != text {
						t.Errorf("%q was changed to %q", path, after[path])
					}
				}
				for from, to := range got {
					if to, isDone := strings.CutPrefix(to, "done "); isDone && after[to] != "new "+from {
						t.Errorf("%q has %q, want the content of %q", to, after[to], from)
					}
				}
				for _, it := range b.items(tr.ID, wire.ItemSkipped) {
					if it.Error == nil || !strings.Contains(it.Error.Message, "exists already") {
						t.Errorf("skipped for the reason %+v", it.Error)
					}
				}
			})
		})
	}
}

// The list of files shows the new names too, but nobody looks there if everything went well.
func TestNewNamesAreTold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		source, target := b.files.servers[here], b.files.servers[there]
		source.put("d/a.txt", "a")
		source.put("later.txt", "ours")
		target.put("d/a.txt", "b")
		b.files.hook = func(_ context.Context, call string) error {
			if call == "commit c_1:later.txt" {
				b.files.set(func() { target.put("later.txt", "theirs") })
			}
			return nil
		}
		want := []string{
			`"d" exists already at the target, so the copy is called "d (2)".`,
			`"later.txt" exists already at the target, so the copy is called "later (2).txt".`,
		}
		if tr := b.finish(b.create("", at(there, ""), at(here, "d"), at(here, "later.txt")).ID); !slices.Equal(tr.Notes, want) || len(tr.Warnings) != 0 { // nothing is wrong: with KeepBoth, that was asked for
			t.Errorf("got %q and the warnings %q, want %q", tr.Notes, tr.Warnings, want)
		}
		if tr := b.finish(b.create(wire.Skip, at(there, ""), at(here, "d")).ID); len(tr.Warnings) != 0 {
			t.Errorf("a file that is skipped: %q", tr.Warnings)
		}

		var many []wire.Location
		for i := range 3 * mostNewNames {
			source.put(fmt.Sprint(i), "ours")
			target.put(fmt.Sprint(i), "theirs")
			many = append(many, at(here, fmt.Sprint(i)))
		}
		if tr := b.finish(b.create("", at(there, ""), many...).ID); len(tr.Notes) != mostNewNames+1 || !strings.Contains(tr.Notes[mostNewNames], fmt.Sprint(2*mostNewNames)) || len(tr.Warnings) != 0 {
			t.Errorf("got %q and the warnings %q", tr.Notes, tr.Warnings)
		}
	})
}

func TestThingsThatCannotBeCopied(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		source := b.files.servers[here]
		source.put("d/a", "a")
		source.others["d/link"] = string(wire.Link)
		source.others["pipe"] = string(wire.Special)
		tr := b.finish(b.create("", at(there, ""), at(here, "d"), at(here, "pipe")).ID)
		if tr.Files != (wire.FileCounts{Total: 3, Done: 1, Skipped: 2}) {
			t.Errorf("got %+v", tr.Files)
		}
		for _, it := range b.items(tr.ID, wire.ItemSkipped) {
			if it.Error == nil || !strings.Contains(it.Error.Message, "only files and folders can be copied") {
				t.Errorf("%s was skipped for the reason %+v", it.Source.Path, it.Error)
			}
		}
		b.wantTree(there, map[string]string{"d/": "", "d/a": "a"})
	})
}

// The target refuses a name. No other attempt would help.
func TestNameThatTheTargetCannotHold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put("d/a", "a")
		b.files.servers[here].put("d/b", "b")
		b.files.failing("upload c_1:d/a", 100, wire.Errorf(wire.CodeBadRequest, "no such name"))
		tr := b.finish(b.create("", at(there, ""), at(here, "d")).ID)
		if it := one(t, b.items(tr.ID, wire.ItemSkipped)); it.Source.Path != "d/a" || it.Error.Message != "no such name" {
			t.Errorf("got %+v", it)
		}
		if n := b.files.count("upload c_1:d/a"); n != 1 {
			t.Errorf("%d attempts", n)
		}
		b.wantTree(there, map[string]string{"d/": "", "d/b": "b"})
	})
}

// The answer to a skipped link is how to copy what it leads to. In all texts, a path of this
// computer begins as everywhere else.
func TestTexts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		source := b.files.servers[here]
		source.put("home/a", "a")
		source.others["home/link"] = string(wire.Link)
		source.others["home/pipe"] = string(wire.Special)
		source.hidden["home"] = "one file cannot be read"
		tr := b.finish(b.create("", at(there, ""), at(here, "home")).ID)
		got := map[string]string{}
		for _, it := range b.items(tr.ID, "") {
			if it.Error != nil {
				got[it.Source.Path] = it.Error.Message
			}
		}
		want := map[string]string{
			"home":      `the folder "` + names.OnThisComputer("home") + `" could not be read completely: one file cannot be read`,
			"home/link": `"link" is a symbolic link, and only files and folders can be copied; to copy what it leads to, choose that itself, or write a / after the name of the link on the command line`,
			"home/pipe": `"pipe" is neither a file nor a folder, and only files and folders can be copied`,
		}
		if !maps.Equal(got, want) {
			t.Errorf("got %q", got)
		}
		// Nobody knows yet that it is a file.
		_, err := b.Create(t.Context(), wire.NewTransfer{Sources: wire.Sources(at(here, "home/a")), Target: new(at(here, "home/a"))})
		if e := wantCode(t, err, wire.CodeBadRequest); e.Message != `"`+names.OnThisComputer("home/a")+`" cannot be copied into itself` {
			t.Errorf("got %q", e.Message)
		}
		// The target is a file, so it is not called a folder.
		b.files.servers[there].put("file", "")
		tr = b.finish(b.create("", at(there, "file"), at(here, "home/a")).ID)
		if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Error.Message != `the target cannot be used: "file" is a file` {
			t.Errorf("got %q", it.Error.Message)
		}
	})
}

// Thousands of files that a shell has named. Their folder is read once.
func TestManyFilesOfOneFolder(t *testing.T) {
	const n = 5000
	// Not with synctest, or a plan that never ends would not be noticed.
	b := newBench(t)
	var from []wire.Location
	b.files.set(func() {
		for i := range n {
			b.files.servers[here].put(fmt.Sprintf("photos/%04d.jpg", i), "x")
			from = append(from, at(here, fmt.Sprintf("photos/%04d.jpg", i)))
		}
	})
	from = append(from, at(here, "photos/gone.jpg"))
	begin := time.Now()
	tr := b.create("", at(there, ""), from...)
	for !tr.Scanned {
		if time.Since(begin) > 5*time.Minute {
			t.Fatalf("after five minutes: %+v", tr.Files)
		}
		time.Sleep(10 * time.Millisecond)
		tr = b.get(tr.ID)
	}
	// The numbers of questions prove that it is quick. The time itself, which is less than a
	// second, says little with the race detector on a busy computer.
	if listed, asked := b.files.count("list local:photos"), b.files.count("stat local:"); listed != 1 || asked != 1 {
		t.Errorf("the folder was listed %d times, and %d files were asked for", listed, asked)
	}
	if tr.Files.Total != n+1 || tr.Files.Failed != 1 || len(tr.Sources) != n+1 {
		t.Errorf("got %+v, and %d sources", tr.Files, len(tr.Sources))
	}
	if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
		t.Fatal(err)
	}
}

// Files of several folders, one after the other. Who has been named first gets the name, and no
// folder is read twice.
func TestChosenFilesOfSeveralFolders(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		var from []wire.Location
		want := map[string]string{}
		for i := range 20 {
			for j, folder := range []string{"x", "y", "z"} {
				path := fmt.Sprintf("%s/%02d", folder, i)
				b.files.servers[here].put(path, path)
				from = append(from, at(here, path))
				want[path] = fmt.Sprintf("done %02d", i)
				if j > 0 {
					want[path] += fmt.Sprintf(" (%d)", j+1)
				}
			}
		}
		from = append(from, at(here, "none/a"), at(here, "none/b"))
		want["none/a"], want["none/b"] = "failed a", "failed b"
		tr := b.finish(b.create("", at(there, ""), from...).ID)
		if got := b.targets(tr.ID); !maps.Equal(got, want) {
			t.Errorf("got %v", got)
		}
		if n := b.files.count("list local:"); n != 4 {
			t.Errorf("%d folders were read, want 4", n)
		}
		// Retry looks again, because the user can have changed something.
		b.files.set(func() { b.files.servers[here].put("none/a", "a") })
		if _, err := b.Retry(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		if tr = b.finish(tr.ID); tr.Files.Failed != 1 || tr.Files.Done != 61 {
			t.Errorf("after Retry: %+v", tr.Files)
		}
	})
}

func TestIncompleteListing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		source := b.files.servers[here]
		source.put("d/a", "a")
		source.put("d/e/b", "b")
		source.hidden["d/e"] = "one file cannot be read"

		tr := b.finish(b.create("", at(there, ""), at(here, "d")).ID)
		if tr.Files != (wire.FileCounts{Total: 3, Done: 2, Failed: 1}) {
			t.Errorf("got %+v", tr.Files)
		}
		it := one(t, b.items(tr.ID, wire.ItemFailed))
		if it.Source.Path != "d/e" || !strings.Contains(it.Error.Message, "one file cannot be read") {
			t.Errorf("got %+v, %+v", it, it.Error)
		}

		// Once the folder can be read, Retry adds what was missing and nothing else.
		b.files.set(func() {
			delete(source.hidden, "d/e")
			source.put("d/e/c", "c")
		})
		uploads := b.files.count("upload")
		b.files.waiting("list")
		if tr, err := b.Retry(t.Context(), tr.ID); err != nil || tr.State != wire.TransferActive || tr.Scanned || tr.FinishedAt != nil {
			t.Errorf("after Retry: %+v, %v", tr, err)
		}
		tr = b.finish(tr.ID)
		if tr.Files != (wire.FileCounts{Total: 3, Done: 3}) {
			t.Errorf("after Retry: %+v", tr.Files)
		}
		if n := b.files.count("upload") - uploads; n != 1 {
			t.Errorf("%d uploads after Retry, want only the new file", n)
		}
		b.wantTree(there, map[string]string{"d/": "", "d/a": "a", "d/e/": "", "d/e/b": "b", "d/e/c": "c"})
	})
}

// All files wait until every folder was read. On this computer, a refusal does not go away by itself,
// so a folder of somebody else must not hold up the rest. A server may only be in a bad mood.
func TestFolderThatCannotBeRead(t *testing.T) {
	for _, test := range []struct {
		connection, source string // the second one is where the first one leads to
		attempts           int
	}{{here, here, 1}, {"c_own", here, 1}, {"c_2", "c_2", 3}} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t, here, there, "c_2")
			b.files.aliases = map[string]wire.Location{"c_own": at(here, "")}
			b.files.servers[test.source].put("d/a", "a")
			b.files.servers[test.source].put("d/e/b", "b")
			b.files.failing("list "+test.source+":d/e", 100, wire.Errorf(wire.CodeRemoteDenied, "not allowed"))
			begin := time.Now()
			tr := b.finish(b.create("", at(there, ""), at(test.connection, "d")).ID)
			if tr.Files != (wire.FileCounts{Total: 2, Done: 1, Failed: 1}) || test.source == here && time.Since(begin) > time.Second {
				t.Errorf("%s: got %+v after %v", test.connection, tr.Files, time.Since(begin))
			}
			if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Source.Path != "d/e" || it.Attempts != test.attempts || it.Error.Code != wire.CodeRemoteDenied {
				t.Errorf("%s: got %+v", test.connection, it)
			}
			// Nothing suggests that the folder was empty.
			b.wantTree(there, map[string]string{"d/": "", "d/a": "a"})
		})
	}
	// The same for the folder above a file that the user has chosen.
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.failing("list local:d", 100, wire.Errorf(wire.CodeRemoteDenied, "not allowed"))
		if tr := b.finish(b.create("", at(there, ""), at(here, "d/a")).ID); tr.Files.Failed != 1 || one(t, b.items(tr.ID, "")).Attempts != 1 {
			t.Errorf("got %+v", tr)
		}
	})
}

func TestIntoItself(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		source := b.files.servers[here]
		source.put("d/e/a", "a")
		source.names.IgnoreCase = true
		for target, from := range map[string]string{"d": "d", "d/e": "d", "e": ""} {
			_, err := b.Create(t.Context(), wire.NewTransfer{Sources: wire.Sources(at(here, from)), Target: new(at(here, target))})
			wantCode(t, err, wire.CodeBadRequest)
		}
		// This one needs the rules of the server.
		source.put("D2/a", "a")
		tr := b.finish(b.create("", at(here, "d/e"), at(here, "D")).ID)
		if it := one(t, b.items(tr.ID, "")); it.State != wire.ItemFailed || !strings.Contains(it.Error.Message, "into itself") {
			t.Errorf("got %+v", it)
		}
		// Next to itself is fine, and so is a folder whose name only begins the same way.
		tr = b.finish(b.create("", at(here, ""), at(here, "d")).ID)
		if got := b.targets(tr.ID); !maps.Equal(got, map[string]string{"d/e/a": "done d (2)/e/a"}) {
			t.Errorf("got %v", got)
		}
		tr = b.finish(b.create("", at(here, "D2"), at(here, "d")).ID)
		if got := b.targets(tr.ID); !maps.Equal(got, map[string]string{"d/e/a": "done D2/d/e/a"}) {
			t.Errorf("got %v", got)
		}
	})
}

// Two connections can lead to the same place, and nobody can tell. The copy must still have
// an end.
func TestTargetInsideOfSourceByAnotherWay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t, here)
		b.files.servers[here].put("d/a", "a")
		b.files.servers[here].put("d/sub/", "")
		b.files.aliases = map[string]wire.Location{there: at(here, "d/sub")}
		tr := b.finish(b.create("", at(there, ""), at(here, "d")).ID)
		if tr.Files != (wire.FileCounts{Total: 1, Done: 1}) {
			t.Errorf("got %+v", tr.Files)
		}
	})
}

// A server follows links and does not tell. A link that leads back must not be read for ever.
func TestLinkThatLeadsBack(t *testing.T) {
	when := time.Unix(1_700_000_000, 0).UTC()
	for _, test := range []struct {
		name  string
		paths string
		links map[string]string
		most  int // folders at the target
		time  *time.Time
	}{
		{"with a file", "d/a d/e/b", map[string]string{"d/link": "d"}, 2, &when},
		{"from further down", "d/a d/e/b", map[string]string{"d/e/link": "d"}, 3, &when},
		{"two of them", "d/a", map[string]string{"d/one": "d", "d/two": "d"}, 1, &when},
		{"two of them, on a web page", "d/a", map[string]string{"d/one": "d", "d/two": "d"}, 1, nil},
		{"without a file", "d/", map[string]string{"d/link": "d"}, 4, &when},
		{"two without a file", "d/", map[string]string{"d/one": "d", "d/two": "d"}, 16, &when},
		{"two further down without a file", "d/e/", map[string]string{"d/e/one": "d", "d/e/two": "d"}, 64, &when},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				source := b.files.servers[here]
				for path := range strings.FieldsSeq(test.paths) {
					source.put(path, "content of "+path)
				}
				source.links, source.folderTime = test.links, test.time
				tr := b.finish(b.create("", at(there, ""), at(here, "d")).ID)
				if tr.Files.Skipped == 0 || tr.Files.Failed != 0 {
					t.Errorf("got %+v", tr.Files)
				}
				for _, it := range b.items(tr.ID, wire.ItemSkipped) {
					if !strings.Contains(it.Error.Message, "leads back") {
						t.Errorf("got %+v", it.Error)
					}
				}
				folders := 0
				for path := range b.files.servers[there].tree() {
					if strings.HasSuffix(path, "/") {
						folders++
					}
				}
				if folders > test.most {
					t.Errorf("%d folders were made, want at most %d", folders, test.most)
				}
			})
		})
	}
}

// Folders of the same name inside each other are no link, also if an archive has given all of
// them the same time. On the local disk, a link is never mistaken for a folder.
func TestFoldersOfTheSameName(t *testing.T) {
	when := time.Unix(1_700_000_000, 0).UTC()
	for _, test := range []struct {
		mount, paths, content string // without a content, each file has another size
		time                  *time.Time
	}{
		{"", "data/data/data/1 data/data/data/2", "", &when},
		{"", "data/x data/data/x data/data/data/x", "", &when},
		{"/", "data/data/data/data/data/data/1", "", &when},
		{"", "data/x data/data/x data/data/data/y", "in a store, where a folder has no time and nothing is a link", nil},
	} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			source := b.files.servers[here]
			source.mount, source.folderTime = test.mount, test.time
			want := map[string]string{}
			for path := range strings.FieldsSeq(test.paths) {
				source.put(path, cmp.Or(test.content, path))
				source.files[path].mtime = when
			}
			maps.Copy(want, source.tree())
			tr := b.finish(b.create("", at(there, ""), at(here, "data")).ID)
			if tr.Files.Skipped != 0 {
				t.Errorf("%s: got %+v, %+v", test.paths, tr.Files, b.items(tr.ID, wire.ItemSkipped)[0].Error)
			}
			b.wantTree(there, want)
		})
	}
}

func TestMissingSourceAndTarget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put("a", "a")
		tr := b.finish(b.create("", at(there, ""), at(here, "a"), at(here, "gone")).ID)
		if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Source.Path != "gone" || it.Error.Code != wire.CodePathNotFound || tr.Files.Done != 1 {
			t.Errorf("got %+v, %+v", it, tr.Files)
		}
		tr = b.finish(b.create("", at(there, "no/folder"), at(here, "a")).ID)
		if it := one(t, b.items(tr.ID, "")); it.State != wire.ItemFailed || !strings.Contains(it.Error.Message, "the target cannot be used") {
			t.Errorf("got %+v", it)
		}
		b.wantTree(there, map[string]string{"a": "a"})
	})
}

func TestVirtualFolders(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[there].names.VirtualFolders = true
		b.files.servers[there].direct = true
		b.files.servers[here].put("d/a", "a")
		b.files.servers[here].put("d/empty/", "")
		tr := b.finish(b.create("", at(there, "bucket/new"), at(here, "d")).ID)
		if !slices.Equal(tr.Warnings, []string{noEmptyFolders}) || tr.Files.Done != 1 {
			t.Errorf("got %+v", tr)
		}
		b.wantTree(there, map[string]string{"bucket/new/d/a": "a"})
	})
}

func TestRefusedTransfers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		good := []wire.Location{at(here, "a")}
		for name, n := range map[string]wire.NewTransfer{
			"sources":     {Target: new(at(there, ""))},
			"target":      {Sources: wire.Sources(good...)},
			"on_conflict": {Sources: wire.Sources(good...), Target: new(at(there, "")), OnConflict: "overwrite"},
		} {
			_, err := b.Create(t.Context(), n)
			if e := wantCode(t, err, wire.CodeBadRequest); e.Details == nil || e.Details.Field != name {
				t.Errorf("got the details %+v, want the field %s", e.Details, name)
			}
		}
		for _, bad := range []wire.Location{at("", "a"), at(here, "/a"), at(here, "a/"), at(here, "a//b")} {
			_, err := b.Create(t.Context(), wire.NewTransfer{Sources: wire.Sources(bad), Target: new(at(there, ""))})
			wantCode(t, err, wire.CodeBadRequest)
			_, err = b.Create(t.Context(), wire.NewTransfer{Sources: wire.Sources(good...), Target: &bad})
			wantCode(t, err, wire.CodeBadRequest)
		}
		if all, err := b.List(t.Context()); err != nil || len(all) != 0 {
			t.Errorf("a refused transfer is in the list: %+v, %v", all, err)
		}
		// The same file twice is one file.
		b.files.servers[here].put("a", "a")
		tr := b.finish(b.create("", at(there, ""), at(here, "a"), at(here, "a")).ID)
		if tr.Files.Total != 1 {
			t.Errorf("got %+v", tr)
		}
	})
}

// A name that is only written in another way is no new name for the user.
func TestSlashIsNoNewName(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[here].put("AC‛／DC", "content")
		b.files.servers[there].names = Names{Slash: "／"}
		tr := b.finish(b.create(wire.KeepBoth, at(there, ""), at(here, "AC‛／DC")).ID)
		if got := b.targets(tr.ID)["AC‛／DC"]; got != "done AC／DC" || len(tr.Warnings) != 0 {
			t.Errorf("%s, with the warnings %q", got, tr.Warnings)
		}
	})
}

// An object store can have a file and a folder of the same name. Their paths are the same, so nobody
// can say which one the user has chosen, and both are copied.
func TestFileAndFolderOfOneName(t *testing.T) {
	for _, onConflict := range []string{wire.KeepBoth, wire.Skip} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			store := b.files.servers[there]
			store.names.VirtualFolders = true
			store.folders["top"], store.folders["top/report"] = true, true
			store.put("top/report", "the file")
			store.put("top/report/page", "a page")
			store.put("top/z", "z")
			tr := b.create(onConflict, at(here, ""), at(there, "top/report"), at(there, "top/z"))
			tr = b.finish(tr.ID)
			if onConflict == wire.Skip {
				var skipped []string
				for _, it := range b.items(tr.ID, wire.ItemSkipped) {
					skipped = append(skipped, it.Source.Path+": "+it.Error.Message)
				}
				if !slices.Equal(skipped, []string{`top/report: "report" exists already at the target`}) || tr.Files.Done != 2 {
					t.Errorf("got %+v, skipped %q", tr.Files, skipped)
				}
				return
			}
			if tr.Files != (wire.FileCounts{Total: 3, Done: 3}) {
				t.Errorf("got %+v", tr.Files)
			}
			b.wantTree(here, map[string]string{"report/": "", "report/page": "a page", "report (2)": "the file", "z": "z"})
			if want := []string{`"report" exists already at the target, so the copy is called "report (2)".`}; !slices.Equal(tr.Notes, want) || len(tr.Warnings) != 0 {
				t.Errorf("got %q and the warnings %q, want %q", tr.Notes, tr.Warnings, want)
			}
		})
	}
}

// A name can have everything in it, also the words of a warning.
func TestNotesAreOnlyNewNames(t *testing.T) {
	name := `a" exists already at the target, so the copy is called "b`
	it := item{source: at(here, name), targetPath: "c"}
	other := fmt.Sprintf("An unfinished copy of %q may still be at the target.", name)
	v := wire.Transfer{OnConflict: wire.KeepBoth, Warnings: []string{newNameText(it), other}}
	takeNotes(&v, transfer{})
	if !slices.Equal(v.Notes, []string{newNameText(it)}) || !slices.Equal(v.Warnings, []string{other}) {
		t.Errorf("got the notes %q and the warnings %q", v.Notes, v.Warnings)
	}
	moved := `"a" exists already there, so it is called "a (2)" now.`
	v = wire.Transfer{OnConflict: wire.KeepBoth, Warnings: []string{moved}}
	if takeNotes(&v, transfer{}); !slices.Equal(v.Notes, []string{moved}) || len(v.Warnings) != 0 {
		t.Errorf("a move: got the notes %q and the warnings %q", v.Notes, v.Warnings)
	}
	// With so many of them, one that was only counted can be something else, also after a new name was taken back.
	few, many := transfer{moreWarnings: 3, warnings: make([]string, mostNewNames)}, transfer{moreWarnings: 3, warnings: make([]string, mostWarnings-1)}
	if v := (wire.Transfer{OnConflict: wire.KeepBoth}); !countsOnlyNames(v, few) || countsOnlyNames(v, many) || countsOnlyNames(wire.Transfer{}, few) {
		t.Errorf("only names: %v with few warnings, %v with many, %v without a rule", countsOnlyNames(v, few), countsOnlyNames(v, many), countsOnlyNames(wire.Transfer{}, few))
	}
	// Whoever wants no other names has to hear of one.
	v = wire.Transfer{OnConflict: wire.Update, Warnings: []string{newNameText(it)}}
	if takeNotes(&v, transfer{}); len(v.Notes) != 0 || len(v.Warnings) != 1 {
		t.Errorf("with an update: %q and %q", v.Notes, v.Warnings)
	}
}

// With skip, a file that has changed since the last copy must not look like one that is up to date.
func TestOutdatedFiles(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		copied := time.Date(2026, 1, 2, 15, 4, 0, 0, time.UTC)
		put := func(v *server, path, text string, mtime time.Time) {
			v.put(path, text)
			v.files[path].mtime = mtime
		}
		want := map[string]string{
			"d/longer":      `"longer" exists already at the target, but with another size (3 bytes there, 6 here)`,
			"d/newer":       `"newer" exists already at the target, but is older (2026-01-02 15:04 there, 2026-01-02 16:04 here, in UTC)`,
			"d/same":        `"same" exists already at the target`,
			"d/less exact":  `"less exact" exists already at the target`,
			"d/time is not": `"time is not" exists already at the target`, // kept, so it is that of the copy
			"chosen":        `"chosen" exists already at the target, but with another size (3 bytes there, 0 here)`,
			"folder":        `"folder" exists already at the target`,
		}
		source, target := b.files.servers[here], b.files.servers[there]
		for path, text := range map[string]string{"d/longer": "longer", "d/newer": "new", "d/same": "old", "d/less exact": "old", "d/time is not": "old", "chosen": "", "folder": "x"} {
			put(source, path, text, copied)
			put(target, path, "old", copied)
		}
		source.files["d/newer"].mtime = copied.Add(time.Hour)
		source.files["d/less exact"].mtime = copied.Add(59 * time.Second)
		target.files["d/time is not"].mtime = copied.Add(time.Hour)
		delete(target.files, "folder")
		target.put("folder/", "")

		tr := b.finish(b.create(wire.Skip, at(there, ""), at(here, "d"), at(here, "chosen"), at(here, "folder")).ID)
		got := map[string]string{}
		for _, it := range b.items(tr.ID, wire.ItemSkipped) {
			got[it.Source.Path] = it.Error.Message
		}
		if !maps.Equal(got, want) {
			t.Errorf("got %q, want %q", got, want)
		}
		warning := "Files that exist already at the target, but with another size or an older time: 3. They were not copied; the list of files names them."
		if !slices.Equal(tr.Warnings, []string{warning}) {
			t.Errorf("the warnings are %q", tr.Warnings)
		}
	})
}

// Somebody changes how a connection compares names, for example after a look at the server. With the old rule, "Replace" would take
// another file away, and "Skip" would leave a file out.
func TestConflictsAfterAChange(t *testing.T) {
	for _, onConflict := range []string{wire.Replace, wire.Skip, wire.KeepBoth} {
		for _, isLate := range []bool{false, true} { // the server says how it was before the change, and that comes after it
			t.Run(fmt.Sprint(onConflict, isLate), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					b := newBench(t)
					source, target := b.files.servers[here], b.files.servers[there]
					source.put("a.txt", "mine")
					source.put("first", "x")
					target.names.IgnoreCase = true
					change := func() {
						b.files.set(func() { target.names.IgnoreCase = false; target.put("A.txt", "his") })
						b.Changed(there)
					}
					if isLate {
						b.files.lateNames = func() { b.files.lateNames = nil; change() }
					}
					if b.finish(b.create(wire.KeepBoth, at(there, ""), at(here, "first")).ID); !isLate {
						change()
					}
					tr := b.finish(b.create(onConflict, at(there, ""), at(here, "a.txt")).ID)
					if got := b.targets(tr.ID)["a.txt"]; got != "done a.txt" {
						t.Errorf("got %q", got)
					}
					if tree := target.tree(); tree["A.txt"] != "his" || tree["a.txt"] != "mine" {
						t.Errorf("the server has %q", tree)
					}
				})
			})
		}
	}
}
