package home

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func TestPlatformDirs(t *testing.T) {
	// The base folder must be a full path on the system that runs the test.
	base := t.TempDir()
	user := filepath.Join(base, "user")
	in := func(parts ...string) string { return filepath.Join(append([]string{base}, parts...)...) }

	tests := []struct {
		name string
		goos string
		env  map[string]string
		want Dirs
	}{
		{"linux defaults", "linux", nil, Dirs{
			Config:  in("user", ".config", "filebridge"),
			State:   in("user", ".local", "state", "filebridge"),
			Cache:   in("user", ".cache", "filebridge"),
			Runtime: in("user", ".config", "filebridge", "run"),
		}},
		{"linux with XDG folders", "linux", map[string]string{
			"XDG_CONFIG_HOME": in("c"), "XDG_STATE_HOME": in("s"), "XDG_CACHE_HOME": in("k"), "XDG_RUNTIME_DIR": in("r"),
		}, Dirs{Config: in("c", "filebridge"), State: in("s", "filebridge"), Cache: in("k", "filebridge"), Runtime: in("r", "filebridge")}},
		{"linux without a runtime folder", "linux", map[string]string{"XDG_CONFIG_HOME": in("c")}, Dirs{
			Config:  in("c", "filebridge"),
			State:   in("user", ".local", "state", "filebridge"),
			Cache:   in("user", ".cache", "filebridge"),
			Runtime: in("c", "filebridge", "run"),
		}},
		{"linux ignores relative XDG folders", "linux", map[string]string{"XDG_CONFIG_HOME": "c", "XDG_RUNTIME_DIR": "r"}, Dirs{
			Config:  in("user", ".config", "filebridge"),
			State:   in("user", ".local", "state", "filebridge"),
			Cache:   in("user", ".cache", "filebridge"),
			Runtime: in("user", ".config", "filebridge", "run"),
		}},
		{"macOS ignores XDG folders", "darwin", map[string]string{"XDG_CONFIG_HOME": in("c")}, Dirs{
			Config:  in("user", "Library", "Application Support", "filebridge"),
			State:   in("user", "Library", "Application Support", "filebridge"),
			Cache:   in("user", "Library", "Caches", "filebridge"),
			Runtime: in("user", "Library", "Application Support", "filebridge", "run"),
		}},
		{"windows", "windows", map[string]string{"LOCALAPPDATA": in("local")}, Dirs{
			Config:  in("local", "filebridge"),
			State:   in("local", "filebridge"),
			Cache:   in("local", "filebridge", "cache"),
			Runtime: in("local", "filebridge", "run"),
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := platformDirs(test.goos,
				func(name string) string { return test.env[name] },
				func() (string, error) { return user, nil })
			if err != nil {
				t.Fatal(err)
			}
			if got != test.want {
				t.Errorf("got  %+v\nwant %+v", got, test.want)
			}
		})
	}
}

func TestPlatformDirsWithoutAHome(t *testing.T) {
	noEnv := func(string) string { return "" }
	noHome := func() (string, error) { return "", errors.New("$HOME is not defined") }
	for _, goos := range []string{"linux", "darwin", "windows"} {
		if dirs, err := platformDirs(goos, noEnv, noHome); err == nil {
			t.Errorf("%s: got %+v, want an error", goos, dirs)
		}
	}
}

func TestResolveOverride(t *testing.T) {
	t.Chdir(t.TempDir())
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dirs, err := Resolve("portable")
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(wd, "portable")
	seen := make(map[string]bool)
	for _, dir := range []string{dirs.Config, dirs.State, dirs.Cache, dirs.Runtime} {
		if filepath.Dir(dir) != root {
			t.Errorf("%s is not directly below %s", dir, root)
		}
		seen[dir] = true
	}
	if len(seen) != 4 {
		t.Errorf("the four folders are not different: %+v", dirs)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Resolve created the folder: %v", err)
	}
}

func testDirs(t *testing.T) Dirs {
	t.Helper()
	dirs, err := Resolve(filepath.Join(t.TempDir(), "home"))
	if err != nil {
		t.Fatal(err)
	}
	if err := dirs.Create(); err != nil {
		t.Fatal(err)
	}
	return dirs
}

func checkMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	if runtime.GOOS == "windows" {
		return // access rules come from the parent folder there
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Errorf("%s has mode %o, want %o", path, got, want)
	}
}

func TestCreate(t *testing.T) {
	dirs := testDirs(t)
	all := []string{filepath.Dir(dirs.Config), dirs.Config, dirs.State, dirs.Cache, dirs.Runtime}
	for _, dir := range all {
		checkMode(t, dir, 0o700)
	}
	// A folder that others can enter is closed on the next start.
	if err := os.Chmod(dirs.Runtime, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := dirs.Create(); err != nil {
		t.Fatal(err)
	}
	checkMode(t, dirs.Runtime, 0o700)
}

// An engine that runs makes only what the system deletes at the end of a session. What was taken away with its disk must not come back as an empty folder.
func TestCreateRuntimeMakesNothingElse(t *testing.T) {
	root := filepath.Join(t.TempDir(), "home")
	d, err := Resolve(root)
	if err == nil {
		err = d.Create()
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Remove(d.State), os.Remove(d.Runtime), d.CreateRuntime(), d.CreateRuntime()); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(d.Runtime); err != nil || !isClosed(d.Runtime) {
		t.Errorf("the runtime folder is %+v, %v", info, err)
	}
	if _, err := os.Stat(d.State); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the state folder is there again: %v", err)
	}
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if err := d.CreateRuntime(); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("without the home folder: %v", err)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the home folder is there again: %v", err)
	}
}

func TestCreateFailsOnAFile(t *testing.T) {
	dirs := testDirs(t)
	if err := os.Remove(dirs.Cache); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dirs.Cache, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := dirs.Create(); err == nil {
		t.Error("Create succeeded although the cache folder is a file")
	}
}

// Whoever can replace the runtime file can pose as the engine.
func TestRuntimeFileOfOthers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a mode says nothing there, see TestFoldersThatOthersCanUseOnWindows")
	}
	dirs := testDirs(t)
	if err := dirs.WriteRuntime(example("token")); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dirs.Runtime, "engine.json")
	for _, test := range []struct {
		path string
		mode os.FileMode
	}{{file, 0o666}, {file, 0o620}, {dirs.Runtime, 0o777}, {dirs.Runtime, 0o770}} {
		info, err := os.Stat(test.path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(test.path, test.mode); err != nil {
			t.Fatal(err)
		}
		if _, err := dirs.ReadRuntime(); err == nil || errors.Is(err, ErrNoEngine) || !strings.Contains(err.Error(), test.path) {
			t.Errorf("%s with mode %o: %v", test.path, test.mode, err)
		}
		if err := os.Chmod(test.path, info.Mode().Perm()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := dirs.ReadRuntime(); err != nil {
		t.Errorf("a private file: %v", err)
	}
	if os.Geteuid() != 0 {
		other := dirs
		other.Runtime = "/" // belongs to root
		if _, err := other.ReadRuntime(); err == nil || !strings.Contains(err.Error(), "another user") {
			t.Errorf("a folder of another user: %v", err)
		}
	}
}

func TestCreateInAPublicPlace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a mode says nothing there, see TestFoldersThatOthersCanUseOnWindows")
	}
	private, public := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(public, "between"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{
		"to-public":      filepath.Join(public, "between"),
		"through-public": filepath.Join(public, "back"),
	} {
		if err := os.Symlink(target, filepath.Join(private, name)); err != nil {
			t.Fatal(err)
		}
	}
	// The engine's own folder can be a link too, and a link can be relative.
	if err := os.Mkdir(filepath.Join(private, "home"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../to-public", filepath.Join(private, "home", "config")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(private, filepath.Join(public, "back")); err != nil {
		t.Fatal(err)
	}

	for name, home := range map[string]string{
		"below it":            filepath.Join(public, "between", "home"),
		"below a link to it":  filepath.Join(private, "to-public", "home"),
		"below a link in it":  filepath.Join(private, "through-public", "other"),
		"with a link into it": filepath.Join(private, "home"),
	} {
		t.Run(name, func(t *testing.T) {
			dirs, err := Resolve(home)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(public, 0o777); err != nil {
				t.Fatal(err)
			}
			if err := dirs.Create(); err == nil || !strings.Contains(err.Error(), public) {
				t.Errorf("in a folder that everybody can change: %v", err)
			}
			if err := os.Chmod(public, 0o777|os.ModeSticky); err != nil {
				t.Fatal(err)
			}
			if err := dirs.Create(); err != nil {
				t.Errorf("in a folder like /tmp: %v", err)
			}
		})
	}
}

// Somebody can have exchanged a folder right before the locks. And a client believes no file from a place in which no engine would start.
func TestPlaceThatOpensLater(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a mode says nothing there, see TestPlacesThatOthersCanExchange")
	}
	above := t.TempDir()
	dirs, err := Resolve(filepath.Join(above, "home"))
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(dirs.Create(), dirs.Check(), dirs.WriteRuntime(example("token"))); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(above, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := dirs.Check(); err == nil || !strings.Contains(err.Error(), above) {
		t.Errorf("the second look: %v", err)
	}
	if _, err := dirs.ReadRuntime(); err == nil || errors.Is(err, ErrNoEngine) || !strings.Contains(err.Error(), above) {
		t.Errorf("a client: %v", err)
	}
}

func example(token string) wire.RuntimeFile {
	return wire.RuntimeFile{
		API: 1, URL: "http://127.0.0.1:41733", Client: "owner", Token: token, ProofKey: "proof",
		PID: 1234, EngineVersion: "0.1.0", StartedAt: time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC),
	}
}

// An engine that was started without XDG_RUNTIME_DIR has its file in the config folder. One of another Config, such as that of a test, is not ours.
func TestElsewhere(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux has two places")
	}
	dirs := testDirs(t)
	dirs.Root = ""
	other := dirs
	other.Runtime = filepath.Join(dirs.Config, "run")
	is := func(when string, want ...Dirs) {
		t.Helper()
		if got := dirs.Elsewhere(); !slices.Equal(got, want) {
			t.Errorf("%s: got %+v, want %+v", when, got, want)
		}
	}
	is("nothing is there")
	if err := os.MkdirAll(other.Runtime, 0o700); err != nil {
		t.Fatal(err)
	}
	for config, isOurs := range map[string]bool{"": false, "/home/other/.config/filebridge": false, dirs.Config: true} {
		f := example("token")
		f.Config = config
		if err := other.WriteRuntime(f); err != nil {
			t.Fatal(err)
		}
		if isOurs {
			is("ours", other)
		} else {
			is("of " + config)
		}
	}
	f := example("token")
	f.Config = dirs.Config
	if err := other.WriteRuntime(f); err != nil {
		t.Fatal(err)
	}
	dirs.Runtime = other.Runtime
	is("the place where everybody looks first")
	dirs.Runtime, dirs.Root = "/nowhere", "/chosen"
	is("whoever has chosen a folder means that one")
}

func TestRuntimeFile(t *testing.T) {
	dirs := testDirs(t)
	if _, err := dirs.ReadRuntime(); !errors.Is(err, ErrNoEngine) {
		t.Fatalf("without a file: error = %v, want ErrNoEngine", err)
	}
	if err := dirs.RemoveRuntime(); err != nil {
		t.Fatalf("removing nothing: %v", err)
	}

	for _, token := range []string{"first", "second"} { // the second write replaces the first
		if err := dirs.WriteRuntime(example(token)); err != nil {
			t.Fatal(err)
		}
		got, err := dirs.ReadRuntime()
		if err != nil {
			t.Fatal(err)
		}
		if got != example(token) {
			t.Errorf("got %+v, want %+v", got, example(token))
		}
	}
	checkMode(t, filepath.Join(dirs.Runtime, "engine.json"), 0o600)

	if err := dirs.RemoveRuntime(); err != nil {
		t.Fatal(err)
	}
	if _, err := dirs.ReadRuntime(); !errors.Is(err, ErrNoEngine) {
		t.Errorf("after RemoveRuntime: error = %v, want ErrNoEngine", err)
	}
	checkFiles(t, dirs)
}

// Whoever waits for the end of an engine reads its file again and again. On Windows, nobody can delete it in that moment.
func TestRuntimeFileGoesWhileSomebodyReadsIt(t *testing.T) {
	dirs := testDirs(t)
	stop := make(chan struct{})
	var readers sync.WaitGroup
	defer readers.Wait()
	defer close(stop)
	for range 2 {
		readers.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					_, _ = dirs.ReadRuntime()
					time.Sleep(time.Millisecond) // without a pause, somebody has it open all the time on a slow computer
				}
			}
		})
	}
	for i := range 200 {
		if err := dirs.WriteRuntime(example("token")); err != nil {
			t.Fatal(err)
		}
		if err := dirs.RemoveRuntime(); err != nil {
			t.Fatalf("after %d times: %v", i, err)
		}
	}
}

func TestReadRuntimeDamaged(t *testing.T) {
	dirs := testDirs(t)
	if err := os.WriteFile(filepath.Join(dirs.Runtime, "engine.json"), []byte(`{"api": 1`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := dirs.ReadRuntime(); err == nil || errors.Is(err, ErrNoEngine) {
		t.Errorf("error = %v, want one about the content", err)
	}
}

func TestWriteRuntimeReplacesLeftovers(t *testing.T) {
	dirs := testDirs(t)
	leftover := filepath.Join(dirs.Runtime, "engine.json.tmp")
	if err := os.WriteFile(leftover, []byte(strings.Repeat("x", 4096)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := dirs.WriteRuntime(example("token")); err != nil {
		t.Fatal(err)
	}
	if got, err := dirs.ReadRuntime(); err != nil || got != example("token") {
		t.Errorf("got %+v, %v", got, err)
	}
	checkMode(t, filepath.Join(dirs.Runtime, "engine.json"), 0o600)
	checkFiles(t, dirs, "engine.json")
}

func TestWriteRuntimeFailureKeepsTheOldFile(t *testing.T) {
	dirs := testDirs(t)
	if err := dirs.WriteRuntime(example("old")); err != nil {
		t.Fatal(err)
	}
	// A folder with content cannot be removed, so the new file cannot be written.
	if err := os.MkdirAll(filepath.Join(dirs.Runtime, "engine.json.tmp", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := dirs.WriteRuntime(example("new")); err == nil {
		t.Fatal("WriteRuntime succeeded")
	}
	if got, err := dirs.ReadRuntime(); err != nil || got != example("old") {
		t.Errorf("got %+v, %v; want the old file", got, err)
	}
}

// A reader sees the old or the new file, never a part of one.
func TestWriteRuntimeIsAtomic(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows refuses to replace a file while a reader has it open")
	}
	dirs := testDirs(t)
	short, long := example("a"), example(strings.Repeat("b", 100_000))
	if err := dirs.WriteRuntime(short); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			if got, err := dirs.ReadRuntime(); err != nil || (got != short && got != long) {
				t.Errorf("a reader got token length %d, error %v", len(got.Token), err)
				return
			}
		}
	})
	for i := range 50 {
		f := short
		if i%2 == 0 {
			f = long
		}
		if err := dirs.WriteRuntime(f); err != nil {
			t.Error(err)
			break
		}
	}
	close(stop)
	wg.Wait()
}

func checkFiles(t *testing.T, dirs Dirs, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dirs.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("files in the runtime folder: %q, want %q", got, want)
	}
}

// Other programs read this file, so its field names are a contract.
func TestRuntimeFileFields(t *testing.T) {
	dirs := testDirs(t)
	if err := dirs.WriteRuntime(example("token")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dirs.Runtime, "engine.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"api", "url", "client", "token", "proof_key", "pid", "engine_version", "started_at"} {
		if _, ok := fields[name]; !ok {
			t.Errorf("%s is missing in %s", name, data)
		}
	}
}

// What a crash has left goes, and a link goes without what it leads to.
func TestEmptyTemp(t *testing.T) {
	dirs, err := Resolve(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	precious := filepath.Join(t.TempDir(), "precious.txt")
	// The user has chosen a folder for --home that a program with such a folder uses too.
	notes := filepath.Join(dirs.State, "tmp", "notes.txt")
	err = errors.Join(
		os.MkdirAll(filepath.Dir(notes), 0o700),
		os.WriteFile(notes, []byte("not ours"), 0o600),
		dirs.Create(),
		dirs.EmptyTemp(), // there is none yet
		os.WriteFile(precious, []byte("not ours"), 0o600),
		os.MkdirAll(filepath.Join(dirs.Temp(), "rclone-spool123", "sub"), 0o700),
		os.WriteFile(filepath.Join(dirs.Temp(), "rclone-spool123", "sub", "a"), []byte("a half file"), 0o400),
		os.Symlink(filepath.Dir(precious), filepath.Join(dirs.Temp(), "a link")),
		dirs.EmptyTemp(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if left, err := os.ReadDir(dirs.Temp()); err != nil || len(left) != 0 {
		t.Errorf("left are %v, %v", left, err)
	}
	checkMode(t, dirs.Temp(), 0o700)

	// The folder itself is a link.
	if err := errors.Join(os.Remove(dirs.Temp()), os.Symlink(filepath.Dir(precious), dirs.Temp()), dirs.EmptyTemp()); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(dirs.Temp()); err != nil || !info.IsDir() {
		t.Errorf("the folder is %v, %v", info, err)
	}
	for _, name := range []string{precious, notes} {
		if text, err := os.ReadFile(name); string(text) != "not ours" {
			t.Errorf("%s of somebody else has %q, %v", name, text, err)
		}
	}
}

// With strange variables, another folder can be inside of the one that is emptied. The connections must not go with it. Without
// --home, the state folder belongs to this program alone, and what earlier versions have left in "tmp" goes.
func TestEmptyTempKeepsTheOtherFolders(t *testing.T) {
	for temp, root := range map[string]string{"tmp": "", "filebridge-tmp": "chosen"} {
		base := t.TempDir()
		link := filepath.Join(t.TempDir(), "link")
		if err := os.Symlink(base, link); err != nil {
			t.Skip(err)
		}
		for name, dirs := range map[string]Dirs{
			"config":              {Config: filepath.Join(base, "s", temp, "c"), Cache: "cache", Runtime: "run"},
			"cache":               {Config: "config", Cache: filepath.Join(base, "s", temp), Runtime: "run"},
			"runtime":             {Config: "config", Cache: "cache", Runtime: filepath.Join(base, "s", temp, "a", "b")},
			"config, by the link": {Config: filepath.Join(link, "s", temp, "c"), Cache: "cache", Runtime: "run"},
			"beside it":           {Config: filepath.Join(base, "s", temp+"2"), Cache: filepath.Join(base, "s"), Runtime: filepath.Join(base, "s", ".."+temp)},
		} {
			dirs.State, dirs.Root = filepath.Join(base, "s"), root
			for _, dir := range []*string{&dirs.Config, &dirs.Cache, &dirs.Runtime} {
				if !filepath.IsAbs(*dir) {
					*dir = filepath.Join(base, *dir)
				}
			}
			precious := filepath.Join(dirs.Config, "precious")
			if err := errors.Join(dirs.Create(), os.WriteFile(precious, []byte("P"), 0o600)); err != nil {
				t.Fatal(err)
			}
			if err := dirs.EmptyTemp(); (err == nil) != (name == "beside it") {
				t.Errorf("%s in %s: %v", name, temp, err)
			}
			if _, err := os.Stat(precious); err != nil {
				t.Errorf("%s in %s: %v", name, temp, err)
			}
		}
	}
}
