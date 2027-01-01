package autostart

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// This file has the texts and rules of Linux. They are tried on every system.

// The engine counts its crashes by itself too, see Attempts. systemd also knows of a program that is not there any more.
const unitText = `# This file belongs to filebridge, and "filebridge engine at-sign-in off" deletes it. If you change it, filebridge leaves
# it alone from then on. For settings of your own, use: systemctl --user edit %UNIT%
# %SIGN%
[Unit]
Description=filebridge, which shows and copies files of your servers
StartLimitIntervalSec=300
StartLimitBurst=5

[Service]
Type=exec
%ENVIRONMENT%ExecStart=%START%
Restart=on-failure
RestartSec=5
RestartPreventExitStatus=3
KillMode=mixed
TimeoutStopSec=90

[Install]
WantedBy=default.target
`

// unit writes the unit of the user for systemd. What it says, startOnce in system_linux.go says too.
func unit(e Engine, environment [][2]string) string {
	var env strings.Builder
	for _, v := range environment {
		fmt.Fprintf(&env, "Environment=%s\n", unitWord(v[0]+"="+v[1]))
	}
	line := e.line("engine", "run")
	var start []string
	if strings.ContainsAny(line[0], "'\"\\$") { // systemd refuses quotes in the path of a program, and puts nothing in the place of $$ there
		start = []string{"/bin/sh", "-c", unitArgument(`exec "$0" "$@"`)}
	} else {
		start, line = []string{line[0]}, line[1:]
		if !isPlain(start[0]) {
			start[0] = unitWord(start[0])
		}
	}
	for _, word := range line {
		start = append(start, unitArgument(word))
	}
	return signed(e.Program, strings.NewReplacer("%UNIT%", e.name(), "%ENVIRONMENT%", env.String(), "%START%", strings.Join(start, " ")).Replace(unitText))
}

// unitWord protects a word in a unit: https://www.freedesktop.org/software/systemd/man/latest/systemd.syntax.html
func unitWord(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`).Replace(s) + `"`
}

// unitArgument is unitWord for the argument of a command, where systemd also puts variables in.
func unitArgument(s string) string {
	if isPlain(s) {
		return s
	}
	return strings.ReplaceAll(unitWord(s), "$", "$$")
}

// isPlain reports whether a word needs no protection anywhere.
func isPlain(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("/.-_+,:@", r)
	})
}

func shellLine(words []string) string {
	line := make([]string, len(words))
	for i, word := range words {
		line[i] = word
		if !isPlain(word) {
			line[i] = "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
		}
	}
	return strings.Join(line, " ")
}

const desktopText = `# This file belongs to filebridge, and "filebridge engine at-sign-in off" deletes it. If you change it, filebridge leaves
# it alone from then on.
# %SIGN%
[Desktop Entry]
Type=Application
Version=1.0
Name=filebridge
Comment=%COMMENT%
Exec=%START%
Terminal=false
NoDisplay=true
`

// desktopEntry writes the file with which a desktop starts something: https://specifications.freedesktop.org/autostart-spec/latest/
func desktopEntry(e Engine, environment [][2]string) string {
	return desktopLine(e, environment, "Starts filebridge in the background when you sign in", "engine", "start")
}

// iconEntry is for the icon in the tray, if systemd starts the engine: that is there before the desktop.
func iconEntry(e Engine, environment [][2]string) string {
	return desktopLine(e, environment, "Shows the icon of filebridge in the tray when you sign in", "tray", "run")
}

func desktopLine(e Engine, environment [][2]string, comment string, args ...string) string {
	line := e.line(args...)
	if strings.ContainsAny(e.Program, "'\"\\$%`=") { // GNOME looks for the program before it has read all of that, and env takes a = for a variable
		line = append([]string{"/bin/sh", "-c", `exec "$0" "$@"`}, line...)
	}
	if len(environment) > 0 {
		first := []string{"/usr/bin/env"}
		for _, v := range environment {
			first = append(first, v[0]+"="+v[1])
		}
		line = append(first, line...)
	}
	for i, word := range line {
		if !isPlain(word) { // some desktops know no quotes at all
			line[i] = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "`", "\\`", `$`, `\$`, `%`, `%%`).Replace(word) + `"`
		}
	}
	start := strings.ReplaceAll(strings.Join(line, " "), `\`, `\\`) // all values are read in this way once more
	return signed(e.Program, strings.NewReplacer("%COMMENT%", comment, "%START%", start).Replace(desktopText))
}

// inFile is a way that is a file, and for systemd also a link to it.
type inFile struct {
	folder string // with the files of the system
	name   func(e Engine) string
	text   func(e Engine) string
	link   string // the folder with the links to what is started, or ""
	reload func(ctx context.Context)
}

func (f inFile) path(e Engine) string { return filepath.Join(f.folder, f.name(e)) }

// linkTo returns the path of the link, and whether it is there and leads to our file.
func (f inFile) linkTo(e Engine) (link string, isThere bool, err error) {
	link = filepath.Join(f.link, f.name(e))
	target, err := os.Readlink(link)
	if errors.Is(err, fs.ErrNotExist) {
		return link, false, nil
	}
	if err != nil {
		return link, false, &NotOursError{Place: link}
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(f.link, target)
	}
	if filepath.Clean(target) != f.path(e) {
		return link, false, &NotOursError{Place: link}
	}
	return link, true, nil
}

func (f inFile) look(_ context.Context, e Engine) (State, error) {
	path := f.path(e)
	text, program, err := readOurs(path)
	notOurs, isThere := errors.AsType[*NotOursError](err)
	if err != nil && !isThere {
		return State{}, err
	}
	if isThere && f.link == "" {
		return State{On: true, File: notOurs.Place}, err // most likely, at least
	}
	on := text != ""
	if f.link != "" {
		_, isLinked, linkErr := f.linkTo(e)
		if linkErr != nil {
			return State{File: path}, linkErr
		}
		on = isLinked
	}
	if err != nil {
		return State{On: on, File: path}, err
	}
	if text == "" { // a link that leads nowhere starts nothing
		return State{}, nil
	}
	return State{On: on, File: path, Program: program}, nil
}

func (f inFile) on(ctx context.Context, e Engine) error {
	if err := writeOurs(f.path(e), f.text(e)); err != nil {
		return err
	}
	if f.link != "" {
		link, isThere, err := f.linkTo(e)
		if err != nil {
			return err
		}
		if !isThere {
			if err := os.MkdirAll(f.link, 0o700); err != nil {
				return err
			}
			if err := os.Symlink(f.path(e), link); err != nil {
				return err
			}
		}
	}
	f.reload(ctx)
	return nil
}

func (f inFile) off(ctx context.Context, e Engine) error {
	if f.link != "" {
		link, isThere, err := f.linkTo(e)
		if err == nil && isThere {
			err = os.Remove(link)
		}
		if err != nil {
			return err
		}
	}
	if !exists(f.path(e)) {
		return nil
	}
	if err := removeOurs(f.path(e)); err != nil {
		return err
	}
	f.reload(ctx)
	return nil
}

// linux has the rules of Linux. manager connects to the systemd of the user, and is asked once.
func (c *computer) linux(isBooted bool, manager func() (systemd, error), lingers func() bool) {
	config := func(getenv func(string) string) string {
		if folder := getenv("XDG_CONFIG_HOME"); filepath.IsAbs(folder) {
			return folder
		}
		return filepath.Join(c.home, ".config")
	}
	// systemd looks only where its own variables lead.
	session := func(ctx context.Context) map[string]string {
		m, err := manager()
		if err != nil {
			return nil
		}
		all, _ := m.environment(ctx)
		return all
	}
	c.ways = func(ctx context.Context) ([]way, error) {
		if !filepath.IsAbs(c.home) {
			return nil, errors.New("HOME is not set to the full path of your home folder")
		}
		units := filepath.Join(config(func(name string) string { return session(ctx)[name] }), "systemd", "user")
		bySystemd := inFile{folder: units,
			name: func(e Engine) string { return e.name() + ".service" },
			link: filepath.Join(units, "default.target.wants"),
			text: func(e Engine) string { return unit(e, e.wanted(c)) },
			reload: func(ctx context.Context) {
				if m, err := manager(); err == nil { // otherwise it reads the files at the next sign-in
					_ = m.reload(ctx)
				}
			}}
		byDesktop := inFile{folder: filepath.Join(config(c.getenv), "autostart"),
			name:   func(e Engine) string { return e.name() + ".desktop" },
			text:   func(e Engine) string { return desktopEntry(e, e.wanted(c)) },
			reload: func(context.Context) {}}
		c.needsIcon = isBooted
		c.icon = inFile{folder: byDesktop.folder,
			name:   func(e Engine) string { return e.name() + "-tray.desktop" },
			text:   func(e Engine) string { return iconEntry(e, e.wanted(c)) },
			reload: func(context.Context) {}}
		if isBooted {
			return []way{bySystemd, byDesktop}, nil
		}
		return []way{byDesktop, bySystemd}, nil
	}
	c.wayNote = func(ctx context.Context, e Engine) string {
		if !isBooted {
			return "Only a desktop reads that file. On a computer without one, cron can start filebridge: run crontab -e and add this line: @reboot " +
				strings.ReplaceAll(shellLine(e.line("engine", "start")), "%", `\%`)
		}
		if s := session(ctx); s["DISPLAY"]+s["WAYLAND_DISPLAY"] != "" || lingers() {
			return ""
		}
		return "Nobody is at a desktop of this computer now. Without one, filebridge runs only as long as you are signed in somewhere, and ends with your last session. " +
			"To let it run from the start of this computer on, use: loginctl enable-linger"
	}
	c.sessionHas = func(ctx context.Context, name string) bool {
		s := session(ctx)
		return s[name]+s[strings.ToLower(name)] != ""
	}
	c.begin = func(ctx context.Context, e Engine) (*Begun, bool, error) {
		if !isBooted {
			return nil, false, nil
		}
		m, err := manager()
		if err != nil {
			return nil, false, nil // such as in a terminal of another user
		}
		ways, err := c.ways(ctx)
		if err != nil {
			return nil, false, err
		}
		name := e.name() + ".service"
		if s, err := ways[0].look(ctx, e); err == nil && s.On && s.Program == e.Program {
			err = m.reload(ctx)
			if err == nil {
				err = m.start(ctx, name)
			}
			if err != nil {
				return nil, false, err
			}
		} else {
			name = e.name() + "-started.service" // the other one can be there and mean another program
			if err := m.startOnce(ctx, name, e, c.terminal()); err != nil {
				return nil, false, err
			}
		}
		return &Begun{Ended: func(ctx context.Context) bool { return m.hasEnded(ctx, name) }, Log: "journalctl --user -u " + name}, true, nil
	}
}

// notOfTheEngine are variables that say something about the process that has them and not about the user.
var notOfTheEngine = regexp.MustCompile(`^(_|PWD|OLDPWD|SHLVL|TERM|COLUMNS|LINES|RCLONE_CONFIG|INVOCATION_ID|JOURNAL_STREAM|SYSTEMD_EXEC_PID|MANAGERPID|MANAGERPIDFDID|NOTIFY_SOCKET|LISTEN_.*|WATCHDOG_.*|MEMORY_PRESSURE_.*|FDSTORE|MAINPID)$`)

var variableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// terminal returns the variables of this process for an engine that is started now, as if it had been started here.
func (c *computer) terminal() (all []string) {
	for _, v := range os.Environ() {
		name, value, _ := strings.Cut(v, "=")
		isText := utf8.ValidString(value) && !strings.ContainsFunc(value, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' })
		if isText && variableName.MatchString(name) && !notOfTheEngine.MatchString(name) {
			all = append(all, v)
		}
	}
	return all
}

// systemd is the service manager of the user. Tests have one of their own.
type systemd interface {
	environment(ctx context.Context) (map[string]string, error)
	reload(ctx context.Context) error
	start(ctx context.Context, unit string) error
	// startOnce starts an engine without a file. The unit is gone when it has ended.
	startOnce(ctx context.Context, unit string, e Engine, environment []string) error
	hasEnded(ctx context.Context, unit string) bool
}
