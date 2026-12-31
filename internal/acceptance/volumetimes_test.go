//go:build unix

package acceptance

import (
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// programsWithTimes give files another time when the server has them already, because they are slow or because they come later. $S has files to copy. They
// say the same as in a folder on a disk.
var programsWithTimes = map[string]string{
	"touch": `for time in '2001-02-03 04:05:06.7' '2002-03-04 05:06:07 UTC'; do touch -d "$time" old; stat -c '%s %y' old; rest; stat -c '%s %y' old; done; cat old`,
	"cp": here(`cat "$S/letter" >a; rest; cp -p --attributes-only "$S/letter" a; stat -c %y a; rest; cp -pu "$S/letter" a; stat -c %y a; cat a`,
		`cat "$S/letter" >a; rest; cp -p "$S/letter" a; stat -c %y a; rest; cp -pn "$S/letter" a; stat -c %y a; cat a`),
	"rsync": `rsync -rt "$S/tree/" t; rest; echo again; rsync -rti "$S/tree/" t | grep -v '^\.d'; cat "$S/letter" >t/letter; rest; rsync -tci "$S/letter" t/letter
		rest; echo "and once more"; rsync -ti "$S/letter" t/letter; for f in $(find t -type f | sort); do stat -c '%n %y' $f; done`,
	"tar": `tar -C "$S" -cf - tree letter | { dd bs=1 count=2000 2>/dev/null; rest; cat; } | tar --no-same-owner -xf -; for f in $(find tree letter -type f | sort); do stat -c '%n %Y' $f; done
		rest; touch letter; tar -C "$S" -cf - letter | tar --no-same-owner --keep-newer-files -xf - 2>/dev/null; cat letter`,
	"make": `printf 'out: in\n\tcp in out\n' >Makefile; echo 1 >in; make -s; rest; touch -d '2001-02-03' in; make -q && echo is new; touch in; make -q || echo is old
		rest; make -s; make -q && echo is new again; rest; touch -d '2001-02-03' out; make -q || echo is old; make -s; make -q && echo is new at last`,
	"python": `python3 -c '
import os, subprocess, time
def another(does):
    subprocess.run(["sh", "-c", does], check=True)
    time.sleep(float(os.environ["REST"]))
with open("a", "w") as f: f.write("first")
time.sleep(float(os.environ["REST"]))
os.utime("a", ns=(5, 1234567890123456789)); print(os.stat("a").st_mtime_ns)
with open("a") as f, open("old", "r+") as g:
    print(f.read(2), g.read(2))
    another("touch -d 2001-02-03T00:00:00 a old")
    os.utime(g.fileno(), (7, 1000000000)); print(os.fstat(g.fileno()).st_mtime, os.stat("old").st_mtime)
    f.seek(0); g.seek(0); print(f.read(), g.read()); g.seek(0); g.write("new")
text = open("a").read()
another("touch -d 2002-03-04T00:00:00 a")
open("a", "w").write(text + " and more"); print(open("a").read(), open("old").read())
time.sleep(float(os.environ["REST"]))
another("touch -d 2003-04-05T00:00:00 a; mv a b"); print(os.stat("b").st_mtime, open("b").read())
open("b", "a").write("!"); print(open("b").read())
'`,
}

// Programs set the time of files that the server has already, and find on it what they would find on a disk. Nobody gets a conflict because of that.
func TestVolumeWithTimes(t *testing.T) {
	t.Parallel()
	servers := map[string]func(t *testing.T, e *engine) (connection, root string){
		"SFTP": func(t *testing.T, e *engine) (string, string) {
			root := t.TempDir()
			return e.addTrustedWith(testssh.Start(t, testssh.Config{Dir: root}).Options()), root
		},
		"an encrypted folder": func(t *testing.T, e *engine) (string, string) {
			root := t.TempDir()
			return inEncryptedFolder(e, root), root
		},
	}
	for _, name := range []string{"Samba", "ProFTPD"} {
		servers[name] = func(_ *testing.T, e *engine) (string, string) {
			p := realServers[name].start(e)
			return p.connection, p.root
		}
	}
	for name, start := range servers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			from := t.TempDir()
			put(t, from, map[string]string{"letter": "Dear Ada\n", "tree/one": "1\n", "tree/two/three": strings.Repeat("3\n", 5000)})
			sh(t, wire.Volume{Place: from}, `touch -d '2004-05-06 07:08:09.123456789' "$M/letter" "$M/tree/one"`)
			e, _ := startAtHome(t)
			connection, root := start(t, e)
			disk := t.TempDir()
			for _, folder := range []string{root, disk} {
				for name := range programsWithTimes {
					put(t, folder, map[string]string{name + "/old": "of the server\n"})
				}
			}
			v := e.mounted(connection, "--name", "NAS", "--write")
			onDisk := v
			onDisk.Place = disk
			t.Run("programs", func(t *testing.T) {
				for name, script := range programsWithTimes {
					t.Run(name, func(t *testing.T) {
						t.Parallel()
						if _, err := exec.LookPath(strings.Replace(name, "python", "python3", 1)); err != nil {
							t.Skip(err)
						}
						script := `exec 2>&1; S="$1"; cd "$M/` + name + `"; rest() { sleep "$REST"; }; ` + script
						got, want := sh(t, v, "export REST=3; "+script, from), sh(t, onDisk, "export REST="+here("0", "1.1")+"; "+script, from)
						if isMac { // a Mac that stands still for a moment gets the time from the last list, and there only the second is right, see attrOfOld in the front
							got, want = belowASecond.ReplaceAllString(got, "$1"), belowASecond.ReplaceAllString(want, "$1")
						}
						if got != want {
							t.Errorf("%s\nsays: %s\nand on a disk: %s", script, got, want)
						}
					})
				}
			})
			if left := e.sent(); len(left) > 0 {
				t.Errorf("not sent: %+v", left)
			}
			compareTrees(t, "the server", texts(t, root), texts(t, disk))
		})
	}
}

// belowASecond is what a time since 1970 has after its seconds, as python prints it.
var belowASecond = regexp.MustCompile(`\b(\d{10})(\d{9}|\.\d+)\b`)

// Another WebDAV server cannot do it. A program hears that at once, and nothing else is wrong.
func TestVolumeWithTimesThatNoServerSets(t *testing.T) {
	t.Parallel()
	e, _ := startAtHome(t)
	root := t.TempDir()
	put(t, root, map[string]string{"a": "a\n"})
	v := e.mounted(e.add("webdav", "", map[string]string{"url": startDavServer(t, root).URL, "user": "me", "pass": "dav-pass-1"}), "--name", "NAS", "--write")
	out := sh(t, v, `exec 2>&1; cd "$M"; was=$(stat -c %y a); LC_ALL=C touch -d 2001-02-03 a; echo $?; [ "$was" = "$(stat -c %y a)" ] && cat a`)
	if !strings.Contains(out, "Operation not supported\n1\na\n") {
		t.Errorf("it says %s", out)
	}
}
