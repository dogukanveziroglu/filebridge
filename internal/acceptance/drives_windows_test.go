package acceptance

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator/testvault"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests show a server as a drive of Windows with the whole program, and let usual programs of Windows read there. They follow
// docs/design/volumes.md, section 13. None of them runs beside another one: a drive whose engine stands still lets everybody wait who looks at all drives.

// From a computer without WinFsp to a drive, with an engine that runs all the time. FILEBRIDGE_TEST_WINFSP has the installers of an old
// version and of a new one, with a semicolon between them.
func TestDriveAfterTheInstallation(t *testing.T) {
	installers := strings.Split(os.Getenv("FILEBRIDGE_TEST_WINFSP"), ";")
	if len(installers) != 2 {
		t.Skip("this test installs WinFsp. If you want that, set FILEBRIDGE_TEST_WINFSP")
	}
	e := start(t)
	server := testssh.Start(t, testssh.Config{})
	server.WriteFile("/a.txt", "content")
	id := e.add(server.Options())
	about := func() wire.VolumeSupport {
		t.Helper()
		var is wire.Engine
		if err := e.do(http.MethodGet, "/v1/engine", nil, &is); err != nil {
			t.Fatal(err)
		}
		return is.Volumes
	}
	missing := func(when string, words ...string) {
		t.Helper()
		e.fails(words, "mount", id+":", "S:")
		if has := about(); has.Problem == nil || has.Problem.Code != wire.CodeMountUnavailable || !slices.Equal(has.Problem.Details.Missing, []string{"winfsp"}) || has.Folder != "" {
			t.Errorf("%s: %+v, %+v", when, has, has.Problem)
		} else {
			wantTexts(t, when, has.Problem.Message, words...)
		}
		if all := e.volumes(); len(all) != 0 {
			t.Errorf("%s there are %+v", when, all)
		}
	}
	install := func(installer string) {
		t.Helper()
		if said, code := says(t, "msiexec", "/i", installer, "/qn", "/norestart"); code != 0 {
			t.Fatalf("the installer ends with %d: %s", code, said)
		}
	}
	missing("without WinFsp", "Windows needs WinFsp", "a free driver by Bill Zissimopoulos", "https://winfsp.dev", "an administrator install it once", "without a new start")
	install(installers[0])
	missing("with an old one", "This computer has WinFsp 2.1", "every program could get all rights", "https://winfsp.dev", "without a new start")
	install(installers[1])
	if has := about(); has.Problem != nil || len(has.Drives) == 0 || has.Drives[0] != "Z:" || has.OnlyRead != "" || !has.ClosesFiles {
		t.Errorf("with a new one: %+v, %+v", has, has.Problem)
	}
	wantTexts(t, "the command", e.must("mount", id+":", "S:"), "“server” is the drive S:. Programs can only read there.", `at \\filebridge\server.`)
	if got := readFile(t, `S:\a.txt`); got != "content" {
		t.Errorf("the file has %q", got)
	}
}

// All programs read the same as at the server. What filebridge itself copies from the drive comes from the connection.
func TestDrive(t *testing.T) {
	needDrives(t)
	e := start(t)
	server := testssh.Start(t, testssh.Config{})
	files := map[string]string{"empty.txt": "", "large.bin": strings.Repeat("0123456789abcde\n", 20<<20/16), "docs/ünï ışık.txt": "names", "docs/deep/er/x.txt": "x"}
	for i := range 200 {
		files[fmt.Sprintf("many/%03d.txt", i)] = fmt.Sprintf("the file %d\r\n", i)
	}
	want := filled(server, files)
	id := e.add(server.Options())
	v := e.mounted(id+":", "--name", "NAS")
	if v.Place != "Z:" || v.NetworkPath != `\\filebridge\NAS` || !v.ReadOnly {
		t.Errorf("without a letter it is %+v", v)
	}
	wantTree(t, "the drive", readTree(t, `Z:\`), want)
	wantTree(t, "the path of the network", readTree(t, `\\filebridge\NAS\`), want)

	for name, how := range map[string]func(target string) (string, int){
		"robocopy": func(target string) (string, int) {
			said, code := says(t, "robocopy", `Z:\`, target, "/E", "/R:0", "/W:0", "/NFL", "/NDL", "/NP")
			return said, code &^ 7 // which say what was copied
		},
		"xcopy": func(target string) (string, int) { return says(t, "xcopy", `Z:\*`, target, "/E", "/H", "/I", "/Q") },
		"PowerShell": func(target string) (string, int) {
			return says(t, "powershell", "-NoProfile", "-Command", `$ErrorActionPreference = "Stop"; Copy-Item -Recurse Z:\* "`+target+`"`)
		},
		"Python": func(target string) (string, int) {
			return says(t, "python", "-c", `import shutil, sys; shutil.copytree("Z:/", sys.argv[1], dirs_exist_ok=True)`, target)
		},
		"tar": func(target string) (string, int) { // which cannot take "." at the beginning of any drive
			archive := filepath.Join(t.TempDir(), "all.tar")
			if said, code := says(t, `C:\Windows\System32\tar.exe`, "-cf", archive, "-C", `Z:\`, "docs", "many", "empty.txt", "large.bin"); code != 0 {
				return said, code
			}
			return says(t, `C:\Windows\System32\tar.exe`, "-xf", archive, "-C", target)
		},
	} {
		target := t.TempDir()
		said, code := how(target)
		if code != 0 {
			t.Errorf("%s ends with %d: %s", name, code, said)
		}
		wantTree(t, name, readTree(t, target), want)
	}
	for _, change := range []error{os.WriteFile(`Z:\new.txt`, nil, 0o600), os.Remove(`Z:\empty.txt`), os.Rename(`Z:\docs`, `Z:\papers`), os.Mkdir(`Z:\new`, 0o700)} {
		if !errors.Is(change, windows.ERROR_WRITE_PROTECT) {
			t.Errorf("a change: %v", change)
		}
	}

	target := t.TempDir()
	e.must("cp", `Z:\many`, target)
	many := tree{"many/": ""}
	for name, text := range want {
		if strings.HasPrefix(name, "many/") {
			many[name] = text
		}
	}
	wantTree(t, "a copy with filebridge", readTree(t, target), many)
	var transfers []wire.Transfer
	if err := e.do(http.MethodGet, "/v1/transfers", nil, &transfers); err != nil || len(transfers) != 1 || !slices.Equal(transfers[0].Sources, []wire.Location{{Connection: id, Path: "many"}}) {
		t.Errorf("the transfer: %+v, %v", transfers, err)
	}

	wantTexts(t, "the list", e.must("mounts"), "NAME  FROM", "DRIVE  ALSO AT", `Z:     \\filebridge\NAS  on`)
	for what, words := range map[string][]string{`C:\NAS`: {"is not the letter of a drive", "would delete its copy"}, "C:": {"C: is a disk of this computer"}, "z:": {"Z: is the drive of “NAS” already"}} {
		e.fails(words, "mount", id+":docs", what)
	}

	// A terminal is on the drive, and then only force helps.
	stands := exec.Command("cmd", "/k")
	stands.Dir = `Z:\docs`
	in, err := stands.StdinPipe()
	if err == nil {
		err = stands.Start()
	}
	if err != nil {
		t.Fatal(err)
	}
	e.fails([]string{fmt.Sprintf("cmd.exe (%d)", stands.Process.Pid), "or use --force: then the drive is unmounted at once"}, "unmount", "NAS")
	e.must("unmount", "--force", `\\filebridge\nas`)
	if _, err := os.ReadDir(`Z:\`); err == nil {
		t.Error("after the unmount somebody still finds the drive")
	}
	in.Close()
	stands.Process.Kill()
	stands.Wait()
	e.must("mount", id+":") // with its letter
	if v = e.until(v, wire.VolumeOn); v.Place != "Z:" {
		t.Errorf("it came back as %+v", v)
	}
	c := e.command("unmount", "NAS") // also from a terminal that is on it
	c.Dir = `Z:\docs`
	if said, err := c.CombinedOutput(); err != nil {
		t.Errorf("an unmount from the drive: %v, %s", err, said)
	}
	e.must("mounts", "rm", "NAS")
	if left, _ := os.ReadDir(e.home); len(left) != 0 || len(e.volumes()) != 0 {
		t.Errorf("in the home folder are %v, and the list has %+v", left, e.volumes())
	}
}

// A server that is slow, that says nothing, that is away, or that has lost its disk: no program takes anything for deleted, and no program waits for
// ever.
func TestDriveOfAServerInTrouble(t *testing.T) {
	needDrives(t)
	e := start(t)
	server := testssh.Start(t, testssh.Config{})
	files := map[string]string{"film": strings.Repeat("a film\n", 3<<20/7)}
	for i := range 40 {
		files[fmt.Sprintf("disk/%02d/deep/file", i)] = fmt.Sprintf("content of %d", i)
	}
	want := filled(server, files)
	c, options := newCable(t, server)
	id := e.add(options)
	v := e.mounted(id+":", "S:")
	m := &mirrored{t: t, from: `S:\`, copy: t.TempDir(), want: want}
	if code := m.again("the first run"); code != 1 {
		t.Fatalf("the first run ends with %d", code)
	}
	time.Sleep(6 * time.Second) // every list is old then

	c.slow(300 * time.Millisecond)
	if code := m.again("with a slow server"); code != 0 {
		t.Errorf("with a slow server robocopy ends with %d", code)
	}
	c.slow(0)
	watching, err := os.Open(`S:\film`)
	if err != nil {
		t.Fatal(err)
	}
	defer watching.Close()
	if _, err := io.ReadFull(watching, make([]byte, 7)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(6 * time.Second)

	server.Freeze()
	rest := make(chan error, 1)
	go func() { // a file that ends in the middle without an error would be the worst
		all, err := io.ReadAll(watching)
		if err != nil || len(all) == len(files["film"])-7 {
			rest <- nil
			return
		}
		rest <- fmt.Errorf("%d bytes of %d, and no error", len(all), len(files["film"]))
	}()
	begin := time.Now()
	_, err = os.ReadDir(`S:\disk\07`)
	if took := time.Since(begin); err == nil || took > time.Minute {
		t.Errorf("with a silent server, a list is an error after %v: %v", took, err)
	} else {
		t.Logf("with a silent server, after %v: %v", took, err)
	}
	if code := m.again("with a silent server"); code < 8 {
		t.Errorf("with a silent server robocopy ends with %d", code)
	}
	m.hears("with a silent server")
	if err := <-rest; err != nil {
		t.Errorf("a file that somebody has open: %v", err)
	}
	wantTexts(t, "the list", e.must("mounts"), "waiting: the server does not answer")
	server.Unfreeze()
	e.until(v, wire.VolumeOn)
	back := func(when string) {
		t.Helper()
		for deadline := time.Now().Add(2 * time.Minute); m.again(when) != 0; time.Sleep(time.Second) {
			if time.Now().After(deadline) {
				t.Fatalf("%s: the drive cannot be read", when)
			}
		}
	}
	back("when it answers again")

	time.Sleep(6 * time.Second)
	c.cut(true)
	for i := range 3 {
		if code := m.again(fmt.Sprintf("without the server, time %d", i)); code < 8 {
			t.Errorf("without the server robocopy ends with %d", code)
		}
	}
	m.hears("without the server")
	if said, code := says(t, "cmd", "/c", "type", `S:\film`); code == 0 {
		t.Errorf("without the server, type says %.100s", said)
	}
	c.cut(false)
	e.until(v, wire.VolumeOn)
	back("when it is back")

	// The disk of the server goes while programs are in the folder.
	at := e.mounted(id+":disk", "T:")
	on := &mirrored{t: t, from: `T:\`, copy: t.TempDir(), want: tree{}}
	for name, text := range want {
		if below, isIn := strings.CutPrefix(name, "disk/"); isIn && below != "" {
			on.want[below] = text
		}
	}
	on.again("the first run of the disk")
	move := func(from, to string) {
		t.Helper()
		if err := e.do(http.MethodPost, "/v1/transfers", wire.NewTransfer{Operation: wire.OperationMove, Name: to, Sources: wire.Sources(wire.Location{Connection: id, Path: from}), Target: &wire.Location{Connection: id}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	move("disk", "gone")
	for deadline := time.Now().Add(time.Minute); on.again("the disk has gone") < 8; {
		if time.Now().After(deadline) {
			t.Fatal("robocopy never hears that the disk has gone")
		}
	}
	on.hears("the disk has gone")
	if now := e.until(at, wire.VolumeOn); now.Reason != nil {
		t.Errorf("without its folder it is %+v", now)
	}
	move("gone", "disk")
	for deadline := time.Now().Add(time.Minute); on.again("the disk is back") != 0; time.Sleep(time.Second) {
		if time.Now().After(deadline) {
			t.Fatal("the disk is back, and the drive is not")
		}
	}

	// Somebody gives up on a silent server. Nothing waits for that any more, and neither does the end of the engine, see finish.
	time.Sleep(6 * time.Second)
	server.Freeze()
	waits := make(chan error, 1)
	go func() {
		_, err := os.ReadDir(`T:\11`)
		waits <- err
	}()
	time.Sleep(time.Second)
	begin = time.Now()
	e.must("unmount", "--force", "T:")
	if err := <-waits; err == nil || time.Since(begin) > 10*time.Second {
		t.Errorf("after an unmount with force, a program gets %v after %v", err, time.Since(begin))
	}
	go func() {
		_, err := os.ReadDir(`S:\disk\11`)
		waits <- err
	}()
	time.Sleep(time.Second)
	begin = time.Now()
	e.must("engine", "stop")
	if err := <-waits; err == nil || time.Since(begin) > 20*time.Second {
		t.Errorf("after the end of the engine, a program gets %v after %v", err, time.Since(begin))
	}
}

// Whenever the engine is killed, programs end at once with an error, nothing is deleted in a mirror, and the next engine brings the drive back.
func TestDriveOfAKilledEngine(t *testing.T) {
	needDrives(t)
	e := start(t)
	server := testssh.Start(t, testssh.Config{})
	files := map[string]string{}
	for i := range 120 {
		files[fmt.Sprintf("%03d/deep/file", i)] = fmt.Sprintf("content of %d", i)
	}
	want := filled(server, files)
	c, options := newCable(t, server)
	v := e.mounted(e.add(options)+":", "S:")
	m := &mirrored{t: t, from: `S:\`, copy: t.TempDir(), want: want}
	m.again("the first run")
	const rounds = 15
	for round := range rounds {
		c.slow([]time.Duration{0, time.Millisecond, 5 * time.Millisecond}[round%3])
		// The page Files looks at the drive and at all drives, and somebody searches there. The engine must never wait for itself.
		var pages sync.WaitGroup
		ctx, stop := context.WithCancel(t.Context())
		client := e.Client
		for _, path := range []string{"", "S:/", "S:/001"} {
			pages.Go(func() {
				for ctx.Err() == nil {
					client.Raw(ctx, http.MethodGet, "/v1/connections/local/files?path="+strings.TrimSuffix(path, "/"), nil)
				}
			})
		}
		ended := make(chan int)
		go func() { ended <- m.again(fmt.Sprintf("round %d", round)) }()
		time.Sleep(time.Duration(rand.IntN(400)) * time.Millisecond)
		begin := time.Now()
		e.kill()
		if code := <-ended; time.Since(begin) > 30*time.Second {
			t.Errorf("round %d: robocopy ends with %d after %v", round, code, time.Since(begin))
		}
		stop()
		pages.Wait()
		if code := m.again(fmt.Sprintf("after the kill of round %d", round)); code < 8 {
			t.Errorf("round %d: without an engine robocopy ends with %d", round, code)
		}
		m.hears("without an engine")
		if _, err := os.ReadDir(`S:\`); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("round %d: the drive is still there: %v", round, err)
		}
		e.launch()
		if now := e.until(v, wire.VolumeOn); now.Place != "S:" || now.NetworkPath != `\\filebridge\server` {
			t.Errorf("round %d: it came back as %+v", round, now)
		}
		wantTexts(t, "the list", e.must("mounts"), "S:", "on")
	}
	c.slow(0)
	if code := m.again("at the end"); code != 0 {
		t.Errorf("at the end robocopy ends with %d", code)
	}
	t.Logf("%d of %d runs have ended with an error", m.failed, 2*rounds+2)
	wantTree(t, "the copy", readTree(t, m.copy), want)
}

// The engine is killed at many points of a mount. The next one has the drive, or a volume that is off without a reason, and the letter is free.
func TestDriveOfAnEngineKilledWhileItMounts(t *testing.T) {
	needDrives(t)
	e := start(t)
	server := testssh.Start(t, testssh.Config{})
	server.WriteFile("/a", "content")
	v := e.mounted(e.add(server.Options())+":", "S:")
	unmount := func() {
		t.Helper()
		if err := e.do(http.MethodPost, "/v1/volumes/"+v.ID+"/unmount", wire.Unmount{Force: true}, nil); err != nil {
			t.Fatal(err)
		}
		time.Sleep(600 * time.Millisecond) // the next mount waits for half a second, and the points shall not be in that
	}
	const points = 12
	back := 0
	for n := range points {
		if v.State != wire.VolumeOff {
			unmount()
		}
		client, answered := e.Client, make(chan struct{})
		go func() {
			client.Raw(t.Context(), http.MethodPost, "/v1/volumes/"+v.ID+"/mount", nil)
			close(answered)
		}()
		time.Sleep(time.Duration(n) * 2 * time.Millisecond)
		e.kill()
		<-answered
		e.launch()
		for {
			if err := e.do(http.MethodGet, "/v1/volumes/"+v.ID, nil, &v); err != nil {
				t.Fatal(err)
			}
			if v.State == wire.VolumeOn || v.State == wire.VolumeOff {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if v.State == wire.VolumeOn {
			back++
			if got := readFile(t, `S:\a`); got != "content" {
				t.Errorf("point %d: %q", n, got)
			}
			continue
		}
		if _, err := os.ReadDir(`S:\`); v.Reason != nil || !errors.Is(err, os.ErrNotExist) {
			t.Errorf("point %d: %+v, and the drive is %v", n, v.Reason, err)
		}
	}
	t.Logf("the volume has come back %d times of %d", back, points)
}

// The same files through an encrypted folder, an alias and a folder with several parts, each as a drive of its own, all at the same time.
func TestDrivesOfOtherConnections(t *testing.T) {
	needDrives(t)
	e := start(t)
	server := testssh.Start(t, testssh.Config{})
	for _, folder := range []string{"/hidden", "/readable", "/plain"} {
		server.Mkdir(folder)
	}
	id := e.add(server.Options())
	source, want := t.TempDir(), tree{"docs/": "", "docs/a b.txt": "in a folder", "Ünï.txt": "not ASCII", "large": strings.Repeat("0123456789", 1<<20/10)}
	if err := os.Mkdir(filepath.Join(source, "docs"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, text := range want {
		if !strings.HasSuffix(name, "/") {
			if err := os.WriteFile(filepath.Join(source, filepath.FromSlash(name)), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	on := func(label, typ string, options map[string]string, folders ...wire.Reference) string {
		return e.create(wire.NewConnection{Label: label, Type: typ, MakePassword: typ == "crypt", Options: options, BuildsOn: folders})
	}
	hidden := on("hidden", "crypt", nil, wire.Reference{Connection: id, Path: "hidden"})
	readable := on("readable", "crypt", map[string]string{"filename_encryption": "off"}, wire.Reference{Connection: id, Path: "readable"})
	alias := on("alias", "alias", nil, wire.Reference{Connection: hidden})
	parts := on("parts", "combine", nil, wire.Reference{Connection: readable, Name: "Read"}, wire.Reference{Connection: id, Path: "plain", Name: "Plain"})
	for _, name := range []string{"docs", "Ünï.txt", "large"} {
		for _, to := range []string{hidden + ":", readable + ":", id + ":plain"} {
			e.must("cp", filepath.Join(source, name), to)
		}
	}
	shown := map[string]string{"H:": hidden, "R:": readable, "L:": alias, "P:": parts}
	for drive, connection := range shown {
		e.mounted(connection+":", drive)
	}
	e.mounted(id+":plain", "Q:", "--name", "HIDDEN 2")
	var together sync.WaitGroup
	for _, drive := range []string{"H:", "R:", "L:", "Q:", `P:\Read`, `P:\Plain`} {
		together.Go(func() { wantTree(t, drive, readTree(t, drive+`\`), want) })
	}
	together.Wait()
	target := t.TempDir()
	e.must("cp", `H:\docs`, `P:\Read\large`, target)
	wantTree(t, "a copy with filebridge", readTree(t, target), tree{"docs/": "", "docs/a b.txt": "in a folder", "large": want["large"]})
	for i, all := 0, e.volumes(); i < len(all); i++ {
		e.must("unmount", all[i].Name)
	}
	for _, drive := range []string{"H:", "R:", "L:", "Q:", "P:"} {
		if _, err := os.ReadDir(drive + `\`); err == nil {
			t.Errorf("%s is still there", drive)
		}
	}
}

// A wrong password is sent once, however many programs ask, and the right one brings the drive back.
func TestDriveWithAWrongPassword(t *testing.T) {
	needDrives(t)
	e := start(t)
	server := testssh.Start(t, testssh.Config{})
	want := filled(server, map[string]string{"a.txt": "content", "docs/b.txt": "b"})
	id := e.add(server.Options())
	v := e.mounted(id+":", "S:")
	m := &mirrored{t: t, from: `S:\`, copy: t.TempDir(), want: want}
	m.again("the first run")
	e.typed("not-the-password-4711\n", "connections", "change", id, "--secret", "pass")
	time.Sleep(1500 * time.Millisecond) // the names of a folder count for a second, as on Linux
	var programs sync.WaitGroup
	for range 30 {
		programs.Go(func() {
			if _, err := os.ReadDir(`S:\docs`); !errors.Is(err, os.ErrPermission) {
				t.Errorf("a program gets %v", err)
			}
		})
	}
	programs.Wait()
	if code := m.again("with a wrong password"); code < 8 {
		t.Errorf("with a wrong password robocopy ends with %d", code)
	}
	now := e.until(v, wire.VolumeWaiting)
	if n := server.WrongPasswords(); now.Reason == nil || now.Reason.Code != wire.CodeRemoteAuthFailed || n != 1 {
		t.Errorf("it waits for %+v, and the password was sent %d times", now.Reason, n)
	}
	wantTexts(t, "the list", e.must("mounts"), "waiting: the server refused the sign-in", "To enter a new password")
	if said, code := e.typed(testssh.Password+"\n", "connections", "change", id, "--secret", "pass"); code != 0 {
		t.Fatalf("the right password: code %d, %s", code, said)
	}
	e.until(v, wire.VolumeOn)
	if got := readFile(t, `S:\a.txt`); got != "content" || server.WrongPasswords() != 1 {
		t.Errorf("after the right one: %q", got)
	}
}

// A vault of Cryptomator as a drive: programs read what is in it, nothing that they or Windows itself try gets into it, and once it is locked, nobody
// reads there before somebody has typed its passphrase again.
func TestDriveOfAVault(t *testing.T) {
	needDrives(t)
	const passphrase = "a passphrase of a vault"
	v, err := testvault.New(passphrase)
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"a.txt": "content", "docs/Günlük.txt": "Dear diary", "docs/large.bin": strings.Repeat("0123456789", 20_000)} {
		if err := v.Put(name, content); err != nil {
			t.Fatal(err)
		}
	}
	e := start(t)
	folder := filepath.Join(t.TempDir(), "vault")
	if err := v.WriteDisk(folder); err != nil {
		t.Fatal(err)
	}
	before := readTree(t, folder)
	server := testssh.Start(t, testssh.Config{Dir: filepath.Dir(folder)})
	id := e.create(wire.NewConnection{Type: "cryptomator", Label: "Letters", Options: map[string]string{"password": passphrase}, BuildsOn: []wire.Reference{{Connection: e.add(server.Options()), Path: "vault"}}})
	shown := e.mounted(id+":", "S:")
	if got := readFile(t, `S:\docs\Günlük.txt`); got != "Dear diary" {
		t.Errorf("a file is %q", got)
	}
	if got := readFile(t, `S:\docs\large.bin`); got != strings.Repeat("0123456789", 20_000) {
		t.Errorf("a large file has %d bytes", len(got))
	}
	for what, err := range map[string]error{
		"a new file":   os.WriteFile(`S:\new.txt`, []byte("x"), 0o600),
		"a new text":   os.WriteFile(`S:\a.txt`, []byte("x"), 0o600),
		"Thumbs.db":    os.WriteFile(`S:\docs\Thumbs.db`, []byte("x"), 0o600),
		"a new folder": os.Mkdir(`S:\new`, 0o700),
		"another name": os.Rename(`S:\a.txt`, `S:\b.txt`),
		"a deletion":   os.Remove(`S:\a.txt`),
		"another time": os.Chtimes(`S:\a.txt`, time.Unix(0, 0), time.Unix(0, 0)),
	} {
		if err == nil {
			t.Errorf("%s works in a vault", what)
		}
	}
	e.must("lock", "Letters")
	e.until(shown, wire.VolumeOff)
	if _, err := e.list(id, ""); err == nil {
		t.Error("the locked vault has a list")
	}
	if said, code := e.typed(passphrase+"\n", "unlock", "Letters"); code != 0 {
		t.Fatalf("unlock: code %d, %s", code, said)
	}
	e.until(shown, wire.VolumeOn)
	if got := readFile(t, `S:\a.txt`); got != "content" {
		t.Errorf("after the unlock a file is %q", got)
	}
	wantTree(t, "the vault at the server", readTree(t, folder), before)
}

// 50,000 names in one folder.
func TestDriveWithManyNames(t *testing.T) {
	needDrives(t)
	const many = 50_000
	e := start(t)
	server := testssh.Start(t, testssh.Config{})
	server.Mkdir("/many")
	for i := range many {
		server.WriteFile(fmt.Sprintf("/many/%05d.txt", i), "")
	}
	e.mounted(e.add(server.Options())+":", "S:")
	for _, when := range []string{"the first time", "the second time"} {
		begin := time.Now()
		all, err := os.ReadDir(`S:\many`)
		if err != nil || len(all) != many || all[many-1].Name() != "49999.txt" {
			t.Errorf("%s: %d names, %v", when, len(all), err)
		}
		t.Logf("%s after %v", when, time.Since(begin).Round(time.Millisecond))
	}
	if said, code := says(t, "cmd", "/c", "dir", "/b", `S:\many`); code != 0 || strings.Count(said, ".txt") != many {
		t.Errorf("dir ends with %d and has %d names", code, strings.Count(said, ".txt"))
	}
	target := t.TempDir()
	if said, code := says(t, "robocopy", `S:\many`, target, "/MIR", "/R:0", "/W:0", "/NP", "/NFL", "/NDL", "/MT:16", "/L"); code != 1 || !strings.Contains(said, fmt.Sprint(many)) {
		t.Errorf("robocopy ends with %d: %s", code, said)
	}
}

// Names that Windows cannot have are shown in a form that it can have, and each leads to its own file, for programs and for filebridge itself.
func TestDriveWithOddNames(t *testing.T) {
	needDrives(t)
	e := start(t)
	server := testssh.Start(t, testssh.Config{})
	long := strings.Repeat("x", 300)
	shown := map[string]string{ // by the name at the server, which is in this process and takes a backslash for a slash on Windows
		"a:b": "a：b", "C:": "C：", "what?*": "what？＊", "dot.": "dot．", "space ": "space␠", "line\nbreak": "line␊break", "a：b": "a‛：b",
		"aux": "aux", "con.txt": "con.txt", "NUL": "NUL", "README": "README", "ReadMe": "ReadMe (2)", "readme": "readme (3)", "a\xffb": "a‛FFb",
		"ışık": "ışık", "IŞIK": "IŞIK", long: strings.Repeat("x", 251) + " (2)", "dir:1/in.txt": "dir：1/in.txt",
	}
	server.Mkdir("/dir:1")
	want := tree{"dir：1/": ""}
	for name, looks := range shown { // of two names that differ only in case, the one whose bytes come first keeps its own
		server.WriteFile("/"+name, "this is "+name)
		want[looks] = "this is " + name
	}
	id := e.add(server.Options())
	e.mounted(id+":", "S:")
	all := func(folder string) tree { return readTree(t, `\\?\`+folder) } // or old rules of Windows count for names such as aux
	wantTree(t, "the drive", all(`S:\`), want)
	target := t.TempDir()
	if said, code := says(t, "robocopy", `S:\`, target, "/MIR", "/R:0", "/W:0", "/NP"); code != 1 {
		t.Errorf("robocopy ends with %d: %s", code, said)
	}
	wantTree(t, "the copy of robocopy", all(target), want)

	var names []string
	for name := range want {
		if !strings.Contains(name, "/") {
			names = append(names, name)
		}
	}
	names = append(names, "dir：1/")
	slices.Sort(names)
	got := e.names("S:")
	for i, name := range got { // the engine writes a name of a server in its own way, and only the drive in that of Windows
		got[i] = strings.NewReplacer("a:b", "a：b", "C:", "C：", "?*", "？＊", "dot.", "dot．", "space ", "space␠", "dir:1", "dir：1").Replace(name)
		if name == "a：b" {
			got[i] = "a‛：b"
		}
		if name == long {
			got[i] = strings.Repeat("x", 251) + " (2)"
		}
		if strings.Contains(name, "\xff") || strings.Contains(name, "\ufffd") {
			got[i] = "a‛FFb"
		}
	}
	if slices.Sort(got); !slices.Equal(got, names) {
		t.Errorf("the list of the engine:\n%q\nwant\n%q", got, names)
	}
	for _, name := range []string{"a：b", "a‛：b", "dot．", "space␠", "README", "readme (3)", "readme (2)", "dir：1"} { // the last but one in another case. No disk of Windows takes a copy of aux.
		to := t.TempDir()
		e.must("cp", `S:\`+name, to)
		copied := all(to)
		text := want[name]
		if name == "readme (2)" {
			text = want["ReadMe (2)"]
		}
		isRight := len(copied) == 1
		for _, is := range copied {
			isRight = isRight && is == text
		}
		if name == "dir：1" {
			isRight = copied["dir：1/in.txt"] == "this is dir:1/in.txt"
		}
		if !isRight {
			t.Errorf("filebridge copies %s as %q", name, copied)
		}
	}
}

// Every way to the drive that people can make leads to the server and not back into the engine. Nothing can be changed or deleted by any of
// them, and no connection can be built there. finish finds the line that the front writes if the engine asks its own drive all the same.
func TestDriveIsNeverAskedByItsEngine(t *testing.T) {
	needDrives(t)
	e := start(t)
	server := testssh.Start(t, testssh.Config{})
	filled(server, map[string]string{"docs/a.txt": "content", "docs/deep/b.txt": "b", "top.txt": "top"})
	id := e.add(server.Options())
	e.mounted(id+":", "S:", "--name", "NAS")
	here := t.TempDir()
	long := filepath.Join(here, "a folder with a long name")
	if err := os.Mkdir(long, 0o700); err != nil {
		t.Fatal(err)
	}
	link := func(name, target string) (string, bool) {
		at := filepath.Join(long, name)
		if err := os.Symlink(target, at); err != nil {
			t.Errorf("a link to %s: %v", target, err)
			return "", false
		}
		return at, true
	}
	ways := map[string]string{"the drive": `S:\docs`, "in another case": `s:\DOCS`} // each leads to docs
	for name, target := range map[string]string{"to the drive": `S:\docs`, "to the network": `\\filebridge\NAS\docs`, "to all of it": `S:\`} {
		if at, ok := link(name, target); ok {
			if name == "to all of it" {
				at = filepath.Join(at, "docs")
			}
			ways["a link "+name] = at
		}
	}
	junction := filepath.Join(long, "junction")
	if said, code := says(t, "cmd", "/c", "mklink", "/J", junction, `S:\docs`); code == 0 {
		ways["a junction"] = junction
	} else {
		t.Logf("a junction to the drive cannot be made: %s", said)
	}
	short := make([]uint16, 500)
	if n, err := windows.GetShortPathName(windows.StringToUTF16Ptr(long), &short[0], uint32(len(short))); err == nil && n > 0 {
		if at := windows.UTF16ToString(short[:n]); !strings.EqualFold(at, long) {
			ways["a short name before a link"] = filepath.Join(at, "to the drive")
		}
	}
	if said, code := says(t, "subst", "T:", `S:\docs`); code == 0 {
		defer says(t, "subst", "T:", "/D")
		ways["subst"] = `T:\`
	} else {
		t.Errorf("subst: %s", said)
	}
	if said, code := says(t, "subst", "U:", `\\filebridge\NAS\docs`); code == 0 {
		defer says(t, "subst", "U:", "/D")
		ways["subst of the network"] = `U:\`
	} else {
		t.Logf("subst cannot take a path of the network: %s", said)
	}
	if said, code := says(t, "net", "use", "V:", `\\filebridge\NAS`, "/persistent:no"); code == 0 {
		defer says(t, "net", "use", "V:", "/delete", "/y")
		ways["net use"] = `V:\docs`
	} else {
		t.Logf("net use: %s", said)
	}
	mine := filepath.Join(here, "mine.txt")
	if err := os.WriteFile(mine, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	for what, at := range ways {
		t.Log(what, at)
		if got := readFile(t, filepath.Join(at, "a.txt")); got != "content" {
			t.Errorf("%s: a program reads %q", what, got)
		}
		path := strings.TrimSuffix(filepath.ToSlash(at), "/")
		if got := e.names(path); !slices.Equal(got, []string{"a.txt", "deep/"}) {
			t.Errorf("%s: the engine lists %q", what, got)
		}
		target := t.TempDir()
		e.must("cp", filepath.Join(at, "a.txt"), target)
		if got := readFile(t, filepath.Join(target, "a.txt")); got != "content" {
			t.Errorf("%s: the copy has %q", what, got)
		}
		says := []string{"shows “NAS”"}
		e.fails(says, "cp", mine, at)
		e.fails(says, "rm", filepath.Join(at, "a.txt"))
		e.fails(says, "mv", filepath.Join(at, "a.txt"), here)
		e.fails(says, "mkdir", filepath.Join(at, "new"))
		err := e.do(http.MethodPost, "/v1/connections", wire.NewConnection{Label: what, Type: "crypt", MakePassword: true, BuildsOn: []wire.Reference{{Connection: wire.LocalID, Path: path}}}, nil)
		if err == nil || !strings.Contains(err.Error(), "NAS") {
			t.Errorf("%s: an encrypted folder there: %v", what, err)
		}
		if _, err := e.list(e.create(wire.NewConnection{Label: what, Type: "local", Root: path}), ""); err == nil || !strings.Contains(err.Error(), "NAS") {
			t.Errorf("%s: a connection to it opens: %v", what, err)
		}
	}
	// The disk of this computer as a shared folder of itself. Windows follows no link from there by itself, and the engine does not get to the drive either.
	if said, code := says(t, "net", "use", "W:", `\\localhost\`+here[:1]+"$", "/persistent:no"); code == 0 {
		defer says(t, "net", "use", "W:", "/delete", "/y")
		at := "W:" + filepath.Join(long, "to the drive")[2:]
		_, err := os.ReadFile(filepath.Join(at, "a.txt"))
		t.Logf("a link on the shared disk of this computer: %v", err)
		l, err := e.list(wire.LocalID, filepath.ToSlash(at))
		t.Logf("and for the engine: %d names, %v", len(l.Entries), err)
		if err == nil && len(l.Entries) != 2 {
			t.Errorf("the engine lists %+v", l)
		}
		if said, code := e.run("rm", filepath.Join(at, "a.txt")); code == 0 {
			t.Errorf("a deletion through the shared disk: %s", said)
		}
	} else {
		t.Logf("the disk of this computer is not shared: %s", said)
	}
	var drives wire.Listing
	if err := e.do(http.MethodGet, "/v1/connections/local/files?path=", nil, &drives); err != nil {
		t.Fatal(err)
	}
	for _, drive := range drives.Entries {
		if isOurs := slices.Contains([]string{"S:", "T:", "U:", "V:"}, drive.Name); isOurs != (drive.Volume == "NAS") {
			t.Errorf("in the list of the drives, %s shows %q", drive.Name, drive.Volume)
		}
	}
	wantTexts(t, "the list of the drives", e.must("ls", "local:"), "S:/  shows “NAS”")
	// A deletion of the folder with the links takes the links, and nothing behind them.
	e.must("rm", long)
	if text, isThere := server.ReadFile("/docs/a.txt"); text != "content" || !isThere {
		t.Error("the file at the server has gone")
	}
	if said, _ := e.run("find", "local:"+filepath.ToSlash(here), "a.txt"); strings.Contains(said, "NAS") {
		t.Logf("a search says %s", said)
	}
}

// Windows keeps letters for things that are not there now: a shared folder that it connects at each sign-in, and a disk that it has seen.
func TestDriveLettersThatWindowsKeeps(t *testing.T) {
	needDrives(t)
	e := start(t)
	server := testssh.Start(t, testssh.Config{})
	server.WriteFile("/a.txt", "content")
	id := e.add(server.Options())
	shared, _, err := registry.CreateKey(registry.CURRENT_USER, `Network\Z`, registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	defer registry.DeleteKey(registry.CURRENT_USER, `Network\Z`)
	seen, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\MountedDevices`, registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	defer seen.Close()
	const disk = `\DosDevices\Y:`
	defer seen.DeleteValue(disk)
	if err := errors.Join(shared.SetStringValue("RemotePath", `\\nas\photos`), shared.Close(), seen.SetBinaryValue(disk, []byte{1, 2, 3, 4, 0, 0, 16, 0, 0, 0, 0, 0})); err != nil {
		t.Fatal(err)
	}
	if v := e.mounted(id+":", "--name", "first"); v.Place != "X:" || len(v.Warnings) != 0 {
		t.Errorf("without a letter it is %+v", v)
	}
	e.fails([]string{`Windows keeps Z: for the shared folder \\nas\photos, which is not there now`}, "mount", id+":", "Z:", "--name", "second")
	said := e.must("mount", id+":", "Y:", "--name", "third")
	wantTexts(t, "the command", said, "“third” is the drive Y:", "Windows keeps Y: for a disk or a stick that is not connected now")
	if got := readFile(t, `Y:\a.txt`); got != "content" {
		t.Errorf("the file has %q", got)
	}
	var is wire.Engine
	if err := e.do(http.MethodGet, "/v1/engine", nil, &is); err != nil || !slices.Contains(is.Volumes.Drives, "W:") || slices.Contains(is.Volumes.Drives, "X:") || slices.Contains(is.Volumes.Drives, "Y:") || slices.Contains(is.Volumes.Drives, "Z:") {
		t.Errorf("free are %v, %v", is.Volumes.Drives, err)
	}
}

// A drive keeps its letter. If something else has it at the next start, the volume stays off and says so, and nobody finds the server at another
// letter.
func TestDriveKeepsItsLetter(t *testing.T) {
	needDrives(t)
	e := start(t)
	server := testssh.Start(t, testssh.Config{})
	want := filled(server, map[string]string{"docs/a.txt": "content"})
	id := e.add(server.Options())
	always := e.mounted(id+":", "S:", "--name", "always", "--at-start")
	once := e.mounted(id+":docs", "R:")

	// Ctrl+C in the window of the engine.
	e.presses()
	if code := e.ends(); code != 0 {
		t.Errorf("after Ctrl+Break the engine ends with %d", code)
	}
	for _, drive := range []string{`S:\`, `R:\`, `\\filebridge\always\`} {
		if _, err := os.ReadDir(drive); err == nil {
			t.Errorf("%s is there without an engine", drive)
		}
	}
	e.launch()
	e.until(always, wire.VolumeOn)
	if now := e.until(once, wire.VolumeOff); now.Reason != nil {
		t.Errorf("the other one is %+v", now)
	}

	// Another program takes the letter while nobody looks.
	e.must("engine", "stop")
	e.ends()
	if said, code := says(t, "subst", "S:", e.home); code != 0 {
		t.Fatal(said)
	}
	e.launch()
	now := e.until(always, wire.VolumeOff)
	for deadline := time.Now().Add(time.Minute); now.Reason == nil && time.Now().Before(deadline); now = e.until(always, wire.VolumeOff) {
		time.Sleep(10 * time.Millisecond)
	}
	if now.Reason == nil || !strings.Contains(now.Reason.Message, "S: is another name for "+e.home) {
		t.Errorf("with something else at its letter: %+v", now.Reason)
	}
	wantTexts(t, "the state of the engine", e.must("status"), "“always” did not come back as the drive S:")
	if left, err := os.ReadDir(`S:\`); err != nil || len(left) != 0 {
		t.Errorf("the other drive has %v, %v", left, err)
	}
	e.fails([]string{"S: is another name for"}, "mount", id+":", "--name", "always")
	if said, code := says(t, "subst", "S:", "/D"); code != 0 {
		t.Fatal(said)
	}
	e.must("mount", id+":", "--name", "always")
	wantTree(t, "when the letter is free again", readTree(t, `S:\`), want)

	// Another program takes the letter away from the engine, or puts something else on top of it. The drive is there and works, or the list says
	// that it is gone.
	letter := windows.StringToUTF16Ptr("S:")
	is := make([]uint16, 1000)
	target := func() string {
		t.Helper()
		n, err := windows.QueryDosDevice(letter, &is[0], uint32(len(is)))
		if err != nil {
			t.Logf("behind S: there is nothing: %v", err)
			return ""
		}
		return windows.UTF16ToString(is[:n])
	}
	const raw, remove, exact = 1, 2, 4
	ours := target()
	for _, how := range []struct {
		what  string
		flags uint32
		to    *uint16
	}{
		{"taken away", raw | remove | exact, windows.StringToUTF16Ptr(ours)},
		{"covered", raw, windows.StringToUTF16Ptr(`\??\` + e.home)},
	} {
		if err := windows.DefineDosDevice(how.flags, letter, how.to); err != nil {
			t.Logf("the letter cannot be %s: %v", how.what, err)
		}
		time.Sleep(6 * time.Second)
		now, by := target(), wire.Volume{}
		if err := e.do(http.MethodGet, "/v1/volumes/"+always.ID, nil, &by); err != nil {
			t.Fatal(err)
		}
		t.Logf("once the letter was %s, it leads to %q, and the volume is %s, %+v", how.what, now, by.State, by.Reason)
		if now == ours {
			wantTree(t, "the drive whose letter was "+how.what, readTree(t, `S:\`), want)
			continue
		}
		if by.State != wire.VolumeOff || by.Reason == nil || by.Reason.Message != "Another program has unmounted this drive." {
			t.Errorf("the letter was %s, and nobody says so: %+v", how.what, by)
		}
		if how.what == "covered" {
			if err := windows.DefineDosDevice(raw|remove|exact, letter, how.to); err != nil {
				t.Error(err)
			}
		}
		e.must("mount", id+":", "--name", "always")
	}
	wantTree(t, "after all that", readTree(t, `S:\`), want)

	// A second engine of the same user, with other folders.
	other := start(t)
	second := other.add(server.Options())
	other.fails([]string{"S: is a drive that another engine of filebridge shows"}, "mount", second+":", "S:")
	v := other.mounted(second+":", "--name", "always")
	if v.Place != "Z:" || v.NetworkPath == `\\filebridge\always` || !strings.HasPrefix(v.NetworkPath, `\\filebridge\always `) {
		t.Errorf("the one of the second engine is %+v", v)
	}
	wantTree(t, "the drive of the second engine", readTree(t, v.NetworkPath+`\`), want)
	if said, code := other.run("cp", `S:\docs`, t.TempDir()); code != 0 { // for this engine it is a drive as any other
		t.Errorf("a copy from the drive of another engine: %d, %s", code, said)
	}
	other.kill()
	wantTree(t, "after the end of the second engine", readTree(t, `S:\`), want)
}
