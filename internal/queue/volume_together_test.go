package queue

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// TestVolumeTogether has two or three programs that do something with the same few files at the same time. The first one begins, and at one of its
// requests, or of those of the sending that comes later, the server takes long or its answer is lost. Just then the second one begins, and the third at a
// later request, or when the second has ended. What each of them hears and what programs find afterwards must be what the steps give in one of their
// possible orders. TestVolumeModel cannot have this: there, no program begins with a file with which another one is not done yet.
//
// FILEBRIDGE_MODEL_RUNS sets the number of runs, and FILEBRIDGE_MODEL_FIRST the first one. With 0, it goes through every second step at every request of
// every first one, which takes some minutes.
func TestVolumeTogether(t *testing.T) {
	t.Parallel()
	runs, err := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_RUNS"), "60"))
	if err != nil {
		t.Fatal(err)
	}
	from, err := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_FIRST"), "0"))
	if err != nil {
		t.Fatal(err)
	}
	var plans []crowdPlan
	for _, p := range []crowdPlan{{isOpen: true}, {isOpen: true, isOurs: true}, {isAlone: true}} {
		for _, p.first = range firstSteps {
			if p.first == "held" && !p.isOpen {
				continue
			}
			p.call, p.how, p.second = -1, "", ""
			var calls int
			synctest.Test(t, func(t *testing.T) { calls = newCrowd(t, p).run() })
			for p.call = range calls {
				for _, p.how = range []string{"slow", "lost"} {
					for _, p.second = range nextSteps {
						if p.pause = 3 * time.Second; p.second != "held" || p.isOpen {
							plans = append(plans, p)
						}
					}
				}
			}
		}
	}
	if all := plans; runs > 0 {
		plans = nil
		for i := range runs {
			r := rand.New(rand.NewPCG(uint64(i+from), 7))
			p := all[r.IntN(len(all))]
			if p.third = nextSteps[r.IntN(len(nextSteps))]; p.third == "held" && !p.isOpen {
				p.third = "append"
			}
			p.pause = []time.Duration{time.Second, 3 * time.Second, 10 * time.Second, 40 * time.Second}[r.IntN(4)]
			p.isListed, p.ignoreCase, p.timeStep = r.IntN(2) == 0, r.IntN(4) == 0, []time.Duration{time.Nanosecond, time.Second}[r.IntN(2)]
			if r.IntN(3) > 0 {
				p.later, p.laterHow, p.laterPause = 1+r.IntN(8), []string{"slow", "lost"}[r.IntN(2)], []time.Duration{time.Second, 3 * time.Second, 10 * time.Second}[r.IntN(3)]
			}
			plans = append(plans, p)
		}
	}
	for i, p := range plans {
		t.Run(fmt.Sprint("seed=", i+from), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) { newCrowd(t, p).run() })
		})
	}
}

// crowdPlan says who does what, and when.
type crowdPlan struct {
	first, second, third string
	call                 int    // the request at which the second one begins, or -1
	how                  string // "slow", or "lost" if the answer does not come through
	pause                time.Duration
	later                int // the request after that one at which the third one begins, or 0: when the second one has ended
	laterHow             string
	laterPause           time.Duration
	ignoreCase           bool
	timeStep             time.Duration
	isOurs               bool // a program of this computer has saved the file before
	isOpen               bool // another program has it open all the time
	isAlone              bool // nothing is beside it
	isListed             bool // programs have just seen a list of the folder
}

// firstSteps and nextSteps are what the programs do, see crowd.step.
var (
	firstSteps = []string{"save", "append", "rename", "away", "remove", "editor", "folder", "held", "save other", "editor other"}
	nextSteps  = []string{"save", "append", "read", "remove", "rename", "away", "back", "editor", "folder", "held", "save other", "append other", "read other", "remove other", "editor other"}
)

// crowdDisk is what a disk has after some of the steps. A file keeps its number under another name.
type crowdDisk struct {
	at      map[string]int
	texts   map[int]string
	lost    map[int]string // the last path of a file that something else has replaced, or that was deleted while a program has written to it
	folders map[string]bool
	last    int // the highest number of a file
}

func (d crowdDisk) clone() crowdDisk {
	return crowdDisk{maps.Clone(d.at), maps.Clone(d.texts), maps.Clone(d.lost), maps.Clone(d.folders), d.last}
}

// String is what crowd.sees returns for this disk.
func (d crowdDisk) String() string {
	var all []string
	for path, n := range d.at {
		all = append(all, path+"="+d.texts[n])
	}
	for path := range d.folders {
		if path != "" {
			all = append(all, path+"/")
		}
	}
	slices.Sort(all)
	return strings.Join(all, " ")
}

// crowdPart is a part of a step that happens in one moment on a disk. It returns the code of the error that the program gets then, or "".
type crowdPart func(d *crowdDisk, s *crowdStep) wire.Code

// cannotBe is the code of a part that does not fit to what its program has found.
const cannotBe wire.Code = "this cannot be"

type crowdStep struct {
	what         string // the name of the step, the paths and the text
	parts        []crowdPart
	do           func(s *crowdStep) error
	writes       bool
	file         int // the number of the one that it has opened
	began, ended time.Time
	err          error
	got          string // what it has read
}

func (s *crowdStep) isBeside(other *crowdStep) bool {
	return (other.ended.IsZero() || !other.ended.Before(s.began)) && (s.ended.IsZero() || !s.ended.Before(other.began))
}

// saysHow reports whether an error says that nothing has happened, and why.
func saysHow(err error) bool {
	return err != nil && slices.Contains([]wire.Code{wire.CodePathNotFound, wire.CodeExists}, wire.CodeOf(err))
}

// isUnsure reports whether nobody can say if a step has happened.
func (s *crowdStep) isUnsure() bool { return s.ended.IsZero() || s.err != nil && !saysHow(s.err) }

func opening(path string, makes bool) crowdPart {
	return func(d *crowdDisk, s *crowdStep) wire.Code {
		folder, _ := split(path)
		n, isThere := d.at[path]
		switch {
		case !isThere && (!makes || !d.folders[folder]):
			return wire.CodePathNotFound
		case !isThere:
			d.last++
			n = d.last
			d.at[path] = n
		}
		if s.file = n; makes {
			d.texts[n] = ""
		}
		return ""
	}
}

func writing(text string) crowdPart {
	return func(d *crowdDisk, s *crowdStep) wire.Code {
		d.texts[s.file] += text
		if was, isLost := d.lost[s.file]; isLost {
			delete(d.lost, s.file)
			d.at[was+"~"] = s.file // the name of a conflict, see noteOfConflict
		}
		return ""
	}
}

func reading(d *crowdDisk, s *crowdStep) wire.Code {
	if s.err == nil && !s.ended.IsZero() && s.got != d.texts[s.file] {
		return cannotBe
	}
	return ""
}

func removing(path string) crowdPart {
	return func(d *crowdDisk, _ *crowdStep) wire.Code {
		if _, isThere := d.at[path]; !isThere {
			return wire.CodePathNotFound
		}
		delete(d.at, path)
		return ""
	}
}

func givingName(from, to string) crowdPart {
	return func(d *crowdDisk, s *crowdStep) wire.Code {
		folder, _ := split(to)
		n, isThere := d.at[from]
		if !isThere || !d.folders[folder] {
			return wire.CodePathNotFound
		}
		if old, isTaken := d.at[to]; isTaken {
			if s.err != nil && wire.CodeOf(s.err) == wire.CodeExists { // what the server has cannot take the place of another file
				return wire.CodeExists
			}
			d.lost[old] = to
		}
		delete(d.at, from)
		d.at[to] = n
		return ""
	}
}

func givingFolderName(from, to string) crowdPart {
	return func(d *crowdDisk, _ *crowdStep) wire.Code {
		if !d.folders[from] {
			return wire.CodePathNotFound
		} else if d.folders[to] {
			return wire.CodeExists
		}
		delete(d.folders, from)
		d.folders[to] = true
		for path, n := range maps.Clone(d.at) {
			if isBelow(path, from) {
				delete(d.at, path)
				d.at[to+strings.TrimPrefix(path, from)] = n
			}
		}
		for n, path := range d.lost {
			if isBelow(path, from) {
				d.lost[n] = to + strings.TrimPrefix(path, from)
			}
		}
		return ""
	}
}

// orders calls found with each disk to which the steps can have led.
func orders(first crowdDisk, steps []*crowdStep, found func(crowdDisk)) {
	next := make([]int, len(steps)) // the next part of each, or -1: nothing more of it happens
	isOver := func(i int) bool { return next[i] < 0 || next[i] == len(steps[i].parts) }
	var walk func(d crowdDisk, files []int)
	// goes lets one step go on from another disk, with another part.
	goes := func(i, part int, d crowdDisk, files []int) {
		was := next[i]
		next[i] = part
		walk(d, files)
		next[i] = was
	}
	walk = func(d crowdDisk, files []int) {
		isEnd := true
		for i, s := range steps {
			if isOver(i) {
				continue
			}
			isEnd = isEnd && s.isUnsure()
			isLater, isBeside, isWritten, movesFolder := false, false, false, strings.HasPrefix(s.what, "folder ")
			for j, other := range steps {
				if j == i {
					continue
				}
				isLater = isLater || !isOver(j) && !other.isUnsure() && other.ended.Before(s.began)
				isBeside = isBeside || s.isBeside(other)
				isWritten = isWritten || s.isBeside(other) && other.writes
				movesFolder = movesFolder || strings.HasPrefix(other.what, "folder ")
			}
			if isLater {
				continue
			}
			after, copied := d.clone(), *s
			copied.file = files[i]
			code := s.parts[next[i]](&after, &copied)
			now := slices.Clone(files)
			now[i] = copied.file
			kind, paths, _ := strings.Cut(s.what, " ")
			from, to, _ := strings.Cut(paths, " ")
			switch {
			case code == cannotBe:
			case saysHow(s.err):
				// A file that is just getting another name can be at neither place. But whoever makes a file, or gives his own its last name, needs only
				// the folder.
				needsFile := kind != "save" && kind != "editor"
				if code != "" || isBeside && (needsFile || movesFolder) {
					goes(i, -1, d, files)
				}
				if code == "" && next[i]+1 < len(s.parts) {
					goes(i, next[i]+1, after, now)
				}
			case code != "" && s.isUnsure():
				goes(i, -1, d, files)
			case code != "":
			default:
				goes(i, next[i]+1, after, now)
				n, isFile := d.at[from]
				if kind == "remove" && isWritten && isFile { // what is written meanwhile stays, or gets another name
					goes(i, next[i]+1, d, files)
					other := after.clone()
					other.lost[n] = from
					goes(i, next[i]+1, other, now)
				}
				if kind == "rename" && s.isUnsure() && isFile { // what was written since then stays under the old name
					both := d.clone()
					both.last++
					both.texts[both.last], both.at[to] = d.texts[n], both.last
					goes(i, next[i]+1, both, files)
				}
			}
		}
		if isEnd {
			found(d)
		}
	}
	files := make([]int, len(steps))
	for i, s := range steps {
		files[i] = s.file
	}
	walk(first, files)
}

type crowd struct {
	*bench
	crowdPlan
	volume.Writable
	open       volume.File // see isOpen
	isChecking atomic.Bool
	reached    chan bool // a request at which somebody else begins

	mu    sync.Mutex
	disk  crowdDisk // before the first step
	steps []*crowdStep
	texts int // how many there were
	pid   int
	calls int // the requests since the first step has begun
	isOn  bool
	// hasTrouble says that an answer was lost, and isLong that a program can have waited in vain.
	hasTrouble, isLong bool
	log                []string
	start              time.Time
}

// crowdFiles are the servers as the core asks them. While the test compares, they answer at once.
type crowdFiles struct {
	shownFiles
	crowd *crowd
}

func (f crowdFiles) context(ctx context.Context) context.Context {
	if f.crowd.isChecking.Load() {
		return context.WithValue(ctx, isAtOnce{}, true)
	}
	return ctx
}

func (f crowdFiles) List(ctx context.Context, at wire.Location) (wire.Listing, error) {
	return f.shownFiles.List(f.context(ctx), at)
}

func (f crowdFiles) Look(ctx context.Context, at wire.Location) (wire.Entry, error) {
	return f.shownFiles.Look(f.context(ctx), at)
}

func newCrowd(t *testing.T, p crowdPlan) *crowd {
	c := &crowd{crowdPlan: p, reached: make(chan bool, 2), start: time.Now(),
		disk: crowdDisk{at: map[string]int{}, texts: map[int]string{}, lost: map[int]string{}, folders: map[string]bool{"": true, "d": true, "e": true}}}
	c.bench, c.Writable = coreBenchWith(t, false, func(f shownFiles) volume.Files { return crowdFiles{f, c} })
	for path, text := range map[string]string{"d/keep": "keep", "e/keep": "keep", mainPath: "old"} {
		if path == mainPath && p.isOurs || path == "e/keep" && p.isAlone {
			continue
		}
		c.put(there, path, text)
		c.has(path, text)
	}
	c.files.set(func() {
		v := c.files.servers[there]
		v.timeStep, v.names.IgnoreCase = cmp.Or(p.timeStep, time.Nanosecond), p.ignoreCase
		for _, d := range v.files {
			d.mtime = time.Now().Add(-time.Hour)
		}
	})
	return c
}

// has notes a file that is there before the first step.
func (c *crowd) has(path, text string) {
	c.disk.last++
	c.disk.at[path], c.disk.texts[c.disk.last] = c.disk.last, text
}

func (c *crowd) say(format string, args ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.log = append(c.log, fmt.Sprintf("%10.3f ", time.Since(c.start).Seconds())+fmt.Sprintf(format, args...))
}

func (c *crowd) wrong(format string, args ...any) {
	c.t.Helper()
	c.say("WRONG: "+format, args...)
	c.t.Errorf(format, args...)
}

func (c *crowd) program() volume.Program {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pid++
	return volume.Program{PID: c.pid, Start: time.Now()}
}

// next returns a text that nobody has written before.
func (c *crowd) next() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.texts++
	return "[" + strings.Repeat("x", c.texts%7) + strconv.Itoa(c.texts) + "]"
}

func (c *crowd) folder(path string) (volume.Node, error) {
	if path == "" {
		return c.Root(), nil
	}
	return c.Look(c.t.Context(), c.Root(), path)
}

// opens opens a file as the kernel does. The front says changed too if a file has gone that the kernel has just seen.
func (c *crowd) opens(path string, how volume.Access) (f volume.File, err error) {
	ctx, by := c.t.Context(), c.program()
	folder, name := split(path)
	for range 2 {
		var above, n volume.Node
		if above, err = c.folder(folder); err != nil {
			return nil, err
		}
		n, err = c.Look(ctx, above, name)
		isThere := err == nil
		if isThere {
			f, err = c.OpenFor(ctx, n, how, by)
		} else if wire.CodeOf(err) == wire.CodePathNotFound && how.Empty {
			f, err = c.Create(ctx, above, name, how, by)
		}
		if code := wire.CodeOf(err); err == nil || code != wire.CodeChanged && !(isThere && code == wire.CodePathNotFound) {
			return f, err
		}
	}
	return nil, err
}

const mainPath, otherPath = "e/a", "e/b"

// step returns what a program does.
func (c *crowd) step(name string) *crowdStep {
	path := mainPath
	kind, isOther := strings.CutSuffix(name, " other")
	if isOther {
		path = otherPath
	}
	text := c.next()
	empties, appends := volume.Access{Write: true, Empty: true, Mode: 0o644}, volume.Access{Write: true, Append: true}
	saves := func(path string, how volume.Access) error {
		f, err := c.opens(path, how)
		if err != nil {
			return err
		}
		defer f.Close()
		return c.writes(f, text)
	}
	renames := func(from, to string) *crowdStep {
		return &crowdStep{what: "rename " + from + " " + to, parts: []crowdPart{givingName(from, to)}, do: func(*crowdStep) error { return c.gives(from, to, c.program()) }}
	}
	switch kind {
	case "save":
		return &crowdStep{what: "save " + path + " " + text, writes: true, parts: []crowdPart{opening(path, true), writing(text)}, do: func(*crowdStep) error { return saves(path, empties) }}
	case "append":
		return &crowdStep{what: "append " + path + " " + text, writes: true, parts: []crowdPart{opening(path, false), writing(text)}, do: func(*crowdStep) error { return saves(path, appends) }}
	case "editor": // it saves another file and gives it the name
		return &crowdStep{what: "editor " + path + " " + text, writes: true, parts: []crowdPart{opening(path+".new", true), writing(text), givingName(path+".new", path)}, do: func(*crowdStep) error {
			if err := saves(path+".new", empties); err != nil {
				return err
			}
			return c.gives(path+".new", path, c.program())
		}}
	case "held": // a write to the file that is open all the time
		return &crowdStep{what: "held " + text, writes: true, parts: []crowdPart{writing(text)}, file: c.disk.at[mainPath], do: func(*crowdStep) error { return c.writes(c.open, text) }}
	case "read":
		return &crowdStep{what: "read " + path, parts: []crowdPart{opening(path, false), reading}, do: func(s *crowdStep) error {
			f, err := c.opens(path, volume.Access{})
			if err != nil {
				return err
			}
			defer f.Close()
			s.got, err = contentOf(c.t.Context(), f)
			if code := wire.CodeOf(err); err != nil && (code == wire.CodePathNotFound || code == wire.CodeChanged) { // so it was there
				err = errClosed
			}
			return err
		}}
	case "remove":
		return &crowdStep{what: "remove " + path, parts: []crowdPart{removing(path)}, do: func(*crowdStep) error {
			folder, name := split(path)
			above, err := c.folder(folder)
			if err != nil {
				return err
			}
			return c.Remove(c.t.Context(), above, name, c.program())
		}}
	case "rename":
		return renames(mainPath, otherPath)
	case "away":
		return renames(mainPath, "d/a")
	case "back":
		return renames(otherPath, mainPath)
	case "folder":
		return &crowdStep{what: "folder e f", parts: []crowdPart{givingFolderName("e", "f")}, do: func(*crowdStep) error { return c.gives("e", "f", c.program()) }}
	}
	panic(name)
}

func (c *crowd) writes(f volume.File, text string) error {
	if _, _, err := f.Write(c.t.Context(), []byte(text), volume.AtEnd); err != nil {
		return err
	}
	return f.Flush()
}

// gives gives something another name.
func (c *crowd) gives(from, to string, by volume.Program) error {
	folder, name := split(from)
	above, err := c.folder(folder)
	if err != nil {
		return err
	}
	folder, newName := split(to)
	target, err := c.folder(folder)
	if err != nil {
		return err
	}
	return c.Rename(c.t.Context(), above, name, target, newName, false, by)
}

// does lets a program do its step, and looks whether it can hear what it hears.
func (c *crowd) does(name string) {
	s := c.step(name)
	c.mu.Lock()
	c.steps = append(c.steps, s)
	s.began = time.Now()
	c.mu.Unlock()
	c.say("%s", s.what)
	err := s.do(s)
	c.mu.Lock()
	s.ended, s.err = time.Now(), err
	isBeside := slices.ContainsFunc(c.steps, func(other *crowdStep) bool { return other != s && s.isBeside(other) })
	hasTrouble, isLong := c.hasTrouble, c.isLong || time.Since(s.began) >= 29*time.Second
	c.mu.Unlock()
	c.say("the end of “%s”: %v, %q", s.what, err, s.got)
	switch code := wire.CodeOf(err); {
	case err == nil, saysHow(err), err == errClosed:
	case isBeside && (code == wire.CodeInUse || code == wire.CodeChanged):
	case isLong && (code == wire.CodeInUse || code == wire.CodeRemoteTimeout):
	case hasTrouble && slices.Contains([]wire.Code{wire.CodeInUse, wire.CodeRemoteError, wire.CodeRemoteTimeout, wire.CodeRemoteUnreachable}, code):
	default:
		c.wrong("%s: %v", s.what, err)
	}
	time.Sleep(time.Millisecond)
	c.checks("after "+s.what, false)
}

// noteOfConflict is what the name of a conflict has more than the one before it. In a crowdDisk that is "~".
var noteOfConflict = regexp.MustCompile(` \(conflict [^)]*\)`)

// sees returns what programs find, as crowdDisk.String. isWhole is false if the server has just been between two versions of a file.
func (c *crowd) sees() (all string, isWhole bool, err error) {
	c.isChecking.Store(true)
	defer c.isChecking.Store(false)
	ctx, isWhole := c.t.Context(), true
	var lines []string
	content := func(n volume.Node, path string) {
		f, err := c.Open(ctx, n)
		text := ""
		if err == nil {
			text, err = contentOf(ctx, f)
			f.Close()
		}
		if err != nil {
			text, isWhole = err.Error(), false
		}
		lines = append(lines, noteOfConflict.ReplaceAllString(path, "~")+"="+text)
	}
	folders, err := c.List(ctx, c.Root())
	if err != nil {
		return "", false, err
	}
	for _, folder := range folders {
		if folder.Kind != wire.Folder {
			content(folder.Node, folder.Name)
			continue
		}
		lines = append(lines, folder.Name+"/")
		files, err := c.List(ctx, folder.Node)
		if err != nil {
			return "", false, err
		}
		for _, one := range files {
			content(one.Node, join(folder.Name, one.Name))
			if is, err := c.Look(ctx, folder.Node, one.Name); err != nil || is.Size != one.Size || is.File != one.File {
				return "", false, fmt.Errorf("a look at %s says %+v (%v), and the list %+v", one.Name, is, err, one.Node)
			}
		}
	}
	slices.Sort(lines)
	return strings.Join(lines, " "), isWhole, nil
}

// checks compares what programs find with what the steps can have led to.
func (c *crowd) checks(when string, isLast bool) (now string) {
	c.t.Helper()
	isDone := func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		// While nobody knows how a step ends, each place is as before or as afterwards, but not all of them together.
		return !slices.ContainsFunc(c.steps, func(s *crowdStep) bool { return s.ended.IsZero() || !isLast && s.isUnsure() })
	}
	for range 2 { // another program can have ended just then
		if !isDone() {
			return ""
		}
		now, isWhole, err := c.sees()
		if err == nil && !isWhole && !isLast {
			return ""
		}
		could := map[string]bool{}
		c.mu.Lock()
		orders(c.disk, c.steps, func(d crowdDisk) { could[d.String()] = true })
		mayFail := (c.hasTrouble || c.isLong) && !isLast
		c.mu.Unlock()
		if err == nil && could[now] {
			return now
		}
		if when += ", " + fmt.Sprintf("programs find %s (%v), and could find %q", now, err, slices.Sorted(maps.Keys(could))); err != nil && mayFail {
			return ""
		}
		time.Sleep(time.Millisecond)
	}
	if isDone() {
		c.wrong("%s", when)
	}
	return ""
}

// request is the hook of the server.
func (c *crowd) request(ctx context.Context, call string) error {
	if ctx.Value(isAtOnce{}) != nil || !strings.Contains(call, " "+there+":") {
		return nil
	}
	c.mu.Lock()
	n := c.calls
	if !c.isOn {
		c.mu.Unlock()
		return nil
	}
	c.calls++
	c.mu.Unlock()
	pause, how := time.Millisecond, "" // the clock stands still otherwise
	switch {
	case c.call >= 0 && n == c.call:
		pause, how = c.pause, c.how
	case c.call >= 0 && c.later > 0 && n == c.call+c.later:
		pause, how = c.laterPause, c.laterHow
	}
	c.say("    server: %s, %v %s", call, pause, how)
	if how != "" {
		c.mu.Lock()
		c.isLong, c.hasTrouble = c.isLong || pause > 25*time.Second, c.hasTrouble || how == "lost"
		c.mu.Unlock()
		c.reached <- true
	}
	select {
	case <-time.After(pause):
	case <-ctx.Done():
	}
	if how == "lost" {
		return errBadLuck
	}
	return nil
}

// run does everything, and returns how many requests there were.
func (c *crowd) run() int {
	defer func() {
		if c.t.Failed() {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.t.Logf("%+v\n%s", c.crowdPlan, strings.Join(c.log, "\n"))
		}
	}()
	if c.isOurs {
		if err := c.step("save").do(nil); err != nil {
			c.t.Fatal(err)
		}
		time.Sleep(3 * time.Minute)
		text := ""
		c.files.set(func() { text = c.files.servers[there].files[mainPath].text })
		c.has(mainPath, text)
	}
	if c.isOpen {
		f, err := c.opens(mainPath, volume.Access{Write: true, Append: true})
		if err != nil {
			c.t.Fatal(err)
		}
		c.open = f
	}
	if c.isListed {
		if _, _, err := c.sees(); err != nil {
			c.t.Fatal(err)
		}
	}
	c.isOn = true
	c.files.set(func() { c.files.hook = c.request })
	var all sync.WaitGroup
	all.Go(func() { c.does(c.first) })
	select {
	case <-c.reached:
		all.Go(func() {
			if c.does(c.second); c.third != "" && c.later == 0 {
				c.does(c.third)
			}
		})
		if c.later == 0 {
			break
		}
		select {
		case <-c.reached:
		case <-time.After(5 * time.Second):
		}
		all.Go(func() { c.does(c.third) })
	case <-time.After(5 * time.Minute):
	}
	all.Wait()
	if c.isOpen {
		c.open.Close()
	}
	time.Sleep(time.Hour)
	c.mu.Lock()
	calls := c.calls
	c.isOn = false
	c.mu.Unlock()
	now := c.checks("at the end", true)
	var is []string
	c.files.set(func() {
		v := c.files.servers[there]
		for path, d := range v.files {
			if !isInTrash(path) {
				is = append(is, noteOfConflict.ReplaceAllString(path, "~")+"="+d.text)
			}
		}
		for path := range v.folders {
			if path != "" && !isInTrash(path) {
				is = append(is, path+"/")
			}
		}
	})
	if slices.Sort(is); now != "" && strings.Join(is, " ") != now {
		c.wrong("the server has %q, and programs find %s", is, now)
	}
	for _, line := range (&programs{bench: c.bench}).list() {
		if !strings.HasPrefix(line, string(wire.ChangeDeleted)) {
			c.wrong("at the end there is a change: %s", line)
		}
	}
	c.Service.mu.Lock()
	defer c.Service.mu.Unlock()
	if v := &c.volumes; len(v.held) != 0 || len(v.holders) != 0 || len(v.awaited) != 0 {
		c.wrong("the queue still holds %v for %v, and somebody waits for %v", v.held, v.holders, v.awaited)
	}
	return calls
}
