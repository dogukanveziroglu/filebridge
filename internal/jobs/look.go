package jobs

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"hash/maphash"
	"iter"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	// mostFolders are in one transaction of a look, and lookSaves is how long the first of them waits for it at most.
	mostFolders, lookSaves = 200, time.Second
	// mostCrashes is after how many of them nobody reads a folder again.
	mostCrashes = 3
)

// mostNames is how many names wait in memory to be compared. With more of them, no other folder is begun. Tests change it.
var mostNames int64 = 50_000

// looking is what the looks of all runs share, such as how many lists are on their way to each server.
type looking struct {
	mu      sync.Mutex
	servers map[string]*listsAt
}

// listsAt are the lists of one server: how many are on their way, and those that wait for their turn.
type listsAt struct {
	busy    int
	waiting []listTurn
}

type listTurn struct {
	most  int // of all lists there, as its connection says it
	comes chan struct{}
}

// turn waits until a server takes one more list. done gives the place to the next one.
func (l *looking) turn(ctx context.Context, server string, most int) (done func(), err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	at := l.servers[server]
	if at == nil {
		if l.servers == nil {
			l.servers = map[string]*listsAt{}
		}
		at = &listsAt{}
		l.servers[server] = at
	}
	done = func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		at.busy--
		at.next()
		l.tidy(server, at)
	}
	mine := listTurn{max(1, most), make(chan struct{})}
	at.waiting = append(at.waiting, mine)
	at.next()
	l.mu.Unlock()
	select {
	case <-mine.comes:
	case <-ctx.Done():
	}
	l.mu.Lock()
	if ctx.Err() == nil {
		return done, nil
	}
	if i := slices.IndexFunc(at.waiting, func(t listTurn) bool { return t.comes == mine.comes }); i >= 0 {
		at.waiting = slices.Delete(at.waiting, i, i+1)
	} else {
		at.busy-- // its turn has come in the same moment
	}
	at.next()
	l.tidy(server, at)
	return nil, ctx.Err()
}

// tidy forgets a server that nobody asks any more.
func (l *looking) tidy(server string, at *listsAt) {
	if at.busy == 0 && len(at.waiting) == 0 && l.servers[server] == at {
		delete(l.servers, server)
	}
}

// next lets those begin for which there is room, in their order.
func (l *listsAt) next() {
	for len(l.waiting) > 0 && l.busy < l.waiting[0].most {
		l.busy++
		close(l.waiting[0].comes)
		l.waiting = l.waiting[1:]
	}
}

// look reads both sides, folder by folder from the top, and writes down what differs. See "How a look goes" in the design. Up to 200 folders are one
// transaction, never a part of one, together with runs.clocks and runs.numbers. So it goes on where it was. What settle finds then:
//
//   - A row in folders for each folder at one side or at both that somebody has to look into, read, or unread with the reason. Its column looked has
//     what no row in entries can say (Stays and Holds): that a rule leaves something out there, that somebody has left something there like this, and
//     that the list certainly lacks something. The last one is in why, too. There is no such row for a folder that nobody reads: one that is unsure,
//     and in one direction one that only B has, if it stays anyway or if A perhaps has it.
//   - No row in entries for what is as at the last run at both sides, nor for what is certainly the same without a line: two folders, two empty files,
//     two hashes that say so, or one size and exactly the same time, if a copy keeps it. Such a line is written with its folder.
//   - A row in entries for everything else that compare.Pairs returns, also for a folder, and always for one that only one side has: a, b, line, kind,
//     size and trace. The columns grp, step, side and choice are empty, choices is an empty list, and the state is open: only settle decides, because
//     nobody knows the clocks before. The row of a folder is in the folder above, and its key is the last part of folders.path. If a folder is
//     unread, that row is there too, and says at which side it is Unsure. If a side has several names that count as one, each has a row, all with one
//     key. A line for something that a rule leaves out has a row with nothing at both sides, for which Decide says StepForget.
//   - runs.numbers with Look, FactsA and FactsB, and runs.a_is and b_is as the sides are now. IgnoreCase in the facts is true also if nobody can say it,
//     so compare.Key of the two makes the keys of this run.
func (s *Service) look(ctx context.Context, run int64) error {
	defer s.reads(run, "", 0)
	c, err := s.newComparison(ctx, run)
	if err == nil {
		err = c.all(ctx)
	}
	return endOf(ctx, err)
}

// endOf returns the error of the context if that has ended: a transaction that is given up says something else.
func endOf(ctx context.Context, err error) error {
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// comparison is one call of look.
type comparison struct {
	*Service
	// Only the transactions change these two. The numbers and the clocks are those of the next one.
	run run
	job job
	// The rest is as it was at the beginning.
	at     [2]wire.Location // the roots
	called [2]string        // see named
	rules  compare.Rules    // without LeaveOut, which notes something for each folder, see ask
	names  [2]queue.Names
	// leavesOut also says which line of the job does it.
	leavesOut func(path string, isFolder bool) (compare.Out, int)
	most      int  // folders at the same time
	isFirst   bool // the job has had no run before
	// These change only while nobody reads a folder, see follows.
	now   [2]*identity // the sides at the last question
	other []string     // the keys of the places that other_side holds
	disks []string     // the keys of the places below the sides at which another disk is mounted, the longest first

	picked map[int64]bool // the folders that count as begun
	last   int64          // the last one of them

	mu    sync.Mutex
	ways  []*wayOfList // of the folders that somebody reads now, the oldest first
	roots [2]rootList
}

// wayOfList is how far the lists of a folder are.
type wayOfList struct {
	path string
	came [2]int64
}

func (c *comparison) isOneWay() bool {
	return c.run.jobAs.Mode == wire.ModeCopy || c.run.jobAs.Mode == wire.ModeMirror
}

// newComparison asks for the roots, also when a look goes on, because they can be gone by now.
func (s *Service) newComparison(ctx context.Context, n int64) (*comparison, error) {
	c := &comparison{Service: s, picked: map[int64]bool{}}
	var root []string // the state of the folder for the roots, if the look has begun before
	err := s.DB.Read(ctx, func(tx *sql.Tx) (err error) {
		if c.run, err = scanRun(tx.QueryRow("SELECT "+runColumns+" FROM runs WHERE n = ?", n)); err != nil {
			return err
		}
		if c.job, err = scanJob(tx.QueryRow("SELECT "+jobColumns+" FROM jobs WHERE n = ?", c.run.job)); err != nil {
			return err
		}
		if root, err = list(tx, scanOne[string], "SELECT state FROM folders WHERE run = ? AND depth = 0", n); err != nil {
			return err
		}
		hadRuns, err := isThere(tx, "SELECT 1 FROM runs WHERE job = ? AND n < ?", c.run.job, n)
		c.isFirst = !hadRuns
		return err
	})
	if err != nil {
		return nil, err
	}
	c.at = [2]wire.Location{c.job.a, c.job.b}
	c.called[0], c.called[1] = s.named(c.job.a, c.job.b)
	var is [2]*identity
	var facts [2]queue.Facts
	for i, at := range c.at {
		err := s.reach(ctx, n, at, func(ctx context.Context) (err error) {
			if _, err = s.Files.Folder(ctx, at); err != nil {
				return err
			}
			if is[i], err = s.identityOf(ctx, at); err != nil {
				return err
			}
			if facts[i], err = s.Files.Facts(ctx, at); err != nil {
				return err
			}
			c.names[i], err = s.Files.Names(ctx, at)
			return err
		})
		if isChanged := i == 1 || !c.isOneWay(); err == nil && isChanged && !facts[i].Writes { // it could when the job was made, or was not there to say it
			err = wire.Errorf(wire.CodeCannotWrite, "nothing can be written there")
		}
		if err != nil {
			return nil, c.about(ctx, i, err)
		}
		facts[i].IgnoreCase = ignoresCase(facts[i], c.names[i])
		_, most := s.Files.Lists(at)
		c.most = max(c.most, most, 1)
	}
	if len(root) == 0 {
		if err := c.begins(ctx, is, facts); err != nil {
			return nil, err
		}
	}
	c.now = [2]*identity{c.run.aIs, c.run.bIs} // so whatever has changed since is noticed before the first folder is read
	if c.run.clocks == nil {
		c.run.clocks = map[string]*clocks{}
	}
	if err := c.readsRules(); err != nil {
		return nil, err
	}
	if len(root) == 0 || root[0] == folderToRead {
		return c, nil // the roots are read first, and their lists say how they look
	}
	for i := range c.at {
		root, err := c.readsRoot(ctx, i)
		if err != nil {
			return nil, c.about(ctx, i, err)
		}
		c.setRoot(i, root)
	}
	return c, nil
}

// begins writes down the roots.
func (c *comparison) begins(ctx context.Context, is [2]*identity, facts [2]queue.Facts) error {
	c.run.aIs, c.run.bIs = is[0], is[1]
	c.run.numbers = numbers{Look: wire.LookProgress{FoldersKnown: 1}, FactsA: &facts[0], FactsB: &facts[1]}
	for _, line := range c.run.jobAs.LeaveOut {
		c.run.numbers.Look.LeftOut = append(c.run.numbers.Look.LeftOut, wire.LeftOut{Pattern: line})
	}
	return c.DB.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec("UPDATE runs SET a_is = ?, b_is = ?, numbers = ? WHERE n = ?", packNull(is[0]), packNull(is[1]), pack(c.run.numbers), c.run.n); err != nil {
			return err
		}
		_, err := insertFolder(tx, folder{run: c.run.n, aPath: &c.job.a.Path, bPath: &c.job.b.Path, state: folderToRead})
		return err
	})
}

// readsRules makes the rest of a comparison from the run as it was written down.
func (c *comparison) readsRules() error {
	a, b := c.run.numbers.FactsA, c.run.numbers.FactsB
	if a == nil || b == nil {
		return damaged(errors.New("a look has begun without its facts"))
	}
	var err error
	if c.leavesOut, err = compare.Which(c.run.jobAs.LeaveOut, c.run.jobAs.WithSystemFiles); err != nil {
		return err
	}
	c.rules = compare.Rules{Key: c.run.key(), Folders: a.Folders && b.Folders}
	c.knowsDisks()
	return nil
}

// knowsDisks finds the places at which a disk matters.
func (c *comparison) knowsDisks() {
	c.other, c.disks = c.job.otherSides(c.run), nil
	for _, is := range []*identity{c.run.aIs, c.run.bIs} {
		for _, disk := range is.Disks {
			if disk.Inside != "" {
				c.disks = append(c.disks, keyOfPath(c.rules.Key, disk.Inside))
			}
		}
	}
	slices.SortFunc(c.disks, func(a, b string) int { return cmp.Or(cmp.Compare(len(b), len(a)), cmp.Compare(a, b)) })
	c.disks = slices.Compact(c.disks)
}

func (s *Service) identityOf(ctx context.Context, at wire.Location) (*identity, error) {
	disks, err := s.Files.Disks(ctx, at)
	if err != nil {
		return nil, err
	}
	user, err := s.Files.User(at)
	return &identity{User: user, Disks: disks}, err
}

// sidesNow asks by what the two sides are known. It reads tables of this computer, and asks no disk and no server.
func (c *comparison) sidesNow(ctx context.Context) (now [2]*identity, err error) {
	for i, at := range c.at {
		err := c.reach(ctx, c.run.n, at, func(ctx context.Context) (err error) {
			now[i], err = c.identityOf(ctx, at)
			return err
		})
		if err != nil {
			return now, c.about(ctx, i, err)
		}
	}
	return now, nil
}

// follows finds out what disks have come or gone since the last question. In the place of a disk is an empty folder, and all that was there would count as
// gone. So the lists of one folder and of those in it have to be from one disk, and the run has to know which one that was:
//
//   - If nothing below its place is written down yet, the run knows the new one from now on, and all lists from there that have come already are made
//     again. Some disks are only mounted when somebody looks for them. In its first run, the job knows the sides from this look, so it gets to know that
//     disk, too: nobody could say that it is another one than at the last run.
//   - If all of it is written down, the plan is right, and whoever begins the work asks once more.
//   - Otherwise a part would be from each. That is an error, as another disk with a root is, and another user.
//
// It returns the keys of the places whose lists have to be made again. Nobody may read a folder meanwhile.
func (c *comparison) follows(ctx context.Context) (again []string, err error) {
	now, err := c.sidesNow(ctx)
	if err != nil {
		return nil, err
	}
	for i, is := range []**identity{&c.run.aIs, &c.run.bIs} {
		for _, place := range c.now[i].others(now[i]) {
			switch {
			case c.now[i].User != now[i].User:
				return nil, wire.Errorf(wire.CodeChanged, "the user name for %s has changed since the comparison has begun; compare again", c.called[i])
			case place == "":
				return nil, wire.Errorf(wire.CodeChanged, "%s is on another disk than when the comparison began; compare again", c.called[i])
			}
			var isWritten, isOpen bool
			key := keyOfPath(c.rules.Key, place)
			err := c.DB.Read(ctx, func(tx *sql.Tx) error {
				const query = "SELECT coalesce(max(state <> 'to_read'), 0), coalesce(max(state = 'to_read'), 0) FROM folders WHERE run = ? AND "
				return tx.QueryRow(query+below("path"), append([]any{c.run.n}, belowArgs(key)...)...).Scan(&isWritten, &isOpen)
			})
			switch {
			case err != nil:
				return nil, err
			case isWritten && isOpen:
				return nil, wire.Errorf(wire.CodeChanged, "a disk in %s was connected or taken away during the comparison, at %q; compare again", c.called[i], place)
			case !isWritten:
				*is, again = (*is).with(now[i], place), append(again, key)
			}
		}
	}
	if c.now = now; len(again) == 0 {
		return nil, nil
	}
	learns := c.isFirst && c.job.aIs != nil && c.job.bIs != nil
	if learns {
		c.job.aIs, c.job.bIs = c.run.aIs, c.run.bIs
	}
	c.knowsDisks()
	return again, c.DB.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE runs SET a_is = ?, b_is = ? WHERE n = ?", packNull(c.run.aIs), packNull(c.run.bIs), c.run.n)
		if err == nil && learns {
			_, err = tx.Exec("UPDATE jobs SET a_is = ?, b_is = ? WHERE n = ?", packNull(c.job.aIs), packNull(c.job.bIs), c.job.n)
		}
		return err
	})
}

// with returns the identity with what another one has at one place.
func (i *identity) with(now *identity, place string) *identity {
	isThere := func(is bool) func(d queue.Disk) bool {
		return func(d queue.Disk) bool { return (d.Inside == place) == is }
	}
	return &identity{User: i.User, Disks: append(slices.DeleteFunc(slices.Clone(i.Disks), isThere(true)), slices.DeleteFunc(slices.Clone(now.Disks), isThere(false))...)}
}

// about names the side in an error that ends the look. An error of the context stays as it is.
func (c *comparison) about(ctx context.Context, side int, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if e, ok := errors.AsType[*wire.Error](err); ok {
		return e.WithMessage(c.called[side] + ": " + e.Message)
	}
	return err
}

// all reads what is left to read.
func (c *comparison) all(ctx context.Context) (err error) {
	ctx, stop := context.WithCancel(ctx)
	results, busy := make(chan *readFolder), 0
	defer func() {
		stop()
		for ; busy > 0; busy-- {
			c.ends((<-results).way) // a server can go on with a list and bring more names, and nobody may take that for a look
		}
		c.givesBack(ctx)
	}()
	if err := c.readsSuspects(ctx); err != nil {
		return err
	}
	var next []folder
	var done []*readFolder
	came, first := int64(0), time.Time{}
	comes := func(r *readFolder) error {
		busy--
		c.ends(r.way)
		if len(done) == 0 {
			first = time.Now()
		}
		done, came = append(done, r), came+c.cameOn(r.way)
		return r.err
	}
	for {
		for ; busy < c.most && len(next) > 0 && !c.isFull(); busy++ {
			f, way := next[0], c.starts(next[0])
			next = next[1:]
			go func() { results <- c.read(ctx, f, way) }()
		}
		if len(next) == 0 && (busy == 0 || len(done) > 0) || len(done) >= mostFolders || came > mostNames || len(done) > 0 && time.Since(first) >= lookSaves {
			// The question comes after the lists, so the disk of each one was there when it was made, or has come since.
			again, err := c.asksAround(ctx, func() error {
				for busy > 0 {
					if err := comes(<-results); err != nil {
						return err
					}
				}
				return nil
			})
			if err != nil {
				return err
			}
			for i := len(done) - 1; i >= 0 && len(again) > 0; i-- {
				if isAtOrBelow(done[i].path, again) {
					next, done = append([]folder{done[i].folder}, next...), slices.Delete(done, i, i+1)
				}
			}
			found, err := c.save(ctx, done, mostFolders-len(next))
			if err != nil {
				return err
			}
			if len(found) == 0 && len(done) == 0 && busy == 0 && len(next) == 0 {
				return nil
			}
			next, done, came = append(next, found...), nil, 0
			continue
		}
		var saves <-chan time.Time
		if len(done) > 0 {
			saves = time.After(lookSaves - time.Since(first))
		}
		select {
		case r := <-results:
			if err := comes(r); err != nil {
				return err
			}
		case <-saves:
		}
	}
}

// asksAround is follows for the usual case, in which nothing has changed. Otherwise it waits first until nobody reads any more.
func (c *comparison) asksAround(ctx context.Context, waits func() error) (again []string, err error) {
	now, err := c.sidesNow(ctx)
	if err != nil || len(c.now[0].others(now[0]))+len(c.now[1].others(now[1])) == 0 {
		return nil, err
	}
	if err := waits(); err != nil {
		return nil, err
	}
	return c.follows(ctx)
}

// readsSuspects reads the folders that count as begun although the engine has ended: it may have crashed because of one of them. So each is read with
// nothing beside it, and only the right one gets to mostCrashes.
func (c *comparison) readsSuspects(ctx context.Context) error {
	var suspects []folder
	err := c.DB.Read(ctx, func(tx *sql.Tx) (err error) {
		suspects, err = list(tx, scanFolder, "SELECT "+folderColumns+" FROM folders WHERE run = ? AND state = 'to_read' AND starts > 0 ORDER BY n", c.run.n)
		return err
	})
	for _, f := range suspects {
		if err != nil {
			return err
		}
		if f.starts >= mostCrashes {
			why := fmt.Sprintf("filebridge has ended %d times while it was read", f.starts)
			if f.above == 0 {
				return wire.Errorf(wire.CodeInternal, "the two folders cannot be compared: %s", why)
			}
			_, err = c.save(ctx, []*readFolder{{folder: f, unread: [2]string{why, why}}}, 0)
			continue
		}
		c.picked[f.n] = true
		if err = c.DB.Write(ctx, func(tx *sql.Tx) error { return countStart(tx, f, 1) }); err != nil {
			return err
		}
		way := c.starts(f)
		r := c.read(ctx, f, way)
		c.ends(way)
		if r.err != nil {
			return r.err
		}
		var again []string
		if again, err = c.asksAround(ctx, func() error { return nil }); err == nil && !isAtOrBelow(f.path, again) { // or it is read once more, with the others
			_, err = c.save(ctx, []*readFolder{r}, 0)
		}
	}
	return err
}

// countStart counts that a folder is about to be read, or with -1 that it was not after all.
func countStart(tx *sql.Tx, f folder, by int) error {
	_, err := tx.Exec("UPDATE folders SET starts = starts + ? WHERE n = ? AND state = 'to_read'", by, f.n)
	return err
}

// givesBack is for an end in good order: nobody has crashed in the folders that were begun.
func (c *comparison) givesBack(ctx context.Context) {
	if len(c.picked) == 0 {
		return
	}
	err := c.DB.Write(context.WithoutCancel(ctx), func(tx *sql.Tx) error {
		for n := range c.picked {
			if err := countStart(tx, folder{n: n}, -1); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		c.Logger.Warn("a comparison could not write down that it has ended in good order", "run", c.run.id, "error", err)
	}
}

// starts and ends are around the reading of a folder.
func (c *comparison) starts(f folder) *wayOfList {
	way := &wayOfList{path: cmp.Or(c.relative(f), "/")}
	c.mu.Lock()
	c.ways = append(c.ways, way)
	c.mu.Unlock()
	c.tells()
	return way
}

func (c *comparison) ends(way *wayOfList) {
	c.mu.Lock()
	c.ways = slices.DeleteFunc(c.ways, func(w *wayOfList) bool { return w == way })
	c.mu.Unlock()
	c.tells()
}

// tells says which folder takes longest at the moment.
func (c *comparison) tells() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.ways) == 0 {
		c.reads(c.run.n, "", 0)
		return
	}
	c.reads(c.run.n, c.ways[0].path, c.ways[0].came[0]+c.ways[0].came[1])
}

// cameOn is how many names a folder has brought so far.
func (c *comparison) cameOn(way *wayOfList) int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return way.came[0] + way.came[1]
}

func (c *comparison) isFull() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.ContainsFunc(c.ways, func(w *wayOfList) bool { return w.came[0]+w.came[1] > mostNames })
}

// relative returns the path of a folder from the sides, with the names of A where A has it.
func (c *comparison) relative(f folder) string {
	if f.aPath != nil {
		return fromRoot(c.at[0].Path, *f.aPath)
	}
	return fromRoot(c.at[1].Path, *f.bPath)
}

// list asks for one folder of a side, when it is its turn at the server.
func (c *comparison) list(ctx context.Context, side int, path string, said func(soFar int64)) (l wire.Listing, err error) {
	at := wire.Location{Connection: c.at[side].Connection, Path: path}
	err = c.reach(ctx, c.run.n, at, func(ctx context.Context) error {
		server, most := c.Files.Lists(at)
		done, err := c.looking.turn(ctx, server, most)
		if err != nil {
			return err
		}
		defer done()
		l, err = c.Files.List(queue.WithNews(ctx, said), at)
		return err
	})
	return l, err
}

// readFolder is a folder with what both sides have said about it.
type readFolder struct {
	folder
	way    *wayOfList
	err    error     // ends the look
	unread [2]string // why it cannot be read, by side
	listed [2]*compare.Listed
	lines  map[string]compare.Line // of the memory, as far as they count. A pair that has come takes its line away
	pairs  iter.Seq[compare.Pair]
	outs   map[string]leftOut // by outKey
}

// leftOut is why something in a folder is not compared.
type leftOut struct {
	out  compare.Out
	line int // of the job, or -1
}

func outKey(path string, isFolder bool) string {
	if isFolder {
		return path + "/"
	}
	return path
}

func (r *readFolder) isUnread() bool { return r.unread != [2]string{} }

// read asks both sides for a folder, and finds out everything about it for which somebody has to be asked. It writes nothing.
func (c *comparison) read(ctx context.Context, f folder, way *wayOfList) *readFolder {
	r := &readFolder{folder: f, way: way}
	r.err = r.ask(ctx, c)
	return r
}

func (r *readFolder) ask(ctx context.Context, c *comparison) error {
	var lists [2]*wire.Listing
	var errs [2]error
	var both sync.WaitGroup
	for i, side := range lookSides {
		path := r.at(side)
		if path == nil {
			continue
		}
		both.Go(func() {
			l, err := c.list(ctx, i, *path, func(soFar int64) { c.said(r.way, i, soFar) })
			lists[i], errs[i] = &l, err
			if err == nil {
				c.said(r.way, i, int64(len(l.Entries)))
			}
		})
	}
	both.Wait()
	for i, err := range errs {
		if err == nil {
			continue
		}
		if ctx.Err() != nil || r.above == 0 || !isAboutAFolder(err) {
			return c.about(ctx, i, err)
		}
		r.unread[i] = "it cannot be read: " + textOf(err)
	}
	for i, l := range lists {
		if l == nil || errs[i] != nil {
			continue
		}
		print := new(names.PrintOf(l.Entries))
		if i == 0 {
			r.aPrint = print
		} else {
			r.bPrint = print
		}
		if err := r.isElsewhere(ctx, c, i, *l); err != nil {
			return err
		}
	}
	if r.isUnread() {
		return nil
	}
	for i, l := range lists {
		var err error
		if r.listed[i], err = r.lists(ctx, c, i, l); err != nil {
			return err
		}
	}
	r.refuses(c)
	if !isAtOrBelow(r.path, c.other) {
		if err := c.DB.Read(ctx, func(tx *sql.Tx) (err error) {
			r.lines, err = readLines(tx, c.job.n, r.path, c.rules.Key)
			return err
		}); err != nil {
			return err
		}
	}
	rules := c.rules
	rules.LeaveOut = func(path string, isFolder bool) compare.Out {
		out, line := c.leavesOut(path, isFolder)
		if out != compare.In {
			if r.outs == nil {
				r.outs = map[string]leftOut{}
			}
			r.outs[outKey(path, isFolder)] = leftOut{out, line}
		}
		return out
	}
	if len(c.other) > 0 { // the place itself is in a folder that counts, and the disk with that is still the one that the job knows
		maps.DeleteFunc(r.lines, func(key string, _ compare.Line) bool { return isAtOrBelow(joined(r.path, key), c.other) })
	}
	r.pairs = compare.Pairs(compare.Folder{Path: c.relative(r.folder), A: r.listed[0], B: r.listed[1], Lines: r.lines, Rules: rules})
	if c.cameOn(r.way) <= mostNames {
		r.pairs = slices.Values(slices.Collect(r.pairs)) // so the transaction has less to do
	}
	return nil
}

func (c *comparison) said(way *wayOfList, side int, soFar int64) {
	c.mu.Lock()
	way.came[side] = soFar
	c.mu.Unlock()
	c.tells()
	c.news(c.run.n)
}

// isAboutAFolder reports whether an error says something about one folder, and not about its whole side: then only this one stays as it is.
func isAboutAFolder(err error) bool {
	switch wire.CodeOf(err) {
	case wire.CodePathNotFound, wire.CodeNotAFolder, wire.CodeRemoteDenied, wire.CodeRemoteError, wire.CodeRemoteTimeout, wire.CodeBadRequest:
		return true
	}
	return false
}

func textOf(err error) string {
	if e, ok := errors.AsType[*wire.Error](err); ok {
		return e.Message
	}
	return err.Error()
}

// isElsewhere finds out whether a folder is only another way to a place that is compared already: to one above it, or to the other side. Nobody may read
// or delete anything through it.
func (r *readFolder) isElsewhere(ctx context.Context, c *comparison, side int, l wire.Listing) error {
	if r.above == 0 || len(l.Entries) == 0 {
		return nil
	}
	at := wire.Location{Connection: c.at[side].Connection, Path: *r.at(lookSides[side])}
	if !c.Files.IsLocal(at) && slices.ContainsFunc(l.Entries, func(e wire.Entry) bool { return e.Kind == wire.Folder }) { // here, a list shows what is a link
		way, err := r.wayUp(ctx, c, side)
		if err != nil {
			return err
		}
		if names.LeadsBack(l.Entries, l.FollowsLinks, slices.Values(way)) > 0 {
			r.unread[side] = "it seems to be a link that leads back to a folder above it"
			return nil
		}
	}
	is, err := c.isOtherSide(ctx, side, at.Path, l.Entries)
	if is == isOther && side == 0 && c.isOneWay() {
		// It is not enough to leave this folder out: what seems to be only in the target is in the original, too, and would be deleted in both. See areApart.
		return wire.Errorf(wire.CodeBadRequest, "%s seems to be the folder “%s” in %s, so whatever a run deletes or replaces there would be gone from the original; choose another folder",
			c.called[1], r.pathOf(c.job), c.called[0])
	}
	switch is {
	case isOther:
		r.unread[side] = "it seems to be " + c.called[1-side] + " itself, by another way"
	case isUntold:
		r.unread[side] = "it can be " + c.called[1-side] + " itself, by another way, and nobody can tell as long as what is in that cannot be read"
	}
	return err
}

// wayUp goes up from a folder at one side, see names.LeadsBack.
func (r *readFolder) wayUp(ctx context.Context, c *comparison, side int) (way []names.Step, err error) {
	err = c.DB.Read(ctx, func(tx *sql.Tx) error {
		for f := r.folder; f.above != 0; {
			above, err := scanFolder(tx.QueryRow("SELECT "+folderColumns+" FROM folders WHERE n = ?", f.above))
			if err != nil {
				return err
			}
			print, when := above.aPrint, f.aTime
			if side == 1 {
				print, when = above.bPrint, f.bTime
			}
			_, name := lastOfPath(*f.at(lookSides[side]))
			step := names.Step{Below: wire.Entry{Name: name, Kind: wire.Folder}, Print: func() names.Print {
				if print == nil {
					return names.Print{}
				}
				return *print
			}}
			if when != nil {
				step.Below.MTime = &when.Time
			}
			way, f = append(way, step), above
		}
		return nil
	})
	return way, err
}

// rootList is what a list shows, in the order of the names: of each one its kind, its size, and its time in whole seconds, because another way to the
// same files can show that less exactly. A copy of a root has other times for the folders in it. Names are only fingerprints here, because a root can have
// 300,000 of them.
type rootList []listedName

type listedName struct {
	name, shows uint64 // shows is never 0
	isTelling   bool   // a folder without a time says nothing but its name
}

var listSeed = maphash.MakeSeed()

// isTimeless reports whether only one of the two sides shows times in its lists: many FTP servers do not. Then those of the other one do not count here, or the
// same folder would never look the same.
func (c *comparison) isTimeless() bool {
	return (c.run.numbers.FactsA.Sees == "time") != (c.run.numbers.FactsB.Sees == "time")
}

// counted leaves out what a server or a computer makes by itself, such as "@eaDir", "#recycle" and ".DS_Store": one way to a folder can show it, and another one
// hide it.
func counted(entries []wire.Entry) []wire.Entry {
	return slices.DeleteFunc(slices.Clone(entries), func(e wire.Entry) bool {
		return strings.HasPrefix(e.Name, "@") || strings.HasPrefix(e.Name, "#") || isOfASystem(e.Name, e.Kind == wire.Folder) != compare.In
	})
}

var isOfASystem, _ = compare.Patterns(nil, false)

func (c *comparison) rootListOf(entries []wire.Entry) rootList {
	entries = counted(entries)
	l := make(rootList, len(entries))
	for i, e := range entries {
		size, at := int64(-1), "no time"
		if e.Size != nil {
			size = *e.Size
		}
		if e.MTime != nil && !c.isTimeless() {
			at = strconv.FormatInt(e.MTime.Unix(), 10)
		}
		l[i] = listedName{maphash.String(listSeed, c.rules.Key(e.Name)), maphash.String(listSeed, fmt.Sprintf("%s %d %s", e.Kind, size, at)) | 1, e.Kind != wire.Folder || e.MTime != nil && !c.isTimeless()}
	}
	slices.SortFunc(l, func(a, b listedName) int { return cmp.Or(cmp.Compare(a.name, b.name), cmp.Compare(a.shows, b.shows)) })
	return slices.CompactFunc(l, func(a, b listedName) bool { return a.name == b.name })
}

// isLike reports whether two lists can be of one folder in which somebody works: all names are the same, or half of them and something with a size or a
// time.
func (l rootList) isLike(other rootList) bool {
	both, telling, same := 0, 0, 0
	for i, j := 0, 0; i < len(l) && j < len(other); {
		switch a, b := l[i], other[j]; {
		case a.name < b.name:
			i++
		case a.name > b.name:
			j++
		default:
			i, j, both = i+1, j+1, both+1
			if a.isTelling || b.isTelling {
				if telling++; a.shows == b.shows {
					same++
				}
			}
		}
	}
	most := max(len(l), len(other))
	return both == most || both*2 >= most && (same > 0 || telling == 0)
}

// isSameAs reports whether a folder, read before and after a root, shows the same as that. What has changed between the two says nothing.
func (l rootList) isSameAs(root, later rootList) bool {
	seen := make(map[uint64][3]uint64, len(root))
	for i, one := range [3]rootList{l, root, later} {
		for _, n := range one {
			shows := seen[n.name]
			shows[i] = n.shows
			seen[n.name] = shows
		}
	}
	for _, shows := range seen {
		if shows[0] == shows[2] && shows[0] != shows[1] {
			return false
		}
	}
	return true
}

// readsRoot asks for the root of a side to know how it looks now.
func (c *comparison) readsRoot(ctx context.Context, side int) (rootList, error) {
	l, err := c.list(ctx, side, c.at[side].Path, func(int64) {})
	return c.rootListOf(l.Entries), err
}

// setRoot is for the first list of a root, which is older than that of every folder below.
func (c *comparison) setRoot(side int, root rootList) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.roots[side] = root
}

// sameness is whether a folder is the other side.
type sameness int

const (
	isAnother sameness = iota
	// isUntold: nobody can tell, because the target does not show what is in it. So nothing of that is deleted there, and it is enough to leave the folder alone.
	isUntold
	isOther // or nobody can tell, and something could be deleted
)

// isOtherSide says whether the list of a folder at one side is that of the root of the other one. Somebody can have added, taken away or changed
// something there since the look has begun, and a log can grow with every second. So if the two are alike, the root is read once more, and then the folder.
func (c *comparison) isOtherSide(ctx context.Context, side int, path string, entries []wire.Entry) (sameness, error) {
	c.mu.Lock()
	then := c.roots[1-side]
	c.mu.Unlock()
	if entries = counted(entries); len(entries) == 0 || len(then)*2 < len(entries) || len(entries)*2 < len(then) {
		return isAnother, nil // nearly always
	}
	mine := c.rootListOf(entries)
	if slices.Equal(mine, then) {
		return c.isSameBelow(ctx, side, path, entries)
	}
	for tries := 0; tries < 3 && mine.isLike(then); tries++ {
		now, err := c.readsRoot(ctx, 1-side)
		if err != nil {
			return c.isPerhaps(ctx, 1-side, err)
		}
		if slices.Equal(then, now) {
			break // nobody works there, and the list of the folder is from between the two
		}
		l, err := c.list(ctx, side, path, func(int64) {})
		if err != nil {
			return c.isPerhaps(ctx, side, err)
		}
		later := c.rootListOf(l.Entries)
		if mine.isSameAs(now, later) {
			return c.isSameBelow(ctx, side, path, counted(l.Entries))
		}
		mine, then = later, now
	}
	return isAnother, nil
}

// isPerhaps is for a question that cannot be answered any more: then the folder counts as the other side, because a file could be lost otherwise.
func (c *comparison) isPerhaps(ctx context.Context, side int, err error) (sameness, error) {
	if ctx.Err() != nil || !isAboutAFolder(err) {
		return isAnother, c.about(ctx, side, err)
	}
	return isOther, nil
}

// mostAlike is how many folders are read at both places to find out whether they are one. Without times, enoughSizes files with something in them have to be
// the same in both: one "index.html" with 28 bytes is in many folders.
const mostAlike, enoughSizes = 20, 3

// isSameBelow has the last word if a folder and the root of the other side have the same list. If that has only folders, and the server shows no times of
// them, the names alone prove nothing: "2025" and "2026" can be in many folders. So it goes down until a file or a time says more. Folders without any
// file are not worth it.
func (c *comparison) isSameBelow(ctx context.Context, side int, path string, entries []wire.Entry) (sameness, error) {
	type pair struct {
		here, there string
		entries     []wire.Entry
	}
	sizes, is := 0, isAnother
	for todo, asked := []pair{{path, c.at[1-side].Path, entries}}, 0; len(todo) > 0; todo = todo[1:] {
		for _, e := range todo[0].entries {
			switch {
			case !c.isTimeless() && (e.Kind != wire.Folder || e.MTime != nil):
				return isOther, nil
			case e.Kind != wire.Folder && e.Size != nil && *e.Size > 0:
				sizes++
			}
		}
		if sizes >= enoughSizes {
			return isOther, nil
		}
		for _, e := range todo[0].entries {
			if e.Kind != wire.Folder {
				continue
			}
			if asked++; asked > mostAlike {
				return isOther, nil
			}
			next := pair{here: joined(todo[0].here, e.Name), there: joined(todo[0].there, e.Name)}
			here, err := c.list(ctx, side, next.here, func(int64) {})
			if err != nil {
				return c.isPerhaps(ctx, side, err)
			}
			there, err := c.list(ctx, 1-side, next.there, func(int64) {})
			if err != nil {
				if perhaps, err := c.isPerhaps(ctx, 1-side, err); err != nil || side != 0 {
					return perhaps, err
				}
				is = isUntold // unless another folder says more
				continue
			}
			if !slices.Equal(c.rootListOf(here.Entries), c.rootListOf(there.Entries)) {
				return isAnother, nil
			}
			next.entries = counted(here.Entries)
			todo = append(todo, next)
		}
	}
	return is, nil
}

// lists turns a list into what it proves. l is nil if the side does not have the folder.
func (r *readFolder) lists(ctx context.Context, c *comparison, side int, l *wire.Listing) (*compare.Listed, error) {
	if l == nil {
		isAbsent, err := r.isOnlyAbsent(ctx, c, side)
		if err != nil || !isAbsent {
			return nil, err
		}
		return &compare.Listed{}, nil
	}
	if r.above == 0 {
		c.setRoot(side, c.rootListOf(l.Entries))
	}
	facts := [2]*queue.Facts{c.run.numbers.FactsA, c.run.numbers.FactsB}[side]
	is := &compare.Listed{Entries: l.Entries, Unsure: map[string]string{}, Lost: l.Lost,
		Proves: facts.Proves && l.Lost == "" && l.Next == nil && (l.Complete || len(l.Dead) > 0)}
	for _, name := range l.Dead {
		is.Unsure[name] = "it is a link that leads nowhere, or neither a file nor a folder"
	}
	if len(l.Entries) == 0 {
		return is, nil
	}
	all := make([]string, len(l.Entries))
	for i, e := range l.Entries {
		all[i] = e.Name
	}
	at := wire.Location{Connection: c.at[side].Connection, Path: *r.at(lookSides[side])}
	var out map[string]string
	err := c.reach(ctx, c.run.n, at, func(ctx context.Context) (err error) {
		out, err = c.Files.KeepsOut(ctx, at, all)
		return err
	})
	if err != nil {
		return nil, c.about(ctx, side, err)
	}
	for name, why := range out {
		is.Unsure[name] = cmp.Or(why, "filebridge does not read it")
	}
	return is, nil
}

// isOnlyAbsent reports whether a side that is not known to have the folder can have it all the same, because no list proves the opposite. The row of the
// folder says so.
func (r *readFolder) isOnlyAbsent(ctx context.Context, c *comparison, side int) (is bool, err error) {
	_, key := lastOfPath(r.path)
	err = c.DB.Read(ctx, func(tx *sql.Tx) error {
		all, err := list(tx, scanEntry, "SELECT "+entryColumns+" FROM entries WHERE folder = ? AND key = ?", r.above, key)
		if err != nil {
			return err
		}
		is = len(all) == 0 || all[0].on(lookSides[side]).State == compare.Absent
		return nil
	})
	return is, err
}

// refusedName begins the reason of a name that the other side cannot have.
const refusedName = "the other side "

// refuses finds the names that the other side can not have, if they would have to go there. They stay as they are, with that reason.
func (r *readFolder) refuses(c *comparison) {
	for i, l := range r.listed {
		if l == nil || i == 1 && c.isOneWay() {
			continue
		}
		there, rules := map[string]bool(nil), c.names[1-i]
		for _, e := range l.Entries {
			why := ""
			switch {
			case e.Kind != wire.File && e.Kind != wire.Folder || l.Unsure[e.Name] != "":
				continue
			case rules.Longest > 0 && len(e.Name) > rules.Longest:
				why = fmt.Sprintf(refusedName+"cannot have a name with more than %d bytes, and this one has %d", rules.Longest, len(e.Name))
			case rules.ShortNames && names.IsDevice(e.Name):
				why = refusedName + "is on a disk of Windows, which keeps this name for a device"
			default:
				continue
			}
			if there == nil {
				there = map[string]bool{}
				if other := r.listed[1-i]; other != nil {
					for _, e := range other.Entries {
						there[c.rules.Key(e.Name)] = true
					}
				}
			}
			if !there[c.rules.Key(e.Name)] {
				l.Unsure[e.Name] = why
			}
		}
	}
}

// save writes down some folders in one transaction, and returns up to room others that count as begun from then on.
func (c *comparison) save(ctx context.Context, done []*readFolder, room int) (next []folder, err error) {
	err = c.DB.Write(ctx, func(tx *sql.Tx) error {
		if len(done) > 0 {
			insert, err := tx.Prepare(insertEntry)
			if err != nil {
				return err
			}
			defer insert.Close()
			for _, r := range done {
				if err := r.save(tx, insert, c); err != nil {
					return err
				}
			}
			if _, err := tx.Exec("UPDATE runs SET clocks = ?, numbers = ? WHERE n = ?", pack(c.run.clocks), pack(c.run.numbers), c.run.n); err != nil {
				return err
			}
		}
		if room <= 0 {
			return nil
		}
		next, err = list(tx, scanFolder, "SELECT "+folderColumns+" FROM folders WHERE run = ? AND state = 'to_read' AND n > ? ORDER BY n LIMIT ?", c.run.n, c.last, room)
		for _, f := range next {
			if err == nil {
				err = countStart(tx, f, 1)
			}
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	for _, r := range done {
		delete(c.picked, r.n)
	}
	for _, f := range next {
		c.picked[f.n], c.last = true, f.n
	}
	if len(done) > 0 {
		c.news(c.run.n)
	}
	return next, nil
}

// save writes down one folder with everything that is in it.
func (r *readFolder) save(tx *sql.Tx, insert *sql.Stmt, c *comparison) error {
	look := &c.run.numbers.Look
	look.Folders++
	if r.isUnread() {
		all := compare.Inside{StaysA: true, StaysB: true, HoldsA: true, HoldsB: true}
		if _, err := tx.Exec("UPDATE folders SET state = 'unread', why = ?, looked = ? WHERE n = ?", cmp.Or(r.unread[0], r.unread[1]), packInside(all), r.n); err != nil {
			return err
		}
		return r.isUnsure(tx, insert, c)
	}
	r.looked, r.state = compare.Inside{}, folderRead
	isOther := isAtOrBelow(r.path, c.other)
	lines := map[string]compare.Line{}
	for p := range r.pairs {
		delete(r.lines, p.Key)
		c.counts(r, p)
		e := entry{run: c.run.n, folder: r.n, key: p.Key, a: p.A, b: p.B, line: p.Line, state: entryOpen}
		switch c.judges(p) {
		case lookRow:
			if err := r.saveRows(insert, c, e); err != nil {
				return err
			}
		case lookLine:
			if e.a.Entry.Kind == wire.File {
				look.Equal++
			}
			if !isOther && !isAtOrBelow(joined(r.path, p.Key), c.other) {
				lines[p.Key] = e.lineOf()
			}
		case lookSame:
			if p.Line != nil && p.Line.Left {
				r.holds(0, p.A.Entry != nil)
				r.holds(1, p.B.Entry != nil)
			} else if p.A.Entry.Kind == wire.File {
				look.Equal++
			}
		}
		if err := r.saveBelow(tx, c, p); err != nil {
			return err
		}
	}
	for key, line := range r.lines { // these have not come, so a rule leaves them out
		e := entry{run: c.run.n, folder: r.n, key: key, line: &line, state: entryOpen}
		if err := r.saveRows(insert, c, e); err != nil {
			return err
		}
	}
	counted := map[string]bool{}
	for i, l := range r.listed {
		if l == nil {
			continue
		}
		if l.Lost != "" {
			r.holds(i, true)
			r.why = fmt.Sprintf("its list in %s is not complete: %s", c.called[i], l.Lost)
		}
		if len(r.outs) == 0 {
			continue
		}
		rel := c.relative(r.folder)
		for _, e := range l.Entries {
			why, isOut := r.outs[outKey(joined(rel, e.Name), e.Kind == wire.Folder)]
			if !isOut {
				continue
			}
			r.holds(i, why.out == compare.Holds)
			if why.out == compare.GoesAlong && e.Kind != wire.Folder { // our own trash is no file
				*[]*int64{&r.alongA, &r.alongB}[i]++
			}
			// One name at both sides is one.
			if key := outKey(c.rules.Key(e.Name), e.Kind == wire.Folder); why.line >= 0 && !counted[key] {
				counted[key] = true
				look.LeftOut[why.line].Names++
			}
		}
		for name := range l.Unsure {
			r.holds(i, r.outs[joined(rel, name)].out == compare.Holds)
		}
	}
	look.FilesA += r.filesA
	look.FilesB += r.filesB
	if len(lines) > 0 {
		if err := c.addLines(tx, r.path, lines); err != nil {
			return err
		}
	}
	_, err := tx.Exec("UPDATE folders SET state = ?, why = ?, looked = ?, a_print = ?, b_print = ?, files_a = ?, files_b = ?, along_a = ?, along_b = ? WHERE n = ?",
		r.state, r.why, packInside(r.looked), packPrint(r.aPrint), packPrint(r.bPrint), r.filesA, r.filesB, r.alongA, r.alongB, r.n)
	return err
}

// holds notes that something at a side stays there, and that the folder around it has to stay for it.
func (r *readFolder) holds(side int, is bool) {
	switch {
	case !is:
	case side == 0:
		r.looked.StaysA, r.looked.HoldsA = true, true
	default:
		r.looked.StaysB, r.looked.HoldsB = true, true
	}
}

// addLines writes the lines of what is certainly the same. They are read again, because somebody may have asked to forget some meanwhile.
func (c *comparison) addLines(tx *sql.Tx, folder string, more map[string]compare.Line) error {
	lines, err := readLines(tx, c.job.n, folder, c.rules.Key)
	if err != nil {
		return err
	}
	if lines == nil {
		lines = more
	}
	maps.Copy(lines, more)
	if err := writeLines(tx, c.job.n, folder, lines); err != nil {
		return err
	}
	return c.job.knows(tx, c.run)
}

// counts notes the files of a pair for the numbers and the clocks.
func (c *comparison) counts(r *readFolder, p compare.Pair) {
	look := &c.run.numbers.Look
	for i, f := range []compare.Found{p.A, p.B} {
		files, newest := &r.filesA, &look.NewestA
		if i == 1 {
			files, newest = &r.filesB, &look.NewestB
		}
		count := func(e *compare.Saved) {
			if e == nil || e.Kind != wire.File {
				return
			}
			*files++
			// The JSON of a time has no year with five digits.
			if e.Time != nil && e.Time.Year() >= 1 && e.Time.Year() <= 9999 && (*newest == nil || e.Time.After(**newest)) {
				*newest = new(e.Time.UTC())
			}
		}
		count(f.Entry)
		for _, e := range f.Others {
			count(&e)
		}
	}
	if p.A.State == compare.Unsure || p.B.State == compare.Unsure {
		return
	}
	disk := ""
	if i := slices.IndexFunc(c.disks, func(disk string) bool { return isAtOrBelow(r.path, []string{disk}) }); i >= 0 {
		disk = c.disks[i]
	}
	of := c.run.clocks[disk]
	if of == nil {
		of = &clocks{}
		c.run.clocks[disk] = of
	}
	isFile := func(f compare.Found) bool { return f.Entry != nil && f.Entry.Kind == wire.File }
	isAsLarge := func(a, b *int64) bool { return a != nil && b != nil && *a == *b }
	if isFile(p.A) && isFile(p.B) && isAsLarge(p.A.Entry.Size, p.B.Entry.Size) {
		of.Between.Pair(printOf(p.A.Entry), printOf(p.B.Entry))
	}
	for i, f := range []compare.Found{p.A, p.B} {
		if !isFile(f) || f.Entry.Time == nil {
			continue
		}
		of.Between.Seen(lookSides[i], f.Entry.Time.Time)
		if p.Line == nil {
			continue
		}
		then, memory := p.Line.A, &of.A
		if i == 1 {
			then, memory = p.Line.B, &of.B
		}
		if then.Time != nil {
			memory.Seen(compare.A, then.Time.Time)
			memory.Seen(compare.B, f.Entry.Time.Time)
			if isAsLarge(then.Size, f.Entry.Size) {
				memory.Pair(then, printOf(f.Entry))
			}
		}
	}
}

// lookVerdict is what a look does with a pair.
type lookVerdict int

const (
	lookRow  lookVerdict = iota // only settling can say what it is
	lookLine                    // the two are certainly the same, and the memory does not know it
	lookSame                    // both are as at the last run
)

func (c *comparison) judges(p compare.Pair) lookVerdict {
	a, b := p.A, p.B
	if a.State == compare.Unsure || b.State == compare.Unsure {
		return lookRow
	}
	isOne := (a.Entry == nil) != (b.Entry == nil)
	isFolder := func(f compare.Found) bool { return f.Entry != nil && f.Entry.Kind == wire.Folder }
	if isOne && (isFolder(a) || isFolder(b)) {
		return lookRow // also if somebody has left it like this: something can be copied into it, and then it has to be made
	}
	if isFolder(a) && isFolder(b) {
		switch {
		case !c.rules.Folders && p.Line == nil, c.rules.Folders && a.State == compare.Known && b.State == compare.Known && !p.Line.Left:
			return lookSame
		case !c.rules.Folders:
			return lookRow // the line is about a file that had this name
		}
		return lookLine
	}
	times, answer := compare.Times{Kept: c.run.numbers.FactsA.KeepsTimes && c.run.numbers.FactsB.KeepsTimes}, compare.Unclear
	if a.Entry != nil && b.Entry != nil && a.Entry.Kind == wire.File && b.Entry.Kind == wire.File {
		answer = compare.Between(printOf(a.Entry), printOf(b.Entry), a.Entry.Hash, b.Entry.Hash, times)
	}
	switch d := compare.Decide(c.run.jobAs.Mode, c.run.jobAs.KeepBoth, p, answer, times); {
	case d.Step == compare.StepRemember && (p.Line == nil || p.Line.Kind == wire.File && p.Line.KindB == ""):
		return lookLine
	case d.Step == compare.StepNone && d.Group == "":
		return lookSame
	}
	return lookRow
}

// lineOf makes the line of two files or two folders as their lists show them.
func (e entry) lineOf() compare.Line {
	line := compare.Line{Kind: e.a.Entry.Kind, A: printOfFile(e.a.Entry), B: printOfFile(e.b.Entry)}
	nameLine(&line, string(e.a.Entry.Path), string(e.b.Entry.Path))
	return line
}

// saveRows writes the row of an entry, or one for each of the names that count as one: each can be the new name of something else.
func (r *readFolder) saveRows(insert *sql.Stmt, c *comparison, e entry) error {
	a, b := e.a, e.b
	for i := range 1 + max(len(a.Others), len(b.Others)) {
		e.a, e.b = nameFirst(a, i), nameFirst(b, i)
		e.kind, e.size = "", 0
		for _, f := range []compare.Found{e.a, e.b} {
			if f.Entry != nil && e.kind == "" {
				e.kind = f.Entry.Kind
			}
			if f.Entry != nil && f.Entry.Size != nil && e.size == 0 {
				e.size = *f.Entry.Size
			}
		}
		if e.kind == "" && e.line != nil {
			e.kind = e.line.Kind
		}
		e.trace = c.traceOf(e)
		if err := insert.QueryRow(e.values()...).Scan(&e.n); err != nil {
			return err
		}
	}
	return nil
}

// nameFirst returns what a side has with another one of its names in front.
func nameFirst(f compare.Found, i int) compare.Found {
	if i == 0 || i > len(f.Others) {
		return f
	}
	first := f.Others[i-1]
	f.Others = slices.Delete(slices.Clone(f.Others), i-1, i)
	if f.Entry != nil {
		f.Others = append([]compare.Saved{*f.Entry}, f.Others...)
	}
	f.Entry = &first
	return f
}

// traceOf returns the trace of what is new or gone at a side that changes the other one. Something that is unsure has one, too, if no line knows it: as
// long as a file did not get to the other side under its new name, the one with the old name has to stay there.
func (c *comparison) traceOf(e entry) string {
	for i, side := range lookSides {
		if side == compare.B && c.isOneWay() {
			break
		}
		f, then, name := e.on(lookSides[i]), compare.Print{}, ""
		if e.line != nil {
			then, name = e.line.A, string(e.line.NameA)
			if i == 1 {
				then, name = e.line.B, cmp.Or(string(e.line.NameB), name)
			}
		}
		trace := ""
		switch {
		case f.State == compare.Gone && e.line != nil && e.line.Kind == wire.File && !e.line.Left:
			trace = compare.Trace(then)
		case f.Entry == nil || f.Entry.Kind != wire.File:
		case e.line == nil && (f.State == compare.New || f.State == compare.Unsure), len(f.Others) > 0 && lastName(f.Entry) != name:
			trace = compare.Trace(printOf(f.Entry))
		}
		if trace != "" {
			return trace
		}
	}
	return ""
}

// saveBelow writes down that a folder has to be read, if this pair is one. In one direction nobody reads what stays in B anyway. But a folder in the
// place of a file of A goes if somebody chooses that, so all of it is read in every mode.
func (r *readFolder) saveBelow(tx *sql.Tx, c *comparison, p compare.Pair) error {
	if p.A.State == compare.Unsure || p.B.State == compare.Unsure {
		return nil
	}
	f := folder{run: c.run.n, above: r.n, depth: r.depth + 1, path: joined(r.path, p.Key), state: folderToRead}
	if e := p.A.Entry; e != nil && e.Kind == wire.Folder {
		f.aPath, f.aTime = new(string(e.Path)), e.Time
	}
	if e := p.B.Entry; e != nil && e.Kind == wire.Folder {
		f.bPath, f.bTime = new(string(e.Path)), e.Time
	}
	if f.aPath == nil && f.bPath == nil {
		return nil
	}
	if f.aPath == nil && c.isOneWay() {
		isInTheWay := p.A.Entry != nil || r.aPath == nil
		if p.A.State == compare.Absent || c.run.jobAs.Mode == wire.ModeCopy && !isInTheWay {
			return nil
		}
	}
	c.run.numbers.Look.FoldersKnown++
	_, err := insertFolder(tx, f)
	return err
}

// isUnsure makes the row of an unread folder unsure, in the folder above. If both sides had it as at the last run, it has none yet.
func (r *readFolder) isUnsure(tx *sql.Tx, insert *sql.Stmt, c *comparison) error {
	above, key := lastOfPath(r.path)
	all, err := list(tx, scanEntry, "SELECT "+entryColumns+" FROM entries WHERE folder = ? AND key = ?", r.above, key)
	if err != nil {
		return err
	}
	if len(all) == 0 {
		e := entry{run: c.run.n, folder: r.above, key: key, state: entryOpen}
		if !isAtOrBelow(r.path, c.other) {
			lines, err := readLines(tx, c.job.n, above, c.rules.Key)
			if err != nil {
				return err
			}
			if line, isKnown := lines[key]; isKnown {
				e.line = &line
			}
		}
		state := compare.Known
		if e.line == nil && c.rules.Folders {
			state = compare.New
		}
		if r.aPath != nil {
			e.a = compare.Found{State: state, Entry: &compare.Saved{Kind: wire.Folder, Path: []byte(*r.aPath), Time: r.aTime}}
		}
		if r.bPath != nil {
			e.b = compare.Found{State: state, Entry: &compare.Saved{Kind: wire.Folder, Path: []byte(*r.bPath), Time: r.bTime}}
		}
		r.unsureSides(&e)
		return r.saveRows(insert, c, e)
	}
	e := all[0]
	r.unsureSides(&e)
	_, err = tx.Exec("UPDATE entries SET a = ?, b = ? WHERE n = ?", packFound(e.a), packFound(e.b), e.n)
	return err
}

func (r *readFolder) unsureSides(e *entry) {
	for i, why := range r.unread {
		if f := e.on(lookSides[i]); why != "" && r.at(lookSides[i]) != nil {
			f.State, f.Why = compare.Unsure, why
		}
	}
}
