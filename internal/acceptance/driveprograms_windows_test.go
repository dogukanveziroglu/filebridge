package acceptance

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// treeOf is what a program finds in a folder afterwards: the files with their content, and their times if they are old.
func treeOf(t *testing.T, root string) map[string]string {
	t.Helper()
	all := map[string]string{}
	err := filepath.WalkDir(root, func(at string, d fs.DirEntry, err error) error {
		if err != nil || at == root {
			return err
		}
		name, _ := filepath.Rel(root, at)
		if d.IsDir() {
			all[name+`\`] = ""
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		text, err := os.ReadFile(at)
		if err != nil {
			return err
		}
		if len(text) > 200 {
			text = fmt.Appendf(nil, "%d bytes, %x", len(text), sumOf(text))
		}
		all[name] = string(text) + timeOf(info.ModTime())
		return nil
	})
	if err != nil {
		t.Errorf("%s: %v", root, err)
	}
	return all
}

func timeOf(at time.Time) string {
	if time.Since(at) < 10*time.Minute {
		return " now"
	}
	return at.UTC().Format(" 2006-01-02 15:04:05")
}

// programsThatSave save in the folder %1, and know nothing of filebridge. %2 has files to copy. Each says and leaves the same as in a folder on a disk, also the
// second time, when the server has its files.
var programsThatSave = map[string]string{
	"copy.cmd": `copy /y "%~2\letter.txt" "%~1\a.txt" & copy /y "%~2\large.bin" "%~1\a.txt" & copy /y "%~1\a.txt" "%~1\b.txt" & copy /y /b "%~1\b.txt"+"%~2\letter.txt" "%~1\c.txt"
echo one>"%~1\d.txt"
echo two>>"%~1\d.txt"
type "%~1\d.txt"
(echo a & echo b & type "%~2\letter.txt")>"%~1\e.txt"
type nul>"%~1\empty.txt"
dir /b "%~1"`,
	"move.cmd": `echo 1 >"%~1\1.txt"
echo 2 >"%~1\2.txt"
move /y "%~1\1.txt" "%~1\2.txt"
ren "%~1\2.txt" Two.txt
ren "%~1\Two.txt" TWO.txt
copy /y "%~2\letter.txt" "%TEMP%\moved.txt" >nul
move /y "%TEMP%\moved.txt" "%~1\TWO.txt"
if exist "%~1\papers" rmdir /s /q "%~1\papers"
md "%~1\docs\deep"
echo x >"%~1\docs\deep\x.txt"
move /y "%~1\docs" "%~1\papers"
del "%~1\none.txt"
echo gone >"%~1\gone.txt"
del "%~1\gone.txt"
rmdir "%~1\papers"
echo %errorlevel%
dir /b /s "%~1\papers"`,
	"robocopy.cmd": `robocopy "%~2" "%~1" /MIR /R:0 /W:0 /NP /NDL /NJH /NJS
echo %errorlevel%
robocopy "%~2" "%~1" /MIR /R:0 /W:0 /NP /NDL /NJH /NJS
echo %errorlevel%
echo more>"%~1\tree\more.txt"
del "%~1\letter.txt"
robocopy "%~2" "%~1" /MIR /R:0 /W:0 /NP /NDL /NJH /NJS
echo %errorlevel%
robocopy "%~2" "%~1" letter.txt /IS /IT /COPY:DAT /J /R:0 /W:0 /NP /NDL /NJH /NJS /NFL
echo %errorlevel%`,
	"xcopy.cmd": `xcopy "%~2\*" "%~1" /E /H /I /Y /K /Q
echo %errorlevel%
xcopy "%~2\*" "%~1" /E /D /I /Y /Q
echo %errorlevel%
attrib +r "%~1\letter.txt"
attrib -r "%~1\letter.txt"
echo %errorlevel%`,
	"powershell.ps1": `param($M, $S)
$ErrorActionPreference = "Stop"
Set-Content "$M\a.txt" "one"; Add-Content "$M\a.txt" "two"; "three" >> "$M\a16.txt"; "four" > "$M\b.txt"
"five" | Out-File -Encoding ascii "$M\b.txt"
Copy-Item "$S\letter.txt" "$M\c.txt"; Copy-Item -Recurse -Force "$S\tree" "$M\"
Move-Item -Force "$M\c.txt" "$M\a.txt"; Rename-Item "$M\b.txt" "B2.txt" ; Move-Item -Force "$M\B2.txt" "$M\b.txt"
New-Item -ItemType Directory -Force "$M\new" | Out-Null; New-Item -ItemType File -Force "$M\new\f" | Out-Null
(Get-Item "$M\new\f").LastWriteTimeUtc = [DateTime]"2020-02-03T04:05:06Z"
Set-Content "$M\gone.txt" "x"; Remove-Item "$M\gone.txt"; Remove-Item -Recurse "$M\tree"
[IO.File]::WriteAllText("$M\net.txt", "net"); [IO.File]::AppendAllText("$M\net.txt", " more")
[IO.File]::WriteAllText("$M\next.txt", "next"); [IO.File]::Replace("$M\next.txt", "$M\net.txt", "$M\net.bak")
$f = [IO.File]::Open("$M\open.bin", "Create", "ReadWrite", "None"); $f.SetLength(100000); $f.Write((New-Object byte[] 10), 0, 10); $f.Flush($true)
try { [IO.File]::ReadAllText("$M\open.bin") } catch { "locked: " + $_.Exception.InnerException.HResult }
$f.Close()
Get-ChildItem -Recurse -Name $M | Sort-Object`,
	"python.py": `
import ctypes, mmap, os, shutil, sys, tempfile
M, S = sys.argv[1:]
os.chdir(M)
open('a', 'w').write('first'); open('a', 'w').write('second')
with open('a.tmp', 'w') as f: f.write('third'); f.flush(); os.fsync(f.fileno())
os.replace('a.tmp', 'a')
with open('a', 'r+') as f: f.seek(2); f.write('X'); f.seek(0); print(f.read())
with open('a', 'ab') as f: f.write(b' and'); f.write(b' more')
with open('m', 'wb') as f: f.write(b'.' * 10000)
with open('m', 'r+b') as f, mmap.mmap(f.fileno(), 0) as m: m[5000:5005] = b'mmmmm'
print(open('m', 'rb').read()[4998:5007], os.path.getsize('m'))
with open('m', 'r+b') as f, mmap.mmap(f.fileno(), 20000) as m: m[15000:15005] = b'nnnnn'; m.flush()
print(open('m', 'rb').read()[14998:15007], os.path.getsize('m'))
with open('t', 'wb') as f: f.write(b'0123456789'); f.truncate(4)
os.truncate('t', 8); print(open('t', 'rb').read())
with tempfile.NamedTemporaryFile(dir='.', delete=True) as f: f.write(b'x'); f.flush(); print(len(os.listdir('.')))
shutil.copy2(os.path.join(S, 'letter.txt'), 'c'); print(int(os.stat('c').st_mtime))
shutil.copytree(os.path.join(S, 'tree'), 'tree', dirs_exist_ok=True); shutil.rmtree('tree')
for how in ('x', 'w'):
    try: open('c', how).close(); print('fine')
    except OSError as e: print(e.winerror, e.strerror)
f = open('gone', 'w'); f.write('x')
try: os.remove('gone'); print('fine')
except OSError as e: print(e.winerror)
f.close(); os.remove('gone')
try: os.rename('a', 'c')
except OSError as e: print(e.winerror)
try: os.rmdir('none')
except OSError as e: print(e.winerror)
os.makedirs('d/e', exist_ok=True); open('d/e/f', 'w').close()
try: os.rmdir('d')
except OSError as e: print(e.winerror)
print(sorted(os.listdir('.')))`,
	"replacefile.py": `
import ctypes, sys
from ctypes import wintypes
M = sys.argv[1]
k = ctypes.WinDLL('kernel32', use_last_error=True)
for flags in (0, 2, 4):
    open(M + r'\letter.docx', 'w').write('old %d' % flags); open(M + r'\~WRD0001.tmp', 'w').write('new %d' % flags)
    isDone = k.ReplaceFileW(M + r'\letter.docx', M + r'\~WRD0001.tmp', M + r'\~WRL0001.tmp', flags, None, None)
    print(flags, isDone or ctypes.get_last_error(), open(M + r'\letter.docx').read(), open(M + r'\~WRL0001.tmp').read())
    print(k.DeleteFileW(M + r'\~WRL0001.tmp'))`,
	"sqlite.py": `
import os, sqlite3, sys
os.chdir(sys.argv[1])
for how in ('delete', 'wal', 'truncate'):
    c = sqlite3.connect('db'); print(c.execute('pragma journal_mode=' + how).fetchone()); c.execute('create table if not exists t (a)'); c.execute('delete from t')
    for i in range(10): c.execute('insert into t values (?)', (i,)); c.commit()
    other = sqlite3.connect('db'); print(other.execute('select count(*), sum(a) from t').fetchone(), c.execute('pragma integrity_check').fetchone()); other.close(); c.close()
os.remove('db'); print(os.listdir('.'))`,
	"git.cmd": `cd /d "%~1"
set GIT_CONFIG_NOSYSTEM=1
set GIT_CONFIG_COUNT=2
set GIT_CONFIG_KEY_0=safe.directory
set GIT_CONFIG_VALUE_0=*
set GIT_CONFIG_KEY_1=core.autocrlf
set GIT_CONFIG_VALUE_1=false
if exist .git rmdir /s /q .git
if exist f del f
git init -q . 2>&1
for %%i in (1 2 3) do (echo %%i>>f& git add f& git -c user.name=ada -c user.email=ada@example.org commit -qm "number %%i") 2>&1
git gc -q 2>&1
git log --format=%%s
git checkout -q HEAD~1 2>&1
type f
git checkout -q - 2>&1
git status --short
git fsck 2>&1
rmdir /s /q .git
echo %errorlevel%`,
	"tar.cmd": `C:\Windows\System32\tar.exe -C "%~2" -cf "%~1\all.tar" tree letter.txt
C:\Windows\System32\tar.exe -C "%~1" -xf "%~1\all.tar"
echo %errorlevel%
dir /b /s "%~1\tree"
rmdir /s /q "%~1\tree"
del "%~1\all.tar"`,
	"7z.cmd": `7z a -bso0 -bsp0 "%~1\all.7z" "%~2\*"
echo %errorlevel%
7z x -y -bso0 -bsp0 "-o%~1\out" "%~1\all.7z"
echo %errorlevel%
7z u -bso0 -bsp0 "%~1\all.7z" "%~2\letter.txt"
echo %errorlevel%
del "%~1\all.7z"`,
	"explorer.ps1": `param($M, $S)
$shell = New-Object -ComObject Shell.Application
$to = $shell.NameSpace($M)
$no = 0x4 + 0x10 + 0x400 + 0x200
$to.CopyHere("$S\letter.txt", $no); $to.CopyHere("$S\tree", $no); $to.CopyHere("$S\large.bin", $no)
for ($i = 0; $i -lt 100 -and (Get-ChildItem -Recurse -File $M).Count -lt 5; $i++) { Start-Sleep -Milliseconds 100 }
Start-Sleep -Milliseconds 500
$to.NewFolder("New folder"); ($to.ParseName("New folder")).Name = "mine"
($to.ParseName("letter.txt")).Name = "renamed"
$renamed = (Get-ChildItem "$M\renamed*").Name
$shell.NameSpace("$M\mine").MoveHere("$M\$renamed", $no)
for ($i = 0; $i -lt 100 -and !(Test-Path "$M\mine\$renamed"); $i++) { Start-Sleep -Milliseconds 100 }
Add-Type -AssemblyName Microsoft.VisualBasic
[Microsoft.VisualBasic.FileIO.FileSystem]::DeleteFile("$M\large.bin", "OnlyErrorDialogs", "DeletePermanently")
[Microsoft.VisualBasic.FileIO.FileSystem]::DeleteDirectory("$M\tree", "OnlyErrorDialogs", "DeletePermanently")
Get-ChildItem -Recurse -Name $M | Sort-Object
[Microsoft.VisualBasic.FileIO.FileSystem]::DeleteDirectory("$M\mine", "OnlyErrorDialogs", "DeletePermanently")`,
	"richtext.ps1": `param($M, $S)
Add-Type -AssemblyName System.Windows.Forms
$box = New-Object System.Windows.Forms.RichTextBox; $box.Text = "Dear Ada"; $box.SaveFile("$M\letter.rtf"); $box.LoadFile("$M\letter.rtf"); $box.AppendText(", hello"); $box.SaveFile("$M\letter.rtf")
$box.LoadFile("$M\letter.rtf"); $box.Text`,
}

func sumOf(text []byte) (sum uint32) {
	for _, b := range text {
		sum = sum*31 + uint32(b)
	}
	return sum
}

// toCopy is a folder with files that programs copy.
func toCopy(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	at := time.Date(2021, 6, 7, 8, 9, 10, 0, time.UTC)
	for name, text := range map[string]string{"letter.txt": "Dear Ada\r\n", "large.bin": strings.Repeat("0123456789abcde\n", 5<<20/16), `tree\one`: "1", `tree\two\three`: "3"} {
		full := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(full, at, at); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// inFolder starts a program in a folder, and returns what it says, without the names of the folders.
func inFolder(t *testing.T, script, folder, from string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second) // some ask a person if something is in their way
	defer cancel()
	c := exec.CommandContext(ctx, script, folder, from)
	switch filepath.Ext(script) {
	case ".cmd":
		c = exec.CommandContext(ctx, "cmd", "/d", "/c", script, folder, from)
	case ".ps1":
		c = exec.CommandContext(ctx, "powershell", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", script, folder, from)
	case ".py":
		c = exec.CommandContext(ctx, "python", script, folder, from)
	}
	c.WaitDelay = 5 * time.Second
	out, _ := c.CombinedOutput()
	text := string(out)
	for from, to := range map[string]string{folder: "FOLDER", from: "SOURCE", script: "SCRIPT"} {
		text = strings.ReplaceAll(text, from, to)
	}
	return fmt.Sprintf("%s\nexit %d", strings.TrimSpace(text), c.ProcessState.ExitCode())
}

// Programs that know nothing of filebridge save on the drive of a server as on a disk: they say the same, they find the same afterwards, with the same times, and
// the server gets the same. That holds for new files, and when the server has the files already.
func TestSavingOnADrive(t *testing.T) {
	needDrives(t)
	from := toCopy(t)
	old := time.Date(2021, 1, 1, 1, 1, 1, 0, time.UTC)
	put := func(folder string) {
		t.Helper()
		at := filepath.Join(folder, "there.txt")
		if err := errors.Join(os.MkdirAll(folder, 0o700), os.WriteFile(at, []byte("there"), 0o600), os.Chtimes(at, old, old)); err != nil {
			t.Fatal(err)
		}
	}
	for what, isEncrypted := range map[string]bool{"SFTP": false, "an encrypted folder": true} {
		t.Run(what, func(t *testing.T) {
			e := start(t)
			dir, disk := t.TempDir(), t.TempDir()
			id := onDisk(e, dir)
			if isEncrypted {
				id = e.create(wire.NewConnection{Label: "hidden", Type: "crypt", MakePassword: true, BuildsOn: []wire.Reference{{Connection: id}}})
			}
			e.mounted(id+":", "S:", "--write")
			for round, when := range []string{"new files", "when the server has them"} {
				for _, name := range slices.Sorted(maps.Keys(programsThatSave)) {
					if isEncrypted && !slices.Contains([]string{"python.py", "robocopy.cmd", "git.cmd", "replacefile.py"}, name) {
						continue // the front does not know what is behind the core
					}
					script := filepath.Join(t.TempDir(), name)
					if err := os.WriteFile(script, []byte(strings.ReplaceAll(programsThatSave[name], "\n", "\r\n")), 0o600); err != nil {
						t.Fatal(err)
					}
					here, there := `S:\`+name, filepath.Join(disk, name)
					if round == 0 {
						put(here)
						put(there)
					}
					want := inFolder(t, script, there, from)
					began := time.Now()
					got := inFolder(t, script, here, from)
					if t.Logf("%s, %s: %v", name, when, time.Since(began).Round(time.Millisecond)); got != want {
						t.Errorf("%s, %s, says\n%s\nand on a disk\n%s", name, when, got, want)
					}
					if here, there := treeOf(t, here), treeOf(t, there); !maps.Equal(here, there) {
						t.Errorf("%s, %s: there are\n%q\nand on a disk\n%q", name, when, here, there)
					}
				}
				if left := e.sent(); len(left) > 0 {
					t.Errorf("not sent: %+v", left)
				}
				if !isEncrypted {
					here := treeOf(t, dir)
					maps.DeleteFunc(here, func(name, _ string) bool { return strings.Contains(name, "filebridge-trash") })
					if there := treeOf(t, disk); !maps.Equal(here, there) {
						t.Errorf("%s: the server has\n%q\nand a disk\n%q", when, here, there)
					}
				}
			}
		})
	}
}
