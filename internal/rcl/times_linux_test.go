package rcl

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/rclone/rclone/backend/local"
	"golang.org/x/sys/unix"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A damaged disk and a hostile server can show any time. JSON has only the years 0 to 9999, and one file with another one must not take the list of its
// folder with it.
func TestTimesThatJSONCannotHave(t *testing.T) {
	ctx, root := listingContext(t), t.TempDir()
	write(t, root, "early", "good", "late")
	for name, seconds := range map[string]int64{"early": -1 << 38, "late": 1 << 40} {
		at := unix.Timespec{Sec: seconds}
		if err := unix.UtimesNanoAt(unix.AT_FDCWD, filepath.Join(root, name), []unix.Timespec{at, at}, 0); err != nil {
			t.Fatal(err)
		}
		if info, err := os.Stat(filepath.Join(root, name)); err != nil || info.ModTime().Unix() != seconds {
			t.Skipf("this disk has no such times: %v, %v", info, err)
		}
	}
	l, err := listFolder(ctx, open(t, ctx, local.NewFs, root, nil), "")
	if err != nil || len(l.Entries) != 3 {
		t.Fatalf("%+v, %v", l, err)
	}
	if _, err := json.Marshal(l); err != nil {
		t.Error(err)
	}
	if early, good, late := l.Entries[0], l.Entries[1], l.Entries[2]; early.MTime != nil || good.MTime == nil || late.MTime != nil {
		t.Errorf("the times are %v, %v and %v", early.MTime, good.MTime, late.MTime)
	}
	r, s := testRuntime(t, nil)
	if err := s.Add(store.Connection{ID: "c_disk", Type: "local", Root: root}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"early", "good", "late"} {
		if err := r.Use(t.Context(), []string{"c_disk"}, func(ctx context.Context, b []*Backend) error {
			o, looked, err := b[0].Find(ctx, name)
			if err != nil {
				return err
			}
			onDisk, err := b[0].Look(ctx, name)
			if err != nil {
				return err
			}
			details, err := b[0].Info(ctx, name, wire.File)
			if err != nil {
				return err
			}
			if name == "good" && details.Read == nil {
				t.Error("nobody says when the good one was read")
			}
			for how, e := range map[string]any{"a look": onDisk, "a list": looked, "the open file": b[0].EntryOf(ctx, o, name), "the details": details} {
				if _, err := json.Marshal(e); err != nil {
					t.Errorf("%s of %s: %v", how, name, err)
				}
			}
			return nil
		}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestSaysTime(t *testing.T) {
	for _, test := range []struct {
		at   time.Time
		says bool
	}{
		{time.Time{}, false}, {time.Unix(0, 0), false}, {time.Unix(1, 0), true}, {time.Date(1601, 1, 1, 0, 0, 0, 0, time.UTC), true},
		{time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC), true}, {time.Date(-1, 12, 31, 23, 59, 59, 0, time.UTC), false},
		{time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC), true}, {time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC), false},
		// The year is that of UTC, in which every entry has its time.
		{time.Date(9999, 12, 31, 23, 0, 0, 0, time.FixedZone("", -3600)), false}, {time.Unix(1<<60, 0), false}, {time.Unix(-1<<60, 0), false},
	} {
		if got := SaysTime(test.at); got != test.says {
			t.Errorf("%v: %t", test.at, got)
		}
		if _, err := json.Marshal(test.at.UTC()); test.says && err != nil {
			t.Error(err)
		}
	}
}
