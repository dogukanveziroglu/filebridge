package winfspfront

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/pkg/sftp"
	"golang.org/x/sys/windows"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// driven is a drive in which programs can save, over the core, the queue and a server of the tests. Only the engine around them is missing.
type driven struct {
	*testing.T
	*mounted
	to     *reach
	server *testssh.Server
	root   string // the folder of the server, on this computer
	at     string // the drive, with a backslash

	mu    sync.Mutex
	calls []string // of the driver
}

func newDriven(t *testing.T, config testssh.Config, files map[string]string) *driven {
	t.Helper()
	config.Dir = t.TempDir()
	d := &driven{T: t, root: config.Dir}
	for name, text := range files {
		d.put(name, text, time.Now().Add(-time.Hour))
	}
	f := needWinFsp(t)
	f.heard = func(line string) {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.calls = append(d.calls, line)
	}
	d.to = overSFTP(t, config)
	d.server = d.to.server
	drive := freeDrive(t)
	m, err := f.Mount(d.to.writes(t, ""), volume.Mount{Volume: "v_" + d.to.id, Name: "NAS", Place: drive})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Unmount(true) })
	d.mounted, d.at = m.(*mounted), drive+`\`
	return d
}

func (d *driven) put(name, text string, at time.Time) {
	(&saving{T: d.T, root: d.root}).put(name, text, at)
}

// heard returns what the driver has asked since the last time.
func (d *driven) asked() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	calls := d.calls
	d.calls = nil
	return calls
}

// endings are how a program ends after it has begun to write a file, and whether what it has written is whole then.
var endings = []struct {
	name, does string
	isWhole    bool
}{
	{"it closes the file", "f.close()", true},
	{"it ends without that", "os._exit(0)", true},
	{"it ends with an error", "os._exit(3)", false},
	{"it is killed", "k.TerminateProcess(k.GetCurrentProcess(), 1)", false},
	{"taskkill", "import subprocess; subprocess.run(['taskkill', '/F', '/PID', str(os.getpid())])", false},
	{"it is ended with 0", "k.TerminateProcess(k.GetCurrentProcess(), 0)", false},
	{"it crashes", "import faulthandler; faulthandler._sigsegv()", false},
	{"it has closed the file and is killed", "f.close(); k.TerminateProcess(k.GetCurrentProcess(), 1)", true},
}

// Windows says how a program has ended before it closes its files.
func TestHowProgramsEnd(t *testing.T) {
	d := newDriven(t, testssh.Config{}, map[string]string{})
	script := filepath.Join(t.TempDir(), "ends.py")
	for i, test := range endings {
		name := fmt.Sprintf("file%d", i)
		d.put(name, "good", time.Now().Add(-time.Hour))
		if err := os.WriteFile(script, []byte("import ctypes, os, sys\nk = ctypes.WinDLL('kernel32')\nk.GetCurrentProcess.restype = ctypes.c_void_p\nk.TerminateProcess.argtypes = (ctypes.c_void_p, ctypes.c_uint)\n"+
			"f = open(sys.argv[1], 'wb', 0)\nf.write(b'half')\n"+test.does+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		said, code := run(t, "python", script, d.at+name)
		t.Logf("%s: %d %s\n%s", test.name, code, said, strings.Join(d.asked(), "\n"))
	}
	left := map[string]wire.ChangeState{}
	for _, c := range d.to.sent(t) {
		left[filepath.Base(c.At.Path)] = c.State
	}
	for i, test := range endings {
		name := fmt.Sprintf("file%d", i)
		text, _ := os.ReadFile(filepath.Join(d.root, name))
		if want := map[bool]string{true: "half", false: "good"}[test.isWhole]; string(text) != want || (left[name] == wire.ChangeInterrupted) == test.isWhole {
			t.Errorf("%s: the server has %q, and the list %q", test.name, text, left[name])
		}
	}
}

// A program that is ended with 0 has not said that it is done. That is how Windows ends all programs of a job that goes away, and with that the Python behind a virtual
// environment and what Node.js has started.
func TestProgramsThatAreEndedWithZero(t *testing.T) {
	d := newDriven(t, testssh.Config{}, map[string]string{"job": "good", "done 32": "good", "ended 32": "good"})
	script := filepath.Join(t.TempDir(), "waits.py")
	if err := os.WriteFile(script, []byte("import sys, time\nf = open(sys.argv[1], 'wb', 0)\nf.write(b'half')\nprint('ready', flush=True)\ntime.sleep(60)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE}}
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		t.Fatal(err)
	}
	c := exec.Command("python", script, d.at+"job")
	out, err := c.StdoutPipe()
	if err = errors.Join(err, c.Start()); err != nil {
		t.Fatal(err)
	}
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(c.Process.Pid))
	if err = errors.Join(err, windows.AssignProcessToJobObject(job, h), windows.CloseHandle(h)); err != nil {
		t.Fatal(err)
	}
	if n, err := out.Read(make([]byte, 5)); n != 5 || err != nil {
		t.Fatal(n, err)
	}
	windows.CloseHandle(job)
	if err := c.Wait(); err != nil {
		t.Errorf("a program whose job goes away: %v", err)
	}
	for name, ends := range map[string]string{"done 32": "[void]$k::ExitProcess(0)", "ended 32": "[void]$k::TerminateProcess([IntPtr](-1), 0)"} {
		said, code := run(t, filepath.Join(os.Getenv("SystemRoot"), "SysWOW64", "WindowsPowerShell", "v1.0", "powershell.exe"), "-NoProfile", "-c", `$k = Add-Type -PassThru -Name K -MemberDefinition '
[DllImport("kernel32", CharSet=CharSet.Unicode)] public static extern IntPtr CreateFileW(string name, uint access, uint shares, IntPtr s, uint how, uint flags, IntPtr t);
[DllImport("kernel32")] public static extern bool WriteFile(IntPtr h, byte[] b, uint n, out uint done, IntPtr o);
[DllImport("kernel32")] public static extern void ExitProcess(uint code);
[DllImport("kernel32")] public static extern bool TerminateProcess(IntPtr h, uint code);'
[uint32]$n = 0
$h = $k::CreateFileW('`+d.at+name+`', 0x40000000, 0, [IntPtr]::Zero, 2, 0, [IntPtr]::Zero)
[void]$k::WriteFile($h, [byte[]](104, 97, 108, 102), 4, [ref]$n, [IntPtr]::Zero)
"$([IntPtr]::Size) $n"
`+ends)
		if !strings.Contains(said, "4 4") || code != 0 {
			t.Errorf("%s ends with %d: %s", name, code, said)
		}
	}
	t.Logf("calls:\n%s", strings.Join(d.asked(), "\n"))
	left := map[string]wire.ChangeState{}
	for _, c := range d.to.sent(t) {
		left[filepath.Base(c.At.Path)] = c.State
	}
	if got := filesIn(t, d.root); !maps.Equal(got, map[string]string{"job": "good", "done 32": "half", "ended 32": "good"}) || len(left) != 2 {
		t.Errorf("the server has %q, and the list %v", got, left)
	}
}

// A program can go on to change its memory of a file that it has closed, also while others have the file open.
func TestMemoryThatOutlivesTheFile(t *testing.T) {
	for _, hasReader := range []bool{false, true} {
		t.Run(fmt.Sprint("reader ", hasReader), func(t *testing.T) {
			d := newDriven(t, testssh.Config{}, map[string]string{"file": strings.Repeat("a", 5000)})
			if hasReader {
				h := opensFile(t, d.at+"file", windows.GENERIC_READ)
				defer windows.CloseHandle(h)
			}
			h := opensFile(t, d.at+"file", windows.GENERIC_READ|windows.GENERIC_WRITE)
			section, err := windows.CreateFileMapping(h, nil, windows.PAGE_READWRITE, 0, 0, nil)
			if err != nil {
				t.Fatal(err)
			}
			view, err := windows.MapViewOfFile(section, windows.FILE_MAP_WRITE, 0, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			memory := unsafe.Slice(*(**byte)(unsafe.Pointer(&view)), 5000)
			memory[0] = 'b'
			windows.CloseHandle(section)
			windows.CloseHandle(h)
			time.Sleep(4 * time.Second)
			if text, _ := os.ReadFile(filepath.Join(d.root, "file")); text[0] != 'a' {
				t.Errorf("the server has %.3q while the file is in the memory of a program", text)
			}
			memory[1] = 'c'
			if err := windows.UnmapViewOfFile(view); err != nil {
				t.Fatal(err)
			}
			for end := time.Now().Add(10 * time.Second); len(d.to.unsent(t)) == 0 && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			}
			t.Logf("calls:\n%s", strings.Join(d.asked(), "\n"))
			if left := d.to.sent(t); len(left) > 0 {
				t.Errorf("not sent: %+v", left)
			}
			if text, _ := os.ReadFile(filepath.Join(d.root, "file")); string(text) != "bc"+strings.Repeat("a", 4998) {
				t.Errorf("the server has %.10q", text)
			}
			t.Logf("calls:\n%s", strings.Join(d.asked(), "\n"))
		})
	}
}

// mapsAndEnds changes each page of a file in its memory, and is killed then, or closes everything.
const mapsAndEnds = `
import ctypes, mmap, sys
k = ctypes.WinDLL('kernel32')
k.GetCurrentProcess.restype = ctypes.c_void_p
k.TerminateProcess.argtypes = (ctypes.c_void_p, ctypes.c_uint)
f = open(sys.argv[1], 'r+b', 0)
m = mmap.mmap(f.fileno(), 0)
for i in range(0, len(m), 4096): m[i] = 98
if sys.argv[2] == 'killed': k.TerminateProcess(k.GetCurrentProcess(), int(sys.argv[3]))
m.close()
f.close()
`

// Windows sends what a killed program has changed in its memory of a file like everything else, and if somebody else has the file in his memory too, only after it has
// closed the file for that program. Nobody knows whether the program was done.
func TestKilledWhileAFileIsInItsMemory(t *testing.T) {
	script := filepath.Join(t.TempDir(), "maps.py")
	if err := os.WriteFile(script, []byte(mapsAndEnds), 0o600); err != nil {
		t.Fatal(err)
	}
	old := strings.Repeat("a", 50*4096)
	for _, hasReader := range []bool{false, true} {
		for _, how := range [][]string{{"killed", "1"}, {"killed", "0"}, {"done", "0"}} {
			t.Run(fmt.Sprintf("%v, reader %t", how, hasReader), func(t *testing.T) {
				d := newDriven(t, testssh.Config{}, map[string]string{"file": old})
				if hasReader {
					h := opensFile(t, d.at+"file", windows.GENERIC_READ)
					defer windows.CloseHandle(h)
					defer windows.UnmapViewOfFile(intoMemory(t, h))
				}
				if said, code := run(t, "python", append([]string{script, d.at + "file"}, how...)...); fmt.Sprint(code) != how[1] {
					t.Errorf("it ends with %d: %s", code, said)
				}
				for end := time.Now().Add(10 * time.Second); len(d.to.unsent(t)) == 0 && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
				}
				left := d.to.sent(t)
				text, _ := os.ReadFile(filepath.Join(d.root, "file"))
				isHalf := len(left) == 1 && left[0].State == wire.ChangeInterrupted && string(text) == old
				isWhole := len(left) == 0 && strings.Count(string(text), "b") == 50
				if isDone := how[0] == "done"; isDone && !isWhole || !isDone && !isHalf {
					t.Errorf("the server has %d changed pages, and the list %+v; the driver has asked\n%s", strings.Count(string(text), "b"), left, strings.Join(d.asked(), "\n"))
				}
			})
		}
	}
}

// Programs in Java, for example, close a file and go on to change their memory of it. If the drive goes then, the file can have nothing but the zeros with which it has
// got its size.
func TestUnmountWhileAFileIsInTheMemory(t *testing.T) {
	d := newDriven(t, testssh.Config{}, map[string]string{"file": "good"})
	h := opensFile(t, d.at+"file", windows.GENERIC_READ|windows.GENERIC_WRITE)
	for _, size := range []int64{0, 8192} {
		if _, err := windows.Seek(h, size, 0); err != nil {
			t.Fatal(err)
		}
		if err := windows.SetEndOfFile(h); err != nil {
			t.Fatal(err)
		}
	}
	section, err := windows.CreateFileMapping(h, nil, windows.PAGE_READWRITE, 0, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	view, err := windows.MapViewOfFile(section, windows.FILE_MAP_WRITE, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.UnmapViewOfFile(view)
	unsafe.Slice(*(**byte)(unsafe.Pointer(&view)), 8192)[0] = 'b'
	windows.CloseHandle(section)
	windows.CloseHandle(h)
	began := time.Now()
	if err := d.Unmount(true); err != nil {
		t.Error(err)
	}
	if took := time.Since(began); took > endsFor+3*time.Second {
		t.Errorf("the unmount has taken %v", took)
	}
	if left := d.to.sent(t); len(left) != 1 || left[0].State != wire.ChangeInterrupted {
		t.Errorf("the list has %+v", left)
	}
	if got := filesIn(t, d.root)["file"]; got != "good" {
		t.Errorf("the server has %d bytes", len(got))
	}
}

// A temporary file goes at its close, also if something had its name before.
func TestTemporaryFileWithANameThatIsTaken(t *testing.T) {
	d := newDriven(t, testssh.Config{}, map[string]string{"tmp": "of the last time"})
	h, err := windows.CreateFile(windows.StringToUTF16Ptr(d.at+"tmp"), windows.GENERIC_WRITE|windows.DELETE, 7, nil, windows.CREATE_ALWAYS, windows.FILE_FLAG_DELETE_ON_CLOSE, 0)
	if err != nil {
		t.Fatal(err)
	}
	var n uint32
	if err := errors.Join(windows.WriteFile(h, []byte("secret"), &n, nil), windows.CloseHandle(h)); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(d.at + "tmp"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("after its close it is there: %v", err)
	}
	if left, got := d.to.sent(t), filesIn(t, d.root); len(left) > 0 || len(got) > 0 {
		t.Errorf("the server has %q, and the list %+v; the driver has asked\n%s", got, left, strings.Join(d.asked(), "\n"))
	}
}

// A program hears it if the server refuses a deletion, a rename or a new folder, or is away, and nothing has happened then. del and rmdir end with 0 all the same,
// as on a disk, but they say it.
func TestErrorsOfProgramsThatSave(t *testing.T) {
	var refuses atomic.Bool
	files := map[string]string{"a.txt": "a", "b.txt": "b", "docs/": "", "docs/x.txt": "x"}
	d := newDriven(t, testssh.Config{Links: testssh.Honest, OnCommand: func(method, _, _ string, do func() error) error {
		if refuses.Load() && method != "Setstat" {
			return sftp.ErrSSHFxPermissionDenied
		}
		return do()
	}}, map[string]string{"a.txt": "a", "b.txt": "b", "docs/x.txt": "x"})
	empty := t.TempDir()
	tries := func(when, says string) {
		t.Helper()
		for _, c := range []struct {
			line  []string
			hides bool // it does not say it with its code
		}{
			{[]string{"cmd", "/c", "del", d.at + "a.txt"}, true}, {[]string{"cmd", "/c", "move", "/y", d.at + "a.txt", d.at + "b.txt"}, false}, {[]string{"cmd", "/c", "ren", d.at + "a.txt", "c.txt"}, false},
			{[]string{"cmd", "/c", "md", d.at + "new"}, false}, {[]string{"cmd", "/c", "rmdir", "/s", "/q", d.at + "docs"}, true}, {[]string{"robocopy", empty, d.at + "docs", "/MIR", "/R:0", "/NJH", "/NJS"}, true},
			{[]string{"powershell", "-NoProfile", "-c", "Remove-Item " + d.at + "a.txt"}, false}, {[]string{"python", "-c", "import os; os.remove(r'" + d.at + "a.txt')"}, false},
		} {
			said, code := run(t, c.line[0], c.line[1:]...)
			isOwn := c.line[0] == "powershell" && strings.Contains(said, "does not exist") // which it says of every folder of the network that is away
			if calls := d.asked(); !strings.Contains(said, says) && !isOwn || code == 0 && !c.hides {
				t.Errorf("%s, %q ends with %d: %s\n%s", when, c.line, code, said, strings.Join(calls, "\n"))
			}
		}
		if got := filesIn(t, d.root); !maps.Equal(got, files) {
			t.Errorf("%s, the server has %q", when, got)
		}
	}
	refuses.Store(true)
	tries("while the server refuses it", "denied")
	refuses.Store(false)
	d.server.DropConnections()
	d.server.Close()
	os.Remove(d.at + "a.txt") // the first one finds out that the server is away
	tries("while the server is away", "network location cannot be reached")
}

// What a server cannot keep is an error where a person would count on it, and no copy ends with one because of the rest.
func TestWhatADriveDoesNotKeep(t *testing.T) {
	d := newDriven(t, testssh.Config{}, map[string]string{"a.txt": "a"})
	from := filepath.Join(t.TempDir(), "from")
	if err := os.Mkdir(from, 0o700); err != nil {
		t.Fatal(err)
	}
	loaded := filepath.Join(from, "loaded.txt") // as a browser leaves it
	for name, text := range map[string]string{loaded: "loaded", loaded + ":Zone.Identifier": "[ZoneTransfer]\r\nZoneId=3\r\n"} {
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const refused = "The request is not supported"
	d.put("there/old.txt", "old", time.Now().Add(-time.Hour))
	for _, c := range []struct {
		line []string
		says string // nothing if it works
	}{
		{[]string{"icacls", d.at + "a.txt", "/grant", "*S-1-1-0:F"}, refused},
		{[]string{"icacls", d.at + "a.txt", "/inheritance:r"}, ""}, // which is so already
		// README.md says how that is: robocopy leaves a folder empty that it has made, and ends with 0. In one that is there, the files come whole, and it ends with 8.
		{[]string{"robocopy", from, d.at + "made", "/COPYALL", "/R:0", "/W:0", "/NJH", "/NJS"}, refused},
		{[]string{"robocopy", from, d.at + "there", "/COPYALL", "/R:0", "/W:0", "/NJH", "/NJS"}, refused},
		{[]string{"cmd", "/c", "echo x> " + d.at + "a.txt:more"}, "syntax is incorrect"},
		{[]string{"cmd", "/c", "attrib", "+r", "+h", d.at + "a.txt"}, ""},
		{[]string{"cmd", "/c", "copy", loaded, d.at + "copy.txt"}, ""},
		{[]string{"robocopy", from, d.at + "robocopy", "/R:0", "/W:0", "/NJH", "/NJS"}, ""},
		{[]string{"powershell", "-NoProfile", "-c", "$ErrorActionPreference = 'Stop'; Copy-Item '" + loaded + "' " + d.at + "powershell.txt"}, ""},
	} {
		said, code := run(t, c.line[0], c.line[1:]...)
		if isFine := code == 0 || c.line[0] == "robocopy" && code < 8; !strings.Contains(said, c.says) || c.says == "" && !isFine {
			t.Errorf("%q ends with %d: %s\n%s", c.line, code, said, strings.Join(d.asked(), "\n"))
		}
		d.asked()
	}
	left := d.to.sent(t)
	got := filesIn(t, d.root)
	want := map[string]string{"a.txt": "a", "copy.txt": "loaded", "robocopy/": "", "robocopy/loaded.txt": "loaded", "powershell.txt": "loaded",
		"made/": "", "there/": "", "there/old.txt": "old", "there/loaded.txt": "loaded"}
	if !maps.Equal(got, want) || len(left) > 0 {
		t.Errorf("the server has %q, want %q, and the list %+v", got, want, left)
	}
}

// Another user of the computer changes nothing, also if he is an administrator whose program uses the rights with which backups come back.
func TestAnotherUserSavesNothing(t *testing.T) {
	const name, password = "fb-stranger2", "Fb-7-strange"
	d := newDriven(t, testssh.Config{}, map[string]string{"a.txt": "a", "docs/x.txt": "x"})
	if text, code := run(t, "net", "user", name, password, "/add"); code != 0 {
		t.Skipf("nobody can make a user here: %s", text)
	}
	t.Cleanup(func() { exec.Command("net", "user", name, "/delete").Run() })
	run(t, "net", "localgroup", "Administrators", name, "/add")
	at := d.share + `\`
	asUser(t, name, password, func() {
		for what, err := range map[string]error{
			"a new file": os.WriteFile(at+"new.txt", []byte("theirs"), 0o600), "a file": os.WriteFile(at+"a.txt", []byte("theirs"), 0o600), "a folder": os.Mkdir(at+"new", 0o700),
			"a deletion": os.Remove(at + "a.txt"), "a rename": os.Rename(at+"a.txt", at+"b.txt"), "a time": os.Chtimes(at+"a.txt", time.Now(), time.Now()),
			"the rights for backups": func() error {
				if err := enable("SeBackupPrivilege", "SeRestorePrivilege"); err != nil {
					t.Log(err)
				}
				h, err := windows.CreateFile(windows.StringToUTF16Ptr(at+"backup.txt"), windows.GENERIC_WRITE, 0, nil, windows.CREATE_ALWAYS, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
				if err == nil {
					windows.CloseHandle(h)
				}
				return err
			}(),
		} {
			if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
				t.Errorf("%s of another user: %v", what, err)
			}
		}
	})
	if left := d.to.sent(t); len(left) > 0 {
		t.Errorf("not sent: %+v", left)
	}
	if got := filesIn(t, d.root); !maps.Equal(got, map[string]string{"a.txt": "a", "docs/": "", "docs/x.txt": "x"}) {
		t.Errorf("the server has %q", got)
	}
}

// enable switches rights on that this thread has and does not use.
func enable(names ...string) error {
	var token windows.Token
	if err := windows.OpenThreadToken(windows.CurrentThread(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, true, &token); err != nil {
		return err
	}
	defer token.Close()
	for _, name := range names {
		on := windows.Tokenprivileges{PrivilegeCount: 1}
		on.Privileges[0].Attributes = windows.SE_PRIVILEGE_ENABLED
		if err := windows.LookupPrivilegeValue(nil, windows.StringToUTF16Ptr(name), &on.Privileges[0].Luid); err != nil {
			return err
		}
		if err := windows.AdjustTokenPrivileges(token, false, &on, 0, nil, nil); err != nil {
			return err
		}
	}
	return nil
}
