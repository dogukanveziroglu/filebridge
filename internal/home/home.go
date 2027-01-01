// Package home knows the engine's directories and its runtime file. The engine and
// its clients share it, so it does not import rclone.
package home

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/usersession"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	appName     = "filebridge"
	runtimeName = "engine.json"

	runtimeInConfig = "run" // the runtime folder on Linux without XDG_RUNTIME_DIR
)

// Dirs are the engine's directories. See docs/design/engine.md, section 2.
type Dirs struct {
	Config  string
	State   string
	Cache   string
	Runtime string
	// Root is the folder that the user has chosen for all four, or empty.
	Root string
}

// ErrNoEngine means that no runtime file exists.
var ErrNoEngine = errors.New("no engine is running")

// Resolve returns the directories. A non-empty override (--home or
// FILEBRIDGE_HOME) puts all four below it. Nothing is created.
func Resolve(override string) (Dirs, error) {
	if override != "" {
		root, err := filepath.Abs(override)
		if err != nil {
			return Dirs{}, fmt.Errorf("home folder: %w", err)
		}
		return Dirs{
			Config:  filepath.Join(root, "config"),
			State:   filepath.Join(root, "state"),
			Cache:   filepath.Join(root, "cache"),
			Runtime: filepath.Join(root, "run"),
			Root:    root,
		}, nil
	}
	return platformDirs(runtime.GOOS, os.Getenv, os.UserHomeDir)
}

// platformDirs takes the system as arguments so that every table row can be tested
// everywhere.
func platformDirs(goos string, getenv func(string) string, userHome func() (string, error)) (Dirs, error) {
	if goos == "windows" {
		base := getenv("LOCALAPPDATA")
		if !filepath.IsAbs(base) {
			return Dirs{}, errors.New("LOCALAPPDATA is not set to a full path")
		}
		root := filepath.Join(base, appName)
		return Dirs{
			Config:  root,
			State:   root,
			Cache:   filepath.Join(root, "cache"),
			Runtime: filepath.Join(root, "run"),
		}, nil
	}

	user, err := userHome()
	if err != nil {
		return Dirs{}, err
	}
	if !filepath.IsAbs(user) {
		return Dirs{}, fmt.Errorf("the user's home folder %q is not a full path", user)
	}
	if goos == "darwin" {
		root := filepath.Join(user, "Library", "Application Support", appName)
		return Dirs{
			Config:  root,
			State:   root,
			Cache:   filepath.Join(user, "Library", "Caches", appName),
			Runtime: filepath.Join(root, "run"),
		}, nil
	}

	xdg := func(variable string, standard ...string) string {
		// The XDG specification says to ignore a value that is not a full path.
		if dir := getenv(variable); filepath.IsAbs(dir) {
			return filepath.Join(dir, appName)
		}
		return filepath.Join(append([]string{user}, standard...)...)
	}
	dirs := Dirs{
		Config: xdg("XDG_CONFIG_HOME", ".config", appName),
		State:  xdg("XDG_STATE_HOME", ".local", "state", appName),
		Cache:  xdg("XDG_CACHE_HOME", ".cache", appName),
	}
	dirs.Runtime = filepath.Join(dirs.Config, runtimeInConfig)
	if dir := getenv("XDG_RUNTIME_DIR"); filepath.IsAbs(dir) {
		dirs.Runtime = filepath.Join(dir, appName)
	}
	return dirs, nil
}

// Create makes all directories with mode 0700, or on Windows with an access list that says the same. It fails if they are in a place where every
// user of the computer could replace them, or if others can look into them all the same.
func (d Dirs) Create() error {
	if d.Root != "" {
		if err := closeAround(d.Root); err != nil {
			return err
		}
	}
	for _, dir := range []string{d.Config, d.State, d.Cache, d.Runtime} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		if err := d.close(dir); err != nil {
			return err
		}
	}
	return nil
}

// CreateRuntime makes the runtime folder again while an engine runs, because the system deletes it at the end of a session. It makes no other one: the disk
// with them can be going away at this very moment, and an empty folder in their place would be the home of the next engine.
func (d Dirs) CreateRuntime() error {
	if err := os.Mkdir(d.Runtime, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err // also if the folder around it is gone
	}
	return d.close(d.Runtime)
}

// Check looks at the directories once more. Under the locks, nobody can exchange them any more, but somebody could have done it before.
func (d Dirs) Check() error {
	for _, dir := range []string{d.Config, d.State, d.Cache, d.Runtime} {
		if err := d.close(dir); err != nil {
			return err
		}
	}
	return nil
}

// close closes one of the directories for others, and looks whether that has worked. A disk can say yes to a mode and keep its own, such as a share
// that is mounted with one mode for all that is in it. Then every user of the computer could read the runtime file, and have all rights at the engine.
func (d Dirs) close(dir string) error {
	err := shut(dir)
	if keepsNoModes(dir, err) {
		return d.isOpenFor(dir)
	}
	if err != nil {
		return err
	}
	return checkPlace(dir)
}

// isOpenFor is the error about one of the directories into which others can look because of its disk. Somebody can have worked there for a long time,
// so it says how to go on without losing anything.
func (d Dirs) isOpenFor(dir string) error {
	move := "move that folder to a disk that keeps them, and put a link to it in its place"
	if d.Root != "" {
		move = fmt.Sprintf("move the whole folder %s to a disk that keeps them, and name its new place with --home", d.Root)
	}
	why, change := "keeps no permissions", "mount the disk so that only you can use it, for example with file_mode=0600,dir_mode=0700 for a share of Windows or Samba and with umask=0077 for a stick"
	if ignoresOwners(dir) {
		why, change = "ignores permissions", "select the disk in Finder, choose Get Info, and switch off “Ignore ownership on this volume”"
	}
	return fmt.Errorf("other users of this computer can look into %s, because its disk %s. Whoever reads the files there can use filebridge as you do, so it does not work there. "+
		"Nothing is lost. If an engine still runs there, end it. Then %s, or %s", dir, why, change, move)
}

// closeFolder closes a folder for others, who can have got in if it exists already. That also fails when it
// belongs to somebody else, who could otherwise replace our files.
func closeFolder(dir string) error {
	if err := shut(dir); err != nil {
		return err
	}
	return checkPlace(dir)
}

// Close closes a folder of the engine that can be a link to somewhere else, and returns an error if anybody but this user can
// change what is in it all the same: such as on a disk that knows no permissions.
func Close(dir string) error {
	if err := closeFolder(dir); err != nil {
		return err
	}
	return checkOwner(dir)
}

// IsClosed reports whether others cannot even read what is in a folder.
func IsClosed(dir string) bool { return isClosed(dir) }

// MakeFolder makes a folder that is closed for others from the start, with the folders above it.
func MakeFolder(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil || runtime.GOOS != "windows" {
		return err
	}
	return closeFolder(dir)
}

// Temp is the folder for files that are needed only for a moment. Some backends keep a whole file there during an
// upload. The engine empties it at each start, and --home can lead to a folder that somebody uses for other things too. So
// there it has a name that nobody else gives to a folder.
func (d Dirs) Temp() string {
	if d.Root != "" {
		return filepath.Join(d.State, appName+"-tmp")
	}
	return filepath.Join(d.State, "tmp")
}

// UseTemp makes this process, with rclone and all libraries, use that folder and not the one of the system.
func (d Dirs) UseTemp() error {
	return errors.Join(os.Setenv("TMPDIR", d.Temp()), os.Setenv("TMP", d.Temp()), os.Setenv("TEMP", d.Temp()))
}

// EmptyTemp makes the folder, and deletes what a crash has left in it. Only the engine that holds the locks may call
// it. It refuses if another of its folders is in there, as strange XDG variables can have it: that would delete the
// connections.
func (d Dirs) EmptyTemp() error {
	temp, err := names.RealPath(d.State)
	if err != nil {
		return err
	}
	temp = filepath.Join(temp, filepath.Base(d.Temp()))
	for _, dir := range []string{d.Config, d.Cache, d.Runtime} {
		at, err := names.RealPath(dir)
		if err != nil {
			return err
		}
		if in, err := filepath.Rel(temp, at); err == nil && filepath.IsLocal(in) {
			return fmt.Errorf("%s is inside of %s, which is emptied at each start; choose another place for one of them", dir, d.Temp())
		}
	}
	return errors.Join(os.RemoveAll(d.Temp()), os.Mkdir(d.Temp(), 0o700))
}

// WriteRuntime writes engine.json atomically with mode 0600.
func (d Dirs) WriteRuntime(f wire.RuntimeFile) error {
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	// Only the engine that holds the lock writes here, so one fixed name is enough,
	// and a copy left behind by a crash is replaced instead of piling up.
	tmp := d.runtimeFile() + ".tmp"
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := writeNew(tmp, data); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, d.runtimeFile()); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// writeNew creates a file that must not exist. A file that is already there could
// have a wider mode or be a link to somewhere else.
func writeNew(name string, data []byte) error {
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// ReadRuntime reads engine.json. It returns ErrNoEngine when there is none. The file holds
// the key that proves the engine's identity, so it has to be one that only this user can
// have written, and nobody else can read.
func (d Dirs) ReadRuntime() (wire.RuntimeFile, error) {
	// On Windows another program can briefly deny an open, both when checking ownership and when reading.
	// The engine can have replaced its file in the meantime, so repeat all the checks with each read.
	end := time.Now().Add(busyLimit)
	for pause := 5 * time.Millisecond; ; pause = min(2*pause, 100*time.Millisecond) {
		f, err := d.readRuntime()
		if !isBusy(err) || !time.Now().Before(end) {
			return f, err
		}
		time.Sleep(min(pause, time.Until(end)))
	}
}

func (d Dirs) readRuntime() (wire.RuntimeFile, error) {
	// Where others can exchange the folder, no engine starts, but one of them could pose as one.
	if err := checkPlace(d.Runtime); errors.Is(err, fs.ErrNotExist) {
		return wire.RuntimeFile{}, ErrNoEngine
	} else if err != nil {
		return wire.RuntimeFile{}, err
	}
	// The folder first: afterwards, nobody else can exchange the file.
	for _, path := range []string{d.Runtime, d.runtimeFile()} {
		if err := checkOwner(path); errors.Is(err, fs.ErrNotExist) {
			return wire.RuntimeFile{}, ErrNoEngine
		} else if err != nil {
			return wire.RuntimeFile{}, err
		}
	}
	// Whoever has read it knows the key too, and can pose as the engine as soon as that has ended.
	if isOpen(d.Runtime) && isOpen(d.runtimeFile()) {
		return wire.RuntimeFile{}, d.isOpenFor(d.Runtime)
	}
	data, err := os.ReadFile(d.runtimeFile())
	if errors.Is(err, fs.ErrNotExist) {
		return wire.RuntimeFile{}, ErrNoEngine
	}
	if err != nil {
		return wire.RuntimeFile{}, err
	}
	var f wire.RuntimeFile
	if err := json.Unmarshal(data, &f); err != nil {
		return wire.RuntimeFile{}, fmt.Errorf("%s: %w", d.runtimeFile(), err)
	}
	return f, nil
}

// busyLimit is how long ReadRuntime and RemoveRuntime wait for others to close the file.
const busyLimit = 5 * time.Second

// RemoveRuntime deletes engine.json. It is not an error when there is none. Clients read the file at any moment, above all the one that waits for the
// end of the engine, and Windows deletes no file that somebody has open.
func (d Dirs) RemoveRuntime() error {
	for end := time.Now().Add(busyLimit); ; time.Sleep(5 * time.Millisecond) {
		err := os.Remove(d.runtimeFile())
		if err == nil || errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if !isBusy(err) || time.Now().After(end) {
			return err
		}
	}
}

// Elsewhere returns the same folders with the other runtime folders in which an engine with this Config has its file. XDG_RUNTIME_DIR is only set
// in a session: an engine from the desktop is not where cron looks for it, and one that cron has started is not where the desktop does. The
// file has to name the Config, because another user of the same account, such as a test, can have engines of its own.
func (d Dirs) Elsewhere() (all []Dirs) {
	if d.Root != "" || runtime.GOOS != "linux" {
		return nil
	}
	places := []string{filepath.Join(d.Config, runtimeInConfig)}
	if session := usersession.Folder(); session != "" {
		places = append(places, filepath.Join(session, appName))
	}
	for _, place := range places {
		other := d
		if other.Runtime = place; place == d.Runtime {
			continue
		}
		if f, err := other.ReadRuntime(); err == nil && f.Config == d.Config {
			all = append(all, other)
		}
	}
	return all
}

func (d Dirs) runtimeFile() string { return filepath.Join(d.Runtime, runtimeName) }
