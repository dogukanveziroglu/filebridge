//go:build linux || darwin || windows

package tray_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/client"
	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/testdesktop"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This test has the built program, a real engine with a server as a folder, and the desktop of this computer, on which everything can be seen. So it only
// runs where somebody has asked for it: FILEBRIDGE_TEST_DESKTOP is a folder for pictures of the screen.

type bench struct {
	*testing.T
	testdesktop.Side
	program, folder string
	pictures        string
}

func (b *bench) run(want int, args ...string) string {
	b.Helper()
	c := exec.Command(b.program, append([]string{"--home", b.folder}, args...)...)
	out, err := c.CombinedOutput()
	if code := c.ProcessState.ExitCode(); code != want {
		b.Fatalf("%q: code %d, %v\n%s", args, code, err, out)
	}
	return string(out)
}

func (b *bench) engine() *client.Client {
	b.Helper()
	dirs, err := home.Resolve(b.folder)
	if err != nil {
		b.Fatal(err)
	}
	c, err := client.Connect(b.Context(), dirs)
	if err != nil {
		b.Fatal(err)
	}
	return c
}

func (b *bench) ask(method, path string, body, answer any) error {
	data, err := b.engine().Raw(b.Context(), method, path, body)
	if err == nil && answer != nil {
		err = json.Unmarshal(data, answer)
	}
	return err
}

func (b *bench) must(err error) {
	b.Helper()
	if err != nil {
		b.Fatal(err)
	}
}

func (b *bench) sees(line string) {
	b.Helper()
	testdesktop.Wait(b.T, b.Side, "“"+line+"”", 40*time.Second, func() bool { return testdesktop.Has(b.Text(), line) })
}

func (b *bench) clicks(words ...string) {
	b.Helper()
	b.sees(words[len(words)-1])
	b.must(b.Side.Click(words...))
}

func (b *bench) picture(name string) {
	b.Picture(filepath.Join(b.pictures, runtime.GOOS+"-"+name+".png"))
}

func TestIconOnTheDesktop(t *testing.T) {
	pictures := os.Getenv("FILEBRIDGE_TEST_DESKTOP")
	if pictures == "" {
		t.Skip("this test shows the icon on the desktop of this computer and clicks there. If you want that, set FILEBRIDGE_TEST_DESKTOP to a folder for pictures")
	}
	b := &bench{T: t, Side: testdesktop.Here(t), folder: filepath.Join(t.TempDir(), "home"), pictures: pictures}
	b.program = filepath.Join(t.TempDir(), "filebridge")
	if runtime.GOOS == "windows" {
		b.program += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", b.program, "github.com/dogukanveziroglu/filebridge/cmd/filebridge").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if runtime.GOOS == "linux" {
		t.Setenv("DISPLAY", ":nowhere")
	}
	if runtime.GOOS != "windows" {
		t.Setenv("HOME", t.TempDir()) // folders of servers are in there
	}
	t.Setenv("SSH_CONNECTION", "")
	t.Setenv("FILEBRIDGE_TRAY", "") // it is off for all other tests
	server := testssh.Start(t, testssh.Config{})
	server.WriteFile("/hello.txt", "hello")

	b.run(0, "init", "--key-file", filepath.Join(t.TempDir(), "key"))
	b.run(0, "engine", "start")
	t.Cleanup(func() { _ = exec.Command(b.program, "--home", b.folder, "engine", "stop").Run() })
	testdesktop.Wait(t, b.Side, "the icon", 40*time.Second, b.HasIcon)
	b.sees("Nothing is on its way")
	b.sees("Add a server")
	b.picture("calm")
	if _, err := b.engine().Screens(t.Context()); err == nil && runtime.GOOS != "linux" { // where the program was built with them
		b.clicks("Open filebridge")
		time.Sleep(25 * time.Second) // a browser that has never run needs its time
		b.picture("screens")
		t.Logf("after a click on “Open filebridge”:\n%s", b.Text())
	}

	// A new server, and one click that makes a folder of it.
	id := b.add("Office & Home_1", server.Options())
	b.sees("Office & Home_1")
	b.clicks("Mount", "Office & Home_1")
	var all []wire.Volume
	testdesktop.Wait(t, b.Side, "the folder", 40*time.Second, func() bool {
		b.must(b.ask(http.MethodGet, "/v1/volumes", nil, &all))
		return len(all) == 1 && all[0].State == wire.VolumeOn && all[0].ReadOnly
	})
	place := all[0].Place
	if runtime.GOOS == "windows" {
		place += `\`
	}
	if text, err := os.ReadFile(filepath.Join(place, "hello.txt")); err != nil || string(text) != "hello" {
		t.Errorf("the folder has %q, %v", text, err)
	}
	line := "Office & Home_1"
	if runtime.GOOS == "windows" {
		line += " (" + all[0].Place + ")"
	}
	b.sees(line)
	time.Sleep(3 * time.Second) // the file manager opens
	b.picture("folder")

	// Whatever uses the folder keeps it, and the menu says what that is.
	file, err := os.Open(filepath.Join(place, "hello.txt"))
	b.must(err)
	b.clicks("Unmount", all[0].Name)
	testdesktop.Wait(t, b.Side, "the reason", 40*time.Second, func() bool { return strings.Contains(b.Text(), "stays, because it is used by") })
	t.Logf("while a program uses it:\n%s", b.Text())
	b.sees(line) // and not that it is being unmounted
	b.must(file.Close())

	if runtime.GOOS == "windows" { // what a crash of the Explorer does, which Windows starts again, or we
		b.must(exec.Command("taskkill", "/f", "/im", "explorer.exe").Run())
		time.Sleep(5 * time.Second)
		if out, _ := exec.Command("tasklist", "/fi", "imagename eq explorer.exe").Output(); !bytes.Contains(out, []byte("explorer.exe")) {
			b.must(exec.Command("explorer.exe").Start())
		}
		testdesktop.Wait(t, b.Side, "the icon in the new taskbar", 60*time.Second, b.HasIcon)
		b.sees("Open filebridge")
	}
	testdesktop.Wait(t, b.Side, "the end of the folder", 60*time.Second, func() bool {
		b.must(b.ask(http.MethodGet, "/v1/volumes", nil, &all))
		if all[0].State == wire.VolumeOff {
			return true
		}
		_ = b.Side.Click("Unmount", all[0].Name) // the file manager can still have it open
		time.Sleep(2 * time.Second)
		if strings.Contains(b.Text(), "is used by explorer.exe") { // its window, which nobody closes here
			_ = b.ask(http.MethodPost, "/v1/volumes/"+all[0].ID+"/unmount", wire.Unmount{Force: true}, nil)
		}
		return false
	})

	// A server with another password by now.
	wrong := server.Options()
	wrong["pass"] = "not this one"
	b.add("Locked", wrong)
	b.clicks("Mount", "Locked")
	b.sees("“Locked” has refused the sign-in")
	b.picture("needs-you")

	// The engine crashes, and the icon can start another one.
	b.must(b.kill())
	b.sees("filebridge is not running")
	b.picture("no-engine")
	b.clicks("Start filebridge")
	b.sees("Nothing is on its way")
	b.must(b.ask(http.MethodGet, "/v1/connections/"+id, nil, nil))
	b.clicks("Quit", "Quit filebridge")
	testdesktop.Wait(t, b.Side, "the end of the icon", 60*time.Second, func() bool { return !b.HasIcon() })
	b.run(1, "status")
}

func (b *bench) add(label string, options map[string]string) (id string) {
	b.Helper()
	var c wire.Created
	b.must(b.ask(http.MethodPost, "/v1/connections", wire.NewConnection{Label: label, Type: "sftp", Options: options}, &c))
	err := b.ask(http.MethodPost, "/v1/connections/"+c.ID+"/check", nil, nil)
	asked, _ := errors.AsType[*wire.Error](err)
	if asked == nil || asked.Details == nil || asked.Details.Challenge == nil {
		return c.ID // it is known already
	}
	b.must(b.ask(http.MethodPost, "/v1/trust/"+asked.Details.Challenge.ID, map[string]string{"decision": "accept"}, nil))
	return c.ID
}

// kill ends the engine as a crash does.
func (b *bench) kill() error {
	dirs, err := home.Resolve(b.folder)
	if err != nil {
		return err
	}
	f, err := dirs.ReadRuntime()
	if err != nil {
		return err
	}
	p, err := os.FindProcess(f.PID)
	if err != nil {
		return err
	}
	return p.Kill()
}
