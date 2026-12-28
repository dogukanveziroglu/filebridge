//go:build unix

package acceptance

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A move to another connection copies everything, and then the originals go to the trash beside their old place. These
// tests are about engines, servers, disks and other programs that step in. After each of them, the last version of every
// file has to be at its old place, or at one that the list of the trash names, and what counts as moved has its copy.

// crossing is a move of things in the folder "things" of one place to another connection of the same engine.
type crossing struct {
	t      *testing.T
	from   *place
	to     wire.Location            // the target folder
	copies func() map[string]string // the hashes of all files in the target folder, by their paths
	names  []string                 // of what is chosen
	latest map[string]string        // the hashes of the last versions of all files in "things", by their paths
	open   string                   // the name of files that somebody has open, and writes into wherever they are
}

func hashed(content string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(content))) }

// hashes returns the hashes of all files below a folder of the disk, by their paths.
func hashes(t *testing.T, root string) map[string]string {
	t.Helper()
	all := map[string]string{}
	for name, text := range readTree(t, root) {
		if !strings.HasSuffix(name, "/") {
			all[name], _, _ = strings.Cut(text, " ")
		}
	}
	return all
}

// crossTo prepares a move of these things, which are written first. The paths begin with the name of what is chosen.
func crossTo(from, to *place, folder string, things map[string]string) *crossing {
	from.t.Helper()
	put(from.t, to.root, map[string]string{folder + "/": ""})
	c := &crossing{t: from.t, from: from, to: to.at(folder)}
	c.copies = func() map[string]string {
		all := map[string]string{}
		for name, hash := range hashes(c.t, to.disk(c.to.Path)) { // others can be at work beside it
			all[c.to.Path+"/"+name] = hash
		}
		return all
	}
	c.fill(things)
	return c
}

// crossToMemory is crossTo for a server that has its files in memory.
func crossToMemory(from *place, server *testssh.Server, things map[string]string) *crossing {
	from.t.Helper()
	server.Mkdir("/there")
	c := &crossing{t: from.t, from: from, to: wire.Location{Connection: from.addTrusted(server), Path: "there"}, copies: func() map[string]string {
		all := map[string]string{}
		for name, content := range server.Tree("/") {
			if !strings.HasSuffix(name, "/") {
				all[name] = hashed(content)
			}
		}
		return all
	}}
	c.fill(things)
	return c
}

func (c *crossing) fill(things map[string]string) {
	c.t.Helper()
	below, chosen := map[string]string{}, map[string]bool{}
	for name, content := range things {
		below["things/"+name] = content
		first, _, _ := strings.Cut(name, "/")
		chosen[first] = true
	}
	put(c.t, c.from.root, below)
	c.names, c.latest = slices.Sorted(maps.Keys(chosen)), hashes(c.t, c.from.root)
}

func (c *crossing) begin() string {
	c.t.Helper()
	return c.from.begin(wire.NewTransfer{Operation: wire.OperationMove, Sources: c.from.sources(c.chosen()...), Target: &c.to})
}

func (c *crossing) chosen() (paths []string) {
	for _, name := range c.names {
		paths = append(paths, "things/"+name)
	}
	return paths
}

// isAtOrIn reports whether a path is that of a thing, or of something in it, and returns the rest of the path.
func isAtOrIn(at, thing string) (rest string, ok bool) {
	rest, ok = strings.CutPrefix(at+"/", thing+"/")
	return strings.TrimSuffix("/"+rest, "/"), ok
}

// accounted checks that nothing is lost: the last version of every file is at its old place or at one that the list of
// the trash names, and the list has everything that is in the trash. When originals were deleted for good, a copy is
// good enough.
func (c *crossing) accounted(when string, areDeleted bool) {
	c.t.Helper()
	entries, disk, copied := c.from.trash(), hashes(c.t, c.from.root), map[string]bool{}
	if areDeleted {
		for _, hash := range c.copies() {
			copied[hash] = true
		}
	}
	for at, hash := range c.latest {
		places := []string{at}
		for _, entry := range entries {
			if rest, ok := isAtOrIn(at, entry.Path); ok {
				places = append(places, entry.Place+rest)
			}
		}
		if !copied[hash] && !slices.ContainsFunc(places, func(place string) bool { return disk[place] == hash }) {
			c.t.Errorf("%s: the last version of %q is lost, it is at none of %q", when, at, places)
		}
	}
	for at := range disk {
		inList := func(entry wire.TrashEntry) bool { _, ok := isAtOrIn(at, entry.Place); return ok }
		if strings.Contains("/"+at, "/.filebridge-trash/") && !slices.ContainsFunc(entries, inList) {
			c.t.Errorf("%s: %q is in the trash and in no list", when, at)
		}
	}
}

// proven checks that everything that counts as moved is in the trash and has a copy of each file in it, and that the
// transfer counts as many. What was written into the trash after the last look is not compared here, see emptied.
func (c *crossing) proven(id string) wire.Originals {
	c.t.Helper()
	tr := c.from.transfer(http.MethodGet, id, "")
	if tr.Originals == nil || tr.Originals.Total != int64(len(c.names)) {
		c.t.Fatalf("the originals of %s are %s, but %d things were chosen", summary(tr), inJSON(tr.Originals), len(c.names))
	}
	disk, copies, good := hashes(c.t, c.from.root), c.copies(), int64(0)
	for _, entry := range c.from.trash() {
		if entry.Transfer != id || entry.Problem != nil || entry.Unclear {
			continue
		}
		good++
		if entry.MovedTo == nil || entry.MovedTo.Connection != c.to.Connection {
			c.t.Errorf("nobody can tell where the copy is: %s", inJSON(entry))
			continue
		}
		for at, hash := range disk {
			if rest, ok := isAtOrIn(at, entry.Place); ok && copies[entry.MovedTo.Path+rest] != hash && path.Base(at) != c.open {
				c.t.Errorf("%q counts as moved, but %q is not what %q is", entry.Path, entry.MovedTo.Path+rest, at)
			}
		}
	}
	if good != tr.Originals.Done {
		c.t.Errorf("%d originals are in the trash without a problem, but the transfer says %s", good, inJSON(tr.Originals))
	}
	return *tr.Originals
}

// checked waits for the end and checks what has to be true after every move. It returns the numbers of the originals.
func (c *crossing) checked(id string) wire.Originals {
	c.t.Helper()
	c.from.finished(id)
	c.accounted("at the end", false)
	return c.proven(id)
}

// allMoved is checked for a move that has to do everything.
func (c *crossing) allMoved(id string) {
	c.t.Helper()
	tr := c.from.finished(id)
	if tr.Files.Done != tr.Files.Total || tr.Reason != nil || len(tr.Warnings) != 0 {
		c.t.Errorf("not everything was copied: %s, %s", summary(tr), inJSON(c.from.items(id, wire.ItemFailed)))
	}
	if got := c.checked(id); got.Done != got.Total || got.Failed != 0 {
		c.t.Errorf("not every original has gone: %s, %s", inJSON(got), inJSON(c.from.items(id, wire.ItemFailed)))
	}
}

// emptied deletes for good what an erase of everything takes, twice, as a script does every night. The last version of
// every file is still somewhere then.
func (c *crossing) emptied() {
	c.t.Helper()
	for i := range 2 {
		if seen := c.from.totals(); seen.Things > 0 {
			tr, err := c.from.askErase(c.from.all(seen))
			if err != nil {
				c.t.Fatalf("emptying the trash with %s: %v", inJSON(seen), err)
			}
			c.from.finished(tr.ID)
		}
		c.accounted(fmt.Sprintf("after the trash was emptied %d times", i+1), true)
	}
}

// share returns how much of something is done, between 0 and 1.
func share(done, total int64) float64 { return float64(done) / float64(max(total, 1)) }

// manyThings are files and folders for a move that takes a moment.
func manyThings(n int) map[string]string {
	things := map[string]string{}
	for i := range n {
		name := fmt.Sprintf("%03d", i)
		if i%3 > 0 {
			things[name] = "file " + name
			continue
		}
		things[name+"/a.txt"], things[name+"/sub/b.txt"], things[name+"/empty/"] = "a in "+name, "b in "+name, ""
	}
	return things
}

// twoPlaces makes both ends of a move. Each change at a server takes a moment.
func twoPlaces(e *engine, i int) (way string, from, to *place) {
	e.t.Helper()
	server := func() *place {
		p := overSFTP(e, e.t.TempDir(), "")
		p.server.watch(func(request, func()) bool { time.Sleep(time.Millisecond); return true })
		return p
	}
	switch i % 3 {
	case 0:
		return "from this computer to a server", onThisComputer(e, e.t.TempDir()), server()
	case 1:
		return "from a server to this computer", server(), onThisComputer(e, e.t.TempDir())
	}
	return "between two servers", server(), server()
}

// Criterion 2 of the moves between two connections: whenever the engine is killed, every file is at its old place or in
// the trash beside it. The next engine moves the rest, everything has its copy, and all of it can come back.
func TestKilledDuringAMoveToAnotherConnection(t *testing.T) {
	t.Parallel()
	for i := range kills() {
		originals := i/3%2 == 1
		half := map[bool]string{false: "while files are copied", true: "while the originals go"}[originals]
		t.Run(fmt.Sprintf("%s %d", half, i), func(t *testing.T) {
			t.Parallel()
			seed := rand.Uint64()
			random := rand.New(rand.NewPCG(seed, 0))
			way, from, to := twoPlaces(start(t), i)
			t.Logf("%s, seed %d", way, seed)
			const things = 90
			c := crossTo(from, to, "there", manyThings(things))
			before, copied := inventory(t, from.root), readTree(t, from.disk("things"))
			// If the move was faster than the kill, it proves nothing, and there is another one.
			for try := 0; ; try++ {
				folder := fmt.Sprintf("there/%d", try)
				put(t, to.root, map[string]string{folder + "/": ""})
				c.to.Path = folder
				id := c.begin()
				killed := c.killDuring(random, id, originals, before)
				c.allMoved(id)
				wantTree(t, to.disk(folder), copied)
				var ways []rename
				trash := from.trashOf("things", id)
				for _, name := range c.names {
					ways = append(ways, rename{"things/" + name, trash + "/" + name})
				}
				from.want(before.after(t, []string{path.Dir(trash), trash}, ways...))
				from.whole(from.restore(id), things)
				from.tidyTrash("things")
				before.anyTime("things")
				from.want(before)
				if killed || t.Failed() {
					return
				}
				if try == 30 {
					t.Fatal("the moves are always faster than the kill, so this test proves nothing")
				}
			}
		})
	}
}

// killDuring kills the engine at some moment of one half of a move, and perhaps the next one too. The next one runs when
// it returns. It returns false if that half had not begun, or had ended before.
func (c *crossing) killDuring(random *rand.Rand, id string, originals bool, before tree) bool {
	c.t.Helper()
	p, part := c.from, random.Float64()
	isIn := func(tr wire.Transfer) bool {
		hasCopied := tr.Scanned && tr.Files.Done == tr.Files.Total
		return tr.State == wire.TransferActive && originals == hasCopied && (!originals || tr.Originals.Done < tr.Originals.Total)
	}
	p.await(id, "so far", func(tr wire.Transfer) bool {
		if tr.State != wire.TransferActive {
			return true
		}
		if originals {
			return isIn(tr) && share(tr.Originals.Done, tr.Originals.Total) >= part
		}
		return part < 0.1 || share(tr.Files.Done, tr.Files.Total) >= part
	})
	time.Sleep(time.Duration(random.IntN(3000)) * time.Microsecond)
	last := p.transfer(http.MethodGet, id, "")
	p.stop(syscall.SIGKILL)
	p.untidy = true // right after the last thing has gone from there, only the dead engine knew the empty folder
	if last.State != wire.TransferActive && last.State != wire.TransferFinished {
		c.t.Errorf("before the kill: %s", summary(last))
	}
	if !p.remote {
		// A server may still be at work now, but on this computer nobody is.
		p.nothingLost(before)
	}
	p.launch()
	if random.IntN(2) == 0 {
		time.Sleep(time.Duration(random.IntN(20)) * time.Millisecond)
		p.stop(syscall.SIGKILL)
		p.launch()
	}
	c.t.Logf("killed after %d of %d files, and %d of %d originals", last.Files.Done, last.Files.Total, last.Originals.Done, last.Originals.Total)
	return isIn(last)
}

// edit is what somebody does with an original while nobody knows whether it has gone.
type edit string

const (
	noEdit      edit = "nobody edits it"
	newFile     edit = "a new file in the folder"
	otherInside edit = "another version of a file in the folder"
	otherFile   edit = "another version of the file"
)

// lostOriginal is a move of one thing from a server of its own. The first rename that takes it away has trouble.
type lostOriginal struct {
	*crossing
	target    *place
	thing, id string
	edit      edit
	arrived   chan struct{} // closed when the rename has come, and somebody has edited the thing
	over      chan struct{} // closed when the server has done with it
}

// write edits the thing, which is at this place.
func (l *lostOriginal) write(at string) {
	inside := map[edit]string{newFile: "/new.txt", otherInside: "/sub/b.txt", otherFile: ""}
	below, ok := inside[l.edit]
	if !ok {
		return
	}
	content := "written at the last moment, " + string(l.edit)
	if err := plain.WriteFile(l.from.disk(at+below), []byte(content), 0o600); err != nil {
		l.t.Error(err)
	}
	l.latest[l.thing+below] = hashed(content)
}

// Criterion 3 of the moves between two connections: the answer to the rename of an original is lost or comes late, or the
// engine is killed before it, and meanwhile somebody writes into the original. Then it does not count as moved, wherever
// it is, the list names the place, and nobody deletes what is new in it by emptying the trash.
func TestAnswerAboutAnOriginalIsLost(t *testing.T) {
	t.Parallel()
	for _, trouble := range []struct {
		name string
		done bool // before the edit
		late bool // the engine gives up by itself, or the server goes on with what a dead engine has sent
		kill bool
	}{
		{"the answer is lost", true, false, false},
		{"the request is lost", false, false, false},
		{"the answer is late", true, true, false},
		{"the server does it late", false, true, false},
		{"the engine is killed when it is done", true, false, true},
		{"the engine is killed before it is done", false, false, true},
		{"the engine is killed and the server does it late", false, true, true},
	} {
		t.Run(trouble.name, func(t *testing.T) {
			t.Parallel()
			e := start(t)
			to := onThisComputer(e, t.TempDir())
			killed, release := make(chan struct{}), make(chan struct{})
			var all []*lostOriginal
			for _, what := range []edit{noEdit, newFile, otherInside, otherFile} {
				l := &lostOriginal{target: to, edit: what, thing: "things/docs", arrived: make(chan struct{}), over: make(chan struct{})}
				things := map[string]string{"docs/a.txt": "a", "docs/sub/b.txt": "b"}
				if what == otherFile {
					l.thing, things = "things/a.txt", map[string]string{"a.txt": "a"}
				}
				l.crossing = crossTo(overSFTP(e, t.TempDir(), ""), to, string(what), things)
				var renames atomic.Int32
				l.from.server.watch(func(r request, do func()) bool {
					if !r.isRename() || r.path != l.thing {
						return true
					}
					if renames.Add(1) > 1 {
						waitFor(t, l.over) // as on a server that does one after the other
						return true
					}
					defer close(l.over)
					at := r.path
					if trouble.done {
						do()
						at = r.target
					}
					l.write(at)
					close(l.arrived)
					if trouble.kill {
						waitFor(t, killed)
					}
					if trouble.late {
						waitFor(t, release)
						do()
					}
					return trouble.late // else the connection breaks
				})
				all = append(all, l)
			}
			for _, l := range all {
				l.id = l.begin()
			}
			for _, l := range all {
				e.happens("the rename arrives", l.arrived)
			}
			if trouble.kill {
				e.stop(syscall.SIGKILL)
				close(killed)
				e.launch()
			}
			if trouble.late {
				for _, l := range all {
					got := l.from.await(l.id, "waiting", hasStopped)
					if got.Originals.Done != 0 && !trouble.done || got.State == wire.TransferWaiting && got.Reason == nil {
						t.Errorf("%s: while the server is silent: %s, %s", l.edit, summary(got), inJSON(got.Originals))
					}
				}
				close(release)
			}
			for _, l := range all {
				e.happens("the server has done with the rename", l.over)
				got, renames := l.checked(l.id), len(l.from.server.renames(l.thing))
				if l.edit == noEdit {
					want := map[bool]int{true: 1, false: 2}[trouble.done]
					if got.Done != 1 || got.Failed != 0 || !trouble.late && renames != want {
						t.Errorf("%s: %s after %d renames, want %d; %s", l.edit, inJSON(got), renames, want, inJSON(l.from.items(l.id, "")))
					}
					l.emptied()
					continue
				}
				if got.Done != 0 || got.Failed != 1 || renames != 1 {
					t.Errorf("%s: %s after %d renames", l.edit, inJSON(got), renames)
				}
				l.staysNamed()
				l.emptied()
				l.triedAgain()
			}
		})
	}
}

// staysNamed checks what clients hear about an original with something new in it.
func (l *lostOriginal) staysNamed() {
	l.t.Helper()
	failed := l.from.items(l.id, wire.ItemFailed)
	if len(failed) != 1 || failed[0].Error == nil || failed[0].Target != nil || failed[0].Source.Path != l.thing {
		l.t.Errorf("%s: no item says why it has not gone: %s", l.edit, inJSON(l.from.items(l.id, "")))
		return
	}
	item, entries := failed[0], l.from.trash()
	_, err := plain.Lstat(l.from.disk(l.thing))
	isInTrash := errors.Is(err, os.ErrNotExist)
	switch {
	case isInTrash && (item.Trashed == nil || len(entries) != 1 || item.Trashed.Path != entries[0].Place):
		l.t.Errorf("%s: it is in the trash, but the item is %s, and the list %s", l.edit, inJSON(item), inJSON(entries))
	case isInTrash && !entries[0].Unclear && (entries[0].Problem == nil || entries[0].Problem.Code != wire.CodeChanged):
		l.t.Errorf("%s: the list does not say that it was changed: %s", l.edit, inJSON(entries))
	case !isInTrash && len(entries) > 0 && !entries[0].Unclear:
		l.t.Errorf("%s: it is at its old place, but the list has %s", l.edit, inJSON(entries))
	}
}

// triedAgain checks that another try does not take the original away either, and that a new move of what is at its old
// place takes everything. If the original is in the trash, somebody has to look at it first, and the answer says so.
func (l *lostOriginal) triedAgain() {
	l.t.Helper()
	err := l.from.do(http.MethodPost, "/v1/transfers/"+l.id+"/retry", nil, nil)
	if _, gone := plain.Lstat(l.from.disk(l.thing)); err != nil && (gone == nil || wire.CodeOf(err) != wire.CodeChanged) {
		l.t.Errorf("%s: another try: %v", l.edit, err)
	}
	l.from.finished(l.id)
	l.accounted("after another try", false)
	if got := l.proven(l.id); got.Done != 0 || got.Failed != 1 {
		l.t.Errorf("%s: after another try: %s, %s", l.edit, inJSON(got), inJSON(l.from.items(l.id, wire.ItemFailed)))
	}
	if _, err := plain.Lstat(l.from.disk(l.thing)); err != nil {
		return
	}
	if entries := l.from.trash(); len(entries) != 0 {
		l.t.Errorf("%s: the server has said that it is at its old place, but the list has %s", l.edit, inJSON(entries))
	}
	l.to.Path += " again"
	if err := plain.Mkdir(l.target.disk(l.to.Path), 0o700); err != nil {
		l.t.Fatal(err)
	}
	l.allMoved(l.begin())
	l.emptied()
}

// The same over WebDAV, where a gateway in front of the server can give up for it. A rename that is certainly not done is
// not tried here, because the engine waits five minutes until it believes that.
func TestAnswerAboutAnOriginalIsLostOverWebDAV(t *testing.T) {
	t.Parallel()
	e := start(t)
	to := onThisComputer(e, t.TempDir())
	type run struct {
		*lostOriginal
		trouble davTrouble
	}
	var all []run
	for _, trouble := range []davTrouble{
		{"no answer", 0, true, false},
		{"a gateway that has given up", http.StatusGatewayTimeout, true, false},
		{"a gateway that gives up too early", http.StatusGatewayTimeout, false, true},
		{"an error after the end", http.StatusInternalServerError, true, false},
	} {
		for _, what := range []edit{noEdit, newFile, otherInside} {
			root := t.TempDir()
			server := startDavServer(t, root)
			l := &lostOriginal{target: to, edit: what, thing: "things/docs"}
			var once sync.Once
			answer := server.Config.Handler
			server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				goal, err := url.Parse(r.Header.Get("Destination"))
				if r.Method == "MOVE" && err == nil {
					at := l.thing
					if trouble.done {
						at = strings.TrimPrefix(goal.Path, "/")
					}
					defer once.Do(func() { l.write(at) }) // before the client gets the answer
				}
				answer.ServeHTTP(w, r)
			})
			id := e.add("webdav", "", map[string]string{"url": server.URL, "user": "me", "pass": "dav-pass-1"})
			from := &place{engine: e, root: root, connection: id, remote: true, untidy: true}
			l.crossing = crossTo(from, to, trouble.name+", "+string(what), map[string]string{"docs/a.txt": "a", "docs/sub/b.txt": "b"})
			server.arm(trouble)
			l.id = l.begin()
			all = append(all, run{l, trouble})
		}
	}
	for _, r := range all {
		got := r.checked(r.id)
		if want := (wire.Originals{Total: 1, Done: 1, Bytes: 2}); r.edit == noEdit && got != want {
			t.Errorf("%s: %s, want %s; %s", r.to.Path, inJSON(got), inJSON(want), inJSON(e.items(r.id, wire.ItemFailed)))
		}
		if r.edit != noEdit {
			if got.Done != 0 || got.Failed != 1 {
				t.Errorf("%s: %s", r.to.Path, inJSON(got))
			}
			r.staysNamed()
		}
	}
}

// The target goes away in the moment in which an original goes. Nobody has looked at both then. The move waits for the
// target, or, after a cancellation, says that nobody has looked. In both cases the list has the original at the end.
func TestTargetGoesAwayWithTheOriginal(t *testing.T) {
	t.Parallel()
	for _, cancelled := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancelled %t", cancelled), func(t *testing.T) {
			t.Parallel()
			e := start(t)
			from, to := overSFTP(e, t.TempDir(), ""), overSFTP(e, t.TempDir(), "")
			c := crossTo(from, to, "there", map[string]string{"docs/a.txt": "a", "docs/sub/b.txt": "b"})
			from.server.watch(func(r request, do func()) bool {
				if r.isRename() && r.path == "things/docs" {
					to.server.setAway(true)
				}
				return true
			})
			id := c.begin()
			got := from.await(id, "waiting", hasStopped)
			if got.State != wire.TransferWaiting || got.Originals.Done+got.Originals.Failed != 0 {
				t.Fatalf("without the target: %s, %s", summary(got), inJSON(got.Originals))
			}
			if _, err := plain.Lstat(from.disk("things/docs")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the original has not gone, so this test proves nothing: %v", err)
			}
			if !cancelled {
				to.server.setAway(false)
				c.allMoved(id)
				c.emptied()
				return
			}
			from.transfer(http.MethodPost, id, "/cancel")
			got = from.await(id, "at its end", func(tr wire.Transfer) bool { return tr.Originals.Failed == 1 })
			c.accounted("after the cancellation", false)
			if entries := from.trash(); len(entries) != 1 || entries[0].Problem == nil || got.State != wire.TransferCancelled || got.Originals.Done != 0 {
				t.Errorf("nobody says that the copy was not seen: %s, %s", inJSON(entries), summary(got))
			}
			// Another try would do nothing after a cancellation, so nobody offers it.
			if out, errOut, code := e.run("", "transfers", id); code != 0 || strings.Contains(out, "transfers retry") || !strings.Contains(out, "filebridge transfers restore "+id) {
				t.Errorf("code %d, %s%s", code, out, errOut)
			}
			c.emptied()
			from.whole(from.restore(id), 1)
			if text := readFile(t, from.disk("things/docs/a.txt")); text != "a" {
				t.Errorf("what has come back has %q", text)
			}
		})
	}
}

// The target says nothing any more in the moment in which the first original goes. Another move from the same place goes
// on meanwhile, and so do a pause and a cancellation. What has not gone by then stays, and nothing is done without a look
// at its copy.
func TestFrozenTargetWhileTheOriginalsGo(t *testing.T) {
	t.Parallel()
	for _, cancelled := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancelled %t", cancelled), func(t *testing.T) {
			t.Parallel()
			e := start(t)
			from, to := overSFTP(e, t.TempDir(), ""), testssh.Start(t, testssh.Config{})
			c := crossToMemory(from, to, manyThings(30))
			other := crossTo(from, onThisComputer(e, t.TempDir()), "there", map[string]string{"another.txt": "another"}) // it reads the folder, so before anything goes
			var frozen sync.Once
			first := make(chan struct{})
			from.server.watch(func(r request, _ func()) bool {
				if r.isRename() && strings.Contains(r.target, "/.filebridge-trash/") {
					frozen.Do(func() { to.Freeze(); close(first) })
				}
				return true
			})
			id := c.begin()
			e.happens("the first original goes", first)
			another := other.begin()
			if tr := e.finished(another); tr.Originals.Done != 1 {
				t.Errorf("another move at the same time: %s, %s", summary(tr), inJSON(tr.Originals))
			}
			got := from.await(id, "waiting", hasStopped)
			if got.State != wire.TransferWaiting || got.Originals.Done == got.Originals.Total {
				t.Fatalf("the target is frozen, but the move does not wait: %s, %s", summary(got), inJSON(got.Originals))
			}
			action, state := "/pause", wire.TransferPaused
			if cancelled {
				action, state = "/cancel", wire.TransferCancelled
			}
			if got = from.transfer(http.MethodPost, id, action); got.State != state {
				t.Errorf("after %s: %s", action, summary(got))
			}
			if !cancelled {
				to.Unfreeze()
				from.transfer(http.MethodPost, id, "/resume")
				c.allMoved(id)
				c.emptied()
				return
			}
			// Everything whose rename was sent is in the list at the end, and everything else is at its old place.
			for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(10 * time.Millisecond) {
				sent, gone := 0, 0
				for _, name := range c.names {
					if len(from.server.renames("things/"+name)) > 0 {
						sent++
					}
					if _, err := plain.Lstat(from.disk("things/" + name)); err != nil {
						gone++
					}
				}
				listed := len(from.trash()) - 1 // one is from the other move
				if sent == gone && gone == listed && gone > 0 {
					t.Logf("%d originals had gone", gone)
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("%d renames were sent, %d originals have gone, and the list of the trash has %d", sent, gone, listed)
				}
			}
			c.accounted("after the cancellation", false)
			to.Unfreeze()
			if got := c.proven(id); got.Done != 0 {
				t.Errorf("nobody has looked at the copies, but the originals are %s", inJSON(got))
			}
			c.emptied()
		})
	}
}

// The answer to the last rename at the target comes very late, or the engine is killed before it. As long as nobody knows
// whether that copy is there, no original goes.
func TestAnswerAboutTheLastCopyIsLate(t *testing.T) {
	t.Parallel()
	for i := range 4 {
		done, kill := i%2 == 0, i >= 2
		t.Run(fmt.Sprintf("it is done %t, the engine is killed %t", done, kill), func(t *testing.T) {
			t.Parallel()
			e := start(t)
			from, to := overSFTP(e, t.TempDir(), ""), overSFTP(e, t.TempDir(), "")
			c := crossTo(from, to, "there", map[string]string{"docs/a.txt": "a", "docs/b.txt": "b", "c.txt": "c"})
			arrived, release, first := make(chan struct{}), make(chan struct{}), make(chan struct{})
			goOn := sync.OnceFunc(func() { close(release) })
			var number atomic.Int32
			to.server.watch(func(r request, do func()) bool {
				if r.target != "there/docs/a.txt" {
					return true
				}
				if number.Add(1) > 1 {
					goOn() // the server has got the same from the next engine
					waitFor(t, first)
					return true
				}
				defer close(first)
				if done {
					do()
				}
				close(arrived)
				waitFor(t, release)
				do()
				return true
			})
			id := c.begin()
			e.happens("the last copy is about to get its name", arrived)
			got := from.await(id, "copied but for one file", func(tr wire.Transfer) bool { return tr.Files.Done == 2 || tr.State == wire.TransferFinished })
			if got.Files.Total != 3 || got.Files.Done != 2 {
				t.Errorf("while nobody knows whether the last copy is there: %s", summary(got))
			}
			// Until another move has come to its end, this one would have taken its originals away too.
			other := crossTo(from, to, "there", map[string]string{"another.txt": "another"})
			other.allMoved(other.begin())
			if n := len(from.server.renames("things/docs")) + len(from.server.renames("things/c.txt")); n != 0 {
				t.Errorf("%d originals have gone before everything was copied", n)
			}
			c.accounted("without an answer", false)
			if kill {
				e.stop(syscall.SIGKILL)
				e.launch()
			}
			if !kill || done {
				goOn()
			}
			c.allMoved(id)
			c.emptied()
		})
	}
}

// The connections are cut again and again, in both halves. The move ends by itself, and a cut is no failure. Only a thing that
// has lost its connection twice can have cost an attempt, because then the reason can be the thing (section 8 of the design).
func TestCutConnectionsDuringAMoveBetweenServers(t *testing.T) {
	t.Parallel()
	for _, onlyTarget := range []bool{true, false} {
		t.Run(fmt.Sprintf("only that of the target %t", onlyTarget), func(t *testing.T) {
			t.Parallel()
			seed := rand.Uint64()
			t.Logf("seed %d", seed)
			random := rand.New(rand.NewPCG(seed, 0))
			_, from, to := twoPlaces(start(t), 2)
			c := crossTo(from, to, "there", manyThings(90))
			copied := readTree(t, from.disk("things"))
			// If the test gets no processor for a moment, one half could be over before it has seen it begin. So the server waits
			// in the middle of its half until the first cut is certain.
			untilCut := func(p *place) (goOn func()) {
				var renames atomic.Int32
				wait, goOn := gate(t)
				p.server.watch(func(r request, _ func()) bool {
					time.Sleep(time.Millisecond)
					if r.isRename() && renames.Add(1) > 40 {
						waitFor(t, wait)
					}
					return true
				})
				return goOn
			}
			goOnCopying, goOnMoving := untilCut(to), untilCut(from)
			id := c.begin()
			attempts := func() (n int) {
				for _, item := range from.items(id, "") {
					n += item.Attempts
				}
				return n
			}
			const each = 6 // in one half
			first, second, before := 0, 0, 0
			for i := range 2 * each {
				part := (float64(i%each) + random.Float64()) / each
				got := from.await(id, "so far", func(tr wire.Transfer) bool {
					now := share(tr.Files.Done, tr.Files.Total)
					if i >= each {
						now = share(tr.Originals.Done, tr.Originals.Total)
					}
					return tr.State == wire.TransferFinished || tr.Scanned && now >= part
				})
				if got.State == wire.TransferFinished {
					break
				}
				switch now := attempts(); i % each {
				case 0:
					before = now
				case 1: // nothing can have been hit by two cuts of this half yet
					// A download that ends too early looks like a file that has changed, and that costs an attempt.
					if onlyTarget && now != before {
						t.Errorf("the first cut has cost %d attempts", now-before)
					}
				}
				if got.Files.Done < got.Files.Total {
					first++
					goOnCopying()
				} else {
					second++
					goOnMoving()
				}
				cut := [][]*place{{from}, {to}, {from, to}}[i%3]
				if onlyTarget {
					cut = []*place{to}
				}
				for _, p := range cut {
					p.server.setAway(true)
					time.Sleep(time.Duration(random.IntN(20)) * time.Millisecond)
				}
				for _, p := range cut {
					p.server.setAway(false)
				}
			}
			if t.Logf("%d cuts in the first half and %d in the second one", first, second); first == 0 || second == 0 {
				t.Error("one half had no cut, so this test proves nothing about it")
			}
			c.allMoved(id)
			wantTree(t, to.disk("there"), copied)
			c.emptied()
		})
	}
}

// The connection to the source breaks each time when the engine wants its folder in the trash: when it tries out before
// the copy whether the originals can go, or when they do. The server is healthy otherwise, so waiting would never end. The
// move ends, everything is at its old place, and as soon as the server is well, another try does the rest.
func TestConnectionBreaksAtTheSameRequest(t *testing.T) {
	t.Parallel()
	for _, isCopied := range []bool{false, true} {
		t.Run(fmt.Sprintf("everything is copied %t", isCopied), func(t *testing.T) {
			t.Parallel()
			e := start(t)
			from := overSFTP(e, t.TempDir(), "")
			c := crossTo(from, onThisComputer(e, t.TempDir()), "there", map[string]string{"docs/a.txt": "a", "docs/sub/b.txt": "b", "c.txt": "c"})
			before := inventory(t, from.root)
			var isWell, hasLooked atomic.Bool
			from.server.watch(func(r request, _ func()) bool {
				if isWell.Load() || r.method != "Mkdir" || path.Dir(r.path) != "things/.filebridge-trash" {
					return true
				}
				return isCopied && !hasLooked.Swap(true) // the first time is before the copy
			})
			id := c.begin()
			got, copies := c.checked(id), len(c.copies())
			if got.Done != 0 || isCopied != (got.Failed == got.Total) || isCopied != (copies == len(c.latest)) || !isCopied && copies != 0 {
				t.Errorf("nothing could go: %s, %d copies", inJSON(got), copies)
			}
			for _, item := range e.items(id, wire.ItemFailed) {
				if item.Error == nil || !item.Error.Retryable || item.Trashed != nil {
					t.Errorf("nobody can tell what to do: %s", inJSON(item))
				}
			}
			for _, name := range c.names {
				if now := inventory(t, from.root)["things/"+name]; now != before["things/"+name] {
					t.Errorf("%q was %q, and is %q", name, before["things/"+name], now)
				}
			}
			if entries := from.trash(); len(entries) != 0 {
				t.Errorf("nothing has gone, but the list of the trash is %s", inJSON(entries))
			}
			isWell.Store(true)
			e.transfer(http.MethodPost, id, "/retry")
			c.allMoved(id)
			c.emptied()
		})
	}
}

// The disk of the target is full after some files. Everything whose copies have arrived goes, and nothing else. With more
// room, another try moves the rest.
func TestNoSpaceAtTheTargetOfAMove(t *testing.T) {
	t.Parallel()
	e := start(t)
	server, h := hookedServer(t)
	var mu sync.Mutex
	room, used := int64(1_000_000), map[string]int64{} // guarded by mu
	h.set(func() {
		h.write = func(path string, offset int64, data []byte) error {
			mu.Lock()
			defer mu.Unlock()
			more := max(0, offset+int64(len(data))-used[path])
			if more > room {
				return errors.New("no space left on device")
			}
			used[path], room = used[path]+more, room-more
			return nil
		}
		h.command = func(method, path, _ string, do func() error) error {
			err := do()
			if method == "Remove" && err == nil {
				mu.Lock()
				defer mu.Unlock()
				room += used[path]
			}
			return err
		}
	})
	things := map[string]string{}
	for i := range 6 {
		content := func(part int) string { return strings.Repeat(fmt.Sprintf("%d in %d. ", part, i), 12_000) }
		things[fmt.Sprintf("folder %d/a.bin", i)], things[fmt.Sprintf("folder %d/sub/b.bin", i)] = content(1), content(2)
		things[fmt.Sprintf("file %d.bin", i)] = content(3)
	}
	c := crossToMemory(onThisComputer(e, t.TempDir()), server, things)
	id := c.begin()
	got := c.checked(id)
	tr := e.transfer(http.MethodGet, id, "")
	if tr.Files.Failed == 0 || tr.Files.Done == 0 || got.Done == got.Total {
		t.Fatalf("the disk was not full, or had no room at all, so this test proves nothing: %s, %s", summary(tr), inJSON(got))
	}
	for _, item := range e.items(id, wire.ItemFailed) {
		if item.Target == nil && (item.Error == nil || item.Error.Code != wire.CodeNotCopied || item.Trashed != nil) {
			t.Errorf("an original of which a part was not copied: %s", inJSON(item))
		}
	}
	// Each original has gone only if all of its files have arrived.
	arrived := map[string]bool{}
	for _, name := range c.names {
		arrived[name] = true
	}
	for _, item := range e.items(id, wire.ItemFailed) {
		arrived[strings.Split(item.Source.Path, "/")[1]] = false
	}
	for name, all := range arrived {
		if _, err := plain.Lstat(c.from.disk("things/" + name)); (err == nil) == all {
			t.Errorf("%q: all of it has arrived %t, at its old place: %v", name, all, err)
		}
	}
	t.Logf("%d of %d files had room, and %d of %d originals have gone", tr.Files.Done, tr.Files.Total, got.Done, got.Total)
	mu.Lock()
	room = 1 << 40
	mu.Unlock()
	e.transfer(http.MethodPost, id, "/retry")
	c.allMoved(id)
	c.emptied()
}

// editor stands for other programs that work in some of the originals during a move: they write new files and new
// versions, delete some, and have a file open for all that time, wherever it is meanwhile.
type editor struct {
	*crossing
	busy          int                   // the originals "busy 0" and so on are edited, "quiet 0" and so on are not
	logs          map[string]*fileInUse // the files that are open
	texts         map[string]string     // what is in them
	edits         atomic.Int64
	stop, stopped chan struct{}
	// With editBeforeRenames, late is 1: "busy 0" is edited only at the last moment, and atLast gets what to do then.
	late   int
	atLast chan func()
}

const quiet = 6

// crossEdited prepares a move of folders, of which some are edited as soon as begin is closed.
func crossEdited(from, to *place, busy int, seed uint64, begin <-chan struct{}) *editor {
	t := from.t
	t.Helper()
	ed := &editor{
		busy: busy, logs: map[string]*fileInUse{}, texts: map[string]string{}, stop: make(chan struct{}), stopped: make(chan struct{}), atLast: make(chan func()),
	}
	things := map[string]string{}
	for i := range busy + quiet {
		name := fmt.Sprintf("busy %d", i)
		if i >= busy {
			name = fmt.Sprintf("quiet %d", i-busy)
		}
		for k := range 8 {
			things[fmt.Sprintf("%s/%d.txt", name, k)] = fmt.Sprintf("%d in %s", k, name)
		}
		ed.texts[name] = "the log of " + name
		things[name+"/sub/open.log"] = ed.texts[name]
	}
	ed.crossing = crossTo(from, to, "there", things)
	ed.open = "open.log"
	for name := range ed.texts {
		f, err := plain.OpenToWrite(from.disk("things/" + name + "/sub/open.log"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		ed.logs[name] = f
	}
	go func() {
		defer close(ed.stopped)
		waitFor(t, begin)
		for random := rand.New(rand.NewPCG(seed, 0)); ; ed.edit(random) {
			select {
			case <-ed.stop:
				return
			case edit := <-ed.atLast:
				edit()
			case <-time.After(time.Duration(random.IntN(2000)) * time.Microsecond):
			}
		}
	}()
	return ed
}

// editBeforeRenames makes the server wait for some edits before each rename. So some of them are in the original that is
// about to go, and that the engine has looked at already. On a busy computer, all others can have been edited before that look,
// so one is left alone until its own rename comes.
func (ed *editor) editBeforeRenames(edits int) {
	ed.late = 1
	ed.from.server.watch(func(r request, _ func()) bool {
		for until := ed.edits.Load() + int64(edits); r.isRename() && ed.edits.Load() < until; time.Sleep(time.Millisecond) {
			select {
			case <-ed.stop:
				return true
			default:
			}
		}
		if r.isRename() && strings.HasSuffix(r.path, "things/busy 0") {
			done := make(chan struct{})
			select {
			case ed.atLast <- func() { ed.appendTo("busy 0"); close(done) }:
				<-done
			case <-ed.stop:
			}
		}
		return true
	})
}

func (ed *editor) appendTo(name string) {
	if _, err := ed.logs[name].WriteString("\nanother line"); err != nil {
		ed.t.Error(err)
	}
	ed.texts[name] += "\nanother line"
	ed.latest["things/"+name+"/sub/open.log"] = hashed(ed.texts[name])
}

// edit changes one file. The size is another one after each edit, because a server tells the time in seconds only.
func (ed *editor) edit(random *rand.Rand) {
	edits := int(ed.edits.Add(1))
	// In the last folder, somebody only writes into the file that is open.
	at := fmt.Sprintf("things/busy %d/%d.txt", ed.late+random.IntN(ed.busy-1-ed.late), random.IntN(12))
	content := []byte(fmt.Sprintf("edit %d %s", edits, strings.Repeat(".", edits)))
	switch random.IntN(5) {
	case 0:
		ed.appendTo(fmt.Sprintf("busy %d", ed.late+random.IntN(ed.busy-ed.late)))
	case 1:
		if plain.Remove(ed.from.disk(at)) == nil {
			delete(ed.latest, at)
		}
	case 2: // many programs save a file in this way
		if plain.WriteFile(ed.from.disk(at+".new"), content, 0o600) != nil {
			return // the folder has gone
		}
		if plain.Rename(ed.from.disk(at+".new"), ed.from.disk(at)) == nil {
			ed.latest[at] = hashed(string(content))
		} else {
			ed.latest[at+".new"] = hashed(string(content))
		}
	default:
		if plain.WriteFile(ed.from.disk(at), content, 0o600) == nil {
			ed.latest[at] = hashed(string(content))
		}
	}
}

// checkedEdited waits for the end of the move, ends the edits, and checks what has to be true then. It returns how many
// originals are in the trash with something new in them.
func (ed *editor) checkedEdited(id string) (inTrash int) {
	ed.t.Helper()
	ed.from.finished(id)
	close(ed.stop)
	<-ed.stopped
	got := ed.checked(id)
	for _, entry := range ed.from.trash() {
		if entry.Problem != nil || entry.Unclear {
			inTrash++
		}
	}
	ed.t.Logf("after %d edits: %s, and %d are in the trash with something new in them", ed.edits.Load(), inJSON(got), inTrash)
	if got.Done < quiet || got.Done+got.Failed > got.Total {
		ed.t.Errorf("%d folders were left alone, but the originals are %s", quiet, inJSON(got))
	}
	// A program that has a file open goes on in the trash, also in what counts as moved.
	for name := range ed.logs {
		if name == "quiet 0" || strings.HasPrefix(name, "busy ") {
			ed.appendTo(name)
		}
	}
	ed.emptied()
	entries := ed.from.trash()
	for _, name := range ed.names {
		_, err := plain.Lstat(ed.from.disk("things/" + name))
		isInTrash := slices.ContainsFunc(entries, func(entry wire.TrashEntry) bool { return entry.Path == "things/"+name })
		if hasGone := err != nil && !isInTrash; hasGone != (strings.HasPrefix(name, "quiet") && name != "quiet 0") {
			ed.t.Errorf("%q was deleted for good %t", name, hasGone)
		}
	}
	return inTrash
}

// Other programs work in some of the originals, all the time or only after everything was copied. Nothing that they have
// written is lost, also not if the trash is emptied right after the move. What nobody has touched goes.
func TestSourceIsEditedDuringAMove(t *testing.T) {
	t.Parallel()
	for i := range 6 {
		isLate := i >= 3
		busy, when := 8, "all the time"
		if isLate {
			busy, when = 40, "while the originals go"
		}
		t.Run(fmt.Sprintf("%s %d", when, i), func(t *testing.T) {
			t.Parallel()
			seed, begin := rand.Uint64(), make(chan struct{})
			way, from, to := twoPlaces(start(t), i)
			t.Logf("%s, seed %d", way, seed)
			ed := crossEdited(from, to, busy, seed, begin)
			if from.server != nil && isLate {
				ed.editBeforeRenames(3 * busy)
			}
			id := ed.begin()
			if isLate {
				from.await(id, "copied", func(tr wire.Transfer) bool {
					return tr.State == wire.TransferFinished || tr.Scanned && tr.Files.Done == tr.Files.Total
				})
			}
			close(begin)
			if inTrash := ed.checkedEdited(id); from.server != nil && isLate && inTrash == 0 {
				t.Error("nobody has edited anything at the last moment, so this test proves nothing about that")
			}
		})
	}
}

// While others edit the originals, the engine is killed and the connections are cut, again and again. That is more than
// anybody has to stand at once, but nothing gets lost.
func TestAllTroubleAtOnceDuringAMove(t *testing.T) {
	t.Parallel()
	for i := range 6 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			seed, begin := rand.Uint64(), make(chan struct{})
			random := rand.New(rand.NewPCG(seed, 1))
			way, from, to := twoPlaces(start(t), i)
			t.Logf("%s, seed %d", way, seed)
			ed := crossEdited(from, to, 40, seed, begin)
			from.untidy = true
			if from.server != nil {
				ed.editBeforeRenames(20)
			}
			id, kills, cuts := ed.begin(), 0, 0
			isCopied := func(tr wire.Transfer) bool {
				return tr.State == wire.TransferFinished || tr.Scanned && tr.Files.Done == tr.Files.Total
			}
			from.await(id, "copied", isCopied)
			close(begin)
			for range 10 {
				tr := from.await(id, "at work", func(tr wire.Transfer) bool {
					return tr.State == wire.TransferActive || tr.State == wire.TransferFinished
				})
				if tr.State == wire.TransferFinished {
					break
				}
				time.Sleep(time.Duration(random.IntN(60)) * time.Millisecond)
				p := []*place{from, to}[random.IntN(2)]
				if p.server == nil || random.IntN(2) == 0 {
					from.stop(syscall.SIGKILL)
					from.launch()
					kills++
					continue
				}
				p.server.setAway(true)
				time.Sleep(time.Duration(random.IntN(50)) * time.Millisecond)
				p.server.setAway(false)
				cuts++
			}
			ed.checkedEdited(id)
			t.Logf("%d kills and %d cuts", kills, cuts)
		})
	}
}
