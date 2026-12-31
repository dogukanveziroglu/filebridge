package acceptance

import (
	"io/fs"
	"net/http"
	"os/exec"
	"path"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A disk gets into the trash together with the folder in which it is mounted, or it is mounted there later.
// A program that deletes the folder with everything in it also deletes everything on the disk.

// enter makes a program run in the world of another process, which the test has started.
func enter(pid int) func(c *exec.Cmd) {
	return func(c *exec.Cmd) {
		outer := exec.Command("nsenter", append([]string{"-t", strconv.Itoa(pid), "-U", "--preserve-credentials", "-m", "--", c.Path}, c.Args[1:]...)...)
		c.Path, c.Args, c.Err = outer.Path, outer.Args, outer.Err
	}
}

// mounts runs a script in the world of a process. In the script, $0 is the folder base. For a moment after the end of a
// transfer, the engine can still have a folder open, and then nobody can take the disk away.
func mounts(t *testing.T, pid int, base, script string, args ...string) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		c := exec.Command("/bin/sh", append([]string{"-e", "-c", script, base}, args...)...)
		enter(pid)(c)
		out, err := c.CombinedOutput()
		if err == nil {
			return
		}
		if !strings.Contains(string(out), "target is busy") || time.Now().After(end) {
			t.Fatalf("%s: %v, %s", script, err, out)
		}
	}
}

// withDisks runs a test on this computer and over SFTP, each time with a server or an engine that has a
// world of its own. Mount runs a script there.
func withDisks(t *testing.T, test func(t *testing.T, p *place, mount func(script string, args ...string))) {
	t.Helper()
	t.Parallel()
	t.Run("on this computer", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		p := startWithDisks(t, base, "")
		pid := p.process.Process.Pid
		test(t, p, func(script string, args ...string) {
			t.Helper()
			mounts(t, pid, base, script, args...)
		})
	})
	t.Run("over SFTP with OpenSSH", func(t *testing.T) {
		t.Parallel()
		program := openSSH()
		if program == "" {
			t.Skip("the program of OpenSSH for files is not installed")
		}
		test(serverWithDisks(t, program, ""))
	})
}

// serverWithDisks starts a server in a world of its own, in which a script has mounted disks, and an engine that uses it.
func serverWithDisks(t *testing.T, program, script string) (_ *testing.T, p *place, mount func(script string, args ...string)) {
	t.Helper()
	base := t.TempDir()
	needDisks(t, base)
	e := start(t)
	// It does nothing but keep the world, until its input is closed.
	world := exec.Command("cat")
	inOwnWorld(base, script+"\necho ready")(world)
	testssh.InheritNothing(world)
	in, err := world.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := world.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := world.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		in.Close()
		world.Wait()
	})
	if _, err := out.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	pid := world.Process.Pid
	server := startDiskServer(t, base, program)
	server.wrap = enter(pid)
	p = &place{engine: e, root: seenBy(pid, base), connection: e.addTrustedWith(server.options()), remote: true, server: server}
	return t, p, func(script string, args ...string) {
		t.Helper()
		mounts(t, pid, base, script, args...)
	}
}

// Another disk, a folder of the same one, and a single file are mounted somewhere in what was deleted. On
// this computer, the engine sees that before it has deleted anything. Over SFTP nobody can ask for that,
// so the other parts of the folder can go. What is on the disk always stays.
func TestDiskInTheTrashStays(t *testing.T) {
	withDisks(t, func(t *testing.T, p *place, mount func(script string, args ...string)) {
		cases := []struct{ name, at, mount string }{
			{"another disk", "deep/usb", `mount -t tmpfs tmpfs "$0/$1"; mkdir "$0/$1/films"; echo a film > "$0/$1/films/a.mkv"; echo precious > "$0/$1/b.txt"`},
			{"a folder of the same disk", "deep/usb", `mount --bind "$0/precious" "$0/$1"`},
			{"a folder of the same disk, right below", "usb", `mount --bind "$0/precious" "$0/$1"`},
			{"the thing itself", "", `mount --bind "$0/precious" "$0/$1"`},
			{"a file", "deep/file.txt", `mount --bind "$0/precious/b.txt" "$0/$1"`},
			{"a folder in a disk in a disk", "deep/usb", `mount -t tmpfs tmpfs "$0/$1"; mkdir "$0/$1/more"; mount --bind "$0/precious" "$0/$1/more"`},
		}
		files := map[string]string{"precious/films/a.mkv": "a film", "precious/b.txt": "precious", "precious/link": "-> b.txt"}
		for _, c := range cases {
			folder := c.name + "/thing"
			files[folder+"/a.txt"], files[folder+"/deep/file.txt"], files[folder+"/z/last.txt"] = "a", "in the way", "last"
			files[folder+"/deep/usb/"], files[folder+"/usb/"] = "", ""
			files[c.name+"/other.txt"] = "other"
		}
		put(t, p.root, files)
		places := map[string]string{}
		for _, c := range cases {
			_, trash := p.deletedNow(c.name+"/thing", c.name+"/other.txt")
			places[c.name] = trash + "/thing"
			mount(c.mount, path.Join(places[c.name], c.at))
		}
		now := inventory(t, p.root)
		for _, c := range cases {
			disk := path.Join(places[c.name], c.at)
			thing, other := p.inTrash(c.name + "/thing")[0], p.inTrash(c.name + "/other.txt")[0]
			for try := range 2 {
				id, want := "", wire.FileCounts{Total: 1, Failed: 1}
				if try == 0 {
					id, want = p.erase(thing, other), wire.FileCounts{Total: 2, Done: 1, Failed: 1}
					now = now.without(t, other.Place)
				} else {
					id = p.erase(thing)
				}
				tr, failed := p.finished(id), p.items(id, wire.ItemFailed)
				if tr.Files != want || len(failed) != 1 || failed[0].Error == nil {
					t.Fatalf("%s: %s, %+v", c.name, summary(tr), p.items(id, ""))
				}
				reason := failed[0].Error
				// A server only says that it cannot delete such a file.
				isKnown := reason.Code == wire.CodeInUse || p.remote && c.name == "a file"
				if !isKnown || !strings.Contains(reason.Message, path.Base(disk)) {
					t.Errorf("%s: the reason does not name the place of the disk: %+v", c.name, reason)
				}
				if p.remote && c.at != "" {
					// The engine may have moved the folder above the disk, but nobody can move the disk.
					got, operation := inventory(t, p.root), path.Dir(places[c.name])
					compareTrees(t, c.name+": what is mounted", mounted(got.below(operation)), mounted(now.below(operation)))
					compareTrees(t, c.name+": everything else", got.without(t, operation).untimed(), now.without(t, operation).untimed())
				} else {
					now.anyTime(path.Dir(places[c.name]))
					now = p.want(now)
					if entry := p.inTrash(c.name + "/thing")[0]; entry.Incomplete || entry.Problem == nil || entry.Problem.Code != wire.CodeInUse {
						t.Errorf("%s: nothing was deleted, and the list says %+v", c.name, entry)
					}
				}
			}
			now = inventory(t, p.root)
		}
	})
}

// unmount takes away all disks below a folder, wherever the engine has put the folders that they are in.
const unmount = `find "$0/$1" -type d -exec mountpoint -q {} \; -print -prune | while IFS= read -r at; do umount "$at"; done`

// mounted returns the files that are on the disks of TestDiskInTheTrashStays, by their names alone, with
// their content and their numbers.
func mounted(all tree) tree {
	some := tree{}
	for name, text := range all {
		if base := path.Base(name); base == "a.mkv" || base == "b.txt" || base == "link" {
			some[base] += text
		}
	}
	return some
}

// untimed leaves out the times of all folders.
func (all tree) untimed() tree {
	for name, text := range all {
		if isFolder(text) {
			all.anyTime(name)
		}
	}
	return all
}

// When the disk is away, the rest can go or come back.
func TestDiskThatWasInTheTrash(t *testing.T) {
	withDisks(t, func(t *testing.T, p *place, mount func(script string, args ...string)) {
		put(t, p.root, map[string]string{
			"precious/b.txt": "precious", "docs/one/usb/": "", "docs/one/a.txt": "a", "docs/two/usb/": "", "docs/two/a.txt": "a",
		})
		_, trash := p.deletedNow("docs/one", "docs/two")
		precious := inventory(t, p.disk("precious"))
		entries := p.inTrash("docs/one", "docs/two")
		for _, entry := range entries {
			mount(`mount --bind "$0/precious" "$0/$1"`, entry.Place+"/usb")
		}
		p.notGone(p.erase(entries...), 2, wire.CodeInUse)
		mount(unmount, trash)
		if !p.remote { // otherwise a part can be gone
			p.putBack(entries[0])
			if text := readFile(t, p.disk("docs/one/a.txt")); text != "a" {
				t.Errorf("what is back has %q", text)
			}
			entries = entries[1:]
		}
		p.gone(p.erase(entries...), entries...)
		p.awaitGone(path.Dir(trash))
		wantInventory(t, p.disk("precious"), precious)
		p.wantTrash(nil)
	})
}

// Somebody mounts a disk in a folder that the engine is emptying. It has counted before, and nothing was
// there then.
func TestDiskThatIsMountedMeanwhile(t *testing.T) {
	withDisks(t, func(t *testing.T, p *place, mount func(script string, args ...string)) {
		var precious tree
		cover := func(l *load) {
			precious = inventory(t, p.disk("precious"))
			// The engine works in some folder now. All others that are left get the disk.
			var folders []string
			lookIn(t, p.disk(l.trash), func(full string, d fs.DirEntry) {
				if numbered, _ := path.Match("[0-9][0-9][0-9]", d.Name()); numbered && d.IsDir() {
					folders = append(folders, strings.TrimPrefix(full, p.root+"/"))
				}
			})
			mount(`for folder; do mount --bind "$0/precious" "$0/$folder"; done`, folders...)
			mounted := 0
			lookIn(t, p.disk(l.trash), func(_ string, d fs.DirEntry) {
				if d.Name() == "y.txt" {
					mounted++
				}
			})
			if mounted < 5 {
				t.Errorf("only %d disks are mounted", mounted)
			}
		}
		check := func(id string, l *load) {
			tr := p.finished(id)
			wantInventory(t, p.disk("precious"), precious)
			if tr.Files.Failed == 0 {
				t.Errorf("nobody says that disks are in the way: %s", summary(tr))
			}
			mount(unmount, l.trash)
			p.finished(p.empty())
			p.awaitGone("things/.filebridge-trash")
			wantInventory(t, p.disk("precious"), precious)
			p.wantTrash(nil)
		}
		if p.server == nil {
			p.halted(cover, check)
			return
		}
		// Over SFTP, the engine moves these folders one right after the other before it empties them. So the server
		// moves five and waits with all others, and by then nobody will look at these again.
		l := p.fill()
		var moves, moved atomic.Int32
		arrived, release := make(chan struct{}), make(chan struct{})
		p.server.watch(func(r request, do func()) bool {
			if r.method == "Rename" && len(path.Base(r.path)) == 3 {
				if moves.Add(1) <= 5 {
					if do(); moved.Add(1) == 5 {
						close(arrived)
					}
					return true
				}
				select {
				case <-release:
				case <-t.Context().Done(): // or a test that has failed would wait for its server for ever
				}
			}
			return true
		})
		id := p.erase(l.chosen...)
		select {
		case <-arrived:
		case <-time.After(time.Minute):
			t.Error("the engine has not moved five folders")
		}
		cover(l)
		close(release)
		check(id, l)
	})
}

// The disk with the trash itself is away. Its folder is there and empty, so nothing is at any place. That is
// not the end of these things.
func TestTrashOnADiskThatIsNotMounted(t *testing.T) {
	withDisks(t, func(t *testing.T, p *place, mount func(script string, args ...string)) {
		put(t, p.root, map[string]string{"the disk/docs/": "", "usb/": ""})
		mount(`mount --bind "$0/the disk" "$0/usb"`)
		put(t, p.disk("usb"), map[string]string{"a.txt": "a", "docs/b.txt": "b", "docs/sub/c.txt": "c", "docs/stays.txt": "stays"})
		before := inventory(t, p.disk("the disk"))
		p.deletedNow("usb/a.txt")
		p.deletedNow("usb/docs/b.txt", "usb/docs/sub")
		now := inventory(t, p.disk("the disk"))
		mount(`umount "$0/usb"`)
		for range 2 {
			p.notGone(p.empty(), 3, wire.CodePathNotFound)
			wantInventory(t, p.disk("the disk"), now)
			wantInventory(t, p.disk("usb"), tree{})
		}
		entries := p.inTrash("usb/a.txt", "usb/docs/b.txt", "usb/docs/sub")
		mount(`mount --bind "$0/the disk" "$0/usb"`)
		p.gone(p.empty(), entries...)
		for _, folder := range []string{"usb", "usb/docs"} {
			p.awaitGone(folder + "/.filebridge-trash")
		}
		wantInventory(t, p.disk("the disk"), before.without(t, "a.txt", "docs/b.txt", "docs/sub"))
		p.wantTrash(nil)
		if text := readFile(t, p.disk("usb/docs/stays.txt")); text != "stays" {
			t.Errorf("what was never deleted has %q", text)
		}
	})
}

// The disk can be read but not written to any more, as after a fault. Nothing goes, and the things are as
// whole as before.
func TestTrashOnADiskThatCannotBeWritten(t *testing.T) {
	withDisks(t, func(t *testing.T, p *place, mount func(script string, args ...string)) {
		put(t, p.root, map[string]string{"usb/": ""})
		mount(`mount -t tmpfs tmpfs "$0/usb"`)
		put(t, p.disk("usb"), map[string]string{"docs/a.txt": "a", "docs/sub/b.txt": "b"})
		p.deletedNow("usb/docs/a.txt", "usb/docs/sub")
		entries, now := p.inTrash("usb/docs/a.txt", "usb/docs/sub"), inventory(t, p.disk("usb"))
		mount(`mount -o remount,bind,ro "$0/usb"`)
		tr := p.await(p.erase(entries...), "stopped", hasStopped)
		if tr.Files.Done != 0 {
			t.Errorf("from a disk that nobody can write to: %s", summary(tr))
		}
		if tr.State != wire.TransferFinished {
			p.transfer(http.MethodPost, tr.ID, "/cancel")
		}
		p.settled(tr.ID)
		wantInventory(t, p.disk("usb"), now)
		mount(`mount -o remount,bind,rw "$0/usb"`)
		for deadline := time.Now().Add(time.Minute); ; time.Sleep(20 * time.Millisecond) {
			back, err := p.restoreEntries(idsOf(entries)...)
			if err == nil {
				p.whole(back.ID, 2)
				break
			}
			if wire.CodeOf(err) != wire.CodeInUse || time.Now().After(deadline) {
				t.Fatalf("nothing was deleted, and the things cannot be put back: %v", err)
			}
		}
		for name, want := range map[string]string{"a.txt": "a", "sub/b.txt": "b"} {
			if text := readFile(t, p.disk("usb/docs/"+name)); text != want {
				t.Errorf("%s has %q", name, text)
			}
		}
		p.wantTrash(nil)
	})
}
