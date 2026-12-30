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
	if _, err := (walked{ownFiles: n.files}).List(t.Context(), place); !errors.As(err, new(walk.LeftOut)) {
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

// Who opens a pipe waits for somebody who writes into it.
func TestWalkAtAPipe(t *testing.T) {
	d := newDisk(t)
	pipe := filepath.Join(d.home, "pipe")
	if err := errors.Join(syscall.Mkfifo(pipe, 0o600), os.Symlink(pipe, filepath.Join(d.home, "link to pipe"))); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{pipe, filepath.Join(d.home, "link to pipe")} {
		if _, err := (walked{ownFiles: d.files}).List(t.Context(), at(path)); wire.CodeOf(err) != wire.CodeNotAFolder || !strings.Contains(err.Error(), "neither a file nor a folder") {
			t.Errorf("%s: %v", path, err)
		}
	}
}
