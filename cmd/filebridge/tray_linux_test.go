package main

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/autostart"
	"github.com/dogukanveziroglu/filebridge/internal/testdesktop"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
)

// desk is a desktop of a test, with the program on it. Nothing of it can be seen anywhere.
type desk struct {
	address string // of the bus
	*background
	*testdesktop.Desktop
	opened string // a file with a line for everything that was opened
}

func newDesk(t *testing.T) *desk {
	address, _ := testdesktop.StartBus(t)
	bin := t.TempDir()
	d := &desk{Desktop: testdesktop.New(t, address), address: address, opened: filepath.Join(bin, "opened")}
	script := "#!/bin/sh\necho \"$1\" >>" + d.opened + "\ncat \"$1\" >>" + d.opened + " 2>/dev/null\nexit 3\n" // no browser is there
	if err := os.WriteFile(filepath.Join(bin, "xdg-open"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{"PATH": bin + ":" + os.Getenv("PATH"), "DISPLAY": ":nowhere", "SSH_CONNECTION": "",
		"FILEBRIDGE_TEST_BUS": address, "FILEBRIDGE_TEST_ICON": "on"} {
		t.Setenv(name, value)
	}
	d.background = newBackground(t)
	return d
}

func (d *desk) says(tip string) {
	d.Helper()
	d.Wait("“"+tip+"”", func() bool { return d.Tip() == tip })
}

const isCalm = "filebridge: nothing is on its way"

func TestIconFollowsTheEngine(t *testing.T) {
	d := newDesk(t)
	d.Begin()
	contains(t, "start", d.must(exitOK, "engine", "start"), "!NOTICE: This desktop")
	first := d.Icon()
	number, _, _ := strings.Cut(strings.TrimPrefix(first, "org.kde.StatusNotifierItem-"), "-")
	if line, err := os.ReadFile(filepath.Join("/proc", number, "cmdline")); err != nil || !strings.HasSuffix(string(line), "\x00"+autostart.Beside+"\x00") {
		t.Errorf("the icon was started with %q, %v", line, err)
	}
	d.says(isCalm)
	contains(t, "the menu", d.Text(), "Nothing is on its way\n---\nAdd a server\n---\nPause everything\n  For an hour\n  Until the morning (08:00)\n  Until I go on\n  ---\n  Programs can still open, rename and delete in your folders\nOpen filebridge\nStart filebridge when I sign in\nQuit\n  Quit filebridge\n  Hide this icon")
	d.must(exitOK, "engine", "start")
	contains(t, "a second one", d.must(exitOK, "tray"), "The icon is there already.")
	time.Sleep(300 * time.Millisecond)
	if d.Icon() != first {
		t.Error("it is another icon")
	}

	d.Click("Add a server")
	hasScreens := true
	d.Wait("a word about the browser", func() bool {
		text := d.Text()
		hasScreens = !strings.Contains(text, "built without the web screens") // as in a test of these packages alone
		return !hasScreens || strings.HasPrefix(text, "The browser has not opened filebridge\n")
	})
	if d.Tip() != "filebridge: something did not work" || d.Property("Status") != "NeedsAttention" {
		t.Errorf("the icon says %q, %v", d.Tip(), d.Property("Status"))
	}
	if hasScreens {
		text, _ := os.ReadFile(d.opened)
		contains(t, "what was opened", string(text), "/run/ui-", ".html\n", "/connections#ticket=")
	}

	// A crash leaves the icon, which can start an engine again.
	if err := syscall.Kill(d.pid(), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	d.says("filebridge: not running")
	contains(t, "the menu", d.Text(), "filebridge is not running\n---\nStart filebridge\n", "!Open filebridge")
	d.Click("Start filebridge")
	d.says(isCalm)

	// A script can end an engine before the icon that has come with it has seen that engine. Such an icon does not stay behind either.
	late := newBackground(t).start("tray", "run", "--unattended", autostart.Beside)
	d.must(exitOK, "engine", "stop")
	d.Wait("the end of the icons", func() bool { return len(d.Icons()) == 0 })
	<-late.done
}

// A program has changed a copy that was only to read, so nobody sends that before somebody has chosen. Only the copy has it, and the icon counts it.
func TestIconCountsWhatOnlyACopyHas(t *testing.T) {
	d := newDesk(t)
	d.Begin()
	disk := t.TempDir()
	if err := os.WriteFile(filepath.Join(disk, "a.txt"), []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	d.must(exitOK, "engine", "start")
	d.must(exitOK, "connections", "add", "local", "--label", "Disk", "--root", disk)
	d.must(exitOK, "connections", "add", "alias", "--label", "Docs", "--on", "Disk:") // a file of a disk itself is opened where it is
	d.says(isCalm)
	a := &app{in: os.Stdin, out: io.Discard, errOut: io.Discard, home: d.folder}
	e, _, err := a.fetchCopy(t.Context(), "Docs:a.txt", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Chmod(e.File, 0o600), os.WriteFile(e.File, []byte("second"), 0o600)); err != nil {
		t.Fatal(err)
	}
	d.says("filebridge: 1 thing needs you")
	contains(t, "the menu", d.Text(), "1 file could not be sent\n")
	d.Click("1 file could not be sent")
	d.Wait("a word about the browser", func() bool {
		text := d.Text()
		return strings.Contains(text, "built without the web screens") || strings.HasPrefix(text, "The browser has not opened filebridge\n")
	})
	if text, _ := os.ReadFile(d.opened); len(text) > 0 { // with the screens
		contains(t, "what was opened", string(text), "/unsent#")
	}
	d.must(exitOK, "edits", "keep", e.ID, t.TempDir())
	d.Wait("the end of that", func() bool { return !strings.Contains(d.Text(), "could not be sent") })
}

func TestIconIsHiddenAndQuits(t *testing.T) {
	d := newDesk(t)
	d.Begin()
	d.must(exitOK, "engine", "start")
	d.Icon()
	d.Click("Hide this icon, filebridge goes on")
	isGone := func() bool { return len(d.Icons()) == 0 }
	d.Wait("the end of the icon", isGone)
	d.must(exitOK, "engine", "start") // which runs already
	d.must(exitOK, "status")
	time.Sleep(300 * time.Millisecond)
	if !isGone() {
		t.Error("an icon that somebody has hidden comes back by itself")
	}
	contains(t, "tray", d.must(exitOK, "tray"), "The icon is there. ")
	d.Icon()
	d.Click("Quit filebridge")
	d.Wait("the end of the icon", isGone)
	contains(t, "status", d.must(exitError, "status"), "no engine is running")
	d.must(exitOK, "engine", "start")
	d.Icon() // it is not hidden any more
}

// The process of an icon waits for the end of the one before it. What that one has been told meanwhile counts for it too.
func TestIconIsHiddenWhileAnotherWaits(t *testing.T) {
	d := newDesk(t)
	d.Begin()
	d.must(exitOK, "engine", "start")
	d.Icon()
	second := d.start("tray", "run", "--unattended")
	time.Sleep(500 * time.Millisecond) // it has read what is in the file, and waits
	d.Click("Hide this icon, filebridge goes on")
	select {
	case <-second.done:
	case <-time.After(10 * time.Second):
		t.Error("an icon that somebody has just hidden is there again")
	}
}

// If nobody knows whether there is an icon, nobody says that there is one.
func TestIconWithoutItsLock(t *testing.T) {
	d := newDesk(t)
	d.Begin()
	lock := filepath.Join(d.dirs().State, "tray.lock")
	if err := os.WriteFile(lock, nil, 0); err != nil { // as "sudo filebridge tray" can leave it
		t.Fatal(err)
	}
	contains(t, "tray", d.must(exitError, "tray"), "nobody can say whether there is an icon already", "!The icon is there")
}

// Whoever has asked for the icon can have given up before it comes.
func TestNobodyWaitsForTheIcon(t *testing.T) {
	d := newDesk(t)
	d.Begin()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	read.Close()
	defer write.Close()
	icon := exec.Command(os.Args[0], "tray", "run")
	icon.Env = append(os.Environ(), "FILEBRIDGE_TEST_MAIN=1", "FILEBRIDGE_HOME="+d.folder, "HOME="+d.user, "DBUS_SESSION_BUS_ADDRESS="+os.Getenv("FILEBRIDGE_TEST_BUS"))
	icon.Stdout = write
	testssh.EndWithTests(icon)
	if err := icon.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- icon.Wait() }()
	d.Icon()
	select {
	case err := <-ended:
		t.Errorf("the icon has gone too: %v", err)
	case <-time.After(time.Second):
	}
	_ = icon.Process.Kill()
}

// Nobody who has not asked for an icon hears that there can be none, but for one word on a desktop that has no place for it.
func TestNoPlaceForAnIcon(t *testing.T) {
	d := newDesk(t)
	contains(t, "without a tray", d.must(exitOK, "engine", "start"), "NOTICE: This desktop shows no icons of programs", "AppIndicator")
	contains(t, "again", d.must(exitOK, "engine", "start"), "!NOTICE: This desktop")
	contains(t, "tray", d.must(exitError, "tray"), "filebridge: This desktop shows no icons of programs")
	d.Begin()
	for name, change := range map[string][2]string{"over SSH": {"SSH_CONNECTION", "1 2 3 4"}, "without a screen": {"DISPLAY", ""}} {
		t.Setenv(change[0], change[1])
		contains(t, name, d.must(exitOK, "engine", "start"), "!icon", "!desktop")
		contains(t, name, d.must(exitError, "tray"), "there is no screen here")
		t.Setenv("SSH_CONNECTION", "")
	}
	t.Setenv("DISPLAY", ":nowhere")
	t.Setenv("FILEBRIDGE_TEST_ICON", "off")
	d.must(exitOK, "engine", "start")
	d.must(exitOK, "tray", "run", "--unattended") // as the desktop starts it at the sign-in
	time.Sleep(300 * time.Millisecond)
	if icons := d.Icons(); len(icons) != 0 {
		t.Errorf("there is %q", icons)
	}
	other := newBackground(t)
	if err := os.RemoveAll(other.folder); err != nil {
		t.Fatal(err)
	}
	contains(t, "before the first start", other.must(exitError, "tray"), "If filebridge has never run here", "engine start")
	if _, err := os.Stat(other.folder); !os.IsNotExist(err) {
		t.Error("the icon has made a home folder")
	}
}

// The built program says what has failed over the bus of the desktop, without the name of the file, once, and a click opens the list. A new icon does not
// say it again.
func TestNotificationOfTheWholeProgram(t *testing.T) {
	d := newDesk(t)
	d.Begin()
	server := testdesktop.NewNotifier(t, d.address, "body", "body-markup", "actions")
	server.Begin()
	d.must(exitOK, "engine", "start")
	d.says(isCalm)
	d.must(exitError, "cp", filepath.Join(t.TempDir(), "a secret name"), "local:tmp")
	d.says("filebridge: 1 thing needs you")
	for begin := time.Now(); len(server.All()) == 0; time.Sleep(100 * time.Millisecond) {
		if time.Since(begin) > time.Minute {
			t.Fatal("nothing is said")
		}
	}
	if got := server.All()[0]; got.Title != "filebridge" || got.Text != "1 file has failed in a transfer" {
		t.Errorf("it says %+v", got)
	}
	server.Click()
	d.Wait("the screens", func() bool {
		opened, _ := os.ReadFile(d.opened)
		return strings.Contains(string(opened), "/transfers#ticket=") || strings.Contains(d.Text(), "without the web screens") // as if nobody has built them
	})
	d.Click("Hide this icon, filebridge goes on")
	d.Wait("the end of the icon", func() bool { return len(d.Icons()) == 0 })
	d.must(exitOK, "tray")
	d.says("filebridge: 1 thing needs you")
	time.Sleep(17 * time.Second)
	if all := server.All(); len(all) != 1 {
		t.Errorf("a new icon says it again: %+v", all)
	}
}
