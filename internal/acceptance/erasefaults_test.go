//go:build unix

package acceptance

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Deleting a folder for good takes many requests, and everything can happen between two of them. These
// tests look at the disk to see how far it has come, never at the clock.

// load is a trash with a large folder and many small things that shall go, and with others that stay.
type load struct {
	trash   string            // the folder of the operation
	folders []string          // in the large one, in the order in which the system lists them
	chosen  []wire.TrashEntry // what an erase gets
	files   int               // how many files are in that
	before  tree              // when the things were still at their old places
	full    tree              // when they were in the trash
	kept    map[string]string // the entries that nobody has chosen, by their old paths
}

// fill deletes many things. It can be called again when they are gone.
func (p *place) fill() *load {
	p.t.Helper()
	folders, each := 200, 25
	if p.remote {
		folders = 40
	}
	things := map[string]string{
		"things/stays.txt": "stays", "things/next to it.txt": "not chosen", "things/next to it/a.txt": "not chosen",
		"precious/x.txt": "x", "precious/sub/y.txt": "y", "things/precious/z.txt": "z", "things/a link": "-> ../precious",
	}
	l := &load{}
	for i := range folders {
		folder := fmt.Sprintf("things/large/%03d", i)
		things[folder+"/link"], things[folder+"/deep/link"] = "-> "+p.disk("precious"), "-> ../../../../../precious"
		for k := range each {
			things[fmt.Sprintf("%s/%02d.txt", folder, k)] = folder
			l.files++
		}
	}
	for i := range 30 {
		things[fmt.Sprintf("things/file %02d.txt", i)] = fmt.Sprint("file ", i)
		for k := range 3 {
			things[fmt.Sprintf("things/folder %02d/%d/x.txt", i, k)] = fmt.Sprint("in folder ", i)
			l.files++
		}
		l.files++
	}
	put(p.t, p.root, things)
	l.before = inventory(p.t, p.root)
	var chosen []string
	for _, source := range p.everything("things", "") {
		if name := path.Base(source.from); name != "stays.txt" && name != "precious" && !strings.HasPrefix(name, ".") {
			chosen = append(chosen, source.from)
		}
	}
	id := p.remove(p.sources(chosen...)...)
	p.wholeWithWarnings(id, len(chosen))
	l.trash = p.trashOf("things", id)
	var err error
	if l.folders, err = plain.Readdirnames(p.disk(l.trash + "/large")); err != nil {
		p.t.Fatal(err)
	}
	l.kept = map[string]string{}
	for _, entry := range p.inTrash(chosen...) {
		if strings.HasPrefix(entry.Path, "things/next to it") {
			l.kept[entry.Path] = entry.Place
		} else {
			l.chosen = append(l.chosen, entry)
		}
	}
	l.full = inventory(p.t, p.root)
	return l
}

// left counts the files of the load that are still there, wherever the engine has put them meanwhile.
func (p *place) left(l *load) int {
	p.t.Helper()
	return filesIn(p.t, p.disk(l.trash)) - 2 // those next to it
}

// lookIn calls look for everything below a folder from which somebody may take things away right now.
func lookIn(t *testing.T, folder string, look func(full string, d fs.DirEntry)) {
	t.Helper()
	err := plain.WalkDir(folder, func(full string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err == nil && full != folder {
			look(full, d)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// filesIn counts the files below such a folder.
func filesIn(t *testing.T, folder string) (files int) {
	t.Helper()
	// Without their names, because the engine must not be faster than the count.
	err := filepath.WalkDir(plain.at(folder), func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			files++
		}
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// awaitLeft waits until no more than some files of the load are left, or until the transfer has ended. On this
// computer that is a guess.
func (p *place) awaitLeft(id string, l *load, files int) {
	p.t.Helper()
	if p.server == nil {
		p.awaitFolderGone(id, l, len(l.folders)*(l.files-files)/l.files)
		return
	}
	for deadline := time.Now().Add(8 * time.Minute); ; {
		begin := time.Now()
		left := p.left(l)
		if left <= files {
			return
		}
		tr := p.transfer(http.MethodGet, id, "")
		if tr.State != wire.TransferActive && tr.State != wire.TransferWaiting {
			return
		}
		if begin.After(deadline) {
			p.t.Fatalf("still %d of %d files are left: %s", left, l.files, summary(tr))
		}
		// The engine needs the processor too, above all on a slow computer.
		time.Sleep(time.Since(begin))
	}
}

// awaitFolderGone waits until one of the many folders of the load is gone, or until the transfer has ended. The
// engine takes them in the order in which the system lists them, and nobody can count the files as fast as it
// deletes them.
func (p *place) awaitFolderGone(id string, l *load, i int) {
	p.t.Helper()
	folder := p.disk(l.trash + "/large/" + l.folders[min(max(i, 0), len(l.folders)-1)])
	for begin, asked := time.Now(), time.Now(); ; time.Sleep(50 * time.Microsecond) {
		if _, err := plain.Lstat(folder); errors.Is(err, fs.ErrNotExist) {
			return
		}
		if time.Since(asked) < 50*time.Millisecond {
			continue
		}
		asked = time.Now()
		if tr := p.transfer(http.MethodGet, id, ""); tr.State != wire.TransferActive && tr.State != wire.TransferWaiting {
			return
		} else if time.Since(begin) > 8*time.Minute {
			p.t.Fatalf("%s is still there: %s", folder, summary(tr))
		}
	}
}

// allGone checks that everything chosen is gone in the end, and nothing else.
func (p *place) allGone(id string, l *load) {
	p.t.Helper()
	p.gone(id, l.chosen...)
	p.want(l.full.without(p.t, placesOf(l.chosen)...))
	p.wantTrash(l.kept)
}

// clear puts back what nobody has chosen, and removes all that is left, so that the next load has its names.
func (p *place) clear(l *load) {
	p.t.Helper()
	p.wantTrash(l.kept)
	p.putBack(p.inTrash(slices.Sorted(maps.Keys(l.kept))...)...)
	p.tidyTrash("things")
	for _, name := range []string{"things/next to it.txt", "things/next to it/a.txt"} {
		if text := readFile(p.t, p.disk(name)); text != "not chosen" {
			p.t.Errorf("%s has %q", name, text)
		}
	}
	for _, thing := range p.everything("things", "") {
		if name := path.Base(thing.from); name != "stays.txt" && name != "precious" {
			if err := plain.RemoveAll(p.disk(thing.from)); err != nil {
				p.t.Fatal(err)
			}
		}
	}
}

// inTheMiddle runs a test until it has met an erase that had begun and not ended. The test returns false
// if the engine was faster, and then it gets another load. On a server every change takes some time.
func (p *place) inTheMiddle(test func(l *load) bool) {
	p.t.Helper()
	if p.server != nil {
		p.server.watch(func(request, func()) bool { time.Sleep(3 * time.Millisecond); return true })
		defer p.server.watch(nil)
	}
	for range 50 {
		l := p.fill()
		if test(l) || p.t.Failed() {
			return
		}
		p.clear(l)
	}
	p.t.Fatal("the engine is always faster, so this test proves nothing")
}

// Whenever the engine is killed, the next one deletes the rest, and nothing else.
func TestKilledDuringAnErase(t *testing.T) {
	t.Parallel()
	for i := range kills() {
		where := []string{"on this computer", "over SFTP"}[i%2]
		t.Run(fmt.Sprintf("%s %d", where, i), func(t *testing.T) {
			t.Parallel()
			seed := rand.Uint64()
			t.Logf("seed %d", seed)
			random := rand.New(rand.NewPCG(seed, 0))
			var p *place
			if where == "over SFTP" {
				p = overSFTP(start(t), t.TempDir(), "")
			} else {
				p = onThisComputer(start(t), t.TempDir())
			}
			p.inTheMiddle(func(l *load) bool {
				id := p.erase(l.chosen...)
				p.awaitLeft(id, l, int(random.Float64()*float64(l.files)))
				time.Sleep(time.Duration(random.IntN(2000)) * time.Microsecond)
				p.stop(syscall.SIGKILL)
				left := p.left(l)
				p.launch()
				if random.IntN(2) == 0 {
					time.Sleep(time.Duration(random.IntN(20)) * time.Millisecond)
					p.stop(syscall.SIGKILL)
					p.launch()
				}
				t.Logf("killed when %d of %d files were left", left, l.files)
				p.allGone(id, l)
				return left > 0 && left < l.files
			})
		})
	}
}

// During a pause nothing more goes, and what is left stays taken. Afterwards the rest goes.
func TestPausedErase(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		random := rand.New(rand.NewPCG(rand.Uint64(), 0))
		p.inTheMiddle(func(l *load) bool {
			id := p.erase(l.chosen...)
			inBetween := false
			for range 3 {
				if random.IntN(3) > 0 { // otherwise at once: with one processor, the engine is done before anybody sees that it has begun
					p.awaitLeft(id, l, int(random.Float64()*float64(p.left(l))))
				}
				if tr := p.transfer(http.MethodPost, id, "/pause"); tr.State != wire.TransferPaused {
					break
				}
				p.settled(id)
				left := inventory(t, p.disk(l.trash))
				time.Sleep(300 * time.Millisecond)
				wantInventory(t, p.disk(l.trash), left)
				files := p.left(l)
				inBetween = inBetween || files > 0 && files < l.files
				t.Logf("paused when %d of %d files were left", files, l.files)
				var taken wire.TrashEntry
				for _, entry := range p.trash() {
					_, stays := l.kept[entry.Path]
					if entry.Erasing == stays {
						t.Errorf("during the pause, the list says %+v", entry)
					}
					if !stays {
						taken = entry
					}
				}
				if taken.ID != "" {
					// Both are true for a folder of which a part is gone.
					_, err := p.restoreEntries(taken.ID)
					if code := wire.CodeOf(err); code != wire.CodeInUse && (code != wire.CodeChanged || !taken.Incomplete) {
						t.Errorf("putting back what is being deleted: %v", err)
					}
				}
				wantInventory(t, p.disk(l.trash), left) // the refusal has touched nothing
				p.transfer(http.MethodPost, id, "/resume")
			}
			p.allGone(id, l)
			return inBetween
		})
	})
}

// settled waits until the server has answered what was asked for before a pause or a cancellation.
func (p *place) settled(id string) {
	p.t.Helper()
	for deadline := time.Now().Add(2 * time.Minute); len(p.items(id, wire.ItemErasing)) > 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			p.t.Fatalf("something is still being deleted: %+v", p.items(id, wire.ItemErasing))
		}
	}
}

// After a cancellation, everything that is still there is in the list. What was not touched can be put back
// as it was, and the rest can be deleted for good.
func TestCancelledErase(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		random := rand.New(rand.NewPCG(rand.Uint64(), 0))
		p.inTheMiddle(func(l *load) bool {
			id := p.erase(l.chosen...)
			p.awaitLeft(id, l, int(random.Float64()*float64(l.files)))
			if tr := p.transfer(http.MethodPost, id, "/cancel"); tr.State != wire.TransferCancelled {
				p.allGone(id, l)
				return false
			}
			p.settled(id)
			left := p.left(l)
			t.Logf("cancelled when %d of %d files were left", left, l.files)
			p.afterACancellation(l)
			return left > 0 && left < l.files
		})
	})
}

// afterACancellation compares the list with the disk, puts back what is whole, and deletes the rest.
func (p *place) afterACancellation(l *load) {
	p.t.Helper()
	listed := map[string]wire.TrashEntry{}
	for _, entry := range p.trash() {
		listed[entry.ID] = entry
	}
	now := inventory(p.t, p.root)
	var back, rest []wire.TrashEntry
	var gone []string
	untouched := 0 // folders
	for _, chosen := range l.chosen {
		isWhole := maps.Equal(l.full.below(chosen.Place), now.below(chosen.Place))
		entry, ok := listed[chosen.ID]
		switch isFile := chosen.Kind == nil || *chosen.Kind != wire.Folder; {
		case !ok:
			if len(now.below(chosen.Place)) > 0 {
				p.t.Errorf("%q is still there, and no list has it", chosen.Place)
			}
			gone = append(gone, chosen.Path)
			continue
		case entry.Erasing || entry.Restoring:
			p.t.Errorf("after the cancellation, the list says %+v", entry)
		case !isWhole && (isFile || !entry.Incomplete):
			p.t.Errorf("%q is not whole, and the list does not say so: %+v", chosen.Place, entry)
		case isFile && entry.Incomplete:
			p.t.Errorf("a file is there or not: %+v", entry)
		case !isFile && isWhole:
			untouched++
		}
		if entry.Incomplete {
			rest = append(rest, entry)
			gone = append(gone, chosen.Path)
		} else {
			back = append(back, entry)
		}
	}
	marked := 0
	for _, entry := range rest {
		if maps.Equal(l.full.below(entry.Place), now.below(entry.Place)) {
			marked++
		}
	}
	p.t.Logf("%d things are gone, %d can be put back, %d are incomplete, %d of those are still whole", len(l.chosen)-len(back)-len(rest), len(back), len(rest), marked)
	if untouched >= 10 && marked > untouched/2 {
		p.t.Errorf("%d of %d folders that nobody has touched cannot be put back", marked, untouched)
	}

	// The server can still be at work in this folder.
	restore := func(entries []wire.TrashEntry) (t wire.Transfer, err error) {
		for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if t, err = p.restoreEntries(idsOf(entries)...); wire.CodeOf(err) != wire.CodeInUse {
				break
			}
		}
		return t, err
	}
	if len(back) > 0 {
		t, err := restore(back)
		if err != nil {
			p.t.Fatal(err)
		}
		p.wholeWithWarnings(t.ID, len(back))
	}
	if len(rest) > 0 {
		_, err := restore(rest[:1])
		wantCode(p.t, err, wire.CodeChanged)
		p.gone(p.erase(rest...), rest...)
	}
	want := l.before.without(p.t, append(gone, slices.Sorted(maps.Keys(l.kept))...)...)
	maps.Copy(want, l.full.without(p.t, placesOf(l.chosen)...).below(path.Dir(l.trash)))
	p.want(want)
	p.wantTrash(l.kept)
}

// below returns what an inventory says about one thing and all that is in it, except for the times of folders.
func (all tree) below(at string) tree {
	some := tree{}
	for name, text := range all {
		if name == at || strings.HasPrefix(name, at+"/") {
			some[name] = text
		}
	}
	for name, text := range some {
		if isFolder(text) {
			some.anyTime(name)
		}
	}
	return some
}

// The server has got a request and says nothing. The user cancels, and gets an answer. What is said about
// the things afterwards has to be true, also if the server goes on later.
func TestCancelledWhileTheServerIsDeleting(t *testing.T) {
	t.Parallel()
	overEverySFTP(t, func(t *testing.T, p *place) {
		l := p.fill()
		var removed atomic.Int32
		arrived, release := make(chan struct{}), make(chan struct{})
		p.server.watch(func(r request, do func()) bool {
			n := removed.Load()
			if r.method == "Remove" {
				if n = removed.Add(1); n == 100 {
					close(arrived)
				}
			}
			if n >= 100 { // whatever it is, or folders would go away while the test counts
				select {
				case <-release:
				case <-t.Context().Done():
				}
			}
			return true
		})
		id := p.erase(l.chosen...)
		select {
		case <-arrived:
		case <-time.After(5 * time.Minute):
			t.Fatal("the engine has not deleted a hundred things")
		}
		tr := p.await(id, "deleting", func(tr wire.Transfer) bool { return tr.Erased > 0 })
		missing := len(l.full.below(l.trash))
		for name := range inventory(t, p.root).below(l.trash) {
			if !strings.HasPrefix(path.Base(name), "fb-") { // the engine gives such names
				missing--
			}
		}
		if tr.Erased > int64(missing) {
			t.Errorf("no more than %d files and folders are gone, and the engine says %d", missing, tr.Erased)
		}
		if tr = p.transfer(http.MethodPost, id, "/cancel"); tr.State != wire.TransferCancelled {
			t.Errorf("not cancelled: %s", summary(tr))
		}
		close(release)
		p.settled(id)
		p.afterACancellation(l)
	})
}

// The connection breaks after a request was done, or before. An answer that says "no such file" to the same
// request later proves nothing, so the engine has to look.
func TestAnswerToADeletionIsLost(t *testing.T) {
	t.Parallel()
	for _, done := range []bool{true, false} {
		for method, number := range map[string]int32{"Remove": 100, "Rmdir": 20, "Rename": 10, "Mkdir": 1} {
			t.Run(fmt.Sprintf("%s %d, done %t", method, number, done), func(t *testing.T) {
				t.Parallel()
				p := overSFTP(start(t), t.TempDir(), openSSH())
				l := p.fill()
				var arrived atomic.Int32
				p.server.watch(func(r request, do func()) bool {
					if r.method != method || arrived.Add(1) != number {
						return true
					}
					if done {
						do()
					}
					return false
				})
				p.allGone(p.erase(l.chosen...), l)
				if arrived.Load() < number {
					t.Errorf("only %d requests of this kind have arrived, so this proves nothing about them", arrived.Load())
				}
			})
		}
	}
}

// The connection breaks again and again, more often than anything is tried. Each time some more is gone, so that is no reason to give up. A
// break can come before a folder has lost anything, and that costs it an attempt until something is gone.
func TestConnectionBreaksAgainAndAgain(t *testing.T) {
	t.Parallel()
	p := overSFTP(start(t), t.TempDir(), "")
	l := p.fill()
	var removed, breaks atomic.Int32
	p.server.watch(func(r request, do func()) bool {
		if r.method == "Remove" && removed.Add(1)%100 == 0 && breaks.Add(1) <= 8 {
			return false
		}
		return true
	})
	id := p.erase(l.chosen...)
	for !p.t.Failed() {
		if tr := p.await(id, "waiting", hasStopped); tr.State == wire.TransferFinished {
			break
		}
		p.transfer(http.MethodPost, id, "/resume")
	}
	p.allGone(id, l)
	if breaks.Load() < 8 {
		t.Errorf("the connection has broken only %d times, so this test proves nothing", breaks.Load())
	}
}

// away is a folder for what a test takes out of the trash of a load. It is as deep as that of the operation. The engine
// moves folders up before it empties them, and in a place that is less deep, a link in one of them would leave the test.
const away = "some/where/else"

// halted runs a test while the engine stands still in the middle of an erase, and lets it go on after that.
func (p *place) halted(test func(l *load), after func(id string, l *load)) {
	p.t.Helper()
	signal := func(s syscall.Signal) {
		p.t.Helper()
		if err := p.process.Process.Signal(s); err != nil {
			p.t.Fatal(err)
		}
	}
	p.inTheMiddle(func(l *load) bool {
		id := p.erase(l.chosen...)
		p.awaitLeft(id, l, l.files*9/10)
		signal(syscall.SIGSTOP)
		if err := awaitStopped(p.process.Process.Pid); err != nil {
			p.t.Fatal(err)
		}
		if left := p.left(l); left < l.files/5 {
			signal(syscall.SIGCONT)
			p.allGone(id, l)
			return false
		}
		func() {
			defer signal(syscall.SIGCONT)
			test(l)
			p.onlyOurs()
		}()
		after(id, l)
		return true
	})
}

// Somebody takes the folder out of the trash while the engine is emptying it. The engine notices that, and
// does not go on at the new place.
func TestFolderIsTakenOutOfTheTrash(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		left := 0
		put(t, p.root, map[string]string{path.Dir(away) + "/": ""})
		p.halted(func(l *load) {
			left = filesIn(t, p.disk(l.trash))
			if err := plain.Rename(p.disk(l.trash), p.disk(away)); err != nil {
				t.Fatal(err)
			}
		}, func(id string, l *load) {
			tr := p.finished(id)
			now := filesIn(t, p.disk(away))
			t.Logf("%d files were rescued, and %d are still there", left, now)
			// What is under way is lost, but not more. Over SFTP these are 32 requests, however few files are left.
			if lost := left - now; lost > max(left/10, 32) {
				t.Errorf("%d of %d files that were rescued are gone", lost, left)
			}
			if tr.Files.Failed == 0 {
				t.Errorf("nobody says that something was left: %s", summary(tr))
			}
			for _, item := range p.items(id, wire.ItemFailed) {
				if item.Error == nil || item.Error.Code != wire.CodePathNotFound {
					t.Errorf("the reason is %+v", item.Error)
					break
				}
			}
			// When it is there again, the list still knows everything.
			if err := plain.Rename(p.disk(away), p.disk(l.trash)); err != nil {
				t.Fatal(err)
			}
			p.finished(p.empty())
			p.awaitGone("things/.filebridge-trash")
			l.before.anyTime(path.Dir(away))
			p.want(l.before.without(t, append(pathsOf(l.chosen), slices.Sorted(maps.Keys(l.kept))...)...))
			p.wantTrash(nil)
		})
	})
}

func pathsOf(entries []wire.TrashEntry) (paths []string) {
	for _, entry := range entries {
		paths = append(paths, entry.Path)
	}
	return paths
}

// Somebody exchanges all folders that are left for links while the engine is at it.
func TestFoldersAreExchangedForLinksMeanwhile(t *testing.T) {
	t.Parallel()
	p := onThisComputer(start(t), t.TempDir())
	var precious tree
	var rescued []string
	p.halted(func(l *load) {
		precious = inventory(t, p.disk("precious"))
		large := p.disk(l.trash + "/large")
		folders, err := plain.ReadDir(large)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if err := plain.MkdirAll(p.disk(away), 0o700); err != nil {
			t.Fatal(err)
		}
		for _, folder := range folders {
			to := p.disk(away + "/" + folder.Name())
			if err := plain.Rename(filepath.Join(large, folder.Name()), to); err != nil {
				t.Fatal(err)
			}
			if filesIn(t, to) == 25 {
				rescued = append(rescued, to)
			}
			if err := plain.Symlink(p.disk("precious"), filepath.Join(large, folder.Name())); err != nil {
				t.Fatal(err)
			}
		}
	}, func(id string, _ *load) {
		p.finished(id)
		wantInventory(t, p.disk("precious"), precious)
		hurt := 0
		for _, folder := range rescued {
			if n := filesIn(t, folder); n != 25 {
				hurt++
				t.Logf("%d files are left in %s", n, folder)
			}
		}
		// The engine may have had some of them open.
		if hurt > 4 {
			t.Errorf("%d of %d folders that were taken out are not whole any more", hurt, len(rescued))
		}
	})
}

// The engine has looked at a folder and moves it to a place of its own. In the last moment, somebody who
// shares the folder exchanges it for a link.
func TestFolderIsExchangedInTheLastMoment(t *testing.T) {
	t.Parallel()
	overEverySFTP(t, func(t *testing.T, p *place) {
		put(t, p.root, map[string]string{
			"docs/pictures/1.jpg": "1", "docs/pictures/sub/2.jpg": "2", "docs/empty/": "", "docs/stays.txt": "stays",
			"precious/1.jpg": "precious 1", "precious/sub/2.jpg": "precious 2", "nothing in it/": "", "rescued/": "",
		})
		p.deletedNow("docs/pictures", "docs/empty")
		precious := inventory(t, p.disk("precious"))
		pictures := inventory(t, p.disk(p.inTrash("docs/pictures")[0].Place))
		var exchanged sync.Map
		p.server.watch(func(r request, do func()) bool {
			target := map[string]string{"pictures": "precious", "empty": "nothing in it"}[path.Base(r.path)]
			if r.method == "Remove" || target == "" {
				return true // that deletes a link as a link, so it is no danger
			}
			if _, again := exchanged.LoadOrStore(path.Base(r.path), true); !again {
				err := errors.Join(plain.Rename(p.disk(r.path), p.disk("rescued/"+path.Base(r.path))), plain.Symlink(p.disk(target), p.disk(r.path)))
				if err != nil {
					t.Error(err)
				}
			}
			return true
		})
		p.finished(p.empty())
		if _, ok := exchanged.Load("pictures"); !ok {
			t.Error("the engine has never touched the folder, so this test proves nothing")
		}
		wantInventory(t, p.disk("precious"), precious)
		wantInventory(t, p.disk("rescued/pictures"), pictures)
		for _, at := range []string{"nothing in it", "docs/stays.txt"} {
			if _, err := plain.Lstat(p.disk(at)); err != nil {
				t.Error(err)
			}
		}
	})
}

// A part of a folder belongs to somebody else, for example. It stays, everything else goes, and the user gets
// to know which part it is. When it can be deleted, the next try deletes it. Lock gets the paths of the files
// in the trash that nobody shall be able to delete, and the folders with all others.
func (p *place) partStays(lock func(files, others []string), unlock func()) {
	t := p.t
	t.Helper()
	files := map[string]string{
		"docs/photos/2019/a.jpg": "a", "docs/photos/2020/deep/b.jpg": "b", "docs/photos/links/link": "-> " + p.disk("precious"),
		"docs/other/c.jpg": "c", "docs/stays.txt": "stays", "precious/d.jpg": "d",
	}
	locked := map[string]string{}
	for i := range 3 {
		name := fmt.Sprintf("locked %c.jpg", 'a'+i)
		locked[name] = "nobody can delete " + name
		files["docs/photos/locked/"+name] = locked[name]
	}
	put(t, p.root, files)
	before := inventory(t, p.root).without(t, "docs/photos", "docs/other")
	deleted, trash := p.deletedNow("docs/photos", "docs/other")
	photos, other := p.inTrash("docs/photos")[0], p.inTrash("docs/other")[0]
	var stay []string
	for name := range locked {
		stay = append(stay, trash+"/photos/locked/"+name)
	}
	lock(stay, []string{trash + "/photos/2019", trash + "/photos/2020", trash + "/photos/links", trash + "/other"})
	check := func(id string, want wire.FileCounts) {
		t.Helper()
		tr, failed := p.finished(id), p.items(id, wire.ItemFailed)
		if tr.Files != want || len(failed) != 1 || failed[0].Error == nil {
			t.Fatalf("got %s, %+v", summary(tr), p.items(id, ""))
		}
		reason := failed[0].Error
		if reason.Code != wire.CodeRemoteDenied || !strings.Contains(reason.Message, "locked ") || !three.MatchString(reason.Message) {
			t.Errorf("the reason does not name the part and how many there are: %+v", reason)
		}
		// Wherever the engine has put the rest meanwhile, it is in the trash.
		found := map[string]string{}
		now := inventory(t, p.root)
		for name, text := range now {
			if strings.HasPrefix(name, path.Dir(trash)) {
				if !isFolder(text) {
					found[path.Base(name)] = readFile(t, p.disk(name))
				}
				delete(now, name)
			}
		}
		compareTrees(t, "what is left", found, locked)
		now.anyTime("docs")
		compareTrees(t, "everything else", now, before)
		list := p.trash()
		if len(list) != 1 || list[0].ID != photos.ID || !list[0].Incomplete || list[0].Erasing || list[0].Problem == nil || list[0].Problem.Code != reason.Code {
			t.Fatalf("the list has %+v", list)
		}
		_, err := p.restoreEntries(photos.ID)
		wantCode(t, err, wire.CodeChanged)
		if n := p.transfer(http.MethodGet, deleted, "").InTrash; n != 0 {
			t.Errorf("the transfer says that %d of its things can be put back", n)
		}
		if err := p.do(http.MethodPost, "/v1/transfers/"+deleted+"/restore", nil, nil); err == nil {
			t.Error("a folder that is not whole comes back with its transfer")
		}
	}
	id := p.erase(photos, other)
	check(id, wire.FileCounts{Total: 2, Done: 1, Failed: 1})
	p.transfer(http.MethodPost, id, "/retry")
	check(id, wire.FileCounts{Total: 2, Done: 1, Failed: 1})
	check(p.empty(), wire.FileCounts{Total: 1, Failed: 1})
	unlock()
	p.transfer(http.MethodPost, id, "/retry")
	p.gone(id, photos, other)
	p.awaitGone(path.Dir(trash))
	p.want(before)
	p.wantTrash(nil)
}

var three = regexp.MustCompile(`\b(3|three)\b`)

func TestPartThatCannotBeDeleted(t *testing.T) {
	t.Parallel()
	overEverySFTP(t, func(t *testing.T, p *place) {
		p.partStays(func(files, _ []string) {
			p.server.refuse(func(r request) bool {
				return r.method == "Remove" && slices.ContainsFunc(files, func(file string) bool { return path.Base(file) == path.Base(r.path) })
			})
		}, func() { p.server.refuse(nil) })
	})
}

// On this computer, the system does not let the engine delete these files. On a Mac, their owner has locked
// them. Linux keeps that for the administrator, but there a program can be started in a way in which it may
// delete files only in some folders.
func TestPartThatCannotBeDeletedOnThisComputer(t *testing.T) {
	t.Parallel()
	p := onThisComputer(start(t), t.TempDir())
	if runtime.GOOS == "darwin" {
		var locked []string
		flag := func(flag string) error {
			return exec.Command("chflags", append([]string{flag}, locked...)...).Run()
		}
		t.Cleanup(func() { flag("nouchg") }) // or nobody could delete what is left after a failure
		p.partStays(func(files, _ []string) {
			for _, file := range files {
				locked = append(locked, p.disk(file))
			}
			if err := flag("uchg"); err != nil {
				t.Fatal(err)
			}
		}, func() {
			if err := flag("nouchg"); err != nil {
				t.Fatal(err)
			}
		})
		return
	}
	again := func(wrap func(*exec.Cmd)) {
		t.Helper()
		if code := p.stop(syscall.SIGTERM); code != 0 {
			t.Errorf("the engine ended with code %d", code)
		}
		p.wrap = wrap
		p.launch()
	}
	p.partStays(func(_, others []string) {
		folders := []string{filepath.Dir(p.dirs.Config), p.outside}
		for _, folder := range others {
			folders = append(folders, plain.atFolder(p.disk(folder)))
		}
		again(mayDeleteOnlyIn(t, folders...))
	}, func() { again(nil) })
}

// mayDeleteOnlyIn lets the engine delete files only below some folders. It may still remove empty folders
// everywhere.
func mayDeleteOnlyIn(t *testing.T, folders ...string) func(*exec.Cmd) {
	t.Helper()
	args := []string{"setpriv", "--no-new-privs", "--landlock-access", "fs:remove-file"}
	for _, folder := range folders {
		args = append(args, "--landlock-rule", "path-beneath:remove-file:"+folder)
	}
	setpriv, err := exec.LookPath("setpriv")
	if err != nil {
		t.Skip("setpriv is not installed")
	}
	if out, err := exec.Command(setpriv, append(args[1:], "true")...).CombinedOutput(); err != nil {
		t.Skipf("this system cannot forbid a program to delete files: %v %s", err, out)
	}
	return func(c *exec.Cmd) {
		c.Args = append(slices.Clone(args), append([]string{c.Path}, c.Args[1:]...)...)
		c.Path = setpriv
	}
}

// A deletion was given up without knowing its end, and the thing has never left its place. Whoever empties
// the trash does not mean it. Chosen by itself, the entry goes and the thing stays.
func TestDeleteForGoodWhatNeverGotThere(t *testing.T) {
	t.Parallel()
	p := overSFTP(start(t), t.TempDir(), "")
	put(t, p.root, map[string]string{"docs/folder/precious.txt": "the only one", "docs/a.txt": "a"})
	before := inventory(t, p.root).without(t, "docs/a.txt")
	p.deletedNow("docs/a.txt")
	p.server.watch(func(r request, do func()) bool { return !r.isRename() }) // no such request ever arrives
	id := p.remove(p.sources("docs/folder")...)
	for !t.Failed() {
		if tr := p.await(id, "waiting", hasStopped); tr.State == wire.TransferFinished {
			break
		}
		p.transfer(http.MethodPost, id, "/resume")
	}
	p.server.watch(nil)
	if tr := p.transfer(http.MethodGet, id, ""); tr.Files.Failed != 1 {
		t.Fatalf("the deletion has not failed: %s", summary(tr))
	}
	entry := p.inTrash("docs/folder")[0]
	if n := p.totals(); !entry.Unclear || n.Things != 1 || n.Left != 1 {
		t.Errorf("nobody knows whether the folder is in the trash. The list says %+v, and the engine counts %+v", entry, n)
	}
	a := p.inTrash("docs/a.txt")
	p.gone(p.empty(), a...)
	erase := p.erase(entry)
	tr, skipped := p.finished(erase), p.items(erase, wire.ItemSkipped)
	if tr.Files != (wire.FileCounts{Total: 1, Skipped: 1}) || len(skipped) != 1 || skipped[0].Error == nil {
		t.Errorf("the thing has never left its place: %s, %+v", summary(tr), p.items(erase, ""))
	}
	p.wantTrash(nil)
	p.awaitGone("docs/.filebridge-trash")
	now := inventory(t, p.root)
	now.anyTime("docs")
	compareTrees(t, "the disk", now, before)
}
