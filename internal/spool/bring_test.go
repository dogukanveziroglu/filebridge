package spool

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"
)

// twoSpools are two folders on one disk, as the spool and the store of copies. The first one has a file that was saved.
func twoSpools(t *testing.T, canShare bool) (from, to *folder, d *fakeDisk, f File) {
	t.Helper()
	from, d = newRoom(t, 1<<20, 0, canShare)
	d.size = 1 << 21
	to, _, err := open(Config{Folder: filepath.FromSlash("/state/kept"), Database: "two", Most: 1 << 20}, d)
	if err != nil {
		t.Fatal(err)
	}
	f = made(t, from, 7, 0)
	if _, err := f.WriteAt([]byte("as it was sent"), 0); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(f.SetTime(d.now.Add(-time.Hour)), f.Sync()); err != nil {
		t.Fatal(err)
	}
	return from, to, d, f
}

// A file of another spool is one of this one afterwards, whatever happens to the first.
func TestBring(t *testing.T) {
	for _, canShare := range []bool{false, true} {
		from, to, d, f := twoSpools(t, canShare)
		got, err := to.Bring(context.Background(), 1, f)
		if err != nil {
			t.Fatal(err)
		}
		if contentOf(t, got) != "as it was sent" || !got.Time().Equal(f.Time()) {
			t.Errorf("it has %q of %v", contentOf(t, got), got.Time())
		}
		if room := to.Room(); room != 1<<20-14 || to.files[1].room != 14 || from.files[7].likes != 0 {
			t.Errorf("there is room for %d, and the file counts for %d", room, to.files[1].room)
		}
		if to.files[1].isFound != canShare {
			t.Errorf("when it goes, the disk is asked how much room that makes: %t", to.files[1].isFound)
		}
		if _, err := f.Append([]byte(", and more")); err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(got.Sync(), f.Close(), from.Delete(7)); err != nil {
			t.Fatal(err)
		}
		d.restart(true)
		again, _, err := open(to.Config, d)
		if err != nil {
			t.Fatal(err)
		}
		if got, err = again.Open(1); err != nil || contentOf(t, got) != "as it was sent" {
			t.Errorf("after a failure of the power: %v", err)
		}
		if _, err := again.Bring(context.Background(), 1, got); err == nil {
			t.Error("a number that is taken")
		}
	}
}

// Whatever fails on the way, nothing is left, and both spools go on.
func TestBringThatFails(t *testing.T) {
	for _, canShare := range []bool{false, true} {
		for at := 1; ; at++ {
			_, to, d, f := twoSpools(t, canShare)
			d.calls, d.failAt, d.failure = 0, at, errIO
			got, err := to.Bring(context.Background(), 1, f)
			if err == nil && contentOf(t, got) != "as it was sent" {
				t.Errorf("call %d: it has %q", at, contentOf(t, got))
			}
			isLeft := at > 1 && d.folders[to.Folder]["1"] != nil // the first call makes the file, and can do that although it says no
			if err != nil && (to.files[1] != nil || isLeft || to.used != 0) {
				t.Errorf("call %d: after %v, something is left", at, err)
			}
			if d.failAt = 0; err == nil && d.calls < at {
				break
			}
			if err != nil {
				if got, err = to.Bring(context.Background(), 2, f); err != nil || contentOf(t, got) != "as it was sent" {
					t.Errorf("call %d: the next time: %v", at, err)
				}
			}
		}
	}
	_, to, d, f := twoSpools(t, false)
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := to.Bring(ended, 1, f); !errors.Is(err, context.Canceled) || to.files[1] != nil {
		t.Errorf("nobody wants it any more: %v", err)
	}
	// What the disk has lost of the first one has to show here.
	d.loses = d.calls + 1
	if _, err := f.WriteAt([]byte("lost"), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := to.Bring(context.Background(), 1, f); err == nil || to.files[1] != nil {
		t.Errorf("a file of which the disk has lost something: %v", err)
	}
}

// Whoever can make room knows how much of what is missing the disk lacks, and the spool believes him.
func TestRoomOnTheDiskAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, test := range []struct{ most, leave, more, missing, disk int64 }{
			{300, 100, 50, 0, 0},
			{300, 100, 150, 50, 0}, // the spool has all that it may have
			{2000, 850, 150, 200, 200},
			{300, 750, 100, 50, 50},
			{300, 690, 200, 100, 90}, // both, and the spool lacks more
			{1 << 40, 1 << 30, 1, 1<<30 - 799, 1<<30 - 799},
		} {
			name := fmt.Sprintf("%+v", test)
			s, d := newRoom(t, test.most, 0, false)
			f := made(t, s, 1, 200)
			s.Leave = test.leave
			_, err := f.Append(make([]byte, test.more))
			var full *FullError
			if errors.As(err, &full); test.missing == 0 {
				if err != nil {
					t.Errorf("%s: %v", name, err)
				}
				continue
			}
			if full == nil || full.Missing != test.missing || full.Disk != test.disk {
				t.Errorf("%s: %v", name, err)
				if full != nil {
					t.Errorf("%d bytes are missing, and %d on the disk", full.Missing, full.Disk)
				}
				continue
			}
			if full.Disk < full.Missing {
				continue
			}
			d.size += full.Disk // somebody else deletes something there, and the spool has just asked the disk
			if _, err := f.Append(make([]byte, test.more)); err == nil {
				t.Errorf("%s: it has asked the disk again", name)
			}
			s.Freed(full.Disk)
			if _, err := f.Append(make([]byte, test.more)); err != nil {
				t.Errorf("%s: after that: %v", name, err)
			}
		}
		// A disk can say only much later that something has gone.
		s, d := newRoom(t, 2000, 100, false)
		s.wantRoom(t, "at first", 900)
		says := d.size - 3
		d.says = func(int64) (int64, error) { return says, nil }
		s.Freed(500)
		for range 20 {
			s.wantRoom(t, "after somebody has freed something", 1400)
			time.Sleep(time.Second)
		}
		says += 500
		time.Sleep(time.Minute)
		s.wantRoom(t, "when the disk knows it", 1400)
		s.Freed(0)
		s.Freed(-5)
		s.wantRoom(t, "after nothing", 1400)
	})
}

// If a folder was made once, its disk can be missing, and nothing is made or moved in its place.
func TestFolderThatWasMade(t *testing.T) {
	_, to, d, f := twoSpools(t, false)
	if _, err := to.Bring(context.Background(), 1, f); err != nil {
		t.Fatal(err)
	}
	cfg := to.Config
	cfg.IsMade = true
	if s, _, err := open(cfg, d); err != nil || s.files[1] == nil {
		t.Errorf("the right one: %v", err)
	}
	for name, change := range map[string]func(cfg *Config){
		"missing":    func(cfg *Config) { cfg.Folder = filepath.FromSlash("/state/other") },
		"of another": func(cfg *Config) { cfg.Database = "six" },
	} {
		other := cfg
		change(&other)
		before := d.calls
		if _, aside, err := open(other, d); !errors.Is(err, ErrNotThere) || aside != "" || d.calls != before {
			t.Errorf("%s: %q, %v, and %d calls that change something", name, aside, err, d.calls-before)
		}
	}
	if err := errors.Join(d.MakeFolder(filepath.FromSlash("/state/other"))); err != nil {
		t.Fatal(err)
	}
	cfg.Folder = filepath.FromSlash("/state/other")
	if _, _, err := open(cfg, d); !errors.Is(err, ErrNotThere) || len(d.folders[cfg.Folder]) != 0 {
		t.Errorf("an empty one: %v", err)
	}
}
