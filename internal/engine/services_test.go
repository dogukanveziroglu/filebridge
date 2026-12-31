package engine

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// whileReading is the context of a request that calls do when the database begins to read.
type whileReading struct {
	context.Context
	do func()
}

func (r whileReading) Done() <-chan struct{} { r.do(); return r.Context.Done() }

// watchedStore calls read before each read of a connection, if it is set.
type watchedStore struct {
	*store.Memory
	read func(id string)
}

func (s *watchedStore) Connection(id string) (store.Connection, error) {
	if s.read != nil {
		s.read(id)
	}
	return s.Memory.Connection(id)
}

// What there can be no link to has a reason, which a client shows before anybody asks for one, and which a request for a link gets too.
func TestLinksOfTheEngine(t *testing.T) {
	for _, name := range []string{"HOME", "USERPROFILE"} { // a volume of this test makes its folder there
		t.Setenv(name, t.TempDir())
	}
	server := s3test.Start(t)
	server.Put("docs/a.txt", "a")
	server.Put("other.txt", "b")
	connections := &watchedStore{Memory: store.NewMemory()}
	for id, c := range map[string]store.Connection{
		"c_s3":     {Type: "s3", Root: s3test.Bucket, Options: server.Options()},
		"c_gone":   {Type: "s3", Root: s3test.Bucket, Options: server.Options()},
		"c_all":    {Type: "s3", Options: server.Options()},
		"c_public": {Type: "s3", Root: s3test.Bucket, Options: map[string]string{"provider": "Minio", "endpoint": server.URL}},
		"c_moves":  {Type: "s3", Root: s3test.Bucket + "/docs", Options: server.Options()},
		"c_memory": {Type: "memory"},
	} {
		c.ID, c.Label = id, id
		if err := connections.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	core, err := startCore(rcl.Config{ConfigDir: t.TempDir(), CacheDir: t.TempDir(), Store: connections, Redactor: redact.New(), Logger: slog.New(slog.DiscardHandler)},
		"", t.TempDir(), "", func() []string { return nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := core.Close(); err != nil {
			t.Error(err)
		}
	})
	s := core.Services()
	wish := func(path string, kind wire.EntryKind) wire.NewLink {
		return wire.NewLink{Path: path, Kind: kind, Opens: wire.OpensAnyone, Ends: new(time.Now().Add(time.Hour))}
	}

	for _, test := range []struct {
		connection, path string
		kind             wire.EntryKind
		text             string
	}{
		{wire.LocalID, "etc/hosts", wire.File, "only make links to files in S3"},
		{"c_memory", "bucket/a", wire.File, "only make links to files in S3"},
		{"c_public", "docs/a.txt", wire.File, "no access key"},
		{"c_s3", "", wire.Folder, "a whole connection"},
		{"c_all", s3test.Bucket, wire.Folder, "no links to folders"},
		{"c_all", s3test.Bucket, "", "no links to folders"},
		{"c_s3", "docs", wire.Folder, "no links to folders"},
		{"c_s3", "docs", "", "no links to folders"},
		{"c_s3", "docs/.filebridge-trash/i_1/a.txt", wire.File, "in the trash"},
	} {
		found, err := s.LinksAt(t.Context(), wire.Location{Connection: test.connection, Path: test.path}, test.kind)
		if err != nil || found.Offer.Refused == nil || found.Offer.Refused.Code != wire.CodeNotSupported || !strings.Contains(found.Offer.Refused.Message, test.text) {
			t.Errorf("%s:%s %q: got %+v, %+v, %v", test.connection, test.path, test.kind, found, found.Offer.Refused, err)
		}
		if made, err := s.MakeLink(t.Context(), test.connection, wish(test.path, test.kind)); wire.CodeOf(err) != wire.CodeNotSupported || !strings.Contains(err.Error(), test.text) || made.Address != "" {
			t.Errorf("%s:%s %q: a link gives %+v, %v", test.connection, test.path, test.kind, made, err)
		}
	}
	for _, test := range []struct {
		connection, path string
		code             wire.Code
	}{{"c_none", "a", wire.CodeNotFound}, {"c_s3", "../a", wire.CodeBadRequest}, {"c_s3", "docs/b.txt", wire.CodePathNotFound}} {
		if _, err := s.LinksAt(t.Context(), wire.Location{Connection: test.connection, Path: test.path}, ""); wire.CodeOf(err) != test.code {
			t.Errorf("%s:%s: got %v, want %s", test.connection, test.path, err, test.code)
		}
		if _, err := s.MakeLink(t.Context(), test.connection, wish(test.path, "")); wire.CodeOf(err) != test.code {
			t.Errorf("%s:%s: a link gives %v, want %s", test.connection, test.path, err, test.code)
		}
	}

	for _, at := range [][2]string{{"c_s3", "docs/a.txt"}, {"c_all", s3test.Bucket + "/other.txt"}} {
		if made, err := s.MakeLink(t.Context(), at[0], wish(at[1], "")); err != nil || made.Address == "" {
			t.Fatalf("%s: got %+v, %v", at, made, err)
		}
	}
	if all, err := s.Links(t.Context(), nil, nil); err != nil || len(all) != 2 {
		t.Errorf("got %+v, %v", all, err)
	}
	// An empty list would say that nothing is shared there.
	if _, err := s.Links(t.Context(), new("c_none"), nil); wire.CodeOf(err) != wire.CodeNotFound {
		t.Errorf("the links of a connection that nobody has: %v", err)
	}
	for path, want := range map[string]wire.Code{"": "", "docs/a.txt": "", "/docs/a.txt": wire.CodeBadRequest, "./docs": wire.CodeBadRequest, "docs/../docs/a.txt": wire.CodeBadRequest} {
		if all, err := s.Links(t.Context(), new("c_s3"), &path); want == "" && (err != nil || len(all) != 1) || want != "" && wire.CodeOf(err) != want {
			t.Errorf("the links at %q: got %+v, %v", path, all, err)
		}
	}
	reading := whileReading{t.Context(), sync.OnceFunc(func() { // later calls can come after the end
		if using := &core.(*realCore).using; using.TryLock() {
			using.Unlock()
			t.Error("a connection could be deleted while its links are read")
		}
	})}
	if all, err := s.Links(reading, new("c_s3"), nil); err != nil || len(all) != 1 {
		t.Errorf("got %+v, %v", all, err)
	}
	// Somebody deletes connections while the service is asked. That waits for no answer, and nobody gets a link that is on no list.
	for _, id := range []string{"c_memory", "c_gone"} {
		server.Fail(func(r s3test.Request) s3test.Fault {
			if r.Operation == "GetObject" {
				if err := core.Delete(id, false); err != nil {
					t.Error(err)
				}
			}
			return s3test.None
		})
		made, err := s.MakeLink(t.Context(), "c_gone", wish("docs/a.txt", wire.File))
		if id == "c_memory" && (err != nil || made.Address == "") || id == "c_gone" && (wire.CodeOf(err) != wire.CodeNotFound || made.Address != "") {
			t.Errorf("while %s is deleted: got %+v, %v", id, made, err)
		}
	}
	// The same for a change: the address would lead to the old place, and the list would name a file at the new one. So somebody is asked.
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "GetObject" {
			_, err := core.Update(t.Context(), "c_moves", wire.ConnectionChange{Root: new(s3test.Bucket + "/more")})
			if e, _ := err.(*wire.Error); e == nil || e.Code != wire.CodeInUse || e.Details == nil || e.Details.Uses == nil || *e.Details.Uses != (wire.Uses{Links: 1}) {
				t.Errorf("a change while a link is made: %v", err)
			}
		}
		return s3test.None
	})
	if made, err := s.MakeLink(t.Context(), "c_moves", wish("a.txt", wire.File)); err != nil || made.Address == "" {
		t.Errorf("while somebody wants to change the connection: got %+v, %v", made, err)
	}
	server.Fail(nil)
	// Somebody leads the connection to other files while the service looks at the file: the link is in no list yet, so nobody asks them about
	// it. Or while the link is tried, and they say that the same files are there.
	server.Put("b/docs/a.txt", "another one")
	for _, change := range []wire.ConnectionChange{{Root: new(s3test.Bucket + "/b")}, {Options: map[string]string{"encoding": "Slash,Dot"}}} {
		for _, operation := range []string{"HeadObject", "GetObject"} {
			if err := connections.Add(store.Connection{ID: "c_moved", Label: "moved", Type: "s3", Root: s3test.Bucket, Options: server.Options()}); err != nil {
				t.Fatal(err)
			}
			change.SameFiles = operation == "GetObject"
			lead := sync.OnceFunc(func() {
				if _, err := core.Update(t.Context(), "c_moved", change); err != nil {
					t.Errorf("during %s: %v", operation, err)
				}
			})
			server.Fail(func(r s3test.Request) s3test.Fault {
				if r.Operation == operation {
					lead()
				}
				return s3test.None
			})
			made, err := s.MakeLink(t.Context(), "c_moved", wish("docs/a.txt", wire.File))
			if wire.CodeOf(err) != wire.CodeChanged || made.Address != "" {
				t.Errorf("a change during %s: got %+v, %v", operation, made, err)
			}
			if all, err := s.Links(t.Context(), new("c_moved"), nil); err != nil || len(all) != 0 {
				t.Errorf("a change during %s: the list has %+v, %v", operation, all, err)
			}
			server.Fail(nil)
			if err := core.Delete("c_moved", false); err != nil {
				t.Fatal(err)
			}
		}
	}
	// The last look at the connection comes when the link is in the list, and no change can come between that and the answer.
	looks := 0
	connections.read = func(id string) {
		if all, err := core.(*realCore).links.List(t.Context(), &id, nil); id != "c_s3" || err != nil || len(all) != 2 {
			return
		}
		looks++
		if using := &core.(*realCore).using; using.TryLock() {
			using.Unlock()
			t.Error("a connection could be led somewhere else during the last look")
		}
	}
	if _, err := s.MakeLink(t.Context(), "c_s3", wish("docs/a.txt", wire.File)); err != nil || looks != 1 {
		t.Errorf("got %v after %d looks", err, looks)
	}
	connections.read = nil
	// And no link gets on the list while somebody saves a change: both have the same lock. The list cannot be written now, so a link that has
	// it keeps it until we go on.
	made := make(chan error, 1)
	if err := core.(*realCore).db.Write(t.Context(), func(*sql.Tx) error {
		go func() {
			_, err := s.MakeLink(t.Context(), "c_moves", wish("a.txt", wire.File))
			made <- err
		}()
		using := &core.(*realCore).using
		for deadline := time.Now().Add(time.Minute); using.TryLock(); time.Sleep(time.Millisecond) {
			using.Unlock()
			if time.Now().After(deadline) {
				return errors.New("a connection could be changed while a link gets on the list")
			}
		}
		return nil
	}); err != nil {
		t.Error(err)
	}
	if err := <-made; err != nil {
		t.Error(err)
	}
	if err := core.Delete("c_moves", false); err != nil {
		t.Fatal(err)
	}
	// Without the connection, nobody can say any more what is behind a row.
	if err := core.Delete("c_s3", false); err != nil {
		t.Fatal(err)
	}
	if all, err := s.Links(t.Context(), nil, nil); err != nil || len(all) != 1 || all[0].Connection != "c_all" {
		t.Errorf("after the deletion: %+v, %v", all, err)
	}
	// Nobody can delete the connection a second time, so its links go also if its folders stay.
	if _, err := core.Volumes().Create(t.Context(), wire.NewVolume{Connection: "c_all", Name: "stays", ReadOnly: true}); err != nil {
		t.Fatal(err)
	}
	if err := core.(*realCore).db.Write(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.Exec("CREATE TRIGGER stays BEFORE DELETE ON volumes BEGIN SELECT raise(ABORT, 'nobody can write'); END")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := core.Delete("c_all", false); wire.CodeOf(err) != wire.CodeInternal || !strings.Contains(err.Error(), "its folders on this computer are still in the list") || strings.Contains(err.Error(), "its links") {
		t.Errorf("the folders stay: %v", err)
	}
	if all, err := s.Links(t.Context(), nil, nil); err != nil || len(all) != 0 {
		t.Errorf("the folders stay, and so do the links: %+v, %v", all, err)
	}
}
