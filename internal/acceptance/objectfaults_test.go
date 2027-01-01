//go:build unix

package acceptance

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// job is something that a user does with two things in a bucket, and what the bucket has to have afterwards.
type job struct {
	*bucket
	operation wire.Operation
	kind      kindOfBucket
	before    tree // all that can be seen when it begins
	versions  tree // the same with what is hidden
	entries   []wire.TrashEntry
	id        string
	// cut is how often a try-out was perhaps cut off, and begun how many copies in parts can have begun without an answer, so
	// that nobody knows them. After another try, things can have other names, and if the engine does not know the answer to a
	// copy, that can stay beside something else.
	cut, begun               int
	wasTriedAgain, wasCutOff bool
}

// jobThings are what every job is about.
var jobThings = []string{"home/photos", "home/one.txt"}

// jobs are what a user can do, in the order in which the tests take them.
var jobs = []wire.Operation{wire.OperationMove, wire.OperationDelete, wire.OperationRestore, wire.OperationErase}

// fillFor writes a folder with n files and one beside it, and things with names that begin in the same way.
func (b *bucket) fillFor(n int) {
	b.put("home/photos2/a", "home/one.txt2", "there/old.txt")
	b.fillThings(n)
}

func (b *bucket) fillThings(n int) {
	name := "home/photos/%d/a//b+%%%d é.jpg"
	if b.server == nil { // hardly any other one takes two slashes
		name = "home/photos/%d/a/b+%%%d é.jpg"
	}
	keys := []string{"home/photos/", "home/one.txt"}
	for i := range n {
		keys = append(keys, fmt.Sprintf(name, i%3, i))
	}
	b.put(keys...)
}

// prepareJob brings the bucket to where a job can begin: what is put back or deleted for good has to be in the trash.
func (b *bucket) prepareJob(kind kindOfBucket, operation wire.Operation) *job {
	b.t.Helper()
	j := &job{bucket: b, operation: operation, kind: kind, before: b.objects(), versions: b.versions()}
	if operation == wire.OperationRestore || operation == wire.OperationErase {
		j.id = b.remove(b.sources(jobThings...)...)
		if t := b.finished(j.id); t.Files.Done != 2 {
			b.t.Fatalf("not deleted: %s, %+v", summary(t), b.items(j.id, wire.ItemFailed))
		}
		j.entries = b.inTrash(jobThings...)
	}
	return j
}

func (j *job) begin() {
	j.t.Helper()
	switch j.operation {
	case wire.OperationMove:
		j.id = j.move("there", j.sources(jobThings...)...)
	case wire.OperationDelete:
		j.id = j.remove(j.sources(jobThings...)...)
	case wire.OperationRestore:
		j.id = j.restore(j.id)
	case wire.OperationErase:
		j.id = j.erase(j.entries...)
	}
}

// contents returns how often every content is in the bucket, also behind a marker.
func (b *bucket) contents() map[string]int {
	all := map[string]int{}
	for _, versions := range b.inside.Versions() {
		for _, v := range versions {
			if !v.IsMarker {
				all[v.Content]++
			}
		}
	}
	return all
}

// nothingLost checks that the bucket still has everything somewhere. What is deleted for good is no loss.
func (j *job) nothingLost(when string) {
	j.t.Helper()
	all := j.contents()
	lost := 0
	for key, content := range j.before {
		if content != "" && all[content] == 0 && !(j.operation == wire.OperationErase && isJobThing(key)) {
			if lost++; lost < 5 {
				j.t.Errorf("%s, the content of %q is nowhere", when, key)
			}
		}
	}
	if lost > 0 {
		j.t.Errorf("%s, %d of %d are lost", when, lost, len(j.before))
	}
}

func isJobThing(key string) bool {
	return slices.ContainsFunc(jobThings, func(thing string) bool { _, ok := isAtOrIn(key, thing); return ok })
}

// check compares the bucket with what the engine says at the end of the job, which has to be done with all of it.
func (j *job) check() {
	j.t.Helper()
	t, items := j.finished(j.id), map[string]wire.TransferItem{}
	for _, item := range j.items(j.id, "") {
		items[path.Base(item.Source.Path)] = item
	}
	if t.Files != (wire.FileCounts{Total: 2, Done: 2}) || t.Reason != nil || t.Objects != nil || len(items) != 2 {
		j.t.Errorf("not all is done: %s; %+v", summary(t), j.items(j.id, wire.ItemFailed))
		return
	}
	if !j.kind.ignores && !j.kind.hadVersions && !j.wasTriedAgain && len(t.Warnings) > 0 {
		j.t.Errorf("there are warnings: %q", t.Warnings)
	}
	folder, file := items["photos"], items["one.txt"]
	want, trash := j.before, map[string]string{}
	switch {
	case j.operation == wire.OperationMove, j.operation == wire.OperationRestore:
		goal := map[wire.Operation]string{wire.OperationMove: "there/", wire.OperationRestore: "home/"}[j.operation]
		var renames []rename
		for at, item := range map[string]wire.TransferItem{jobThings[0]: folder, jobThings[1]: file} {
			if item.Target == nil || !j.wasTriedAgain && item.Target.Path != goal+path.Base(at) || !strings.HasPrefix(item.Target.Path, goal) {
				j.t.Fatalf("%s is said to be at %+v", at, item.Target)
			}
			if item.Target.Path != at {
				renames = append(renames, rename{at, item.Target.Path})
			}
		}
		want = want.after(j.t, nil, renames...)
	case j.operation == wire.OperationDelete && j.kind.way == wire.WayCopy:
		trash = map[string]string{jobThings[0]: j.placeInTrash(j.id, folder, j.wasTriedAgain), jobThings[1]: j.placeInTrash(j.id, file, j.wasTriedAgain)}
		want = want.after(j.t, nil, rename{jobThings[0], trash[jobThings[0]]}, rename{jobThings[1], trash[jobThings[1]]})
	case j.operation == wire.OperationDelete, j.operation == wire.OperationErase:
		if j.operation == wire.OperationDelete {
			trash = map[string]string{jobThings[0]: jobThings[0], jobThings[1]: jobThings[1]}
		}
		want = maps.Clone(want)
		maps.DeleteFunc(want, func(key, _ string) bool { return isJobThing(key) })
	}
	got, inTrash := j.withoutTrials(), j.trash()
	if j.wasTriedAgain {
		// Copies of a failed try that could not be removed from the trash have an entry there, which says that. The next try has gone
		// to another name beside them.
		said := slices.Clone(t.Warnings)
		inTrash = slices.DeleteFunc(inTrash, func(e wire.TrashEntry) bool {
			isLeft := e.Problem != nil && notRemoved.MatchString(e.Problem.Message)
			if isLeft {
				said = append(said, e.Problem.Message)
			}
			return isLeft
		})
		j.withoutLeftovers(got, want, said)
	}
	compareTrees(j.t, "the bucket", got, want)
	entries := j.wantEntries(inTrash, trash)
	for at, entry := range entries {
		if objects, bytes := j.before.sizeOf(at); entry.Objects == nil || *entry.Objects != objects || entry.Size == nil || *entry.Size != bytes || entry.Problem != nil || entry.Unclear {
			j.t.Errorf("an entry with %d objects and %d bytes is %s", objects, bytes, inJSON(entry))
		}
	}
	if left := j.inside.Unfinished(); len(left) > j.begun+16*j.restarts() {
		j.t.Errorf("copies in parts have not ended: %q", left)
	}
	// The same with what is behind a marker. Where the bucket keeps versions, a copy has left the original there.
	all := j.contents()
	isErase := j.operation == wire.OperationErase
	keepsMore := j.kind.hadVersions || !isErase && (j.kind.way == wire.WayVersions || j.wasTriedAgain)
	for key, content := range j.before {
		wants := 1
		if isErase && isJobThing(key) {
			wants = 0
		}
		if n := all[content]; content != "" && (n < wants || n > wants && !keepsMore && !strings.HasPrefix(key, "else/")) {
			j.t.Errorf("the content of %q is there %d times", key, n)
		}
	}
	if j.kind.way == wire.WayVersions && j.operation == wire.OperationRestore {
		got := j.bucket.versions()
		maps.DeleteFunc(got, func(key, _ string) bool { return strings.Contains(key, "/fb-") || strings.HasPrefix(key, "else/") })
		compareTrees(j.t, "the versions in the bucket", got, j.versions)
	}
}

var (
	stillHas = regexp.MustCompile(`^["“](.*)["”] still has (\d+) files? that can be`)
	// notRemoved is what the engine says after its last attempt to take the copies back, when it knows no number.
	notRemoved = regexp.MustCompile(`may still be at ["“](.*)["”], because they could not be removed`)
	// canCome is what it says of copies that the server has not answered, and that can come when everything was taken back.
	canCome = regexp.MustCompile(`^["“](.*)["”] can still get (?:a copy|\d+ copies) of `)
)

// withoutLeftovers takes away the copies of a try that has failed. The engine leaves those at a visible place of which it
// does not know whether they are its own, and some come late. A warning has to say where, and how many if anybody can know.
func (j *job) withoutLeftovers(got, want tree, warnings []string) {
	j.t.Helper()
	for _, warning := range warnings {
		said, isCounted := stillHas.FindStringSubmatch(warning), true
		for _, other := range []*regexp.Regexp{notRemoved, canCome} {
			if said == nil {
				said, isCounted = other.FindStringSubmatch(warning), false
			}
		}
		if said == nil {
			continue
		}
		n := 0
		for key := range got {
			_, isIn := isAtOrIn(key, said[1])
			if _, isWanted := want[key]; isIn && !isWanted {
				delete(got, key)
				n++
			}
		}
		if isCounted && fmt.Sprint(n) != said[2] {
			j.t.Errorf("%d copies are left, and the warning says %q", n, warning)
		}
	}
}

// mostTrials is how many objects a try-out can leave if it is cut off in the middle.
const mostTrials = 3

// withoutTrials returns what can be seen without the empty objects of a try-out that a kill or a lost answer has cut off.
func (j *job) withoutTrials() tree {
	j.t.Helper()
	all, trials := j.objects(), 0
	for key, content := range all {
		if strings.HasPrefix(path.Base(key), "fb-") && strings.HasSuffix(key, ".partial") && content == "" {
			delete(all, key)
			trials++
		}
	}
	if most := (j.restarts() + j.cut) * mostTrials; trials > most {
		j.t.Errorf("%d objects of the try-out are left, and at most %d are expected", trials, most)
	}
	return all
}

// restarts returns how often the engine was started again.
func (b *bucket) restarts() int {
	return strings.Count(string(read(b.t, b.log)), "The engine is running") - 1
}

// killer kills the engine when it has sent some request, before or after the server has done what it asks for.
type killer struct {
	*job
	random  *rand.Rand
	reached chan string   // gets the name of the request
	dead    chan struct{} // closed when the engine is
}

// arm chooses the request. Most are copies and only a few are deletions, so it first chooses which kind it is.
func (k *killer) arm() {
	k.reached, k.dead = make(chan string, 1), make(chan struct{})
	reached, dead := k.reached, k.dead
	which, most := "", 10 // the lists and all others
	switch k.random.IntN(3) {
	case 0:
		which, most = "Copy", 60
	case 1:
		which, most = "Delete", 6
	}
	number := int32(1 + k.random.IntN(most))
	fault := []s3test.Fault{s3test.None, s3test.Lost, s3test.Late}[k.random.IntN(3)]
	var n atomic.Int32
	k.server.FailAtOnce(func(r s3test.Request) s3test.Fault {
		is := strings.HasPrefix(r.Operation, which)
		if which == "" {
			is = !strings.HasPrefix(r.Operation, "Copy") && !strings.HasPrefix(r.Operation, "Delete")
		}
		if !is || n.Add(1) != number {
			return s3test.None
		}
		reached <- fmt.Sprintf("%s number %d", r.Operation, number)
		<-dead
		if fault == s3test.None { // the server does it when the next engine is there already
			time.Sleep(time.Second / 2)
		}
		return fault
	})
}

// strike waits for that request, and starts the next engine. It returns false if the transfer has ended before.
func (k *killer) strike() bool {
	k.t.Helper()
	var at string
	for deadline := time.Now().Add(4 * time.Minute); at == ""; {
		select {
		case at = <-k.reached:
		case <-time.After(20 * time.Millisecond):
			if t := k.transfer(http.MethodGet, k.id, ""); t.State == wire.TransferFinished {
				k.server.Fail(nil)
				close(k.dead)
				return false
			} else if time.Now().After(deadline) {
				k.t.Fatalf("neither at its end nor at the request: %s", summary(t))
			}
		}
	}
	k.stop(syscall.SIGKILL)
	k.server.Fail(nil)
	close(k.dead)
	k.nothingLost("after the kill at " + at)
	k.t.Logf("killed at %s", at)
	return true
}

// Whenever the engine is killed, everything is there, and the next engine brings it to its end. Requests of the dead engine
// can still arrive meanwhile.
func TestKilledInAnObjectStore(t *testing.T) {
	t.Parallel()
	kinds := []kindOfBucket{kindsOfBuckets[0], kindsOfBuckets[1], kindsOfBuckets[3], kindsOfBuckets[5], kindsOfBuckets[6], kindsOfBuckets[7], kindsOfBuckets[8], kindsOfBuckets[9]}
	for i := range len(jobs) * len(kinds) * kills() / 10 { // which is all of them once
		operation, kind := jobs[i%len(jobs)], kinds[i/len(jobs)%len(kinds)]
		t.Run(fmt.Sprintf("%s %s %d", operation, kind.name, i), func(t *testing.T) {
			t.Parallel()
			seed := rand.Uint64()
			t.Logf("seed %d", seed)
			b := kind.on(start(t))
			b.fillFor(80)
			k := &killer{random: rand.New(rand.NewPCG(seed, 0))}
			// If the transfer was faster than the kill, it proves nothing, and there is another one.
			for try := 0; ; try++ {
				k.job = b.prepareJob(kind, operation)
				k.arm()
				k.begin()
				wasKilled := false
				for range 1 + k.random.IntN(3) {
					if !k.strike() {
						break
					}
					wasKilled = true
					late := k.random.IntN(3000)
					k.arm()
					k.launch()
					time.AfterFunc(time.Duration(late)*time.Millisecond, func() { b.server.Deliver() })
				}
				k.release()
				k.check()
				if wasKilled || t.Failed() {
					return
				}
				if try == 30 {
					t.Fatal("the transfers are always faster than the kill, so this test proves nothing")
				}
				b.backToTheBeginning(k.job)
			}
		})
	}
}

// release lets the last request go that was chosen, if it has not come yet.
func (k *killer) release() {
	k.server.Fail(nil)
	select {
	case <-k.dead:
	default:
		close(k.dead)
	}
}

// backToTheBeginning gives every thing of a job its old place again.
func (b *bucket) backToTheBeginning(j *job) {
	b.t.Helper()
	switch j.operation {
	case wire.OperationMove:
		b.finished(b.move("home", b.sources("there/photos", "there/one.txt")...))
	case wire.OperationDelete:
		b.finished(b.restore(j.id))
	case wire.OperationErase:
		b.fillThings(80)
	}
}

// trouble gives some of the requests a fault, and no more than most of them: a line that breaks before or after the server
// has done something, a server without time, one that is slow, and requests that are done late.
//
// It returns what they were.
func (j *job) trouble(random *rand.Rand, most int) (faults func() []string) {
	var mu sync.Mutex
	var all []string
	n, begin := 0, time.Now()
	j.server.FailAtOnce(func(r s3test.Request) s3test.Fault {
		mu.Lock()
		chance, wait, late := random.IntN(100), time.Duration(random.IntN(8))*time.Millisecond, time.Duration(random.IntN(2500))*time.Millisecond
		if chance < 18 && n < most {
			n++
			all = append(all, fmt.Sprintf("%v number %d (%s %q) has %d", time.Since(begin).Round(time.Millisecond), r.Number, r.Operation, r.Key, chance))
			if isTrial(r) || strings.HasPrefix(r.Operation, "Delete") { // which can have several keys
				j.cut++
			}
			if r.Operation == "CreateMultipartUpload" {
				j.begun++
			}
		} else {
			chance = 100
		}
		mu.Unlock()
		time.Sleep(wait)
		switch {
		case chance < 3:
			panic(http.ErrAbortHandler) // nothing has happened
		case chance < 6:
			return s3test.Lost
		case chance < 9 && r.Operation != "GetBucketVersioning":
			time.AfterFunc(late, func() { j.server.Deliver() })
			return s3test.Late
		case chance < 13:
			return s3test.Busy
		case chance < 15:
			return s3test.Broken
		case chance < 17 && r.Operation == "CopyObject":
			return s3test.Hollow
		case chance < 18 && r.Operation == "CopyObject":
			return s3test.Conflict
		}
		return s3test.None
	})
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(all)
	}
}

// untilDone tries a job again as long as it fails, and as a user would, with the same transfer.
func (j *job) untilDone() {
	j.t.Helper()
	for try := 0; ; try++ {
		t := j.finished(j.id)
		if t.Files.Failed == 0 {
			return
		}
		j.nothingLost("after a failure")
		j.wasTriedAgain = true
		for _, item := range j.items(j.id, wire.ItemFailed) {
			j.t.Logf("%q has failed: %+v", item.Source.Path, item.Error)
		}
		if try == 6 {
			j.t.Fatalf("it fails again and again: %s", summary(t))
		}
		j.transfer(http.MethodPost, j.id, "/retry")
	}
}

// Whatever goes wrong with single requests, in the end everything is where the engine says.
func TestTroubleInAnObjectStore(t *testing.T) {
	t.Parallel()
	for i, kind := range kindsOfBuckets {
		for _, operation := range jobs {
			t.Run(fmt.Sprintf("%s %s", operation, kind.name), func(t *testing.T) {
				t.Parallel()
				seed := rand.Uint64()
				t.Logf("seed %d", seed)
				b := kind.on(start(t))
				b.fillFor(60)
				j := b.prepareJob(kind, operation)
				faults := j.trouble(rand.New(rand.NewPCG(seed, uint64(i))), 25)
				j.begin()
				j.untilDone()
				b.server.Fail(nil)
				all := faults()
				t.Logf("%d requests had a fault:\n%s", len(all), strings.Join(all, "\n"))
				b.server.Deliver()
				j.check()
			})
		}
	}
}

// For some seconds nobody reaches the server. Everything waits, costs no attempt, and goes on by itself.
func TestObjectStoreIsAway(t *testing.T) {
	t.Parallel()
	for _, kind := range kindsOfBuckets[:2] {
		for _, operation := range jobs {
			t.Run(fmt.Sprintf("%s %s", operation, kind.name), func(t *testing.T) {
				t.Parallel()
				b := kind.on(start(t))
				b.fillFor(60)
				j := b.prepareJob(kind, operation)
				// In the middle of the work, and after the try-out.
				after := map[wire.Operation]int32{wire.OperationMove: 50, wire.OperationDelete: 30, wire.OperationRestore: 3, wire.OperationErase: 1}[operation]
				var n atomic.Int32
				var comesBack atomic.Bool
				isBack, last := false, time.Now()
				var mu sync.Mutex
				b.server.Fail(func(s3test.Request) s3test.Fault {
					mu.Lock()
					defer mu.Unlock()
					// It comes back between two tries: the engine waits for five seconds then, and rclone for two at most. In the
					// middle of a try, the engine could find that the connection works, and take the thing for the reason.
					isBack = isBack || comesBack.Load() && time.Since(last) > 4*time.Second
					if last = time.Now(); n.Add(1) > after && !isBack {
						panic(http.ErrAbortHandler)
					}
					return s3test.None
				})
				j.begin()
				got := j.await(j.id, "waiting", hasStopped)
				if got.State != wire.TransferWaiting || got.Reason == nil || !got.Reason.Retryable || got.Files.Failed != 0 {
					t.Errorf("without the server: %s", summary(got))
				}
				j.nothingLost("while the server is away")
				comesBack.Store(true)
				j.check()
				j.noAttempts(j.id)
			})
		}
	}
}

// held keeps some requests waiting in the server.
type held struct {
	reached chan struct{} // closed when the first one waits
	begun   atomic.Int32  // the requests of this kind
	open    chan struct{}
	once    sync.Once
}

// hold lets number-1 requests of a kind pass, and keeps all others until letGo.
func (b *bucket) hold(number int32, isMeant func(s3test.Request) bool) *held {
	h := &held{reached: make(chan struct{}), open: make(chan struct{})}
	b.t.Cleanup(h.letGo) // or the server never ends
	b.server.FailAtOnce(func(r s3test.Request) s3test.Fault {
		if !isMeant(r) {
			return s3test.None
		}
		n := h.begun.Add(1)
		if n == number {
			close(h.reached)
		}
		if n >= number {
			<-h.open
		}
		return s3test.None
	})
	return h
}

func (h *held) letGo() { h.once.Do(func() { close(h.open) }) }

func isTrial(r s3test.Request) bool { return strings.Contains("/"+r.Key, "/fb-") }

// isCopy is for the copies of a user's files.
func isCopy(r s3test.Request) bool { return r.Operation == "CopyObject" && !isTrial(r) }

// isRemoval returns what is true for the requests that take the originals away, or set or remove the markers of the versions.
// Those of the try-out come before.
func (j *job) isRemoval() func(s3test.Request) bool {
	var hasBegun atomic.Bool
	isHidden := j.kind.way == wire.WayVersions && j.operation != wire.OperationMove
	return func(r s3test.Request) bool {
		if isCopy(r) || isHidden && r.Operation == "ListObjectVersions" {
			hasBegun.Store(true)
		}
		return hasBegun.Load() && strings.HasPrefix(r.Operation, "Delete") && !isTrial(r)
	}
}

// cancelled waits until a cancelled transfer has nothing left to do, and compares the bucket with what the engine says: each
// thing is at its new place if its item is done, and otherwise as if nobody had asked for anything. It returns how many are done.
func (j *job) cancelled() (done int) {
	j.t.Helper()
	t := j.await(j.id, "cancelled and quiet", func(t wire.Transfer) bool {
		return t.State != wire.TransferActive && t.Objects == nil && !slices.ContainsFunc(t.Warnings, func(text string) bool {
			return strings.Contains(text, "are being removed") || strings.Contains(text, "on its way") || strings.Contains(text, "being counted")
		}) && len(j.items(j.id, wire.ItemMoving)) == 0
	})
	t.Warnings = slices.DeleteFunc(t.Warnings, func(text string) bool {
		return j.wasCutOff && (stillHas.MatchString(text) || canCome.MatchString(text))
	})
	if t.State != wire.TransferCancelled || len(t.Warnings) != 0 && !j.kind.ignores && !j.kind.hadVersions {
		j.t.Errorf("after the cancellation: %s", summary(t))
	}
	want, trash := maps.Clone(j.before), map[string]string{}
	for i, item := range j.items(j.id, "") {
		at := jobThings[i]
		switch {
		case item.State != wire.ItemDone && item.State != wire.ItemCancelled:
			j.t.Errorf("%s is %s, %+v", at, item.State, item.Error)
		case item.State == wire.ItemDone:
			done++
		}
		isDone := item.State == wire.ItemDone
		switch j.operation {
		case wire.OperationMove:
			if isDone {
				want = want.after(j.t, nil, rename{at, item.Target.Path})
			}
		case wire.OperationDelete, wire.OperationRestore:
			if isDone != (j.operation == wire.OperationDelete) { // not in the trash
				continue
			}
			trash[at] = at
			if j.kind.way == wire.WayCopy {
				if isDone {
					trash[at] = item.Trashed.Path
				} else {
					trash[at] = j.entries[i].Place
				}
				want = want.after(j.t, nil, rename{at, trash[at]})
				continue
			}
			maps.DeleteFunc(want, func(key, _ string) bool { _, ok := isAtOrIn(key, at); return ok })
		}
	}
	got := j.withoutTrials()
	if j.wasCutOff {
		j.withoutLeftovers(got, want, j.transfer(http.MethodGet, j.id, "").Warnings)
	}
	compareTrees(j.t, "the bucket", got, want)
	j.wantTrash(trash)
	return done
}

// A pause stops the copies, "resume" goes on where they were, and a cancellation takes them back. Once the originals go,
// everything comes to its end.
func TestPauseAndCancelInAnObjectStore(t *testing.T) {
	t.Parallel()
	const objects, inTheMiddleAt = 90, 40
	inTheMiddle := func(t *testing.T, kind kindOfBucket, operation wire.Operation, isRemoving bool) (*job, *held) {
		b := kind.on(start(t))
		b.fillFor(objects)
		j := b.prepareJob(kind, operation)
		number, isMeant := int32(inTheMiddleAt), isCopy
		if isRemoving {
			number, isMeant = 1, j.isRemoval()
		}
		h := b.hold(number, isMeant)
		j.begin()
		select {
		case <-h.reached:
		case <-time.After(2 * time.Minute):
			t.Fatal("it never gets there")
		}
		return j, h
	}
	each := func(name string, isRemoving bool, test func(t *testing.T, j *job, h *held)) {
		for _, kind := range []kindOfBucket{kindsOfBuckets[0], kindsOfBuckets[1], kindsOfBuckets[3], kindsOfBuckets[6]} {
			for _, operation := range jobs[:3] {
				if !isRemoving && kind.way == wire.WayVersions && operation != wire.OperationMove {
					continue // nothing is copied
				}
				t.Run(fmt.Sprintf("%s, %s %s", name, operation, kind.name), func(t *testing.T) {
					t.Parallel()
					j, h := inTheMiddle(t, kind, operation, isRemoving)
					test(t, j, h)
				})
			}
		}
	}
	pause := func(j *job, h *held) {
		j.t.Helper()
		j.transfer(http.MethodPost, j.id, "/pause")
		h.letGo()
		time.Sleep(time.Second)
		// When the first one waits, 16 of the folder can be on their way, and one of the file.
		if n := h.begun.Load(); n >= inTheMiddleAt+17 {
			j.t.Errorf("after the pause, the engine has gone on until request %d", n)
		}
		if got := j.transfer(http.MethodGet, j.id, ""); got.State != wire.TransferPaused || got.Files.Failed != 0 || len(got.Warnings) == 0 {
			j.t.Errorf("during the pause: %s", summary(got))
		}
		j.nothingLost("during the pause")
	}
	hasOriginals := func(j *job) {
		j.t.Helper()
		now := j.objects()
		for key, content := range j.before {
			if _, ok := isAtOrIn(key, jobThings[0]); ok && j.operation != wire.OperationRestore && now[key] != content {
				j.t.Errorf("the original %q is gone", key)
			}
		}
	}

	each("a pause while it copies", false, func(t *testing.T, j *job, h *held) {
		pause(j, h)
		hasOriginals(j)
		j.transfer(http.MethodPost, j.id, "/resume")
		j.check()
		// The first copies count, and only those without an answer are made again.
		if n := h.begun.Load(); n > objects+2+16 {
			t.Errorf("%d objects took %d copies", objects+2, n)
		}
	})
	each("a cancellation while it copies", false, func(t *testing.T, j *job, h *held) {
		before := j.bucket.versions()
		j.transfer(http.MethodPost, j.id, "/cancel")
		hasOriginals(j)
		h.letGo()
		if done := j.cancelled(); done > 1 {
			t.Errorf("%d things are done, although one of them was in the middle", done)
		} else if done == 0 && j.kind.way == wire.WayVersions && len(before) > 0 {
			compareTrees(t, "the versions in the bucket", j.bucket.versions(), j.versions)
		}
	})
	each("a cancellation during a pause", false, func(t *testing.T, j *job, h *held) {
		pause(j, h)
		j.transfer(http.MethodPost, j.id, "/cancel")
		j.cancelled()
	})
	each("a cancellation while the originals go", true, func(t *testing.T, j *job, h *held) {
		j.transfer(http.MethodPost, j.id, "/cancel")
		h.letGo()
		if j.cancelled() == 0 {
			t.Error("nothing is done, although all copies were there")
		}
	})
	each("a pause while the originals go", true, func(t *testing.T, j *job, h *held) {
		pause(j, h)
		j.transfer(http.MethodPost, j.id, "/resume")
		j.check()
	})
}

// Somebody cancels at any moment, perhaps after a pause, and perhaps the engine is killed right after that, a request has no
// answer or is done late, or the transfer is taken off the list. Every thing is at one place then.
func TestCancelledInAnObjectStore(t *testing.T) {
	t.Parallel()
	kinds := []kindOfBucket{kindsOfBuckets[0], kindsOfBuckets[1], kindsOfBuckets[3], kindsOfBuckets[6], kindsOfBuckets[8]}
	for i := range 3 * len(kinds) * kills() / 10 {
		operation, kind := jobs[i%3], kinds[i/3%len(kinds)]
		t.Run(fmt.Sprintf("%s %s %d", operation, kind.name, i), func(t *testing.T) {
			t.Parallel()
			seed := rand.Uint64()
			random := rand.New(rand.NewPCG(seed, 0))
			b := kind.on(start(t))
			b.fillFor(60)
			k := &killer{random: random, job: b.prepareJob(kind, operation)}
			k.cut, k.wasCutOff = 1, true
			k.arm()
			k.begin()
			at := "its end"
			for at == "its end" && k.transfer(http.MethodGet, k.id, "").State != wire.TransferFinished {
				select {
				case at = <-k.reached:
				case <-time.After(20 * time.Millisecond):
				}
			}
			what := []string{"cancelled"}
			do := func(chance int, name string, do func()) {
				if random.IntN(chance) == 0 && at != "its end" {
					what = append(what, name)
					do()
				}
			}
			do(3, "paused before", func() { k.transfer(http.MethodPost, k.id, "/pause") })
			if at != "its end" {
				k.transfer(http.MethodPost, k.id, "/cancel")
			}
			isRemoved := false
			do(3, "removed", func() {
				if err := k.do(http.MethodDelete, "/v1/transfers/"+k.id, nil, nil); err != nil {
					t.Error(err)
				}
				isRemoved = true
			})
			late := time.Duration(random.IntN(3000)) * time.Millisecond
			do(3, "killed", func() {
				k.stop(syscall.SIGKILL)
				k.launch()
			})
			k.release()
			time.AfterFunc(late, func() { b.server.Deliver() })
			t.Logf("seed %d, %q at %s", seed, what, at)
			if isRemoved {
				k.accounted()
			} else if at == "its end" {
				k.check()
			} else {
				k.cancelled()
				k.settled()
			}
		})
	}
}

// settled waits until the engine has nothing left to do in the bucket, and returns what is in the trash. It is the last thing
// that a test does with the engine, because without anything in the trash the connection is gone then.
func (b *bucket) settled() []wire.TrashEntry {
	b.t.Helper()
	for deadline := time.Now().Add(4 * time.Minute); ; time.Sleep(20 * time.Millisecond) {
		err := b.do(http.MethodDelete, "/v1/connections/"+b.connection, nil, nil)
		if err == nil {
			return nil
		}
		if strings.Contains(err.Error(), "in the trash of this connection") {
			return b.trash()
		}
		if time.Now().After(deadline) {
			b.t.Fatalf("something is never done: %v", err)
		}
	}
}

// accounted checks that every thing of the job is whole at one place, and does not ask for the transfer. Beside that there
// can only be copies without an answer. Nobody reads the warning about them if the transfer is not there any more.
func (j *job) accounted() {
	j.t.Helper()
	inTrash, want := map[string]string{}, j.before
	for _, entry := range j.settled() {
		inTrash[entry.Path] = entry.Place
	}
	now := j.withoutTrials()
	for _, at := range jobThings {
		place, isDeleted := inTrash[at]
		_, isThere := now[jobThings[1]]
		if at == jobThings[0] {
			objects, _ := now.sizeOf(at)
			all, _ := j.before.sizeOf(at)
			isThere = objects == all
		}
		switch {
		case isDeleted && place == at: // the bucket hides it
			want = maps.Clone(want)
			maps.DeleteFunc(want, func(key, _ string) bool { _, ok := isAtOrIn(key, at); return ok })
		case isDeleted:
			want = want.after(j.t, nil, rename{at, place})
		case !isThere && j.operation == wire.OperationMove:
			want = want.after(j.t, nil, rename{at, "there/" + path.Base(at)})
		}
	}
	isLate := false // one request was cut off, and the server can do it after everything else
	for key, content := range now {
		if _, isWanted := want[key]; isWanted {
			continue
		}
		if isTwinOf(j.before, key, content) {
			delete(now, key)
		} else if !isLate && isTwinInTrash(j.before, key, content) {
			isLate = true
			delete(now, key)
		}
	}
	compareTrees(j.t, "the bucket", now, want)
}

// isTwinOf reports whether an object is a copy of one of the job, at the place where a move or a way back makes it.
func isTwinOf(before tree, key, content string) bool {
	rest, isMoved := strings.CutPrefix(key, "there/")
	if !isMoved {
		return before[key] == content && isJobThing(key)
	}
	was, ok := before["home/"+rest]
	return ok && was == content
}

// isTwinInTrash reports the same for the place to which a deletion copies it.
func isTwinInTrash(before tree, key, content string) bool {
	_, rest, isInTrash := strings.Cut(key, "home/.filebridge-trash/")
	_, rest, _ = strings.Cut(rest, "/") // the folder of the operation
	was, ok := before["home/"+rest]
	return isInTrash && ok && was == content
}

// Many transfers begin at once and want the same things and the same names. Some of them fail, and that is fine. But every
// file is at one place in the end, and what is in the trash comes back.
func TestTransfersInEachOthersWayInAnObjectStore(t *testing.T) {
	t.Parallel()
	for i := range max(4, kills()/2) {
		kind := []kindOfBucket{kindsOfBuckets[0], kindsOfBuckets[1], kindsOfBuckets[8], kindsOfBuckets[5]}[i%4]
		t.Run(fmt.Sprintf("%s %d", kind.name, i), func(t *testing.T) {
			t.Parallel()
			seed := rand.Uint64()
			t.Logf("seed %d", seed)
			random := rand.New(rand.NewPCG(seed, 0))
			b := kind.on(start(t))
			names := []string{"a", "b", "c", "d.txt", "a/in", "b/in", "e.txt", "other"}
			for _, name := range names {
				if strings.HasSuffix(name, ".txt") {
					b.put("home/" + name)
					continue
				}
				for i := range 12 {
					b.put(fmt.Sprintf("home/%s/%02d", name, i))
				}
			}
			before := map[string]int{}
			for _, content := range b.objects() {
				before[content]++
			}
			b.server.FailAtOnce(func(s3test.Request) s3test.Fault { time.Sleep(time.Millisecond); return s3test.None })
			var ids []string
			any := func() string { return "home/" + names[random.IntN(len(names))] }
			for range 24 {
				n := wire.NewTransfer{Operation: wire.OperationMove, Sources: b.sources(any())}
				switch random.IntN(4) {
				case 0:
					n.Operation = wire.OperationDelete
				case 1:
					n.Target = b.to(any())
				default:
					n.Target, n.Name = b.to("home"), path.Base(any())
				}
				// It can be refused at once, because another one is at work there.
				if t, err := b.ask(n); err == nil {
					ids = append(ids, t.ID)
				}
				if entries := b.trash(); random.IntN(4) == 0 && len(entries) > 0 {
					if t, err := b.restoreEntries(entries[random.IntN(len(entries))].ID); err == nil {
						ids = append(ids, t.ID)
					}
				}
				time.Sleep(time.Duration(random.IntN(60)) * time.Millisecond)
			}
			// A target that is gone is one that can come back, so such a transfer waits for ever.
			done := 0
			for _, id := range ids {
				got := b.await(id, "at its end", hasStopped)
				if got.State == wire.TransferWaiting {
					b.transfer(http.MethodPost, id, "/cancel")
				}
				done += int(got.Files.Done)
			}
			t.Logf("%d of %d transfers have moved something", done, len(ids))
			for len(b.trash()) > 0 {
				entry := b.trash()[0]
				back, err := b.restoreEntries(entry.ID)
				if err != nil {
					t.Fatalf("%q cannot come back: %v", entry.Path, err)
				}
				if got := b.finished(back.ID); got.Files.Done != 1 {
					t.Fatalf("%q does not come back: %s, %+v", entry.Path, summary(got), b.items(back.ID, wire.ItemFailed))
				}
			}
			after := map[string]int{}
			for _, content := range b.objects() {
				after[content]++
			}
			if !maps.Equal(after, before) {
				for content, n := range before {
					if after[content] != n {
						t.Errorf("%q is there %d times", content, after[content])
					}
				}
				t.Errorf("%d files are there, want %d", len(after), len(before))
			}
			b.nothingOfOurs()
			b.settled()
		})
	}
}

// neighbour is another program that writes and deletes at both places while the engine works there.
type neighbour struct {
	*job
	mu     sync.Mutex
	random *rand.Rand
	places []string // what the two places begin with
	wrote  int
	own    map[string]bool     // the contents that it has perhaps replaced or deleted itself, which are no loss
	all    map[string][]string // the contents by the names below the places
}

// act does something with one file. The engine can change it at the same time.
func (n *neighbour) act() {
	n.mu.Lock()
	defer n.mu.Unlock()
	rest := fmt.Sprintf("%d/a//b+%%%d é.jpg", n.random.IntN(3), n.random.IntN(40))
	key := n.places[n.random.IntN(len(n.places))] + rest
	_, isThere := n.server.Objects()[key]
	if isThere {
		for _, content := range n.all[rest] {
			n.own[content] = true
		}
	}
	if isThere && n.random.IntN(3) == 0 {
		n.server.Delete(key)
		return
	}
	n.wrote++
	content := fmt.Sprintf("written by a neighbour, number %d", n.wrote)
	n.server.Put(key, content)
	n.all[rest] = append(n.all[rest], content)
}

// Another program writes at both places all the time. Nothing of what it writes is lost, and nothing that it leaves alone.
func TestOthersWriteIntoAnObjectStore(t *testing.T) {
	t.Parallel()
	kinds := []kindOfBucket{kindsOfBuckets[0], kindsOfBuckets[1], kindsOfBuckets[8]}
	for i := range 2 * kills() {
		operation, kind := jobs[i%3], kinds[i/3%len(kinds)]
		t.Run(fmt.Sprintf("%s %s %d", operation, kind.name, i), func(t *testing.T) {
			t.Parallel()
			seed := rand.Uint64()
			t.Logf("seed %d", seed)
			b := kind.on(start(t))
			b.fillFor(40)
			j := b.prepareJob(kind, operation)
			n := &neighbour{job: j, random: rand.New(rand.NewPCG(seed, 0)), places: []string{"home/photos/"}, own: map[string]bool{}, all: map[string][]string{}}
			if operation == wire.OperationMove {
				n.places = append(n.places, "there/photos/")
			}
			for key, content := range j.before {
				if rest, ok := strings.CutPrefix(key, "home/photos/"); ok && rest != "" {
					n.all[rest] = []string{content}
				}
			}
			var requests atomic.Int32
			every := int32(2 + n.random.IntN(12))
			b.server.Fail(func(s3test.Request) s3test.Fault {
				if requests.Add(1)%every == 0 {
					n.act()
				}
				return s3test.None
			})
			j.begin()
			got := j.finished(j.id)
			b.server.Fail(nil)
			t.Logf("%d files were written meanwhile: %s", n.wrote, summary(got))
			for _, item := range j.items(j.id, wire.ItemFailed) {
				if code := item.Error.Code; code != wire.CodeChanged && code != wire.CodeExists {
					t.Errorf("%q has failed: %+v", item.Source.Path, item.Error)
				}
			}
			all := j.contents()
			for rest, contents := range n.all {
				for _, content := range contents {
					if all[content] == 0 && !n.own[content] {
						t.Errorf("%q at %q is nowhere", content, rest)
					}
				}
			}
			b.nothingOfOurs()
			b.settled()
		})
	}
}

// The server takes a request and says nothing about it, while it goes on with all others. The engine gives up after half a
// minute, and a deletion without an answer keeps it from the next one for a while, because it can still be done.
func TestSilentObjectStore(t *testing.T) {
	t.Parallel()
	for _, kind := range kindsOfBuckets[:2] {
		for _, operation := range jobs {
			t.Run(fmt.Sprintf("%s %s", operation, kind.name), func(t *testing.T) {
				t.Parallel()
				b := kind.on(start(t))
				b.fillFor(40)
				b.put("else/a.txt")
				j := b.prepareJob(kind, operation)
				maps.DeleteFunc(j.versions, func(key, _ string) bool { return strings.HasPrefix(key, "else/") })
				isMeant := j.isRemoval()
				if operation == wire.OperationErase {
					isMeant = func(r s3test.Request) bool { return strings.HasPrefix(r.Operation, "Delete") }
				}
				reached := make(chan struct{})
				var once sync.Once
				b.server.Fail(func(r s3test.Request) (fault s3test.Fault) {
					if isMeant(r) {
						once.Do(func() {
							fault = s3test.Hangs
							close(reached)
						})
					}
					return fault
				})
				begin := time.Now()
				j.begin()
				b.happens("a deletion", reached)
				// Meanwhile everybody can do something else there.
				b.finished(b.rename(b.sources("else/a.txt")[0], "b.txt"))
				if took := time.Since(begin); j.transfer(http.MethodGet, j.id, "").State == wire.TransferFinished {
					t.Errorf("after %v the job was done, so this test proves nothing", took)
				}
				if l, err := b.list(b.connection, "else"); err != nil {
					t.Error(err)
				} else {
					wantNames(t, l, "b.txt")
				}
				b.finished(b.rename(b.sources("else/b.txt")[0], "a.txt"))
				j.cut = 1
				j.check()
				t.Logf("done after %v", time.Since(begin).Round(time.Second))
			})
		}
	}
}

// A deletion has no answer, and the server does it some seconds later. If the thing was back at its old place by then, it would
// be gone at both, because it is the same file. So nothing is done before that cannot happen any more, also not by the next
// engine.
func TestLateDeletionHitsNothing(t *testing.T) {
	t.Parallel()
	for _, kind := range []kindOfBucket{kindsOfBuckets[0], kindsOfBuckets[6], kindsOfBuckets[8]} {
		for _, operation := range jobs[:2] {
			for _, isKilled := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s %s, killed %t", operation, kind.name, isKilled), func(t *testing.T) {
					t.Parallel()
					b := kind.on(start(t))
					b.fillFor(12)
					j := b.prepareJob(kind, operation)
					isMeant, reached := j.isRemoval(), make(chan struct{})
					var once sync.Once
					b.server.Fail(func(r s3test.Request) s3test.Fault {
						if !isMeant(r) {
							return s3test.None
						}
						once.Do(func() {
							close(reached)
							time.AfterFunc(4*time.Second, func() {
								b.server.Fail(nil)
								b.server.Deliver()
							})
						})
						return s3test.Late
					})
					j.begin()
					b.happens("a deletion", reached)
					if isKilled {
						b.stop(syscall.SIGKILL)
						b.launch()
					}
					if got := b.finished(j.id); got.Files.Done != 2 {
						t.Fatalf("not done: %s", summary(got))
					}
					if operation == wire.OperationMove {
						j.id = b.move("home", b.sources("there/photos", "there/one.txt")...)
					} else {
						j.id = b.restore(j.id)
					}
					if got := b.finished(j.id); got.Files.Done != 2 {
						t.Errorf("it does not come back: %s", summary(got))
					}
					b.server.Deliver()
					compareTrees(t, "the bucket", j.withoutTrials(), j.before)
				})
			}
		}
	}
}

// onItsWay is how long the program of these tests waits for a request without an answer, see writeOverlay.
const onItsWay = 10 * time.Second

// The answer to a deletion for good is lost, and from then on nobody may list versions. That says nothing about the request.
// What a bucket hides can be put back although its deletion has begun, and keeps the id of its version. So as long as the
// request can arrive, it must not come back, whatever becomes of the transfer or of the engine.
func TestLateDeletionForGoodHitsNothing(t *testing.T) {
	t.Parallel()
	for _, what := range []string{"left alone", "cancelled", "killed"} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			b := inBucket(start(t), func(s *s3test.Switches) { s.Versions = s3test.Enabled })
			b.put("docs/one.txt", "docs/other.txt")
			before := b.objects()
			if got := b.finished(b.remove(b.sources("docs/one.txt")...)); got.Files.Done != 1 {
				t.Fatalf("a deletion: %s", summary(got))
			}
			entry := b.inTrash("docs/one.txt")[0]
			sent := make(chan struct{})
			var isSent atomic.Bool
			var answered atomic.Pointer[time.Time] // the first request after that; the engine cannot hear of the server before
			b.server.Fail(func(r s3test.Request) s3test.Fault {
				switch {
				case r.Operation == "DeleteObjects":
					if isSent.CompareAndSwap(false, true) {
						close(sent)
					}
					return s3test.Late
				case !isSent.Load():
					return s3test.None
				}
				now := time.Now()
				answered.CompareAndSwap(nil, &now)
				if r.Operation == "ListObjectVersions" {
					return s3test.Denied
				}
				return s3test.None
			})
			id := b.erase(entry)
			b.happens("a deletion", sent)
			switch what {
			case "cancelled":
				b.transfer(http.MethodPost, id, "/cancel")
			case "killed":
				b.stop(syscall.SIGKILL)
				answered.Store(nil)
				b.launch()
			}
			var back wire.Transfer
			for deadline := time.Now().Add(4 * time.Minute); ; time.Sleep(20 * time.Millisecond) {
				var err error
				if back, err = b.restoreEntries(entry.ID); err == nil {
					break
				}
				if wire.CodeOf(err) != wire.CodeInUse || time.Now().After(deadline) {
					t.Fatalf("it cannot come back: %v", err)
				}
			}
			waited := time.Since(*answered.Load())
			b.server.Fail(nil)
			for got := b.finished(back.ID); got.Files.Failed != 0; got = b.finished(back.ID) { // it was refused the list too
				b.transfer(http.MethodPost, back.ID, "/retry")
			}
			if waited < onItsWay {
				t.Errorf("it could come back %s after an answer, and then the last request arrives", waited)
				b.server.Deliver()
			}
			b.wantObjects(before)
			b.wantTrash(nil)
			if what != "cancelled" {
				b.notGone(id, 1, wire.CodeCannotErase)
			}
		})
	}
}

// Whoever cancels while the engine finds out what the server can do finds nothing of that in the folder.
func TestCancelledDuringTheTryOut(t *testing.T) {
	t.Parallel()
	for _, kind := range []kindOfBucket{kindsOfBuckets[0], kindsOfBuckets[1], kindsOfBuckets[6], kindsOfBuckets[8]} {
		for number := range int32(9) {
			t.Run(fmt.Sprintf("%s, request %d", kind.name, number+1), func(t *testing.T) {
				t.Parallel()
				b := kind.on(start(t))
				b.fillFor(3)
				j := b.prepareJob(kind, wire.OperationMove)
				var hasBegun atomic.Bool
				h := b.hold(number+1, func(r s3test.Request) bool {
					if r.Operation == "PutObject" {
						hasBegun.Store(true)
					}
					return hasBegun.Load() && !strings.HasPrefix(r.Operation, "List")
				})
				j.begin()
				b.happens("the engine tries the bucket out", h.reached)
				j.transfer(http.MethodPost, j.id, "/cancel")
				h.letGo()
				j.cancelled()
				b.nothingOfOurs()
				b.settled()
			})
		}
	}
}
