//go:build unix

package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"
	"github.com/dogukanveziroglu/filebridge/internal/cryptomator/testvault"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/vaults"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// ends ends an engine at one of the calls with which the steps of a vault change something, right before it or right after it.
type ends struct {
	mu     sync.Mutex
	passed []string
	at     int           // the number of the moment, or -1
	dies   chan struct{} // closed then
	dead   chan struct{} // closed when its database is
}

var errDied = errors.New("the engine has ended")

func (e *ends) pass(what string) error {
	e.mu.Lock()
	if len(e.passed) == e.at {
		close(e.dies)
	}
	e.passed = append(e.passed, what)
	isOver := e.at >= 0 && len(e.passed) > e.at
	e.mu.Unlock()
	if isOver { // and hears of nothing any more
		<-e.dead
		return errDied
	}
	return nil
}

// around is called for each of these calls.
func around[T any](e *ends, what string, do func() (T, error)) (is T, err error) {
	if err = e.pass("before " + what); err != nil {
		return is, err
	}
	is, err = do()
	if died := e.pass("after " + what); died != nil {
		var none T
		return none, died
	}
	return is, err
}

func only(do func() error) func() (struct{}, error) {
	return func() (struct{}, error) { return struct{}{}, do() }
}

type endingWrites struct {
	vaults.Writes
	ends *ends
}

func (w endingWrites) MakeFolder(ctx context.Context, at wire.Location) error {
	_, err := around(w.ends, "MakeFolder", only(func() error { return w.Writes.MakeFolder(ctx, at) }))
	return err
}

func (w endingWrites) NewFile(ctx context.Context, at wire.Location, content []byte) (wire.Entry, error) {
	return around(w.ends, "NewFile", func() (wire.Entry, error) { return w.Writes.NewFile(ctx, at, content) })
}

func (w endingWrites) Move(ctx context.Context, m queue.Move) error {
	_, err := around(w.ends, "Move", only(func() error { return w.Writes.Move(ctx, m) }))
	return err
}

func (w endingWrites) TrashFolder(ctx context.Context, folder wire.Location, operation string) (string, error) {
	return around(w.ends, "TrashFolder", func() (string, error) { return w.Writes.TrashFolder(ctx, folder, operation) })
}

func (w endingWrites) Tidy(ctx context.Context, at wire.Location) {
	_, _ = around(w.ends, "Tidy", only(func() error { w.Writes.Tidy(ctx, at); return nil }))
}

func (w endingWrites) Erase(ctx context.Context, e queue.Erase, on queue.Erasing) error {
	_, err := around(w.ends, "Erase", only(func() error { return w.Writes.Erase(ctx, e, on) }))
	return err
}

func (w endingWrites) Upload(ctx context.Context, u queue.Upload, progress func(queue.Progress)) (queue.Receipt, error) {
	return around(w.ends, "Upload", func() (queue.Receipt, error) { return w.Writes.Upload(ctx, u, progress) })
}

func (w endingWrites) Commit(ctx context.Context, u queue.Upload, r queue.Receipt) error {
	_, err := around(w.ends, "Commit", only(func() error { return w.Writes.Commit(ctx, u, r) }))
	return err
}

func (w endingWrites) Replace(ctx context.Context, u queue.Upload, r queue.Receipt, old queue.Old) (queue.Kept, error) {
	return around(w.ends, "Replace", func() (queue.Kept, error) { return w.Writes.Replace(ctx, u, r, old) })
}

func (w endingWrites) Discard(ctx context.Context, u queue.Upload) error {
	_, err := around(w.ends, "Discard", only(func() error { return w.Writes.Discard(ctx, u) }))
	return err
}

// TestQueueEndsAnywhereInAVault has the real queue do everything that it can in a vault, one thing after the other, and the engine ends at one of the calls with
// which a step changes something. The next engine goes on with what is in the database. In the end, all of it is the same as without that.
//
// FILEBRIDGE_MODEL_STEP is how many moments it goes on each time. Every one of them is tried with 1.
func TestQueueEndsAnywhereInAVault(t *testing.T) {
	step, err := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_STEP"), "19"))
	if err != nil || step < 1 {
		t.Fatal("FILEBRIDGE_MODEL_STEP has to be a number from 1 on")
	}
	all := queueInAVault(t, -1)
	if len(all) < 150 {
		t.Errorf("only %d moments", len(all))
	}
	for at := 0; at < len(all); at += step {
		t.Run(fmt.Sprintf("%d %s", at, all[at]), func(t *testing.T) { queueInAVault(t, at) })
	}
}

func queueInAVault(t *testing.T, at int) []string {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", "disabled:")
	const secret = "open sesame"
	here, root := t.TempDir(), t.TempDir()
	v, err := testvault.New(secret)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(err)
	long, other := strings.Repeat("a long name ", 15), strings.Repeat("another name ", 15)
	m := model{}
	for _, one := range [][2]string{{"in/one", "1"}, {"in/" + long + "1", "2"}, {"in/deep/file", "3"}, {"in/deep/" + long + "/file", "4"}, {"to/old", "5"}, {"to/" + other, "6"}} {
		must(v.Put(one[0], one[1]))
		m[one[0]] = "file " + one[1]
		for path := one[0]; strings.Contains(path, "/"); m[path] = "folder" {
			path = path[:strings.LastIndexByte(path, '/')]
		}
	}
	must(v.WriteDisk(root))
	for _, name := range []string{"old", other, "new", long} {
		must(os.WriteFile(filepath.Join(here, name), []byte("new "+name), 0o600))
	}
	c := &clientOf{t: t, log: &syncLog{}}
	config, state := rcl.Config{ConfigDir: t.TempDir(), CacheDir: t.TempDir(), Store: store.NewMemory()}, t.TempDir()
	e := &ends{at: at, dies: make(chan struct{}), dead: make(chan struct{})}
	starts := func(e *ends) {
		c.starts(config, state)
		table := c.core.files.vaults.table
		to := table.To
		table.To = func(vault string) vaults.Writes { return endingWrites{to(vault), e} }
	}
	starts(e)
	defer func() { must(c.core.Close()) }()
	var made wire.Created
	c.wants("the vault", c.ask("POST", "/v1/connections", wire.NewConnection{Label: "Vault", Type: "cryptomator", Options: map[string]string{"password": secret},
		BuildsOn: []wire.Reference{{Connection: wire.LocalID, Path: strings.TrimPrefix(root, "/")}}}, &made, true), "")
	hasEnded := false
	finishes := func(what, path string, body any) wire.Transfer {
		t.Helper()
		var tr wire.Transfer
		c.wants(what, c.ask("POST", path, body, &tr, false), "")
		for deadline := time.Now().Add(60 * time.Second); tr.State != wire.TransferFinished; {
			select {
			case <-e.dies:
				if !hasEnded {
					hasEnded = true
					_ = c.core.db.Close()
					close(e.dead)
					_ = c.core.Close()
					starts(&ends{at: -1})
				}
			case <-time.After(5 * time.Millisecond):
			}
			if code := c.ask("GET", "/v1/transfers/"+tr.ID, nil, &tr, false); code != "" || time.Now().After(deadline) {
				t.Fatalf("%s: %s, %+v, %+v", what, code, tr, tr.Reason)
			}
		}
		if tr.Files.Done != tr.Files.Total {
			t.Errorf("%s: %+v\n%s", what, tr.Files, c.answers.String()[max(0, c.answers.Len()-900):])
		}
		if diff := m.diff(inVaultNow(t, c.core.files, wire.Location{Connection: wire.LocalID, Path: strings.TrimPrefix(root, "/")}, secret)); diff != "" {
			t.Fatalf("after %s:\n%s", what, diff)
		}
		return tr
	}
	in := func(path string) wire.Location { return wire.Location{Connection: made.ID, Path: path} }
	local := func(name string) wire.Location {
		return wire.Location{Connection: wire.LocalID, Path: strings.TrimPrefix(filepath.Join(here, name), "/")}
	}
	trash := func() (all wire.Trash) {
		t.Helper()
		c.wants("the trash", c.ask("GET", "/v1/trash?connection="+made.ID, nil, &all, false), "")
		return all
	}

	m.moves("in/one", "to/one")
	m.moves("in/"+long+"1", "to/"+long+"1")
	finishes("a move", "/v1/transfers", wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(in("in/one"), in("in/"+long+"1")), Target: new(in("to"))})
	m.moves("to/one", "to/"+long+"2")
	finishes("a long name", "/v1/transfers", wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(in("to/one")), Target: new(in("to")), Name: long + "2"})
	m.moves("in/deep/"+long, "in/deep/"+other)
	finishes("another long name", "/v1/transfers", wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(in("in/deep/" + long)), Target: new(in("in/deep")), Name: other})
	for _, name := range []string{"old", other, "new", long} {
		m["to/"+name] = "file new " + name
	}
	finishes("a copy over two files", "/v1/transfers", wire.NewTransfer{Operation: wire.OperationCopy, OnConflict: wire.Replace, Target: new(in("to")),
		Sources: wire.Sources(local("old"), local(other), local("new"), local(long))})
	if old := trash(); len(old.Entries) != 2 {
		t.Fatalf("the old files: %+v", old.Entries)
	}
	gone := map[string]string{}
	for path, is := range m {
		if path == "in/deep" || strings.HasPrefix(path, "in/deep/") {
			gone[path] = is
			delete(m, path)
		}
	}
	deleted := finishes("a deletion", "/v1/transfers", wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(in("in/deep"))})
	for path, is := range gone {
		m[path] = is
	}
	finishes("the way back", "/v1/transfers/"+deleted.ID+"/restore", nil)
	for path := range gone {
		delete(m, path)
	}
	finishes("a second deletion", "/v1/transfers", wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(in("in/deep"))})
	finishes("the end of all that", "/v1/trash/erase", wire.EraseTrash{All: &wire.AllTrash{Seen: trash().Totals.Seen}})
	for _, e := range trash().Entries {
		t.Errorf("%s is in the trash: %+v", e.Path, e.Problem)
	}
	if hasEnded != (at >= 0) {
		t.Errorf("the engine has ended: %t", hasEnded)
	}
	places, err := filepath.Glob(filepath.Join(root, "d", "*", "*"))
	if must(err); len(places) < 3 || len(places) > 4 { // one can be there to which nothing leads
		t.Errorf("there are %d places", len(places))
	}
	rest, err := filepath.Glob(filepath.Join(root, ".filebridge-trash", "2*", "*"))
	must(err)
	for _, path := range rest {
		if filepath.Base(path) != cryptomator.BackupFile || at < 0 { // if it has ended right before it tidies up, this stays with its folder
			t.Errorf("the trash at the server has %s", path)
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.passed
}

// TestEmptyTheTrashOfAVault deletes folders for good that were deleted one after the other, so each one has a step of its own, and several steps are at work at
// the same time. While one of them searches the vault for entries that lead to its folder, others take folders away.
func TestEmptyTheTrashOfAVault(t *testing.T) {
	c, root := newClientOf(t), t.TempDir()
	v, err := testvault.New("open sesame")
	for i := range 8 {
		for j := range 6 {
			err = errors.Join(err, v.Put(fmt.Sprintf("%d/%d/file", i, j), "x"))
		}
	}
	if err = errors.Join(err, v.WriteDisk(root)); err != nil {
		t.Fatal(err)
	}
	var made wire.Created
	c.wants("the vault", c.ask("POST", "/v1/connections", wire.NewConnection{Label: "Vault", Type: "cryptomator", Options: map[string]string{"password": "open sesame"},
		BuildsOn: []wire.Reference{{Connection: wire.LocalID, Path: strings.TrimPrefix(root, "/")}}}, &made, true), "")
	for i := range 8 {
		c.finished("a deletion", wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(wire.Location{Connection: made.ID, Path: fmt.Sprint(i)})})
	}
	var trash wire.Trash
	c.wants("the trash", c.ask("GET", "/v1/trash?connection="+made.ID, nil, &trash, false), "")
	var tr wire.Transfer
	c.wants("the end of it", c.ask("POST", "/v1/trash/erase", wire.EraseTrash{All: &wire.AllTrash{Seen: trash.Totals.Seen}}, &tr, false), "")
	for deadline := time.Now().Add(60 * time.Second); tr.State != wire.TransferFinished && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		c.ask("GET", "/v1/transfers/"+tr.ID, nil, &tr, false)
	}
	if tr.Files.Total != 8 || tr.Files.Done != 8 {
		c.wants("the trash", c.ask("GET", "/v1/trash?connection="+made.ID, nil, &trash, false), "")
		for _, e := range trash.Entries {
			t.Errorf("%s is still in the trash: %+v", e.Path, e.Problem)
		}
		t.Fatalf("it ends with %+v", tr.Files)
	}
	if places, _ := filepath.Glob(filepath.Join(root, "d", "*", "*")); len(places) != 1 {
		t.Errorf("there are %d places", len(places))
	}
}

// vaultIn makes a vault in a folder of this computer, with a connection to it.
func (c *clientOf) vaultIn(root string, files map[string]string) (at func(path string) wire.Location) {
	c.t.Helper()
	v, err := testvault.New("open sesame")
	for path, content := range files {
		err = errors.Join(err, v.Put(path, content))
	}
	if err = errors.Join(err, v.WriteDisk(root)); err != nil {
		c.t.Fatal(err)
	}
	var made wire.Created
	c.wants("the vault", c.ask("POST", "/v1/connections", wire.NewConnection{Label: "Vault", Type: "cryptomator", Options: map[string]string{"password": "open sesame"},
		BuildsOn: []wire.Reference{{Connection: wire.LocalID, Path: strings.TrimPrefix(root, "/")}}}, &made, true), "")
	return func(path string) wire.Location { return wire.Location{Connection: made.ID, Path: path} }
}

// emptiesTrash deletes everything for good that is in the trash of a connection.
func (c *clientOf) emptiesTrash(vault string) (tr wire.Transfer) {
	c.t.Helper()
	var trash wire.Trash
	c.wants("the trash", c.ask("GET", "/v1/trash?connection="+vault, nil, &trash, false), "")
	c.wants("the erase", c.ask("POST", "/v1/trash/erase", wire.EraseTrash{All: &wire.AllTrash{Seen: trash.Totals.Seen}}, &tr, false), "")
	return tr
}

// waitsFor asks about a transfer until something is true for it.
func (c *clientOf) waitsFor(tr wire.Transfer, what string, isIt func(tr wire.Transfer) bool) wire.Transfer {
	c.t.Helper()
	for deadline := time.Now().Add(60 * time.Second); !isIt(tr); time.Sleep(5 * time.Millisecond) {
		c.ask("GET", "/v1/transfers/"+tr.ID, nil, &tr, false)
		if time.Now().After(deadline) {
			c.t.Fatalf("%s: %+v, %+v", what, tr, tr.Reason)
		}
	}
	return tr
}

func isOver(tr wire.Transfer) bool { return tr.State == wire.TransferFinished }
