package links

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// address is that of every link here. It must be in no file and in no error.
const address = "https://store.example/bucket/a.txt?X-Amz-Signature=5ec7e7"

// service answers like S3. during is called while it makes a link.
type service struct {
	offer    wire.LinkOffer
	offerErr error
	made     func(n wire.NewLink) (wire.SharedLink, error)
	during   func()
	asked    []wire.NewLink
}

func (s *service) Offer(context.Context, wire.Location, wire.EntryKind) (wire.LinkOffer, error) {
	return s.offer, s.offerErr
}

func (s *service) Make(_ context.Context, _ wire.Location, n wire.NewLink) (wire.SharedLink, error) {
	s.asked = append(s.asked, n)
	if s.during != nil {
		s.during()
	}
	if s.made != nil {
		return s.made(n)
	}
	return wire.SharedLink{Address: address, Ends: new(n.Ends.Truncate(time.Second))}, nil
}

type fixture struct {
	*Service
	service *service
	dir     string
	db      *state.DB
	saving  guard
}

// guard calls a function whenever somebody takes it.
type guard struct {
	sync.Mutex
	taken func()
}

func (g *guard) Lock() {
	g.Mutex.Lock()
	if g.taken != nil {
		g.taken()
	}
}

func open(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{dir: t.TempDir(), service: &service{offer: wire.LinkOffer{Opens: []string{wire.OpensAnyone}, MustEnd: true, Longest: 7 * 24 * 3600}}}
	f.start(t)
	return f
}

// start opens the list as the next engine does.
func (f *fixture) start(t *testing.T) {
	t.Helper()
	var err error
	if f.db, err = state.Open(f.dir); err != nil {
		t.Fatal(err)
	}
	db := f.db // and not the one of the engine after this one
	t.Cleanup(func() { db.Close() })
	if f.Service, err = Open(f.db, f.service, &f.saving); err != nil {
		t.Fatal(err)
	}
}

func at(path string) wire.Location { return wire.Location{Connection: "c_1", Path: path} }

func wish(length time.Duration) wire.NewLink {
	return wire.NewLink{Kind: wire.File, Opens: wire.OpensAnyone, Ends: new(time.Now().Add(length))}
}

func (f *fixture) make(t *testing.T, at wire.Location, length time.Duration) wire.SharedLink {
	t.Helper()
	made, err := f.Make(t.Context(), at, wish(length))
	if err != nil {
		t.Fatal(err)
	}
	return made
}

// paths are those of the list, the newest link first.
func (f *fixture) paths(t *testing.T, connection, path *string) string {
	t.Helper()
	all, err := f.List(t.Context(), connection, path)
	if err != nil {
		t.Fatal(err)
	}
	paths := make([]string, len(all))
	for i, l := range all {
		paths[i] = l.Path
	}
	return strings.Join(paths, " ")
}

func (f *fixture) wantNoAddress(t *testing.T) {
	t.Helper()
	files, err := os.ReadDir(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if data, err := os.ReadFile(filepath.Join(f.dir, file.Name())); err != nil || strings.Contains(string(data), "5ec7e7") {
			t.Errorf("%s has the address of a link: %v", file.Name(), err)
		}
	}
}

func TestMake(t *testing.T) {
	f := open(t)
	f.service.during = func() {
		if got := f.paths(t, nil, nil); got != "" {
			t.Errorf("before anybody has the address, the list has %s", got)
		}
		if rows := f.rows(t); rows != 1 {
			t.Errorf("while the service is asked, the table has %d rows", rows)
		}
	}
	made := f.make(t, at("docs/Ağrı Dağı.pdf"), time.Hour)
	if made.Address != address || !strings.HasPrefix(made.ID, "l_") || made.Path != "docs/Ağrı Dağı.pdf" || made.Opens != wire.OpensAnyone {
		t.Errorf("got %+v", made)
	}
	found, err := f.At(t.Context(), at("docs/Ağrı Dağı.pdf"), wire.File)
	if err != nil || len(found.Links) != 1 || found.Links[0].ID != made.ID || !found.Links[0].Ends.Equal(*made.Ends) || found.Links[0].Address != "" || found.Known {
		t.Errorf("got %+v, %v", found, err)
	}
	all, err := f.List(t.Context(), nil, nil)
	if err != nil || len(all) != 1 || all[0].ID != made.ID || all[0].Connection != "c_1" || all[0].Kind != wire.File || all[0].Removable || time.Since(all[0].CreatedAt) > time.Minute {
		t.Errorf("got %+v, %v", all, err)
	}
	f.wantNoAddress(t)
}

func (f *fixture) rows(t *testing.T) (n int) {
	t.Helper()
	if err := f.db.Read(t.Context(), func(tx *sql.Tx) error { return tx.QueryRow("SELECT count(*) FROM links").Scan(&n) }); err != nil {
		t.Fatal(err)
	}
	return n
}

// Nobody may get an address that is not on the list, or that is less safe than it was asked for. Nothing is left of such a try.
func TestMakeFails(t *testing.T) {
	for name, test := range map[string]struct {
		prepare func(f *fixture, cancel func())
		code    wire.Code
	}{
		"the service refuses": {func(f *fixture, _ func()) {
			f.service.made = func(wire.NewLink) (wire.SharedLink, error) {
				return wire.SharedLink{}, wire.Errorf(wire.CodeRemoteDenied, "no")
			}
		}, wire.CodeRemoteDenied},
		"it has no end": {func(f *fixture, _ func()) {
			f.service.made = func(wire.NewLink) (wire.SharedLink, error) { return wire.SharedLink{Address: address}, nil }
		}, wire.CodeNotSupported},
		"it ends later": {func(f *fixture, _ func()) {
			f.service.made = func(n wire.NewLink) (wire.SharedLink, error) {
				return wire.SharedLink{Address: address, Ends: new(n.Ends.Add(time.Second))}, nil
			}
		}, wire.CodeNotSupported},
		"it has ended since": {func(f *fixture, _ func()) { // the service was slow, and the link was short
			f.service.made = func(wire.NewLink) (wire.SharedLink, error) {
				return wire.SharedLink{Address: address, Ends: new(time.Now().Add(-time.Second))}, nil
			}
		}, wire.CodeBadRequest},
		"the connection is removed": {func(f *fixture, _ func()) {
			f.service.during = func() {
				if err := f.Forget("c_1"); err != nil {
					panic(err)
				}
			}
		}, wire.CodeNotFound},
		"the client has gone": {func(f *fixture, cancel func()) { f.service.during = cancel }, wire.CodeInternal},
		"the database is full": {func(f *fixture, _ func()) {
			f.service.during = func() {
				if err := f.write("CREATE TRIGGER full BEFORE UPDATE ON links BEGIN SELECT raise(ABORT, 'full'); END"); err != nil {
					panic(err)
				}
			}
		}, wire.CodeInternal},
	} {
		t.Run(name, func(t *testing.T) {
			f := open(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			test.prepare(f, cancel)
			made, err := f.Make(ctx, at("a.txt"), wish(time.Hour))
			if err == nil || wire.CodeOf(err) != test.code || made.Address != "" || strings.Contains(fmt.Sprint(err), address) {
				t.Errorf("got %+v, %v", made, err)
			}
			if len(f.service.asked) != 1 || f.rows(t) != 0 {
				t.Errorf("the service was asked %d times, and %d rows are left", len(f.service.asked), f.rows(t))
			}
		})
	}
}

func TestMakeRefuses(t *testing.T) {
	refused := &wire.ErrorPayload{Code: wire.CodeNotSupported, Message: "no links to folders"}
	for name, test := range map[string]struct {
		change      func(o *wire.LinkOffer, n *wire.NewLink)
		code        wire.Code
		field, text string
	}{
		"what the service cannot do": {func(o *wire.LinkOffer, _ *wire.NewLink) { o.Refused = refused }, wire.CodeNotSupported, "", "no links to folders"},
		"nobody says for whom":       {func(_ *wire.LinkOffer, n *wire.NewLink) { n.Opens = "" }, wire.CodeBadRequest, "opens", "anyone"},
		"for others":                 {func(_ *wire.LinkOffer, n *wire.NewLink) { n.Opens = "company" }, wire.CodeBadRequest, "opens", "anyone"},
		"without an end":             {func(_ *wire.LinkOffer, n *wire.NewLink) { n.Ends = nil }, wire.CodeNotSupported, "ends", "has to have an end"},
		"in the past":                {func(_ *wire.LinkOffer, n *wire.NewLink) { n.Ends = new(time.Now().Add(-time.Second)) }, wire.CodeBadRequest, "ends", "a later time"},
		"30 days":                    {func(_ *wire.LinkOffer, n *wire.NewLink) { n.Ends = new(time.Now().Add(720 * time.Hour)) }, wire.CodeNotSupported, "ends", "at most 7 days"},
		"longer than the key lives": {func(o *wire.LinkOffer, n *wire.NewLink) {
			o.Longest, n.Ends = 3*3600+5, new(time.Now().Add(4*time.Hour))
		}, wire.CodeNotSupported, "ends", "at most 3 hours"},
		"the key is nearly over": {func(o *wire.LinkOffer, _ *wire.NewLink) { o.Longest = 1 }, wire.CodeNotSupported, "ends", "at most a minute or two"},
	} {
		f := open(t)
		n := wish(time.Hour)
		test.change(&f.service.offer, &n)
		_, err := f.Make(t.Context(), at("a.txt"), n)
		e, ok := errors.AsType[*wire.Error](err)
		if !ok || e.Code != test.code || !strings.Contains(e.Message, test.text) || (test.field != "") != (e.Details != nil) || e.Details != nil && e.Details.Field != test.field {
			t.Errorf("%s: got %v, want %s about %q", name, err, test.code, test.field)
		}
		if len(f.service.asked) > 0 || f.rows(t) > 0 {
			t.Errorf("%s: the service was asked for a link", name)
		}
	}
	f := open(t)
	f.service.offerErr = wire.Errorf(wire.CodePathNotFound, "there is no file")
	if _, err := f.Make(t.Context(), at("a.txt"), wish(time.Hour)); wire.CodeOf(err) != wire.CodePathNotFound || len(f.service.asked) > 0 {
		t.Errorf("without a file: got %v", err)
	}
	if _, err := f.At(t.Context(), at("a.txt"), wire.File); wire.CodeOf(err) != wire.CodePathNotFound {
		t.Errorf("without a file: got %v", err)
	}
}

// The clock of a browser on another computer is a few minutes wrong, and 7 days are 7 days all the same.
func TestMakeWithAnotherClock(t *testing.T) {
	f := open(t)
	longest := 7 * 24 * time.Hour
	made := f.make(t, at("a.txt"), longest+5*time.Minute)
	if asked := f.service.asked[0].Ends; asked.After(time.Now().Add(longest)) || made.Ends.Before(time.Now().Add(longest-time.Minute)) {
		t.Errorf("the service was asked for %v, and the link ends %v", asked, made.Ends)
	}
}

// Before a connection is led somewhere else, somebody counts its links. One that is just being made is one of them, and none begins between
// the look and the change: its address could lead to the old place.
func TestCount(t *testing.T) {
	f := open(t)
	wantCount := func(when, connection string, want int) {
		t.Helper()
		if n, err := f.Count(t.Context(), connection); err != nil || n != want {
			t.Errorf("%s: %s has %d links, %v; want %d", when, connection, n, err, want)
		}
	}
	taken := 0
	f.saving.taken = func() {
		taken++
		wantCount("before it has begun", "c_1", 0)
	}
	f.service.during = func() {
		wantCount("while it is made", "c_1", 1)
		wantCount("while it is made", "c_2", 0)
		if !f.saving.TryLock() {
			t.Fatal("nobody can change a connection while a service is asked")
		}
		f.saving.Unlock()
	}
	f.service.made = func(wire.NewLink) (wire.SharedLink, error) {
		return wire.SharedLink{}, wire.Errorf(wire.CodeRemoteDenied, "no")
	}
	if _, err := f.Make(t.Context(), at("a.txt"), wish(time.Hour)); err == nil {
		t.Error("the service has refused it")
	}
	wantCount("after a refusal", "c_1", 0)
	f.service.made = nil
	f.make(t, at("a.txt"), time.Hour)
	wantCount("somebody has it", "c_1", 1)
	if err := f.write("UPDATE links SET ends = ?", time.Now().Add(-time.Second).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	wantCount("after its end", "c_1", 0)
	if taken != 2 {
		t.Errorf("two links have waited %d times", taken)
	}
}

// An engine is killed while the service makes a link, or after the address was given away.
func TestAfterTheEndOfTheEngine(t *testing.T) {
	f := open(t)
	f.make(t, at("given.txt"), time.Hour)
	f.service.during = func() {
		// What the next engine finds in the files as they are now.
		next := &fixture{dir: t.TempDir(), service: f.service}
		for _, name := range []string{"state.db", "state.db-wal"} {
			if data, err := os.ReadFile(filepath.Join(f.dir, name)); err != nil {
				t.Error(err)
			} else if err := os.WriteFile(filepath.Join(next.dir, name), data, 0o600); err != nil {
				t.Error(err)
			}
		}
		next.start(t)
		if got := next.paths(t, nil, nil); got != "given.txt" || next.rows(t) != 1 {
			t.Errorf("the next engine has %s and %d rows", got, next.rows(t))
		}
	}
	f.make(t, at("never given.txt"), time.Hour)
	if len(f.service.asked) != 2 {
		t.Fatal("no engine was killed")
	}
}

// A link that has ended leaves the list by itself, and the table with the next start.
func TestEnded(t *testing.T) {
	f := open(t)
	f.make(t, at("a.txt"), time.Hour)
	f.make(t, at("b.txt"), time.Hour)
	if err := f.write("UPDATE links SET ends = ? WHERE path = 'a.txt'", time.Now().Add(-time.Second).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if got := f.paths(t, nil, nil); got != "b.txt" {
		t.Errorf("the list has %s", got)
	}
	if found, err := f.At(t.Context(), at("a.txt"), wire.File); err != nil || len(found.Links) != 0 {
		t.Errorf("got %+v, %v", found, err)
	}
	f.start(t)
	if n := f.rows(t); n != 1 {
		t.Errorf("the table has %d rows", n)
	}
}

func TestList(t *testing.T) {
	f := open(t)
	for _, path := range []string{"a", "docs/a", "docs/b/c", "docs2/a"} {
		f.make(t, at(path), time.Hour)
	}
	f.make(t, wire.Location{Connection: "c_2", Path: "docs/a"}, time.Hour)
	one, two := "c_1", "c_2"
	for _, test := range []struct {
		connection, path *string
		want             string
	}{
		{nil, nil, "docs/a docs2/a docs/b/c docs/a a"},
		{&one, nil, "docs2/a docs/b/c docs/a a"},
		{&two, nil, "docs/a"},
		{&one, new("docs"), "docs/b/c docs/a"},
		{&one, new("docs/"), "docs/b/c docs/a"}, // an empty list would say that nothing in it is shared
		{&one, new("docs/a"), "docs/a"},
		{&one, new("docs/a/below"), "docs/a"}, // what is above it opens it too
		{&one, new("doc"), ""},
		{&one, new(""), "docs2/a docs/b/c docs/a a"},
		{new("c_3"), nil, ""},
	} {
		if got := f.paths(t, test.connection, test.path); got != test.want {
			t.Errorf("%v %v: got %q, want %q", test.connection, test.path, got, test.want)
		}
	}
	if err := f.Forget("c_1"); err != nil {
		t.Fatal(err)
	}
	if got := f.paths(t, nil, nil); got != "docs/a" {
		t.Errorf("without the first connection, the list has %q", got)
	}
}
