//go:build unix

package acceptance

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A copy that replaces a file gives two things other names: the old file goes to the trash, and right
// after that the new one gets its name. These tests are about everything that can happen before,
// between and after the two.

var temporaryFile = regexp.MustCompile(`^\.?fb-[a-z0-9]+\.partial$`)

// unfinished returns the temporary files at the place.
func (p *place) unfinished() map[string]fs.FileInfo {
	p.t.Helper()
	all := map[string]fs.FileInfo{}
	err := filepath.WalkDir(p.root, func(full string, d fs.DirEntry, err error) error {
		if err == nil && temporaryFile.MatchString(d.Name()) {
			var info fs.FileInfo
			if info, err = d.Info(); err == nil {
				all[full[len(p.root)+1:]] = info
			}
		}
		if errors.Is(err, fs.ErrNotExist) {
			return nil // it has just gone
		}
		return err
	})
	if err != nil {
		p.t.Fatal(err)
	}
	return all
}

// arriving returns the temporary files that have a part of a large file. The marker of a transfer is small.
func (p *place) arriving() map[string]fs.FileInfo {
	p.t.Helper()
	all := p.unfinished()
	for name, info := range all {
		if info.Size() < 1000 {
			delete(all, name)
		}
	}
	return all
}

// afterCancel waits until nothing of a copy that has ended is on its way any more.
func (p *place) afterCancel(id string) wire.Transfer {
	p.t.Helper()
	for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(10 * time.Millisecond) {
		left := p.unfinished()
		busy := len(left) > 0
		for _, state := range []wire.ItemState{wire.ItemCopying, wire.ItemVerifying, wire.ItemCommitting, wire.ItemMoving} {
			busy = busy || len(p.items(id, state)) > 0
		}
		if !busy {
			return p.transfer(http.MethodGet, id, "")
		}
		if time.Now().After(deadline) {
			p.t.Fatalf("something stays on its way: %v, %s", left, inJSON(p.items(id, "")))
		}
	}
}

// waitFor waits for a channel, also in a server, but not longer than the test.
func waitFor(t *testing.T, c <-chan struct{}) {
	select {
	case <-c:
	case <-t.Context().Done():
	}
}

// happens waits for something that has to happen soon.
func (e *engine) happens(what string, c <-chan struct{}) {
	e.t.Helper()
	select {
	case <-c:
	case <-time.After(2 * time.Minute):
		e.t.Fatalf("it never happens that %s", what)
	}
}

// halfSent is a file on a server that sends the first half and then waits. It is not larger than it has to
// be, because the server takes a second to store a megabyte.
type halfSent struct {
	at      wire.Location
	text    string        // as readTree describes the file
	reached chan struct{} // closed when somebody wants the second half
	goOn    func()
}

func sendHalf(e *engine) *halfSent {
	e.t.Helper()
	server, h := hookedServer(e.t)
	content := strings.Repeat("a new version\n", 1<<20/14)
	server.WriteFile("/a.txt", content)
	at := wire.Location{Connection: e.addTrusted(server), Path: "a.txt"}
	l, err := e.list(at.Connection, "")
	if err != nil || len(l.Entries) != 1 || l.Entries[0].MTime == nil {
		e.t.Fatalf("%+v, %v", l, err)
	}
	wait := make(chan struct{})
	f := &halfSent{at: at, reached: make(chan struct{}), goOn: sync.OnceFunc(func() { close(wait) })}
	f.text = fmt.Sprintf("%x %d %d", sha256.Sum256([]byte(content)), len(content), l.Entries[0].MTime.Unix())
	reach := sync.OnceFunc(func() { close(f.reached) })
	h.set(func() {
		h.read = func(_ string, offset int64) error {
			if offset >= int64(len(content)/2) {
				reach()
				<-wait
			}
			return nil
		}
	})
	e.t.Cleanup(f.goOn)
	return f
}

// halfWayTo waits until a part of the file is at a place, and the rest is not.
func (f *halfSent) halfWayTo(p *place) {
	p.t.Helper()
	p.happens("the second half is read", f.reached)
	for deadline := time.Now().Add(time.Minute); len(p.arriving()) == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			p.t.Fatal("nothing of the first half has arrived")
		}
	}
}

// A new version is no secret for fewer people than the old one while it is on its way.
func TestNobodyElseCanReadTheNewVersion(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		for _, mode := range []fs.FileMode{0o600, 0o640} {
			folder := fmt.Sprintf("%o", mode)
			put(t, p.root, map[string]string{folder + "/a.txt": "the old version"})
			if err := errors.Join(os.Chmod(p.disk(folder), 0o755), os.Chmod(p.disk(folder+"/a.txt"), mode)); err != nil {
				t.Fatal(err)
			}
			before, file := inventory(t, p.root), sendHalf(p.engine)
			narrow := func() {
				t.Helper()
				for name, info := range p.arriving() {
					if info.Mode().Perm()&^mode != 0 {
						t.Errorf("%s has the rights %v, and the old file has %v", name, info.Mode(), mode)
					}
				}
			}
			id := p.copy(wire.Replace, p.at(folder), file.at)
			file.halfWayTo(p)
			narrow()
			file.goOn()
			p.await(id, "finished", func(tr wire.Transfer) bool {
				narrow()
				return tr.State == wire.TransferFinished
			})
			p.ended(id, wire.FileCounts{Total: 1, Done: 1, Replaced: 1})
			p.wantVersions(id, before, tree{folder + "/a.txt": file.text}, nil)
		}
	})
}

// As long as the new version is on its way, the old one has its name, and after a cancellation it
// keeps it.
func TestCancelledUploadReplacesNothing(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		for _, rule := range []string{wire.Replace, wire.Update} {
			put(t, p.root, map[string]string{rule + "/a.txt": "the old version", rule + "/b.txt": "beside it"})
			before, file := inventory(t, p.root), sendHalf(p.engine)
			before.anyTime(rule)
			id := p.copy(rule, p.at(rule), file.at)
			file.halfWayTo(p)
			if text := readFile(t, p.disk(rule+"/a.txt")); text != "the old version" {
				t.Errorf("during the upload, the file has %.40q", text)
			}
			if tr := p.transfer(http.MethodPost, id, "/cancel"); tr.State != wire.TransferCancelled {
				t.Errorf("not cancelled: %s", summary(tr))
			}
			file.goOn()
			if tr := p.afterCancel(id); tr.State != wire.TransferCancelled || tr.Files != (wire.FileCounts{Total: 1}) || len(tr.Warnings) != 0 {
				t.Errorf("in the end: %s", summary(tr))
			}
			p.wantVersions(id, before, nil, nil)
		}
	})
}

// A copy of many files is cancelled at some moment. What has begun to take a name also gets it, and
// everything else keeps its old version.
func TestCancelledWhileFilesAreReplaced(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		seed := rand.Uint64()
		t.Logf("seed %d", seed)
		random := rand.New(rand.NewPCG(seed, 0))
		if p.server != nil {
			p.server.watch(func(request, func()) bool { time.Sleep(time.Millisecond); return true })
		}
		source := onThisComputer(p.engine, t.TempDir())
		const files = 200
		write := func(p *place, version int) {
			t.Helper()
			things := map[string]string{}
			for i := range files {
				things[fmt.Sprintf("docs/%03d.txt", i)] = fmt.Sprintf("version %d of file %d", version, i)
			}
			put(t, p.root, things)
		}
		write(p, 0)
		now := inventory(t, p.root)
		// If the copy was faster than the cancellation, it proves nothing, and there is another one.
		for try := 1; ; try++ {
			write(source, try)
			id, some := p.copy(wire.Replace, p.at(""), source.at("docs")), 1+random.Int64N(files*3/4) // without one, only the time of the folder is new
			p.await(id, "in the middle", func(tr wire.Transfer) bool {
				return tr.State == wire.TransferFinished || tr.Files.Total == files && tr.Files.Done >= some
			})
			p.transfer(http.MethodPost, id, "/cancel")
			tr, all, fresh := p.afterCancel(id), readTree(t, source.root), tree{}
			for _, item := range p.items(id, wire.ItemDone) {
				fresh[item.Target.Path] = all[item.Source.Path]
			}
			if tr.Files != (wire.FileCounts{Total: files, Done: int64(len(fresh)), Replaced: int64(len(fresh))}) || len(tr.Warnings) != 0 {
				t.Errorf("%d files are done: %s", len(fresh), summary(tr))
			}
			now = p.wantVersions(id, now, fresh, nil)
			if len(fresh) < files {
				t.Logf("%d of %d files were replaced when the copy was cancelled", len(fresh), files)
				return
			}
			if try == 50 {
				t.Fatal("the copies are always faster than the cancellation, so this test proves nothing")
			}
		}
	})
}

// Whenever the engine is killed, every version is at one place, and the next engine finishes the copy.
// The files have many versions here, and none of them gets lost.
func TestKilledWhileFilesAreReplaced(t *testing.T) {
	t.Parallel()
	for i := range kills() {
		rule := []string{wire.Replace, wire.Update}[i%2]
		where := []string{"on this computer", "over SFTP"}[i/2%2]
		t.Run(fmt.Sprintf("%s %s %d", rule, where, i), func(t *testing.T) {
			t.Parallel()
			seed := rand.Uint64()
			t.Logf("seed %d", seed)
			random := rand.New(rand.NewPCG(seed, 0))
			var p *place
			if where == "over SFTP" {
				p = overSFTP(start(t), t.TempDir(), "")
				p.server.watch(func(request, func()) bool { time.Sleep(time.Millisecond); return true })
			} else {
				p = onThisComputer(start(t), t.TempDir())
			}
			source := onThisComputer(p.engine, t.TempDir())
			const files = 150
			for version := 0; ; version++ {
				for i := range files {
					name := fmt.Sprintf("docs/%d/%03d.txt", i%7, i)
					put(t, source.root, map[string]string{name: fmt.Sprintf("version %d of file %d", version, i)})
					changed := past.Add(time.Duration(version) * time.Hour)
					if err := os.Chtimes(source.disk(name), changed, changed); err != nil {
						t.Fatal(err)
					}
				}
				before := inventory(t, p.root)
				id := p.copy(rule, p.at(""), source.at("docs"))
				want := wire.FileCounts{Total: files, Done: files, Replaced: files}
				killed := false
				if version == 0 {
					want.Replaced = 0
				} else {
					killed = p.killDuringACopy(random, id, before)
				}
				if tr := p.ended(id, want); len(tr.Warnings) != 0 {
					t.Errorf("there are warnings: %s", summary(tr))
				}
				p.wantVersions(id, before, readTree(t, source.root), nil)
				if left := p.unfinished(); len(left) != 0 {
					t.Errorf("something half-copied stays: %v", left)
				}
				if killed && version >= 3 {
					return
				}
				if version == 30 {
					t.Fatal("the copies are always faster than the kill, so this test proves nothing")
				}
			}
		})
	}
}

// Old versions come back while the engine is killed again and again. Their names always belong to the new ones, so there
// is something at both places of each. That is no reason for a doubt: each gets another name, and none of them stays in
// the trash or in the list.
func TestKilledWhileOldVersionsComeBack(t *testing.T) {
	t.Parallel()
	for _, where := range []string{"on this computer", "over SFTP"} {
		t.Run(where, func(t *testing.T) {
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
			source := onThisComputer(p.engine, t.TempDir())
			const files = 200
			old, fresh, want := map[string]string{}, map[string]string{}, map[string]string{}
			for i := range files {
				name := fmt.Sprintf("docs/%d/%03d.txt", i%7, i)
				old[name], fresh[name] = fmt.Sprintf("old %d", i), fmt.Sprintf("new %d", i)
				want[name], want[strings.TrimSuffix(name, ".txt")+" (2).txt"] = fresh[name], old[name]
			}
			put(t, p.root, old)
			put(t, source.root, fresh)
			p.ended(p.copy(wire.Replace, p.at(""), source.at("docs")), wire.FileCounts{Total: files, Done: files, Replaced: files})
			var ids []string
			for _, entry := range p.trash() {
				ids = append(ids, entry.ID)
			}
			back, err := p.restoreEntries(ids...)
			if err != nil {
				t.Fatal(err)
			}
			for range kills() {
				time.Sleep(time.Duration(random.IntN(100)) * time.Millisecond)
				p.stop(syscall.SIGKILL)
				p.launch()
			}
			p.ended(back.ID, wire.FileCounts{Total: files, Done: files})
			p.wantTrash(nil)
			for name, text := range want {
				if got, err := os.ReadFile(p.disk(name)); err != nil || string(got) != text {
					t.Errorf("%s: %q, %v", name, got, err)
				}
			}
		})
	}
}

// killDuringACopy kills the engine at some moment of a copy, and perhaps the next one too. The next one
// runs when it returns. It returns false if the copy had ended before. before is what was at the place.
func (p *place) killDuringACopy(random *rand.Rand, id string, before tree) bool {
	p.t.Helper()
	part := random.Float64()
	p.await(id, "so far", func(tr wire.Transfer) bool {
		return tr.State != wire.TransferActive || part < 0.1 || float64(tr.Files.Done)/float64(max(tr.Files.Total, 1)) >= part
	})
	time.Sleep(time.Duration(random.IntN(5000)) * time.Microsecond)
	last := p.transfer(http.MethodGet, id, "")
	p.stop(syscall.SIGKILL)
	if last.State != wire.TransferActive && last.State != wire.TransferFinished {
		p.t.Errorf("before the kill: %s", summary(last))
	}
	if !p.remote {
		// A server may still be at work now, but on this computer nobody is.
		places := map[string]int{}
		for _, text := range inventory(p.t, p.root) {
			places[text]++
		}
		for name, text := range before {
			if !isFolder(text) && places[text] != 1 {
				p.t.Errorf("after the kill, the old version of %q is at %d places", name, places[text])
			}
		}
	}
	p.launch()
	if random.IntN(2) == 0 {
		time.Sleep(time.Duration(random.IntN(20)) * time.Millisecond)
		p.stop(syscall.SIGKILL)
		p.launch()
	}
	p.t.Logf("killed after %d of %d files", last.Files.Done, last.Files.Total)
	return last.State != wire.TransferFinished
}

// step is one of the two renames.
type step string

const (
	oldGoes  step = "the old file goes to the trash"
	newComes step = "the new file gets its name"
)

// replacement is a copy of one file over another one, at a server of its own.
type replacement struct {
	*place
	source *place
	rule   string
	before tree
	fresh  tree
	// For tests in which the server gets the same request twice: closed when the second one has come, and
	// when the first one has ended.
	second, first chan struct{}
}

const (
	oldVersion = "the old version"
	newVersion = "the new version, which is longer"
	theirs     = "of another program"
)

// replacing prepares a replacement of docs/a.txt. In theirs.txt is what another program can save under
// that name. It is later than both.
func replacing(e *engine, rule, program string) *replacement {
	e.t.Helper()
	r := &replacement{place: overSFTP(e, e.t.TempDir(), program), source: onThisComputer(e, e.t.TempDir()), rule: rule,
		second: make(chan struct{}), first: make(chan struct{})}
	put(e.t, r.root, map[string]string{"docs/a.txt": oldVersion, "docs/b.txt": "beside it", "theirs.txt": theirs})
	put(e.t, r.source.root, map[string]string{"a.txt": newVersion})
	later, last := past.Add(time.Hour), past.Add(1000*time.Hour)
	if err := errors.Join(os.Chtimes(r.source.disk("a.txt"), later, later), os.Chtimes(r.disk("theirs.txt"), last, last)); err != nil {
		e.t.Fatal(err)
	}
	r.before, r.fresh = inventory(e.t, r.root), readTree(e.t, r.source.root).under("docs")
	return r
}

func (r *replacement) begin() string {
	r.t.Helper()
	return r.copy(r.rule, r.at("docs"), r.source.at("a.txt"))
}

func (*replacement) step(q request) step {
	switch {
	case q.isRename() && q.path == "docs/a.txt":
		return oldGoes
	case q.isRename() && q.target == "docs/a.txt":
		return newComes
	}
	return ""
}

// sent returns how often the engine has asked the server for a step.
func (r *replacement) sent(which step) (n int) {
	r.server.mu.Lock()
	defer r.server.mu.Unlock()
	for _, q := range r.server.seen {
		if r.step(q) == which {
			n++
		}
	}
	return n
}

// save lets the other program save its version. Whatever has the name is overwritten, as many programs do.
func (r *replacement) save() {
	if err := os.Rename(r.disk("theirs.txt"), r.disk("docs/a.txt")); err != nil {
		r.t.Error(err)
	}
}

// check waits for the end and compares it with the disk. more are other versions that have to be in the
// trash as well.
func (r *replacement) check(id string, more ...string) {
	r.t.Helper()
	if tr := r.ended(id, wire.FileCounts{Total: 1, Done: 1, Replaced: 1}); len(tr.Warnings) != 0 {
		r.t.Errorf("there are warnings: %s", summary(tr))
	}
	r.wantVersions(id, r.before, r.fresh, map[string][]string{"docs/a.txt": more})
	r.nothingOverwritten()
}

// nothingOverwritten checks that the engine has not asked for a rename that replaces what has the name.
func (r *replacement) nothingOverwritten() {
	r.t.Helper()
	r.server.mu.Lock()
	defer r.server.mu.Unlock()
	for _, q := range r.server.seen {
		if q.method == "PosixRename" {
			r.t.Errorf("this rename would replace a file: %+v", q)
		}
	}
}

// wantOnce checks that something has a name, and that each of these versions of the file is at one
// place, which is that name or one that the list of the trash has.
func (p *place) wantOnce(name string, versions ...string) {
	p.t.Helper()
	now, named := inventory(p.t, p.root), map[string]bool{name: true}
	for _, entry := range p.trash() {
		named[onDisk(entry.Place)] = true
	}
	if !strings.HasPrefix(now[name], "-") {
		p.t.Errorf("no file has the name %q: %q", name, now[name])
	}
	for _, version := range versions {
		var places []string
		for at, text := range now {
			if strings.Contains(text, fmt.Sprintf(" %x ", sha256.Sum256([]byte(version)))) {
				places = append(places, at)
			}
		}
		if len(places) != 1 || !named[places[0]] {
			p.t.Errorf("the version %q is at %q", version, places)
		}
	}
}

// eachStep makes a replacement for each of the two renames and each rule. All servers belong to one
// engine. watch is asked about the renames of that kind only, with their number.
func eachStep(e *engine, watch func(r *replacement, n int32, do func()) bool) map[*replacement]step {
	e.t.Helper()
	all := map[*replacement]step{}
	for _, which := range []step{oldGoes, newComes} {
		for _, rule := range []string{wire.Replace, wire.Update} {
			r := replacing(e, rule, "")
			var number atomic.Int32
			r.server.watch(func(q request, do func()) bool {
				return r.step(q) != which || watch(r, number.Add(1), do)
			})
			all[r] = which
		}
	}
	return all
}

// The line breaks before or after the server has done one of the two renames, or the server is so slow
// that the engine gives up. The engine finds out what has happened, and goes on from there.
func TestAnswerAboutAReplacedFileIsLost(t *testing.T) {
	t.Parallel()
	for _, trouble := range []struct {
		name string
		done bool // before the engine gives up
		late bool // the engine gives up by itself
	}{
		{"the answer is lost", true, false},
		{"the request is lost", false, false},
		{"the answer is late", true, true},
		{"the server does it late", false, true},
	} {
		t.Run(trouble.name, func(t *testing.T) {
			t.Parallel()
			e, release := start(t), make(chan struct{})
			all := eachStep(e, func(r *replacement, n int32, do func()) bool {
				if n > 1 {
					waitFor(t, r.first) // as on a server that does one after the other
					return true
				}
				defer close(r.first)
				if trouble.done {
					do()
				}
				if trouble.late {
					waitFor(t, release)
					do()
				}
				return trouble.late // else the connection breaks
			})
			ids := map[*replacement]string{}
			for r := range all {
				ids[r] = r.begin()
			}
			if trouble.late {
				begin := time.Now()
				for r, which := range all {
					got := r.await(ids[r], "waiting", hasStopped)
					// What is done can also be found by looking, and that is fine.
					if got.State == wire.TransferFinished && !trouble.done || got.State == wire.TransferWaiting && got.Reason == nil || got.Files.Failed != 0 {
						t.Errorf("%s, %s: while the server is silent: %s", which, r.rule, summary(got))
					}
				}
				if took := time.Since(begin).Round(time.Second); took > 3*time.Minute {
					t.Errorf("the engine has given up after %v, but a rename has only one minute", took)
				} else {
					t.Logf("the engine has given up after %v", took)
				}
				close(release)
			}
			for r, which := range all {
				r.check(ids[r])
				want := map[step]int{oldGoes: 1, newComes: 1}
				if !trouble.done {
					want[which] = 2
				}
				if one, two := r.sent(oldGoes), r.sent(newComes); !trouble.late && (one != want[oldGoes] || two != want[newComes]) {
					t.Errorf("%s, %s: the engine has sent %d and %d renames, want %v", which, r.rule, one, two, want)
				}
				if t.Failed() {
					t.Fatalf("stopped after %s, %s", which, r.rule)
				}
			}
		})
	}
}

// The engine is killed when it has sent one of the two renames and knows nothing yet. In the second
// case, the server carries out the request of the dead engine only when the next one has looked, and has
// asked for the same again.
func TestKilledBetweenTheTwoRenames(t *testing.T) {
	t.Parallel()
	for _, done := range []bool{true, false} {
		t.Run(fmt.Sprintf("it is done %t", done), func(t *testing.T) {
			t.Parallel()
			e, arrived, killed := start(t), make(chan struct{}, 4), make(chan struct{})
			all := eachStep(e, func(r *replacement, n int32, do func()) bool {
				switch {
				case n == 1 && done:
					do()
					arrived <- struct{}{}
					waitFor(t, killed)
					return false
				case n == 1:
					arrived <- struct{}{}
					waitFor(t, killed)
					waitFor(t, r.second)
					do()
					close(r.first)
					return false
				case n == 2 && !done:
					close(r.second)
					waitFor(t, r.first)
				}
				return true
			})
			ids := map[*replacement]string{}
			for r := range all {
				ids[r] = r.begin()
			}
			for range all {
				e.happens("every rename arrives at its server", arrived)
			}
			e.stop(syscall.SIGKILL)
			close(killed)
			e.launch()
			for r, which := range all {
				r.check(ids[r])
				if n := r.sent(which); done && n != 1 {
					t.Errorf("%s, %s: the engine has sent %d renames, although the first one was done", which, r.rule, n)
				}
				if t.Failed() {
					t.Fatalf("stopped after %s, %s", which, r.rule)
				}
			}
		})
	}
}

// The new version has its name, but the engine did not live to write that down, and then another
// program saves the file. That is the latest version, and it stays where it is.
func TestNewVersionIsChangedAfterAKill(t *testing.T) {
	t.Parallel()
	e := start(t)
	arrived, killed := make(chan struct{}, 2), make(chan struct{})
	ids := map[*replacement]string{}
	for _, rule := range []string{wire.Replace, wire.Update} {
		r := replacing(e, rule, "")
		r.server.watch(func(q request, do func()) bool {
			if r.step(q) != newComes {
				return true
			}
			do()
			arrived <- struct{}{}
			waitFor(t, killed)
			return false
		})
		ids[r] = r.begin()
	}
	for range ids {
		e.happens("the new version gets its name", arrived)
	}
	e.stop(syscall.SIGKILL)
	close(killed)
	for r := range ids {
		r.save()
	}
	e.launch()
	for r, id := range ids {
		reason := r.leftAlone(id)
		if reason.Code != wire.CodeChanged || !strings.Contains(reason.Message, ".filebridge-trash") {
			t.Errorf("%s: the reason does not say where the old version is: %+v", r.rule, reason)
		}
		if got := inventory(t, r.root)["docs/a.txt"]; got != r.before["theirs.txt"] {
			t.Errorf("%s: the file is %q, want %q", r.rule, got, r.before["theirs.txt"])
		}
		r.wantOnce("docs/a.txt", oldVersion, theirs)
		if entries := r.trash(); len(entries) != 1 || !entries[0].Replaced || entries[0].Path != "docs/a.txt" {
			t.Errorf("%s: the list of the trash is %s", r.rule, inJSON(entries))
		}
	}
}

// Whoever cancels a copy at the moment in which a file is replaced gets the old version or the new one
// under the name, and never nothing. Until that is certain, the transfer stays in the list, and nobody
// else works there.
func TestCancelledBetweenTheTwoRenames(t *testing.T) {
	t.Parallel()
	for _, which := range []step{oldGoes, newComes} {
		for _, done := range []bool{false, true} {
			for rule, program := range map[string]string{wire.Replace: "", wire.Update: openSSH()} {
				t.Run(fmt.Sprintf("%s, it is done %t, %s", which, done, rule), func(t *testing.T) {
					t.Parallel()
					r := replacing(start(t), rule, program)
					arrived, release := make(chan struct{}), make(chan struct{})
					var once atomic.Bool
					r.server.watch(func(q request, do func()) bool {
						if r.step(q) != which || once.Swap(true) {
							return true
						}
						if done {
							do()
						}
						close(arrived)
						waitFor(t, release)
						return true
					})
					id := r.begin()
					r.happens("the rename arrives", arrived)
					if tr := r.transfer(http.MethodPost, id, "/cancel"); tr.State != wire.TransferCancelled {
						t.Errorf("not cancelled: %s", summary(tr))
					}
					forget := func() error { return r.do(http.MethodDelete, "/v1/transfers/"+id, nil, nil) }
					wantCode(t, forget(), wire.CodeInUse)
					wantCode(t, r.do(http.MethodDelete, "/v1/connections/"+r.connection, nil, nil), wire.CodeInUse)
					_, err := r.ask(wire.NewTransfer{Operation: wire.OperationDelete, Sources: r.sources("docs/a.txt")})
					if e := wantCode(t, err, wire.CodeInUse); e.Details == nil || e.Details.Transfer != id {
						t.Errorf("the answer names %+v, not %s", e.Details, id)
					}
					close(release)
					tr, inTrash := r.afterCancel(id), 1
					if tr.State != wire.TransferCancelled || len(tr.Warnings) != 0 {
						t.Errorf("in the end: %s", summary(tr))
					}
					switch {
					case tr.Files == wire.FileCounts{Total: 1, Done: 1, Replaced: 1}:
						r.wantVersions(id, r.before, r.fresh, nil)
					case tr.Files == wire.FileCounts{Total: 1} && which == oldGoes && !done:
						// The old file was still there when the copy was cancelled.
						r.before.anyTime("docs")
						r.wantVersions(id, r.before, nil, nil)
						inTrash = 0
					default:
						t.Errorf("one file has its name, and the other one is in the trash or deleted: %s", summary(tr))
					}
					r.nothingOverwritten()
					if err := forget(); err != nil {
						t.Errorf("when all is done: %v", err)
					}
					if entries := r.trash(); len(entries) != inTrash {
						t.Errorf("without its transfer, the list of the trash is %s", inJSON(entries))
					}
				})
			}
		}
	}
}

// Another program saves the file while the new version is on its way.
func TestFileIsSavedDuringTheUpload(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		for _, rule := range []string{wire.Replace, wire.Update} {
			for _, way := range []string{"in place", "with a new file"} {
				folder := rule + " " + way
				name := folder + "/a.txt"
				put(t, p.root, map[string]string{name: oldVersion})
				file := sendHalf(p.engine)
				id := p.copy(rule, p.at(folder), file.at)
				file.halfWayTo(p)
				at, later := p.disk(name), time.Now().Add(time.Hour)
				if way == "with a new file" {
					at += " that is new"
				}
				err := errors.Join(os.WriteFile(at, []byte(theirs), 0o600), os.Chtimes(at, later, later))
				if err == nil && at != p.disk(name) {
					err = os.Rename(at, p.disk(name))
				}
				if err != nil {
					t.Fatal(err)
				}
				before := inventory(t, p.root)
				before.anyTime(folder)
				for left := range p.unfinished() {
					delete(before, left)
				}
				file.goOn()
				if rule == wire.Replace {
					p.ended(id, wire.FileCounts{Total: 1, Done: 1, Replaced: 1})
					p.wantVersions(id, before, tree{name: file.text}, nil)
					continue
				}
				// An update replaces only the version that it has seen, and this one is later than its own.
				if tr := p.finished(id); tr.Files.Done != 0 || tr.Files.Skipped+tr.Files.Failed != 1 {
					t.Errorf("%s: %s", folder, summary(tr))
				}
				p.afterCancel(id)
				p.wantVersions(id, before, nil, nil)
			}
		}
	})
}

// Another program saves the file in the last moment, when the engine has just looked, or in the moment
// in which nothing has the name.
func TestFileIsSavedBetweenTheTwoRenames(t *testing.T) {
	t.Parallel()
	for _, which := range []step{oldGoes, newComes} {
		for _, rule := range []string{wire.Replace, wire.Update} {
			for name, program := range map[string]string{"": "", " with OpenSSH": openSSH()} {
				t.Run(fmt.Sprintf("right before %s, %s%s", which, rule, name), func(t *testing.T) {
					t.Parallel()
					r := replacing(start(t), rule, program)
					var once atomic.Bool
					r.server.watch(func(q request, _ func()) bool {
						if r.step(q) == which && !once.Swap(true) {
							r.save()
						}
						return true
					})
					id := r.begin()
					r.finished(id)
					saved := r.before["theirs.txt"]
					delete(r.before, "theirs.txt")
					switch {
					case rule == wire.Update && which == oldGoes:
						r.wantOnce("docs/a.txt", theirs)
					case rule == wire.Update:
						r.wantOnce("docs/a.txt", oldVersion, theirs)
					case which == oldGoes:
						r.before["docs/a.txt"] = saved // the program has overwritten the old version itself
						r.check(id)
					default:
						r.check(id, saved)
					}
					r.nothingOverwritten()
				})
			}
		}
	}
}

// A program that waits for the file to go away makes it again each time. After ten times the engine
// gives up, and every one of these files is still there.
func TestFileIsMadeAgainEachTime(t *testing.T) {
	t.Parallel()
	r := replacing(start(t), wire.Replace, openSSH())
	var mu sync.Mutex
	versions, busy := []string{oldVersion}, true // guarded by mu
	r.server.watch(func(q request, _ func()) bool {
		mu.Lock()
		defer mu.Unlock()
		if r.step(q) != newComes || !busy {
			return true
		}
		f, err := os.OpenFile(r.disk("docs/a.txt"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return true
		}
		version := fmt.Sprintf("made again, number %d", len(versions))
		if _, err := f.WriteString(version); errors.Join(err, f.Close()) != nil {
			t.Error(err)
		}
		versions = append(versions, version)
		return true
	})
	id := r.begin()
	r.ended(id, wire.FileCounts{Total: 1, Failed: 1})
	r.afterCancel(id)
	mu.Lock()
	busy = false
	if n := len(versions) - 1; n < 9 || n > 12 {
		t.Errorf("the engine has given up after %d times", n)
	}
	mu.Unlock()
	r.wantOnce("docs/a.txt", versions...)

	// Without that program it works.
	r.transfer(http.MethodPost, id, "/retry")
	r.ended(id, wire.FileCounts{Total: 1, Done: 1, Replaced: 1})
	r.wantOnce("docs/a.txt", append(versions, newVersion)...)
	if text := readFile(t, r.disk("docs/a.txt")); text != newVersion {
		t.Errorf("the file has %q", text)
	}
	r.nothingOverwritten()
}

// Another program makes the file whenever nothing has its name, and never overwrites one itself. On this
// computer that moment is very short, so nobody can say when it meets it. But then too, no version gets lost.
func TestFileIsSavedAllTheTime(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		source := onThisComputer(p.engine, t.TempDir())
		put(t, p.root, map[string]string{"docs/a.txt": oldVersion})
		stop, saved := make(chan struct{}), make(chan []string, 1)
		go func() {
			var all []string
			defer func() { saved <- all }()
			next := p.disk("next version")
			for n := 1; ; n++ {
				version := fmt.Sprintf("version %d of another program", n)
				if err := os.WriteFile(next, []byte(version), 0o600); err != nil {
					t.Error(err)
					return
				}
				for os.Link(next, p.disk("docs/a.txt")) != nil { // something has the name
					select {
					case <-stop:
						if err := os.Remove(next); err != nil {
							t.Error(err)
						}
						return
					default:
					}
				}
				all = append(all, version)
				if err := os.Remove(next); err != nil {
					t.Error(err)
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
		}()
		stopped := sync.OnceValue(func() []string { close(stop); return <-saved })
		defer stopped()
		const rounds = 30
		versions := []string{oldVersion}
		for i := range rounds {
			version := fmt.Sprintf("version %d of the copy", i)
			put(t, source.root, map[string]string{fmt.Sprint(i, "/a.txt"): version})
			id := p.copy(wire.Replace, p.at("docs"), source.at(fmt.Sprint(i, "/a.txt")))
			switch tr := p.finished(id); tr.Files {
			case wire.FileCounts{Total: 1, Done: 1, Replaced: 1}:
				versions = append(versions, version)
			case wire.FileCounts{Total: 1, Failed: 1}: // the other program was always quicker
			default:
				t.Errorf("copy %d: %s", i, summary(tr))
			}
			p.afterCancel(id)
		}
		all := stopped()
		t.Logf("%d of %d copies are done, and the other program has saved %d versions", len(versions)-1, rounds, len(all))
		versions = append(versions, all...)
		p.wantOnce("docs/a.txt", versions...)
		if n := len(p.trash()); n != len(versions)-1 {
			t.Errorf("there are %d versions in the trash, want %d", n, len(versions)-1)
		}
	})
}
