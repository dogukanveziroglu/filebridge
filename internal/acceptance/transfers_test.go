//go:build unix

package acceptance

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests are about copying, section 8 of docs/design/engine.md.

// copy starts a transfer.
func (e *engine) copy(onConflict string, target wire.Location, sources ...wire.Location) string {
	e.t.Helper()
	var t wire.Transfer
	err := e.do(http.MethodPost, "/v1/transfers", wire.NewTransfer{Sources: wire.Sources(sources...), Target: &target, OnConflict: onConflict}, &t)
	if err != nil {
		e.t.Fatal(err)
	}
	return t.ID
}

// transfer asks about a transfer, or does something with it.
func (e *engine) transfer(method, id, action string) wire.Transfer {
	e.t.Helper()
	var t wire.Transfer
	if err := e.do(method, "/v1/transfers/"+id+action, nil, &t); err != nil {
		e.t.Fatal(err)
	}
	return t
}

func (e *engine) await(id, what string, ok func(wire.Transfer) bool) wire.Transfer {
	e.t.Helper()
	// It can take as long as something goes on, because a computer of the CI with few cores runs many copies at once. If the system does not
	// say that a connection has ended, rclone waits for five minutes.
	var last string
	for deadline := time.Now(); ; time.Sleep(5 * time.Millisecond) {
		t := e.transfer(http.MethodGet, id, "")
		if ok(t) {
			return t
		}
		now := fmt.Sprint(t.State, t.Files, t.Bytes, t.Reason != nil)
		if t.Objects != nil {
			now += fmt.Sprint(*t.Objects)
		}
		if now != last {
			last, deadline = now, time.Now().Add(8*time.Minute)
		}
		if time.Now().After(deadline) {
			for _, it := range e.items(id, "") {
				if it.State != wire.ItemDone {
					e.t.Logf("%q: %s after %d attempts, %+v", it.Source.Path, it.State, it.Attempts, it.Error)
				}
			}
			e.t.Fatalf("the transfer is never %s: %s", what, summary(t))
		}
	}
}

func (e *engine) finished(id string) wire.Transfer {
	e.t.Helper()
	return e.await(id, "finished", func(t wire.Transfer) bool { return t.State == wire.TransferFinished })
}

// complete waits for the end of a transfer, which has to copy everything.
func (e *engine) complete(id string) wire.Transfer {
	e.t.Helper()
	t := e.finished(id)
	if t.Files.Done != t.Files.Total || t.Files.Skipped+t.Files.Failed != 0 || t.Bytes.Done != t.Bytes.Total || t.Reason != nil || len(t.Warnings) != 0 {
		e.t.Errorf("not everything was copied: %+v, failed %+v, skipped %+v", t, e.items(id, wire.ItemFailed), e.items(id, wire.ItemSkipped))
	}
	return t
}

func (e *engine) items(id string, state wire.ItemState) []wire.TransferItem {
	e.t.Helper()
	var all []wire.TransferItem
	query := url.Values{"state": {string(state)}}
	for {
		var page wire.TransferItems
		if err := e.do(http.MethodGet, "/v1/transfers/"+id+"/items?"+query.Encode(), nil, &page); err != nil {
			e.t.Fatal(err)
		}
		all = append(all, page.Items...)
		if page.Next == nil {
			return all
		}
		query.Set("cursor", *page.Next)
	}
}

// tree describes files and folders by their path. A file has its hash, its size and the
// second of its last change. The path of a folder ends with /, and it has "".
type tree map[string]string

func readTree(t *testing.T, root string) tree {
	t.Helper()
	all := tree{}
	var files []string
	err := plain.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		switch {
		case path != root && errors.Is(err, fs.ErrNotExist) && isInTrash(path[len(root)+1:]):
			delete(all, path[len(root)+1:]+"/") // the engine takes an empty trash away right after a transfer has ended
			return nil
		case err != nil || path == root:
			return err
		case d.IsDir():
			all[path[len(root)+1:]+"/"] = ""
		case d.Type().IsRegular():
			files = append(files, path)
		default:
			all[path[len(root)+1:]] = d.Type().String()
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for part := range slices.Chunk(files, len(files)/8+1) {
		wg.Go(func() {
			for _, path := range part {
				text, err := describe(path)
				if err != nil {
					t.Error(err)
				}
				mu.Lock()
				all[path[len(root)+1:]] = text
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return all
}

// readFiles returns the content of all files in a folder, and "" for each folder.
func readFiles(t *testing.T, root string) map[string]string {
	t.Helper()
	if isVault(root) {
		return filesInVault(t, root)
	}
	all := map[string]string{}
	for path := range readTree(t, root) {
		if all[path] = ""; !strings.HasSuffix(path, "/") {
			all[path] = readFile(t, filepath.Join(root, path))
		}
	}
	return all
}

func describe(path string) (string, error) {
	f, err := plain.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	size, err := io.Copy(h, f)
	if err != nil {
		return "", err
	}
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s %d %d", hex.EncodeToString(h.Sum(nil)), size, info.ModTime().Unix()), nil
}

func wantTree(t *testing.T, root string, want tree) {
	t.Helper()
	compareTrees(t, root, readTree(t, root), want)
}

func compareTrees[T ~map[string]string](t *testing.T, where string, got, want T) {
	t.Helper()
	problems := 0
	report := func(format string, args ...any) {
		if problems++; problems <= 10 {
			t.Errorf(where+": "+format, args...)
		}
	}
	for _, path := range slices.Sorted(maps.Keys(got)) {
		if text, ok := want[path]; !ok {
			report("%q should not be there", path)
		} else if got[path] != text {
			report("%q is %.200q, want %.200q", path, got[path], text)
		}
	}
	for _, path := range slices.Sorted(maps.Keys(want)) {
		if _, ok := got[path]; !ok {
			report("%q is missing", path)
		}
	}
	if problems > 10 {
		t.Errorf("%s: %d more problems", where, problems-10)
	}
}

// longName is as long as the disk of a place allows, or nearly.
var longName = "a name that is as long as most disks allow, " + strings.Repeat("ş", min(200, longestName()-len("a name that is as long as most disks allow, "))/len("ş"))

// makeTree writes about n small files, one large one and everything that is easily lost or
// mixed up. It returns what a copy of the tree looks like at a target that can hold it all.
func makeTree(t *testing.T, root string, n int, large int64) tree {
	t.Helper()
	random := rand.NewChaCha8([32]byte{4, 7, 1, 1})
	numbers := rand.New(random)
	write := func(path string, size int64) {
		t.Helper()
		full := filepath.Join(root, path)
		if err := plain.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		f, err := plain.Create(full, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.CopyN(f, random, size)
		changed := time.Unix(1_000_000_000+numbers.Int64N(700_000_000), 0)
		if err := errors.Join(err, f.Close(), plain.Chtimes(full, changed, changed)); err != nil {
			t.Fatal(err)
		}
	}
	for i := range n {
		write(fmt.Sprintf("many/%02d/%d/file %d.dat", i%20, i%3, i), numbers.Int64N(4096))
	}
	write("large.bin", large)
	for _, name := range []string{
		"empty.txt", "many/empty", "İstanbul gezisi/ığüşöçİĞÜŞÖÇ.txt", "Çalışma, İğdır: ş/şarkı.mp3",
		".hidden", ".config/.hidden too", "-rf", "a, b: c.txt", " space at both ends ", "100%25 #?&+.txt",
		"two\nlines", "dot at the end.", "archive.tar.gz", "fb-abc.partial", "quote ' and \" and $(x)",
		longName,
	} {
		write(name, numbers.Int64N(100))
	}
	if err := plain.WriteFile(filepath.Join(root, "empty.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{"empty folder", "deep/empty/folders", "boş klasör"} {
		if err := plain.MkdirAll(filepath.Join(root, folder), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	const nfc, nfd = "caf\u00e9", "cafe\u0301"
	if keepsApart(t, "a", "A") {
		write("Case.txt", 10)
		write("case.txt", 11)
		write("Photos/a.jpg", 12)
		write("photos/a.jpg", 13)
	} else {
		t.Log("this disk does not tell upper from lower case, so such names are not tested")
	}
	if !keepsApart(t, nfc, nfd) {
		t.Log("this disk takes the two forms of é for one, so they are not tested")
		return readTree(t, root)
	}
	write(nfd+".txt", 14)
	write(nfc+".txt", 15)
	write(nfd+"/menu", 16)
	write(nfc+"/menu", 17)
	want := readTree(t, root)
	// Many targets cannot hold both forms, so the second one gets another name.
	for _, name := range []string{".txt", "/", "/menu"} {
		other := " (2)" + name
		want[nfc+other] = want[nfc+name]
		delete(want, nfc+name)
	}
	return want
}

// keepsApart reports whether the disk for temporary files can have both names in one folder.
func keepsApart(t *testing.T, one, other string) bool {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{one, other} {
		if err := plain.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := plain.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return len(entries) == 2
}

func TestCopyInAllDirections(t *testing.T) {
	t.Parallel()
	e := start(t)
	source := t.TempDir()
	want := makeTree(t, source, 2000, 300<<20)
	before := readTree(t, source)
	files, bytes := int64(0), int64(0)
	for path, text := range want {
		if !strings.HasSuffix(path, "/") {
			var hash string
			var size, changed int64
			if _, err := fmt.Sscan(text, &hash, &size, &changed); err != nil {
				t.Fatal(err)
			}
			files, bytes = files+1, bytes+size
		}
	}
	onDisk := e.add("local", source, nil)
	onServer := e.addTrusted(testssh.Start(t, testssh.Config{Dir: source}))

	// All at the same time.
	copies, targets := map[string]string{}, map[string]string{}
	begin := time.Now()
	for _, way := range []struct{ name, from, to string }{
		{"from the disk to a server", onDisk, "sftp"},
		{"from a server to the disk", onServer, "local"},
		{"between two servers", onServer, "sftp"},
	} {
		folder := t.TempDir()
		var to string
		if way.to == "local" {
			to = e.add("local", folder, nil)
		} else {
			to = e.addTrusted(testssh.Start(t, testssh.Config{Dir: folder}))
		}
		targets[way.name] = folder
		copies[way.name] = e.copy("", wire.Location{Connection: to}, wire.Location{Connection: way.from})
	}
	for name, id := range copies {
		got := e.complete(id)
		if got.Files.Total != files || got.Bytes.Total != bytes || !got.Scanned {
			t.Errorf("%s: %+v, want %d files and %d bytes", name, got, files, bytes)
		}
		items := e.items(id, "")
		if len(items) != int(files) {
			t.Errorf("%s: %d items, want %d", name, len(items), files)
		}
		for _, item := range items {
			if item.State != wire.ItemDone || item.Verified == "" || item.Attempts != 0 || item.Error != nil {
				t.Errorf("%s: %+v", name, item)
			}
		}
		wantTree(t, targets[name], want)
	}
	t.Logf("%d files with %d bytes in each direction, together in %v", files, bytes, time.Since(begin))
	wantTree(t, source, before)
}

// A path that can never work is refused at once, and leaves no transfer in the list.
func TestImpossiblePaths(t *testing.T) {
	t.Parallel()
	e := start(t)
	good := wire.Location{Connection: wire.LocalID, Path: "a"}
	for _, path := range []string{"..", "a/../b", "a/./b", `a\..\b`, "a/．．/b", "a\x00b", "/a", "a/"} {
		bad := wire.Location{Connection: wire.LocalID, Path: path}
		for field, n := range map[string]wire.NewTransfer{
			"sources": {Sources: wire.Sources(good, bad), Target: &wire.Location{Connection: wire.LocalID, Path: "b"}},
			"target":  {Sources: wire.Sources(good), Target: &bad},
		} {
			err := wantCode(t, e.do(http.MethodPost, "/v1/transfers", n, nil), wire.CodeBadRequest)
			if err.Details == nil || err.Details.Field != field {
				t.Errorf("%q as %s: %v, %+v", path, field, err, err.Details)
			}
		}
	}
	var all []wire.Transfer
	if err := e.do(http.MethodGet, "/v1/transfers", nil, &all); err != nil || len(all) != 0 {
		t.Errorf("the list has %+v, %v", all, err)
	}
}

// Servers follow links. Those that lead back to a folder above them would be read for ever.
func TestLinksThatLeadBack(t *testing.T) {
	t.Parallel()
	e := start(t)
	source, target := t.TempDir(), t.TempDir()
	err := errors.Join(
		plain.MkdirAll(filepath.Join(source, "docs", "sub"), 0o700),
		plain.WriteFile(filepath.Join(source, "docs", "a.txt"), []byte("a"), 0o600),
		plain.WriteFile(filepath.Join(source, "docs", "sub", "b.txt"), []byte("b"), 0o600),
		plain.Symlink(".", filepath.Join(source, "docs", "self")),
		plain.Symlink("..", filepath.Join(source, "docs", "sub", "up")),
		plain.Symlink("sub", filepath.Join(source, "docs", "other")), // leads to a sibling, so it is copied
	)
	if err != nil {
		t.Fatal(err)
	}
	from, to := e.addTrusted(testssh.Start(t, testssh.Config{Dir: source})), e.add("local", target, nil)
	id := e.copy("", wire.Location{Connection: to}, wire.Location{Connection: from, Path: "docs"})
	if got := e.finished(id); got.Files != (wire.FileCounts{Total: 6, Done: 3, Skipped: 3}) {
		t.Errorf("got %+v", got)
	}
	var skipped []string
	for _, item := range e.items(id, wire.ItemSkipped) {
		skipped = append(skipped, item.Source.Path)
	}
	slices.Sort(skipped)
	if want := []string{"docs/other/up", "docs/self", "docs/sub/up"}; !slices.Equal(skipped, want) {
		t.Errorf("skipped %q, want %q", skipped, want)
	}
	var names []string
	for name := range readTree(t, target) {
		names = append(names, name)
	}
	slices.Sort(names)
	if want := []string{"docs/", "docs/a.txt", "docs/other/", "docs/other/b.txt", "docs/sub/", "docs/sub/b.txt"}; !slices.Equal(names, want) {
		t.Errorf("the target has %q, want %q", names, want)
	}
}

// The list of transfers is a file in plain text, and it keeps the reason of every failure. A
// server chooses that text: it can repeat the password, and it can be as long as it likes.
func TestAnswersOfServersInTheListOfTransfers(t *testing.T) {
	t.Parallel()
	const password = "list-pass-4711"
	e := start(t)
	e.secrets = append(e.secrets, password) // engine.finish looks for it in all files
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, password, _ := r.BasicAuth()
		http.Error(w, "wrong password: "+password+strings.Repeat(" and so on", 1<<16)+" to the end", http.StatusBadRequest)
	}))
	defer server.Close()
	from := e.add("webdav", "", map[string]string{"url": server.URL, "user": "me", "pass": password})
	// The second one lists its folder, but says about one of the two files why it does not. That is
	// no error but a warning, which takes another way through the engine.
	talkative := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, password, _ := r.BasicAuth()
		w.WriteHeader(http.StatusMultiStatus)
		fmt.Fprintf(w, `<multistatus xmlns="DAV:"><response><href>/a.txt</href><propstat><status>HTTP/1.1 200 OK</status>`+
			`<prop><getcontentlength>4</getcontentlength></prop></propstat></response>`+
			`<response><href>/b.txt</href><propstat><status>HTTP/1.1 403 not for %s</status></propstat></response></multistatus>`, password)
	}))
	defer talkative.Close()
	second := e.add("webdav", "", map[string]string{"url": talkative.URL, "user": "me", "pass": password})
	target := wire.Location{Connection: e.add("local", t.TempDir(), nil)}
	id := e.copy("", target, wire.Location{Connection: from})
	incomplete := e.copy("", target, wire.Location{Connection: second})
	var stored string
	for deadline := time.Now().Add(20 * time.Second); !strings.Contains(stored, "wrong password: ") || !strings.Contains(stored, "not for "); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the two failures are not in the list, so this test proves nothing")
		}
		stored = readFile(t, filepath.Join(e.dirs.State, "state.db")) + readFile(t, filepath.Join(e.dirs.State, "state.db-wal"))
	}
	if strings.Contains(stored, password) { // now, because the end of the engine tidies the file up
		t.Error("the list has the password")
	}
	if !strings.Contains(stored, "could not be read completely") {
		t.Error("the folder has no warning, so this test proves only half")
	}
	if items := e.items(incomplete, ""); !slices.ContainsFunc(items, func(item wire.TransferItem) bool {
		return item.Error != nil && strings.Contains(item.Error.Message, "not for [redacted]")
	}) {
		t.Errorf("the reason of the server is missing: %+v", items)
	}
	// The server says it 65,536 times. The size of the file would also count its tables.
	if n := strings.Count(stored, " and so on"); n > 5_000 {
		t.Errorf("the list has %d parts of the answer", n)
	}
	// What the user gets is short too, but has both ends.
	_, err := e.list(from, "")
	texts := []string{wantCode(t, err, wire.CodeRemoteError).Message}
	for _, item := range e.items(id, "") {
		if item.Error != nil {
			texts = append(texts, item.Error.Message)
		}
	}
	for _, text := range texts {
		if len(text) > 5000 || !strings.Contains(text, "wrong password: [redacted] and so on") || !strings.Contains(text, " to the end") {
			t.Errorf("%d bytes: %.300q", len(text), text)
		}
	}
}
