//go:build unix

package acceptance

import (
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
)

// linked is a server whose folder project is shown, with writing. In it, data is a link to srv/photos, outside of the volume.
func linked(t *testing.T) (e *engine, dir string, run func(script string) (string, bool)) {
	t.Helper()
	e, home := startAtHome(t)
	dir = t.TempDir()
	made := `cd "$1"; mkdir -p project srv/photos/deep srv/empty; echo a >project/a.txt; for i in 1 2 3; do echo "photo $i" >srv/photos/$i.jpg; done; echo 4 >srv/photos/deep/4.jpg
		echo old >srv/config; ln -s "$1/srv/photos" project/data; ln -s ../srv/config project/config; ln -s ../srv/empty project/nothing; ln -s gone project/dead`
	if out, err := exec.Command("sh", "-c", made, "sh", dir).CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	options := testssh.Start(t, testssh.Config{Dir: dir}).Options()
	if program := openSSH(); program != "" {
		options = startDiskServer(t, dir, program).options()
	}
	if out, errOut, code := e.run("", "mount", e.addTrustedWith(options)+":project", "--name", "Project", "--write"); code != 0 {
		t.Fatal(out, errOut)
	}
	v := e.volumes()[0]
	scratch := t.TempDir()
	return e, dir, func(script string) (string, bool) {
		t.Helper()
		out := sh(t, v, `export S="$1" H="$2"; { `+script+`; } 2>&1; echo "ended with $?"`, scratch, home)
		return out, strings.HasSuffix(strings.TrimSpace(out), "ended with 0")
	}
}

// Programs that delete a folder, move it to a disk or mirror another one stop where a link at the server leads away. On a disk only the link
// would go. Nothing behind it may go, and they have to say that they have not done it.
func TestVolumeStopsAtLinks(t *testing.T) {
	t.Parallel()
	for name, script := range map[string]string{
		"rm":                            `rm -r "$M/data"`,
		"rm above it":                   `cd "$M/.." && rm -r Project/*`,
		"mv to a disk":                  `mv "$M/data" "$S/"`,
		"rsync --delete":                `mkdir -p "$S/new/data" && echo a >"$S/new/a.txt" && rsync -rt --delete "$S/new/" "$M/"`,
		"rsync that removes its source": `rsync -r --remove-source-files "$M/data" "$S/"`,
		"git clean":                     `cd "$M" && export HOME="$H" GIT_CONFIG_NOSYSTEM=1 && git init -q . && git -c safe.directory='*' clean -fdxq`,
		"python":                        `python3 -c 'import shutil, sys; shutil.rmtree(sys.argv[1])' "$M/data"`,
		"find":                          `find "$M" -name '*.jpg' -delete`,
		"find with rm":                  `find "$M" -name '*.jpg' -exec rm {} +`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := exec.LookPath(strings.Fields(strings.Replace(name, "python", "python3", 1))[0]); err != nil {
				t.Skip(err)
			}
			e, dir, run := linked(t)
			before := readFiles(t, filepath.Join(dir, "srv"))
			if out, isDone := run(script); isDone && !(isMac && strings.Contains(out, "not permitted")) { // find and rsync of macOS say it, and end with 0
				t.Errorf("it says that all of it is done:\n%s", out)
			}
			e.sent()
			after := readFiles(t, filepath.Join(dir, "srv"))
			if !maps.Equal(before, after) {
				t.Errorf("behind the link are %q, and before that %q", after, before)
			}
			if where, err := os.Readlink(filepath.Join(dir, "project", "data")); err != nil || !strings.HasSuffix(where, "/srv/photos") {
				t.Errorf("the link: %q, %v", where, err)
			}
			if v := e.volumes()[0]; !strings.Contains(strings.Join(v.Warnings, "\n"), "“data” is a link at the server") {
				t.Errorf("the user reads %q", v.Warnings)
			}
		})
	}
}

// What does no harm works with links as on a disk: a link itself goes or gets another name, and an editor or tar can work behind one. A program
// that saves in a link, or changes the permissions behind one, hears at once that it cannot.
func TestVolumeWithLinks(t *testing.T) {
	t.Parallel()
	e, dir, run := linked(t)
	at := func(path string) string {
		text, err := os.ReadFile(filepath.Join(dir, path))
		if err != nil {
			return "(nothing)"
		}
		return string(text)
	}
	// On a Mac a program hears of it when it closes the file, or when it renames another one over it. A shell does not look at the first one, nor sed at the second.
	for _, script := range []string{here(`echo more >>"$M/config"`, `echo more | cat >>"$M/config"`), `echo new >"$M/config"`, here(`sed -i s/old/new/ "$M/config"`, `echo x >"$M/y"; mv "$M/y" "$M/config"; e=$?; rm "$M/y"; (exit $e)`), `echo x >"$M/dead"`, `echo x >"$S/x"; cp "$S/x" "$M/config"`,
		`chmod -R go= "$M/data/"*`} {
		if out, isDone := run(script); isDone || !strings.Contains(out, "not permitted") {
			t.Errorf("%s: %s", script, out)
		}
	}
	for _, script := range []string{
		`cat "$M/config" "$M/data/1.jpg" >/dev/null`,
		`rm -r "$M/nothing"`,
		`echo new >"$M/data/new.jpg" && mv "$M/data/3.jpg" "$M/data/three.jpg" && sed -i s/photo/picture/ "$M/data/2.jpg"`,
		`mv "$M/config" "$M/config.old" && echo new >"$M/config" && rm "$M/config.old"`,
		// As vim with its default settings.
		`python3 -c '
import os, sys
path = sys.argv[1]
swap = open(path + ".swp", "x"); swap.write("swap"); swap.flush()
text = open(path).read()
os.rename(path, path + "~")
with open(path, "x") as f: f.write(text.replace("photo", "edited"))
os.unlink(path + "~")
swap.close(); os.unlink(path + ".swp")' "$M/data/1.jpg" && ls -a "$M/data" | grep '~\|swp'; test $? = 1`,
		// An archive with a folder that is only for its owner, which gets its permissions when all is in it.
		`mkdir -p "$S/box/in" && echo x >"$S/box/in/f" && chmod 700 "$S/box/in" && tar -C "$S" -cf - box | tar -C "$M/data" --no-same-owner -xpf -`,
		`mv "$M/data" "$M/pictures"`,
	} {
		if out, isDone := run(script); !isDone {
			t.Errorf("%s: %s", script, out)
		}
	}
	// A file manager has read the list, so it can be about to delete the folder.
	if out, isDone := run(`python3 -c '
import os, shutil, sys
shutil.copy(sys.argv[1] + "/2.jpg", sys.argv[1] + "/copy.jpg")
shutil.rmtree(sys.argv[1])' "$M/pictures"`); isDone || !strings.Contains(out, "not permitted") {
		t.Errorf("a file manager: %s", out)
	}
	if left := e.sent(); len(left) > 0 {
		t.Errorf("not sent: %+v", left)
	}
	for path, want := range map[string]string{"srv/config": "old\n", "project/config": "new\n", "srv/photos/new.jpg": "new\n", "srv/photos/three.jpg": "photo 3\n", "srv/photos/2.jpg": "picture 2\n",
		"srv/photos/1.jpg": "edited 1\n", "srv/photos/copy.jpg": "picture 2\n"} {
		if got := at(path); got != want {
			t.Errorf("%s has %q, want %q", path, got, want)
		}
	}
	for path, want := range map[string]fs.FileMode{"srv/photos/three.jpg": 0o644, "srv/photos/deep/4.jpg": 0o644, "srv/photos/box/in": 0o700} {
		if info, err := os.Stat(filepath.Join(dir, path)); err != nil || info.Mode().Perm() != want {
			t.Errorf("%s: %v, %v, want %v", path, info.Mode(), err, want)
		}
	}
	// Whoever works there all the time mounts the link by itself.
	if out, errOut, code := e.run("", "mount", e.volumes()[0].Connection+":project/pictures", "--name", "Pictures", "--write"); code != 0 {
		t.Fatal(out, errOut)
	}
	if out, isDone := run(`rm "$(dirname "$M")/Pictures/copy.jpg" && rm -r "$(dirname "$M")/Pictures/deep"`); !isDone || at("srv/photos/copy.jpg") != "(nothing)" {
		t.Errorf("in a folder of its own: %s", out)
	}
	if where, err := os.Readlink(filepath.Join(dir, "project", "pictures")); err != nil || !strings.HasSuffix(where, "/srv/photos") {
		t.Errorf("the link with its new name: %q, %v", where, err)
	}
	if info, err := os.Stat(filepath.Join(dir, "srv", "empty")); err != nil || !info.IsDir() {
		t.Errorf("the empty folder behind a link: %v", err)
	}
	if out, _, _ := e.run("", "unsent"); strings.Contains(out, "conflict") {
		t.Errorf("not sent: %s", out)
	}
	_ = filepath.WalkDir(dir, func(path string, _ fs.DirEntry, _ error) error {
		if strings.Contains(path, "conflict") {
			t.Errorf("there is a conflict: %s", path)
		}
		return nil
	})
}
