package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests are about a request to an object store whose answer was lost, and that happens while the engine looks where things are.
// Each request that changes something is late once, and the server does it right before each of those that follow, also in later calls
// and after a new start of the engine. With FILEBRIDGE_MODEL_RUNS=1 that is so for all combinations, and takes a quarter of an hour of
// one processor. Otherwise only for some of them, and for those that have found something.

// tardiness lets one request be late, and says when it happens.
type tardiness struct {
	server      *s3test.Server
	late, after int
	saves       bool               // when all is done, somebody writes there before the late one happens
	isTrial     bool               // only requests of a try-out are late, and otherwise only the others
	onLate      func()             // comes when the request is sent
	onHappens   func(isAfter bool) // comes right before and after it

	mu              sync.Mutex
	count, sentAt   int
	hasHappened     bool
	what, happening string
	log             []string
}

// isOfTrial reports whether a request is about the objects of a try-out.
func isOfTrial(r *http.Request) bool {
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(strings.NewReader(string(body)))
	return isTrial(r.URL.Path) || strings.Contains(string(body), "fb-")
}

func (l *tardiness) request(r s3test.Request) s3test.Fault {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.log = append(l.log, r.Operation+" "+r.Key+" "+r.HTTP.URL.RawQuery)
	if l.sentAt > 0 && !l.hasHappened && r.Number >= l.sentAt+l.after {
		l.happens(r)
	}
	if l.sentAt > 0 || r.HTTP.Method == http.MethodGet || r.HTTP.Method == http.MethodHead || isOfTrial(r.HTTP) != l.isTrial {
		return s3test.None
	}
	if l.count++; l.count != l.late {
		return s3test.None
	}
	l.sentAt, l.what = r.Number, r.Operation+" "+r.Key
	l.log = append(l.log, "    that was late")
	if l.onLate != nil {
		l.onLate()
	}
	return s3test.Late
}

func (l *tardiness) happens(r s3test.Request) {
	if l.onHappens != nil {
		l.onHappens(false)
	}
	if l.server.Deliver() == 0 {
		return // the server has not even noted it
	}
	l.hasHappened, l.happening = true, r.Operation+" "+r.Key
	l.log = append(l.log[:len(l.log)-1], "    it happens", l.log[len(l.log)-1])
	if l.onHappens != nil {
		l.onHappens(true)
	}
}

// state returns whether there was such a request, and whether it has happened before the end.
func (l *tardiness) state() (wasSent, hasHappened bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.sentAt > 0, l.hasHappened
}

// onEachLate calls a test with each late request and each moment.
func onEachLate(t *testing.T, server *s3test.Server, test func(l *tardiness)) {
	const mostRequests, mostMoments = 40, 60
	for late := 1; late <= mostRequests; late++ {
		saves := false
		for after := 1; after <= mostMoments; after++ {
			empty(server)
			l := &tardiness{server: server, late: late, after: after, saves: saves}
			test(l)
			server.Fail(nil)
			server.Deliver()
			wasSent, hasHappened := l.state()
			if t.Failed() {
				t.Fatalf("%s was late and has happened before request %d after it, %s:\n%s", l.what, after, l.happening, strings.Join(l.log, "\n"))
			}
			if !wasSent {
				return
			}
			if !hasHappened && saves {
				break
			}
			saves = !hasHappened
		}
	}
}

// settle calls something until nothing is left to do, as the queue does. If a call has to wait, two minutes go by.
func (q *relocating) settle(call func() error) error {
	q.t.Helper()
	for range 30 {
		err := call()
		switch code := wire.CodeOf(err); {
		case errors.Is(err, queue.ErrAtWork):
			q.wait()
			later(q.files, q.server)
		case err == nil, err == queue.ErrExists, code != wire.CodeRemoteUnreachable && code != wire.CodeRemoteTimeout && code != wire.CodeRemoteError:
			return err
		}
	}
	q.t.Error("it does not end")
	return nil
}

// These are what somebody else does meanwhile, and how the user ends it.
const (
	nobodyElse   = ""
	changesFirst = ", somebody changes the original right before it happens"
	changesThen  = ", somebody changes the original right after it"
	changesSoon  = ", somebody changes the original as soon as it is sent"
	takesFirst   = ", somebody takes the new name right before it happens"
	takesThen    = ", somebody takes the new name right after it"
	wroteAnew    = ", somebody has written it anew"
	deletedAnew  = ", somebody has written it anew and deleted that"

	cancelledAtOnce   = "cancelled at once"
	cancelledAtTheEnd = "cancelled at the end"
)

// picks takes a number apart, so that each one stands for another combination.
type picks int

func (p *picks) of(n int) int {
	i := int(*p) % n
	*p /= picks(n)
	return i
}

func TestRelocateWhileARequestHappens(t *testing.T) {
	files := map[string]string{"photos/": "", "photos/a": "content of a", "photos/b/c": "content of c, which is longer", "z": "last"}
	ways := []struct{ name, from, to string }{{"rename", "photos", "pictures"}, {"delete", "photos", trashedPhotos}, {"back", trashedPhotos, "photos"}}
	ends := []string{"goes on", cancelledAtOnce, cancelledAtTheEnd}
	kinds := []wire.EntryKind{wire.Folder, wire.File}
	elses := []string{nobodyElse, changesFirst, changesThen, changesSoon, takesFirst, takesThen}
	all := append(slices.Clone(settings), settings[0])
	all[len(settings)].name, all[len(settings)].set = "with versions that nobody may see", func(w *s3test.Switches) {
		w.Versions, w.Denies = s3test.Enabled, []string{"s3:GetBucketVersioning", "s3:ListBucketVersions"}
	}
	always := []string{
		"delete of a file, random without conditions, goes on, a new engine true, a try-out false",
		"rename of a file, without conditions, goes on, a new engine true, a try-out false",
		"rename of a folder, in parts, cancelled at the end, a new engine false, a try-out false",
		"delete of a folder, plain, cancelled at the end, a new engine false, a try-out false",
		"delete of a file, random ETags, cancelled at the end, a new engine false, a try-out false",
		"delete of a file, versions without conditions, cancelled at the end, a new engine true, a try-out false",
	}
	for n := range len(all) * len(ways) * len(ends) * len(kinds) * 2 * 2 * len(elses) {
		p := picks(n)
		setting, way, end, kind, isAgain, isTrial, other := all[p.of(len(all))], ways[p.of(len(ways))], ends[p.of(len(ends))], kinds[p.of(len(kinds))], p.of(2) == 1, p.of(2) == 1, elses[p.of(len(elses))]
		name := fmt.Sprintf("%s of a %s, %s, %s, a new engine %t, a try-out %t%s", way.name, kind, setting.name, end, isAgain, isTrial, other)
		switch {
		case isInTrash(way.from) && strings.Contains(other, "changes"), isInTrash(way.to) && strings.Contains(other, "takes"):
			continue // nobody knows a place in the trash
		case other != nobodyElse && (isTrial || strings.HasSuffix(setting.name, "without conditions")): // which the warning asks for
			continue
		case os.Getenv("FILEBRIDGE_MODEL_RUNS") == "" && n%97 != 0 && !slices.Contains(always, name):
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g, f := storeWithFront(t, setting.options)
			onEachLate(t, f.server, func(l *tardiness) {
				f.server.Set(func(w *s3test.Switches) { *w = s3test.Switches{} })
				f.server.Set(setting.set)
				l.isTrial = isTrial
				files := movedTo(files, "photos/", way.from+"/")
				if kind == wire.File {
					files = map[string]string{way.from: "content of a", "z": "last"}
				}
				relocateWhile(t, g, f, l, files, way.from, way.to, end, isAgain, other)
			})
		})
	}
}

func relocateWhile(t *testing.T, g *target, f *front, l *tardiness, files map[string]string, from, to, end string, isAgain bool, other string) {
	server := l.server
	fill(server, files)
	kind, name := wire.Folder, "/a"
	if _, isFile := files[from]; isFile {
		kind, name = wire.File, ""
	}
	q := relocates(t, g, server, from, to, kind)
	q.arrive, q.rest = func() { server.Deliver() }, func() { f.rest(t) }
	kept, theirs := map[string]bool{}, map[string]string{}
	for key, content := range files {
		if key != "z" && content != "" {
			kept[content] = true
		}
	}
	writes := func(key, content string) {
		delete(kept, server.Objects()[key])
		kept[content], theirs[key] = true, content
		server.Put(key, content)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer func() { cancel() }()
	stop := make(chan struct{})
	q.stop = stop
	l.onLate = func() {
		if other == changesSoon {
			writes(from+name, "changed by somebody else")
		}
		if end == cancelledAtOnce {
			close(stop)
		}
		if isAgain {
			cancel()
		}
	}
	l.onHappens = func(isAfter bool) {
		if (other == changesFirst || other == changesThen) && isAfter == (other == changesThen) && theirs[from+name] == "" {
			writes(from+name, "changed by somebody else")
		}
		if (other == takesFirst || other == takesThen) && isAfter == (other == takesThen) && theirs[to+name] == "" {
			writes(to+name, "written by somebody else")
		}
	}
	if end == cancelledAtTheEnd {
		q.before = func(what string) error {
			if what == "Seal" {
				return context.Canceled
			}
			return nil
		}
	}
	server.Fail(l.request)
	call := func() error {
		err := q.call(ctx)
		if ctx.Err() != nil {
			q.restart()
			ctx, cancel = context.WithCancel(t.Context())
			if (end != cancelledAtOnce || q.stop == nil) && errors.Is(err, context.Canceled) {
				err = wire.Errorf(wire.CodeRemoteUnreachable, "the engine has ended")
			}
		}
		return err
	}
	err := q.settle(call)
	isBack, isUndone := false, false
	if q.r.Phase == queue.PhaseCopy && err != nil { // it was cancelled, or has failed
		isBack = q.r.Begun
		q.before = func(string) error { return nil }
		q.r.Phase, q.stop = queue.PhaseUndo, nil
		before := err
		if err = q.settle(call); err == nil {
			if isUndone = true; end == "goes on" {
				err = before
			}
		}
	} else if err != nil && q.r.Phase == queue.PhaseRemove {
		q.stop = nil
		err = q.settle(call)
	}
	server.Fail(nil)
	if l.saves {
		for _, place := range []string{from, to} {
			if !isInTrash(place) {
				writes(place+name, "saved later at "+place)
			}
		}
	}
	server.Deliver()
	told := fmt.Sprintf("the end is %v, with the warnings %q", err, q.warnings)
	says := func(texts ...string) bool {
		return slices.ContainsFunc(q.warnings, func(warning string) bool {
			return slices.ContainsFunc(texts, func(text string) bool { return strings.Contains(warning, text) })
		})
	}
	hasSaid := err != nil || says("still at the old place")
	if isBack {
		hasSaid = !isUndone || says(" can still get ", " still has ")
	}
	got := visibleIn(server)
	for content := range kept {
		if !slices.Contains(slices.Collect(maps.Values(got)), content) {
			t.Errorf("%q is nowhere: %q, %s", content, got, told)
		}
	}
	for key, content := range theirs {
		if got[key] != content && (l.saves || !strings.HasPrefix(key, from)) {
			t.Errorf("%s of somebody else is not at %s any more: %q, %s", content, key, got, told)
		}
	}
	if other == nobodyElse {
		if err != nil {
			t.Errorf("%s", told)
		}
		want := movedTo(files, from, to)
		for key := range theirs {
			delete(want, key)
			delete(got, key)
		}
		if isBack || q.r.Phase == queue.PhaseUndo {
			want = maps.Clone(files)
			for key := range theirs {
				delete(want, key)
			}
			if says(" can still get ", " still has ") {
				maps.DeleteFunc(got, func(key, _ string) bool { return strings.HasPrefix(key, to) })
			}
		}
		if !maps.Equal(got, want) {
			t.Errorf("got %q, want %q, %s", got, want, told)
		}
	} else if !hasSaid {
		isAt := from
		if isBack {
			isAt = to
		}
		for key, content := range got {
			if strings.HasPrefix(key, isAt) && theirs[key] != content {
				t.Errorf("nobody has said that %s is still there: %q, %s", key, got, told)
			}
		}
	}
	q.wantNoParts()
}

// hideSettings are the kinds of servers that keep versions.
var hideSettings = []struct {
	name string
	set  func(*s3test.Switches)
}{
	{"plain", func(w *s3test.Switches) {}},
	{"without conditions", func(w *s3test.Switches) {
		w.IgnoresNew, w.IgnoresSource, w.IgnoresDeleted, w.NoNullID = true, true, true, true
	}},
	{"one by one", func(w *s3test.Switches) { w.RefusesMany = true }},
	{"with silent markers", func(w *s3test.Switches) { w.SilentMarkers = true }},
	{"one by one without conditions, with silent markers", func(w *s3test.Switches) {
		w.RefusesMany, w.SilentMarkers, w.IgnoresNew, w.IgnoresDeleted = true, true, true, true
	}},
	{"with the markers first, and small pages", func(w *s3test.Switches) { w.MarkersFirst, w.Page = true, 1 }},
}

// These are the works of versionsWhile, and which of its requests are late.
const (
	hidesOnly   = "a deletion"
	hidesBack   = "a deletion that is given up and put back"
	hidesErased = "a deletion that is given up and deleted for good"
	showsOnly   = "a way back"
	showsAgain  = "a way back that is given up and begun again"
	showsHidden = "a way back, and then it is deleted again"
	erasesOnly  = "deleting for good"
	erasesBack  = "deleting for good, and what is left comes back"
)

func TestVersionsWhileARequestHappens(t *testing.T) {
	works := []string{hidesOnly, hidesBack, hidesErased, showsOnly, showsAgain, showsHidden, erasesOnly, erasesBack}
	kinds := []wire.EntryKind{wire.Folder, wire.File}
	elses := []string{nobodyElse, changesFirst, changesThen, changesSoon, wroteAnew, deletedAnew}
	always := []string{
		"a way back of a file, without conditions, a new engine false, somebody has written it anew and deleted that",
		"a way back of a file, without conditions, a new engine true, somebody has written it anew and deleted that",
		"a way back that is given up and begun again of a file, without conditions, a new engine false, somebody has written it anew and deleted that",
	}
	for n := range len(hideSettings) * len(works) * len(kinds) * 2 * len(elses) {
		p := picks(n)
		setting, work, kind, isAgain, other := hideSettings[p.of(len(hideSettings))], works[p.of(len(works))], kinds[p.of(len(kinds))], p.of(2) == 1, elses[p.of(len(elses))]
		name := fmt.Sprintf("%s of a %s, %s, a new engine %t%s", work, kind, setting.name, isAgain, other)
		if os.Getenv("FILEBRIDGE_MODEL_RUNS") == "" && n%43 != 0 && !slices.Contains(always, name) {
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g, f := storeWithFront(t, nil)
			onEachLate(t, f.server, func(l *tardiness) {
				f.server.Set(func(w *s3test.Switches) { *w = s3test.Switches{Versions: s3test.Enabled} })
				f.server.Set(setting.set)
				versionsWhile(t, g, f, l, kind, work, isAgain, other)
			})
		})
	}
}

func versionsWhile(t *testing.T, g *target, f *front, l *tardiness, kind wire.EntryKind, work string, isAgain bool, other string) {
	server, isDeletion := l.server, work == hidesOnly || work == hidesBack || work == hidesErased
	first, second := "photos", ""
	if kind == wire.Folder {
		first, second = "photos/a", "photos/b/c"
		server.Put("photos/", "")
		server.Put(second, "content of c")
	}
	server.Put(first, "deleted long ago")
	server.Delete(first)
	server.Put(first, "an earlier one")
	server.Put(first, "content of a")
	server.Put("z", "last")
	isTheirs := false
	mine := []string{"content of a"} // that nobody else has replaced
	if second != "" {
		mine = append(mine, "content of c")
	}
	writes := func() {
		if isTheirs = true; server.Objects()[first] == "content of a" {
			mine = mine[1:]
		}
		server.Put(first, "written by somebody else")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer func() { cancel() }()
	l.onLate = func() {
		if other == changesSoon {
			writes()
		}
		if isAgain {
			cancel()
		}
	}
	l.onHappens = func(isAfter bool) {
		if (other == changesFirst || other == changesThen) && isAfter == (other == changesThen) && !isTheirs {
			writes()
		}
	}

	q := hides(t, g, server, "photos", kind)
	q.arrive, q.rest = func() { server.Deliver() }, func() { f.rest(t) }
	files := q.files
	started := func(q *relocating) {
		if ctx.Err() != nil {
			q.restart()
			files = q.files
			ctx, cancel = context.WithCancel(t.Context())
		}
	}
	// runs goes on until it has ended, or only until something is wrong.
	runs := func(q *relocating, givesUp bool) error {
		q.files = files
		call := func() error {
			err := q.call(ctx)
			if started(q); errors.Is(err, context.Canceled) {
				err = wire.Errorf(wire.CodeRemoteUnreachable, "the engine has ended")
			}
			return err
		}
		if givesUp {
			return call()
		}
		return q.settle(call)
	}
	back := func(id string) *relocating {
		b := relocates(t, g, server, "", "photos", kind)
		b.r.ID, b.r.Way, b.r.Phase, b.parts, b.arrive, b.rest = q.r.ID+id, wire.WayVersions, queue.PhaseRemove, q.parts, q.arrive, q.rest
		return b
	}
	erase := func() error {
		entry := queue.Erased{ID: q.r.ID, Name: "photos", Kind: kind, Hidden: &queue.Hidden{Path: "photos", Known: func(part int) ([]queue.Object, error) { return slices.Clone(q.parts[part]), nil }}}
		asks := isAgain
		for range 30 {
			n := &news{}
			err := files.Erase(ctx, queue.Erase{Folder: g.at(inTrash), Operation: operation, Things: []queue.Erased{entry}, Ask: asks}, n.erasing(t))
			q.files = files
			if ctx.Err() != nil {
				started(q)
				asks = true
				continue
			}
			if why, isOver := n.ended["photos"]; isOver {
				return why
			}
			if errors.Is(err, queue.ErrAtWork) {
				later(files, server)
			}
			if asks = err != nil && (!asks || errors.Is(err, queue.ErrAtWork)); !asks && err == nil && work == erasesBack && l.sentAt > 0 {
				return errStays // the user has changed his mind
			}
		}
		t.Error("the erase does not end")
		return nil
	}

	has := func(content string) (isThere, isSeen bool) {
		for _, all := range server.Versions() {
			for i, v := range all {
				isThere = isThere || v.Content == content
				isSeen = isSeen || v.Content == content && i == 0
			}
		}
		return isThere, isSeen
	}
	show := func() string {
		text := ""
		for key, all := range server.Versions() {
			for _, v := range all {
				if !isTrial(key) {
					text += fmt.Sprintf("%s %s %q %t, ", key, v.ID, v.Content, v.IsMarker)
				}
			}
		}
		return text
	}
	told := []any{}
	seen := func(when string) {
		t.Helper()
		for _, content := range mine {
			if isThere, isSeen := has(content); !isSeen {
				t.Errorf("%s, %q is not there to see, but still a version: %t; %v %s", when, content, isThere, told, show())
			}
		}
	}
	erased := func(when string, why error) {
		t.Helper()
		for _, content := range mine {
			switch isThere, isSeen := has(content); {
			case why == nil && isThere && !isSeen:
				t.Errorf("%s, %q is still a version, and nobody knows it; %v %s", when, content, told, show())
			case why != nil && !isThere && strings.Contains(why.Error(), "nothing was deleted"):
				t.Errorf("%s, %q has gone; %v %s", when, content, told, show())
			}
		}
	}

	if isDeletion {
		server.Fail(l.request)
	}
	givesUp := work == hidesBack || work == hidesErased
	err := runs(q, givesUp)
	told = append(told, "the deletion:", err)
	if !q.r.Begun || errors.As(err, new(*queue.Refused)) { // so there is no entry in the trash
		server.Deliver()
		seen("after a deletion that has never begun")
		return
	}
	if (other == wroteAnew || other == deletedAnew) && !isDeletion {
		if writes(); other == deletedAnew {
			server.Delete(first)
		}
	}
	saves := func() {
		if l.saves {
			if len(mine) > 0 && mine[0] == "content of a" && server.Objects()[first] == mine[0] {
				mine = mine[1:]
			}
			server.Put(first, "saved later")
		}
	}
	switch work {
	case hidesOnly:
		server.Fail(nil)
		saves()
		server.Deliver()
		for _, content := range mine {
			if _, isSeen := has(content); isSeen && err == nil && len(q.warnings) == 0 {
				t.Errorf("%q is still there to see", content)
			}
		}
		if err != nil && other == nobodyElse {
			t.Errorf("got %v", err)
		}
		if err := runs(back("-back"), false); err != nil {
			t.Errorf("the way back: %v %v", told, err)
		}
		seen("after the way back")
	case hidesBack:
		err := runs(back("-back"), false)
		if told = append(told, "the way back:", err); err != nil && other == nobodyElse && wire.CodeOf(err) != wire.CodePathNotFound {
			t.Errorf("%v", told)
		}
		saves()
		server.Deliver()
		seen("after the way back")
	case hidesErased:
		why := erase()
		told = append(told, "the erase:", why)
		server.Deliver()
		erased("after the erase", why)
	case showsOnly, showsAgain, showsHidden:
		server.Fail(l.request)
		b := back("-back")
		if work == showsAgain {
			if told = append(told, "the first way back:", runs(b, true)); !isAgain { // a new engine goes on with the same one
				b = back("-again")
			}
		}
		err := runs(b, false)
		if told = append(told, "the way back:", err); err != nil && wire.CodeOf(err) != wire.CodePathNotFound {
			t.Errorf("%v", told)
		}
		if work == showsHidden {
			q = hides(t, g, server, "photos", kind)
			q.arrive, q.rest = func() { server.Deliver() }, func() { f.rest(t) }
			told = append(told, "the second deletion:", runs(q, false))
			server.Deliver()
			told = append(told, "the last way back:", runs(back("-last"), false))
		}
		saves()
		server.Deliver()
		seen("after the way back")
	default:
		server.Fail(l.request)
		why := erase()
		told = append(told, "the erase:", why)
		if why == errStays {
			err := runs(back("-back"), false)
			told = append(told, "the way back:", err)
			server.Deliver()
			for _, content := range mine {
				if isThere, isSeen := has(content); isThere && !isSeen {
					t.Errorf("after the way back, %q is still a version, and nobody knows it; %v %s", content, told, show())
				}
			}
			break
		}
		if server.Deliver(); why != nil {
			t.Errorf("%v", told)
		}
		erased("after the erase", why)
		for _, content := range []string{"an earlier one", "content of a", "content of c"} {
			if isThere, _ := has(content); isThere {
				t.Errorf("%q was not deleted: %v %s", content, told, show())
			}
		}
	}
	server.Fail(nil)
	if isThere, isSeen := has("deleted long ago"); !isThere || isSeen {
		t.Errorf("what was deleted long ago is there: %t, and can be seen: %t; %v", isThere, isSeen, told)
	}
	if isThere, isSeen := has("written by somebody else"); isTheirs && !isSeen && !(isThere && (l.saves || isDeletion || other == deletedAnew)) {
		t.Errorf("what somebody else has written is a version: %t, and cannot be seen; %v %s", isThere, told, show())
	}
	if _, isSeen := has("saved later"); l.saves && !isSeen && work != hidesErased && work != erasesOnly && work != erasesBack {
		t.Errorf("what was saved later cannot be seen; %v %s", told, show())
	}
	if _, isSeen := has("last"); !isSeen {
		t.Error("another file has gone")
	}
}

// eraseSettings are the kinds of servers for what was copied into the trash.
var eraseSettings = []struct {
	name    string
	set     func(*s3test.Switches)
	isBlind bool // nobody sees what a marker hides, see "Accepted risks" in the design
}{
	{"without versions", func(w *s3test.Switches) {}, false},
	{"with versions", func(w *s3test.Switches) { w.Versions = s3test.Enabled }, false},
	{"suspended", func(w *s3test.Switches) { w.Versions = s3test.Suspended }, false},
	{"without conditions", func(w *s3test.Switches) { w.IgnoresNew, w.IgnoresSource, w.IgnoresDeleted = true, true, true }, false},
	{"one by one", func(w *s3test.Switches) { w.RefusesMany = true }, false},
	{"without lists of versions", func(w *s3test.Switches) { w.NoVersions = true }, false},
	{"with versions that nobody may see", func(w *s3test.Switches) {
		w.Versions, w.Denies = s3test.Enabled, []string{"s3:GetBucketVersioning", "s3:ListBucketVersions"}
	}, true},
	{"suspended, with versions that nobody may see", func(w *s3test.Switches) {
		w.Versions, w.Denies = s3test.Suspended, []string{"s3:GetBucketVersioning", "s3:ListBucketVersions"}
	}, true},
}

// The store refuses a batch, so two deletions go out together. When a ends the engine, the HTTP server has already
// read the request for b/c but the store has not seen it. It must reach the store before the test advances the clock.
func TestEraseInAStoreWithTwoInFlight(t *testing.T) {
	g, server := objectStore(t, nil)
	f := &front{server: server}
	server.Set(func(w *s3test.Switches) { w.RefusesMany = true })
	began, ended := make(chan struct{}), make(chan struct{})
	f.start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/photos/a"):
			defer close(ended)
			select {
			case <-began:
			case <-time.After(5 * time.Second):
				t.Error("the other request has not begun")
			}
		case r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/photos/b/c"):
			close(began)
			select {
			case <-ended:
				time.Sleep(50 * time.Millisecond) // let the next engine start if nothing waits for this request
			case <-time.After(5 * time.Second):
				t.Error("the first request has not ended")
			}
		}
		f.ServeHTTP(w, r)
	}))
	g = connectAgain(t, g, server, map[string]string{"endpoint": f.url})
	l := &tardiness{server: server, late: 3, after: 3} // after the refused batch and the marker of the folder
	eraseWhile(t, g, f, l, wire.Folder, true, true, false)
	if l.what != "DeleteObject "+inTrash+"/photos/a" {
		t.Errorf("the late request was %s", l.what)
	}
	if _, ok := server.Objects()["photos/b/c"]; ok {
		t.Error("the way back began while a deletion was still on its way")
	}
}

func TestEraseInAStoreWhileARequestHappens(t *testing.T) {
	for n := range len(eraseSettings) * 2 * 2 * 2 {
		p := picks(n)
		setting, kind, isBack, isAgain := eraseSettings[p.of(len(eraseSettings))], []wire.EntryKind{wire.Folder, wire.File}[p.of(2)], p.of(2) == 1, p.of(2) == 1
		t.Run(fmt.Sprintf("a %s, %s, what is left comes back %t, a new engine %t", kind, setting.name, isBack, isAgain), func(t *testing.T) {
			t.Parallel()
			g, f := storeWithFront(t, nil)
			onEachLate(t, f.server, func(l *tardiness) {
				f.server.Set(func(w *s3test.Switches) { *w = s3test.Switches{} })
				f.server.Set(setting.set)
				eraseWhile(t, g, f, l, kind, isBack, isAgain, setting.isBlind)
			})
		})
	}
}

func eraseWhile(t *testing.T, g *target, f *front, l *tardiness, kind wire.EntryKind, isBack, isAgain, isBlind bool) {
	server, place := f.server, inTrash+"/photos"
	thing := map[string]string{place: "content of a"}
	if kind == wire.Folder {
		thing = map[string]string{place + "/": "", place + "/a": "content of a", place + "/b/c": "content of c"}
	}
	others := map[string]string{inTrash + "/photos2": "x", inTrash + "/other/a": "y", "docs/a": "z"}
	fill(server, others)
	fill(server, thing)
	ctx, cancel := context.WithCancel(t.Context())
	defer func() { cancel() }()
	l.onLate = func() {
		if isAgain {
			cancel()
		}
	}
	server.Fail(l.request)
	files, asks, isOver, why := New(runtime), false, false, error(nil)
	starts := func() {
		eventually(t, "the end of the erase", func() bool { return !files.isBusy(idOfName(g.id, inTrash)) })
		f.rest(t)
		ctx, cancel = context.WithCancel(t.Context())
		files, asks = New(runtime), true
	}
	for try := 0; !isOver; try++ {
		if try == 30 {
			t.Error("it does not end")
			break
		}
		n := &news{}
		err := files.Erase(ctx, queue.Erase{Folder: g.at(inTrash), Operation: operation, Things: []queue.Erased{{ID: "1", Name: "photos", Kind: kind}}, Ask: asks}, n.erasing(t))
		if why, isOver = n.ended["photos"]; isOver {
			break
		}
		if ctx.Err() != nil {
			starts()
			continue
		}
		if errors.Is(err, queue.ErrAtWork) {
			later(files, server)
		}
		if asks = err != nil && (!asks || errors.Is(err, queue.ErrAtWork)); isBack && !asks && err == nil {
			break // the user has changed his mind
		}
	}
	told := fmt.Sprintf("it is over: %t, with %v", isOver, why)
	left := map[string]string{}
	for key, content := range server.Objects() {
		if _, isIn := thing[key]; isIn {
			left[strings.Replace(key, place, "photos", 1)] = content
		}
	}
	if !isOver && len(left) > 0 { // what is left comes back
		q := relocates(t, g, server, place, "photos", kind)
		q.files, q.arrive = files, func() { server.Deliver() }
		if err := q.settle(func() error { return q.call(t.Context()) }); err != nil {
			t.Errorf("the way back of %q: %v", left, err)
		}
	} else {
		left = nil
	}
	server.Fail(nil)
	server.Deliver()
	want := maps.Clone(others)
	maps.Copy(want, left)
	got := visibleIn(server)
	if why != nil { // so a part of it is there
		if maps.DeleteFunc(got, func(key, _ string) bool { return thing[key] != "" || key == place+"/" }); !isBlind {
			t.Errorf("%s", told)
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("got %q, want %q, %s", got, want, told)
	}
	for key, all := range server.Versions() {
		if isThere := slices.ContainsFunc(all, func(v s3test.Version) bool { return !v.IsMarker }); isThere && thing[key] != "" && why == nil && !isBlind {
			t.Errorf("%s was not deleted for good: %+v, %s", key, all, told)
		}
	}
}

// The answer to an upload into an object store is lost, and the store does it at any moment of the calls that follow, also after a new start of
// the engine. Whichever of the two is there, it is the copy. If the name counted as taken, a move would leave a second copy beside it.
func TestUploadThatArrivesLate(t *testing.T) {
	t.Parallel()
	source := localDisk(t)
	source.write("a", theNew)
	for _, isLoose := range []bool{false, true} {
		for _, isAgain := range []bool{false, true} {
			for after := 1; ; after++ {
				to, server := objectStore(t, nil)
				server.Set(func(w *s3test.Switches) { w.IgnoresNew = isLoose })
				files := New(runtime)
				u := newUpload(t, files, source.at("a"), to.at("a"))
				sentAt, hasHappened := 0, false
				server.Fail(func(r s3test.Request) s3test.Fault {
					switch {
					case sentAt == 0 && r.Operation == "PutObject":
						sentAt = r.Number
						return s3test.Late
					case sentAt > 0 && !hasHappened && r.Number >= sentAt+after:
						hasHappened = true
						server.Deliver()
					}
					return s3test.None
				})
				r, err := queue.Receipt{}, errors.New("nobody has asked")
				var said []error
				for try := 0; err != nil && !errors.Is(err, queue.ErrExists) && try < 5; try++ {
					u.Item = fmt.Sprintf("i%d", number.Add(1)) // as in the queue, so nobody can know the first copy by its id
					if r, err = files.Upload(t.Context(), u, ignore); err != nil && !errors.Is(err, queue.ErrExists) {
						_ = files.Discard(t.Context(), u)
					}
					if said = append(said, err); isAgain {
						files = New(runtime)
					}
				}
				if got := server.Objects()["a"]; err != nil || got != theNew || r.Size != int64(len(theNew)) {
					t.Errorf("without conditions %t, a new start %t, before request %d after it: %+v, %q, and there is %q", isLoose, isAgain, after, r, said, got)
				}
				if !hasHappened {
					break
				}
			}
		}
	}
}
