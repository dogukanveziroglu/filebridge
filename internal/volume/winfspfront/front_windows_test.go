package winfspfront

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// actsAsEngine lets the tests start their own program as an engine that can be killed.
func actsAsEngine() bool {
	drive := os.Getenv("FRONT_TEST_DRIVE")
	if drive != "" {
		actAsEngine(drive)
	}
	return drive != ""
}

// actAsEngine shows a few files until its input ends, and says "mounted" when they are there. Then the line "ask" makes it ask its own drive.
func actAsEngine(drive string) {
	s := someFiles()
	if says := os.Getenv("FRONT_TEST_SAYS"); says != "" { // of another user, who has nothing in common with the test but this file
		text := ""
		m, err := newFront(slog.New(slog.DiscardHandler)).Mount(newServer("theirs.txt").view(), volume.Mount{Volume: "v_theirs", Name: "NAS", Place: drive})
		if err != nil {
			text = err.Error()
		} else {
			is := make([]uint16, windows.MAX_PATH)
			n := uint32(len(is))
			_ = windows.GetUserNameEx(windows.NameSamCompatible, &is[0], &n)
			text = fmt.Sprintf("%s\n%s", windows.UTF16ToString(is), m.Places()[1])
		}
		_ = os.WriteFile(says+".part", []byte(text), 0o666)
		_ = os.Rename(says+".part", says)
		time.Sleep(time.Minute)
		return
	}
	mounted, err := newFront(slog.New(slog.DiscardHandler)).Mount(s.view(), volume.Mount{Volume: "v_" + drive, Name: "engine " + drive[:1], Place: drive})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("mounted")
	for in := bufio.NewScanner(os.Stdin); in.Scan(); {
		_, err := os.ReadDir(drive + `\`)
		fmt.Println(err)
	}
	mounted.Unmount(true)
}

func someFiles() *server {
	return newServer("a.txt", "b.txt", "docs/one.txt", "docs/two.txt", "docs/deep/three.txt", "new/four.txt", "new/deep/five.txt", "last/six.txt")
}

func needWinFsp(t *testing.T) *front {
	t.Helper()
	f := newFront(slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelDebug})))
	f.self = 0 // here one process shows the drive and uses it
	if err := f.Problem(); err != nil {
		if os.Getenv("FRONT_TEST_NEEDS_WINFSP") != "" {
			t.Fatal(err)
		}
		t.Skip(err)
	}
	return f
}

// freeDrive returns the letter of a drive that nobody has.
func freeDrive(t *testing.T) string {
	t.Helper()
	for letter := 'M'; letter <= 'Z'; letter++ {
		if targetOf(string(letter)+":") == "" {
			return string(letter) + ":"
		}
	}
	t.Fatal("there is no free drive")
	return ""
}

// mount shows a server and returns the drive with a backslash.
func mount(t *testing.T, s *server) (*mounted, string) {
	t.Helper()
	f, drive := needWinFsp(t), freeDrive(t)
	began := time.Now()
	m, err := f.Mount(s.view(), volume.Mount{Volume: "v_" + t.Name(), Name: "NAS", Place: drive})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Unmount(true) })
	is := m.(*mounted)
	t.Logf("mounted after %s at %q, which is %s", time.Since(began), is.Places(), is.target)
	return is, drive + `\`
}

// run returns what a program has written and how it has ended.
func run(t *testing.T, name string, args ...string) (string, int) {
	t.Helper()
	began := time.Now()
	c := exec.CommandContext(t.Context(), name, args...)
	c.WaitDelay = 5 * time.Second
	out, err := c.CombinedOutput()
	if c.ProcessState == nil {
		t.Fatal(err)
	}
	text := strings.Join(strings.Fields(string(out)), " ")
	t.Logf("%s %q: %d after %s: %.600s", name, args, c.ProcessState.ExitCode(), time.Since(began).Round(time.Millisecond), text)
	return text, c.ProcessState.ExitCode()
}

func TestReadThroughADrive(t *testing.T) {
	s := someFiles()
	s.put("docs/README", "one")
	s.put("docs/readme", "two")
	m, at := mount(t, s)
	var found []string
	err := filepath.WalkDir(at, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			text, err := os.ReadFile(path)
			found = append(found, strings.TrimPrefix(path, at)+"="+strings.TrimSpace(string(text)))
			return err
		}
		return err
	})
	want := []string{"a.txt=text of a.txt", "b.txt=text of b.txt", `docs\deep\three.txt=text of docs/deep/three.txt`, `docs\one.txt=text of docs/one.txt`,
		"docs\\README=one", "docs\\readme (2)=two", `docs\two.txt=text of docs/two.txt`, `last\six.txt=text of last/six.txt`,
		`new\deep\five.txt=text of new/deep/five.txt`, `new\four.txt=text of new/four.txt`}
	slices.Sort(found)
	if slices.Sort(want); err != nil || !slices.Equal(found, want) {
		t.Errorf("%v, got %q", err, found)
	}
	if text, err := os.ReadFile(at + `DOCS\Readme`); string(text) != "one" {
		t.Errorf("in another case: %q, %v", text, err)
	}
	if name, err := filepath.EvalSymlinks(at + `DOCS\ONE.TXT`); err != nil || !strings.HasSuffix(name, `docs\one.txt`) {
		t.Errorf("the name of a file is %q, %v", name, err)
	}
	if name := finalPath(t, at+`DOCS\ONE.TXT`); !strings.HasSuffix(name, `\filebridge\NAS\docs\one.txt`) {
		t.Errorf("the path of an open file is %q", name)
	}
	info, err := os.Stat(at + "a.txt")
	if err != nil || info.Size() != 15 || !info.ModTime().Equal(mtime) {
		t.Errorf("the file is %v, %v", info, err)
	}
	if text, err := os.ReadFile(m.share + `\docs\one.txt`); err != nil || string(text) != "text of docs/one.txt\r\n" {
		t.Errorf("without the drive: %q, %v", text, err)
	}
	for _, c := range [][]string{{"dir", at}, {"dir", at + "docs"}, {"type", at + "a.txt"}, {"copy", at + "a.txt", filepath.Join(t.TempDir(), "a.txt")}} {
		if _, code := run(t, "cmd", append([]string{"/c"}, c...)...); code != 0 {
			t.Errorf("%q does not work", c)
		}
	}
	if _, err := os.ReadDir(at + "none"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing folder: %v", err)
	}
	run(t, "cmd", "/c", "vol", at[:2])
	run(t, "net", "use")
	run(t, "powershell", "-NoProfile", "-c", "Get-PSDrive "+at[:1]+" | fl *; (Get-CimInstance Win32_LogicalDisk -Filter \"DeviceID='"+at[:2]+"'\") | fl DriveType,ProviderName,FileSystem,VolumeName,Size,FreeSpace")
}

func finalPath(t *testing.T, path string) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	is := make([]uint16, 1000)
	n, err := windows.GetFinalPathNameByHandle(windows.Handle(f.Fd()), &is[0], uint32(len(is)), 0)
	if err != nil {
		t.Fatal(err)
	}
	return windows.UTF16ToString(is[:n])
}

func TestNobodyCanChangeAnything(t *testing.T) {
	_, at := mount(t, someFiles())
	mapped := func() error {
		f, err := os.OpenFile(at+"a.txt", os.O_RDWR, 0)
		if err == nil {
			f.Close()
		}
		return err
	}
	for what, err := range map[string]error{
		"a new file":   os.WriteFile(at+"mine.txt", []byte("mine"), 0o600),
		"a new folder": os.Mkdir(at+"mine", 0o700),
		"a file":       os.WriteFile(at+"a.txt", []byte("mine"), 0o600),
		"a deletion":   os.Remove(at + "a.txt"),
		"a rename":     os.Rename(at+"a.txt", at+"c.txt"),
		"a time":       os.Chtimes(at+"a.txt", time.Now(), time.Now()),
		"an open":      mapped(),
	} {
		if !errors.Is(err, windows.ERROR_WRITE_PROTECT) {
			t.Errorf("%s: %v", what, err)
		}
	}
	for _, c := range [][]string{{"del", at + "a.txt"}, {"echo mine>>" + at + "a.txt"}, {"rmdir", "/s", "/q", at + "docs"}, {"move", at + "a.txt", at + "c.txt"}} {
		run(t, "cmd", append([]string{"/c"}, c...)...)
	}
	if all, err := os.ReadDir(at + "docs"); err != nil || len(all) != 3 {
		t.Errorf("then there are %v, %v", all, err)
	}
	if text, err := os.ReadFile(at + "a.txt"); err != nil || string(text) != "text of a.txt\r\n" {
		t.Errorf("the file is %q, %v", text, err)
	}
	program, err := os.ReadFile(`C:\Windows\System32\whoami.exe`)
	if err != nil {
		t.Fatal(err)
	}
	s := newServer()
	s.put("program.exe", string(program))
	_, at = mount(t, s)
	if err := exec.Command(at + "program.exe").Run(); err == nil {
		t.Error("a program was started from a volume")
	} else {
		t.Log(err)
	}
}

// What programs hear when something at the server changes or goes.
func TestErrorsOfPrograms(t *testing.T) {
	const size = 20 << 20
	s := someFiles()
	s.large("film", size)
	_, at := mount(t, s)
	film, err := os.Open(at + "film")
	if err != nil {
		t.Fatal(err)
	}
	defer film.Close()
	part := make([]byte, 4096)
	if _, err := film.ReadAt(part, 0); err != nil {
		t.Fatal(err)
	}
	s.set(func() {
		s.files["film"] = file{size: size + 1, isFull: true, mtime: mtime.Add(time.Hour)}
		s.files["b.txt"] = file{size: 3, text: "new", mtime: mtime.Add(time.Hour)}
	})
	if text, err := os.ReadFile(at + "b.txt"); string(text) != "new" {
		t.Errorf("a file that has changed is %q, %v", text, err)
	}
	if _, err := film.ReadAt(part, size/2); !errors.Is(err, windows.ERROR_FILE_INVALID) {
		t.Errorf("a file that has changed while it was open: %v", err)
	} else {
		t.Log(err)
	}
	s.goes(true)
	run(t, "cmd", "/c", "type", at+"a.txt")
	run(t, "cmd", "/c", "dir", at+"last")
	if _, err := os.ReadDir(at + "last"); !errors.Is(err, windows.ERROR_HOST_UNREACHABLE) {
		t.Errorf("a folder whose server is away: %v", err)
	}
	time.Sleep(outage)
	s.goes(false)
	if all, err := os.ReadDir(at + "last"); err != nil || len(all) != 1 {
		t.Errorf("when the server is back: %v, %v", all, err)
	}
}

// engine is a process with a drive.
type engine struct {
	*exec.Cmd
	in  io.Writer
	out *bufio.Scanner
	at  string
}

func startEngine(t *testing.T, drive string) *engine {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	e := &engine{Cmd: exec.Command(self), at: drive + `\`}
	e.Env = append(os.Environ(), "FRONT_TEST_DRIVE="+drive)
	e.in, _ = e.StdinPipe()
	out, _ := e.StdoutPipe()
	if err := e.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Process.Kill(); e.Wait() })
	if e.out = bufio.NewScanner(out); !e.out.Scan() || e.out.Text() != "mounted" {
		t.Fatalf("the engine says %q", e.out.Text())
	}
	return e
}

// careless is a program that takes everything away that a list does not have, and only prints errors. It is not in the folder of Windows,
// because for some ways that makes a difference.
const careless = `
import os, sys
source, copy = sys.argv[1:]
errors, seen = [], set()
for folder, _, files in os.walk(source, onerror=lambda e: errors.append(str(e))):
    seen.update(os.path.relpath(os.path.join(folder, f), source) for f in files)
gone = [f for folder, _, files in os.walk(copy) for f in files if os.path.relpath(os.path.join(folder, f), copy) not in seen]
print(len(seen), 'seen,', len(gone), 'would go, errors:', errors)
sys.exit(1 if gone and not errors else 0)
`

// mirrors lets programs mirror a folder of a volume with someFiles into a copy that has everything already. None of them may lose a file and not
// hear why.
func mirrors(t *testing.T, when, at, folder string) {
	t.Helper()
	copies, from := t.TempDir(), at+folder
	for p, f := range someFiles().files {
		if rest, isIn := strings.CutPrefix(p, folder); isIn && !f.isDir {
			to := filepath.Join(copies, rest)
			if err := errors.Join(os.MkdirAll(filepath.Dir(to), 0o700), os.WriteFile(to, []byte("x"), 0o600)); err != nil {
				t.Fatal(err)
			}
		}
	}
	before := countFiles(copies)
	script := filepath.Join(t.TempDir(), "careless.py")
	if err := os.WriteFile(script, []byte(careless), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, code := run(t, "python", script, from, copies); code != 0 {
		t.Errorf("%s: a careless program takes %q for empty and hears no error", when, folder)
	}
	_, code := run(t, "robocopy", from, copies, "/MIR", "/R:0", "/W:0", "/NP", "/NFL", "/NDL", "/NJH")
	if after := countFiles(copies); after != before || before == 0 || code < 8 {
		t.Errorf("%s: robocopy has ended with %d, and of %d files in %q %d are left", when, code, before, folder, after)
	}
}

func countFiles(folder string) (n int) {
	filepath.WalkDir(folder, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			n++
		}
		return nil
	})
	return n
}

func TestNoFolderLooksEmptyWhileTheServerIsAway(t *testing.T) {
	s := someFiles()
	_, at := mount(t, s)
	if _, err := os.ReadDir(at + "docs"); err != nil {
		t.Fatal(err)
	}
	s.goes(true)
	mirrors(t, "right after", at, "")
	time.Sleep(6 * time.Second) // until the core has forgotten the lists
	for _, folder := range []string{"", "docs", "new"} {
		mirrors(t, "away", at, folder)
	}
	s.set(func() { s.lost["docs"] = true })
	s.goes(false)
	time.Sleep(3 * time.Second)
	mirrors(t, "something is missing", at, "docs")
}

func TestNoFolderLooksEmptyAfterAKill(t *testing.T) {
	needWinFsp(t)
	drive := freeDrive(t)
	e := startEngine(t, drive)
	if _, err := os.ReadDir(e.at + "docs"); err != nil {
		t.Fatal(err)
	}
	open, err := os.Open(e.at + "b.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	e.Process.Kill()
	e.Wait()
	for _, folder := range []string{"", "docs", "new"} {
		mirrors(t, "killed", e.at, folder)
		mirrors(t, "killed, by the path of the network", `\\filebridge\engine `+drive[:1]+`\`, folder)
	}
	if n, err := open.Read(make([]byte, 100)); err == nil {
		t.Errorf("an open file has %d bytes", n)
	} else {
		t.Logf("an open file: %v", err)
	}
	if is := targetOf(drive); is != "" {
		t.Errorf("the drive is still there: %s", is)
	}
	e = startEngine(t, drive) // the next one finds nothing in the way
	if all, err := os.ReadDir(e.at); err != nil || len(all) != 5 {
		t.Errorf("the next engine shows %v, %v", all, err)
	}
}

// Somebody goes through the volume again and again while its engine is killed. In no moment a folder seems to be there and empty.
func TestKilledAtAnyMoment(t *testing.T) {
	needWinFsp(t)
	drive := freeDrive(t)
	for round := range 12 {
		e := startEngine(t, drive)
		wrong := make(chan string, 1)
		isOver := make(chan struct{})
		go func() {
			defer close(wrong)
			for {
				select {
				case <-isOver:
					return
				default:
				}
				for folder, want := range map[string]int{"": 5, "docs": 3, "new": 2, `docs\deep`: 1} {
					if all, err := os.ReadDir(e.at + folder); err == nil && len(all) != want {
						wrong <- fmt.Sprintf("%s has %d names and no error", folder, len(all))
						return
					}
				}
			}
		}()
		time.Sleep(time.Duration(20+13*round) * time.Millisecond)
		e.Process.Kill()
		e.Wait()
		time.Sleep(100 * time.Millisecond)
		close(isOver)
		if text, isWrong := <-wrong; isWrong {
			t.Errorf("round %d: %s", round, text)
		}
	}
}

func TestLargeFile(t *testing.T) {
	const size = 2 << 30
	s := newServer()
	s.large("large.bin", size)
	_, at := mount(t, s)
	f, err := os.Open(at + "large.bin")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	part := make([]byte, 1<<20)
	began := time.Now()
	if _, err := f.ReadAt(part, size/2); err != nil || binary.LittleEndian.Uint64(part) != size/2 || binary.LittleEndian.Uint64(part[len(part)-8:]) != size/2+1<<20-8 {
		t.Errorf("the middle: %v, %x", err, part[:8])
	}
	s.set(func() {
		t.Logf("1 MiB from the middle after %s, and %d bytes were read", time.Since(began), s.read)
		if s.read > 8<<20 {
			t.Errorf("%d bytes were read for that", s.read)
		}
	})
	began = time.Now()
	n := int64(0)
	for ; n < size; n += int64(len(part)) {
		if k, err := io.ReadFull(f, part); err != nil {
			t.Fatalf("after %d and %d bytes: %v", n, k, err)
		}
		if got := binary.LittleEndian.Uint64(part); got != uint64(n) {
			t.Fatalf("at %d are the bytes of %d", n, got)
		}
	}
	t.Logf("all of it after %s", time.Since(began))
	run(t, "python", "-c", "import mmap,sys\nf=open(sys.argv[1],'rb')\nm=mmap.mmap(f.fileno(),0,access=mmap.ACCESS_READ)\nprint(len(m), int.from_bytes(m[1<<30:(1<<30)+8],'little'))", at+"large.bin")
	to := filepath.Join(t.TempDir(), "large.bin")
	if _, code := run(t, "cmd", "/c", "copy", at+"large.bin", to); code != 0 {
		t.Error("it cannot be copied")
	}
}

func TestManyNames(t *testing.T) {
	const many = 50_000
	s := newServer()
	s.put("many/x", "")
	s.set(func() {
		delete(s.files, "many/x")
		for i := range many {
			s.files[fmt.Sprintf("many/file %05d.txt", i)] = file{size: 5, text: "text\n", mtime: mtime}
		}
	})
	_, at := mount(t, s)
	for range 2 {
		began := time.Now()
		all, err := os.ReadDir(at + "many")
		seen := map[string]bool{}
		for _, a := range all {
			seen[a.Name()] = true
		}
		if err != nil || len(all) != many || len(seen) != many {
			t.Errorf("%d names, %d different ones, %v", len(all), len(seen), err)
		}
		t.Logf("%d names after %s", len(all), time.Since(began))
	}
	began := time.Now()
	for i := range 1000 {
		if text, err := os.ReadFile(fmt.Sprintf("%smany\\file %05d.txt", at, i*50)); err != nil || string(text) != "text\n" {
			t.Fatalf("%q, %v", text, err)
		}
	}
	t.Logf("1000 files after %s", time.Since(began))
}

func TestUnmountTellsWhoIsThere(t *testing.T) {
	m, at := mount(t, someFiles())
	open, err := os.Open(at + "a.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	err = m.Unmount(false)
	e, isOurs := errors.AsType[*wire.Error](err)
	if !isOurs || e.Code != wire.CodeInUse || len(e.Details.Programs) != 1 || e.Details.Programs[0].PID != os.Getpid() || !strings.HasSuffix(e.Details.Programs[0].Name, ".exe") {
		t.Fatalf("got %v", err)
	}
	t.Log(err)
	if _, err := os.ReadFile(at + "a.txt"); err != nil {
		t.Errorf("after that, the drive is gone: %v", err)
	}
	if err := m.Unmount(true); err != nil {
		t.Error(err)
	}
	if _, err := os.ReadDir(at); err == nil {
		t.Error("the drive is still there")
	}
	if n, err := open.Read(make([]byte, 100)); err == nil {
		t.Errorf("an open file still has %d bytes", n)
	}
	select {
	case <-m.Gone():
	default:
		t.Error("it is not gone")
	}
}

// Windows keeps the memory of a file for long after the end of the program that has had it there. Such a program does not use the drive any more. One
// that has the file in its memory still does, also if it has closed the file.
func TestUnmountAfterProgramsWithAFileInTheirMemory(t *testing.T) {
	m, at := mount(t, someFiles())
	for _, c := range [][]string{{"findstr", "text", at + `docs\one.txt`}, {"fc", at + `docs\one.txt`, at + `docs\two.txt`}, {"certutil", "-hashfile", at + "a.txt"}} {
		run(t, c[0], c[1:]...)
	}
	f, err := os.Open(at + "b.txt")
	if err != nil {
		t.Fatal(err)
	}
	section, err := windows.CreateFileMapping(windows.Handle(f.Fd()), nil, windows.PAGE_READONLY, 0, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	view, err := windows.MapViewOfFile(section, windows.FILE_MAP_READ, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	windows.CloseHandle(section)
	f.Close()
	err = m.Unmount(false)
	e, isOurs := errors.AsType[*wire.Error](err)
	if !isOurs || e.Code != wire.CodeInUse || len(e.Details.Programs) != 1 || e.Details.Programs[0].PID != os.Getpid() {
		t.Errorf("while this program has a file in its memory: %v", err)
	}
	windows.UnmapViewOfFile(view)

	drive := freeDrive(t)
	is, err := m.front.Mount(someFiles().view(), volume.Mount{Volume: "v_2", Name: "second", Place: drive})
	if err != nil {
		t.Fatal(err)
	}
	defer is.Unmount(true)
	for _, c := range [][]string{{"findstr", "text", drive + `\docs\one.txt`}, {"certutil", "-hashfile", drive + `\a.txt`},
		{"python", "-c", "import mmap,sys\nf=open(sys.argv[1],'rb')\nm=mmap.mmap(f.fileno(),0,access=mmap.ACCESS_READ)\nprint(m[:4])", drive + `\b.txt`}} {
		run(t, c[0], c[1:]...)
	}
	if err := is.Unmount(false); err != nil {
		t.Errorf("after the end of these programs: %v", err)
	}
}

// An engine can be killed right between two steps of WinFsp. Then its letter stays, and nothing is there. It is no drive, and the next mount takes it.
func TestLetterThatWasLeftBehind(t *testing.T) {
	f, drive := needWinFsp(t), freeDrive(t)
	const raw = 1
	leaves := func() {
		t.Helper()
		dead := `\Device\Volume{01234567-89ab-cdef-0123-456789abcdef}\filebridge\NAS`
		if err := windows.DefineDosDevice(raw, windows.StringToUTF16Ptr(drive), windows.StringToUTF16Ptr(dead)); err != nil {
			t.Fatal(err)
		}
		if is := targetOf(drive); is != dead || !isDead(is) {
			t.Fatalf("%s leads to %q, and is dead: %v", drive, is, isDead(is))
		}
	}
	leaves()
	if all, err := f.Drives(); err != nil || all[drive].What != "" || f.Leads(drive) != "" {
		t.Errorf("a letter with nothing behind it counts as %+v, %v, and leads to %q", all[drive], err, f.Leads(drive))
	}
	if err := f.CleanUp(drive, 0); err != nil || targetOf(drive) != "" {
		t.Errorf("after the cleaning, it leads to %q, %v", targetOf(drive), err)
	}
	leaves()
	m, err := f.Mount(someFiles().view(), volume.Mount{Volume: "v_1", Name: "NAS", Place: drive})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Unmount(true)
	if all, err := os.ReadDir(drive + `\`); err != nil || len(all) != 5 || isDead(targetOf(drive)) {
		t.Errorf("mounted there: %v, %v, and dead: %v", all, err, isDead(targetOf(drive)))
	}
	if err := f.CleanUp(drive, 0); wire.CodeOf(err) != wire.CodeInUse || targetOf(drive) == "" {
		t.Errorf("a drive that lives: %v, and then it leads to %q", err, targetOf(drive))
	}
}

func TestTwoDrivesWithOneName(t *testing.T) {
	f, drive := needWinFsp(t), freeDrive(t)
	first, err := f.Mount(someFiles().view(), volume.Mount{Volume: "v_1", Name: "NAS", Place: drive})
	if err != nil {
		t.Fatal(err)
	}
	defer first.Unmount(true)
	if _, err := f.Mount(someFiles().view(), volume.Mount{Volume: "v_2", Name: "NAS", Place: drive}); wire.CodeOf(err) != wire.CodeInUse {
		t.Errorf("a second one at the same drive: %v", err)
	}
	if err := f.CleanUp(drive, 0); wire.CodeOf(err) != wire.CodeInUse {
		t.Errorf("another engine that cleans up: %v", err)
	}
	second, err := f.Mount(someFiles().view(), volume.Mount{Volume: "v_2", Name: "NAS", Place: freeDrive(t)})
	if err != nil {
		t.Fatalf("a second one with the same name: %v", err)
	}
	defer second.Unmount(true)
	for _, place := range append(first.Places(), second.Places()...) {
		if all, err := os.ReadDir(place + `\`); err != nil || len(all) != 5 {
			t.Errorf("%s: %v, %v", place, all, err)
		}
	}
}

// Windows takes dots and spaces away from the end of a share, so a volume with such a name has another one there, or no program would find it.
func TestNameWithADotAtItsEnd(t *testing.T) {
	f := needWinFsp(t)
	m, err := f.Mount(someFiles().view(), volume.Mount{Volume: "v_1", Name: "NAS.", Place: freeDrive(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Unmount(true)
	for _, path := range []string{m.Places()[1], m.Places()[1] + `\docs`} {
		if all, err := os.ReadDir(path); err != nil || len(all) == 0 {
			t.Errorf("%s: %v, %v", path, all, err)
		}
	}
}

// Whatever somebody else does with the drive, it is there and works, or the front knows that it is gone.
func TestSomebodyElseTakesTheDriveAway(t *testing.T) {
	for _, how := range [][]string{{"net", "use", "DRIVE", "/delete", "/y"}, {"mountvol", `DRIVE\`, "/D"}, {"subst", "DRIVE", "/D"},
		{"powershell", "-NoProfile", "-c", "(New-Object -ComObject WScript.Network).RemoveNetworkDrive('DRIVE', $true, $true)"}} {
		f, drive := needWinFsp(t), freeDrive(t)
		f.every = 50 * time.Millisecond
		m, err := f.Mount(someFiles().view(), volume.Mount{Volume: "v_1", Name: "NAS", Place: drive})
		if err != nil {
			t.Fatal(err)
		}
		for i := range how {
			how[i] = strings.ReplaceAll(how[i], "DRIVE", drive)
		}
		run(t, how[0], how[1:]...)
		time.Sleep(time.Second)
		all, err := os.ReadDir(drive + `\`)
		select {
		case <-m.Gone():
			t.Log("it is gone")
			if err == nil {
				t.Errorf("%q: the front says that it is gone, and it has %d names", how, len(all))
			}
		default:
			if err != nil {
				t.Errorf("%q: nobody has noticed that the drive has gone: %v", how, err)
			}
		}
		m.Unmount(true)
	}
}

// An engine that waits for itself could not even be killed.
func TestEngineNeverWaitsForItself(t *testing.T) {
	needWinFsp(t)
	e := startEngine(t, freeDrive(t))
	fmt.Fprintln(e.in, "ask")
	if e.out.Scan(); !strings.Contains(e.out.Text(), "Access is denied") {
		t.Errorf("the engine has asked its own drive: %s", e.out.Text())
	}
	if _, err := os.ReadDir(e.at); err != nil {
		t.Errorf("another program: %v", err)
	}
}

// Another user of this computer gets nothing, neither through the drive nor through the name of the share.
func TestAnotherUser(t *testing.T) {
	const name, password = "fb-stranger", "Fb-7-strange"
	m, at := mount(t, someFiles())
	if text, code := run(t, "net", "user", name, password, "/add"); code != 0 {
		t.Skipf("nobody can make a user here: %s", text)
	}
	t.Cleanup(func() { exec.Command("net", "user", name, "/delete").Run() })
	asUser(t, name, password, func() {
		for _, root := range []string{at, m.share + `\`, `\\?\GLOBALROOT` + m.target + `\`} {
			all, err := os.ReadDir(root)
			text, err2 := os.ReadFile(root + "a.txt")
			t.Logf("%s: %v; %v", root, err, err2)
			if err == nil || err2 == nil {
				t.Errorf("%s: another user sees %v and %q", root, all, text)
			}
			if root == at { // that letter is not in his session
				continue
			}
			for _, name := range []string{"none.txt", `docs\none.txt`, `none\one.txt`} { // or he could find out which names the server has
				if _, err := os.ReadFile(root + name); !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
					t.Errorf("%s: another user hears that %s is not there: %v", root, name, err)
				}
			}
		}
	})
}

// Two people work at one computer, each with an engine. Both can have the same letter, and neither gets anything of the other one.
func TestEngineOfAnotherUser(t *testing.T) {
	const name, password = "fb-neighbour", "Fb-7-strange"
	m, at := mount(t, someFiles())
	if text, code := run(t, "net", "user", name, password, "/add"); code != 0 {
		t.Skipf("nobody can make a user here: %s", text)
	}
	t.Cleanup(func() { exec.Command("net", "user", name, "/delete").Run() })
	open, err := os.MkdirTemp(os.Getenv("PUBLIC"), "filebridge-test-") // where the other user can start the program
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(open) })
	run(t, "icacls", open, "/grant", name+":(OI)(CI)F")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.ReadFile(self)
	program, says := filepath.Join(open, "engine.exe"), filepath.Join(open, "says")
	if err := errors.Join(err, os.WriteFile(program, binary, 0o755)); err != nil {
		t.Fatal(err)
	}
	var env []uint16
	for _, one := range []string{"FRONT_TEST_DRIVE=" + at[:2], "FRONT_TEST_SAYS=" + says, "SystemRoot=" + os.Getenv("SystemRoot"), "TEMP=" + open, "TMP=" + open} {
		env = append(env, windows.StringToUTF16(one)...)
	}
	env = append(env, 0)
	text := windows.StringToUTF16Ptr
	start, is := windows.StartupInfo{Cb: uint32(unsafe.Sizeof(windows.StartupInfo{}))}, windows.ProcessInformation{}
	const withProfile = 1
	r, _, err := windows.NewLazySystemDLL("advapi32.dll").NewProc("CreateProcessWithLogonW").Call(uintptr(unsafe.Pointer(text(name))), uintptr(unsafe.Pointer(text("."))),
		uintptr(unsafe.Pointer(text(password))), withProfile, uintptr(unsafe.Pointer(text(program))), 0,
		windows.CREATE_UNICODE_ENVIRONMENT|windows.CREATE_NO_WINDOW, uintptr(unsafe.Pointer(&env[0])), uintptr(unsafe.Pointer(text(open))), uintptr(unsafe.Pointer(&start)), uintptr(unsafe.Pointer(&is)))
	if r == 0 {
		t.Fatalf("nobody can start a program as another user here: %v", err)
	}
	defer windows.CloseHandle(is.Thread)
	defer windows.CloseHandle(is.Process)
	defer windows.TerminateProcess(is.Process, 1)
	said := ""
	for end := time.Now().Add(time.Minute); said == "" && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		data, _ := os.ReadFile(says)
		said = string(data)
	}
	t.Logf("the other engine says %q, and ours is at %q", said, m.Places())
	who, share, _ := strings.Cut(said, "\n")
	if !strings.HasSuffix(who, name) || !strings.HasPrefix(share, `\\filebridge\NAS `) || share == m.share {
		t.Fatal("the other user has no drive with this letter and this name")
	}
	// Go opens everything with the right for backups, if its process has that. With it, an administrator can read every file on a disk too.
	all, err := os.ReadDir(share + `\`)
	t.Logf("with that right, this user sees %v, %v of the other one", all, err)
	if text, code := run(t, "cmd", "/c", "type", share+`\theirs.txt`); code == 0 || strings.Contains(text, "text of") {
		t.Errorf("without it, this user reads %q of the other one", text)
	}
	ours := func(when string) {
		t.Helper()
		for _, root := range []string{at, m.share + `\`} {
			if all, err := os.ReadDir(root); err != nil || len(all) != 5 {
				t.Errorf("%s: %s has %v, %v", when, root, all, err)
			}
		}
	}
	ours("beside the other engine")
	windows.TerminateProcess(is.Process, 1)
	windows.WaitForSingleObject(is.Process, 30_000)
	ours("without the other engine")
}

func asUser(t *testing.T, name, password string, do func()) {
	t.Helper()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	api := windows.NewLazySystemDLL("advapi32.dll")
	text := func(s string) uintptr { return uintptr(unsafe.Pointer(windows.StringToUTF16Ptr(s))) }
	var token windows.Token
	const interactive = 2
	if r, _, err := api.NewProc("LogonUserW").Call(text(name), text("."), text(password), interactive, 0, uintptr(unsafe.Pointer(&token))); r == 0 {
		t.Fatal(err)
	}
	defer token.Close()
	if r, _, err := api.NewProc("ImpersonateLoggedOnUser").Call(uintptr(token)); r == 0 {
		t.Fatal(err)
	}
	defer api.NewProc("RevertToSelf").Call()
	do()
}

func TestProgramsOfEveryDay(t *testing.T) {
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1") // the computers of GitHub trust every folder
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	folder := t.TempDir()
	git := func(args ...string) { run(t, "git", append([]string{"-C", folder}, args...)...) }
	os.WriteFile(filepath.Join(folder, "x.txt"), []byte("x\n"), 0o600)
	git("init", "-q")
	git("add", ".")
	git("-c", "user.name=test", "-c", "user.email=test@example.com", "commit", "-qm", "first")
	s := someFiles()
	filepath.WalkDir(folder, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			text, _ := os.ReadFile(p)
			rest, _ := filepath.Rel(folder, p)
			s.put("repo/"+filepath.ToSlash(rest), string(text))
		}
		return err
	})
	_, at := mount(t, s)
	if text, code := run(t, "git", "-C", at+"repo", "status"); code == 0 || !strings.Contains(text, "ownership") {
		t.Errorf("git trusts a repository of the server: %s", text)
	}
	if text, code := run(t, "git", "-c", "safe.directory=*", "-C", at+"repo", "status"); code != 0 || !strings.Contains(text, "clean") {
		t.Errorf("git status: %s", text)
	}
	if text, _ := run(t, "pwsh", "-NoProfile", "-c", "(Get-ChildItem -Recurse "+at+"docs | % Name) -join ' '"); !strings.Contains(text, "three.txt") {
		t.Errorf("PowerShell sees %q", text)
	}
	to := t.TempDir()
	if _, code := run(t, "robocopy", at, to, "/MIR", "/R:0", "/W:0", "/NP", "/NFL", "/NDL", "/NJH"); code != 1 || countFiles(to) != len(slices.Collect(filesOf(s))) {
		t.Errorf("robocopy has ended with %d, and there are %d files", code, countFiles(to))
	}
	if _, code := run(t, "robocopy", at, to, "/MIR", "/R:0", "/W:0", "/NP", "/NFL", "/NDL", "/NJH"); code != 0 {
		t.Errorf("robocopy copies something once more: %d", code)
	}
}

func filesOf(s *server) func(func(string) bool) {
	return func(yield func(string) bool) {
		for p, f := range s.files {
			if !f.isDir && !yield(p) {
				return
			}
		}
	}
}

// While an engine stands still, programs wait. The driver cannot take back what it has given to the engine, so nothing ends them, and nothing tells
// them something wrong either.
func TestEngineThatStandsStill(t *testing.T) {
	needWinFsp(t)
	for _, isKilled := range []bool{false, true} {
		e := startEngine(t, freeDrive(t))
		if _, err := os.ReadDir(e.at + "docs"); err != nil {
			t.Fatal(err)
		}
		h, err := windows.OpenProcess(0x0800, false, uint32(e.Process.Pid)) // PROCESS_SUSPEND_RESUME
		if err != nil {
			t.Fatal(err)
		}
		defer windows.CloseHandle(h)
		system := windows.NewLazySystemDLL("ntdll.dll")
		twice := func(name string) { // a thread that has just begun can escape the first time
			for range 2 {
				time.Sleep(200 * time.Millisecond)
				system.NewProc(name).Call(uintptr(h))
			}
		}
		twice("NtSuspendProcess")
		time.Sleep(remembered + 100*time.Millisecond)
		type answer struct {
			folder string
			names  int
			err    error
		}
		answers := make(chan answer, 10)
		want := map[string]int{"": 5, "docs": 3, "new": 2}
		for folder := range want {
			go func() {
				all, err := os.ReadDir(e.at + folder)
				answers <- answer{folder, len(all), err}
			}()
		}
		select {
		case a := <-answers:
			t.Errorf("an engine that stands still has answered about %q: %d names, %v", a.folder, a.names, a.err)
			answers <- a
		case <-time.After(5 * time.Second):
		}
		if isKilled {
			e.Process.Kill()
		} else {
			twice("NtResumeProcess")
		}
		for range want {
			a := <-answers
			t.Logf("killed: %t, %q has %d names, %v", isKilled, a.folder, a.names, a.err)
			if isKilled && a.err == nil || !isKilled && (a.err != nil || a.names != want[a.folder]) {
				t.Errorf("killed: %t, %q has %d names, %v", isKilled, a.folder, a.names, a.err)
			}
		}
	}
}
