//go:build unix

package acceptance

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/net/webdav"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Whenever the engine is killed, every thing is at one place, and the next engine knows at which.
func TestKilledDuringAMove(t *testing.T) {
	t.Parallel()
	for i := range kills() {
		operation := []wire.Operation{wire.OperationMove, wire.OperationDelete, wire.OperationRestore}[i%3]
		where := []string{"on this computer", "over SFTP"}[i/3%2]
		t.Run(fmt.Sprintf("%s %s %d", operation, where, i), func(t *testing.T) {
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
			files := map[string]string{"there/": ""}
			var names []string
			for i := range 300 {
				name := fmt.Sprintf("%03d", i)
				names = append(names, name)
				if i%5 > 0 {
					files["things/"+name] = "file " + name
					continue
				}
				files["things/"+name+"/a.txt"] = "a in " + name
				files["things/"+name+"/sub/b.txt"] = "b in " + name
			}
			put(t, p.root, files)
			before := inventory(t, p.root)
			before.anyTime("things")
			before.anyTime("there")
			in := func(folder string) (sources []wire.Source) {
				for _, name := range names {
					sources = append(sources, p.sources(folder+"/"+name)...)
				}
				return sources
			}
			ways := func(to string) (all []rename) {
				for _, name := range names {
					all = append(all, rename{"things/" + name, to + "/" + name})
				}
				return all
			}
			// Each of these waits for the end of a transfer and compares what it says with the disk.
			checkMove := func(id, from, to string) {
				t.Helper()
				items := p.whole(id, len(names))
				for _, name := range names {
					if target := items[from+"/"+name].Target; target == nil || target.Path != to+"/"+name {
						t.Errorf("%s is said to be at %+v", name, target)
					}
				}
				if to == "things" {
					p.want(before)
				} else {
					p.want(before.after(t, nil, ways(to)...))
				}
			}
			checkDelete := func(id string) {
				t.Helper()
				items, trash, places := p.whole(id, len(names)), p.trashOf("things", id), map[string]string{}
				p.want(before.after(t, []string{path.Dir(trash), trash}, ways(trash)...))
				for _, w := range ways(trash) {
					places[w.from] = w.to
					if trashed := items[w.from].Trashed; trashed == nil || trashed.Path != w.to {
						t.Errorf("%s is said to be at %+v", w.from, trashed)
					}
				}
				p.wantTrash(places)
			}
			checkRestore := func(id string) {
				t.Helper()
				p.whole(id, len(names))
				p.tidyTrash("things")
				p.want(before)
				p.wantTrash(nil)
			}
			// If the transfer was faster than the kill, it proves nothing, and there is another one.
			for try := 0; ; try++ {
				var killed bool
				if operation == wire.OperationMove {
					id := p.move("there", in("things")...)
					killed = p.killDuring(random, id, before)
					checkMove(id, "things", "there")
					checkMove(p.move("things", in("there")...), "there", "things")
				} else {
					id := p.remove(in("things")...)
					if operation == wire.OperationDelete {
						killed = p.killDuring(random, id, before)
					}
					checkDelete(id)
					back := p.restore(id)
					if operation == wire.OperationRestore {
						killed = p.killDuring(random, back, before)
					}
					checkRestore(back)
				}
				if killed {
					return
				}
				if try == 30 {
					t.Fatal("the transfers are always faster than the kill, so this test proves nothing")
				}
			}
		})
	}
}

// killDuring kills the engine at some moment of a transfer, and perhaps the next one too. The next
// one runs when it returns. It returns false if the transfer had ended before.
func (p *place) killDuring(random *rand.Rand, id string, before tree) bool {
	p.t.Helper()
	part := random.Float64()
	p.await(id, "so far", func(tr wire.Transfer) bool {
		return tr.State != wire.TransferActive || part < 0.1 || float64(tr.Files.Done)/float64(max(tr.Files.Total, 1)) >= part
	})
	time.Sleep(time.Duration(random.IntN(3000)) * time.Microsecond)
	last := p.transfer(http.MethodGet, id, "")
	p.stop(syscall.SIGKILL)
	p.untidy = true // right after the last thing has gone from there, only the dead engine knew the empty folder
	if last.State != wire.TransferActive && last.State != wire.TransferFinished {
		p.t.Errorf("before the kill: %s", summary(last))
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
	p.t.Logf("killed after %d of %d things", last.Files.Done, last.Files.Total)
	return last.State != wire.TransferFinished
}

// nothingLost checks that everything that was there is still there once, at whatever place.
func (p *place) nothingLost(before tree) {
	p.t.Helper()
	p.nothingLostIn("", before)
}

func (p *place) nothingLostIn(folder string, before tree) {
	p.t.Helper()
	count := func(all tree) tree {
		numbers := tree{}
		for _, text := range all {
			if !isFolder(text) { // those of the trash are new, and the times of the others change
				numbers[text] += "+"
			}
		}
		return numbers
	}
	compareTrees(p.t, "everything on the disk", count(inventory(p.t, p.disk(folder))), count(before))
}

// attempt is one thing on a server of its own that gets another place, and what has to be there in
// the end.
type attempt struct {
	*place
	name   string
	thing  string // the path that the first rename has to begin with
	begin  func() string
	expect func(id string) tree
}

// attempts makes one attempt of each operation. All servers belong to one engine.
func attempts(e *engine, connect func(root string) *place) []*attempt {
	e.t.Helper()
	var all []*attempt
	for _, name := range []string{"move", "rename", "delete", "restore"} {
		p := connect(e.t.TempDir())
		put(e.t, p.root, map[string]string{"docs/folder/a.txt": "a", "docs/folder/sub/b.txt": "b", "docs/file.txt": "file", "docs/other.txt": "other", "there/": ""})
		before := inventory(e.t, p.root)
		a := &attempt{place: p, name: name}
		switch name {
		case "move":
			a.thing = "docs/folder"
			a.begin = func() string { return p.move("there", p.sources(a.thing)...) }
			a.expect = func(string) tree { return before.after(e.t, nil, rename{a.thing, "there/folder"}) }
		case "rename":
			a.thing = "docs/file.txt"
			a.begin = func() string { return p.rename(p.sources(a.thing)[0], "new.txt") }
			a.expect = func(string) tree { return before.after(e.t, nil, rename{a.thing, "docs/new.txt"}) }
		case "delete":
			a.thing = "docs/file.txt"
			a.begin = func() string { return p.remove(p.sources(a.thing)...) }
			a.expect = func(id string) tree {
				trash := p.trashOf("docs", id)
				return before.after(e.t, []string{path.Dir(trash), trash}, rename{a.thing, trash + "/file.txt"})
			}
		case "restore":
			deleted, trash := p.deletedNow("docs/folder")
			a.thing = trash + "/folder"
			a.begin = func() string { return p.restore(deleted) }
			a.expect = func(string) tree {
				p.tidyTrash("docs")
				before.anyTime("docs")
				return before
			}
		}
		all = append(all, a)
	}
	return all
}

// check waits for the end and compares it with the disk.
func (a *attempt) check(id string) {
	a.t.Helper()
	a.whole(id, 1)
	a.want(a.expect(id))
}

func hasStopped(t wire.Transfer) bool {
	return isWaiting(t) || t.State == wire.TransferFinished
}

// The line breaks before or after the server has given a thing its new place, or the server is so
// slow that the engine gives up. The engine then does not know what has happened, and finds out.
func TestAnswerToARenameIsLost(t *testing.T) {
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
			e := start(t)
			all := attempts(e, func(root string) *place { return overSFTP(e, root, "") })
			release := map[*attempt]chan struct{}{}
			for _, a := range all {
				release[a] = make(chan struct{})
				var renames atomic.Int32
				var first sync.WaitGroup
				first.Add(1)
				a.server.watch(func(r request, do func()) bool {
					if !r.isRename() || r.path != a.thing {
						return true
					}
					if renames.Add(1) > 1 {
						// As on a server that does one after the other.
						first.Wait()
						return true
					}
					defer first.Done()
					if trouble.done {
						do()
					}
					if trouble.late {
						select {
						case <-release[a]:
						case <-t.Context().Done():
						}
					}
					return trouble.late // else the connection breaks
				})
			}
			ids := map[*attempt]string{}
			for _, a := range all {
				ids[a] = a.begin()
			}
			if trouble.late {
				begin := time.Now()
				for _, a := range all {
					got := a.await(ids[a], "waiting", hasStopped)
					// What is done can also be found at its new place now, and that is fine.
					if got.State == wire.TransferFinished && !trouble.done || got.State == wire.TransferWaiting && got.Reason == nil || got.Files.Failed != 0 {
						t.Errorf("%s: while the server is silent: %s", a.name, summary(got))
					}
				}
				t.Logf("the engine has given up after %v", time.Since(begin).Round(time.Second))
				for _, a := range all {
					close(release[a])
				}
			}
			for _, a := range all {
				a.check(ids[a])
				renames := len(a.server.renames(a.thing))
				if want := map[bool]int{true: 1, false: 2}[trouble.done]; !trouble.late && renames != want {
					t.Errorf("%s: the engine has sent %d renames, want %d", a.name, renames, want)
				}
			}
		})
	}
}

// The folder in the trash is made by a request of its own, whose answer can be lost as well.
func TestAnswerAboutTheTrashFolderIsLost(t *testing.T) {
	t.Parallel()
	for _, done := range []bool{true, false} {
		t.Run(fmt.Sprintf("it is there %t", done), func(t *testing.T) {
			t.Parallel()
			p := overSFTP(start(t), t.TempDir(), "")
			put(t, p.root, map[string]string{"docs/a.txt": "a", "docs/b.txt": "b"})
			before := inventory(t, p.root)
			var lost atomic.Bool
			p.server.watch(func(r request, do func()) bool {
				if r.method != "Mkdir" || !strings.HasPrefix(r.path, "docs/") || path.Base(r.path) == ".filebridge-trash" || lost.Swap(true) {
					return true
				}
				if done {
					do()
				}
				return false
			})
			id := p.remove(p.sources("docs/a.txt", "docs/b.txt")...)
			p.whole(id, 2)
			if !lost.Load() {
				t.Error("no answer was lost, so this test proves nothing")
			}
			trash := p.trashOf("docs", id)
			p.want(before.after(t, []string{path.Dir(trash), trash}, rename{"docs/a.txt", trash + "/a.txt"}, rename{"docs/b.txt", trash + "/b.txt"}))
		})
	}
}

// The engine is killed when it has sent a rename and knows nothing yet. In the second case, the
// server carries out the request of the dead engine only when the next engine has looked, and has
// asked for the same again.
func TestKilledBeforeTheAnswerToARename(t *testing.T) {
	t.Parallel()
	for _, done := range []bool{true, false} {
		t.Run(fmt.Sprintf("it is done %t", done), func(t *testing.T) {
			t.Parallel()
			e := start(t)
			all := attempts(e, func(root string) *place { return overSFTP(e, root, "") })
			arrived, killed := make(chan string, len(all)), make(chan struct{})
			wait := func(c <-chan struct{}) {
				select {
				case <-c:
				case <-t.Context().Done():
				}
			}
			for _, a := range all {
				var renames atomic.Int32
				second, first := make(chan struct{}), make(chan struct{})
				a.server.watch(func(r request, do func()) bool {
					if !r.isRename() || r.path != a.thing {
						return true
					}
					switch renames.Add(1) {
					case 1:
						if done {
							do()
						}
						arrived <- a.name
						wait(killed)
						if !done {
							wait(second)
							do()
							close(first)
						}
						return false
					case 2:
						if !done {
							close(second)
							wait(first)
						}
					}
					return true
				})
			}
			ids := map[*attempt]string{}
			for _, a := range all {
				ids[a] = a.begin()
			}
			for range all {
				select {
				case <-arrived:
				case <-time.After(time.Minute):
					t.Fatal("not every rename has arrived at its server")
				}
			}
			e.stop(syscall.SIGKILL)
			close(killed)
			e.launch()
			for _, a := range all {
				a.check(ids[a])
				if n := len(a.server.renames(a.thing)); done && n != 1 {
					t.Errorf("%s: the engine has sent %d renames, although the first one was done", a.name, n)
				}
			}
		})
	}
}

// The folder on a server is the empty one below a disk that is not mounted. The client has shown what
// was in it, so the engine can tell.
func TestMoveToAServerWithoutItsDisk(t *testing.T) {
	t.Parallel()
	overEverySFTP(t, func(t *testing.T, p *place) {
		put(t, p.root, map[string]string{"usb/films/old.mkv": "old", "home/a.mkv": "a", "home/b.mkv": "b", "home/c.mkv": "c"})
		withDisk := inventory(t, p.root)
		disk, below := p.disk("usb"), p.disk("the disk, somewhere else")
		move := func(source, target, has string) string {
			return p.begin(wire.NewTransfer{Operation: wire.OperationMove, Sources: p.sources(source), Target: p.to(target), TargetHas: has})
		}
		p.whole(move("home/c.mkv", "usb", "films"), 1)
		withDisk = p.want(withDisk.after(t, nil, rename{"home/c.mkv", "usb/c.mkv"}))

		if err := errors.Join(plain.Rename(disk, below), plain.Mkdir(disk, 0o700)); err != nil {
			t.Fatal(err)
		}
		without := inventory(t, p.root)
		ids := []string{move("home/a.mkv", "usb", "films"), move("home/b.mkv", "usb/films", "old.mkv")}
		for _, id := range ids {
			got := p.await(id, "waiting", hasStopped)
			if got.State != wire.TransferWaiting || got.Reason == nil || got.Reason.Code != wire.CodePathNotFound || got.Files.Failed != 0 {
				t.Errorf("without the disk: %s", summary(got))
			}
		}
		time.Sleep(time.Second)
		p.want(without) // also no new folder
		// In one step, as a disk is mounted. This is only possible because the folder is still empty.
		if err := plain.Rename(below, disk); err != nil {
			t.Fatal(err)
		}
		for _, id := range ids {
			p.whole(id, 1) // by itself
		}
		p.want(withDisk.after(t, nil, rename{"home/a.mkv", "usb/a.mkv"}, rename{"home/b.mkv", "usb/films/b.mkv"}))

		// Perhaps the user has deleted that thing on purpose. A pause and "resume" say so.
		if err := plain.Rename(p.disk("usb/films"), p.disk("films")); err != nil {
			t.Fatal(err)
		}
		now := inventory(t, p.root)
		id := move("films/old.mkv", "usb", "films")
		p.await(id, "waiting", hasStopped)
		p.want(now)
		p.transfer(http.MethodPost, id, "/pause")
		p.transfer(http.MethodPost, id, "/resume")
		p.whole(id, 1)
		p.want(now.after(t, nil, rename{"films/old.mkv", "usb/old.mkv"}))
	})
}

// davServer is a WebDAV server for a folder of the disk. It has trouble with the first MOVE that
// comes after arm.
type davServer struct {
	*httptest.Server
	files *webdav.Handler

	mu      sync.Mutex
	trouble *davTrouble
	moves   int // since arm
}

type davTrouble struct {
	name   string
	status int  // of the answer; without one, the connection breaks
	done   bool // before the answer
	later  bool // soon after the answer
}

func startDavServer(t *testing.T, root string) *davServer {
	s := &davServer{files: &webdav.Handler{FileSystem: webdav.Dir(root), LockSystem: webdav.NewMemLS()}}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		trouble := s.trouble
		if r.Method == "MOVE" {
			s.moves++
			if s.moves > 1 {
				trouble = nil
			}
		}
		s.mu.Unlock()
		if r.Method != "MOVE" || trouble == nil {
			s.files.ServeHTTP(w, r)
			return
		}
		do := func() { s.files.ServeHTTP(httptest.NewRecorder(), r.Clone(context.WithoutCancel(r.Context()))) }
		if trouble.done {
			do()
		}
		if trouble.later {
			time.AfterFunc(time.Second, do)
		}
		if trouble.status == 0 {
			panic(http.ErrAbortHandler) // the way to end a connection without an answer
		}
		w.WriteHeader(trouble.status)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *davServer) arm(trouble davTrouble) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.trouble, s.moves = &trouble, 0
}

func (s *davServer) sent() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.moves
}

// A WebDAV server has many ways to leave a client in the dark, and a gateway in front of it has some
// more. rclone would send some of these requests again by itself, without a look.
func TestAnswerToARenameIsLostOverWebDAV(t *testing.T) {
	t.Parallel()
	e := start(t)
	type run struct {
		*attempt
		trouble davTrouble
		server  *davServer
		id      string
	}
	var all []run
	for _, trouble := range []davTrouble{
		{"no answer", 0, true, false},
		{"no request", 0, false, false},
		{"a gateway that has given up", http.StatusGatewayTimeout, true, false},
		{"a gateway that gives up too early", http.StatusGatewayTimeout, false, true},
		{"a bad gateway", http.StatusBadGateway, true, false},
		{"an error after the end", http.StatusInternalServerError, true, false},
		{"an answer with many parts", http.StatusMultiStatus, true, false},
		{"a lock", http.StatusLocked, false, false},
		{"too many requests", http.StatusTooManyRequests, false, false},
	} {
		servers := map[string]*davServer{}
		for _, a := range attempts(e, func(root string) *place {
			servers[root] = startDavServer(t, root)
			id := e.add("webdav", "", map[string]string{"url": servers[root].URL, "user": "me", "pass": "dav-pass-1"})
			return &place{engine: e, root: root, connection: id, remote: true, untidy: true}
		}) {
			r := run{attempt: a, trouble: trouble, server: servers[a.root]}
			r.server.arm(trouble)
			r.id = a.begin()
			all = append(all, r)
		}
	}
	defer func() { e.t = t }()
	for _, r := range all {
		t.Run(r.trouble.name+", "+r.name, func(t *testing.T) {
			e.t = t
			r.check(r.id)
			want := 2
			if r.trouble.done {
				want = 1
			}
			if got := r.server.sent(); got != want && !r.trouble.later {
				t.Errorf("the engine has sent %d requests, want %d", got, want)
			}
		})
	}
}
