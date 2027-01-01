package volume

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests ask macOS itself, and mount nothing.

func TestSamePlaceOnAMac(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const nfc, nfd = "caf\u00e9", "cafe\u0301"
	if err := os.MkdirAll(filepath.Join(home, "NAS", nfc), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err = os.Lstat(filepath.Join(home, "nas"))
	ignoresCase := err == nil
	t.Logf("this disk ignores case: %v", ignoresCase)
	for _, test := range []struct {
		a, b string
		want bool
	}{
		{home + "/NAS", home + "/NAS", true},
		{home + "/NAS", home + "/nas", ignoresCase},
		{home + "/NAS/" + nfc, home + "/NAS/" + nfd, true},
		{home + "/NAS", "/System/Volumes/Data" + home + "/NAS", true},
		{home + "/NAS", "/system/volumes/data" + home + "/NAS", true},
		{"/System/Volumes/Data", "/", false},
		{home + "/NAS", home + "/NAS 2", false},
		{home + "/NAS", home, false},
		{"/", "/", true},
	} {
		if got := SamePlace(test.a, test.b); got != test.want {
			t.Errorf("%q and %q: %v", test.a, test.b, got)
		}
		if got := SamePlace(test.b, test.a); got != test.want {
			t.Errorf("%q and %q: %v", test.b, test.a, got)
		}
	}
	for path, want := range map[string]bool{home + "/NAS/a": true, home + "/nas/a": ignoresCase, "/System/Volumes/Data" + home + "/NAS/a/b": true, home + "/NAS 2/a": false, home: false} {
		if got := isWithin(path, home+"/NAS"); got != want {
			t.Errorf("%q is in it: %v", path, got)
		}
	}
	if !isWithin(home, "/") {
		t.Error("nothing is in the root folder")
	}
	// Whoever goes there asks the engine, whatever the path looks like.
	spots := []spot{{path: home + "/NAS"}}
	for _, path := range []string{home + "/NAS/" + nfd, "/System/Volumes/Data" + home + "/NAS/x", "/system/Volumes/data" + home + "/NAS/x", home + "/nas/x"} {
		if in, rest, ok := enter(path, spots); !ok != (path == home+"/nas/x" && !ignoresCase) || ok && (in.path != spots[0].path || len(rest) != 1) {
			t.Errorf("%q leads to %+v, %q, %v", path, in, rest, ok)
		}
	}
}

// The system says a place as its disk has it, and people type it as they like. That is no other place.
func TestPlaceInOtherLetters(t *testing.T) {
	c := newServiceComputer(t)
	c.cfg.Front = limitedFront{c.front}
	c.open(t)
	const nfc, nfd = "Caf\u00e9", "Cafe\u0301"
	if err := os.Mkdir(filepath.Join(c.home, nfd), 0o700); err != nil {
		t.Fatal(err)
	}
	typed := []string{nfc}
	if _, err := os.Lstat(filepath.Join(c.home, strings.ToLower(nfd))); err == nil {
		typed = append(typed, strings.ToLower(nfc), strings.ToUpper(nfd))
	}
	for i, name := range typed {
		last := fmt.Sprint("NAS ", i)
		v := c.create(t, wire.NewVolume{Name: last, Place: filepath.Join(c.home, name, last)})
		c.mount(t, v.ID)
		c.front.change(func(f *serviceFront) { f.table[f.last] = []string{filepath.Join(c.home, nfd, last)} })
		if now, err := c.s.Get(t.Context(), v.ID); err != nil || len(now.Warnings) > 0 {
			t.Errorf("%q: %q, %v", name, now.Warnings, err)
		}
		c.front.change(func(f *serviceFront) { f.table[f.last] = []string{filepath.Join(c.home, "elsewhere", "NAS")} })
		if now, err := c.s.Get(t.Context(), v.ID); err != nil || len(now.Warnings) != 1 {
			t.Errorf("%q, and the folder has moved: %q, %v", name, now.Warnings, err)
		}
	}
}

func TestFolderThatFinderHasSeen(t *testing.T) {
	place := t.TempDir()
	for _, name := range []string{".DS_Store", ".localized"} {
		if err := os.WriteFile(filepath.Join(place, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := checkEmpty(t.Context(), place, false); err != nil {
		t.Errorf("only what Finder has written: %v", err)
	}
	if err := os.WriteFile(filepath.Join(place, "letter.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkEmpty(t.Context(), place, false); err == nil {
		t.Error("a file of the user would be hidden")
	}
}

func TestPlacesThatAMacRefuses(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	real, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	for place, want := range map[string]string{
		"/Volumes/NAS":                                "Only macOS itself can make a folder in /Volumes",
		real + "/Library/Mobile Documents/x/NAS":      "keeps the same as one on the internet",
		real + "/Library/CloudStorage/Some-Drive/NAS": "keeps the same as one on the internet",
		real + "/filebridge/NAS":                      "",
		"/Volumes/USB/NAS":                            "",
	} {
		err := notAllowed(place, true)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v", place, err)
		}
	}
	if err := notAllowed("/Volumes/USB", false); err != nil { // somebody with more rights has made it
		t.Error(err)
	}
	// This is why.
	if err := os.Mkdir("/Volumes/filebridge-test", 0o700); err == nil {
		_ = os.Remove("/Volumes/filebridge-test")
		t.Log("this user can make folders in /Volumes")
	}
}

func TestOpenOwnOnAMac(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	place := filepath.Join(home, "servers", "NAS")
	if err := os.Mkdir(filepath.Dir(place), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(place, Closed); err != nil {
		t.Fatal(err)
	}
	own, err := OpenOwn(place)
	if err != nil {
		t.Fatal(err)
	}
	defer own.Close()
	wantMode := func(want fs.FileMode) {
		t.Helper()
		if info, err := own.Stat(); err != nil || info.Mode().Perm() != want {
			t.Errorf("the open folder has %v, %v, want %v", info.Mode(), err, want)
		}
	}
	wantMode(Closed)
	if err := own.Chmod(0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(place, "a"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if own.closesEmpty() {
		t.Error("with a file in it, it is empty")
	}
	wantMode(Closed)
	if err := own.Chmod(toLook); err != nil {
		t.Fatal(err)
	}
	for range 2 { // it begins at the first name each time
		folder, err := own.Open()
		if err != nil {
			t.Fatal(err)
		}
		if names, err := folder.Readdirnames(-1); err != nil && err != io.EOF || len(names) != 1 {
			t.Errorf("in it are %q, %v", names, err)
		}
		folder.Close()
	}
	// It is the same folder, whatever has its name.
	if err := os.Rename(filepath.Dir(place), filepath.Join(home, "old")); err != nil {
		t.Fatal(err)
	}
	if where, err := own.Where(); err != nil || where != filepath.Join(home, "old", "NAS") {
		t.Errorf("it is at %s, %v", where, err)
	}
	wantMode(toLook)
	if err := errors.Join(own.Chmod(0o700), os.Remove(filepath.Join(home, "old", "NAS", "a"))); err != nil || !own.closesEmpty() {
		t.Errorf("it is not empty: %v", err)
	}
	wantMode(Closed)

	link := filepath.Join(home, "link")
	if err := os.Symlink(filepath.Join(home, "old", "NAS"), link); err != nil {
		t.Fatal(err)
	}
	for _, wrong := range []string{link, "/", "/System/Volumes/Data", filepath.Join(home, "nothing")} {
		if own, err := OpenOwn(wrong); err == nil {
			own.Close()
			t.Errorf("%s is one of the engine", wrong)
		}
	}

	own.Close()
	_, whereErr := own.Where()
	_, coverErr := own.IsCovered()
	if !errors.Is(whereErr, fs.ErrClosed) || !errors.Is(coverErr, fs.ErrClosed) {
		t.Errorf("after its end: %v, %v", whereErr, coverErr)
	}
}

// Somebody unmounts a folder and deletes it at once. What the front hears then about the folder that it holds must say that nothing is mounted there, or that the
// folder is gone: with any other error, the volume would count as mounted for ever.
func TestCoverOfAFolderThatIsDeleted(t *testing.T) {
	place := filepath.Join(t.TempDir(), "NAS")
	if err := os.Mkdir(place, Closed); err != nil {
		t.Fatal(err)
	}
	own, err := OpenOwn(place)
	if err != nil {
		t.Fatal(err)
	}
	defer own.Close()
	if is, err := own.IsCovered(); is || err != nil {
		t.Errorf("before: %v, %v", is, err)
	}
	if err := os.Remove(place); err != nil {
		t.Fatal(err)
	}
	is, err := own.IsCovered()
	t.Logf("a deleted folder: %v, %v", is, err)
	if is || err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("after it was deleted: %v, %v", is, err)
	}
}

// An access list counts before the mode, and a new folder can get one from the folder above it, such as in one that is shared with others.
func TestAccessListOpensAClosedFolder(t *testing.T) {
	c := newServiceComputer(t)
	c.cfg.Front = limitedFront{c.front}
	c.open(t)
	gives := func(rights, folder string) {
		t.Helper()
		if out, err := exec.Command("/bin/chmod", "+a", "everyone allow "+rights, folder).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	const refused = "an access list gives them the right to look"
	for _, rights := range []string{"list,directory_inherit", "search,directory_inherit"} {
		above := filepath.Join(c.home, rights)
		if err := os.Mkdir(above, 0o700); err != nil {
			t.Fatal(err)
		}
		gives(rights, above)
		place := filepath.Join(above, "NAS")
		_, err := c.s.Create(t.Context(), wire.NewVolume{Connection: "c_NAS", Name: rights, Place: place, ReadOnly: true})
		if err == nil || !strings.Contains(err.Error(), refused) || mode(place) != none {
			t.Errorf("%s: %v, and the folder has the mode %o", rights, err, mode(place))
		}
	}
	v := c.create(t, wire.NewVolume{Name: "NAS"})
	c.mount(t, v.ID)
	if _, err := c.s.Unmount(t.Context(), v.ID, false); err != nil {
		t.Fatal(err)
	}
	gives("list", v.Place)
	if _, err := os.ReadDir(v.Place); err != nil {
		t.Errorf("the access list does not count: %v", err)
	}
	if _, err := c.s.Mount(t.Context(), v.ID); err == nil || !strings.Contains(err.Error(), refused) {
		t.Errorf("mounted at a folder that is open: %v", err)
	}
	if err := c.s.Remove(t.Context(), v.ID); err != nil || mode(v.Place) != none {
		t.Errorf("the folder stays: %v", err)
	}
}

// Whoever looks at a closed folder all the time never finds an empty one, also while the engine is at work with it.
func TestNobodyFindsAClosedFolderEmpty(t *testing.T) {
	place := filepath.Join(t.TempDir(), "NAS")
	if err := os.Mkdir(place, Closed); err != nil {
		t.Fatal(err)
	}
	var looks, seen atomic.Int64
	done := make(chan struct{})
	var looking sync.WaitGroup
	for range 2 {
		looking.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				looks.Add(1)
				if fd, err := unix.Open(place, unix.O_RDONLY|unix.O_DIRECTORY, 0); err == nil {
					seen.Add(1)
					unix.Close(fd)
				}
			}
		})
	}
	const rounds = 500
	for range rounds {
		if err := closeOwn(t.Context(), place); err != nil {
			t.Error(err)
		}
		own, err := OpenOwn(place)
		if err != nil {
			t.Error(err)
			continue
		}
		_ = own.Chmod(ToMount)
		_ = own.Chmod(Closed)
		own.Close()
	}
	close(done)
	looking.Wait()
	if seen.Load() > 0 {
		t.Errorf("in %d rounds, %d of %d looks found an empty folder", rounds, seen.Load(), looks.Load())
	}
}

func TestEngineOnAMac(t *testing.T) {
	if bootOfSystem() == "" || startInSystem(os.Getpid()) == "" || startInSystem(os.Getpid()) != startInSystem(os.Getpid()) {
		t.Errorf("this start is %q, and this process has begun at %q", bootOfSystem(), startInSystem(os.Getpid()))
	}
	if startInSystem(1) == startInSystem(os.Getpid()) || startInSystem(1<<30) != "" || isEndingInSystem(os.Getpid()) || isEndingInSystem(1<<30) {
		t.Error("other processes look like this one")
	}
	if boot, err := unix.SysctlTimeval("kern.boottime"); err == nil {
		t.Logf("the Mac was started at %d: %s", boot.Sec, bootOfSystem())
	}
}
