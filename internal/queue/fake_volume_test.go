package queue

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// programs is what the volumes do for programs, as far as the queue notices it: they save files in the spool and write that down, and they
// follow what the queue tells them. The spool is a server of the fake, whose files have numbers.
type programs struct {
	*bench
	steps *VolumeSteps
	// ignoresCase is what IgnoresCase says of the server.
	ignoresCase bool
	in          string // the connection of the volume

	mu    sync.Mutex
	news  []changes.News
	open  map[int64]bool // the changes whose file a program has open
	saved map[int64]string
}

const theVolume = "v_1"

// withPrograms returns a bench with a volume. There can be more servers than its own.
func withPrograms(t *testing.T, more ...string) *programs {
	t.Helper()
	return programsOn(newBench(t, append(more, here, there, wire.SpoolID)...), there)
}

// programsOn is withPrograms for a volume that shows a connection to the server.
func programsOn(b *bench, connection string) *programs {
	b.t.Helper()
	p := &programs{bench: b, open: map[int64]bool{}, saved: map[int64]string{}, in: connection}
	b.exec("INSERT INTO volumes (id, connection, path, name, name_key, place, ours, read_only, at_start, created_at) VALUES (?, ?, '', 'NAS', 'nas', '/nas', 1, 0, 1, 1)", theVolume, connection)
	b.files.set(func() { b.files.servers[there].timeStep = time.Nanosecond })
	b.prepare = func() { // as the engine does it before it opens the queue
		p.do(func(tx *sql.Tx) error {
			rows, _, err := changes.Recover(tx, func(n int64) (int64, time.Time, bool) {
				b.files.mu.Lock()
				defer b.files.mu.Unlock()
				d := b.files.servers[wire.SpoolID].files[strconv.FormatInt(n, 10)]
				if d == nil {
					return 0, time.Time{}, false
				}
				return int64(len(d.text)), d.mtime, true
			}, time.Now())
			b.files.set(func() {
				for name := range b.files.servers[wire.SpoolID].files {
					if n, _ := strconv.ParseInt(name, 10, 64); !slices.Contains(rows, n) {
						delete(b.files.servers[wire.SpoolID].files, name)
					}
				}
			})
			return err
		})
	}
	p.follow()
	return p
}

// follow listens to the queue. It has to be called again after a crash.
func (p *programs) follow() {
	p.steps = p.Steps()
	p.steps.Tell(func(n changes.News) {
		p.mu.Lock()
		p.news = append(p.news, n)
		p.mu.Unlock()
		p.dropFiles(n.Files)
		for _, change := range n.Changes {
			p.mu.Lock()
			isOpen := p.open[change]
			p.mu.Unlock()
			if isOpen {
				continue
			}
			var gone []int64
			_ = p.db.Write(context.Background(), func(tx *sql.Tx) (err error) { gone, err = changes.Left(tx, change); return err })
			p.dropFiles(gone)
		}
	})
}

// crashes lets the engine crash and start again.
func (p *programs) crashes() {
	p.t.Helper()
	p.crash()
	p.follow()
}

func (p *programs) do(f func(tx *sql.Tx) error) {
	p.t.Helper()
	if err := p.db.Write(context.Background(), f); err != nil {
		p.t.Fatal(err)
	}
}

// closes says that no program has the file of a change open any more.
func (p *programs) closes(change int64) {
	p.t.Helper()
	p.mu.Lock()
	delete(p.open, change)
	p.mu.Unlock()
	var gone []int64
	p.do(func(tx *sql.Tx) (err error) { gone, err = changes.Left(tx, change); return err })
	p.dropFiles(gone)
}

// opens says that a program has the file of a change open.
func (p *programs) opens(change int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.open[change] = true
}

func (p *programs) dropFiles(gone []int64) {
	p.files.set(func() {
		for _, n := range gone {
			delete(p.files.servers[wire.SpoolID].files, strconv.FormatInt(n, 10))
		}
	})
}

// seen is what the server has at a path, as a program finds it when it opens the file, or nil.
func (p *programs) seen(path string) *wire.Entry {
	p.files.mu.Lock()
	defer p.files.mu.Unlock()
	if e, found := p.files.servers[there].entry(path); found {
		return &e
	}
	return nil
}

// base is the base for a program that has opened a file.
func (p *programs) base(path string) *changes.Base {
	e := p.seen(path)
	if e == nil {
		return nil
	}
	return &changes.Base{Size: *e.Size, MTime: e.MTime}
}

// save writes a new version of a file, with the only version that it may replace, and closes it. It returns the change.
func (p *programs) save(path, text string, base *changes.Base, neighbours ...string) (change int64) {
	p.t.Helper()
	var version int64
	var gone []int64
	p.do(func(tx *sql.Tx) error {
		c, isThere, err := changes.At(tx, at(p.in, path))
		if err != nil {
			return err
		}
		if !isThere {
			if err := p.steps.Busy(tx, at(p.in, path), true); err != nil {
				return err
			}
			c, err = changes.Begin(tx, changes.New{Volume: theVolume, At: at(p.in, path), IgnoreCase: p.ignoresCase, File: "f_" + path, Base: base, Neighbours: neighbours, Empty: true})
			change, version = c.N, c.Next
			return err
		}
		begun, err := changes.Next(tx, c.N, changes.Beginning{Empty: true, Rebase: base}, time.Now())
		change, version, gone = c.N, begun.Version, begun.Gone
		return err
	})
	p.dropFiles(gone)
	p.whole(change, version, text)
	return change
}

// whole puts the content of a version into the spool and says that its last writer has gone.
func (p *programs) whole(change, version int64, text string) {
	p.t.Helper()
	mtime := time.Now().UTC()
	p.files.set(func() {
		p.files.servers[wire.SpoolID].files[strconv.FormatInt(version, 10)] = &data{text: text, mtime: mtime}
	})
	var gone []int64
	p.do(func(tx *sql.Tx) (err error) {
		gone, err = changes.Whole(tx, change, changes.Version{N: version, Size: int64(len(text)), MTime: mtime, ClosedAt: &mtime}, time.Now())
		return err
	})
	p.dropFiles(gone)
	p.steps.Wake()
}

// list returns all changes as text, and why they wait or have failed.
func (p *programs) list() (all []string) {
	p.t.Helper()
	p.do(func(tx *sql.Tx) error {
		found, err := changes.All(tx)
		for _, c := range found {
			line := fmt.Sprintf("%s %s", c.State, c.At.Path)
			step, stepErr := changes.StepOf(tx, c)
			if err = stepErr; err != nil {
				return err
			}
			if reason := c.Error; reason != nil {
				line += ": " + string(reason.Code)
			} else if step.Reason != nil {
				line += ", waits: " + string(step.Reason.Code)
			}
			all = append(all, line)
		}
		return err
	})
	return all
}

// settled waits until nothing is on its way any more, and every change is gone or waits for the user.
func (p *programs) settled() {
	p.t.Helper()
	for range 3000 {
		if p.count("SELECT count(*) FROM changes WHERE state IN ('open', 'settling', 'queued')") == 0 && p.count("SELECT count(*) FROM uploads") == 0 &&
			p.count("SELECT count(*) FROM transfers WHERE state = 'active'") == 0 {
			return
		}
		time.Sleep(time.Second)
	}
	p.t.Fatalf("something is still on its way: %q, %d uploads", p.list(), p.count("SELECT count(*) FROM uploads"))
}

// wantServer compares everything at the server, without what is in the trash: that comes with "trash: " in front, by its old path.
func (p *programs) wantServer(what string, want map[string]string) {
	p.t.Helper()
	got := map[string]string{}
	p.files.mu.Lock()
	defer p.files.mu.Unlock()
	v := p.files.servers[there]
	for path, d := range v.files {
		if isInTrash(path) {
			names := slices.DeleteFunc(strings.Split(path, "/"), func(name string) bool { return IsTrash(name) || operation.MatchString(name) })
			got["trash: "+strings.Join(names, "/")] = d.text
		} else {
			got[path] = d.text
		}
	}
	for path := range v.folders {
		if path != "" && !isInTrash(path) {
			got[path+"/"] = ""
		}
	}
	for path, text := range want {
		if _, isThere := got[path]; !isThere || got[path] != text {
			p.t.Errorf("%s: the server has %q, want %q", what, got, want)
			return
		}
	}
	if len(got) != len(want) {
		p.t.Errorf("%s: the server has %q, want %q", what, got, want)
	}
}

// wantList compares the changes.
func (p *programs) wantList(what string, want ...string) {
	p.t.Helper()
	if got := p.list(); !slices.Equal(got, want) {
		p.t.Errorf("%s: the changes are %q, want %q", what, got, want)
	}
}

// tidy makes sure that nothing is left over: no file in the spool without a change, no temporary file at the server, no broken promise.
func (p *programs) tidyAtLast(t *testing.T) {
	t.Helper()
	synctest.Wait() // what the last step has reported can still be on its way to the volumes, and they delete what nobody needs
	p.clean(t)
	if n := p.count(`SELECT count(*) FROM versions WHERE n NOT IN (SELECT fetched FROM changes UNION ALL SELECT whole FROM changes UNION ALL SELECT next FROM changes
		UNION ALL SELECT version FROM uploads)`); n != 0 {
		t.Errorf("%d versions stay in the spool, and nobody needs them", n)
	}
	p.files.mu.Lock()
	defer p.files.mu.Unlock()
	for path := range p.files.servers[there].files {
		if strings.Contains(path, ".partial") {
			t.Errorf("left at the server: %s", path)
		}
	}
	if n := len(p.files.servers[wire.SpoolID].files); n > 0 {
		var needed int
		if err := p.db.Read(context.Background(), func(tx *sql.Tx) error { return tx.QueryRow("SELECT count(*) FROM versions").Scan(&needed) }); err != nil || n > needed {
			t.Errorf("%d files in the spool, and %d are needed (%v)", n, needed, err)
		}
	}
}

// conflictName is the name of the first conflict at this moment.
func conflictName(name string) string { return changes.ConflictName(name, time.Now(), 1) }

// work returns the transfer of the volume of this hour.
func (p *programs) work() wire.Transfer {
	p.t.Helper()
	all, err := p.List(p.t.Context())
	if err != nil {
		p.t.Fatal(err)
	}
	for _, t := range all {
		if t.Volume != nil {
			return t
		}
	}
	p.t.Fatal("there is no transfer for the volume")
	return wire.Transfer{}
}
