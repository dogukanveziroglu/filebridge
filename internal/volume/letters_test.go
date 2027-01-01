package volume

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// driveFront is a computer with Windows: volumes are drives, in a table in memory.
type driveFront struct {
	*serviceFront
	has   map[string]Drive  // what else has a letter
	leads map[string]string // see Lettered.Leads
	notes []string
	find  func(names []string) (string, error)
}

type driveMount struct {
	*serviceMount
	find func(names []string) (string, error)
}

func (f *driveFront) MayWrite() error    { return wire.Errorf(wire.CodeCannotWrite, "only to read here") }
func (f *driveFront) ClosesFiles() bool  { return true }
func (f *driveFront) MakesFolders() bool { return false }

func (f *driveFront) Drives() (map[string]Drive, error) {
	all := maps.Clone(f.has)
	for _, m := range f.mounted() {
		all[m.Place] = Drive{What: "a drive that another engine of filebridge shows"}
	}
	return all, nil
}

func (f *driveFront) Leads(drive string) string { return f.leads[drive] }
func (f *driveFront) Notes(string) []string     { return f.notes }
func (f *driveFront) OnNetwork(m Mounted) string {
	return `\\filebridge\` + m.(*driveMount).Name
}

func (f *driveFront) Mount(v View, m Mount) (Mounted, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.last++
	f.table[f.last] = []string{m.Place, `\\filebridge\` + m.Name}
	one := &serviceMount{Mount: m, front: f.serviceFront, view: v, number: f.last, gone: make(chan struct{}), ended: make(chan struct{})}
	f.mounts = append(f.mounts, one)
	return &driveMount{one, f.find}, nil
}

func (m *driveMount) Find(_ context.Context, names []string) (string, error) {
	if m.find == nil {
		return strings.Join(names, "/"), nil
	}
	return m.find(names)
}

func newDriveComputer(t *testing.T) (*serviceComputer, *driveFront) {
	t.Helper()
	c := newComputer(t)
	return c, c.withDrives()
}

func (c *serviceComputer) withDrives() *driveFront {
	f := &driveFront{serviceFront: c.front, has: map[string]Drive{"C:": {What: "a disk of this computer"}}, leads: map[string]string{}}
	c.cfg.Front = f
	return f
}

func wantField(t *testing.T, what string, err error, code wire.Code, words ...string) {
	t.Helper()
	e, ok := errors.AsType[*wire.Error](err)
	if !ok || e.Code != code || e.Details == nil || e.Details.Field != "place" {
		t.Errorf("%s: %v", what, err)
		return
	}
	for _, word := range words {
		if !strings.Contains(e.Message, word) {
			t.Errorf("%s: %q does not say %q", what, e.Message, word)
		}
	}
}

// Which letter a volume gets, and what is refused. Nothing is made on a disk for any of them.
func TestServiceLetters(t *testing.T) {
	c, f := newDriveComputer(t)
	f.has["Z:"] = Drive{What: `the shared folder \\nas\home`}
	f.has["Y:"] = Drive{What: `the shared folder \\nas\photos`, IsAway: true, IsKept: true}
	f.has["X:"] = Drive{What: "a disk that is not connected now", IsAway: true}
	c.cfg.MayUse = func(_ context.Context, place string) error {
		if place == "W:" {
			return wire.Errorf(wire.CodeBadRequest, "the key is on W:")
		}
		return nil
	}
	c.open(t)
	if free := c.s.FreeDrives(); len(free) != 21 || free[0] != "W:" || free[1] != "V:" || free[len(free)-1] != "X:" || slices.Contains(free, "Y:") {
		t.Errorf("free are %v", free)
	}
	first := c.create(t, wire.NewVolume{Name: "first"})
	second := c.create(t, wire.NewVolume{Name: "second", AtStart: true})
	if first.Place != "V:" || second.Place != "U:" {
		t.Errorf("the first one is %s, and the second one %s", first.Place, second.Place)
	}
	for typed, want := range map[string]string{"s:": "S:", `T:\`: "T:", "X:": "X:"} { // the last one is only kept for a disk
		v := c.create(t, wire.NewVolume{Place: typed})
		if v.Place != want {
			t.Errorf("%s is %s", typed, v.Place)
		}
		if err := c.s.Remove(t.Context(), v.ID); err != nil {
			t.Error(err)
		}
	}
	create := func(place string) error {
		_, err := c.s.Create(t.Context(), wire.NewVolume{Connection: "c_NAS", Place: place, ReadOnly: true})
		return err
	}
	for _, folder := range []string{`C:\Users\ada\NAS`, "/home/ada/NAS", `\\nas\photos`, "S", `S:\docs`, "1:", "ß:"} {
		wantField(t, folder, create(folder), wire.CodeBadRequest, folder, "is not the letter of a drive", "would delete its copy")
	}
	wantField(t, "that of another volume", create("V:"), wire.CodeExists, "V: is the drive of “first” already")
	wantField(t, "that of a disk", create("C:"), wire.CodeBadRequest, "C: is a disk of this computer")
	wantField(t, "that of a shared folder", create("z:"), wire.CodeBadRequest, `Z: is the shared folder \\nas\home`)
	wantField(t, "that of a shared folder that is away", create("Y:"), wire.CodeBadRequest, `Windows keeps Y: for the shared folder \\nas\photos`)
	wantField(t, "that of the key", create("W:"), wire.CodeBadRequest, "the key is on W:")

	f.notes = []string{"something about it"}
	if v := c.mount(t, first.ID); v.NetworkPath != `\\filebridge\first` || !slices.Equal(v.Warnings, f.notes) || v.State != wire.VolumeOn {
		t.Errorf("mounted: %+v", v)
	}
	place := "Q:"
	if v, err := c.s.Change(t.Context(), second.ID, wire.VolumeChange{Place: &place}); err != nil || v.Place != "Q:" || v.NetworkPath != "" {
		t.Errorf("another letter: %+v, %v", v, err)
	}
	place = "V:"
	_, err := c.s.Change(t.Context(), second.ID, wire.VolumeChange{Place: &place})
	wantField(t, "a change to that of another volume", err, wire.CodeExists)
	if left, _ := os.ReadDir(c.home); len(left) != 0 {
		t.Errorf("in the home folder are %v", left)
	}

	// The computer was started again, and somebody has connected a disk with the letter of the second one.
	c.crash(t)
	c.start(t)
	f = c.withDrives()
	f.has["Q:"] = Drive{What: "a disk of this computer"}
	c.open(t)
	if v := c.until(t, first.ID, wire.VolumeOn); v.Place != "V:" { // it was mounted
		t.Errorf("the first one came back as %+v", v)
	}
	v := c.until(t, second.ID, wire.VolumeOff)
	for end := time.Now().Add(30 * time.Second); v.Reason == nil && time.Now().Before(end); v = c.get(t, second.ID) {
		time.Sleep(time.Millisecond)
	}
	if v.Place != "Q:" || v.Reason == nil || !strings.Contains(v.Reason.Message, "Q: is a disk of this computer") {
		t.Errorf("the second one: %+v, %+v", v, v.Reason)
	}
	if all := c.s.Warnings(); len(all) != 1 || !strings.HasPrefix(all[0], "“second” did not come back as the drive Q:. Q: is a disk") {
		t.Errorf("the engine says %q", all)
	}
	delete(f.has, "Q:")
	if v := c.mount(t, second.ID); v.Place != "Q:" {
		t.Errorf("without the disk: %+v", v)
	}
}

// Without any free letter, the user has to choose.
func TestServiceNoLetterIsFree(t *testing.T) {
	c, f := newDriveComputer(t)
	for letter := 'A'; letter <= 'Z'; letter++ {
		f.has[string(letter)+":"] = Drive{What: "a disk that is not connected now", IsAway: letter > 'C'}
	}
	c.open(t)
	_, err := c.s.Create(t.Context(), wire.NewVolume{Connection: "c_NAS", ReadOnly: true})
	wantField(t, "a new one", err, wire.CodeBadRequest, "Every letter from D to Z")
	if v := c.create(t, wire.NewVolume{Place: "S:"}); v.Place != "S:" || c.s.FreeDrives()[0] != "Z:" {
		t.Errorf("with a letter: %+v, and free are %v", v, c.s.FreeDrives())
	}
}

// The list of the volumes can come from another computer. A letter means nothing on Linux, and a folder of a Mac nothing on Windows, so the
// volume gets the usual place there with its first mount.
func TestServiceFromAnotherSystem(t *testing.T) {
	c, _ := newDriveComputer(t)
	c.open(t)
	insert := func(id, name, place string, isOurs, atStart bool) {
		t.Helper()
		if err := c.s.save(row{id: id, connection: "c_NAS", name: name, place: place, isOurs: isOurs, isReadOnly: true, atStart: atStart, createdAt: time.Now()}, true); err != nil {
			t.Fatal(err)
		}
	}
	insert("v_1", "one", "/home/ada/filebridge/one", true, true)
	insert("v_2", "two", "/home/ada/filebridge/two", true, false)
	c.crash(t)
	c.start(t)
	c.withDrives()
	c.open(t)
	if v := c.until(t, "v_1", wire.VolumeOn); v.Place != "Z:" {
		t.Errorf("at the start: %+v", v)
	}
	if v := c.get(t, "v_2"); v.Place != "/home/ada/filebridge/two" {
		t.Errorf("before its first mount: %+v", v)
	}
	if v := c.mount(t, "v_2"); v.Place != "Y:" {
		t.Errorf("mounted: %+v", v)
	}
	if rows, err := readRows(t.Context(), c.db, "WHERE id = 'v_2'"); err != nil || len(rows) != 1 || rows[0].place != "Y:" || rows[0].isOurs {
		t.Errorf("written down is %+v, %v", rows, err)
	}
	if os.PathSeparator != '/' {
		return
	}
	c.crash(t)
	c.start(t)
	c.open(t)
	for id, name := range map[string]string{"v_1": "one", "v_2": "two"} {
		if v, want := c.until(t, id, wire.VolumeOn), filepath.Join(c.home, "filebridge", name); v.Place != want || mode(want) != Closed {
			t.Errorf("back on a system with folders: %+v", v)
		}
	}
}

// Every way to a drive that shows a volume has to be known before anybody asks the system about it.
func TestDrivesEnter(t *testing.T) {
	links := map[string]string{ // the disk of this computer, with what is no link
		`C:\Users`: "", `C:\Users\ada`: "", `C:\Users\ADANOR~1`: "", `C:\Users\ada\docs`: "", `C:\Users\ada\closed`: "?",
		`C:\Users\ada\to S`: `S:\`, `C:\Users\ada\to docs`: `S:\docs`, `C:\Users\ada\to share`: `\\filebridge\NAS\docs`,
		`C:\Users\ada\long`: `\\?\S:\docs`, `C:\Users\ada\kernel`: `\??\S:\docs`, `C:\Users\ada\far`: `\\?\UNC\FILEBRIDGE\nas`,
		`C:\Users\ada\near`: `docs\..\to docs`, `C:\Users\ada\top`: `\Users\ada\to docs`, `C:\Users\ada\loop`: "loop", `C:\Users\ADANOR~1\to docs`: `S:\docs`,
		`C:\Users\ada\closed\to docs`: `S:\docs`, `C:\Users\ada\dead`: `E:\nothing`, `C:\Users\ada\other`: `D:\`, `D:\back`: `C:\Users\ada\to S`,
	}
	nas, work := &volume{}, &volume{}
	d := drives{
		spots: []spot{{path: "S:", v: nas}, {path: `\\filebridge\NAS`, v: nas}, {path: "W:", v: work}, {path: `\\filebridge\my work`, v: work}},
		leads: func(drive string) string {
			return map[string]string{"T:": `S:\docs`, "U:": `T:\more`, "V:": `\\filebridge\NAS`, "N:": `\\nas\photos`, "O:": "O:", "G:": `\\?\GLOBALROOT\Device\Volume{1-2}\filebridge\NAS`}[drive]
		},
		link: func(path string) (string, error) {
			to, isThere := links[path]
			switch {
			case !isThere:
				return "", fs.ErrNotExist
			case to == "?":
				return "", fs.ErrPermission
			}
			return to, nil
		},
	}
	for _, test := range []struct {
		path string
		v    *volume
		rest string
	}{
		{`S:`, nas, ""}, {`S:\`, nas, ""}, {`s:/docs/a.txt`, nas, "docs/a.txt"}, {`S:docs`, nas, "docs"}, {`S:\docs\..\..\a`, nas, "a"}, {`S:\.\a\\b\`, nas, "a/b"},
		{`\\?\S:\docs`, nas, "docs"}, {`\\.\S:\docs`, nas, "docs"}, {`\??\s:\docs`, nas, "docs"}, {`\\?\S:`, nas, ""},
		{`\\filebridge\NAS`, nas, ""}, {`\\FileBridge\nas\docs`, nas, "docs"}, {`//filebridge/NAS/docs`, nas, "docs"}, {`\\?\unc\filebridge\NAS\docs`, nas, "docs"},
		{`\\filebridge\NAS.\docs`, nas, "docs"}, {`\\filebridge\my work\a`, work, "a"}, {`W:\a`, work, "a"},
		{`\\?\GLOBALROOT\Device\Mup\filebridge\NAS\docs`, nas, "docs"}, {`\\?\GLOBALROOT\??\S:\docs`, nas, "docs"}, {`G:\docs`, nas, "docs"},
		{`T:\a`, nas, "docs/a"}, {`U:\a`, nas, "docs/more/a"}, {`v:\a`, nas, "a"},
		{`C:\Users\ada\to S`, nas, ""}, {`c:\users\ada\to S`, nil, ""}, // the disk of the test knows only one case
		{`C:\Users\ada\to docs\a`, nas, "docs/a"}, {`C:\Users\ada\to share\a`, nas, "docs/a"}, {`C:\Users\ada\long\a`, nas, "docs/a"},
		{`C:\Users\ada\kernel\a`, nas, "docs/a"}, {`C:\Users\ada\far\a`, nas, "a"}, {`C:\Users\ada\near\a`, nas, "docs/a"}, {`C:\Users\ada\top\a`, nas, "docs/a"},
		{`C:\Users\ADANOR~1\to docs\a`, nas, "docs/a"}, {`C:\Users\ada\closed\to docs`, nas, "docs"}, {`C:\Users\ada\other\back\docs\a`, nas, "docs/a"},
		{`C:\Users\ada\to docs\..\docs`, nil, ""}, // for Windows that is C:\Users\ada\docs
		{`C:\Users\ada\loop`, nil, ""}, {`C:\Users\ada\dead\a`, nil, ""}, {`C:\Users\ada\docs`, nil, ""}, {`C:\nothing\S:`, nil, ""}, {`C:\`, nil, ""}, {`C:`, nil, ""},
		{`N:\a`, nil, ""}, {`O:\a`, nil, ""}, {`\\nas\NAS`, nil, ""}, {`\\filebridge\NAS2\docs`, nil, ""}, {`\\filebridge`, nil, ""}, {`\\filebridge\other`, nil, ""},
		{`\\?\GLOBALROOT\Device\Mup\filebridge\NAS2`, nil, ""}, {`\\?\Volume{1-2}\a`, nil, ""}, {``, nil, ""}, {`a\b`, nil, ""}, {`/`, nil, ""},
	} {
		in, rest, ok := d.enter(test.path)
		if ok != (test.v != nil) || in.v != test.v || strings.Join(rest, "/") != test.rest {
			t.Errorf("%s: %q, %v", test.path, rest, ok)
		}
	}
}

// What programs find under a name can have another one at the server, and only that is what a copy gets.
func TestServiceFind(t *testing.T) {
	c, f := newDriveComputer(t)
	c.cfg.Shown = func(name string) string { return strings.ReplaceAll(name, ":", "：") }
	c.cfg.Listed = func(name string) string { return strings.ReplaceAll(name, "：", ":") }
	var answer error
	f.find = func(names []string) (string, error) {
		if answer != nil {
			return "", answer
		}
		if strings.Join(names, "/") != "A：B/c (2).txt" {
			t.Errorf("asked for %q", names)
		}
		return "a:b/C.txt", nil
	}
	c.open(t)
	v := c.create(t, wire.NewVolume{Path: "docs", Place: "S:"})
	c.mount(t, v.ID)
	v, at, ok := c.behind(`S:\A：B\c (2).txt`)
	if !ok || at.Path != "docs/A:B/c (2).txt" {
		t.Fatalf("behind it is %+v, %v", at, ok)
	}
	if now, err := c.s.Find(t.Context(), v, at); err != nil || now != (wire.Location{Connection: "c_NAS", Path: "docs/a:b/C.txt"}) {
		t.Errorf("found %+v, %v", now, err)
	}
	answer = wire.Errorf(wire.CodePathNotFound, "not there") // whoever wants to read it hears that from the server
	if now, err := c.s.Find(t.Context(), v, at); err != nil || now != at {
		t.Errorf("not there: %+v, %v", now, err)
	}
	answer = wire.Errorf(wire.CodeRemoteUnreachable, "no way to the server") // and nobody guesses
	if _, err := c.s.Find(t.Context(), v, at); wire.CodeOf(err) != wire.CodeRemoteUnreachable || !strings.Contains(err.Error(), "Nobody can say now which file of “docs” that is") {
		t.Errorf("without the server: %v", err)
	}
	answer = &wire.Error{Code: wire.CodeTrustRequired, Message: "a new key", Details: &wire.Details{Challenge: &wire.Challenge{ID: "x"}}}
	_, err := c.s.Find(t.Context(), v, at)
	if e, ok := errors.AsType[*wire.Error](err); !ok || e.Code != wire.CodeTrustRequired || e.Details == nil || e.Details.Challenge == nil {
		t.Errorf("with a question about the server: %v", err)
	}
	at.Path = "docs"
	if now, err := c.s.Find(t.Context(), v, at); err != nil || now != at {
		t.Errorf("the whole drive: %+v, %v", now, err)
	}
}
