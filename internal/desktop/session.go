// Package desktop opens files of servers in the programs of the user. No file is started as a program, whatever its name, its first bytes, its rights or
// its type say. See docs/design/browser.md, section 3, "Files that are open in a program".
package desktop

import (
	"runtime"
	"slices"
	"strings"
)

// Session says on which desktop something appears: the variables with which programs find it, by their names. nil is for somebody who sits in front of no
// desktop of this computer, such as at the other end of SSH.
type Session map[string]string

// variables are all that a program on Linux needs to find the desktop, and nothing with which somebody could make it do something else, such as PATH.
var variables = []string{"DISPLAY", "WAYLAND_DISPLAY", "XAUTHORITY", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS", "XDG_CURRENT_DESKTOP", "XDG_SESSION_TYPE",
	"XDG_SESSION_DESKTOP", "DESKTOP_SESSION", "KDE_FULL_SESSION", "KDE_SESSION_VERSION", "GNOME_DESKTOP_SESSION_ID", "XDG_MENU_PREFIX", "XDG_DATA_HOME", "XDG_DATA_DIRS", "XDG_CONFIG_HOME", "XDG_CONFIG_DIRS"}

// here is for systems on which a program needs no variable to find the desktop of its user.
const here = "FILEBRIDGE_DESKTOP"

// From returns the desktop of a program with this environment, or nil.
func From(getenv func(string) string) Session {
	if getenv("SSH_CONNECTION") != "" {
		return nil
	}
	s := Session{}
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		s[here] = "1"
		return s
	}
	for _, name := range variables {
		if value := getenv(name); value != "" {
			s[name] = value
		}
	}
	return Only(s)
}

// Only returns the part of some variables that a session can have, or nil if that is no desktop.
func Only(given map[string]string) Session {
	s := Session{}
	for name, value := range given {
		if (slices.Contains(variables, name) || name == here) && value != "" && !strings.ContainsAny(value, "\x00\n") {
			s[name] = value
		}
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		if s[here] == "" {
			return nil
		}
		return s
	}
	if s["DISPLAY"] == "" && s["WAYLAND_DISPLAY"] == "" {
		return nil
	}
	delete(s, here)
	return s
}
