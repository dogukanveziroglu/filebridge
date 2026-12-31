package winfspfront

import (
	"bytes"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// TestWholeWritingModel lets programs save on two drives that show the same files, through the driver in memory, while somebody else saves at the server, that is
// slow, silent or cut, programs are killed, and a drive goes and comes back.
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
	drives []*saving
	views  []volume.Writable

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
	w.views = []volume.Writable{all, w.to.writesBeside(t, all, "docs")}
	for _, v := range w.views {
		s := &saving{T: t, root: w.root, to: w.to, server: w.to.server, nodes: map[string]*fcb{}, who: map[int]*somebody{}}
		s.mount(v)
		w.drives = append(w.drives, s)
	}
	return w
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
				w.saves1(w.drives[i%2], []string{"docs/", ""}[i%2], 10+i, fmt.Sprintf("program%d", i))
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
				i := w.n(2)
				w.drives[i].comesBack(w.views[i], time.Duration(w.n(300))*time.Millisecond)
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
func (w *wholeWriting) saves1(s *saving, folder string, pid int, me string) {
	how := []string{"new", "again", "again", "over", "over", "log", "theirs", "killed", "gone", "memory"}[w.n(10)]
	name, text := fmt.Sprintf("%s-%d", me, w.n(4)), w.text(me)
	writes := func(name, text string) error { return s.savesAs(pid, folder+name, text) }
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
		err = s.rename(pid, folder+name+".tmp", folder+name, true)
	case "log":
		line := fmt.Sprintf("%s says %d\n", me, w.n(1<<30))
		h, openErr := s.openFor(pid, folder+"log of "+me, appendsData, opensOrMakes, 0)
		if err = openErr; err == nil {
			err = h.writeAt(line, volume.AtEnd)
			h.close()
		}
		if err == nil {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.lines = append(w.lines, line)
			return
		}
		w.hears(how, err)
		return
	case "memory": // it writes the last part into its memory of the file, after it has closed that
		h, openErr := s.openFor(pid, folder+name, usual, overwritesOrMakes, 0)
		if err = openErr; err == nil {
			err = h.write(text[:len(text)-3] + "...")
			h.cleanUp()
			if err == nil {
				err = h.fromMemory("end", int64(len(text)-3))
			}
			h.release()
		}
	case "theirs": // it reads a file of somebody else and saves it again
		name = fmt.Sprintf("theirs-%d", w.n(3))
		if _, err := s.reads(pid, folder+name); err != nil {
			return
		}
		w.hears(how, writes(name, text))
		return // somebody else can have replaced it since
	case "killed":
		w.mu.Lock()
		w.killed++
		pid := 1000 + w.killed
		w.mu.Unlock()
		h, openErr := s.openFor(pid, folder+name, writesData, overwritesOrMakes, 0)
		if openErr != nil {
			return
		}
		_ = h.write(text[:len(text)/2])
		time.Sleep(time.Duration(w.n(400)) * time.Millisecond)
		s.somebody(pid).ends(isKilled)
		h.close()
		return
	case "gone":
		if err = s.remove(pid, folder+name); err == nil {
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
