package rcl

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/fs/object"
)

// readThrough returns the content of a file as rclone reads it.
func readThrough(t *testing.T, r *Runtime, id, path string) string {
	t.Helper()
	var content []byte
	err := r.UseSoon(t.Context(), id, func(ctx context.Context, b *Backend) error {
		o, _, err := b.Find(ctx, path)
		if err != nil {
			return err
		}
		in, err := o.Open(ctx)
		if err != nil {
			return err
		}
		content, err = io.ReadAll(in)
		return errors.Join(err, in.Close())
	})
	if err != nil {
		t.Errorf("%s:%s: %v", id, path, err)
	}
	return string(content)
}

// diskOf returns the folder of a connection to a disk.
func diskOf(s *fakeStore, id string) string {
	c, _ := s.Connection(id)
	return c.Root
}

// rclone finds what the reference means: with the root of the connection below, through lenses, and with names that look like something else.
func TestWritten(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no name there can have a : or a quote, and TestUnionOnTwoDrives tries the rest")
	}
	r, s := testRuntime(t, nil)
	home := os.Getenv("HOME")
	root := t.TempDir()
	for _, path := range []string{"srv/two:ro/a.txt", "srv/a b/b.txt", "srv/say \"no\"/c.txt", "srv/x=y/d.txt", "srv/e.txt", "srv/AC／DC/f.txt", "Guns ／ Roses/g.txt"} {
		writeFile(t, filepath.Join(root, path), path)
	}
	writeFile(t, filepath.Join(home, "docs", "home.txt"), "home")
	trustedServer(t, s, "c_nas", testssh.Config{Dir: root})
	if err := s.Edit("c_nas", nil, func(c *store.Connection) error { c.Root = "srv"; return nil }); err != nil {
		t.Fatal(err)
	}
	s.addDisk(t, "c_home", "docs") // begins in the home folder
	s.addDisk(t, "c_disk", filepath.Join(root, "srv"))
	s.addDisk(t, "c_none", root)
	if err := s.Edit("c_none", nil, withOptions(map[string]string{"encoding": "Dot"})); err != nil {
		t.Fatal(err)
	}
	s.lensOn("c_alias", "alias", on("c_nas", "a b"))
	s.lensOn("c_combine", "combine", wire.Reference{Connection: "c_nas", Path: "say \"no\"", Name: "said it"}, wire.Reference{Connection: "c_home", Name: "home"})
	s.lensOn("c_union", "union", on("c_nas", "two:ro"), on("c_disk", "x=y"), on("c_alias", ""), on("c_combine", "said it"), on(wire.LocalID, inBuiltIn(filepath.Join(home, "docs"))),
		on("c_nas", "AC‛／DC"), on("c_none", "Guns ‛／ Roses"))
	l, err := r.List(t.Context(), "c_union", "")
	if err != nil || !l.Complete || listed(l) != "file a.txt, file b.txt, file c.txt, file d.txt, file f.txt, file g.txt, file home.txt" {
		t.Errorf("got %s, %+v, %v", listed(l), l, err)
	}
	if got := readThrough(t, r, "c_union", "c.txt"); got != "srv/say \"no\"/c.txt" {
		t.Errorf("got %q", got)
	}
	// Nothing can be written there, whatever the engine thinks about it.
	err = r.use(t.Context(), "c_union", func(ctx context.Context, f fs.Fs) error { return f.Mkdir(ctx, "new") })
	if err == nil {
		t.Error("a folder was made")
	}
	s.lensOn("c_bad", "combine", wire.Reference{Connection: "c_nas", Name: "x=y"})
	s.lensOn("c_over", "chunker", on("c_bad", "x=y"))
	if err := openOnly(r, "c_over"); err == nil {
		t.Error("rclone has opened a combine with a = in a name")
	}
	c, _ := s.Connection("c_bad")
	if _, _, err := r.lenses.Written(c); wire.CodeOf(err) != wire.CodeOptionInvalid {
		t.Errorf("got %v", err)
	}
}

// rclone hides that a part of a union cannot be read as long as another one answers. The engine does not.
func TestUnionSaysWhatIsMissing(t *testing.T) {
	r, s := testRuntime(t, nil)
	one, two := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(one, "docs", "a.txt"), "a")
	writeFile(t, filepath.Join(one, "only here", "b.txt"), "b")
	writeFile(t, filepath.Join(two, "docs", "c.txt"), "c")
	_ = os.Symlink("nowhere", filepath.Join(two, "docs", "link"))
	s.addDisk(t, "c_one", one)
	s.addDisk(t, "c_two", two)
	writeFile(t, filepath.Join(one, "mixed", "name"), "a file")
	writeFile(t, filepath.Join(two, "mixed", "name", "d.txt"), "in a folder")
	s.lensOn("c_union", "union", on("c_one", ""), on("c_two", ""))
	s.lensOn("c_hash", "hasher", on("c_union", ""))
	s.lensOn("c_over", "chunker", on("c_hash", ""))
	list := func(path string) wire.Listing {
		l, err := r.List(t.Context(), "c_union", path)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	if l := list("docs"); !l.Complete || listed(l) != "file docs/a.txt, file docs/c.txt, link docs/link" {
		t.Errorf("got %s, %+v", listed(l), l)
	}
	if l := list("only here"); !l.Complete || listed(l) != "file only here/b.txt" { // a folder that one part does not have is not missing there
		t.Errorf("got %s, %+v", listed(l), l)
	}
	if _, err := r.Stat(t.Context(), "c_union", "docs/none"); wire.CodeOf(err) != wire.CodePathNotFound {
		t.Errorf("got %v", err)
	}
	if l := list("mixed"); l.Complete || !strings.Contains(l.Lost, `a file and a folder with the name "name"`) {
		t.Errorf("only one of the two is shown: got %s, %+v", listed(l), l)
	}
	s.add("c_store", "memory", nil)
	if err := r.use(t.Context(), "c_store", func(ctx context.Context, f fs.Fs) error {
		_, err := f.Put(ctx, strings.NewReader("a"), object.NewStaticObjectInfo("one-name/name.bin", time.Now(), 1, true, nil, nil))
		_, deepErr := f.Put(ctx, strings.NewReader("b"), object.NewStaticObjectInfo("one-name/name/b.txt.bin", time.Now(), 1, true, nil, nil))
		return errors.Join(err, deepErr)
	}); err != nil {
		t.Fatal(err)
	}
	s.lensOn("c_small", "compress", on("c_store", "one-name"))
	if l, err := r.List(t.Context(), "c_small", ""); err != nil || !l.Complete || listed(l) != "file name, folder name" {
		t.Errorf("both are shown: got %s, %+v, %v", listed(l), l, err)
	}
	if os.Geteuid() == 0 || runtime.GOOS == "windows" {
		return // who can read everything, and on Windows a mode closes no folder
	}
	docs := filepath.Join(two, "docs")
	if err := os.Chmod(docs, 0); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(docs, 0o700) }()
	if l := list("docs"); l.Complete || l.Lost == "" || listed(l) != "file docs/a.txt" || len(l.Warnings) == 0 {
		t.Errorf("got %s, %+v", listed(l), l)
	}
	if _, err := r.Stat(t.Context(), "c_union", "docs/none"); err == nil || wire.CodeOf(err) == wire.CodePathNotFound {
		t.Errorf("nobody knows that it is missing: got %v", err)
	}
	if err := os.Rename(two, two+"-away"); err != nil { // the disk of one part
		t.Fatal(err)
	}
	defer func() { _ = os.Rename(two+"-away", two); docs = filepath.Join(two, "docs") }()
	if l := list("docs"); l.Complete || listed(l) != "file docs/a.txt" {
		t.Errorf("without a disk: got %s, %+v", listed(l), l)
	}
	if l, err := r.List(t.Context(), "c_over", "docs"); err != nil || l.Complete || l.Lost == "" {
		t.Errorf("a hasher in between hides it: got %+v, %v", l, err)
	}
}

// If a server answers rclone with an error and is there again a moment later, nothing is missing.
func TestUnionAfterAHiccup(t *testing.T) {
	r, s := testRuntime(t, nil)
	var server *testssh.Server
	var isArmed atomic.Bool
	server = trustedServer(t, s, "c_nas", testssh.Config{OnList: func(path string) {
		if path == "/photos" && isArmed.CompareAndSwap(true, false) {
			server.DropConnections()
		}
	}})
	server.Mkdir("/photos")
	server.WriteFile("/photos/a.jpg.bin", "a") // as a compress writes it
	s.addDisk(t, "c_disk", t.TempDir())
	s.lensOn("c_union", "union", on("c_disk", ""), on("c_nas", ""))
	s.lensOn("c_chunks", "chunker", on("c_union", ""))
	s.lensOn("c_small", "compress", on("c_union", ""))
	s.lensOn("c_side", "combine", wire.Reference{Connection: "c_union", Name: "side"})
	s.lensOn("c_in", "chunker", on("c_side", "side"))
	writeFile(t, filepath.Join(diskOf(s, "c_disk"), "photos", "b.jpg.bin"), "b")
	for id, want := range map[string]string{"c_union": "file photos/a.jpg.bin, file photos/b.jpg.bin", "c_chunks": "file photos/a.jpg.bin, file photos/b.jpg.bin",
		"c_small": "file photos/a.jpg, file photos/b.jpg", "c_in": "file photos/a.jpg.bin, file photos/b.jpg.bin"} {
		if err := openOnly(r, id); err != nil {
			t.Fatal(id, err)
		}
		isArmed.Store(true)
		l, err := r.List(t.Context(), id, "photos")
		if err != nil || !l.Complete || listed(l) != want || isArmed.Load() {
			t.Errorf("%s: got %s, %+v, %v", id, listed(l), l, err)
		}
	}
}

// A file without one of its parts is not in the list of rclone, and the engine says so. What a crash has left of a file is no file.
func TestChunkerSaysWhatIsMissing(t *testing.T) {
	r, s := testRuntime(t, nil)
	root := t.TempDir()
	for path, content := range map[string]string{
		"whole/good.mkv": `{"ver":1,"size":2,"nchunks":2}`, "whole/good.mkv.rclone_chunk.001": "0", "whole/good.mkv.rclone_chunk.002": "1",
		"whole/left.mkv.rclone_chunk.001": "0", "whole/left.mkv.rclone_chunk.001_abcd": "0",
		"cut/film.mkv": `{"ver":1,"size":3,"nchunks":3}`, "cut/film.mkv.rclone_chunk.001": "0", "cut/film.mkv.rclone_chunk.003": "2",
		"plain/good.mkv.7": "0", "plain/good.mkv.8": "1", "plain/left.mkv.7_abcd": "0", "plain/left.mkv._meta": "0", "plain/version.6": "a file of its own",
		"plaincut/film.mkv.7": "0", "plaincut/film.mkv.9": "2",
		"small/good.mkv.bin": "0", "small/good.mkv.json": "{}", "smallcut/film.mkv.json": "{}",
	} {
		writeFile(t, filepath.Join(root, path), content)
	}
	s.addDisk(t, "c_disk", root)
	s.lensOn("c_chunks", "chunker", on("c_disk", ""))
	if l, err := r.List(t.Context(), "c_chunks", "whole"); err != nil || !l.Complete || listed(l) != "file whole/good.mkv" {
		t.Errorf("got %s, %+v, %v", listed(l), l, err)
	}
	_ = s.Add(store.Connection{ID: "c_plain", Label: "plain", Type: "chunker", Options: map[string]string{"meta_format": "none", "hash_type": "none", "name_format": "*.#", "start_from": "7"},
		BuildsOn: []wire.Reference{on("c_disk", "")}})
	s.lensOn("c_small", "compress", on("c_disk", ""))
	if l, err := r.List(t.Context(), "c_plain", "plain"); err != nil || !l.Complete || listed(l) != "file plain/good.mkv, file plain/version.6" {
		t.Errorf("without notes: got %s, %+v, %v", listed(l), l, err)
	}
	if l, err := r.List(t.Context(), "c_small", "small"); err != nil || !l.Complete || listed(l) != "file small/good.mkv" {
		t.Errorf("a compress: got %s, %+v, %v", listed(l), l, err)
	}
	for at, want := range map[[2]string]string{{"c_chunks", "cut"}: "some of its parts are missing", {"c_plain", "plaincut"}: "some of its parts are missing", {"c_small", "smallcut"}: "rclone has not found its content"} {
		if l, err := r.List(t.Context(), at[0], at[1]); err != nil || l.Complete || l.Lost != `"film.mkv" is not shown, because `+want {
			t.Errorf("%s: got %s, %+v, %v", at, listed(l), l, err)
		}
	}
}

// While a part is gone, a file that comes after it can be an older version. A part that nobody has asked for the file does not matter.
func TestFileOfAUnionWithoutAPart(t *testing.T) {
	r, s := testRuntime(t, func(l *limits) { l.looked = 0 }) // so that nothing counts that was there a moment ago
	root := t.TempDir()
	s.addDisk(t, "c_disk", root)
	trustedServer(t, s, "c_nas", testssh.Config{Dir: root})
	v := newVault(t, filepath.Join(root, "one", "vault"), "right")
	s.addVault("c_vault", "right", on("c_nas", "one/vault"))
	s.addDisk(t, "c_two", t.TempDir())
	s.lensOn("c_inner", "union", on("c_disk", "one"), on("c_disk", "three"))
	s.lensOn("c_side", "combine", wire.Reference{Connection: "c_nas", Path: "one", Name: "side"}, wire.Reference{Connection: "c_disk", Path: "three", Name: "other"})
	writeFile(t, filepath.Join(root, "one", "a.txt"), "new")
	v.write("a.txt", 3)
	writeFile(t, filepath.Join(root, "three", "b.txt"), "b")
	writeFile(t, filepath.Join(diskOf(s, "c_two"), "a.txt"), "old")
	for name, first := range map[string]wire.Reference{"a disk": on("c_disk", "one"), "a server": on("c_nas", "one"), "an encrypted folder": on("c_vault", ""),
		"a union": on("c_inner", ""), "a combine": on("c_side", "side")} {
		for policy, order := range map[string][]wire.Reference{"ff": {first, on("c_two", "")}, "newest": {on("c_two", ""), first}} {
			_ = s.Add(store.Connection{ID: "c_union", Label: "union", Type: "union", Options: map[string]string{"search_policy": policy}, BuildsOn: order})
			s.lensOn("c_small", "chunker", on("c_union", ""))
			r.Invalidate("c_union")
			r.Invalidate("c_small")
			for _, id := range []string{"c_union", "c_small"} {
				find := func() error {
					return r.UseSoon(t.Context(), id, func(ctx context.Context, b *Backend) error {
						_, _, err := b.Find(ctx, "a.txt")
						return err
					})
				}
				if err := find(); err != nil {
					t.Errorf("%s, %s, %s: %v", name, policy, id, err)
				}
				if err := os.Rename(filepath.Join(root, "one"), filepath.Join(root, "away")); err != nil {
					t.Fatal(err)
				}
				if err := find(); wire.CodeOf(err) != wire.CodeRemoteError || err == nil || !strings.Contains(err.Error(), "is not there") {
					t.Errorf("%s is away, %s, %s: got %v", name, policy, id, err)
				}
				if err := os.Rename(filepath.Join(root, "away"), filepath.Join(root, "one")); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	// What comes after the folder with the file does not matter. In a chunker, it can have the parts of a file, and only a note says so.
	for path, content := range map[string]string{"film": `{"ver":1,"size":2,"nchunks":2}`, "film.rclone_chunk.001": "0", "film.rclone_chunk.002": "1", "cut": `{"ver":1,"size":2,"nchunks":2}`} {
		writeFile(t, filepath.Join(diskOf(s, "c_two"), path), content)
	}
	s.lensOn("c_union", "union", on("c_two", ""), on("c_disk", "gone"))
	_ = s.Add(store.Connection{ID: "c_plain", Label: "plain", Type: "chunker", Options: map[string]string{"meta_format": "none", "hash_type": "none"}, BuildsOn: []wire.Reference{on("c_union", "")}})
	r.Invalidate("c_union")
	r.Invalidate("c_small")
	for at, want := range map[[2]string]string{{"c_union", "a.txt"}: "", {"c_small", "a.txt"}: "", {"c_small", "film"}: "", {"c_small", "cut"}: "the parts of this file are missing", {"c_plain", "film"}: "is not there"} {
		err := r.UseSoon(t.Context(), at[0], func(ctx context.Context, b *Backend) error {
			_, _, err := b.Find(ctx, at[1])
			return err
		})
		if want == "" && err != nil || want != "" && (wire.CodeOf(err) != wire.CodeRemoteError || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: got %v", at, err)
		}
	}
	if got := readThrough(t, r, "c_union", "a.txt"); got != "old" {
		t.Errorf("got %q", got)
	}
}

// Whether a folder is there is one question for each file, however often somebody reads it, and however many parts it has.
func TestUnionAsksOnce(t *testing.T) {
	r, s := testRuntime(t, nil)
	var asked atomic.Int64
	trustedServer(t, s, "c_nas", testssh.Config{OnStat: func(path string) {
		if path == "/" {
			asked.Add(1)
		}
	}})
	root := t.TempDir()
	s.addDisk(t, "c_disk", root)
	s.lensOn("c_union", "union", on("c_nas", ""), on("c_disk", ""))
	s.lensOn("c_chunks", "chunker", on("c_union", ""))
	for path, content := range map[string]string{"film": `{"ver":1,"size":2,"nchunks":2}`, "film.rclone_chunk.001": "0", "film.rclone_chunk.002": "1"} {
		writeFile(t, filepath.Join(root, path), content)
	}
	if err := openOnly(r, "c_chunks"); err != nil {
		t.Fatal(err)
	}
	for i, want := range []int64{1, 0, 1} {
		if i == 2 { // another version
			writeFile(t, filepath.Join(root, "film.rclone_chunk.002"), "12")
			writeFile(t, filepath.Join(root, "film"), `{"ver":1,"size":3,"nchunks":2}`)
		}
		asked.Store(0)
		if got := readThrough(t, r, "c_chunks", "film"); got != []string{"01", "01", "012"}[i] || asked.Load() != want {
			t.Errorf("%d: got %q after %d questions, want %d", i, got, asked.Load(), want)
		}
	}
}

// The cipher of rclone panics over a name that is too long, and below a union that would end the engine.
func TestLongNamesBelowAUnion(t *testing.T) {
	r, s := testRuntime(t, nil)
	s.addDisk(t, "c_disk", t.TempDir())
	s.addDisk(t, "c_plain", t.TempDir())
	s.addVault("c_vault", "right", on("c_disk", ""))
	s.addVault("c_twice", "right", on("c_vault", ""), "filename_encryption", "obfuscate")
	s.lensOn("c_small", "compress", on("c_vault", ""))
	s.lensOn("c_side", "combine", wire.Reference{Connection: "c_vault", Name: "side"})
	for below, name := range map[string]string{"c_vault": strings.Repeat("x", 2048), "c_twice": strings.Repeat("!", 1100), "c_small": strings.Repeat("x", 2045), "c_side": strings.Repeat("x", 3000)} {
		id := s.lensOn("c_union_"+below, "union", on(below, ""), on("c_plain", ""))
		for _, path := range []string{name, "side/" + name + "/a.txt"} {
			_, err := r.List(t.Context(), id, path)
			wantCode(t, err, wire.CodeBadRequest)
			err = r.UseSoon(t.Context(), id, func(ctx context.Context, b *Backend) error {
				_, _, err := b.Find(ctx, path)
				return err
			})
			wantCode(t, err, wire.CodeBadRequest)
		}
		if _, err := r.Stat(t.Context(), id, name[:200]); wire.CodeOf(err) != wire.CodePathNotFound {
			t.Errorf("%s: a name that a disk can have: got %v", id, err)
		}
	}
}

// Whoever waits for a union sees no progress before it is open. So that does not wait for the whole list of a large folder.
func TestUnionOnALargeFolder(t *testing.T) {
	r, s := testRuntime(t, func(l *limits) { l.call = 10 * time.Second })
	root, isOver := t.TempDir(), make(chan struct{})
	defer close(isOver)
	writeFile(t, filepath.Join(root, "docs", "a.txt"), "a")
	trustedServer(t, s, "c_nas", testssh.Config{Dir: root, Links: testssh.Honest, AlsoLists: make([]string, 1000), OnNames: func(path string, offset int64) {
		if inBuiltIn(strings.TrimSuffix(path, "/")) == inBuiltIn(root) && offset >= 300 {
			<-isOver
		}
	}})
	s.addDisk(t, "c_disk", t.TempDir())
	s.lensOn("c_union", "union", on("c_nas", inBuiltIn(root)), on("c_disk", ""))
	if err := openOnly(r, "c_union"); err != nil {
		t.Error(err)
	}
}

// Only a list through one of the three costs more than one of the server.
func TestListsOfAUnion(t *testing.T) {
	o := newOnServer(t, nil)
	o.WriteFile("/vault/a.txt", "a")
	o.s.add("c_old", "combine", map[string]string{"upstreams": "a=c_nas:vault"})
	o.s.lensOn("c_union", "union", on("c_nas", "vault"), on("c_nas", ""))
	for id, want := range map[string]int64{"c_old": 1, "c_union": 4} {
		if err := openOnly(o.r, id); err != nil {
			t.Fatal(err)
		}
		o.lists.Store(0)
		l, err := o.r.List(t.Context(), id, map[string]string{"c_old": "a"}[id])
		if got := o.lists.Load(); err != nil || got != want || len(l.Entries) == 0 {
			t.Errorf("%s: %d lists for %+v, %v; want %d", id, got, l, err, want)
		}
	}
	// If a look has taken longer than an opening may, the next opening does not begin with it again.
	o.s.addVault("c_vault", "right", on("c_nas", "vault"))
	o.s.lensOn("c_union", "union", on("c_vault", ""), on("c_nas", ""))
	var lists []int64
	for range 2 {
		o.r.Invalidate("c_union")
		o.lists.Store(0)
		if err := openOnly(o.r, "c_union"); err != nil {
			t.Fatal(err)
		}
		lists = append(lists, o.lists.Load())
	}
	if lists[1] != lists[0]-1 {
		t.Errorf("the two openings have made %d lists", lists)
	}
}

// A link that leads nowhere is no file, whatever rclone makes of it, also below an encrypted folder.
func TestUnionOverDeadLinks(t *testing.T) {
	r, s := testRuntime(t, nil)
	root := t.TempDir()
	trustedServer(t, s, "c_nas", testssh.Config{Dir: root})
	s.addDisk(t, "c_disk", t.TempDir())
	v := newVault(t, filepath.Join(root, "vault"), "right")
	s.addVault("c_vault", "right", on("c_nas", "vault"))
	s.lensOn("c_union", "union", on("c_nas", "docs"), on("c_vault", ""), on("c_disk", ""))
	writeFile(t, filepath.Join(root, "docs", "a.txt"), "a")
	v.write("b.txt", 1)
	if err := errors.Join(os.Symlink("nowhere", filepath.Join(root, "docs", "dead")), os.Symlink("nowhere", filepath.Join(root, "vault", v.cipher.EncryptFileName("gone")))); err != nil {
		t.Fatal(err)
	}
	l, err := r.List(t.Context(), "c_union", "")
	slices.Sort(l.Dead)
	if err != nil || l.Complete || l.Lost != "" || listed(l) != "file a.txt, file b.txt" || !slices.Equal(l.Dead, []string{"dead", "gone"}) {
		t.Errorf("got %s, %+v, %v", listed(l), l, err)
	}
	if _, err := r.Stat(t.Context(), "c_union", "dead"); wire.CodeOf(err) != wire.CodeRemoteError || err == nil {
		t.Errorf("got %v", err)
	}
}

// One wrong password is sent once, and not once for each part. And whoever asks hears which connection it is.
func TestUnionSignsInOnce(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := trustedServer(t, s, "c_nas", testssh.Config{})
	server.Mkdir("/a")
	server.Mkdir("/b")
	other := trustedServer(t, s, "c_other", testssh.Config{})
	if err := s.Edit("c_nas", nil, withOptions(map[string]string{"pass": obscure.MustObscure("wrong")})); err != nil {
		t.Fatal(err)
	}
	s.lensOn("c_alias", "alias", on("c_nas", "a"))
	s.lensOn("c_union", "union", on("c_other", ""), on("c_alias", ""), on("c_nas", "a"), on("c_nas", "b"))
	_, err := r.List(t.Context(), "c_union", "")
	if e := wantCode(t, err, wire.CodeRemoteAuthFailed); e.Details == nil || e.Details.Connection != "c_nas" || server.WrongPasswords() != 1 {
		t.Errorf("got %v with %+v after %d wrong passwords", e, e.Details, server.WrongPasswords())
	}
	other.Close()
	r.Invalidate("c_other")
	_, err = r.List(t.Context(), "c_union", "")
	if e := wantCode(t, err, wire.CodeRemoteUnreachable); e.Details == nil || e.Details.Connection != "c_other" {
		t.Errorf("got %v with %+v", e, e.Details)
	}
}

// Each of the three can stand on an encrypted folder, also with a trash and a file of the system in it. rclone would refuse the whole folder
// for these two, or leave them out without a word.
func TestOverAnEncryptedFolder(t *testing.T) {
	r, s := testRuntime(t, nil)
	root := t.TempDir()
	s.addDisk(t, "c_disk", root)
	v := newVault(t, filepath.Join(root, "vault"), "right")
	s.addVault("c_vault", "right", on("c_disk", "vault"))
	s.addDisk(t, "c_plain", t.TempDir())
	writeFile(t, filepath.Join(root, "vault", ".DS_Store"), "x")
	writeFile(t, filepath.Join(root, "vault", ".filebridge-trash", "2026-12-28_140322_abc", "old.txt"), "x")

	// rclone's own program makes what is there, so the options of the engine are left out.
	three := map[string]string{"c_chunks": "chunker", "c_small": "compress"}
	for id, typ := range three {
		s.lensOn(id, typ, on("c_vault", id))
		s.add("c_make_"+id, typ, map[string]string{"remote": "c_vault:" + id, "chunk_size": "10"})
	}
	s.lensOn("c_union", "union", on("c_vault", ""), on("c_plain", ""))
	v.write("letter.txt", 100)
	for id := range three {
		content := strings.Repeat("hello ", 100)
		if err := r.use(t.Context(), "c_make_"+id, func(ctx context.Context, f fs.Fs) error {
			_, err := f.Put(ctx, strings.NewReader(content), object.NewStaticObjectInfo("big.txt", time.Now(), int64(len(content)), true, nil, nil))
			return err
		}); err != nil {
			t.Fatal(id, err)
		}
		folder := filepath.Join(root, "vault", v.cipher.EncryptDirName(id))
		writeFile(t, filepath.Join(folder, ".DS_Store"), "x")
		writeFile(t, filepath.Join(folder, ".filebridge-trash", "2026-12-28_140322_abc", "old.txt"), "x")
		l, err := r.List(t.Context(), id, "")
		if err != nil || !l.Complete || listed(l) != "file big.txt, foreign .DS_Store" {
			t.Errorf("%s: got %s, %+v, %v", id, listed(l), l, err)
		}
		if got := readThrough(t, r, id, "big.txt"); got != content {
			t.Errorf("%s: got %d bytes", id, len(got))
		}
	}
	l, err := r.List(t.Context(), "c_union", "")
	if err != nil || !l.Complete || listed(l) != "file letter.txt, folder c_chunks, folder c_small, foreign .DS_Store" {
		t.Errorf("got %s, %+v, %v", listed(l), l, err)
	}
	s.lensOn("c_side", "combine", wire.Reference{Connection: "c_vault", Name: "v"}, wire.Reference{Connection: "c_plain", Name: "p"})
	s.lensOn("c_all", "union", on("c_side", ""), on("c_plain", ""))
	s.lensOn("c_one", "union", on("c_side", "v"), on("c_plain", ""))
	for id, folder := range map[string]string{"c_all": "v", "c_one": ""} {
		l, err := r.List(t.Context(), id, folder)
		below := strings.TrimPrefix(folder+"/", "/")
		if want := "file " + below + "letter.txt, folder " + below + "c_chunks, folder " + below + "c_small, foreign " + below + ".DS_Store"; err != nil || !l.Complete || listed(l) != want {
			t.Errorf("%s: got %s, %+v, %v", id, listed(l), l, err)
		}
	}
	if _, err := r.Stat(t.Context(), "c_union", ".DS_Store"); wire.CodeOf(err) != wire.CodePathNotFound {
		t.Errorf("a foreign file is found: %v", err)
	}
	if got := readThrough(t, r, "c_union", "letter.txt"); len(got) != 100 {
		t.Errorf("got %d bytes", len(got))
	}

	// With a wrong password nothing is opened.
	s.addVault("c_vault", "wrong", on("c_disk", "vault"))
	r.Invalidate("c_vault")
	for _, id := range []string{"c_union", "c_chunks", "c_small"} {
		_, err := r.List(t.Context(), id, "")
		if e := wantCode(t, err, wire.CodeWrongPassword); e.Details == nil || e.Details.Connection != "c_vault" {
			t.Errorf("%s: got %v with %+v", id, e, e.Details)
		}
	}
	s.addVault("c_vault", "right", on("c_disk", "vault"), "filename_encryption", "off")
	r.Invalidate("c_vault")
	_, err = r.List(t.Context(), "c_union", "")
	if e := wantCode(t, err, wire.CodeWrongPassword); !strings.Contains(e.Message, "other settings") {
		t.Errorf("got %v", e)
	}
}
