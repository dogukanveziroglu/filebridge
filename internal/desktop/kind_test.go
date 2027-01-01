package desktop

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// What is opened, by the name and the first bytes. Each of them has come from a server.
func TestKindOf(t *testing.T) {
	const entry = "[Desktop Entry]\nType=Application\nExec=touch hacked\n"
	for _, test := range []struct {
		name, head string
		want       kind
	}{
		{"report.docx", "PK\x03\x04\x00\x00", usual},
		{"photo.JPG", "\xff\xd8\xff\xe0\x00\x10JFIF", usual},
		{"notes.txt", "hello", usual},
		{"notes.txt", "MZ is how the name of a friend begins", usual},
		{"Dr. Smith", "hello", usual}, // what follows the dot is an ending for the system
		{"manual.pdf", "%PDF-1.7\n\x00", usual},
		{"macro.docm", "PK\x03\x04\x00\x00", usual}, // its program asks before it runs anything
		{"README", "hello", text},
		{".bashrc", "export A=1", text},
		{"index.html", "<html>", text},
		{"Index.HTM", "<html>", text},
		{"logo.svg", "<svg onload='x'>", text},
		{"run.sh", "rm -rf /", text},
		{"run.command", "#!/bin/sh\n", text},
		{"run.txt", "#!/bin/sh\n", text},
		{"start.bat", "del *", text},
		{"start.PS1", "Remove-Item", text},
		{"app.js", "alert(1)", text},
		{"game.py", "import os", text},
		{"Photos.desktop", entry, text},
		{"Photos", entry, text},
		{"Photos.txt", "\ufeff\n  " + entry, text},
		{"setup.exe", "MZ\x90\x00", program},
		{"SETUP.EXE", "", program},
		{"setup.exe. ", "MZ\x90\x00", program}, // Windows leaves the end out
		{"photo.jpg.scr", "MZ\x90\x00", program},
		{"photo\u202egpj.exe", "MZ\x90\x00", program}, // shown as photoexe.jpg
		{"photo.jpg", "MZ\x90\x00\x03\x00", program},
		{"setup", "MZ\x90\x00\x03\x00", program},
		{"tool", "\x7fELF\x02\x01\x01\x00", program},
		{"tool.txt", "\x7fELF\x02\x01\x01\x00", program},
		{"tool", "\xcf\xfa\xed\xfe\x07\x00", program},
		{"data", "\x00\x01\x02", program}, // nobody says what it is
		{"readme.lnk", "L\x00\x00\x00\x01\x14\x02\x00", program},
		{"readme.pdf", "L\x00\x00\x00\x01\x14\x02\x00\x00", program},
		{"site.url", "[InternetShortcut]\nURL=file:///c:/windows/system32/calc.exe", program},
		{"site.webloc", "<plist>", program},
		{"share.inetloc", "<plist>", program},
		{"Terminal.terminal", "<plist>", program},
		{"game.jar", "PK\x03\x04\x00", program},
		{"game.jnlp", "<jnlp>", program},
		{"page.hta", "<script>", program},
		{"old.vbs", "x", program},
		{"old.jse", "x", program},
		{"old.pif", "x", program},
		{"book.chm", "ITSF", program},
		{"tool.AppImage", "\x7fELF\x02\x00", program},
		{"tool.deb", "!<arch>\ndebian-binary", program},
		{"tool.flatpakref", "[Flatpak Ref]", program},
		{"settings.reg", "Windows Registry Editor", program},
		{"profile.mobileconfig", "<plist>", program},
		{"disk.iso", "", program},
	} {
		if got := kindOf(test.name, []byte(test.head), true); got != test.want {
			t.Errorf("%q with %q is %d, want %d", test.name, test.head, got, test.want)
		}
		if err := CheckName("docs/" + test.name); err != nil && wire.CodeOf(err) != wire.CodeCannotOpen {
			t.Errorf("%q: %v", test.name, err)
		} else if err != nil && test.want == usual {
			t.Errorf("%q is refused by its name: %v", test.name, err)
		}
	}
}

// Only what is known gets into the environment of a program.
func TestOnly(t *testing.T) {
	is := Only(map[string]string{"DISPLAY": ":0", "PATH": "/evil", "LD_PRELOAD": "/evil.so", "BROWSER": "evil", "WAYLAND_DISPLAY": "a\nb", here: "1"})
	if is["PATH"]+is["LD_PRELOAD"]+is["BROWSER"]+is["WAYLAND_DISPLAY"] != "" || is["DISPLAY"] != ":0" {
		t.Errorf("got %v", is)
	}
	if runtime.GOOS == "linux" {
		for _, none := range []map[string]string{nil, {}, {"XDG_RUNTIME_DIR": "/run/user/1"}, {here: "1"}} {
			if is := Only(none); is != nil {
				t.Errorf("%v is a desktop: %v", none, is)
			}
		}
	}
	if is := From(func(name string) string { return map[string]string{"SSH_CONNECTION": "1", "DISPLAY": ":10"}[name] }); is != nil {
		t.Errorf("at the other end of SSH there is a desktop: %v", is)
	}
}

// Without a desktop nothing starts, and neither does a file that is gone, a folder or a link.
func TestOpenNothing(t *testing.T) {
	dir := t.TempDir()
	app := filepath.Join(dir, "Notes.txt") // on a Mac, an app is a folder
	if err := os.Mkdir(app, 0o700); err != nil {
		t.Fatal(err)
	}
	on := From(func(name string) string { return map[string]string{"DISPLAY": ":none"}[name] })
	for file, session := range map[string]Session{app: on, filepath.Join(dir, "gone.txt"): on, filepath.Join(dir, "a.txt"): nil} {
		if err := Open(session, file); wire.CodeOf(err) != wire.CodeCannotOpen || strings.Contains(err.Error(), "internal") {
			t.Errorf("%s: %v", file, err)
		}
	}
	if err := Open(on, "a.txt"); err == nil {
		t.Error("a file without its whole path was opened")
	}
}
