package testspool

import (
	"context"
	"errors"
	"io/fs"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/spool"
)

// After a failure of the power only what was synced is there, and the others share what is open.
func TestSpool(t *testing.T) {
	s := New()
	a, err := s.Make(1)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Open(1)
	if err != nil {
		t.Fatal(err)
	}
	a.WriteAt([]byte("one"), 0)
	if off, err := b.Append([]byte("two")); off != 3 || err != nil {
		t.Errorf("an append goes to %d: %v", off, err)
	}
	if err := a.Sync(); err != nil {
		t.Fatal(err)
	}
	a.Truncate(1)
	if _, err := s.Copy(context.Background(), 2, 1); err != nil {
		t.Fatal(err)
	}
	if got := s.Files(); got[1] != "o" || got[2] != "o" || s.Opened() != 3 {
		t.Errorf("the files are %v, and %d are open", got, s.Opened())
	}
	s.Crash(true)
	if got := s.Files(); len(got) != 1 || got[1] != "onetwo" {
		t.Errorf("after a failure of the power: %v", got)
	}
	s.Most = 8
	c, err := s.Make(3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.WriteAt([]byte("123"), 0); !errors.Is(err, spool.ErrFull) || c.Size() != 0 {
		t.Errorf("a write without room: %v", err)
	}
	s.Fail = func(call string, n int64) error { return errors.New("no disk") }
	first := c.Sync()
	if s.Fail = nil; first == nil || c.Sync() == nil {
		t.Error("a sync that has failed works the second time")
	}
	if aside, err := s.Tidy([]int64{1}, 2); aside == "" || err != nil {
		t.Errorf("file 3 is of another database: %q, %v", aside, err)
	}
	if _, err := s.Open(3); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("file 3 is still there: %v", err)
	}
}
