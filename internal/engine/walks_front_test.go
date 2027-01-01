//go:build unix

package engine

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/net/webdav"

	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/walk"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// found starts a search for everything, and returns its end with what it has found.
func (n *shownNAS) found(t *testing.T, at ...wire.Location) (wire.Walk, []string) {
	t.Helper()
	w, err := n.Walks().Start(t.Context(), wire.NewWalk{At: at, Find: &wire.Find{}})
	for deadline := time.Now().Add(time.Minute); err == nil && w.State != wire.WalkDone; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no end: %+v", w)
		}
		w, err = n.Walks().Get(w.ID, "")
	}
	if err != nil {
		t.Fatal(err)
	}
	var hits []string
	for _, hit := range w.Hits {
		hits = append(hits, hit.Connection+":"+hit.Path)
	}
	slices.Sort(hits)
	return w, hits
}

// A search on this computer does not go into the folder that shows a server. One that begins there searches the server.
func TestWalksAndVolumes(t *testing.T) {
	n := newShownNAS(t)
	if err := os.WriteFile(filepath.Join(n.home, "own.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	inHome := func(names ...string) (all []string) {
		for _, name := range names {
			all = append(all, "local:"+n.here(name).Path)
		}
		return all
	}
	place := n.here("filebridge/NAS")
	if _, err := (walked{through: n.files}).List(t.Context(), place); !errors.As(err, new(walk.LeftOut)) {
		t.Errorf("the folder of the server: %v", err)
	}
	if w, hits := n.found(t, n.here("")); w.Unread != 0 || !slices.Equal(hits, inHome("filebridge", "filebridge/NAS", "own.txt")) {
		t.Errorf("in the home folder: %q, %+v", hits, w)
	}
	// The hits are paths of this computer, as in the list of the folder. With those of the server, whoever deletes one would lose what is at the
	// same path here.
	if err := os.Symlink("filebridge/NAS/more", filepath.Join(n.home, "link")); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string][]string{
		"filebridge/NAS": {"filebridge/NAS/a.txt", "filebridge/NAS/more", "filebridge/NAS/more/b.txt"}, "filebridge/NAS/more": {"filebridge/NAS/more/b.txt"}, "link": {"link/b.txt"},
	} {
		w, hits := n.found(t, n.here(path))
		if w.Unread != 0 || !slices.Equal(hits, inHome(want...)) {
			t.Errorf("in %s: %q, %+v", path, hits, w)
		}
		for _, hit := range w.Hits {
			_, err := n.Transfers().Create(t.Context(), wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(wire.Location{Connection: hit.Connection, Path: hit.Path})})
			wantField(t, "a deletion of "+hit.Path, err, wire.CodeBadRequest, "sources", "To change something there with filebridge, choose the connection")
		}
	}
	if w, hits := n.found(t, wire.Location{Connection: "c_nas", Path: "docs/more"}); w.Unread != 0 || !slices.Equal(hits, []string{"c_nas:docs/more/b.txt"}) {
		t.Errorf("at the server itself: %q, %+v", hits, w)
	}
	gone := n.here("filebridge/NAS/gone")
	if w, _ := n.found(t, gone); w.Unread != 1 || len(w.Problems) != 1 || w.Problems[0].Location != gone {
		t.Errorf("a folder that is not there: %+v", w)
	}
	if _, err := n.Volumes().Unmount(t.Context(), n.volume.ID, false); err != nil {
		t.Fatal(err)
	}
	start := func(at wire.Location) error {
		_, err := n.Walks().Start(t.Context(), wire.NewWalk{At: []wire.Location{at}, Count: true})
		return err
	}
	wantField(t, "a folder that is not mounted", start(place), wire.CodeBadRequest, "at", "“NAS”, which is not mounted")

	if err := n.store.Add(store.Connection{ID: "c_gate", Label: "gate", Type: "ssh"}); err != nil {
		t.Fatal(err)
	}
	wantField(t, "a path that leads out", start(wire.Location{Connection: "c_nas", Path: "../x"}), wire.CodeBadRequest, "at")
	if err := start(wire.Location{Connection: "c_gate"}); err == nil {
		t.Error("a server without files was searched")
	}
	if err := start(wire.Location{Connection: "c_gone"}); wire.CodeOf(err) != wire.CodeNotFound {
		t.Errorf("a connection that does not exist: %v", err)
	}
	n.store.isLocked.Store(true)
	defer n.store.isLocked.Store(false)
	if err := start(wire.Location{Connection: "c_nas"}); wire.CodeOf(err) != wire.CodeStoreLocked {
		t.Errorf("a locked store: %v", err)
	}
}

// Somebody has copied a folder into itself twice, with all times, and there is a link that leads back. Everything is counted once.
func TestWalksAndFoldersThatLookAlike(t *testing.T) {
	n := newNAS(t)
	n.unlock(t)
	when := time.Unix(1_700_000_000, 0)
	docs := filepath.Join(n.served, "docs")
	if err := os.MkdirAll(filepath.Join(docs, "backup", "backup", "backup"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "backup/a", "backup/backup/a", "backup/backup/backup/only here"} {
		if err := errors.Join(os.WriteFile(filepath.Join(docs, name), []byte("1234567"), 0o600), os.Chtimes(filepath.Join(docs, name), when, when)); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"backup/backup/backup", "backup/backup", "backup", ""} {
		if err := os.Chtimes(filepath.Join(docs, name), when, when); err != nil {
			t.Fatal(err)
		}
	}
	c := n.start(t)
	size := func(at wire.Location) wire.Walk {
		w, err := c.Walks().Start(t.Context(), wire.NewWalk{At: []wire.Location{at}, Count: true})
		for deadline := time.Now().Add(time.Minute); err == nil && w.State != wire.WalkDone; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("no end: %+v", w)
			}
			w, err = c.Walks().Get(w.ID, "")
		}
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	here, there := wire.Location{Connection: wire.LocalID, Path: strings.TrimPrefix(docs, "/")}, wire.Location{Connection: "c_nas", Path: "docs"}
	for _, at := range []wire.Location{here, there} {
		if w := size(at); w.Files != 4 || w.Folders != 3 || w.Unread != 0 {
			t.Errorf("%s: %+v", at.Connection, w)
		}
	}
	if err := errors.Join(os.Symlink("..", filepath.Join(docs, "backup", "up")), os.Chtimes(filepath.Join(docs, "backup"), when, when)); err != nil {
		t.Fatal(err)
	}
	for _, at := range []wire.Location{here, there} {
		if w := size(at); w.Files != 4 || w.Folders != 3 || w.Unread != 0 {
			t.Errorf("%s, with a link: %+v", at.Connection, w)
		}
	}
}

// The folders that are left would be read at the new place, under the paths of the old one.
func TestWalkOfAChangedConnection(t *testing.T) {
	n := newShownNAS(t)
	files := webdav.NewMemFS()
	mustMake := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	for root, size := range map[string]int{"/old": 1, "/new": 1000} {
		mustMake(files.Mkdir(t.Context(), root, 0o700))
		for i := range 60 {
			folder := fmt.Sprintf("%s/d%02d", root, i)
			mustMake(files.Mkdir(t.Context(), folder, 0o700))
			f, err := files.OpenFile(t.Context(), folder+"/a", os.O_CREATE|os.O_WRONLY, 0o600)
			mustMake(err)
			_, err = f.Write(make([]byte, size))
			mustMake(errors.Join(err, f.Close()))
		}
	}
	var requests atomic.Int32
	halfway, changed := make(chan struct{}), make(chan struct{})
	handler := &webdav.Handler{FileSystem: files, LockSystem: webdav.NewMemLS()}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n := requests.Add(1); n == 20 {
			close(halfway)
		} else if n < 20 {
			handler.ServeHTTP(w, r)
			return
		}
		<-changed
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	mustMake(n.store.Add(store.Connection{ID: "c_dav", Label: "Dav", Type: "webdav", Root: "old", Options: map[string]string{"url": server.URL}}))
	w, err := n.Walks().Start(t.Context(), wire.NewWalk{At: []wire.Location{{Connection: "c_dav"}}, Count: true})
	mustMake(err)
	<-halfway
	_, err = n.Update(t.Context(), "c_dav", wire.ConnectionChange{Root: new("new")})
	close(changed)
	mustMake(err)
	for deadline := time.Now().Add(time.Minute); w.State != wire.WalkDone && w.State != wire.WalkStopped; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no end: %+v", w)
		}
		w, err = n.Walks().Get(w.ID, "")
		mustMake(err)
	}
	if w.State != wire.WalkStopped || w.Reason == nil || w.Reason.Code != wire.CodeChanged || w.Bytes != w.Files {
		t.Errorf("got %+v because of %+v", w, w.Reason)
	}
}

// A walk that adds up can begin at a file. With readable names, the server has no folder with its name, and says only that there is none.
func TestWalkAtAFileInAnEncryptedFolder(t *testing.T) {
	n := newShownNAS(t)
	if err := os.Mkdir(filepath.Join(n.home, "vault"), 0o700); err != nil {
		t.Fatal(err)
	}
	n.server.Mkdir("/vault")
	server := s3test.Start(t)
	readable := []string{"filename_encryption", "off", "directory_name_encryption", "false"}
	for _, c := range []store.Connection{
		{ID: "c_s3", Label: "bucket", Type: "s3", Root: s3test.Bucket, Options: server.Options()},
		encrypted("c_here", "first", reference("", wire.LocalID, n.here("vault").Path), readable...),
		encrypted("c_far", "second", reference("", "c_nas", "vault"), readable...),
		encrypted("c_deep", "third", reference("", "c_far", "deep"), readable...),
		encrypted("c_half", "fourth", reference("", "c_s3", "vault"), "directory_name_encryption", "false"),
		{ID: "c_side", Label: "side", Type: "combine", BuildsOn: []wire.Reference{reference("far", "c_far", ""), reference("new", "c_s3", "new")}},
	} {
		if err := n.store.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(os.WriteFile(filepath.Join(n.home, "letter.txt"), []byte("12345"), 0o600), n.files.MakeFolder(t.Context(), wire.Location{Connection: "c_far", Path: "deep"})); err != nil {
		t.Fatal(err)
	}
	walk := func(request wire.NewWalk) wire.Walk {
		t.Helper()
		w, err := n.Walks().Start(t.Context(), request)
		for deadline := time.Now().Add(time.Minute); err == nil && w.State != wire.WalkDone; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("no end: %+v", w)
			}
			w, err = n.Walks().Get(w.ID, "")
		}
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	for _, id := range []string{"c_here", "c_far", "c_deep", "c_half"} {
		copied, err := n.Transfers().Create(t.Context(), wire.NewTransfer{Sources: wire.Sources(n.here("letter.txt")), Target: &wire.Location{Connection: id}})
		if err != nil {
			t.Fatal(err)
		}
		n.ended(t, copied.ID)
	}
	for id, folder := range map[string]string{"c_here": "", "c_far": "", "c_deep": "", "c_half": "", "c_side": "far/"} {
		at := wire.Location{Connection: id, Path: folder + "letter.txt"}
		if w := walk(wire.NewWalk{At: []wire.Location{at}, Count: true}); w.Files != 1 || w.Bytes != 5 || w.Unread != 0 {
			t.Errorf("%+v: %+v", at, w)
		}
		if w := walk(wire.NewWalk{At: []wire.Location{at}, Find: &wire.Find{}}); w.Unread != 1 || w.Problems[0].Error.Code != wire.CodeNotAFolder {
			t.Errorf("a search at %+v: %+v", at, w)
		}
		if _, err := n.Files(t.Context(), at.Connection, at.Path); id != "c_half" && wire.CodeOf(err) != wire.CodeNotAFolder { // a store has no folder of that name
			t.Errorf("the list of %+v: %v", at, err)
		}
		at.Path = folder + "none"
		if w := walk(wire.NewWalk{At: []wire.Location{at}, Count: true}); w.Unread != 1 || w.Problems[0].Error.Code != wire.CodePathNotFound {
			t.Errorf("%+v: %+v", at, w)
		}
	}

	// Nobody knows how large a damaged file is, but it is there.
	n.server.WriteFile("/vault/damaged.txt.bin", "short")
	if w := walk(wire.NewWalk{At: []wire.Location{{Connection: "c_far", Path: "damaged.txt"}}, Count: true}); w.Files != 1 || w.Unsized != 1 || w.Unread != 0 {
		t.Errorf("a damaged file: %+v", w)
	}

	// A folder in a bucket goes with the last thing in it. A part of a combine stays, as the root of a connection does.
	part := wire.Location{Connection: "c_side", Path: "new"}
	if listing, err := n.Files(t.Context(), part.Connection, part.Path); err != nil || len(listing.Entries) != 0 {
		t.Errorf("the empty part has %+v, %v", listing.Entries, err)
	}
	if w := walk(wire.NewWalk{At: []wire.Location{part}, Count: true}); w.Files != 0 || w.Unread != 0 {
		t.Errorf("the empty part: %+v", w)
	}
}

// Who opens a pipe waits for somebody who writes into it.
func TestWalkAtAPipe(t *testing.T) {
	d := newDisk(t)
	pipe := filepath.Join(d.home, "pipe")
	if err := errors.Join(syscall.Mkfifo(pipe, 0o600), os.Symlink(pipe, filepath.Join(d.home, "link to pipe"))); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{pipe, filepath.Join(d.home, "link to pipe")} {
		if _, err := (walked{through: d.through()}).List(t.Context(), at(path)); wire.CodeOf(err) != wire.CodeNotAFolder || !strings.Contains(err.Error(), "neither a file nor a folder") {
			t.Errorf("%s: %v", path, err)
		}
	}
}
