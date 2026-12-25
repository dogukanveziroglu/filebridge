package connection

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const secret = "hunter2-secret"

// fake is a Runtime, a Catalog and a store in one, so that it can record the order
// of the calls.
type fake struct {
	store.Store
	calls []string

	validateErr error
	storeErr    error // for reading
	addErr      error
	deleteErr   error
	prepare     func(store.Connection) (map[string]string, error)
	listing     wire.Listing
	listErr     error
	transfers   []wire.Transfer
	queueErr    error
	// unfinished is what is still to do, by connection.
	unfinished    map[string]string
	unfinishedErr error
	inTrash       map[string]int // by connection
	trashErr      error
}

func (f *fake) record(call string) { f.calls = append(f.calls, call) }

func (f *fake) Validate(string, map[string]string) error {
	f.record("validate")
	return f.validateErr
}

func (f *fake) Provider(typ string) (wire.Provider, error) {
	if typ != "test" {
		return wire.Provider{}, wire.Errorf(wire.CodeNotFound, "no provider %q", typ)
	}
	return wire.Provider{Type: typ, Fields: []wire.Field{
		{Name: "host", Class: string(policy.Plain)},
		{Name: "user", Class: string(policy.Plain)},
		{Name: "key_file", Class: string(policy.File)},
		{Name: "pass", Class: string(policy.Secret), Provider: "one"},
		{Name: "pass", Class: string(policy.Secret), Provider: "two"},
		{Name: "url", Class: string(policy.URL)},
		{Name: "command", Class: string(policy.Exec)},
		{Name: "mixed", Class: string(policy.Secret), Provider: "one"},
		{Name: "mixed", Class: string(policy.Plain), Provider: "two"},
	}}, nil
}

func (f *fake) Prepare(_ context.Context, draft store.Connection) (map[string]string, error) {
	f.record("prepare")
	return f.prepare(draft)
}

func (f *fake) List(_ context.Context, id, path string) (wire.Listing, error) {
	f.record("list " + id + ":" + path)
	return f.listing, f.listErr
}

func (f *fake) Invalidate(id string) { f.record("invalidate " + id) }

func (f *fake) Answer(_ context.Context, challenge string, replace bool) error {
	if replace {
		challenge += " replace"
	}
	f.record("answer " + challenge)
	return nil
}

func (f *fake) Connections() ([]store.Connection, error) {
	if f.storeErr != nil {
		return nil, f.storeErr
	}
	return f.Store.Connections()
}

func (f *fake) Connection(id string) (store.Connection, error) {
	if f.storeErr != nil {
		return store.Connection{}, f.storeErr
	}
	return f.Store.Connection(id)
}

func (f *fake) Add(c store.Connection) error {
	f.record("add")
	if f.addErr != nil {
		return f.addErr
	}
	return f.Store.Add(c)
}

func (f *fake) Delete(id string) error {
	f.record("delete " + id)
	if f.deleteErr != nil {
		return f.deleteErr
	}
	return f.Store.Delete(id)
}

// fakeQueue is the queue of a fake.
type fakeQueue struct{ *fake }

func (q fakeQueue) List(context.Context) ([]wire.Transfer, error) { return q.transfers, q.queueErr }

func (q fakeQueue) Unfinished(_ context.Context, id string) (string, error) {
	return q.unfinished[id], q.unfinishedErr
}

func (q fakeQueue) InTrash(_ context.Context, id string) (int, error) {
	return q.inTrash[id], q.trashErr
}

func (q fakeQueue) ForgetTrash(_ context.Context, id string) error {
	q.record("forget the trash of " + id)
	return q.trashErr
}

// newService returns a service on a fake whose Prepare obscures the password. The
// built-in connection exists on every system, so that the tests are the same.
func newService() (*Service, *fake) {
	f := &fake{Store: store.NewMemory()}
	f.prepare = func(draft store.Connection) (map[string]string, error) {
		options := maps.Clone(draft.Options)
		if options["pass"] != "" {
			options["pass"] = "obscured:" + options["pass"]
		}
		return options, nil
	}
	s := New(f, f, f, fakeQueue{f})
	s.hasLocal = true
	return s, f
}

func wantCode(t *testing.T, err error, want wire.Code) *wire.Error {
	t.Helper()
	var e *wire.Error
	if !errors.As(err, &e) || e.Code != want {
		t.Fatalf("error = %v, want code %s", err, want)
	}
	return e
}

func wantCalls(t *testing.T, f *fake, want ...string) {
	t.Helper()
	if !slices.Equal(f.calls, want) {
		t.Errorf("calls = %q, want %q", f.calls, want)
	}
}

func wantNothingStored(t *testing.T, s *Service, f *fake) {
	t.Helper()
	stored, err := f.Store.Connections()
	if err != nil || len(stored) != 0 {
		t.Errorf("stored = %v, %v; want nothing", stored, err)
	}
	if f.storeErr != nil {
		return
	}
	if list, err := s.List(); err != nil || len(list) != 1 || !list[0].BuiltIn {
		t.Errorf("List() = %v, %v; want only the built-in connection", list, err)
	}
}

func TestCreate(t *testing.T) {
	s, f := newService()
	options := map[string]string{"host": "example.org", "pass": secret}
	var draft store.Connection
	prepare := f.prepare
	f.prepare = func(c store.Connection) (map[string]string, error) {
		draft = c
		return prepare(c)
	}

	got, err := s.Create(t.Context(), wire.NewConnection{Label: "  My server ", Type: "test", Root: "/srv", Options: options})
	if err != nil {
		t.Fatal(err)
	}
	wantCalls(t, f, "validate", "prepare", "add")

	if !regexp.MustCompile(`^c_[a-z2-7]{12}$`).MatchString(got.ID) {
		t.Errorf("id = %q", got.ID)
	}
	if got.Label != "My server" || got.Type != "test" || got.Root != "/srv" || got.BuiltIn || got.CreatedAt == nil || got.CreatedAt.IsZero() {
		t.Errorf("got %+v", got)
	}
	want := map[string]wire.OptionValue{"host": {Value: "example.org"}, "pass": {Set: true}}
	if !reflect.DeepEqual(got.Options, want) {
		t.Errorf("options = %v, want %v", got.Options, want)
	}
	if draft.ID != got.ID || draft.Root != "/srv" {
		t.Errorf("draft = %+v, want id and root of the connection", draft)
	}
	if options["pass"] != secret {
		t.Error("Create changed the caller's options")
	}

	stored, err := f.Store.Connection(got.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Options["pass"] != "obscured:"+secret {
		t.Errorf("stored password = %q, want what Prepare returned", stored.Options["pass"])
	}
	again, err := s.Get(got.ID)
	if err != nil || !reflect.DeepEqual(again, got) {
		t.Errorf("Get() = %+v, %v; want %+v", again, err, got)
	}
}

func TestCreateGivesEveryConnectionItsOwnID(t *testing.T) {
	s, _ := newService()
	seen := make(map[string]bool)
	for range 50 { // also shows that a label can repeat
		c, err := s.Create(t.Context(), wire.NewConnection{Label: "same", Type: "test"})
		if err != nil {
			t.Fatal(err)
		}
		if seen[c.ID] {
			t.Fatalf("id %s twice", c.ID)
		}
		seen[c.ID] = true
	}
}

func TestCreateFailuresLeaveNothing(t *testing.T) {
	tests := []struct {
		name  string
		spoil func(*fake)
		code  wire.Code
		calls []string
	}{
		{"unknown type", func(f *fake) { f.validateErr = wire.Errorf(wire.CodeNotFound, "x") }, wire.CodeNotFound, []string{"validate"}},
		{"invalid option", func(f *fake) { f.validateErr = wire.Errorf(wire.CodeOptionInvalid, "x") }, wire.CodeOptionInvalid, []string{"validate"}},
		{"denied option", func(f *fake) { f.validateErr = wire.Errorf(wire.CodeOptionDenied, "x") }, wire.CodeOptionDenied, []string{"validate"}},
		{"locked store", func(f *fake) { f.storeErr = wire.Errorf(wire.CodeStoreLocked, "x") }, wire.CodeStoreLocked, []string{"validate"}},
		{"provider asks a question", func(f *fake) {
			f.prepare = func(store.Connection) (map[string]string, error) {
				return nil, wire.Errorf(wire.CodeSetupRequired, "x")
			}
		}, wire.CodeSetupRequired, []string{"validate", "prepare"}},
		{"failed save", func(f *fake) { f.addErr = wire.Errorf(wire.CodeStoreSaveFailed, "x") }, wire.CodeStoreSaveFailed, []string{"validate", "prepare", "add"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			s, f := newService()
			test.spoil(f)
			got, err := s.Create(t.Context(), wire.NewConnection{Label: "x", Type: "test", Options: map[string]string{"pass": secret}})
			wantCode(t, err, test.code)
			if !reflect.DeepEqual(got, wire.Connection{}) {
				t.Errorf("got a connection with the error: %+v", got)
			}
			wantCalls(t, f, test.calls...)
			wantNothingStored(t, s, f)
		})
	}
}

func TestCreateLabelAndRoot(t *testing.T) {
	for _, label := range []string{"a", "Şirket sunucusu", "日本 👩‍🚀", strings.Repeat("ş", 100)} {
		s, _ := newService()
		c, err := s.Create(t.Context(), wire.NewConnection{Label: label, Type: "test"})
		if err != nil || c.Label != label {
			t.Errorf("label %q: got %q, %v", label, c.Label, err)
		}
	}
	bad := map[string]wire.NewConnection{
		"empty":             {Label: ""},
		"only spaces":       {Label: " \t\n"},
		"too long":          {Label: strings.Repeat("ş", 101)},
		"line break":        {Label: "a\nb"},
		"terminal control":  {Label: "a\x1b[2Jb"},
		"not UTF-8":         {Label: "a\xffb"},
		"damaged by JSON":   {Label: "a\uFFFDb"},
		"NUL in the root":   {Label: "ok", Root: "/a\x00b"},
		"C1 control (U+9B)": {Label: "a\u009bb"},
	}
	for name, n := range bad {
		t.Run(name, func(t *testing.T) {
			s, f := newService()
			n.Type = "test"
			_, err := s.Create(t.Context(), n)
			e := wantCode(t, err, wire.CodeBadRequest)
			want := "label"
			if n.Root != "" {
				want = "root"
			}
			if e.Details == nil || e.Details.Field != want {
				t.Errorf("details = %+v, want field %s", e.Details, want)
			}
			wantCalls(t, f)
			wantNothingStored(t, s, f)
		})
	}
}

func TestOptionsAreMaskedByClass(t *testing.T) {
	s, f := newService()
	err := f.Store.Add(store.Connection{ID: "c_1", Label: "a", Type: "test", Options: map[string]string{
		"host":       "example.org",
		"key_file":   "/home/me/.ssh/id",
		"pass":       secret,
		"command":    "echo " + secret,
		"mixed":      secret,
		"not_listed": secret,
		"url":        "https://me:" + secret + "@example.org/dav",
	}})
	if err != nil {
		t.Fatal(err)
	}
	// Its provider is not in this build, so nothing is known about the options.
	err = f.Store.Add(store.Connection{ID: "c_2", Label: "b", Type: "gone", Options: map[string]string{"host": secret, "empty": ""}})
	if err != nil {
		t.Fatal(err)
	}

	list, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 {
		t.Fatalf("got %d connections, want 3", len(list))
	}
	answer, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(answer), secret) {
		t.Errorf("the answer contains the secret: %s", answer)
	}

	options := list[1].Options
	for name, want := range map[string]wire.OptionValue{
		"host":       {Value: "example.org"},
		"key_file":   {Value: "/home/me/.ssh/id"},
		"pass":       {Set: true},
		"command":    {Set: true},
		"mixed":      {Set: true},
		"not_listed": {Set: true},
	} {
		if options[name] != want {
			t.Errorf("%s = %+v, want %+v", name, options[name], want)
		}
	}
	if url := options["url"]; !url.Set || !strings.Contains(url.Value, "example.org/dav") {
		t.Errorf("url = %+v, want the address without its password", url)
	}
	if got := list[2].Options; got["host"] != (wire.OptionValue{Set: true}) || got["empty"] != (wire.OptionValue{}) {
		t.Errorf("options of an unknown provider = %+v", got)
	}
}

func TestBuiltInConnection(t *testing.T) {
	s, f := newService()
	got, err := s.Get(wire.LocalID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "local" || got.Type != "local" || got.Root != "/" || !got.BuiltIn || got.CreatedAt != nil {
		t.Errorf("got %+v", got)
	}
	err = s.Delete(wire.LocalID, true)
	wantCode(t, err, wire.CodeBadRequest)
	if _, err := s.Files(t.Context(), wire.LocalID, "home"); err != nil {
		t.Error(err)
	}
	wantCalls(t, f, "list local:home")
}

func TestHomeFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("there is no built-in connection yet")
	}
	s, _ := newService()
	for home, want := range map[string]string{
		"/srv/people/me":  "srv/people/me",
		"/srv/people/me/": "srv/people/me",
		"/":               "",
		"":                "", // as in some services
		"people/me":       "",
	} {
		t.Setenv("HOME", home)
		if got, err := s.Get(wire.LocalID); err != nil || got.Home != want || got.Root != "/" {
			t.Errorf("HOME=%q: %+v, %v; want %q", home, got, err, want)
		}
	}
}

func TestNoBuiltInConnection(t *testing.T) {
	s, f := newService()
	s.hasLocal = false // as on Windows
	if list, err := s.List(); err != nil || len(list) != 0 {
		t.Errorf("List() = %v, %v; want nothing", list, err)
	}
	_, err := s.Get(wire.LocalID)
	wantCode(t, err, wire.CodeNotFound)
	_, err = s.Files(t.Context(), wire.LocalID, "")
	wantCode(t, err, wire.CodeNotFound)
	err = s.Delete(wire.LocalID, true)
	wantCode(t, err, wire.CodeNotFound)
	wantCalls(t, f)
}

func TestNewLeavesLocalOutOnWindows(t *testing.T) {
	if got, want := New(nil, nil, nil, nil).hasLocal, runtime.GOOS != "windows"; got != want {
		t.Errorf("hasLocal = %v, want %v", got, want)
	}
}

// A password that was changed at the server can be entered without a new connection. Only what
// says who signs in can change, so that no saved password goes to another server.
func TestUpdate(t *testing.T) {
	old := map[string]string{"host": "example.org", "user": "me", "pass": "obscured:old", "mixed": "obscured:other", "not_listed": "session"}
	add := func() (*Service, *fake) {
		s, f := newService()
		if err := f.Store.Add(store.Connection{ID: "c_1", Label: "a", Type: "test", Root: "/srv", Options: old}); err != nil {
			t.Fatal(err)
		}
		return s, f
	}
	stored := func(f *fake) map[string]string {
		t.Helper()
		c, err := f.Store.Connection("c_1")
		if err != nil {
			t.Fatal(err)
		}
		return c.Options
	}

	s, f := add()
	prepare := f.prepare
	var draft store.Connection
	f.prepare = func(c store.Connection) (map[string]string, error) {
		draft = c
		// While the provider signs in, rclone renews something.
		if err := f.Store.SetOption("c_1", "not_listed", "renewed"); err != nil {
			t.Error(err)
		}
		return prepare(c)
	}
	got, err := s.Update(t.Context(), "c_1", wire.ConnectionChange{Options: map[string]string{"user": "you", "pass": secret}})
	if err != nil {
		t.Fatal(err)
	}
	wantCalls(t, f, "validate", "prepare", "invalidate c_1")
	want := map[string]string{"host": "example.org", "user": "you", "pass": "obscured:" + secret, "mixed": "obscured:other", "not_listed": "renewed"}
	if !reflect.DeepEqual(stored(f), want) {
		t.Errorf("stored %q, want %q", stored(f), want)
	}
	if got.ID != "c_1" || got.Root != "/srv" || got.Options["user"].Value != "you" || got.Options["pass"] != (wire.OptionValue{Set: true}) {
		t.Errorf("got %+v", got)
	}
	// A saved password is obscured, and must not be obscured again.
	if want := map[string]string{"host": "example.org", "user": "you", "pass": secret}; !reflect.DeepEqual(draft.Options, want) {
		t.Errorf("prepared %q, want %q", draft.Options, want)
	}

	broken := wire.Errorf(wire.CodeSetupRequired, "x")
	for name, test := range map[string]struct {
		id      string
		options map[string]string
		code    wire.Code
		field   string
	}{
		"another server":     {"c_1", map[string]string{"host": "example.com", "pass": secret}, wire.CodeOptionDenied, "host"},
		"another address":    {"c_1", map[string]string{"url": "https://example.com"}, wire.CodeOptionDenied, "url"},
		"a program":          {"c_1", map[string]string{"command": "id"}, wire.CodeOptionDenied, "command"},
		"an unknown option":  {"c_1", map[string]string{"not_listed": "x"}, wire.CodeOptionInvalid, "not_listed"},
		"an empty password":  {"c_1", map[string]string{"pass": ""}, wire.CodeOptionInvalid, "pass"},
		"nothing":            {"c_1", nil, wire.CodeBadRequest, "options"},
		"this computer":      {"local", map[string]string{"user": "x"}, wire.CodeBadRequest, ""},
		"no such connection": {"c_2", map[string]string{"pass": secret}, wire.CodeNotFound, ""},
		"a sign-in question": {"c_1", map[string]string{"pass": secret}, broken.Code, ""},
	} {
		t.Run(name, func(t *testing.T) {
			s, f := add()
			f.prepare = func(store.Connection) (map[string]string, error) { return nil, broken }
			_, err := s.Update(t.Context(), test.id, wire.ConnectionChange{Options: test.options})
			e := wantCode(t, err, test.code)
			if test.field != "" && (e.Details == nil || e.Details.Field != test.field) {
				t.Errorf("details = %+v, want the field %s", e.Details, test.field)
			}
			if !reflect.DeepEqual(stored(f), old) || slices.Contains(f.calls, "invalidate c_1") {
				t.Errorf("something has changed: %q, calls %q", stored(f), f.calls)
			}
		})
	}
	for _, option := range []struct {
		typ, name string
		who       bool
	}{{"sftp", "user", true}, {"b2", "account", true}, {"azureblob", "account", false}, {"sftp", "host", false}} {
		if saysWho(option.typ, option.name) != option.who {
			t.Errorf("%s of %s: want %v", option.name, option.typ, option.who)
		}
	}
}

func TestDelete(t *testing.T) {
	s, f := newService()
	if err := f.Store.Add(store.Connection{ID: "c_1", Type: "test"}); err != nil {
		t.Fatal(err)
	}

	f.deleteErr = wire.Errorf(wire.CodeStoreSaveFailed, "disk full")
	wantCode(t, s.Delete("c_1", false), wire.CodeStoreSaveFailed)
	if _, err := s.Get("c_1"); err != nil {
		t.Errorf("after a failed delete: %v", err)
	}
	wantCalls(t, f, "delete c_1") // a connection that still exists stays open

	f.calls, f.deleteErr = nil, nil
	if err := s.Delete("c_1", false); err != nil {
		t.Fatal(err)
	}
	wantCalls(t, f, "delete c_1", "invalidate c_1", "forget the trash of c_1")
	_, err := s.Get("c_1")
	wantCode(t, err, wire.CodeNotFound)
	wantCode(t, s.Delete("c_1", false), wire.CodeNotFound)
}

func TestDeleteWithTransfers(t *testing.T) {
	const id = "c_1"
	as := func(state wire.TransferState, source, target string) wire.Transfer {
		return wire.Transfer{ID: "t_1", State: state, Target: &wire.Location{Connection: target},
			Sources: []wire.Location{{Connection: "c_3"}, {Connection: source}}}
	}
	for _, test := range []struct {
		name     string
		transfer wire.Transfer
		inUse    bool
	}{
		{"source", as(wire.TransferActive, id, "c_2"), true},
		{"target", as(wire.TransferActive, "c_2", id), true},
		{"waiting", as(wire.TransferWaiting, id, "c_2"), true},
		{"paused", as(wire.TransferPaused, "c_2", id), true},
		{"a state of a later version", as("resting", id, "c_2"), true},
		{"finished", as(wire.TransferFinished, id, id), false},
		{"cancelled", as(wire.TransferCancelled, id, id), false},
		{"other connections", as(wire.TransferActive, "c_2", wire.LocalID), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, f := newService()
			if err := f.Store.Add(store.Connection{ID: id, Type: "test"}); err != nil {
				t.Fatal(err)
			}
			f.transfers = []wire.Transfer{as(wire.TransferActive, "c_2", "c_2"), test.transfer}
			err := s.Delete(id, false)
			if !test.inUse {
				if err != nil {
					t.Error(err)
				}
				return
			}
			if e := wantCode(t, err, wire.CodeInUse); !strings.Contains(e.Message, "t_1") || e.Details == nil || e.Details.Transfer != "t_1" {
				t.Errorf("the message does not name the transfer: %s", e.Message)
			}
			wantCode(t, s.Delete(id, true), wire.CodeInUse) // force is not meant for this
			wantCalls(t, f)                                 // it is neither deleted nor closed

			// Nobody can cancel a connection that is gone.
			wantCode(t, s.Delete("c_2", false), wire.CodeNotFound)

			f.transfers, f.queueErr = nil, wire.Errorf(wire.CodeInternal, "the database cannot be read")
			wantCode(t, s.Delete(id, false), wire.CodeInternal)
			wantCalls(t, f)
		})
	}
}

// Whoever removes the connection takes away the only way to delete a half-copied file.
func TestDeleteWithAnUnfinishedCopy(t *testing.T) {
	const id = "c_1"
	s, f := newService()
	if err := f.Store.Add(store.Connection{ID: id, Type: "test"}); err != nil {
		t.Fatal(err)
	}
	f.unfinished = map[string]string{id: "Something is half-copied."}
	e := wantCode(t, s.Delete(id, false), wire.CodeInUse)
	if e.Message != "Something is half-copied." {
		t.Errorf("the message is %q", e.Message)
	}
	f.unfinished, f.unfinishedErr = nil, wire.Errorf(wire.CodeInternal, "the database cannot be read")
	wantCode(t, s.Delete(id, false), wire.CodeInternal)
	wantCalls(t, f)

	f.unfinished, f.unfinishedErr = map[string]string{id: "Something is half-copied."}, nil
	if err := s.Delete(id, true); err != nil {
		t.Errorf("with force: %v", err)
	}
	wantCalls(t, f, "delete "+id, "invalidate "+id, "forget the trash of "+id)
}

// Without the connection, nobody can put back what is in the trash.
func TestDeleteWithATrash(t *testing.T) {
	const id = "c_1"
	s, f := newService()
	for _, one := range []string{id, "c_2"} {
		if err := f.Store.Add(store.Connection{ID: one, Type: "test"}); err != nil {
			t.Fatal(err)
		}
	}
	f.inTrash = map[string]int{id: 4711}
	e := wantCode(t, s.Delete(id, false), wire.CodeInUse)
	for _, text := range []string{"4711", "trash"} {
		if !strings.Contains(e.Message, text) {
			t.Errorf("the message has no %q: %s", text, e.Message)
		}
	}
	wantCalls(t, f)
	if err := s.Delete("c_2", false); err != nil {
		t.Errorf("the trash of another connection: %v", err)
	}

	f.calls, f.trashErr = nil, wire.Errorf(wire.CodeInternal, "the database cannot be read")
	f.inTrash = nil
	wantCode(t, s.Delete(id, false), wire.CodeInternal)
	wantCalls(t, f)

	// A connection that is still there must keep its list.
	f.inTrash, f.trashErr = map[string]int{id: 1}, nil
	f.deleteErr = wire.Errorf(wire.CodeStoreSaveFailed, "disk full")
	wantCode(t, s.Delete(id, true), wire.CodeStoreSaveFailed)
	wantCalls(t, f, "delete "+id)

	f.calls, f.deleteErr = nil, nil
	if err := s.Delete(id, true); err != nil {
		t.Errorf("with force: %v", err)
	}
	wantCalls(t, f, "delete "+id, "invalidate "+id, "forget the trash of "+id)

	// The caller has to learn that the list is wrong, and that the connection is gone all the same.
	f.calls, f.trashErr = nil, wire.Errorf(wire.CodeInternal, "disk full")
	if err := f.Store.Add(store.Connection{ID: id, Type: "test"}); err != nil {
		t.Fatal(err)
	}
	if e := wantCode(t, s.Delete(id, true), wire.CodeInternal); !strings.Contains(e.Message, "is deleted") {
		t.Errorf("got %q", e.Message)
	}
	_, err := s.Get(id)
	wantCode(t, err, wire.CodeNotFound)
}

func TestCheckAndFiles(t *testing.T) {
	s, f := newService()
	if err := f.Store.Add(store.Connection{ID: "c_1", Type: "test"}); err != nil {
		t.Fatal(err)
	}
	f.listing = wire.Listing{Entries: []wire.Entry{{Name: "a"}}, Complete: true, Warnings: []string{"slow"}}

	check, err := s.Check(t.Context(), "c_1")
	if err != nil || !check.Complete || !slices.Equal(check.Warnings, []string{"slow"}) {
		t.Errorf("Check() = %+v, %v", check, err)
	}
	files, err := s.Files(t.Context(), "c_1", "sub/deep")
	if err != nil || !reflect.DeepEqual(files, f.listing) {
		t.Errorf("Files() = %+v, %v", files, err)
	}
	wantCalls(t, f, "list c_1:", "list c_1:sub/deep")

	challenge := &wire.Challenge{ID: "x"}
	trust := wire.Errorf(wire.CodeTrustRequired, "unknown server")
	trust.Details = &wire.Details{Challenge: challenge}
	f.listErr = trust
	_, err = s.Check(t.Context(), "c_1")
	if e := wantCode(t, err, wire.CodeTrustRequired); e.Details.Challenge != challenge {
		t.Errorf("details = %+v, want the challenge", e.Details)
	}
}

// Nothing but the id of an existing connection may reach rclone.
func TestFilesRefusesUnknownIDs(t *testing.T) {
	s, f := newService()
	for _, id := range []string{"", "c_unknown", "/etc", ":local", ":sftp,host=example.org", "LOCAL"} {
		_, err := s.Files(t.Context(), id, "")
		wantCode(t, err, wire.CodeNotFound)
		_, err = s.Check(t.Context(), id)
		wantCode(t, err, wire.CodeNotFound)
	}
	wantCalls(t, f)
}

func TestLockedStore(t *testing.T) {
	s, f := newService()
	f.storeErr = wire.Errorf(wire.CodeStoreLocked, "locked")
	_, err := s.List()
	wantCode(t, err, wire.CodeStoreLocked)
	_, err = s.Get("c_1")
	wantCode(t, err, wire.CodeStoreLocked)
	_, err = s.Files(t.Context(), "c_1", "")
	wantCode(t, err, wire.CodeStoreLocked)
	wantCalls(t, f)
}

func TestTrust(t *testing.T) {
	s, f := newService()
	if err := s.Trust(t.Context(), "x", wire.DecisionAccept); err != nil {
		t.Error(err)
	}
	if err := s.Trust(t.Context(), "y", wire.DecisionReplace); err != nil {
		t.Error(err)
	}
	for _, decision := range []string{"", "yes", "Accept"} {
		wantCode(t, s.Trust(t.Context(), "z", decision), wire.CodeBadRequest)
	}
	wantCalls(t, f, "answer x", "answer y replace")
}
