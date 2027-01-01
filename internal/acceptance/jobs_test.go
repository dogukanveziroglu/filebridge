//go:build unix

package acceptance

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests compare two folders and make the second one like the first, see docs/design/sync.md, with the built program and with each kind of server
// that people have. Nobody asks the engine what is there: they look at the disk of the server, or into its bucket. The question is always the same: is
// every content that was at one of the two sides still at a side or in a trash, and did the plan say what would happen?
//
// They are a part of their own in scripts/test.sh, so their names begin with TestJobs.

// aSide is a folder that a job compares, and the way of another program to it.
type aSide struct {
	e      *engine
	at     wire.Location
	disk   string         // the folder on the disk, as plain knows it, or ""
	store  *s3test.Server // or the store that has it, with what all of its keys begin with
	prefix string
	line   *cable // to the server; nil on this computer
	flat   bool   // it has no folders without files
	breaks bool   // some copies to it fail in every try, and nothing is wrong with them. The next run does them
}

// kindsOfSides start a server each, and return a folder there. Those that only run on Linux are in jobs_linux_test.go.
var kindsOfSides = map[string]func(e *engine) *aSide{
	"this computer": func(e *engine) *aSide {
		root := e.t.TempDir()
		return &aSide{e: e, disk: root, at: wire.Location{Connection: wire.LocalID, Path: strings.Trim(root, "/")}}
	},
	"OpenSSH": func(e *engine) *aSide {
		p, line := behindACable(e)
		put(e.t, p.root, map[string]string{"backup/": ""})
		return &aSide{e: e, disk: p.disk("backup"), at: p.at("backup"), line: line}
	},
	"an object store": func(e *engine) *aSide {
		server := s3test.Start(e.t)
		options := server.Options()
		address, err := url.Parse(options["endpoint"])
		if err != nil {
			e.t.Fatal(err)
		}
		line := newLine(e.t, address.Host)
		options["endpoint"], options["secret_access_key"] = "http://"+line.Addr().String(), s3Secret
		e.secrets = append(e.secrets, s3Secret)
		return &aSide{e: e, store: server, prefix: "backup/", at: wire.Location{Connection: e.add("s3", s3test.Bucket, options), Path: "backup"}, line: line, flat: true}
	},
	"an encrypted folder": func(e *engine) *aSide {
		p, line := behindACable(e)
		v := p.newVault("Vault")
		return &aSide{e: e, disk: v.root, at: v.at(""), line: line}
	},
}

// startForSides starts an engine that can sign in at all of them.
var startForSides = func(t *testing.T) *engine { return start(t) }

// beside returns another folder in the same connection.
func (s *aSide) beside() *aSide {
	s.e.t.Helper()
	other := *s
	other.at.Path = path.Join(path.Dir(s.at.Path), "beside")
	if other.prefix = "beside/"; s.store == nil {
		other.disk = filepath.Join(filepath.Dir(s.disk), "beside")
		if err := plain.MkdirAll(other.disk, 0o700); err != nil {
			s.e.t.Fatal(err)
		}
	}
	return &other
}

// newLine is a cable to a server that listens already.
func newLine(t *testing.T, server string) *cable {
	c := &cable{Listener: listen(t), conns: map[net.Conn]bool{}}
	c.lead(c.Listener, server)
	t.Cleanup(func() { c.setFrozen(false); c.setCut(true) })
	return c
}

// behindACable is overSFTP with the program of OpenSSH, over a cable.
func behindACable(e *engine) (*place, *cable) {
	e.t.Helper()
	program := openSSH()
	if program == "" {
		e.t.Skip("the program of OpenSSH for files is not installed")
	}
	root := e.t.TempDir()
	server := startDiskServer(e.t, root, program)
	line, options := newLine(e.t, server.listener.Addr().String()), server.options()
	options["host"], options["port"], _ = net.SplitHostPort(line.Addr().String())
	return &place{engine: e, root: root, connection: e.addTrustedWith(options), remote: true, untidy: true, server: server}, line
}

// all returns the content of every file at the side by its path, also in its trashes. While something is on its way, nobody can read all of it, so it tries
// again.
func (s *aSide) all() map[string]string {
	s.e.t.Helper()
	if s.store != nil {
		all := map[string]string{}
		for key, content := range s.store.Objects() {
			if at, isIn := strings.CutPrefix(key, s.prefix); isIn && !strings.HasSuffix(key, "/") {
				all[at] = content
			}
		}
		return all
	}
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		all := map[string]string{}
		err := plain.WalkDir(s.disk, func(full string, d fs.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() {
				return err
			}
			content, err := plain.ReadFile(full)
			if names.IsTemporary(d.Name()) {
				err = nil // only a part of it is there, which no key opens
			}
			all[strings.TrimPrefix(full, s.disk+"/")] = string(content)
			return err
		})
		if err == nil {
			return all
		}
		if time.Now().After(end) {
			s.e.t.Fatal(err)
		}
	}
}

// files returns what the user has there, without what is in a trash or not whole.
func (s *aSide) files() map[string]string {
	s.e.t.Helper()
	all := s.all()
	maps.DeleteFunc(all, func(at, _ string) bool {
		return isInTrash(at) || slices.ContainsFunc(strings.Split(at, "/"), names.IsTemporary)
	})
	return all
}

// folders returns all folders of the user.
func (s *aSide) folders() (all []string) {
	s.e.t.Helper()
	if s.store != nil {
		return nil
	}
	err := plain.WalkDir(s.disk, func(full string, d fs.DirEntry, err error) error {
		at := strings.TrimPrefix(full, s.disk+"/")
		switch {
		case err != nil && isInTrash(at):
			return nil
		case err != nil || !d.IsDir() || full == s.disk:
			return err
		case names.IsTrash(d.Name()):
			return fs.SkipDir
		}
		all = append(all, at)
		return nil
	})
	if err != nil {
		s.e.t.Fatal(err)
	}
	return all
}

// write, remove, rename and makeFolder are what somebody does there with another program. Nothing is in the way of any of them.
func (s *aSide) write(at, content string, when time.Time) {
	s.e.t.Helper()
	if s.store != nil {
		s.store.Put(s.prefix+at, content)
		return
	}
	full := filepath.Join(s.disk, at)
	if err := errors.Join(plain.MkdirAll(filepath.Dir(full), 0o700), plain.WriteFile(full, []byte(content), 0o600), plain.Chtimes(full, when, when)); err != nil {
		s.e.t.Fatal(err)
	}
}

func (s *aSide) remove(at string) {
	s.e.t.Helper()
	if s.store != nil {
		for key := range s.store.Objects() {
			if _, isIn := isAtOrIn(key, s.prefix+at); isIn {
				s.store.Delete(key)
			}
		}
		return
	}
	if err := os.RemoveAll(plain.at(filepath.Join(s.disk, at))); err != nil {
		s.e.t.Fatal(err)
	}
}

func (s *aSide) rename(from, to string) {
	s.e.t.Helper()
	if s.store != nil {
		for key, content := range s.store.Objects() {
			if rest, isIn := isAtOrIn(key, s.prefix+from); isIn {
				s.store.Put(s.prefix+to+rest, content)
				s.store.Delete(key)
			}
		}
		return
	}
	if err := errors.Join(plain.MkdirAll(filepath.Dir(filepath.Join(s.disk, to)), 0o700), plain.Rename(filepath.Join(s.disk, from), filepath.Join(s.disk, to))); err != nil {
		s.e.t.Fatal(err)
	}
}

func (s *aSide) makeFolder(at string) {
	s.e.t.Helper()
	if s.store == nil {
		if err := plain.MkdirAll(filepath.Join(s.disk, at), 0o700); err != nil {
			s.e.t.Fatal(err)
		}
	}
}

// mirror is a job from the first side to the second one, and what a test knows about both.
type mirror struct {
	*engine
	random *rand.Rand
	a, b   *aSide
	job    string
	made   int       // contents so far
	clock  time.Time // of the last file that somebody has written
	proves bool      // the lists of the original say what is gone
	// trouble is called again and again while a run is at work, if there is one, and calm when nothing is to go wrong any more.
	trouble func(r wire.Run)
	calm    func()
	// losesDisks says that the disk of the original can be missing. Then a run can stop, and its plan can be wrong, but nothing may go because of that.
	losesDisks bool
	// cancels says that the trouble cancels runs, too.
	cancels bool
}

// newMirror fills both sides and saves the job. Some files are the same at both, some have the same name and another content, and some are only at one.
func newMirror(e *engine, random *rand.Rand, a, b *aSide, files int) *mirror {
	e.t.Helper()
	m := &mirror{engine: e, random: random, a: a, b: b, clock: time.Now().Add(-100 * 24 * time.Hour).Truncate(time.Minute)}
	for range files {
		at := m.name()
		switch content, when := m.content(), m.later(); random.IntN(10) {
		case 0, 1:
			m.puts(a, at, content, when)
			m.puts(b, at, m.content(), m.later())
		case 2, 3, 4:
			m.puts(a, at, content, when)
			m.puts(b, at, content, when)
		case 5, 6:
			m.puts(b, at, content, when)
		default:
			m.puts(a, at, content, when)
		}
	}
	a.makeFolder("empty/in it")
	b.makeFolder("nothing")
	asked := wire.NewJob{Name: "Backup", A: a.at, B: b.at, Mode: wire.ModeMirror, LeaveOut: []string{}}
	var check wire.JobCheck
	var job wire.Job
	err := e.do(http.MethodPost, "/v1/jobs/check", asked, &check)
	if err == nil {
		err = e.do(http.MethodPost, "/v1/jobs", asked, &job)
	}
	if err != nil {
		e.t.Fatal(err)
	}
	m.job, m.proves = job.ID, check.A.Proves
	return m
}

// name returns the path of a file, out of so few that both sides often have the same.
func (m *mirror) name() string {
	folders := []string{"docs", "photos", "Günlük", "a b", "100% sure", "deep/er/still"}
	at := []string{"a.txt", "b.txt", "şarkı.mp3", "it's.md", "c d.jpg", "report (2).odt", "x"}[m.random.IntN(7)]
	for range m.random.IntN(3) {
		at = folders[m.random.IntN(len(folders))] + "/" + at
	}
	return at
}

// content returns one that nothing else has, also none of the same size: an FTP server shows nothing else that tells two files apart. Every twentieth is
// so large that a kill can come in the middle of it.
func (m *mirror) content() string {
	m.made++
	size := m.made * 1733 % 4001 // each once, because 4001 is prime
	if m.made%20 == 0 {
		size += 1 << 20
	}
	return fmt.Sprintf("content %04d of this test ", m.made) + strings.Repeat("~", size)
}

// later is the time of the next file. FTP shows only minutes.
func (m *mirror) later() time.Time {
	m.clock = m.clock.Add(time.Duration(1+m.random.IntN(90)) * time.Minute)
	return m.clock
}

// puts writes a file, and takes away what is in its way.
func (m *mirror) puts(s *aSide, at, content string, when time.Time) {
	m.t.Helper()
	files := s.files()
	folders := s.folders()
	for above := path.Dir(at); above != "."; above = path.Dir(above) {
		if _, isFile := files[above]; isFile {
			s.remove(above)
		}
	}
	if slices.Contains(folders, at) {
		s.remove(at)
	}
	for other := range files {
		if _, isIn := isAtOrIn(other, at); isIn && other != at {
			s.remove(other)
		}
	}
	s.write(at, content, when)
}

// edits is what people do at a side between two runs.
func (m *mirror) edits(s *aSide, n int) {
	m.t.Helper()
	for range n {
		all := slices.Sorted(maps.Keys(s.files()))
		if len(all) == 0 {
			m.puts(s, m.name(), m.content(), m.later())
			continue
		}
		one := all[m.random.IntN(len(all))]
		switch m.random.IntN(12) {
		case 0, 1, 2:
			m.puts(s, m.name(), m.content(), m.later())
		case 3, 4:
			s.write(one, m.content(), m.later())
		case 5, 6:
			s.remove(one)
		case 7:
			if folder := path.Dir(one); folder != "." {
				s.remove(folder)
			}
		case 8, 9, 10:
			if to := m.name(); !s.has(to) {
				s.rename(one, to)
			}
		case 11:
			if folder := path.Dir(one); folder != "." && !s.has("moved/"+folder) {
				s.rename(folder, "moved/"+folder)
			}
		}
	}
}

// has reports whether something is at a path, below it, or where a folder on the way to it would be.
func (s *aSide) has(at string) bool {
	s.e.t.Helper()
	for _, one := range slices.Concat(slices.Collect(maps.Keys(s.files())), s.folders()) {
		_, isBelow := isAtOrIn(one, at)
		if _, isAbove := isAtOrIn(at, one); isBelow || isAbove && !slices.Contains(s.folders(), one) {
			return true
		}
	}
	return false
}

func (m *mirror) run(id string) (r wire.Run) {
	m.t.Helper()
	if err := m.do(http.MethodGet, "/v1/runs/"+id, nil, &r); err != nil {
		m.t.Fatal(err)
	}
	return r
}

func (m *mirror) until(id, what string, is func(r wire.Run) bool) wire.Run {
	m.t.Helper()
	saidAt := time.Now()
	for end := time.Now().Add(12 * time.Minute); ; time.Sleep(3 * time.Millisecond) { // after a kill, a server can be at work on a rename for five
		r := m.run(id)
		if is(r) {
			return r
		}
		if time.Since(saidAt) > time.Minute {
			saidAt = time.Now()
			m.t.Logf("for a minute the run is not %s: %s", what, said(r))
		}
		if time.Now().After(end) {
			m.t.Fatalf("the run is not %s: %s", what, said(r))
		}
		if m.trouble != nil {
			m.trouble(r)
		}
	}
}

func said(r wire.Run) string {
	text := fmt.Sprintf("%s is %s %s, look %+v, groups %+v, brakes %+v, steps %+v, bytes %+v, notes %q", r.ID, r.State, r.Result, r.Look, r.Groups, r.Brakes, r.Steps, r.Bytes, r.Notes)
	if r.Reason != nil {
		text += fmt.Sprintf(", because of %s: %s", r.Reason.Code, r.Reason.Message)
	}
	return text
}

// rows are what a failed test says of a plan.
func rows(all []wire.RunEntry) string {
	text := ""
	for _, e := range all {
		text += fmt.Sprintf("\n\t%s %q: %s %s %s, %s", e.Kind, e.Path, e.Group, cmp.Or(e.Step, "nothing"), e.To, e.State)
		if e.From != "" {
			text += fmt.Sprintf(", from %q", e.From)
		}
		if e.Error != nil {
			text += fmt.Sprintf(", %s: %s", e.Error.Code, e.Error.Message)
		}
	}
	return text
}

// entries are all rows of a run.
func (m *mirror) entries(id string) (all []wire.RunEntry) {
	m.t.Helper()
	for cursor := ""; ; {
		var page wire.RunEntries
		query := ""
		if cursor != "" {
			query = "?cursor=" + url.QueryEscape(cursor)
		}
		if err := m.do(http.MethodGet, "/v1/runs/"+id+"/entries"+query, nil, &page); err != nil {
			m.t.Fatal(err)
		}
		all = append(all, page.Entries...)
		if page.Next == nil {
			return all
		}
		cursor = *page.Next
	}
}

// compares looks at both sides and returns the plan, or the run that has found nothing to do.
func (m *mirror) compares() wire.Run {
	m.t.Helper()
	var r wire.Run
	if err := m.do(http.MethodPost, "/v1/jobs/"+m.job+"/compare", wire.NewRun{}, &r); err != nil {
		m.t.Fatal(err)
	}
	settled := func() wire.Run {
		m.t.Helper()
		return m.until(r.ID, "ready", func(r wire.Run) bool { return r.State == wire.RunReady || r.State == wire.RunEnded })
	}
	// Nobody can tell whether some files are the same. Then the original is right, at once or if their contents differ.
	isUnclear := func() bool {
		return r.State == wire.RunReady && slices.ContainsFunc(r.Groups, func(g wire.GroupCount) bool { return g.Group == "unclear" && g.To == "" })
	}
	choice := []string{"do", "read"}[m.random.IntN(2)]
	r = settled()
	for i := 0; isUnclear(); i++ {
		if i == 3 {
			m.t.Fatalf("nobody can choose the original: %s; %s", said(r), rows(m.entries(r.ID)))
		}
		if err := m.do(http.MethodPost, "/v1/runs/"+r.ID+"/choose", wire.Choose{Group: "unclear", Choice: choice}, &r); err != nil {
			m.t.Fatal(err)
		}
		r, choice = settled(), "do"
	}
	return r
}

// starts says yes to a plan and to each of its brakes.
func (m *mirror) starts(r wire.Run) {
	m.t.Helper()
	yes := wire.StartRun{Seen: r.Seen}
	for _, b := range r.Brakes {
		if b.Kind == wire.BrakeOtherSide || b.Kind == wire.BrakeNoRoom {
			m.t.Fatalf("nothing is wrong with the disks: %s", said(r))
		}
		yes.Accept = append(yes.Accept, b.Kind)
	}
	if err := m.do(http.MethodPost, "/v1/runs/"+r.ID+"/start", yes, nil); err != nil {
		m.t.Fatalf("%v; %s", err, said(r))
	}
}

// mirrors makes the target like the original, and asks everything that this file is about. With trouble, some steps can fail, and then the next run does
// them.
func (m *mirror) mirrors(when string) {
	m.t.Helper()
	// Every content that is there now has to be there afterwards.
	kept := map[string]string{}
	for name, s := range map[string]*aSide{"the original": m.a, "the target": m.b} {
		for at, content := range s.all() {
			kept[content] = at + " of " + name
		}
	}
	nothingLost := func(when string) {
		m.t.Helper()
		var lost []string
		for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) { // a server can still be at the last request of a dead engine
			is := map[string]bool{}
			for _, s := range []*aSide{m.b, m.a, m.b} {
				for _, content := range s.all() {
					is[content] = true
				}
			}
			lost = nil
			for content, at := range kept {
				if !is[content] {
					lost = append(lost, at)
				}
			}
			if len(lost) == 0 || time.Now().After(end) {
				break
			}
		}
		if slices.Sort(lost); len(lost) > 0 {
			m.t.Errorf("%s, %s: these contents are nowhere any more: %q", m.t.Name(), when, lost)
		}
	}
	original := m.a.all()

	const most = 6 // with trouble
	for i := 1; ; i++ {
		if i == most {
			m.calms()
		}
		before := m.b.files()
		mayStop := m.losesDisks && m.trouble != nil
		r := m.compares()
		if m.cancels && m.trouble != nil && r.Result == wire.ResultCancelled {
			compareTrees(m.t, when+", the target after a look that was cancelled", m.b.files(), before)
			continue
		}
		if mayStop && (r.Result == wire.ResultStopped || r.Result == wire.ResultNeedsYou || slices.ContainsFunc(r.Brakes, func(b wire.Brake) bool { return b.Kind == wire.BrakeOtherSide })) {
			compareTrees(m.t, when+", the target after a look without a disk", m.b.files(), before)
			if r.State != wire.RunEnded {
				if err := m.do(http.MethodPost, "/v1/runs/"+r.ID+"/cancel", nil, nil); err != nil {
					m.t.Fatal(err)
				}
				m.until(r.ID, "cancelled", func(r wire.Run) bool { return r.State == wire.RunEnded })
			}
			continue
		}
		if r.State == wire.RunEnded {
			if r.Result != wire.ResultDone && !(r.Result == wire.ResultNeedsYou && !m.proves) {
				m.t.Errorf("%s: there is nothing to do, and %s", when, said(r))
			}
			break
		}
		plan := m.entries(r.ID)
		compareTrees(m.t, when+", the target after the look", m.b.files(), before)
		if !mayStop {
			m.isTrue(when, r, plan, original, before)
		}
		m.starts(r)
		r = m.until(r.ID, "done", func(r wire.Run) bool { return r.State == wire.RunEnded })
		nothingLost(when)
		after := m.b.files()
		for at, content := range before {
			if original[at] == content && after[at] != content {
				m.t.Errorf("%s: %q was the same at both sides, and is not there any more: %s", when, at, said(r))
			}
		}
		failed, isBroken := 0, m.b.breaks
		if m.trouble != nil && r.Result == wire.ResultNeedsYou || mayStop && r.Result == wire.ResultStopped { // or done, and then all of it is
			failed++
		} else if m.cancels && r.Result == wire.ResultCancelled {
			failed++
		} else if r.Result == wire.ResultStopped || r.Result == wire.ResultCancelled {
			m.t.Errorf("%s: %s", when, said(r))
		}
		for _, one := range m.entries(r.ID) {
			if one.State == "failed" || one.State == "left" && one.Step != "none" { // the run has ended before it came to that
				if failed++; failed <= 5 || m.trouble == nil {
					m.t.Logf("%s: %s %q is %s: %+v", when, one.Step, one.Path, one.State, one.Error)
				}
				// What waits for a copy that has failed is left.
				isBroken = isBroken && (one.State == "left" || one.Error != nil && one.Error.Code == wire.CodeRemoteError && one.Step == "copy")
				if one.Error != nil && one.Error.Code == wire.CodeChanged && !m.losesDisks {
					m.t.Errorf("%s: nobody has changed %q, and this run says so: %s", when, one.Path, one.Error.Message)
				}
			}
		}
		if failed == 0 {
			break
		}
		if m.trouble == nil && (!isBroken || i >= most) {
			m.t.Errorf("%s: %d steps were not done: %s", when, failed, said(r))
			break
		}
	}
	m.calms()

	compareTrees(m.t, when+", the original", m.a.all(), original) // also no trash and nothing unfinished
	m.isLike(when, original)
	if r := m.compares(); r.State != wire.RunEnded || r.Steps.Total != 0 {
		m.t.Errorf("%s: the next comparison finds something: %s; %s", when, said(r), rows(m.entries(r.ID)))
	}
}

// calms ends the trouble.
func (m *mirror) calms() {
	if m.trouble = nil; m.calm != nil {
		m.calm()
		m.calm = nil
	}
}

// isLike compares the target with the original. If that cannot say what is gone, the target has more.
func (m *mirror) isLike(when string, original map[string]string) {
	m.t.Helper()
	var got map[string]string
	var left []string
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) { // unfinished copies that a dead engine has left go a moment later
		got, left = m.b.files(), nil
		for at, content := range m.b.all() {
			// With empty objects, each engine tries out what a store can do, and one that is killed then leaves them there, see objects.md.
			if slices.ContainsFunc(strings.Split(at, "/"), names.IsTemporary) && (m.b.store == nil || content != "") {
				left = append(left, at)
			}
		}
		if len(left) == 0 || time.Now().After(end) {
			break
		}
	}
	if len(left) > 0 {
		m.t.Errorf("%s: these stay for ever: %q", when, left)
	}
	if !m.proves {
		maps.DeleteFunc(got, func(at, _ string) bool { _, isThere := original[at]; return !isThere })
	}
	compareTrees(m.t, when+", the target", got, original)
	if m.proves && !m.a.flat && !m.b.flat {
		one, other := m.a.folders(), m.b.folders()
		slices.Sort(one)
		if slices.Sort(other); !slices.Equal(one, other) {
			m.t.Errorf("%s: the target has the folders %q, want %q", when, other, one)
		}
	}
}

// isTrue compares a plan with what has to happen: each file that differs is named, each one that is only at the target is, and nothing else goes.
func (m *mirror) isTrue(when string, r wire.Run, plan []wire.RunEntry, original, target map[string]string) {
	m.t.Helper()
	comes, goes, unread := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, e := range plan {
		if m.trouble != nil && e.Group == "left" && e.Kind == wire.Folder && e.Error != nil && strings.Contains(e.Error.Message, "cannot be read") {
			unread[e.Path] = true
		}
		switch e.Step {
		case "copy":
			comes[e.Path] = true
			if e.A == nil {
				m.t.Errorf("%s: %q is to be copied, and the original does not have it", when, e.Path)
			} else if e.B != nil && e.B.Kind != e.A.Kind {
				goes[e.Path] = true
			}
		case "move":
			comes[e.Path], goes[e.From] = true, true
		case "delete":
			goes[e.Path] = true
		}
	}
	isIn := func(all map[string]bool, at string) bool {
		for ; at != "."; at = path.Dir(at) {
			if all[at] {
				return true
			}
		}
		return false
	}
	for at, content := range original {
		if target[at] != content && !comes[at] && !isIn(unread, at) {
			m.t.Errorf("%s: the target lacks %q, and the plan does not say so", when, at)
		}
	}
	for at := range target {
		_, isThere := original[at]
		switch {
		case isThere && isIn(goes, at) && !comes[at]:
			m.t.Errorf("%s: %q is to be deleted, and the original has it", when, at)
		case !isThere && !isIn(goes, at) && !isIn(unread, at) && m.proves:
			m.t.Errorf("%s: only the target has %q, and the plan does not say so", when, at)
		}
	}
	if m.t.Failed() {
		m.t.Logf("%s: %s; %s", when, said(r), rows(plan))
	}
}

// inPairs runs a test for pairs of sides. Together they have each kind as the original and as the target.
func inPairs(t *testing.T, pairs [][2]string, times int, test func(m *mirror)) {
	t.Helper()
	t.Parallel()
	for i := range times {
		for _, pair := range pairs {
			t.Run(fmt.Sprintf("%s to %s %d", pair[0], pair[1], i), func(t *testing.T) {
				t.Parallel()
				if kindsOfSides[pair[0]] == nil || kindsOfSides[pair[1]] == nil && pair[1] != sameConnection {
					t.Skip("one of these servers is only tested on Linux")
				}
				random, e := jobsRandom(t), startForSides(t)
				a := kindsOfSides[pair[0]](e)
				b := a.beside
				if pair[1] != sameConnection {
					b = func() *aSide { return kindsOfSides[pair[1]](e) }
				}
				test(newMirror(e, random, a, b(), 40))
			})
		}
	}
}

// seedVariable repeats a test that has failed. What the engine is doing when something goes wrong is another moment each time.
const seedVariable = "FILEBRIDGE_JOBS_SEED"

func jobsRandom(t *testing.T) *rand.Rand {
	t.Helper()
	seed := rand.Uint64()
	if n, err := strconv.ParseUint(os.Getenv(seedVariable), 10, 64); err == nil {
		seed = n
	}
	t.Logf("%s=%d", seedVariable, seed)
	return rand.New(rand.NewPCG(seed, 0))
}

// sameConnection as the target is another folder of the original's connection.
const sameConnection = "the same connection"

var allPairs = [][2]string{
	{"this computer", "OpenSSH"},
	{"OpenSSH", "Samba"},
	{"Samba", "Apache"},
	{"Apache", "an object store"},
	{"an object store", "an encrypted folder"},
	{"an encrypted folder", "vsftpd"},
	{"vsftpd", "this computer"},
	{"this computer", "an encrypted folder"},
	{"this computer", "an object store"},
	{"an object store", sameConnection},
	{"Samba", sameConnection},
}

// Somebody makes one folder like another one, people work at both sides, and it is done again.
func TestJobsBetweenAllKindsOfSides(t *testing.T) {
	inPairs(t, allPairs, max(1, kills()/10), func(m *mirror) {
		m.mirrors("the first time")
		for i := range 3 {
			m.edits(m.a, 12)
			m.edits(m.b, 8)
			m.mirrors(fmt.Sprintf("after edits at both sides, %d", i))
		}
	})
}

// The program is killed at random moments of a look, of a plan and of the work. The next one goes on.
func TestJobsOfAKilledEngine(t *testing.T) {
	inPairs(t, allPairs, max(1, kills()/10), func(m *mirror) {
		m.mirrors("the first time")
		killed := 0
		for i := range 3 {
			m.edits(m.a, 25)
			m.edits(m.b, 15)
			next, during := time.Now().Add(m.soon()), map[wire.RunState]int{}
			m.trouble = func(r wire.Run) {
				// After the third time at one point of a run, that is left alone. And one that is killed all the time never gets to its end.
				if during[r.State] == 2 || time.Now().Before(next) {
					return
				}
				during[r.State]++
				m.t.Logf("killed while the run is %s, with %d of %d steps", r.State, r.Steps.Done, r.Steps.Total)
				m.stop(syscall.SIGKILL)
				killed++
				m.launch()
				next = time.Now().Add(m.soon())
			}
			m.mirrors(fmt.Sprintf("with kills, %d", i))
		}
		if killed == 0 {
			m.t.Error("the engine was never killed, so this proves nothing")
		}
	})
}

// Somebody pauses the work and lets it go on, or cancels the run, at any moment, and the engine is killed, too. What was not done is not taken for done.
func TestJobsPausedAndCancelled(t *testing.T) {
	inPairs(t, allPairs, max(1, kills()/10), func(m *mirror) {
		m.mirrors("the first time")
		m.cancels = true
		pauses := 0
		for i := 0; i < 3 || pauses == 0 && i < 20; i++ { // on a fast computer, three runs can be over before the first moment has come
			m.edits(m.a, 25)
			m.edits(m.b, 15)
			next, most, during := time.Now().Add(m.soon()), pauses+6, map[wire.RunState]int{}
			m.trouble = func(r wire.Run) {
				isPaused := r.State == wire.RunPaused
				if !isPaused && pauses == most || time.Now().Before(next) {
					return
				}
				next = time.Now().Add(m.soon() / 2)
				action := "pause"
				switch dice := m.random.IntN(6); {
				case dice == 0 && during[r.State] < 2: // as in the test above
					during[r.State]++
					m.stop(syscall.SIGKILL)
					m.launch()
					return
				case dice == 1:
					action = "cancel"
				case isPaused:
					action = "resume"
				}
				err := m.do(http.MethodPost, "/v1/runs/"+r.ID+"/"+action, nil, nil)
				if err == nil && action != "resume" {
					pauses++
				} else if err != nil && wire.CodeOf(err) != wire.CodeBadRequest && wire.CodeOf(err) != wire.CodeInUse { // it has ended meanwhile
					m.t.Errorf("%s: %v; %s", action, err, said(r))
				}
			}
			m.mirrors(fmt.Sprintf("with pauses, %d", i))
		}
		if pauses == 0 {
			m.t.Error("it was never paused or cancelled, so this proves nothing")
		}
	})
}

// soon is until the next trouble. A run of these tests takes some tenths of a second.
func (m *mirror) soon() time.Duration { return time.Duration(m.random.IntN(400)) * time.Millisecond }

// The network to both servers is cut or stands still again and again.
func TestJobsWithServersInTrouble(t *testing.T) {
	inPairs(t, allPairs, max(1, kills()/10), func(m *mirror) {
		m.mirrors("the first time")
		var lines []*cable
		for _, s := range []*aSide{m.a, m.b} {
			if s.line != nil {
				lines = append(lines, s.line)
			}
		}
		if len(lines) == 0 {
			m.t.Skip("no network is between these two")
		}
		troubles := 0
		for i := range 2 {
			m.edits(m.a, 25)
			m.edits(m.b, 15)
			next := time.Now().Add(m.soon())
			m.calm = func() {
				for _, line := range lines {
					line.setCut(false)
					line.setFrozen(false)
				}
			}
			m.trouble = func(wire.Run) {
				if time.Now().Before(next) || troubles > 12*(i+1) {
					return
				}
				line := lines[m.random.IntN(len(lines))]
				if troubles++; m.random.IntN(2) == 0 {
					line.setCut(true)
				} else {
					line.setFrozen(true)
				}
				time.AfterFunc(m.soon(), func() { line.setCut(false); line.setFrozen(false) })
				next = time.Now().Add(m.soon() + 200*time.Millisecond)
			}
			m.mirrors(fmt.Sprintf("with trouble, %d", i))
		}
		if troubles == 0 {
			m.t.Error("the servers were never in trouble, so this proves nothing")
		}
	})
}

// The same with the commands: a script only looks, begins what is certain with --yes, and somebody reads the plan and says yes to the rest.
func TestJobsWithCommands(t *testing.T) {
	t.Parallel()
	program := openSSH()
	if program == "" {
		t.Skip("the program of OpenSSH for files is not installed")
	}
	e := start(t)
	source, server := e.here(), overSFTP(e, t.TempDir(), program)
	all := map[string]string{}
	for n := range 40 {
		all[fmt.Sprintf("photos/%d/IMG %02d.jpg", n%4, n)] = fmt.Sprintf("picture %d", n)
	}
	put(t, source.root, all)
	put(t, server.root, map[string]string{"backup/photos/old.jpg": "only here", "backup/photos/0/IMG 00.jpg": "another picture"})
	from, to := source.root+"/photos", server.connection+":backup/photos"
	run := func(code int, args []string, texts ...string) (id string) {
		t.Helper()
		out, errOut, got := e.run("", args...)
		if got != code {
			t.Errorf("%q ended with code %d, want %d", args, got, code)
		}
		wantTexts(t, fmt.Sprintf("%q", args), out+errOut, texts...)
		return regexp.MustCompile(`r_[a-z0-9]{12}`).FindString(out + errOut)
	}
	target := func() map[string]string {
		t.Helper()
		files := readFiles(t, server.disk("backup/photos"))
		maps.DeleteFunc(files, func(at, _ string) bool { return isInTrash(at) || strings.HasSuffix(at, "/") })
		return files
	}
	before := inventory(t, server.root)
	run(4, []string{"compare", from, to, "--delete-extra"}, "39 new files: copy them to photos (sftp)", "1 changed file: replace it in photos (sftp)",
		"1 file that is only in photos (sftp): delete it there", " with: filebridge runs start r_", "nothing was changed")
	compareTrees(t, "after a look", inventory(t, server.root), before)

	// A script begins only what nobody has to decide.
	run(0, []string{"jobs", "add", "Backup", from, to, "--delete-extra"}, "The job “Backup” is there.")
	run(4, []string{"run", "Backup", "--yes"}, "1 changed file: it stays", "1 file that is only in photos (sftp): it stays", "2 files or folders need you")
	if got := target(); len(got) != 41 || got["old.jpg"] != "only here" || got["0/IMG 00.jpg"] != "another picture" {
		t.Errorf("after --yes the target has %d files: %q", len(got), got)
	}

	// Somebody reads the plan and begins it.
	id := run(4, []string{"run", "Backup"}, "39 files are the same.")
	run(0, []string{"runs", "start", id}, "done")
	run(0, []string{"trash", "--run", id}, "photos/old.jpg", "photos/0/IMG 00.jpg")
	run(0, []string{"run", "Backup"}, "40 files are the same.")
	run(0, []string{"jobs"}, "Backup", "by hand")

	// What is as at the last run is deleted without a question, but not too much of it.
	for n := range 3 {
		if err := os.Remove(source.disk(fmt.Sprintf("photos/%d/IMG %02d.jpg", n, n))); err != nil {
			t.Fatal(err)
		}
	}
	run(0, []string{"run", "Backup", "--yes"}, "3 files were deleted in photos: delete them in photos (sftp)")
	if got := target(); len(got) != 37 {
		t.Errorf("the target has %d files, want 37", len(got))
	}
	if err := errors.Join(os.RemoveAll(source.disk("photos/0")), os.RemoveAll(source.disk("photos/1")), os.RemoveAll(source.disk("photos/2"))); err != nil {
		t.Fatal(err)
	}
	put(t, source.root, map[string]string{"photos/new.jpg": "a new one"})
	run(4, []string{"run", "Backup", "--yes"}, "27 files")
	if got := target(); len(got) != 38 || got["new.jpg"] != "a new one" {
		t.Errorf("while a brake holds the deletions, the target has %d files, want 38", len(got))
	}
	id = run(4, []string{"run", "Backup"}, "STOP: ", "They would go to the trash of photos (sftp)", "--accept many_deleted", "--hold many_deleted")
	run(4, []string{"runs", "start", id}, "many_deleted")
	run(0, []string{"runs", "start", id, "--accept", "many_deleted"}, "done")
	if got := target(); len(got) != 11 {
		t.Errorf("after the answer, the target has %d files, want 11", len(got))
	}

	// Nobody takes the server away from under the job.
	run(1, []string{"connections", "rm", server.connection}, "Backup")
	run(0, []string{"jobs", "rm", "Backup"})

	// What somebody wants to stay is not deleted by the next run of a script, also if nothing else was left to do in that plan.
	put(t, source.root, map[string]string{"notes/a.txt": "a", "notes/b.txt": "b"})
	put(t, server.root, map[string]string{"notes/": ""})
	run(0, []string{"jobs", "add", "Notes", source.root + "/notes", server.connection + ":notes", "--delete-extra"})
	run(0, []string{"run", "Notes", "--yes"}, "2 new files")
	if err := os.Remove(source.disk("notes/b.txt")); err != nil {
		t.Fatal(err)
	}
	id = run(4, []string{"run", "Notes"}, "1 file was deleted in notes: delete it in notes (sftp)")
	run(0, []string{"runs", "choose", id, "b.txt", "--leave"}, "1 file was deleted in notes: it stays", "Keep what you have said with: filebridge runs start "+id)
	run(0, []string{"runs", "start", id}, "done")
	run(0, []string{"run", "Notes", "--yes"}, "There is no new difference.")
	compareTrees(t, "what somebody wants to stay", readFiles(t, server.disk("notes")), map[string]string{"a.txt": "a", "b.txt": "b"})
}
