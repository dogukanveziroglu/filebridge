package connection

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// through is a connection that leads through others, which are options and their values.
func through(id, label string, options ...string) store.Connection {
	c := store.Connection{ID: id, Label: label, Type: "test", Options: map[string]string{}}
	for i := 0; i < len(options); i += 2 {
		c.Options[options[i]] = options[i+1]
	}
	return c
}

// addWays saves a server that only leads to others, one behind it, and one behind both.
func addWays(t *testing.T, f *fake) {
	t.Helper()
	gate := through("c_gate", "gate")
	gate.Type = onlyAWay
	if err := errors.Join(
		f.Store.Add(gate),
		f.Store.Add(through("c_second", "second gate", "jump", "c_gate")),
		f.Store.Add(through("c_inner", "inner", "jump", "c_second")),
		f.Store.Add(through("c_other", "other")),
	); err != nil {
		t.Fatal(err)
	}
}

func wantJump(t *testing.T, what string, err error, text string) {
	t.Helper()
	e, ok := errors.AsType[*wire.Error](err)
	if !ok || e.Code != wire.CodeOptionInvalid || e.Details == nil || e.Details.Field != "jump" || !strings.Contains(e.Message, text) {
		t.Errorf("%s: got %v, want %s about the jump with %q", what, err, wire.CodeOptionInvalid, text)
	}
}

func TestWayOfANewConnection(t *testing.T) {
	for name, test := range map[string]struct {
		options []string
		text    string // empty: it is right
	}{
		"no way":              {[]string{"jump", ""}, ""},
		"one server":          {[]string{"jump", "c_gate"}, ""},
		"two servers":         {[]string{"jump", "c_second"}, ""},
		"another proxy":       {[]string{"socks_proxy", "localhost:1080"}, ""},
		"a way with a proxy":  {[]string{"jump", "c_proxied"}, ""},
		"nothing is there":    {[]string{"jump", "c_gone"}, `no connection has the id "c_gone", so nothing can be reached through it; choose the ID of an SSH server`},
		"this computer":       {[]string{"jump", wire.LocalID}, "is no SSH server"},
		"another type":        {[]string{"jump", "c_web"}, `"web", because it is no SSH server; choose a connection of the type test or ssh`},
		"a circle":            {[]string{"jump", "c_a"}, "leads back to itself"},
		"itself":              {[]string{"jump", "c_self"}, "leads back to itself"},
		"a gap further on":    {[]string{"jump", "c_gap"}, `"c_gone"`},
		"together with SOCKS": {[]string{"jump", "c_gate", "socks_proxy", "localhost:1080"}, "leave out socks_proxy"},
		"together with HTTP":  {[]string{"jump", "c_gate", "http_proxy", "http://localhost:1080"}, "leave out http_proxy"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, f := newService()
				addWays(t, f)
				web := through("c_web", "web")
				web.Type = "other"
				if err := errors.Join(
					f.Store.Add(web),
					f.Store.Add(through("c_a", "a", "jump", "c_b")),
					f.Store.Add(through("c_b", "b", "jump", "c_a")),
					f.Store.Add(through("c_self", "self", "jump", "c_self")),
					f.Store.Add(through("c_gap", "gap", "jump", "c_gone")),
					f.Store.Add(through("c_proxied", "proxied", "socks_proxy", "localhost:1080")),
				); err != nil {
					t.Fatal(err)
				}
				asked := false
				p := &fakeSetup{next: make(chan any, 1)}
				p.next <- theEnd
				f.setup = func(c store.Connection, _ bool) (Setup, error) {
					asked, p.options = true, c.Options
					return p, nil
				}
				defer s.CloseDrafts(t.Context())
				c := through("c_new", "new", test.options...)
				before, _ := f.Store.Connections()
				_, created := s.Create(t.Context(), wire.NewConnection{Label: c.Label, Type: c.Type, Options: c.Options})
				_, drafted := s.CreateDraft(t.Context(), wire.NewDraft{Label: c.Label, Type: c.Type, Options: c.Options})
				_, imported := s.AddAll([]store.Connection{c}, nil)
				after, _ := f.Store.Connections()
				if test.text == "" {
					if err := errors.Join(created, drafted, imported); err != nil || len(after) != len(before)+3 {
						t.Errorf("%v; %d connections, before %d", err, len(after), len(before))
					}
					return
				}
				wantJump(t, "create", created, test.text)
				wantJump(t, "draft", drafted, test.text)
				wantJump(t, "import", imported, test.text)
				// To prepare a connection can use up a code.
				if asked || slices.Contains(f.calls, "prepare") || !reflect.DeepEqual(after, before) {
					t.Errorf("the provider was asked: %v, calls %q; stored %+v", asked, f.calls, after)
				}
			})
		})
	}
}

// An import brings the servers in between with it.
func TestImportWithItsWay(t *testing.T) {
	s, f := newService()
	addWays(t, f)
	_, err := s.AddAll([]store.Connection{through("c_1", "1", "jump", "c_2"), through("c_2", "2", "jump", "c_gate")}, nil)
	if err != nil {
		t.Error(err)
	}
	_, err = s.AddAll([]store.Connection{through("c_3", "3", "jump", "c_4"), through("c_4", "4", "jump", "c_3")}, nil)
	wantJump(t, "a circle", err, "leads back to itself")
	if _, err := s.Get("c_3"); wire.CodeOf(err) != wire.CodeNotFound {
		t.Errorf("a part of the circle was saved (%v)", err)
	}
}

// The limit is the one of an import: ten servers on the way to one, however they come.
func TestLongWay(t *testing.T) {
	chain := func(count int) (all []store.Connection) { // the last one has all others on its way
		for n := range count {
			c := through(fmt.Sprintf("c_%d", n), fmt.Sprintf("server %d", n))
			if n > 0 {
				c.Options["jump"] = all[n-1].ID
			}
			all = append(all, c)
		}
		return all
	}
	s, f := newService()
	if err := f.Store.AddAll(chain(maxOnTheWay+1), nil); err != nil { // no new one could be behind the last
		t.Fatal(err)
	}
	create := func(jump int) error {
		_, err := s.Create(t.Context(), wire.NewConnection{Label: "new", Type: "test", Options: map[string]string{"jump": fmt.Sprintf("c_%d", jump)}})
		return err
	}
	if err := create(maxOnTheWay - 1); err != nil {
		t.Errorf("%d servers on the way: %v", maxOnTheWay, err)
	}
	wantJump(t, "one more", create(maxOnTheWay), "there are more than 10 servers on the way")

	s, _ = newService()
	_, err := s.AddAll(chain(maxOnTheWay+2), nil)
	wantJump(t, "an import with one more", err, "there are more than 10 servers on the way")
	if _, err := s.AddAll(chain(maxOnTheWay+1), nil); err != nil {
		t.Errorf("an import with %d servers on the way: %v", maxOnTheWay, err)
	}
}

// Nobody needs a sign-in at a server that cannot be reached.
func TestSignInWithoutItsWay(t *testing.T) {
	s, f := newService()
	if err := f.Store.Add(through("c_1", "1", "jump", "c_gone")); err != nil {
		t.Fatal(err)
	}
	_, err := s.Update(t.Context(), "c_1", wire.ConnectionChange{Options: map[string]string{"pass": secret}, Where: whereIs(s, "c_1")})
	wantJump(t, "a new password", err, "c_gone")
	_, err = s.CreateDraft(t.Context(), wire.NewDraft{Connection: "c_1"})
	wantJump(t, "a new sign-in", err, "c_gone")
	wantCalls(t, f, "validate")
}

// To prepare a connection can take minutes, and somebody can delete the server in between meanwhile.
func TestWayIsDeletedMeanwhile(t *testing.T) {
	draftTest(t, func(t *testing.T, s *Service, f *fake, p *fakeSetup) {
		addWays(t, f)
		prepare := f.prepare
		f.prepare = func(c store.Connection) (map[string]string, error) {
			if err := s.Delete("c_other", false); err != nil {
				t.Error(err)
			}
			return prepare(c)
		}
		options := map[string]string{"jump": "c_other"}
		_, err := s.Create(t.Context(), wire.NewConnection{Label: "x", Type: "test", Options: options})
		wantJump(t, "create", err, "c_other")

		if err := f.Store.Add(through("c_other", "other")); err != nil {
			t.Fatal(err)
		}
		p.options = options
		d, err := s.CreateDraft(t.Context(), wire.NewDraft{Label: "x", Type: "test", Options: options})
		wantState(t, d, err, wire.DraftWorking, 0)
		if err := s.Delete("c_other", false); err != nil {
			t.Fatal(err)
		}
		p.next <- theEnd
		synctest.Wait()
		d, err = s.Draft(d.ID)
		wantState(t, d, err, wire.DraftFailed, 0)
		if d.Error.Code != wire.CodeOptionInvalid || d.Error.Details == nil || d.Error.Details.Field != "jump" {
			t.Errorf("the draft says %+v", d.Error)
		}
		if slices.Contains(f.calls, "add") {
			t.Error("a connection was saved without its way")
		}
	})
}

// watched is a store that calls a function whenever a connection is added or deleted.
type watched struct {
	store.Store
	during func()
}

func (w watched) Add(c store.Connection) error {
	w.during()
	return w.Store.Add(c)
}

func (w watched) AddAll(all []store.Connection, keys []store.TrustedKey) error {
	w.during()
	return w.Store.AddAll(all, keys)
}

func (w watched) Delete(id string) error {
	w.during()
	return w.Store.Delete(id)
}

// Between the look at the way and the change, nobody else may add or delete a connection.
func TestOneChangeAtATime(t *testing.T) {
	s, f := newService()
	changes := 0
	s.store = watched{f.Store, func() {
		changes++
		if s.saving.TryLock() {
			s.saving.Unlock()
			t.Error("somebody else could change the connections meanwhile")
		}
	}}
	made, err := s.Create(t.Context(), wire.NewConnection{Label: "x", Type: "test"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.AddAll([]store.Connection{through("c_1", "1")}, nil)
	if err := errors.Join(err, s.Delete(made.ID, false)); err != nil || changes != 3 {
		t.Errorf("%v after %d changes", err, changes)
	}
}

func TestDependents(t *testing.T) {
	s, f := newService()
	addWays(t, f)
	if err := errors.Join(
		f.Store.Add(through("c_a", "circle a", "jump", "c_b")),
		f.Store.Add(through("c_b", "circle b", "jump", "c_a")),
	); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string][]string{
		"c_gate":   {"c_inner", "c_second"},
		"c_second": {"c_inner"},
		"c_inner":  {},
		"c_other":  {},
		"c_a":      {"c_b"},
		"c_gone":   {},
		"":         {},
	} {
		if got, err := s.Dependents(id); err != nil || !slices.Equal(got, want) {
			t.Errorf("behind %q: %q, %v; want %q", id, got, err, want)
		}
	}
	for id, want := range map[string][]string{
		"c_gate":  nil,
		"c_inner": {"c_second", "c_gate"},
		"c_a":     {"c_b"},
		"c_gone":  nil,
	} {
		if got, err := s.Before(id); err != nil || !slices.Equal(got, want) {
			t.Errorf("before %q: %q, %v; want %q", id, got, err, want)
		}
	}
	f.storeErr = wire.Errorf(wire.CodeStoreLocked, "locked")
	_, err := s.Dependents("c_gate")
	wantCode(t, err, wire.CodeStoreLocked)
	_, err = s.Before("c_inner")
	wantCode(t, err, wire.CodeStoreLocked)
	if s.hasLocal { // which needs no store
		before, err := s.Before(wire.LocalID)
		behind, err2 := s.Dependents(wire.LocalID)
		if err := errors.Join(err, err2); err != nil || len(before)+len(behind) > 0 {
			t.Errorf("this computer: %q before and %q behind it, %v", before, behind, err)
		}
	}
}

// Without a server in between, nobody could reach those behind it.
func TestDeleteAServerInBetween(t *testing.T) {
	s, f := newService()
	addWays(t, f)
	for _, force := range []bool{false, true} {
		e := wantCode(t, s.Delete("c_gate", force), wire.CodeInUse)
		if e.Details == nil || !slices.Equal(e.Details.Connections, []string{"c_inner", "c_second"}) || !strings.Contains(e.Message, `"inner", "second gate"; delete them first`) {
			t.Errorf("got %v with %+v", e, e.Details)
		}
	}
	wantCalls(t, f)
	for _, id := range []string{"c_1", "c_2", "c_3"} {
		if err := f.Store.Add(through(id, id, "jump", "c_inner")); err != nil {
			t.Fatal(err)
		}
	}
	if e := wantCode(t, s.Delete("c_gate", false), wire.CodeInUse); len(e.Details.Connections) != 5 || !strings.Contains(e.Message, `"c_1", "c_2", "c_3" and 2 more;`) {
		t.Errorf("got %v with %+v", e, e.Details)
	}
	for _, id := range []string{"c_1", "c_2", "c_3", "c_inner", "c_second", "c_gate"} {
		if err := s.Delete(id, false); err != nil {
			t.Errorf("%s, through which nothing leads: %v", id, err)
		}
	}
}

// Whoever repairs the sign-in in between has repaired all that is behind it.
func TestNewSignInOfAServerInBetween(t *testing.T) {
	draftTest(t, func(t *testing.T, s *Service, f *fake, p *fakeSetup) {
		addWays(t, f)
		goOn := []string{"replace c_gate", "changed c_inner", "changed c_second", "changed c_gate"}
		if _, err := s.Update(t.Context(), "c_gate", wire.ConnectionChange{Options: map[string]string{"pass": secret}, Where: whereIs(s, "c_gate")}); err != nil {
			t.Fatal(err)
		}
		wantCalls(t, f, append([]string{"validate", "prepare"}, goOn...)...)

		f.calls = nil
		p.next <- theEnd
		d, err := s.CreateDraft(t.Context(), wire.NewDraft{Connection: "c_gate"})
		wantState(t, d, err, wire.DraftDone, 0)
		wantCalls(t, f, goOn...)

		f.calls, f.replaceErr = nil, wire.Errorf(wire.CodeStoreSaveFailed, "disk full")
		_, err = s.Update(t.Context(), "c_gate", wire.ConnectionChange{Options: map[string]string{"pass": secret}, Where: whereIs(s, "c_gate")})
		wantCode(t, err, wire.CodeStoreSaveFailed)
		wantCalls(t, f, "validate", "prepare", "replace c_gate")
	})
}

func TestServerThatOnlyLeadsToOthers(t *testing.T) {
	s, f := newService()
	addWays(t, f)
	for _, path := range []string{"", "home"} {
		_, err := s.Files(t.Context(), "c_gate", path)
		if e := wantCode(t, err, wire.CodeBadRequest); !strings.Contains(e.Message, `"gate" only leads to other servers`) {
			t.Errorf("got %q", e.Message)
		}
	}

	// So a folder where it begins would say nothing, and an import would take it for another server.
	noFolders := func(err error) {
		t.Helper()
		if e := wantCode(t, err, wire.CodeBadRequest); e.Details == nil || e.Details.Field != "root" || !strings.Contains(e.Message, "this connection has no folders") {
			t.Errorf("a new one with a folder: %q, %+v", e.Message, e.Details)
		}
	}
	_, err := s.Create(t.Context(), wire.NewConnection{Label: "new", Type: "ssh", Root: "/srv"})
	noFolders(err)
	_, err = s.CreateDraft(t.Context(), wire.NewDraft{Label: "new", Type: "ssh", Root: "/srv"})
	noFolders(err)
	wantCalls(t, f)
}
