// Package autostart lets the system of this computer start the engine: when the user signs in, and in the background. It needs no
// administrator, and it changes nothing that filebridge has not made. See docs/design/engine.md, section 10. It does not import rclone.
package autostart

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// Unattended is the option of "engine run" and "engine start" for an engine that no person has started: it waits for a home folder that is not
// there yet and makes none, and gives up after some crashes.
const Unattended = "--unattended"

// An Engine is one that the system can start.
type Engine struct {
	Program string // the full path of the program
	Home    string // the folder of --home, or "" for the standard folders
	State   string // its state folder
}

// State is what the system does when the user signs in.
type State struct {
	On bool
	// File is where that is written, or "" if there is nothing.
	File string
	// Program is the one that is started, if it is not the one that was asked about.
	Program string
	// Problem says why no engine will start although it is on, or why filebridge cannot switch it.
	Problem string
	// CanRepair is whether to switch it on once more ends the problem.
	CanRepair bool
	// Notes have what else a person should know.
	Notes []string
}

// NotOursError means that filebridge has not made what is at its place, or not as it is now. It is never changed or deleted.
type NotOursError struct {
	Place     string
	IsChanged bool // filebridge has made it, and somebody has changed it since
}

func (e *NotOursError) Error() string {
	if e.IsChanged {
		return fmt.Sprintf("somebody has changed %s since filebridge has made it, so filebridge leaves it as it is. If you do not need it, delete it yourself and try again", e.Place)
	}
	return fmt.Sprintf("%s was not made by filebridge, so filebridge leaves it as it is. If you do not need it, delete it yourself and try again", e.Place)
}

// way is one of the ways in which a system starts programs when a user signs in.
type way interface {
	// look finds out what is there for an engine. Its Program is always set if filebridge has made it. A NotOursError comes with a State too.
	look(ctx context.Context, e Engine) (State, error)
	// on and off are only called after look has returned no error.
	on(ctx context.Context, e Engine) error
	off(ctx context.Context, e Engine) error
}

// Look says whether the system starts an engine when the user signs in.
func Look(ctx context.Context, e Engine) (State, error) {
	c := this()
	defer c.close()
	return look(ctx, c, e)
}

func look(ctx context.Context, c *computer, e Engine) (State, error) {
	all, err := c.ways(ctx)
	if err != nil {
		return State{}, err
	}
	var found State
	for _, w := range all {
		s, err := w.look(ctx, e)
		if notOurs, ok := errors.AsType[*NotOursError](err); ok {
			s.Problem = upper(notOurs.Error()) + "."
		} else if err != nil {
			return State{}, err
		}
		s.CanRepair = s.Problem != "" && err == nil
		if s.File != "" && (found.File == "" || s.On && !found.On) {
			found = s
		}
	}
	found.Notes = c.notes(ctx, e)
	if c.needsIcon && found.On && found.Problem == "" {
		if s, err := c.icon.look(ctx, e); err != nil || !s.On {
			found.Notes = append(found.Notes, "At the sign-in, the icon in the tray does not come by itself, because its file is missing or was changed. The engine starts all the same.")
		}
	}
	isThis := found.Program == e.Program
	if isThis {
		found.Program = ""
	}
	switch {
	case found.Problem != "" || !found.On:
	case isThis && !exists(e.Program): // an engine goes on when somebody moves or deletes its program
		found.Problem = upper(isGone(e.Program)) + "."
	case found.Program == "":
	case !exists(found.Program):
		found.Problem, found.CanRepair = fmt.Sprintf("The program that it starts is not there any more: %s. Switch it on again to start this one.", found.Program), true
	default:
		found.Problem, found.CanRepair = fmt.Sprintf("It starts another program than this one: %s. Switch it on again to start this one.", found.Program), true
	}
	return found, nil
}

// On lets the system start an engine when the user signs in. It starts none now. If it was on already, for another program, that one is replaced.
func On(ctx context.Context, e Engine) error {
	c := this()
	defer c.close()
	return on(ctx, c, e)
}

func on(ctx context.Context, c *computer, e Engine) error {
	for _, path := range []string{e.Program, e.Home} {
		// Neither the files of systemd nor those of a desktop, nor XML, can have them.
		if !utf8.ValidString(path) || strings.ContainsFunc(path, unicode.IsControl) {
			return fmt.Errorf("the path %q has characters that the settings of this system cannot have. Rename the folder or the file and try again", path)
		}
	}
	if !exists(e.Program) {
		return errors.New(isGone(e.Program))
	}
	all, err := c.ways(ctx)
	if err != nil {
		return err
	}
	for _, w := range all { // first, so that either everything is changed or nothing
		if _, err := w.look(ctx, e); err != nil {
			return err
		}
	}
	if err := all[0].on(ctx, e); err != nil {
		return err
	}
	for _, w := range all[1:] { // or the engine would be started twice
		if err := w.off(ctx, e); err != nil {
			return err
		}
	}
	if c.icon != nil { // look says if that has not worked, and the engine does not need it
		if _, err := c.icon.look(ctx, e); err == nil && c.needsIcon {
			_ = c.icon.on(ctx, e)
		} else if err == nil {
			_ = c.icon.off(ctx, e)
		}
	}
	return nil
}

// Off takes back what On has done. An engine that runs goes on.
func Off(ctx context.Context, e Engine) error {
	c := this()
	defer c.close()
	return off(ctx, c, e)
}

func off(ctx context.Context, c *computer, e Engine) error {
	all, err := c.ways(ctx)
	if err != nil {
		return err
	}
	for _, w := range all {
		if _, err := w.look(ctx, e); err != nil {
			return err
		}
	}
	for _, w := range all {
		if err := w.off(ctx, e); err != nil {
			return err
		}
	}
	if c.icon != nil {
		if _, err := c.icon.look(ctx, e); err == nil {
			return c.icon.off(ctx, e)
		}
	}
	return nil
}

// This returns the program that runs now. If the user has started it through a link, it is the path of the link: the file behind it often has the
// version in its path, and is gone after an update.
func This() (string, error) {
	program, err := os.Executable()
	if err != nil {
		return "", err
	}
	named, err := exec.LookPath(os.Args[0])
	if err == nil {
		named, err = filepath.Abs(named)
	}
	if err == nil && isSame(named, program) {
		return named, nil
	}
	return program, nil
}

// isGone is for a program that runs and has no file any more. Only the one at its new place can write that place down.
func isGone(program string) string {
	return fmt.Sprintf("the program that runs now is not at its place any more: %s. Nothing can start it from there. Stop the engine, start the program where it is now, and switch this on with that one", program)
}

func isSame(a, b string) bool {
	x, err := os.Stat(a)
	if err != nil {
		return false
	}
	y, err := os.Stat(b)
	return err == nil && os.SameFile(x, y)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return !errors.Is(err, fs.ErrNotExist)
}

// name is the one of an engine for the system. Each home folder has an engine of its own, and so a name of its own.
func (e Engine) name() string {
	if e.Home == "" {
		return "filebridge"
	}
	sum := sha256.Sum256([]byte(e.Home))
	return "filebridge-" + hex.EncodeToString(sum[:4])
}

// line returns the program and its arguments.
func (e Engine) line(args ...string) []string {
	line := []string{e.Program}
	if e.Home != "" {
		line = append(line, "--home", e.Home)
	}
	return append(append(line, args...), Unattended)
}

// wanted are the variables that an engine needs from the terminal in which it is switched on, because the session may not have them. None of them
// has a secret in it. On Linux these are its folders, if somebody has chosen others. launchd has a PATH without /usr/local and Homebrew, and some
// connections start a program such as ssh. And whoever wants no icon does not want it at the sign-in either.
func (e Engine) wanted(c *computer) (all [][2]string) {
	var names []string
	if c.goos == "darwin" {
		names = []string{"PATH"}
	} else if e.Home == "" {
		names = []string{"XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"}
	}
	for _, name := range names {
		value := c.getenv(name)
		if value != "" && utf8.ValidString(value) && !strings.ContainsFunc(value, unicode.IsControl) && (name == "PATH" || filepath.IsAbs(value)) {
			all = append(all, [2]string{name, value})
		}
	}
	if c.getenv(IconVariable) == "off" {
		all = append(all, [2]string{IconVariable, "off"})
	}
	return all
}

// notes are about this computer, and are true whether it is on or off.
func (c *computer) notes(ctx context.Context, e Engine) (all []string) {
	if note := c.wayNote(ctx, e); note != "" {
		all = append(all, note)
	}
	var missing []string
	for _, name := range []string{"HTTPS_PROXY", "HTTP_PROXY", "ALL_PROXY", "NO_PROXY", "SSL_CERT_FILE", "SSL_CERT_DIR"} {
		if value := cmp.Or(c.getenv(name), c.getenv(strings.ToLower(name))); value != "" && !c.sessionHas(ctx, name) {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		all = append(all, fmt.Sprintf("The program that you use now has settings from its terminal that an engine does not get when you sign in: %s. "+
			"filebridge does not keep them, because they can have a password in them. Set them for your whole session if a server needs them.", strings.Join(missing, ", ")))
	}
	if folder := c.temporary(e.Program); folder != "" {
		all = append(all, fmt.Sprintf("The program is in %s, which is emptied now and then. Put it in another folder first, and switch this on with it there.", folder))
	}
	return all
}

// temporary returns the folder for temporary files in which a program is, or "".
func (c *computer) temporary(program string) string {
	for _, folder := range c.temps {
		if in, err := filepath.Rel(folder, program); err == nil && filepath.IsLocal(in) {
			return folder
		}
	}
	return ""
}

func upper(text string) string {
	first, size := utf8.DecodeRuneInString(text)
	return string(unicode.ToUpper(first)) + text[size:]
}

// maxRunLine is how long a line may be that Windows starts: https://learn.microsoft.com/en-us/windows/win32/setupapi/run-and-runonce-registry-keys
const maxRunLine = 260

func checkLength(line string) error {
	if n := len(utf16.Encode([]rune(line))); n > maxRunLine {
		return fmt.Errorf("the line that starts the engine has %d characters, and Windows starts none with more than %d. Put the program or its home folder in a place with a shorter path", n, maxRunLine)
	}
	return nil
}
