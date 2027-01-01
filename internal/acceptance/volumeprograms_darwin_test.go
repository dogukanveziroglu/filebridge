package acceptance

import (
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
)

// savesDocuments saves as the programs of macOS do it that have documents: through a file or a folder beside the old one, which then gets its name.
const savesDocuments = `
import AppKit
let how = CommandLine.arguments[1], url = URL(fileURLWithPath: CommandLine.arguments[2])
final class Document: NSDocument {
  var text = ""
  override class var autosavesInPlace: Bool { how == "autosave" }
  override func data(ofType: String) throws -> Data { Data(text.utf8) }
  override func read(from data: Data, ofType: String) throws { text = String(decoding: data, as: UTF8.self) }
  override class func isNativeType(_ type: String) -> Bool { true }
  override func writableTypes(for: NSDocument.SaveOperationType) -> [String] { ["public.plain-text"] }
}
do {
  switch how {
  case "string": try "by a string\n".write(to: url, atomically: true, encoding: .utf8)
  case "data": try Data("by data\n".utf8).write(to: url, options: .atomic)
  case "replace":
    let files = FileManager.default
    let folder = try files.url(for: .itemReplacementDirectory, in: .userDomainMask, appropriateFor: url, create: true)
    let new = folder.appendingPathComponent(url.lastPathComponent)
    try "by a replacement\n".write(to: new, atomically: false, encoding: .utf8)
    _ = try files.replaceItemAt(url, withItemAt: new)
    try? files.removeItem(at: folder)
  default:
    NSApplication.shared.setActivationPolicy(.prohibited)
    let document = try Document(contentsOf: url, ofType: "public.plain-text")
    document.text += "by a document\n"
    document.updateChangeCount(.changeDone)
    document.save(to: url, ofType: "public.plain-text", for: .saveOperation) { error in
      print(error.map { "\($0)" } ?? "saved")
      DispatchQueue.main.asyncAfter(deadline: .now() + 2) { exit(0) } // it tidies up after that
    }
    RunLoop.main.run(until: Date(timeIntervalSinceNow: 60))
    print("no answer")
  }
} catch { print("\(error)") }
`

// programsOfMacOS are what only a Mac has. They say the same as on a disk of this Mac.
var programsOfMacOS = map[string]string{
	"ditto":   `ditto "$S/tree" t && ditto "$S/tagged" tagged && xattr -p user.note tagged && find . | grep -v '/\._' | sort`,
	"unzip":   `unzip -oq "$S/tree.zip" && find tree -type f | sort && cat tree/two/three`,
	"xattr":   `echo a >a && xattr -w user.note hello a && xattr -p user.note a && mv a b && xattr -p user.note b && cp -p b c && xattr -p user.note c && cat c && xattr -d user.note b && xattr b; rm b c && ls`,
	"ed":      `printf 'a\none\n.\nw f\nq\n' | ed -s; printf '1s/one/two/\nw\nq\n' | ed -s f; cat f`,
	"nano":    `echo one >f; perl -e 'exit 0'; perl -pi -e 's/one/two/' f; cat f; perl -pi.old -e 's/two/three/' f; cat f f.old; ls`,
	"vim":     `for i in 1 2 3; do echo "$i" >f; for how in "backup writebackup" "nobackup nowritebackup"; do vim -N -es -i NONE -c "set swapfile $how" -c 'normal ggIhello ' -c wq f; cat f; done; done; ls`,
	"open":    `echo old >a; echo new >b; exec 3<a 4>>a; mv b a; cat <&3; echo late >&4; cat a; rm a; exec 3<&- 4>&-; ls`,
	"deleted": `echo one >a; exec 3<>a; rm a; echo two >&3; cat <&3; ls; exec 3>&-; ls; echo again >a; cat a`,
	"moved":   `mkdir -p x/y; exec 3>x/y/f; echo one >&3; mv x/y z; echo two >&3; mv z/f g; echo three >&3; exec 3>&-; cat g; find . | sort`,
	"chmod":   `echo a >a; chmod 640 a; stat -c %a a; echo b >b; chmod 600 a b; stat -c '%n %a' a b; chmod u+w,go= a && cat a b`,
	"links":   `echo a >a; mkdir -p d; cp a d/a; mv d/a a; cat a; rmdir d; ls`,
	"python": `python3 -c '
import fcntl, os
with open("f", "wb", 0) as f:
    f.write(b"one"); fcntl.fcntl(f, 51); f.write(b"two"); os.fsync(f.fileno())
fd = os.open("s", os.O_CREAT | os.O_WRONLY | os.O_SYNC, 0o644); os.write(fd, b"sync"); os.write(fd, b"sync"); os.close(fd)
os.truncate("f", 2); os.truncate("f", 5); print(open("f", "rb").read(), open("s").read())
try: os.close(os.open("s", os.O_CREAT | os.O_EXCL | os.O_WRONLY))
except OSError as e: print(e.strerror)
os.makedirs("a/b", exist_ok=True); os.replace("f", "a/b/f"); os.rename("a", "c"); print(sorted(os.listdir("c/b")), open("c/b/f", "rb").read())'`,
	"string":   `echo old >doc; "$S/save" string "$PWD/doc"; cat doc; ls`,
	"data":     `echo old >doc; "$S/save" data "$PWD/doc"; cat doc; ls`,
	"replace":  `echo old >doc; "$S/save" replace "$PWD/doc"; cat doc; ls`,
	"document": `echo old >doc; "$S/save" document "$PWD/doc"; cat doc; ls`,
	"autosave": `echo old >doc; "$S/save" autosave "$PWD/doc"; cat doc`,
}

// Programs of macOS save in the folder of a server as on a disk, and nobody at the server finds what the system keeps for itself beside the files.
func TestVolumeWithProgramsOfMacOS(t *testing.T) {
	e, _ := startAtHome(t)
	dir, disk, source := t.TempDir(), t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "save.swift"), []byte(savesDocuments), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("/usr/bin/swiftc", "-o", filepath.Join(source, "save"), filepath.Join(source, "save.swift")).CombinedOutput(); err != nil {
		t.Fatalf("swiftc: %v: %s", err, out)
	}
	v := e.mounted(e.addTrustedWith(testssh.Start(t, testssh.Config{Dir: dir}).Options()), "--name", "NAS", "--write")
	onDisk := v
	onDisk.Place = disk
	source += "/"
	sh(t, onDisk, `cd "$1" && mkdir -p tree/two && echo 1 >tree/one && echo 3 >tree/two/three && zip -qr tree.zip tree && echo tagged >tagged && xattr -w user.note hello tagged`, source)
	for name, script := range programsOfMacOS {
		t.Run(name, func(t *testing.T) {
			script := `exec 2>&1; S="$1"; mkdir -p "$M/` + name + `" && cd "$M/` + name + `" && ` + script
			for _, when := range []string{"new files", "once more"} {
				if got, want := sh(t, v, script, source), sh(t, onDisk, script, source); got != want {
					t.Errorf("%s, %s:\n%s\nand on a disk:\n%s", name, when, got, want)
				}
			}
		})
	}
	if left := e.sent(); len(left) > 0 {
		t.Errorf("not sent: %+v", left)
	}
	atServer := texts(t, dir)
	for path, text := range atServer { // of "open": what a program writes into a file that was replaced is not lost, as on Linux
		if strings.HasPrefix(path, "open/a (conflict ") && text == "old\nlate\n" {
			delete(atServer, path)
		}
	}
	compareTrees(t, "the server", atServer, texts(t, disk))
	for _, name := range []string{"a", "b"} {
		if info, err := os.Stat(filepath.Join(dir, "chmod", name)); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("at the server, %s has the mode %v, %v", name, info, err)
		}
	}
	for path := range atServer {
		if name := filepath.Base(path); strings.HasPrefix(name, "._") || strings.HasPrefix(name, ".nfs.") || name == ".DS_Store" || strings.Contains(name, "conflict") {
			t.Errorf("the server has %s", path)
		}
	}
}

// Finder copies, renames, moves, replaces and deletes, also whole folders: into a folder of the volume, and out of it. For that, a program of root looks at each
// folder first.
func TestVolumeInFinder(t *testing.T) {
	e, _ := startAtHome(t)
	dir, source := t.TempDir(), t.TempDir()
	v := e.mounted(e.addTrustedWith(testssh.Start(t, testssh.Config{Dir: dir}).Options()), "--name", "NAS", "--write")
	put(t, source, map[string]string{"letter": "Dear Ada\n", "tree/one": "1\n", "tree/two/three": strings.Repeat("3\n", 100_000)})
	finder := func(what string) string {
		t.Helper()
		out, err := exec.Command("/usr/bin/osascript", "-e", "with timeout of 60 seconds", "-e", `tell application "Finder" to `+what, "-e", "end timeout").CombinedOutput()
		if err != nil {
			t.Errorf("%s: %v: %s", what, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if name := finder(`get displayed name of disk "NAS"`); name != "NAS" { // in the title of its window
		t.Errorf("the disk is called %q", name)
	}
	file := func(path string) string { return `(POSIX file "` + path + `" as alias)` }
	finder("duplicate " + file(source+"/letter") + " to " + file(v.Place))
	finder("duplicate " + file(source+"/tree") + " to " + file(v.Place))
	finder("make new folder at " + file(v.Place) + ` with properties {name:"new"}`)
	finder("move " + file(v.Place+"/letter") + " to " + file(v.Place+"/new"))
	finder("set name of " + file(v.Place+"/new/letter") + ` to "for Ada"`)
	finder("duplicate " + file(source+"/letter") + " to " + file(v.Place) + " with replacing")
	finder("duplicate " + file(source+"/tree") + " to " + file(v.Place+"/new"))
	finder("set name of " + file(v.Place+"/new/tree") + ` to "trees"`)
	back := t.TempDir()
	finder("duplicate " + file(v.Place+"/new/trees") + " to " + file(back))
	if left := e.sent(); len(left) > 0 { // what is deleted before that is in no trash
		t.Errorf("not sent before the deletion: %+v", left)
	}
	finder("delete " + file(v.Place+"/tree"))
	if left := e.sent(); len(left) > 0 {
		t.Errorf("not sent: %+v", left)
	}
	three := strings.Repeat("3\n", 100_000)
	compareTrees(t, "the server", texts(t, dir), map[string]string{
		"letter": "Dear Ada\n", "new/": "", "new/for Ada": "Dear Ada\n", "new/trees/": "", "new/trees/one": "1\n", "new/trees/two/": "", "new/trees/two/three": three,
	})
	copied := texts(t, back)
	maps.DeleteFunc(copied, func(name, _ string) bool { return strings.HasSuffix(name, ".DS_Store") }) // of Finder itself
	compareTrees(t, "the copy", copied, map[string]string{"trees/": "", "trees/one": "1\n", "trees/two/": "", "trees/two/three": three})
	if trash, _, _ := e.run("", "trash"); !strings.Contains(trash, "tree/two/three") {
		t.Errorf("what Finder has deleted is not in the trash: %s", trash)
	}
}

// A program that thinks before it writes, or in the middle, has the file open. So nothing of it is sent, however long that takes.
func TestVolumeWithAProgramThatThinks(t *testing.T) {
	e, _ := startAtHome(t)
	dir := t.TempDir()
	put(t, dir, map[string]string{"good": "the good one\n"})
	v := e.mounted(e.addTrustedWith(testssh.Start(t, testssh.Config{Dir: dir}).Options()), "--name", "NAS", "--write")
	c := programAt(v, `cd "$M"; { sleep 15; echo half; sleep 15; echo whole; } >good`)
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- c.Wait() }()
	for isRunning := true; isRunning; {
		select {
		case err := <-ended:
			if isRunning = false; err != nil {
				t.Error(err)
			}
		case <-time.After(200 * time.Millisecond):
			if got := readFile(t, filepath.Join(dir, "good")); got != "the good one\n" && got != "half\nwhole\n" {
				t.Fatalf("the server has %q", got)
			}
		}
	}
	began := time.Now()
	if left := e.sent(); len(left) > 0 {
		t.Errorf("not sent: %+v", left)
	}
	if got := readFile(t, filepath.Join(dir, "good")); got != "half\nwhole\n" {
		t.Errorf("the server has %q", got)
	}
	t.Logf("%v after the end of the program, the server has it", time.Since(began))
}

// The shell opens the file, and the program that writes into it is one of root. Nobody can look into that, and it writes with a pause. The server never gets the
// first half for all of it.
func TestVolumeWithAProgramOfRoot(t *testing.T) {
	if out, err := exec.Command("sudo", "-n", "true").CombinedOutput(); err != nil {
		t.Skipf("nobody can be root here without a password: %s", out)
	}
	e, _ := startAtHome(t)
	dir := t.TempDir()
	put(t, dir, map[string]string{"good": "the good one\n"})
	v := e.mounted(e.addTrustedWith(testssh.Start(t, testssh.Config{Dir: dir}).Options()), "--name", "NAS", "--write")
	c := programAt(v, `cd "$M"; sudo -n sh -c 'echo half; sync; sleep 12; echo whole' >good; :`)
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- c.Wait() }()
	for isRunning := true; isRunning; {
		select {
		case err := <-ended:
			if isRunning = false; err != nil {
				t.Error(err)
			}
		case <-time.After(200 * time.Millisecond):
			if got := readFile(t, filepath.Join(dir, "good")); got != "the good one\n" && got != "half\nwhole\n" {
				t.Fatalf("the server has %q", got)
			}
		}
	}
	if left := e.sent(); len(left) > 0 {
		t.Errorf("not sent: %+v", left)
	}
	if got := readFile(t, filepath.Join(dir, "good")); got != "half\nwhole\n" {
		t.Errorf("the server has %q", got)
	}
}

// How long it takes, for the log.
func TestVolumeSpeedOnAMac(t *testing.T) {
	e, _ := startAtHome(t)
	dir, source := t.TempDir(), t.TempDir()
	v := e.mounted(e.addTrustedWith(testssh.Start(t, testssh.Config{Dir: dir}).Options()), "--name", "NAS", "--write")
	sh(t, v, `cd "$1" && dd if=/dev/urandom of=large bs=1024k count=64 2>/dev/null && mkdir many && for i in $(seq 300); do echo $i >many/$i; done`, source)
	for _, line := range []string{`cp "$1/large" "$M/"`, `cat "$1/large" >"$M/large2"`, `cp -R "$1/many" "$M/"`, `tar -C "$1" -cf - many | tar -C "$M" -xf -`, `echo more >>"$M/large"`, `ls -l "$M/many" | wc -l`,
		`rm -r "$M/many"`, `cat "$M/large" | shasum`} {
		began := time.Now()
		sh(t, v, line, source)
		t.Logf("%s: %v", line, time.Since(began).Round(time.Millisecond))
	}
	if left := e.sent(); len(left) > 0 {
		t.Errorf("not sent: %+v", left)
	}
	if err := errors.Join(sameFiles(filepath.Join(source, "large"), filepath.Join(dir, "large2"))); err != nil {
		t.Error(err)
	}
}

func sameFiles(a, b string) error {
	out, err := exec.Command("/usr/bin/cmp", a, b).CombinedOutput()
	if err != nil {
		return errors.New(string(out))
	}
	return nil
}
