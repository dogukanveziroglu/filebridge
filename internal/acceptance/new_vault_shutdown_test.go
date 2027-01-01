//go:build unix

package acceptance

import (
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/webdav"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The moments at which the engine ends, all in the request for one file of the new vault.
const (
	beforeIt = "before it has its name"
	afterIt  = "after it has its name"
	noByte   = "with no byte of it"
	halfOfIt = "with half of it"
)

// TestNewVaultAfterEngineDeath kills the engine while a new vault is made on a server. The next one finds the plan in its encrypted store, and finishes the
// vault when somebody asks for that with the passphrase.
func TestNewVaultAfterEngineDeath(t *testing.T) {
	for i, file := range []string{cryptomator.BackupFile, cryptomator.KeyFile, cryptomator.ConfigFile} {
		for _, moment := range []string{beforeIt, afterIt, noByte, halfOfIt} {
			t.Run(file+"/"+moment, func(t *testing.T) { interruptVaultCreation(t, i, moment, false) })
		}
	}
	for _, moment := range []string{beforeIt, noByte, halfOfIt} {
		t.Run("encrypted parent/"+moment, func(t *testing.T) { interruptVaultCreation(t, 1, moment, true) })
	}
}

// interruptVaultCreation ends the engine with the file that comes after so many others.
func interruptVaultCreation(t *testing.T, others int, moment string, wrapped bool) {
	t.Parallel()
	e := start(t)
	e.secrets = append(e.secrets, vaultPassword)
	root := t.TempDir()
	put(t, root, map[string]string{"safe/": "", "beside": "keep"})
	dav := &webdav.Handler{FileSystem: webdav.Dir(root), LockSystem: webdav.NewMemLS()}
	waiting, release := make(chan struct{}), make(chan struct{})
	done := sync.OnceFunc(func() { close(release) })
	var armed atomic.Bool
	var seen atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		isPart, upload := strings.HasSuffix(r.URL.Path, ".partial"), moment == noByte || moment == halfOfIt
		if isPart && (r.Method == http.MethodPut && upload || r.Method == "MOVE" && !upload) && armed.Load() && seen.Add(1) == int32(others)+1 {
			armed.Store(false)
			switch moment {
			case afterIt:
				out := httptest.NewRecorder()
				dav.ServeHTTP(out, r)
				if out.Code >= 300 {
					t.Errorf("the server did not commit: %d", out.Code)
				}
			case noByte, halfOfIt:
				content, err := io.ReadAll(r.Body)
				if moment == noByte {
					content = nil
				}
				if err := errors.Join(err, os.WriteFile(filepath.Join(root, r.URL.Path), content[:len(content)/2], 0o600)); err != nil {
					t.Error(err)
				}
			}
			close(waiting)
			<-release
			panic(http.ErrAbortHandler)
		}
		dav.ServeHTTP(w, r)
	}))
	defer server.Close()
	defer done()
	id := e.add("webdav", "", map[string]string{"url": server.URL, "vendor": "other"})
	place := wire.Reference{Connection: id, Path: "safe"}
	if wrapped {
		outer, err := e.create(wire.NewConnection{Label: "Outer", Type: "crypt", MakePassword: true, BuildsOn: []wire.Reference{place}})
		if err != nil {
			t.Fatal(err)
		}
		if _, why, code := e.run("", "mkdir", outer.ID+":letters"); code != 0 {
			t.Fatalf("mkdir: %s", why)
		}
		place = wire.Reference{Connection: outer.ID, Path: "letters"}
	}
	armed.Store(true)
	body := wire.NewConnection{Label: "Persistent", Type: "cryptomator", NewVault: true, Remember: new(false),
		Options: map[string]string{"password": vaultPassword}, BuildsOn: []wire.Reference{place}}
	call := make(chan error, 1)
	go func() { _, err := e.Raw(t.Context(), http.MethodPost, "/v1/connections", body); call <- err }()
	select {
	case err := <-call:
		t.Fatalf("creation ended before the interruption: %v", err)
	case <-time.After(20 * time.Second):
		t.Fatal("the server did not see the rename")
	case <-waiting:
	}
	e.stop(os.Kill)
	done()
	select {
	case err := <-call:
		if err == nil {
			t.Fatal("the caller received success for an interrupted request")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the caller did not see the engine end")
	}
	before := atServer(t, root)
	e.launch()
	c := e.connectionNamed("Persistent")
	if c.Vault == nil || !c.Vault.Pending || !c.Vault.Locked || c.Vault.Remembered {
		t.Fatal("the reservation was not restored")
	}
	if _, _, code := e.run(vaultPassword+"\n", "unlock", c.ID); code == 0 {
		t.Fatal("normal unlock created files")
	}
	if _, _, code := e.run("wrong passphrase\n", "unlock", c.ID, "--finish-new"); code == 0 {
		t.Fatal("a wrong password created files")
	}
	if !maps.Equal(before, atServer(t, root)) {
		t.Fatal("the rejected requests changed the disk")
	}
	if _, why, code := e.run(vaultPassword+"\n", "unlock", c.ID, "--finish-new", "--no-save"); code != 0 {
		t.Fatalf("cannot finish after restart: %d %s", code, why)
	}
	c = e.connectionNamed("Persistent")
	if c.Vault.Pending || c.Vault.Locked || c.Vault.Remembered {
		t.Fatal("creation did not finish")
	}
	if got := readFile(t, filepath.Join(root, "beside")); got != "keep" {
		t.Fatal("changed a sibling")
	}
	left := 0
	for path := range vaultOnDisk(t, filepath.Join(root, "safe")) {
		if names.IsTemporary(filepath.Base(path)) {
			left++
		}
	}
	// A complete one gets its name. What ended in the middle stays, because nobody can say whose it is, and the apps do not show it.
	if want := map[string]int{noByte: 1, halfOfIt: 1}[moment]; left != want {
		t.Errorf("%d unfinished files are left, want %d", left, want)
	}
	document := filepath.Join(t.TempDir(), "document")
	if err := os.WriteFile(document, []byte("saved"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, why, code := e.run("", "cp", document, c.ID+":"); code != 0 {
		t.Fatalf("copy: %v", why)
	}
	if out, why, code := e.run("", "cat", c.ID+":document"); code != 0 || out != "saved" {
		t.Fatalf("read after restarting: %d %s", code, why)
	}
	if wrapped {
		if files, err := e.list(c.ID, ""); err != nil || !files.Complete || len(files.Entries) != 1 {
			t.Fatalf("the new vault under the encrypted folder: %+v, %v", files, err)
		}
		return
	}
	if got := filesMeanwhile(t, filepath.Join(root, "safe")); len(got) != 1 || got["document"] != "saved" {
		t.Fatal("the vault does not contain exactly one file")
	}
}
