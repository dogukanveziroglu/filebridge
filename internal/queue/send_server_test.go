package queue_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/transfer"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// withSpool gives the files of a connection a spool in a folder of this computer.
type withSpool struct {
	*transfer.Files
	folder string
}

func (w withSpool) own(u queue.Upload) queue.Upload {
	if u.Source.Connection == wire.SpoolID {
		u.Source = wire.Location{Connection: wire.LocalID, Path: strings.TrimPrefix(filepath.ToSlash(filepath.Join(w.folder, u.Source.Path)), "/")}
	}
	return u
}

func (w withSpool) Upload(ctx context.Context, u queue.Upload, progress func(queue.Progress)) (queue.Receipt, error) {
	return w.Files.Upload(ctx, w.own(u), progress)
}

func (w withSpool) Discard(ctx context.Context, u queue.Upload) error {
	return w.Files.Discard(ctx, w.own(u))
}

// saveOnServer does with a real server what programs do in a volume.
func saveOnServer(t *testing.T, runtime *rcl.Runtime, connection, disk string) {
	files := withSpool{transfer.New(runtime), t.TempDir()}
	q := openQueueWith(t, files)
	steps := q.Steps()
	steps.Tell(func(n changes.News) { // no program has anything open
		for _, change := range n.Changes {
			_ = q.db.Write(context.Background(), func(tx *sql.Tx) error { _, err := changes.Left(tx, change); return err })
		}
	})
	root := disk
	at := func(path string) wire.Location { return wire.Location{Connection: connection, Path: "usb/" + path} }
	ignoresCase, err := steps.IgnoresCase(t.Context(), at(""))
	if err != nil {
		t.Fatal(err)
	}
	do := func(f func(tx *sql.Tx) error) {
		t.Helper()
		if err := q.db.Write(t.Context(), f); err != nil {
			t.Fatal(err)
		}
	}
	look := func(path string) *wire.Entry {
		t.Helper()
		e, err := files.Look(t.Context(), at(path))
		if err != nil {
			t.Fatal(err)
		}
		return &e
	}
	save := func(path, text string, base *changes.Base, neighbours ...string) {
		t.Helper()
		var c changes.Change
		do(func(tx *sql.Tx) (err error) {
			c, err = changes.Begin(tx, changes.New{Volume: "v_1", At: at(path), IgnoreCase: ignoresCase, File: "f", Base: base, Neighbours: neighbours, Empty: true})
			return err
		})
		name := filepath.Join(files.folder, strconv.FormatInt(c.Next, 10))
		write(t, name, text)
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		do(func(tx *sql.Tx) error {
			_, err := changes.Whole(tx, c.N, changes.Version{N: c.Next, Size: info.Size(), MTime: info.ModTime()}, time.Now())
			return err
		})
		steps.Wake()
	}
	wait := func(what string) {
		t.Helper()
		for begin := time.Now(); ; time.Sleep(20 * time.Millisecond) {
			var all []string
			do(func(tx *sql.Tx) error {
				some, err := changes.All(tx)
				for _, c := range some {
					step, stepErr := changes.StepOf(tx, c)
					if stepErr != nil {
						return stepErr
					}
					all = append(all, fmt.Sprintf("%s %s %+v %+v", c.State, c.At.Path, c.Error, step.Reason))
				}
				return err
			})
			if len(all) == 0 {
				return
			}
			if time.Since(begin) > time.Minute {
				t.Fatalf("%s: not sent are %q", what, all)
			}
		}
	}
	want := func(what string, want map[string]string) {
		t.Helper()
		got := map[string]string{}
		for _, full := range filesIn(t, root) {
			text, err := os.ReadFile(full)
			if err != nil {
				t.Fatal(err)
			}
			path, err := filepath.Rel(root, full)
			if err != nil {
				t.Fatal(err)
			}
			names, isInTrash := strings.Split(filepath.ToSlash(path), "/"), false
			for i, name := range names {
				if strings.Contains(name, "(conflict ") {
					names[i] = "CONFLICT"
				} else if queue.IsTrash(name) {
					names[i], isInTrash = "TRASH", true
					names = slices.Delete(names, i+1, i+2)
					break
				}
			}
			is := string(text)
			if isInTrash { // each hour has a folder there, in which the second file of a name gets a number
				last := &names[len(names)-1]
				*last = strings.Replace(*last, " (2)", "", 1)
				if other, isTwo := got[strings.Join(names, "/")]; isTwo {
					both := []string{other, is}
					slices.Sort(both)
					is = strings.Join(both, " and ")
				}
			}
			got[strings.Join(names, "/")] = is
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s: the server has %q, want %q", what, got, want)
		}
	}

	write(t, filepath.Join(root, "docs/old.txt"), "old")
	write(t, filepath.Join(root, "docs/his.txt"), "his")
	old, his := look("docs/old.txt"), look("docs/his.txt")
	write(t, filepath.Join(root, "docs/his.txt"), "his, and changed since")
	save("docs/new.txt", "new", nil, "old.txt")
	save("docs/old.txt", "newer", &changes.Base{Size: *old.Size, MTime: old.MTime})
	save("docs/his.txt", "mine", &changes.Base{Size: *his.Size, MTime: his.MTime})
	wait("three files")
	want("three files", map[string]string{"docs/new.txt": "new", "docs/old.txt": "newer", "docs/TRASH/old.txt": "old", "docs/his.txt": "his, and changed since", "docs/CONFLICT": "mine"})

	if err := steps.MakeFolder(t.Context(), at("docs/sub")); err != nil {
		t.Fatal(err)
	}
	if err := steps.MakeFolder(t.Context(), at("none/sub")); wire.CodeOf(err) != wire.CodePathNotFound {
		t.Errorf("a folder in one that is not there: %v", err)
	}
	if err := steps.Move(t.Context(), "v_1", changes.Thing{At: at("docs/new.txt"), Seen: look("docs/new.txt")}, at("docs/sub/new.txt")); err != nil {
		t.Fatal(err)
	}
	if err := steps.Trash(t.Context(), "v_1", changes.Thing{At: at("docs/his.txt"), Seen: his}); wire.CodeOf(err) != wire.CodeChanged {
		t.Errorf("a deletion of what somebody else has saved: %v", err)
	}
	if err := steps.Trash(t.Context(), "v_1", changes.Thing{At: at("docs/his.txt"), Seen: look("docs/his.txt")}); err != nil {
		t.Fatal(err)
	}
	if err := steps.Move(t.Context(), "v_1", changes.Thing{At: at("docs"), Seen: look("docs")}, at("papers")); err != nil {
		t.Fatal(err)
	}
	// The program saves its own file again, which has another path since, and the server knows it as it was sent.
	var sent changes.SentFile
	do(func(tx *sql.Tx) error {
		all, err := changes.SentIn(tx, at("papers"), ignoresCase)
		sent = all["old.txt"]
		return err
	})
	save("papers/old.txt", "newest", &sent.Base)
	wait("after a rename")
	want("after a rename", map[string]string{"papers/sub/new.txt": "new", "papers/old.txt": "newest", "papers/TRASH/old.txt": "newer and old",
		"papers/TRASH/his.txt": "his, and changed since", "papers/CONFLICT": "mine"})
}
