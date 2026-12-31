package rcl

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// waitForNews asks for a sign-in as a client does, until it waits for a person or is over.
func waitForNews(t *testing.T, r *Runtime, now wire.ServerSignIn, err error) wire.ServerSignIn {
	t.Helper()
	for range 20 {
		if err != nil {
			t.Fatal(err)
		}
		if now.State != wire.SignInWorking {
			return now
		}
		now, err = r.SignInNow(t.Context(), now.ID)
	}
	t.Fatalf("the sign-in does not get on: %+v", now)
	return now
}

func beginSignIn(t *testing.T, r *Runtime, id string) wire.ServerSignIn {
	t.Helper()
	now, err := r.SignIn(t.Context(), id)
	return waitForNews(t, r, now, err)
}

func answerWith(t *testing.T, r *Runtime, now wire.ServerSignIn, answers ...string) wire.ServerSignIn {
	t.Helper()
	next, err := r.AnswerSignIn(t.Context(), now.ID, wire.SignInAnswer{Step: now.Step, Answers: answers})
	return waitForNews(t, r, next, err)
}

// signInWithCode signs in with one code.
func signInWithCode(t *testing.T, r *Runtime, id string, codes *testssh.Codes) {
	t.Helper()
	now := beginSignIn(t, r, id)
	if now.State != wire.SignInAsks || len(now.Questions) != 1 || now.Questions[0] != (wire.SignInQuestion{Text: "Verification code:"}) {
		t.Fatalf("the question is %+v", now)
	}
	if now = answerWith(t, r, now, codes.New()); now.State != wire.SignInDone || now.Error != nil {
		t.Fatalf("the sign-in has ended with %+v, %+v", now, now.Error)
	}
}

// wantAsks fails unless the server of a connection wants a person.
func wantAsks(t *testing.T, r *Runtime, id string) {
	t.Helper()
	_, err := listNames(t, r, id)
	if e := wantCode(t, err, wire.CodeCodeRequired); e.Details != nil && e.Details.Connection != "" {
		t.Errorf("the error of %s is about %s", id, e.Details.Connection)
	}
}

// One code is enough for everything. The server never gets the password as a code, not even at the first contact, when nobody knows yet that
// it wants one, and it gets no visit at all as long as nobody is there.
func TestOneCodeForAll(t *testing.T) {
	for _, offersPassword := range []bool{false, true} {
		r, s := testRuntime(t, nil)
		codes := &testssh.Codes{}
		server := trustedServer(t, s, "c_code", testssh.Config{Interview: codes.Interview, OffersPassword: offersPassword, HasSums: true, MaxSessions: 10})
		server.WriteFile("/hello.txt", "hello")
		wantAsks(t, r, "c_code")
		before := server.Connections()
		for range 3 {
			wantAsks(t, r, "c_code")
		}
		if n := server.Connections(); n != before {
			t.Errorf("%d connections while nobody was there, want none", n-before)
		}
		if answers, _ := codes.Seen(); len(answers) > 0 {
			t.Errorf("the server got %q as codes, although nobody has given one", answers)
		}
		signInWithCode(t, r, "c_code", codes)
		var work sync.WaitGroup
		for range 10 {
			work.Go(func() { wantFile(t, r, "c_code") })
			work.Go(func() {
				if content, err := readAll(r, "c_code", "hello.txt", nil); content != "hello" || err != nil {
					t.Errorf("got %q, %v", content, err)
				}
			})
		}
		work.Wait()
		if n := server.SignIns(); n != 1 {
			t.Errorf("%d sign-ins, want 1", n)
		}
		if answers, wrong := codes.Seen(); len(answers) != 1 || wrong != 0 {
			t.Errorf("the server got the codes %q, %d of them wrong", answers, wrong)
		}
		// A server that takes a password alone too gets it at the first contact, as from rclone. With PAM, that is once a wrong code. From then
		// on its questions come first, also after a loss.
		server.DropConnections()
		eventually(t, "the loss", func() bool { _, err := listNames(t, r, "c_code"); return wire.CodeOf(err) == wire.CodeCodeRequired })
		signInWithCode(t, r, "c_code", codes)
		if n := server.WrongPasswords(); offersPassword && n != 1 || !offersPassword && n != 0 {
			t.Errorf("offers a password alone %v: it got that %d times", offersPassword, n)
		}
		_, most, all := server.Sessions()
		t.Logf("%d connections, %d sign-ins, %d sessions at most at the same time, %d in all", server.Connections(), server.SignIns(), most, all)
		_ = r.Close(t.Context())
	}
}

// Whoever does not save the password can give it each time, with the code. That needs a person who begins, because without a key and a
// password a connection takes its key from the SSH agent.
func TestPasswordAndCodeByHand(t *testing.T) {
	r, s := testRuntime(t, nil)
	codes := &testssh.Codes{}
	server := trustedServer(t, s, "c_code", testssh.Config{Interview: codes.Interview})
	server.WriteFile("/hello.txt", "hello")
	_ = s.DeleteOption("c_code", "pass")
	now := beginSignIn(t, r, "c_code")
	if len(now.Questions) != 1 || now.Questions[0].Text != "Password:" {
		t.Fatalf("the first question is %+v, %+v", now, now.Error)
	}
	now = answerWith(t, r, now, testssh.Password)
	if len(now.Questions) != 1 || now.Questions[0].Text != "Verification code:" {
		t.Fatalf("the second question is %+v, %+v", now, now.Error)
	}
	if now = answerWith(t, r, now, " "+codes.New()+" "); now.State != wire.SignInDone { // it was copied
		t.Fatalf("%+v, %+v", now, now.Error)
	}
	wantFile(t, r, "c_code")
	if c, _ := s.Connection("c_code"); c.Options["pass"] != "" {
		t.Error("the password was saved")
	}
}

// Two servers on the way to a third one, and the first and the last want a code. It is always clear which one asks, one sign-in at each is
// enough, and a code goes only to the one that has asked for it.
func TestCodesOnTheWay(t *testing.T) {
	r, s := testRuntime(t, nil)
	first, last := &testssh.Codes{}, &testssh.Codes{}
	outer := gate(t, s, "c_outer", testssh.Config{Interview: first.Interview})
	middle := behindWith(t, s, "c_middle", "c_outer", testssh.Config{Forward: testssh.Anywhere}, outer)
	target := behindWith(t, s, "c_target", "c_middle", testssh.Config{Interview: last.Interview}, outer, middle)
	target.WriteFile("/hello.txt", "hello")

	_, err := listNames(t, r, "c_target")
	if e := wantCode(t, err, wire.CodeCodeRequired); e.Details == nil || e.Details.Connection != "c_outer" || e.Details.SignIn != "c_outer" {
		t.Fatalf("the first question is about %+v", e.Details)
	}
	// With the target itself, both are asked one after the other, from the outside in.
	now := beginSignIn(t, r, "c_target")
	if now.Server == nil || now.Server.Connection != "c_outer" {
		t.Fatalf("the first question is of %+v", now.Server)
	}
	now = answerWith(t, r, now, first.New())
	if now.State != wire.SignInAsks || now.Server.Connection != "c_target" {
		t.Fatalf("the second question is of %+v, %+v", now, now.Server)
	}
	if now = answerWith(t, r, now, last.New()); now.State != wire.SignInDone {
		t.Fatalf("%+v, %+v", now, now.Error)
	}
	for range 3 {
		wantFile(t, r, "c_target")
	}
	for name, server := range map[string]*testssh.Server{"outer": outer, "middle": middle, "target": target} {
		if n := server.SignIns(); n != 1 {
			t.Errorf("%s: %d sign-ins, want 1", name, n)
		}
	}
	for name, codes := range map[string]*testssh.Codes{"first": first, "last": last} {
		if answers, wrong := codes.Seen(); len(answers) != 1 || wrong > 0 {
			t.Errorf("%s: %q, %d wrong", name, answers, wrong)
		}
	}

	target.DropConnections() // only the last one asks now
	eventually(t, "the loss", func() bool { _, err := listNames(t, r, "c_target"); return wire.CodeOf(err) == wire.CodeCodeRequired })
	now = beginSignIn(t, r, "c_target")
	if now.State != wire.SignInAsks || now.Server.Connection != "c_target" {
		t.Errorf("after the loss of the last one, the question is of %+v", now.Server)
	}
	if err := r.EndSignIn(now.ID); err != nil {
		t.Error(err)
	}
}

// hearSignIns returns what tells how often it was said that somebody has signed in to a server.
func hearSignIns(r *Runtime) (heard func(id string) int) {
	var mu sync.Mutex
	all := map[string]int{}
	r.SignedIn = func(id string) {
		mu.Lock()
		defer mu.Unlock()
		all[id]++
	}
	return func(id string) int {
		mu.Lock()
		defer mu.Unlock()
		return all[id]
	}
}

// Somebody has given the code of the server on the way, and does not go on with the one behind it. What waits for the first one goes on: nobody
// would think that it still needs somebody.
func TestSignedInOnlyOnTheWay(t *testing.T) {
	r, s := testRuntime(t, nil)
	first, last := &testssh.Codes{}, &testssh.Codes{}
	outer := gate(t, s, "c_outer", testssh.Config{Interview: first.Interview})
	behindWith(t, s, "c_target", "c_outer", testssh.Config{Interview: last.Interview}, outer)
	heard := hearSignIns(r)
	wantAsks(t, r, "c_outer")
	now := answerWith(t, r, beginSignIn(t, r, "c_target"), first.New())
	if now.State != wire.SignInAsks || now.Server.Connection != "c_target" {
		t.Fatalf("the second question is of %+v, %+v", now, now.Server)
	}
	if n := heard("c_outer"); n != 1 {
		t.Errorf("everybody has heard %d times that the first one is open, want 1", n)
	}
	if err := r.EndSignIn(now.ID); err != nil {
		t.Fatal(err)
	}
	waitForEnd(t, r, now.ID)
	if n := heard("c_target"); n != 0 {
		t.Errorf("everybody has heard %d times that the second one is open", n)
	}
	if _, err := listNames(t, r, "c_outer"); err != nil {
		t.Error(err)
	}
}

// Somebody signs in once more before a long copy, and the server has been silent for a while. The connection of before is still there, and does not
// count as a sign-in that has worked.
func TestSignInToASilentServer(t *testing.T) {
	r, s := testRuntime(t, func(l *limits) { l.ways.Alive = time.Second })
	codes := &testssh.Codes{}
	server := trustedServer(t, s, "c_code", testssh.Config{Interview: codes.Interview})
	signInWithCode(t, r, "c_code", codes)
	server.Freeze()
	now := beginSignIn(t, r, "c_code")
	if now.State != wire.SignInFailed || now.Error == nil || now.Error.Code != wire.CodeRemoteUnreachable {
		t.Errorf("the server does not answer, and the sign-in says %+v, %+v", now, now.Error)
	}
	server.Unfreeze()
	if now = beginSignIn(t, r, "c_code"); now.State != wire.SignInDone || server.SignIns() != 1 {
		t.Errorf("after that: %+v, %+v, and %d sign-ins", now, now.Error, server.SignIns())
	}
}

// A server on the way rings a phone by itself, while nobody looks at the page, and the user says yes there. What was told before that a person is
// needed goes on.
func TestYesOnThePhoneAlone(t *testing.T) {
	r, s := testRuntime(t, nil)
	yes := make(chan bool)
	outer := gate(t, s, "c_outer", testssh.Config{After: "password", Interview: func(ask testssh.Ask) error {
		_, err := ask("", "Autopushing login request to phone...")
		<-yes
		return err
	}})
	goOn := sync.OnceFunc(func() { close(yes) })
	t.Cleanup(goOn) // or the server would not end
	behind(t, s, "c_target", "c_outer", outer)
	heard := hearSignIns(r)
	_, err := listNames(t, r, "c_target")
	wantCode(t, err, wire.CodeCodeRequired)
	goOn()
	eventually(t, "somebody hears of it", func() bool { return heard("c_outer") == 1 })
	wantFile(t, r, "c_target")
}

// After the connection was lost, everything waits, and the server hears nothing until somebody is there. One new code is enough then, also for
// the backend that was open all the time.
func TestCodeAfterALoss(t *testing.T) {
	r, s := testRuntime(t, nil)
	codes := &testssh.Codes{}
	server := trustedServer(t, s, "c_code", testssh.Config{Interview: codes.Interview})
	server.WriteFile("/hello.txt", "hello")
	var heard atomic.Int32
	r.SignedIn = func(id string) {
		if id == "c_code" {
			heard.Add(1)
		}
	}
	signInWithCode(t, r, "c_code", codes)
	wantFile(t, r, "c_code")
	server.DropConnections()
	eventually(t, "the loss", func() bool { _, err := listNames(t, r, "c_code"); return wire.CodeOf(err) == wire.CodeCodeRequired })
	before := server.Connections()
	for range 5 {
		wantAsks(t, r, "c_code")
	}
	if n := server.Connections(); n != before {
		t.Errorf("%d connections while nobody was there", n-before)
	}
	signInWithCode(t, r, "c_code", codes)
	wantFile(t, r, "c_code")
	if server.SignIns() != 2 || heard.Load() != 2 {
		t.Errorf("%d sign-ins, %d of them told, want 2", server.SignIns(), heard.Load())
	}
}

// After a sleep of the computer, connections are dead without saying so, and all of them begin anew, also those to servers on the way. The one
// for which somebody has given a code goes on.
func TestCodeThroughASleep(t *testing.T) {
	r, s := testRuntime(t, nil)
	codes := &testssh.Codes{}
	server := trustedServer(t, s, "c_code", testssh.Config{Interview: codes.Interview})
	server.WriteFile("/hello.txt", "hello")
	outer := gate(t, s, "c_outer", testssh.Config{})
	behind(t, s, "c_behind", "c_outer", outer)
	signInWithCode(t, r, "c_code", codes)
	wantFile(t, r, "c_code")
	wantFile(t, r, "c_behind")
	outer.StallConnections()
	r.Awake()
	limited(r, 10*time.Second, func() { wantFile(t, r, "c_behind") }) // without that, the dead connection would be noticed only after 15
	wantFile(t, r, "c_code")
	if server.SignIns() != 1 || outer.SignIns() != 2 {
		t.Errorf("%d sign-ins with a code, want 1, and %d without, want 2", server.SignIns(), outer.SignIns())
	}
}

// Somebody turns the second step on while a connection is open, and off again later. The server never gets the password as a code, and as soon
// as it asks nobody any more, everything is as before.
func TestSecondStepComesAndGoes(t *testing.T) {
	r, s := testRuntime(t, nil)
	codes := &testssh.Codes{}
	server := trustedServer(t, s, "c_code", testssh.Config{})
	server.WriteFile("/hello.txt", "hello")
	wantFile(t, r, "c_code")
	server.SetInterview(codes.Interview)
	server.DropConnections()
	eventually(t, "the question", func() bool { _, err := listNames(t, r, "c_code"); return wire.CodeOf(err) == wire.CodeCodeRequired })
	if c, _ := s.Connection("c_code"); c.Options[store.AsksOption] == "" {
		t.Error("nobody has noted that the server asks")
	}
	signInWithCode(t, r, "c_code", codes)
	wantFile(t, r, "c_code")
	if answers, _ := codes.Seen(); len(answers) != 1 {
		t.Errorf("the server got the codes %q", answers)
	}

	server.SetInterview(nil)
	server.DropConnections()
	eventually(t, "the loss", func() bool { _, err := listNames(t, r, "c_code"); return wire.CodeOf(err) == wire.CodeCodeRequired })
	if now := beginSignIn(t, r, "c_code"); now.State != wire.SignInDone {
		t.Fatalf("%+v, %+v", now, now.Error)
	}
	if c, _ := s.Connection("c_code"); c.Options[store.AsksOption] != "" {
		t.Error("the server still counts as one that asks")
	}
	server.DropConnections()
	eventually(t, "a sign-in without a person", func() bool { names, err := listNames(t, r, "c_code"); return err == nil && names == "hello.txt" })
}

// Two windows look at one sign-in, and only the first answer goes to the server. If somebody changes the connection meanwhile, the question
// is over, and so it is after a no. Nothing of that costs a code.
func TestOneSignInForAllWindows(t *testing.T) {
	r, s := testRuntime(t, nil)
	codes := &testssh.Codes{}
	server := trustedServer(t, s, "c_code", testssh.Config{Interview: codes.Interview})
	server.WriteFile("/hello.txt", "hello")
	one, other := beginSignIn(t, r, "c_code"), beginSignIn(t, r, "c_code")
	if one.ID != other.ID || one.Step != other.Step {
		t.Errorf("two sign-ins: %+v, %+v", one, other)
	}
	if err := r.Edit("c_code", nil, withOptions(map[string]string{"user": testssh.User})); err != nil {
		t.Fatal(err)
	}
	now := waitForEnd(t, r, one.ID)
	if now.State != wire.SignInFailed || now.Error == nil || !strings.Contains(now.Error.Message, "the connection was changed or deleted meanwhile") {
		t.Errorf("after a change: %+v, %+v", now, now.Error)
	}
	one = beginSignIn(t, r, "c_code")
	if err := r.EndSignIn(one.ID); err != nil {
		t.Fatal(err)
	}
	if now = waitForEnd(t, r, one.ID); now.State != wire.SignInFailed || now.Error == nil || now.Error.Message != "this sign-in was ended in another window" {
		t.Errorf("after a no: %+v, %+v", now, now.Error)
	}
	_, err := r.AnswerSignIn(t.Context(), one.ID, wire.SignInAnswer{Step: one.Step, Answers: []string{"1"}})
	wantCode(t, err, wire.CodeChanged)

	old := one
	one = beginSignIn(t, r, "c_code")
	_, err = r.AnswerSignIn(t.Context(), old.ID, wire.SignInAnswer{Step: old.Step, Answers: []string{"1"}}) // another window still shows the first question
	wantCode(t, err, wire.CodeChanged)
	if now := answerWith(t, r, one, codes.New()); now.State != wire.SignInDone {
		t.Fatalf("%+v, %+v", now, now.Error)
	}
	_, err = r.AnswerSignIn(t.Context(), one.ID, wire.SignInAnswer{Step: one.Step, Answers: []string{"2"}})
	wantCode(t, err, wire.CodeChanged)
	if answers, wrong := codes.Seen(); len(answers) != 1 || wrong > 0 {
		t.Errorf("the server got the codes %q", answers)
	}
	if _, err := r.SignInNow(t.Context(), "s_unknown"); wire.CodeOf(err) != wire.CodeNotFound {
		t.Errorf("an unknown sign-in: %v", err)
	}
}

// The words of an error are about the server that people want, and not about one on the way, also through a folder of the connection.
func TestErrorsOfAServerThatAsks(t *testing.T) {
	r, s := testRuntime(t, nil)
	codes := &testssh.Codes{}
	server := trustedServer(t, s, "c_code", testssh.Config{Interview: codes.Interview})
	now := beginSignIn(t, r, "c_code")
	server.DropConnections() // it has waited for too long
	now = waitForEnd(t, r, now.ID)
	if e := now.Error; e == nil || e.Message != `the sign-in at the server "c_code" did not come to an end: ssh: handshake failed: the server has ended the sign-in before it had an answer` {
		t.Errorf("a server that gives up: %+v", now.Error)
	}
	server.Close()
	if now = beginSignIn(t, r, "c_code"); now.Error == nil || now.Error.Code != wire.CodeRemoteUnreachable || !strings.HasPrefix(now.Error.Message, `the server "c_code" cannot be reached: `) {
		t.Errorf("a server that is away: %+v", now.Error)
	}
	_ = s.SetOption("c_code", store.AsksOption, "true")
	_ = s.Add(store.Connection{ID: "c_union", Label: "Union", Type: "union", BuildsOn: []wire.Reference{{Connection: "c_code", Name: "a"}}})
	_, err := listNames(t, r, "c_union")
	if e := wantCode(t, err, wire.CodeCodeRequired); e.Details == nil || e.Details.SignIn != "c_code" || !strings.HasPrefix(e.Message, "“c_code” wants something at the sign-in") {
		t.Errorf("through a union: %+v, %+v", e, e.Details)
	}
	if _, err := r.SignIn(t.Context(), "c_union"); wire.CodeOf(err) != wire.CodeNotSupported {
		t.Errorf("a sign-in to a union: %v", err)
	}

	// The key of a server comes before everything else. Nobody can say who asks before that.
	unknown := testssh.Start(t, testssh.Config{Interview: codes.Interview})
	s.addSFTP("c_new", unknown)
	if now = beginSignIn(t, r, "c_new"); now.Error == nil || now.Error.Code != wire.CodeTrustRequired || now.Error.Details.Challenge == nil || unknown.LoginAttempts() != 0 {
		t.Errorf("a server that nobody trusts yet: %+v, after %d tries to sign in", now.Error, unknown.LoginAttempts())
	}
}

func waitForEnd(t *testing.T, r *Runtime, id string) (now wire.ServerSignIn) {
	t.Helper()
	eventually(t, "the end of the sign-in", func() bool {
		var err error
		if now, err = r.SignInNow(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		return now.State == wire.SignInDone || now.State == wire.SignInFailed
	})
	return now
}

// A wrong code goes to the server once, and so does a wrong password. Nothing tries again by itself, whatever asks for files meanwhile. The
// code is in no text and in no log, also if the server repeats it, and neither is the password.
func TestWrongCodeIsSentOnce(t *testing.T) {
	var log lockedBuffer
	r, s := runtimeWithLog(t, &log, nil)
	codes := &testssh.Codes{}
	server := trustedServer(t, s, "c_code", testssh.Config{Interview: func(ask testssh.Ask) error {
		given := ""
		err := codes.Interview(func(name, text string, questions ...testssh.Question) ([]string, error) {
			answers, err := ask(name, "Do not give "+testssh.Password+" to anybody.", questions...)
			if err == nil {
				given = answers[0]
			}
			return answers, err
		})
		if err != nil {
			_, _ = ask("", "", testssh.Question{Text: given + " is wrong. Your code: "})
		}
		return err
	}})
	now := beginSignIn(t, r, "c_code")
	if now.Text != "Do not give [redacted] to anybody." {
		t.Errorf("the text of the server is %q", now.Text)
	}
	now = answerWith(t, r, now, "990099")
	if now.State != wire.SignInAsks || now.Questions[0].Text != "990099 is wrong. Your code:" {
		t.Fatalf("the next question: %+v, %+v", now, now.Error)
	}
	_, err := listNames(t, r, "c_code") // while the question is open
	if e := wantCode(t, err, wire.CodeCodeRequired); e.Details.Asked != "" {
		t.Errorf("everybody hears %q", e.Details.Asked)
	}
	now = answerWith(t, r, now, "880088")
	if e := now.Error; now.State != wire.SignInFailed || e == nil || e.Code != wire.CodeRemoteAuthFailed || !strings.Contains(e.Message, "“c_code” has not let you in; the code can be wrong, too old or used already") {
		t.Fatalf("a wrong code: %+v, %+v", now, now.Error)
	}
	for range 5 {
		wantAsks(t, r, "c_code")
	}
	if answers, wrong := codes.Seen(); !slices.Equal(answers, []string{"990099"}) || wrong != 1 || server.Connections() != 1 {
		t.Errorf("the server got %q over %d connections", answers, server.Connections())
	}
	for _, secret := range []string{"990099", "880088", testssh.Password} {
		if strings.Contains(log.String(), secret) || strings.Contains(fmt.Sprintf("%+v %+v", now, now.Error), secret) {
			t.Errorf("%s is in the log or in the error", secret)
		}
	}
}
