//go:build unix

package main

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// runDraft runs a command whose draft takes these steps.
func runDraft(t *testing.T, steps []wire.Draft, input string, args ...string) (*fakeEngine, result) {
	t.Helper()
	f := startFake(t)
	if f.steps = steps; slices.Contains(args, "sign-in") {
		f.typ = "onedrive" // at an SSH server, that is another command
	}
	return f, f.run(t, input, args...)
}

func addArgs(args ...string) []string {
	return append([]string{"connections", "add", "sftp", "--label", "Work"}, args...)
}

// wantDraft checks what the provider got, and that a draft that was not done is given up.
func (f *fakeEngine) wantDraft(t *testing.T, r result, code int, given ...string) {
	t.Helper()
	if r.code != code {
		t.Errorf("exit code %d, want %d; %s%s", r.code, code, r.out, r.errOut)
	}
	got, deleted := f.answers()
	if !slices.Equal(got, given) {
		t.Errorf("the provider got %q, want %q", got, given)
	}
	if deleted != (code != exitOK) {
		t.Errorf("given up: %t, with exit code %d", deleted, code)
	}
	if deleted {
		contains(t, "output", r.out+r.errOut, "\nNothing was ", "!Added", "!Signed in again")
	}
}

func TestAnswersOnTheCommandLine(t *testing.T) {
	term := question("config_search_term", wire.QuestionText, "")
	steps := []wire.Draft{working, question("config_type", wire.QuestionChoice, "a", "a", "b"), working, term, secretQuestion("config_password"), done}
	f, r := runDraft(t, steps, "the option\r\nthe answer\n", addArgs("--root", "/srv", "-o", "host=h", "--answer", "config_search_term=x=y, z",
		"--answer", "config_type=b", "--secret", "config_password", "--secret", "pass", "--answer", "config_other=1", "--secret", "config_2fa")...)
	f.wantDraft(t, r, exitOK, "b", "x=y, z", "the answer")
	if n := f.begun; n.Label != "Work" || n.Type != "sftp" || n.Root != "/srv" || n.Connection != "" ||
		len(n.Options) != 2 || n.Options["host"] != "h" || n.Options["pass"] != "the option" {
		t.Errorf("sent %+v", *n)
	}
	contains(t, "output", r.out, "Added c_new", "connections check c_new")
	contains(t, "errors", r.errOut, "nobody has asked for config_other", "nobody has asked for config_2fa", "!config_type", "!the answer", "!the option")

	// A wrong answer is not given a second time.
	note := term
	note.Note = "Nothing was found.\nReally\x1b[2J"
	f, r = runDraft(t, []wire.Draft{term, note, done}, "", addArgs("--answer", "config_search_term=x")...)
	f.wantDraft(t, r, exitError, "x")
	contains(t, "errors", r.errOut, "Nothing was found.\nReally\\x1b[2J\n", "config_search_term has no answer", "--answer config_search_term=VALUE")

	f, r = runDraft(t, []wire.Draft{term, term, done}, "", addArgs("--answer", "config_search_term=x", "--answer", "config_search_term=y")...)
	f.wantDraft(t, r, exitOK, "x", "y")
}

// Box has an option whose name looks like one of a question. An option goes along with the
// others before the first question, and so does a wrong name, which the engine refuses.
func TestSecretOptionOrQuestion(t *testing.T) {
	f := startFake(t)
	f.fields = []wire.Field{{Name: "config_credentials", Class: "secret"}}
	f.steps = []wire.Draft{secretQuestion("config_2fa"), done}
	r := f.run(t, "1\n2\n3\n", addArgs("--secret", "config_2fa", "--secret", "config_credentials", "--secret", "pas")...)
	f.wantDraft(t, r, exitOK, "3")
	if want := map[string]string{"config_credentials": "1", "pas": "2"}; !maps.Equal(f.begun.Options, want) {
		t.Errorf("the options are %q, want %q", f.begun.Options, want)
	}
}

func TestMissingAnswers(t *testing.T) {
	choice := question("config_driveid", wire.QuestionChoice, "one", "one", "two")
	f, r := runDraft(t, []wire.Draft{choice, done}, "two\n", addArgs()...)
	f.wantDraft(t, r, exitError)
	contains(t, "errors", r.errOut, "Which drive?\n  one  The one\n       More about one\n  two  The two\n", "the question config_driveid has no answer; add --answer config_driveid=VALUE")

	f, r = runDraft(t, []wire.Draft{question("config_new", wire.QuestionYesNo, "true"), done}, "yes\n", addArgs()...)
	f.wantDraft(t, r, exitError)
	contains(t, "errors", r.errOut, "Title of config_new\n  Help for config_new\n", "--answer config_new=")

	f, r = runDraft(t, []wire.Draft{secretQuestion("config_password"), done}, "hunter2\n", addArgs()...)
	f.wantDraft(t, r, exitError)
	contains(t, "errors", r.errOut, "add --secret config_password", "!hunter2")

	// Other users can read the arguments of a program.
	f, r = runDraft(t, []wire.Draft{secretQuestion("config_password"), done}, "", addArgs("--answer", "config_password=hunter2")...)
	f.wantDraft(t, r, exitUsage)
	contains(t, "errors", r.errOut, "use --secret config_password", "!hunter2")

	f, r = runDraft(t, []wire.Draft{done}, "", addArgs("--answer", "hunter2")...)
	if r.code != exitUsage || f.begun != nil {
		t.Errorf("an answer without a name: %+v", r)
	}
	contains(t, "errors", r.errOut, "--answer needs name=value", "!hunter2")
}

func TestRefusedAnswer(t *testing.T) {
	f := startFake(t)
	f.steps = []wire.Draft{question("config_type", wire.QuestionChoice, "a", "a"), done}
	f.refuse = map[string]error{"x": wire.Errorf(wire.CodeOptionInvalid, "x is not one of the choices").WithField("answer")}
	r := f.run(t, "", addArgs("--answer", "config_type=x")...)
	f.wantDraft(t, r, exitError)
	contains(t, "errors", r.errOut, "  a  The a\n", "the question config_type: x is not one of the choices (option_invalid)")
}

// These are the words of the terminal. The engine only knows the others.
func TestYesAndNoOnTheCommandLine(t *testing.T) {
	for answer, want := range map[string]string{"no": "false", "Yes": "true", "true": "true", "maybe": "maybe"} {
		f, r := runDraft(t, []wire.Draft{question("config_a", wire.QuestionYesNo, "true"), done}, "", addArgs("--answer", "config_a="+answer)...)
		f.wantDraft(t, r, exitOK, want)
	}
	// "no" is a good answer to every other question.
	f, r := runDraft(t, []wire.Draft{question("config_a", wire.QuestionText, ""), done}, "", addArgs("--answer", "config_a=no")...)
	f.wantDraft(t, r, exitOK, "no")

	f, r = runDraft(t, []wire.Draft{question("config_a", wire.QuestionYesNo, "true"), done}, "", addArgs()...)
	f.wantDraft(t, r, exitError)
	contains(t, "errors", r.errOut, "Title of config_a\n  Help for config_a\n  yes or no\n")
}

// Google Drive asks for the secret of a client ID also if it is there. It gets the option once, because it asks again after a
// wrong one.
func TestQuestionForAnOption(t *testing.T) {
	steps := func() []wire.Draft {
		return []wire.Draft{secretQuestion("client_secret"), secretQuestion("client_secret"), done}
	}
	f := startFake(t)
	f.fields = []wire.Field{{Name: "client_secret", Class: "secret"}}
	f.steps = steps()[1:]
	r := f.run(t, "hunter2\n", addArgs("--secret", "client_secret")...)
	f.wantDraft(t, r, exitOK, "hunter2")
	f = startFake(t)
	f.fields = []wire.Field{{Name: "client_secret", Class: "secret"}}
	f.steps = steps()
	r = f.run(t, "hunter2\n", addArgs("--secret", "client_secret")...)
	f.wantDraft(t, r, exitError, "hunter2")
	contains(t, "errors", r.errOut, "the question client_secret has no answer", "!hunter2")
}

// Another window has answered, or the browser was faster.
func TestStepIsOver(t *testing.T) {
	f := startFake(t)
	f.steps, f.hurry = []wire.Draft{question("a", wire.QuestionText, ""), question("b", wire.QuestionText, ""), done}, true
	r := f.run(t, "", addArgs("--answer", "a=1", "--answer", "b=2")...)
	f.wantDraft(t, r, exitOK, "2")

	f = startFake(t)
	f.steps, f.hurry = []wire.Draft{signInStep(), done}, true
	r = f.run(t, lastAddress+"\n", addArgs()...)
	f.wantDraft(t, r, exitOK)

	// The other window has begun the sign-in again. Nobody is signed in by that.
	f = startFake(t)
	f.steps, f.hurry = []wire.Draft{signInStep(), signInStep(), failedStep(wire.CodeRemoteAuthFailed, "no")}, true
	r = f.run(t, lastAddress+"\n"+lastAddress+"\n", addArgs()...)
	f.wantDraft(t, r, exitError, lastAddress)
	contains(t, "errors", r.errOut, "!Signed in")
}

func TestFailedDraft(t *testing.T) {
	f, r := runDraft(t, []wire.Draft{working, failedStep(wire.CodeRemoteAuthFailed, "The user said no."), done}, "yes\n", addArgs()...)
	f.wantDraft(t, r, exitError)
	contains(t, "errors", r.errOut, "Nothing was saved.\nfilebridge: The user said no. (remote_auth_failed)\n", "!connections sign-in")

	f, r = runDraft(t, []wire.Draft{failedStep(wire.CodeInUse, "The port 53682 is in use."), done}, "", addArgs("--json")...)
	f.wantDraft(t, r, exitError)
	lines := strings.Split(strings.TrimSpace(r.out), "\n")
	contains(t, "output", lines[len(lines)-1], `{"error":{"code":"in_use"`)

	// The browser is back, but the service is not content.
	f, r = runDraft(t, []wire.Draft{signInStep(), working, failedStep(wire.CodeRemoteAuthFailed, "The answer was too old.")}, lastAddress+"\n", addArgs()...)
	f.wantDraft(t, r, exitError, lastAddress)
	contains(t, "errors", r.errOut, "!Signed in")
}

func TestPastedAddress(t *testing.T) {
	steps := func() []wire.Draft { return []wire.Draft{working, signInStep(), working, done} }
	f, r := runDraft(t, steps(), "\n "+lastAddress+" \r\n", addArgs()...) // over SSH
	f.wantDraft(t, r, exitOK, lastAddress)
	contains(t, "errors", r.errOut, "sign in to login.example:\n  "+signInPage+"\n", "begins\nwith "+signInEnd+". That is right.", "on standard input", "\nSigned in.\n", "!The page opens")

	// Nobody can correct it.
	f, r = runDraft(t, steps(), signInPage+"\n"+lastAddress+"\n", addArgs()...)
	f.wantDraft(t, r, exitError)
	contains(t, "errors", r.errOut, "this is not the address of this sign-in (bad_request)")
}

func TestSignInOpensTheBrowser(t *testing.T) {
	f := startFake(t)
	f.steps = []wire.Draft{signInStep(), working, done}
	browser := fakeBrowser(t, "")
	j := f.background(t, noInput(t), addArgs()...)
	page := waitForFile(t, filepath.Join(browser, "page"))
	contains(t, "page", page, `content="0;url=https://login.example/authorize?state=`+signInState+`&amp;x=1"`, ">Open the sign-in page</a>")

	// Other users can read the arguments of a program, but not this file.
	args := waitForFile(t, filepath.Join(browser, "args"))
	file := strings.TrimSuffix(args, "\n")
	info, err := os.Stat(file)
	if err != nil || info.Mode() != 0o600 || filepath.Dir(file) != f.dirs(t).Runtime {
		t.Errorf("the browser got %q, %v, %v", args, info, err)
	}
	contains(t, "arguments", args, "!"+signInState, "!login.example")

	time.Sleep(2 * lookAgain) // so that it has looked and seen nothing
	if out := j.out.String(); out != "" {
		t.Errorf("it is not signed in, but the command says %q", out)
	}
	f.goOn()
	if code := j.wait(t); code != exitOK {
		t.Errorf("code %d, %s", code, j.errOut.String())
	}
	contains(t, "errors", j.errOut.String(), "The page opens now. If it does not, open this address:\n  "+signInPage+"\n", signInEnd, "Signed in.\n", "!did not open")
	contains(t, "output", j.out.String(), "Added c_new")
	f.noPages(t)
}

func TestNoBrowser(t *testing.T) {
	f := startFake(t)
	f.steps = []wire.Draft{signInStep(), done}
	browser := fakeBrowser(t, "")
	r := f.run(t, lastAddress+"\n", addArgs("--no-browser")...)
	f.wantDraft(t, r, exitOK, lastAddress)
	contains(t, "errors", r.errOut, "Open this address in a browser, here or on another computer", "!The page opens")
	if _, err := os.Stat(filepath.Join(browser, "args")); err == nil {
		t.Error("a browser was opened")
	}

	// If none can be opened, the address still helps.
	f = startFake(t)
	f.steps = []wire.Draft{signInStep(), done}
	fakeBrowser(t, "exit 3")
	j := f.background(t, noInput(t), addArgs()...)
	j.find(t, "(The browser did not open: exit status 3)")
	f.goOn()
	if code := j.wait(t); code != exitOK {
		t.Errorf("code %d, %s", code, j.errOut.String())
	}
	f.noPages(t)
}

func TestNoticeBeforeASignIn(t *testing.T) {
	f := startFake(t)
	f.types = []string{"sharefile"}
	f.steps = []wire.Draft{signInStep(), signInStep(), done}
	r := f.run(t, lastAddress+"\n"+lastAddress+"\n", "connections", "add", "sharefile", "--label", "Work")
	f.wantDraft(t, r, exitOK, lastAddress, lastAddress)
	before, _, _ := strings.Cut(r.errOut, signInPage)
	contains(t, "errors", before, "NOTICE: ShareFile", "oauth.rclone.org")
	if n := strings.Count(r.errOut, "NOTICE"); n != 1 {
		t.Errorf("said %d times", n)
	}
}

func TestSignInAgain(t *testing.T) {
	f, r := runDraft(t, []wire.Draft{signInStep(), done}, lastAddress+"\n", "connections", "sign-in", "c_1")
	f.wantDraft(t, r, exitOK, lastAddress)
	if n := f.begun; n.Connection != "c_1" || n.Label != "" || n.Type != "" || n.Options != nil {
		t.Errorf("sent %+v", *n)
	}
	contains(t, "errors", r.errOut, "If somebody has signed in here before, use the same account.")
	contains(t, "output", r.out, "Signed in: c_1 (NAS).", "!Added")
	for name, given := range map[string]string{"dropbox": "token", "iclouddrive": "trust_token"} {
		f = startFake(t)
		f.typ, f.options, f.steps = name, map[string]wire.OptionValue{given: {Set: true}}, []wire.Draft{done}
		contains(t, name, f.run(t, "", "connections", "sign-in", "c_1").out, "Signed in again: c_1 (NAS).")
	}

	f, r = runDraft(t, []wire.Draft{failedStep(wire.CodeRemoteAuthFailed, "The user said no.")}, "", "connections", "sign-in", "c_1")
	f.wantDraft(t, r, exitError)
	contains(t, "errors", r.errOut, "Nothing was changed.")
}

// Such as another secret of the client ID, or a password that the service wants before it asks for a code.
func TestSignInAgainWithNewValues(t *testing.T) {
	f := startFake(t)
	f.typ, f.fields = "onedrive", []wire.Field{{Name: "client_id", Class: "plain"}, {Name: "client_secret", Class: "secret"}, {Name: "token", Class: "secret"}}
	f.steps = []wire.Draft{secretQuestion("config_2fa"), signInStep(), done}
	r := f.run(t, "hunter2\n123456\n"+lastAddress+"\n", "connections", "sign-in", "c_1", "-o", "client_id=ID", "--secret", "config_2fa", "--secret", "client_secret")
	f.wantDraft(t, r, exitOK, "123456", lastAddress)
	if n := f.begun; n.Connection != "c_1" || !maps.Equal(n.Options, map[string]string{"client_id": "ID", "client_secret": "hunter2"}) {
		t.Errorf("sent %+v", *n)
	}
	for _, args := range [][]string{{"--secret", "token"}, {"-o", "client_secret=hunter2"}, {"-o", "hunter2"}, {"-o", "client_id=ID", "--answer", "hunter2"}} {
		f.begun = nil
		r := f.run(t, "hunter2\n", append([]string{"connections", "sign-in", "c_1"}, args...)...)
		if r.code != exitUsage || f.begun != nil {
			t.Errorf("%q: %+v", args, r)
		}
		contains(t, "errors", r.errOut, "!hunter2")
	}
	// Nobody enters a secret for a command that cannot work.
	for _, command := range []string{"sign-in", "change"} {
		if r := f.run(t, "", "connections", command, "c_1", "--secret", "client_secret", "--answer", "x"); r.code != exitUsage {
			t.Errorf("%s: %+v", command, r)
		}
	}
}

// The command says what it needs, so nobody has to begin again with another one.
func TestChangeWithASignIn(t *testing.T) {
	f := startFake(t)
	f.typ, f.fields = "onedrive", []wire.Field{{Name: "client_id", Class: "plain"}, {Name: "client_secret", Class: "secret"}}
	f.noChange = wire.Errorf(wire.CodeSetupRequired, "this needs a sign-in")
	f.steps = []wire.Draft{secretQuestion("config_2fa"), signInStep(), done}
	r := f.run(t, "hunter2\n123456\n"+lastAddress+"\n", "connections", "change", "c_1", "-o", "client_id=ID", "--secret", "client_secret", "--secret", "config_2fa", "--same-files")
	f.wantDraft(t, r, exitOK, "123456", lastAddress)
	if n := f.begun; n.Connection != "c_1" || !maps.Equal(n.Options, map[string]string{"client_id": "ID", "client_secret": "hunter2"}) || !n.SameFiles {
		t.Errorf("sent %+v", *n)
	}
	contains(t, "change", r.errOut+r.out, "This needs a new sign-in.", "Changed c_1 (NAS).", "!hunter2")

	// The service would refuse a secret without its ID, but only at the end.
	for _, options := range [][]string{nil, {"-o", "client_id="}} {
		f.begun = nil
		r = f.run(t, "hunter2\n", append([]string{"connections", "change", "c_1", "--secret", "client_secret"}, options...)...)
		if r.code != exitUsage || f.begun != nil {
			t.Errorf("a secret without its ID and %q: %+v", options, r)
		}
		contains(t, "without the ID", r.errOut, "add the one that belongs to the secret: -o client_id=ID")
	}

	// The label is saved after the sign-in. If that fails, nobody has to sign in once more.
	f = startFake(t)
	f.typ, f.fields = "onedrive", []wire.Field{{Name: "client_id", Class: "plain"}, {Name: "client_secret", Class: "secret"}}
	f.noChange, f.noDetails = wire.Errorf(wire.CodeSetupRequired, "this needs a sign-in"), wire.Errorf(wire.CodeStoreSaveFailed, "the disk is full")
	f.steps = []wire.Draft{signInStep(), done}
	r = f.run(t, "hunter2\n"+lastAddress+"\n", "connections", "change", "c_1", "-o", "client_id=ID", "--secret", "client_secret", "--label", "Work")
	if r.code == exitOK || f.begun == nil {
		t.Errorf("without the label: %+v", r)
	}
	contains(t, "only the sign-in", r.errOut, "The new sign-in is saved, and the rest is not.", "the disk is full")

	f = startFake(t)
	r = f.run(t, "x\n", "connections", "change", "c_1", "--secret", "pass", "--answer", "config_a=1", "--secret", "config_2fa")
	if r.code != exitOK {
		t.Errorf("got %+v", r)
	}
	contains(t, "errors", r.errOut, "nobody has asked for config_a", "nobody has asked for config_2fa")
}

// A client ID of Google does not work without its secret, and Google says so only after the sign-in.
func TestClientIDWithoutItsSecret(t *testing.T) {
	const notice = "You have given a client ID without its secret."
	for _, test := range []struct {
		typ  string
		args []string
		want string
	}{
		{"drive", []string{"-o", "client_id=ID"}, notice},
		{"drive", []string{"-o", "client_id=ID", "--secret", "client_secret"}, "!" + notice},
		{"drive", nil, "!" + notice},
		{"onedrive", []string{"-o", "client_id=ID"}, "!" + notice},
	} {
		f := startFake(t)
		f.types, f.steps = []string{test.typ}, []wire.Draft{signInStep(), done}
		r := f.run(t, "x\n"+lastAddress+"\n", append([]string{"connections", "add", test.typ, "--label", "Work"}, test.args...)...)
		before, _, _ := strings.Cut(r.errOut, signInPage)
		contains(t, test.typ+strings.Join(test.args, " "), before, test.want)
	}
}

// A printed command has to work, also when it is copied. TestRenewals follows some of them with the real engine.
func TestCommandAfterARefusedSignIn(t *testing.T) {
	service := []wire.Field{{Name: "token", Class: "secret", Advanced: true}, {Name: "client_secret", Class: "secret"}, {Name: "service_account_credentials", Class: "secret", Advanced: true}}
	pass, password, headers := wire.Field{Name: "pass", Class: "secret"}, []wire.Field{{Name: "password", Class: "secret"}}, []wire.Field{{Name: "headers", Class: "secret", Advanced: true}}
	const file = "This connection signs in with the file /key. If its key is not valid any more, put a new file in its place.\n"
	on := func(name string) []string { return []string{name + "=true"} }
	const signIn, change, passphrase = "To sign in, use: %connections sign-in c_1\n", "To enter a new password or key, use: %connections change c_1 --secret ", "To enter the passphrase of its key file, use: %connections change c_1 --secret key_file_pass\n"
	for _, test := range []struct {
		name   string
		typ    string
		fields []wire.Field
		saved  []string // the secrets of the connection, and others with a value
		want   []string
	}{
		{"a service", "drive", service, []string{"token", "client_secret"}, []string{signIn}},
		{"a service without a sign-in", "drive", service, nil, []string{signIn}},
		{"a service account", "drive", service, []string{"service_account_credentials"}, []string{change + "service_account_credentials\n"}},
		{"the file of a service account", "drive", service, []string{"service_account_file=/key"}, []string{file}},
		{"the file of a program", "box", []wire.Field{{Name: "access_token", Class: "secret"}}, []string{"box_config_file=/key"}, []string{file}},
		{"a service that has nothing else", "onedrive", service[:2], []string{"token"}, []string{signIn}},
		{"a program", "onedrive", service, append(on("client_credentials"), "client_secret"), []string{change + "client_secret\n"}},
		{"headers and nothing else", "http", headers, []string{"headers"}, []string{change + "headers\n"}},
		{"nothing that anybody could enter", "http", headers, nil, nil},
		{"a service that only asks", "sugarsync", []wire.Field{{Name: "app_id", Class: "secret"}}, []string{"app_id", "refresh_token"}, []string{signIn}},
		{"a password and a sign-in", "iclouddrive", password, []string{"password", "trust_token"}, []string{signIn, change + "password\n"}},
		{"a second factor", "seafile", []wire.Field{pass}, append(on("2fa"), "auth_token"), []string{signIn}},
		{"a second factor in another word", "seafile", []wire.Field{pass}, []string{"2fa=1", "pass"}, []string{signIn, change + "pass\n"}},
		{"no second factor", "seafile", []wire.Field{pass}, []string{"pass"}, []string{change + "pass\n"}},
		{"a token, but no page", "mailru", append(service, pass), []string{"token", "pass"}, []string{change + "pass\n"}},
		{"a password", "", nil, []string{"pass"}, []string{change + "pass\n"}},
		{"a key", "", nil, []string{"key_file=/id", "key_file_pass"}, []string{change + "key_file_pass\n", "If the key has no passphrase any more, leave key_file_pass empty there.\n"}},
		{"a key without a passphrase", "", nil, []string{"key_file=/id"}, []string{change + "pass\n", passphrase}},
		{"nothing", "", nil, nil, []string{change + "pass\n"}},
		{"two fields with one name", "", []wire.Field{pass}, []string{"pass"}, []string{change + "pass\n"}},
	} {
		f := startFake(t)
		f.typ, f.fields, f.options = test.typ, test.fields, map[string]wire.OptionValue{}
		if test.typ != "" {
			f.forms = map[string]wire.Provider{test.typ: {Type: test.typ, Fields: test.fields}}
		}
		for _, option := range test.saved {
			name, value, isShown := strings.Cut(option, "=")
			f.options[name] = wire.OptionValue{Value: value, Set: !isShown}
		}
		f.noList = wire.Errorf(wire.CodeRemoteAuthFailed, "the server refused the sign-in")
		want := strings.ReplaceAll(strings.Join(test.want, ""), "%", "filebridge --home "+f.home+" ")
		for _, args := range [][]string{{"connections", "check", "c_1"}, {"ls", "c_1:a"}} {
			r := f.run(t, "", args...)
			if before, _, _ := strings.Cut(r.errOut, "filebridge: the server"); r.code != exitError || before != want {
				t.Errorf("%s: exit code %d, got\n%swant\n%s", test.name, r.code, before, want)
			}
		}
	}

	// The sign-in itself has failed, for example because the password is another one now.
	f := startFake(t)
	f.typ, f.forms = "iclouddrive", map[string]wire.Provider{"iclouddrive": {Type: "iclouddrive", Fields: password}}
	f.options, f.steps = map[string]wire.OptionValue{"password": {Set: true}}, []wire.Draft{failedStep(wire.CodeRemoteAuthFailed, "wrong password")}
	contains(t, "a sign-in", f.run(t, "", "connections", "sign-in", "c_1").errOut, "connections change c_1 --secret password\n", "!To sign in")
	f.steps, f.noChange = nil, wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password")
	contains(t, "a change", f.run(t, "x\n", "connections", "change", "c_1", "--secret", "password").errOut, "connections change c_1 --secret password\n", "!connections change ID")
	f = startFake(t)
	f.steps = []wire.Draft{failedStep(wire.CodeRemoteAuthFailed, "wrong password")}
	contains(t, "a new connection", f.run(t, "", addArgs()...).errOut, "wrong password", "!use:")
}

// The sign-in with the old client ID would fail once more.
func TestCommandAfterARefusedClientID(t *testing.T) {
	const add, again = "-o client_id=ID --secret client_secret\n", " connections sign-in c_1 "
	refused := wire.Errorf(wire.CodeRemoteAuthFailed, "the service does not accept the client id").WithField("client_id")
	failed := failedStep(refused.Code, refused.Message)
	failed.Error.Details = refused.Details
	for _, test := range []struct {
		name, saved string
		args        []string
		want        []string
	}{
		{"check", "drive", []string{"connections", "check", "c_1"}, []string{again + add, "Leave out --secret client_secret only if", "!To sign in, use"}},
		{"a sign-in", "drive", []string{"connections", "sign-in", "c_1"}, []string{again + add, "Nothing was changed."}},
		{"a change", "drive", []string{"connections", "change", "c_1", "-o", "client_id=x"}, []string{again + add}},
		{"a new connection", "", addArgs(), []string{"the same command with " + add, "!connections sign-in"}},
		{"no page", "azureblob", []string{"connections", "check", "c_1"}, []string{"change c_1 --secret pass\n", "!client_id=ID"}},
	} {
		f := startFake(t)
		f.typ, f.noList, f.noChange, f.steps = test.saved, refused, wire.Errorf(wire.CodeSetupRequired, "this needs a sign-in"), []wire.Draft{failed}
		r := f.run(t, "", test.args...)
		if r.code != exitError {
			t.Errorf("%s: %+v", test.name, r)
		}
		contains(t, test.name, r.errOut, test.want...)
	}

	// A transfer that waits has the same error. With two servers, nobody knows which one it is.
	f := startFake(t)
	f.typ = "drive"
	for want, target := range map[string]string{again + add: "local", " connections sign-in CONNECTION " + add: "c_2"} {
		transfer := wire.Transfer{ID: "t_1", State: wire.TransferWaiting, Sources: []wire.Location{{Connection: "c_1"}}, Target: &wire.Location{Connection: target},
			Reason: &wire.ErrorPayload{Code: refused.Code, Message: refused.Message, Details: refused.Details}}
		f.queue.set(transfer)
		contains(t, target, f.run(t, "", "transfers", "t_1").errOut, want)
	}
}

// Drafts live only as long as the engine.
func TestEngineIsGoneDuringADraft(t *testing.T) {
	for _, test := range []struct{ args, want string }{
		{"connections add sftp --label Work", "The engine has stopped, so nothing was saved"},
		{"connections sign-in c_1", "The engine has stopped, so nothing was changed"},
	} {
		f := startFake(t)
		f.typ, f.steps = "onedrive", []wire.Draft{signInStep(), done}
		j := f.background(t, noInput(t), strings.Fields(test.args)...)
		j.find(t, "(on standard input)")
		f.server.Close()
		if code := j.wait(t); code != exitError {
			t.Errorf("exit code %d", code)
		}
		contains(t, "errors", j.errOut.String(), test.want, "engine start\n", "!could not be told")
	}
	f := startFake(t)
	f.steps, f.noEnd = []wire.Draft{failedStep(wire.CodeEngineStopping, "the engine is stopping")}, wire.Errorf(wire.CodeEngineStopping, "the engine is stopping")
	contains(t, "errors", f.run(t, "", addArgs()...).errOut, "The engine has stopped, so nothing was saved", "!could not be told")
}

func TestOnlyWebPagesAreOpened(t *testing.T) {
	for address, want := range map[string]bool{
		"https://login.example/authorize?x=1": true, "http://127.0.0.1:8080/": true, "http://localhost/": true, "http://[::1]:8080/": true,
		"http://login.example/": false, "http://localhost.example/": false, "file:///etc/passwd": false, "login.example/authorize": false,
		"javascript:alert(1)": false, "https:///x": false, "https:login.example": false, "": false,
	} {
		if got := isWebPage(address); got != want {
			t.Errorf("%q: %t", address, got)
		}
	}
	f := startFake(t)
	step := signInStep()
	step.SignIn.URL = "file:///etc/passwd"
	f.steps = []wire.Draft{step, done}
	browser := fakeBrowser(t, "")
	r := f.run(t, lastAddress+"\n", addArgs()...)
	f.wantDraft(t, r, exitOK, lastAddress)
	contains(t, "errors", r.errOut, "Cannot open the browser: the address does not lead to an encrypted page")
	if _, err := os.Stat(filepath.Join(browser, "args")); err == nil {
		t.Error("a browser was opened")
	}
	f.noPages(t)
}

// A program reads what it has to do line by line. The last one is the connection, as if nobody had asked anything.
func TestDraftAsJSON(t *testing.T) {
	steps := []wire.Draft{working, question("config_type", wire.QuestionChoice, "a", "a"), working, signInStep(), working, done}
	f, r := runDraft(t, steps, lastAddress+"\n", addArgs("--json", "--answer", "config_type=a")...)
	f.wantDraft(t, r, exitOK, "a", lastAddress)
	lines := strings.Split(strings.TrimSpace(r.out), "\n")
	if len(lines) != 3 {
		t.Fatalf("%d lines: %s", len(lines), r.out)
	}
	var asked, waits wire.Draft
	var added wire.Connection
	for i, into := range []any{&asked, &waits, &added} {
		if err := json.Unmarshal([]byte(lines[i]), into); err != nil {
			t.Fatal(err)
		}
	}
	if asked.Question == nil || asked.Question.Name != "config_type" || waits.SignIn == nil || waits.SignIn.URL != signInPage || added.ID != "c_new" || added.Type != "sftp" {
		t.Errorf("got %s", r.out)
	}
}

func TestInterruptedDraft(t *testing.T) {
	f := startFake(t)
	f.steps = []wire.Draft{signInStep(), done}
	browser := fakeBrowser(t, "")
	j := f.background(t, noInput(t), addArgs()...)
	waitForFile(t, filepath.Join(browser, "page"))
	j.cancel()
	code := j.wait(t)
	f.wantDraft(t, result{code, j.out.String(), j.errOut.String()}, exitError)
	contains(t, "errors", j.errOut.String(), "Nothing was saved.\nfilebridge: interrupted\n")
	f.noPages(t)

	// The connection was saved in the same moment.
	f = startFake(t)
	f.steps = []wire.Draft{signInStep(), done}
	j = f.background(t, noInput(t), addArgs()...)
	j.find(t, "(on standard input)")
	f.mu.Lock()
	f.saved = true
	j.cancel()
	f.mu.Unlock()
	code = j.wait(t)
	f.wantDraft(t, result{code, j.out.String(), j.errOut.String()}, exitOK)
	contains(t, "output", j.out.String(), "Added c_new")
}

// The browser comes back, and somebody presses Ctrl+C before this program has heard of it. The engine saves the sign-in once
// somebody looks at it.
func TestInterruptedBeforeTheLastLook(t *testing.T) {
	interrupt := func() result {
		f := startFake(t)
		f.steps = []wire.Draft{signInStep(), working, done}
		j := f.background(t, noInput(t), addArgs()...)
		j.find(t, "(on standard input)")
		looks := func() int {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.looks
		}
		deadline := time.Now().Add(10 * time.Second)
		for before := looks(); looks() == before; time.Sleep(time.Millisecond) { // the next one comes only after a pause
			if time.Now().After(deadline) {
				t.Fatalf("nobody looks at the draft again: %s", j.errOut.String())
			}
		}
		f.mu.Lock()
		f.fakeDrafts.at++
		j.cancel()
		f.mu.Unlock()
		code := j.wait(t)
		return result{code, j.out.String(), j.errOut.String()}
	}
	var r result
	for range 5 { // a look can have been on its way already
		if r = interrupt(); r.code == exitError && strings.Contains(r.errOut, "\nNothing was saved.\n") {
			return
		}
	}
	t.Errorf("it is saved all the same: %+v", r)
}

// The connection was saved between the last look and the end. Nobody may say then that nothing was, and not if nobody knows it.
func TestInterruptedTooLate(t *testing.T) {
	for _, test := range []struct {
		code wire.Code
		want string
	}{
		{wire.CodeChanged, "everything was saved a moment before. See: filebridge --home "},
		{wire.CodeNotFound, "nothing was saved, unless you had just finished. See: filebridge --home "},
	} {
		f := startFake(t)
		f.steps, f.noEnd = []wire.Draft{failedStep(wire.CodeRemoteError, "no")}, wire.Errorf(test.code, "x")
		r := f.run(t, "", addArgs()...)
		if r.code != exitError {
			t.Errorf("got %+v", r)
		}
		contains(t, "errors", r.errOut, test.want+f.home+" connections\n", "!Nothing was")
	}
}

// Nobody has read the question then, so the engine need not wait for an answer.
func TestDraftAsJSONWithoutARoom(t *testing.T) {
	f := startFake(t)
	f.steps = []wire.Draft{question("config_type", wire.QuestionChoice, "a", "a"), done}
	var errOut output
	code := run(t.Context(), append([]string{"--home", f.home}, addArgs("--json")...), noInput(t), fullDisk{}, &errOut)
	f.wantDraft(t, result{code, "", errOut.String()}, exitError)
	contains(t, "errors", errOut.String(), "no space left")
}

type fullDisk struct{}

func (fullDisk) Write([]byte) (int, error) { return 0, syscall.ENOSPC }

// Ctrl+C while the engine works on an answer: what it says afterwards counts.
func TestInterruptedRequest(t *testing.T) {
	f := startFake(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	create := f.create
	f.create = func(ctx context.Context, n wire.NewConnection) (wire.Created, error) {
		cancel()
		time.Sleep(50 * time.Millisecond) // a request that is cut off would be over by then
		if ctx.Err() != nil {
			t.Error("the request was cut off")
		}
		return create(ctx, n)
	}
	var out, errOut output
	code := run(ctx, append([]string{"--home", f.home}, addArgs("-o", "host=h")...), noInput(t), &out, &errOut)
	if code != exitOK {
		t.Errorf("code %d, %s", code, errOut.String())
	}
	contains(t, "output", out.String(), "Added c_new")
}

// A sign-in at a server of somebody else needs a yes before anything is opened.
func TestOwnSignInServer(t *testing.T) {
	step := signInStep()
	step.SignIn.OwnServers = []string{"evil.example", "api.example"}
	f, r := runDraft(t, []wire.Draft{step, done}, lastAddress+"\n", addArgs()...)
	f.wantDraft(t, r, exitError)
	contains(t, "errors", r.errOut, "\nWARNING: This connection brings its own server for the sign-in: evil.example, api.example\n", "at login.example.", "--answer sign_in_server=yes", "!"+signInState)

	f, r = runDraft(t, []wire.Draft{step, done}, lastAddress+"\n", addArgs("--answer", "sign_in_server=no")...)
	f.wantDraft(t, r, exitError)
	contains(t, "errors", r.errOut, "is not trusted", "!"+signInState)

	f, r = runDraft(t, []wire.Draft{step, step, done}, lastAddress+"\n"+lastAddress+"\n", addArgs("--answer", "sign_in_server=yes")...)
	f.wantDraft(t, r, exitOK, lastAddress, lastAddress)
}

func TestChangeLeadsToSignIn(t *testing.T) {
	f := startFake(t)
	for typ, given := range map[string]string{"dropbox": "token", "sugarsync": "refresh_token"} {
		f.typ, f.fields = typ, []wire.Field{{Name: given, Class: "secret"}, {Name: "client_secret", Class: "secret"}}
		r := f.run(t, "x\n", "connections", "change", "c_1", "--secret", given)
		if r.code != exitUsage || f.changed != nil {
			t.Errorf("%s: %+v", typ, r)
		}
		contains(t, typ, r.errOut, given, "connections sign-in c_1")

		r = f.run(t, "", "connections", "change", "c_1")
		contains(t, typ, r.errOut, "nothing to change", "connections sign-in c_1")
	}
	f.typ = "" // a server with a password has no such page
	r := f.run(t, "", "connections", "change", "c_1")
	contains(t, "errors", r.errOut, "nothing to change", "!sign-in")
}

// Nobody finds what the help does not name.
func TestHelpOfSignIn(t *testing.T) {
	f := startFake(t)
	r := f.run(t, "", "connections", "add", "--help")
	contains(t, "help", r.out, "--no-browser", "--answer name=value", "client ID of your own")
	if r = f.run(t, "", "connections", "sign-in"); r.code != exitUsage {
		t.Errorf("sign-in without an ID: %+v", r)
	}
	if !regexp.MustCompile(`(?m)^  sign-in +Sign in again`).MatchString(f.run(t, "", "connections", "--help").out) {
		t.Error("the list of commands does not have sign-in")
	}
}
