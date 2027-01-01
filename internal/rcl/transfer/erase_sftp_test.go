package transfer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	system "runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/pkg/sftp"
	"github.com/rclone/rclone/fs/config/obscure"
)

// needsLinks skips a test where the server of testssh cannot serve files from the disk.
func needsLinks(t *testing.T) {
	t.Helper()
	if system.GOOS == "windows" {
		t.Skip("the server of this test needs the links of a disk of Unix")
	}
}

// needsDiskOfUnix skips a test of this computer that needs a disk of Unix, and one of which the server has the disk of this computer, but would
// have that of a Unix elsewhere. On Windows, no name can have a > or a ", a mode closes nothing, a link to a folder is deleted as a folder is,
// and nobody can rename what somebody has open.
func needsDiskOfUnix(t *testing.T) {
	t.Helper()
	if system.GOOS == "windows" {
		t.Skip("this test needs the names, the modes and the links of a disk of Unix")
	}
}

// wantReason fails unless a thing has ended with a code and with a part of a text.
func (n *news) wantReason(t testing.TB, name string, code wire.Code, part string) {
	t.Helper()
	n.wantStays(t, name, code)
	if text := fmt.Sprint(n.ended[name]); !strings.Contains(text, part) {
		t.Errorf("%q: the reason is %s, and not %q", name, text, part)
	}
}

// inMoved is the path of something in a folder that was moved to work.
var inMoved = regexp.MustCompile(`\.partial/fb-[^/]+-[0-9]+/`)

// In a folder that several accounts share, another one may change the names in the trash. He puts something else
// in the place of the folder in which the engine deletes, at the worst moments. Nothing there may be touched.
func TestEraseWhileWorkIsExchanged(t *testing.T) {
	t.Parallel()
	needsLinks(t)
	atFile := func(method, path string) bool { return method == "Remove" && inMoved.MatchString(path) }
	atEnd := func(method, path string) bool { return method == "Rmdir" && strings.HasSuffix(path, ".partial") }
	aLink := func(_ *target, work string) error { return os.Symlink("../../../precious", work) }
	aFolder := func(to *target, work string) error { return os.Rename(filepath.Join(to.root, "precious"), work) }
	nothing := func(*target, string) error { return nil }
	for name, test := range map[string]struct {
		isNow func(method, path string) bool
		put   func(to *target, work string) error
		rest  bool // of an earlier call
	}{
		"a link, at the first file":  {atFile, aLink, false},
		"a link, at the last folder": {atEnd, aLink, false},
		"a link, with a rest":        {atFile, aLink, true},
		"a link, after a rest":       {atEnd, aLink, true},
		"a folder":                   {atFile, aFolder, false},
		"nothing":                    {atFile, nothing, false},
	} {
		var to *target
		var once sync.Once
		to, _ = sftpOn(t, testssh.Config{Links: testssh.Honest, OnCommand: func(method, path, _ string, do func() error) error {
			if test.isNow(method, path) {
				once.Do(func() {
					work := path[:strings.Index(path, ".partial")] + ".partial"
					if err := errors.Join(os.Rename(work, work+"-aside"), test.put(to, work)); err != nil {
						t.Error(err)
					}
				})
			}
			return do()
		}})
		precious := map[string]string{"fb-x-1/": "", "fb-x-1/c": "precious"}
		if name != "a folder" { // which he has made for this, with names like those of the engine
			maps.Copy(precious, map[string]string{"a": "precious", "sub/": "", "sub/b": "precious"})
		}
		for path, content := range precious {
			if content != "" {
				to.write("precious/"+path, content)
			}
		}
		if test.rest {
			to.write(inTrash+"/fb-e1.partial/fb-old-1/a", "A")
			to.write(inTrash+"/fb-e1.partial/fb-old-1/sub/b", "B")
			folder(t, to.root, inTrash+"/fb-e1.partial/fb-old-2")
		} else {
			to.write(inTrash+"/thing/a", "A")
			to.write(inTrash+"/thing/sub/b", "B")
		}
		e := queue.Erase{Folder: to.at(inTrash), Operation: operation, Things: []queue.Erased{{ID: "e1", Name: "thing", Kind: wire.Folder}}}
		n, err := to.erase(t, e)
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		n.wantStays(t, "thing", wire.CodeChanged)
		once.Do(func() { t.Errorf("%s: nothing was exchanged", name) })
		at := filepath.Join(to.root, "precious")
		if name == "a folder" {
			at = filepath.Join(to.root, inTrash, "fb-e1.partial")
		}
		wantTree(t, at, precious)
		if t.Failed() {
			t.Fatalf("%s: %v", name, n.ended)
		}
	}
}

// What an earlier call has left is in a folder that belongs to another account. He could exchange everything in it for
// links while it is being emptied.
func TestEraseInAFolderOfSomebodyElse(t *testing.T) {
	t.Parallel()
	needsLinks(t)
	for _, isRefused := range []bool{false, true} { // also if the engine may change the permissions, as root may
		to, _ := sftpOn(t, testssh.Config{Links: testssh.Honest, Owner: func(path string) uint32 {
			if strings.HasSuffix(path, ".partial") {
				return 4711
			}
			return 1000
		}, OnCommand: func(method, _, _ string, do func() error) error {
			if isRefused && method == "Setstat" {
				return syscall.EPERM
			}
			return do()
		}})
		to.write(inTrash+"/fb-e1.partial/fb-old-1/a", "A")
		before := tree(t, to.root)
		n, err := to.erase(t, queue.Erase{Folder: to.at(inTrash), Operation: operation, Things: []queue.Erased{{ID: "e1", Name: "thing", Kind: wire.Folder}}})
		if err != nil {
			t.Error(err)
		}
		n.wantReason(t, "thing", wire.CodeRemoteDenied, "belongs to somebody else")
		wantTree(t, to.root, before)
	}
}

// Before the engine makes the folder in which it deletes, nobody else may open the one around it any more. He could
// see all names in it from then on.
func TestEraseClosesTheTrash(t *testing.T) {
	t.Parallel()
	needsLinks(t)
	var to *target
	var mu sync.Mutex
	var made []os.FileMode
	to, _ = sftpOn(t, testssh.Config{Links: testssh.Honest, OnCommand: func(method, _, _ string, do func() error) error {
		mu.Lock()
		defer mu.Unlock()
		if method == "Mkdir" && len(made) == 0 {
			info, err := os.Stat(filepath.Join(to.root, inTrash))
			if err != nil {
				t.Error(err)
			}
			made = append(made, info.Mode().Perm())
		}
		return do()
	}})
	to.write(inTrash+"/thing/a", "A")
	to.write(inTrash+"/file", "F")
	at := filepath.Join(to.root, inTrash)
	if err := os.Chmod(at, 0o775); err != nil {
		t.Fatal(err)
	}
	n, err := to.erase(t, to.things(t, "file")) // which needs no such folder
	n.wantGone(t, err, "file")
	if info, err := os.Stat(at); err != nil || info.Mode().Perm() != 0o775 {
		t.Errorf("the trash has got other rights for nothing: %v, %v", info.Mode(), err)
	}
	n, err = to.erase(t, to.things(t, "thing"))
	n.wantGone(t, err, "thing")
	if len(made) != 1 || made[0] != 0o700 {
		t.Errorf("the trash has the rights %v when a folder is made in it", made)
	}
}

// Another account may exchange the folder of the operation for one of his own, in the moment in which the thing is
// moved. He sees the new name then, and could put a link there before anybody looks into it.
func TestEraseInATrashOfSomebodyElse(t *testing.T) {
	t.Parallel()
	needsLinks(t)
	for _, isRest := range []bool{false, true} { // of an earlier call
		var to *target
		var once sync.Once
		exchange := func() {
			at := filepath.Join(to.root, inTrash)
			if err := errors.Join(os.Rename(at, at+"-away"), os.Rename(filepath.Join(to.root, "his"), at)); err != nil {
				t.Error(err)
			}
		}
		to, _ = sftpOn(t, testssh.Config{Links: testssh.Honest, Owner: func(path string) uint32 {
			if _, err := os.Lstat(filepath.Join(to.root, inTrash, "is his")); err == nil && strings.HasSuffix(path, operation) {
				return 4711
			}
			return 1000
		}, OnCommand: func(method, path, _ string, do func() error) error {
			if method == "Rename" && (strings.HasSuffix(path, "/thing") || strings.HasSuffix(path, "/fb-old-1")) {
				once.Do(exchange)
			}
			return do()
		}})
		e := queue.Erase{Folder: to.at(inTrash), Operation: operation, Things: []queue.Erased{{ID: "e1", Name: "thing", Kind: wire.Folder}}}
		to.write("his/is his", "")
		to.write("his/thing/x", "precious")
		to.write("his/fb-e1.partial/fb-old-1/x", "precious")
		to.write(inTrash+"/thing/a", "A")
		if isRest {
			to.write(inTrash+"/fb-e1.partial/fb-old-1/a", "A")
		}
		n, err := to.erase(t, e)
		if err == nil || len(n.ended) != 0 || !strings.Contains(err.Error(), "another folder in the place") {
			t.Errorf("rest %t: %v, %v", isRest, err, n.ended)
		}
		once.Do(func() { t.Error("nothing was exchanged") })
		left := 0
		for _, content := range tree(t, filepath.Join(to.root, inTrash)) {
			if content == "precious" {
				left++
			}
		}
		if left != 2 {
			t.Errorf("rest %t: %d of 2 files are left", isRest, left)
		}
	}
}

// One thing closes the folder of the operation while the answer to a look of another one at it is still on its way. That
// has the old rights, and is no sign of another folder. One that somebody really puts there at this moment, with just
// these rights, is noticed all the same.
func TestEraseLooksWhileTheTrashIsClosed(t *testing.T) {
	t.Parallel()
	needsLinks(t)
	for _, test := range []struct{ isExchanged, isFile bool }{{false, false}, {true, false}, {false, true}, {true, true}} {
		isExchanged := test.isExchanged
		const lstat, mkdir, open = 7, 14, 0o755 // SSH_FXP_LSTAT, SSH_FXP_MKDIR
		var to *target
		var at string
		var mu sync.Mutex
		var hasBegun, isDone bool
		var late, held []byte // the id of the look whose answer is late, and that answer
		var one, waits []byte // the same for the first look at the folder, which waits until the look for the file is on its way
		to = trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
			mu.Lock()
			defer mu.Unlock()
			switch at := string(packet); {
			case packet[4] != lstat:
			case test.isFile && strings.HasSuffix(at, inTrash+"/one"):
				if one == nil {
					one = packet[5:9]
				}
			case strings.HasSuffix(at, inTrash+"/one"), strings.HasSuffix(at, inTrash+"/two"):
				hasBegun = true
			case hasBegun && late == nil && strings.HasSuffix(at, "/"+inTrash): // for one of the two, before it deletes anything
				late = packet[5:9]
			}
			return testssh.Fate{}
		}, OnAnswer: func(request byte, packet []byte) []byte {
			mu.Lock()
			defer mu.Unlock()
			rights := func() os.FileMode {
				info, err := os.Stat(at)
				if err != nil {
					t.Error(err)
					return 0
				}
				return info.Mode().Perm()
			}
			switch {
			case request == lstat && held == nil && late != nil && bytes.Equal(packet[5:9], late):
				if held = packet; rights() != open {
					t.Error("the trash was closed before the look")
				}
				return waits
			case request == lstat && held == nil && one != nil && bytes.Equal(packet[5:9], one):
				waits = packet
				return nil
			case request == mkdir && held != nil && !isDone: // the other thing makes its folder, so it has closed the trash
				if isDone = true; rights() != 0o700 {
					t.Error("the trash is still open")
				}
				if isExchanged {
					if err := errors.Join(os.Rename(at, at+"-away"), os.Rename(filepath.Join(to.root, "his"), at)); err != nil {
						t.Error(err)
					}
				}
				return append(packet, held...)
			}
			return packet
		}})
		at = filepath.Join(to.root, inTrash)
		mine, others := []string{"one/a", "two/a"}, []string{"one/x", "two/x"}
		if test.isFile {
			mine, others = []string{"one/a", "two"}, []string{"one/x", "two"}
		}
		for i := range mine {
			to.write(inTrash+"/"+mine[i], "A")
			to.write("his/"+others[i], "precious")
		}
		for _, path := range []string{at, filepath.Join(to.root, "his")} {
			if err := os.Chmod(path, open); err != nil {
				t.Fatal(err)
			}
		}
		n, err := to.erase(t, to.things(t, "one", "two"))
		mu.Lock()
		if !isDone {
			t.Error("no answer was late")
		}
		mu.Unlock()
		if !isExchanged {
			n.wantGone(t, err, "one", "two")
			continue
		}
		if err == nil || len(n.ended) != 0 || !strings.Contains(err.Error(), "another folder in the place") {
			t.Errorf("exchanged: %v, %v", err, n.ended)
		}
		for _, name := range others {
			to.wantFile(t, inTrash+"/"+name, "precious")
		}
	}
}

// The connection is lost at each change on the server. If the call says that it has not touched the thing, then after
// the question that follows every such call, nothing is there but the thing as it was: no tool of the engine either.
func TestAskPutsTheToolsOfAnEraseAway(t *testing.T) {
	t.Parallel()
	untouched := 0
	for at := int32(1); ; at++ {
		var changes atomic.Int32
		var server *testssh.Server
		var to *target
		to, server = sftpOn(t, testssh.Config{Links: testssh.Honest, OnCommand: func(_, _, _ string, do func() error) error {
			err := do()
			if changes.Add(1) == at {
				server.DropConnections()
			}
			return err
		}})
		to.write(inTrash+"/thing/a", "A")
		to.write(inTrash+"/thing/sub/b", "B")
		root := filepath.Join(to.root, inTrash)
		e, before, files := to.things(t, "thing"), tree(t, root), New(runtime)
		checkOwn(t, to.root)
		n := &news{}
		err := files.Erase(t.Context(), e, n.erasing(t))
		if changes.Load() < at { // it was never cut
			n.wantGone(t, err, "thing")
			break
		}
		changes.Store(at)
		e.Ask = true
		var askErr error
		for range 5 { // it can still get a connection that was lost
			if askErr = files.Erase(t.Context(), e, (&news{}).erasing(t)); wire.CodeOf(askErr) != wire.CodeRemoteUnreachable {
				break
			}
		}
		if askErr != nil {
			t.Fatalf("change %d: %v", at, askErr)
		}
		if err != nil && n.ended["thing"] == err {
			untouched++
			wantTree(t, root, before)
		}
	}
	if untouched < 3 {
		t.Errorf("the thing was untouched only %d times, so the test tests something else", untouched)
	}
}

// Many things are under way when the call is cancelled. It says only of the others that nothing has happened to them.
func TestEraseSaysNothingOfWhatHasBegun(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var moves atomic.Int32
	to, _ := sftpOn(t, testssh.Config{Links: testssh.Honest, OnCommand: func(method, _, _ string, do func() error) error {
		if method == "Rename" && moves.Add(1) == 5 { // some folders are in work now
			cancel()
		}
		return do()
	}})
	var names []string
	for i := range 40 {
		names = append(names, fmt.Sprint(i))
		to.write(fmt.Sprintf("%s/%d/sub/a", inTrash, i), "x")
	}
	e, n, files := to.things(t, names...), &news{}, New(runtime)
	before := tree(t, filepath.Join(to.root, inTrash, "0"))
	checkOwn(t, to.root)
	if err := files.Erase(ctx, e, n.erasing(t)); err == nil {
		t.Fatal("the call has not noticed that it was cancelled")
	}
	e.Ask = true // waits for the end of the last request
	if err := files.Erase(t.Context(), e, (&news{}).erasing(t)); err != nil {
		t.Fatal(err)
	}
	untouched, begun := 0, 0
	for _, name := range names {
		if err, hasEnded := n.ended[name]; !hasEnded {
			begun++
		} else if err != nil {
			untouched++
			wantTree(t, filepath.Join(to.root, inTrash, name), before)
		}
	}
	if untouched == 0 || begun == 0 {
		t.Errorf("%d are untouched, and %d have begun, so the test tests something else", untouched, begun)
	}
}

// Nothing shows a link on this server. That something is one turns out when the request for files deletes it.
func TestEraseTellsOfALinkThatNothingShows(t *testing.T) {
	t.Parallel()
	const trash = ".filebridge-trash/2026-12-24_100000_a"
	to, _ := sftpOn(t, testssh.Config{Links: testssh.NoReadlink})
	to.write("docs/films/"+trash+"/x", "X")
	folder(t, to.root, inTrash)
	link(t, to.root, inTrash+"/shortcut", "../../films")
	e := to.things(t, "shortcut")
	e.Things[0].Holds = []string{trash}
	n, err := to.erase(t, e)
	n.wantGone(t, err, "shortcut")
	if len(n.links) != 1 || n.links["shortcut:"] != 1 {
		t.Errorf("links: %v", n.links)
	}
	to.wantFile(t, "docs/films/"+trash+"/x", "X")
}

// The same if the link leads nowhere just now, because the disk with the folder is not mounted. What is in the trash
// there would go off the list otherwise.
func TestEraseTellsOfADeadLinkThatNothingShows(t *testing.T) {
	t.Parallel()
	needsLinks(t)
	to, _ := sftpOn(t, testssh.Config{Links: testssh.NoReadlink})
	folder(t, to.root, inTrash)
	link(t, to.root, inTrash+"/shortcut", "../../not mounted")
	n, err := to.erase(t, queue.Erase{Folder: to.at(inTrash), Operation: operation, Things: []queue.Erased{
		{ID: "e1", Name: "shortcut", Kind: wire.Folder, Holds: []string{".filebridge-trash/2026-12-24_100000_a"}},
	}})
	n.wantGone(t, err, "shortcut")
	if len(n.links) != 1 || n.links["shortcut:"] != 1 {
		t.Errorf("links: %v", n.links)
	}
	// An earlier call has deleted a folder. The server cannot say that it was none, but nobody may call it a link.
	n, err = to.erase(t, queue.Erase{Folder: to.at(inTrash), Operation: operation, Things: []queue.Erased{
		{ID: "e2", Name: "folder", Kind: wire.Folder, Holds: []string{".filebridge-trash/2026-12-24_100000_a"}},
	}})
	n.wantGone(t, err, "folder")
	if len(n.links) != 0 {
		t.Errorf("a folder that was gone is called a link: %v", n.links)
	}
}

// On a full disk a part of the thing goes first, before there is a folder to delete it in. If the call is interrupted
// there, it must not say that it has not touched the thing.
func TestEraseSaysNothingOfWhatMakesRoom(t *testing.T) {
	t.Parallel()
	needsLinks(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	to, _ := sftpOn(t, testssh.Config{Links: testssh.Honest, OnCommand: func(method, path, _ string, do func() error) error {
		if method == "Mkdir" {
			return sftp.ErrSSHFxFailure
		}
		err := do()
		if method == "Remove" && err == nil {
			cancel()
		}
		return err
	}})
	to.write(inTrash+"/thing/a", "A")
	to.write(inTrash+"/thing/b", "B")
	e, n, files := to.things(t, "thing"), &news{}, New(runtime)
	checkOwn(t, to.root)
	if err := files.Erase(ctx, e, n.erasing(t)); err == nil {
		t.Fatal("the call has not noticed that it was cancelled")
	}
	e.Ask = true // waits for the end of the last request
	if err := files.Erase(t.Context(), e, (&news{}).erasing(t)); err != nil {
		t.Fatal(err)
	}
	if left := len(tree(t, filepath.Join(to.root, inTrash))); left != 2 {
		t.Fatalf("%d things are left, so the test tests something else", left)
	}
	if err, hasEnded := n.ended["thing"]; hasEnded {
		t.Errorf("a part of the thing is gone, and it has ended with: %v", err)
	}
}

// A question only tells what is gone. Something can get the name between its two looks.
func TestAskSaysNothingOfWhatIsThere(t *testing.T) {
	t.Parallel()
	needsLinks(t)
	var to *target
	var looks atomic.Int32
	to, _ = sftpOn(t, testssh.Config{Links: testssh.Honest, OnStat: func(path string) {
		if strings.HasSuffix(path, "/thing") && looks.Add(1) == 2 {
			to.write(inTrash+"/thing", "new")
		}
	}})
	folder(t, to.root, inTrash)
	n, err := to.erase(t, queue.Erase{Folder: to.at(inTrash), Operation: operation, Ask: true, Things: []queue.Erased{{ID: "e1", Name: "thing"}}})
	if err != nil || len(n.ended) != 0 || !to.isThere(inTrash+"/thing") {
		t.Errorf("%v, %v", err, n.ended)
	}
}

// On some servers nobody can find out whether a folder is a link: they describe what it leads to, and refuse to
// remove it as a file. rclone is one, with "serve sftp --copy-links". There, folders stay.
func TestEraseOnlyWhereLinksAreShown(t *testing.T) {
	t.Parallel()
	needsLinks(t)
	unsupported := func(string, func() error) error { return sftp.ErrSSHFxOpUnsupported }
	for name, test := range map[string]struct {
		habit   testssh.Links
		noLink  error                                     // the answer of READLINK for a folder
		symlink func(first string, do func() error) error // the answer to SYMLINK
		refuses bool                                      // to remove a link to a folder with REMOVE
		isGone  bool                                      // whether a folder can be deleted
	}{
		"like rclone":        {testssh.NoReadlink, nil, unsupported, true, false},
		"makes links":        {testssh.NoReadlink, nil, func(_ string, do func() error) error { return do() }, false, false},
		"always bad message": {testssh.NoReadlink, sftp.ErrSSHFxBadMessage, unsupported, false, false},
		"says nothing":       {testssh.Honest, sftp.ErrSSHFxFailure, unsupported, false, false},
		"OpenSSH with FAT":   {testssh.Honest, nil, func(string, func() error) error { return syscall.EPERM }, false, true},
		"like SFTPGo":        {testssh.Honest, errors.New("failure: readlinkat invalid argument"), unsupported, false, true},
		"the other way round": {testssh.Honest, sftp.ErrSSHFxFailure, func(first string, _ func() error) error {
			return os.Symlink(".", first) // as in the text of the protocol, and like asyncssh
		}, false, true},
	} {
		to, _ := sftpOn(t, testssh.Config{Links: test.habit, NoLink: test.noLink, OnDisk: func(string) uint64 { return 7 }, OnCommand: func(method, path, _ string, do func() error) error {
			if method == "Symlink" {
				return test.symlink(path, do)
			}
			if info, err := os.Lstat(path); test.refuses && err == nil && info.Mode()&os.ModeSymlink != 0 && (method == "Remove" || method == "Rmdir") {
				if info, err := os.Stat(path); err == nil && info.IsDir() {
					return sftp.ErrSSHFxFailure
				}
			}
			return do()
		}})
		check := precious(t, to, inTrash+"/thing/sub")
		to.write(inTrash+"/thing/x", "X")
		to.write(inTrash+"/plain/sub/x", "X")
		to.write(inTrash+"/file", "F")
		link(t, to.root, inTrash+"/shortcut", to.root+"/docs/films")
		before := tree(t, filepath.Join(to.root, inTrash))
		for range 2 {
			n, err := to.erase(t, to.things(t, "thing", "plain", "shortcut", "file"))
			check()
			if test.isGone {
				n.wantGone(t, err, "thing", "plain", "shortcut", "file")
				wantTree(t, filepath.Join(to.root, inTrash), map[string]string{})
				continue
			}
			if err != nil {
				t.Error(err)
			}
			for _, thing := range []string{"thing", "plain"} {
				n.wantReason(t, thing, wire.CodeCannotErase, "is a link to another one")
				if n.parts[thing] {
					t.Errorf("a part of %s is gone", thing)
				}
			}
			if test.refuses {
				n.wantStays(t, "shortcut", wire.CodeCannotErase)
			} else {
				delete(before, "shortcut")
			}
			delete(before, "file")
			wantTree(t, filepath.Join(to.root, inTrash), before)
		}
		if t.Failed() {
			t.Fatal(name)
		}
	}
}

// A link that leads nowhere looks like nothing on some servers. The thing must not be called gone as long as it
// is there.
func TestEraseLinksThatLeadNowhere(t *testing.T) {
	t.Parallel()
	needsLinks(t)
	for name, habit := range map[string]testssh.Links{
		"honest": testssh.Honest, "like ProFTPD": testssh.LikeProFTPD, "lists targets": testssh.ListsTargets,
		"no LSTAT": testssh.NoLstat, "no READLINK": testssh.NoReadlink,
	} {
		var isClosed atomic.Bool
		to, _ := sftpOn(t, testssh.Config{Links: habit, OnCommand: func(method, _, _ string, do func() error) error {
			if isClosed.Load() {
				return syscall.EACCES
			}
			return do()
		}})
		folder(t, to.root, inTrash)
		link(t, to.root, inTrash+"/dead", "nowhere")
		e := to.things(t, "dead")
		isClosed.Store(true)
		for _, e.Ask = range []bool{true, false} {
			n, err := to.erase(t, e)
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			if e.Ask && len(n.ended) != 0 {
				t.Errorf("%s: what is there has ended with %v", name, n.ended)
			}
			for thing, err := range n.ended {
				if err == nil {
					t.Errorf("%s: %q is called gone, and it is there", name, thing)
				}
			}
		}
		isClosed.Store(false)
		n, err := to.erase(t, e)
		n.wantGone(t, err, "dead")
		wantTree(t, filepath.Join(to.root, inTrash), map[string]string{})
	}
}

// RMDIR of some servers deletes a folder with everything in it. That could be a mounted disk, which only the move
// would have found.
func TestEraseWhereRmdirDeletesEverything(t *testing.T) {
	t.Parallel()
	needsLinks(t)
	var to *target
	to, _ = sftpOn(t, testssh.Config{Links: testssh.Honest, OnCommand: func(method, path, _ string, do func() error) error {
		if method == "Rmdir" && strings.HasPrefix(path, to.root+"/") {
			return os.RemoveAll(path)
		}
		return do()
	}})
	checkOwn(t, to.root)
	to.write(inTrash+"/thing/a", "A")
	to.write(inTrash+"/thing/sub/b", "B")
	to.write(inTrash+"/file", "F")
	n, err := to.erase(t, to.things(t, "thing", "file"))
	if err != nil {
		t.Error(err)
	}
	n.wantReason(t, "thing", wire.CodeCannotErase, "together with everything in it")
	wantTree(t, filepath.Join(to.root, inTrash), map[string]string{"thing/": "", "thing/a": "A", "thing/sub/": "", "thing/sub/b": "B"})
}

// The walk must end if the server shows a name again and again that it says to be gone.
func TestEraseThatGetsNowhere(t *testing.T) {
	t.Parallel()
	needsLinks(t)
	for name, test := range map[string]struct {
		path    string
		garbles bool
		rest    bool
	}{
		"a file with a garbled name":   {"thing/sub/caf\xe9", true, false},
		"a folder with a garbled name": {"thing/caf\xe9/x", true, false},
		"a file that stays":            {"thing/locked", false, false},
		"a file of an earlier call":    {"fb-e7468696e67.partial/fb-old-1", false, true},
	} {
		if test.garbles && system.GOOS == "darwin" {
			continue // its disks do not take such a name
		}
		var requests atomic.Int32
		to, _ := sftpOn(t, testssh.Config{Links: testssh.Honest, Garbles: test.garbles, OnCommand: func(method, path, _ string, do func() error) error {
			requests.Add(1)
			if info, err := os.Lstat(path); method == "Remove" && !test.garbles && err == nil && info.Mode().IsRegular() {
				return nil // only words
			}
			return do()
		}})
		to.write(inTrash+"/"+test.path, "x")
		e := to.things(t, "thing")
		e.Things[0].Kind = wire.Folder
		n := &news{}
		checkOwn(t, to.root)
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		err := New(runtime).Erase(ctx, e, n.erasing(t))
		cancel()
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		n.wantReason(t, "thing", wire.CodeInUse, "still shows")
		if requests.Load() > 60 || n.gone > 10 {
			t.Errorf("%s: %d requests, and %d things are said to be gone", name, requests.Load(), n.gone)
		}
	}
}

// Where the server does not let anybody change permissions, a folder can be deleted if nobody else may write
// into a new one. Otherwise the reason is the true one, and nothing new is left in the trash. In which words the server
// refuses it is all the same.
func TestEraseWithoutPermissions(t *testing.T) {
	t.Parallel()
	needsLinks(t)
	for _, refusal := range []error{syscall.EPERM, sftp.ErrSSHFxOpUnsupported, sftp.ErrSSHFxFailure} {
		for _, test := range []struct {
			mode   os.FileMode // of new folders
			others string      // a folder on the way in which others may write
		}{{0o755, ""}, {0o775, ""}, {0o777, ""}, {0o755, inTrash}, {0o755, "docs/.filebridge-trash"}, {0o755, "docs"}} {
			t.Run(fmt.Sprintf("%v, %v, %s", refusal, test.mode, test.others), func(t *testing.T) {
				t.Parallel()
				eraseWithoutPermissions(t, refusal, test.mode, test.others)
			})
		}
	}
}

func eraseWithoutPermissions(t *testing.T, refusal error, newMode os.FileMode, others string) {
	to, _ := sftpOn(t, testssh.Config{Links: testssh.Honest, OnCommand: func(method, path, _ string, do func() error) error {
		switch method {
		case "Setstat":
			return refusal
		case "Mkdir":
			return errors.Join(do(), os.Chmod(path, newMode))
		}
		return do()
	}})
	to.write(inTrash+"/thing/sub/a", "A")
	modes := map[string]os.FileMode{inTrash: 0o755}
	if others != "" {
		modes[others] = 0o770
	}
	for path, mode := range modes {
		if err := os.Chmod(filepath.Join(to.root, path), mode); err != nil {
			t.Fatal(err)
		}
	}
	n, err := to.erase(t, to.things(t, "thing"))
	if newMode == 0o755 && others == "" {
		n.wantGone(t, err, "thing")
		wantTree(t, filepath.Join(to.root, inTrash), map[string]string{})
		// The rest of an earlier call goes as well.
		to.write(inTrash+"/fb-e1.partial/fb-old-1/a", "A")
		n, err = to.erase(t, queue.Erase{Folder: to.at(inTrash), Operation: operation, Things: []queue.Erased{{ID: "e1", Name: "thing", Kind: wire.Folder}}})
		n.wantGone(t, err, "thing")
		wantTree(t, filepath.Join(to.root, inTrash), map[string]string{})
		return
	}
	if err != nil {
		t.Error(err)
	}
	n.wantReason(t, "thing", wire.CodeRemoteDenied, "other accounts may change")
	wantTree(t, filepath.Join(to.root, inTrash), map[string]string{"thing/": "", "thing/sub/": "", "thing/sub/a": "A"})
}

// A call has ended while the thing itself had the name of work, see makeRoom.
func TestEraseAfterMakingRoom(t *testing.T) {
	t.Parallel()
	needsLinks(t)
	to, _ := sftpOn(t, testssh.Config{Links: testssh.Honest})
	e := queue.Erase{Folder: to.at(inTrash), Operation: operation, Things: []queue.Erased{{ID: "e1", Name: "thing", Kind: wire.Folder}}}
	to.write(inTrash+"/fb-e1.partial/a", "A")
	to.write(inTrash+"/fb-e1.partial/sub/b", "B")
	to.write(inTrash+"/fb-e1.partial/fb-old-1/c", "C")
	to.write(inTrash+"/thing/new", "precious")
	before := tree(t, to.root)
	n, err := to.erase(t, e) // which one of them is the thing?
	if err != nil {
		t.Error(err)
	}
	n.wantReason(t, "thing", wire.CodeChanged, "which the engine needs")
	wantTree(t, to.root, before)
	if err := os.Rename(filepath.Join(to.root, inTrash, "thing"), filepath.Join(to.root, "elsewhere")); err != nil {
		t.Fatal(err)
	}
	n, err = to.erase(t, e)
	n.wantGone(t, err, "thing")
	wantTree(t, filepath.Join(to.root, inTrash), map[string]string{})
}

// The server does not let a folder be moved. Its own reason counts, and "failure" alone is what most say if a disk
// is mounted there.
func TestEraseWhatCannotBeMoved(t *testing.T) {
	t.Parallel()
	needsLinks(t)
	for _, test := range []struct {
		err  error
		code wire.Code
		part string
	}{
		{errors.New("quota of user exceeded"), wire.CodeRemoteError, "quota of user exceeded"},
		{sftp.ErrSSHFxFailure, wire.CodeInUse, "another disk may be mounted there"},
		{syscall.EBUSY, wire.CodeInUse, "another disk may be mounted there"},
		{syscall.EACCES, wire.CodeRemoteDenied, "permission denied"},
	} {
		to, _ := sftpOn(t, testssh.Config{Links: testssh.Honest, OnCommand: func(method, _, _ string, do func() error) error {
			if method == "Rename" {
				return test.err
			}
			return do()
		}})
		to.write(inTrash+"/thing/a", "A")
		at := filepath.Join(to.root, inTrash, "thing")
		if err := os.Chmod(at, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { open(to.root) })
		n, err := to.erase(t, to.things(t, "thing"))
		if err != nil {
			t.Error(err)
		}
		n.wantReason(t, "thing", test.code, test.part)
		wantTree(t, filepath.Join(to.root, inTrash), map[string]string{"thing/": "", "thing/a": "A"})
		if info, err := os.Stat(at); err != nil || info.Mode().Perm() != 0o555 {
			t.Errorf("%v: the folder has other rights now: %v, %v", test.err, info.Mode(), err)
		}
	}
}

// Somebody exchanges a folder for a link in the moment in which the engine gives itself the right to move it. So
// what the link leads to has got the new permissions, and somebody has to say so.
func TestEraseWhenTheRightsGoElsewhere(t *testing.T) {
	t.Parallel()
	needsLinks(t)
	var once sync.Once
	to, _ := sftpOn(t, testssh.Config{Links: testssh.Honest, OnCommand: func(method, path, _ string, do func() error) error {
		if method == "Setstat" && strings.HasSuffix(path, "/thing") {
			once.Do(func() {
				if err := errors.Join(os.Rename(path, path+"-aside"), os.Symlink("../../../public", path)); err != nil {
					t.Error(err)
				}
			})
		}
		return do()
	}})
	to.write("public/index", "precious")
	to.write(inTrash+"/thing/a", "A")
	for path, mode := range map[string]os.FileMode{"public": 0o755, inTrash + "/thing": 0o555} {
		if err := os.Chmod(filepath.Join(to.root, path), mode); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { open(to.root) })
	e := to.things(t, "thing")
	n, err := to.erase(t, e)
	if err != nil {
		t.Error(err)
	}
	n.wantReason(t, "thing", wire.CodeChanged, "can have other permissions now")
	n, err = to.erase(t, e)
	n.wantGone(t, err, "thing")
	to.wantFile(t, "public/index", "precious")
}

// Something else has got the place of the thing since the look.
func TestEraseWhenAFileBecomesAFolder(t *testing.T) {
	t.Parallel()
	needsLinks(t)
	var to *target
	var once sync.Once
	to, _ = sftpOn(t, testssh.Config{Links: testssh.Honest, OnCommand: func(method, path, _ string, do func() error) error {
		if method == "Remove" {
			once.Do(func() {
				if err := os.Remove(path); err != nil {
					t.Error(err)
				}
				to.write(inTrash+"/thing/new", "precious")
			})
		}
		return do()
	}})
	to.write(inTrash+"/thing", "A")
	n, err := to.erase(t, to.things(t, "thing"))
	if err != nil {
		t.Error(err)
	}
	n.wantStays(t, "thing", wire.CodeChanged)
	wantTree(t, filepath.Join(to.root, inTrash), map[string]string{"thing/": "", "thing/new": "precious"})
}

// An ID goes into a name on the server.
func TestEraseWithAWrongID(t *testing.T) {
	t.Parallel()
	needsLinks(t)
	to, _ := sftpOn(t, testssh.Config{Links: testssh.Honest})
	to.write(inTrash+"/thing/a", "A")
	before := tree(t, to.root)
	e := to.things(t, "thing")
	for _, e.Things[0].ID = range []string{"", "../../x", "a/b"} {
		n, err := to.erase(t, e)
		if err != nil {
			t.Error(err)
		}
		n.wantStays(t, "thing", wire.CodeInternal)
		wantTree(t, to.root, before)
	}
}

// A long erase uses the connection past rclone, which closes those that nobody seems to use.
func TestEraseKeepsItsConnection(t *testing.T) {
	t.Parallel()
	needsLinks(t)
	var server *testssh.Server
	var once sync.Once
	var before atomic.Int32
	dir := t.TempDir()
	to, server := sftpOn(t, testssh.Config{Dir: dir, Links: testssh.Honest, OnCommand: func(_, _, _ string, do func() error) error {
		once.Do(func() {
			before.Store(int32(server.Connections()))
			// Without a connection there is nothing to wait for any more.
			for start := time.Now(); server.OpenConnections() > 0 && time.Since(start) < 500*time.Millisecond; {
				time.Sleep(time.Millisecond)
			}
		})
		return do()
	}})
	options := server.Options()
	options["pass"], options["idle_timeout"] = obscure.MustObscure(options["pass"]), "50ms"
	to.id = connect(t, "sftp", to.root, options)
	to.write(inTrash+"/thing/a", "A")
	e := queue.Erase{Folder: to.at(inTrash), Operation: operation, Things: []queue.Erased{{ID: "e1", Name: "thing"}}}
	n, err := to.erase(t, e)
	n.wantGone(t, err, "thing")
	if n := int32(server.Connections()); n != before.Load() {
		t.Errorf("%d connections, and %d when the erase began", n, before.Load())
	}
}

// Every answer starts the time limit again, and a large file can keep the disk of a server busy for longer than
// that. Only a server that says nothing at all ends the call.
func TestEraseShowsSignsOfLife(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const limit = 30 * time.Second
		ctx, cancel := rcl.WithLimit(t.Context(), limit)
		defer cancel()
		w := &erasing{on: queue.Erasing{Gone: func(int64) {}}, said: time.Now()}
		s := &erasingOnSFTP{erasing: w, ctx: ctx, slots: make(chan struct{}, 1)}
		slow := func() error {
			time.Sleep(limit + moveLimit - time.Second)
			return nil
		}
		w.wentAway(ctx, 0) // the first answer
		for range 5 {
			if err := s.ask(slow); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(limit + moveLimit + time.Second)
		if err := context.Cause(ctx); wire.CodeOf(err) != wire.CodeRemoteTimeout {
			t.Errorf("after the silence: %v", err)
		}
	})
}
