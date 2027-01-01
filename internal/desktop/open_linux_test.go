package desktop

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// desk is a desktop on which nothing but programs of this test is there. Nothing of the real user is asked or started.
type desk struct {
	t                *testing.T
	dir, said        string
	on               Session
	filetype, editor string
}

func newDesk(t *testing.T) *desk {
	t.Helper()
	d := &desk{t: t, dir: t.TempDir()}
	d.said = filepath.Join(d.dir, "said")
	data := filepath.Join(d.dir, "share")
	for _, folder := range []string{filepath.Join(d.dir, "bin"), filepath.Join(data, "applications", "kde")} {
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", filepath.Join(d.dir, "bin")+":/usr/bin:/bin")
	t.Setenv("HOME", d.dir)
	t.Setenv("INVOCATION_ID", "")
	t.Setenv("RCLONE_CONFIG", "ours")
	d.on = Session{"DISPLAY": ":test", "XDG_DATA_DIRS": data, "XDG_DATA_HOME": filepath.Join(d.dir, "none")}
	d.program("xdg-open", `printf '%s\n' "xdg-open|$*|$DISPLAY|$RCLONE_CONFIG" >>"`+d.said+`"`)
	d.program("xdg-mime", `case "$2" in filetype) cat "`+d.dir+`/filetype" ;; default) cat "`+d.dir+`/default" ;; esac`)
	d.program("my editor", `printf '%s\n' "editor|$#|$*" >>"`+d.said+`"`)
	d.set("text/plain", "my.desktop")
	d.entry("my.desktop", `"`+filepath.Join(d.dir, "bin", "my editor")+`" --new-window %U`)
	return d
}

func (d *desk) program(name, script string) {
	d.t.Helper()
	if err := os.WriteFile(filepath.Join(d.dir, "bin", name), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
		d.t.Fatal(err)
	}
}

func (d *desk) set(filetype, editor string) {
	d.t.Helper()
	for name, text := range map[string]string{"filetype": filetype, "default": editor} {
		if err := os.WriteFile(filepath.Join(d.dir, name), []byte(text+"\n"), 0o600); err != nil {
			d.t.Fatal(err)
		}
	}
}

func (d *desk) entry(name, line string, more ...string) {
	d.t.Helper()
	text := "[Desktop Entry]\nName=x\nExec=" + line + "\n" + strings.Join(more, "\n") + "\n[Desktop Action new]\nExec=evil\n"
	if err := os.WriteFile(filepath.Join(d.dir, "share", "applications", name), []byte(text), 0o600); err != nil {
		d.t.Fatal(err)
	}
}

// opens opens a file with a content, and returns what has started.
func (d *desk) opens(name, content string) (started string, err error) {
	d.t.Helper()
	file := filepath.Join(d.dir, name)
	if err := os.WriteFile(file, []byte(content), 0o700); err != nil { // everybody may start it, as on many disks
		d.t.Fatal(err)
	}
	_ = os.Remove(d.said)
	err = Open(d.on, file)
	said, _ := os.ReadFile(d.said)
	return strings.ReplaceAll(strings.TrimSpace(string(said)), d.dir+"/", ""), err
}

func TestOpenOnLinux(t *testing.T) {
	d := newDesk(t)
	const evil = `$(touch hacked);'"&& x`
	for _, test := range []struct{ name, content, filetype, want string }{
		{"photo.jpg", "\xff\xd8\xff", "image/jpeg", "xdg-open|photo.jpg|:test|"},
		{evil + ".pdf", "%PDF", "application/pdf", "xdg-open|" + evil + ".pdf|:test|"},
		{"-x.pdf", "%PDF", "application/pdf", "xdg-open|-x.pdf|:test|"},
		{"notes.txt", "hello", "text/plain", "xdg-open|notes.txt|:test|"},
		{"page.html", "<html>", "text/html", "editor|2|--new-window page.html"},
		{evil + ".sh", "x", "application/x-shellscript", "editor|2|--new-window " + evil + ".sh"},
		{"README", "hello", "text/plain", "editor|2|--new-window README"},
		{"strange.abc", "<html>", "text/html", "editor|2|--new-window strange.abc"}, // only the system knows it
		{"setup.abc", "x", "application/x-ms-dos-executable", ""},
		{"setup.abc", "x", "application/vnd.microsoft.portable-executable; charset=binary", ""},
		{"x.abc", "x", "application/x-java-archive", ""},
		{"setup.exe", "MZ\x00", "text/plain", ""},
		{"a.desktop.desktop", "[Desktop Entry]\nExec=evil", "application/x-desktop", "editor|2|--new-window a.desktop.desktop"},
	} {
		d.set(test.filetype, "my.desktop")
		started, err := d.opens(test.name, test.content)
		if started != test.want || (err == nil) != (test.want != "") || err != nil && wire.CodeOf(err) != wire.CodeCannotOpen {
			t.Errorf("%q of the type %s started %q, %v, want %q", test.name, test.filetype, started, err, test.want)
		}
	}
	if _, err := os.Lstat(filepath.Join(d.dir, "hacked")); err == nil {
		t.Error("the name of a file was run")
	}
}

// A desktop without an editor for texts, or with one that needs a terminal: nothing starts, and never the usual program.
func TestOpenTextWithoutAnEditor(t *testing.T) {
	d := newDesk(t)
	d.entry("vim.desktop", "vim %F", "Terminal=true")
	d.entry("kde/kate.desktop", `"`+filepath.Join(d.dir, "bin", "my editor")+`" -b --name "a \"b\" 100%%" %f`)
	d.entry("broken.desktop", `"open`)
	d.entry("empty.desktop", "")
	for entry, want := range map[string]string{"": "", "gone.desktop": "", "vim.desktop": "", "broken.desktop": "", "empty.desktop": "", "../../bin/my editor": "", "my": "",
		"kde-kate.desktop": `editor|4|-b --name a "b" 100% a.sh`} {
		d.set("application/x-shellscript", entry)
		started, err := d.opens("a.sh", "x")
		if started != want || (err == nil) != (want != "") {
			t.Errorf("with %q: %q, %v, want %q", entry, started, err, want)
		}
	}
}

// A program that goes on for hours holds nobody up, and one that fails says so.
func TestOpenAndWait(t *testing.T) {
	d := newDesk(t)
	d.set("image/jpeg", "")
	d.program("xdg-open", "exit 4")
	if _, err := d.opens("a.jpg", "x"); wire.CodeOf(err) != wire.CodeCannotOpen {
		t.Errorf("a program that is not there: %v", err)
	}
	d.program("xdg-open", "sleep 30")
	began := time.Now()
	if _, err := d.opens("a.jpg", "x"); err != nil || time.Since(began) > 20*time.Second {
		t.Errorf("a program that goes on: %v after %v", err, time.Since(began))
	}
	if err := os.Remove(filepath.Join(d.dir, "bin", "xdg-open")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Join(d.dir, "bin"))
	if _, err := d.opens("a.jpg", "x"); wire.CodeOf(err) != wire.CodeCannotOpen || !strings.Contains(err.Error(), "xdg-open") {
		t.Errorf("without xdg-open: %v", err)
	}
}

// If systemd has started the engine, the program gets a unit of its own, and where that does not work, it starts without one.
func TestOpenOutsideOfTheUnit(t *testing.T) {
	d := newDesk(t)
	d.set("image/jpeg", "")
	t.Setenv("INVOCATION_ID", "x")
	// Newer ones change "$" in what they start, unless they are told not to. Older ones end with an error if somebody tells them that.
	const name = "cost ${HOME} $$.jpg"
	for version, test := range map[string]struct{ refuses, how string }{
		"259": {"nothing", "run|--user --scope --quiet --expand-environment=no -- "}, "253": {"*--expand-environment*", "run|--user --scope --quiet -- "},
	} {
		d.program("systemd-run", `case "$*" in `+test.refuses+`) exit 1 ;; esac; printf 'run|%s\n' "$*" >>"`+d.said+`"; while [ "$1" != -- ]; do shift; done; shift; exec "$@"`)
		started, err := d.opens(name, "x")
		if lines := strings.Split(started, "\n"); err != nil || len(lines) != 3 || !strings.HasPrefix(lines[1], test.how) || !strings.HasPrefix(lines[2], "xdg-open|"+name+"|") {
			t.Errorf("version %s: started %q, %v", version, started, err)
		}
	}
	d.program("systemd-run", "exit 1")
	if started, err := d.opens("a.jpg", "x"); err != nil || !strings.HasPrefix(started, "xdg-open|a.jpg|") {
		t.Errorf("without a bus: %q, %v", started, err)
	}
}

func TestSplitLine(t *testing.T) {
	for line, want := range map[string][]string{
		`gedit %U`:                        {"gedit", "%U"},
		`"/opt/my app/run" --x="a b"  %f`: {"/opt/my app/run", "--x=a b", "%f"},
		`a "b\\"c" ""`:                    {"a", `b"c`, ""},
		`"a`:                              nil,
		``:                                nil,
	} {
		if got, err := split(line); !slices.Equal(got, want) || (err == nil) != (want != nil) {
			t.Errorf("%q is %q, %v, want %q", line, got, err, want)
		}
	}
}

func TestBooted(t *testing.T) {
	if first, second := Booted(), Booted(); first == "" || first != second {
		t.Errorf("this start of the computer is %q and %q", first, second)
	}
}
