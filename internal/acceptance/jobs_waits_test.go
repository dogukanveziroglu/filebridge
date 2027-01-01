//go:build unix

package acceptance

import (
	"fmt"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/testtls"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests are about runs that wait for somebody: at a server that wants a code, and at one whose certificate nobody has accepted yet.

// awaitRun waits until a run is as it should be. It ends early if the run has ended otherwise.
func (e *engine) awaitRun(id, what string, is func(r wire.Run) bool) (r wire.Run) {
	e.t.Helper()
	const patience = 2 * time.Minute // without a step that is done: a slow computer needs longer for all of them
	done := int64(0)
	for end := time.Now().Add(patience); ; time.Sleep(20 * time.Millisecond) {
		r = wire.Run{}
		if err := e.do(http.MethodGet, "/v1/runs/"+id, nil, &r); err != nil {
			e.t.Fatal(err)
		}
		if is(r) {
			return r
		}
		if r.Steps.Done != done {
			done, end = r.Steps.Done, time.Now().Add(patience)
		}
		if time.Now().After(end) || r.State == wire.RunEnded {
			e.t.Fatalf("the run is not %s: %s", what, said(r))
		}
	}
}

// waitsAt reports whether a run waits with a code, for the connection with this label.
func waitsAt(code wire.Code, label string) func(r wire.Run) bool {
	return func(r wire.Run) bool {
		return r.Reason != nil && r.Reason.Code == code && !r.Reason.Retryable && strings.HasPrefix(r.Reason.Message, "“"+label+"”") &&
			(r.Reason.Details == nil || r.Reason.Details.Connection == "") // which would be a server on the way
	}
}

func isReady(r wire.Run) bool { return r.State == wire.RunReady }

// endedRun waits for the end of a run, which has to have done all of its steps.
func (e *engine) endedRun(id string, steps int64) {
	e.t.Helper()
	r := e.awaitRun(id, "at its end", func(r wire.Run) bool { return r.State == wire.RunEnded })
	if r.Result != wire.ResultDone || r.Steps.Done != steps || r.Steps.Failed != 0 {
		e.t.Errorf("the run has ended otherwise, want %d steps: %s", steps, said(r))
	}
}

// job makes a job and returns its id.
func (e *engine) job(n wire.NewJob) string {
	e.t.Helper()
	var j wire.Job
	if err := e.do(http.MethodPost, "/v1/jobs", n, &j); err != nil {
		e.t.Fatal(err)
	}
	return j.ID
}

// labelled adds a connection with a name.
func (e *engine) labelled(label, typ string, options map[string]string) string {
	e.t.Helper()
	c, err := e.create(wire.NewConnection{Type: typ, Label: label, Options: options})
	if err != nil {
		e.t.Fatal(err)
	}
	return c.ID
}

// Both servers want a code. The look waits for one and then for the other, and says for which. The commands of a script end and say what to do. When the
// connections are lost during the work, it waits again, also in the next engine, and the servers hear nothing until somebody has signed in. Nothing has failed.
func TestJobsWithACode(t *testing.T) {
	t.Parallel()
	e := start(t)
	folders, codes, servers, ids := map[string]string{}, map[string]*testssh.Codes{}, map[string]*testssh.Server{}, map[string]string{}
	for _, label := range []string{"Office", "Cellar"} {
		folders[label], codes[label] = t.TempDir(), &testssh.Codes{}
		servers[label] = testssh.Start(t, testssh.Config{Dir: folders[label], Interview: codes[label].Interview, MaxSessions: 10})
		ids[label] = e.labelled(label, "sftp", servers[label].Options())
		_, err := e.list(ids[label], "")
		if err := e.trust(wantChallenge(t, err), wire.DecisionAccept); err != nil {
			t.Fatal(err)
		}
		_, err = e.list(ids[label], "") // from now on the engine knows that nobody but a person can sign in there
		wantCode(t, err, wire.CodeCodeRequired)
	}
	want := map[string]string{"docs/": ""}
	for n := range 200 {
		want[fmt.Sprintf("docs/%d.txt", n)] = fmt.Sprintf("letter %d", n)
	}
	put(t, folders["Office"], want)
	put(t, folders["Cellar"], map[string]string{"backup/docs/old.txt": "only here"})
	quiet := func(what string, do func()) {
		t.Helper()
		before := servers["Office"].Connections() + servers["Cellar"].Connections()
		do()
		if n := servers["Office"].Connections() + servers["Cellar"].Connections(); n != before {
			t.Errorf("%s: %d connections while nobody was there", what, n-before)
		}
	}
	// script runs a command that has to end with these words, although nobody can answer a question.
	script := func(texts []string, args ...string) (run string) {
		t.Helper()
		began := time.Now()
		out, errOut, code := e.run("", args...)
		if code != 1 || time.Since(began) > time.Minute {
			t.Errorf("%q ended with code %d after %s", args, code, time.Since(began))
		}
		wantTexts(t, fmt.Sprintf("%q", args), out+errOut, texts...)
		return regexp.MustCompile(`r_[a-z0-9]{12}`).FindString(out + errOut)
	}
	signIn := func(label string) string { return "connections sign-in " + ids[label] }

	job := e.job(wire.NewJob{Name: "Letters", A: wire.Location{Connection: ids["Office"]}, B: wire.Location{Connection: ids["Cellar"], Path: "backup"}, Mode: wire.ModeMirror})
	id := ""
	quiet("a look", func() {
		id = script([]string{signIn("Office"), "goes on by itself"}, "run", "Letters")
		e.awaitRun(id, "waiting for Office", waitsAt(wire.CodeCodeRequired, "Office"))
		time.Sleep(time.Second)
	})
	var all []wire.Job
	if err := e.do(http.MethodGet, "/v1/jobs", nil, &all); err != nil || len(all) != 1 || all[0].ID != job || all[0].Needs != "waits" {
		t.Errorf("the list of the jobs says %+v, %v", all, err)
	}
	e.signInWithCode(ids["Office"], codes["Office"])
	r := e.awaitRun(id, "waiting for Cellar", waitsAt(wire.CodeCodeRequired, "Cellar"))
	if d := r.Reason.Details; d == nil || d.SignIn != ids["Cellar"] {
		t.Errorf("the run does not say where to sign in: %+v", d)
	}
	e.signInWithCode(ids["Cellar"], codes["Cellar"])
	e.awaitRun(id, "ready", isReady)

	// Somebody has seen the plan, and a script begins it. By then the server has forgotten both sign-ins.
	servers["Office"].DropConnections()
	servers["Cellar"].DropConnections()
	time.Sleep(200 * time.Millisecond)
	quiet("the work", func() {
		script([]string{"connections sign-in ", "goes on by itself"}, "runs", "start", id)
		time.Sleep(time.Second)
	})
	e.signInWithCode(ids["Office"], codes["Office"])
	e.signInWithCode(ids["Cellar"], codes["Cellar"])
	e.awaitRun(id, "at work", func(r wire.Run) bool { return r.Steps.Done > 0 })
	servers["Cellar"].DropConnections()
	r = e.awaitRun(id, "waiting in the middle, or done", func(r wire.Run) bool { return r.Reason != nil || r.State == wire.RunEnded })
	if r.State == wire.RunEnded {
		t.Fatal("nothing was left to go on with")
	}
	quiet("the next engine", func() {
		if code := e.stop(syscall.SIGTERM); code != 0 {
			t.Fatalf("the engine ended with code %d", code)
		}
		e.launch()
		time.Sleep(time.Second)
	})
	e.signInWithCode(ids["Office"], codes["Office"])
	e.signInWithCode(ids["Cellar"], codes["Cellar"])
	e.endedRun(id, 201)
	got := readFiles(t, filepath.Join(folders["Cellar"], "backup"))
	maps.DeleteFunc(got, func(at, _ string) bool { return isInTrash(at) })
	compareTrees(t, "Cellar", got, want)
	for label, c := range codes {
		if _, wrong := c.Seen(); wrong != 0 {
			t.Errorf("%s got %d wrong codes", label, wrong)
		}
	}
}

// A run keeps the limits for the speed, as every copy does, and goes on at full speed when they are taken away.
func TestJobsWithALimit(t *testing.T) {
	t.Parallel()
	e := start(t)
	root := t.TempDir()
	put(t, root, map[string]string{"backup/": ""})
	line, to := e.overCounted(testssh.Start(t, testssh.Config{Dir: root}))
	const size = 6_000_000 // ten minutes with the lowest limit
	source, want := t.TempDir(), map[string]string{"film": noise(size), "small": "x"}
	put(t, source, want)
	job := e.job(wire.NewJob{A: wire.Location{Connection: wire.LocalID, Path: strings.Trim(source, "/")}, B: wire.Location{Connection: to, Path: "backup"}, Mode: wire.ModeMirror})
	var r wire.Run
	if err := e.do(http.MethodPost, "/v1/jobs/"+job+"/compare", wire.NewRun{}, &r); err != nil {
		t.Fatal(err)
	}
	r = e.awaitRun(r.ID, "ready", isReady)
	e.limit("--up", "10k")
	before := line.up.Load()
	if err := e.do(http.MethodPost, "/v1/runs/"+r.ID+"/start", wire.StartRun{Seen: r.Seen}, nil); err != nil {
		t.Fatal(err)
	}
	e.awaitRun(r.ID, "past the small file", func(r wire.Run) bool { return r.Steps.Done > 0 })
	time.Sleep(3 * time.Second)
	if sent := line.up.Load() - before; sent > size/4 {
		t.Errorf("with a limit, %d bytes went out", sent)
	}
	var parts []wire.Transfer
	if err := e.do(http.MethodGet, "/v1/transfers?run="+r.ID, nil, &parts); err != nil || len(parts) != 1 {
		t.Fatalf("the parts are %+v, %v", parts, err)
	}
	if out, errOut, code := e.run("", "transfers", "limit", parts[0].ID, "1M"); code != 1 || !strings.Contains(errOut, "a part of the run "+r.ID) {
		t.Errorf("a limit for a part: code %d, %s%s", code, out, errOut)
	}
	e.limit("--up", "none")
	e.endedRun(r.ID, 2)
	compareTrees(t, "the server", readFiles(t, filepath.Join(root, "backup")), want)
}

// Nobody has accepted the certificate of the target yet, and later it has another one, in the middle of the work. The run says so each time, sends nothing
// there, and goes on after the answer.
func TestJobsWithACertificate(t *testing.T) {
	t.Parallel()
	first, second := testtls.Certificate(t, nil, nil), testtls.Certificate(t, nil, nil)
	e := start(t)
	e.secrets = append(e.secrets, realCertificatePassword)
	root := t.TempDir()
	put(t, root, map[string]string{"backup/": ""})
	f, options := davBehindTLS(t, root, first)
	source, want := folder(t, 60)
	to := e.labelled("NAS", "webdav", options)
	job := e.job(wire.NewJob{A: wire.Location{Connection: wire.LocalID, Path: strings.Trim(source, "/")}, B: wire.Location{Connection: to, Path: "backup"}, Mode: wire.ModeMirror})
	_, errOut, code := e.run("", "run", job)
	if code != 1 {
		t.Errorf("a script ended with code %d", code)
	}
	wantTexts(t, "a script", errOut, "“NAS”: ", testtls.Fingerprint(first), "filebridge trust ", "goes on by itself")
	var runs wire.Runs
	if err := e.do(http.MethodGet, "/v1/runs?job="+job, nil, &runs); err != nil || len(runs.Runs) != 1 {
		t.Fatalf("the runs of the job: %+v, %v", runs, err)
	}
	id := runs.Runs[0].ID
	r := e.awaitRun(id, "asking about the certificate", waitsAt(wire.CodeTrustRequired, "NAS"))
	if got := f.Received(); got != "" {
		t.Fatalf("before the yes, the server has got %q", got)
	}
	e.yes(r.Reason.AsError(), first)
	r = e.awaitRun(id, "ready", isReady)

	f.After(1_500_000, func() {
		f.Show(second)
		f.Received()
	})
	if err := e.do(http.MethodPost, "/v1/runs/"+id+"/start", wire.StartRun{Seen: r.Seen}, nil); err != nil {
		t.Fatal(err)
	}
	r = e.awaitRun(id, "asking about the other certificate", waitsAt(wire.CodeTrustRequired, "NAS"))
	c := r.Reason.Details.Challenge
	if c == nil || c.OldFingerprint != testtls.Fingerprint(first) || c.Fingerprint != testtls.Fingerprint(second) {
		t.Errorf("the question: %+v", c)
	}
	time.Sleep(2 * time.Second)
	if got := f.Received(); got != "" {
		t.Fatalf("whoever shows the other certificate has got %d bytes: %.300q", len(got), got)
	}
	e.yes(e.awaitRun(id, "still asking", waitsAt(wire.CodeTrustRequired, "NAS")).Reason.AsError(), second)
	e.awaitRun(id, "at its end", func(r wire.Run) bool {
		return r.State == wire.RunEnded && r.Result == wire.ResultDone && r.Steps.Failed == 0
	})
	got := readFiles(t, filepath.Join(root, "backup"))
	compareTrees(t, "the server", got, want)
}

// A backup by a script, night after night, as README.md has it. The server is away from the first moment on, or stands still in the middle of the work: the
// command ends when its time is over, with a code of its own, and the next night goes on by itself and has everything. Nobody has to do anything in between.
// How much one night gets done says the computer. So there are as many short ones as it needs until the server stands still, and the time of the others is so
// long that only something wrong uses it up.
func TestJobsEveryNight(t *testing.T) {
	t.Parallel()
	e := start(t)
	to, line := behindACable(e)
	source := e.here()
	want := map[string]string{}
	for n := range 60 {
		want[fmt.Sprintf("%d/letter %02d.txt", n%4, n)] = noise(20_000)
	}
	put(t, source.root, map[string]string{"docs/": ""})
	put(t, filepath.Join(source.root, "docs"), want)
	put(t, to.root, map[string]string{"backup/": ""})
	night := func(limit string, code int, texts ...string) {
		t.Helper()
		began := time.Now()
		out, errOut, got := e.run("", "run", "Backup", "--yes", "--give-up-after", limit)
		if got != code {
			t.Errorf("the night ended with code %d after %s, want %d: %s%s", got, time.Since(began), code, out, errOut)
		}
		wantTexts(t, "a night", out+errOut, texts...)
	}
	if _, errOut, code := e.run("", "jobs", "add", "Backup", source.root+"/docs", to.connection+":backup", "--delete-extra"); code != 0 {
		t.Fatal(errOut)
	}

	line.setCut(true)
	night("10s", 5, "gave up after 10 seconds; the ", "nothing was changed")
	line.setCut(false)
	night("15m", 0, "60 new files: copy them to backup (")

	for n := range 60 {
		name := fmt.Sprintf("%d/letter %02d.txt", n%4, n)
		want[name] = noise(30_000 + n)
		put(t, filepath.Join(source.root, "docs"), map[string]string{name: want[name]})
	}
	sent := 0
	line.mu.Lock()
	line.seen = func(_ net.Conn, some []byte) { // which has the lock
		if sent += len(some); sent > 900_000 { // about half of it
			line.frozen, line.seen = make(chan struct{}), nil
		}
	}
	line.mu.Unlock()
	standsStill := func() bool {
		line.mu.Lock()
		defer line.mu.Unlock()
		return line.frozen != nil
	}
	// Its time can also be over before that, and then the next one goes on just the same. The last one has met the server that stands still.
	for n := 0; !standsStill(); n++ {
		if night("10s", 5, "gave up after 10 seconds; the "); n == 60 {
			t.Fatal("in so many nights, not even half of the files got to the server")
		}
	}
	line.setFrozen(false)
	want["after that.txt"] = "written on the third day"
	put(t, filepath.Join(source.root, "docs"), map[string]string{"after that.txt": want["after that.txt"]})
	night("15m", 0, "was paused before its end. It goes on first", "1 new file: copy it to backup (")
	got := readFiles(t, filepath.Join(to.root, "backup"))
	maps.DeleteFunc(got, func(at, _ string) bool { return isInTrash(at) || strings.HasSuffix(at, "/") })
	compareTrees(t, "the server", got, want)
}

// A folder that nobody may read is not an empty one. Whoever hears that the original is empty looks for a disk that is missing.
func TestJobsWithAClosedFolder(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	t.Parallel()
	e := start(t)
	original, target := t.TempDir(), t.TempDir()
	put(t, original, map[string]string{"closed/a.txt": "one"})
	put(t, target, map[string]string{"closed/a.txt": "one"})
	closed := filepath.Join(original, "closed")
	if err := os.Chmod(closed, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(closed, 0o700) })
	out, errOut, code := e.run("", "compare", "--yes", original, target)
	if code != 4 || strings.Contains(out+errOut, "is empty") || !strings.Contains(errOut, "1 file or folder needs you") {
		t.Errorf("exit code %d:\n%s%s", code, out, errOut)
	}
}
