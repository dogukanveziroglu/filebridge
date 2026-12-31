package connection

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"golang.org/x/crypto/ssh"
)

const secret = "hunter2-secret"

// fake is a Runtime, a Catalog and a store in one, so that it can record the order
// of the calls.
type fake struct {
	store.Store
	calls []string

	validateErr error
	storeErr    error  // for reading
	listed      func() // called by Connections at its end, if set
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
	setup         func(c store.Connection, again bool) (Setup, error)
	typed         map[string]string // for the last new sign-in
	replaceErr    error
	keysAt        []store.TrustedKey
	asked         func() // called while the key of a server is read, if set
	uses          map[string]wire.Uses
	forms         atomic.Int32                            // how often somebody has asked for the options of a provider
	look          func(n wire.NewLook) (wire.Look, error) // the answer of TryPassword
	tried         []wire.NewLook
	noSheet       bool   // rclone cannot write down the name of the folder
	taking        string // the transfer that takes every folder away, or fills it if fills is true
	fills         bool
	withoutLinks  func(wire.Location) wire.Location // as in lens.Table
}

func (f *fake) record(call string) { f.calls = append(f.calls, call) }

func (f *fake) Validate(string, map[string]string) error {
	f.record("validate")
	return f.validateErr
}

func (f *fake) Provider(typ string) (wire.Provider, error) {
	f.forms.Add(1)
	if typ == "dropbox" || typ == "pcloud" || typ == "jottacloud" { // where people sign in on a page
		return wire.Provider{Type: typ, Fields: []wire.Field{
			{Name: "hostname", Class: string(policy.Plain)},
			{Name: "username", Class: string(policy.Plain)},
			{Name: "client_credentials", Class: string(policy.Plain)},
			{Name: "client_id", Class: string(policy.Plain)},
			{Name: "client_secret", Class: string(policy.Secret)},
			{Name: "token", Class: string(policy.Secret)},
			{Name: "password", Class: string(policy.Secret)},
		}}, nil
	}
	if typ == "storj" {
		return wire.Provider{Type: typ, Fields: []wire.Field{
			{Name: "provider", Class: string(policy.Plain)},
			{Name: "satellite_address", Class: string(policy.Plain)},
			{Name: "api_key", Class: string(policy.Secret)},
			{Name: "passphrase", Class: string(policy.Secret)},
			{Name: "access_grant", Class: string(policy.Secret)},
		}}, nil
	}
	if typ != "test" && typ != onlyAWay && typ != "mega" { // rclone saves a session there
		return wire.Provider{}, wire.Errorf(wire.CodeNotFound, "no provider %q", typ)
	}
	return wire.Provider{Type: typ, Fields: []wire.Field{
		{Name: "host", Class: string(policy.Plain)},
		{Name: "description", Class: string(policy.Plain)},
		{Name: "user", Class: string(policy.Plain)},
		{Name: "key_file", Class: string(policy.File)},
		{Name: "key_file_pass", Class: string(policy.Secret)},
		{Name: "key_pem", Class: string(policy.Secret)},
		{Name: "key_use_agent", Class: string(policy.Plain)},
		{Name: "pass", Class: string(policy.Secret), Provider: "one"},
		{Name: "pass", Class: string(policy.Secret), Provider: "two"},
		{Name: "url", Class: string(policy.URL)},
		{Name: "unclear", Class: string(policy.URL)},
		{Name: "command", Class: string(policy.Exec)},
		{Name: "jump", Class: string(policy.Through), Accepts: []string{"test", onlyAWay}},
		{Name: "socks_proxy", Class: string(policy.URL)},
		{Name: "http_proxy", Class: string(policy.URL)},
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

// fakeRuntime is the Runtime of a fake. Its Edit is not the one of the store.
type fakeRuntime struct{ *fake }

func (f fakeRuntime) Edit(id string, keys []store.TrustedKey, change func(*store.Connection) error) error {
	f.record("replace " + id)
	if f.replaceErr != nil {
		return f.replaceErr
	}
	return f.Store.Edit(id, keys, change)
}

func (f *fake) KeysAt(_ context.Context, _ store.Connection, options map[string]string) []store.TrustedKey {
	f.record("read the key of " + options["host"])
	if f.asked != nil {
		f.asked()
	}
	return f.keysAt
}

func (f *fake) KeysAdded(addresses []string) { f.record("keys of " + strings.Join(addresses, ", ")) }

func (f *fake) NewSetup(_ context.Context, c store.Connection) (Setup, error) {
	return f.setup(c, false)
}

func (f *fake) SetupAgain(_ context.Context, c store.Connection, typed map[string]string) (Setup, error) {
	f.typed = typed
	return f.setup(c, true)
}

func (f *fake) TakeBack(string) error { return nil }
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
	all, err := f.Store.Connections()
	if f.listed != nil {
		f.listed()
	}
	return all, err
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

func (f *fake) Lenses() *lens.Table {
	table := lens.New(f, func(store.Connection) {})
	table.WithoutLinks = f.withoutLinks
	return table
}

func (f *fake) TryPassword(_ context.Context, n wire.NewLook) (wire.Look, error) {
	f.tried = append(f.tried, n)
	return f.look(n)
}

func (f *fake) Encryption(context.Context, string) (wire.LookState, error) { return "", nil }

const hidden = "obscured:"

func (f *fake) Recovery(c store.Connection) (wire.Recovery, error) {
	plain := func(name string) string { return strings.TrimPrefix(c.Options[name], hidden) }
	recovery := wire.Recovery{Password: plain("password"), Password2: plain("password2")}
	if f.noSheet {
		return recovery, wire.Errorf(wire.CodeBadRequest, "rename it first")
	}
	if recovery.Sheet = "the sheet of " + c.Label; !c.Settled {
		recovery.Sheet += ", not tried yet"
	}
	return recovery, nil
}

func (f *fake) Obscure(_ string, typed map[string]string) (map[string]string, error) {
	saved := maps.Clone(typed)
	for _, name := range []string{"password", "password2"} {
		if saved[name] != "" {
			saved[name] = hidden + saved[name]
		}
	}
	return saved, nil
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

func (q fakeQueue) Uses(_ context.Context, id string) (wire.Uses, error) {
	return q.uses[id], q.queueErr
}

func (q fakeQueue) Takes(_ context.Context, folders []wire.Location, orFills bool) (string, wire.Location, error) {
	if q.taking != "" {
		q.record("takes")
	}
	if q.fills && !orFills {
		return "", wire.Location{}, q.queueErr
	}
	return q.taking, folders[0], q.queueErr
}

func (q fakeQueue) Changed(id string, behind ...string) {
	q.record(strings.Join(append([]string{"changed", id}, behind...), " "))
}

func (q fakeQueue) ForgetTrash(_ context.Context, id string) error {
	q.record("forget the trash of " + id)
	return q.trashErr
}

// newService returns a service on a fake whose Prepare obscures the password. The
// built-in connection has one root folder on every system, so that the tests are the same.
func newService() (*Service, *fake) {
	f := &fake{Store: store.NewMemory()}
	f.prepare = func(draft store.Connection) (map[string]string, error) {
		options := maps.Clone(draft.Options)
		if options["pass"] != "" {
			options["pass"] = "obscured:" + options["pass"]
		}
		return options, nil
	}
	s := New(f, fakeRuntime{f}, f, fakeQueue{f})
	s.HasDrives = false
	return s, f
}

// whereIs returns what a client has seen of a connection, and needs to change a secret.
func whereIs(s *Service, id string) string {
	c, _ := s.Get(id)
	return c.Where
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
	if err != nil || got.Recovery != nil || !reflect.DeepEqual(again, got.Connection) {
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
			if !reflect.DeepEqual(got, wire.Created{}) {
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
		"jump":       "c_gate",
		"pass":       secret,
		"command":    "echo " + secret,
		"mixed":      secret,
		"not_listed": secret,
		"url":        "https://me:" + secret + "@example.org/dav",
		"unclear":    "https://me:" + secret + "/more@example.org/dav",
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
		"jump":       {Value: "c_gate"},
		"pass":       {Set: true},
		"command":    {Set: true},
		"mixed":      {Set: true},
		"not_listed": {Set: true},
		"unclear":    {Set: true},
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
		t.Skip("no folder has such a path here")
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

func TestFolderInTheBuiltInConnection(t *testing.T) {
	const none = "-"
	for folder, want := range map[string][2]string{ // with a root folder, and with drives
		"/home/me":             {"home/me", none},
		`C:\Users\me`:          {none, "C:/Users/me"},
		`c:\Users\me`:          {none, "C:/Users/me"},
		`C:/Users/me/`:         {none, "C:/Users/me"},
		`\\?\C:\Users\me`:      {none, "C:/Users/me"},
		`//?/D:/a`:             {"/?/D:/a", "D:/a"},
		`D:\`:                  {none, "D:"},
		"D:":                   {none, "D:"},
		"/C:/Users/me":         {"C:/Users/me", "C:/Users/me"},
		`\\server\homes\me`:    {none, none}, // which no drive has
		`//server/homes/me`:    {"/server/homes/me", none},
		`\\?\UNC\server\homes`: {none, none},
		"Users/me":             {none, none},
		"C:Users":              {none, none},
		"":                     {none, none},
	} {
		for i, hasDrives := range []bool{false, true} {
			got, ok := names.InBuiltIn(folder, hasDrives)
			if !ok {
				got = none
			}
			if got != want[i] {
				t.Errorf("%q, with drives %v: got %q, want %q", folder, hasDrives, got, want[i])
			}
		}
	}
}

func TestBuiltInConnectionWithDrives(t *testing.T) {
	s, f := newService()
	s.HasDrives = true
	if got, err := s.Get(wire.LocalID); err != nil || got.Root != "" || !got.BuiltIn {
		t.Errorf("got %+v, %v", got, err)
	}
	if list, err := s.List(); err != nil || len(list) != 1 || list[0].ID != wire.LocalID {
		t.Errorf("List() = %v, %v", list, err)
	}
	if _, err := s.Files(t.Context(), wire.LocalID, "C:/Users"); err != nil {
		t.Error(err)
	}
	wantCalls(t, f, "list local:C:/Users")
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
	got, err := s.Update(t.Context(), "c_1", wire.ConnectionChange{Options: map[string]string{"user": "you", "pass": secret}, Where: whereIs(s, "c_1")})
	if err != nil {
		t.Fatal(err)
	}
	wantCalls(t, f, "validate", "prepare", "replace c_1", "changed c_1") // the transfers that wait go on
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
		"another server":     {"c_1", map[string]string{"host": "example.com", "pass": secret}, wire.CodeSecretsRequired, ""}, // mixed is a secret too
		"another address":    {"c_1", map[string]string{"url": "https://example.com"}, wire.CodeSecretsRequired, ""},
		"another way":        {"c_1", map[string]string{"jump": "c_2"}, wire.CodeOptionDenied, "jump"},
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
			_, err := s.Update(t.Context(), test.id, wire.ConnectionChange{Options: test.options, Where: whereIs(s, "c_1")})
			e := wantCode(t, err, test.code)
			if name == "a sign-in question" && !strings.Contains(e.Message, "POST /v1/drafts") {
				t.Errorf("the text does not say how the new value gets there: %s", e.Message)
			}
			if test.field != "" && (e.Details == nil || e.Details.Field != test.field) {
				t.Errorf("details = %+v, want the field %s", e.Details, test.field)
			}
			if !reflect.DeepEqual(stored(f), old) || slices.Contains(f.calls, "replace c_1") {
				t.Errorf("something has changed: %q, calls %q", stored(f), f.calls)
			}
		})
	}
	// A client id can be another one, but only together with a new sign-in.
	if err := f.Store.Add(store.Connection{ID: "c_2", Label: "b", Type: "dropbox", Options: map[string]string{"client_id": "old"}}); err != nil {
		t.Fatal(err)
	}
	_, err = s.Update(t.Context(), "c_2", wire.ConnectionChange{Options: map[string]string{"client_id": "new"}})
	if e := wantCode(t, err, wire.CodeSetupRequired); !strings.Contains(e.Message, "POST /v1/drafts") || e.Details == nil || e.Details.Field != "client_id" {
		t.Errorf("the text does not say how another client id gets there: %s, %+v", e.Message, e.Details)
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

// rclone does not read the key file of a connection that takes its key from the SSH agent, so a passphrase alone would change
// nothing. And a wrong one would end the use of the agent for nothing: nobody can turn that on again.
func TestPassphraseEndsTheUseOfTheAgent(t *testing.T) {
	folder := t.TempDir()
	t.Setenv("HOME", folder)
	t.Setenv("USERPROFILE", folder)
	t.Setenv("FILEBRIDGE_TEST_KEYS", folder)
	key, open, broken := filepath.Join(folder, "id"), filepath.Join(folder, "open"), filepath.Join(folder, "broken")
	private, public := newKey(t, secret)
	without, _ := newKey(t, "")
	both, openssl := filepath.Join(folder, "both"), filepath.Join(folder, "openssl")
	putty, cipher := filepath.Join(folder, "putty"), filepath.Join(folder, "cipher")
	for path, content := range map[string]string{
		key: private, key + ".pub": public, open: without, broken: "nonsense",
		putty: "PuTTY-User-Key-File-3: ssh-ed25519\nEncryption: aes256-cbc\n", cipher: otherCipher(t, secret),
		both: public + private, openssl: "-----BEGIN ENCRYPTED PRIVATE KEY-----\naGVsbG8=\n-----END ENCRYPTED PRIVATE KEY-----\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const file, pem, agent, pass, wrong = "key_file", "key_pem", "key_use_agent", "key_file_pass", "hunter2-secert"
	inOneLine := strings.ReplaceAll(private, "\n", `\n`) // as rclone writes it
	openLine := strings.ReplaceAll(without, "\n", `\n`)
	const doesNotOpen = "this passphrase does not open the key"
	for name, test := range map[string]struct {
		saved, change map[string]string
		agent         string // afterwards
		refused       string // a part of the reason
	}{
		"the agent and a key file":       {map[string]string{file: key, agent: "true"}, map[string]string{pass: secret}, "false", ""},
		"a key file somewhere at home":   {map[string]string{file: "~/id", agent: "true"}, map[string]string{pass: secret}, "false", ""},
		"a key file and a variable":      {map[string]string{file: "$FILEBRIDGE_TEST_KEYS/id", agent: "true"}, map[string]string{pass: secret}, "false", ""},
		"a key file and no agent":        {map[string]string{file: key}, map[string]string{pass: secret}, "", ""},
		"a key among the options":        {map[string]string{pem: inOneLine, agent: "true"}, map[string]string{pass: secret}, "true", ""},
		"another user name":              {map[string]string{file: key, agent: "true"}, map[string]string{"user": "you"}, "true", ""},
		"the agent alone":                {map[string]string{agent: "true"}, map[string]string{pass: secret}, "true", "names no key file"},
		"neither a key nor the agent":    {map[string]string{"pass": "x"}, map[string]string{pass: secret}, "", "names no key file"},
		"the key file is not there":      {map[string]string{file: key + "2", agent: "true"}, map[string]string{pass: secret}, "true", "is not there"},
		"not there and no agent":         {map[string]string{file: "~/id2"}, map[string]string{pass: secret}, "", "is not there"},
		"the key file is a folder":       {map[string]string{file: folder, agent: "true"}, map[string]string{pass: secret}, "true", "cannot read the key file"},
		"only the public half is named":  {map[string]string{file: key + ".pub", agent: "true"}, map[string]string{pass: secret}, "true", "public half"},
		"only the public half was named": {map[string]string{file: key + ".pub"}, map[string]string{pass: secret}, "", "public half"},
		"mistyped, with the agent":       {map[string]string{file: key, agent: "true"}, map[string]string{pass: wrong}, "true", doesNotOpen},
		"mistyped, without the agent":    {map[string]string{file: "~/id"}, map[string]string{pass: wrong}, "", doesNotOpen},
		"mistyped, among the options":    {map[string]string{pem: inOneLine}, map[string]string{pass: wrong}, "", doesNotOpen},
		"a key without a passphrase":     {map[string]string{file: open}, map[string]string{pass: secret}, "", "needs no passphrase"},
		"no key and an empty value":      {map[string]string{agent: "true"}, map[string]string{pass: ""}, "true", "names no key file"},
		"an empty one for a locked key":  {map[string]string{file: key, pass: "old"}, map[string]string{pass: ""}, "", "the key of this connection has a passphrase"},
		"both halves in one file":        {map[string]string{file: both}, map[string]string{pass: secret}, "", ""},
		"a form that rclone cannot read": {map[string]string{file: openssl}, map[string]string{pass: secret}, "", "ssh-keygen -p -f FILE"},
		"a cipher that rclone lacks":     {map[string]string{file: cipher}, map[string]string{pass: secret}, "", "ssh-keygen -p -f FILE"},
		"a key of PuTTY":                 {map[string]string{file: putty}, map[string]string{pass: secret}, "", "is in the form of PuTTY. " + FromPuTTY(runtime.GOOS)},
		"no key at all":                  {map[string]string{file: broken}, map[string]string{pass: secret}, "", "in a form that cannot be used here"},
	} {
		t.Run(name, func(t *testing.T) {
			s, f := newService()
			if err := f.Store.Add(store.Connection{ID: "c_1", Label: "a", Type: "test", Options: test.saved}); err != nil {
				t.Fatal(err)
			}
			f.setup = func(store.Connection, bool) (Setup, error) {
				return nil, wire.Errorf(wire.CodeBadRequest, "it is asked")
			}
			_, draftErr := s.CreateDraft(t.Context(), wire.NewDraft{Connection: "c_1", Options: test.change, Where: whereIs(s, "c_1")})
			_, err := s.Update(t.Context(), "c_1", wire.ConnectionChange{Options: test.change, Where: whereIs(s, "c_1")})
			if test.refused == "" {
				if err != nil {
					t.Fatal(err)
				}
				wantCode(t, draftErr, wire.CodeBadRequest)
			} else {
				for _, err := range []error{err, draftErr} {
					if e := wantCode(t, err, wire.CodeOptionInvalid); !strings.Contains(e.Message, test.refused) || e.Details == nil || e.Details.Field != pass {
						t.Errorf("%s, %+v", e.Message, e.Details)
					}
				}
			}
			c, _ := f.Store.Connection("c_1")
			if c.Options[agent] != test.agent || test.refused != "" && c.Options[pass] != test.saved[pass] || test.refused == "" && (c.Options[pass] == "") != (test.change[pass] == "") {
				t.Errorf("stored %q", c.Options)
			}
		})
	}

	// rclone refuses a passphrase for a key that has none. So the old one goes with the old key, and also if somebody has taken it
	// off the key file.
	for name, test := range map[string]struct {
		saved, change map[string]string
		pass, agent   string // afterwards
	}{
		"a new key without one":           {map[string]string{pem: inOneLine, pass: "old"}, map[string]string{pem: openLine}, "", ""},
		"a new key, and one for nothing":  {map[string]string{pem: inOneLine, pass: "old"}, map[string]string{pem: openLine, pass: secret}, "", ""},
		"a new key with the same one":     {map[string]string{pem: "x", pass: "old"}, map[string]string{pem: inOneLine}, "old", ""},
		"a new key with another one":      {map[string]string{pem: "x", pass: "old"}, map[string]string{pem: inOneLine, pass: secret}, secret, ""},
		"another password":                {map[string]string{pem: openLine, pass: "old"}, map[string]string{"pass": secret}, "old", ""},
		"taken off the file":              {map[string]string{file: open, pass: "old"}, map[string]string{pass: ""}, "", ""},
		"taken off, and something typed":  {map[string]string{file: open, pass: "old"}, map[string]string{pass: secret}, "", ""},
		"taken off, but the agent has it": {map[string]string{file: open, pass: "old", agent: "true"}, map[string]string{pass: ""}, "", "false"},
		"taken off a key in the options":  {map[string]string{pem: openLine, pass: "old", agent: "true"}, map[string]string{pass: ""}, "", "true"},
	} {
		t.Run(name, func(t *testing.T) {
			s, f := newService()
			if err := f.Store.Add(store.Connection{ID: "c_1", Label: "a", Type: "test", Options: maps.Clone(test.saved)}); err != nil {
				t.Fatal(err)
			}
			var draft store.Connection
			prepare := f.prepare
			f.prepare = func(c store.Connection) (map[string]string, error) { draft = c; return prepare(c) }
			if _, err := s.Update(t.Context(), "c_1", wire.ConnectionChange{Options: test.change, Where: whereIs(s, "c_1")}); err != nil {
				t.Fatal(err)
			}
			c, _ := f.Store.Connection("c_1")
			if c.Options[pass] != test.pass || c.Options[agent] != test.agent || test.change[pem] != "" && c.Options[pem] != test.change[pem] {
				t.Errorf("stored %q", c.Options)
			}
			if draft.Options[pass] == "old" {
				t.Error("a saved passphrase was obscured once more")
			}
		})
	}
}

// newKey returns both halves of an SSH key as they stand in their files. The passphrase is in the old form: the one of today takes
// long on purpose.
// otherCipher returns a key as from "ssh-keygen -Z aes256-gcm@openssh.com". Only its beginning is right.
func otherCipher(t *testing.T, passphrase string) string {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKeyWithPassphrase(key, "", []byte(passphrase))
	if err != nil {
		t.Fatal(err)
	}
	block.Bytes = bytes.Replace(block.Bytes, []byte("aes256-ctr"), []byte("aes256-gcm"), 1)
	return string(pem.EncodeToMemory(block))
}

func newKey(t *testing.T, passphrase string) (private, public string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	block := &pem.Block{Type: "EC PRIVATE KEY", Bytes: der}
	if passphrase != "" {
		block, err = x509.EncryptPEMBlock(rand.Reader, block.Type, der, []byte(passphrase), x509.PEMCipherAES256)
	}
	if err != nil {
		t.Fatal(err)
	}
	other, err := ssh.NewPublicKey(key.Public())
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(block)), string(ssh.MarshalAuthorizedKey(other))
}

// The key file can lie on a disk in a network that is gone.
func TestKeyFileThatDoesNotAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := newService()
		answer := make(chan struct{})
		defer close(answer)
		s.readKey = func(string) ([]byte, error) { <-answer; return nil, nil }
		saved := map[string]string{"key_file": "/net/id", "key_use_agent": "true"}
		if err := f.Store.Add(store.Connection{ID: "c_1", Label: "a", Type: "test", Options: saved}); err != nil {
			t.Fatal(err)
		}
		typed := map[string]string{"key_file_pass": secret}
		_, err := s.Update(t.Context(), "c_1", wire.ConnectionChange{Options: typed, Where: whereIs(s, "c_1")})
		_, draftErr := s.CreateDraft(t.Context(), wire.NewDraft{Connection: "c_1", Options: typed, Where: whereIs(s, "c_1")})
		for _, err := range []error{err, draftErr} {
			if e := wantCode(t, err, wire.CodeRemoteTimeout); !strings.Contains(e.Message, "/net/id") {
				t.Errorf("%v does not name the file", err)
			}
		}
		if c, _ := f.Store.Connection("c_1"); !maps.Equal(c.Options, saved) {
			t.Errorf("stored %q", c.Options)
		}
	})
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

// Only where a move is a copy of every file, a client asks how many there are.
func TestCounts(t *testing.T) {
	s, f := newService()
	for _, typ := range []string{"s3", "sftp", "crypt", "b2"} {
		if err := f.Store.Add(store.Connection{ID: "c_" + typ, Type: typ}); err != nil {
			t.Fatal(err)
		}
	}
	all, err := s.List()
	if err != nil || len(all) != 5 {
		t.Fatalf("List() = %+v, %v", all, err)
	}
	for _, c := range all {
		one, err := s.Get(c.ID)
		if want := c.Type == "s3"; err != nil || c.Counts != want || one.Counts != want {
			t.Errorf("%s: got %t and %t, %v, want %t", c.ID, c.Counts, one.Counts, err, want)
		}
	}
}

// A client offers a link only where the engine can make one.
func TestCan(t *testing.T) {
	s, f := newService()
	for id, c := range map[string]store.Connection{
		"c_key":     {Type: "s3", Options: map[string]string{"access_key_id": "tester", "secret_access_key": "tester"}},
		"c_public":  {Type: "s3", Options: map[string]string{"provider": "AWS"}},
		"c_wrapper": {Type: "crypt", Options: map[string]string{"remote": "c_key:"}},
		"c_sftp":    {Type: "sftp"},
	} {
		c.ID = id
		if err := f.Store.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	all, err := s.List()
	if err != nil || len(all) != 5 {
		t.Fatalf("List() = %+v, %v", all, err)
	}
	for _, c := range all {
		if want := c.ID == "c_key"; c.Can == nil || slices.Contains(c.Can, wire.CanLinks) != want {
			t.Errorf("%s can do %q", c.ID, c.Can)
		}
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
	_, err = s.Update(t.Context(), "c_1", wire.ConnectionChange{Label: new("x")})
	wantCode(t, err, wire.CodeStoreLocked)
	_, err = s.Copy(t.Context(), "c_1", wire.NewCopy{Label: "x"})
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
