package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/api"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// fakeVolumes are the volumes of fakeEngine.
type fakeVolumes struct {
	api.Volumes // a call that no test expects hits the nil interface
	all         []wire.Volume
	asked       []string // what was done, and to which volume
	noMount     error    // the answers of Mount, Unmount, Remove and List, if set
	noUnmount   error
	noRemove    error
	noList      error
	from        string             // where the command stood when it asked for the last unmount
	listed      func()             // called by List, if set
	stops       func()             // called by Mount, if set, which then waits until the command has gone
	waits       *wire.ErrorPayload // what the engine has found out about the server when it has mounted a volume
}

func (*fakeVolumes) Subscribe(func(wire.Volume), func(string)) {}

func (f *fakeVolumes) List(context.Context) ([]wire.Volume, error) {
	if f.listed != nil {
		f.listed()
	}
	return f.all, f.noList
}

func (f *fakeVolumes) find(id string) (*wire.Volume, error) {
	if i := slices.IndexFunc(f.all, func(v wire.Volume) bool { return v.ID == id }); i >= 0 {
		return &f.all[i], nil
	}
	return new(wire.Volume), wire.Errorf(wire.CodeNotFound, "there is no volume %q", id)
}

func (f *fakeVolumes) Get(_ context.Context, id string) (wire.Volume, error) {
	v, err := f.find(id)
	return *v, err
}

func (f *fakeVolumes) Create(_ context.Context, n wire.NewVolume) (wire.Volume, error) {
	text, _ := json.Marshal(n)
	f.asked = append(f.asked, "create "+string(text))
	name := cmp.Or(n.Name, "NAS")
	f.all = append(f.all, wire.Volume{ID: "v_new", Connection: n.Connection, Path: n.Path, Name: name, Place: cmp.Or(n.Place, "/home/ada/filebridge/"+name),
		ReadOnly: n.ReadOnly, AtStart: n.AtStart, State: wire.VolumeOff, Warnings: []string{}})
	return f.all[len(f.all)-1], nil
}

func (f *fakeVolumes) Change(_ context.Context, id string, c wire.VolumeChange) (wire.Volume, error) {
	text, _ := json.Marshal(c)
	f.asked = append(f.asked, "change "+id+" "+string(text))
	v, err := f.find(id)
	if err == nil && c.Name != nil && v.State != wire.VolumeOff {
		return *v, wire.Errorf(wire.CodeInUse, "the volume is mounted")
	}
	if c.Name != nil {
		v.Name = *c.Name
	}
	if c.ReadOnly != nil {
		v.ReadOnly = *c.ReadOnly
	}
	v.AtStart = c.AtStart != nil && *c.AtStart
	return *v, err
}

func (f *fakeVolumes) Remove(_ context.Context, id string) error {
	f.asked = append(f.asked, "remove "+id)
	return f.noRemove
}

func (f *fakeVolumes) Mount(ctx context.Context, id string) (wire.Volume, error) {
	f.asked = append(f.asked, "mount "+id)
	if f.stops != nil {
		f.stops()
		<-ctx.Done()
		return wire.Volume{}, ctx.Err()
	}
	v, err := f.find(id)
	if f.noMount != nil {
		return *v, f.noMount
	}
	if v.State = wire.VolumeOn; f.waits != nil {
		v.State, v.Reason = wire.VolumeWaiting, f.waits
	}
	return *v, err
}

func (f *fakeVolumes) Unmount(_ context.Context, id string, force bool) (wire.Volume, error) {
	what := "unmount "
	if force {
		what = "unmount by force "
	}
	f.asked = append(f.asked, what+id)
	f.from, _ = os.Getwd()
	v, err := f.find(id)
	return *v, cmp.Or(f.noUnmount, err)
}

// took returns what was done since the last call.
func (f *fakeVolumes) took() string {
	all := strings.Join(f.asked, "\n")
	f.asked = nil
	return all
}

func TestMount(t *testing.T) {
	f := startFake(t)
	r := f.run(t, "", "mount", "c_1:")
	if want := "“NAS” is in /home/ada/filebridge/NAS. Programs can only read there.\n"; r != (result{exitOK, want, ""}) {
		t.Errorf("got %+v", r)
	}
	if got, want := f.volumes.took(), `create {"connection":"c_1","path":"","name":"","place":"","read_only":true,"at_start":false}`+"\nmount v_new"; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if f.lists != 1 || f.path != "" {
		t.Errorf("the folder was listed %d times, at %q", f.lists, f.path)
	}
	// The same command is no second volume, and brings back one that is off.
	f.volumes.all[0].State = wire.VolumeOff
	if r := f.run(t, "", "mount", "c_1"); r.code != exitOK || f.volumes.took() != "mount v_new" {
		t.Errorf("once more: %+v", r)
	}
	if r := f.run(t, "", "mount", "c_1:", "--at-start"); r.code != exitOK || f.volumes.took() != "change v_new {\"name\":null,\"place\":null,\"read_only\":null,\"at_start\":true}\nmount v_new" {
		t.Errorf("with --at-start: %+v", r)
	}
	// Without the option, what was chosen before stays. With it, both ways are possible.
	for args, want := range map[string]string{
		"mount c_1:":                  "mount v_new",
		"mount c_1: --at-start":       "mount v_new",
		"mount c_1: --at-start=false": "change v_new {\"name\":null,\"place\":null,\"read_only\":null,\"at_start\":false}\nmount v_new",
	} {
		f.volumes.all[0].AtStart = true
		if r := f.run(t, "", strings.Fields(args)...); r.code != exitOK || f.volumes.took() != want {
			t.Errorf("%s: %+v", args, r)
		}
	}
	for args, want := range map[string]string{
		"mount c_1: --write":       "Programs can read and save there.\n",
		"mount c_1: --write=false": "Programs can only read there.\n",
	} {
		isOnlyRead := strings.Contains(want, "only")
		f.volumes.all[0].ReadOnly = !isOnlyRead
		asked := fmt.Sprintf("change v_new {\"name\":null,\"place\":null,\"read_only\":%t,\"at_start\":null}\nmount v_new", isOnlyRead)
		if r := f.run(t, "", strings.Fields(args)...); r.code != exitOK || !strings.HasSuffix(r.out, want) || f.volumes.took() != asked {
			t.Errorf("%s: %+v", args, r)
		}
		if r := f.run(t, "", "mount", "c_1:"); !strings.HasSuffix(r.out, want) || f.volumes.took() != "mount v_new" {
			t.Errorf("%s, and then without the option: %+v", args, r)
		}
	}
	if r := f.run(t, "", "mount", "c_1:", "--name", "nas"); r.code != exitError || !strings.HasSuffix(r.errOut, "in_use: the volume is mounted. Use: filebridge --home "+f.home+" unmount NAS\n") {
		t.Errorf("another name: %+v", r)
	}
	f.volumes.took()
	if r := f.run(t, "", "--json", "mount", "c_1:"); r.code != exitOK || !strings.HasPrefix(r.out, `{"id":"v_new",`) || strings.Count(r.out, "\n") != 1 {
		t.Errorf("as JSON: %+v", r)
	}
	f.volumes.took()

	asJSON := func(path string) string {
		text, _ := json.Marshal(path)
		return string(text)
	}
	// Another folder of the server, another name or another place is another volume.
	link := filepath.Join(t.TempDir(), "link")
	real, err := filepath.EvalSymlinks(t.TempDir())
	if err == nil {
		err = os.Symlink(real, link)
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		args string
		want string
	}{
		{"c_1:docs/a/", `"path":"docs/a","name":"","place":""`},
		{"c_1: --name work", `"path":"","name":"work","place":""`},
		{"c_1: " + link + "/new", `"path":"","name":"","place":` + asJSON(filepath.Join(real, "new"))},
		{"c_1:docs " + link + " --at-start", `"path":"docs","name":"","place":` + asJSON(real) + `,"read_only":true,"at_start":true`},
		{"c_1:letters --write", `"path":"letters","name":"","place":"","read_only":false`},
	} {
		r := f.run(t, "", append([]string{"mount"}, strings.Fields(test.args)...)...)
		if got := f.volumes.took(); r.code != exitOK || !strings.Contains(got, test.want) {
			t.Errorf("%s: %+v, and the engine was asked to %s", test.args, r, got)
		}
		f.run(t, "", append([]string{"mount"}, strings.Fields(test.args)...)...)
		if got := f.volumes.took(); got != "mount v_new" {
			t.Errorf("%s, once more: the engine was asked to %s", test.args, got)
		}
	}
}

// The engine asks no server for a mount, so what is wrong there is said here, where somebody can do something about it.
// Programs hear only that no space is left, so whoever makes the folder hears why.
func TestMountWithoutRoom(t *testing.T) {
	f := startFake(t)
	f.volumes.all = []wire.Volume{{ID: "v_1", Connection: "c_1", Name: "NAS", Place: "/home/ada/NAS", State: wire.VolumeOff, Warnings: []string{"Programs cannot save anything there"}}}
	want := result{exitOK, "“NAS” is in /home/ada/NAS. Programs can read and save there.\n", "Warning: Programs cannot save anything there\n"}
	if r := f.run(t, "", "mount", "c_1:"); r != want {
		t.Errorf("got %+v", r)
	}
	if r := f.run(t, "", "mount", "c_1:", "--json"); r.errOut != "" || !strings.Contains(r.out, "Programs cannot save anything there") {
		t.Errorf("as JSON: %+v", r)
	}
}

func TestMountWithAServerThatRefuses(t *testing.T) {
	f := startFake(t)
	f.noList = wire.Errorf(wire.CodeRemoteAuthFailed, "the server refused the password")
	r := f.run(t, "", "mount", "c_1:")
	if r.code != exitError || r.out != "" {
		t.Errorf("got %+v", r)
	}
	contains(t, "errors", r.errOut, "the server refused the password (remote_auth_failed)", "connections change c_1 --secret pass",
		"“NAS” is mounted in /home/ada/filebridge/NAS all the same, and works as soon as that is solved")
	r = f.run(t, "", "--json", "mount", "c_1:")
	if lines := strings.Split(r.out, "\n"); r.code != exitError || len(lines) != 3 || !strings.Contains(lines[0], `"state":"on"`) || !strings.Contains(lines[1], `"remote_auth_failed"`) {
		t.Errorf("as JSON: %+v", r)
	}
	f.challenge = &wire.Challenge{ID: "ch_1", Address: "nas:22", KeyType: "ssh-ed25519", Fingerprint: newKey}
	r = f.run(t, "", "mount", "c_1:")
	contains(t, "a key that nobody knows", r.errOut, newKey, "trust ch_1", "all the same")
}

// The engine tries a server that was away only now and then, and a store that was locked or a server that has refused the sign-in not at
// all. So its reason can be over, and whoever types the command once more wants to know how it is.
func TestMountAsksAgainWhatCanBeOver(t *testing.T) {
	f := startFake(t)
	for _, code := range []wire.Code{wire.CodeRemoteUnreachable, wire.CodeRemoteTimeout, wire.CodeEngineStopping, wire.CodeStoreLocked, wire.CodeRemoteAuthFailed} {
		f.lists, f.volumes.all = 0, nil
		f.volumes.waits = &wire.ErrorPayload{Code: code, Message: "an old reason", Retryable: code.Retryable()}
		for range 2 { // the second one finds the folder mounted
			if r := f.run(t, "", "mount", "c_1:"); r.code != exitOK || r.errOut != "" {
				t.Errorf("%s: got %+v", code, r)
			}
		}
		if f.lists != 2 {
			t.Errorf("%s: two commands have asked the server %d times", code, f.lists)
		}
	}
	f.noList = wire.Errorf(wire.CodeRemoteUnreachable, "still no route")
	r := f.run(t, "", "mount", "c_1:")
	contains(t, "a server that is still away", r.errOut, "still no route (remote_unreachable)", "all the same", "!an old reason")
}

func TestMountOfANameInAnOldEncoding(t *testing.T) {
	f := startFake(t)
	r := f.run(t, "", "mount", "c_1:caf\xe9")
	if r.code != exitUsage || len(f.volumes.all) != 0 {
		t.Errorf("got %+v", r)
	}
	contains(t, "errors", r.errOut, `"c_1:caf\xe9" is not valid UTF-8`)
}

func TestMountThatFails(t *testing.T) {
	f := startFake(t)
	f.volumes.noMount = &wire.Error{Code: wire.CodeMountUnavailable, Details: &wire.Details{Missing: []string{"fuse3"}},
		Message: "This computer cannot show servers as folders yet. Install the package fuse3, for example with: sudo apt install fuse3"}
	r := f.run(t, "", "mount", "c_1:")
	if r.code != exitError || f.lists != 0 || r.out != "" {
		t.Errorf("got %+v, and the server was asked %d times", r, f.lists)
	}
	contains(t, "errors", r.errOut, "mount_unavailable: This computer", "sudo apt install fuse3\n", "!all the same")
	// The same command begins from nothing when the package is there.
	if got := f.volumes.took(); !strings.HasSuffix(got, "mount v_new\nunmount by force v_new\nremove v_new") {
		t.Errorf("the engine was asked to %s", got)
	}
	// What was in the list before stays there.
	f.volumes.all = []wire.Volume{{ID: "v_1", Connection: "c_1", Name: "NAS", Place: "/x", State: wire.VolumeOff}}
	if r := f.run(t, "", "mount", "c_1:"); r.code != exitError || f.volumes.took() != "mount v_1" {
		t.Errorf("one from before: %+v", r)
	}
}

// Ctrl+C while the engine mounts: nobody would look for a folder of a command that was stopped.
func TestInterruptedMountLeavesNothing(t *testing.T) {
	f := startFake(t)
	ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
	defer stop()
	f.volumes.stops = stop
	var out, errOut strings.Builder
	code := run(ctx, []string{"--home", f.home, "mount", "c_1:"}, os.Stdin, &out, &errOut)
	if code != exitError || out.String() != "" || errOut.String() != "filebridge: interrupted\n" {
		t.Errorf("code %d, %s%s", code, &out, &errOut)
	}
	if got := f.volumes.took(); !strings.HasSuffix(got, "mount v_new\nunmount by force v_new\nremove v_new") || f.lists != 0 {
		t.Errorf("the engine was asked to %s", got)
	}
}

// Otherwise a wrong letter would leave a folder that never works, and is in the way of the right command.
func TestMountWithAMistakeInThePath(t *testing.T) {
	f := startFake(t)
	f.noLists = map[string]error{
		"phots":    wire.Errorf(wire.CodePathNotFound, "\"phots\" does not exist"),
		"film.bin": wire.Errorf(wire.CodeNotAFolder, "\"film.bin\" is a file"),
	}
	for path, want := range map[string]string{
		"phots": "filebridge: \"phots\" does not exist (path_not_found)\n", "film.bin": "filebridge: \"film.bin\" is a file (not_a_folder)\n",
	} {
		if r := f.run(t, "", "mount", "c_1:"+path); r != (result{exitError, "", want}) {
			t.Errorf("%s: got %+v", path, r)
		}
		if got := f.volumes.took(); !strings.HasSuffix(got, "mount v_new\nunmount by force v_new\nremove v_new") {
			t.Errorf("%s: the engine was asked to %s", path, got)
		}
		f.volumes.all = nil
		if r := f.run(t, "", "--json", "mount", "c_1:"+path); r.code != exitError || strings.Count(r.out, "\n") != 1 || !strings.HasPrefix(r.out, `{"error":`) {
			t.Errorf("%s, as JSON: got %+v", path, r)
		}
		f.volumes.took()
		f.volumes.all = nil
	}

	// If it cannot be removed, somebody has to know that it is there.
	f.volumes.noRemove = wire.Errorf(wire.CodeInternal, "the disk is full")
	contains(t, "a removal that fails", f.run(t, "", "mount", "c_1:phots").errOut, "“NAS” is still in the list, because it could not be removed: internal: the disk is full", " mounts\n")
	f.volumes.noRemove = nil
	f.volumes.took()

	// A folder that was there before can be gone for a while, for example with a disk of the server.
	f.volumes.all = []wire.Volume{{ID: "v_1", Connection: "c_1", Path: "phots", Name: "phots", Place: "/x", State: wire.VolumeOn}}
	r := f.run(t, "", "mount", "c_1:phots")
	if r.code != exitError || f.volumes.took() != "mount v_1" {
		t.Errorf("one from before: %+v", r)
	}
	home := "filebridge --home " + f.home
	contains(t, "one from before", r.errOut, "“phots” is mounted in /x all the same, and works as soon as that is solved. If the path is wrong, use: "+
		home+" unmount phots && "+home+" mounts rm phots\n")
}

// The check of the connection is about its root, and what the user wants can be better or worse than that.
func TestMountAsksForTheFolderToo(t *testing.T) {
	f := startFake(t)
	f.listing = wire.Listing{Complete: false, Warnings: []string{"a list can be missing entries"}}
	for _, code := range []wire.Code{wire.CodeRemoteDenied, wire.CodePathNotFound, wire.CodeRemoteError} {
		f.noLists = map[string]error{"": wire.Errorf(code, "not this one")}
		r := f.run(t, "", "mount", "c_1:home/ada")
		if r.code != exitOK || r.errOut != "Warning: a list can be missing entries\n" || f.path != "home/ada" {
			t.Errorf("%s at the root: got %+v, and the last list was that of %q", code, r, f.path)
		}
		f.volumes.all = nil
	}
	if r := f.run(t, "", "mount", "c_1:"); r.code != exitError || f.path != "" {
		t.Errorf("the root itself: got %+v", r)
	}
	f.noLists, f.volumes.all = nil, nil
	if r := f.run(t, "", "mount", "c_1:"); r.code != exitOK || r.errOut != "Warning: a list can be missing entries\n" {
		t.Errorf("a list that proves nothing: got %+v", r)
	}
	f.noLists, f.volumes.all = map[string]error{"docs": wire.Errorf(wire.CodeRemoteDenied, "not this one")}, nil
	if r := f.run(t, "", "mount", "c_1:docs"); r.code != exitError || !strings.Contains(r.errOut, "not this one") {
		t.Errorf("a folder that nobody may read below a root that is open: got %+v", r)
	}
	// Nothing else is asked of a server that lets nobody in: it could lock the account.
	for _, code := range []wire.Code{wire.CodeRemoteAuthFailed, wire.CodeRemoteTimeout, wire.CodeStoreLocked} {
		f.lists, f.noList, f.volumes.all = 0, wire.Errorf(code, "nobody comes in"), nil
		if r := f.run(t, "", "mount", "c_1:docs"); r.code != exitError || f.lists != 1 || !strings.Contains(r.errOut, "all the same") {
			t.Errorf("%s: got %+v after %d questions", code, r, f.lists)
		}
	}
}

// On Windows a volume is a drive, with a second path for programs that do not see it.
func TestDrives(t *testing.T) {
	f := startFake(t)
	t.Chdir(t.TempDir()) // the command leaves its folder
	drive := wire.Volume{ID: "v_1", ReadOnly: true, Connection: "c_1", Name: "NAS", Place: "S:", NetworkPath: `\\filebridge\NAS`, State: wire.VolumeOn, Warnings: []string{}}
	f.volumes.all = []wire.Volume{drive, {ID: "v_2", ReadOnly: true, Connection: "c_1", Path: "docs", Name: "docs", Place: "P:", State: wire.VolumeOff, AtStart: true, Warnings: []string{}}}
	if r, want := f.run(t, "", "mount", "c_1:", "--name", "NAS"), "“NAS” is the drive S:. Programs can only read there.\nPrograms that were started as an administrator find it at \\\\filebridge\\NAS.\n"; r != (result{exitOK, want, ""}) {
		t.Errorf("mounted: %+v", r)
	}
	want := `NAME  FROM      DRIVE  ALSO AT           STATE
NAS   c_1:      S:     \\filebridge\NAS  on
docs  c_1:docs  P:     -                 off, at each start
`
	if r := f.run(t, "", "mounts"); r != (result{exitOK, want, ""}) {
		t.Errorf("the list is\n%s%s", r.out, r.errOut)
	}
	f.volumes.took()
	f.volumes.noUnmount = &wire.Error{Code: wire.CodeInUse, Message: "These programs use this drive: explorer.exe (2)", Details: &wire.Details{Programs: []wire.Program{{PID: 2, Name: "explorer.exe"}}}}
	for _, name := range []string{"NAS", `\\FILEBRIDGE\nas`, `\\filebridge\NAS\`} {
		r := f.run(t, "", "unmount", name)
		if got := f.volumes.took(); r.code != exitError || got != "unmount v_1" {
			t.Errorf("unmount %s: %+v after %s", name, r, got)
		}
		contains(t, "in use", r.errOut, "explorer.exe (2). Close it, or use --force: then the drive is unmounted at once", "as long as it is on this drive, and so does a window of the Explorer")
	}
	f.noList = wire.Errorf(wire.CodeRemoteUnreachable, "no way to the server")
	r := f.run(t, "", "mount", "c_1:", "--name", "NAS")
	contains(t, "without the server", r.errOut, "“NAS” is there as the drive S: all the same, and works as soon as that is solved")
}

func TestListOfMounts(t *testing.T) {
	f := startFake(t)
	r := f.run(t, "", "mounts")
	if r.code != exitOK {
		t.Errorf("got %+v", r)
	}
	contains(t, "without any", r.out, "mount --help")
	f.volumes.all = []wire.Volume{
		{ID: "v_1", ReadOnly: true, Connection: "c_1", Name: "NAS", Place: "/home/ada/filebridge/NAS", State: wire.VolumeOn, AtStart: true, Warnings: []string{"a list was not \x1bcomplete"}},
		{ID: "v_2", Connection: "c_1", Path: "docs", Name: "work", Place: "/home/ada/filebridge/work", State: wire.VolumeWaiting,
			Reason: &wire.ErrorPayload{Code: wire.CodeRemoteTimeout, Message: "timeout of 30s"}, Warnings: []string{}},
		{ID: "v_3", ReadOnly: true, Connection: "c_2", Name: "a\x1bb", Place: "/mnt/x", State: wire.VolumeOff, AtStart: true,
			Reason: &wire.ErrorPayload{Code: wire.CodeBadRequest, Message: "There are files in /mnt/x already"}, Warnings: []string{}},
		{ID: "v_4", ReadOnly: true, Connection: "c_2", Name: "off", Place: "/mnt/off", State: wire.VolumeOff, Warnings: []string{}},
		{ID: "v_5", ReadOnly: true, Connection: "c_3", Name: "old", Place: "/mnt/old", State: wire.VolumeWaiting,
			Reason: &wire.ErrorPayload{Code: wire.CodeRemoteAuthFailed, Message: "ssh: handshake failed"}, Warnings: []string{}},
		{ID: "v_6", ReadOnly: true, Connection: "c_3", Path: "a", Name: "older", Place: "/mnt/older", State: wire.VolumeWaiting,
			Reason: &wire.ErrorPayload{Code: wire.CodeRemoteAuthFailed, Message: "ssh: handshake failed"}, Warnings: []string{}},
		{ID: "v_7", ReadOnly: true, Connection: "c_2", Name: "usb", Place: "/mnt/usb", State: wire.VolumeOff, // nobody asks a server for a folder that is off
			Reason: &wire.ErrorPayload{Code: wire.CodeRemoteTimeout, Message: "The disk with /mnt/usb does not answer."}, Warnings: []string{}},
	}
	for i, id := range []string{"c_4", "c_5"} { // behind one server that is away
		f.volumes.all = append(f.volumes.all, wire.Volume{ID: "v_" + id, Connection: id, ReadOnly: true, Name: fmt.Sprint("far", i), Place: "/mnt/far", State: wire.VolumeWaiting,
			Reason: &wire.ErrorPayload{Code: wire.CodeRemoteUnreachable, Details: &wire.Details{Connection: "c_gate"}}, Warnings: []string{}})
	}
	want := `NAME    FROM      FOLDER                     STATE
NAS     c_1:      /home/ada/filebridge/NAS   on, at each start
work    c_1:docs  /home/ada/filebridge/work  waiting, programs can save: the server does not answer
a\x1bb  c_2:      /mnt/x                     off, at each start: There are files in /mnt/x already
off     c_2:      /mnt/off                   off
old     c_3:      /mnt/old                   waiting: the server refused the sign-in
older   c_3:a     /mnt/older                 waiting: the server refused the sign-in
usb     c_2:      /mnt/usb                   off: The disk with /mnt/usb does not answer.
far0    c_4:      /mnt/far                   waiting: the server does not answer
far1    c_5:      /mnt/far                   waiting: the server does not answer
`
	// What helps is said once for each server.
	helps := "To enter a new password or key, use: filebridge --home " + f.home + " connections change c_3 --secret pass\n" +
		"To test \"NAS\" alone, use: filebridge --home " + f.home + " connections check c_gate\n"
	for _, args := range [][]string{{"mounts"}, {"mounts", "list"}} {
		r := f.run(t, "", args...)
		if r != (result{exitOK, want, "Warning about “NAS”: a list was not \\x1bcomplete\n" + helps}) {
			t.Errorf("%v: got %d\n%s%s", args, r.code, r.out, r.errOut)
		}
	}
	if r := f.run(t, "", "mounts", "--json"); !strings.HasPrefix(r.out, `[{"id":"v_1",`) || r.errOut != "" {
		t.Errorf("as JSON: %+v", r)
	}
}

func TestUnmount(t *testing.T) {
	f := startFake(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir) // on Windows, the paths below are on its drive
	f.volumes.all = []wire.Volume{
		{ID: "v_1", Connection: "c_1", Name: "nas", Place: filepath.Join(dir, "work"), State: wire.VolumeOn},
		{ID: "v_2", Connection: "c_1", Name: "NAS 2", Place: filepath.FromSlash(onScreen("/home/ada/filebridge/NAS 2")), State: wire.VolumeOn},
		{ID: "v_3", Connection: "c_1", Name: "work", Place: "/home/ada/filebridge/work", State: wire.VolumeOn},
	}
	for arg, want := range map[string]string{
		"nas": "v_1", "NAS": "v_1", "nas 2": "v_2", "v_2": "v_2", "/home/ada/filebridge/NAS 2/": "v_2",
		"work": "v_3", "./work": "v_1", // a name goes before a folder
	} {
		t.Chdir(dir)
		r := f.run(t, "", "unmount", arg)
		if got := f.volumes.took(); r != (result{exitOK, "Unmounted.\n", ""}) || got != "unmount "+want {
			t.Errorf("%q: %+v, and the engine was asked to %s", arg, r, got)
		}
	}
	// The folder can be the one in which the user stands, and then the command itself would be in the way.
	for _, args := range [][]string{{"unmount", "nas"}, {"unmount", "nas", "--force"}} {
		t.Chdir(dir)
		if f.run(t, "", args...); f.volumes.from != filepath.VolumeName(dir)+string(filepath.Separator) {
			t.Errorf("%v: the command stood in %s", args, f.volumes.from)
		}
		f.volumes.took()
	}
	if f.run(t, "", "unmount", "--force", "nas"); f.volumes.took() != "unmount by force v_1" {
		t.Error("--force did not reach the engine")
	}
	r := f.run(t, "", "unmount", "other")
	if r.code != exitError || f.volumes.took() != "" {
		t.Errorf("got %+v", r)
	}
	contains(t, "a name that nothing has", r.errOut, `not_found: nothing is called "other"`, " mounts\n")

	defer func(here bool) { closesFiles = here }(closesFiles)
	closesFiles = true
	f.volumes.noUnmount = &wire.Error{Code: wire.CodeInUse, Message: "cat (2) uses this folder", Details: &wire.Details{Programs: []wire.Program{{PID: 2, Name: "cat"}}}}
	contains(t, "on a Mac", f.run(t, "", "unmount", "nas").errOut, "and the program gets errors for the files that it has open. A terminal")
	closesFiles = false
	for _, test := range []struct {
		said     string
		programs []wire.Program
		want     string
	}{
		{"Something else is mounted there. Unmount that first", nil, "Something else is mounted there. Unmount that first. If that does not help, use --force (in_use)"},
		{"LibreOffice (4711) uses this folder", []wire.Program{{PID: 4711, Name: "LibreOffice"}}, "LibreOffice (4711) uses this folder. Close it, or use --force: then the folder is unmounted at once, and the program keeps the files that it has open. A terminal counts too, as long as it is in this folder (in_use)"},
		{"These programs use this folder: bash (1), cat (2)", []wire.Program{{PID: 1, Name: "bash"}, {PID: 2, Name: "cat"}}, "bash (1), cat (2). Close them, or use --force: "},
	} {
		f.volumes.noUnmount = &wire.Error{Code: wire.CodeInUse, Message: test.said, Details: &wire.Details{Programs: test.programs}}
		r := f.run(t, "", "unmount", "nas")
		if r.code != exitError || !strings.Contains(r.errOut, test.want) {
			t.Errorf("%v: got %+v", test.programs, r)
		}
	}
}

// The command leaves its folder, and a home folder that was given from there has to stay the same one.
func TestUnmountWhenTheEngineEnds(t *testing.T) {
	f := startFake(t)
	f.volumes.all = []wire.Volume{{ID: "v_1", Connection: "c_1", Name: "nas", Place: "/x", State: wire.VolumeOn}}
	f.volumes.listed = func() {
		f.server.Config.SetKeepAlivesEnabled(false)
		f.server.Listener.Close()
	}
	t.Chdir(filepath.Dir(f.home))
	r := runWith(t, os.Stdin, "--home", filepath.Base(f.home), "unmount", "nas")
	if r.code != exitError {
		t.Errorf("got %+v", r)
	}
	contains(t, "the advice", r.errOut, "no engine is running", "This is about the folder "+f.home+". ", "Start it with: filebridge --home "+f.home+" engine start\n")
}

func TestRemoveFromTheListOfMounts(t *testing.T) {
	f := startFake(t)
	f.volumes.all = []wire.Volume{{ID: "v_1", Connection: "c_1", Name: "my NAS", Place: "/x", State: wire.VolumeOff}}
	if r := f.run(t, "", "mounts", "rm", "my NAS"); r != (result{exitOK, "Removed.\n", ""}) || f.volumes.took() != "remove v_1" {
		t.Errorf("got %+v", r)
	}
	f.volumes.noRemove = wire.Errorf(wire.CodeInUse, "“my NAS” is mounted")
	r := f.run(t, "", "mounts", "rm", "my NAS")
	contains(t, "while it is mounted", r.errOut, "in_use: “my NAS” is mounted. Use: ", " unmount "+quote("my NAS")+"\n")

	// The connection that it shows stays too, and says what is in the way.
	f.noDelete = &wire.Error{Code: wire.CodeInUse, Message: "this connection is shown as a folder", Details: &wire.Details{Volumes: []string{"v_1", "v_gone"}}}
	r = f.run(t, "", "connections", "rm", "c_1")
	if r.code != exitError {
		t.Errorf("got %+v", r)
	}
	contains(t, "a connection that is shown", r.errOut, "Unmount that first:\n", " unmount "+quote("my NAS")+"\n", " unmount v_gone\n")
}

// The engine puts a hyphen in the place of a dot, so the folder .config of a server is called -config. A command with this name has to work
// as it is printed.
func TestNameThatLooksLikeAnOption(t *testing.T) {
	f := startFake(t)
	t.Chdir(t.TempDir()) // the command leaves its folder, and the other tests need theirs
	f.volumes.all = []wire.Volume{
		{ID: "v_1", Connection: "c_1", Path: ".config", Name: "-config", Place: filepath.FromSlash(onScreen("/x/-config")), State: wire.VolumeOff},
		{ID: "v_2", Connection: "c_1", Path: ".a&b", Name: "-a&b", Place: "/x/-a&b", State: wire.VolumeOff},
	}
	f.volumes.noRemove = wire.Errorf(wire.CodeInUse, "it is mounted")
	f.noDelete = &wire.Error{Code: wire.CodeInUse, Message: "this connection is shown as a folder", Details: &wire.Details{Volumes: []string{"v_1", "v_2"}}}
	f.noList = wire.Errorf(wire.CodePathNotFound, "this folder does not exist")
	said := f.run(t, "", "mounts", "rm", "/x/-config").errOut + f.run(t, "", "connections", "rm", "c_1").errOut + f.run(t, "", "mount", "c_1:.config").errOut
	f.volumes.took()
	f.volumes.noRemove = nil

	parts := strings.Split(strings.ReplaceAll(said, " && ", "\n"), "filebridge --home "+f.home+" ")[1:]
	if len(parts) != 5 {
		t.Fatalf("there are %d commands in\n%s", len(parts), said)
	}
	for i, want := range []string{"unmount v_1", "unmount v_1", "unmount v_2", "unmount v_1", "remove v_1"} {
		line, _, _ := strings.Cut(parts[i], "\n")
		args := strings.Fields(strings.NewReplacer("'", "", `"`, "").Replace(line)) // the shell takes the quotes away
		if r := f.run(t, "", args...); r.code != exitOK || f.volumes.took() != want {
			t.Errorf("%s: got %+v", line, r)
		}
	}
	// Whoever takes the name from the list hears what is missing.
	r := f.run(t, "", "unmount", "-config")
	if r.code != exitUsage || f.volumes.took() != "" {
		t.Errorf("got %+v", r)
	}
	contains(t, "without the two hyphens", r.errOut, "in -config. If this is a name, write -- and a space in front of it")
}

// The places and names of folders that are not mounted are nowhere else.
func TestRemovedConnectionTakesItsFoldersAlong(t *testing.T) {
	f := startFake(t)
	f.volumes.all = []wire.Volume{
		{ID: "v_1", Connection: "c_1", Name: "NAS", Place: "/x/NAS", State: wire.VolumeOff},
		{ID: "v_2", Connection: "c_2", Name: "other", Place: "/x/other", State: wire.VolumeOff},
	}
	if r := f.run(t, "", "connections", "rm", "c_1"); r != (result{exitOK, "Removed.\nThe folder “NAS” in /x/NAS is off the list too.\n", ""}) {
		t.Errorf("got %+v", r)
	}
	if r := f.run(t, "", "--json", "connections", "rm", "c_1"); r != (result{exitOK, "", ""}) {
		t.Errorf("as JSON: got %+v", r)
	}
	contains(t, "the help", f.run(t, "", "connections", "rm", "--help").out, "while a folder of this computer shows", "taken off the list too")
}
