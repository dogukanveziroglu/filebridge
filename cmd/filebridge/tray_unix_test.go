//go:build unix

package main

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/autostart"
	"github.com/dogukanveziroglu/filebridge/internal/tray"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// What a click on each line asks the engine for, and what it opens. None of them uses force, or deletes anything but the folder that the same click has just
// made in vain.
func TestClicksInTheMenu(t *testing.T) {
	opened := func(folder string) string {
		time.Sleep(50 * time.Millisecond) // the script can still be writing
		args, _ := os.ReadFile(filepath.Join(folder, "args"))
		page, _ := os.ReadFile(filepath.Join(folder, "page"))
		for _, name := range []string{"args", "page"} {
			os.Remove(filepath.Join(folder, name))
		}
		if len(page) > 0 {
			return string(page)
		}
		return strings.TrimSuffix(string(args), "\n")
	}
	const create = `create {"connection":"c_1","path":"","name":"","place":"","read_only":true,"at_start":false}`
	busy := &wire.Error{Code: wire.CodeInUse, Message: "vim (12) uses this folder", Details: &wire.Details{Programs: []wire.Program{{PID: 12, Name: "vim"}, {PID: 13, Name: "vim"}, {PID: 14, Name: "less"}, {PID: 15, Name: "bash"}}}}
	for name, c := range map[string]struct {
		do     tray.Action
		change func(f *fakeEngine)
		asked  string
		opened []string // texts in what was opened
		err    string
	}{
		"open":              {tray.Action{Do: tray.DoOpen, About: "v_on"}, nil, "", []string{"/m/on"}, ""},
		"open what is off":  {tray.Action{Do: tray.DoOpen, About: "v_off"}, nil, "", nil, "“Off” is not mounted now"},
		"open what is gone": {tray.Action{Do: tray.DoOpen, About: "v_x"}, nil, "", nil, "this " + thingHere + " is not there any more"},
		"mount":             {tray.Action{Do: tray.DoMount, About: "v_off"}, nil, "mount v_off", []string{"/m/off"}, ""},
		"mount in vain": {tray.Action{Do: tray.DoMount, About: "v_off"}, func(f *fakeEngine) { f.volumes.noMount = wire.Errorf(wire.CodeInUse, "something is there") },
			"mount v_off", nil, "the " + thingHere + " could not be mounted: something is there"},
		"show": {tray.Action{Do: tray.DoShow, About: "c_1"}, nil, create + "\nmount v_new",
			[]string{"/home/ada/filebridge/NAS"}, ""},
		"show in vain": {tray.Action{Do: tray.DoShow, About: "c_1"}, func(f *fakeEngine) { f.volumes.noMount = wire.Errorf(wire.CodeMountUnavailable, "no fuse") },
			create + "\nmount v_new\nunmount v_new\nremove v_new", nil,
			"the " + thingHere + " could not be mounted: no fuse"},
		"show in vain, and somebody else could": {tray.Action{Do: tray.DoShow, About: "c_1"}, func(f *fakeEngine) {
			f.volumes.noMount, f.volumes.noUnmount = wire.Errorf(wire.CodeRemoteTimeout, "too slow"), busy
		}, create + "\nmount v_new\nunmount v_new", nil, "the " + thingHere + " could not be mounted: too slow"},
		"a server that wants a person": {tray.Action{Do: tray.DoMount, About: "v_off"}, func(f *fakeEngine) { f.noList = wire.Errorf(wire.CodeCodeRequired, "a code") },
			"mount v_off", []string{"/connections?at=c_1#ticket="}, "the browser has not opened filebridge"},
		"a server that is away": {tray.Action{Do: tray.DoMount, About: "v_off"}, func(f *fakeEngine) { f.noList = wire.Errorf(wire.CodeRemoteUnreachable, "no route") },
			"mount v_off", nil, "the server of “Off” does not answer. The " + thingHere + " works as soon as it does"},
		"a folder that goes while its server is asked": {tray.Action{Do: tray.DoMount, About: "v_off"}, func(f *fakeEngine) {
			f.checked = func() { f.volumes.all[1].State = wire.VolumeOff }
		}, "mount v_off", nil, "“Off” is not mounted now"},
		"unmount":      {tray.Action{Do: tray.DoUnmount, About: "v_on"}, nil, "unmount v_on", nil, ""},
		"unmount busy": {tray.Action{Do: tray.DoUnmount, About: "v_on"}, func(f *fakeEngine) { f.volumes.noUnmount = busy }, "unmount v_on", nil, "“On” stays, because it is used by vim, less and others"},
		"a screen":     {tray.Action{Do: tray.DoScreen, About: "jobs?id=j_1#job j_1"}, nil, "", []string{"/jobs?id=j_1#ticket="}, "the browser has not opened filebridge"},
		"all screens":  {tray.Action{Do: tray.DoScreen, About: ""}, nil, "", []string{"/#ticket="}, "the browser has not opened filebridge"},
	} {
		t.Run(name, func(t *testing.T) {
			f := startFake(t)
			exit := "exit 0"
			if strings.Contains(strings.Join(c.opened, ""), "ticket") {
				exit = "exit 3" // no browser is there, so nobody has to wait for one
			}
			browser := fakeBrowser(t, exit)
			f.volumes.all = []wire.Volume{{ID: "v_on", Connection: "c_1", Name: "On", Place: "/m/on", State: wire.VolumeOn}, {ID: "v_off", Connection: "c_1", Name: "Off", Place: "/m/off", State: wire.VolumeOff}}
			if c.change != nil {
				c.change(f)
			}
			a := &app{in: os.Stdin, out: io.Discard, errOut: io.Discard, home: f.home}
			dirs, err := a.dirs()
			if err != nil {
				t.Fatal(err)
			}
			err = a.act(t.Context(), autostart.Engine{}, dirs, c.do)
			if got := errorText(err); got != c.err {
				t.Errorf("it says %q, want %q", got, c.err)
			}
			if got := f.volumes.took(); got != c.asked {
				t.Errorf("it asked for %q, want %q", got, c.asked)
			}
			got := opened(browser)
			if len(c.opened) == 0 && got != "" {
				t.Errorf("it opened %q", got)
			}
			for _, text := range c.opened {
				contains(t, "what was opened", got, text)
			}
		})
	}
}

// The lines about the pause for everything do what they say.
func TestPauseInTheMenu(t *testing.T) {
	f := startFake(t)
	a := &app{in: os.Stdin, out: io.Discard, errOut: io.Discard, home: f.home}
	dirs, err := a.dirs()
	if err != nil {
		t.Fatal(err)
	}
	for _, about := range []string{"1h", "08:00", ""} {
		if err := a.act(t.Context(), autostart.Engine{}, dirs, tray.Action{Do: tray.DoPause, About: about}); err != nil || !f.allPauses.Paused().Paused {
			t.Errorf("a pause for %q: %v", about, err)
		}
	}
	if want := []wire.NewPause{{Seconds: 3600}, {Until: "08:00"}, {}}; !slices.Equal(f.allPauses.asked, want) {
		t.Errorf("the engine has heard %+v", f.allPauses.asked)
	}
	if err := a.act(t.Context(), autostart.Engine{}, dirs, tray.Action{Do: tray.DoResume}); err != nil || f.allPauses.Paused().Paused {
		t.Errorf("going on: %v", err)
	}
	if got := errorText(a.act(t.Context(), autostart.Engine{}, dirs, tray.Action{Do: tray.DoPause, About: "25:00"})); got != `nothing was paused: "25:00" is no time of the day; write it like 08:00` {
		t.Errorf("a pause that the engine refuses says %q", got)
	}
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// A folder whose name ends like that of a program is started by macOS, with everything that a server has put into it.
func TestFolderThatLooksLikeAProgram(t *testing.T) {
	for name, isMore := range map[string]bool{"Photos.app": true, "Photos.APP": true, "x.rtfd": true, "nas.example.com": false, "NAS": false} {
		place := filepath.Join(t.TempDir(), name)
		if err := os.Mkdir(place, 0o700); err != nil {
			t.Fatal(err)
		}
		want := "xdg-open " + place
		if runtime.GOOS == "darwin" {
			want = "open " + place
			if isMore {
				want = "open -R " + place
			}
		}
		if line := strings.Join(folderCommand(place).Args, " "); line != want {
			t.Errorf("it is opened with %q, want %q", line, want)
		}
	}
}
