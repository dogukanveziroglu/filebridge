package autostart

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// odd has everything that has a meaning in one of the files.
const odd = `it's "50%" $HOME \ & <ü> 日本 --`

// fakeSystemd stands for the service manager of the user.
type fakeSystemd struct {
	env       map[string]string
	did       []string
	started   []string // the variables of the last engine without a file
	isOver    bool
	refusesTo string
}

func (f *fakeSystemd) do(what string) error {
	f.did = append(f.did, what)
	if f.refusesTo != "" && strings.HasPrefix(what, f.refusesTo) {
		return errors.New("refused")
	}
	return nil
}

func (f *fakeSystemd) environment(context.Context) (map[string]string, error) { return f.env, nil }
func (f *fakeSystemd) reload(context.Context) error                           { return f.do("reload") }
func (f *fakeSystemd) start(_ context.Context, unit string) error             { return f.do("start " + unit) }
func (f *fakeSystemd) hasEnded(context.Context, string) bool                  { return f.isOver }
func (f *fakeSystemd) startOnce(_ context.Context, unit string, e Engine, env []string) error {
	f.started = env
	return f.do("start once " + unit + ": " + strings.Join(e.line("engine", "run"), " "))
}

// linuxComputer is one with Linux, whatever this one has. Without systemd, manager is nil.
func linuxComputer(t *testing.T, manager *fakeSystemd, env map[string]string) *computer {
	if runtime.GOOS == "windows" {
		t.Skip("its paths and links are others")
	}
	c := &computer{goos: "linux", home: t.TempDir(), getenv: func(name string) string { return env[name] }}
	c.linux(manager != nil, func() (systemd, error) {
		if manager == nil {
			return nil, errors.New("there is none")
		}
		return manager, nil
	}, func() bool { return false })
	return c
}

// program makes a file that stands for the program.
func program(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func mustLook(t *testing.T, c *computer, e Engine) State {
	t.Helper()
	s, err := look(t.Context(), c, e)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// files returns everything below a folder, with where links lead.
func files(t *testing.T, root string) (all []string) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		in, _ := filepath.Rel(root, path)
		if target, err := os.Readlink(path); err == nil {
			target, _ = filepath.Rel(root, target)
			in += " -> " + target
		}
		all = append(all, in)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return all
}

func has(t *testing.T, what, got string, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if without, isNot := strings.CutPrefix(text, "!"); isNot && strings.Contains(got, without) || !isNot && !strings.Contains(got, text) {
			t.Errorf("%s: wanted %q in:\n%s", what, text, got)
		}
	}
}

func TestSwitchWithSystemd(t *testing.T) {
	manager := &fakeSystemd{}
	c := linuxComputer(t, manager, nil)
	e := Engine{Program: program(t, "filebridge")}
	if s := mustLook(t, c, e); s.On || s.File != "" || s.Problem != "" {
		t.Errorf("before: %+v", s)
	}
	for range 2 {
		if err := on(t.Context(), c, e); err != nil {
			t.Fatal(err)
		}
		want := []string{".config/autostart/filebridge-tray.desktop", ".config/systemd/user/default.target.wants/filebridge.service -> .config/systemd/user/filebridge.service", ".config/systemd/user/filebridge.service"}
		if got := files(t, c.home); !slices.Equal(got, want) {
			t.Errorf("got %q", got)
		}
		if s := mustLook(t, c, e); !s.On || s.Program != "" || s.Problem != "" || s.File != filepath.Join(c.home, ".config/systemd/user/filebridge.service") {
			t.Errorf("on: %+v", s)
		}
	}
	// "systemctl --user disable" takes the link away and leaves the file.
	if err := os.Remove(filepath.Join(c.home, ".config/systemd/user/default.target.wants/filebridge.service")); err != nil {
		t.Fatal(err)
	}
	if s := mustLook(t, c, e); s.On {
		t.Errorf("without the link: %+v", s)
	}
	for range 2 {
		if err := off(t.Context(), c, e); err != nil {
			t.Fatal(err)
		}
		if got := files(t, c.home); len(got) != 0 {
			t.Errorf("after that, there is %q", got)
		}
	}
	if slices.ContainsFunc(manager.did, func(s string) bool { return s != "reload" }) {
		t.Errorf("it has done %q", manager.did)
	}
}

// The icon in the tray has a file of its own for the desktop, because systemd starts the engine before that is there. The engine needs neither the icon
// nor its file: what somebody has made of that stays, and is said.
func TestIconAtTheSignIn(t *testing.T) {
	c := linuxComputer(t, &fakeSystemd{}, nil)
	c.wayNote = func(context.Context, Engine) string { return "" }
	e := Engine{Program: program(t, "filebridge")}
	file := filepath.Join(c.home, ".config/autostart/filebridge-tray.desktop")
	turn := func(do func(context.Context, *computer, Engine) error) State {
		t.Helper()
		if err := do(t.Context(), c, e); err != nil {
			t.Fatal(err)
		}
		return mustLook(t, c, e)
	}
	if s := turn(on); len(s.Notes) != 0 {
		t.Errorf("it says %q", s.Notes)
	}
	text, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	has(t, "the file", string(text), "\nExec="+e.Program+" tray run --unattended\n", "\nComment=Shows the icon")
	c.getenv = func(name string) string { return map[string]string{IconVariable: "off"}[name] } // only in this terminal, and the desktop does not have it
	if s := turn(on); len(s.Notes) != 0 {
		t.Errorf("it says %q", s.Notes)
	}
	if text, err = os.ReadFile(file); err != nil {
		t.Fatal(err)
	}
	has(t, "the file of somebody who wants no icon", string(text), "\nExec=/usr/bin/env \"FILEBRIDGE_TRAY=off\" "+e.Program+" tray run --unattended\n")
	if err := os.WriteFile(file, append(text, "Hidden=true\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	if s := turn(on); !s.On || s.Problem != "" || len(s.Notes) != 1 || !strings.Contains(s.Notes[0], "the icon in the tray does not come") {
		t.Errorf("with a file that somebody has changed: %+v", s)
	}
	if s := turn(off); s.On || !slices.Equal(files(t, c.home), []string{".config/autostart/filebridge-tray.desktop"}) {
		t.Errorf("the file of somebody else is gone, or the start is still on: %+v", s)
	}
}

// Without systemd, a desktop starts it, and it starts only once if both are there.
func TestSwitchWithoutSystemd(t *testing.T) {
	c := linuxComputer(t, nil, nil)
	e := Engine{Program: program(t, "filebridge")}
	if err := on(t.Context(), c, e); err != nil {
		t.Fatal(err)
	}
	if got := files(t, c.home); !slices.Equal(got, []string{".config/autostart/filebridge.desktop"}) {
		t.Errorf("got %q", got)
	}
	s := mustLook(t, c, e)
	if !s.On || len(s.Notes) != 1 || !strings.Contains(s.Notes[0], "@reboot "+e.Program+" engine start") {
		t.Errorf("got %+v", s)
	}

	with := linuxComputer(t, &fakeSystemd{}, nil)
	with.home = c.home
	if s := mustLook(t, with, e); !s.On {
		t.Errorf("with systemd: %+v", s)
	}
	if err := on(t.Context(), with, e); err != nil {
		t.Fatal(err)
	}
	if got := files(t, c.home); len(got) != 3 || got[0] != ".config/autostart/filebridge-tray.desktop" || !strings.HasPrefix(got[1], ".config/systemd") {
		t.Errorf("with both, there is %q", got)
	}
	if err := off(t.Context(), c, e); err != nil {
		t.Fatal(err)
	}
	if got := files(t, c.home); len(got) != 0 {
		t.Errorf("after that, there is %q", got)
	}
}

// The folders of systemd are those of its own variables, and those of the engine are the ones of the terminal.
func TestOtherFolders(t *testing.T) {
	config, state, manager := t.TempDir(), t.TempDir(), &fakeSystemd{env: map[string]string{}}
	c := linuxComputer(t, manager, map[string]string{"XDG_CONFIG_HOME": config, "XDG_STATE_HOME": state, "XDG_CACHE_HOME": "not/full", "PATH": "/x", "AWS_SECRET_ACCESS_KEY": "secret"})
	e := Engine{Program: program(t, "filebridge")}
	if err := on(t.Context(), c, e); err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(filepath.Join(c.home, ".config/systemd/user/filebridge.service"))
	if err != nil {
		t.Fatal(err)
	}
	has(t, "the unit", string(text), `Environment="XDG_CONFIG_HOME=`+config+`"`, `Environment="XDG_STATE_HOME=`+state+`"`, "!CACHE", "!PATH=", "!secret")
	if err := off(t.Context(), c, e); err != nil {
		t.Fatal(err)
	}

	manager.env["XDG_CONFIG_HOME"] = config
	e.Home = t.TempDir()
	if err := on(t.Context(), c, e); err != nil {
		t.Fatal(err)
	}
	text, err = os.ReadFile(filepath.Join(config, "systemd/user", e.name()+".service"))
	if err != nil {
		t.Fatal(err)
	}
	has(t, "the unit of a home folder", string(text), "--home "+e.Home+" engine run", "!XDG")
}

// What filebridge has not made as it is, it neither changes nor deletes, and it says so.
func TestFilesOfOthers(t *testing.T) {
	for name, make := range map[string]func(path string) error{
		"of somebody": func(path string) error { return os.WriteFile(path, []byte("[Service]\nExecStart=/bin/true\n"), 0o644) },
		"changed": func(path string) error {
			text := unit(Engine{Program: "/usr/bin/filebridge"}, nil)
			return os.WriteFile(path, []byte(strings.Replace(text, "Restart=on-failure", "Restart=always", 1)), 0o644)
		},
		"with another line about itself": func(path string) error {
			return os.WriteFile(path, []byte(strings.Replace(unit(Engine{Program: "/usr/bin/filebridge"}, nil), "/usr/bin", "/tmp", 1)), 0o644)
		},
		"cut off": func(path string) error {
			return os.WriteFile(path, []byte(unit(Engine{Program: "/x"}, nil)[:400]), 0o644)
		},
		"a link":   func(path string) error { return os.Symlink("/dev/null", path) }, // "systemctl --user mask"
		"a folder": func(path string) error { return os.Mkdir(path, 0o755) },
		"empty":    func(path string) error { return os.WriteFile(path, nil, 0o644) },
	} {
		t.Run(name, func(t *testing.T) {
			c := linuxComputer(t, &fakeSystemd{}, nil)
			e := Engine{Program: program(t, "filebridge")}
			path := filepath.Join(c.home, ".config/systemd/user/filebridge.service")
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := make(path); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(path)
			for what, err := range map[string]error{"on": on(t.Context(), c, e), "off": off(t.Context(), c, e)} {
				if notOurs, ok := errors.AsType[*NotOursError](err); !ok || notOurs.Place != path || !strings.Contains(err.Error(), "leaves it as it is") {
					t.Errorf("%s: %v", what, err)
				}
			}
			if after, _ := os.ReadFile(path); string(after) != string(before) {
				t.Errorf("it is another one now:\n%s", after)
			}
			if got := files(t, c.home); len(got) > 1 {
				t.Errorf("there is %q", got)
			}
			if s := mustLook(t, c, e); s.On || s.CanRepair || !strings.HasSuffix(s.Problem, "try again.") {
				t.Errorf("got %+v", s)
			}
		})
	}
}

// The link that switches a unit on can lead to a unit of somebody else, whose name it has. Neither of the two is touched then.
func TestLinkOfSomebodyElse(t *testing.T) {
	c := linuxComputer(t, &fakeSystemd{}, nil)
	e := Engine{Program: program(t, "filebridge")}
	other, link := filepath.Join(c.home, "mine.service"), filepath.Join(c.home, ".config/systemd/user/default.target.wants/filebridge.service")
	if err := errors.Join(os.WriteFile(other, []byte("[Service]\n"), 0o644), os.MkdirAll(filepath.Dir(link), 0o755), os.Symlink(other, link)); err != nil {
		t.Fatal(err)
	}
	before := files(t, c.home)
	for what, err := range map[string]error{"on": on(t.Context(), c, e), "off": off(t.Context(), c, e)} {
		if notOurs, ok := errors.AsType[*NotOursError](err); !ok || notOurs.Place != link {
			t.Errorf("%s: %v", what, err)
		}
	}
	if got := files(t, c.home); !slices.Equal(got, before) {
		t.Errorf("got %q, want %q", got, before)
	}
}

func TestProgramThatWasMoved(t *testing.T) {
	c := linuxComputer(t, &fakeSystemd{}, nil)
	old, now := Engine{Program: program(t, "old")}, Engine{Program: program(t, "new")}
	if err := on(t.Context(), c, old); err != nil {
		t.Fatal(err)
	}
	if s := mustLook(t, c, now); !s.On || !s.CanRepair || s.Program != old.Program || !strings.Contains(s.Problem, "another program than this one") {
		t.Errorf("two programs: %+v", s)
	}
	if err := os.Remove(old.Program); err != nil {
		t.Fatal(err)
	}
	if s := mustLook(t, c, now); !s.On || !s.CanRepair || !strings.Contains(s.Problem, "is not there any more: "+old.Program) {
		t.Errorf("moved: %+v", s)
	}
	if err := on(t.Context(), c, now); err != nil {
		t.Fatal(err)
	}
	if s := mustLook(t, c, now); !s.On || s.Program != "" || s.Problem != "" {
		t.Errorf("on again: %+v", s)
	}
}

// The page asks an engine that goes on after somebody has moved its program. Nothing would start at the next sign-in, and nobody would hear of it.
func TestProgramThatWasMovedWhileItRuns(t *testing.T) {
	c := linuxComputer(t, &fakeSystemd{}, nil)
	e := Engine{Program: program(t, "filebridge")}
	if err := on(t.Context(), c, e); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(e.Program); err != nil {
		t.Fatal(err)
	}
	if s := mustLook(t, c, e); !s.On || s.CanRepair || s.Program != "" || !strings.Contains(s.Problem, "not at its place any more: "+e.Program) {
		t.Errorf("got %+v", s)
	}
	if err := off(t.Context(), c, e); err != nil {
		t.Fatal(err)
	}
	if err := on(t.Context(), c, e); err == nil || !strings.Contains(err.Error(), "not at its place any more: "+e.Program) {
		t.Errorf("it is on for a program that is not there: %v", err)
	}
	if got := files(t, c.home); len(got) != 0 {
		t.Errorf("there is %q", got)
	}
}

// Every home folder has an engine of its own, and one does not touch the start of the other.
func TestSeveralHomes(t *testing.T) {
	c := linuxComputer(t, &fakeSystemd{}, nil)
	one := Engine{Program: program(t, "filebridge")}
	two, three := one, one
	two.Home, three.Home = "/srv/two", "/srv/three"
	for _, e := range []Engine{one, two, three} {
		if err := on(t.Context(), c, e); err != nil {
			t.Fatal(err)
		}
	}
	if err := off(t.Context(), c, two); err != nil {
		t.Fatal(err)
	}
	for _, e := range []Engine{one, two, three} {
		if s := mustLook(t, c, e); s.On != (e != two) || s.Problem != "" {
			t.Errorf("%q: %+v", e.Home, s)
		}
	}
}

func TestStartWithSystemd(t *testing.T) {
	manager := &fakeSystemd{}
	c := linuxComputer(t, manager, nil)
	e := Engine{Program: program(t, "filebridge"), State: t.TempDir()}
	t.Setenv("FB_TEST_OF_THE_TERMINAL", "a value")
	for _, name := range []string{"INVOCATION_ID", "NOTIFY_SOCKET", "TERM"} { // of this process alone
		t.Setenv(name, "of the terminal")
	}
	begun := func(want string) {
		t.Helper()
		manager.did = nil
		b, err := start(t.Context(), c, e)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(manager.did, "; "); got != want {
			t.Errorf("it did %q, want %q", got, want)
		}
		if b.Ended(t.Context()) || !strings.HasPrefix(b.Log, "journalctl --user -u filebridge") {
			t.Errorf("got %+v", b)
		}
	}
	begun("start once filebridge-started.service: " + e.Program + " engine run --unattended")
	if !slices.Contains(manager.started, "FB_TEST_OF_THE_TERMINAL=a value") {
		t.Error("it has not the variables of the terminal")
	}
	if slices.ContainsFunc(manager.started, func(v string) bool { return strings.HasSuffix(v, "=of the terminal") }) {
		t.Errorf("it has variables that are only about this process: %q", manager.started)
	}
	if err := on(t.Context(), c, e); err != nil {
		t.Fatal(err)
	}
	begun("reload; start filebridge.service")
	e.Program = program(t, "another") // the one that is started now is always the one that the user has called
	begun("start once filebridge-started.service: " + e.Program + " engine run --unattended")

	manager.refusesTo = "start"
	if _, err := start(t.Context(), c, e); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Errorf("got %v", err)
	}
}

func TestNotes(t *testing.T) {
	manager := &fakeSystemd{env: map[string]string{}}
	env := map[string]string{"https_proxy": "http://me:secret@proxy", "NO_PROXY": "x"}
	c := linuxComputer(t, manager, env)
	c.temps = []string{"/tmp"}
	e := Engine{Program: "/usr/bin/filebridge"}
	notes := func() string { return strings.Join(mustLook(t, c, e).Notes, "\n") }
	has(t, "on a server", notes(), "use: loginctl enable-linger", "HTTPS_PROXY, NO_PROXY.", "!secret", "!/tmp")
	manager.env["WAYLAND_DISPLAY"], manager.env["HTTPS_PROXY"] = "wayland-0", "http://proxy"
	has(t, "at a desktop", notes(), "!linger", ": NO_PROXY.")
	delete(env, "NO_PROXY")
	if got := notes(); got != "" {
		t.Errorf("got %q", got)
	}
	e.Program = "/tmp/go-build/filebridge"
	has(t, "in /tmp", notes(), "The program is in /tmp, which is emptied")
	e.Program = "/tmpfiles/filebridge"
	if got := notes(); got != "" {
		t.Errorf("got %q", got)
	}
}

func TestPathsThatNoFileCanHave(t *testing.T) {
	c := linuxComputer(t, &fakeSystemd{}, nil)
	for _, e := range []Engine{{Program: "/a\nb"}, {Program: "/a", Home: "/b\xff"}, {Program: "/a", Home: "/b\x1b"}} {
		if err := on(t.Context(), c, e); err == nil || !strings.Contains(err.Error(), "characters") {
			t.Errorf("%q: %v", e, err)
		}
	}
	if got := files(t, c.home); len(got) != 0 {
		t.Errorf("there is %q", got)
	}
}

// The words of the unit, as systemd reads them. TestRealSignInWithOddPaths asks systemd itself.
func TestUnitText(t *testing.T) {
	text := unit(Engine{Program: "/opt/file bridge", Home: "/srv/50% $x"}, nil)
	has(t, "the unit", text, `ExecStart="/opt/file bridge" --home "/srv/50%% $$x" engine run --unattended`+"\n", "Restart=on-failure\n", "RestartPreventExitStatus=3\n", "StartLimitBurst=5\n",
		"KillMode=mixed\n", "TimeoutStopSec=90\n", "WantedBy=default.target\n", "!PrivateMounts", "!ProtectSystem", "!NoNewPrivileges", "!%UNIT%", "!Environment")
	has(t, "a path with quotes", unit(Engine{Program: "/" + odd}, nil), `ExecStart=/bin/sh -c "exec \"$$0\" \"$$@\"" "/it's \"50%%\" $$HOME \\ & <ü> 日本 --" engine run`)
}

// The line of a desktop, read by the rules of the desktop entry specification.
func TestDesktopText(t *testing.T) {
	read := func(text string) (words []string) {
		t.Helper()
		_, line, _ := strings.Cut(text, "\nExec=")
		line, _, _ = strings.Cut(line, "\n")
		line = strings.NewReplacer(`\\`, `\`).Replace(line)
		for rest := line; rest != ""; rest = strings.TrimPrefix(rest, " ") {
			if rest[0] != '"' {
				word, after, _ := strings.Cut(rest, " ")
				if !isPlain(word) {
					t.Fatalf("%q is not protected in %s", word, line)
				}
				words, rest = append(words, word), after
				continue
			}
			var word strings.Builder
			i := 1
			for ; rest[i] != '"'; i++ {
				if rest[i] == '\\' || rest[i] == '%' && rest[i+1] == '%' {
					i++
				} else if strings.ContainsRune("`$%", rune(rest[i])) {
					t.Fatalf("%q is not protected in %s", rest[i], line)
				}
				word.WriteByte(rest[i])
			}
			words, rest = append(words, word.String()), rest[i+1:]
		}
		return words
	}
	plain := desktopEntry(Engine{Program: "/usr/bin/filebridge"}, nil)
	has(t, "the usual file", plain, "\nExec=/usr/bin/filebridge engine start --unattended\n", "\nType=Application\n")
	for _, test := range []struct {
		e    Engine
		env  [][2]string
		want []string
	}{
		{Engine{Program: "/" + odd + "`", Home: "/h %f"}, nil, []string{"/bin/sh", "-c", `exec "$0" "$@"`, "/" + odd + "`", "--home", "/h %f", "engine", "start", "--unattended"}},
		{Engine{Program: "/x"}, [][2]string{{"XDG_CONFIG_HOME", "/c \\"}}, []string{"/usr/bin/env", "XDG_CONFIG_HOME=/c \\", "/x", "engine", "start", "--unattended"}},
		{Engine{Program: "/a=b"}, [][2]string{{"XDG_CONFIG_HOME", "/c"}}, []string{"/usr/bin/env", "XDG_CONFIG_HOME=/c", "/bin/sh", "-c", `exec "$0" "$@"`, "/a=b", "engine", "start", "--unattended"}},
	} {
		if words := read(desktopEntry(test.e, test.env)); !slices.Equal(words, test.want) {
			t.Errorf("got  %q\nwant %q", words, test.want)
		}
	}
}

// launchctl of a Mac that knows no agent yet.
type fakeLaunchd struct {
	did  []string
	fail map[string]int // how often a command fails
	off  string
}

func (f *fakeLaunchd) run(_ context.Context, args ...string) (string, error) {
	f.did = append(f.did, strings.Join(args, " "))
	if f.fail[args[0]] > 0 {
		f.fail[args[0]]--
		return "", errors.New("Bootstrap failed: 5: Input/output error")
	}
	if args[0] == "print-disabled" {
		return "\n\tdisabled services = {\n\t\t\"com.apple.x\" => disabled\n\t\t\"" + f.off + "\" => disabled\n\t}\n", nil
	}
	return `"PID" = 12;`, nil
}

func macComputer(t *testing.T) (*computer, *fakeLaunchd) {
	if runtime.GOOS == "windows" {
		t.Skip("its paths are others")
	}
	launchd := &fakeLaunchd{fail: map[string]int{}}
	c := &computer{goos: "darwin", home: t.TempDir(), getenv: func(name string) string {
		return map[string]string{"PATH": "/opt/homebrew/bin:/usr/bin", "XDG_CONFIG_HOME": "/x"}[name]
	}}
	c.wayNote = func(context.Context, Engine) string { return "" }
	c.sessionHas = func(context.Context, string) bool { return false }
	c.mac(501, launchd.run)
	return c, launchd
}

func TestSwitchOnAMac(t *testing.T) {
	c, launchd := macComputer(t)
	e := Engine{Program: program(t, "filebridge"), Home: "/srv/" + odd}
	for range 2 {
		if err := on(t.Context(), c, e); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join("Library/LaunchAgents", "io.github.dogukanveziroglu."+e.name()+".plist")
	if got := files(t, c.home); !slices.Equal(got, []string{path}) {
		t.Errorf("got %q", got)
	}
	if slices.ContainsFunc(launchd.did, func(s string) bool { return s != "print-disabled gui/501" }) {
		t.Errorf("an engine could have been started or ended: %q", launchd.did)
	}
	if s := mustLook(t, c, e); !s.On || s.Problem != "" {
		t.Errorf("got %+v", s)
	}
	// Whoever has switched it off for launchd, and on here, wants it.
	launchd.off = e.label()
	if s := mustLook(t, c, e); !s.On || !s.CanRepair || !strings.HasPrefix(s.Problem, "launchd does not start it") {
		t.Errorf("got %+v", s)
	}
	if err := on(t.Context(), c, e); err != nil || launchd.did[len(launchd.did)-1] != "enable gui/501/"+e.label() {
		t.Errorf("got %v, %q", err, launchd.did)
	}
	if err := off(t.Context(), c, e); err != nil {
		t.Fatal(err)
	}
	if got := files(t, c.home); len(got) != 0 {
		t.Errorf("after that, there is %q", got)
	}
}

func TestAgentText(t *testing.T) {
	e := Engine{Program: "/Applications/" + odd, Home: "/" + odd}
	text := agent(e, [][2]string{{"PATH", "/a&b"}}, "/log")
	var words []string
	d := xml.NewDecoder(strings.NewReader(text))
	for inText := false; ; {
		token, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("%v in\n%s", err, text)
		}
		switch v := token.(type) {
		case xml.StartElement:
			inText = v.Name.Local == "string"
		case xml.CharData:
			if inText {
				words = append(words, string(v))
			}
		case xml.EndElement:
			inText = false
		}
	}
	want := []string{e.label(), e.Program, "--home", e.Home, "engine", "run", "--unattended", "/a&b", "Interactive", "/log"}
	if !slices.Equal(words, want) {
		t.Errorf("got  %q\nwant %q", words, want)
	}
	if p, _, isWhole := programOf(text); p != e.Program || !isWhole {
		t.Errorf("the program is %q, %v", p, isWhole)
	}
}

func TestStartOnAMac(t *testing.T) {
	c, launchd := macComputer(t)
	e := Engine{Program: program(t, "filebridge")}
	begin := func() (*Begun, bool) {
		t.Helper()
		launchd.did = nil
		b, isBegun, err := c.begin(t.Context(), e)
		if err != nil {
			t.Fatal(err)
		}
		return b, isBegun
	}
	if _, isBegun := begin(); isBegun {
		t.Error("launchd cannot start what it does not know")
	}
	if err := on(t.Context(), c, e); err != nil {
		t.Fatal(err)
	}
	launchd.fail["bootout"], launchd.fail["bootstrap"] = 1, 2 // it has not forgotten the last one yet
	b, isBegun := begin()
	if !isBegun || b.Ended(t.Context()) || !strings.HasPrefix(strings.Join(launchd.did, "; "), "print-disabled gui/501; bootout gui/501/"+e.label()+"; bootstrap gui/501 ") {
		t.Errorf("got %+v, %q", b, launchd.did)
	}
	launchd.fail["list"] = 1
	if !b.Ended(t.Context()) {
		t.Error("it knows the engine no more, and says that it runs")
	}
	launchd.fail["bootstrap"], launchd.fail["print"] = 1, 1 // as over SSH
	if _, isBegun := begin(); isBegun {
		t.Error("there is no session")
	}
	launchd.off = e.label()
	if _, isBegun := begin(); isBegun {
		t.Error("launchd starts none that is switched off there")
	}
	launchd.off = ""
	e.Program = program(t, "another") // and launchd would start the first one
	if _, isBegun := begin(); isBegun || slices.ContainsFunc(launchd.did, func(s string) bool { return strings.HasPrefix(s, "boot") }) {
		t.Errorf("another program than the one that the user has called was started: %q", launchd.did)
	}
}

// Whoever crashes at each start is given up, and has another chance at the next sign-in.
func TestAttempts(t *testing.T) {
	state, now := t.TempDir(), time.Now()
	begin := func(want bool) *Attempts {
		t.Helper()
		a := ReadAttempts(state)
		now = now.Add(time.Second)
		if may, err := a.Begin(now); may != want || err != nil {
			t.Fatalf("got %v, %v, want %v", may, err, want)
		}
		return a
	}
	for range maxAttempts {
		begin(true)
	}
	begin(false)
	if why := ReadAttempts(state).Problem; !strings.Contains(why, "five times") {
		t.Errorf("got %q", why)
	}
	a := begin(true)
	if err := a.Failed("the disk is full"); err != nil {
		t.Fatal(err)
	}
	for range maxAttempts - 1 {
		begin(true)
	}
	begin(false)
	if why := ReadAttempts(state).Problem; why != "the disk is full" {
		t.Errorf("got %q", why)
	}
	// Crashes in between do not count together with those of an hour ago, nor do those before a good end.
	for range 20 {
		a = begin(true)
		now = now.Add(3 * time.Minute)
	}
	if err := errors.Join(a.IsReady(), a.Forget(), a.Forget()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, attemptsName), []byte(`{"begun": 7`), 0o600); err != nil {
		t.Fatal(err)
	}
	begin(true)
	now = now.Add(-48 * time.Hour) // the clock was wrong
	for range maxAttempts {
		begin(true)
	}
	begin(false)
}

func TestShortenLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "engine.log")
	if err := shorten(path); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600) // as whoever has started the engine
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	long := strings.Repeat("a line\n", maxLog/7+1)
	for _, text := range []string{long, "new\n"} {
		if _, err := f.WriteString(text); err != nil {
			t.Fatal(err)
		}
		if err := shorten(path); err != nil {
			t.Fatal(err)
		}
	}
	now, _ := os.ReadFile(path)
	old, _ := os.ReadFile(path + ".old")
	if string(now) != "new\n" || string(old) != long {
		t.Errorf("%d and %d bytes", len(now), len(old))
	}
}

func TestLineOfWindows(t *testing.T) {
	if err := checkLength(strings.Repeat("ü", maxRunLine)); err != nil {
		t.Error(err)
	}
	if err := checkLength(strings.Repeat("x", maxRunLine+1)); err == nil || !strings.Contains(err.Error(), "261 characters") {
		t.Errorf("got %v", err)
	}
}

// A spawned engine has no terminal, and its log has what it says.
func TestSpawn(t *testing.T) {
	if os.Getenv("FB_TEST_SPAWNED") != "" {
		t.Skip("this is the engine")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FB_TEST_SPAWNED", "1")
	c := &computer{goos: "linux"}
	e := Engine{Program: self, State: t.TempDir()}
	b, err := c.spawn(e) // the test program does not know these arguments, says so and ends
	if err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(20 * time.Second); !b.Ended(t.Context()); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("it does not end")
		}
	}
	log, err := os.ReadFile(b.Log)
	if err != nil || b.Log != filepath.Join(e.State, "engine.log") {
		t.Fatalf("%v, %q", err, b.Log)
	}
	if len(log) == 0 {
		t.Error("the log is empty")
	}
	if info, err := os.Stat(b.Log); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("%v, %v", info, err)
	}
}

// A program that was started through a link is written down by its link.
func TestThisProgram(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := This(); err != nil || !isSame(got, self) {
		t.Errorf("%q, %v", got, err)
	}
	link := filepath.Join(t.TempDir(), "filebridge"+filepath.Ext(self)) // of Windows, .exe
	if runtime.GOOS != "windows" {
		link = filepath.Join(t.TempDir(), "filebridge")
	}
	if err := os.Symlink(self, link); err != nil {
		t.Skip(err)
	}
	before := os.Args[0]
	defer func() { os.Args[0] = before }()
	os.Args[0] = link
	if got, err := This(); err != nil || got != link {
		t.Errorf("%q, %v", got, err)
	}
	os.Args[0] = filepath.Join(t.TempDir(), "gone")
	if got, err := This(); err != nil || !isSame(got, self) {
		t.Errorf("%q, %v", got, err)
	}
}

// The line about a file survives every path, and a change of anything is seen.
func TestLineAboutAFile(t *testing.T) {
	for _, path := range []string{"/a", "/" + odd, "/{\"program\":\"x\"}", "/filebridge: {", "/--->"} {
		text := signed(path, "before %SIGN% after\nand more\n")
		if p, isSigned, isWhole := programOf(text); p != path || !isSigned || !isWhole {
			t.Errorf("%s: %q, %v, %v", path, p, isSigned, isWhole)
		}
		var line about
		_, rest, _ := strings.Cut(text, sign)
		if err := json.NewDecoder(strings.NewReader(rest)).Decode(&line); err != nil {
			t.Fatal(err)
		}
		for i := range text {
			changed := text[:i] + "#" + text[i+1:]
			if _, _, isWhole := programOf(changed); isWhole && changed != text {
				t.Fatalf("%s: a change of byte %d was not seen", path, i)
			}
		}
	}
}
