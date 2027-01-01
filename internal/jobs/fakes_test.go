package jobs

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The files and the queue of the tests in this package. They are for all of its files, so whoever needs something special puts it into a hook, or
// embeds them in a type of his own test.

// nothing has the methods that no test needs. To call one ends the test.
type nothing struct {
	queue.Files
	queue.OnePlace
}

// fakeFiles are servers in memory, by their connections.
type fakeFiles struct {
	nothing
	mu      sync.Mutex
	servers map[string]*fakeServer
	calls   []string // such as "list a:docs"
	// hook is called before each call, without the lock. Its error ends the call.
	hook func(call string) error
}

// fakeServer is one side. Its paths are those of the connection.
type fakeServer struct {
	entries map[string]wire.Entry // files and folders, with everything that a list shows
	content map[string]string     // of files, for SHA256; without one it is the path
	facts   queue.Facts
	names   queue.Names
	disks   []queue.Disk
	user    string
	free    *int64
	lists   int // at the same time
	// list changes what a list shows, or fails in its place. The list says that it is complete, unless the facts say that nothing is proven.
	list map[string]func(l *wire.Listing) error
	// links are the folders that are links, and out those that no run reads.
	links map[string]bool
	out   map[string]string
}

func newFakeFiles(connections ...string) *fakeFiles {
	f := &fakeFiles{servers: map[string]*fakeServer{}}
	for _, c := range connections {
		f.servers[c] = &fakeServer{
			entries: map[string]wire.Entry{"": {Kind: wire.Folder}}, content: map[string]string{}, lists: 4,
			facts: queue.Facts{SideFacts: wire.SideFacts{Writes: true, Replaces: true, Deletes: true, Erases: true, Proves: true, Sees: "time", KeepsTimes: true, Folders: true}},
			list:  map[string]func(l *wire.Listing) error{}, links: map[string]bool{}, out: map[string]string{},
		}
	}
	return f
}

// put makes a file with the folders above it, and a folder if the path ends with /. at is its time, and its content goes by its path.
func (v *fakeServer) put(path string, size int64, at time.Time) {
	path, isFolder := strings.CutSuffix(path, "/")
	for i, c := range path {
		if above := path[:i]; c == '/' {
			if _, isThere := v.entries[above]; !isThere {
				v.entries[above] = wire.Entry{Name: lastOf(above), Path: above, Kind: wire.Folder}
			}
		}
	}
	e := wire.Entry{Name: lastOf(path), Path: path, Kind: wire.Folder}
	if !isFolder {
		e.Kind, e.Size, e.MTime = wire.File, &size, &at
	}
	v.entries[path] = e
}

// drop takes something away with all that is in it.
func (v *fakeServer) drop(path string) {
	for at := range v.entries {
		if at == path || strings.HasPrefix(at, path+"/") {
			delete(v.entries, at)
		}
	}
}

func lastOf(path string) string { return path[strings.LastIndexByte(path, '/')+1:] }

// begin notes a call and returns with the lock.
func (f *fakeFiles) begin(call string, at wire.Location) (*fakeServer, error) {
	call += " " + at.Connection + ":" + at.Path
	if f.hook != nil {
		if err := f.hook(call); err != nil {
			return nil, err
		}
	}
	f.mu.Lock()
	f.calls = append(f.calls, call)
	v := f.servers[at.Connection]
	if v == nil {
		f.mu.Unlock()
		return nil, wire.Errorf(wire.CodeNotFound, "there is no connection %q", at.Connection)
	}
	return v, nil
}

// one is a call about one thing that has to be there.
func (f *fakeFiles) one(call string, at wire.Location, do func(v *fakeServer, e wire.Entry)) error {
	v, err := f.begin(call, at)
	if err != nil {
		return err
	}
	defer f.mu.Unlock()
	e, isThere := v.entries[at.Path]
	if !isThere {
		return wire.Errorf(wire.CodePathNotFound, "%q does not exist", at.Path)
	}
	do(v, e)
	return nil
}

func (f *fakeFiles) List(_ context.Context, at wire.Location) (l wire.Listing, err error) {
	var change func(l *wire.Listing) error
	err = f.one("list", at, func(v *fakeServer, e wire.Entry) {
		for path, e := range v.entries {
			if above := strings.TrimSuffix(path[:len(path)-len(lastOf(path))], "/"); path != "" && above == at.Path {
				l.Entries = append(l.Entries, e)
			}
		}
		slices.SortFunc(l.Entries, func(a, b wire.Entry) int { return strings.Compare(a.Name, b.Name) })
		l.Complete, change = v.facts.Proves, v.list[at.Path]
	})
	if err == nil && change != nil {
		err = change(&l)
	}
	return l, err
}
func (f *fakeFiles) Look(_ context.Context, at wire.Location) (found wire.Entry, err error) {
	err = f.one("look", at, func(_ *fakeServer, e wire.Entry) { found = e })
	return found, err
}
func (f *fakeFiles) Detail(_ context.Context, at wire.Location) (found wire.Entry, err error) {
	err = f.one("detail", at, func(_ *fakeServer, e wire.Entry) { found = e })
	return found, err
}
func (f *fakeFiles) Folder(_ context.Context, at wire.Location) (mount string, err error) {
	isFile := false
	if err = f.one("folder", at, func(_ *fakeServer, e wire.Entry) { isFile = e.Kind != wire.Folder }); isFile {
		err = wire.Errorf(wire.CodeNotAFolder, "%q is a file", at.Path)
	}
	return "", err
}
func (f *fakeFiles) SHA256(_ context.Context, at wire.Location, _ wire.Entry) (sum string, err error) {
	err = f.one("sha256", at, func(v *fakeServer, _ wire.Entry) {
		if sum = v.content[at.Path]; sum == "" {
			sum = at.Path
		}
	})
	return sum, err
}
func (f *fakeFiles) IsLink(_ context.Context, at wire.Location, _ string) (is bool, err error) {
	err = f.one("is link", at, func(v *fakeServer, _ wire.Entry) { is = v.links[at.Path] })
	return is, err
}

// of returns the server of a call that has nothing to do with a path.
func (f *fakeFiles) of(call string, at wire.Location) (fakeServer, error) {
	v, err := f.begin(call, at)
	if err != nil {
		return fakeServer{}, err
	}
	defer f.mu.Unlock()
	return *v, nil
}

func (f *fakeFiles) Facts(_ context.Context, at wire.Location) (queue.Facts, error) {
	v, err := f.of("facts", at)
	return v.facts, err
}
func (f *fakeFiles) Disks(_ context.Context, at wire.Location) ([]queue.Disk, error) {
	v, err := f.of("disks", at)
	return v.disks, err
}
func (f *fakeFiles) Names(_ context.Context, at wire.Location) (queue.Names, error) {
	v, err := f.of("names", at)
	return v.names, err
}
func (f *fakeFiles) Space(_ context.Context, at wire.Location) (wire.Space, error) {
	v, err := f.of("space", at)
	return wire.Space{Free: v.free}, err
}
func (f *fakeFiles) User(at wire.Location) (string, error) {
	v, err := f.of("user", at)
	return v.user, err
}
func (f *fakeFiles) KeepsOut(_ context.Context, at wire.Location, names []string) (map[string]string, error) {
	v, err := f.of("keeps out", at)
	out := map[string]string{}
	for _, name := range names {
		if why := v.out[strings.TrimPrefix(at.Path+"/"+name, "/")]; why != "" {
			out[name] = why
		}
	}
	return out, err
}
func (f *fakeFiles) MayBeSide(_ context.Context, at wire.Location, isChanged bool) error {
	_, err := f.of(fmt.Sprint("may be side ", isChanged), at)
	return err
}
func (f *fakeFiles) Lists(at wire.Location) (string, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return at.Connection, f.servers[at.Connection].lists
}
func (f *fakeFiles) IsLocal(at wire.Location) bool { return at.Connection == wire.LocalID }

// fakeQueue has no gates: whatever a run asks for is asked at once. It keeps the parts, and does with them what a test says.
type fakeQueue struct {
	mu     sync.Mutex
	checks queue.Checks
	parts  map[string]queue.Part // those that nobody has taken yet
	told   []string
	again  []string // the runs for which it was asked to try again
	// does returns the results of a part. Without it, everything is done.
	does    func(p queue.Part) []queue.Result
	changed func(wire.Transfer)
	count   int
	// unanswered is what a server can still do for a run that is ending.
	unanswered *wire.Unanswered
}

func (q *fakeQueue) Use(c queue.Checks) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.checks = c
}
func (q *fakeQueue) Reach(ctx context.Context, _ wire.Location, _ func(*wire.ErrorPayload), call func(ctx context.Context) error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return call(ctx)
}
func (q *fakeQueue) AddPart(_ *sql.Tx, p queue.Part) (string, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.parts == nil {
		q.parts = map[string]queue.Part{}
	}
	q.count++
	id := fmt.Sprintf("t_%d", q.count)
	q.parts[id] = p
	return id, nil
}
func (q *fakeQueue) GiveUp(*sql.Tx, string) error    { return nil }
func (q *fakeQueue) WhyAllWaits() *wire.ErrorPayload { return nil }
func (q *fakeQueue) SubscribePause(func(wire.Pause)) {}
func (q *fakeQueue) TryAgain(_ context.Context, run string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.again = append(q.again, run)
	return nil
}

// Unanswered returns another one each time, because the service puts names into it.
func (q *fakeQueue) Unanswered(*sql.Tx, string) (*wire.Unanswered, error) {
	if q.unanswered == nil {
		return nil, nil
	}
	is := *q.unanswered
	is.Servers = slices.Clone(is.Servers)
	return &is, nil
}

func (q *fakeQueue) TakePart(_ *sql.Tx, id string) ([]queue.Result, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	p, isThere := q.parts[id]
	if !isThere {
		return nil, wire.Errorf(wire.CodeNotFound, "no transfer has the id %q", id)
	}
	delete(q.parts, id)
	if q.does != nil {
		return q.does(p), nil
	}
	var results []queue.Result
	for _, thing := range p.Things {
		results = append(results, queue.Result{Key: thing.Key, State: wire.ItemDone})
	}
	return results, nil
}
func (q *fakeQueue) Told(ids ...string) {
	q.mu.Lock()
	q.told = append(q.told, ids...)
	changed := q.changed
	q.mu.Unlock()
	for _, id := range ids {
		if changed != nil {
			changed(wire.Transfer{ID: id, State: wire.TransferFinished})
		}
	}
}
func (q *fakeQueue) Parts(_ context.Context, run string) (all []wire.Transfer, err error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for id, p := range q.parts {
		if p.Run == run {
			all = append(all, wire.Transfer{ID: id, Origin: wire.RunOrigin + run, State: wire.TransferFinished})
		}
	}
	return all, nil
}
func (q *fakeQueue) Cancel(_ context.Context, id string) (wire.Transfer, error) {
	return wire.Transfer{ID: id, State: wire.TransferCancelled}, nil
}
func (q *fakeQueue) Subscribe(changed func(wire.Transfer), _ func(id string)) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.changed = changed
}

// begun is a run of a new job from a to b that has just begun, with fakes for everything around it.
type begun struct {
	*Service
	files *fakeFiles
	queue *fakeQueue
	a, b  *fakeServer
	job   job
	run   run
}

func newBegun(t *testing.T, as asked) *begun {
	t.Helper()
	files, q := newFakeFiles("a", "b"), &fakeQueue{}
	s := newService(Config{DB: openDB(t), Files: files, Queue: q, Logger: slog.New(slog.DiscardHandler), Now: time.Now})
	t.Cleanup(s.stop)
	b := &begun{Service: s, files: files, queue: q, a: files.servers["a"], b: files.servers["b"]}
	b.job = job{name: "Job", a: wire.Location{Connection: "a"}, b: wire.Location{Connection: "b"}, asked: as, createdAt: time.Now()}
	write(t, s.DB, func(tx *sql.Tx) (err error) {
		if err = insertJob(tx, &b.job); err == nil {
			b.run, err = insertRun(tx, b.job, wire.ByPerson, time.Now())
		}
		return err
	})
	return b
}

// The fakes say what a test has put into them.
func TestFakes(t *testing.T) {
	b := newBegun(t, asked{Mode: wire.ModeMirror})
	now := time.Now()
	b.a.put("docs/a.txt", 3, now)
	b.a.put("docs/deep/", 0, now)
	at := func(path string) wire.Location { return wire.Location{Connection: "a", Path: path} }
	l, err := b.Files.List(t.Context(), at("docs"))
	if err != nil || len(l.Entries) != 2 || l.Entries[0].Name != "a.txt" || l.Entries[1].Kind != wire.Folder || !l.Complete {
		t.Errorf("got %+v, %v", l, err)
	}
	b.a.list["docs"] = func(l *wire.Listing) error {
		l.Lost, l.Entries = "two names", l.Entries[:1]
		return nil
	}
	if l, _ = b.Files.List(t.Context(), at("docs")); l.Lost == "" || len(l.Entries) != 1 {
		t.Errorf("got %+v", l)
	}
	b.a.drop("docs")
	if _, err := b.Files.Detail(t.Context(), at("docs/a.txt")); wire.CodeOf(err) != wire.CodePathNotFound {
		t.Errorf("got %v", err)
	}
	if want := []string{"list a:docs", "list a:docs", "detail a:docs/a.txt"}; !slices.Equal(b.files.calls, want) {
		t.Errorf("the calls are %q", b.files.calls)
	}
	id, _ := b.Queue.AddPart(nil, queue.Part{Run: b.run.id, Things: []queue.Thing{{Key: 4}}})
	if parts, _ := b.Queue.Parts(t.Context(), b.run.id); len(parts) != 1 || parts[0].ID != id {
		t.Errorf("the parts are %+v", parts)
	}
	if results, err := b.Queue.TakePart(nil, id); err != nil || len(results) != 1 || results[0].Key != 4 {
		t.Errorf("the results are %+v, %v", results, err)
	}
	b.reads(b.run.n, "docs", 5)
	if b.at[b.run.n].names != 5 {
		t.Errorf("got %+v", b.at)
	}
	if b.reads(b.run.n, "", 0); len(b.at) != 0 {
		t.Errorf("got %+v", b.at)
	}
}
