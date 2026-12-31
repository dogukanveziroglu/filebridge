package imports

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/connection"
	"github.com/dogukanveziroglu/filebridge/internal/imports/sshconfig"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/units"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	maxFile     = 1 << 20 // of a file with settings; the largest that anybody has are far below
	maxIncluded = 200     // files that one Include may name
	maxTogether = 8 << 20 // of all files of one Include; the reader of ssh refuses more
)

// accounts is the folder with the lists of the users and the groups. A test has one of its own.
var accounts = "/etc"

// What a disk is asked, and how long it may take for the answer. A test has a disk that does not answer.
var (
	statFile = os.Stat
	readFile = connection.ReadUsual
	findAll  = filepath.Glob
	readDir  = os.ReadDir
	diskTime = func() <-chan time.Time { return time.After(10 * time.Second) }
)

// computer is what the service knows about the computer and the user. Tests make their own.
type computer struct {
	home, user, name string
	system           string // as in runtime.GOOS
	getenv           func(string) string
	systemSSH        string                  // the folder with the settings for all users, or ""
	mayOpen          func(path string) error // see Config; nil allows everything
	// pause waits for the moment in which rclone replaces its file.
	pause func(context.Context) error
}

func thisComputer() computer {
	c := computer{getenv: os.Getenv, system: runtime.GOOS, systemSSH: "/etc/ssh", pause: pause}
	if runtime.GOOS == "windows" {
		c.systemSSH = "" // this would be a folder that every user of the computer can make
	}
	c.home, _ = os.UserHomeDir()
	c.name, _ = os.Hostname()
	if me, err := user.Current(); err == nil {
		c.user = me.Username[strings.LastIndex(me.Username, `\`)+1:] // Windows puts the domain in front
	}
	return c
}

// places returns where a program looks for its file, in its order. The first is the usual one.
// A shell can tell rclone another place, but a service does not know that.
func (c computer) places(source string) ([]string, error) {
	if !filepath.IsAbs(c.home) {
		return nil, wire.Errorf(wire.CodeInternal, "the system does not say where the home folder is")
	}
	switch source {
	case wire.ImportSSH:
		return []string{filepath.Join(c.home, ".ssh", "config")}, nil
	case wire.ImportFileZilla, wire.ImportCyberduck, wire.ImportWinSCP:
		return c.placesOfPrograms(source), nil
	case wire.ImportFilebridge:
		return nil, nil
	}
	var places []string
	folders := []string{c.getenv("XDG_CONFIG_HOME"), filepath.Join(c.home, ".config")}
	if runtime.GOOS == "windows" {
		folders = append([]string{c.getenv("APPDATA")}, folders...)
	}
	for _, folder := range folders { // fs/config/config.go:216 of rclone 1.76.1
		if filepath.IsAbs(folder) {
			places = append(places, filepath.Join(folder, "rclone", "rclone.conf"))
		}
	}
	return slices.Compact(append(places, filepath.Join(c.home, ".rclone.conf"))), nil
}

func (c computer) firstThatExists(places []string) string {
	for _, path := range places {
		if c.elsewhere(path) {
			return path
		}
		if _, err := stat(path); !errors.Is(err, fs.ErrNotExist) {
			return path // also one that cannot be looked at: the user has to hear about it
		}
	}
	return ""
}

// readFirst reads the first file that exists. rclone saves with two renames, between which there is
// no file, so it looks a few times. Another file than the first one counts only after that, and never one behind
// a place where there was a file: it can be one that rclone has not used for years.
func (c computer) readFirst(ctx context.Context, places []string) (data []byte, path string, err error) {
	const tries = 4
	left := places
	for try := range tries {
		if try > 0 {
			if err := c.pause(ctx); err != nil {
				return nil, "", err
			}
		}
		at := slices.Index(left, c.firstThatExists(left))
		if at < 0 {
			continue
		}
		left = left[:at+1]
		if now, problem := c.readSettings(left[at]); !errors.Is(problem, fs.ErrNotExist) {
			data, path, err = now, left[at], problem
			if at == 0 {
				break
			}
		}
	}
	if path == left[len(left)-1] {
		return data, path, err
	}
	return nil, "", wire.Errorf(wire.CodePathNotFound, "there is no such file; filebridge has looked at %s", strings.Join(places, " and "))
}

func pause(ctx context.Context) error {
	select {
	case <-time.After(100 * time.Millisecond):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// readSettings reads a file with settings of the user. As for ssh, nobody else may be able to change
// it: whoever can do that decides where passwords go. Its errors are wire.Errors or fs.ErrNotExist.
func (c computer) readSettings(path string) ([]byte, error) {
	data, info, err := c.readUsual(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, err
	case errors.Is(err, connection.ErrTooLarge):
		return nil, tooLarge(path)
	case errors.Is(err, connection.ErrUnusual):
		return nil, wire.Errorf(wire.CodeFileInvalid, "%s is not a file", path)
	case err != nil:
		return nil, wire.Errorf(wire.CodeFileInvalid, "cannot read the file: %w", err)
	}
	if err := distrust(path, info); err != nil {
		return nil, err
	}
	return data, nil
}

// distrust returns an error if somebody else can change a file. It says who that is, and what helps.
func distrust(path string, info fs.FileInfo) error {
	switch foreign, who := othersCanChange(info); {
	case foreign:
		return wire.Errorf(wire.CodeFileInvalid, "%s belongs to another user, so filebridge does not trust it", path)
	case who != "":
		return wire.Errorf(wire.CodeFileInvalid, "%s can change %s, so filebridge does not trust it. To correct that, run: chmod go-w '%s'",
			who, path, strings.ReplaceAll(path, "'", `'\''`))
	}
	return nil
}

func tooLarge(what string) error {
	return wire.Errorf(wire.CodeFileInvalid, "%s is larger than %s, so it is not a file with settings", what, units.Size(maxFile))
}

// readUsual reads a usual file that is not too large.
func (c computer) readUsual(path string) ([]byte, fs.FileInfo, error) {
	return c.readAtMost(path, maxFile)
}

func (c computer) readAtMost(path string, most int64) ([]byte, fs.FileInfo, error) {
	if c.elsewhere(path) {
		return nil, nil, connection.ErrUnusual
	}
	var data []byte
	var info fs.FileInfo
	var err error
	if !inTime(path, func() { data, info, err = readFile(path, most) }) {
		return nil, nil, errSilent
	}
	return data, info, err
}

func stat(path string) (fs.FileInfo, error) {
	var info fs.FileInfo
	var err error
	if !inTime(path, func() { info, err = statFile(path) }) {
		return nil, errSilent
	}
	return info, err
}

// errSilent is for a file on a disk that does not answer.
var errSilent = errors.New("its disk does not answer")

// silent has a channel for each folder whose disk has not answered in time. It is closed when the answer comes after all.
var silent sync.Map

// inTime asks a disk about a path, and reports whether the answer has come. The disk can be the one of a server that is away, and
// such a question can wait for ever. As long as it does, nobody asks about the same folder again: many connections can have their
// keys there. Without an answer, nobody may use what ask writes to.
func inTime(path string, ask func()) bool {
	folder := filepath.Dir(path)
	if open, ok := silent.Load(folder); ok {
		select {
		case <-open.(chan struct{}):
		default:
			return false
		}
	}
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		ask()
	}()
	select {
	case <-answered:
		return true
	case <-diskTime():
		silent.Store(folder, answered)
		return false
	}
}

// elsewhere reports whether a path leads to another computer. Windows signs in there as soon as
// somebody looks at it, and the path can come from a stranger. And the engine must not look into its own volumes, see Config.
func (c computer) elsewhere(path string) bool {
	return c.mayOpen != nil && c.mayOpen(path) != nil || c.system == "windows" && names.IsNetworkPath(path)
}

// isFile reports whether a usual file is there. On a disk that does not answer, there can be one, and whoever reads it hears why
// that does not work.
func (c computer) isFile(path string) bool {
	if c.elsewhere(path) {
		return false
	}
	info, err := stat(path)
	return err == nil && info.Mode().IsRegular() || errors.Is(err, errSilent)
}

// include returns the files that an Include of the ssh configuration names, in their order. A file
// that others can change does not count, as for ssh.
func (c computer) include(pattern string) (files map[string][]byte, order []string, err error) {
	if rest, ok := strings.CutPrefix(pattern, "~/"); ok {
		pattern = filepath.Join(c.home, rest)
	} else if !filepath.IsAbs(pattern) {
		pattern = filepath.Join(c.home, ".ssh", pattern)
	}
	if c.elsewhere(pattern) {
		return nil, nil, connection.ErrUnusual
	}
	names, err := c.glob(pattern)
	if err != nil {
		return nil, nil, err
	}
	if len(names) == 0 {
		// Nothing fits, or the folder is closed. As ssh does, look for a file with the pattern as its name: the answer says which it is.
		if _, err := stat(pattern); err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, fs.ErrInvalid) {
			return nil, nil, err
		}
	}
	if len(names) > maxIncluded {
		return nil, nil, errors.New("too many files")
	}
	var bad sshconfig.BadFiles
	files = make(map[string][]byte, len(names))
	together := 0
	for _, name := range names {
		if together > maxTogether {
			break
		}
		data, err := c.readSettings(name)
		if err != nil {
			why, _ := asError(err)
			bad = append(bad, sshconfig.BadFile{Name: name, Why: why})
			continue
		}
		files[name] = data
		order = append(order, name)
		together += len(data)
	}
	if len(bad) > 0 {
		return files, order, bad
	}
	return files, order, nil
}

// signs changes a pattern of ssh into one of Go. In a class of characters, only ! means that all others fit.
var signs = strings.NewReplacer(`\\`, `\\`, `\[`, `\[`, "[!", "[^", "[^", `[\^`)

// asItIs makes a pattern of Go out of a name that can have its signs in it.
var asItIs = strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`)

// find is filepath.Glob, which goes into every folder that fits. This one goes on folder by folder, because it must not even look into one
// that the engine shows itself.
func (c computer) find(pattern string) ([]string, error) {
	if c.mayOpen == nil || runtime.GOOS == "windows" { // where there are no volumes
		return findAll(pattern)
	}
	found := []string{"/"}
	for part := range strings.SplitSeq(strings.TrimPrefix(pattern, "/"), "/") {
		var next []string
		for _, folder := range found {
			if c.elsewhere(filepath.Join(folder, part)) {
				continue
			}
			names, err := findAll(filepath.Join(asItIs.Replace(folder), part))
			if err != nil {
				return nil, err
			}
			next = append(next, names...)
		}
		found = next
	}
	return found, nil
}

// glob returns the usual files that ssh takes for a pattern, in its order. filepath.Glob is close to that, but a * there also
// fits names that begin with a dot, such as the open files of an editor, and it has other signs.
func (c computer) glob(pattern string) ([]string, error) {
	pattern = filepath.Clean(pattern)
	if strings.Contains(pattern, "[[:") {
		return nil, errors.New("no classes of characters by their names")
	}
	var names []string
	var err error
	if !inTime(pattern, func() { names, err = c.find(signs.Replace(pattern)) }) {
		return nil, errSilent
	}
	if err != nil {
		return nil, err
	}
	separator := string(filepath.Separator)
	parts := strings.Split(pattern, separator)
	names = slices.DeleteFunc(names, func(name string) bool {
		for i, part := range strings.Split(name, separator) {
			if strings.HasPrefix(part, ".") && i < len(parts) && !strings.HasPrefix(strings.TrimPrefix(parts[i], `\`), ".") {
				return true
			}
		}
		return !c.isFile(name)
	})
	slices.Sort(names) // the whole paths, and not folder by folder
	return names, nil
}
