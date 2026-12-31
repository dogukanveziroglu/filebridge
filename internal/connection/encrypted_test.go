package connection

import (
	"cmp"
	"errors"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/text/unicode/norm"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const typedPassword = "correct horse battery"

func answers(state wire.LookState) func(wire.NewLook) (wire.Look, error) {
	return func(wire.NewLook) (wire.Look, error) { return wire.Look{State: state}, nil }
}

// opensWith is a folder with files that were written with a password, and with other settings than usual.
func opensWith(first, second string) func(wire.NewLook) (wire.Look, error) {
	return func(n wire.NewLook) (wire.Look, error) {
		look := wire.Look{State: wire.LookFits, Options: map[string]string{"filename_encryption": "off"}, Entries: 3}
		switch {
		case n.Password == first && n.Password2 == second:
		case norm.NFKC.String(n.Password) == first && norm.NFKC.String(n.Password2) == second:
			look.Password, look.Password2 = first, second
		default:
			look = wire.Look{State: wire.LookWrong}
		}
		return look, nil
	}
}

func addVault(t *testing.T, f *fake, options map[string]string, isSettled bool) {
	t.Helper()
	addServers(t, f)
	if err := f.Store.Add(store.Connection{ID: "c_vault", Label: "Vault", Type: encrypted, Options: options, BuildsOn: on("c_other:vault"), Settled: isSettled}); err != nil {
		t.Fatal(err)
	}
}

// The engine makes a password for a folder that is certainly empty. It is saved as one that stays, and comes back only once.
func TestNewEncryptedFolder(t *testing.T) {
	s, f := newService()
	addServers(t, f)
	f.look = answers(wire.LookEmpty)
	alone := false
	s.Alone = func(id string, save func([]string) error) error {
		alone = id == "c_other"
		return save(nil)
	}
	n := wire.NewConnection{Label: "Vault", Type: encrypted, MakePassword: true, Options: map[string]string{"suffix": ".x"}, BuildsOn: on("c_other:backup/vault")}
	made, err := s.Create(t.Context(), n)
	if err != nil {
		t.Fatal(err)
	}
	if !alone {
		t.Error("a transfer could have begun to write there")
	}
	if made.Recovery == nil || !regexp.MustCompile(`^([A-Z2-7]{5}-){4}[A-Z2-7]{5}$`).MatchString(made.Recovery.Password) || made.Recovery.Sheet != "the sheet of Vault" {
		t.Fatalf("got %+v", made.Recovery)
	}
	want := []wire.NewLook{{Connection: "c_other", Path: "backup/vault"}, // and once more with the password, when nobody can write past it any more
		{Connection: "c_other", Path: "backup/vault", Password: made.Recovery.Password, Options: map[string]string{"suffix": ".x"}}}
	if !reflect.DeepEqual(f.tried, want) {
		t.Errorf("looked for %+v, want %+v", f.tried, want)
	}
	saved, err := f.Connection(made.ID)
	if want := map[string]string{"password": hidden + made.Recovery.Password, "suffix": ".x"}; err != nil || !saved.Settled || !maps.Equal(saved.Options, want) {
		t.Errorf("saved %+v, %v", saved, err)
	}
	if v := made.Options["password"]; v.Value != "" || !v.Set {
		t.Errorf("a view has the password: %+v", v)
	}
	if n.Options["password"] != "" {
		t.Error("the request was changed")
	}
	if makePassword() == makePassword() {
		t.Error("two folders have one password")
	}
	for name, n := range map[string]wire.NewConnection{
		"with one that was typed": {Label: "a", Type: encrypted, MakePassword: true, Options: map[string]string{"password": typedPassword}, BuildsOn: on("c_other:x")},
		"for an alias":            {Label: "a", Type: "alias", MakePassword: true, BuildsOn: on("c_other:x")},
	} {
		_, err := s.Create(t.Context(), n)
		if e := wantCode(t, err, wire.CodeBadRequest); e.Details.Field != "make_password" {
			t.Errorf("%s: got %+v", name, e.Details)
		}
	}
}

// What a look has found decides what becomes of a new connection.
func TestLookBeforeAnEncryptedFolderIsSaved(t *testing.T) {
	const made, typed, short = "a password that the engine makes", "a typed one", "a short one"
	for state, want := range map[wire.LookState]map[string]struct {
		code      wire.Code // empty: it is saved
		text      string
		isSettled bool
	}{
		wire.LookMissing: {made: {code: wire.CodePathNotFound, text: "“b/vault” does not exist"}, typed: {code: wire.CodePathNotFound, text: "Make the folder first"}},
		wire.LookEmpty:   {made: {isSettled: true}, typed: {isSettled: true}}, // whoever makes a new folder has typed it twice
		wire.LookFits:    {typed: {isSettled: true}},                          // nothing fits without a password
		wire.LookPlain:   {made: {code: wire.CodeExists, text: "none is encrypted"}, typed: {code: wire.CodeExists, text: "none is encrypted"}},
		wire.LookWrong:   {typed: {code: wire.CodeWrongPassword, text: "This is not the password"}},
		wire.LookEncrypted: {made: {code: wire.CodeExists, text: "There are encrypted files in “b/vault” already"},
			typed: {code: wire.CodeWrongPassword, text: "This is not the password"}},
		wire.LookOther: {typed: {code: wire.CodeWrongPassword, text: "other settings"}},
		wire.LookUnknown: {made: {code: wire.CodeExists, text: "has to be empty"}, typed: {}, // and nothing is written before a look says more
			short: {code: wire.CodeOptionInvalid, text: "shows whether this is its password"}}, // the folder could turn out to be a new one
	} {
		for who, want := range want {
			s, f := newService()
			addServers(t, f)
			f.look = answers(state)
			n := wire.NewConnection{Label: "Vault", Type: encrypted, BuildsOn: on("c_other:b/vault")}
			if n.MakePassword = who == made; !n.MakePassword {
				n.Options = map[string]string{"password": map[string]string{typed: typedPassword, short: typedPassword[:shortest-1]}[who]}
			}
			created, err := s.Create(t.Context(), n)
			if want.code != "" {
				if e := wantCode(t, err, want.code); !strings.Contains(e.Message, want.text) || slices.Contains(f.calls, "add") {
					t.Errorf("%s, %s: got %v after %q", state, who, e, f.calls)
				}
				continue
			}
			if err != nil || created.Recovery == nil || created.Recovery.Password == "" {
				t.Errorf("%s, %s: got %+v, %v", state, who, created, err)
				continue
			}
			if saved, _ := f.Connection(created.ID); saved.Settled != want.isSettled {
				t.Errorf("%s, %s: settled is %v", state, who, saved.Settled)
			}
		}
	}
}

// Nothing is saved if nobody could look, and nothing in the way of the look is hidden.
func TestLookThatFails(t *testing.T) {
	s, f := newService()
	addServers(t, f)
	f.look = func(wire.NewLook) (wire.Look, error) {
		return wire.Look{}, wire.Errorf(wire.CodeRemoteUnreachable, "the server does not answer")
	}
	_, err := s.Create(t.Context(), wire.NewConnection{Label: "Vault", Type: encrypted, MakePassword: true, BuildsOn: on("c_other:a")})
	wantCode(t, err, wire.CodeRemoteUnreachable)
	f.look, f.noSheet = answers(wire.LookEmpty), true
	_, err = s.Create(t.Context(), wire.NewConnection{Label: "Vault", Type: encrypted, MakePassword: true, BuildsOn: on("c_other:a")})
	if wantCode(t, err, wire.CodeBadRequest); slices.Contains(f.calls, "add") {
		t.Error("a folder without a sheet that works was saved")
	}
}

func TestOpenAnEncryptedFolder(t *testing.T) {
	type options = map[string]string
	for name, test := range map[string]struct {
		given, want options
	}{
		"the settings are found out": {options{"password": "short"}, options{"password": hidden + "short", "filename_encryption": "off"}},
		"or the person has said them": {options{"password": "short", "suffix": ".jpg", "filename_encryption": "off"},
			options{"password": hidden + "short", "suffix": ".jpg", "filename_encryption": "off"}},
		"in capital letters, as rclone takes them": {options{"password": "short", "filename_encryption": "Obfuscate", "filename_encoding": "BASE64"},
			options{"password": hidden + "short", "filename_encryption": "obfuscate", "filename_encoding": "base64"}},
		"an ending without its dot": {options{"password": "short", "suffix": "jpg", "filename_encryption": "off"},
			options{"password": hidden + "short", "suffix": ".jpg", "filename_encryption": "off"}},
		"no ending, in capital letters": {options{"password": "short", "suffix": "NONE", "filename_encryption": "off"},
			options{"password": hidden + "short", "suffix": "none", "filename_encryption": "off"}},
		"from an old rclone": {options{"password": "ﬁve²", "password2": "Ⅳ"}, options{"password": hidden + "five2", "password2": hidden + "IV", "filename_encryption": "off"}},
	} {
		s, f := newService()
		addServers(t, f)
		f.look = opensWith(strings.TrimPrefix(test.want["password"], hidden), strings.TrimPrefix(test.want["password2"], hidden))
		made, err := s.Create(t.Context(), wire.NewConnection{Label: "Vault", Type: encrypted, Options: test.given, BuildsOn: on("c_other:a")})
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if saved, _ := f.Connection(made.ID); !maps.Equal(saved.Options, test.want) || !saved.Settled {
			t.Errorf("%s: saved %+v", name, saved)
		}
		if want := strings.TrimPrefix(test.want["password"], hidden); made.Recovery.Password != want {
			t.Errorf("%s: the sheet has %q, want %q", name, made.Recovery.Password, want)
		}
		settings := withoutPasswords(test.given)
		if len(f.tried) == 0 || !maps.Equal(f.tried[0].Options, settings) || (f.tried[0].Options == nil) != (len(settings) == 0) { // nil finds them out
			t.Errorf("%s: looked with %+v", name, f.tried)
		}
	}
	// A new rclone takes the letters as they are.
	s, f := newService()
	addServers(t, f)
	f.look = opensWith("ﬁve²", "")
	made, err := s.Create(t.Context(), wire.NewConnection{Label: "Vault", Type: encrypted, Options: options{"password": "ﬁve²"}, BuildsOn: on("c_other:a")})
	if err != nil || made.Recovery.Password != "ﬁve²" {
		t.Errorf("got %+v, %v", made, err)
	}
}

// Somebody has chosen the folder above the encrypted one. Files that are copied there would not be in the encrypted folder.
func TestOpenTheFolderAboveAnEncryptedOne(t *testing.T) {
	s, f := newService()
	addServers(t, f)
	f.look = func(wire.NewLook) (wire.Look, error) { return wire.Look{State: wire.LookFits, Inside: "a/Vault"}, nil }
	_, err := s.Create(t.Context(), wire.NewConnection{Label: "Vault", Type: encrypted, Options: map[string]string{"password": typedPassword}, BuildsOn: on("c_other:a")})
	if e := wantCode(t, err, wire.CodeExists); !strings.Contains(e.Message, "The encrypted folder is “a/Vault”. Open that one.") || slices.Contains(f.calls, "add") {
		t.Errorf("got %v after %q", e, f.calls)
	}
}

func TestNewEncryptedFolderThatNobodyMayMake(t *testing.T) {
	type options = map[string]string
	for name, test := range map[string]struct {
		options options
		look    wire.Look
		code    wire.Code
		field   string
		at      string // "" for c_other:a
	}{
		"a short password":       {options{"password": "ğğğğğğğğğğğ"}, wire.Look{State: wire.LookEmpty}, wire.CodeOptionInvalid, "password", ""},
		"names that say all":     {options{"password": typedPassword, "filename_encryption": "Obfuscate"}, wire.Look{State: wire.LookEmpty}, wire.CodeOptionDenied, "filename_encryption", ""},
		"names with capitals":    {options{"password": typedPassword, "filename_encoding": "BASE64"}, wire.Look{State: wire.LookEmpty}, wire.CodeOptionDenied, "filename_encoding", ""},
		"another folder":         {options{"password": typedPassword, "filename_encryption": "off", "suffix": "/x"}, wire.Look{State: wire.LookFits}, wire.CodeOptionInvalid, "suffix", ""},
		"content that is plain":  {options{"password": typedPassword, "no_data_encryption": "true"}, wire.Look{State: wire.LookFits}, wire.CodeOptionDenied, "no_data_encryption", ""},
		"something in the trash": {options{"password": typedPassword}, wire.Look{State: wire.LookEmpty, Ours: true}, wire.CodeExists, "builds_on", ""},
		"a web page":             {options{"password": typedPassword}, wire.Look{State: wire.LookEmpty}, wire.CodeCannotWrite, "builds_on", "c_web:a"},
		"a publication":          {options{"password": typedPassword}, wire.Look{State: wire.LookEmpty}, wire.CodeCannotWrite, "builds_on", "c_doi:a"},
		"in several places":      {options{"password": typedPassword}, wire.Look{State: wire.LookEmpty}, wire.CodeCannotWrite, "builds_on", "c_on:a"},
		"long names in a bucket": {options{"password": typedPassword, "filename_encoding": "Base32768"}, wire.Look{State: wire.LookEmpty}, wire.CodeOptionDenied, "filename_encoding", "c_part:a"},
	} {
		s, f := newService()
		addServers(t, f)
		if err := errors.Join(f.Store.Add(store.Connection{ID: "c_web", Label: "web", Type: "http"}), f.Store.Add(store.Connection{ID: "c_doi", Label: "doi", Type: "doi"}),
			f.Store.Add(store.Connection{ID: "c_both", Label: "both", Type: "union", BuildsOn: on("c_other:b", "c_docs:c")}),
			f.Store.Add(store.Connection{ID: "c_on", Label: "on", Type: "alias", BuildsOn: on("c_both:")})); err != nil {
			t.Fatal(err)
		}
		f.look = func(wire.NewLook) (wire.Look, error) { return test.look, nil }
		n := wire.NewConnection{Label: "Vault", Type: encrypted, Options: test.options, BuildsOn: on(cmp.Or(test.at, "c_other:a"))}
		_, err := s.Create(t.Context(), n)
		if e := wantCode(t, err, test.code); e.Details.Field != test.field || slices.Contains(f.calls, "add") {
			t.Errorf("%s: got %v with %+v after %q", name, e, e.Details, f.calls)
		}
		if test.at == "" {
			continue
		}
		f.look = answers(wire.LookFits) // what is there already can be read
		if _, err := s.Create(t.Context(), n); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// While a connection is saved, nearly everything waits. So a disk that does not answer was asked before that, and nobody asks it a second time.
func TestNobodyElseWaitsForADisk(t *testing.T) {
	s, f := newService()
	addServers(t, f)
	f.look = answers(wire.LookEmpty)
	if err := errors.Join(f.Store.Add(store.Connection{ID: "c_far", Label: "far", Type: "alias", BuildsOn: on("local:far/docs")}),
		f.Store.Add(store.Connection{ID: "c_safe", Label: "safe", Type: encrypted, BuildsOn: on("local:far/safe")})); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	asked, isAlone := map[wire.Location]bool{}, false
	f.withoutLinks = func(at wire.Location) wire.Location {
		mu.Lock()
		defer mu.Unlock()
		if isAlone && !asked[at] {
			t.Errorf("%+v is asked for the first time while everybody waits", at)
		}
		asked[at] = true
		return at
	}
	s.Alone = func(_ string, save func([]string) error) error {
		mu.Lock()
		isAlone = true
		mu.Unlock()
		return save(nil)
	}
	if _, err := s.Create(t.Context(), wire.NewConnection{Label: "Vault", Type: encrypted, MakePassword: true, BuildsOn: on("local:near/vault")}); err != nil {
		t.Fatal(err)
	}
	if !isAlone || len(asked) < 3 {
		t.Errorf("alone %v, asked for %v", isAlone, asked)
	}
}

// No folder is built on that is about to go, and no new encrypted one is somewhere else about to be filled. That is asked while no transfer
// can begin.
func TestTransferTakesTheFolder(t *testing.T) {
	alias := wire.NewConnection{Label: "new", Type: "alias", BuildsOn: on("c_other:a")}
	vault := wire.NewConnection{Label: "new", Type: encrypted, MakePassword: true, BuildsOn: on("c_other:a")}
	for name, test := range map[string]struct {
		n       wire.NewConnection
		fills   bool // the transfer only writes there
		look    wire.LookState
		isTaken bool
	}{
		"an alias on what goes":     {alias, false, "", true},
		"an alias on what is new":   {alias, true, "", false},
		"a new vault on what goes":  {vault, false, wire.LookEmpty, true},
		"a new vault with files":    {vault, true, wire.LookEmpty, true},
		"a vault with its password": {wire.NewConnection{Label: "new", Type: encrypted, Options: map[string]string{"password": "x"}, BuildsOn: on("c_other:a")}, true, wire.LookFits, false},
	} {
		s, f := newService()
		addServers(t, f)
		f.taking, f.fills, f.look = "t_1", test.fills, answers(test.look)
		s.Alone = func(_ string, save func([]string) error) error {
			f.record("alone")
			defer f.record("with others")
			return save(nil)
		}
		_, err := s.Create(t.Context(), test.n)
		want := []string{"takes", "alone", "takes", "add", "with others"}
		if test.n.Type == encrypted { // before the look too
			want = slices.Insert(want, 0, "takes")
		}
		if !test.isTaken && !slices.Equal(f.calls[1:], want) {
			t.Errorf("%s: got %q, want %q", name, f.calls[1:], want)
		}
		if !test.isTaken {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if e := wantCode(t, err, wire.CodeInUse); e.Details.Transfer != "t_1" || slices.Contains(f.calls, "add") {
			t.Errorf("%s: got %+v", name, e.Details)
		}
	}
	// The transfer writes where the look has been already, and ends before the look does.
	s, f := newService()
	addServers(t, f)
	f.taking, f.fills = "t_1", true
	f.look = func(wire.NewLook) (wire.Look, error) {
		f.taking = ""
		return wire.Look{State: wire.LookEmpty}, nil
	}
	_, err := s.Create(t.Context(), vault)
	if wantCode(t, err, wire.CodeInUse); slices.Contains(f.calls, "add") {
		t.Error("it was saved, and has a file that is not encrypted")
	}

	// Another one begins after that, and has ended too when the connection is saved. So the password does not stay: it can open nothing there.
	for state, isSettled := range map[wire.LookState]bool{wire.LookEmpty: true, wire.LookFits: true, wire.LookPlain: false, wire.LookWrong: false, wire.LookUnknown: false} {
		s, f = newService()
		addServers(t, f)
		f.look = func(wire.NewLook) (wire.Look, error) {
			if slices.Contains(f.calls, "add") {
				return wire.Look{State: state}, nil
			}
			return wire.Look{State: wire.LookEmpty}, nil
		}
		made, err := s.Create(t.Context(), vault)
		if err != nil {
			t.Fatal(err)
		}
		if saved, err := f.Connection(made.ID); err != nil || saved.Settled != isSettled {
			t.Errorf("%s: settled is %v, %v", state, saved.Settled, err)
		}
		if sheet := made.Recovery.Sheet; strings.Contains(sheet, "not tried yet") == isSettled || made.Recovery.Password == "" { // which people print and keep
			t.Errorf("%s: with %q as the password, the sheet says %q", state, made.Recovery.Password, sheet)
		}
	}

	// During that look, somebody else enters the right one. The sheet has that one, or whoever keeps it has nothing.
	s, f = newService()
	addServers(t, f)
	f.look = func(wire.NewLook) (wire.Look, error) {
		if !slices.Contains(f.calls, "add") {
			return wire.Look{State: wire.LookEmpty}, nil
		}
		all, err := f.Store.Connections()
		for _, c := range all {
			if c.Type == encrypted {
				c.Options["password"] = hidden + "the right one"
				err = errors.Join(err, f.Store.SetOption(c.ID, "password", c.Options["password"]), f.Store.Settle(c))
			}
		}
		if err != nil {
			t.Error(err)
		}
		return wire.Look{State: wire.LookWrong}, nil
	}
	made, err := s.Create(t.Context(), vault)
	if err != nil {
		t.Fatal(err)
	}
	if made.Recovery.Password != "the right one" || strings.Contains(made.Recovery.Sheet, "not tried yet") {
		t.Errorf("after another password was entered, the sheet has %q and says %q", made.Recovery.Password, made.Recovery.Sheet)
	}

	s, f = newService()
	addServers(t, f)
	f.queueErr, f.look = wire.Errorf(wire.CodeInternal, "the database cannot be read"), answers(wire.LookEmpty)
	_, err = s.Create(t.Context(), vault)
	if wantCode(t, err, wire.CodeInternal); slices.Contains(f.calls, "add") {
		t.Error("it was saved, and nobody knows whether a transfer takes the folder away")
	}

	s, f = newService()
	addServers(t, f)
	f.taking = "t_1"
	_, err = s.AddAll([]store.Connection{{ID: "c_new", Label: "new", Type: "alias", BuildsOn: on("c_other:a")}}, nil)
	wantCode(t, err, wire.CodeInUse)
	if _, err := s.AddAll([]store.Connection{{ID: "c_new", Label: "new", Type: "test"}}, nil); err != nil { // it is built on nothing
		t.Error(err)
	}
}

// What was deleted there while the engine looked was not encrypted yet, so it cannot go back into the encrypted folder.
func TestDeletedDuringTheLook(t *testing.T) {
	s, f := newService()
	addServers(t, f)
	var deleted time.Time
	f.look = func(wire.NewLook) (wire.Look, error) {
		deleted = time.Now()
		return wire.Look{State: wire.LookFits}, nil
	}
	made, err := s.Create(t.Context(), wire.NewConnection{Label: "new", Type: encrypted, Options: map[string]string{"password": "x"}, BuildsOn: on("c_other:a")})
	if err != nil {
		t.Fatal(err)
	}
	past := func(want string) {
		t.Helper()
		if id, err := f.Lenses().Past(wire.Location{Connection: "c_other", Path: "a/old.txt"}, wire.File, deleted); err != nil || id != want {
			t.Errorf("it would go past %q, %v; want %q", id, err, want)
		}
	}
	past(made.ID)
	if saved, err := f.Store.Connection(made.ID); err != nil || made.CreatedAt == nil || !made.CreatedAt.Equal(saved.CreatedAt) {
		t.Errorf("the answer has the time %v, and the store %v, %v", made.CreatedAt, saved.CreatedAt, err)
	}
	if err := f.Store.Delete(made.ID); err != nil {
		t.Fatal(err)
	}
	all := []store.Connection{{ID: "c_new", Label: "new", Type: encrypted, CreatedAt: deleted.Add(-time.Minute), BuildsOn: on("c_other:a")}} // as an import has begun
	if _, err := s.AddAll(all, nil); err != nil {
		t.Fatal(err)
	}
	past("c_new")
}

// Of two encrypted folders in each other, one would show the files of the other one as noise, and nothing could be written past it.
func TestEncryptedFolderInAnother(t *testing.T) {
	for _, path := range []string{"vault", "vault/deeper", ""} {
		s, f := newService()
		addVault(t, f, map[string]string{"password": hidden + "x"}, true)
		f.look = answers(wire.LookEmpty)
		_, err := s.Create(t.Context(), wire.NewConnection{Label: "new", Type: encrypted, MakePassword: true, BuildsOn: on("c_other:" + path)})
		if e := wantCode(t, err, wire.CodeExists); e.Details.Connection != "c_vault" || !strings.Contains(e.Message, "“Vault”") {
			t.Errorf("%q: got %v with %+v", path, e, e.Details)
		}
		// But the same files can be opened twice.
		f.look = answers(wire.LookFits)
		if _, err := s.Create(t.Context(), wire.NewConnection{Label: "new", Type: encrypted, Options: map[string]string{"password": "x"}, BuildsOn: on("c_other:" + path)}); err != nil {
			t.Errorf("%q: %v", path, err)
		}
	}
	s, f := newService()
	addVault(t, f, map[string]string{"password": hidden + "x"}, true)
	f.look = answers(wire.LookEmpty)
	if _, err := s.Create(t.Context(), wire.NewConnection{Label: "new", Type: encrypted, MakePassword: true, BuildsOn: on("c_other:vault2")}); err != nil {
		t.Error(err)
	}
}

// A password can become another one only as long as nothing was written with it, and only if the new one opens something.
func TestAnotherPassword(t *testing.T) {
	type options = map[string]string
	saved := options{"password": hidden + "wrong", "password2": hidden + "2", "suffix": ".x"}
	for name, test := range map[string]struct {
		change options
		look   func(wire.NewLook) (wire.Look, error)
		want   options // what is saved then; nil: nothing changes
		code   wire.Code
		field  string
	}{
		"the right one": {options{"password": "right", "password2": "two"}, opensWith("right", "two"),
			options{"password": hidden + "right", "password2": hidden + "two", "suffix": ".x"}, "", ""},
		"only the first":           {options{"password": "right"}, opensWith("right", "2"), options{"password": hidden + "right", "password2": hidden + "2", "suffix": ".x"}, "", ""},
		"no second one":            {options{"password": "right", "password2": ""}, opensWith("right", ""), options{"password": hidden + "right", "suffix": ".x"}, "", ""},
		"only the second is wrong": {options{"password2": "two"}, opensWith("wrong", "two"), options{"password": hidden + "wrong", "password2": hidden + "two", "suffix": ".x"}, "", ""},
		"the same, and it fits":    {options{"password": "wrong"}, opensWith("wrong", "2"), saved, "", ""},
		"of an old rclone":         {options{"password": "²", "password2": ""}, opensWith("2", ""), options{"password": hidden + "2", "suffix": ".x"}, "", ""},
		"another wrong one":        {options{"password": "no"}, answers(wire.LookWrong), nil, wire.CodeWrongPassword, "password"},
		"other settings":           {options{"password": "no"}, answers(wire.LookOther), nil, wire.CodeWrongPassword, "options"},
		"an empty folder":          {options{"password": "no"}, answers(wire.LookEmpty), nil, wire.CodeOptionDenied, "password"},
		"no folder":                {options{"password": "no"}, answers(wire.LookMissing), nil, wire.CodeOptionDenied, "password"},
		"nothing is encrypted":     {options{"password": "no"}, answers(wire.LookPlain), nil, wire.CodeOptionDenied, "password"},
		"nobody knows":             {options{"password": "no"}, answers(wire.LookUnknown), nil, wire.CodeWrongPassword, ""},
		"none":                     {options{"password": ""}, nil, nil, wire.CodeOptionInvalid, "password"},
		"a setting":                {options{"password": "right", "suffix": ".y"}, nil, nil, wire.CodeOptionDenied, "suffix"},
	} {
		s, f := newService()
		addVault(t, f, saved, false)
		f.look = test.look
		changed, err := s.Update(t.Context(), "c_vault", wire.ConnectionChange{Options: test.change, Where: whereIs(s, "c_vault"), Label: new("Safe")})
		now, _ := f.Connection("c_vault")
		if test.want == nil {
			e := wantCode(t, err, test.code)
			if field := ""; e.Details != nil && e.Details.Field != test.field || e.Details == nil && test.field != field {
				t.Errorf("%s: got %+v", name, e.Details)
			}
			if !maps.Equal(now.Options, saved) || now.Settled || now.Label != "Vault" {
				t.Errorf("%s: it was changed to %+v", name, now)
			}
			continue
		}
		if err != nil || !maps.Equal(now.Options, test.want) || !now.Settled || changed.Label != "Safe" {
			t.Errorf("%s: got %+v, %v, saved %+v", name, changed, err, now)
		}
		if !slices.Contains(f.calls, "changed c_vault") {
			t.Errorf("%s: what waits does not go on: %q", name, f.calls)
		}
		for _, tried := range f.tried { // with the settings of the connection, also if there are none
			if tried.Connection != "c_other" || tried.Path != "vault" || !maps.Equal(tried.Options, options{"suffix": ".x"}) {
				t.Errorf("%s: looked with %+v", name, tried)
			}
		}
	}
}

// Whatever a look would say, a settled password stays: the disk below can be gone, and perhaps nobody else has this password.
func TestSettledPasswordStays(t *testing.T) {
	saved := map[string]string{"password": hidden + "one"}
	s, f := newService()
	addVault(t, f, saved, true)
	where := whereIs(s, "c_vault")
	for _, state := range []wire.LookState{wire.LookMissing, wire.LookEmpty, wire.LookPlain, wire.LookFits, wire.LookWrong, wire.LookOther, wire.LookUnknown} {
		f.look = answers(state)
		for _, change := range []map[string]string{{"password": "two"}, {"password2": "two"}} {
			_, err := s.Update(t.Context(), "c_vault", wire.ConnectionChange{Options: change, Where: where})
			if e := wantCode(t, err, wire.CodeOptionDenied); !strings.Contains(e.Message, "The password of “Vault” stays") {
				t.Errorf("%s: got %v", state, e)
			}
		}
	}
	if len(f.tried) > 0 {
		t.Errorf("it was tried all the same: %+v", f.tried)
	}
	// The same one again, as after an answer that was lost, is no change.
	if _, err := s.Update(t.Context(), "c_vault", wire.ConnectionChange{Options: map[string]string{"password": "one"}, Where: where}); err != nil {
		t.Error(err)
	}
	if now, _ := f.Connection("c_vault"); !maps.Equal(now.Options, saved) {
		t.Errorf("saved %+v", now)
	}

	// Somebody writes with the old one while the new one is being tried.
	s, f = newService()
	addVault(t, f, saved, false)
	f.look = func(wire.NewLook) (wire.Look, error) {
		c, _ := f.Connection("c_vault")
		return wire.Look{State: wire.LookFits}, f.Settle(c)
	}
	_, err := s.Update(t.Context(), "c_vault", wire.ConnectionChange{Options: map[string]string{"password": "two"}, Where: whereIs(s, "c_vault")})
	wantCode(t, err, wire.CodeOptionDenied)
	if now, _ := f.Connection("c_vault"); !maps.Equal(now.Options, saved) {
		t.Errorf("saved %+v", now)
	}
}

// A password belongs to the files that somebody has looked at.
func TestPasswordForAnotherPlace(t *testing.T) {
	s, f := newService()
	addVault(t, f, map[string]string{"password": hidden + "one"}, false)
	f.look = answers(wire.LookFits)
	where := whereIs(s, "c_vault")
	_, err := s.Update(t.Context(), "c_vault", wire.ConnectionChange{Options: map[string]string{"password": "two"}})
	wantCode(t, err, wire.CodeBadRequest)
	if err := f.SetOption("c_other", "host", "elsewhere.example"); err != nil {
		t.Fatal(err)
	}
	_, err = s.Update(t.Context(), "c_vault", wire.ConnectionChange{Options: map[string]string{"password": "two"}, Where: where})
	wantCode(t, err, wire.CodeChanged)
	if len(f.tried) > 0 {
		t.Errorf("tried %+v", f.tried)
	}
	_, err = s.Update(t.Context(), "c_vault", wire.ConnectionChange{Options: map[string]string{"password": "two"}, Root: new("a"), Where: whereIs(s, "c_vault")})
	if e := wantCode(t, err, wire.CodeOptionInvalid); e.Details.Field != "root" {
		t.Errorf("got %+v", e.Details)
	}
}

// What is below leads to another server while the password is being tried. What opens something there says nothing about the files here.
func TestAnotherServerDuringTheLook(t *testing.T) {
	moves := func(s *Service, f *fake, isSame bool) {
		f.look = func(wire.NewLook) (wire.Look, error) {
			_, err := s.Update(t.Context(), "c_other", wire.ConnectionChange{Options: map[string]string{"host": "elsewhere.example"}, SameFiles: isSame})
			return wire.Look{State: wire.LookFits}, err
		}
	}
	s, f := newService()
	addVault(t, f, map[string]string{"password": hidden + "one"}, false)
	moves(s, f, true)
	_, err := s.Update(t.Context(), "c_vault", wire.ConnectionChange{Options: map[string]string{"password": "two"}, Where: whereIs(s, "c_vault")})
	wantCode(t, err, wire.CodeChanged)
	if now, _ := f.Connection("c_vault"); now.Settled || now.Options["password"] != hidden+"one" {
		t.Errorf("saved %+v", now)
	}

	s, f = newService() // nothing is built on it yet, so nobody asks whether the same files are there
	addServers(t, f)
	moves(s, f, false)
	_, err = s.Create(t.Context(), wire.NewConnection{Label: "new", Type: encrypted, Options: map[string]string{"password": "two"}, BuildsOn: on("c_other:vault")})
	if wantCode(t, err, wire.CodeChanged); slices.Contains(f.calls, "add") {
		t.Error("it was saved with a password that was tried on another server")
	}
}

func TestCopyOfAnEncryptedFolder(t *testing.T) {
	for _, isSettled := range []bool{true, false} {
		s, f := newService()
		saved := map[string]string{"password": hidden + "one", "filename_encryption": "off"}
		addVault(t, f, saved, isSettled)
		copied, err := s.Copy(t.Context(), "c_vault", wire.NewCopy{Label: "again"})
		if err != nil {
			t.Fatal(err)
		}
		if c, _ := f.Connection(copied.Connection.ID); !maps.Equal(c.Options, saved) || c.Settled != isSettled || !reflect.DeepEqual(c.BuildsOn, on("c_other:vault")) {
			t.Errorf("got %+v", c)
		}
		_, err = s.Copy(t.Context(), "c_vault", wire.NewCopy{Label: "again", ConnectionChange: wire.ConnectionChange{Options: map[string]string{"password": "two"}, Where: whereIs(s, "c_vault")}})
		wantCode(t, err, wire.CodeOptionDenied)
	}
}

// Nobody signs in to a connection that is built on another one.
func TestNoDraftForWhatIsBuiltOnOthers(t *testing.T) {
	s, f := newService()
	addVault(t, f, map[string]string{"password": hidden + "one"}, false)
	for _, n := range []wire.NewDraft{
		{Label: "new", Type: encrypted, Options: map[string]string{"password": typedPassword}}, {Label: "new", Type: "alias"}, {Label: "new", Type: "union"},
		{Connection: "c_vault", Options: map[string]string{"password": "two"}, Where: whereIs(s, "c_vault")}, {Connection: "c_docs"},
	} {
		if d, err := s.CreateDraft(t.Context(), n); wire.CodeOf(err) != wire.CodeBadRequest {
			t.Errorf("%+v: got %+v, %v", n, d, err)
		}
	}
}

func TestLook(t *testing.T) {
	s, f := newService()
	addServers(t, f)
	f.look = opensWith("2", "")
	got, err := s.Look(t.Context(), wire.NewLook{Connection: "c_other", Path: "a/b", Password: "2", Options: map[string]string{"suffix": ".x"}})
	if err != nil || got.State != wire.LookFits || f.tried[0].Path != "a/b" || f.tried[0].Options["suffix"] != ".x" {
		t.Errorf("got %+v, %v after %+v", got, err, f.tried)
	}
	if slices.Contains(f.calls, "add") || slices.ContainsFunc(f.calls, func(call string) bool { return strings.HasPrefix(call, "replace") }) {
		t.Errorf("a look has changed something: %q", f.calls)
	}
	f.tried, f.look = nil, answers(wire.LookEncrypted)
	if got, err := s.Look(t.Context(), wire.NewLook{Connection: "c_other"}); err != nil || got.State != wire.LookEncrypted || len(f.tried) != 1 || f.tried[0].Password != "" {
		t.Errorf("without a password: got %+v, %v after %+v", got, err, f.tried)
	}
	f.tried = nil
	for name, test := range map[string]struct {
		n     wire.NewLook
		field string
	}{
		"a path that leaves it":       {wire.NewLook{Connection: "c_other", Path: "../a"}, "path"},
		"the buckets":                 {wire.NewLook{Connection: "c_s3"}, "path"},
		"no files":                    {wire.NewLook{Connection: "c_gate"}, "path"},
		"nobody":                      {wire.NewLook{Connection: "c_gone"}, "path"},
		"only a second one":           {wire.NewLook{Connection: "c_other", Password2: "x"}, "password"},
		"another folder":              {wire.NewLook{Connection: "c_other", Password: "x", Options: map[string]string{"suffix": `\x`}}, "suffix"},
		"a password among the others": {wire.NewLook{Connection: "c_other", Password: "x", Options: map[string]string{"password2": "y"}}, "options"},
	} {
		_, err := s.Look(t.Context(), test.n)
		if e, ok := errors.AsType[*wire.Error](err); !ok || e.Details == nil || e.Details.Field != test.field || len(f.tried) > 0 {
			t.Errorf("%s: got %v after %+v", name, err, f.tried)
		}
	}
}

// Who signs in below decides where a path without a root begins. So somebody else can sign in there only if the same files are there.
func TestAnotherUserBelowALens(t *testing.T) {
	s, f := newService()
	addServers(t, f)
	change := wire.ConnectionChange{Options: map[string]string{"user": "somebody else"}}
	_, err := s.Update(t.Context(), "c_inner", change)
	if e := wantCode(t, err, wire.CodeInUse); !slices.Equal(e.Details.Connections, []string{"c_all", "c_docs", "c_part"}) || !e.Details.SameFiles {
		t.Errorf("got %v with %+v", e, e.Details)
	}
	docs := whereIs(s, "c_docs")
	change.SameFiles = true
	if _, err := s.Update(t.Context(), "c_inner", change); err != nil {
		t.Fatal(err)
	}
	if whereIs(s, "c_docs") == docs {
		t.Error("nobody sees that the lens leads to somebody else")
	}
	if !slices.Contains(f.calls, "changed c_inner c_all c_docs c_part") { // the look at a password begins anew, and what waits goes on
		t.Errorf("not all of them hear of it at once: %q", f.calls)
	}
	// A password is no other place.
	if _, err := s.Update(t.Context(), "c_inner", wire.ConnectionChange{Options: map[string]string{"pass": "new"}, Where: whereIs(s, "c_inner")}); err != nil {
		t.Error(err)
	}
}
