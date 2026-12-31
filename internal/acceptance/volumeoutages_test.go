//go:build unix

package acceptance

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
)

// git and "rsync --delete" work in a folder while the connection to its server breaks again and again. They may fail, and then they say so. What has ended well
// is there, whole, and a mirror has neither more nor less than its source, once a run has ended well.
func TestVolumeWithOutagesWhileProgramsSave(t *testing.T) {
	t.Parallel()
	for _, program := range []string{"git", "rsync"} {
		if _, err := exec.LookPath(program); err != nil {
			t.Skip(err)
		}
	}
	e, home := startAtHome(t)
	dir, source := t.TempDir(), t.TempDir()
	server := testssh.Start(t, testssh.Config{Dir: dir})
	c := newCable(t, server)
	options := server.Options()
	options["host"], options["port"], _ = net.SplitHostPort(c.Addr().String())
	v := e.mounted(e.addTrustedWith(options), "--name", "NAS", "--write")
	const git = `cd "$M/repo" && export HOME="$1" ` + gitInAFolder + ` && `
	if out := sh(t, v, `mkdir "$M/mirror" "$M/repo"; `+git+`git init -qb main . && git config user.name ada && git config user.email ada@example.org`, home); out != "" {
		t.Fatal(out)
	}

	// A busy computer can need longer than the connection stays for a single commit. So each time that stays for a bit longer, and it goes on until something has
	// ended well.
	end, latest, over := time.Now().Add(75*time.Second), time.Now().Add(6*time.Minute), make(chan struct{})
	var hasMirrored, hasCommitted atomic.Bool
	goesOn := func() bool {
		return time.Now().Before(end) || time.Now().Before(latest) && !(hasMirrored.Load() && hasCommitted.Load())
	}
	go func() {
		defer close(over)
		for stays := here(500, 3000); goesOn(); stays += here(0, 1500) {
			time.Sleep(time.Duration(stays+rand.IntN(4000)) * time.Millisecond)
			c.setCut(true)
			time.Sleep(time.Duration(200+rand.IntN(9000)) * time.Millisecond)
			c.setCut(false)
		}
	}()
	var programs sync.WaitGroup
	files, mirrored, tries := map[string]string{}, 0, 0
	mirror := func() string {
		return sh(t, v, `rsync -rt --delete "$1/" "$M/mirror/" && echo mirrored`, source)
	}
	programs.Go(func() {
		random := rand.New(rand.NewPCG(1, 2))
		for i := 0; goesOn(); i++ {
			for range 5 {
				name := fmt.Sprintf("d%d/f%d", random.IntN(3), random.IntN(8))
				if delete(files, name); random.IntN(3) > 0 {
					files[name] = strings.Repeat(fmt.Sprintf("%d ", i), 1+random.IntN(20_000))
				}
			}
			if err := os.RemoveAll(filepath.Join(source, "d0")); err != nil {
				t.Error(err)
			}
			for _, folder := range []string{"d1", "d2"} {
				_ = os.RemoveAll(filepath.Join(source, folder))
			}
			put(t, source, files)
			if tries++; strings.HasSuffix(mirror(), "mirrored\n") {
				mirrored++
				hasMirrored.Store(true)
			}
		}
	})
	committed, failed := map[string]bool{}, 0
	programs.Go(func() {
		for i := 0; goesOn(); i++ {
			// Whoever had an error can have left a lock, and git asks people to remove it.
			out := sh(t, v, git+`rm -f .git/index.lock .git/HEAD.lock .git/refs/heads/main.lock && echo "$2" >"f$2.new" && mv "f$2.new" "f$2" && git add "f$2" && git commit -qm "number $2" && echo committed`, home, fmt.Sprint(i))
			if strings.HasSuffix(out, "committed\n") {
				committed[fmt.Sprint("number ", i)] = true
				hasCommitted.Store(true)
			} else {
				failed++
				t.Logf("number %d: %s", i, out)
				time.Sleep(time.Second)
			}
		}
	})
	programs.Wait()
	<-over

	if left := e.sent(); len(left) > 0 {
		t.Logf("in the list: %+v", left) // of programs that heard of an error
	}
	for end := time.Now().Add(time.Minute); ; time.Sleep(time.Second) { // for some seconds, whoever asks can still hear of the last outage
		if out := mirror(); strings.HasSuffix(out, "mirrored\n") {
			break
		} else if time.Now().After(end) {
			t.Fatalf("a minute after the last outage, rsync says %s", out)
		}
	}
	e.sent()
	want := texts(t, source)
	got := texts(t, filepath.Join(dir, "mirror"))
	maps.DeleteFunc(got, func(name, _ string) bool { return strings.HasSuffix(name, "/") })
	maps.DeleteFunc(want, func(name, _ string) bool { return strings.HasSuffix(name, "/") })
	compareTrees(t, "the mirror at the server", got, want)
	log := sh(t, v, git+`git fsck --strict 2>&1; git log --format=%s`, home)
	if strings.Contains(log, "missing") || strings.Contains(log, "corrupt") || strings.Contains(log, "error") {
		t.Errorf("git says %s", log)
	}
	for name := range committed {
		if !strings.Contains("\n"+log, "\n"+name+"\n") {
			t.Errorf("the commit %q is lost", name)
		}
	}
	for i := range len(committed) + failed {
		if number := fmt.Sprint(i); committed["number "+number] {
			if got := sh(t, v, git+`git show "HEAD:f$2"`, home, number); got != number+"\n" {
				t.Errorf("f%d is %q", i, got)
			}
		}
	}
	if mirrored == 0 || len(committed) == 0 {
		t.Error("nothing has ended well")
	}
	t.Logf("%d of %d mirrors and %d of %d commits have ended well", mirrored, tries, len(committed), len(committed)+failed)
}
