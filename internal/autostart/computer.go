package autostart

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
)

// computer is what this package needs to know of the system. Tests make one of their own.
type computer struct {
	goos   string
	getenv func(string) string
	home   string // of the user
	temps  []string

	ways    func(ctx context.Context) ([]way, error) // the first one is used, and the others can have been
	wayNote func(ctx context.Context, e Engine) string
	// icon is what brings the icon in the tray at the sign-in, or nil where there never is such a thing. Without needsIcon, what starts the engine
	// brings the icon too.
	icon      way
	needsIcon bool
	// begin starts an engine in the background, if the system does that by itself. false means that it does not.
	begin func(ctx context.Context, e Engine) (*Begun, bool, error)
	// sessionHas reports whether programs that start with the session have a variable.
	sessionHas func(ctx context.Context, name string) bool
	close      func() // when nobody asks it any more
}

func this() *computer {
	c := &computer{goos: runtime.GOOS, getenv: os.Getenv, temps: temporaryFolders()}
	c.home, _ = os.UserHomeDir() // the ways say what is missing
	c.begin = func(context.Context, Engine) (*Begun, bool, error) { return nil, false, nil }
	c.sessionHas = func(context.Context, string) bool { return false }
	c.wayNote = func(context.Context, Engine) string { return "" }
	c.close = func() {}
	c.system()
	return c
}

// temporaryFolders are those that the system or the user empties. The engine has a TMPDIR of its own, which says nothing about them.
func temporaryFolders() []string {
	switch runtime.GOOS {
	case "darwin":
		return []string{"/tmp", "/private/tmp", "/var/folders", "/private/var/folders"}
	case "windows":
		return []string{filepath.Join(os.Getenv("LOCALAPPDATA"), "Temp")}
	default:
		return []string{"/tmp", "/var/tmp"}
	}
}

// log is where an engine writes what it says, if it has no terminal and the system does not keep that.
func (c *computer) log(e Engine) string {
	if c.goos == "darwin" { // launchd opens it before the engine runs, and the disk with the state can be missing then
		return filepath.Join(c.home, "Library", "Logs", e.name()+".log")
	}
	return filepath.Join(e.State, "engine.log")
}
