package volume

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// At the end of the engine, all volumes go at once, also those that programs use, and nothing comes back that was not to.
func TestServiceClose(t *testing.T) {
	c := newServiceComputer(t)
	c.open(t)
	used, coming, off := c.create(t, wire.NewVolume{Name: "used"}), c.create(t, wire.NewVolume{Name: "coming"}), c.create(t, wire.NewVolume{Name: "off"})
	c.mount(t, used.ID)
	view := c.front.mounted()["used"].view
	c.front.users = []wire.Program{{PID: 1, Name: "cat"}}
	isComing, goOn := make(chan struct{}), make(chan struct{})
	c.front.before = func(Mount) { close(isComing); <-goOn }
	ended := make(chan error, 1)
	go func() { _, err := c.s.Mount(t.Context(), coming.ID); ended <- err }()
	<-isComing
	closed := make(chan error, 1)
	go func() { closed <- c.s.Close(t.Context()) }()
	c.until(t, used.ID, wire.VolumeOff) // without waiting for the other one
	close(goOn)
	if err := <-closed; err != nil {
		t.Error(err)
	}
	<-ended
	if now := c.front.mounted(); len(now) != 0 {
		t.Errorf("still mounted: %+v", now)
	}
	for _, v := range []wire.Volume{used, coming, off} {
		if c.isMounted(t, v.ID) {
			t.Errorf("%s would come back with the next engine", v.Name)
		}
	}
	for what, err := range map[string]error{
		"mount":  func() error { _, err := c.s.Mount(t.Context(), off.ID); return err }(),
		"remove": c.s.Remove(t.Context(), off.ID),
		"create": func() error {
			_, err := c.s.Create(t.Context(), wire.NewVolume{Connection: "c_NAS", Name: "late", ReadOnly: true})
			return err
		}(),
	} {
		if wire.CodeOf(err) != wire.CodeEngineStopping {
			t.Errorf("%s after the end: %v", what, err)
		}
	}
	// Whoever still has the folder open hears that it is over, and not that the server is away.
	if _, err := view.List(t.Context(), view.Root()); wire.CodeOf(err) != wire.CodeEngineStopping {
		t.Errorf("a program that still looks there: %v", err)
	}
	// A program still has a file open, so the front has not ended. If the engine cannot end because of that, the next one needs its number.
	if got := readRecord(c.cfg.Mounts); len(got.Mounts) != 2 {
		t.Errorf("written down: %+v", got)
	}
}

// A mount that the system does not let go must not hold up the end of the engine.
func TestServiceCloseInTime(t *testing.T) {
	c := newServiceComputer(t)
	c.open(t)
	v := c.create(t, wire.NewVolume{})
	c.mount(t, v.ID)
	isComing := make(chan struct{})
	c.front.before = func(Mount) { close(isComing); select {} }
	other := c.create(t, wire.NewVolume{Name: "hangs"})
	go func() { _, _ = c.s.Mount(t.Context(), other.ID) }()
	<-isComing // which is later than the state says
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := c.s.Close(ctx); err == nil {
		t.Error("nobody says that something is left")
	}
	c.until(t, v.ID, wire.VolumeOff)
}

// A mount that comes too late would stay after the engine.
func TestServiceNoMountAfterTheEnd(t *testing.T) {
	c := newServiceComputer(t)
	isChecked, goOn := make(chan struct{}, 10), make(chan struct{})
	c.cfg.MayUse = func(context.Context, string) error { isChecked <- struct{}{}; <-goOn; return nil }
	go func() { goOn <- struct{}{} }() // the check for the new volume
	c.open(t)
	v := c.create(t, wire.NewVolume{})
	<-isChecked
	ended := make(chan error, 1)
	go func() { _, err := c.s.Mount(t.Context(), v.ID); ended <- err }()
	<-isChecked
	closed := make(chan error, 1)
	go func() { closed <- c.s.Close(t.Context()) }()
	for isClosed := false; !isClosed; time.Sleep(time.Millisecond) {
		c.s.mu.Lock()
		isClosed = c.s.isClosed
		c.s.mu.Unlock()
	}
	close(goOn)
	if err := <-ended; wire.CodeOf(err) != wire.CodeEngineStopping || len(c.front.mounts) != 0 {
		t.Errorf("got %v, with %d mounts", err, len(c.front.mounts))
	}
	if err := <-closed; err != nil {
		t.Error(err)
	}
}

func TestServiceForgetsAConnection(t *testing.T) {
	c := newServiceComputer(t)
	c.open(t)
	one, two, other := c.create(t, wire.NewVolume{Name: "b"}), c.create(t, wire.NewVolume{Name: "a"}), c.create(t, wire.NewVolume{Connection: "c_other"})
	of, err := c.s.Of("c_NAS")
	if err != nil || len(of) != 2 || of[0].ID != two.ID || of[1].ID != one.ID {
		t.Errorf("the volumes of the connection are %+v, %v", of, err)
	}
	c.mount(t, one.ID) // it can have come back while the connection was being deleted
	if err := c.s.Forget(t.Context(), "c_NAS"); err != nil || mode(one.Place) != none || mode(two.Place) != none || len(c.front.mounted()) != 0 {
		t.Errorf("forgotten: %v; the folders have the modes %o and %o", err, mode(one.Place), mode(two.Place))
	}
	if all, _ := c.s.List(t.Context()); len(all) != 1 || all[0].ID != other.ID {
		t.Errorf("left are %+v", all)
	}
}

// What the front cannot take away is a warning, and nobody waits long for it.
func TestCleanUp(t *testing.T) {
	c := newServiceComputer(t)
	c.open(t)
	ids := map[string]string{}
	for _, name := range []string{"dead", "stuck", "refused", "alive", "off"} {
		v := c.create(t, wire.NewVolume{Name: name})
		if ids[name] = v.ID; name != "off" {
			c.mount(t, v.ID)
		}
	}
	c.crash(t)
	c.start(t)
	c.front.cleanUp = func(place string, _ uint32) error {
		switch filepath.Base(place) {
		case "stuck":
			select {}
		case "refused":
			return errors.New("operation not permitted")
		case "alive":
			return wire.Errorf(wire.CodeInUse, "another engine")
		case "off": // it had been given up, and has come all the same
			return errors.New("busy")
		}
		return nil
	}
	start := time.Now()
	left, err := CleanUp(t.Context(), c.db, c.cfg.Mounts, c.front)
	if took := time.Since(start); took < placeLimit || took > 5*placeLimit {
		t.Errorf("it took %v", took)
	}
	if err != nil || len(left) != 3 || !strings.Contains(left[ids["stuck"]].Warning, "“stuck”") || !strings.Contains(left[ids["refused"]].Warning, "operation not permitted") ||
		!strings.Contains(left[ids["off"]].Warning, "busy") {
		t.Errorf("got %+v, %v", left, err)
	}
}

// What the user has turned off stays off, also if it was mounted when the engine crashed and could not come back.
func TestServiceTurnedOffAfterACrash(t *testing.T) {
	c := newServiceComputer(t)
	c.open(t)
	v, other := c.create(t, wire.NewVolume{}), c.create(t, wire.NewVolume{Name: "at each start", AtStart: true})
	c.mount(t, v.ID)
	c.mount(t, other.ID)
	c.crash(t)
	c.start(t)
	c.front.problem = wire.Errorf(wire.CodeMountUnavailable, "without fuse3")
	c.open(t)
	c.until(t, v.ID, wire.VolumeOff)
	c.until(t, other.ID, wire.VolumeOff)
	no := false
	// If only a part of the change could be written down, the engine and its database would say different things.
	refuses := func(statement string) {
		t.Helper()
		if err := c.db.Write(t.Context(), func(tx *sql.Tx) error { _, err := tx.Exec(statement); return err }); err != nil {
			t.Fatal(err)
		}
	}
	refuses("CREATE TRIGGER full BEFORE UPDATE OF mounted ON volumes WHEN new.mounted < old.mounted BEGIN SELECT raise(ABORT, 'the disk is full'); END")
	if _, err := c.s.Change(t.Context(), other.ID, wire.VolumeChange{AtStart: &no}); err == nil || !c.get(t, other.ID).AtStart || !c.isMounted(t, other.ID) {
		t.Errorf("a full disk: %v, %+v", err, c.get(t, other.ID))
	}
	if rows, err := readRows(t.Context(), c.db, "WHERE at_start = 1"); err != nil || len(rows) != 1 {
		t.Errorf("the database has %+v, %v", rows, err)
	}
	refuses("DROP TRIGGER full")
	if now, err := c.s.Change(t.Context(), other.ID, wire.VolumeChange{AtStart: &no}); err != nil || now.AtStart || c.isMounted(t, other.ID) {
		t.Errorf("not at each start any more: %+v, %v", now, err)
	}
	// As long as the dead folder is there, nobody may say that it is unmounted, and the next start has to know of it.
	c.front.cleanUp = func(place string, _ uint32) error { return errors.New("not permitted") }
	if _, err := c.s.Unmount(t.Context(), v.ID, false); err == nil || !c.isMounted(t, v.ID) {
		t.Errorf("a dead folder that stays: %v", err)
	}
	next := filepath.Join(c.home, "next")
	if _, err := c.s.Change(t.Context(), v.ID, wire.VolumeChange{Place: &next}); err == nil || c.get(t, v.ID).Place != v.Place {
		t.Errorf("it gets another place: %v", err)
	}
	if err := c.s.Remove(t.Context(), v.ID); err == nil {
		t.Error("it is removed, and nobody knows of the dead folder any more")
	}
	// What another engine shows there is not dead, and no part of this volume.
	c.front.cleanUp = func(string, uint32) error { return wire.Errorf(wire.CodeInUse, "alive") }
	if now, err := c.s.Unmount(t.Context(), v.ID, false); err != nil || now.State != wire.VolumeOff || c.isMounted(t, v.ID) {
		t.Errorf("turned off: %+v, %v", now, err)
	}
	if err := c.s.Close(t.Context()); err != nil {
		t.Error(err)
	}
	c.crash(t)
	c.start(t)
	c.open(t)
	for _, id := range []string{v.ID, other.ID} {
		started, err := c.s.take(t.Context(), id) // when the start has done with it
		if err != nil {
			t.Fatal(err)
		}
		started.free()
		if now := c.get(t, id); now.State != wire.VolumeOff {
			t.Errorf("the user has turned it off, and it is back: %+v", now)
		}
	}
}

// What the start could not take away is a warning, for as long as it is there.
func TestServiceWarnsOfWhatIsLeft(t *testing.T) {
	c := newServiceComputer(t)
	c.open(t)
	mounted, off, stays := c.create(t, wire.NewVolume{Name: "a", AtStart: true}), c.create(t, wire.NewVolume{Name: "b"}), c.create(t, wire.NewVolume{Name: "c"})
	c.crash(t)
	c.start(t)
	c.cfg.Left = map[string]Leftover{mounted.ID: {"a is left", 41}, off.ID: {"b is left", 42}, stays.ID: {"c is left", 0}}
	c.front.cleanUp = func(place string, _ uint32) error {
		if place == stays.Place {
			return errors.New("not permitted")
		}
		return nil
	}
	c.open(t)
	c.until(t, mounted.ID, wire.VolumeOn)
	if got := c.s.Warnings(); !slices.Equal(got, []string{"b is left", "c is left"}) {
		t.Errorf("after the mount of a: %q", got)
	}
	if _, err := c.s.Unmount(t.Context(), off.ID, false); err != nil {
		t.Error(err)
	}
	if _, err := c.s.Unmount(t.Context(), stays.ID, false); err == nil {
		t.Error("nobody says that the folder of c is still there")
	}
	if got := c.s.Warnings(); !slices.Equal(got, []string{"c is left"}) {
		t.Errorf("after b was turned off: %q", got)
	}
}

// The reason is about the old place, and the user has done what it says.
func TestServiceAnotherPlaceHasNoReason(t *testing.T) {
	c := newServiceComputer(t)
	c.open(t)
	old, next := filepath.Join(c.home, "old"), filepath.Join(c.home, "next")
	if err := os.Mkdir(old, 0o700); err != nil {
		t.Fatal(err)
	}
	v := c.create(t, wire.NewVolume{Place: old, AtStart: true})
	if err := os.WriteFile(filepath.Join(old, "a"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c.crash(t)
	c.start(t)
	c.open(t)
	if now := c.until(t, v.ID, wire.VolumeOff); now.Reason == nil || len(c.s.Warnings()) != 1 {
		t.Fatalf("with a file in its folder: %+v, %q", now, c.s.Warnings())
	}
	name := "other"
	if now, err := c.s.Change(t.Context(), v.ID, wire.VolumeChange{Name: &name}); err != nil || now.Reason == nil {
		t.Errorf("another name does not help: %+v, %v", now, err)
	}
	if now, err := c.s.Change(t.Context(), v.ID, wire.VolumeChange{Place: &next}); err != nil || now.Place != next || now.Reason != nil || len(c.s.Warnings()) != 0 {
		t.Errorf("at another place: %+v, %v, %q", now, err, c.s.Warnings())
	}
}

// The kernel gives a number again as soon as a mount has gone, and the old front can hear of its end after that.
func TestOldMountEndsAfterTheNextOne(t *testing.T) {
	f := &fronts{}
	if err := errors.Join(f.add("v_other", 49), f.add("v_old", 50), f.add("v_new", 50), f.add("v_new", 50), f.remove("v_old", 50), f.remove("v_new", 50)); err != nil {
		t.Fatal(err)
	}
	if want := []recorded{{"v_other", 49}, {"v_new", 50}}; !slices.Equal(f.all, want) {
		t.Errorf("written down are %v, want %v", f.all, want)
	}
	if err := errors.Join(f.remove("v_new", 50), f.remove("v_new", 50), f.remove("v_other", 49)); err != nil || len(f.all) != 0 {
		t.Errorf("written down are %v, %v", f.all, err)
	}
}

// The numbers of the last engine belong to somebody else some time. After its clean-up, nobody may take them for ours.
func TestServiceForgetsTheLastEngine(t *testing.T) {
	c := newServiceComputer(t)
	last := thisEngine()
	if last.PID == 0 {
		t.Skip("this system does not say which process this is")
	}
	last.PID++
	if err := writeRecord(c.cfg.Mounts, record{last, []recorded{{"v_1", 41}}}); err != nil {
		t.Fatal(err)
	}
	c.open(t)
	if got := readRecord(c.cfg.Mounts); len(got.Mounts) != 0 {
		t.Errorf("still written down: %+v", got)
	}
}

// TestMain gives the tests a folder that looks like /proc if the system has none, such as macOS. It is one for all of them: they run side by
// side, and the end of one must not take it away from the others.
func TestMain(m *testing.M) {
	os.Exit(func() int {
		if thisEngine() == (engine{}) {
			folder, err := os.MkdirTemp("", "filebridge-processes-")
			if err == nil {
				defer os.RemoveAll(folder)
				err = errors.Join(writeProcess(folder, bootID, "this boot\n"), writeProcess(folder, fmt.Sprintf("%d/stat", os.Getpid()), statOf(os.Getpid(), "1234")))
			}
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			processes.Store(&folder)
		}
		return m.Run()
	}())
}

const bootID = "sys/kernel/random/boot_id"

func writeProcess(folder, name, content string) error {
	path := filepath.Join(folder, name)
	return errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(content), 0o600))
}

// fakeProcesses makes such a folder for a test that runs alone.
func fakeProcesses(t *testing.T, boot string) (write func(name, content string)) {
	t.Helper()
	folder, before := t.TempDir(), processes.Load()
	processes.Store(&folder)
	t.Cleanup(func() { processes.Store(before) })
	write = func(name, content string) {
		t.Helper()
		if err := writeProcess(folder, name, content); err != nil {
			t.Fatal(err)
		}
	}
	write(bootID, boot+"\n")
	return write
}

func statOf(pid int, started string) string {
	return fmt.Sprintf("%d (a) b (c) S 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 %s 20 21\n", pid, started)
}

const (
	quiet   = "Name:\tfilebridge\nSigQ:\t1/2\nSigPnd:\t0000000000000000\nShdPnd:\t0000000000000100\n"
	hanging = "Name:\tfilebridge\nSigQ:\t1/2\nSigPnd:\t0000000000000100\nShdPnd:\t0000000000000100\n"
)

// Only an engine that was killed and cannot end may lose its mounts. The number of a mount and that of a process belong to somebody
// else some time.
func TestFreeDead(t *testing.T) {
	r := record{engine{Boot: "boot", PID: 77, Started: "1234"}, []recorded{{"v_1", 41}, {"v_2", 42}}}
	for _, test := range []struct {
		name, boot, started string
		threads             []string
		record              record
		want                bool
	}{
		{"one thread waits", "boot", "1234", []string{quiet, hanging}, r, true},
		{"it lives", "boot", "1234", []string{quiet, quiet}, r, false},
		{"another process has its id", "boot", "9999", []string{hanging}, r, false},
		{"the computer was started again", "later", "1234", []string{hanging}, r, false},
		{"it has ended", "boot", "", nil, r, false},
		{"it has no mounts", "boot", "1234", []string{hanging}, record{r.engine, nil}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			write := fakeProcesses(t, "boot")
			mounts := filepath.Join(t.TempDir(), "mounts.json")
			if err := writeRecord(mounts, test.record); err != nil {
				t.Fatal(err)
			}
			write(bootID, test.boot)
			if test.started != "" {
				write("77/stat", statOf(77, test.started))
			}
			for i, status := range test.threads {
				write(fmt.Sprintf("77/task/%d/status", 77+i), status)
			}
			front := newServiceFront()
			if got := FreeDead(mounts, front); got != test.want || test.want != slices.Equal(front.aborted, []uint32{41, 42}) {
				t.Errorf("got %v, and the end of %v", got, front.aborted)
			}
		})
	}
	front := newServiceFront()
	broken := filepath.Join(t.TempDir(), "mounts.json")
	if err := os.WriteFile(broken, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{broken, broken + ".not.there"} {
		if FreeDead(file, front) || len(front.aborted) > 0 {
			t.Error("a file that nobody can read has ended something")
		}
	}
}

// This process is one that lives, with the real numbers of the system.
func TestThisEngine(t *testing.T) {
	me := thisEngine()
	if me.PID == 0 {
		t.Skip("this system does not say which process this is")
	}
	if me.PID != os.Getpid() || me.Boot == "" || me.Started != startOf(os.Getpid()) || me.isEnding() {
		t.Errorf("got %+v, ending: %v", me, me.isEnding())
	}
}

// A core that warns all the time, and a program that asks for the room each millisecond, must not fill the event streams.
func TestServiceEvents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		running, stop := context.WithCancel(t.Context())
		defer stop()
		gates := &serviceGates{shut: map[string]*wire.ErrorPayload{}}
		s := &Service{cfg: Config{Gates: gates}, running: running, stop: stop, volumes: map[string]*volume{}}
		v := newVolume(row{id: "v_1", name: "NAS"})
		v.live = &live{}
		s.volumes[v.id] = v
		var mu sync.Mutex
		var got []wire.Volume
		var removed []string
		s.Subscribe(func(v wire.Volume) { mu.Lock(); defer mu.Unlock(); got = append(got, v) },
			func(id string) { mu.Lock(); defer mu.Unlock(); removed = append(removed, id) })
		for i := range 2000 {
			s.warn(v, fmt.Sprint(i%100))
			time.Sleep(time.Millisecond)
		}
		time.Sleep(time.Second)
		mu.Lock()
		if len(got) < 8 || len(got) > 10 {
			t.Errorf("%d events in two seconds", len(got))
		}
		if last := got[len(got)-1]; len(last.Warnings) != mostWarnings || last.Warnings[mostWarnings-1] != "99" {
			t.Errorf("the last event has the warnings %q", last.Warnings)
		}
		before := len(got)
		mu.Unlock()
		s.warn(v, "99") // is no news
		time.Sleep(time.Second)
		w := &watched{fullView{}, s, v}
		for range 1000 {
			w.Space(t.Context())
			time.Sleep(time.Millisecond)
		}
		mu.Lock()
		if len(got) != before+1 || got[before].Space == nil || *got[before].Space.Free != 7 {
			t.Errorf("%d events for the same room", len(got)-before)
		}
		mu.Unlock()
		s.mu.Lock()
		delete(s.volumes, v.id)
		s.announce(v.id)
		s.mu.Unlock()
		time.Sleep(time.Second)
		mu.Lock()
		defer mu.Unlock()
		if !slices.Equal(removed, []string{"v_1"}) {
			t.Errorf("removed: %q", removed)
		}
	})
}

type fullView struct{ View }

func (fullView) Space(context.Context) wire.Space { return wire.Space{Free: new(int64(7))} }

// Many clients do everything at once. Afterwards, the folders, the database, the table of mounts and what clients see say the same.
func TestServiceManyAtOnce(t *testing.T) {
	c := newServiceComputer(t)
	c.open(t)
	c.s.Subscribe(func(wire.Volume) {}, func(string) {})
	const clients, steps = 16, 40
	var working sync.WaitGroup
	for client := range clients {
		working.Go(func() {
			random := rand.New(rand.NewPCG(1, uint64(client)))
			for range steps {
				all, err := c.s.List(t.Context())
				if err != nil {
					t.Error(err)
				}
				var id string
				if len(all) > 0 {
					id = all[random.IntN(len(all))].ID
				}
				name := fmt.Sprint("n", random.IntN(6))
				place := filepath.Join(c.home, fmt.Sprint("p", random.IntN(6)))
				switch random.IntN(9) {
				case 0, 1:
					_, err = c.s.Create(t.Context(), wire.NewVolume{Connection: "c_NAS", Name: name, Place: place, ReadOnly: true})
				case 2, 3:
					_, err = c.s.Mount(t.Context(), id)
				case 4:
					_, err = c.s.Unmount(t.Context(), id, random.IntN(2) == 0)
				case 5:
					_, err = c.s.Change(t.Context(), id, wire.VolumeChange{Name: &name, Place: &place})
				case 6:
					err = c.s.Remove(t.Context(), id)
				case 7:
					c.behind(place + "/x")
					c.gates.set("c_NAS", nil)
				case 8:
					if now := c.front.mounted(); len(now) > 0 {
						for _, m := range now {
							err = m.Unmount(true) // as another program
							break
						}
					}
				}
				switch wire.CodeOf(err) {
				case wire.CodeExists, wire.CodeInUse, wire.CodeNotFound:
				default:
					if err != nil {
						t.Errorf("an unexpected error: %v", err)
					}
				}
			}
		})
	}
	working.Wait()
	all, err := c.s.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	rows, err := readRows(t.Context(), c.db, "")
	if err != nil || len(rows) != len(all) {
		t.Errorf("%d rows for %d volumes, %v", len(rows), len(all), err)
	}
	for _, v := range all {
		if !slices.ContainsFunc(rows, func(r row) bool { return r.id == v.ID && r.name == v.Name && r.place == v.Place }) {
			t.Errorf("not in the database: %+v", v)
		}
		if mode(v.Place) != Closed {
			t.Errorf("the folder of %+v has the mode %o", v, mode(v.Place))
		}
	}
	folders, _ := filepath.Glob(filepath.Join(c.home, "p*"))
	if len(folders) != len(all) {
		t.Errorf("%q for %d volumes", folders, len(all))
	}
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(time.Millisecond) {
		all, _ = c.s.List(t.Context())
		on, down := 0, 0
		for _, v := range all {
			if v.State == wire.VolumeOn {
				on++
			}
			if c.isMounted(t, v.ID) {
				down++
			}
		}
		table := len(c.front.mounted())
		if on == table && down == table && c.gates.keeps("c_NAS") == table && len(readRecord(c.cfg.Mounts).Mounts) == table {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("%d are on, %d written down, %d mounted, %d kept, %+v", on, down, table, c.gates.keeps("c_NAS"), readRecord(c.cfg.Mounts))
		}
	}
}
