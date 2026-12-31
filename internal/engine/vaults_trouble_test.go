//go:build unix

package engine

import (
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator/testvault"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"golang.org/x/net/webdav"
)

// troubled is a WebDAV server with a vault, whose answers a test can change.
type troubled struct {
	*clientOf
	folder string // of the vault
	id     string // of its connection
	nas    string // of the one to the server
	before atomic.Pointer[func(w http.ResponseWriter, r *http.Request) (done bool)]
}

func newTroubled(t *testing.T, v *testvault.Vault, passphrase string) *troubled {
	t.Helper()
	root := t.TempDir()
	s := &troubled{clientOf: newClientOf(t), folder: filepath.Join(root, "vault")}
	if err := v.WriteDisk(s.folder); err != nil {
		t.Fatal(err)
	}
	files := &webdav.Handler{FileSystem: webdav.Dir(root), LockSystem: webdav.NewMemLS()}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if before := s.before.Load(); before != nil && (*before)(w, r) {
			return
		}
		files.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	var made wire.Created
	s.wants("the server", s.ask("POST", "/v1/connections", wire.NewConnection{Label: "NAS", Type: "webdav", Options: map[string]string{"url": server.URL, "vendor": "other"}}, &made, true), "")
	s.nas = made.ID
	s.wants("the vault", s.ask("POST", "/v1/connections", wire.NewConnection{Label: "Photos", Type: "cryptomator", Options: map[string]string{"password": passphrase},
		BuildsOn: []wire.Reference{{Connection: made.ID, Path: "vault"}}}, &made, true), "")
	s.id = made.ID
	return s
}

func (s *troubled) does(before func(w http.ResponseWriter, r *http.Request) (done bool)) {
	if before == nil {
		s.before.Store(nil)
		return
	}
	s.before.Store(&before)
}

// start begins a copy of a folder of the vault to this computer.
func (s *troubled) start(path, here string) wire.Transfer {
	s.t.Helper()
	var one wire.Transfer
	s.wants("a copy", s.ask("POST", "/v1/transfers", wire.NewTransfer{Operation: wire.OperationCopy, Sources: []wire.Source{{Location: wire.Location{Connection: s.id, Path: path}, Kind: wire.Folder}},
		Target: &wire.Location{Connection: wire.LocalID, Path: strings.TrimPrefix(here, "/")}}, &one, false), "")
	return one
}

func (s *troubled) until(id string, is func(wire.Transfer) bool) (one wire.Transfer) {
	s.t.Helper()
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if s.ask("GET", "/v1/transfers/"+id, nil, &one, false); is(one) {
			return one
		}
	}
	s.t.Fatalf("that never comes: %+v, %+v", one, one.Reason)
	return one
}

func ended(one wire.Transfer) bool { return one.State == wire.TransferFinished }

// TestVaultWhoseServerFails answers every fifth request with an error, each time another one, and cuts some answers in the middle. The copy has everything
// in the end, or says what it does not have.
func TestVaultWhoseServerFails(t *testing.T) {
	v, err := testvault.New("open sesame")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for i := range 5 {
		for _, name := range []string{fmt.Sprintf("a/%d/file", i), fmt.Sprintf("a/%d/%s", i, strings.Repeat("long ", 40))} {
			want[name] = textOf(40_000 + i)
			err = errors.Join(err, v.Put(name, want[name]))
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	s := newTroubled(t, v, "open sesame")
	var n atomic.Int64
	s.does(func(w http.ResponseWriter, r *http.Request) bool {
		if n.Add(1)%5 != 0 || !strings.Contains(r.URL.Path, "/d/") {
			return false
		}
		switch rand.IntN(4) {
		case 0:
			w.WriteHeader(http.StatusInternalServerError)
		case 1:
			w.WriteHeader(http.StatusForbidden)
		case 2:
			panic(http.ErrAbortHandler)
		default:
			w.Header().Set("Content-Length", "100000")
			_, _ = io.WriteString(w, "half")
			panic(http.ErrAbortHandler)
		}
		return true
	})
	here := t.TempDir()
	one := s.until(s.start("a", here).ID, func(one wire.Transfer) bool { return ended(one) || n.Load() > 100_000 })
	missing := 0
	for name, content := range want {
		got, err := os.ReadFile(filepath.Join(here, name))
		if os.IsNotExist(err) {
			missing++
		} else if err != nil || string(got) != content {
			t.Errorf("%q has %d bytes, %v", name[:8], len(got), err)
		}
	}
	if missing > 0 && one.Files.Failed == 0 {
		t.Errorf("%d files are missing, and nobody says so: %+v", missing, one.Files)
	}
	t.Logf("%d requests, %d of %d files are missing, %+v", n.Load(), missing, len(want), one.Files)
	// With the server well again, all of it comes.
	s.does(nil)
	if one.Files.Failed > 0 {
		s.wants("once more", s.ask("POST", "/v1/transfers/"+one.ID+"/retry", nil, nil, false), "")
		one = s.until(one.ID, ended)
	}
	for name, content := range want {
		if got, err := os.ReadFile(filepath.Join(here, name)); err != nil || string(got) != content {
			t.Errorf("in the end, %q has %d bytes, %v", name[:8], len(got), err)
		}
	}
	if one.Files.Failed > 0 {
		t.Errorf("in the end: %+v", one.Files)
	}
}

// TestVaultWhileSomebodyRenames gives the folders of a vault other names all the time, in the way in which the apps do it, while it is copied and searched.
// Every file that comes has its own content.
func TestVaultWhileSomebodyRenames(t *testing.T) {
	v, err := testvault.New("open sesame")
	if err != nil {
		t.Fatal(err)
	}
	const folders = 6
	for i := range folders {
		for j := range 5 {
			err = errors.Join(err, v.Put(fmt.Sprintf("a/%d/%d", i, j), fmt.Sprintf("file %d of folder %d", j, i)))
		}
	}
	in, folderErr := v.Folder("a")
	if err := errors.Join(err, folderErr); err != nil {
		t.Fatal(err)
	}
	s := newTroubled(t, v, "open sesame")
	stop := make(chan struct{})
	var renaming sync.WaitGroup
	renaming.Go(func() {
		at := func(name string) string {
			entry, _ := testvault.Entry(in, name)
			return filepath.Join(s.folder, entry)
		}
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			case <-time.After(2 * time.Millisecond):
			}
			name := fmt.Sprint(i % folders)
			_ = os.Rename(at(name), at(name+" renamed"))
			time.Sleep(2 * time.Millisecond)
			_ = os.Rename(at(name+" renamed"), at(name))
		}
	})
	here := t.TempDir()
	for range 5 {
		s.until(s.start("a", here).ID, ended)
	}
	close(stop)
	renaming.Wait()
	files := 0
	err = filepath.WalkDir(here, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files++
		content, err := os.ReadFile(path)
		folder := strings.TrimSuffix(filepath.Base(filepath.Dir(path)), " renamed")
		if want := fmt.Sprintf("file %s of folder %s", strings.Fields(filepath.Base(path))[0], folder); string(content) != want {
			t.Errorf("%s is %q", strings.TrimPrefix(path, here), content)
		}
		return err
	})
	if err != nil || files == 0 {
		t.Errorf("%d files, %v", files, err)
	}
	t.Logf("%d files", files)
}

// TestLockWhileACopyReads locks a vault in the middle of a large file. The copy waits, costs no attempt, and is whole after the unlock.
func TestLockWhileACopyReads(t *testing.T) {
	v, err := testvault.New("open sesame")
	if err != nil {
		t.Fatal(err)
	}
	content := textOf(6 << 20)
	if err := v.Put("a/large", content); err != nil {
		t.Fatal(err)
	}
	s := newTroubled(t, v, "open sesame")
	reached, goOn := s.stopsInTheMiddle()
	here := t.TempDir()
	one := s.start("a", here)
	<-reached
	time.Sleep(50 * time.Millisecond)
	s.wants("a lock while it reads", s.ask("POST", "/v1/connections/"+s.id+"/lock", wire.Lock{}, nil, false), wire.CodeInUse)
	s.wants("a lock anyway", s.ask("POST", "/v1/connections/"+s.id+"/lock", wire.Lock{Anyway: true}, nil, false), "")
	close(goOn)
	waiting := s.until(one.ID, func(one wire.Transfer) bool {
		return one.State == wire.TransferWaiting && one.Reason != nil || ended(one)
	})
	if waiting.State != wire.TransferWaiting || waiting.Reason.Code != wire.CodeLocked {
		t.Fatalf("it is %+v, %+v", waiting, waiting.Reason)
	}
	// The server itself still works for everybody else.
	s.wants("a list of the server", s.ask("GET", "/v1/connections/"+s.nas+"/files?path=vault", nil, nil, false), "")
	time.Sleep(300 * time.Millisecond)
	if still := s.until(one.ID, func(wire.Transfer) bool { return true }); still.State != wire.TransferWaiting || still.Files.Failed > 0 {
		t.Errorf("after a while it is %+v", still)
	}
	s.onlyWaitsFor(s.id)
	s.wants("the unlock", s.ask("POST", "/v1/connections/"+s.id+"/unlock", wire.Unlock{Password: "open sesame"}, nil, false), "")
	done := s.until(one.ID, ended)
	if got, err := os.ReadFile(filepath.Join(here, "a", "large")); err != nil || string(got) != content || done.Files.Failed > 0 {
		t.Errorf("the copy has %d bytes, %v, %+v", len(got), err, done.Files)
	}
}

// onlyWaitsFor says so if the gate of anything but a locked vault is shut. Nobody would open that one with the passphrase, and all other transfers there would
// wait too, as those to this computer.
func (s *troubled) onlyWaitsFor(vault string) {
	s.t.Helper()
	all, err := s.core.Service.List()
	if err != nil {
		s.t.Fatal(err)
	}
	for _, c := range all {
		if reason := s.core.queue.Shut(wire.Location{Connection: c.ID}); reason != nil && !slices.Contains(s.core.files.Depends(wire.Location{Connection: c.ID}), vault) {
			s.t.Errorf("“%s” is shut: %+v", c.Label, reason)
		}
	}
	if reason := s.core.queue.Shut(wire.Location{Connection: vault}); reason == nil || reason.Code != wire.CodeLocked {
		s.t.Errorf("the vault itself is shut with %+v", reason)
	}
}

// TestLockOfTheVaultAround locks a vault in which another one is, while a copy reads in the inner one. It waits for the outer one and goes on with that.
func TestLockOfTheVaultAround(t *testing.T) {
	inner, err := testvault.New("the inner one")
	content := textOf(6 << 20)
	if err := errors.Join(err, inner.Put("a/large", content)); err != nil {
		t.Fatal(err)
	}
	outer, err := testvault.New("open sesame")
	if err != nil {
		t.Fatal(err)
	}
	isMade := map[string]bool{".": true}
	var makes func(folder string)
	makes = func(folder string) {
		if isMade[folder] {
			return
		}
		makes(filepath.Dir(folder))
		if _, err := outer.Folder(folder); err != nil {
			t.Fatal(err)
		}
		isMade[folder] = true
	}
	for path, content := range inner.Tree {
		if path = "box/" + path; content == nil {
			makes(path)
			continue
		}
		makes(filepath.Dir(path))
		if err := outer.Put(path, string(content)); err != nil {
			t.Fatal(err)
		}
	}
	s := newTroubled(t, outer, "open sesame")
	var made wire.Created
	s.wants("the inner vault", s.ask("POST", "/v1/connections", wire.NewConnection{Label: "Inner", Type: "cryptomator", Options: map[string]string{"password": "the inner one"},
		BuildsOn: []wire.Reference{{Connection: s.id, Path: "box"}}}, &made, true), "")
	around := s.id
	s.id = made.ID
	reached, goOn := s.stopsInTheMiddle()
	here := t.TempDir()
	one := s.start("a", here)
	<-reached
	time.Sleep(50 * time.Millisecond)
	s.wants("a lock anyway", s.ask("POST", "/v1/connections/"+around+"/lock", wire.Lock{Anyway: true}, nil, false), "")
	close(goOn)
	s.until(one.ID, func(one wire.Transfer) bool {
		return one.State == wire.TransferWaiting && one.Reason != nil || ended(one)
	})
	time.Sleep(300 * time.Millisecond)
	s.onlyWaitsFor(around)
	s.wants("the unlock", s.ask("POST", "/v1/connections/"+around+"/unlock", wire.Unlock{Password: "open sesame"}, nil, false), "")
	s.until(one.ID, ended)
	if got, err := os.ReadFile(filepath.Join(here, "a", "large")); err != nil || string(got) != content {
		t.Errorf("the copy has %d bytes, %v", len(got), err)
	}
}

// stopsInTheMiddle lets the server send the first half of a file with content and then wait for goOn.
func (s *troubled) stopsInTheMiddle() (reached, goOn chan struct{}) {
	reached, goOn = make(chan struct{}), make(chan struct{})
	var once sync.Once
	s.does(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.Header.Get("Range") != "" {
			return false
		}
		data, err := os.ReadFile(filepath.Join(filepath.Dir(s.folder), r.URL.Path))
		if err != nil || len(data) < 6<<20 {
			return false
		}
		isFirst := false
		once.Do(func() { isFirst = true })
		if !isFirst {
			return false
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(data)))
		_, _ = w.Write(data[:3<<20])
		w.(http.Flusher).Flush()
		close(reached)
		<-goOn
		_, _ = w.Write(data[3<<20:])
		return true
	})
	return reached, goOn
}

// TestServerOfAVaultIsAway takes the server away in the middle. The copy waits for that one, and not for the vault.
func TestServerOfAVaultIsAway(t *testing.T) {
	v, err := testvault.New("open sesame")
	for i := range 20 {
		err = errors.Join(err, v.Put(fmt.Sprintf("a/%d", i), textOf(1000)))
	}
	if err != nil {
		t.Fatal(err)
	}
	s := newTroubled(t, v, "open sesame")
	var isAway atomic.Bool
	var n atomic.Int64
	s.does(func(http.ResponseWriter, *http.Request) bool {
		if n.Add(1) > 25 && !isAway.Load() {
			isAway.Store(true)
		}
		if isAway.Load() && n.Load() < 1_000_000 {
			panic(http.ErrAbortHandler)
		}
		return false
	})
	here := t.TempDir()
	one := s.start("a", here)
	waiting := s.until(one.ID, func(one wire.Transfer) bool {
		return one.State == wire.TransferWaiting && one.Reason != nil || ended(one)
	})
	if waiting.Reason == nil || waiting.Reason.Code != wire.CodeRemoteUnreachable || waiting.Reason.Details == nil || waiting.Reason.Details.Connection != s.nas {
		t.Errorf("it waits for %+v", waiting.Reason)
	}
	s.does(nil)
	s.wants("a check", s.ask("POST", "/v1/connections/"+s.nas+"/check", nil, nil, false), "")
	if done := s.until(one.ID, ended); done.Files.Done != 20 {
		t.Errorf("in the end: %+v", done.Files)
	}
}

// TestCopyOfAHostileVault copies and searches a vault in which everything leads to everything. Both end.
func TestCopyOfAHostileVault(t *testing.T) {
	v, err := testvault.New("open sesame")
	if err != nil {
		t.Fatal(err)
	}
	const levels, wide = 3, 3
	path := ""
	for range levels {
		var first string
		for i := range wide {
			name := below(path, fmt.Sprint(i))
			_, folderErr := v.Folder(name)
			in, inErr := v.Folder(path)
			entry, entryErr := testvault.Entry(in, fmt.Sprint(i))
			if err := errors.Join(folderErr, inErr, entryErr); err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				first = entry
			} else {
				v.Tree[entry+"/dir.c9r"] = v.Tree[first+"/dir.c9r"]
			}
		}
		path = below(path, "0")
		if err := v.Put(below(path, "file"), "x"); err != nil {
			t.Fatal(err)
		}
	}
	s := newTroubled(t, v, "open sesame")
	begun := time.Now()
	one := s.until(s.start("0", t.TempDir()).ID, ended)
	if one.Files.Done > 100 || one.Files.Failed == 0 {
		t.Errorf("the copy has %+v", one.Files)
	}
	var walk wire.Walk
	s.wants("a search", s.ask("POST", "/v1/walks", wire.NewWalk{At: []wire.Location{{Connection: s.id}}, Find: &wire.Find{Name: "file"}}, &walk, false), "")
	for deadline := time.Now().Add(60 * time.Second); walk.State != wire.WalkDone; time.Sleep(10 * time.Millisecond) {
		if s.ask("GET", "/v1/walks/"+walk.ID, nil, &walk, false); time.Now().After(deadline) {
			t.Fatalf("the search does not end: %+v", walk.State)
		}
	}
	t.Logf("%v, %+v, %d hits and %d problems", time.Since(begun).Round(time.Millisecond), one.Files, len(walk.Hits), len(walk.Problems))
}
