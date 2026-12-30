//go:build unix

package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The order "last used" follows what people do: they mount a connection, open its folders and copy with it. A look at the list of
// connections or a call that fails is no use.
func TestLastUsed(t *testing.T) {
	n := newShownNAS(t)
	for _, c := range []store.Connection{{ID: "c_in", Label: "in", Type: "local", Root: n.home}, {ID: "c_other", Label: "other", Type: "local", Root: n.home}} {
		if err := n.store.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	usedAt := func(id string) *time.Time {
		t.Helper()
		c, err := n.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		return c.UsedAt
	}
	// never makes a connection one that nobody has used.
	never := func(id string) {
		n.uses.mu.Lock()
		delete(n.uses.last, id)
		n.uses.mu.Unlock()
		if at := usedAt(id); at != nil {
			t.Fatalf("%s was used at %s", id, at)
		}
	}
	if usedAt("c_nas") == nil {
		t.Error("the mount does not count")
	}
	if usedAt("c_in") != nil {
		t.Error("nobody has used the other one yet")
	}
	do := func(what, id string, act func(ctx context.Context) error) {
		t.Helper()
		never(id)
		begin := time.Now().Add(-time.Millisecond)
		if err := act(t.Context()); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if at := usedAt(id); at == nil || at.Before(begin) || at.After(time.Now()) {
			t.Errorf("%s: used at %v", what, at)
		}
	}
	do("a mount", "c_nas", func(ctx context.Context) error { _, err := n.Volumes().Mount(ctx, n.volume.ID); return err })
	do("a folder", "c_nas", func(ctx context.Context) error { _, err := n.Files(ctx, "c_nas", "docs"); return err })
	in := strings.TrimPrefix(n.volume.Place, "/")
	do("a folder in the volume", "c_nas", func(ctx context.Context) error { _, err := n.Files(ctx, wire.LocalID, in); return err })
	source := []wire.Source{{Location: wire.Location{Connection: "c_nas", Path: "docs/a.txt"}}}
	copied := wire.NewTransfer{Sources: source, Target: &wire.Location{Connection: "c_in"}}
	do("the source of a copy", "c_nas", func(ctx context.Context) error { _, err := n.Transfers().Create(ctx, copied); return err })
	do("the target of a copy", "c_in", func(ctx context.Context) error { _, err := n.Transfers().Create(ctx, copied); return err })
	if usedAt(wire.LocalID) != nil {
		t.Error("this computer has a time")
	}

	never("c_nas")
	if _, err := n.Files(t.Context(), "c_nas", "nowhere"); err == nil {
		t.Error("a folder that is not there was listed")
	}
	if _, err := n.Transfers().Create(t.Context(), wire.NewTransfer{Sources: source, Target: &wire.Location{Connection: "c_none"}}); err == nil {
		t.Error("a transfer to nowhere was made")
	}
	if at := usedAt("c_nas"); at != nil {
		t.Errorf("a failed call counts: %s", at)
	}

	// The times are there after a restart, but not that of a connection that is gone.
	do("the other one", "c_other", func(ctx context.Context) error { _, err := n.Files(ctx, "c_other", ""); return err })
	if err := n.Delete("c_other", false); err != nil {
		t.Fatal(err)
	}
	before := usedAt("c_in")
	if err := n.realCore.Close(); err != nil {
		t.Fatal(err)
	}
	if err := n.start(); err != nil {
		t.Fatal(err)
	}
	if after := usedAt("c_in"); after == nil || !after.Equal(*before) {
		t.Errorf("used at %v before the restart, and at %v after it", before, after)
	}
	if at := n.uses.at("c_other"); at != nil {
		t.Errorf("a deleted connection was used at %s", at)
	}
}

// The list of a slow server can come when its connection is deleted already. Nothing would ever take that time away again.
func TestListAfterTheEndOfItsConnection(t *testing.T) {
	n := newShownNAS(t)
	c, err := n.store.Connection("c_nas")
	if err != nil {
		t.Fatal(err)
	}
	if c.ID = "c_second"; n.store.Add(c) != nil {
		t.Fatal("not added")
	}
	n.server.FreezeFolder("/docs")
	ended := make(chan error, 1)
	go func() {
		_, err := n.Files(t.Context(), "c_second", "docs")
		ended <- err
	}()
	for end := time.Now().Add(20 * time.Second); n.server.Held() == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("nobody asks the server for the folder")
		}
	}
	if err := n.Delete("c_second", false); err != nil {
		t.Fatal(err)
	}
	n.server.UnfreezeFolder("/docs")
	if err := <-ended; err != nil {
		t.Fatalf("the list: %v", err)
	}
	n.uses.saving.Wait()
	saved, err := openUses(t.Context(), n.db)
	if err != nil {
		t.Fatal(err)
	}
	if now, later := n.uses.at("c_second"), saved.at("c_second"); now != nil || later != nil {
		t.Errorf("a deleted connection was used at %v, and at %v on the disk", now, later)
	}
}

// Who looks through many folders does not write to the disk for each of them. And a clock that was set back must not stop the count.
func TestUsesAreSavedOnceAMinute(t *testing.T) {
	db, err := state.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	saved := func() time.Time {
		t.Helper()
		again, err := openUses(t.Context(), db)
		if err != nil {
			t.Fatal(err)
		}
		return again.last["c_1"]
	}
	u, err := openUses(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		ago  time.Duration // the last time
		isIn bool          // whether that is still the time afterwards
	}{{time.Second, true}, {usedAgain / 2, true}, {usedAgain + time.Second, false}, {-time.Hour, false}} {
		last := time.Now().Add(-test.ago).UTC()
		u.last["c_1"] = last
		u.now("c_1", "c_1")
		u.saving.Wait()
		if got := *u.at("c_1"); got.Equal(last) != test.isIn {
			t.Errorf("after %s: %s became %s", test.ago, last, got)
		} else if !test.isIn && !saved().Equal(got) {
			t.Errorf("after %s: %s is saved, want %s", test.ago, saved(), got)
		}
	}
	// What came last is on the disk, however many there are.
	for range 100 {
		u.mu.Lock()
		delete(u.last, "c_1")
		u.mu.Unlock()
		u.now("c_1")
	}
	u.saving.Wait()
	if got := *u.at("c_1"); !saved().Equal(got) {
		t.Errorf("%s is saved, want %s", saved(), got)
	}
	u.forget("c_1")
	u.saving.Wait()
	if got := saved(); !got.IsZero() {
		t.Errorf("%s is saved after the end of the connection", got)
	}
	delete(u.gone, "c_1")
	// A database that cannot be written stops nobody.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, end := range []func(){u.saving.Wait, u.close, u.close} {
		u.last["c_1"] = time.Time{}
		u.now("c_1")
		end()
		if u.at("c_1").IsZero() {
			t.Error("the time is lost at once")
		}
	}
}

// The rules for folders are those of rclone.
func TestUpdateChecksFolders(t *testing.T) {
	c, _, _ := newDisk(t).core()
	for what, test := range map[string]struct {
		change wire.ConnectionChange
		field  string
	}{
		"a whole path":           {wire.ConnectionChange{Start: new("/photos")}, "start"},
		"a folder above":         {wire.ConnectionChange{Start: new("photos/../..")}, "start"},
		"a slash at the end":     {wire.ConnectionChange{Start: new("photos/")}, "start"},
		"an empty name":          {wire.ConnectionChange{Start: new("photos//a")}, "start"},
		"a download folder":      {wire.ConnectionChange{DownloadTo: new("/home/../etc")}, "download_to"},
		"a NUL":                  {wire.ConnectionChange{DownloadTo: new("/home/\x00")}, "download_to"},
		"nothing in front of it": {wire.ConnectionChange{DownloadTo: new("home")}, "download_to"},
	} {
		_, err := c.Update(t.Context(), "c_server", test.change)
		wantField(t, what, err, wire.CodeBadRequest, test.field)
	}
	got, err := c.Update(t.Context(), "c_server", wire.ConnectionChange{Start: new("photos/2026"), DownloadTo: new("/")})
	if err != nil || got.Start != "photos/2026" || got.DownloadTo != "/" {
		t.Errorf("got %+v, %v", got, err)
	}
}
