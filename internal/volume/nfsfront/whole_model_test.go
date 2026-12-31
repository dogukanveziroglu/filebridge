package nfsfront

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
	"github.com/dogukanveziroglu/filebridge/internal/nfs3/nfs3test"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// TestWholeModel is TestModel with all that is there on a Mac but macOS itself: the front, its server behind a socket, the gates of the queue, rclone,
// and an SFTP server with a folder of this computer. Programs list and read, through the client that remembers what that of macOS does, while somebody
// changes the files, the server is slow, silent or cut, the connection of the client breaks, and people unmount the volume and mount it again.
//
// Three questions: has each program got one version of the file, or an error? Does a list have all that was there? And does every call end?
//
// FILEBRIDGE_WHOLE_SEEDS=100-200 runs others than usual. The clock is the real one, and nearly all of the time is waiting.
func TestWholeModel(t *testing.T) {
	first, last := 0, 4
	if from, to, ok := strings.Cut(os.Getenv("FILEBRIDGE_WHOLE_SEEDS"), "-"); ok {
		first, _ = strconv.Atoi(from)
		last, _ = strconv.Atoi(to)
	}
	for seed := first; seed < last; seed++ {
		t.Run(strconv.Itoa(seed), func(t *testing.T) {
			t.Parallel()
			newWhole(t, uint64(seed)).run()
		})
	}
}

const (
	troubleFor = 20 * time.Second
	// callFor is how long the client may wait for an answer, as with the option timeo.
	callFor = 24 * time.Second
	// endFor is far more than everything needs that has to end.
	endFor  = 3 * time.Minute
	manyAre = 700
)

type whole struct {
	*testing.T
	root    string // the folder of the server, on this computer
	server  *testssh.Server
	view    func() volume.View
	bench   *macBench
	at      string
	log     *lines
	isQuiet bool         // the server is never silent and never cut
	slow    atomic.Int64 // what each request takes at most

	mu       sync.Mutex
	random   *rand.Rand
	names    []string
	versions map[string][]version
	number   int
	now      *mountedClient // nil while nothing is mounted
	reads    int
	lists    int
	unmounts int
	inUse    int
	errs     map[string]int
	heard    []string // the last errors of the core
}

// mountedClient is one mount as macOS has it.
type mountedClient struct {
	*client
	cord    *cord
	mounted *macMount // nil if only the service has it
}

// lines is what the front and its server write into the log.
type lines struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (l *lines) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(b)
}

func (l *lines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

// overheard is a view whose errors are noted, because a program only hears "Input/output error" for most of them.
type overheard struct {
	volume.View
	note func(what string, err error)
}

type overheardReader struct {
	volume.Reader
	note func(what string, err error)
}

func (o overheard) Look(ctx context.Context, folder volume.Node, name string) (volume.Node, error) {
	n, err := o.View.Look(ctx, folder, name)
	o.note("look for "+name, err)
	return n, err
}

func (o overheard) List(ctx context.Context, folder volume.Node) ([]volume.Named, error) {
	all, err := o.View.List(ctx, folder)
	o.note("list "+folder.Path, err)
	return all, err
}

func (o overheard) Open(ctx context.Context, file volume.Node) (volume.Reader, error) {
	r, err := o.View.Open(ctx, file)
	o.note("open "+file.Path, err)
	if err != nil {
		return nil, err
	}
	return overheardReader{r, func(what string, err error) { o.note(what+" of "+file.Path, err) }}, nil
}

func (o overheardReader) ReadAt(ctx context.Context, p []byte, off int64) (int, error) {
	n, err := o.Reader.ReadAt(ctx, p, off)
	if n < len(p) {
		o.note(fmt.Sprintf("read %d bytes from %d on and get %d", len(p), off, n), err)
	}
	return n, err
}

// cord is what the client asks for over a connection. When that breaks, it makes a new one, and sends what has no answer once more, as the client of macOS
// does.
type cord struct {
	nfs3.Handler // nobody asks for anything else
	address      string
	gone         chan struct{} // closed with the mount
	mu           sync.Mutex
	is           *nfs3test.Client
	by           map[nfs3.Handle]string // the first word of a version, see change
	mixed        []string
	late         atomic.Int64 // calls without an answer in time. The time begins anew when a call is sent over the next connection
}

func (l *cord) now() (*nfs3test.Client, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.is != nil {
		select {
		case <-l.is.Gone():
		default:
			return l.is, nil
		}
	}
	conn, err := net.DialTimeout("unix", l.address, time.Second)
	if err != nil {
		return nil, err
	}
	l.is = nfs3test.New(conn)
	l.is.By, l.is.ListSize = ours, 8<<10
	return l.is, nil
}

func (l *cord) cut() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.is != nil {
		l.is.Close()
	}
}

func over[T any](l *cord, call func(c *nfs3test.Client) (T, error)) (got T, err error) {
	for since := time.Now(); ; {
		select {
		case <-l.gone:
			return got, errUnmounted
		default:
		}
		c, err := l.now()
		if err != nil {
			if time.Since(since) > 8*time.Second {
				return got, errTimedOut
			}
			time.Sleep(10 * time.Millisecond)
			continue
		}
		sent := time.Now()
		got, err := call(c)
		if time.Since(sent) > callFor {
			l.late.Add(1)
		}
		if err != nil && !errors.As(err, new(nfs3.Status)) {
			select {
			case <-c.Gone():
				continue
			case <-time.After(time.Second): // it is no end of the connection
			}
		}
		return got, err
	}
}

func (l *cord) GetAttr(ctx context.Context, h nfs3.Handle) (*nfs3.Attr, error) {
	return over(l, func(c *nfs3test.Client) (*nfs3.Attr, error) { return c.GetAttr(ctx, h) })
}

func (l *cord) Access(ctx context.Context, by *nfs3.Caller, h nfs3.Handle, wants nfs3.Access) (may nfs3.Access, attr *nfs3.Attr, err error) {
	attr, err = over(l, func(c *nfs3test.Client) (a *nfs3.Attr, err error) {
		may, a, err = c.Access(ctx, by, h, wants)
		return a, err
	})
	return may, attr, err
}

func (l *cord) Lookup(ctx context.Context, dir nfs3.Handle, name string) (nfs3.Lookup, error) {
	return over(l, func(c *nfs3test.Client) (nfs3.Lookup, error) { return c.Lookup(ctx, dir, name) })
}

// Read also looks whether everything that comes for one handle is from one version, whatever the client remembers.
func (l *cord) Read(ctx context.Context, h nfs3.Handle, offset uint64, count uint32) (nfs3.Read, error) {
	r, err := over(l, func(c *nfs3test.Client) (nfs3.Read, error) { return c.Read(ctx, h, offset, count) })
	// What was added at the end of a version has other words.
	if err == nil && offset%16 == 0 && len(r.Data) > 6 && r.Data[6] == ' ' && !bytes.ContainsFunc(r.Data[:6], func(c rune) bool { return c < '0' || c > '9' }) {
		word := string(r.Data[:6])
		l.mu.Lock()
		defer l.mu.Unlock()
		if first := l.by[h]; first != "" && first != word {
			l.mixed = append(l.mixed, fmt.Sprintf("%.8x has %s and at %d %s", string(h), first, offset, word))
		}
		if l.by == nil {
			l.by = map[nfs3.Handle]string{}
		}
		l.by[h] = word
	}
	return r, err
}

func (l *cord) ReadDir(ctx context.Context, dir nfs3.Handle, cookie uint64, v nfs3.Verifier, isPlus bool, most int) (nfs3.List, error) {
	return over(l, func(c *nfs3test.Client) (nfs3.List, error) { return c.ReadDir(ctx, dir, cookie, v, isPlus, most) })
}

func newWhole(t *testing.T, seed uint64) *whole {
	home := t.TempDir()
	w := &whole{T: t, root: filepath.Join(home, "files"), log: &lines{}, isQuiet: seed%3 == 0, random: rand.New(rand.NewPCG(seed, 2)),
		versions: map[string][]version{}, errs: map[string]int{}}
	if err := errors.Join(os.MkdirAll(filepath.Join(w.root, "docs"), 0o700), os.Mkdir(filepath.Join(w.root, "many"), 0o700), os.Mkdir(w.new(), 0o700)); err != nil {
		t.Fatal(err)
	}
	for i := range manyAre {
		w.put(fmt.Sprintf("many/a name that is not short %03d", i), "x", time.Now().Add(-time.Hour))
	}
	for i := range 5 {
		w.names = append(w.names, fmt.Sprint("docs/file ", i))
		w.change(w.names[i])
	}
	takesTime := func() {
		if most := w.slow.Load(); most > 0 {
			time.Sleep(time.Duration(rand.Int64N(most)))
		}
	}
	to := overSFTP(t, testssh.Config{Dir: w.root, Links: testssh.Honest, OnList: func(string) { takesTime() }, OnStat: func(string) { takesTime() },
		OnRead: func(string, int64) error { takesTime(); return nil }})
	w.server, w.view = to.server, to.views(t)
	w.bench = newMacBench(t)
	w.bench.Parts, w.bench.log = usual, slog.New(slog.NewTextHandler(w.log, &slog.HandlerOptions{Level: slog.LevelWarn}))
	w.bench.mac.busy = func() bool { c := w.current(); return c != nil && c.isBusy() }
	w.at = w.bench.folder("NAS")
	w.mount()
	return w
}

func (w *whole) notes(what string, err error) {
	if err == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.heard = append(w.heard, fmt.Sprintf("%s %s: %v", time.Now().Format(time.StampMilli), what, err))
	w.heard = w.heard[max(0, len(w.heard)-20):]
}

func (w *whole) new() string { return filepath.Join(filepath.Dir(w.root), "new") }

// put gives a file a new content in one step.
func (w *whole) put(name, text string, at time.Time) {
	from := filepath.Join(w.new(), "file")
	if err := errors.Join(os.WriteFile(from, []byte(text), 0o600), os.Chtimes(from, at, at), os.Rename(from, filepath.Join(w.root, name))); err != nil {
		w.Error(err)
	}
}

func (w *whole) n(most int) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.random.IntN(most)
}

func (w *whole) rests(most time.Duration) {
	w.mu.Lock()
	pause := time.Duration(w.random.Int64N(int64(most)))
	w.mu.Unlock()
	time.Sleep(pause)
}

func (w *whole) current() *mountedClient {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.now
}

// change makes a new version of a file at the server, adds something to it, or deletes it. Two versions never have the same size and the same time.
func (w *whole) change(name string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	all, began := w.versions[name], time.Now()
	ends := func(next version) {
		if next.from = began; len(all) > 0 {
			all[len(all)-1].to = time.Now()
		}
		w.versions[name] = append(all, next)
	}
	isThere := len(all) > 0 && all[len(all)-1].isThere
	at := began.Add(-time.Duration(w.random.IntN(3)) * time.Hour).Truncate(time.Second) // now is too new to prove anything
	w.number++
	switch {
	case isThere && w.random.IntN(6) == 0:
		if err := os.Remove(filepath.Join(w.root, name)); err != nil {
			w.Error(err)
		}
		ends(version{})
		return
	case isThere && w.random.IntN(5) == 0:
		text := all[len(all)-1].data + fmt.Sprintf("one more line %d\n", w.number)
		file, err := os.OpenFile(filepath.Join(w.root, name), os.O_WRONLY|os.O_APPEND, 0)
		if err == nil {
			_, err = file.WriteString(text[len(all[len(all)-1].data):])
			err = errors.Join(err, file.Close(), os.Chtimes(filepath.Join(w.root, name), at, at))
		}
		if err != nil {
			w.Error(err)
		}
		ends(version{data: text, isThere: true})
		return
	}
	size := []int{0, 1 + w.random.IntN(100), mostRead - 1 + w.random.IntN(3), 1 + w.random.IntN(1500_000), 1 + w.random.IntN(1500_000)}[w.random.IntN(5)]
	text := make([]byte, 0, size+20)
	for len(text) < size {
		text = fmt.Appendf(text, "%06d %08d\n", w.number, len(text))
	}
	text = text[:size]
	for slices.ContainsFunc(all, func(v version) bool { return v.isThere && len(v.data) == len(text) }) {
		text = append(text, '.')
	}
	w.put(name, string(text), at)
	ends(version{data: string(text), isThere: true})
}

// mountsLikeMacOS lets the fake mount_nfs ask the server what the real one asks, and gives what the system would have then.
func (b *macBench) mountsLikeMacOS(has func(c *mountedClient)) {
	b.mac.mounting = func(from, at string) (string, error) {
		address, path := partsOf(from)
		l := &cord{address: address, gone: make(chan struct{})}
		b.t.Cleanup(l.cut)
		c, err := l.now()
		if err != nil {
			return err.Error(), err
		}
		top, err := c.Mount(context.Background(), &nfs3.Caller{Groups: []uint32{0}}, path) // the kernel asks for that as root (tried)
		if err != nil {
			return err.Error(), err
		}
		_, err1 := c.GetAttr(context.Background(), top)
		_, err2 := c.FSInfo(context.Background(), top)
		_, err3 := c.PathConf(context.Background(), top)
		if err := errors.Join(err1, err2, err3); err != nil {
			b.t.Errorf("while it mounts: %v", err)
		}
		is := newClient(l, top)
		is.size, is.ahead, is.limit, is.gone = mostRead, 8, endFor, l.gone
		has(&mountedClient{client: is, cord: l})
		b.mac.add("nfs", from, at)
		return "", nil
	}
}

// mount mounts the volume as macOS does it.
func (w *whole) mount() {
	var c *mountedClient
	w.bench.mountsLikeMacOS(func(now *mountedClient) { c = now })
	began := time.Now()
	m, err := w.bench.Mount(overheard{w.view(), w.notes}, volume.Mount{Volume: "v_1", Name: "NAS", Place: w.at, IsOurs: true})
	if err != nil {
		w.Errorf("the volume cannot be mounted: %v", err)
		return
	}
	if took := time.Since(began); took > callFor {
		w.Errorf("the mount took %v", took)
	}
	if h := m.(*macMount).handler.(*handler); w.n(2) == 0 { // then it forgets handles all the time
		h.mu.Lock()
		h.atMost = 2 + w.n(20)
		h.mu.Unlock()
	}
	c.mounted = m.(*macMount)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.now = c
}

func (c *client) isBusy() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, v := range c.all {
		if v.opens > 0 {
			return true
		}
	}
	return false
}

// unmount asks the engine for that, and reports whether it has. Whatever the server does, everything has to end soon.
func (w *whole) unmount(force bool) bool {
	c := w.current()
	began := time.Now()
	err := c.mounted.Unmount(force)
	if took := time.Since(began); took > callFor {
		w.Errorf("an unmount took %v", took)
	}
	w.mu.Lock()
	w.unmounts++
	if err != nil {
		w.inUse++
	}
	w.mu.Unlock()
	if err != nil {
		if force || wire.CodeOf(err) != wire.CodeInUse || len(c.mounted.Places()) != 1 {
			w.Errorf("an unmount, with force %v: %v", force, err)
		}
		return false
	}
	w.mu.Lock()
	w.now = nil
	w.mu.Unlock()
	close(c.cord.gone)
	c.cord.mu.Lock()
	last, mixed := c.cord.is, c.cord.mixed
	c.cord.mu.Unlock()
	if len(mixed) > 0 {
		w.Errorf("one handle, and more than one version: %q", mixed)
	}
	for what, ended := range map[string]<-chan struct{}{"the mount": c.mounted.Gone(), "its server": c.mounted.Ended(), "the connection": last.Gone()} {
		select {
		case <-ended:
		case <-time.After(callFor):
			w.Errorf("%s has not ended", what)
		}
	}
	h := c.mounted.handler.(*handler)
	h.mu.Lock()
	if n := len(h.files.by); n > 0 {
		w.Errorf("%d files are open after the end", n)
	}
	h.mu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	if late := c.late + int(c.cord.late.Load()); late+c.odd > 0 {
		w.Errorf("%d calls had no answer in time, and %d answers would hide something", late, c.odd)
	}
	if n := len(c.unheard); n > 0 {
		w.Errorf("%d folders were open and had no list, so most programs take them for empty, first %v", n, c.unheard[0])
	}
	return true
}

func (w *whole) run() {
	end := time.Now().Add(troubleFor)
	isTime := func() bool { return time.Now().Before(end) && !w.Failed() }
	var all sync.WaitGroup
	for range 4 {
		all.Go(func() {
			for isTime() {
				c := w.current()
				switch w.n(8) {
				case 0:
					w.list(c, "docs")
				case 1:
					w.list(c, "many")
				case 2, 3:
					w.read(c, w.names[w.n(len(w.names))], true)
				default:
					w.read(c, w.names[w.n(len(w.names))], false)
				}
				w.rests(500 * time.Millisecond)
			}
		})
	}
	all.Go(func() {
		for i := 0; isTime(); i++ {
			w.change(w.names[w.n(len(w.names))])
			at := filepath.Join(w.root, "many", "now and then")
			if i%2 == 0 {
				w.put("many/now and then", "x", time.Now().Add(-time.Hour))
			} else if err := os.Remove(at); err != nil {
				w.Error(err)
			}
			w.rests(2 * time.Second)
		}
	})
	all.Go(func() {
		for w.rests(3 * time.Second); isTime(); w.rests(3 * time.Second) {
			w.troubles()
		}
	})
	all.Go(func() {
		for w.rests(8 * time.Second); isTime(); w.rests(8 * time.Second) {
			if w.unmount(w.n(3) == 0) {
				w.rests(500 * time.Millisecond)
				w.mount()
			}
		}
	})
	ended := make(chan struct{})
	go func() { all.Wait(); close(ended) }()
	select {
	case <-ended:
	case <-time.After(endFor):
		stacks := make([]byte, 1<<20)
		w.Fatalf("something never ends:\n%s", stacks[:runtime.Stack(stacks, true)])
	}
	w.settles()
	if w.current() != nil && !w.unmount(false) {
		w.Error("nobody uses the volume, and it cannot be unmounted")
	}
	if text := w.log.String(); text != "" {
		w.Errorf("the front has said: %s", text)
	}
	w.Logf("%d files were read, and %d lists; errors: %v; %d unmounts, and %d of them were refused", w.reads, w.lists, w.errs, w.unmounts, w.inUse)
}

// troubles makes trouble of one kind for a while.
func (w *whole) troubles() {
	kinds := 6
	if w.isQuiet {
		kinds = 2
	}
	switch w.n(kinds) {
	case 0:
		if c := w.current(); c != nil {
			c.cord.cut()
		}
	case 1:
		slow := []time.Duration{50 * time.Millisecond, time.Second, 4 * time.Second}[w.n(3)]
		if w.isQuiet {
			slow = min(slow, time.Second)
		}
		w.slow.Store(int64(slow))
		w.rests(6 * time.Second)
		w.slow.Store(0)
	case 2:
		w.server.Freeze()
		if w.n(5) == 0 {
			time.Sleep(33 * time.Second) // longer than the core waits
		}
		w.rests(4 * time.Second)
		w.server.Unfreeze()
	case 3:
		w.server.DropConnections()
	case 4:
		w.server.StallConnections()
	case 5:
		go w.server.EndSessions() // which waits for a connection that is stalled until that ends
	}
}

// settles waits until programs get what the server has now, which has to come by itself.
func (w *whole) settles() {
	w.server.Unfreeze()
	w.slow.Store(0)
	began := time.Now()
	for _, name := range w.names {
		last := w.versions[name][len(w.versions[name])-1]
		for {
			c := w.current()
			if c == nil {
				w.Error("nothing is mounted at the end")
				return
			}
			got, err := w.content(c, name)
			if (err == nil) == last.isThere && got == last.data {
				break
			}
			if time.Since(began) > oldest+longer+wholeWait {
				w.Errorf("at the end, %s has %d bytes, %v, and at the server %d, %v", name, len(got), err, len(last.data), last.isThere)
				break
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	w.Logf("after %v everybody gets what the server has", time.Since(began).Round(time.Second))
	if c := w.current(); c != nil {
		w.list(c, "docs")
		w.list(c, "many")
	}
}

// wholeWait is for the gates, which wait for some time after an outage.
const wholeWait = 30 * time.Second

func (w *whole) content(c *mountedClient, name string) (string, error) {
	dir, base := filepath.Split(name)
	v, err := c.open(strings.TrimSuffix(dir, "/"), base)
	if err != nil {
		return "", err
	}
	defer c.close(v)
	c.mu.Lock()
	data := make([]byte, v.size+1)
	c.mu.Unlock()
	n, err := c.read(v, data, 0)
	return string(data[:n]), err
}

// hears counts an error, and says whether it can be right.
func (w *whole) hears(what string, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.errs[err.Error()]++
	isRight := err == errStale || err == nfs3.ErrNoEnt || err == errUnmounted || err == notConnected
	if !w.isQuiet {
		isRight = isRight || err == hostDown || err == nfs3.ErrIO || err == errTimedOut
	}
	if !isRight {
		w.Errorf("%s: %v. The core has said:\n%s", what, err, strings.Join(w.heard, "\n"))
	}
}

// read opens a file and reads it from its start to its end, or here and there. All of it has to be from one version.
func (w *whole) read(c *mountedClient, name string, jumps bool) {
	if c == nil {
		return
	}
	began := time.Now()
	w.mu.Lock()
	w.reads++
	w.mu.Unlock()
	dir, base := filepath.Split(name)
	v, err := c.open(strings.TrimSuffix(dir, "/"), base)
	if err != nil {
		w.hears("an open", err)
		return
	}
	defer c.close(v)
	type part struct {
		at, want int
		text     string
	}
	var parts []part
	at, pause := 0, time.Duration(1+w.n(200))*time.Millisecond
	for step := 1000 + w.n(300_000); ; {
		if jumps {
			at = w.n(1_600_000) * w.n(2)
		}
		data := make([]byte, step)
		n, err := c.read(v, data, uint64(at))
		if err != nil {
			w.hears("a read", err)
			break // what came before still has to be right
		}
		parts = append(parts, part{at, step, string(data[:n])})
		at += n
		if n == 0 && !jumps || len(parts) == 10 && jumps {
			break
		}
		if len(parts) < 20 && w.n(3) == 0 { // a program with small steps would need minutes otherwise
			w.rests(pause)
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	since := began.Add(-oldest - longer)
	isRight := slices.ContainsFunc(w.versions[name], func(v version) bool {
		return v.isThere && (v.to.IsZero() || v.to.After(since)) && !slices.ContainsFunc(parts, func(p part) bool {
			from := min(p.at, len(v.data))
			return v.data[from:min(from+p.want, len(v.data))] != p.text
		})
	})
	if !isRight {
		w.Errorf("from %s on, after %v, a program got something of %s that no version has, without an error, jumps: %v", began.Format(time.StampMilli), time.Since(began), name, jumps)
		for _, p := range parts {
			w.Logf("%d of %d bytes from %d on: %.40q", len(p.text), p.want, p.at, p.text)
		}
		for _, v := range w.versions[name] {
			w.Logf("from %s to %s it has %d bytes, %v: %.40q", v.from.Format(time.StampMilli), v.to.Format(time.StampMilli), len(v.data), v.isThere, v.data)
		}
	}
}

// list looks whether a list has every name that was there all the time, and each of them once.
func (w *whole) list(c *mountedClient, dir string) {
	if c == nil {
		return
	}
	began := time.Now()
	got, err := c.readDir(dir, 1_000_000)
	w.mu.Lock()
	w.lists++
	w.mu.Unlock()
	if err != nil {
		w.hears("a list", err)
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	times := map[string]int{}
	for _, name := range got {
		if times[name]++; times[name] > 1 {
			w.Errorf("a list has %q %d times", name, times[name])
		}
	}
	if dir == "many" {
		delete(times, "now and then")
		if len(times) != manyAre {
			w.Errorf("a list has %d names, and there are %d", len(times), manyAre)
		}
		return
	}
	since := began.Add(-oldest - longer)
	for _, name := range w.names {
		was, wasNot := false, false
		for _, v := range w.versions[name] {
			if v.to.IsZero() || v.to.After(since) {
				was, wasNot = was || v.isThere, wasNot || !v.isThere
			}
		}
		if isThere := times[filepath.Base(name)] > 0; !wasNot && !isThere || !was && isThere {
			w.Errorf("a list from %s on has %q, and %s: %d versions", began.Format(time.StampMilli), got, name, len(w.versions[name]))
		}
	}
}
