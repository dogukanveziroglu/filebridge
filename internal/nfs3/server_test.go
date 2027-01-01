package nfs3_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
	"github.com/dogukanveziroglu/filebridge/internal/nfs3/nfs3test"
)

func names(all []nfs3.Entry) (names []string) {
	for _, e := range all {
		names = append(names, e.Name)
	}
	return names
}

func TestLists(t *testing.T) {
	files, want := map[string]string{"empty/": ""}, []string{".", ".."}
	for i := range 700 {
		// Of every length, so that the end of an answer is at every place of an entry.
		name := fmt.Sprintf("%03d", i) + strings.Repeat("ü", i%120)
		files["many/"+name] = ""
		want = append(want, name)
	}
	tree := nfs3test.NewTree(files)
	c := start(t, tree, nfs3.Limits{}).client(t)
	ctx := t.Context()
	root, err := c.Mount(ctx, nil, "/")
	if err != nil {
		t.Fatal(err)
	}
	many, err := c.Lookup(ctx, root, "many")
	if err != nil {
		t.Fatal(err)
	}
	for _, size := range []uint32{600, 601, 1000, 4096, 32 << 10, 1 << 20, 1<<32 - 1} {
		for _, isPlus := range []bool{false, true} {
			c.ListSize, c.NamesSize = size, 0
			all, err := c.ListAll(ctx, many.Handle, isPlus)
			if err != nil || !slices.Equal(names(all), want) {
				t.Errorf("%d bytes, plus %v: got %d of %d names, %v", size, isPlus, len(all), len(want), err)
				continue
			}
			if all[0].FileID != many.Attr.FileID || all[1].FileID != 2 {
				t.Errorf("%d bytes, plus %v: the dots are %+v", size, isPlus, all[:2])
			}
			for i, e := range all {
				if hasAll := e.Attr != nil && e.Handle != ""; hasAll != (isPlus && i != 1) {
					t.Errorf("%d bytes, plus %v: %q has the attributes %v and the handle %q", size, isPlus, e.Name, e.Attr, e.Handle)
				}
			}
		}
	}

	// A client that goes on after "." or "..", and one that wants only few names with their attributes.
	c.ListSize = 0
	for cookie := range uint64(3) {
		if l, err := c.ReadDir(ctx, many.Handle, cookie, nfs3.Verifier{9}, false, 0); err != nil || l.Entries[0].Name != want[cookie] {
			t.Errorf("after %d: got %v, %v", cookie, l.Entries[0], err)
		}
	}
	c.NamesSize = 100
	if l, err := c.ReadDir(ctx, many.Handle, 0, nfs3.Verifier{}, true, 0); err != nil || len(l.Entries) != 3 || l.IsEnd {
		t.Errorf("100 bytes of names: got %v, %v, %v", names(l.Entries), l.IsEnd, err)
	}
	c.NamesSize = 1
	if all, err := c.ListAll(ctx, root, true); err != nil || !slices.Equal(names(all), []string{".", "..", "empty", "many"}) {
		t.Errorf("one byte of names: got %v, %v", names(all), err)
	}

	// The end of an empty folder, and of any folder once more.
	c.NamesSize = 0
	empty, err := c.Lookup(ctx, root, "empty")
	if err != nil {
		t.Fatal(err)
	}
	if l, err := c.ReadDir(ctx, empty.Handle, 0, nfs3.Verifier{}, false, 0); err != nil || len(l.Entries) != 2 || !l.IsEnd {
		t.Errorf("an empty folder: got %v, %v", l, err)
	} else if l, err = c.ReadDir(ctx, many.Handle, 1<<40, l.Verifier, false, 0); err != nil || len(l.Entries) != 0 || !l.IsEnd {
		t.Errorf("after the end: got %v, %v", l, err)
	}
	if _, err := c.ReadDir(ctx, many.Handle, 5, nfs3.Verifier{9}, false, 0); err != nfs3.ErrBadCookie {
		t.Errorf("a cookie of another list: got %v", err)
	}

	// No room.
	last, err := c.ListAll(ctx, many.Handle, false)
	if err != nil {
		t.Fatal(err)
	}
	longest := last[121] // 119 times "ü"
	verifier := nfs3.Verifier{'t', 'r', 'e', 'e'}
	// There are 104 bytes around the entries, and "." has 28.
	for size, want := range map[uint32]error{1: nfs3.ErrTooSmall, 103: nfs3.ErrTooSmall, 131: nfs3.ErrTooSmall, 132: nil} {
		c.ListSize = size
		if l, err := c.ReadDir(ctx, many.Handle, 0, nfs3.Verifier{}, false, 0); err != want || err == nil && len(l.Entries) != 1 {
			t.Errorf("%d bytes: got %v, %v", size, names(l.Entries), err)
		}
	}
	needs := uint32(104 + 24 + (len(longest.Name)+3)/4*4)
	for size, want := range map[uint32]error{needs - 1: nfs3.ErrTooSmall, needs: nil} {
		c.ListSize = size
		l, err := c.ReadDir(ctx, many.Handle, last[120].Cookie, verifier, false, 0)
		if err != want || err == nil && !slices.Equal(names(l.Entries), []string{longest.Name}) {
			t.Errorf("%d bytes for a long name: got %v, %v", size, names(l.Entries), err)
		}
	}
}

// waiter holds up some calls of a tree, and counts all.
type waiter struct {
	mu    sync.Mutex
	count map[string]int
	holds map[string]chan struct{}
	came  chan string
}

func newWaiter(tree *nfs3test.Tree, holds ...string) *waiter {
	w := &waiter{count: map[string]int{}, holds: map[string]chan struct{}{}, came: make(chan string, 10000)}
	for _, call := range holds {
		w.holds[call] = make(chan struct{})
	}
	tree.Before = func(ctx context.Context, call, _ string) error {
		w.mu.Lock()
		w.count[call]++
		until := w.holds[call]
		w.mu.Unlock()
		w.came <- call
		if until == nil {
			return nil
		}
		select {
		case <-until:
			return nil
		case <-ctx.Done():
			return nfs3.ErrIO
		}
	}
	return w
}

func (w *waiter) counted(call string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.count[call]
}

func (w *waiter) waitFor(t *testing.T, call string, times int) {
	t.Helper()
	late := time.After(10 * time.Second)
	for times > 0 {
		select {
		case came := <-w.came:
			if came == call {
				times--
			}
		case <-late:
			t.Fatalf("%s has not come", call)
		}
	}
}

// mounted is a tree at a server, with a client that has its root and a file.
func mounted(t *testing.T, limits nfs3.Limits, holds ...string) (s *server, w *waiter, c *nfs3test.Client, root, file nfs3.Handle) {
	t.Helper()
	tree := nfs3test.NewTree(map[string]string{"a": "aaa", "b": "bbb", "large": strings.Repeat("8 bytes ", nfs3.MostData/8)})
	w = newWaiter(tree, holds...)
	s = start(t, tree, limits)
	c = s.client(t)
	root, err := c.Mount(t.Context(), nil, "/")
	if err != nil {
		t.Fatal(err)
	}
	err = untilThereIsRoom(func() error {
		found, err := c.Lookup(t.Context(), root, "large")
		file = found.Handle
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return s, w, c, root, file
}

// again sends a record as it is, and returns how the call ends.
func again(t *testing.T, c *nfs3test.Client, record []byte) nfs3.Status {
	t.Helper()
	answer, err := c.Send(t.Context(), record)
	if err == nil {
		answer, err = nfs3test.Results(answer)
	}
	if err != nil {
		t.Fatal(err)
	}
	return nfs3.Status(binary.BigEndian.Uint32(answer))
}

func TestTheSameCallAgain(t *testing.T) {
	s, w, c, root, _ := mounted(t, nfs3.Limits{Answers: 2})
	ctx := t.Context()
	if _, err := c.Remove(ctx, root, "a"); err != nil {
		t.Fatal(err)
	}
	remove := c.Last()
	for name, client := range map[string]*nfs3test.Client{"the same connection": c, "another connection": s.client(t)} {
		if got := again(t, client, remove); got != nfs3.OK {
			t.Errorf("%s: got %v", name, got)
		}
	}
	if n := w.counted("Remove"); n != 1 {
		t.Errorf("the handler was asked %d times", n)
	}
	// With another number it is another call, and so are other arguments with the same number.
	if _, err := c.Remove(ctx, root, "a"); err != nfs3.ErrNoEnt {
		t.Errorf("another number: got %v", err)
	}
	if got := again(t, c, bytes.Replace(remove, []byte("\x01a\x00"), []byte("\x01b\x00"), 1)); got != nfs3.OK {
		t.Errorf("another name: got %v", got)
	}
	// Those were two more answers, and there is only room for two.
	if got := again(t, c, remove); got != nfs3.ErrNoEnt {
		t.Errorf("long after it: got %v", got)
	}
	// What changes nothing is asked again.
	before := w.counted("Lookup")
	_, _ = c.Lookup(ctx, root, "b")
	again(t, c, c.Last())
	if n := w.counted("Lookup") - before; n != 2 {
		t.Errorf("Lookup has come %d times", n)
	}
}

func TestAnAnswerIsForgottenAfterAWhile(t *testing.T) {
	_, w, c, root, _ := mounted(t, nfs3.Limits{Remembered: time.Nanosecond})
	if _, err := c.Remove(t.Context(), root, "a"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Millisecond)
	if got := again(t, c, c.Last()); got != nfs3.ErrNoEnt || w.counted("Remove") != 2 {
		t.Errorf("got %v after %d calls", got, w.counted("Remove"))
	}
}

// The connection breaks while the server works. The client sends the call over a new one, and must hear how the first one ends.
func TestTheConnectionBreaksDuringAChange(t *testing.T) {
	s, w, first, root, _ := mounted(t, nfs3.Limits{}, "Remove")
	others := []*nfs3test.Client{s.client(t), s.client(t)}
	ends := make(chan error, 1)
	go func() { _, err := first.Remove(t.Context(), root, "a"); ends <- err }()
	w.waitFor(t, "Remove", 1)
	record := first.Last()
	first.Close()
	if err := <-ends; err == nil {
		t.Fatal("the first one has an answer")
	}
	var all sync.WaitGroup
	for _, c := range others {
		all.Go(func() {
			if got := again(t, c, record); got != nfs3.OK {
				t.Errorf("got %v", got)
			}
		})
	}
	time.Sleep(50 * time.Millisecond) // both wait by now, or it is only a weaker test
	close(w.holds["Remove"])
	all.Wait()
	if n := w.counted("Remove"); n != 1 {
		t.Errorf("the handler was asked %d times", n)
	}
}

// After a break the client sends everything at once that has no answer yet, and the first of that can be a large write that has to wait for a disk. Nobody else may
// wait for it: the client of macOS gives a call 24 seconds, and then the programs of all of them hear an error.
func TestLargeWriteComesFirst(t *testing.T) {
	s, w, old, root, file := mounted(t, nfs3.Limits{}, "Write")
	ends := make(chan error, 1)
	go func() { _, err := old.Write(t.Context(), file, 0, make([]byte, 128<<10), nfs3.FileSync); ends <- err }()
	w.waitFor(t, "Write", 1)
	record := old.Last()
	old.Close()
	if err := <-ends; err == nil {
		t.Fatal("the write has an answer")
	}
	c := s.client(t)
	if err := c.WriteRaw(marked(record)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := c.Lookup(ctx, root, "a"); err != nil {
		t.Errorf("a look behind it: %v", err)
	}
	if _, _, err := c.Rename(ctx, root, "a", root, "c"); err != nil {
		t.Errorf("a rename behind it: %v", err)
	}
	close(w.holds["Write"])
	if got := again(t, c, record); got != nfs3.OK {
		t.Errorf("the write: %v", got)
	}
	if n := w.counted("Write"); n != 1 {
		t.Errorf("the handler was asked %d times", n)
	}
}

// Another user of the computer can know everything that is in the call of the system. So the answer to that is not for them, at no moment.
func TestTheAnswerToAMountIsForOne(t *testing.T) {
	tree := nfs3test.NewTree(nil)
	var asked atomic.Int32
	isIn, goOn := make(chan struct{}), make(chan struct{})
	tree.Before = func(context.Context, string, string) error {
		if asked.Add(1) > 1 {
			return nfs3.ErrAcces // the path works once
		}
		close(isIn)
		<-goOn
		return nil
	}
	s := start(t, tree, nfs3.Limits{})
	c, other := s.client(t), s.client(t)
	ends := make(chan error, 1)
	go func() { _, err := c.Mount(t.Context(), nil, "/"); ends <- err }()
	<-isIn
	during := again(t, other, c.Last())
	close(goOn)
	if err := <-ends; err != nil || during != nfs3.ErrAcces {
		t.Errorf("got %v, and somebody else %v", err, during)
	}
	if after := again(t, other, c.Last()); after != nfs3.ErrAcces {
		t.Errorf("somebody else got %v afterwards", after)
	}
}

// "Ask again" means that nothing has happened. So the next one asks the handler, also with the same number.
func TestAskAgainIsNotRemembered(t *testing.T) {
	tree := nfs3test.NewTree(map[string]string{"a": ""})
	var asked atomic.Int32
	tree.Before = func(context.Context, string, string) error {
		if asked.Add(1) == 1 {
			return nfs3.ErrJukebox
		}
		return nil
	}
	c := start(t, tree, nfs3.Limits{}).client(t)
	if _, err := c.Remove(t.Context(), nfs3.Handle(fmt.Sprintf("%032d", 1)), "a"); err != nfs3.ErrJukebox {
		t.Fatalf("got %v", err)
	}
	if got := again(t, c, c.Last()); got != nfs3.OK {
		t.Errorf("got %v", got)
	}
}

// refusing is a handler that says no to everybody.
type refusing struct{ puppet }

func (*refusing) May(*nfs3.Caller, string) bool { return false }

// Whoever may not ask for something hears that from the server, and no method of the handler has to look.
func TestGateBeforeTheHandler(t *testing.T) {
	h := &refusing{}
	c := start(t, h, nfs3.Limits{}).client(t)
	c.By = &nfs3.Caller{}
	ctx := t.Context()
	_, attrErr := c.GetAttr(ctx, "h")
	_, removeErr := c.Remove(ctx, "h", "a")
	_, _, renameErr := c.Rename(ctx, "h", "a", "h", "b")
	_, readErr := c.Read(ctx, "h", 0, 1)
	_, listErr := c.ReadDir(ctx, "h", 0, nfs3.Verifier{}, true, 100)
	for what, err := range map[string]error{"GETATTR": attrErr, "REMOVE": removeErr, "RENAME": renameErr, "READ": readErr, "READDIRPLUS": listErr} {
		if err != nfs3.ErrAcces {
			t.Errorf("%s: %v", what, err)
		}
	}
	if got := h.asked(); got != nil {
		t.Errorf("the handler was asked for %v", got)
	}
	if err := c.Null(ctx); err != nil {
		t.Errorf("a call that asks for nothing: %v", err)
	}
}

// Reads that take long hold nobody else up, and those that are too many hear that they should come again. Nobody waits without an answer.
func TestSlowHandler(t *testing.T) {
	s, w, c, root, file := mounted(t, nfs3.Limits{Calls: 8, Content: 4000}, "Read", "GetAttr")
	ctx := t.Context()
	reads := make(chan error, 4)
	for i := range 4 {
		go func() {
			r, err := c.Read(ctx, file, uint64(i), 8)
			if err == nil && string(r.Data) != "8 bytes 8 bytes "[i:i+8] {
				err = fmt.Errorf("read %d has %q", i, r.Data)
			}
			reads <- err
		}()
	}
	w.waitFor(t, "Read", 4)
	if _, err := c.Lookup(ctx, root, "a"); err != nil {
		t.Errorf("Lookup beside them: got %v", err)
	}
	// These four have 32 bytes, so there are 3968 left.
	for name, call := range map[string]func(size int) error{
		"Read": func(size int) error { _, err := c.Read(ctx, root, 0, uint32(size)); return err },
		"Write": func(size int) error {
			_, err := c.Write(ctx, file, 4096, make([]byte, size), nfs3.Unstable)
			return err
		},
		"ReadDir": func(size int) error {
			c.ListSize = uint32(size)
			_, err := c.ReadDir(ctx, root, 0, nfs3.Verifier{}, false, 0)
			return err
		},
	} {
		if err := call(3969); err != nfs3.ErrJukebox {
			t.Errorf("%s of too much: got %v", name, err)
		}
		if name != "Read" { // it would be held up
			if err := untilThereIsRoom(func() error { return call(3968) }); err != nil {
				t.Errorf("%s of all that is left: got %v", name, err)
			}
		}
	}
	// Now all calls are used up.
	attrs := make(chan error, 4)
	for range 4 {
		go func() { attrs <- untilThereIsRoom(func() error { _, err := c.GetAttr(ctx, file); return err }) }()
	}
	w.waitFor(t, "GetAttr", 4)
	for name, call := range map[string]func() error{
		"Lookup": func() error { _, err := c.Lookup(ctx, root, "a"); return err },
		"Remove": func() error { _, err := c.Remove(ctx, root, "a"); return err },
		"Rename": func() error { _, _, err := c.Rename(ctx, root, "a", root, "b"); return err },
		"Read":   func() error { _, err := c.Read(ctx, file, 0, 8); return err },
	} {
		if err := call(); err != nfs3.ErrJukebox {
			t.Errorf("%s: got %v", name, err)
		}
	}
	if err := c.Null(ctx); err != nil {
		t.Errorf("is the server there: got %v", err)
	}
	if _, err := c.Mount(ctx, nil, "/"); err != nfs3.ErrServerFault { // MOUNT cannot say that the client should come again
		t.Errorf("Mount: got %v", err)
	}
	if _, err := s.client(t).Mount(ctx, nil, "/"); err != nil {
		t.Errorf("Mount over a new connection: got %v", err)
	}
	close(w.holds["Read"])
	close(w.holds["GetAttr"])
	for range 4 {
		if err := errors.Join(<-reads, <-attrs); err != nil {
			t.Error(err)
		}
	}
	if err := untilThereIsRoom(func() error { _, err := c.Read(ctx, file, 0, 8); return err }); err != nil {
		t.Errorf("afterwards: got %v", err)
	}
}

// untilThereIsRoom asks again as long as the server wants that. A call takes its place with it until its answer is out, so it can still be
// there afterwards.
func untilThereIsRoom(call func() error) (err error) {
	for begin := time.Now(); time.Since(begin) < 10*time.Second; {
		if err = call(); err != nfs3.ErrJukebox {
			break
		}
	}
	return err
}

func TestManyReadsAtOnce(t *testing.T) {
	s, _, c, _, file := mounted(t, nfs3.Limits{})
	clients := []*nfs3test.Client{c, s.client(t)}
	// The first connection has already mounted the volume. Give the second
	// one a successful call too, before the burst of 100 reads per connection.
	// TestStrangerGoesWhileAllCallsWait covers the lower limit before that.
	if _, err := clients[1].GetAttr(t.Context(), file); err != nil {
		t.Fatal(err)
	}
	want := strings.Repeat("8 bytes ", nfs3.MostData/8)
	var all sync.WaitGroup
	for i := range 200 {
		all.Go(func() {
			size := []uint32{1, 4097, 32 << 10, 100_000}[i%4]
			offset := uint64(i * 5003)
			r, err := clients[i%2].Read(t.Context(), file, offset, size)
			end := min(offset+uint64(size), uint64(len(want)))
			if err != nil || string(r.Data) != want[offset:end] || r.IsEnd != (end == uint64(len(want))) {
				t.Errorf("read %d at %d: got %d bytes, end %v, %v", size, offset, len(r.Data), r.IsEnd, err)
			}
		})
	}
	all.Wait()
	if got, err := c.ReadAll(t.Context(), file, 1<<20); err != nil || string(got) != want {
		t.Errorf("the whole file: got %d bytes, %v", len(got), err)
	}
}

// A socket in a folder of the user is a door to which no other user of the computer comes. The source of macOS has it for NFS too.
func TestOverASocketInAFolder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nfs")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Skip(err) // the path can be too long
	}
	content := strings.Repeat("8 bytes ", 100_000)
	s := nfs3.Serve(l, nfs3test.NewTree(map[string]string{"a": content}), slog.New(slog.DiscardHandler))
	defer s.Close()
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	c := nfs3test.New(conn)
	defer c.Close()
	root, err := c.Mount(t.Context(), nil, "/")
	if err != nil {
		t.Fatal(err)
	}
	found, err := c.Lookup(t.Context(), root, "a")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := c.ReadAll(t.Context(), found.Handle, 300_001); err != nil || string(got) != content {
		t.Errorf("got %d bytes, %v", len(got), err)
	}
}

// 16 reads at the same time, as macOS does it for one file.
func BenchmarkRead(b *testing.B) {
	file := bytes.Repeat([]byte("8 bytes "), 128<<10/8)
	c := start(b, &puppet{told: told{give: []any{nfs3.Read{Data: file}}}}, nfs3.Limits{}).client(b)
	b.SetBytes(int64(len(file)))
	b.SetParallelism(16)
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if _, err := c.Read(b.Context(), "f", 0, uint32(len(file))); err != nil {
				b.Error(err)
			}
		}
	})
}

func TestClose(t *testing.T) {
	tree := nfs3test.NewTree(map[string]string{"a": ""})
	w := newWaiter(tree, "GetAttr", "Remove", "Access")
	s := start(t, tree, nfs3.Limits{})
	root := nfs3.Handle(fmt.Sprintf("%032d", 1))
	stubborn := make(chan struct{})
	before := tree.Before
	tree.Before = func(ctx context.Context, call, name string) error {
		err := before(ctx, call, name)
		if call == "Access" {
			<-stubborn
		}
		return err
	}
	c, other := s.client(t), s.client(t)
	ends := make(chan error, 4)
	go func() { _, err := c.GetAttr(t.Context(), root); ends <- err }()
	go func() { _, err := c.Remove(t.Context(), root, "a"); ends <- err }()
	go func() { _, _, err := other.Access(t.Context(), nil, root, 1); ends <- err }()
	for range 3 {
		<-w.came
	}
	s.Close()
	s.Close()
	for range 3 {
		if err := <-ends; err == nil {
			t.Error("a call has an answer")
		}
	}
	select {
	case <-s.Ended():
		t.Error("it has ended, although the handler still works")
	case <-time.After(50 * time.Millisecond):
	}
	close(stubborn)
	<-s.Ended()
	if conn, err := net.Dial("tcp", s.addr); err == nil {
		conn.Close()
		t.Error("somebody can still connect")
	}
}

// A read is for nobody when its connection is gone.
func TestContextOfARead(t *testing.T) {
	s, w, c, root, file := mounted(t, nfs3.Limits{Calls: 1}, "Read")
	go func() {
		_ = untilThereIsRoom(func() error { _, err := c.Read(t.Context(), file, 0, 1); return err })
	}()
	w.waitFor(t, "Read", 1)
	c.Close()
	other := s.client(t)
	if err := untilThereIsRoom(func() error { _, err := other.GetAttr(t.Context(), root); return err }); err != nil {
		t.Errorf("the only place is still taken: %v", err)
	}
}

func TestWhatIsChangedOnTheWay(t *testing.T) {
	p := &puppet{told: told{give: []any{nfs3.List{Directory: attr(1), IsEnd: true}}}}
	c := start(t, p, nfs3.Limits{}).client(t)
	c.ListSize, c.NamesSize = 1<<20, 32<<10
	verifier := nfs3.Verifier{1}
	for cookie, want := range map[uint64][]any{
		0: {nfs3.Handle("d"), uint64(0), nfs3.Verifier{}, true, 1170}, 2: {nfs3.Handle("d"), uint64(0), nfs3.Verifier{}, true, 1170},
		3: {nfs3.Handle("d"), uint64(3), verifier, true, 1170},
	} {
		if _, err := c.ReadDir(t.Context(), "d", cookie, verifier, true, 0); err != nil || !slices.Equal(p.asked()[1:], want) {
			t.Errorf("after %d: the handler was asked %v, not %v, %v", cookie, p.asked()[1:], want, err)
		}
	}
	p.tell(nil, nfs3.FSInfo{MostRead: 1 << 30, BestRead: 65536})
	const most = nfs3.MostData
	if i, err := c.FSInfo(t.Context(), "f"); err != nil || i != (nfs3.FSInfo{MostRead: most, BestRead: 65536, MostWrite: most, BestWrite: most, BestList: most}) {
		t.Errorf("FSInfo: got %+v, %v", i, err)
	}
	p.tell(nil, nfs3.AccessRead|nfs3.AccessModify, attr(1))
	if may, _, err := c.Access(t.Context(), nil, "f", nfs3.AccessRead|nfs3.AccessLookup); may != nfs3.AccessRead || err != nil {
		t.Errorf("Access: got %v, %v", may, err)
	}
}

func TestTooManyConnections(t *testing.T) {
	s, _, c, root, _ := mounted(t, nfs3.Limits{Connections: 3})
	strangers := []*nfs3test.Client{s.client(t), s.client(t)}
	for _, stranger := range strangers {
		if err := stranger.Null(t.Context()); err != nil {
			t.Fatal(err)
		}
		// Nobody becomes known with a handle that is wrong, or with a call that never works.
		if _, err := stranger.GetAttr(t.Context(), "wrong"); err != nfs3.ErrStale {
			t.Fatalf("got %v", err)
		}
	}
	late := s.client(t)
	if err := late.Null(t.Context()); err != nil {
		t.Fatalf("the client cannot come back: %v", err)
	}
	<-strangers[0].Gone()
	if _, err := late.GetAttr(t.Context(), root); err != nil {
		t.Fatal(err)
	}
	if _, err := s.client(t).GetAttr(t.Context(), root); err != nil {
		t.Fatalf("the client cannot come back: %v", err)
	}
	<-strangers[1].Gone()
	// All of them are the client now.
	<-s.client(t).Gone()
	for _, c := range []*nfs3test.Client{c, late} {
		if _, err := c.GetAttr(t.Context(), root); err != nil {
			t.Errorf("one that has a right to be there: %v", err)
		}
	}
}

// pipes is a listener whose connections keep nothing on the way: an answer that nobody reads is not out.
type pipes struct {
	noListener
	conns chan net.Conn
}

func (p pipes) Accept() (net.Conn, error) {
	select {
	case conn := <-p.conns:
		return conn, nil
	case <-p.closed:
		return nil, net.ErrClosed
	}
}

func (p pipes) connect() net.Conn {
	ours, theirs := net.Pipe()
	p.conns <- theirs
	return ours
}

// A client that takes no answers holds up neither the memory nor the others for ever.
func TestAnswersThatNobodyTakes(t *testing.T) {
	const unread = 300 * time.Millisecond
	l := pipes{noListener{make(chan struct{})}, make(chan net.Conn)}
	tree := nfs3test.NewTree(map[string]string{"a": strings.Repeat("a", 100)})
	s := nfs3.ServeWith(l, tree, slog.New(slog.DiscardHandler), nfs3.Limits{Content: 100, Unread: unread})
	defer s.Close()
	c := nfs3test.New(l.connect())
	defer c.Close()
	root, err := c.Mount(t.Context(), nil, "/")
	if err != nil {
		t.Fatal(err)
	}
	found, err := c.Lookup(t.Context(), root, "a")
	if err != nil {
		t.Fatal(err)
	}
	read := func() error { _, err := c.Read(t.Context(), found.Handle, 0, 100); return err }
	if err := read(); err != nil {
		t.Fatal(err)
	}
	stuck := l.connect()
	for s.Taken() > 0 { // the client has its answer a moment before the server has the memory back
		time.Sleep(time.Millisecond)
	}
	begin := time.Now()
	if _, err := stuck.Write(marked(c.Last())); err != nil {
		t.Fatal(err)
	}
	for s.Taken() == 0 && time.Since(begin) < unread { // until that answer has it
		time.Sleep(time.Millisecond)
	}
	if err := untilThereIsRoom(read); err != nil || time.Since(begin) < unread {
		t.Errorf("after %v: got %v", time.Since(begin), err)
	}
	if _, err := stuck.Read(make([]byte, 1000)); err == nil {
		t.Error("the connection is still there")
	}
}

// Another program that sends calls and reads nothing gets no place that the client needs.
func TestStrangersHoldUpOnlyThemselves(t *testing.T) {
	l := pipes{noListener{make(chan struct{})}, make(chan net.Conn)}
	tree := nfs3test.NewTree(map[string]string{"a": "a"})
	s := nfs3.ServeWith(l, tree, slog.New(slog.DiscardHandler), nfs3.Limits{Calls: 1})
	defer s.Close()
	c := nfs3test.New(l.connect())
	defer c.Close()
	root, err := c.Mount(t.Context(), nil, "/")
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		stranger := l.connect()
		defer stranger.Close()
		record := c.Record(nfs3test.NFS, 3, 0, nil, nil)
		if i == 2 { // a write, for which the server must keep only one in memory
			record = append(c.Record(nfs3test.NFS, 3, 7, nil, nil), make([]byte, 1<<20)...)
		}
		sent := 0
		for _ = stranger.SetWriteDeadline(time.Now().Add(100 * time.Millisecond)); sent < 1000; sent++ {
			if _, err := stranger.Write(marked(record)); err != nil {
				break
			}
		}
		if i < 2 && (sent < 10 || sent > 100) || i == 2 && sent > 2 {
			t.Errorf("stranger %d could send %d calls", i, sent)
		}
		if err := untilThereIsRoom(func() error { _, err := c.GetAttr(t.Context(), root); return err }); err != nil {
			t.Fatalf("beside a stranger: %v", err)
		}
	}
}

// A connection that has not got its first answer yet can go away while all its calls wait for the handler.
func TestStrangerGoesWhileAllCallsWait(t *testing.T) {
	tree := nfs3test.NewTree(nil)
	began := make(chan context.Context, 2)
	tree.Before = func(ctx context.Context, _, _ string) error {
		began <- ctx
		<-ctx.Done()
		return nfs3.ErrIO
	}
	c := start(t, tree, nfs3.Limits{Strange: 1}).client(t)
	go func() { _, _ = c.GetAttr(t.Context(), "first") }()
	first := <-began
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if _, err := c.GetAttr(ctx, "second"); err != nfs3.ErrJukebox {
		t.Errorf("when all places are taken: %v", err)
	}
	if _, err := c.Write(ctx, "third", 0, make([]byte, 64<<10), nfs3.Unstable); err != nfs3.ErrJukebox {
		t.Errorf("a large call when all places are taken: %v", err)
	}
	c.Close()
	select {
	case <-first.Done():
	case <-time.After(2 * time.Second):
		t.Error("the first call still waits after the connection has gone")
	}
}

// A read of a stranger has no handle that is right, and so nothing comes of it. It must not keep the memory that it has asked for until its answer is out.
func TestStrangersKeepNoMemory(t *testing.T) {
	l := pipes{noListener{make(chan struct{})}, make(chan net.Conn)}
	tree := nfs3test.NewTree(map[string]string{"a": strings.Repeat("a", 100)})
	s := nfs3.ServeWith(l, tree, slog.New(slog.DiscardHandler), nfs3.Limits{})
	defer s.Close()
	c := nfs3test.New(l.connect())
	defer c.Close()
	root, err := c.Mount(t.Context(), nil, "/")
	if err != nil {
		t.Fatal(err)
	}
	found, err := c.Lookup(t.Context(), root, "a")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Read(t.Context(), found.Handle, 0, 1<<20); err != nil {
		t.Fatal(err)
	}
	read := []byte(strings.Replace(string(c.Last()), string(found.Handle), strings.Repeat("?", len(found.Handle)), 1))
	for range 5 {
		stranger := l.connect()
		defer stranger.Close()
		_ = stranger.SetWriteDeadline(time.Now().Add(100 * time.Millisecond))
		for {
			if _, err := stranger.Write(marked(read)); err != nil {
				break
			}
		}
	}
	for range 3 {
		if _, err := c.Read(t.Context(), found.Handle, 0, 100); err != nil {
			t.Fatalf("beside strangers that take no answers: %v", err)
		}
	}
}

func TestGarbage(t *testing.T) {
	s, _, c, root, _ := mounted(t, nfs3.Limits{})
	for name, b := range map[string][]byte{
		"HTTP":                    []byte("GET / HTTP/1.1\r\nHost: localhost\r\n\r\n"),
		"a record without a call": marked(nil),
		"a short record":          marked([]byte("abcdefgh")),
		"an answer":               marked(plain(t, "0000002a 00000001 00000002 000186a3 00000003 00000000"+noAuth)),
		"a record of 2 GiB":       {0xff, 0xff, 0xff, 0xff, 1, 2, 3},
		"empty fragments":         make([]byte, 400),
		"too many fragments":      bytes.Repeat(append([]byte{0, 0x10, 0, 0}, make([]byte, 1<<20)...), 2),
	} {
		conn, err := net.Dial("tcp", s.addr)
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		_, _ = conn.Write(b)
		// The end can come as a reset, because not everything was read.
		if got, err := io.ReadAll(conn); len(got) > 0 || errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("%s: got %x, %v", name, got, err)
		}
		conn.Close()
	}
	// A call in many fragments is a call.
	if _, err := c.GetAttr(t.Context(), root); err != nil {
		t.Fatal(err)
	}
	record := c.Last()
	other := s.client(t)
	var pieces []byte
	for i, b := range record[:len(record)-1] {
		pieces = append(pieces, 0, 0, 0, 1, b)
		if i == 5 {
			if err := other.WriteRaw(pieces); err != nil {
				t.Fatal(err)
			}
			pieces = nil
		}
	}
	pieces = append(pieces, 0x80, 0, 0, 1, record[len(record)-1])
	if err := other.WriteRaw(append(pieces, marked(other.Record(nfs3test.NFS, 3, 0, nil, nil))...)); err != nil {
		t.Fatal(err)
	}
	if _, err := other.GetAttr(t.Context(), root); err != nil {
		t.Errorf("after a call in pieces: got %v", err)
	}
}

// Whoever says that much comes gets no memory for that.
func TestMemoryForWhatIsOnlySaid(t *testing.T) {
	s := nfs3.ServeWith(noListener{make(chan struct{})}, nfs3test.NewTree(nil), slog.New(slog.DiscardHandler), nfs3.Limits{})
	defer s.Close()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range 100 {
		s.Answers([]byte{0x80, 0x10, 0, 0, 1, 2, 3})
	}
	runtime.ReadMemStats(&after)
	if each := (after.TotalAlloc - before.TotalAlloc) / 100; each > 200<<10 {
		t.Errorf("each one has cost %d KiB", each>>10)
	}
}

type noListener struct{ closed chan struct{} }

func (l noListener) Accept() (net.Conn, error) { <-l.closed; return nil, net.ErrClosed }
func (l noListener) Close() error              { close(l.closed); return nil }
func (l noListener) Addr() net.Addr            { return &net.TCPAddr{} }

// Whatever comes, the handler never fails, and every answer is one.
func FuzzServer(f *testing.F) {
	for _, record := range captured(f) {
		f.Add(marked(record))
	}
	all := captured(f)
	f.Add(slices.Concat(marked(all["CREATE"]), marked(all["LOOKUP"]), marked(all["WRITE"]), marked(all["CREATE"])))
	// The same calls with handles that the tree has.
	for _, name := range []string{"READDIRPLUS", "READ", "WRITE", "SETATTR", "RENAME", "LINK"} {
		f.Add(marked(bytes.ReplaceAll(all[name], []byte("60"), []byte("00"))))
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		log := &faults{}
		tree := nfs3test.NewTree(map[string]string{"a": "aaa", "d/b": "bbb"})
		s := nfs3.ServeWith(noListener{make(chan struct{})}, tree, slog.New(slog.NewTextHandler(log, nil)), nfs3.Limits{Calls: 4})
		defer s.Close()
		out := s.Answers(in)
		if text := log.taken(); text != "" {
			t.Errorf("the server has said: %s", text)
		}
		for n := 0; len(out) > 0; n++ {
			if len(out) < 4 || out[0]&0x80 == 0 {
				t.Fatalf("answer %d has no mark: %x", n, out)
			}
			size := int(binary.BigEndian.Uint32(out) &^ (1 << 31))
			if size > len(out)-4 || size%4 != 0 || size < 20 {
				t.Fatalf("answer %d has %d bytes, and %d are there", n, size, len(out)-4)
			}
			if _, err := nfs3test.Results(out[4 : 4+size]); err != nil {
				if _, ok := errors.AsType[*nfs3test.Refused](err); !ok {
					t.Fatalf("answer %d: %v", n, err)
				}
			}
			out = out[4+size:]
		}
	})
}
