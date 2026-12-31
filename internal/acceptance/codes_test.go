//go:build unix

package acceptance

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests are about servers that want a one-time code, with the whole program. The rules for a single sign-in are tried in
// internal/rcl/way/person_test.go and internal/rcl/person_test.go.

// signInWithCode signs in to the server of a connection as a page does, with one new code.
func (e *engine) signInWithCode(id string, codes *testssh.Codes) {
	e.t.Helper()
	var now wire.ServerSignIn
	path := "/v1/connections/" + id + "/sign-in"
	for method := http.MethodPost; ; method = http.MethodGet {
		if err := e.do(method, path, nil, &now); err != nil {
			e.t.Fatal(err)
		}
		path = "/v1/sign-ins/" + now.ID
		if now.State != wire.SignInWorking {
			break
		}
	}
	if now.State != wire.SignInAsks || len(now.Questions) != 1 || now.Questions[0].Text != "Verification code:" {
		e.t.Fatalf("the question is %+v, %+v", now, now.Error)
	}
	code := codes.New()
	e.secrets = append(e.secrets, code)
	err := e.do(http.MethodPost, path+"/answer", wire.SignInAnswer{Step: now.Step, Answers: []string{code}}, &now)
	for err == nil && now.State == wire.SignInWorking {
		now = wire.ServerSignIn{}
		err = e.do(http.MethodGet, path, nil, &now)
	}
	if err != nil || now.State != wire.SignInDone {
		e.t.Fatalf("the sign-in has ended with %+v, %+v, %v", now, now.Error, err)
	}
}

func wantsCode(t wire.Transfer) bool {
	return isWaiting(t) && t.Reason.Code == wire.CodeCodeRequired && !t.Reason.Retryable && t.Reason.Details != nil && t.Reason.Details.SignIn != ""
}

// Ten transfers at once, lists, a search and deletions, all over one sign-in. In the middle the server is started again, and then the engine:
// everything waits, nothing has failed, and the server hears nothing until there is another code. With each code, all of it goes on by itself.
func TestCodeForEverythingAtOnce(t *testing.T) {
	t.Parallel()
	e := start(t)
	codes, remote := &testssh.Codes{}, t.TempDir()
	server := testssh.Start(t, testssh.Config{Dir: remote, Interview: codes.Interview, MaxSessions: 10})
	to := e.addTrusted(server)
	source, want := folder(t, 120) // some of them have to be left when the server is started again
	delete(want, "files/")
	from := e.add("local", source, nil)
	if err := os.MkdirAll(filepath.Join(remote, "old", "deep"), 0o700); err != nil {
		t.Fatal(err)
	}
	for n := range 20 {
		if err := os.WriteFile(filepath.Join(remote, "old", "deep", fmt.Sprint("letter-", n)), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	quiet := func(what string, do func()) {
		t.Helper()
		before := server.Connections()
		do()
		if n := server.Connections(); n != before {
			t.Errorf("%s: %d connections while nobody was there", what, n-before)
		}
	}
	var ids []string
	_, err := e.list(to, "")
	wantCode(t, err, wire.CodeCodeRequired)
	quiet("before the first code", func() {
		for n := range 10 {
			ids = append(ids, e.copy("", wire.Location{Connection: to, Path: fmt.Sprint("copy-", n)}, wire.Location{Connection: from, Path: "files"}))
		}
		for _, id := range ids {
			e.await(id, "waiting for a code", wantsCode)
		}
		time.Sleep(time.Second)
	})
	for n := range 10 {
		if err := e.do(http.MethodPost, "/v1/connections/"+to+"/folders", wire.NewFolder{Path: fmt.Sprint("copy-", n)}, nil); wire.CodeOf(err) != wire.CodeCodeRequired {
			t.Fatalf("a new folder: %v", err)
		}
		if err := os.Mkdir(filepath.Join(remote, fmt.Sprint("copy-", n)), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	e.signInWithCode(to, codes)
	halfWay := func(files int64) func(wire.Transfer) bool {
		return func(t wire.Transfer) bool { return t.Files.Done >= files }
	}
	e.await(ids[0], "half way", halfWay(2))
	if _, err := e.list(to, "old/deep"); err != nil {
		t.Errorf("a list beside the transfers: %v", err)
	}
	if out, errOut, code := e.run("", "find", to+":old", "letter"); code != 0 || strings.Count(out, "letter-") != 20 {
		t.Errorf("a search beside the transfers: code %d, %s%s", code, out, errOut)
	}
	if _, errOut, code := e.run("", "rm", to+":old/deep"); code != 0 {
		t.Errorf("a deletion beside the transfers: code %d, %s", code, errOut)
	}
	if n := server.SignIns(); n != 1 {
		t.Errorf("%d sign-ins, want 1", n)
	}
	_, most, all := server.Sessions()
	t.Logf("with ten transfers, a list, a search and a deletion: %d connections, %d sign-ins, %d sessions at most at the same time, %d in all", server.Connections(), server.SignIns(), most, all)

	isOver := func() bool {
		for _, id := range ids {
			if e.transfer(http.MethodGet, id, "").State != wire.TransferFinished {
				return false
			}
		}
		return true
	}
	if isOver() {
		t.Fatal("there is nothing left to go on with")
	}
	server.DropConnections()
	for _, id := range ids {
		e.await(id, "waiting for another code, or done", func(t wire.Transfer) bool { return wantsCode(t) || t.State == wire.TransferFinished })
	}
	quiet("after the loss, and in the next engine", func() {
		time.Sleep(time.Second)
		if code := e.stop(syscall.SIGTERM); code != 0 {
			t.Fatalf("the engine ended with code %d", code)
		}
		e.launch()
		for _, id := range ids {
			e.await(id, "waiting in the next engine, or done", func(t wire.Transfer) bool { return wantsCode(t) || t.State == wire.TransferFinished })
		}
		_, errOut, code := e.run("", "ls", to+":")
		if code != 1 || !strings.Contains(errOut, "connections sign-in "+to) {
			t.Errorf("a command: code %d, %s", code, errOut)
		}
	})
	e.signInWithCode(to, codes)
	for _, id := range ids {
		e.complete(id)
		e.noAttempts(id)
	}
	for n := range 10 {
		got := readFiles(t, filepath.Join(remote, fmt.Sprint("copy-", n)))
		delete(got, "files/")
		compareTrees(t, fmt.Sprint("copy ", n), got, want)
	}
	if n := server.SignIns(); n != 2 {
		t.Errorf("%d sign-ins, want 2", n)
	}
	if answers, wrong := codes.Seen(); len(answers) != 2 || wrong != 0 {
		t.Errorf("the server got %d codes, %d of them wrong", len(answers), wrong)
	}
	var c wire.Connection
	if err := e.do(http.MethodGet, "/v1/connections/"+to, nil, &c); err != nil || !c.AsksPerson || c.Options["asks"] != (wire.OptionValue{}) {
		t.Errorf("the connection says %v and has the options %v, %v", c.AsksPerson, c.Options, err)
	}
}

// A folder of a server that wants a code waits at the start of the computer, and says so. What a program was saving when the sign-in was lost
// stays on this computer, and gets to the server with the next code. All of that is one sign-in each time.
func TestVolumeWithACode(t *testing.T) {
	t.Parallel()
	e, _ := startAtHome(t)
	codes, remote := &testssh.Codes{}, t.TempDir()
	server := testssh.Start(t, testssh.Config{Dir: remote, Interview: codes.Interview, MaxSessions: 10})
	if err := os.WriteFile(filepath.Join(remote, "there.txt"), []byte("there"), 0o600); err != nil {
		t.Fatal(err)
	}
	id := e.addTrusted(server)
	_, err := e.list(id, "")
	wantCode(t, err, wire.CodeCodeRequired)
	e.signInWithCode(id, codes)
	args := []string{"--at-start", "--write"}
	if isMac { // where programs only read so far
		args = args[:1]
	}
	v := e.mounted(id, args...)
	if got := sh(t, v, `cat "$M/there.txt"`); got != "there" {
		t.Errorf("a program reads %q", got)
	}

	// A program is just saving when the connection is lost.
	news := t.TempDir()
	script := `exec 3>"$M/new.txt"; echo new >&3; touch "$1/begun"; while [ ! -e "$1/lost" ]; do sleep 0.05; done; exec 3>&-`
	if isMac {
		script = `touch "$1/begun"; while [ ! -e "$1/lost" ]; do sleep 0.05; done; ls "$M/none" "$M"; true`
	}
	saver := programAt(v, script, news)
	if err := saver.Start(); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(news, "begun")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the program does not get to write")
		}
	}
	server.DropConnections()
	write(t, filepath.Join(news, "lost"), nil)
	wantEnd(t, saver, "saving", time.Minute)
	v = e.until(v, wire.VolumeWaiting)
	if v.Reason == nil || v.Reason.Code != wire.CodeCodeRequired || v.Reason.Details == nil || v.Reason.Details.SignIn != id {
		t.Errorf("the volume waits for %+v", v.Reason)
	}
	if code := e.stop(syscall.SIGTERM); code != 0 {
		t.Fatalf("the engine ended with code %d", code)
	}
	before := server.Connections()
	e.launch()
	v = e.until(v, wire.VolumeWaiting)
	time.Sleep(time.Second)
	if n := server.Connections(); n != before {
		t.Errorf("%d connections at the start, while nobody was there", n-before)
	}
	if _, err := os.Stat(filepath.Join(remote, "new.txt")); err == nil {
		t.Error("the file is at the server already, so this shows nothing")
	}

	e.signInWithCode(id, codes)
	v = e.until(v, wire.VolumeOn)
	for deadline := time.Now().Add(time.Minute); !isMac; time.Sleep(10 * time.Millisecond) {
		if content, _ := os.ReadFile(filepath.Join(remote, "new.txt")); string(content) == "new\n" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("what was saved does not get to the server")
		}
	}
	if got := sh(t, v, `cat "$M/there.txt" "$M/new.txt"`); got != "therenew\n" && !isMac {
		t.Errorf("a program reads %q", got)
	}
	if n := server.SignIns(); n != 2 {
		t.Errorf("%d sign-ins, want 2", n)
	}
}
