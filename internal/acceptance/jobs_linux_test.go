package acceptance

import (
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The servers that people have, over a cable each. See realServers and guardedServers.
func init() {
	startForSides = startTrusting
	for name, s := range map[string]realServer{
		"Samba":  guardedSamba(""),
		"Apache": guardedApache("http", ""),
		"vsftpd": guardedFTP("vsftpd", "explicit_tls").realServer,
	} {
		kindsOfSides[name] = func(e *engine) *aSide {
			e.t.Helper()
			line := &cable{conns: map[net.Conn]bool{}}
			p, _ := s.startBehind(e, line)
			e.t.Cleanup(func() { line.setFrozen(false); line.setCut(true) })
			put(e.t, p.root, map[string]string{"backup/": ""})
			// vsftpd ends some uploads of a megabyte over TLS with 426 "Failure reading network stream", often the same ones again.
			return &aSide{e: e, disk: p.disk("backup"), at: p.at("backup"), line: line, breaks: s.typ == "ftp"}
		}
	}
}

// stick is a disk with a part of the original, in the world of the engine or of its server. It stays as it is while it is away.
type stick struct {
	mount  func(script string, args ...string)
	at     string // where it belongs, in the world of the test
	seen   string // the way of the test to it, also while it is away
	isAway bool
}

// plugged is the script that begins such a world: the disk is mounted twice, so it is still there when somebody takes it away from its place.
const plugged = `mkdir -p "$0/stick" "$0/original/usb" && mount -t tmpfs stick "$0/stick" || exit 1`

func (s *stick) setAway(isAway bool) {
	if isAway == s.isAway {
		return
	}
	// As when somebody pulls it out: nobody is asked whether a file is open.
	script := `umount -l "$0/$1"`
	if !isAway {
		script = `mount --bind "$0/stick" "$0/$1"`
	}
	s.mount(script, s.at)
	s.isAway = isAway
}

// withoutADisk is a mirror of which one side is on a disk of this computer, or has one in it: the original, or the target. That can be taken away.
func withoutADisk(t *testing.T, random *rand.Rand, place string, isTarget bool, other func(e *engine) *aSide) (*mirror, *stick) {
	t.Helper()
	base := t.TempDir()
	p := startWithDisks(t, base, plugged)
	pid := p.process.Process.Pid
	s := &stick{at: place, seen: filepath.Join(p.root, "stick"), isAway: true, mount: func(script string, args ...string) {
		t.Helper()
		mounts(t, pid, base, script, args...)
	}}
	s.setAway(false)
	// The test sees the disk also while it is away.
	one := &aSide{e: p.engine, disk: filepath.Join(p.root, "original"), at: p.at("original")}
	if place == "original" {
		one.disk = filepath.Join(p.root, "stick")
	}
	if isTarget {
		return newMirror(p.engine, random, other(p.engine), one, 0), s
	}
	return newMirror(p.engine, random, one, other(p.engine), 0), s
}

// Somebody pulls the disk with the original or with the target out, at any moment, and puts it back. A file that is there and cannot be seen for a while is
// not deleted at the other side, whatever the plan says about it, and no file gets into the folder in which the disk was.
func TestJobsWithADiskThatComesAndGoes(t *testing.T) {
	t.Parallel()
	for i := range max(4, kills()/3) {
		other, isTarget := []string{"OpenSSH", "this computer"}[i%2], i%4 > 1
		t.Run(fmt.Sprintf("%s, target %t, %d", other, isTarget, i), func(t *testing.T) {
			t.Parallel()
			random := jobsRandom(t)
			m, s := withoutADisk(t, random, "original", isTarget, kindsOfSides[other])
			for range 40 {
				m.puts(m.a, m.name(), m.content(), m.later())
			}
			m.mirrors("the first time")
			m.losesDisks = true
			taken := 0
			for i := range 3 {
				m.edits(m.a, 25)
				m.edits(m.b, 10)
				next, most := time.Now().Add(m.soon()/2), taken+4
				m.trouble = func(wire.Run) {
					if time.Now().Before(next) || taken == most && !s.isAway {
						return
					}
					if s.setAway(!s.isAway); s.isAway {
						taken++
					}
					next = time.Now().Add(m.soon() / 2)
				}
				m.calm = func() { s.setAway(false) }
				m.mirrors(fmt.Sprintf("with a disk that goes, %d", i))
			}
			if taken == 0 {
				t.Error("the disk was never away, so this proves nothing")
			}
			s.setAway(true)
			// Between the look at the disk and the request after it, a folder can be made there, or a copy can begin, which nothing takes for a file.
			for at := range contents(t, filepath.Join(filepath.Dir(s.seen), "original")) {
				if !strings.HasSuffix(at, "/") && !names.IsTemporary(filepath.Base(at)) {
					t.Errorf("a file is in the place of the disk: %s", at)
				}
			}
			s.setAway(false)
		})
	}
}

// A disk is away before the look, goes during it, or goes right before the first deletion. Each time nothing is deleted because of that, the run says what
// is wrong, and with the disk everything goes on.
func TestJobsWhenADiskIsGone(t *testing.T) {
	t.Parallel()
	for _, place := range []string{"original", "original/usb"} {
		for _, moment := range []string{"before the look", "during the look", "before the deletions"} {
			t.Run(place+" "+moment, func(t *testing.T) {
				t.Parallel()
				var server *diskServer
				m, s := withoutADisk(t, jobsRandom(t), place, false, func(e *engine) *aSide {
					p, line := behindACable(e)
					server = p.server
					return &aSide{e: e, disk: p.root, at: p.at(""), line: line}
				})
				in := strings.TrimPrefix(strings.TrimPrefix(place, "original"), "/")
				name := func(n int) string { return filepath.Join(in, fmt.Sprintf("folder %d/file %d.txt", n%40, n)) }
				for n := range 400 {
					m.a.write(name(n), m.content(), m.later())
				}
				m.a.write("beside it.txt", m.content(), m.later())
				m.mirrors("the first time")
				const gone = 30
				for n := range gone {
					m.a.remove(name(n))
				}
				m.a.write("new.txt", m.content(), m.later())
				before := m.b.files()
				isWhole := func(when string, deleted int) { // but for so many of those that are really gone
					t.Helper()
					for at := range m.b.files() {
						delete(before, at)
					}
					for n := range gone {
						if _, isMissing := before[name(n)]; isMissing {
							delete(before, name(n))
							deleted--
						}
					}
					if len(before) > 0 || deleted < 0 {
						t.Errorf("%s: %d more were deleted than anybody has asked for, and these are gone although the disk has them: %v", when, -deleted, len(before))
					}
					before = m.b.files()
				}

				if moment == "before the look" {
					s.setAway(true)
				}
				hasPlan := func(r wire.Run) bool { return r.State == wire.RunReady || r.State == wire.RunEnded }
				var r wire.Run
				for { // which stands still meanwhile, if it has not ended before that
					if err := m.do(http.MethodPost, "/v1/jobs/"+m.job+"/compare", wire.NewRun{}, &r); err != nil {
						t.Fatal(err)
					}
					if moment != "during the look" {
						break
					}
					m.until(r.ID, "at the look", func(r wire.Run) bool { return r.Look.Folders > 0 || hasPlan(r) })
					m.b.line.setFrozen(true)
					isLate := hasPlan(m.run(r.ID))
					if !isLate {
						s.setAway(true)
					}
					if m.b.line.setFrozen(false); !isLate {
						break
					}
				}
				r = m.until(r.ID, "ready", hasPlan)
				if moment != "before the deletions" {
					isStopped := r.State == wire.RunEnded && r.Result == wire.ResultStopped && r.Reason != nil
					hasBrake := slices.ContainsFunc(r.Brakes, func(b wire.Brake) bool { return b.Kind == wire.BrakeOtherSide && b.Side == "a" && b.Folder == in })
					if !isStopped && !hasBrake {
						t.Errorf("nobody says that the disk is missing: %s", said(r))
					}
					if hasBrake {
						err := m.do(http.MethodPost, "/v1/runs/"+r.ID+"/start", wire.StartRun{Seen: r.Seen}, nil)
						if wire.CodeOf(err) != wire.CodeNeedsAnswer {
							t.Errorf("it begins without an answer: %v", err)
						}
					}
					isWhole(moment, 0)
					s.setAway(false)
					m.mirrors("with the disk")
					return
				}

				// The first deletion is on its way to the server. It was asked about while the disk was there, and with it at most those of the same moment.
				arrived, goes := make(chan struct{}), make(chan struct{})
				server.watch(func(r request, do func()) bool {
					if r.isRename() && isInTrash(r.target) {
						select {
						case arrived <- struct{}{}:
						case <-goes:
						}
						<-goes
					}
					return true
				})
				m.starts(r)
				<-arrived
				s.setAway(true)
				close(goes)
				server.watch(nil)
				if in == "" { // nothing can be done without the root
					r = m.until(r.ID, "waiting", func(r wire.Run) bool { return r.Reason != nil || r.State == wire.RunEnded })
					if r.Reason == nil || r.Reason.Code != wire.CodePathNotFound {
						t.Errorf("the run does not wait for the disk: %s", said(r))
					}
				} else {
					r = m.until(r.ID, "done", func(r wire.Run) bool { return r.State == wire.RunEnded })
				}
				isWhole(moment, 8)
				s.setAway(false)
				r = m.until(r.ID, "done", func(r wire.Run) bool { return r.State == wire.RunEnded })
				if in == "" && r.Result != wire.ResultDone {
					t.Errorf("with the disk, it does not go on: %s", said(r))
				}
				m.mirrors("with the disk")
			})
		}
	}
}

// At a server nobody says what is mounted. If the disk with the original is away there, the folder is empty, and that looks as if somebody had deleted
// everything. Then the run waits for an answer, and whoever keeps the files for now has them.
func TestJobsWhenADiskOfAServerIsGone(t *testing.T) {
	t.Parallel()
	program := openSSH()
	if program == "" {
		t.Skip("the program of OpenSSH for files is not installed")
	}
	for place, brake := range map[string]string{"original": wire.BrakeEmpty, "original/usb": wire.BrakeEmptiedFolder} {
		t.Run(place, func(t *testing.T) {
			t.Parallel()
			_, p, mount := serverWithDisks(t, program, plugged)
			s := &stick{at: place, isAway: true, mount: mount}
			s.setAway(false)
			a := &aSide{e: p.engine, disk: filepath.Join(p.root, "original"), at: p.at("original")}
			if place == "original" {
				a.disk = filepath.Join(p.root, "stick")
			}
			m := newMirror(p.engine, jobsRandom(t), a, kindsOfSides["this computer"](p.engine), 0)
			for n := range 15 {
				m.a.write(strings.TrimPrefix(filepath.Join(place, fmt.Sprintf("folder %d/file %d.txt", n%4, n)), "original/"), m.content(), m.later())
			}
			for n := range 15 {
				if place != "original" {
					m.a.write(fmt.Sprintf("beside it %d.txt", n), m.content(), m.later())
				}
			}
			m.mirrors("the first time")
			before := m.b.files()
			s.setAway(true)
			r := m.compares()
			if !slices.ContainsFunc(r.Brakes, func(b wire.Brake) bool { return b.Kind == brake && b.Side == "a" }) {
				t.Fatalf("nobody asks whether a disk is missing: %s", said(r))
			}
			err := m.do(http.MethodPost, "/v1/runs/"+r.ID+"/start", wire.StartRun{Seen: r.Seen}, nil)
			if wire.CodeOf(err) != wire.CodeNeedsAnswer {
				t.Errorf("it begins without an answer: %v", err)
			}
			if place != "original" { // a brake for the whole run can only be accepted
				var hold []string
				for _, b := range r.Brakes {
					hold = append(hold, b.Kind)
				}
				if err := m.do(http.MethodPost, "/v1/runs/"+r.ID+"/start", wire.StartRun{Seen: r.Seen, Hold: hold}, nil); err != nil {
					t.Fatal(err)
				}
				if r = m.until(r.ID, "done", func(r wire.Run) bool { return r.State == wire.RunEnded }); r.Result != wire.ResultNeedsYou {
					t.Errorf("it has ended as %s", said(r))
				}
			}
			compareTrees(t, "the target without the disk", m.b.files(), before)
			s.setAway(false)
			m.mirrors("with the disk")
		})
	}
}
