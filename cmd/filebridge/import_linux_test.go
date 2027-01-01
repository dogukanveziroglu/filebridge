package main

import (
	"cmp"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// turn is what a user answers to a question of the program.
type turn struct {
	question string // its end
	typed    string // "" for a text that is no question
	hidden   bool   // the terminal must not show what is typed
}

// converse answers the questions of a command one after the other.
func converse(t *testing.T, j *job, user, program *os.File, lines []turn) {
	t.Helper()
	seen := 0
	for _, l := range lines {
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
			if _, after, ok := strings.Cut(j.errOut.String()[seen:], l.question); ok {
				seen = len(j.errOut.String()) - len(after)
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("no question %q: %s", l.question, j.errOut.String()[seen:])
			}
		}
		if l.hidden {
			waitForNoEcho(t, program)
		} else if l.typed != "" && !echo(t, program) {
			t.Errorf("%q: the terminal does not show what is typed", l.question)
		}
		if _, err := user.WriteString(l.typed); err != nil {
			t.Fatal(err)
		}
	}
}

func TestImportAtTheTerminal(t *testing.T) {
	const (
		which   = "or \"ready\" for the 2 that are ready. Only Enter imports nothing: "
		keys    = "To trust them from now on, type \"yes\". Otherwise filebridge asks at the first contact: "
		agent   = "\nPassphrase (only Enter takes the key from the SSH agent): "
		noAgent = "\nPassphrase (only Enter leaves this out): "
	)
	with := func(key, field, secret string) wire.ChosenEntry {
		return wire.ChosenEntry{Key: key, Secrets: map[string]string{field: secret}}
	}
	nas, trusted, drive := wire.ChosenEntry{Key: "nas"}, wire.ChosenEntry{Key: "nas", Trust: true}, wire.ChosenEntry{Key: "my drive"}
	for _, test := range []struct {
		name    string
		source  string // "" for rclone
		noAgent bool
		args    []string
		lines   []turn
		want    []wire.ChosenEntry
		shown   []string
	}{
		{name: "nothing", lines: []turn{{question: which, typed: "\n"}}, shown: []string{"Nothing was imported.\n"}},
		{name: "end of the input", lines: []turn{{question: which, typed: "\x04"}}, shown: []string{"Nothing was imported.\n"}},
		{name: "ready, and the keys", lines: []turn{{question: which, typed: "ready\n"}, {question: "SHA256:nas\n" + keys, typed: "yes\n"}},
			want: []wire.ChosenEntry{trusted, drive}, shown: []string{"Imported 2 connections:\n"}},
		{name: "ready with others", lines: []turn{{question: "cannot be imported\n\nImport which? "}, {question: which, typed: "\"READY\", 'home'\n"},
			{question: "leaves this out): ", typed: "p\n", hidden: true}, {question: keys, typed: "\n"}},
			want: []wire.ChosenEntry{nas, drive, with("home", "pass", "p")}, shown: []string{"!\\x0a"}},
		{name: "without the keys", lines: []turn{{question: which, typed: "nas\n"}, {question: keys, typed: "\n"}}, want: []wire.ChosenEntry{nas}},
		{name: "no question about the keys", args: []string{"--no-server-keys"}, lines: []turn{{question: which, typed: "nas\n"}}, want: []wire.ChosenEntry{nas}},
		{name: "a mistake, then something that is there already",
			lines: []turn{{question: which, typed: "my drive, hoem\n"}, {question: "there is no \"hoem\" in the file\n"},
				{question: which, typed: "secret\n"}, {question: "\"secret\" cannot be imported: It is built on another connection\n"},
				{question: which, typed: "home, my drive\n"}, {question: "home needs the password.\nEnter a password.\n"}, {question: "leaves this out): ", typed: "p\n", hidden: true}},
			want: []wire.ChosenEntry{with("home", "pass", "p"), drive}},
		{name: "one passphrase for two", lines: []turn{{question: which, typed: "box1 box2 ftp-old\n"},
			{question: "The key /home/me/.ssh/id_all has a passphrase. It is for: box1, box2" + agent, typed: "hunter2 \n", hidden: true},
			{question: "ftp-old needs the password.\nNobody can read its password.\nValue (only Enter leaves this out): ", typed: "hunter3\n", hidden: true}},
			want: []wire.ChosenEntry{with("box1", "key_file_pass", "hunter2 "), with("box2", "key_file_pass", "hunter2 "), with("ftp-old", "pass", "hunter3")}},
		{name: "the agent", lines: []turn{{question: which, typed: "box1\n"}, {question: agent, typed: "\n", hidden: true}},
			want: []wire.ChosenEntry{{Key: "box1", UseAgent: true}}},
		{name: "the agent for a server without a key file", source: "ssh", lines: []turn{{question: which, typed: "ftp-old\n"},
			{question: "\nValue (only Enter takes the key from the SSH agent): ", typed: "\n", hidden: true}},
			want: []wire.ChosenEntry{{Key: "ftp-old", UseAgent: true}}},
		{name: "an encrypted folder, whose password can be a new one", lines: []turn{{question: which, typed: "vault\n"},
			{question: "vault needs the password.\nValue (only Enter leaves this out): ", typed: "hunter\n", hidden: true}, {question: "\nOnce more: ", typed: "hunter2\n", hidden: true},
			{question: "These are two different passwords.\n"}, {question: "leaves this out): ", typed: "hunter2\n", hidden: true}, {question: "\nOnce more: ", typed: "hunter2\n", hidden: true}},
			want: []wire.ChosenEntry{with("vault", "password", "hunter2")}},
		{name: "left out", noAgent: true, lines: []turn{{question: which, typed: "box1, box2, my drive\n"}, {question: noAgent, typed: "\n", hidden: true}},
			want: []wire.ChosenEntry{drive}, shown: []string{"Left out: box1, box2\n"}},
		{name: "all left out", noAgent: true, lines: []turn{{question: which, typed: "box1\n"}, {question: noAgent, typed: "\n", hidden: true}},
			shown: []string{"Nothing was imported.\n"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f, i := startImport(t)
			i.preview.Agent = !test.noAgent
			i.preview.Entries = append(i.preview.Entries, wire.ImportEntry{Key: "vault", Label: "vault", Type: "crypt", State: wire.ImportNeeds, Needs: []string{"password"}})
			user, program := openTerminal(t)
			j := f.background(t, program, append([]string{"import", cmp.Or(test.source, "rclone")}, test.args...)...)
			converse(t, j, user, program, test.lines)
			if code := j.wait(t); code != exitOK {
				t.Errorf("exit code %d", code)
			}
			contains(t, "output", j.out.String()+j.errOut.String(), append(test.shown, "!hunter")...)
			var got []wire.ChosenEntry
			for _, c := range i.choices {
				got = append(got, c.Entries...)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Errorf("chosen %+v, want %+v", got, test.want)
			}
			if i.open {
				t.Error("the preview still lives")
			}
		})
	}
}

// A script can ask its user for the passwords. It must not go on as if everything that it names were saved.
func TestImportOfNamedEntriesWithoutAPassword(t *testing.T) {
	const question = "Value (only Enter ends this, and nothing is imported): "
	for _, test := range []struct {
		typed string
		code  int
		saved int
		shown string
	}{
		{"\n", exitError, 0, "no value for the password of ftp-old. Nothing was imported\n"},
		{"hunter2\n", exitOK, 1, "Imported 2 connections:\n"},
	} {
		f, i := startImport(t)
		user, program := openTerminal(t)
		j := f.background(t, program, "import", "rclone", "--only", "nas", "--only", "home", "--only", "ftp-old")
		converse(t, j, user, program, []turn{{question: question, typed: test.typed, hidden: true}})
		if code := j.wait(t); code != test.code || len(i.choices) != test.saved || i.open {
			t.Errorf("%q: exit code %d, chosen %+v, the preview lives: %t", test.typed, code, i.choices, i.open)
		}
		contains(t, "output", j.out.String()+j.errOut.String(), test.shown, "!Left out", "!home needs")
	}
}

// Whoever names a server is asked about those on the way too. Without one of them, nothing behind it is taken.
func TestImportOfServersBehindOthersAtTheTerminal(t *testing.T) {
	const which = "for the 4 that are ready. Only Enter imports nothing: "
	for typed, want := range map[string][]string{"secret\n": {"inner", "home", "gate2", "gate"}, "\n": {"home"}} {
		f, i := importBehind(t)
		user, program := openTerminal(t)
		j := f.background(t, program, "import", "rclone")
		converse(t, j, user, program, []turn{{question: which, typed: "inner, home\n"},
			{question: "\ngate needs the password.\nIt is on the way to: inner, gate2\nValue (only Enter leaves this out): ", typed: typed, hidden: true}})
		if code := j.wait(t); code != exitOK || len(i.choices) != 1 || !slices.Equal(chosenKeys(i.choices[0]), want) {
			t.Errorf("%q: exit code %d, chosen %+v, want %q", typed, code, i.choices, want)
		}
		if typed == "\n" {
			contains(t, "output", j.errOut.String(), "Left out: gate, inner, gate2\n")
		}
	}
}

// The servers on the way to a server that is left out are only taken if somebody has named them, or if they lead to another one
// that is taken. Nobody is asked for what the others lack.
func TestImportLeavesTheWayOut(t *testing.T) {
	for _, test := range []struct {
		typed string
		need  string // the server on the way that lacks its password too
		want  []string
	}{
		{typed: "inner"},
		{typed: "inner", need: "gate"},
		{typed: "inner, gate2", want: []string{"gate2", "gate"}},
		{typed: "inner, home", need: "gate2", want: []string{"home"}},
	} {
		f, i := importBehind(t)
		for n := range i.preview.Entries {
			switch e := &i.preview.Entries[n]; e.Key {
			case "inner", test.need:
				e.State, e.Needs = wire.ImportNeeds, []string{"pass"}
			case "gate":
				e.State, e.Needs = wire.ImportReady, nil
			}
		}
		user, program := openTerminal(t)
		j := f.background(t, program, "import", "rclone")
		converse(t, j, user, program, []turn{{question: "Only Enter imports nothing: ", typed: test.typed + "\n"}, {question: "\ninner needs the password.\nValue (only Enter leaves this out): ", typed: "\n", hidden: true}})
		code := j.wait(t)
		var got []string
		for _, c := range i.choices {
			got = append(got, chosenKeys(c)...)
		}
		if code != exitOK || !slices.Equal(got, test.want) {
			t.Errorf("%q: exit code %d, chosen %q, want %q\n%s", test.typed, code, got, test.want, j.errOut.String())
		}
		contains(t, "output", j.errOut.String(), "Left out: inner\n", "!gate needs", "!gate2 needs")
	}
}

// Whoever takes something a second time has to sign in there too, and hears it when it is saved.
func TestImportTwiceWithoutASignIn(t *testing.T) {
	f, i := startImport(t)
	e := &i.preview.Entries[1]
	e.State, e.Suggested, e.SameAs, e.Notes = wire.ImportKnown, false, "c_1", []wire.ImportNote{{Code: "sign_in_later", Field: "token", Message: "Sign in after the import."}}
	user, program := openTerminal(t)
	j := f.background(t, program, "import", "rclone")
	converse(t, j, user, program, []turn{{question: "imports nothing: ", typed: "my drive\n"}})
	if code := j.wait(t); code != exitOK || len(i.choices) != 1 {
		t.Errorf("exit code %d, chosen %+v", code, i.choices)
	}
	contains(t, "output", j.errOut.String()+j.out.String(), "!Sign in after", "my drive has no sign-in yet. Sign in with: ")
}

// The word for everything that is ready can also be a name. Then it means only this one.
func TestImportOfAnEntryNamedReady(t *testing.T) {
	f, i := startImport(t)
	i.preview.Entries[1].Key = "ready"
	user, program := openTerminal(t)
	j := f.background(t, program, "import", "rclone")
	converse(t, j, user, program, []turn{{question: "imports nothing: ", typed: "ready\n"}})
	if code := j.wait(t); code != exitOK || len(i.choices) != 1 || len(i.choices[0].Entries) != 1 || i.choices[0].Entries[0].Key != "ready" {
		t.Errorf("exit code %d, chosen %+v", code, i.choices)
	}
}

// Only the wrong answer is asked for again, and nothing is saved before it is right.
func TestImportWithAWrongPassphrase(t *testing.T) {
	f, i := startImport(t)
	i.refuse = func(c wire.ImportChoice) error {
		if c.Entries[0].Secrets["key_file_pass"] == "right" {
			return nil
		}
		return &wire.Error{Code: wire.CodeOptionInvalid, Message: "this passphrase does not open the key", Details: &wire.Details{Entry: "box1", Field: "key_file_pass"}}
	}
	user, program := openTerminal(t)
	const passphrase = "Passphrase (only Enter leaves this out): "
	j := f.background(t, program, "import", "rclone")
	converse(t, j, user, program, []turn{
		{question: "imports nothing: ", typed: "box1 ftp-old\n"}, {question: passphrase, typed: "wrong\n", hidden: true}, {question: "Value (only Enter leaves this out): ", typed: "p\n", hidden: true},
		{question: "box1: this passphrase does not open the key\n"}, {question: passphrase, typed: "right\n", hidden: true},
	})
	if code := j.wait(t); code != exitOK || len(i.choices) != 2 || i.choices[1].Entries[1].Secrets["pass"] != "p" {
		t.Errorf("exit code %d, chosen %+v", code, i.choices)
	}
}

// The SSH agent cannot help with every key: a certificate only counts with the passphrase, and the agent can lack the key. That must
// not cost what was typed for the others.
func TestImportWithAKeyThatTheAgentCannotGive(t *testing.T) {
	const agent, noAgent = "Passphrase (only Enter takes the key from the SSH agent): ", "Passphrase (only Enter leaves this out): "
	const lacks = "The SSH agent does not have the key. ssh-add gives it the key."
	pass := turn{question: "Value (only Enter leaves this out): ", typed: "p\n", hidden: true}
	for _, test := range []struct {
		name        string
		certificate string // the entry that has one
		lines       []turn
		want        []wire.ChosenEntry
	}{
		{"a certificate", "box2", []turn{{noAgent, "\n", true}, pass}, nil},
		{"the agent lacks it", "", []turn{{question: "It is for: box1, box2\n" + lacks + "\n"}, {agent, "\n", true}, pass, {question: "box1: the agent does not have this key\n"}, {noAgent, "\n", true}}, nil},
		{"the agent lacks it, but somebody knows the passphrase", "", []turn{{agent, "\n", true}, pass, {noAgent, "right\n", true}},
			[]wire.ChosenEntry{{Key: "box1", Secrets: map[string]string{"key_file_pass": "right"}}, {Key: "box2", Secrets: map[string]string{"key_file_pass": "right"}}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f, i := startImport(t)
			i.preview.Agent = true
			for n, e := range i.preview.Entries {
				if e.Key == test.certificate {
					i.preview.Entries[n].Options["pubkey_file"] = wire.OptionValue{Value: "/home/me/.ssh/id_all-cert.pub"}
				}
				if test.certificate == "" && strings.HasPrefix(e.Key, "box") {
					i.preview.Entries[n].Notes = append(e.Notes, wire.ImportNote{Code: "agent", Field: "key_file_pass", Message: lacks})
				}
			}
			i.refuse = func(c wire.ImportChoice) error {
				if c.Entries[0].UseAgent {
					return &wire.Error{Code: wire.CodeOptionInvalid, Message: "the agent does not have this key", Details: &wire.Details{Entry: "box1", Field: "use_agent"}}
				}
				return nil
			}
			user, program := openTerminal(t)
			j := f.background(t, program, "import", "rclone")
			converse(t, j, user, program, append([]turn{{question: "imports nothing: ", typed: "box1 box2 ftp-old\n"}}, test.lines...))
			if code := j.wait(t); code != exitOK {
				t.Fatalf("exit code %d: %s", code, j.errOut.String())
			}
			ftp := wire.ChosenEntry{Key: "ftp-old", Secrets: map[string]string{"pass": "p"}}
			got := i.choices[len(i.choices)-1].Entries
			slices.SortFunc(got, func(a, b wire.ChosenEntry) int { return cmp.Compare(a.Key, b.Key) })
			if want := append(slices.Clone(test.want), ftp); !reflect.DeepEqual(got, want) {
				t.Errorf("chosen %+v, want %+v", got, want)
			}
		})
	}
}

func TestImportOfAProtectedFileAtTheTerminal(t *testing.T) {
	const first, again = "filebridge needs it once and does not keep it.\nPassword of the file: ", "This password does not open the file.\nPassword of the file: "
	for _, test := range []struct {
		name  string
		lines []turn
		code  int
	}{
		{"wrong, then right", []turn{{first, "hunter1\n", true}, {again, "hunter2\n", true}, {"imports nothing: ", "my drive\n", false}}, exitOK},
		{"always wrong", []turn{{first, "hunter1\n", true}, {again, "hunter3\n", true}, {again, "hunter4\n", true}}, exitError},
		{"only Enter", []turn{{first, "\n", true}}, exitError},
	} {
		f, i := startImport(t)
		i.password = "hunter2"
		user, program := openTerminal(t)
		j := f.background(t, program, "import", "rclone")
		converse(t, j, user, program, test.lines)
		if code := j.wait(t); code != test.code || (len(i.choices) == 1) != (code == exitOK) {
			t.Errorf("%s: exit code %d, chosen %+v, %s", test.name, code, i.choices, j.errOut.String())
		}
		contains(t, test.name, j.out.String()+j.errOut.String(), "!hunter")
	}
}

// Of a file of FileZilla, only the passwords are locked, so it goes on without the master password. A user name is no secret.
func TestImportWithAMasterPasswordAtTheTerminal(t *testing.T) {
	const first, again = "does not keep it.\nMaster password (only Enter goes on without it, and then you enter the passwords one by one): ",
		"This is not the master password of this file.\nMaster password (only Enter goes on without it, and then you enter the passwords one by one): "
	for _, test := range []struct {
		name    string
		lines   []turn
		without bool
	}{
		{"wrong, then right", []turn{{first, "hunter1\n", true}, {again, "open sesame\n", true}, {"imports nothing: ", "shop\n", false}, {"needs the user name.\nValue (only Enter leaves this out): ", " anna \n", false}}, false},
		{"without it", []turn{{first, "\n", true}, {"imports nothing: ", "shop\n", false}, {"needs the user name.\nValue (only Enter leaves this out): ", "anna\n", false}}, true},
	} {
		f, i := startImport(t)
		f.Imports = lockedPasswords{i}
		i.preview.Entries = []wire.ImportEntry{{Key: "shop", Label: "shop", Type: "ftp", State: wire.ImportNeeds, Needs: []string{"user"}, Options: options("host", "shop.example")}}
		user, program := openTerminal(t)
		j := f.background(t, program, "import", "filezilla")
		converse(t, j, user, program, test.lines)
		if code := j.wait(t); code != exitOK || len(i.choices) != 1 || i.choices[0].Entries[0].Secrets["user"] != "anna" || i.asked[len(i.asked)-1].WithoutPassword != test.without {
			t.Errorf("%s: exit code %d, chosen %+v, asked %+v, %s", test.name, code, i.choices, i.asked, j.errOut.String())
		}
		contains(t, test.name, j.out.String()+j.errOut.String(), "!hunter", "!sesame")
	}
}

// The passwords of the file must not stay in the engine when nobody waits for them any more.
func TestInterruptedImportEndsThePreview(t *testing.T) {
	f, i := startImport(t)
	user, program := openTerminal(t)
	j := f.background(t, program, "import", "rclone")
	converse(t, j, user, program, []turn{{question: "imports nothing: ", typed: "box1\n"}, {question: "leaves this out): "}})
	waitForNoEcho(t, program)
	j.cancel()
	if code := j.wait(t); code != exitError {
		t.Errorf("exit code %d", code)
	}
	if i.open || len(i.choices) != 0 || !echo(t, program) {
		t.Errorf("the preview lives: %t, chosen %+v, the echo is on: %t", i.open, i.choices, echo(t, program))
	}
	contains(t, "errors", j.errOut.String(), "interrupted")
}

// A pipe is a file too, for example that of a program that keeps the configuration of rclone encrypted. If nothing
// comes, Ctrl+C must still work.
func TestImportFromAPipe(t *testing.T) {
	f, i := startImport(t)
	silent, pipe := filepath.Join(t.TempDir(), "silent"), filepath.Join(t.TempDir(), "pipe")
	if err := errors.Join(syscall.Mkfifo(silent, 0o600), syscall.Mkfifo(pipe, 0o600)); err != nil {
		t.Fatal(err)
	}
	j := f.background(t, noInput(t), "import", "rclone", silent, "--preview")
	j.cancel()
	if code := j.wait(t); code != exitError || len(i.asked) != 0 {
		t.Errorf("exit code %d, the engine was asked %d times", code, len(i.asked))
	}
	// This ends the read that still waits. In this mode, it does not wait for a reader.
	if w, err := os.OpenFile(silent, os.O_RDWR, 0); err != nil {
		t.Error(err)
	} else {
		w.Close()
	}

	j = f.background(t, noInput(t), "import", "rclone", pipe, "--preview")
	if err := os.WriteFile(pipe, []byte("[nas]"), 0); err != nil {
		t.Fatal(err)
	}
	if code := j.wait(t); code != exitOK || len(i.asked) != 1 || i.asked[0].Data == nil || *i.asked[0].Data != "W25hc10=" {
		t.Errorf("exit code %d, asked for %+v", code, i.asked)
	}
}

// The program takes this variable out of its environment, so that the rclone inside of it does not read the file.
func TestImportFromTheFileOfTheEnvironment(t *testing.T) {
	f, i := startImport(t)
	path := filepath.Join(t.TempDir(), "rclone.conf")
	if err := os.WriteFile(path, []byte("[nas]"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RCLONE_CONFIG", path)
	p := startProcess(t, f.home, "import", "rclone", "--preview")
	<-p.done
	if len(i.asked) != 1 || i.asked[0].Data == nil || *i.asked[0].Data != base64.StdEncoding.EncodeToString([]byte("[nas]")) {
		t.Errorf("the engine was asked for %+v; %s", i.asked, p.out.String())
	}
}

// Ctrl+C can come while the engine still reads the file. The preview with its passwords must not stay then.
func TestInterruptedImportWhileTheFileIsRead(t *testing.T) {
	f, i := startImport(t)
	reads, goOn := make(chan struct{}), make(chan struct{})
	i.reading = func() { close(reads); <-goOn }
	j := f.background(t, noInput(t), "import", "rclone", "--all")
	<-reads
	j.cancel()
	select {
	case code := <-j.code:
		close(goOn) // the server ends only when nobody waits in it
		t.Fatalf("exit code %d before the engine has answered, so nobody ends the preview", code)
	case <-time.After(100 * time.Millisecond): // enough to notice a program that does not wait
	}
	close(goOn)
	if code := j.wait(t); code != exitError || i.open || len(i.choices) != 0 {
		t.Errorf("exit code %d, the preview lives: %t, chosen %+v", code, i.open, i.choices)
	}
}
