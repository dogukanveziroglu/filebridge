package engine

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// told are backends that note which places they get, and have an error for each of them with its path on the drive.
type told struct {
	disks
	got []wire.Location
	// about is the connection with which Upload says that something is wrong, or "".
	about string
}

func (b *told) says(all ...wire.Location) error {
	b.got = append(b.got, all...)
	return wire.Errorf(wire.CodeRemoteError, "%q is odd", all[0].Path)
}

func (b *told) NewFile(_ context.Context, at wire.Location, _ []byte) (wire.Entry, error) {
	return wire.Entry{}, b.says(at)
}
func (b *told) NewFolder(_ context.Context, at wire.Location) error   { return b.says(at) }
func (b *told) CanBeFolder(_ context.Context, at wire.Location) error { return b.says(at) }
func (b *told) MayWrite(at wire.Location) error                       { return b.says(at) }
func (b *told) HasFolder(_ context.Context, at wire.Location) (bool, error) {
	return false, b.says(at)
}
func (b *told) SetMode(_ context.Context, at wire.Location, _ changes.Mode) (fs.FileMode, error) {
	return 0, b.says(at)
}
func (b *told) SetsTimes(_ context.Context, at wire.Location) error { return b.says(at) }
func (b *told) SetTime(_ context.Context, at wire.Location, _ wire.Entry, to time.Time) (before, now wire.Entry, err error) {
	if b.about == "times" {
		return wire.Entry{Name: "x", Path: at.Path, Kind: wire.File}, wire.Entry{Name: "x", Path: at.Path, Kind: wire.File, MTime: &to}, nil
	}
	return wire.Entry{}, wire.Entry{}, b.says(at)
}
func (b *told) SHA256(_ context.Context, at wire.Location, _ wire.Entry) (string, error) {
	return "", b.says(at)
}
func (b *told) Facts(_ context.Context, at wire.Location) (queue.Facts, error) {
	return queue.Facts{}, b.says(at)
}
func (b *told) Disks(_ context.Context, at wire.Location) ([]queue.Disk, error) {
	return nil, b.says(at)
}
func (b *told) Read(_ context.Context, at wire.Location, _ wire.Entry, _ func(io.Reader) error) error {
	return b.says(at)
}
func (b *told) Open(_ context.Context, at wire.Location, _ wire.Entry, _ int64) (volume.Stream, wire.Entry, error) {
	return nil, wire.Entry{}, b.says(at)
}
func (b *told) CanMove(_ context.Context, at wire.Location, _ wire.EntryKind) error {
	return b.says(at)
}
func (b *told) TrashFolder(_ context.Context, at wire.Location, _ string) (string, error) {
	return "", b.says(at)
}
func (b *told) Tidy(_ context.Context, at wire.Location) { _ = b.says(at) }
func (b *told) Move(_ context.Context, m queue.Move) error {
	return b.says(wire.Location{Connection: m.Connection, Path: m.From}, wire.Location{Connection: m.Connection, Path: m.To})
}
func (b *told) Erase(_ context.Context, e queue.Erase, on queue.Erasing) error {
	err := b.says(e.Folder)
	on.Ended("x", false, err)
	return err
}
func (b *told) Upload(_ context.Context, u queue.Upload, _ func(queue.Progress)) (queue.Receipt, error) {
	switch err := b.says(u.Target, u.Source); b.about {
	case "source":
		return queue.Receipt{}, &queue.ConnectionError{Connection: u.Source.Connection, Err: err}
	case "target":
		return queue.Receipt{}, &queue.ConnectionError{Connection: u.Target.Connection, Err: err}
	case "nothing":
		return queue.Receipt{Shown: compare.Save(wire.Entry{Name: "x", Path: u.Target.Path, Kind: wire.File})}, nil
	default:
		return queue.Receipt{}, err
	}
}
func (b *told) Mark(_ context.Context, u queue.Upload) error { return b.says(u.Target) }
func (b *told) Commit(_ context.Context, u queue.Upload, _ queue.Receipt) error {
	return b.says(u.Target)
}
func (b *told) Discard(_ context.Context, u queue.Upload) error { return b.says(u.Target) }
func (b *told) TimeStep(_ context.Context, u queue.Upload) (time.Duration, error) {
	return 0, b.says(u.Target)
}
func (b *told) Replace(_ context.Context, u queue.Upload, _ queue.Receipt, old queue.Old) (queue.Kept, error) {
	err := b.says(u.Target, wire.Location{Connection: u.Target.Connection, Path: old.Place})
	return queue.Kept{Old: &wire.Entry{Name: "x", Path: old.Place, Kind: wire.File}, Warning: `"` + old.Place + `" is open to all`}, err
}

func second[T any](_ T, err error) error { return err }

// The queue only hears of places as people write them, and nothing that makes, moves or deletes something gets a whole drive or the list of them.
func TestAnswersOfDrives(t *testing.T) {
	ctx := t.Context()
	below := &told{}
	o := onDrives{below, newOnTwoDrives(t).core.(*realCore).runtime}
	here := func(path string) wire.Location { return wire.Location{Connection: wire.LocalID, Path: path} }
	from := here("D:/Users/me/x") // which has the same path on its drive
	upload := func(target wire.Location) queue.Upload { return queue.Upload{Source: from, Target: target} }
	reads := map[string]func(at wire.Location) error{
		"HasFolder":   func(at wire.Location) error { return second(o.HasFolder(ctx, at)) },
		"SHA256":      func(at wire.Location) error { return second(o.SHA256(ctx, at, wire.Entry{})) },
		"Read":        func(at wire.Location) error { return o.Read(ctx, at, wire.Entry{}, nil) },
		"Open":        func(at wire.Location) error { _, _, err := o.Open(ctx, at, wire.Entry{}, 0); return err },
		"CanBeFolder": func(at wire.Location) error { return o.CanBeFolder(ctx, at) },
		"TrashFolder": func(at wire.Location) error { return second(o.TrashFolder(ctx, at, "")) },
		"Facts":       func(at wire.Location) error { return second(o.Facts(ctx, at)) },
		"Disks":       func(at wire.Location) error { return second(o.Disks(ctx, at)) },
	}
	changing := map[string]func(at wire.Location) error{
		"NewFile":   func(at wire.Location) error { return second(o.NewFile(ctx, at, nil)) },
		"NewFolder": func(at wire.Location) error { return o.NewFolder(ctx, at) },
		"SetMode":   func(at wire.Location) error { return second(o.SetMode(ctx, at, changes.Mode{})) },
		"SetsTimes": func(at wire.Location) error { return o.SetsTimes(ctx, at) },
		"SetTime":   func(at wire.Location) error { _, _, err := o.SetTime(ctx, at, wire.Entry{}, time.Now()); return err },
		"CanMove":   func(at wire.Location) error { return o.CanMove(ctx, at, wire.File) },
		"Move from": func(at wire.Location) error {
			return o.Move(ctx, queue.Move{Connection: at.Connection, From: at.Path, To: "C:/y"})
		},
		"Move to": func(at wire.Location) error {
			return o.Move(ctx, queue.Move{Connection: at.Connection, From: "C:/Users/me/x", To: at.Path})
		},
		"Erase": func(at wire.Location) error {
			return o.Erase(ctx, queue.Erase{Folder: at}, queue.Erasing{Ended: func(string, bool, error) {}})
		},
		"Upload":   func(at wire.Location) error { return second(o.Upload(ctx, upload(at), nil)) },
		"Mark":     func(at wire.Location) error { return o.Mark(ctx, queue.Upload{Target: at}) },
		"Commit":   func(at wire.Location) error { return o.Commit(ctx, upload(at), queue.Receipt{}) },
		"Discard":  func(at wire.Location) error { return o.Discard(ctx, upload(at)) },
		"TimeStep": func(at wire.Location) error { return second(o.TimeStep(ctx, queue.Upload{Target: at})) },
		"Replace": func(at wire.Location) error {
			return second(o.Replace(ctx, upload(at), queue.Receipt{}, queue.Old{Place: "C:/Users/me/trash/x"}))
		},
		"Replace old": func(at wire.Location) error {
			return second(o.Replace(ctx, upload(here("C:/Users/me/x")), queue.Receipt{}, queue.Old{Place: at.Path}))
		},
	}
	ask := func(what string, call func(wire.Location) error, path, want string, calls bool) {
		t.Helper()
		below.got = nil
		err := call(here(path))
		if err == nil || !strings.Contains(err.Error(), want) || calls != (len(below.got) > 0) {
			t.Errorf("%s of %q: %v after %d calls, want %s", what, path, err, len(below.got), want)
		}
		if i := slices.IndexFunc(below.got, func(at wire.Location) bool { return !strings.HasPrefix(at.Connection, "local/") }); i >= 0 {
			t.Errorf("%s of %q: a backend gets %+v", what, path, below.got[i])
		}
	}
	for what, call := range reads {
		ask(what, call, "c:/Users/me/x", `"c:/Users/me/x" is odd`, true)
		ask(what, call, "", "only drives can be there", false)
	}
	for what, call := range changing {
		ask(what, call, "", "only drives can be there", false)
		ask(what, call, "c:", "is a drive", false)
		if what != "Move to" && what != "Replace old" { // whose first place is another one
			ask(what, call, "c:/Users/me/x", `"c:/Users/me/x" is odd`, true)
		}
	}
	if err := o.MayWrite(here("")); err == nil || !strings.Contains(err.Error(), "only drives can be there") {
		t.Errorf("a program that writes beside the drives: %v", err)
	}
	below.got = nil
	if o.Tidy(ctx, here("C:")); len(below.got) > 0 {
		t.Errorf("a whole drive is tidied up: %+v", below.got)
	}
	_ = o.Erase(ctx, queue.Erase{Folder: here("C:/trash")}, queue.Erasing{Ended: func(_ string, _ bool, err error) {
		if !strings.Contains(err.Error(), `"C:/trash" is odd`) {
			t.Errorf("the end of one thing: %v", err)
		}
	}})

	// Of two drives with the same path, the one that is meant.
	for about, want := range map[string]string{"source": `"D:/Users/me/x" is odd`, "target": `"C:/Users/me/x" is odd`} {
		below.about = about
		_, err := o.Upload(ctx, upload(here("C:/Users/me/x")), nil)
		e, isConnection := errors.AsType[*queue.ConnectionError](err)
		if shown, ok := errors.AsType[*wire.Error](err); !ok || !isConnection || e.Connection != wire.LocalID || shown.Message != want {
			t.Errorf("an error about the %s: %+v, want %s", about, shown, want)
		}
	}
	below.about = "nothing"
	if r, err := o.Upload(ctx, upload(here("C:/Users/me/x")), nil); err != nil || string(r.Shown.Path) != "C:/Users/me/x" {
		t.Errorf("a copy is shown as %+v, %v", r.Shown, err)
	}
	below.got = nil
	kept, err := o.Replace(ctx, upload(here("C:/Users/me/x")), queue.Receipt{}, queue.Old{Place: "C:/Users/me/trash/x"})
	if err == nil || kept.Old == nil || kept.Old.Path != "C:/Users/me/trash/x" || kept.Warning != `"C:/Users/me/trash/x" is open to all` {
		t.Errorf("a replaced file: %+v, %+v, %v", kept, kept.Old, err)
	}
	below.got = nil
	if _, err = o.Replace(ctx, upload(here("C:/Users/me/x")), queue.Receipt{}, queue.Old{Place: "D:/Users/me/trash/x"}); !errors.Is(err, queue.ErrCannotMove) || len(below.got) > 0 {
		t.Errorf("an old file that would go to another drive: %v, %+v", err, below.got)
	}
	u := upload(here("C:/Users/me/x")) // from D:
	u.Renames = true
	if _, err = o.Replace(ctx, u, queue.Receipt{}, queue.Old{Place: "C:/Users/me/trash/x"}); !errors.Is(err, queue.ErrCannotMove) || len(below.got) > 0 {
		t.Errorf("a file of another drive that would be renamed over this one: %v, %+v", err, below.got)
	}
	below.about = "times"
	if before, now, err := o.SetTime(ctx, here("D:/Users/me/x"), wire.Entry{}, time.Now()); err != nil || before.Path != "D:/Users/me/x" || now.Path != before.Path || now.MTime == nil {
		t.Errorf("a new time: %+v, %+v, %v", before, now, err)
	}
}
