package walk

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// bench is a service with the real gates of the queue, in front of servers in memory. The time of synctest only passes when nobody has
// anything to do.
type bench struct {
	*Service
	t     *testing.T
	queue *queue.Service
	*servers
}

// servers have folders by connection and path, such as "c_1:photos". Everything else does not exist.
type servers struct {
	queue.Files // of which the gates need Folder

	mu         sync.Mutex
	folders    map[string]wire.Listing
	single     map[string]wire.Entry
	most       map[string]int    // lists over a connection at the same time
	down       map[string]error  // by connection
	fails      map[string]error  // by folder
	silent     map[string]bool   // the same, for what never answers
	silentRoot bool              // the same for the question of a gate
	via        map[string]string // which connection has the files of another one, or of a folder in its root, such as "c_1:docs"
	stores     map[string]bool
	leads      map[string]string // to which files a connection leads
	tells      map[string]bool   // by connection: its server says whether two folders are one, and that is so behind links
	links      map[string]bool
	room       map[string]int // how many lists a server takes at the same time, if there is a limit
	takes      time.Duration
	slow       map[string]time.Duration // the same for the list of one folder

	now, highest map[string]int // lists by connection
	asked        map[string]int // by folder
	rooms        atomic.Int64   // calls of Room
}

func newBench(t *testing.T) *bench {
	b := &bench{t: t, servers: &servers{
		folders: map[string]wire.Listing{}, single: map[string]wire.Entry{}, most: map[string]int{}, down: map[string]error{}, fails: map[string]error{},
		silent: map[string]bool{}, via: map[string]string{}, stores: map[string]bool{}, leads: map[string]string{}, tells: map[string]bool{}, links: map[string]bool{}, room: map[string]int{}, takes: 10 * time.Millisecond, slow: map[string]time.Duration{},
		now: map[string]int{}, highest: map[string]int{}, asked: map[string]int{},
	}}
	db, err := state.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if b.queue, err = queue.Open(db, b.servers, joined{servers: b.servers}, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	b.Service = New(b.servers, b.queue)
	t.Cleanup(func() {
		b.Close()
		if err := errors.Join(b.queue.Close(context.Background()), db.Close()); err != nil {
			t.Error(err)
		}
	})
	return b
}

func at(place string) wire.Location {
	connection, path, _ := strings.Cut(place, ":")
	return wire.Location{Connection: connection, Path: path}
}

// put makes a file with as many bytes as its last argument, and the folders above it. With a slash at the end, it is a folder.
func (s *servers) put(place string, size int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	where := at(strings.TrimSuffix(place, "/"))
	mtime := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	e := wire.Entry{Path: where.Path, Kind: wire.File, Size: &size, MTime: &mtime}
	if strings.HasSuffix(place, "/") {
		e.Kind, e.Size = wire.Folder, nil
		s.makes(where.Connection+":"+where.Path, wire.Listing{Complete: true})
	}
	for {
		above, name := "", where.Path
		if i := strings.LastIndex(where.Path, "/"); i >= 0 {
			above, name = where.Path[:i], where.Path[i+1:]
		}
		e.Name = name
		key := where.Connection + ":" + above
		isNew := s.makes(key, wire.Listing{Complete: true})
		l := s.folders[key]
		l.Entries = append(l.Entries, e)
		s.folders[key] = l
		if !isNew || above == "" {
			return
		}
		where.Path = above
		e = wire.Entry{Path: above, Kind: wire.Folder, MTime: &mtime}
	}
}

func (s *servers) makes(key string, l wire.Listing) (isNew bool) {
	if _, found := s.folders[key]; !found {
		s.folders[key], isNew = l, true
	}
	return isNew
}

func (s *servers) set(change func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change()
}

// behind returns the connection that has the files.
func (s *servers) behind(where wire.Location) string {
	first, _, _ := strings.Cut(where.Path, "/")
	return cmp.Or(s.via[where.Connection+":"+first], s.via[where.Connection], where.Connection)
}

// joined tells the queue behind which connections the servers are.
type joined struct {
	queue.OnePlace
	servers *servers
}

func (j joined) Depends(where wire.Location) []string {
	return slices.Compact([]string{where.Connection, j.servers.behind(where)})
}

func (s *servers) List(ctx context.Context, where wire.Location) (wire.Listing, error) {
	key, over := where.Connection+":"+where.Path, s.behind(where)
	s.set(func() {
		s.asked[key]++
		s.now[over]++
		s.highest[over] = max(s.highest[over], s.now[over])
	})
	defer s.set(func() { s.now[over]-- })
	if err := s.refuses(over, 0); err != nil {
		return wire.Listing{}, err
	}
	time.Sleep(cmp.Or(s.slow[key], s.takes))
	s.mu.Lock()
	err, isSilent := cmp.Or(s.down[where.Connection], s.down[over], s.fails[key]), s.silent[key] || s.silent[where.Connection]
	l, found := s.folders[key]
	s.mu.Unlock()
	switch {
	case isSilent: // as rclone does it for a list
		time.Sleep(150 * time.Second)
		return wire.Listing{}, wire.Errorf(wire.CodeRemoteTimeout, "no answer")
	case err != nil:
		return wire.Listing{}, err
	case found:
		return l, nil
	case s.stores[where.Connection]:
		return wire.Listing{Complete: true}, nil
	case s.single[key].Name != "":
		return wire.Listing{}, wire.Errorf(wire.CodeNotAFolder, "%q is a file", where.Path)
	}
	return wire.Listing{}, wire.Errorf(wire.CodePathNotFound, "%q does not exist", where.Path)
}

// refuses returns an error if a server has no connection for one more call.
func (s *servers) refuses(connection string, more int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if most, isLimited := s.room[connection]; isLimited && s.now[connection]+more > most {
		return busy
	}
	return nil
}

var busy = wire.Errorf(wire.CodeRemoteUnreachable, "%w", wire.AboutServer{Err: errors.New("too many connections")})

func (s *servers) Look(_ context.Context, where wire.Location) (wire.Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := where.Connection + ":" + where.Path
	s.asked["look "+key]++
	if err := s.fails["look "+key]; err != nil {
		return wire.Entry{}, err
	}
	if _, found := s.folders[key]; found {
		return wire.Entry{Path: where.Path, Kind: wire.Folder}, nil
	}
	if e := s.single[key]; e.Name != "" {
		return e, nil
	}
	return wire.Entry{}, wire.Errorf(wire.CodePathNotFound, "%q does not exist", where.Path)
}

// Folder is how a gate finds out whether its server is back.
func (s *servers) Folder(_ context.Context, where wire.Location) (string, error) {
	if err := s.refuses(s.behind(where), 1); err != nil {
		return "", err
	}
	time.Sleep(s.takes)
	s.mu.Lock()
	err, isSilent := cmp.Or(s.down[where.Connection], s.fails[where.Connection+":"+where.Path]), s.silentRoot
	s.mu.Unlock()
	if isSilent {
		time.Sleep(30 * time.Second)
		err = wire.Errorf(wire.CodeRemoteTimeout, "no answer")
	}
	return "", err
}

func (s *servers) Room(where wire.Location) volume.Room {
	s.rooms.Add(1)
	way := strings.Join(joined{servers: s}.Depends(where), "\n")
	for place := range s.via {
		if where.Path == "" && strings.HasPrefix(place, where.Connection+":") {
			way = "" // as for the root of a combine
		}
	}
	return volume.Room{Connection: s.behind(where), Way: way, Streams: 8, Lists: cmp.Or(s.most[s.behind(where)], 4)}
}

func (s *servers) IsStore(where wire.Location) bool { return s.stores[s.behind(where)] }

func (s *servers) IsSame(_ context.Context, above, below wire.Location) (isSame, isKnown bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := below.Connection + ":" + below.Path
	s.asked["same "+key]++
	for at := below; at.Path != above.Path; {
		isSame = isSame || s.links[at.Connection+":"+at.Path]
		at.Path = at.Path[:max(strings.LastIndexByte(at.Path, '/'), 0)]
	}
	isKnown = s.tells[below.Connection]
	return isSame && isKnown, isKnown, s.fails["same "+key]
}

func (s *servers) Follow(connection string) (func() (bool, error), error) {
	leads := func() string {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.leads[connection]
	}
	before := leads()
	return func() (bool, error) { return leads() == before, nil }, nil
}

func (s *servers) askedFor(place string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.asked[place]
}

func count(places ...string) wire.NewWalk { return wire.NewWalk{At: locations(places), Count: true} }

func find(f wire.Find, places ...string) wire.NewWalk {
	return wire.NewWalk{At: locations(places), Find: &f}
}

func locations(places []string) (all []wire.Location) {
	for _, place := range places {
		all = append(all, at(place))
	}
	return all
}

func (b *bench) Start(n wire.NewWalk) (wire.Walk, error) { return b.Service.Start(n, nil) }

func (b *bench) start(n wire.NewWalk) wire.Walk {
	b.t.Helper()
	w, err := b.Start(n)
	if err != nil {
		b.t.Fatal(err)
	}
	return w
}

func (b *bench) get(id, cursor string) wire.Walk {
	b.t.Helper()
	w, err := b.Get(id, cursor)
	if err != nil {
		b.t.Fatal(err)
	}
	return w
}

// hasOutage lets a server go away and come back, while a client asks for a walk that waits for this client.
func (b *bench) hasOutage(connection string, w wire.Walk) {
	b.t.Helper()
	b.set(func() { b.down[connection] = wire.Errorf(wire.CodeRemoteUnreachable, "away") })
	b.queue.Heard(at(connection), b.down[connection])
	for i := range 60 {
		time.Sleep(time.Second)
		if i == 30 {
			b.set(func() { delete(b.down, connection) })
		}
		if now := b.get(w.ID, ""); now.State != w.State || now.Files != w.Files || now.Requests != w.Requests {
			b.t.Fatalf("an outage makes %+v of %+v", now, w)
		}
	}
}

// finish does what a client does until the end of a walk, and returns the paths of all hits.
func (b *bench) finish(w wire.Walk) (last wire.Walk, hits []string) {
	b.t.Helper()
	cursor := ""
	for {
		w = b.get(w.ID, cursor)
		for _, hit := range w.Hits {
			hits = append(hits, hit.Connection+":"+hit.Path)
		}
		if w.Next != nil {
			cursor = *w.Next
		}
		switch {
		case (w.State == wire.WalkDone || w.State == wire.WalkStopped) && w.Next == nil, w.State == wire.WalkAsks:
			b.Service.mu.Lock()
			defer b.Service.mu.Unlock()
			if is, err := b.Service.get(w.ID); w.State == wire.WalkDone && (err != nil || is.running != 0 || is.unsent != 0) {
				b.t.Errorf("at its end, the walk has %d calls, %d not sent, %v", is.running, is.unsent, err)
			}
			return w, hits
		case len(w.Hits) < pageSize:
			time.Sleep(500 * time.Millisecond)
		}
	}
}

func (b *bench) wantNumbers(w wire.Walk, state wire.WalkState, folders, files, bytes, unread int64) {
	b.t.Helper()
	if w.State != state || w.Folders != folders || w.Files != files || w.Bytes != bytes || w.Unread != unread {
		b.t.Errorf("%s with %d folders, %d files, %d bytes and %d unread, want %s with %d, %d, %d and %d; the problems are %+v",
			w.State, w.Folders, w.Files, w.Bytes, w.Unread, state, folders, files, bytes, unread, w.Problems)
	}
}

// How many calls end in which order is up to chance, so the hits are compared without one.
func (b *bench) wantHits(got []string, want ...string) {
	b.t.Helper()
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		b.t.Errorf("found %q, want %q", got, want)
	}
}

func TestCount(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		for place, size := range map[string]int64{"c_1:a": 1, "c_1:.hidden/b": 10, "c_1:docs/c": 100, "c_1:docs/deep/d": 1000, "c_1:docs/empty/": 0, "c_2:e": 10000} {
			b.put(place, size)
		}
		w, _ := b.finish(b.start(count("c_1:", "c_2:")))
		b.wantNumbers(w, wire.WalkDone, 4, 5, 11111, 0)
		if !w.IsProven || w.Next != nil || w.Reason != nil {
			t.Errorf("got %+v", w)
		}
		// Nobody can do anything with what is not encrypted in an encrypted folder.
		b.servers.makes("c_vault:", wire.Listing{Complete: true, Entries: []wire.Entry{{Name: "a.txt", Path: "a.txt", Kind: wire.File, Size: new(int64(7))}, {Name: "a.txt", Path: "a.txt", Kind: wire.Foreign, Size: new(int64(500))}}})
		w, _ = b.finish(b.start(count("c_vault:")))
		b.wantNumbers(w, wire.WalkDone, 0, 1, 7, 0)
		if _, hits := b.finish(b.start(find(wire.Find{Name: "a"}, "c_vault:"))); len(hits) != 1 {
			t.Errorf("found %+v", hits)
		}
		// What is named twice, or is in a folder that is named too, counts once.
		for _, places := range [][]string{{"c_1:docs/deep", "c_1:docs", "c_1:docs", "c_1:docs/deep/d"}, {"c_1:docs", "c_1:docs/deep/d", "c_1:docs/deep", "c_1:docs"}} {
			w, _ = b.finish(b.start(count(places...)))
			b.wantNumbers(w, wire.WalkDone, 2, 2, 1100, 0)
		}
		if folder := b.start(count("c_1:docs")); folder.State != wire.WalkWorking || folder.Files != 0 || folder.Next != nil {
			t.Errorf("before the first answer: %+v", folder)
		}
	})
}

// What the walk does not see on its way through a folder is read by itself if somebody has named it, and nothing counts twice.
func TestNamedInAFolder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.put("c_1:docs/a", 1)
		b.put("c_1:docs/sub/b", 10)
		b.put("c_1:docs/.filebridge-trash/old/c", 100)
		b.put("c_1:docs/private/open/d", 1000)
		b.put("c_1:behind/e", 10_000)
		b.set(func() {
			b.fails["c_1:docs/private"] = wire.Errorf(wire.CodeRemoteDenied, "permission denied")
			b.folders["c_1:docs/link"] = b.folders["c_1:behind"]
			b.folders["c_1:docs/SUB"] = b.folders["c_1:docs/sub"] // the same one, as on Windows
			docs, empty := b.folders["c_1:docs"], wire.Entry{Kind: wire.File, Size: new(int64)}
			for _, path := range []string{"docs/LINK", "docs/Link"} {
				empty.Path, empty.Name = path, path[5:]
				docs.Entries = append(docs.Entries, empty, wire.Entry{Name: "link", Path: "docs/link", Kind: wire.Link})
			}
			docs.Entries = append(docs.Entries[:len(docs.Entries)-1], docs.Entries[0]) // a is there twice
			b.folders["c_1:docs"] = docs
		})
		denied, gone := "docs/private", "docs/gone"
		for _, test := range []struct {
			names          []string // in docs, which is named too
			folders, bytes int64
			unread         []string
		}{
			{nil, 1, 12, []string{denied}},
			{[]string{"a", "sub", "sub/b"}, 1, 12, []string{denied}},
			{[]string{"SUB", "A"}, 1, 12, []string{denied}},
			{[]string{"link", "link"}, 1, 10_012, []string{denied}},
			{[]string{".filebridge-trash/old", ".filebridge-trash", ".filebridge-trash/old/c"}, 2, 112, []string{denied}},
			{[]string{"private", "private/open"}, 1, 1012, []string{denied}},
			{[]string{"gone", "sub"}, 1, 12, []string{denied, gone}},
		} {
			for range 2 {
				var places []string
				for _, name := range test.names {
					places = append(places, "c_1:docs/"+name)
				}
				w, _ := b.finish(b.start(count(append(places, "c_1:docs")...)))
				var unread []string
				for _, p := range w.Problems {
					unread = append(unread, p.Path)
				}
				if w.State != wire.WalkDone || w.Folders != test.folders || w.Bytes != test.bytes || w.Unread != int64(len(test.unread)) || !slices.Equal(unread, test.unread) {
					t.Errorf("%q: %s with %d folders and %d bytes, and %q were not read", test.names, w.State, w.Folders, w.Bytes, unread)
				}
				slices.Reverse(test.names)
			}
		}
		// The end comes before its turn.
		b.down["c_1"] = wire.Errorf(wire.CodeRemoteUnreachable, "away")
		if w, _ := b.finish(b.start(count("c_1:docs", "c_1:docs/link"))); w.State != wire.WalkStopped || w.Unread != 2 || w.Problems[1].Path != "docs/link" {
			t.Errorf("while the server is away: %+v", w)
		}
	})
}

// Everything of filebridge itself stays out, and so does what the server only shows once more behind a link. This one does not say that it is a link, so it
// is named.
func TestLeftOut(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.put("c_1:docs/a", 1)
		b.put("c_1:docs/.filebridge-trash/20260101/old", 10)
		b.put("c_1:docs/.filebridge-trash-abc/old", 10)
		b.put("c_1:docs/filebridge-trash/old", 10)
		b.put("c_1:docs/.fb-"+strings.Repeat("a", 26)+".partial", 10)
		b.put("c_1:docs/engine/key", 10)
		b.put("c_1:docs/back/", 0)
		b.set(func() {
			b.fails["c_1:docs/engine"] = LeftOut{wire.Errorf(wire.CodeBadRequest, "this belongs to the engine")}
			// Behind the link is docs, with the link in it, and so on without an end.
			inside := b.folders["c_1:docs"]
			for path := "docs/back"; len(path) < 200; path += "/back" {
				b.folders["c_1:"+path] = inside
			}
		})
		w, hits := b.finish(b.start(find(wire.Find{Hidden: true}, "c_1:")))
		b.wantNumbers(w, wire.WalkDone, 1, 1, 1, 1)
		b.wantHits(hits, "c_1:docs", "c_1:docs/a", "c_1:docs/engine", "c_1:docs/back")
		if w.Problems[0].Path != "docs/back" {
			t.Errorf("got %+v", w.Problems)
		}
		if n := b.askedFor("c_1:docs/back/back"); n != 0 {
			t.Errorf("the walk went through the link %d times", n)
		}
		// Who begins there hears of it.
		w, _ = b.finish(b.start(count("c_1:docs/engine")))
		if w.Unread != 1 || len(w.Problems) != 1 || w.Problems[0].Error.Message != "this belongs to the engine" || w.Problems[0].Path != "docs/engine" {
			t.Errorf("got %+v", w)
		}
	})
}

// A web page with a list shows no times of folders. With two links to the folder in which they are, there would be twice as many on each level.
func TestLinksWithoutTimes(t *testing.T) {
	t.Parallel()
	for _, hasFile := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			b.takes = time.Millisecond
			mtime := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
			docs := []wire.Entry{{Name: "one", Kind: wire.Folder}, {Name: "two", Kind: wire.Folder}, {Name: "deep", Kind: wire.Folder}}
			if hasFile {
				docs = append(docs, wire.Entry{Name: "a", Kind: wire.File, Size: new(int64(1)), MTime: &mtime})
			}
			b.Service = New(pages{b.servers, docs}, b.queue)
			w := b.start(count("c_1:"))
			time.Sleep(time.Minute)
			most := map[bool]int64{true: 1, false: 1 << 10}[hasFile]
			if w = b.get(w.ID, ""); w.State != wire.WalkDone || w.Folders < 1 || w.Folders > most || hasFile && (w.Files != 1 || w.Unread != 2) || w.Unread == 0 {
				t.Errorf("with a file %v: %+v", hasFile, w)
			}
			// A disk behind the server follows the links, and the server does not know of them.
			b.tells["c_1"] = true
			w = b.start(count("c_1:"))
			time.Sleep(time.Minute)
			if w = b.get(w.ID, ""); w.State != wire.WalkDone || w.Folders > 1<<(8+mostAlike+2) || w.Unread == 0 {
				t.Errorf("with a file %v, at a server that says that there is no link: %+v", hasFile, w)
			}
		})
	}
}

// Folders of one name in each other are nothing special, and neither is a copy of a folder in itself. Nobody may read a size without them that
// looks like all of it. A link that leads back is left out, and nothing is missing then. Where nobody knows what is a link, there is a word about it.
func TestFoldersThatLookAlike(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		files                 []string
		tells                 bool
		link                  string // to a folder above it, with one list of what is there
		folders, sizes, named int64  // named: how many are not read
	}{
		"an unpacked archive":                   {files: []string{"backup/backup/backup/backup/letter"}, tells: true, folders: 4, sizes: 1},
		"the same, and nobody knows":            {files: []string{"backup/backup/backup/backup/backup/letter"}, folders: 2, named: 1},
		"a copy in itself":                      {files: []string{"docs/a", "docs/old/a", "docs/old/old/a", "docs/old/old/more/only here"}, tells: true, folders: 4, sizes: 4},
		"the same copy, and nobody knows":       {files: []string{"docs/a", "docs/old/a", "docs/old/old/a", "docs/old/old/more/only here"}, folders: 1, sizes: 1, named: 1},
		"a link that leads back":                {files: []string{"docs/a", "docs/self/a", "docs/self/self/"}, tells: true, link: "docs/self", folders: 1, sizes: 1},
		"a link between the two":                {files: []string{"docs/a", "docs/in/b", "docs/in/self/a", "docs/in/self/in/b"}, tells: true, link: "docs/in/self", folders: 2, sizes: 2},
		"a copy whose way goes through no link": {files: []string{"docs/a", "docs/in/b", "docs/in/self/a", "docs/in/self/in/b"}, tells: true, folders: 4, sizes: 4},
		"a link that has nothing to do with it": {files: []string{"a", "docs/a", "docs/old/a", "docs/old/old/x"}, tells: true, link: "docs", folders: 3, sizes: 4},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				b.tells["c_1"] = test.tells
				b.links["c_1:"+test.link] = true
				for _, file := range test.files {
					b.put("c_1:"+file, 1)
				}
				w, _ := b.finish(b.start(count("c_1:")))
				b.wantNumbers(w, wire.WalkDone, test.folders, test.sizes, test.sizes, test.named)
				if test.named > 0 && !strings.Contains(w.Problems[0].Error.Message, "takes it for a link") {
					t.Errorf("got %+v", w.Problems)
				}
			})
		})
	}
}

// Whether two folders are one is a question like all others: it can get no answer.
func TestNoAnswerAboutAFolder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.tells["c_1"] = true
		b.put("c_1:docs/a", 1)
		b.put("c_1:docs/old/a", 1)
		b.put("c_1:docs/old/old/b", 1)
		b.fails["same c_1:docs/old"] = wire.Errorf(wire.CodeRemoteUnreachable, "lost")
		w, _ := b.finish(b.start(count("c_1:")))
		b.wantNumbers(w, wire.WalkDone, 1, 1, 1, 1)
		if asked := b.askedFor("same c_1:docs/old"); asked < mostTries || w.Problems[0].Error.Code != wire.CodeRemoteUnreachable {
			t.Errorf("asked %d times: %+v", asked, w.Problems)
		}
	})
}

// Somebody keeps a copy of a folder in it, with the times of the files. A store shows no times of folders, and has no links.
func TestCopyInItself(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.stores["c_1"] = true
		b.put("c_1:d/report", 6)
		b.put("c_1:d/old/report", 6)
		b.put("c_1:d/old/old/only here", 5)
		for _, l := range b.folders {
			for i := range l.Entries {
				if l.Entries[i].Kind == wire.Folder {
					l.Entries[i].MTime = nil
				}
			}
		}
		w, _ := b.finish(b.start(count("c_1:")))
		b.wantNumbers(w, wire.WalkDone, 3, 3, 17, 0)
	})
}

// pages has the same list for each folder, as behind links that lead back, and an empty one for "deep".
type pages struct {
	*servers
	list []wire.Entry
}

func (p pages) List(_ context.Context, where wire.Location) (wire.Listing, error) {
	time.Sleep(p.takes)
	l := wire.Listing{Complete: true, FollowsLinks: true}
	if !strings.HasSuffix(where.Path, "deep") {
		for _, e := range p.list {
			e.Path = strings.TrimPrefix(where.Path+"/"+e.Name, "/")
			l.Entries = append(l.Entries, e)
		}
	}
	return l, nil
}

func TestStartOfAWalk(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.set(func() {
			b.single["c_1:film"] = wire.Entry{Name: "film", Path: "film", Kind: wire.File, Size: new(int64(7))}
			b.single["c_1:link"] = wire.Entry{Name: "link", Path: "link", Kind: wire.Link}
			b.single["c_1:pipe"] = wire.Entry{Name: "pipe", Path: "pipe", Kind: wire.Special}
			b.single["c_store:film"] = b.single["c_1:film"] // which has an empty list too if the key may not ask about single files
			b.stores["c_store"] = true
			b.fails["look c_store:closed"] = wire.Errorf(wire.CodeRemoteDenied, "nobody may look")
		})
		b.put("c_store:empty/", 0)
		for place, want := range map[string]struct {
			files int64
			code  wire.Code
		}{"c_1:film": {1, ""}, "c_1:link": {0, wire.CodeNotAFolder}, "c_1:pipe": {0, wire.CodeNotAFolder}, "c_1:gone": {0, wire.CodePathNotFound}, "c_store:gone": {0, wire.CodePathNotFound}, "c_store:empty": {0, ""}, "c_store:": {0, ""}, "c_store:film": {1, ""}, "c_store:closed": {0, wire.CodeRemoteDenied}} {
			w, _ := b.finish(b.start(count(place)))
			if w.State != wire.WalkDone || w.Files != want.files || w.Bytes != 7*want.files || (w.Unread == 1) != (want.code != "") || w.Unread == 1 && w.Problems[0].Error.Code != want.code ||
				w.Unread == 1 && strings.Contains(w.Problems[0].Error.Message, "link") != (place == "c_1:link") {
				t.Errorf("%s: got %+v", place, w)
			}
		}
		// Services take money for each question.
		if n := b.askedFor("look c_store:film"); n != 1 {
			t.Errorf("the file in the store was looked at %d times", n)
		}
		// The connection is lost between the two answers of the store.
		b.fails["look c_store:gone"] = wire.Errorf(wire.CodeRemoteUnreachable, "lost")
		w := b.start(count("c_store:gone"))
		time.AfterFunc(50*time.Millisecond, func() { b.set(func() { delete(b.fails, "look c_store:gone") }) })
		if w, _ = b.finish(w); w.Unread != 1 || w.Problems[0].Error.Code != wire.CodePathNotFound {
			t.Errorf("with a lost connection: %+v", w)
		}
		for _, file := range []string{"c_1:film", "c_store:film"} {
			if w, _ := b.finish(b.start(find(wire.Find{}, file))); w.Unread != 1 || w.Problems[0].Error.Code != wire.CodeNotAFolder {
				t.Errorf("a search in the file %s: %+v", file, w)
			}
		}
		for name, n := range map[string]wire.NewWalk{
			"no place": {Count: true}, "neither": {At: locations([]string{"c_1:"})}, "both": {At: locations([]string{"c_1:"}), Count: true, Find: &wire.Find{}},
			"links": find(wire.Find{Kind: wire.Link}, "c_1:"), "large folders": find(wire.Find{Kind: wire.Folder, Larger: new(int64)}, "c_1:"),
		} {
			if _, err := b.Start(n); wire.CodeOf(err) != wire.CodeBadRequest {
				t.Errorf("%s: %v", name, err)
			}
		}
	})
}

// What was not read, or not wholly, is counted and named, and only a server that never proves a list is not a fault of each folder.
func TestUnread(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		denied := wire.Errorf(wire.CodeRemoteDenied, "permission denied")
		for i := range 150 {
			b.put(fmt.Sprintf("c_1:d%03d/a", i), 1)
			b.fails[fmt.Sprintf("c_1:d%03d", i)] = denied
		}
		b.put("c_1:lost/a", 1)
		b.put("c_1:dead/a", 1)
		b.set(func() {
			l := b.folders["c_1:lost"]
			l.Complete, l.Lost = false, "2 entries were left out"
			b.folders["c_1:lost"] = l
			l = b.folders["c_1:dead"]
			l.Complete, l.Dead, l.Warnings = false, []string{"link"}, []string{"1 entries are links"}
			b.folders["c_1:dead"] = l
		})
		w, _ := b.finish(b.start(count("c_1:")))
		b.wantNumbers(w, wire.WalkDone, 2, 2, 2, 152)
		if len(w.Problems) != 100 || !w.IsProven {
			t.Errorf("%d problems, proven %v", len(w.Problems), w.IsProven)
		}
		for _, p := range w.Problems {
			switch want := map[string]string{"lost": "2 entries were left out", "dead": "1 entries are links"}[p.Path]; {
			case p.Connection != "c_1", want != "" && p.Error.Message != want, want == "" && p.Error.Code != wire.CodeRemoteDenied:
				t.Errorf("got %+v", p)
			}
		}
		b.put("c_ftp:docs/a", 1)
		b.set(func() {
			for key, l := range b.folders {
				if strings.HasPrefix(key, "c_ftp:") {
					l.Complete, l.Warnings = false, []string{"a list from an FTP server can be missing entries"}
					b.folders[key] = l
				}
			}
		})
		w, _ = b.finish(b.start(count("c_ftp:")))
		b.wantNumbers(w, wire.WalkDone, 1, 1, 1, 0)
		if w.IsProven {
			t.Error("a list of an FTP server is proven")
		}
	})
}

// A folder without an answer keeps one of the calls, and the rest is read meanwhile.
func TestSilentFolder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		for i := range 1000 {
			b.put(fmt.Sprintf("c_1:d%d/a", i), 1)
		}
		b.silent["c_1:d3"] = true
		w := b.start(count("c_1:"))
		time.Sleep(20 * time.Second)
		if w = b.get(w.ID, ""); w.State != wire.WalkWorking || w.Files != 999 || w.Unread != 0 {
			t.Errorf("after 20 seconds: %+v", w)
		}
		began := time.Now()
		w, _ = b.finish(w)
		b.wantNumbers(w, wire.WalkDone, 999, 999, 999, 1)
		if took := time.Since(began); took > 3*time.Minute || w.Problems[0].Path != "d3" || w.Problems[0].Error.Code != wire.CodeRemoteTimeout {
			t.Errorf("after %v: %+v", took, w.Problems)
		}
		if n := b.askedFor("c_1:d3"); n != 1 {
			t.Errorf("the silent folder was asked for %d times", n)
		}
	})
}

// The gate gives a list 30 seconds, and a very large folder can need more. The walk takes it all the same, and asks for it only once.
func TestSlowList(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		for i := range 40 {
			b.put(fmt.Sprintf("c_1:big/d%d/a", i), 1)
		}
		for _, folder := range []string{"c_1:", "c_1:big", "c_1:big/d7"} { // nothing else tells the gate meanwhile that the server works
			b.slow[folder] = 100 * time.Second
		}
		w := b.start(find(wire.Find{Kind: wire.File}, "c_1:"))
		for range 95 {
			time.Sleep(time.Second)
			if w = b.get(w.ID, ""); w.State != wire.WalkWorking {
				t.Fatalf("during the first list: %s because of %+v", w.State, w.Reason)
			}
		}
		w, hits := b.finish(w)
		b.wantNumbers(w, wire.WalkDone, 41, 40, 40, 0)
		if len(hits) != 40 || b.askedFor("c_1:") != 1 || b.askedFor("c_1:big") != 1 || b.askedFor("c_1:big/d7") != 1 {
			t.Errorf("%d hits, and asked %v", len(hits), b.asked)
		}
	})
}

// The connection is lost at one folder each time, and the server works.
func TestFolderThatLosesTheConnection(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		for i := range 10 {
			b.put(fmt.Sprintf("c_1:d%d/a", i), 1)
		}
		b.fails["c_1:d3"] = wire.Errorf(wire.CodeRemoteUnreachable, "the connection was lost")
		began := time.Now()
		w, _ := b.finish(b.start(count("c_1:")))
		b.wantNumbers(w, wire.WalkDone, 9, 9, 9, 1)
		if took := time.Since(began); took > time.Minute {
			t.Errorf("it took %v", took)
		}
	})
}

// A server takes fewer connections than a walk has lists. Nothing is wrong with the folders then.
func TestFewConnections(t *testing.T) {
	t.Parallel()
	for most := range 3 {
		for _, takes := range []time.Duration{20 * time.Millisecond, 500 * time.Millisecond} {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				b.takes, b.room["c_1"] = takes, most+1
				for i := range 100 {
					b.put(fmt.Sprintf("c_1:d%03d/a", i), 1)
				}
				began := time.Now()
				one, other := b.start(count("c_1:")), b.start(count("c_1:"))
				for _, w := range []wire.Walk{one, other} {
					w, _ = b.finish(w)
					b.wantNumbers(w, wire.WalkDone, 100, 100, 100, 0)
				}
				if took, best := time.Since(began), takes*200/time.Duration(most+1); took > 3*best/2+10*time.Second {
					t.Errorf("with %d connections and %v for a list, it took %v and not %v", most+1, takes, took, best)
				}
			})
		}
	}
}

// Something else has all connections of a server for a while, such as a copy, whose answers keep the gate open.
func TestNoConnectionLeft(t *testing.T) {
	t.Parallel()
	for _, away := range []time.Duration{20 * time.Second, 5 * time.Minute, time.Hour} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			for i := range 400 {
				b.put(fmt.Sprintf("c_1:d%03d/a", i), 1)
			}
			w := b.start(count("c_1:"))
			time.Sleep(300 * time.Millisecond)
			b.set(func() { b.room["c_1"] = 0 })
			began := time.Now()
			for time.Since(began) < min(away, 9*time.Minute) {
				time.Sleep(100 * time.Millisecond)
				b.queue.Heard(at("c_1:"), nil)
				w = b.get(w.ID, "")
				if time.Since(began) > time.Second && (w.State != wire.WalkWaiting || w.Reason.Message != "too many connections" || w.Unread != 0) {
					t.Fatalf("without a connection: %+v", w)
				}
			}
			if away > 10*time.Minute {
				if w, _ = b.finish(w); w.State != wire.WalkStopped || w.Files+w.Unread != 400 || time.Since(began) > 11*time.Minute {
					t.Errorf("after %v: %+v", time.Since(began), w)
				}
				return
			}
			b.set(func() { delete(b.room, "c_1") })
			w, _ = b.finish(w)
			b.wantNumbers(w, wire.WalkDone, 400, 400, 400, 0)
			if took := time.Since(began) - away; took > 10*time.Second {
				t.Errorf("it went on after %v", took)
			}
		})
	}
}

// A server says for one folder that it has no time, as for one that shows another server which is away.
func TestFolderWithoutTime(t *testing.T) {
	t.Parallel()
	for _, hasCopy := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			for i := range 400 {
				b.put(fmt.Sprintf("c_1:d%03d/a/b", i), 1)
			}
			b.fails["c_1:d003"] = busy
			w := b.start(count("c_1:"))
			began := time.Now()
			for hasCopy && time.Since(began) < time.Minute {
				time.Sleep(100 * time.Millisecond)
				b.queue.Heard(at("c_1:"), nil)
				w = b.get(w.ID, "")
			}
			w, _ = b.finish(w)
			b.wantNumbers(w, wire.WalkDone, 798, 399, 399, 1)
			if took := time.Since(began); took > 70*time.Second {
				t.Errorf("it took %v", took)
			}
		})
	}
}

// A connection is built on such a folder. Then its root is not that of the server, and says nothing about whether the server works.
func TestLensOnAFolderWithoutTime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.via["c_lens"] = "c_1"
		b.put("c_lens:a", 1)
		b.put("c_1:good/a", 1)
		b.fails["c_lens:"] = busy
		began := time.Now()
		w, _ := b.finish(b.start(count("c_lens:", "c_1:good")))
		if took := time.Since(began); w.State != wire.WalkDone || w.Files != 1 || w.Unread != 1 || took > time.Minute {
			t.Errorf("after %v: %+v", took, w)
		}
	})
}

// There can be many of them, and something can keep the other lists meanwhile. The healthy folders do not wait for any of that.
func TestManyRefusedFolders(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		folders, refused int
		silent           bool
		most, mostAtEnd  time.Duration
	}{
		{400, 50, false, 20 * time.Second, time.Minute},
		{400, 300, false, time.Minute, 150 * time.Second},
		{4000, 1, true, 3 * time.Minute, 5 * time.Minute},
	} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			b.takes = 100 * time.Millisecond
			for i := range test.folders {
				b.put(fmt.Sprintf("c_1:d%04d/a", i), 1)
				if i > 0 && i <= test.refused {
					b.fails[fmt.Sprintf("c_1:d%04d", i)] = busy
				}
			}
			unread := int64(test.refused)
			if test.silent {
				b.silent["c_1:d0000"] = true
				unread++
			}
			healthy, began := int64(test.folders)-unread, time.Now()
			w := b.start(count("c_1:"))
			for w.Files < healthy && time.Since(began) < test.most {
				time.Sleep(100 * time.Millisecond)
				if w = b.get(w.ID, ""); w.State != wire.WalkWorking {
					t.Fatalf("%+v: after %v, %s because of %+v", test, time.Since(began), w.State, w.Reason)
				}
			}
			if w.Files != healthy {
				t.Errorf("%+v: %d files after %v, want %d", test, w.Files, time.Since(began), healthy)
			}
			w, _ = b.finish(w)
			b.wantNumbers(w, wire.WalkDone, healthy, healthy, healthy, unread)
			if took := time.Since(began); took > test.mostAtEnd {
				t.Errorf("%+v: it took %v", test, took)
			}
		})
	}
}

// A small walk begins after a large one, at a server that takes a single list, or at one that refuses a folder of it.
func TestSmallWalkBesideALargeOne(t *testing.T) {
	t.Parallel()
	for _, isSmall := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			b.takes = 100 * time.Millisecond
			for i := range 3000 {
				b.put(fmt.Sprintf("c_1:large/d%d/a", i), 1)
			}
			for i := range 20 {
				b.put(fmt.Sprintf("c_1:small/d%d/a", i), 1)
			}
			var unread int64
			if isSmall {
				b.room["c_1"] = 1
			} else {
				b.fails["c_1:small/d3"], unread = busy, 1
			}
			large := b.start(count("c_1:large"))
			time.Sleep(10 * time.Second)
			began := time.Now()
			w, _ := b.finish(b.start(count("c_1:small")))
			b.wantNumbers(w, wire.WalkDone, 20-unread, 20-unread, 20-unread, unread)
			if took := time.Since(began); took > 30*time.Second {
				t.Errorf("beside a large one, with a single connection %v, a small walk took %v", isSmall, took)
			}
			large, _ = b.finish(large)
			b.wantNumbers(large, wire.WalkDone, 3000, 3000, 3000, 0)
			if took, most := time.Since(began), map[bool]time.Duration{true: 6 * time.Minute, false: 2 * time.Minute}[isSmall]; took > most {
				t.Errorf("with a single connection %v, the large one took %v", isSmall, took)
			}
		})
	}
}

// Two servers are joined in one connection. The root of the first one is the folder with its name, because the one above it asks nobody.
func TestRefusedInAJoinedConnection(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		at                     string
		room                   int           // how many lists the first server takes
		copies                 time.Duration // how long something else has all its connections then
		state                  wire.WalkState
		folders, files, unread int64
	}{
		{"c_1:", 1, 0, wire.WalkDone, 122, 120, 0},
		{"c_1:", 1, time.Minute, wire.WalkDone, 122, 120, 0},
		{"c_1:", 0, 0, wire.WalkStopped, 61, 60, 1}, // it is away, and the other one is not
		{"c_1:docs", 1, 0, wire.WalkDone, 60, 60, 0},
		{"c_1:docs", 1, time.Minute, wire.WalkDone, 60, 60, 0},
	} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			b.takes = 100 * time.Millisecond
			b.via["c_1:docs"], b.via["c_1:music"] = "c_2", "c_3"
			for i := range 60 {
				b.put(fmt.Sprintf("c_1:docs/d%d/a", i), 1)
				b.put(fmt.Sprintf("c_1:music/d%d/a", i), 1)
			}
			b.room["c_2"] = test.room
			w := b.start(count(test.at))
			if test.copies > 0 {
				time.Sleep(time.Second)
				b.set(func() { b.room["c_2"] = 0 })
				time.AfterFunc(test.copies, func() { b.set(func() { b.room["c_2"] = test.room }) })
			}
			if test.state == wire.WalkStopped {
				time.Sleep(20 * time.Second)
				if w = b.get(w.ID, ""); w.State != wire.WalkWaiting || w.Files != test.files {
					t.Errorf("the other server waits too: %+v", w)
				}
			}
			w, _ = b.finish(w)
			b.wantNumbers(w, test.state, test.folders, test.files, test.files, test.unread)
		})
	}
}

// The server goes away in the middle. The walk says so, goes on where it was, and gives up after ten minutes with what it has.
func TestServerGoesAway(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.takes = 100 * time.Millisecond
		var want []string
		for i := range 400 {
			b.put(fmt.Sprintf("c_1:d%d/a", i), 1)
			want = append(want, fmt.Sprintf("c_1:d%d/a", i))
		}
		away := wire.Errorf(wire.CodeRemoteUnreachable, "no route to the server")
		w := b.start(find(wire.Find{Kind: wire.File}, "c_1:"))
		time.Sleep(5 * time.Second)
		b.set(func() { b.down["c_1"] = away })
		time.Sleep(4 * time.Minute)
		half := b.get(w.ID, "")
		if half.State != wire.WalkWaiting || half.Reason == nil || half.Reason.Message != "no route to the server" || half.Files == 0 || half.Files > 300 || half.Unread != 0 {
			t.Fatalf("while the server is away: %+v", half)
		}
		b.set(func() { delete(b.down, "c_1") })
		w, hits := b.finish(half)
		b.wantNumbers(w, wire.WalkDone, 400, 400, 400, 0)
		b.wantHits(hits, want...)

		w = b.start(find(wire.Find{Kind: wire.File}, "c_1:"))
		time.Sleep(5 * time.Second)
		b.set(func() { b.down["c_1"] = away })
		began := time.Now()
		w, hits = b.finish(w)
		if took := time.Since(began); took < 10*time.Minute || took > 11*time.Minute {
			t.Errorf("it gave up after %v", took)
		}
		if w.State != wire.WalkStopped || w.Reason == nil || w.Reason.Code != wire.CodeRemoteUnreachable || w.Files+w.Unread != 400 || int64(len(hits)) != w.Files || w.Unread == 0 {
			t.Errorf("at the end: %+v with %d hits", w, len(hits))
		}
		// It was never there.
		began = time.Now()
		w, _ = b.finish(b.start(count("c_1:")))
		b.wantNumbers(w, wire.WalkStopped, 0, 0, 0, 1)
		if took := time.Since(began); took < 10*time.Minute || took > 11*time.Minute {
			t.Errorf("the last one gave up after %v", took)
		}
	})
}

// The pauses of the gate get longer and longer. Somebody looks at the walk, so it goes on soon after the server is back.
func TestServerIsBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		for i := range 400 {
			b.put(fmt.Sprintf("c_1:d%d/a", i), 1)
		}
		noRoute := wire.Errorf(wire.CodeRemoteUnreachable, "%w", wire.AboutServer{Err: errors.New("no route")})
		for _, away := range []time.Duration{7 * time.Second, 5*time.Minute + 20*time.Second, 9 * time.Minute} {
			w := b.start(count("c_1:"))
			time.Sleep(300 * time.Millisecond)
			b.set(func() { b.down["c_1"] = noRoute })
			time.Sleep(away / 2)
			if w = b.get(w.ID, ""); w.State != wire.WalkWaiting || w.Files == 0 {
				t.Errorf("away for %v: %+v", away, w)
			}
			time.Sleep(away / 2)
			b.set(func() { delete(b.down, "c_1") })
			began := time.Now()
			w, _ = b.finish(w)
			b.wantNumbers(w, wire.WalkDone, 400, 400, 400, 0)
			if took := time.Since(began); took > 10*time.Second {
				t.Errorf("after %v away, it went on after %v", away, took)
			}
		}
		// As soon as the server is back, the walk works, also as long as the first list takes.
		b.set(func() { b.down["c_1"] = noRoute })
		w := b.start(count("c_1:"))
		time.Sleep(time.Minute)
		b.set(func() {
			delete(b.down, "c_1")
			b.silent["c_1:"] = true
		})
		for range 40 {
			w = b.get(w.ID, "")
			time.Sleep(500 * time.Millisecond)
		}
		if w = b.get(w.ID, ""); w.State != wire.WalkWorking {
			t.Errorf("got %+v because of %+v", w, w.Reason)
		}
	})
}

// The connections stay open, and nothing comes over them any more.
func TestFrozenServer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		for i := range 400 {
			b.put(fmt.Sprintf("c_1:d%d/a", i), 1)
		}
		// The lists that were on their way have two and a half minutes, and can end long after the server is back.
		for _, away := range []time.Duration{20 * time.Second, time.Minute, 2 * time.Minute, 3 * time.Minute, 9 * time.Minute} {
			w := b.start(count("c_1:"))
			time.Sleep(300 * time.Millisecond)
			b.set(func() { b.silentRoot = true; b.silent["c_1"] = true })
			time.AfterFunc(away, func() { b.set(func() { b.silentRoot = false; delete(b.silent, "c_1") }) })
			w, _ = b.finish(w)
			b.wantNumbers(w, wire.WalkDone, 400, 400, 400, 0)
		}

		// It stays like that.
		w := b.start(count("c_1:"))
		time.Sleep(300 * time.Millisecond)
		b.set(func() { b.silentRoot = true; b.silent["c_1"] = true })
		began := time.Now()
		w, _ = b.finish(w)
		if took := time.Since(began); w.State != wire.WalkStopped || w.Files+w.Unread != 400 || took < 12*time.Minute || took > 13*time.Minute {
			t.Errorf("it gave up after %v with %d files, and %d folders were not read", took, w.Files, w.Unread)
		}
	})
}

// After an outage, the question of the gate about the root gets no answer, because of something dead in there. The folders below it work.
func TestSilentRoot(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		for i := range 400 {
			b.put(fmt.Sprintf("c_1:docs/d%d/a", i), 1)
		}
		w := b.start(count("c_1:docs"))
		time.Sleep(300 * time.Millisecond)
		b.set(func() { b.down["c_1"] = wire.Errorf(wire.CodeRemoteUnreachable, "away") })
		time.Sleep(time.Minute)
		b.set(func() {
			delete(b.down, "c_1")
			b.silentRoot = true
		})
		w, _ = b.finish(w)
		b.wantNumbers(w, wire.WalkDone, 400, 400, 400, 0)
	})
}

// Some servers lock an account after a few wrong passwords. The walk waits, and goes on as soon as somebody has typed the right one.
func TestWrongPassword(t *testing.T) {
	t.Parallel()
	for _, code := range []wire.Code{wire.CodeRemoteAuthFailed, wire.CodeWrongPassword} { // the second one is that of an encrypted folder
		walkWithAWrongPassword(t, code)
	}
}

func walkWithAWrongPassword(t *testing.T, code wire.Code) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		for i := range 50 {
			b.put(fmt.Sprintf("c_1:d%d/a", i), 1)
		}
		b.down["c_1"] = wire.Errorf(code, "wrong password")
		w := b.start(count("c_1:"))
		time.Sleep(3 * time.Minute)
		if w = b.get(w.ID, ""); w.State != wire.WalkWaiting || w.Reason.Code != code || b.askedFor("c_1:") > 0 {
			t.Errorf("got %+v, and %d lists with the wrong password", w, b.askedFor("c_1:"))
		}
		b.set(func() { delete(b.down, "c_1") })
		b.queue.Changed("c_1")
		w, _ = b.finish(w)
		b.wantNumbers(w, wire.WalkDone, 50, 50, 50, 0)

		// The password changes in the middle.
		b.stores["c_1"], b.takes = true, 100*time.Millisecond
		w = b.start(count("c_1:"))
		time.Sleep(500 * time.Millisecond)
		b.set(func() { b.down["c_1"] = wire.Errorf(code, "wrong password") })
		time.Sleep(time.Second)
		half := b.get(w.ID, "")
		for range 100 {
			time.Sleep(time.Second)
			if now := b.get(w.ID, ""); now.State != wire.WalkWaiting || now.Requests != half.Requests || now.Files != half.Files {
				t.Fatalf("a second later: %+v, and before that %+v", now, half)
			}
		}
		b.set(func() { delete(b.down, "c_1") })
		b.queue.Changed("c_1")
		w, _ = b.finish(w)
		b.wantNumbers(w, wire.WalkDone, 50, 50, 50, 0)
	})
}

// changing are servers with room for few lists, whose password the user changes to a wrong one.
type changing struct {
	*servers
	isNew     atomic.Bool
	passwords atomic.Int64 // the wrong ones that were sent
}

func (c *changing) signsIn() error {
	if !c.isNew.Load() {
		return nil
	}
	c.passwords.Add(1)
	time.Sleep(time.Second)
	return wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password")
}

func (c *changing) List(ctx context.Context, where wire.Location) (wire.Listing, error) {
	if err := c.signsIn(); err != nil {
		return wire.Listing{}, err
	}
	l, err := c.servers.List(ctx, where)
	if err == nil && where.Path != "" {
		return l, busy
	}
	return l, err
}

func (c *changing) Folder(ctx context.Context, where wire.Location) (string, error) {
	if err := c.signsIn(); err != nil {
		return "", err
	}
	return c.servers.Folder(ctx, where)
}

// The lists that were on their way when the password was changed end one after the other, and the server has had no room for any of them. The
// questions about its root after that do not send the new password beside the one that the gate has let through.
func TestWrongPasswordAtAFullServer(t *testing.T) {
	t.Parallel()
	for _, over := range []string{"c_1", "c_vault"} { // the second one is built on the first one
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			files := &changing{servers: b.servers}
			b.via["c_vault"] = "c_1"
			for i := range 8 {
				b.put(fmt.Sprintf("%s:d%d/a", over, i), 1)
				b.slow[fmt.Sprintf("%s:d%d", over, i)] = time.Duration(i+1) * 3 * time.Second
			}
			db, err := state.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			gates, err := queue.Open(db, files, joined{servers: b.servers}, slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}
			b.Service = New(files, gates)
			defer func() {
				b.Service.Close()
				if err := errors.Join(gates.Close(context.Background()), db.Close()); err != nil {
					t.Error(err)
				}
			}()
			w := b.start(count(over + ":"))
			time.Sleep(time.Second)
			files.isNew.Store(true)
			gates.Changed("c_1")
			defer gates.Keep(at("c_1:"))() // a volume, which asks at once
			for range 60 {
				time.Sleep(time.Second)
				w = b.get(w.ID, "")
			}
			if n := files.passwords.Load(); n != 1 {
				t.Errorf("%s: the wrong password was sent %d times", over, n)
			}
			if w.State != wire.WalkWaiting || w.Reason.Code != wire.CodeRemoteAuthFailed || w.Unread != 0 {
				t.Errorf("%s: got %+v", over, w)
			}
		})
	}
}

// The computer has slept, and all connections from before are dead. A program in a volume gets an answer over a new one at once, so no gate
// ever says that the server was away.
func TestWalkAfterASleep(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		for i := range 400 {
			b.put(fmt.Sprintf("c_1:d%d/a", i), 1)
		}
		w := b.start(count("c_1:"))
		time.Sleep(300 * time.Millisecond)
		b.set(func() { b.silent["c_1"] = true })
		time.Sleep(20 * time.Millisecond) // the calls that go out meanwhile stay silent
		b.set(func() { delete(b.silent, "c_1") })
		b.queue.Awake()
		b.Awake()
		isOver := make(chan struct{})
		defer close(isOver)
		go func() {
			for {
				_ = b.queue.Ask(context.Background(), at("c_1:"), func(context.Context) error { return nil })
				select {
				case <-time.After(time.Second):
				case <-isOver:
					return
				}
			}
		}()
		w, _ = b.finish(w)
		b.wantNumbers(w, wire.WalkDone, 400, 400, 400, 0)
	})
}

// Somebody leads the connection to other files during a walk. Those of the old and the new place never get into one result.
func TestMovedConnection(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.takes = 100 * time.Millisecond
		for i := range 60 {
			b.put(fmt.Sprintf("c_1:d%02d/a", i), 1)
		}
		b.put("c_2:a", 1)
		w := b.start(count("c_1:", "c_2:"))
		time.Sleep(550 * time.Millisecond)
		b.set(func() { b.leads["c_1"] = "moved" })
		for i := range 60 {
			b.put(fmt.Sprintf("c_1:d%02d/b", i), 1000)
		}
		w, _ = b.finish(w)
		if w.State != wire.WalkStopped || w.Reason == nil || w.Reason.Code != wire.CodeChanged || w.Files < 2 || w.Files > 30 || w.Bytes != w.Files {
			t.Errorf("got %+v because of %+v", w, w.Reason)
		}
		time.Sleep(time.Second)
		if synctest.Wait(); len(b.lists) != 0 {
			t.Errorf("%v goes on", b.lists)
		}
		// While the server is away, no answer shows that. After it, the first one ends the walk.
		w = b.start(count("c_1:"))
		time.Sleep(250 * time.Millisecond)
		b.set(func() { b.down["c_1"] = wire.Errorf(wire.CodeRemoteUnreachable, "away") })
		time.Sleep(time.Minute)
		half := b.get(w.ID, "")
		b.set(func() { b.leads["c_1"] = "again"; delete(b.down, "c_1") })
		b.queue.Changed("c_1")
		if w, _ = b.finish(half); w.State != wire.WalkStopped || w.Reason.Code != wire.CodeChanged || w.Files != half.Files {
			t.Errorf("after an outage: %+v because of %+v, and before that %+v", w, w.Reason, half)
		}
	})
}

// All walks together have no more lists than the connection behind them allows, and none has to wait until another has ended.
func TestWalksShareAConnection(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.via["c_lens"], b.most["c_ftp"] = "c_ftp", 2
		for i := range 300 {
			b.put(fmt.Sprintf("c_ftp:d%d/a", i), 1)
			b.put(fmt.Sprintf("c_lens:d%d/a", i), 1)
		}
		one, other := b.start(count("c_ftp:")), b.start(count("c_lens:"))
		time.Sleep(time.Second)
		if one, other = b.get(one.ID, ""), b.get(other.ID, ""); one.Files < 80 || other.Files < 80 || one.State != wire.WalkWorking || other.State != wire.WalkWorking {
			t.Errorf("after a second: %d and %d files", one.Files, other.Files)
		}
		one, _ = b.finish(one)
		other, _ = b.finish(other)
		if one.Files != 300 || other.Files != 300 || b.highest["c_ftp"] != 2 {
			t.Errorf("%d and %d files, with %d lists at the same time", one.Files, other.Files, b.highest["c_ftp"])
		}
	})
}

// A connection can join others. Then each of them has its own room, and only one that is a store has something to ask.
func TestWalkInAJoinedConnection(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.via["c_all:cloud"], b.via["c_all:disk"], b.most["c_ftp"], b.stores["c_s3"] = "c_s3", "c_ftp", 2, true
		for i := range 300 {
			b.put(fmt.Sprintf("c_all:cloud/d%d/a", i), 1)
			b.put(fmt.Sprintf("c_all:disk/d%d/a", i), 1)
		}
		w, _ := b.finish(b.start(count("c_all:cloud", "c_all:disk")))
		b.wantNumbers(w, wire.WalkDone, 600, 600, 600, 0)
		if w.Requests != 301 || b.highest["c_ftp"] != 2 || b.highest["c_s3"] != 4 {
			t.Errorf("%d requests, and at the same time %v lists", w.Requests, b.highest)
		}
		if n := b.rooms.Load(); n > 10 { // in an encrypted folder each one takes time, and every other walk waits meanwhile
			t.Errorf("somebody has asked %d times where folders are", n)
		}
	})
}

// tiredGates keep a question after very many of them, or a walk that asks without a pause would hold up the test.
type tiredGates struct {
	*queue.Service
	asked atomic.Int64
}

func (g *tiredGates) Ask(ctx context.Context, where wire.Location, call func(ctx context.Context) error) error {
	if g.asked.Add(1) > 5_000 {
		<-ctx.Done()
		return ctx.Err()
	}
	return g.Service.Ask(ctx, where, call)
}

// One part of a joined connection is off. The others are read, and the walk waits for that one as for every other server.
func TestPartThatIsOff(t *testing.T) {
	t.Parallel()
	for name, down := range map[string]error{"unreachable": wire.Errorf(wire.CodeRemoteUnreachable, "away"), "wrong password": wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password")} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				gates := &tiredGates{Service: b.queue}
				b.Service = New(b.servers, gates)
				b.via["c_all:cloud"], b.via["c_all:disk"], b.stores["c_s3"], b.down["c_ftp"] = "c_s3", "c_ftp", true, down
				for i := range 300 {
					b.put(fmt.Sprintf("c_all:cloud/d%d/a", i), 1)
					b.put(fmt.Sprintf("c_all:disk/d%d/a", i), 1)
				}
				w := b.start(count("c_all:"))
				for range 180 {
					time.Sleep(time.Second)
					w = b.get(w.ID, "")
				}
				if n := gates.asked.Load(); w.State != wire.WalkWaiting || w.Reason.Code != wire.CodeOf(down) || w.Files != 300 || w.Requests != 301 || n > 400 {
					t.Fatalf("after %d questions: %+v, %+v", n, w, w.Reason)
				}
				b.set(func() { delete(b.down, "c_ftp") })
				b.queue.Changed("c_ftp")
				w, _ = b.finish(w)
				b.wantNumbers(w, wire.WalkDone, 602, 600, 600, 0)
			})
		})
	}
}

func TestManyWalks(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.takes = time.Second
		var all []wire.Walk
		for i := range mostWalks {
			b.put(fmt.Sprintf("c_%d:a/b/c", i), 1)
			all = append(all, b.start(count(fmt.Sprintf("c_%d:", i))))
		}
		for i, w := range all {
			w = b.get(w.ID, "")
			if want := map[bool]wire.WalkState{true: wire.WalkWorking, false: wire.WalkWaiting}[i < 4]; w.State != want || (w.Reason == nil) != (i < 4) || w.Reason != nil && w.Reason.Code != wire.CodeInUse {
				t.Errorf("walk %d: %+v", i, w)
			}
		}
		if _, err := b.Start(count("c_1:")); wire.CodeOf(err) != wire.CodeInUse {
			t.Errorf("one more: %v", err)
		}
		b.Stop(all[0].ID)
		b.Stop(all[0].ID) // a second time, after a lost answer
		if w := b.get(all[4].ID, ""); w.State != wire.WalkWorking {
			t.Errorf("after one was stopped, the next one is %s", w.State)
		}
		for _, w := range all[1:] {
			w, _ = b.finish(w)
			b.wantNumbers(w, wire.WalkDone, 2, 1, 1, 0)
		}
		// Those that have ended, and whose clients know that, make room.
		for i := range pageSize + 1 {
			b.put(fmt.Sprintf("c_many:f%d", i), 1)
		}
		w := b.start(find(wire.Find{}, "c_many:"))
		time.Sleep(5 * time.Second)
		if w = b.get(w.ID, ""); w.State != wire.WalkDone || len(w.Hits) != pageSize {
			t.Fatalf("got %+v", w)
		}
		for range mostWalks {
			b.finish(b.start(count("c_1:")))
		}
		if w = b.get(w.ID, *w.Next); len(w.Hits) != 1 || w.Next != nil {
			t.Errorf("the last page: %+v", w)
		}
	})
}

// A walk waits for a slow client, whose answers can be lost.
func TestSlowClient(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		want := 0
		for i := range 250 {
			for j := range 100 {
				b.put(fmt.Sprintf("c_1:d%03d/f%02d", i, j), 1)
				want++
			}
		}
		w := b.start(find(wire.Find{Kind: wire.File}, "c_1:"))
		time.Sleep(4 * time.Minute)
		w = b.get(w.ID, "")
		if w.State != wire.WalkWorking || w.Files < mostHits || w.Files > mostHits+4*100 || len(w.Hits) != pageSize {
			t.Fatalf("for a client that sleeps: %s with %d files and %d hits", w.State, w.Files, len(w.Hits))
		}
		// If nobody fetches anything, an outage does not bring more.
		b.hasOutage("c_1", w)
		again := b.get(w.ID, "")
		if !slices.EqualFunc(again.Hits, w.Hits, func(a, b wire.Hit) bool { return a.Path == b.Path }) || *again.Next != *w.Next {
			t.Error("the first page is another one after a lost answer")
		}
		seen, last := map[string]int{}, ""
		for {
			for _, hit := range w.Hits {
				seen[hit.Path]++
			}
			if w.Next == nil {
				break
			}
			if len(w.Hits) < pageSize {
				time.Sleep(time.Second)
			}
			last = *w.Next
			b.get(w.ID, last) // an answer that gets lost
			w = b.get(w.ID, last)
		}
		if len(seen) != want || slices.ContainsFunc(slices.Collect(maps.Values(seen)), func(n int) bool { return n != 1 }) {
			t.Errorf("%d different hits, want %d, each once", len(seen), want)
		}
		for _, cursor := range []string{"", "0", "-1", "x", "999999"} {
			if _, err := b.Get(w.ID, cursor); wire.CodeOf(err) != wire.CodeBadRequest {
				t.Errorf("the cursor %q: %v", cursor, err)
			}
		}
	})
}

func TestVeryLargeFolder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		l := wire.Listing{Complete: true}
		for i := range 300_000 {
			name := fmt.Sprintf("f%06d", i)
			l.Entries = append(l.Entries, wire.Entry{Name: name, Path: name, Kind: wire.File, Size: new(int64(1))})
		}
		b.folders["c_1:"], b.stores["c_1"] = l, true
		w, hits := b.finish(b.start(find(wire.Find{}, "c_1:")))
		b.wantNumbers(w, wire.WalkDone, 0, 300_000, 300_000, 0)
		if w.Requests != 301 { // with 1,000 names in each answer
			t.Errorf("%d requests", w.Requests)
		}
		if slices.Sort(hits); len(hits) != 300_000 || len(slices.Compact(hits)) != 300_000 {
			t.Errorf("%d hits", len(hits))
		}
	})
}

// The page was closed. Its walk ends, and nothing of it stays.
func TestForgottenWalk(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.takes = time.Second
		for i := range 5000 {
			b.put(fmt.Sprintf("c_1:d%d/a", i), 1)
		}
		w := b.start(count("c_1:"))
		for range 3 {
			time.Sleep(4 * time.Minute)
			b.get(w.ID, "")
		}
		time.Sleep(5*time.Minute + time.Second)
		if _, err := b.Get(w.ID, ""); wire.CodeOf(err) != wire.CodeNotFound {
			t.Errorf("after five minutes: %v", err)
		}
		if err := b.GoOn(w.ID); wire.CodeOf(err) != wire.CodeNotFound {
			t.Errorf("an answer after that: %v", err)
		}
		synctest.Wait()
		before := len(b.asked)
		time.Sleep(time.Minute)
		if synctest.Wait(); len(b.asked) != before || len(b.walks) != 0 || len(b.lists) != 0 {
			t.Errorf("something goes on: %d walks, %v", len(b.walks), b.lists)
		}
	})
}

// A list that hangs keeps its place until its end, also if its walk was stopped.
func TestStoppedWalkWithSilentFolders(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.most["c_1"] = 2
		for i := range 10 {
			b.put(fmt.Sprintf("c_1:dead/d%d/a", i), 1)
			b.put(fmt.Sprintf("c_1:good/d%d/a", i), 1)
			b.silent[fmt.Sprintf("c_1:dead/d%d", i)] = true
		}
		w := b.start(count("c_1:dead"))
		time.Sleep(time.Second)
		b.Stop(w.ID)
		b.set(func() { b.silentRoot = true }) // the gate shuts, and lets one call through all the same
		time.AfterFunc(100*time.Second, func() { b.set(func() { b.silentRoot = false }) })
		w, _ = b.finish(b.start(count("c_1:good")))
		b.wantNumbers(w, wire.WalkDone, 10, 10, 10, 0)
		if synctest.Wait(); b.highest["c_1"] != 2 {
			t.Errorf("%d lists at the same time", b.highest["c_1"])
		}
		b.start(count("c_1:dead"))
		time.Sleep(time.Second)
		began := time.Now()
		if b.Close(); time.Since(began) > time.Second {
			t.Errorf("the end of the engine waits for %v", time.Since(began))
		}
		if _, err := b.Start(count("c_1:good")); wire.CodeOf(err) != wire.CodeEngineStopping {
			t.Errorf("a walk after the end: %v", err)
		}
	})
}

// A service can charge for each request, so somebody is asked, once.
func TestManyRequests(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.stores["c_s3"], b.stores["c_other"] = true, true
		for i := range mostRequests - 1 { // with the root these are as many as nobody has to ask for
			b.put(fmt.Sprintf("c_s3:d%d/a", i), 1)
			b.put(fmt.Sprintf("c_ssh:d%d/a", i), 1)
			b.put(fmt.Sprintf("c_other:d%d/a", i), 1)
		}
		b.set(func() { // so that the pages of the list of the root do not count
			for _, key := range []string{"c_s3:", "c_other:"} {
				l := b.folders[key]
				for i, e := range l.Entries {
					group := fmt.Sprintf("%sg%d", key, i/900)
					e.Path = at(group).Path + "/" + e.Name
					in := b.folders[group]
					in.Complete, in.Entries = true, append(in.Entries, e)
					b.folders[group], b.folders[key[:len(key)-1]+":"+e.Path] = in, b.folders[key+e.Name]
				}
				l.Entries = nil
				for i := range (mostRequests-2)/900 + 1 {
					name := fmt.Sprintf("g%d", i)
					l.Entries = append(l.Entries, wire.Entry{Name: name, Path: name, Kind: wire.Folder})
				}
				b.folders[key] = l
			}
		})
		groups := int64((mostRequests-2)/900 + 1)
		w, _ := b.finish(b.start(count("c_s3:")))
		if w.State != wire.WalkAsks || w.Requests != mostRequests || w.Files != mostRequests-1-groups {
			t.Fatalf("got %s after %d requests with %d files", w.State, w.Requests, w.Files)
		}
		time.Sleep(4 * time.Minute)
		if now := b.get(w.ID, ""); now.State != wire.WalkAsks || now.Requests != mostRequests {
			t.Errorf("without an answer: %+v", now)
		}
		b.hasOutage("c_s3", w) // which is no answer either
		for range 2 {          // the second one comes after a lost answer
			if err := b.GoOn(w.ID); err != nil {
				t.Fatal(err)
			}
		}
		w, _ = b.finish(w)
		b.wantNumbers(w, wire.WalkDone, mostRequests-1+groups, mostRequests-1, mostRequests-1, 0)
		if w.Requests != mostRequests+groups {
			t.Errorf("%d requests", w.Requests)
		}
		w = b.start(count("c_ssh:"))
		if err := b.GoOn(w.ID); err != nil { // nobody has asked, so this is no answer to a later question
			t.Fatal(err)
		}
		if w, _ = b.finish(w); w.State != wire.WalkDone || w.Requests != 0 {
			t.Errorf("a server of one's own: %+v", w)
		}
		b.via["c_other"] = "c_base" // as encrypted folders are, and the service below them charges
		b.stores["c_other"], b.stores["c_base"] = false, true
		w = b.start(count("c_other:"))
		if err := b.GoOn(w.ID); err != nil {
			t.Fatal(err)
		}
		if w, _ = b.finish(w); w.State != wire.WalkAsks {
			t.Errorf("an answer before the question: %+v", w)
		}
	})
}

// Several calls can begin at the same moment, also the last ones that nobody has to ask for.
func TestLastRequests(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.stores["c_1"] = true
		for i := range 10 {
			b.put(fmt.Sprintf("c_1:d%d/a", i), 1)
		}
		w := b.start(count("c_1:"))
		b.Service.mu.Lock()
		b.walks[0].Requests = mostRequests - 3
		b.Service.mu.Unlock()
		if w, _ = b.finish(w); w.State != wire.WalkAsks {
			t.Errorf("got %+v", w)
		}
		time.Sleep(time.Second)
		if w = b.get(w.ID, ""); w.Requests != mostRequests || w.Files != 2 {
			t.Errorf("without an answer: %+v", w)
		}
	})
}

// Trees, errors and outages at random. A walk finds each thing once and only what is there, and says of every folder that it could not read
// that it has not. FILEBRIDGE_MODEL_RUNS sets the number of runs.
func TestWalkModel(t *testing.T) {
	t.Parallel()
	runs, err := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_RUNS"), "30"))
	if err != nil {
		t.Fatal(err)
	}
	for seed := range uint64(runs) {
		t.Run(fmt.Sprint("seed=", seed), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) { model(t, rand.New(rand.NewPCG(seed, 0))) })
		})
	}
}

func model(t *testing.T, random *rand.Rand) {
	b := newBench(t)
	b.takes = time.Duration(random.IntN(300)) * time.Millisecond
	b.most["c_1"] = 1 + random.IntN(4)
	folders := []string{""}
	var truth wire.Walk
	var hits []string
	bad := map[string]bool{}
	isBad := func(path string) bool {
		for {
			if bad[path] {
				return true
			}
			if path == "" {
				return false
			}
			path = path[:max(strings.LastIndex(path, "/"), 0)]
		}
	}
	for i := range 10 + random.IntN(150) {
		above := folders[random.IntN(len(folders))]
		path := strings.TrimPrefix(fmt.Sprintf("%s/n%d", above, i), "/")
		isRead := !isBad(above)
		if random.IntN(3) > 0 {
			size := random.Int64N(1000)
			b.put("c_1:"+path, size)
			if isRead {
				truth.Files++
				truth.Bytes += size
				hits = append(hits, "c_1:"+path)
			}
			continue
		}
		b.put("c_1:"+path+"/", 0)
		folders = append(folders, path)
		if isRead {
			hits = append(hits, "c_1:"+path)
		}
		switch random.IntN(12) {
		case 0:
			bad[path], b.fails["c_1:"+path] = true, wire.Errorf(wire.CodeRemoteDenied, "denied")
		case 1:
			bad[path], b.silent["c_1:"+path] = true, true
		}
		if isRead && bad[path] {
			truth.Unread++
		} else if isRead {
			truth.Folders++
		}
	}
	if len(b.folders) == 0 {
		b.put("c_1:n/", 0)
	}
	stop := make(chan struct{})
	var trouble sync.WaitGroup
	trouble.Go(func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(time.Duration(random.IntN(60)) * time.Second):
			}
			isPassword := random.IntN(3) == 0
			reason := wire.Errorf(wire.CodeRemoteUnreachable, "away")
			switch {
			case isPassword:
				reason = wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password")
			case random.IntN(2) == 0:
				reason = busy
			}
			b.set(func() { b.down["c_1"] = reason })
			time.Sleep(time.Duration(random.IntN(100)) * time.Second)
			b.set(func() { delete(b.down, "c_1") })
			if isPassword {
				b.queue.Changed("c_1")
			}
		}
	})
	w, got := b.finish(b.start(find(wire.Find{}, "c_1:")))
	close(stop)
	trouble.Wait()
	if w.State == wire.WalkStopped {
		t.Fatalf("it was never away for so long: %+v", w)
	}
	// A folder can lose its connection in several outages, and then it counts as not read, with all that is below it.
	if w.Unread == truth.Unread {
		b.wantNumbers(w, wire.WalkDone, truth.Folders, truth.Files, truth.Bytes, truth.Unread)
		b.wantHits(got, hits...)
		return
	}
	if w.Unread == 0 || w.Files > truth.Files || w.Bytes > truth.Bytes {
		t.Errorf("got %+v, and %+v is there", w, truth)
	}
	for _, hit := range got {
		if !slices.Contains(hits, hit) {
			t.Errorf("%q cannot have been found", hit)
		}
	}
	if slices.Sort(got); len(slices.Compact(slices.Clone(got))) != len(got) {
		t.Errorf("something was found twice: %q", got)
	}
}

// lateGates give up at first, and make the call all the same a while later.
type lateGates struct {
	Gates
	calls int
}

func (g *lateGates) Ask(_ context.Context, _ wire.Location, call func(ctx context.Context) error) error {
	if g.calls++; g.calls > 1 {
		return call(context.Background())
	}
	time.AfterFunc(time.Second, func() {
		if err := call(context.Background()); wire.CodeOf(err) != wire.CodeEngineStopping {
			panic(fmt.Sprint("the server was asked for nobody: ", err))
		}
	})
	return wire.Errorf(wire.CodeRemoteTimeout, "no answer")
}

// Nothing counts twice if a call comes after its end.
func TestLateCall(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.put("c_1:a", 1)
		b.Service = New(b.servers, &lateGates{Gates: b.queue})
		w := b.start(count("c_1:"))
		time.Sleep(2 * time.Second)
		w = b.get(w.ID, "")
		b.wantNumbers(w, wire.WalkDone, 0, 1, 1, 0)
		if b.askedFor("c_1:") != 1 || len(b.lists) != 0 {
			t.Errorf("asked %d times, and %v is still on its way", b.askedFor("c_1:"), b.lists)
		}
	})
}
