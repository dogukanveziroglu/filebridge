//go:build unix

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofrs/flock"

	"github.com/dogukanveziroglu/filebridge/internal/autostart"
)

// What the entry in the menu of a desktop does, where nobody sees a terminal.
func TestUIStartsTheEngine(t *testing.T) {
	b := newBackground(t)
	browser := fakeBrowser(t, "")

	// What is wrong is in the browser then.
	data := filepath.Join(b.folder, "state", "state.db")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	contains(t, "ui", b.must(exitError, "ui", "--start"), "the engine did not start: cannot open "+data)
	page := waitForFile(t, filepath.Join(browser, "page"))
	contains(t, "page", page, "<h1>filebridge could not open its screens</h1>", "filebridge: the engine did not start: cannot open ", "!http-equiv")
	if err := os.Remove(data); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(browser, "page")); err != nil {
		t.Fatal(err)
	}

	for range 2 { // the second time it runs already
		p := b.start("ui", "--start")
		page := waitForFile(t, filepath.Join(browser, "page"))
		if strings.Contains(page, "built without the web screens") {
			t.Skip("the web screens are not built, so they cannot open")
		}
		m := ticketPage.FindStringSubmatch(page)
		if m == nil {
			t.Fatalf("no page: %s", p.out.String())
		}
		signIn(t, m[1], m[2])
		p.waitForExit(t, exitOK)
		contains(t, "ui", p.out.String(), "The web screens are open.\n")
		if err := os.Remove(filepath.Join(browser, "page")); err != nil {
			t.Fatal(err)
		}
	}
	b.must(exitOK, "engine", "stop")
}

// Two clicks: the engine that the first one has started holds the locks and is not ready yet, so the one of the second ends at once.
func TestStartWhileAnotherOneStarts(t *testing.T) {
	b := newBackground(t)
	if err := b.dirs().Create(); err != nil {
		t.Fatal(err)
	}
	first := flock.New(filepath.Join(b.dirs().Runtime, "runtime.lock"), flock.SetPermissions(0o600))
	if isLocked, err := first.TryLock(); err != nil || !isLocked {
		t.Fatal(isLocked, err)
	}
	defer first.Close()
	second := b.start("engine", "start")
	for deadline := time.Now().Add(20 * time.Second); autostart.ReadAttempts(b.dirs().State).Problem == ""; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no second engine has tried it: %s", second.out.String())
		}
	}
	select {
	case <-second.done:
		t.Fatalf("it did not wait for the first engine: %s", second.out.String())
	case <-time.After(300 * time.Millisecond):
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	b.start("engine", "run", "--unattended")
	second.waitForExit(t, exitOK)
	contains(t, "the second", second.out.String(), "The engine runs in the background", "!did not start")
}

// Without a terminal, nobody sees a code that is written there, and nobody has asked for one.
func TestMenuWithoutABrowser(t *testing.T) {
	b := newBackground(t)
	browser := fakeBrowser(t, "exit 3")
	said := b.must(exitError, "ui", "--start")
	if strings.Contains(said, "built without the web screens") {
		t.Skip("the web screens are not built, so they cannot open")
	}
	contains(t, "ui", said, "The browser did not open: exit status 3", "filebridge: the browser has not opened the screens. Start filebridge once more", "!Code, valid", "!Open this page")
	contains(t, "page", waitForFile(t, filepath.Join(browser, "page")), "Start filebridge once more", "!http-equiv")
	b.must(exitOK, "engine", "stop")
}

// The command that opens a page can be the browser itself.
func TestErrorInABrowserThatStays(t *testing.T) {
	b := newBackground(t)
	browser := fakeBrowser(t, "exec /bin/sleep 25")
	if err := os.MkdirAll(filepath.Join(b.folder, "state", "state.db"), 0o700); err != nil {
		t.Fatal(err)
	}
	begin := time.Now()
	b.must(exitError, "ui", "--start")
	waitForFile(t, filepath.Join(browser, "page"))
	if waited := time.Since(begin); waited > 20*time.Second {
		t.Errorf("it has waited %s for the end of the browser", waited)
	}
}

// An update puts another file in the place of the program, and the engine goes on with the old one.
func TestEngineAfterAnUpdate(t *testing.T) {
	b := newBackground(t)
	program := filepath.Join(t.TempDir(), "filebridge")
	install := func() {
		data, err := os.ReadFile(os.Args[0])
		if err == nil {
			err = os.WriteFile(program+".new", data, 0o700)
		}
		if err == nil {
			err = os.Rename(program+".new", program)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	install()
	old := os.Args[0]
	os.Args[0] = program
	defer func() { os.Args[0] = old }()

	b.must(exitOK, "engine", "start")
	contains(t, "status", b.must(exitOK, "status"), "!updated", "!not at its place")
	os.Args[0] = old
	install()
	os.Args[0] = program
	want := "filebridge was updated or installed again, and this engine is still the one from before, version 0.0.0-dev."
	contains(t, "status", b.must(exitOK, "status"), "Warning: "+want, "engine stop” and then “filebridge ", "engine start”")
	contains(t, "start", b.must(exitOK, "engine", "start"), "The engine runs already", "NOTICE: "+want)
	b.must(exitOK, "engine", "stop")
	b.must(exitOK, "engine", "start")
	contains(t, "status", b.must(exitOK, "status"), "!updated")

	// An update can also come while the engine still waits for the disk with its home folder.
	b.must(exitOK, "engine", "stop")
	if err := os.Rename(b.folder, b.folder+" away"); err != nil {
		t.Fatal(err)
	}
	waiting := b.start("engine", "run", "--unattended")
	for deadline := time.Now().Add(20 * time.Second); !strings.Contains(waiting.out.String(), "The engine waits for it"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("it says %q", waiting.out.String())
		}
	}
	os.Args[0] = old
	install()
	os.Args[0] = program
	if err := os.Rename(b.folder+" away", b.folder); err != nil {
		t.Fatal(err)
	}
	waiting.connect(t, b.folder)
	contains(t, "status", b.must(exitOK, "status"), "Warning: "+want)

	// Without the program, only the screens can say it.
	if err := os.Remove(program); err != nil {
		t.Fatal(err)
	}
	os.Args[0] = old
	contains(t, "status", b.must(exitOK, "status"), "The program filebridge is not at its place any more: "+program, "!updated")
	b.must(exitOK, "engine", "stop")
}
