package vaults

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"
	"github.com/dogukanveziroglu/filebridge/internal/cryptomator/testvault"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/config/obscure"
)

// server is the connection below, in memory. It counts what it is asked.
type server struct {
	mu    sync.Mutex
	tree  testvault.Tree // without the folder of the vault, which is base
	calls []string
	// before runs before each call, with its number, and its error is the answer.
	before func(n int, call string) error
	atOnce int
	now    int
	most   int
	takes  time.Duration
	dead   []string
	quick  bool // it reads small files together, as an SFTP server does
}

func (*server) IsLink(context.Context, wire.Location) (bool, error) { return false, nil }

func (s *server) Small(ctx context.Context, connection string, paths []string, most int64) ([][]byte, error) {
	if !s.quick {
		return nil, errors.ErrUnsupported
	}
	all := make([][]byte, len(paths))
	for i, path := range paths {
		content, _, err := s.Whole(ctx, wire.Location{Connection: connection, Path: path}, most)
		if wire.CodeOf(err) == wire.CodeRemoteUnreachable && err != nil {
			return nil, err
		}
		all[i] = content
	}
	return all, nil
}

const base = "backup/vault"

func (s *server) asked(call string, at wire.Location) (path string, leave func(), err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	path, isIn := strings.CutPrefix(at.Path+"/", base+"/")
	if at.Connection != "c_nas" || !isIn {
		return "", func() {}, fmt.Errorf("%s asks for %v", call, at)
	}
	path = strings.TrimSuffix(path, "/")
	s.calls = append(s.calls, call+" "+path)
	s.now++
	s.most = max(s.most, s.now)
	if s.before != nil {
		err = s.before(len(s.calls), call+" "+path)
	}
	return path, func() {
		time.Sleep(s.takes)
		s.mu.Lock()
		s.now--
		s.mu.Unlock()
	}, err
}

func (s *server) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.calls)
	s.calls = nil
	return n
}

func (s *server) change(do func(tr testvault.Tree)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	do(s.tree)
}

var written = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

func (s *server) entry(path string) (wire.Entry, bool) {
	content, is := s.tree[path]
	e := wire.Entry{Name: lastOf(path), Path: join(base, path), Kind: wire.Folder, MTime: &written}
	if content != nil {
		e.Kind, e.Size = wire.File, new(int64(len(content)))
	}
	return e, is || path == ""
}

func notThere(path string) error {
	return wire.Errorf(wire.CodePathNotFound, "%q does not exist", join(base, path))
}

func (s *server) List(_ context.Context, at wire.Location) (wire.Listing, error) {
	path, leave, err := s.asked("list", at)
	defer leave()
	if err != nil {
		return wire.Listing{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, is := s.entry(path)
	switch {
	case !is:
		return wire.Listing{}, notThere(path)
	case e.Kind == wire.File:
		return wire.Listing{}, wire.Errorf(wire.CodeNotAFolder, "%q is a file", path)
	}
	l := wire.Listing{Complete: len(s.dead) == 0, Warnings: []string{}, Dead: slices.Clone(s.dead)}
	all := s.tree.Names(path)
	if path == "" {
		for name := range s.tree {
			if !strings.Contains(name, "/") {
				all = append(all, name)
			}
		}
	}
	for _, name := range all {
		e, _ := s.entry(join(path, name))
		l.Entries = append(l.Entries, e)
	}
	return l, nil
}

func (s *server) Look(_ context.Context, at wire.Location) (wire.Entry, error) {
	path, leave, err := s.asked("look", at)
	defer leave()
	if err != nil {
		return wire.Entry{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, is := s.entry(path)
	if !is {
		return wire.Entry{}, notThere(path)
	}
	return e, nil
}

func (s *server) Whole(_ context.Context, at wire.Location, most int64) ([]byte, wire.Entry, error) {
	path, leave, err := s.asked("read", at)
	defer leave()
	if err != nil {
		return nil, wire.Entry{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, is := s.entry(path)
	if !is || e.Kind != wire.File {
		return nil, wire.Entry{}, notThere(path)
	}
	if *e.Size > most {
		return nil, wire.Entry{}, wire.Errorf(wire.CodeRemoteError, "too large")
	}
	return s.tree[path], e, nil
}

func (s *server) AtOnce(wire.Location) int { return max(s.atOnce, 1) }

// open returns a table with one connection to a vault.
func open(t *testing.T, tr testvault.Tree, passphrase string) (*Table, *server, store.Store) {
	t.Helper()
	s, all := &server{tree: tr, atOnce: 8}, store.NewMemory()
	if err := all.Add(store.Connection{ID: "c_vault", Label: "Photos", Type: Type, BuildsOn: []wire.Reference{{Connection: "c_nas", Path: base}},
		Options: map[string]string{Passphrase: obscure.MustObscure(passphrase)}}); err != nil {
		t.Fatal(err)
	}
	return New(all, s), s, all
}

func made(t *testing.T) *testvault.Vault {
	t.Helper()
	v, err := testvault.New("open sesame")
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func in(path string) wire.Location { return wire.Location{Connection: "c_vault", Path: path} }

// everything lists all of a vault.
func everything(t *Table, path string, all map[string]string) error {
	l, err := t.List(context.Background(), in(path))
	if err != nil {
		return err
	}
	if !l.Complete || len(l.Warnings) > 0 {
		return fmt.Errorf("the list of %q is %+v", path, l)
	}
	for _, e := range l.Entries {
		text := string(e.Kind)
		if e.Size != nil {
			text = fmt.Sprintf("%s %d", e.Kind, *e.Size)
		}
		if all[e.Path] = text; e.Name != lastOf(e.Path) {
			return fmt.Errorf("%q has the name %q", e.Path, e.Name)
		}
		if e.Kind == wire.Folder {
			if err := everything(t, e.Path, all); err != nil {
				return err
			}
		}
	}
	return nil
}

func wants(t *testing.T, tr testvault.Tree, passphrase string) map[string]string {
	t.Helper()
	plain, err := tr.Plain(passphrase)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for path, is := range plain {
		what, content, _ := strings.Cut(is, " ")
		if want[path] = what; what == "file" {
			want[path] = fmt.Sprintf("file %d", len(content))
		}
	}
	return want
}

// TestTheirs reads the vault that the program of Cryptomator has made, with each kind of thing that is difficult, by lists and one by one.
func TestTheirs(t *testing.T) {
	tr, err := testvault.Unzip("../../cryptomator/testdata/theirs.zip")
	if err != nil {
		t.Fatal(err)
	}
	table, _, _ := open(t, tr, testvault.TheirPassphrase)
	want, got := wants(t, tr, testvault.TheirPassphrase), map[string]string{}
	if err := everything(table, "", got); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(got, want) {
		t.Errorf("the lists have %v\nwant %v", got, want)
	}
	table, _, _ = open(t, tr, testvault.TheirPassphrase) // so it begins without an answer from before
	for path, is := range want {
		_, e, err := table.Look(t.Context(), in(path), table.below.Look)
		text := string(e.Kind)
		if e.Size != nil {
			text = fmt.Sprintf("%s %d", e.Kind, *e.Size)
		}
		if err != nil || text != is || e.Path != path || e.Name != lastOf(path) {
			t.Errorf("%q is %+v, %v; want %q", path, e, err, is)
		}
		if _, _, err := table.Look(t.Context(), in(path+" not"), table.below.Look); wire.CodeOf(err) != wire.CodePathNotFound || strings.Contains(err.Error(), ".c9r") {
			t.Errorf("beside %q: %v", path, err)
		}
	}
}

// TestCosts counts the questions, because each of them is a way to a server and back.
func TestCosts(t *testing.T) {
	v := made(t)
	for i := range 40 {
		must(t, v.Put(fmt.Sprintf("files/%d", i), "x"))
		_, err := v.Folder(fmt.Sprintf("folders/%d", i))
		must(t, err)
	}
	must(t, v.Put("a/b/c/d/e/file", "x"))
	table, s, _ := open(t, v.Tree, "open sesame")
	costs := func(what string, most int, do func() error) {
		t.Helper()
		s.count()
		if err := do(); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if n := s.count(); n > most {
			t.Errorf("%s takes %d questions, want at most %d", what, n, most)
		}
	}
	list := func(path string) func() error {
		return func() error { _, err := table.List(t.Context(), in(path)); return err }
	}
	costs("opening the vault and its first list", 2+1+3, list("")) // the two key files, the list, and one for each folder in it
	costs("a folder with 40 files", 1, list("files"))
	costs("a folder with 40 folders", 1+40, list("folders"))
	costs("the same once more", 1, list("folders"))
	costs("a file five folders deep", 4+1, func() error {
		_, _, err := table.Look(t.Context(), in("a/b/c/d/e/file"), s.Look)
		return err
	})
	costs("the same once more", 1, func() error {
		_, _, err := table.Look(t.Context(), in("a/b/c/d/e/file"), s.Look)
		return err
	})
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// TestSomebodyRenames gives a folder another name before each single question of a look and of a list. The answer is then that of the old or of the
// new state, and never one about another folder.
func TestSomebodyRenames(t *testing.T) {
	v := made(t)
	must(t, v.Put("work/year/report", "of the year"))
	must(t, v.Put("work/other/report", "another one, which is longer"))
	from, err := entryOf(v, "work/year")
	must(t, err)
	to, err := entryOf(v, "work/last year")
	must(t, err)
	other, err := entryOf(v, "work/other")
	must(t, err)
	steps := map[string]func(tr testvault.Tree){
		"rename": func(tr testvault.Tree) { rename(tr, from, to) },
		"swap": func(tr testvault.Tree) {
			tr[from+"/dir.c9r"], tr[other+"/dir.c9r"] = tr[other+"/dir.c9r"], tr[from+"/dir.c9r"]
		},
		"delete": func(tr testvault.Tree) { rename(tr, from, "gone") },
	}
	for name, step := range steps {
		for way := range 4 {
			isWarm := way % 2
			for at := 1; at < 30; at++ {
				tr := maps.Clone(v.Tree)
				table, s, _ := open(t, tr, "open sesame")
				if s.quick = way > 1; isWarm == 1 {
					must(t, everything(table, "", map[string]string{}))
				}
				s.count()
				hasHappened := false
				s.before = func(n int, _ string) error {
					if n == at && !hasHappened {
						hasHappened = true
						step(s.tree)
					}
					return nil
				}
				_, e, err := table.Look(t.Context(), in("work/year/report"), s.Look)
				what := fmt.Sprintf("%s before question %d, warm %d", name, at, isWarm)
				size := int64(-1)
				if err == nil {
					size = *e.Size
				} else if wire.CodeOf(err) != wire.CodePathNotFound {
					t.Errorf("%s: %v", what, err)
				}
				if size != -1 && size != 11 && !(name == "swap" && size == 28) || name == "swap" && err != nil {
					t.Errorf("%s: the look finds %+v, %v", what, e, err)
				}
				l, err := table.List(t.Context(), in("work/year"))
				if err != nil && wire.CodeOf(err) != wire.CodePathNotFound {
					t.Errorf("%s: %v", what, err)
				} else if err == nil && (len(l.Entries) != 1 || !l.Complete) {
					t.Errorf("%s: the list is %+v", what, l)
				}
				if !hasHappened {
					break
				}
			}
		}
	}
}

func rename(tr testvault.Tree, from, to string) {
	for path, content := range maps.Clone(tr) {
		if path == from || strings.HasPrefix(path, from+"/") {
			tr[to+strings.TrimPrefix(path, from)] = content
			delete(tr, path)
		}
	}
}

func entryOf(v *testvault.Vault, path string) (string, error) {
	above, name := "", path
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		above, name = path[:i], path[i+1:]
	}
	in, err := v.Folder(above)
	if err != nil {
		return "", err
	}
	return testvault.Entry(in, name)
}

// TestEachQuestionFails lets every question of a list fail once. A list that is not complete says so, and nothing that is there looks as if it were
// gone.
func TestEachQuestionFails(t *testing.T) {
	v := made(t)
	long := strings.Repeat("long name ", 20)
	must(t, v.Put("file", "x"))
	must(t, v.Put(long+"file", "x"))
	must(t, v.Link("link", "file"))
	must(t, v.Link(long+"link", "file"))
	for _, name := range []string{"folder", long + "folder"} {
		_, err := v.Folder(name)
		must(t, err)
	}
	for way := range 6 {
		code := []wire.Code{wire.CodeRemoteError, wire.CodeRemoteDenied, wire.CodeRemoteUnreachable}[way%3]
		for at := 1; ; at++ {
			table, s, _ := open(t, v.Tree, "open sesame")
			s.atOnce, s.quick = 1, way > 2 // so that the questions have an order
			failed := ""
			s.before = func(n int, call string) error {
				if n == at {
					failed = call
					return wire.Errorf(code, "it has failed at %s", join(base, strings.TrimPrefix(call, "read ")))
				}
				return nil
			}
			l, err := table.List(t.Context(), in(""))
			if failed == "" {
				if err != nil || !l.Complete || len(l.Entries) != 6 {
					t.Errorf("without a failure: %+v, %v", l, err)
				}
				break
			}
			switch {
			case err != nil && wire.CodeOf(err) != code:
				t.Errorf("%s: %v", failed, err)
			case err == nil && len(l.Entries) == 6 && l.Complete: // another question has told it
			case err == nil && (l.Complete || l.Lost == "" || len(l.Warnings) == 0):
				t.Errorf("%s: the list says nothing about it: %+v", failed, l)
			}
			if text := fmt.Sprintf("%+v %v", l.Warnings, err); strings.Contains(text, "/d/") || strings.Contains(text, ".c9r") {
				t.Errorf("%s: the text has a name of the server: %s", failed, text)
			}
			s.before = nil
			if l, err = table.List(t.Context(), in("")); err != nil || !l.Complete || len(l.Entries) != 6 {
				t.Errorf("%s: after that, the list is %+v, %v", failed, l, err)
			}
		}
	}
}

// TestSlowLine goes into a folder whose way was good at the beginning, and gets old while the last question is on its way.
func TestSlowLine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v := made(t)
		must(t, v.Put("a/b/c/d/file", "x"))
		table, s, _ := open(t, v.Tree, "open sesame")
		must(t, func() error { _, err := table.List(t.Context(), in("a/b")); return err }()) // which also asks what c is
		time.Sleep(Fresh - time.Second)
		s.takes = 3 * time.Second
		s.count()
		if _, err := table.List(t.Context(), in("a/b/c/d")); err != nil || s.count() > 3 {
			t.Errorf("got %v", err)
		}
	})
}

// TestServerThatRefuses asks no more after an error that is about the server. A wrong password that is sent for each of 200 folders locks an account, and a
// server that is away would take half a minute for each.
func TestServerThatRefuses(t *testing.T) {
	v := made(t)
	for i := range 200 {
		_, err := v.Folder(fmt.Sprint(i))
		must(t, err)
	}
	for _, code := range []wire.Code{wire.CodeRemoteUnreachable, wire.CodeRemoteTimeout, wire.CodeRemoteAuthFailed, wire.CodeTrustRequired, wire.CodeCodeRequired, wire.CodeWrongPassword, wire.CodeLocked, wire.CodeStoreLocked} {
		for _, isQuick := range []bool{false, true} {
			table, s, _ := open(t, v.Tree, "open sesame")
			must(t, everything(table, "1", map[string]string{}))
			s.quick = isQuick
			s.count()
			s.before = func(n int, call string) error {
				if n > 1 {
					return wire.Errorf(code, "the server says no")
				}
				return nil
			}
			l, err := table.List(t.Context(), in(""))
			if n := s.count(); wire.CodeOf(err) != code || n > 2+s.atOnce && !isQuick {
				t.Errorf("%s: after %d questions the list is %+v, %v", code, n, l, err)
			}
		}
	}
}

// TestCircles builds vaults in which folders lead back, or to each other in more ways than anybody can count.
func TestCircles(t *testing.T) {
	v := made(t)
	const levels, wide = 12, 10
	path := ""
	for level := range levels {
		for i := range wide {
			_, err := v.Folder(join(path, fmt.Sprint(i)))
			must(t, err)
		}
		must(t, v.Put(join(path, "file"), fmt.Sprint(level)))
		path = join(path, "0")
	}
	// In each level, all ten entries lead to the first folder of the next one.
	path = ""
	for range levels {
		first, err := entryOf(v, join(path, "0"))
		must(t, err)
		for i := 1; i < wide; i++ {
			entry, err := entryOf(v, join(path, fmt.Sprint(i)))
			must(t, err)
			v.Tree[entry+"/dir.c9r"] = v.Tree[first+"/dir.c9r"]
		}
		path = join(path, "0")
	}
	table, s, _ := open(t, v.Tree, "open sesame")
	lists, refused := 0, 0
	var walk func(path string)
	walk = func(path string) {
		if lists++; lists > 20_000 {
			return
		}
		l, err := table.List(t.Context(), in(path))
		if err != nil {
			if refused++; wire.CodeOf(err) != wire.CodeRemoteError {
				t.Fatalf("%q: %v", path, err)
			}
			return
		}
		for _, e := range l.Entries {
			if e.Kind == wire.Folder {
				walk(e.Path)
			}
		}
	}
	walk("")
	if lists > 20_000 || refused == 0 {
		t.Errorf("%d lists, and %d were refused", lists, refused)
	}
	t.Logf("%d lists, %d of them refused, %d questions", lists, refused, s.count())

	root, err := entryOf(v, "0/0/0")
	must(t, err)
	above, err := entryOf(v, "0")
	must(t, err)
	v.Tree[root+"/dir.c9r"] = v.Tree[above+"/dir.c9r"]
	table, _, _ = open(t, v.Tree, "open sesame")
	if _, err := table.List(t.Context(), in("0/0/0/0/0/0")); wire.CodeOf(err) != wire.CodeRemoteError || !strings.Contains(err.Error(), "leads back") {
		t.Errorf("a circle: %v", err)
	}
}

// TestDamaged has something of each kind that is broken, or that somebody else has put there.
func TestDamaged(t *testing.T) {
	v := made(t)
	must(t, v.Put("report.txt", "x"))
	must(t, v.Put("good", "x"))
	must(t, v.Put("cut", "x"))
	_, err := v.Folder("no folder")
	must(t, err)
	_, err = v.Folder("place gone")
	must(t, err)
	must(t, v.Put(strings.Repeat("long", 50), "x"))
	place, err := v.Root().Path()
	must(t, err)
	report, _ := entryOf(v, "report.txt")
	v.Tree[strings.TrimSuffix(report, ".c9r")+" (Created by Alice).c9r"] = v.Tree[report]
	v.Tree[place+"/.DS_Store"], v.Tree[place+"/fb-01234567890123456789012345.partial"] = []byte("x"), []byte("x")
	cut, _ := entryOf(v, "cut")
	v.Tree[cut] = v.Tree[cut][:70]
	none, _ := entryOf(v, "no folder")
	delete(v.Tree, none+"/dir.c9r")
	gone, _ := v.Folder("place gone")
	there, _ := gone.Path()
	rename(v.Tree, there, "away")
	long, _ := entryOf(v, strings.Repeat("long", 50))
	delete(v.Tree, long+"/name.c9s")
	table, _, _ := open(t, v.Tree, "open sesame")
	l, err := table.List(t.Context(), in(""))
	must(t, err)
	var got []string
	for _, e := range l.Entries {
		size := ""
		if e.Size == nil && e.Kind == wire.File {
			size = " without a size"
		}
		name := e.Name
		if strings.HasSuffix(name, ".c9s") {
			name = "a short name"
		}
		if e.Why != "" {
			size = ", which " + e.Why
		}
		got = append(got, string(e.Kind)+" "+name+size)
	}
	slices.Sort(got)
	want := []string{"file cut without a size", "file good", "file report.txt", "folder place gone", "foreign .DS_Store", "foreign a short name, which is damaged: its long name is missing or damaged",
		"foreign fb-01234567890123456789012345.partial", "foreign no folder, which is damaged: its folder is missing on the server",
		"foreign report.txt, which is another version of a file, to whose name on the server another program has added “ (Created by Alice)”"}
	if !slices.Equal(got, want) {
		t.Errorf("the list has %q,\nwant %q", got, want)
	}
	if l.Complete || l.Lost == "" || !strings.Contains(strings.Join(l.Warnings, "\n"), "Created by Alice") {
		t.Errorf("the list is %+v", l)
	}
	if _, err := table.List(t.Context(), in("place gone")); wire.CodeOf(err) != wire.CodeRemoteError || !strings.Contains(err.Error(), "missing on the server") {
		t.Errorf("a folder without a place: %v", err)
	}
}

// TestLongFileThatCannotBeAsked looks at a file with a long name whose server has once an error for its content. Nobody may take it for a link then, which no
// copy has.
func TestLongFileThatCannotBeAsked(t *testing.T) {
	v := made(t)
	long := strings.Repeat("long name ", 20)
	must(t, v.Put(long, "x"))
	table, s, _ := open(t, v.Tree, "open sesame")
	hasFailed := false
	s.before = func(_ int, call string) error {
		if !hasFailed && strings.HasPrefix(call, "look ") && strings.HasSuffix(call, "/contents.c9r") {
			hasFailed = true
			return wire.Errorf(wire.CodeRemoteError, "once")
		}
		return nil
	}
	if _, e, err := table.Look(t.Context(), in(long), s.Look); !hasFailed || wire.CodeOf(err) != wire.CodeRemoteError {
		t.Errorf("with an error, it is %+v, %v", e, err)
	}
	if _, e, err := table.Look(t.Context(), in(long), s.Look); err != nil || e.Kind != wire.File {
		t.Errorf("afterwards, it is %+v, %v", e, err)
	}
}

// TestDeadLinks has links on the disk of the server that lead nowhere. If one of them is something of the vault, a program that mirrors the folder must not
// take that for deleted.
func TestDeadLinks(t *testing.T) {
	v := made(t)
	must(t, v.Put("file", "x"))
	gone, err := testvault.Entry(v.Root(), "gone")
	must(t, err)
	table, s, _ := open(t, v.Tree, "open sesame")
	for _, test := range []struct {
		dead []string
		lost string
	}{{[]string{".foreign"}, ""}, {[]string{".foreign", gone[strings.LastIndexByte(gone, '/')+1:]}, "“gone” cannot be read"}} {
		s.dead = test.dead
		l, err := table.List(t.Context(), in(""))
		if must(t, err); l.Complete || len(l.Entries) != 1 || (test.lost == "") != (len(l.Dead) == 1) || !strings.HasPrefix(l.Lost, test.lost) || (test.lost == "") != (l.Lost == "") {
			t.Errorf("with %q: %+v", test.dead, l)
		}
	}
}

// TestAnotherVault puts another vault into the folder, and none.
func TestAnotherVault(t *testing.T) {
	v, other := made(t), made(t)
	must(t, v.Put("a/file", "x"))
	must(t, other.Put("a/file", "of somebody else"))
	table, s, all := open(t, maps.Clone(v.Tree), "open sesame")
	must(t, everything(table, "", map[string]string{}))
	c, err := all.Connection("c_vault")
	must(t, err)
	if c.Vault.Mark == "" || len(c.Vault.Key) == 0 || len(c.Vault.Config) == 0 {
		t.Errorf("the store keeps %+v", c.Vault)
	}
	s.change(func(tr testvault.Tree) { clear(tr); maps.Copy(tr, other.Tree) })
	for _, path := range []string{"", "a"} {
		if _, err := table.List(t.Context(), in(path)); wire.CodeOf(err) != wire.CodeWrongVault {
			t.Errorf("the list of %q in another vault: %v", path, err)
		}
	}
	if err := table.Unlock(t.Context(), "c_vault", "open sesame", true); wire.CodeOf(err) != wire.CodeWrongVault {
		t.Errorf("the same passphrase opens another vault: %v", err)
	}
	s.change(func(tr testvault.Tree) { clear(tr) })
	if _, err := table.List(t.Context(), in("")); wire.CodeOf(err) != wire.CodeWrongVault {
		t.Errorf("the list where no vault is any more: %v", err)
	}
	s.change(func(tr testvault.Tree) { maps.Copy(tr, v.Tree) })
	if _, err := table.List(t.Context(), in("a")); err != nil {
		t.Errorf("when it is back: %v", err)
	}
}

// TestLock locks and unlocks, with the passphrase in the store and without, and while the server is away.
func TestLock(t *testing.T) {
	v := made(t)
	must(t, v.Put("file", "x"))
	table, s, all := open(t, v.Tree, "open sesame")
	list := func(table *Table) error { _, err := table.List(t.Context(), in("")); return err }
	must(t, list(table))
	must(t, table.Lock(t.Context(), "c_vault"))
	s.count()
	if err := list(table); wire.CodeOf(err) != wire.CodeLocked || s.count() != 0 {
		t.Errorf("a locked vault: %v", err)
	}
	if err := list(New(all, s)); wire.CodeOf(err) != wire.CodeLocked {
		t.Errorf("a locked vault in the next engine: %v", err)
	}
	if err := table.Unlock(t.Context(), "c_vault", "another one", true); wire.CodeOf(err) != wire.CodeWrongPassword {
		t.Errorf("with a wrong passphrase: %v", err)
	}
	s.before = func(int, string) error { return wire.Errorf(wire.CodeRemoteUnreachable, "no way to the server") }
	must(t, table.Unlock(t.Context(), "c_vault", "open sesame", false)) // the copies in the store are enough
	if err := list(table); wire.CodeOf(err) != wire.CodeRemoteUnreachable {
		t.Errorf("without a network: %v", err)
	}
	s.before = nil
	must(t, list(table))
	if c, _ := all.Connection("c_vault"); c.Options[Passphrase] != "" || c.Vault.Locked {
		t.Errorf("the store has %+v", c)
	}
	next := New(all, s)
	if err := list(next); wire.CodeOf(err) != wire.CodeLocked {
		t.Errorf("without a passphrase in the store, the next engine reads: %v", err)
	}
	must(t, next.Unlock(t.Context(), "c_vault", "open sesame", true))
	must(t, list(New(all, s)))
	// Somebody gives the vault another passphrase.
	s.change(func(tr testvault.Tree) {
		must(t, cryptomator.ChangePassphrase(t.Context(), tr, "open sesame", "something else"))
	})
	must(t, list(next)) // the keys are the same
	third := New(all, s)
	s.count()
	for range 5 {
		if err := list(third); wire.CodeOf(err) != wire.CodeWrongPassword || !strings.Contains(err.Error(), "until somebody has changed it") {
			t.Errorf("with the passphrase of before: %v", err)
		}
	}
	if n := s.count(); n != 2 {
		t.Errorf("a wrong passphrase in the store was tried with %d questions", n)
	}
	must(t, third.Unlock(t.Context(), "c_vault", "something else", true))
	must(t, list(New(all, s)))
}

// edits counts the changes that push the version before out of the backup copy of the store.
type edits struct {
	store.Store
	n int
}

func (e *edits) Edit(id string, keys []store.TrustedKey, change func(*store.Connection) error) error {
	e.n++
	return e.Store.Edit(id, keys, change)
}

// TestLockEveryEvening leaves the backup copy of the store alone. In it is what somebody has changed by mistake, and not the vault of last night.
func TestLockEveryEvening(t *testing.T) {
	v := made(t)
	_, s, all := open(t, v.Tree, "open sesame")
	counted := &edits{Store: all}
	table := New(counted, s)
	for range 3 {
		must(t, table.Lock(t.Context(), "c_vault"))
		must(t, table.Unlock(t.Context(), "c_vault", "open sesame", true))
	}
	if c, err := all.Connection("c_vault"); counted.n != 0 || err != nil || c.Vault.Locked || c.Options[Passphrase] == "" {
		t.Errorf("%d changes, and the store has %+v, %v", counted.n, c, err)
	}
	for i, remember := range []bool{false, false, true, true} { // the first and the third one change what is saved
		must(t, table.Lock(t.Context(), "c_vault"))
		must(t, table.Unlock(t.Context(), "c_vault", "open sesame", remember))
		if c, _ := all.Connection("c_vault"); counted.n != 1+i/2 || c.Vault.Locked || (c.Options[Passphrase] != "") != remember {
			t.Errorf("after unlock %d, there were %d changes, and the store has %+v", i, counted.n, c)
		}
	}
}

// TestUnlockTwice types the passphrase of a vault that is open, for example to save it. Whoever reads in it goes on.
func TestUnlockTwice(t *testing.T) {
	v := made(t)
	must(t, v.Put("file", "content"))
	table, s, all := open(t, v.Tree, "open sesame")
	file, err := table.File(t.Context(), in("file"))
	must(t, err)
	stored := s.tree[strings.TrimPrefix(file.Path, base+"/")]
	content, err := file.Content(stored[:file.Head()], int64(len(stored)))
	must(t, err)
	must(t, table.Unlock(t.Context(), "c_vault", "open sesame", false))
	got, err := io.ReadAll(content.Reader(bytes.NewReader(stored[file.Head():]), 0))
	if err != nil || string(got) != "content" {
		t.Errorf("who was reading gets %q, %v", got, err)
	}
	must(t, all.Edit("c_vault", nil, func(c *store.Connection) error { c.Label = "Pictures"; return nil }))
	must(t, table.Lock(t.Context(), "c_vault"))
	if _, err := io.ReadAll(content.Reader(bytes.NewReader(stored[file.Head():]), 0)); err == nil {
		t.Error("somebody reads after the lock")
	} else if text := file.Explained(err).Error(); !strings.Contains(text, "“Pictures” is locked") {
		t.Errorf("after the lock: %s", text)
	}
}

// TestHugeVault does not fill the memory with ids, and takes no id that is too long.
func TestHugeVault(t *testing.T) {
	v := made(t)
	_, err := v.Folder("folder")
	must(t, err)
	entry, _ := entryOf(v, "folder")
	v.Tree[entry+"/dir.c9r"] = make([]byte, 5<<20)
	table, _, _ := open(t, v.Tree, "open sesame")
	l, err := table.List(t.Context(), in(""))
	if err != nil || l.Complete || len(l.Entries) != 1 || l.Entries[0].Kind != wire.Foreign {
		t.Errorf("with an id of 5 MiB: %+v, %v", l, err)
	}
	o := &opened{known: map[string]*child{}, homes: map[string]string{}}
	for i := range 100_000 {
		key := fmt.Sprint(i, strings.Repeat("x", i%4000))
		o.remember(key, &child{kind: cryptomator.Directory, id: fmt.Sprint("id", i)})
		if i%3 == 0 {
			o.forget(key)
		}
		if o.size > mostKnown {
			t.Fatalf("it remembers %d bytes", o.size)
		}
	}
	size := 0
	for key, c := range o.known {
		size += sizeOf(key, c)
	}
	if size != o.size || len(o.homes) > len(o.known) {
		t.Errorf("it remembers %d bytes and %d folders, and counts %d", size, len(o.homes), o.size)
	}
}

// TestTogether asks for many things at the same time, and nobody sends a question twice.
func TestTogether(t *testing.T) {
	v := made(t)
	must(t, v.Put("a/b/c/file", "x"))
	table, s, _ := open(t, v.Tree, "open sesame")
	s.takes = time.Millisecond
	var all sync.WaitGroup
	errs := make(chan error, 100)
	for range 100 {
		all.Go(func() {
			_, _, err := table.Look(t.Context(), in("a/b/c/file"), s.Look)
			errs <- err
		})
	}
	all.Wait()
	close(errs)
	for err := range errs {
		must(t, err)
	}
	if n := s.count(); n > 2+3+100 {
		t.Errorf("100 looks at one file have asked %d questions", n)
	}
	// The answer can come between the moment in which somebody looks for it and the one in which he asks.
	o, err := table.open(t.Context(), "c_vault")
	must(t, err)
	root := step{folder: o.keys.Root()}
	name, err := o.nameIn(root, "a")
	must(t, err)
	if _, err := o.ask(t.Context(), root, name, "a", time.Now().Add(-Fresh)); err != nil || s.count() != 0 {
		t.Errorf("somebody asks for what has just come: %v", err)
	}
	gone, stop := context.WithCancel(t.Context())
	stop()
	if _, err := table.List(gone, in("a/b/c")); !errors.Is(err, context.Canceled) && err != nil {
		t.Errorf("a list that nobody wants any more: %v", err)
	}
}
