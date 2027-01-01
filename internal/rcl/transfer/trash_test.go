package transfer

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/testaccess"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"golang.org/x/net/webdav"
)

func TestTrashFolder(t *testing.T) {
	t.Parallel()
	everyDisk(t, func(t *testing.T, to *target) {
		files := New(runtime)
		to.write("docs/a", "A")
		to.write("b", "B")
		name := ".filebridge-trash"
		if strings.HasSuffix(t.Name(), "/ftp") {
			name = "filebridge-trash"
		}
		for _, at := range []string{"docs/", ""} {
			for range 2 { // also if it is there already
				path, err := files.TrashFolder(t.Context(), to.at(strings.TrimSuffix(at, "/")), "2026-12-23_140322_k3v9")
				if err != nil || path != at+name+"/2026-12-23_140322_k3v9" {
					t.Fatalf("%q: %q, %v", at, path, err)
				}
			}
		}
		wantTree(t, to.root, map[string]string{
			"docs/": "", "docs/a": "A", "b": "B",
			"docs/" + name + "/": "", "docs/" + name + "/2026-12-23_140322_k3v9/": "",
			name + "/": "", name + "/2026-12-23_140322_k3v9/": "",
		})

		// Without the folder there is no trash either: its disk may not be mounted.
		before := tree(t, to.root)
		for _, path := range []string{"gone", "gone/deeper"} {
			_, err := files.TrashFolder(t.Context(), to.at(path), "op")
			if err == nil || name == ".filebridge-trash" && wire.CodeOf(err) != wire.CodePathNotFound {
				t.Errorf("%q: %v", path, err)
			}
		}
		if _, err := files.TrashFolder(t.Context(), to.at("docs"), "../x"); err == nil {
			t.Error("an operation can have any name")
		}
		wantTree(t, to.root, before)

		// What it has made goes away again if nothing is in it.
		to.write("docs/"+name+"/2026-12-23_140322_k3v9/a", "in the trash")
		for _, path := range []string{"docs", "docs/" + name + "/2026-12-23_140322_k3v9", name + "/2026-12-23_140322_k3v9", "gone/" + name + "/op"} {
			files.Tidy(t.Context(), to.at(path))
		}
		want := maps.Clone(before)
		want["docs/"+name+"/2026-12-23_140322_k3v9/a"] = "in the trash"
		switch kind := t.Name()[strings.LastIndex(t.Name(), "/")+1:]; kind {
		case "webdav", "smb": // that could take along what is in it
		default:
			delete(want, name+"/")
			delete(want, name+"/2026-12-23_140322_k3v9/")
		}
		wantTree(t, to.root, want)
	})
}

// If another account has made the trash, this one may not write into it.
func TestTrashOfAnotherAccount(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("no folder is closed")
	}
	for name, to := range map[string]*target{"local": localDisk(t), "openssh": openSSH(t, nil), "webdav": webDAV(t, nil)} {
		files := New(runtime)
		folder(t, to.root, ".filebridge-trash/op1")
		closed := filepath.Join(to.root, ".filebridge-trash")
		if err := testaccess.Shut(closed); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = testaccess.Unshut(closed) })
		path, err := files.TrashFolder(t.Context(), to.at(""), "op2")
		if err != nil || path != ".filebridge-trash-op2" {
			t.Errorf("%s: %q, %v", name, path, err)
		}
		wantTree(t, to.root, map[string]string{".filebridge-trash/": "", ".filebridge-trash/op1/": "", ".filebridge-trash-op2/": ""})
		if name != "webdav" {
			files.Tidy(t.Context(), to.at(path))
			wantTree(t, to.root, map[string]string{".filebridge-trash/": "", ".filebridge-trash/op1/": ""})
		}
	}
}

// Somebody else could decide with a link where deleted things go.
func TestTrashIsNoLink(t *testing.T) {
	t.Parallel()
	for name, to := range map[string]*target{"local": localDisk(t), "openssh": openSSH(t, nil)} {
		folder(t, to.root, "elsewhere")
		folder(t, to.root, "docs")
		link(t, to.root, "docs/.filebridge-trash", "../elsewhere")
		path, err := New(runtime).TrashFolder(t.Context(), to.at("docs"), "op1")
		if err != nil || path != "docs/.filebridge-trash-op1" {
			t.Errorf("%s: %q, %v", name, path, err)
		}
		if got := tree(t, filepath.Join(to.root, "elsewhere")); len(got) != 0 {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// Whoever cleans up must not take away a link that somebody has put there.
func TestTidyLeavesLinksAlone(t *testing.T) {
	t.Parallel()
	everyDisk(t, func(t *testing.T, to *target) {
		folder(t, to.root, "elsewhere/op1")
		folder(t, to.root, "one/.filebridge-trash")
		folder(t, to.root, "two")
		link(t, to.root, "one/.filebridge-trash/op1", "../../elsewhere/op1")
		link(t, to.root, "two/.filebridge-trash", "../elsewhere")
		folder(t, to.root, "three/.filebridge-trash-op1")
		before := tree(t, to.root)
		files := New(runtime)
		for _, path := range []string{"one/.filebridge-trash/op1", "three/.filebridge-trash", "three", "gone/.filebridge-trash/op1"} {
			files.Tidy(t.Context(), to.at(path))
		}
		wantTree(t, to.root, before)
		files.Tidy(t.Context(), to.at("two/.filebridge-trash/op1")) // only the empty folder behind the link
		if !to.isThere("two/.filebridge-trash") || !to.isThere("elsewhere") {
			t.Errorf("%q", tree(t, to.root))
		}
	})
}

func TestTrashWithoutADot(t *testing.T) {
	t.Parallel()
	hasDot := func(r *http.Request) bool { return strings.Contains(r.URL.Path, "/.") }
	var hides atomic.Bool
	for name, to := range map[string]*target{
		"smb": smbShare(t, "veto", nil),
		"refused": webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool {
			if r.Method == "MKCOL" && hasDot(r) {
				w.WriteHeader(http.StatusForbidden)
				return true
			}
			return false
		}),
		"made, but not shown": webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool {
			if r.Method == "PROPFIND" && hasDot(r) {
				hides.Store(true)
				w.WriteHeader(http.StatusNotFound)
				return true
			}
			return false
		}),
	} {
		files := New(runtime)
		to.write("docs/a", "A")
		path, err := files.TrashFolder(t.Context(), to.at("docs"), "op1")
		if err != nil || path != "docs/filebridge-trash/op1" {
			t.Fatalf("%s: %q, %v", name, path, err)
		}
		if err := files.Move(t.Context(), newMove(to, "docs/a", path+"/a", wire.File)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		to.wantFile(t, "docs/filebridge-trash/op1/a", "A")
	}
	if !hides.Load() {
		t.Error("nobody has looked whether the server shows it")
	}
}

// Some servers say that a folder is locked while they are at another request for it. Things that are deleted together go into one folder at the same moment, and before
// each rename, rclone would ask for that folder once more. Nobody asks for it now, see rcl.InItsFolder. But two programs can make the same one.
func TestDeletedAtOnceOverWebDAV(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	atWork, asked, refused := map[string]bool{}, 0, 0
	at := webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool {
		if r.Method != "MKCOL" {
			return false
		}
		mu.Lock()
		if asked++; atWork[r.URL.Path] {
			refused++
			mu.Unlock()
			w.WriteHeader(http.StatusLocked)
			return true
		}
		atWork[r.URL.Path] = true
		mu.Unlock()
		time.Sleep(200 * time.Millisecond)
		mu.Lock()
		delete(atWork, r.URL.Path)
		mu.Unlock()
		return false
	})
	at.write("docs/a", "content")
	at.write("docs/folder/x", "content")
	files := New(runtime)
	folder, err := files.TrashFolder(t.Context(), at.at("docs"), "op1")
	if err != nil {
		t.Fatal(err)
	}
	asked = 0
	var all sync.WaitGroup
	for name, kind := range map[string]wire.EntryKind{"a": wire.File, "folder": wire.Folder} {
		all.Go(func() {
			if err := files.Move(t.Context(), newMove(at, "docs/"+name, folder+"/"+name, kind)); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		})
	}
	all.Wait()
	for name, content := range tree(t, at.root) {
		if content != "" && !strings.HasPrefix(name, folder+"/") {
			t.Errorf("%s is still at its place", name)
		}
	}
	if asked != 0 {
		t.Errorf("the server was asked %d times for a folder that is there", asked)
	}

	for range 2 { // with more of them, rclone waits for longer by itself
		all.Go(func() {
			if err := files.MakeFolder(t.Context(), at.at("docs/new")); err != nil {
				t.Errorf("one that two programs make: %v", err)
			}
		})
	}
	all.Wait()
	if refused == 0 {
		t.Error("the server has refused nothing, so this proves nothing")
	}
}

// A folder that belongs to somebody else, a full disk: then nothing may stay behind.
func TestTrashThatCannotBeMade(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	var asked, deleted atomic.Int32
	refusing := webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool {
		if r.Method == "DELETE" {
			deleted.Add(1)
		}
		if r.Method == "MKCOL" && strings.Contains(r.URL.Path, "op1") {
			asked.Add(1)
			w.WriteHeader(http.StatusForbidden)
			return true
		}
		return false
	})
	refusing.write("docs/a", "A")
	_, err := files.TrashFolder(t.Context(), refusing.at("docs"), "op1")
	wantCode(t, err, wire.CodeRemoteDenied)
	if n := asked.Load(); n != 4 {
		t.Errorf("%d names were tried", n)
	}
	// To delete these could take along what another operation has put into them meanwhile.
	wantTree(t, refusing.root, map[string]string{"docs/": "", "docs/a": "A", "docs/.filebridge-trash/": "", "docs/filebridge-trash/": ""})
	if n := deleted.Load(); n != 0 {
		t.Errorf("%d folders were deleted", n)
	}

	// Here only an empty folder can be removed.
	strict, server := sftpServer(t, testssh.Config{OnCommand: func(method, path, _ string, do func() error) error {
		if method == "Mkdir" && strings.Contains(path, "op1") {
			return errors.New("no")
		}
		return do()
	}})
	server.Mkdir("/docs")
	server.WriteFile("/docs/a", "A")
	_, err = files.TrashFolder(t.Context(), strict.at("docs"), "op1")
	wantCode(t, err, wire.CodeRemoteError)
	if got := server.Tree("/"); !maps.Equal(got, map[string]string{"docs/": "", "docs/a": "A"}) {
		t.Errorf("%q", got)
	}

	// If the server is gone, there is no reason to try another name.
	var mu sync.Mutex
	var names []string
	to, server := sftpServer(t, testssh.Config{OnCommand: func(method, path, _ string, do func() error) error {
		mu.Lock()
		defer mu.Unlock()
		if method == "Mkdir" {
			names = append(names, path)
			server.DropConnections()
			return nil
		}
		return do()
	}})
	_, err = files.TrashFolder(t.Context(), to.at(""), "op1")
	wantCode(t, err, wire.CodeRemoteUnreachable)
	if want := []string{"/.filebridge-trash"}; !slices.Equal(names, want) {
		t.Errorf("made %q, want %q", names, want)
	}
}

// The library for FTP says no more than that the answer has ended.
func TestTrashOnFTPWithoutAnswer(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"MKD", "LIST"} {
		var left atomic.Int32 // how many times it still happens
		to := ftpServer(t, ftpConfig{drops: func(asked, name string) bool {
			return asked == command && strings.Contains(name, "docs") && left.Add(-1) >= 0
		}})
		to.write("docs/a", "A")
		files := New(runtime)
		if _, err := files.Look(t.Context(), to.at("docs/a")); err != nil {
			t.Fatal(err)
		}
		left.Store(1)
		_, err := files.TrashFolder(t.Context(), to.at("docs"), "op1")
		wantCode(t, err, wire.CodeRemoteUnreachable) // so the queue waits for the server
		path, err := files.TrashFolder(t.Context(), to.at("docs"), "op1")
		if err != nil || path != "docs/filebridge-trash/op1" {
			t.Errorf("%s: %q, %v", command, path, err)
		}
		if command == "LIST" {
			left.Store(100) // a list is asked for again as long as an old connection can be the reason
			_, err := files.List(t.Context(), to.at("docs"))
			wantCode(t, err, wire.CodeRemoteUnreachable)
		}
	}
}

// Several steps of an operation want the same folder. One that fails must not remove what another one
// has just returned.
func TestTrashFolderSideBySide(t *testing.T) {
	t.Parallel()
	var files *Files
	var to *target
	var made atomic.Int32
	started, wait := make(chan bool), make(chan bool)
	to = ftpServer(t, ftpConfig{drops: func(command, name string) bool {
		if command != "MKD" || !strings.HasSuffix(name, "/op1") {
			return false
		}
		if made.Add(1) == 1 {
			started <- true
			<-wait
			return false
		}
		return true
	}})
	release := sync.OnceFunc(func() { close(wait) })
	t.Cleanup(release)
	to.write("docs/a", "A")
	files = New(runtime)
	results := make(chan error, 2)
	call := func() {
		path, err := files.TrashFolder(t.Context(), to.at("docs"), "op1")
		if err == nil {
			_, err = os.Stat(filepath.Join(to.root, path))
		}
		results <- err
	}
	go call()
	<-started
	go call()
	eventually(t, "the second call", func() bool { return files.calls(to, "docs/.filebridge-trash") == 2 })
	release()
	for range 2 {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	if n := made.Load(); n != 1 {
		t.Errorf("%d folders were made", n)
	}
	if _, err := os.Stat(filepath.Join(to.root, "docs/filebridge-trash/op1")); err != nil {
		t.Error(err)
	}
}

// calls returns how many calls have reserved a name or wait for it.
func (t *Files) calls(to *target, path string) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	if i := t.items[to.id+"\x00"+folded(path)]; i != nil {
		return i.calls
	}
	return 0
}

// Some FTP servers, such as SwiFTP, delete a folder with everything in it when somebody asks for an empty one
// to be removed. What another operation has put into it would be gone for good.
func TestEmptyTrashStaysOnFTP(t *testing.T) {
	t.Parallel()
	var to *target
	to = ftpServer(t, ftpConfig{takesAll: true, drops: func(command, name string) bool {
		if command != "MKD" || !strings.HasSuffix(name, "/op2") {
			return false
		}
		to.write("new/filebridge-trash/op3/a", "the only one")
		return true
	}})
	to.write("docs/filebridge-trash/op1/a", "the only one")
	folder(t, to.root, "new")
	files := New(runtime)
	files.Tidy(t.Context(), to.at("docs/filebridge-trash/op1"))
	to.wantFile(t, "docs/filebridge-trash/op1/a", "the only one")
	if _, err := files.TrashFolder(t.Context(), to.at("new"), "op2"); err == nil {
		t.Error("the folder was not made")
	}
	to.wantFile(t, "new/filebridge-trash/op3/a", "the only one")
}

// A server can keep quiet about what is in a folder, and then delete it with the folder.
func TestTidyKeepsWhatIsNotShown(t *testing.T) {
	t.Parallel()
	test := func(t *testing.T, to *target) {
		files := New(runtime)
		folder(t, to.root, "docs")
		trash, err := files.TrashFolder(t.Context(), to.at("docs"), "op1")
		if err != nil {
			t.Fatal(err)
		}
		link(t, to.root, trash+"/current", "v1")
		files.Tidy(t.Context(), to.at(trash))
		if got := tree(t, to.root)[trash+"/current"]; got != "-> v1" {
			t.Errorf("the link is gone: %q", got)
		}
	}
	everyDisk(t, test)
	t.Run("samba that deletes what it hides", func(t *testing.T) { test(t, smbShare(t, "clean", nil)) })
}

func TestIsInOperation(t *testing.T) {
	for path, want := range map[string]bool{
		"docs/.filebridge-trash/op1/a": true, ".filebridge-trash/op1/a": true, ".Filebridge-Trash/op1/a": true,
		"docs/filebridge-trash/op1/a": true, "docs/.filebridge-trash-op1/a": true, "filebridge-trash-op1/a": true,
		"docs/a": false, "a": false, ".filebridge-trash/a": false, ".filebridge-trash": false,
		".filebridge-trash/op1/folder/a": false, "docs/.filebridge-trashes/op1/a": false,
	} {
		if got := isInOperation(path); got != want {
			t.Errorf("%s: %t", path, got)
		}
	}
}

// Only the spelling of a name changes. Where the server ignores that, the thing itself has the new name
// already, so it goes there over another one.
func TestMoveChangesTheSpelling(t *testing.T) {
	t.Parallel()
	everyDisk(t, func(t *testing.T, to *target) {
		files := New(runtime)
		to.write("docs/report.txt", "R")
		to.write("docs/photos/x", "X")
		for from, name := range map[string]string{"report.txt": "Report.TXT", "photos": "Photos"} {
			kind := wire.File
			if from == "photos" {
				kind = wire.Folder
			}
			m := newMove(to, "docs/"+from, "docs/"+name, kind)
			if err := files.Move(t.Context(), m); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			for _, ask := range []bool{false, true} {
				m.Again, m.Ask = true, ask
				if err := files.Move(t.Context(), m); err != nil {
					t.Errorf("%s, once more: %v", name, err)
				}
			}
		}
		wantTree(t, to.root, map[string]string{"docs/": "", "docs/Report.TXT": "R", "docs/Photos/": "", "docs/Photos/x": "X"})
		wantGone := files.Move(t.Context(), newMove(to, "docs/gone", "docs/Gone", wire.File))
		if name := t.Name(); !strings.HasSuffix(name, "/ftp") {
			wantCode(t, wantGone, wire.CodePathNotFound)
		} else if wantGone == nil {
			t.Error("something that is not there has a new name")
		}
	})
}

func TestMoveToTheOtherSpellingThatIsTaken(t *testing.T) {
	t.Parallel()
	for name, to := range map[string]*target{
		"local": localDisk(t), "openssh": openSSH(t, nil), "webdav": webDAV(t, nil), "ftp": ftpServer(t, ftpConfig{}),
	} {
		to.write("a", "A")
		if _, ignoresCase := to.read("A"); ignoresCase {
			t.Skip("this disk ignores case")
		}
		to.write("A", "other")
		files := New(runtime)
		m := newMove(to, "a", "A", wire.File)
		if err := files.Move(t.Context(), m); err != queue.ErrExists {
			t.Errorf("%s: got error %v, want ErrExists", name, err)
		}
		m.Again = true
		if err := files.Move(t.Context(), m); err != queue.ErrPartly {
			t.Errorf("%s: got error %v, want ErrPartly", name, err)
		}
		wantTree(t, to.root, map[string]string{"a": "A", "A": "other"})
	}
}

// ignoringCase is a folder on a disk that does not tell a from A.
type ignoringCase struct{ webdav.Dir }

// real returns the name that a file or folder has on the disk, or name if there is none.
func (d ignoringCase) real(name string) string {
	at := "/"
	for part := range strings.SplitSeq(strings.Trim(name, "/"), "/") {
		entries, _ := os.ReadDir(filepath.Join(string(d.Dir), at))
		for _, entry := range entries {
			if strings.EqualFold(entry.Name(), part) {
				part = entry.Name()
			}
		}
		at = path.Join(at, part)
	}
	return at
}

func (d ignoringCase) OpenFile(ctx context.Context, name string, flag int, mode os.FileMode) (webdav.File, error) {
	return d.Dir.OpenFile(ctx, d.real(name), flag, mode)
}

func (d ignoringCase) Stat(ctx context.Context, name string) (os.FileInfo, error) {
	return d.Dir.Stat(ctx, d.real(name))
}

func (d ignoringCase) RemoveAll(ctx context.Context, name string) error {
	return d.Dir.RemoveAll(ctx, d.real(name))
}

func (d ignoringCase) Rename(ctx context.Context, from, to string) error {
	return d.Dir.Rename(ctx, d.real(from), to)
}

// The server takes the new spelling for something that is in the way, and deletes it: the thing itself.
func TestMoveChangesTheSpellingOnWebDAV(t *testing.T) {
	t.Parallel()
	to := webDAV(t, func(root string, w http.ResponseWriter, r *http.Request) bool {
		if r.Method == "MOVE" {
			r.Header.Set("Overwrite", "T")
		}
		(&webdav.Handler{FileSystem: ignoringCase{webdav.Dir(root)}, LockSystem: webdav.NewMemLS()}).ServeHTTP(w, r)
		return true
	})
	to.write("a.txt", "A")
	to.write("photos/x", "X")
	files := New(runtime)
	for _, m := range []queue.Move{newMove(to, "a.txt", "A.txt", wire.File), newMove(to, "photos", "Photos", wire.Folder)} {
		if err := files.Move(t.Context(), m); err != nil {
			t.Errorf("%s: %v", m.To, err)
		}
	}
	wantTree(t, to.root, map[string]string{"A.txt": "A", "Photos/": "", "Photos/x": "X"})
}

// The connection ends when the thing has its temporary name, or before it gets its new one.
func TestMoveChangesTheSpellingInTwoSteps(t *testing.T) {
	t.Parallel()
	for lost := range int32(2) {
		var renames atomic.Int32
		var to *target
		through := &cutter{lose: func() bool { return renames.Add(1) == lost+1 }}
		m := queue.Move{From: "a.txt", To: "A.txt", Kind: wire.File}
		through.isDone = func() bool {
			_, err := os.Lstat(filepath.Join(to.root, "a.txt"))
			if lost == 1 {
				_, err = os.Lstat(filepath.Join(to.root, "fb-"+m.Item+".partial"))
			}
			return errors.Is(err, os.ErrNotExist)
		}
		to = smbShare(t, "data", through)
		to.write("a.txt", "A")
		files := New(runtime)
		m = newMove(to, m.From, m.To, m.Kind)
		wantUnclear(t, files.Move(t.Context(), m))
		m.Again, m.Ask = true, true
		if err := files.Move(t.Context(), m); err != nil {
			t.Errorf("lost answer %d: %v", lost+1, err)
		}
		wantTree(t, to.root, map[string]string{"A.txt": "A"})
	}
}

// The queue knows only the old and the new name, and nobody shows the temporary one to the user.
func TestMoveNamesTheTemporaryName(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("no folder is closed for root")
	}
	through := &cutter{}
	to := smbShare(t, "data", through)
	through.lose = func() bool { return through.lost.Load() == 0 }
	through.isDone = func() bool {
		_, err := os.Lstat(filepath.Join(to.root, "pics/IMG.JPG"))
		return errors.Is(err, os.ErrNotExist)
	}
	to.write("pics/IMG.JPG", "P")
	files := New(runtime)
	m := newMove(to, "pics/IMG.JPG", "pics/img.jpg", wire.File)
	between := "fb-" + m.Item + ".partial"
	err := files.Move(t.Context(), m)
	wantUnclear(t, err)
	wantCode(t, err, wire.CodeRemoteUnreachable)
	if !strings.Contains(err.Error(), between) {
		t.Errorf("nobody knows where it is: %v", err)
	}
	// The next one fails before it can look.
	pics := filepath.Join(to.root, "pics")
	if err := os.Chmod(pics, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(pics, 0o700) })
	m.Again = true
	err = files.Move(t.Context(), m)
	wantUnclear(t, err)
	wantCode(t, err, wire.CodeRemoteDenied)
	if !strings.Contains(err.Error(), between) {
		t.Errorf("nobody knows where it is: %v", err)
	}
	if err := os.Chmod(pics, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := files.Move(t.Context(), m); err != nil {
		t.Error(err)
	}
	wantTree(t, to.root, map[string]string{"pics/": "", "pics/img.jpg": "P"})
}

// The thing has its temporary name, so nobody may say that nothing has happened.
func TestMoveFindsTheTemporaryName(t *testing.T) {
	t.Parallel()
	to, server := sftpServer(t, testssh.Config{})
	m := newMove(to, "a", "A", wire.File)
	server.WriteFile("/fb-"+m.Item+".partial", "A")
	server.WriteFile("/A", "other")
	server.WriteFile("/a", "other")
	files := New(runtime)
	wantUnclear(t, files.Move(t.Context(), m))
	server.Remove("/a")
	server.Remove("/A")
	if err := files.Move(t.Context(), m); err != nil {
		t.Error(err)
	}
	if got, _ := server.ReadFile("/A"); got != "A" {
		t.Errorf("%q", got)
	}
}

// If the second step is refused, the thing gets its old name back.
func TestMoveTakesTheTemporaryNameBack(t *testing.T) {
	t.Parallel()
	to, server := sftpServer(t, testssh.Config{OnCommand: func(method, from, name string, do func() error) error {
		if method == "Rename" && name == "/A" {
			return errors.New("no")
		}
		return do()
	}})
	server.WriteFile("/a", "A")
	files := New(runtime)
	m := newMove(to, "a", "A", wire.File)
	if err := files.Move(t.Context(), m); !errors.Is(err, queue.ErrCannotMove) {
		t.Errorf("got error %v, want ErrCannotMove", err)
	}
	// As if the engine had been stopped between the two.
	server.Remove("/a")
	server.WriteFile("/fb-"+m.Item+".partial", "A")
	m.Again = true
	if err := files.Move(t.Context(), m); !errors.Is(err, queue.ErrCannotMove) {
		t.Errorf("got error %v, want ErrCannotMove", err)
	}
	if got := server.Tree("/"); !maps.Equal(got, map[string]string{"a": "A"}) {
		t.Errorf("%q", got)
	}
}

// While the empty folders of one operation are removed, the next one makes its own. It gets the usual name, and the
// folder is there afterwards.
func TestTrashFolderWhileAnotherIsTidied(t *testing.T) {
	t.Parallel()
	everyDisk(t, func(t *testing.T, to *target) {
		files := New(runtime)
		folder(t, to.root, "docs")
		operation := func(i int) string { return fmt.Sprintf("2026-12-24_100000_op%d", i) }
		last, err := files.TrashFolder(t.Context(), to.at("docs"), operation(0))
		if err != nil {
			t.Fatal(err)
		}
		const trash = "docs/.filebridge-trash"
		leave, err := files.reserve(t.Context(), to.id, trash) // as TrashFolder does it
		if err != nil {
			t.Fatal(err)
		}
		var waits sync.WaitGroup
		waits.Go(func() { files.Tidy(t.Context(), to.at(last)) })
		eventually(t, "the one that tidies", func() bool { return files.calls(to, trash) == 2 })
		if _, err := os.Lstat(filepath.Join(to.root, last)); err != nil {
			t.Errorf("it was removed while another folder was being made: %v", err)
		}
		leave()
		waits.Wait()

		for i := range 100 {
			var tidied sync.WaitGroup
			tidied.Go(func() { files.Tidy(t.Context(), to.at(last)) })
			next, err := files.TrashFolder(t.Context(), to.at("docs"), operation(i+1))
			tidied.Wait()
			if want := path.Dir(last) + "/" + operation(i+1); err != nil || next != want {
				t.Fatalf("round %d: got %q, %v", i, next, err)
			}
			if info, err := os.Lstat(filepath.Join(to.root, next)); err != nil || !info.IsDir() {
				t.Fatalf("round %d: the folder has gone: %v", i, err)
			}
			last = next
		}
	})
}
