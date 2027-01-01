package nfsfront

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
	"github.com/dogukanveziroglu/filebridge/internal/nfs3/nfs3test"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// TestWholeWritingModel lets programs save in two volumes that show the same files, through the client that does what that of macOS does and a real connection to
// the server of the front, while somebody else saves at the server, that is slow, silent or cut, the connection of the client breaks, and programs are killed.
//
// What a program was told is saved is at the server at the end, or in the list, or programs have replaced it since. Nothing that somebody else has saved is gone:
// what programs have replaced is in the trash. And the server has never got half of a file.
//
// FILEBRIDGE_WHOLE_WRITE_SEEDS=100-200 runs others than usual.
func TestWholeWritingModel(t *testing.T) {
	first, last := 0, 4
	if from, to, ok := strings.Cut(os.Getenv("FILEBRIDGE_WHOLE_WRITE_SEEDS"), "-"); ok {
		first, _ = strconv.Atoi(from)
		last, _ = strconv.Atoi(to)
	}
	for seed := first; seed < last; seed++ {
		t.Run(strconv.Itoa(seed), func(t *testing.T) {
			t.Parallel()
			newWholeWriting(t, uint64(seed)).run()
		})
	}
}

type wholeWriting struct {
	*testing.T
	to     *reach
	root   string
	slow   atomic.Int64
	mounts []*wiredMount

	mu     sync.Mutex
	random *rand.Rand
	number int
	saved  map[string][]string // by the name: the last text that a program was told is saved, and all after it that ended with an error
	lines  []string            // those of the log
	theirs map[string][]string // what somebody else has saved, by the name
	saves  int
	errs   map[string]int
	killed int
}

// wiredMount is a volume with a client that comes over a socket.
type wiredMount struct {
	*client
	h      *handler
	server *nfs3.Server
	wire   *nfs3test.Client
	prefix string // of the names of the other one
}

func newWholeWriting(t *testing.T, seed uint64) *wholeWriting {
	w := &wholeWriting{T: t, root: t.TempDir(), random: rand.New(rand.NewPCG(seed, 11)), saved: map[string][]string{}, theirs: map[string][]string{}, errs: map[string]int{}}
	if err := os.Mkdir(filepath.Join(w.root, "docs"), 0o700); err != nil {
		t.Fatal(err)
	}
	takesTime := func() {
		if most := w.slow.Load(); most > 0 {
			time.Sleep(time.Duration(rand.Int64N(most)))
		}
	}
	w.to = overSFTP(t, testssh.Config{Dir: w.root, OnList: func(string) { takesTime() }, OnStat: func(string) { takesTime() }})
	all := w.to.writes(t, "")
	w.mounts = append(w.mounts, w.mount(all, "docs/"), w.mount(w.to.writesBeside(t, all, "docs"), ""))
	return w
}

func (w *wholeWriting) mount(v volume.Writable, prefix string) *wiredMount {
	m := &wiredMount{prefix: prefix}
	h, path := NewHandler(v, volume.Mount{Volume: "v_" + prefix, Name: "NAS"})
	m.h = h.(*handler)
	m.h.deafens()
	theirs := &theirPrograms{c: func() *client { return m.client }, told: map[*func(int, bool)]bool{}}
	m.h.programs, m.h.deafens = theirs, theirs.hears(m.h.hasEnded)
	dir, err := os.MkdirTemp("/tmp", "fb-")
	if err != nil {
		w.Fatal(err)
	}
	at := filepath.Join(dir, "nfs")
	l, err := net.Listen("unix", at)
	if err != nil {
		w.Fatal(err)
	}
	log := &lines{}
	m.server = nfs3.Serve(l, h, slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelWarn})))
	dial := func() (net.Conn, error) { return net.Dial("unix", at) }
	conn, err := dial()
	if err != nil {
		w.Fatal(err)
	}
	m.wire = nfs3test.New(conn)
	m.wire.By, m.wire.Again = ours, dial
	top, err := m.wire.Mount(context.Background(), ours, path)
	if err != nil {
		w.Fatal(err)
	}
	m.client = newClient(m.wire, top)
	m.client.size, m.client.programs = 16<<10, theirs
	w.Cleanup(func() {
		m.server.Close()
		m.wire.Again = nil
		m.wire.Close()
		<-m.server.Ended()
		m.h.Close()
		os.RemoveAll(dir)
		if text := log.String(); text != "" {
			w.Errorf("the server of the front has said: %s", text)
		}
	})
	return m
}

func (w *wholeWriting) n(most int) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.random.IntN(most)
}

// text is a new content, which says whether it is whole.
func (w *wholeWriting) text(who string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.number++
	return strings.Repeat(fmt.Sprintf("%s %d ", who, w.number), []int{1, 50, 9000}[w.random.IntN(3)]) + "end"
}

func (w *wholeWriting) run() {
	end := time.Now().Add(20 * time.Second)
	isTime := func() bool { return time.Now().Before(end) && !w.Failed() }
	var all sync.WaitGroup
	for i := range 5 {
		all.Go(func() {
			for isTime() {
				w.saves1(w.mounts[i%2], 10+i, fmt.Sprintf("program%d", i))
				time.Sleep(time.Duration(w.n(200)) * time.Millisecond)
			}
		})
	}
	all.Go(func() {
		for isTime() {
			w.somebodyElse()
			time.Sleep(time.Duration(300+w.n(1500)) * time.Millisecond)
		}
	})
	all.Go(func() {
		for time.Sleep(2 * time.Second); isTime(); time.Sleep(time.Duration(w.n(3000)) * time.Millisecond) {
			switch w.n(5) {
			case 0:
				w.mounts[w.n(2)].wire.Close()
			case 1:
				w.slow.Store(int64(2 * time.Second))
				time.Sleep(time.Duration(w.n(5000)) * time.Millisecond)
				w.slow.Store(0)
			case 2:
				w.to.server.Freeze()
				time.Sleep(time.Duration(w.n(5000)) * time.Millisecond)
				w.to.server.Unfreeze()
			default:
				w.to.server.DropConnections()
			}
		}
	})
	all.Wait()
	w.to.server.Unfreeze()
	w.slow.Store(0)
	w.checks()
}

// saves1 is one save of a program, in one of the ways that programs have.
func (w *wholeWriting) saves1(m *wiredMount, pid int, me string) {
	how := []string{"new", "again", "again", "over", "over", "log", "theirs", "killed", "gone"}[w.n(9)]
	name, text := fmt.Sprintf("%s-%d", me, w.n(4)), w.text(me)
	writes := func(name, text string) error {
		o, err := m.openFor(pid, m.prefix+name, "wct")
		if err != nil {
			return err
		}
		if err := o.write([]byte(text)); err != nil {
			return errors.Join(err, o.close())
		}
		return o.close()
	}
	var err error
	switch how {
	case "new":
		w.mu.Lock()
		name = fmt.Sprintf("%s-new-%d", me, w.number)
		w.mu.Unlock()
		err = writes(name, text)
	case "again":
		err = writes(name, text)
	case "over":
		if err = writes(name+".tmp", text); err != nil {
			w.hears(how, err)
			return // the old one is still there
		}
		err = m.rename(m.prefix+name+".tmp", m.prefix+name)
	case "log":
		line := fmt.Sprintf("%s says %d\n", me, w.n(1<<30))
		o, openErr := m.openFor(pid, m.prefix+"log of "+me, "ac")
		if err = openErr; err == nil {
			err = errors.Join(o.write([]byte(line)), o.close())
		}
		if err == nil {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.lines = append(w.lines, line)
			return
		}
		w.hears(how, err)
		return
	case "theirs": // it reads a file of somebody else and saves it again
		name = fmt.Sprintf("theirs-%d", w.n(3))
		o, openErr := m.openFor(pid, m.prefix+name, "r")
		if openErr != nil {
			return
		}
		_, _ = o.read(1<<20, 0)
		_ = o.close()
		err = writes(name, text)
		w.hears(how, err)
		return // somebody else can have replaced it since
	case "killed":
		o, openErr := m.openFor(pid*100+w.n(100), m.prefix+name, "wct")
		if openErr != nil {
			return
		}
		_ = o.write([]byte(text[:len(text)/2]))
		time.Sleep(time.Duration(400+w.n(400)) * time.Millisecond) // nobody can know it of one that was not seen with the file
		m.kill(o.pid, o)
		w.mu.Lock()
		w.killed++
		w.mu.Unlock()
		return
	case "gone":
		if err = m.remove(m.prefix + name); err == nil {
			text = "" // it is not there
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err == nil {
		w.saves++
		w.saved[name] = []string{text}
		return
	}
	w.errs[how+": "+err.Error()]++
	if len(w.saved[name]) > 0 {
		w.saved[name] = append(w.saved[name], text) // it can have happened
		if how == "gone" {
			w.saved[name][len(w.saved[name])-1] = ""
		}
	}
}

func (w *wholeWriting) hears(how string, err error) {
	if err != nil {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.errs[how+": "+err.Error()]++
	}
}

func (w *wholeWriting) somebodyElse() {
	name, text := fmt.Sprintf("theirs-%d", w.n(3)), w.text("somebody")
	at, from := filepath.Join(w.root, "docs", name), filepath.Join(w.root, "of somebody")
	if err := os.WriteFile(from, []byte(text), 0o600); err != nil {
		w.Error(err)
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	// He looks at what he replaces: only what is still there at the end, or what a program has replaced, has to be somewhere.
	was, _ := os.ReadFile(at)
	if err := os.Rename(from, at); err != nil {
		w.Error(err)
	}
	w.theirs[name] = append(w.theirs[name], text)
	for n, text := range w.theirs[name][:len(w.theirs[name])-1] {
		if text == string(was) { // he has replaced it himself
			w.theirs[name][n] = ""
		}
	}
}

// checks looks for everything that has to be somewhere.
func (w *wholeWriting) checks() {
	listed := map[string][]string{}
	for _, c := range w.to.sent(w.T) {
		text := w.contentOf(c)
		name := filepath.Base(c.At.Path)
		if c.State == wire.ChangeInterrupted && !strings.HasPrefix(name, "log of") && !strings.HasSuffix(text, "end") {
			continue // half of a file, of a program that was killed
		}
		listed[name] = append(listed[name], text)
	}
	all, everywhere := filesIn(w.T, filepath.Join(w.root, "docs")), map[string]bool{}
	err := filepath.WalkDir(w.root, func(at string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		text, err := os.ReadFile(at)
		everywhere[string(text)] = true
		if len(text) > 0 && !strings.HasSuffix(string(text), "end") && !strings.Contains(at, "log of") { // the trash has all that the server has had
			w.Errorf("the server has had a part of a file: %s, %d bytes, %.50q", at, len(text), text)
		}
		return err
	})
	if err != nil {
		w.Fatal(err)
	}
	var log strings.Builder
	for name, text := range all {
		isLog := strings.HasPrefix(name, "log of")
		if isLog {
			log.WriteString(text)
		} else if !strings.HasSuffix(text, "end") {
			w.Errorf("the server has a part of %s: %d bytes, %.50q", name, len(text), text)
		}
		if strings.Contains(name, "conflict") && !strings.HasPrefix(name, "theirs") {
			w.Errorf("a conflict with nobody: %s", name)
		}
		if strings.HasPrefix(name, ".nfs") {
			w.Errorf("the server has %s", name)
		}
	}
	for name, texts := range listed {
		if strings.HasPrefix(name, "log of") {
			log.WriteString(strings.Join(texts, ""))
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	lost := 0
	for name, texts := range w.saved {
		isRight := false
		for _, text := range texts {
			got, isThere := all[name]
			isRight = isRight || isThere && got == text || !isThere && text == ""
			for _, other := range listed[name] {
				isRight = isRight || other == text
			}
		}
		if !isRight {
			lost++
			w.Errorf("%s: a program was told that %.40q (%d bytes) is saved, and %d steps after it had an error; the server has %.40q (%d bytes)", name, texts[0], len(texts[0]), len(texts)-1, all[name], len(all[name]))
		}
	}
	for _, line := range w.lines {
		if !strings.Contains(log.String(), line) {
			lost++
			w.Errorf("the line %q is lost", line)
		}
	}
	for name, texts := range w.theirs {
		for _, text := range texts {
			if text != "" && !everywhere[text] {
				lost++
				w.Errorf("%s: what somebody else has saved is nowhere: %.40q", name, text)
			}
		}
	}
	w.Logf("%d saves, %d lines, %d programs killed, %d lost; errors: %v", w.saves, len(w.lines), w.killed, lost, w.errs)
}

func (w *wholeWriting) contentOf(c changes.Change) string {
	f, err := servers.spool.Open(c.Newest())
	if err != nil {
		w.Errorf("the content of %s: %v", c.At.Path, err)
		return ""
	}
	defer f.Close()
	var text bytes.Buffer
	p := make([]byte, 64<<10)
	for off := int64(0); ; off += int64(len(p)) {
		n, err := f.ReadAt(p, off)
		text.Write(p[:n])
		if err != nil {
			return text.String()
		}
	}
}
