package connection

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

type options = map[string]string

// serviceWith returns a service with one connection, c_1.
func serviceWith(t *testing.T, typ string, saved options) (*Service, *fake) {
	t.Helper()
	s, f := newService()
	if err := f.Store.Add(store.Connection{ID: "c_1", Label: "NAS", Type: typ, Root: "/srv", Options: maps.Clone(saved), Details: store.Details{Start: "photos"}}); err != nil {
		t.Fatal(err)
	}
	return s, f
}

func saved(t *testing.T, f *fake, id string) store.Connection {
	t.Helper()
	c, err := f.Store.Connection(id)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// What is saved never goes to another server, and what only changes how a connection works or who signs in needs nothing.
func TestSecretsForAnotherServer(t *testing.T) {
	old := options{"host": "nas.example", "user": "me", "pass": "obscured:old", "key_pem": "a key", "key_file_pass": "obscured:its", "url": "https://me:pw@nas.example/dav"}
	for name, test := range map[string]struct {
		change options
		needed []string // the fields of secrets_required
		want   options  // what is another one afterwards
	}{
		"another host":                    {options{"host": "other.example"}, []string{"mixed", "pass"}, nil},
		"another host and one of two":     {options{"host": "other.example", "pass": "typed"}, []string{"mixed"}, nil},
		"another host and both":           {options{"host": "other.example", "pass": "typed", "mixed": "x"}, nil, options{"host": "other.example", "pass": "obscured:typed", "mixed": "x"}},
		"the same host in other letters":  {options{"host": "NAS.example"}, nil, options{"host": "NAS.example"}},
		"another address":                 {options{"url": "https://me:pw@other.example/dav"}, []string{"mixed", "pass"}, nil},
		"another port":                    {options{"url": "https://me:pw@nas.example:8443/dav"}, []string{"mixed", "pass"}, nil},
		"another folder in the address":   {options{"url": "https://me:pw@nas.example:443/files"}, nil, options{"url": "https://me:pw@nas.example:443/files"}},
		"another password in the address": {options{"url": "https://me:new@nas.example/dav"}, nil, options{"url": "https://me:new@nas.example/dav"}},
		"a proxy":                         {options{"socks_proxy": "me:pw@proxy.example:1080"}, []string{"mixed", "pass"}, nil},
		"no host any more":                {options{"host": ""}, []string{"mixed", "pass"}, nil},
		"another user":                    {options{"user": "you"}, nil, options{"user": "you"}},
		"nothing new":                     {options{"host": "nas.example", "user": "me"}, nil, options{}},
		"one goes":                        {options{"user": "", "url": "https://nas.example"}, nil, options{"user": "", "url": "https://nas.example"}},
	} {
		t.Run(name, func(t *testing.T) {
			all := maps.Clone(old)
			all["mixed"] = "obscured:other"
			s, f := serviceWith(t, "test", all)
			_, err := s.Update(t.Context(), "c_1", wire.ConnectionChange{Options: test.change, Where: whereIs(s, "c_1")})
			if test.needed != nil {
				if e := wantCode(t, err, wire.CodeSecretsRequired); !slices.Equal(e.Details.Fields, test.needed) {
					t.Errorf("needed are %q, want %q", e.Details.Fields, test.needed)
				} else if !strings.Contains(e.Message, "another server, or another way to it") { // such as a proxy
					t.Errorf("the text is %q", e.Message)
				}
				if slices.Contains(f.calls, "prepare") || !maps.Equal(saved(t, f, "c_1").Options, all) {
					t.Errorf("something went on: %q", f.calls)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			put(all, test.want)
			if got := saved(t, f, "c_1").Options; !maps.Equal(got, all) {
				t.Errorf("saved %q, want %q", got, all)
			}
		})
	}
}

// Two windows show a connection to the old server. One leads it to another one, and the password that is typed in the other one must not
// get there. The same goes for a sign-in that has begun before.
func TestSecretOfTheOldServer(t *testing.T) {
	old := options{"host": "old.example", "user": "me", "pass": "obscured:old"}
	s, f := serviceWith(t, "test", old)
	seen := whereIs(s, "c_1")
	lead := func(host string) {
		t.Helper()
		if _, err := s.Update(t.Context(), "c_1", wire.ConnectionChange{Options: options{"host": host, "pass": "of " + host}, Where: whereIs(s, "c_1")}); err != nil {
			t.Fatal(err)
		}
	}
	lead("new.example")
	f.calls = nil
	typed := wire.ConnectionChange{Options: options{"pass": secret}, Where: seen}
	_, err := s.Update(t.Context(), "c_1", typed)
	if wantCode(t, err, wire.CodeChanged); len(f.calls) > 0 { // rclone could have signed in to prepare it
		t.Errorf("something went on: %q", f.calls)
	}
	_, err = s.Copy(t.Context(), "c_1", wire.NewCopy{Label: "x", ConnectionChange: typed})
	wantCode(t, err, wire.CodeChanged)
	_, err = s.CreateDraft(t.Context(), wire.NewDraft{Connection: "c_1", Options: typed.Options, Where: seen})
	wantCode(t, err, wire.CodeChanged)
	typed.Where = ""
	_, err = s.Update(t.Context(), "c_1", typed)
	if e := wantCode(t, err, wire.CodeBadRequest); e.Details.Field != "where" {
		t.Errorf("without the field: %+v", e.Details)
	}
	// An address can have a password in it, and other options say too where that goes.
	inAddress := options{"url": "https://me:" + secret + "@old.example"}
	_, err = s.Update(t.Context(), "c_1", wire.ConnectionChange{Options: inAddress, Where: seen})
	wantCode(t, err, wire.CodeChanged)
	_, err = s.Update(t.Context(), "c_1", wire.ConnectionChange{Options: inAddress})
	wantCode(t, err, wire.CodeBadRequest)

	// The other window is faster while this change is on its way.
	prepare := f.prepare
	f.prepare = func(c store.Connection) (map[string]string, error) {
		if f.prepare = prepare; c.Options["pass"] == secret {
			lead("third.example")
		}
		return prepare(c)
	}
	typed.Where = whereIs(s, "c_1")
	_, err = s.Update(t.Context(), "c_1", typed)
	wantCode(t, err, wire.CodeChanged)
	if got := saved(t, f, "c_1").Options; got["pass"] != "obscured:of third.example" {
		t.Errorf("saved %q", got)
	}

	draftTest(t, func(t *testing.T, s *Service, f *fake, p *fakeSetup) {
		if err := f.Store.Add(store.Connection{ID: "c_1", Label: "a", Type: "test", Options: options{"host": "old.example", "token": "old"}}); err != nil {
			t.Fatal(err)
		}
		p.next <- aSignIn
		d, err := s.CreateDraft(t.Context(), wire.NewDraft{Connection: "c_1"})
		wantState(t, d, err, wire.DraftSignIn, 1)
		if _, err := s.Update(t.Context(), "c_1", wire.ConnectionChange{Options: options{"host": "new.example"}}); err != nil {
			t.Fatal(err)
		}
		p.browser <- struct{}{}
		p.next <- theEnd
		synctest.Wait()
		look(t, s, d.ID, wire.DraftWorking)
		d, err = s.Draft(d.ID)
		if wantState(t, d, err, wire.DraftFailed, 1); d.Error.Code != wire.CodeChanged {
			t.Errorf("the sign-in says %+v", d.Error)
		}
		if got := saved(t, f, "c_1").Options; got["token"] != "old" {
			t.Errorf("saved %q", got)
		}
	})
}

// A password that somebody saves while another request leads the connection to another server is not one of the new server.
func TestSecretSavedMeanwhile(t *testing.T) {
	s, f := serviceWith(t, "test", options{"host": "old.example"})
	prepare := f.prepare
	f.prepare = func(c store.Connection) (map[string]string, error) {
		f.prepare = prepare
		if _, err := s.Update(t.Context(), "c_1", wire.ConnectionChange{Options: options{"pass": secret}, Where: whereIs(s, "c_1")}); err != nil {
			t.Error(err)
		}
		return prepare(c)
	}
	_, err := s.Update(t.Context(), "c_1", wire.ConnectionChange{Options: options{"host": "new.example"}})
	wantCode(t, err, wire.CodeSecretsRequired)
	if got := saved(t, f, "c_1").Options; got["host"] != "old.example" || got["pass"] != "obscured:"+secret {
		t.Errorf("saved %q", got)
	}
}

// Somebody has repaired the account at the server and enters the same user once more. That is no other place, and everything tries again.
func TestTheSameOnceMore(t *testing.T) {
	s, f := serviceWith(t, "test", options{"host": "a.example", "user": "me", "pass": "obscured:old"})
	f.uses = map[string]wire.Uses{"c_1": {Transfers: 1}}
	if _, err := s.Update(t.Context(), "c_1", wire.ConnectionChange{Root: new("/srv"), Options: options{"user": "me"}}); err != nil {
		t.Fatal(err)
	}
	wantCalls(t, f, "replace c_1", "changed c_1")
}

// Whoever sees a connection after each change can enter a password again. The field says nothing else, and nothing at all about a password.
func TestWhere(t *testing.T) {
	s, f := serviceWith(t, "test", options{"host": "a.example", "url": "https://me:pw@a.example", "pass": "x"})
	first := whereIs(s, "c_1")
	for name, isAnother := range map[string]bool{"pass=y": false, "url=https://me:other@a.example": false, "not_listed=z": false, "url=https://you:pw@a.example": true, "host=b.example": true, "user=me": true} {
		option, value, _ := strings.Cut(name, "=")
		c := saved(t, f, "c_1")
		if c.Options[option] = value; (s.where(c) != first) != isAnother {
			t.Errorf("%s: another place is %v", name, !isAnother)
		}
	}
	if other := New(f, fakeRuntime{f}, f, fakeQueue{f}); whereIs(other, "c_1") == first {
		t.Error("the next engine has the same key, so somebody could try out addresses")
	}
}

// An SSH server with a new address proves with its key that it is the same one. Then the password stays, and one save has the new
// address with the keys.
func TestTheSameServer(t *testing.T) {
	old := options{"host": "old.example", "port": "22", "user": "me", "pass": "obscured:old"}
	keys := []store.TrustedKey{{Address: "new.example:22", Key: "k"}, {Address: "inner:22 via new.example:22", Key: "i"}}
	s, f := serviceWith(t, onlyAWay, old)
	change := wire.ConnectionChange{Options: options{"host": "new.example"}}
	_, err := s.Update(t.Context(), "c_1", change)
	wantCode(t, err, wire.CodeSecretsRequired)
	wantCalls(t, f, "validate", "read the key of new.example")

	f.keysAt, f.calls = keys, nil
	made, err := s.Copy(t.Context(), "c_1", wire.NewCopy{Label: "NAS 2", ConnectionChange: change})
	if err != nil {
		t.Fatal(err)
	}
	wantCalls(t, f, "validate", "read the key of new.example", "prepare", "keys of new.example:22")
	if c := saved(t, f, made.Connection.ID); c.Options["pass"] != "obscured:old" || c.Options["host"] != "new.example" {
		t.Errorf("the copy is %+v", c)
	}
	if _, found, _ := f.TrustedKey("inner:22 via new.example:22"); found {
		t.Error("no server is behind the copy")
	}

	if _, err = s.Update(t.Context(), "c_1", change); err != nil {
		t.Fatal(err)
	}
	if got := saved(t, f, "c_1").Options; got["host"] != "new.example" || got["pass"] != "obscured:old" {
		t.Errorf("saved %q", got)
	}
	if _, found, _ := f.TrustedKey("inner:22 via new.example:22"); !found {
		t.Error("the server behind it asks again")
	}

	// The key says nothing about another way there. And if somebody leads the connection somewhere else meanwhile, it is about another address.
	_, err = s.Update(t.Context(), "c_1", wire.ConnectionChange{Options: options{"host": "third.example", "socks_proxy": "proxy.example:1080"}})
	wantCode(t, err, wire.CodeSecretsRequired)
	f.asked = func() {
		f.asked = nil
		if err := f.Store.Edit("c_1", nil, func(c *store.Connection) error { c.Options["host"] = "fourth.example"; return nil }); err != nil {
			t.Error(err)
		}
	}
	_, err = s.Update(t.Context(), "c_1", wire.ConnectionChange{Options: options{"host": "fifth.example"}})
	wantCode(t, err, wire.CodeChanged)
	if got := saved(t, f, "c_1").Options; got["host"] != "fourth.example" {
		t.Errorf("saved %q", got)
	}
}

// Whatever names a place in a connection keeps it where it is, until somebody says that the same files are at the new place.
func TestWhatDependsOnAConnection(t *testing.T) {
	place := func(change wire.ConnectionChange) []wire.ConnectionChange { return []wire.ConnectionChange{change} }
	leads := append(place(wire.ConnectionChange{Root: new("/volume1/srv")}), wire.ConnectionChange{Options: options{"user": "you"}}, wire.ConnectionChange{Options: options{"host": "b.example"}})
	stays := append(place(wire.ConnectionChange{Label: new("x"), Start: new("a")}), wire.ConnectionChange{Options: options{"key_use_agent": "true"}},
		wire.ConnectionChange{Root: new("/srv"), Options: options{"user": "me", "host": "a.example"}})
	for name, test := range map[string]struct {
		uses    wire.Uses
		volumes []string
		jobs    []string
		behind  bool
		text    string
	}{
		"nothing":        {},
		"transfers":      {uses: wire.Uses{Transfers: 3, InTrash: 12}, text: "3 transfers and 12 things in the trash"},
		"an old copy":    {uses: wire.Uses{Unfinished: 1}, text: "1 unfinished copy,"},
		"unsent files":   {uses: wire.Uses{Unsent: 2, Links: 1}, text: "2 files that programs have saved and the server does not have and 1 link to a file"},
		"a volume":       {volumes: []string{"v_1"}, text: "1 folder of this computer"},
		"a job":          {jobs: []string{"j_1"}, text: "this connection has 1 comparison of folders that remembers its files, and"},
		"jobs":           {jobs: []string{"j_1", "j_2"}, uses: wire.Uses{InTrash: 1}, text: "1 thing in the trash and 2 comparisons of folders that remember their files"},
		"a server on it": {behind: true, text: "1 connection that needs it"},
	} {
		t.Run(name, func(t *testing.T) {
			begin := func() (*Service, *fake) {
				s, f := serviceWith(t, "test", options{"host": "a.example", "user": "me"})
				f.uses = map[string]wire.Uses{"c_1": test.uses, "c_2": {Transfers: 1}}
				s.Alone = func(id string, save func([]string) error) error { f.record("alone"); return save(test.volumes) }
				s.Compared = func(_ context.Context, id string) (jobs []string, run string, err error) {
					if len(test.jobs) > 0 {
						run = "r_1"
					}
					return test.jobs, run, nil
				}
				if test.behind {
					if err := f.Store.Add(store.Connection{ID: "c_2", Label: "b", Type: "test", Options: options{"host": "inner", "jump": "c_1"}}); err != nil {
						t.Fatal(err)
					}
				}
				return s, f
			}
			for i, change := range leads {
				s, f := begin()
				_, err := s.Update(t.Context(), "c_1", change)
				if test.text != "" {
					e := wantCode(t, err, wire.CodeInUse)
					var behind []string
					if test.behind {
						behind = []string{"c_2"}
					}
					uses := test.uses
					uses.Jobs = len(test.jobs)
					if d := e.Details; !strings.Contains(e.Message, test.text) || !d.SameFiles || *d.Uses != uses || !slices.Equal(d.Volumes, test.volumes) || !slices.Equal(d.Connections, behind) ||
						!slices.Equal(d.Jobs, test.jobs) || (d.Run == "") != (len(test.jobs) == 0) {
						t.Errorf("%d: %s, %+v", i, e.Message, d)
					}
					if slices.Contains(f.calls, "prepare") || slices.Contains(f.calls, "replace c_1") {
						t.Errorf("%d: something went on: %q", i, f.calls)
					}
					change.SameFiles = true
					_, err = s.Update(t.Context(), "c_1", change)
				}
				if err != nil {
					t.Errorf("%d: %v", i, err)
				}
				if last := f.calls[len(f.calls)-1]; !strings.HasPrefix(last+" ", "changed c_1 ") { // what waits goes on
					t.Errorf("%d: the last call was %q", i, last)
				}
			}
			for i, change := range stays {
				s, _ := begin()
				if _, err := s.Update(t.Context(), "c_1", change); err != nil {
					t.Errorf("a change that leads nowhere else, %d: %v", i, err)
				}
			}
		})
	}
}

// A new key or passphrase at Storj makes another access grant, which leads elsewhere like one that somebody enters.
func TestAnotherGrantLeadsElsewhere(t *testing.T) {
	for name, change := range map[string]options{
		"a grant":      {"access_grant": "g2"},
		"a key":        {"api_key": "k2", "passphrase": "p"},
		"a passphrase": {"api_key": "k", "passphrase": "p2"},
	} {
		s, f := serviceWith(t, "storj", options{"provider": "new", "api_key": "obscured:k", "passphrase": "obscured:p", "access_grant": "g"})
		f.uses = map[string]wire.Uses{"c_1": {InTrash: 1}}
		asked := wire.ConnectionChange{Options: change, Where: whereIs(s, "c_1")}
		_, err := s.Update(t.Context(), "c_1", asked)
		if e := wantCode(t, err, wire.CodeInUse); !e.Details.SameFiles || slices.Contains(f.calls, "prepare") {
			t.Errorf("%s: %+v, %q", name, e.Details, f.calls)
		}
		asked.SameFiles = true
		if _, err := s.Update(t.Context(), "c_1", asked); err != nil {
			t.Errorf("%s, with the same files: %v", name, err)
		}
	}
}

// The look at what depends on a connection and the save belong together.
func TestTransferThatBeginsMeanwhile(t *testing.T) {
	s, f := serviceWith(t, "test", options{"host": "a.example"})
	calls := 0
	s.Alone = func(_ string, save func([]string) error) error {
		if calls++; calls == 2 {
			f.uses = map[string]wire.Uses{"c_1": {Transfers: 1}}
		}
		return save(nil)
	}
	_, err := s.Update(t.Context(), "c_1", wire.ConnectionChange{Options: options{"host": "b.example"}})
	wantCode(t, err, wire.CodeInUse)
	if got := saved(t, f, "c_1").Options; got["host"] != "a.example" || calls != 2 {
		t.Errorf("saved %q after %d calls", got, calls)
	}
}

// The new options of a sign-in are saved together with it, by the same rules.
func TestDraftThatLeadsElsewhere(t *testing.T) {
	draftTest(t, func(t *testing.T, s *Service, f *fake, p *fakeSetup) {
		if err := f.Store.Add(store.Connection{ID: "c_1", Label: "a", Type: "test", Options: options{"host": "a.example", "pass": "obscured:old"}}); err != nil {
			t.Fatal(err)
		}
		f.uses = map[string]wire.Uses{"c_1": {InTrash: 1}}
		n := wire.NewDraft{Connection: "c_1", Options: options{"host": "b.example"}, Where: whereIs(s, "c_1")}
		_, err := s.CreateDraft(t.Context(), n)
		wantCode(t, err, wire.CodeSecretsRequired)
		n.Options["pass"] = secret
		_, err = s.CreateDraft(t.Context(), n)
		wantCode(t, err, wire.CodeInUse)
		n.SameFiles = true
		p.options = options{"host": "b.example", "pass": "obscured:new", "token": "new"}
		p.next <- theEnd
		d, err := s.CreateDraft(t.Context(), n)
		wantState(t, d, err, wire.DraftDone, 0)
		if got := saved(t, f, "c_1").Options; !maps.Equal(got, p.options) || !maps.Equal(f.typed, n.Options) {
			t.Errorf("saved %q, typed %q", got, f.typed)
		}

		// Something begins to use it while somebody signs in.
		f.uses = nil
		p.next <- aSignIn
		d, err = s.CreateDraft(t.Context(), wire.NewDraft{Connection: "c_1", Options: options{"host": "c.example", "pass": secret}, Where: whereIs(s, "c_1")})
		wantState(t, d, err, wire.DraftSignIn, 1)
		f.uses = map[string]wire.Uses{"c_1": {Transfers: 1}}
		p.next <- theEnd
		d, err = s.PasteAddress(t.Context(), d.ID, wire.DraftAddress{Step: 1, Address: "x"})
		if wantState(t, d, err, wire.DraftFailed, 1); d.Error.Code != wire.CodeInUse || !d.Error.Details.SameFiles {
			t.Errorf("the sign-in says %+v", d.Error)
		}
	})
}

// A copy has the same rules, and nothing depends on it.
func TestCopyWithChanges(t *testing.T) {
	old := options{"host": "a.example", "user": "me", "pass": "obscured:old"}
	s, f := serviceWith(t, "test", old)
	f.uses = map[string]wire.Uses{"c_1": {Transfers: 1, InTrash: 1}}
	n := wire.NewCopy{Label: "NAS 2", ConnectionChange: wire.ConnectionChange{Options: options{"host": "b.example"}, Note: new("the new one"), Where: whereIs(s, "c_1")}}
	_, err := s.Copy(t.Context(), "c_1", n)
	wantCode(t, err, wire.CodeSecretsRequired)
	n.Options["pass"] = secret
	made, err := s.Copy(t.Context(), "c_1", n)
	if err != nil {
		t.Fatal(err)
	}
	c := saved(t, f, made.Connection.ID)
	if want := (options{"host": "b.example", "user": "me", "pass": "obscured:" + secret}); !maps.Equal(c.Options, want) || c.Note != "the new one" || c.Start != "photos" || c.Root != "/srv" {
		t.Errorf("the copy is %+v", c)
	}
	if first := saved(t, f, "c_1"); !maps.Equal(first.Options, old) || first.Note != "" || slices.Contains(f.calls, "replace c_1") {
		t.Errorf("the first one is now %+v", first)
	}
}

// The way over another connection and what is the note stay as they are, and nobody can take a secret away without another one.
func TestWhatCannotChange(t *testing.T) {
	s, f := serviceWith(t, "test", options{"host": "a.example", "pass": "obscured:old", "jump": "c_way"})
	if err := f.Store.Add(store.Connection{ID: "c_way", Label: "gate", Type: onlyAWay}); err != nil {
		t.Fatal(err)
	}
	before := saved(t, f, "c_1")
	for name, code := range map[string]wire.Code{"jump=c_2": wire.CodeOptionDenied, "jump=": wire.CodeOptionDenied, "description=x": wire.CodeOptionDenied, "pass=": wire.CodeOptionInvalid,
		"socks_proxy=x:1": wire.CodeOptionInvalid, "none=": wire.CodeOptionInvalid} {
		option, value, _ := strings.Cut(name, "=")
		_, err := s.Update(t.Context(), "c_1", wire.ConnectionChange{Options: options{option: value}, Where: whereIs(s, "c_1")})
		wantCode(t, err, code)
	}
	if got := saved(t, f, "c_1"); !reflect.DeepEqual(got, before) {
		t.Errorf("saved %+v", got)
	}
}

// A key has to open. One that is not there or is locked would only be noticed at the server.
func TestNewKeyFile(t *testing.T) {
	locked, _ := newKey(t, secret)
	open, _ := newKey(t, "")
	files := map[string]string{"/locked": locked, "/open": open}
	for name, test := range map[string]struct {
		saved, change options
		field, pass   string // of the refusal, and the passphrase afterwards
	}{
		"an open one":               {options{"key_file": "/locked", "key_file_pass": "old"}, options{"key_file": "/open"}, "", ""},
		"a locked one":              {options{"key_file": "/open"}, options{"key_file": "/locked"}, "key_file_pass", ""},
		"a locked one that opens":   {options{"key_file": "/open"}, options{"key_file": "/locked", "key_file_pass": secret}, "", secret},
		"one that is not there":     {options{"key_file": "/open"}, options{"key_file": "/none"}, "key_file", ""},
		"the agent has it":          {options{"key_file": "/open", "key_use_agent": "true"}, options{"key_file": "/locked"}, "", ""},
		"the agent has it no more":  {options{"key_file": "/locked", "key_use_agent": "true"}, options{"key_use_agent": ""}, "key_file_pass", ""},
		"a password instead":        {options{"key_file": "/locked"}, options{"key_file": "", "pass": "typed"}, "", ""},
		"nothing about the key":     {options{"key_file": "/none"}, options{"user": "you"}, "", ""},
		"the agent, without a file": {options{}, options{"key_use_agent": "true"}, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			s, f := serviceWith(t, "test", test.saved)
			s.readKey = func(path string) ([]byte, error) {
				if key, ok := files[path]; ok {
					return []byte(key), nil
				}
				return nil, context.DeadlineExceeded // any error
			}
			_, err := s.Update(t.Context(), "c_1", wire.ConnectionChange{Options: test.change, Where: whereIs(s, "c_1")})
			if test.field != "" {
				if e := wantCode(t, err, wire.CodeOptionInvalid); e.Details.Field != test.field || !maps.Equal(saved(t, f, "c_1").Options, test.saved) {
					t.Errorf("%v about %s, saved %q", err, e.Details.Field, saved(t, f, "c_1").Options)
				}
				return
			}
			want := maps.Clone(test.saved)
			put(want, test.change)
			if put(want, options{"key_file_pass": test.pass}); want["pass"] != "" {
				want["pass"] = "obscured:" + want["pass"]
			}
			if got := saved(t, f, "c_1").Options; err != nil || !maps.Equal(got, want) {
				t.Errorf("saved %q, want %q, %v", got, want, err)
			}
		})
	}
}

// rclone reads a key file only if no pasted key is saved. So a new file takes its place, and has to open like any other.
func TestKeyFileInPlaceOfAPastedKey(t *testing.T) {
	pasted, _ := newKey(t, "")
	locked, _ := newKey(t, secret)
	open, _ := newKey(t, "")
	s, f := serviceWith(t, "test", options{"host": "a.example", "key_pem": pasted})
	files := map[string]string{"/locked": locked, "/open": open}
	s.readKey = func(path string) ([]byte, error) {
		if key, ok := files[path]; ok {
			return []byte(key), nil
		}
		return nil, context.DeadlineExceeded // any error
	}
	for path, field := range map[string]string{"/none": "key_file", "/locked": "key_file_pass"} {
		_, err := s.Update(t.Context(), "c_1", wire.ConnectionChange{Options: options{"key_file": path}})
		if e := wantCode(t, err, wire.CodeOptionInvalid); e.Details.Field != field || saved(t, f, "c_1").Options["key_pem"] != pasted {
			t.Errorf("%s: %v about %s", path, err, e.Details.Field)
		}
	}
	if _, err := s.Update(t.Context(), "c_1", wire.ConnectionChange{Options: options{"key_file": "/open"}}); err != nil {
		t.Fatal(err)
	}
	if got, want := saved(t, f, "c_1").Options, (options{"host": "a.example", "key_file": "/open"}); !maps.Equal(got, want) {
		t.Errorf("saved %q, want %q", got, want)
	}
}

// rclone signs in as the old user while the change to another one is on its way. With that session, it would never look at the new one.
func TestSessionSavedMeanwhile(t *testing.T) {
	old := options{"user": "me", "pass": "obscured:old"}
	want := options{"user": "you", "pass": "obscured:new"}
	signIn := func(f *fake) {
		t.Helper()
		err := f.Store.Edit("c_1", nil, func(c *store.Connection) error {
			put(c.Options, options{"session_id": "of me", "master_key": "of me"})
			return nil
		})
		if err != nil {
			t.Error(err)
		}
	}
	s, f := serviceWith(t, "mega", old)
	calls := 0
	s.Alone = func(_ string, save func([]string) error) error {
		if calls++; calls == 2 {
			signIn(f)
		}
		return save(nil)
	}
	if _, err := s.Update(t.Context(), "c_1", wire.ConnectionChange{Options: options{"user": "you", "pass": "new"}, Where: whereIs(s, "c_1")}); err != nil {
		t.Fatal(err)
	}
	if got := saved(t, f, "c_1").Options; !maps.Equal(got, want) || calls != 2 {
		t.Errorf("saved %q after %d calls", got, calls)
	}
	signIn(f) // and a session of the same account stays
	if _, err := s.Update(t.Context(), "c_1", wire.ConnectionChange{Options: options{"key_use_agent": "true"}}); err != nil {
		t.Fatal(err)
	}
	if got := saved(t, f, "c_1").Options; got["session_id"] == "" {
		t.Errorf("saved %q", got)
	}

	draftTest(t, func(t *testing.T, s *Service, f *fake, p *fakeSetup) {
		if err := f.Store.Add(store.Connection{ID: "c_1", Label: "a", Type: "mega", Options: maps.Clone(old)}); err != nil {
			t.Fatal(err)
		}
		p.options = want
		p.next <- aSignIn
		d, err := s.CreateDraft(t.Context(), wire.NewDraft{Connection: "c_1", Options: options{"user": "you", "pass": "new"}, Where: whereIs(s, "c_1")})
		wantState(t, d, err, wire.DraftSignIn, 1)
		signIn(f)
		p.next <- theEnd
		d, err = s.PasteAddress(t.Context(), d.ID, wire.DraftAddress{Step: 1, Address: "x"})
		wantState(t, d, err, wire.DraftDone, 1)
		if got := saved(t, f, "c_1").Options; !maps.Equal(got, want) {
			t.Errorf("the sign-in has saved %q", got)
		}
	})
}

// Without configVersion, rclone says that the connection is outdated. The new sign-in writes the same value once more, so it is not among what
// is new.
func TestSignInOfAnotherUserOnAPage(t *testing.T) {
	draftTest(t, func(t *testing.T, s *Service, f *fake, p *fakeSetup) {
		if err := f.Store.Add(store.Connection{ID: "c_1", Label: "a", Type: "jottacloud", Options: options{"configVersion": "1", "username": "me", "token": "old"}}); err != nil {
			t.Fatal(err)
		}
		p.options = options{"username": "you", "token": "new"}
		p.next <- theEnd
		d, err := s.CreateDraft(t.Context(), wire.NewDraft{Connection: "c_1", Options: options{"username": "you"}})
		wantState(t, d, err, wire.DraftDone, 0)
		if got, want := saved(t, f, "c_1").Options, (options{"configVersion": "1", "username": "you", "token": "new"}); !maps.Equal(got, want) {
			t.Errorf("the sign-in has saved %q, want %q", got, want)
		}
	})
}

// Without the program nobody has signed in, so the change waits for the page. The connection goes on with the program until then.
func TestPageInPlaceOfAProgram(t *testing.T) {
	draftTest(t, func(t *testing.T, s *Service, f *fake, p *fakeSetup) {
		program := options{"client_credentials": "true", "client_id": "i", "token": "of the program"}
		if err := f.Store.Add(store.Connection{ID: "c_1", Label: "a", Type: "dropbox", Options: program}); err != nil {
			t.Fatal(err)
		}
		change := options{"client_credentials": ""}
		_, err := s.Update(t.Context(), "c_1", wire.ConnectionChange{Options: change})
		if e := wantCode(t, err, wire.CodeSetupRequired); e.Details == nil || e.Details.Field != "client_credentials" || !maps.Equal(saved(t, f, "c_1").Options, program) {
			t.Fatalf("got %+v, saved %q", e, saved(t, f, "c_1").Options)
		}
		p.options = options{"client_credentials": "", "token": "of the page"}
		p.next <- theEnd
		d, err := s.CreateDraft(t.Context(), wire.NewDraft{Connection: "c_1", Options: change})
		wantState(t, d, err, wire.DraftDone, 0)
		if got, want := saved(t, f, "c_1").Options, (options{"client_id": "i", "token": "of the page"}); !maps.Equal(got, want) {
			t.Errorf("the sign-in has saved %q, want %q", got, want)
		}
	})
}

// A client sees an address without its password. Whoever sends it back like that, or with another folder, would lose the password.
func TestAddressAsItIsShown(t *testing.T) {
	old := options{"url": "https://me:pw@nas.example/dav"}
	for address, isRefused := range map[string]bool{
		"https://me@nas.example/dav":        true,
		"https://me@nas.example/dav/photos": true,
		"https://me@other.example/dav":      true,
		"https://me:pw@nas.example/dav":     false, // the same once more
		"https://me:new@nas.example/dav":    false,
		"https://nas.example/dav":           false, // to sign in in another way
		"https://nas.example/dav/me@home":   false,
	} {
		s, f := serviceWith(t, "test", old)
		_, err := s.Update(t.Context(), "c_1", wire.ConnectionChange{Options: options{"url": address}, Where: whereIs(s, "c_1")})
		want := address
		if isRefused {
			want = old["url"]
			if e := wantCode(t, err, wire.CodeOptionInvalid); e.Details.Field != "url" || strings.Contains(e.Message, "pw") {
				t.Errorf("%s: %s, %+v", address, e.Message, e.Details)
			}
		} else if err != nil {
			t.Errorf("%s: %v", address, err)
		}
		if got := saved(t, f, "c_1").Options["url"]; got != want {
			t.Errorf("%s: saved %q", address, got)
		}
	}
}

// Some providers have hundreds of options, and a list can have hundreds of connections.
func TestListReadsAFormOnce(t *testing.T) {
	s, f := serviceWith(t, "test", options{"host": "a.example"})
	if _, err := s.Get("c_1"); err != nil || f.forms.Load() != 1 {
		t.Errorf("the options were read %d times, %v", f.forms.Load(), err)
	}
}
