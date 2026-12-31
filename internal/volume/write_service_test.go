package volume

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/testspool"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A front gets a view in which programs can write only for a volume that allows it, in an engine that can do it. At the end of the engine,
// programs have a moment to close their files before the folder goes.
func TestWriteServiceView(t *testing.T) {
	t.Parallel()
	c := newServiceComputer(t)
	server := newCoreServer()
	server.put("a.txt", "a")
	steps := newWriteSteps(t, server)
	steps.db = c.db
	c.cfg.Files, c.cfg.Writing = server, steps.writing()
	c.open(t)
	v := c.create(t, wire.NewVolume{Name: "NAS"})
	c.mount(t, v.ID)
	viewOf := func() View {
		c.front.mu.Lock()
		defer c.front.mu.Unlock()
		return c.front.mounts[len(c.front.mounts)-1].view
	}
	if _, isWritable := viewOf().(Writable); isWritable {
		t.Error("programs can write in a volume that is read-only")
	}
	if _, err := c.s.Unmount(t.Context(), v.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := c.s.Change(t.Context(), v.ID, wire.VolumeChange{ReadOnly: new(false)}); err != nil {
		t.Fatal(err)
	}
	c.mount(t, v.ID)
	w, isWritable := viewOf().(Writable)
	if !isWritable {
		t.Fatal("programs cannot write in the volume")
	}
	f, err := w.Create(t.Context(), w.Root(), "new.txt", Access{Write: true, Empty: true}, Program{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.Write(t.Context(), []byte("new"), 0); err != nil {
		t.Fatal(err)
	}
	if w.Space(t.Context()); c.get(t, v.ID).Space == nil {
		t.Error("the volume does not know how much room there is")
	}
	isClosed := make(chan bool, 1)
	c.front.change(func(front *serviceFront) {
		front.unmount = func() error {
			c.s.common.mu.Lock()
			defer c.s.common.mu.Unlock()
			isWritten := false
			for _, e := range c.s.common.writes.edits {
				isWritten = isWritten || e.row.Next != 0
			}
			isClosed <- !isWritten
			return nil
		}
	})
	go func() {
		for { // until the engine ends
			f, err := w.OpenFor(t.Context(), Node{Kind: wire.File, Path: "a.txt"}, Access{Write: true}, Program{})
			if wire.CodeOf(err) == wire.CodeEngineStopping && err != nil {
				break
			}
			if err == nil {
				f.Close()
			}
			time.Sleep(time.Millisecond)
		}
		if err := f.Flush(); err != nil {
			t.Error(err)
		}
		f.Close()
	}()
	if err := c.s.Close(t.Context()); err != nil {
		t.Error(err)
	}
	if !<-isClosed {
		t.Error("the folder went while a program was writing")
	}
	if rows := steps.rows(); len(rows) != 1 || rows[0] != "settling new.txt" {
		t.Errorf("the changes are %q", rows)
	}
}

// Programs can save in a volume if the user wants that, and only where an old version can be kept. The user can change that while nothing is
// mounted, and it is still so after a restart.
func TestWriteServiceChoice(t *testing.T) {
	t.Parallel()
	c := newServiceComputer(t)
	server := newCoreServer()
	c.cfg.Files, c.cfg.Writing = server, newWriteSteps(t, server).writing()
	c.cfg.Writing.MayWrite = func(at wire.Location) error {
		if at.Connection == "c_bucket" {
			return wire.Errorf(wire.CodeCannotWrite, "no old version can be kept")
		}
		return nil
	}
	c.open(t)
	if _, err := c.s.Create(t.Context(), wire.NewVolume{Connection: "c_bucket", Name: "bucket"}); !isCode(err, wire.CodeCannotWrite) {
		t.Errorf("a volume for writing over a bucket: %v", err)
	}
	if all, _ := c.s.List(t.Context()); len(all) != 0 || mode(c.cfg.Folder+"/bucket") != none {
		t.Errorf("a volume that was refused has left %+v", all)
	}
	bucket := c.create(t, wire.NewVolume{Connection: "c_bucket"})
	if _, err := c.s.Change(t.Context(), bucket.ID, wire.VolumeChange{ReadOnly: new(false)}); !isCode(err, wire.CodeCannotWrite) || !c.get(t, bucket.ID).ReadOnly {
		t.Errorf("a bucket in which programs can save afterwards: %v", err)
	}
	if _, err := c.s.Change(t.Context(), bucket.ID, wire.VolumeChange{ReadOnly: new(true)}); err != nil {
		t.Errorf("a bucket in which programs can only read, as before: %v", err)
	}

	v, err := c.s.Create(t.Context(), wire.NewVolume{Connection: "c_NAS"})
	if err != nil || v.ReadOnly {
		t.Fatalf("a volume for writing: %+v, %v", v, err)
	}
	later := c.create(t, wire.NewVolume{Connection: "c_NAS", Name: "later"})
	if now, err := c.s.Change(t.Context(), later.ID, wire.VolumeChange{ReadOnly: new(false)}); err != nil || now.ReadOnly {
		t.Errorf("programs shall save there from now on: %+v, %v", now, err)
	}
	c.mount(t, v.ID)
	if _, err := c.s.Change(t.Context(), v.ID, wire.VolumeChange{ReadOnly: new(true)}); !isCode(err, wire.CodeInUse) {
		t.Errorf("a change while it is mounted: %v", err)
	}
	if now, err := c.s.Change(t.Context(), v.ID, wire.VolumeChange{ReadOnly: new(false), AtStart: new(true)}); err != nil || now.ReadOnly || !now.AtStart {
		t.Errorf("a change of something else while it is mounted: %+v, %v", now, err)
	}
	if err := c.s.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	c.open(t)
	for _, id := range []string{v.ID, later.ID} {
		if now := c.get(t, id); now.ReadOnly {
			t.Errorf("after a restart, programs can only read in %s", now.Name)
		}
	}
	if now := c.get(t, bucket.ID); !now.ReadOnly {
		t.Error("after a restart, programs can write into a bucket")
	}
	if err := c.s.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// What people do with a file that was not sent, programs see at once, and people hear of what programs do.
func TestWriteServiceWithPeople(t *testing.T) {
	t.Parallel()
	c := newServiceComputer(t)
	server := newCoreServer()
	steps := newWriteSteps(t, server)
	steps.db = c.db
	c.cfg.Files, c.cfg.Writing = server, steps.writing()
	c.open(t)
	defer c.s.Close(t.Context())
	w := NewWritable(c.s.common, c.s.cfg.Writing, "v_1", wire.Location{Connection: "c_1"}, func(name string) string { return name }, func(string) {})
	changed, removed := make(chan wire.Change, 100), make(chan string, 100)
	hears := func() (one wire.Change) {
		t.Helper()
		select {
		case one = <-changed:
		case <-time.After(30 * time.Second):
			t.Fatal("people hear nothing")
		}
		return one
	}
	u := c.s.Unsent()
	u.Subscribe(func(one wire.Change) { changed <- one }, func(id string) { removed <- id })

	f, err := w.Create(t.Context(), w.Root(), "a.txt", Access{Write: true, Empty: true}, program(1))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.Write(t.Context(), []byte("text"), 0); err != nil {
		t.Fatal(err)
	}
	if one := hears(); one.Path != "a.txt" || one.State != wire.ChangeOpen {
		t.Errorf("people hear of %+v", one)
	}
	if err := f.Flush(); err != nil {
		t.Fatal(err)
	}
	f.Close()
	one := hears()
	for one.State == wire.ChangeOpen {
		one = hears()
	}
	one, err = u.Retry(t.Context(), one.ID, wire.RetryChange{Path: "b.txt"})
	if err != nil {
		t.Fatal(err)
	}
	_, atOld := w.Look(t.Context(), w.Root(), "a.txt")
	b, atNew := w.Look(t.Context(), w.Root(), "b.txt")
	if !isCode(atOld, wire.CodePathNotFound) || atNew != nil {
		t.Errorf("after another place: %v, %v", atOld, atNew)
	}
	reader, err := w.OpenFor(t.Context(), b, Access{}, program(2))
	if err != nil {
		t.Fatal(err)
	}
	if err := u.GiveUp(t.Context(), one.ID, one.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Look(t.Context(), w.Root(), "b.txt"); !isCode(err, wire.CodePathNotFound) {
		t.Errorf("a file that was given up: %v", err)
	}
	select {
	case id := <-removed:
		if id != one.ID {
			t.Errorf("people hear that %s has gone, and not %s", id, one.ID)
		}
	case <-time.After(30 * time.Second):
		t.Error("people do not hear that it has gone")
	}
	// Whoever reads it goes on, and the file of the spool goes with the last one.
	text := make([]byte, 4)
	if n, err := reader.ReadAt(t.Context(), text, 0); n != 4 || string(text) != "text" {
		t.Errorf("whoever has it open reads %q: %v", text, err)
	}
	if len(steps.spool.Files()) != 1 {
		t.Errorf("the spool has %v", steps.spool.Files())
	}
	reader.Close()
	if left := steps.spool.Files(); len(left) != 0 {
		t.Errorf("the spool still has %v", left)
	}
}

// A disk can have a lot of room, and for filebridge it is full. Programs hear only that no space is left, so the folder says why.
func TestWriteServiceWithoutRoom(t *testing.T) {
	t.Parallel()
	c := newServiceComputer(t)
	server := newCoreServer()
	steps := newWriteSteps(t, server)
	steps.db = c.db
	c.cfg.Files, c.cfg.Writing = server, steps.writing()
	c.open(t)
	defer c.s.Close(t.Context())
	news := make(chan wire.Volume, 100)
	c.s.Subscribe(func(v wire.Volume) { news <- v }, func(string) {})
	other, err := steps.spool.Make(1000)
	if err == nil {
		_, err = other.WriteAt([]byte("0123456789"), 0)
	}
	if err != nil {
		t.Fatal(err)
	}
	other.Close()
	room := func(bytes int64) { steps.spool.Set(func(s *testspool.Spool) { s.Most = bytes }) }
	warns := func(v wire.Volume) bool { return slices.Contains(v.Warnings, noRoomText) }
	room(10)
	reads := c.create(t, wire.NewVolume{Connection: "c_1", Name: "reads"})
	saves, err := c.s.Create(t.Context(), wire.NewVolume{Connection: "c_1", Name: "saves"})
	if err != nil {
		t.Fatal(err)
	}
	c.mount(t, reads.ID)
	c.mount(t, saves.ID)
	if warns(c.get(t, reads.ID)) || !warns(c.get(t, saves.ID)) {
		t.Errorf("without room: %q and %q", c.get(t, reads.ID).Warnings, c.get(t, saves.ID).Warnings)
	}

	// The clients hear of it after the next step of any program.
	until := func(want bool) {
		t.Helper()
		for limit := time.After(30 * time.Second); ; {
			select {
			case v := <-news:
				if v.ID == saves.ID && v.State != wire.VolumeStarting && warns(v) == want {
					return
				}
			case <-limit:
				t.Fatalf("nobody hears that this is so: %v", want)
			}
		}
	}
	until(true)
	w := NewWritable(c.s.common, c.s.cfg.Writing, saves.ID, wire.Location{Connection: "c_1"}, func(name string) string { return name }, func(string) {})
	save := func(name string) {
		t.Helper()
		f, err := w.Create(t.Context(), w.Root(), name, Access{Write: true, Empty: true}, program(1))
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := f.Write(t.Context(), []byte("text"), 0); err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
	room(1000)
	save("a.txt")
	until(false)
	room(14) // and after a look of any client, all of them do
	c.get(t, saves.ID)
	until(true)
	room(1000)
	c.get(t, saves.ID)
	until(false)
	room(18)
	save("b.txt")
	until(true)

	// What was deleted goes as soon as a program needs the room, so it can save, but not while somebody has it open.
	var version int64
	err = c.db.Write(context.Background(), func(tx *sql.Tx) error {
		a, _, err := changes.At(tx, wire.Location{Connection: "c_1", Path: "a.txt"})
		if err == nil {
			version = a.Whole
			_, _, err = changes.Remove(tx, a.N, 0, time.Now().Add(time.Minute))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	f, err := steps.spool.Open(version)
	if err != nil {
		t.Fatal(err)
	}
	if !warns(c.get(t, saves.ID)) {
		t.Error("nothing gives room, and nobody hears of it")
	}
	f.Close()
	if warns(c.get(t, saves.ID)) {
		t.Error("it says that nothing can be saved")
	}
}

// limitedFront is one with which programs can only read, and an unmount ends what they have open, as on a Mac.
type limitedFront struct{ *serviceFront }

func (limitedFront) MayWrite() error    { return wire.Errorf(wire.CodeCannotWrite, "only to read here") }
func (limitedFront) ClosesFiles() bool  { return true }
func (limitedFront) MakesFolders() bool { return true }

// Where the front cannot write, nobody gets a volume for that, and nobody has to unmount one to hear it.
func TestServiceWithAFrontThatOnlyReads(t *testing.T) {
	c := newServiceComputer(t)
	c.cfg.Front = limitedFront{c.front}
	c.open(t)
	wantRefusal := func(what string, err error) {
		t.Helper()
		e, ok := errors.AsType[*wire.Error](err)
		if !ok || e.Code != wire.CodeCannotWrite || e.Message != "only to read here" || e.Details == nil || e.Details.Field != "read_only" {
			t.Errorf("%s: %v", what, err)
		}
	}
	_, err := c.s.Create(t.Context(), wire.NewVolume{Connection: "c_NAS", Name: "saves"})
	wantRefusal("a new one", err)
	v := c.create(t, wire.NewVolume{Name: "NAS"})
	no := false
	for range 2 {
		_, err = c.s.Change(t.Context(), v.ID, wire.VolumeChange{ReadOnly: &no})
		wantRefusal("a change", err)
		c.mount(t, v.ID) // and once more while it is on
	}
	if all, _ := c.s.List(t.Context()); len(all) != 1 || !all[0].ReadOnly {
		t.Errorf("there are %+v", all)
	}
	if err := c.front.mounts[len(c.front.mounts)-1].Unmount(true); err != nil {
		t.Fatal(err)
	}
	if now := c.until(t, v.ID, wire.VolumeOff); now.Reason == nil || !strings.Contains(now.Reason.Message, "or macOS has") {
		t.Errorf("somebody else, or the system, has unmounted it: %+v", now.Reason)
	}
}

// closingFront is one with which programs can save, and an unmount ends what they have open.
type closingFront struct{ limitedFront }

func (closingFront) MayWrite() error { return nil }

// The engine ends while a program saves. Where an unmount leaves a program its files, whoever begins just then hears it at once, and the unmount comes after the
// others. Where it ends them, the front gives the program time to finish, and until then the core takes what it writes.
func TestServiceEndsWhileAProgramSaves(t *testing.T) {
	for _, closesFiles := range []bool{false, true} {
		t.Run(fmt.Sprint("closes files: ", closesFiles), func(t *testing.T) {
			c, server := newServiceComputer(t), newCoreServer()
			steps := newWriteSteps(t, server)
			steps.db = c.db
			c.cfg.Files, c.cfg.Writing = server, steps.writing()
			if closesFiles {
				c.cfg.Front = closingFront{limitedFront{c.front}}
			}
			c.open(t)
			v, err := c.s.Create(t.Context(), wire.NewVolume{Connection: "c_1", Name: "saves"})
			if err != nil {
				t.Fatal(err)
			}
			c.mount(t, v.ID)
			w := c.front.mounted()["saves"].view.(Writable)
			tried := make(chan error, 1)
			c.front.change(func(f *serviceFront) {
				f.unmount = func() error {
					f, err := w.Create(context.Background(), w.Root(), "letter", Access{Write: true, IsNew: true}, program(1))
					if err == nil {
						_, _, err = f.Write(context.Background(), []byte("text"), 0)
						f.Close()
					}
					tried <- err
					return nil
				}
			})
			if err := c.s.Close(context.Background()); err != nil {
				t.Error(err)
			}
			if err := <-tried; (err == nil) != closesFiles || err != nil && wire.CodeOf(err) != wire.CodeEngineStopping {
				t.Errorf("while the folder goes, a program hears %v", err)
			}
		})
	}
}
