package volume

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (c *serviceComputer) behind(path string) (v wire.Volume, at wire.Location, ok bool) {
	if behind := c.s.Behind(); behind != nil {
		return behind(path)
	}
	return wire.Volume{}, wire.Location{}, false
}

func TestServiceBehind(t *testing.T) {
	c := newServiceComputer(t)
	c.cfg.Listed = func(name string) string {
		if name == "a\nb" {
			return "a␊b"
		}
		return name
	}
	c.open(t)
	in := func(name string) string { return filepath.Join(c.home, name) }
	all := c.create(t, wire.NewVolume{Name: "all"})
	docs := c.create(t, wire.NewVolume{Name: "docs", Path: "a/docs"})
	if err := errors.Join(
		os.Mkdir(in("folder"), 0o700), os.WriteFile(in("folder/file"), nil, 0o600),
		os.Symlink("filebridge/docs", in("to docs")), os.Symlink("../to docs/x", in("folder/to x")), os.Symlink(c.home, in("folder/home")),
		os.Symlink("loop", in("loop")), os.Symlink("nowhere", in("dead")),
	); err != nil {
		t.Fatal(err)
	}
	// While nothing is mounted there, the folder is closed, and whoever asks hears why.
	for _, path := range []string{docs.Place, in("to docs/x")} {
		if v, _, ok := c.behind(path); !ok || v.ID != docs.ID || v.State != wire.VolumeOff {
			t.Errorf("%s of a volume that is off: %+v, %v", path, v, ok)
		}
	}
	if v, ok := c.s.Holds(c.home); !ok || v.State != wire.VolumeOff {
		t.Errorf("the closed folders are in the home folder: %+v, %v", v, ok)
	}
	// Somebody has opened one, and uses it as every other folder.
	if err := os.Chmod(docs.Place, 0o700); err != nil {
		t.Fatal(err)
	}
	if v, _, ok := c.behind(docs.Place + "/x"); ok {
		t.Errorf("an open folder: %+v", v)
	}
	if v, ok := c.s.Holds(docs.Place); ok {
		t.Errorf("an open folder is held for %+v", v)
	}
	c.mount(t, all.ID)
	c.mount(t, docs.ID)
	// From now on, nobody may look at these places or into them. Whoever does it here is led somewhere else.
	for _, place := range []string{all.Place, docs.Place} {
		if err := errors.Join(os.Remove(place), os.Symlink(in("folder"), place)); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct{ path, connection, want string }{
		{all.Place, "c_NAS", ""},
		{all.Place + "/", "c_NAS", ""},
		{all.Place + "/a/b.txt", "c_NAS", "a/b.txt"},
		{all.Place + "//a/./b/../c", "c_NAS", "a/c"},
		{all.Place + "/a\nb/c", "c_NAS", "a␊b/c"},
		{all.Place + "/a/../../docs/x", "c_NAS", "a/docs/x"},
		{docs.Place, "c_NAS", "a/docs"},
		{docs.Place + "/x/y", "c_NAS", "a/docs/x/y"},
		{in("to docs"), "c_NAS", "a/docs"},
		{in("to docs/x"), "c_NAS", "a/docs/x"},
		{in("folder/to x/y"), "c_NAS", "a/docs/x/y"},
		{c.home + "/folder/home/folder/../to docs/z", "c_NAS", "a/docs/z"},
		{c.home + "/not there/../to docs/z", "", ""}, // the system does not find that either
		{all.Place + "/..", "", ""},
		{all.Place + "/../../folder/file", "", ""},
		{all.Place + " 2", "", ""},
		{in("filebridge"), "", ""},
		{in("folder/file"), "", ""},
		{in("folder/file/x"), "", ""},
		{in("folder/new"), "", ""},
		{in("dead"), "", ""},
		{in("loop"), "", ""},
		{"/", "", ""},
		{"", "", ""},
	} {
		v, at, ok := c.behind(test.path)
		if ok != (test.connection != "") || at != (wire.Location{Connection: test.connection, Path: test.want}) {
			t.Errorf("%q: got %+v, %v, want %q", test.path, at, ok, test.want)
		}
		if ok && v.ID != all.ID && v.ID != docs.ID {
			t.Errorf("%q: got the volume %+v", test.path, v)
		}
	}
	if v, ok := c.s.Holds(c.home); !ok || v.ID != all.ID && v.ID != docs.ID {
		t.Errorf("the home folder has volumes in it: %+v, %v", v, ok)
	}
	if v, ok := c.s.Holds(all.Place); !ok || v.ID != all.ID {
		t.Errorf("a volume holds itself: %+v, %v", v, ok)
	}
	for _, path := range []string{in("folder"), all.Place + "x", in("file")} {
		if v, ok := c.s.Holds(path); ok {
			t.Errorf("%s holds %+v", path, v)
		}
	}

	// Somebody gives the folder above another name, and the mount goes along.
	c.front.mu.Lock()
	for number, places := range c.front.table {
		c.front.table[number] = []string{in("moved/" + filepath.Base(places[0])), in("bound/" + filepath.Base(places[0]))}
	}
	c.front.mu.Unlock()
	if err := errors.Join(os.Mkdir(in("moved"), 0o700), os.Mkdir(in("bound"), 0o700)); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{in("moved/docs/x"), in("bound/docs/x")} {
		if _, at, ok := c.behind(path); !ok || at.Path != "a/docs/x" {
			t.Errorf("%s: %+v, %v", path, at, ok)
		}
	}
	if _, _, ok := c.behind(docs.Place); ok {
		t.Error("the old place is a usual folder again")
	}
	now := c.get(t, docs.ID)
	if len(now.Warnings) != 1 || now.Place != docs.Place {
		t.Errorf("nobody says where the folder is: %+v", now)
	}
	for _, id := range []string{all.ID, docs.ID} {
		if _, err := c.s.Unmount(t.Context(), id, false); err != nil {
			t.Error(err)
		}
	}
	if _, _, ok := c.behind(in("moved/docs/x")); ok {
		t.Error("nothing is mounted there any more")
	}
}

// Files in the folder of a volume are on this computer only, and somebody has opened the folder for them. No start of the engine and no
// mount takes them away from him.
func TestServiceFilesInTheOpenFolder(t *testing.T) {
	for _, atStart := range []bool{false, true} {
		c := newServiceComputer(t)
		c.open(t)
		v := c.create(t, wire.NewVolume{AtStart: atStart})
		thesis := filepath.Join(v.Place, "thesis.txt")
		if err := errors.Join(os.Chmod(v.Place, 0o755), os.WriteFile(thesis, []byte("mine"), 0o600)); err != nil {
			t.Fatal(err)
		}
		c.crash(t)
		c.start(t)
		c.open(t)
		now, err := c.s.Mount(t.Context(), v.ID) // it also waits for what the start does
		if wire.CodeOf(err) != wire.CodeBadRequest || !strings.Contains(err.Error(), "There are files in "+v.Place) || strings.Contains(err.Error(), "chmod") {
			t.Errorf("at each start: %v: mounted over a file: %+v, %v", atStart, now, err)
		}
		if mode(v.Place) != 0o755 {
			t.Errorf("at each start: %v: the folder has the mode %o, and nobody gets at the file", atStart, mode(v.Place))
		}
		// Once they are gone, it is as before.
		if err := os.Remove(thesis); err != nil {
			t.Fatal(err)
		}
		c.mount(t, v.ID)
		if _, err := c.s.Unmount(t.Context(), v.ID, false); err != nil || mode(v.Place) != Closed {
			t.Errorf("at each start: %v: the folder has the mode %o, %v", atStart, mode(v.Place), err)
		}
	}
}

// Somebody puts a link in the place of the folder, or on the way to it. The engine changes only what it has made itself.
func TestServiceLinkToAnotherFolder(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(c *serviceComputer, place string) (now string, err error) // now is where the place leads to
		isOurs bool
	}{
		{"to a folder of the user", func(c *serviceComputer, place string) (string, error) {
			now := filepath.Join(c.home, "data")
			return now, errors.Join(os.Mkdir(now, 0o755), os.Remove(place), os.Symlink(now, place))
		}, false},
		{"the folder above has moved", func(c *serviceComputer, place string) (string, error) {
			from, to := filepath.Dir(place), filepath.Join(c.home, "disk2")
			return filepath.Join(to, "NAS"), errors.Join(os.Rename(from, to), os.Symlink(to, from))
		}, true},
		{"the folder above has moved, after a crash in the mount", func(c *serviceComputer, place string) (string, error) {
			from, to := filepath.Dir(place), filepath.Join(c.home, "disk2")
			return filepath.Join(to, "NAS"), errors.Join(os.Chmod(place, ToMount), os.Rename(from, to), os.Symlink(to, from))
		}, true},
		{"the folder above is another one, in which the user has a folder with this name", func(c *serviceComputer, place string) (string, error) {
			from, to := filepath.Dir(place), filepath.Join(c.home, "disk2")
			now := filepath.Join(to, "NAS")
			return now, errors.Join(os.MkdirAll(now, 0o755), os.Rename(from, from+" old"), os.Symlink(to, from))
		}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := newServiceComputer(t)
			c.open(t)
			if err := os.Mkdir(filepath.Join(c.home, "disk"), 0o700); err != nil {
				t.Fatal(err)
			}
			v := c.create(t, wire.NewVolume{Place: filepath.Join(c.home, "disk", "NAS")})
			now, err := test.change(c, v.Place)
			if err != nil {
				t.Fatal(err)
			}
			want := Closed
			if !test.isOurs {
				want = 0o755
			}
			wants := func(after string) {
				t.Helper()
				if mode(now) != want {
					t.Errorf("after %s, the folder has the mode %o, want %o", after, mode(now), want)
				}
			}
			c.crash(t)
			c.start(t)
			c.front.before = func(m Mount) {
				if m.Place != now || m.IsOurs != test.isOurs {
					t.Errorf("mounted as %+v", m)
				}
			}
			c.open(t)
			c.mount(t, v.ID) // it also waits for what the start does
			wants("a mount")
			if _, err := c.s.Unmount(t.Context(), v.ID, false); err != nil {
				t.Error(err)
			}
			wants("an unmount")
			c.front.problem = errors.New("no")
			if _, err := c.s.Mount(t.Context(), v.ID); err == nil {
				t.Error("mounted without fuse3")
			}
			wants("a mount that has failed")
			if test.isOurs {
				want = none
			}
			if err := c.s.Remove(t.Context(), v.ID); err != nil {
				t.Error(err)
			}
			wants("a removal")
		})
	}
}

// A larger disk has got the folder of all volumes, and a link leads to it. The closed folders in it are still those of their volumes.
func TestServiceFolderWasMoved(t *testing.T) {
	c := newServiceComputer(t)
	c.open(t)
	v := c.create(t, wire.NewVolume{})
	large := filepath.Join(c.home, "large")
	if err := errors.Join(os.Rename(c.cfg.Folder, large), os.Symlink(large, c.cfg.Folder), os.MkdirAll(filepath.Join(c.home, "more/NAS"), 0o700),
		os.Chmod(filepath.Join(c.home, "more/NAS"), Closed)); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{v.Place, filepath.Join(large, "NAS"), filepath.Join(large, "NAS/x")} {
		if got, _, ok := c.behind(path); !ok || got.ID != v.ID {
			t.Errorf("%s: %+v, %v", path, got, ok)
		}
	}
	if got, ok := c.s.Holds(large); !ok || got.ID != v.ID {
		t.Errorf("the folder can go with the closed one in it: %+v, %v", got, ok)
	}
	// Another closed folder with this name is none of theirs.
	if got, _, ok := c.behind(filepath.Join(c.home, "more/NAS")); ok {
		t.Errorf("the folder of somebody else is that of %+v", got)
	}
	if got, ok := c.s.Holds(filepath.Join(c.home, "more")); ok {
		t.Errorf("above the folder of somebody else: %+v", got)
	}
	if _, err := c.s.Create(t.Context(), wire.NewVolume{Connection: "c_2", Name: "other", Place: v.Place, ReadOnly: true}); wire.CodeOf(err) != wire.CodeExists {
		t.Errorf("a second volume with the same folder: %v", err)
	}
	c.mount(t, v.ID)
	if _, err := c.s.Unmount(t.Context(), v.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := c.s.Remove(t.Context(), v.ID); err != nil || mode(filepath.Join(large, "NAS")) != none {
		t.Errorf("removed: %v", err)
	}
}

// On a Mac, a dead mount goes away and the folder below it is there again. So only a folder that the engine has made can be the place of a volume, however
// another one has come there, and nothing of that one is changed.
func TestServiceMakesEveryFolder(t *testing.T) {
	c := newServiceComputer(t)
	front := func() { c.cfg.Front = limitedFront{c.front} }
	front()
	c.open(t)
	in := func(name string) string { return filepath.Join(c.home, name) }
	if err := errors.Join(os.Mkdir(in("empty"), 0o755), os.Mkdir(in("full"), 0o700), os.WriteFile(in("full/a"), []byte("mine"), 0o600), os.WriteFile(in("file"), nil, 0o600),
		os.Symlink("empty", in("link")), os.Mkdir(in("closed"), 0o700), os.Mkdir(in("closed/inside"), 0o700), os.Chmod(in("closed"), 0o500)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(in("closed"), 0o700) }) // or it cannot be deleted
	wantRefusal := func(what, text string, err error) {
		t.Helper()
		e, ok := errors.AsType[*wire.Error](err)
		if !ok || e.Code != wire.CodeBadRequest || e.Details == nil || e.Details.Field != "place" || !strings.Contains(e.Message, text) {
			t.Errorf("%s: %v, want %q", what, err, text)
		}
	}
	const isThere = "is there already, and on a Mac filebridge has to make this folder itself"
	other := c.create(t, wire.NewVolume{Name: "other"})
	for place, text := range map[string]string{"empty": isThere, "link": in("empty") + " " + isThere, "full": isThere, "closed": isThere, "file": "is not a folder"} {
		_, err := c.s.Create(t.Context(), wire.NewVolume{Connection: "c_NAS", Name: "new", Place: in(place), ReadOnly: true})
		wantRefusal("a new one at "+place, text, err)
		to := in(place)
		_, err = c.s.Change(t.Context(), other.ID, wire.VolumeChange{Place: &to})
		wantRefusal("another place, "+place, text, err)
	}
	wantRefusal("the root folder", "", isThereAt("/"))
	if mode(in("empty")) != 0o755 || mode(in("full")) != 0o700 || mode(in("closed")) != 0o500 || mode(other.Place) != Closed {
		t.Error("a refusal has changed something")
	}

	// What a person does with the folder while the volume is off. At a new start of the engine nobody touches it either.
	for what, change := range map[string]func(place string) error{
		"replaced": func(place string) error { return errors.Join(os.Remove(place), os.Mkdir(place, 0o755)) },
		"opened":   func(place string) error { return os.Chmod(place, 0o755) },
		"opened, with a file": func(place string) error {
			return errors.Join(os.Chmod(place, 0o755), os.WriteFile(place+"/a", nil, 0o600))
		},
		"replaced by a link": func(place string) error { return errors.Join(os.Remove(place), os.Symlink(in("empty"), place)) },
		"replaced, folder to read": func(place string) error {
			return errors.Join(os.Remove(place), os.Mkdir(place, 0o755), os.Mkdir(place+"/b", 0o755))
		},
	} {
		for _, hasCrashed := range []bool{false, true} {
			what := fmt.Sprintf("%s, crashed: %v", what, hasCrashed)
			v := c.create(t, wire.NewVolume{Name: "NAS", AtStart: true})
			if hasCrashed {
				c.mount(t, v.ID)
			}
			if err := change(v.Place); err != nil {
				t.Fatal(err)
			}
			if hasCrashed {
				c.crash(t)
				c.start(t)
				front()
				c.open(t)
			}
			_, err := c.s.Mount(t.Context(), v.ID) // it also waits for what the start does
			wantRefusal(what, isThere, err)
			if real, _ := filepath.EvalSymlinks(v.Place); mode(real) != 0o755 {
				t.Errorf("%s: the folder has the mode %o now", what, mode(real))
			}
			if hasCrashed && len(c.s.Warnings()) != 0 { // somebody has asked for it since
				t.Errorf("%s: %q", what, c.s.Warnings())
			}
			if err := c.s.Remove(t.Context(), v.ID); err != nil || mode(v.Place) == none {
				t.Errorf("%s: removed with the folder of the user: %v", what, err)
			}
			if err := os.RemoveAll(v.Place); err != nil {
				t.Fatal(err)
			}
		}
	}

	// The folder above it is another one, through a link, and somebody has a folder with this name there.
	if err := errors.Join(os.Mkdir(in("disk"), 0o700), os.MkdirAll(in("disk2/NAS"), 0o755)); err != nil {
		t.Fatal(err)
	}
	v := c.create(t, wire.NewVolume{Name: "NAS", Place: in("disk/NAS")})
	if err := errors.Join(os.Rename(in("disk"), in("disk old")), os.Symlink(in("disk2"), in("disk"))); err != nil {
		t.Fatal(err)
	}
	_, err := c.s.Mount(t.Context(), v.ID)
	wantRefusal("behind a link", in("disk2/NAS")+" "+isThere, err)
	if err := c.s.Remove(t.Context(), v.ID); err != nil || mode(in("disk2/NAS")) != 0o755 {
		t.Errorf("behind a link: removed %v, and the folder of the user has the mode %o", err, mode(in("disk2/NAS")))
	}

	// What an engine leaves behind that has crashed is its own: right after the row, right after the folder, and in the middle of a mount.
	for what, change := range map[string]func(place string) error{
		"no folder yet": os.Remove,
		"just made":     func(string) error { return nil },
		"to mount":      func(place string) error { return os.Chmod(place, ToMount) },
		"to look":       func(place string) error { return os.Chmod(place, toLook) },
	} {
		v := c.create(t, wire.NewVolume{Name: "NAS"})
		c.crash(t)
		if err := change(v.Place); err != nil {
			t.Fatal(err)
		}
		c.start(t)
		front()
		c.open(t)
		if c.mount(t, v.ID); mode(v.Place) != Closed {
			t.Errorf("%s: the folder has the mode %o", what, mode(v.Place))
		}
		if _, err := c.s.Unmount(t.Context(), v.ID, false); err != nil {
			t.Fatal(err)
		}
		if err := c.s.Remove(t.Context(), v.ID); err != nil || mode(v.Place) != none {
			t.Errorf("%s: the folder stays: %v", what, err)
		}
	}
	// The list was lost, and the closed folder is still there.
	if err := os.Mkdir(filepath.Join(c.cfg.Folder, "left"), Closed); err != nil {
		t.Fatal(err)
	}
	c.mount(t, c.create(t, wire.NewVolume{Name: "left"}).ID)

	// The list comes from another computer, on which the folder was one of the user.
	for _, isThereToo := range []bool{true, false} {
		r := row{id: newID(), connection: "c_NAS", name: fmt.Sprint("copied ", isThereToo), place: in(fmt.Sprint("copied ", isThereToo)), isReadOnly: true}
		if err := c.s.save(r, true); err != nil {
			t.Fatal(err)
		}
		if isThereToo {
			if err := os.Mkdir(r.place, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		c.crash(t)
		c.start(t)
		front()
		c.open(t)
		if isThereToo {
			_, err := c.s.Mount(t.Context(), r.id)
			wantRefusal("a folder of the user on another computer", isThere, err)
			continue
		}
		c.mount(t, r.id)
		if _, err := c.s.Unmount(t.Context(), r.id, false); err != nil || mode(r.place) != Closed {
			t.Errorf("made for a list of another computer: %o, %v", mode(r.place), err)
		}
		c.mount(t, r.id) // it knows that the folder is its own
		if _, err := c.s.Unmount(t.Context(), r.id, false); err != nil {
			t.Error(err)
		}
		if err := c.s.Remove(t.Context(), r.id); err != nil || mode(r.place) != none {
			t.Errorf("it stays after the volume: %v", err)
		}
	}
}
