package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/connection"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/catalog"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/transfer"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/teststate"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Where the server renames, there is nothing to count, and what certainly cannot be done has a reason.
func TestSizeWithoutObjects(t *testing.T) {
	d := newDisk(t)
	c, _, _ := d.core()
	d.files.files = withDrives(transfer.New(d.runtime), d.runtime)
	if err := d.connections.Add(store.Connection{ID: "c_memory", Type: "memory"}); err != nil {
		t.Fatal(err)
	}
	for name, test := range map[string]struct {
		connection, path string
		way              wire.Way
		refused          wire.Code
	}{
		"a file":                       {wire.LocalID, inBuiltIn(filepath.Join(d.folder, "docs", "a.txt")), wire.WayFolder, ""},
		"a store that can do nothing":  {"c_memory", "bucket/a", wire.WayNone, wire.CodeCannotMove},
		"the home folder of somebody":  {wire.LocalID, inBuiltIn(d.home), "", wire.CodeBadRequest},
		"a connection that nobody has": {"c_none", "a", "", wire.CodeNotFound},
		"no path":                      {"c_home", "../a", "", wire.CodeBadRequest},
	} {
		size, err := c.Size(t.Context(), test.connection, test.path, wire.File, wire.OperationMove)
		if test.way == "" {
			if wire.CodeOf(err) != test.refused {
				t.Errorf("%s: got %+v, %v, want %s", name, size, err, test.refused)
			}
			continue
		}
		if err != nil || size.Way != test.way || !size.Complete || size.Objects != 0 || (size.Refused == nil) != (test.refused == "") ||
			size.Refused != nil && (size.Refused.Code != test.refused || size.Refused.Message == "") {
			t.Errorf("%s: got %+v, %+v, %v", name, size, size.Refused, err)
		}
	}
}

// bucketStore is what transfer.Files says about object stores, with the keys of one bucket.
type bucketStore struct {
	servers
	keys       []string
	asked      []string // what it was asked for, and with which path
	store      queue.Store
	storeErr   error
	isSilent   bool // Store ends only with its context
	size       wire.Size
	sizeErr    error
	conditions *bool
	folderErr  error // the answer of NewFolder and HasFolder, if set
	isExact    bool  // Folder says it if there is nothing below a name
}

func (s *bucketStore) Store(ctx context.Context, at wire.Location) (queue.Store, error) {
	s.asked = append(s.asked, "store "+at.Path)
	if s.isSilent {
		<-ctx.Done()
		return queue.Store{}, ctx.Err()
	}
	return s.store, s.storeErr
}

func (s *bucketStore) Size(_ context.Context, at wire.Location, kind wire.EntryKind, operation wire.Operation) (wire.Size, error) {
	s.asked = append(s.asked, "size "+at.Path+" "+string(kind)+" "+string(operation))
	return s.size, s.sizeErr
}

func (s *bucketStore) Names(context.Context, wire.Location) (queue.Names, error) {
	return queue.Names{VirtualFolders: true}, nil
}

func (s *bucketStore) Conditions(string, string) *bool { return s.conditions }

func (s *bucketStore) HasFolder(_ context.Context, at wire.Location) (bool, error) {
	s.asked = append(s.asked, "folder "+at.Path)
	return s.has(at.Path + "/"), s.folderErr
}

func (s *bucketStore) has(prefix string) bool {
	return slices.ContainsFunc(s.keys, func(key string) bool { return strings.HasPrefix(key, prefix) })
}

func (s *bucketStore) Folder(_ context.Context, at wire.Location) (string, error) {
	switch {
	case s.has(at.Path + "/"):
	case slices.Contains(s.keys, at.Path):
		return "", wire.Errorf(wire.CodeNotAFolder, "%q is a file", at.Path)
	case s.isExact:
		return "", wire.Errorf(wire.CodePathNotFound, "%q does not exist", at.Path)
	}
	return "", nil
}

func (s *bucketStore) CanBeFolder(context.Context, wire.Location) error { return nil }

func (s *bucketStore) MayWrite(wire.Location) error  { return errors.ErrUnsupported }
func (s *bucketStore) KnowsModes(wire.Location) bool { return false }

func (s *bucketStore) NewFolder(_ context.Context, at wire.Location) error {
	switch {
	case s.folderErr != nil:
		return s.folderErr
	case slices.Contains(s.keys, at.Path), s.has(at.Path + "/"):
		return queue.ErrExists
	}
	s.keys = append(s.keys, at.Path+"/")
	return nil
}

// withBuckets is a core with a connection to one bucket, one to all of them, and s behind both.
func (d *disk) withBuckets(t *testing.T, s *bucketStore) *realCore {
	t.Helper()
	c, _, _ := d.core()
	c.queue = d.idleQueue(t)
	c.files.objects, d.files.files = s, s
	options := map[string]string{"provider": "Minio", "endpoint": "http://127.0.0.1:1", "access_key_id": "tester", "secret_access_key": "tester"}
	if err := errors.Join(
		d.connections.Add(store.Connection{ID: "c_bucket", Type: "s3", Root: "bucket", Options: options}),
		d.connections.Add(store.Connection{ID: "c_buckets", Type: "s3", Options: options}),
	); err != nil {
		t.Fatal(err)
	}
	return c
}

// What certainly cannot be done is an answer, and not a failure.
func TestSizeInABucket(t *testing.T) {
	d := newDisk(t)
	s := &bucketStore{}
	c := d.withBuckets(t, s)
	counted := wire.Size{Way: wire.WayCopy, Objects: 34000, Bytes: 5, Requests: 34200}
	option := &queue.Refused{Err: wire.Errorf(wire.CodeCannotMove, "an option is in the way")}
	for name, test := range map[string]struct {
		size    wire.Size
		err     error
		way     wire.Way
		refused wire.Code
		text    string
		failed  wire.Code // of the call itself
	}{
		"counted":              {counted, nil, wire.WayCopy, "", "", ""},
		"an option":            {wire.Size{}, option, wire.WayNone, wire.CodeCannotMove, "an option is in the way", ""},
		"refused after a look": {counted, &queue.Refused{Err: wire.Errorf(wire.CodeChanged, "two things")}, wire.WayCopy, wire.CodeChanged, "two things", ""},
		"no copy there":        {wire.Size{}, queue.ErrCannotMove, wire.WayNone, wire.CodeCannotMove, queue.ErrCannotMove.Error(), ""},
		"offline":              {wire.Size{}, wire.Errorf(wire.CodeRemoteUnreachable, "no route"), "", "", "", wire.CodeRemoteUnreachable},
	} {
		s.size, s.sizeErr, s.asked = test.size, test.err, nil
		size, err := c.Size(t.Context(), "c_bucket", "photos", wire.Folder, wire.OperationDelete)
		if !slices.Equal(s.asked, []string{"size photos folder delete"}) {
			t.Errorf("%s: asked for %q", name, s.asked)
		}
		if test.failed != "" {
			if wire.CodeOf(err) != test.failed {
				t.Errorf("%s: got %+v, %v", name, size, err)
			}
			continue
		}
		if err != nil || size.Way != test.way || size.Objects != test.size.Objects || (size.Refused == nil) != (test.refused == "") ||
			size.Refused != nil && (size.Refused.Code != test.refused || size.Refused.Message != test.text) {
			t.Errorf("%s: got %+v, %+v, %v", name, size, size.Refused, err)
		}
	}

	// The reason of an encrypted folder has the names that the user knows.
	if err := d.connections.Add(encrypted("c_vault", "a password", reference("", "c_bucket", "secret"))); err != nil {
		t.Fatal(err)
	}
	p, err := c.files.Below(t.Context(), wire.Location{Connection: "c_vault", Path: "photos"}, wire.Folder)
	if err != nil {
		t.Fatal(err)
	}
	said := &wire.ErrorPayload{Code: wire.CodeChanged, Message: fmt.Sprintf("there is a file and a folder with the name %q", p.Path)}
	s.size, s.sizeErr = wire.Size{Way: wire.WayCopy, Refused: said}, nil
	if size, err := c.Size(t.Context(), "c_vault", "photos", wire.Folder, wire.OperationDelete); err != nil || size.Refused == nil || size.Refused.Code != said.Code ||
		size.Refused.Message != `there is a file and a folder with the name "photos"` {
		t.Errorf("got %+v, %+v, %v", size, size.Refused, err)
	}
}

// listed is a runtime whose servers all answer with the same folder, which is empty if a test does not say more.
type listed struct {
	connection.Runtime
	entries []wire.Entry
	err     error
}

func (l *listed) List(context.Context, string, string) (wire.Listing, error) {
	return wire.Listing{Entries: l.entries, Complete: true, Warnings: []string{"slow"}}, l.err
}

// An object store has an empty list for every name. A folder that has gone with its last file must not look like one that is
// there, or somebody moves things into it, and that is refused.
func TestFilesOfAFolderThatHasGone(t *testing.T) {
	d := newDisk(t)
	s := &bucketStore{}
	c := d.withBuckets(t, s)
	servers := &listed{Runtime: runtimeOf{d.runtime}}
	c.Service = connection.New(d.connections, servers, catalog.Catalog{}, quiet{})
	offline := wire.Errorf(wire.CodeRemoteUnreachable, "no route")
	for name, test := range map[string]struct {
		connection, path string
		entries          []wire.Entry
		err, folderErr   error
		asks             bool
		want             wire.Code
	}{
		"with something in it":        {"c_bucket", "photos", []wire.Entry{{Name: "a"}}, nil, nil, false, ""},
		"only its marker":             {"c_bucket", "empty", nil, nil, nil, true, ""},
		"gone":                        {"c_bucket", "one", nil, nil, nil, true, wire.CodePathNotFound},
		"the root":                    {"c_bucket", "", nil, nil, nil, false, ""},
		"an answer that is no list":   {"c_bucket", "one", nil, offline, nil, false, wire.CodeRemoteUnreachable},
		"no second answer":            {"c_bucket", "one", nil, nil, offline, true, wire.CodeRemoteUnreachable},
		"a store that is no S3":       {"c_bucket", "one", nil, nil, errors.ErrUnsupported, true, ""},
		"a server with empty folders": {"c_server", "one", nil, nil, nil, false, ""},
	} {
		s.keys, s.asked, s.folderErr = []string{"empty/", "photos/a"}, nil, test.folderErr
		servers.entries, servers.err = test.entries, test.err
		listing, err := c.Files(t.Context(), test.connection, test.path)
		if wire.CodeOf(err) != test.want && !(err == nil && test.want == "") || err == nil && len(listing.Entries) != len(test.entries) {
			t.Errorf("%s: got %+v, %v", name, listing, err)
		}
		if test.want == wire.CodePathNotFound && !strings.HasSuffix(err.Error(), `: there is no folder "one"; in an object store, a folder goes with the last thing in it`) {
			t.Errorf("%s: got %q", name, err)
		}
		if test.asks != slices.Equal(s.asked, []string{"folder " + test.path}) || !test.asks && len(s.asked) > 0 {
			t.Errorf("%s: asked %q", name, s.asked)
		}
	}
}

// The same with a real server, where the marker of a folder is in no list, and a bucket is there without anything in it.
func TestFilesInABucket(t *testing.T) {
	d := newDisk(t)
	server := s3test.Start(t)
	for key, content := range map[string]string{"empty/": "", "photos/a.jpg": "a", "file": "file"} {
		server.Put(key, content)
	}
	c, _, _ := d.core()
	if err := errors.Join(
		d.connections.Add(store.Connection{ID: "c_bucket", Type: "s3", Root: s3test.Bucket, Options: server.Options()}),
		d.connections.Add(store.Connection{ID: "c_buckets", Type: "s3", Options: server.Options()}),
	); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		connection, path string
		entries          int
		want             wire.Code
	}{
		{"c_bucket", "", 3, ""}, {"c_bucket", "empty", 0, ""}, {"c_bucket", "photos", 1, ""},
		{"c_bucket", "photos/none", 0, wire.CodePathNotFound}, {"c_bucket", "pho", 0, wire.CodePathNotFound}, {"c_bucket", "file", 0, wire.CodeNotAFolder},
		{"c_buckets", s3test.Bucket, 3, ""}, {"c_buckets", s3test.Bucket + "/empty", 0, ""}, {"c_buckets", s3test.Bucket + "/none", 0, wire.CodePathNotFound},
	} {
		listing, err := c.Files(t.Context(), test.connection, test.path)
		if test.want == "" && err != nil || test.want != "" && wire.CodeOf(err) != test.want || len(listing.Entries) != test.entries {
			t.Errorf("%s:%s: got %+v, %v", test.connection, test.path, listing.Entries, err)
		}
	}
	for key := range server.Objects() {
		server.Delete(key)
	}
	for connection, path := range map[string]string{"c_bucket": "", "c_buckets": s3test.Bucket} {
		if listing, err := c.Files(t.Context(), connection, path); err != nil || len(listing.Entries) != 0 {
			t.Errorf("an empty bucket: got %+v, %v", listing, err)
		}
	}
}

// idleQueue has no transfer, and its gates are open.
func (d *disk) idleQueue(t *testing.T) *queue.Service {
	t.Helper()
	db, err := teststate.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	l := d.through()
	q, err := queue.Open(db, l, l, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := errors.Join(q.Close(context.Background()), db.Close()); err != nil {
			t.Error(err)
		}
	})
	return q
}

func TestCheckSaysHowThingsAreDeleted(t *testing.T) {
	d := newDisk(t)
	s := &bucketStore{}
	c := d.withBuckets(t, s)
	servers := &listed{Runtime: runtimeOf{d.runtime}}
	c.Service = connection.New(d.connections, servers, catalog.Catalog{}, quiet{})
	thirty, never, no := 30, 0, false
	soon := time.Now().Add(6*24*time.Hour + 12*time.Hour)
	option := &queue.Refused{Err: wire.Errorf(wire.CodeCannotMove, "an option is in the way")}
	for name, test := range map[string]struct {
		connection string
		store      queue.Store
		err        error
		want       wire.Check
	}{
		"for some time":               {"c_bucket", queue.Store{Way: wire.WayVersions, Days: &thirty}, nil, wire.Check{Trash: wire.WayVersions, Days: &thirty}},
		"without an end":              {"c_bucket", queue.Store{Way: wire.WayVersions, Days: &never}, nil, wire.Check{Trash: wire.WayVersions, Days: &never}},
		"with secret rules":           {"c_bucket", queue.Store{Way: wire.WayVersions}, nil, wire.Check{Trash: wire.WayVersions}},
		"by copy, with rules":         {"c_bucket", queue.Store{Way: wire.WayCopy, Days: &thirty}, nil, wire.Check{Trash: wire.WayCopy, Days: &thirty}},
		"by copy, until a day":        {"c_bucket", queue.Store{Way: wire.WayCopy, Days: &never, Date: soon}, nil, wire.Check{Trash: wire.WayCopy, Days: new(7)}},
		"by copy, and a day is first": {"c_bucket", queue.Store{Way: wire.WayCopy, Days: &thirty, Date: soon}, nil, wire.Check{Trash: wire.WayCopy, Days: new(7)}},
		"by copy, and a day is later": {"c_bucket", queue.Store{Way: wire.WayCopy, Days: new(3), Date: soon}, nil, wire.Check{Trash: wire.WayCopy, Days: new(3)}},
		"by copy, since a day":        {"c_bucket", queue.Store{Way: wire.WayCopy, Days: &never, Date: time.Unix(1, 0)}, nil, wire.Check{Trash: wire.WayCopy, Days: new(1)}},
		"by copy":                     {"c_bucket", queue.Store{Way: wire.WayCopy, Days: &never}, nil, wire.Check{Trash: wire.WayCopy}},
		"by copy, with secret rules": {"c_bucket", queue.Store{Way: wire.WayCopy}, nil, wire.Check{Trash: wire.WayCopy, Warnings: []string{"slow",
			"The rules of the bucket may delete what is in the trash, and nobody could read them (s3:GetLifecycleConfiguration)."}}},
		"an option": {"c_bucket", queue.Store{}, option, wire.Check{Trash: wire.WayNone, Warnings: []string{"slow", "an option is in the way"}}},
		// The connection works all the same.
		"no answer": {"c_bucket", queue.Store{}, wire.Errorf(wire.CodeRemoteUnreachable, "no route"), wire.Check{}},
		// Each bucket can have another way, but an option is about all of them.
		"all buckets":         {"c_buckets", queue.Store{Way: wire.WayCopy}, nil, wire.Check{}},
		"a bucket itself":     {"c_buckets", queue.Store{}, &queue.Refused{Err: wire.Errorf(wire.CodeBadRequest, "a bucket")}, wire.Check{}},
		"an option, for them": {"c_buckets", queue.Store{}, option, wire.Check{Trash: wire.WayNone, Warnings: []string{"slow", "an option is in the way"}}},
	} {
		s.store, s.storeErr = test.store, test.err
		for _, conditions := range []*bool{nil, &no} {
			s.conditions = conditions
			test.want.Complete, test.want.Conditions = true, nil
			if test.want.Trash == wire.WayVersions || test.want.Trash == wire.WayCopy {
				test.want.Conditions = conditions
			}
			if test.want.Warnings == nil {
				test.want.Warnings = []string{"slow"}
			}
			if check, err := c.Check(t.Context(), test.connection); err != nil || !reflect.DeepEqual(check, test.want) {
				t.Errorf("%s: got %+v, %v, want %+v", name, check, err, test.want)
			}
		}
	}

	// A server that says nothing more does not hold up the news that it works.
	s.store, s.storeErr, s.conditions, s.isSilent = queue.Store{}, nil, nil, true
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		if check, err := c.Check(t.Context(), "c_bucket"); err != nil || !check.Complete || check.Trash != "" || time.Since(start) > time.Minute/2 {
			t.Errorf("a silent server: got %+v, %v after %v", check, err, time.Since(start))
		}
	})
	s.isSilent = false

	servers.err = wire.Errorf(wire.CodeRemoteAuthFailed, "wrong key")
	s.asked = nil
	if _, err := c.Check(t.Context(), "c_bucket"); wire.CodeOf(err) != wire.CodeRemoteAuthFailed || s.asked != nil {
		t.Errorf("a wrong key: got %v, asked for %q", err, s.asked)
	}
}

// Everything that is no object store has an answer too, and nothing is there under the name of the question.
func TestCheckWithoutObjects(t *testing.T) {
	d := newDisk(t)
	c, _, _ := d.core()
	c.Service = connection.New(d.connections, &listed{Runtime: runtimeOf{d.runtime}}, catalog.Catalog{}, quiet{})
	d.files.files = withDrives(transfer.New(d.runtime), d.runtime)
	c.queue = d.idleQueue(t)
	if err := d.connections.Add(store.Connection{ID: "c_memory", Type: "memory"}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]wire.Way{wire.LocalID: wire.WayFolder, "c_home": wire.WayFolder, "c_memory": wire.WayNone} {
		if check, err := c.Check(t.Context(), id); err != nil || check.Trash != want || check.Days != nil || check.Conditions != nil {
			t.Errorf("%s: got %+v, %v, want %s", id, check, err, want)
		}
	}
	missing := wire.Errorf(wire.CodeRemoteError, "%w", fs.ErrNotExist) // what an SMB server says about anyName
	cannot, offline := wire.Errorf(wire.CodeCannotMove, "%w", queue.ErrCannotMove), wire.Errorf(wire.CodeRemoteUnreachable, "no route")
	for name, test := range map[string]struct {
		files, folders error
		trash, size    wire.Way // size is for something of which nobody knows the kind
	}{
		"both":              {nil, nil, wire.WayFolder, wire.WayFolder},
		"an SMB server":     {missing, missing, wire.WayFolder, ""},
		"nothing":           {cannot, cannot, wire.WayNone, wire.WayNone},
		"only files":        {nil, cannot, "", wire.WayFolder},
		"only folders":      {cannot, nil, "", wire.WayFolder},
		"a missing folder":  {cannot, wire.Errorf(wire.CodePathNotFound, "gone"), "", ""},
		"without an answer": {offline, offline, "", ""},
	} {
		d.files.files = oneKind{files: test.files, folders: test.folders}
		if check, err := c.Check(t.Context(), "c_server"); err != nil || check.Trash != test.trash {
			t.Errorf("%s: got %+v, %v", name, check, err)
		}
		size, err := c.Size(t.Context(), "c_server", "a", "", wire.OperationDelete)
		if size.Way != test.size || (size.Refused == nil) == (test.size == wire.WayNone) || (err == nil) != (test.size != "") {
			t.Errorf("%s: got %+v, %v", name, size, err)
		}
	}
}

// lockedStore is the store of the connections as long as nobody can open it.
type lockedStore struct {
	store.Store
	asked int
}

func (*lockedStore) State() store.State { return store.Locked }

func (s *lockedStore) Connection(string) (store.Connection, error) {
	s.asked++
	return store.Connection{}, wire.Errorf(wire.CodeStoreLocked, "the store is locked")
}

func (s *lockedStore) Connections() ([]store.Connection, error) {
	_, err := s.Connection("")
	return nil, err
}

// This computer is there also while the store of the connections is locked, and nobody looks into that for it: each look can be a window that
// asks for a password.
func TestCheckOfThisComputerWithALockedStore(t *testing.T) {
	d := newDisk(t)
	locked := &lockedStore{Store: d.connections}
	c, _, _ := d.core()
	c.Service = connection.New(locked, runtimeOf{d.runtime}, catalog.Catalog{}, quiet{})
	d.files.files = withDrives(transfer.New(d.runtime), d.runtime)
	c.queue = d.idleQueue(t)
	if check, err := c.Check(t.Context(), wire.LocalID); err != nil || !check.Complete || check.Trash != wire.WayFolder || locked.asked != 0 {
		t.Errorf("got %+v, %v after %d looks into the store", check, err, locked.asked)
	}
	if _, err := c.Check(t.Context(), "c_home"); wire.CodeOf(err) != wire.CodeStoreLocked || locked.asked != 1 {
		t.Errorf("a connection of the store: got %v after %d looks", err, locked.asked)
	}
}

// A disk that is mounted in one folder says nothing about the way of the others.
func TestSizeOfSomethingInUse(t *testing.T) {
	d := newDisk(t)
	c, _, _ := d.core()
	d.files.files = oneKind{folders: &queue.Refused{Err: wire.Errorf(wire.CodeInUse, "a disk is mounted there")}}
	size, err := c.Size(t.Context(), "c_server", "a", wire.Folder, wire.OperationMove)
	if err != nil || size.Way != wire.WayFolder || size.Refused == nil || size.Refused.Code != wire.CodeInUse {
		t.Errorf("got %+v, %+v, %v", size, size.Refused, err)
	}
}

// oneKind is a server that has one answer to CanMove for files, and one for folders.
type oneKind struct {
	servers
	files, folders error
}

func (oneKind) Store(context.Context, wire.Location) (queue.Store, error) {
	return queue.Store{}, errors.ErrUnsupported
}

func (k oneKind) CanMove(_ context.Context, _ wire.Location, kind wire.EntryKind) error {
	if kind == wire.Folder {
		return k.folders
	}
	return k.files
}

func TestNewFolderInABucket(t *testing.T) {
	d := newDisk(t)
	s := &bucketStore{}
	c := d.withBuckets(t, s)
	sides := store.Connection{ID: "c_sides", Type: "combine", BuildsOn: []wire.Reference{reference("all", "c_buckets", ""), reference("one", "c_bucket", "")}}
	if err := d.connections.Add(sides); err != nil {
		t.Fatal(err)
	}
	for name, test := range map[string]struct {
		connection, path string
		parents          bool
		made             []string
		refused          wire.Code
	}{
		"a new one":                    {"c_bucket", "new", false, []string{"new/"}, ""},
		"in a folder without a marker": {"c_bucket", "photos/new", false, []string{"photos/new/"}, ""},
		"in one that nothing is in":    {"c_bucket", "a/b", false, []string{"a/b/"}, ""},
		"with those above":             {"c_bucket", "photos/a/b", true, []string{"photos/a/", "photos/a/b/"}, ""},
		"it exists":                    {"c_bucket", "photos", false, nil, wire.CodeExists},
		"it may exist":                 {"c_bucket", "photos", true, nil, ""},
		"a file":                       {"c_bucket", "file", true, nil, wire.CodeExists},
		"in a file":                    {"c_bucket", "file/new", false, nil, wire.CodeNotAFolder},
		"in a file, with those above":  {"c_bucket", "file/a/b", true, nil, wire.CodeNotAFolder},
		"further below a file":         {"c_bucket", "file/a/b", false, nil, wire.CodeNotAFolder},
		"in one of all buckets":        {"c_buckets", "bucket/a/b", true, []string{"bucket/a/", "bucket/a/b/"}, ""},
		"a bucket":                     {"c_buckets", "bucket", true, nil, wire.CodeBadRequest},
		"in a part with all buckets":   {"c_sides", "all/bucket/a/b", true, []string{"bucket/a/", "bucket/a/b/"}, ""},
		"a bucket in that part":        {"c_sides", "all/bucket", true, nil, wire.CodeBadRequest},
		"in a part with one bucket":    {"c_sides", "one/a/b", true, []string{"a/", "a/b/"}, ""},
		"in a file of a part":          {"c_sides", "one/file/a/b", true, nil, wire.CodeNotAFolder},
		"a trash":                      {"c_bucket", "photos/.filebridge-trash", false, nil, wire.CodeBadRequest},
		"a name that programs misread": {"c_bucket", "photos/..", false, nil, wire.CodeBadRequest},
	} {
		s.keys = []string{"file", "photos/a.jpg"}
		entry, err := c.NewFolder(t.Context(), test.connection, wire.NewFolder{Path: test.path, Parents: test.parents})
		if test.refused != "" {
			if wire.CodeOf(err) != test.refused {
				t.Errorf("%s: got %+v, %v, want %s", name, entry, err, test.refused)
			}
		} else if err != nil || entry.Path != test.path || entry.Name != filepath.Base(test.path) || entry.Kind != wire.Folder {
			t.Errorf("%s: got %+v, %v", name, entry, err)
		}
		if made := s.keys[2:]; !slices.Equal(made, test.made) && len(made)+len(test.made) > 0 {
			t.Errorf("%s: made %q, want %q", name, made, test.made)
		}
	}

	s.keys, s.isExact = nil, true
	if _, err := c.NewFolder(t.Context(), "c_bucket", wire.NewFolder{Path: "a/b/c"}); err != nil || !slices.Equal(s.keys, []string{"a/b/c/"}) {
		t.Errorf("below names that nothing has: made %q, %v", s.keys, err)
	}
	s.folderErr = errors.ErrUnsupported
	readable := encrypted("c_readable", "first", reference("", "c_bucket", "vault"), "filename_encryption", "off", "directory_name_encryption", "false")
	if err := d.connections.Add(readable); err != nil {
		t.Fatal(err)
	}
	s.keys = []string{"vault/papers/letter.bin"}
	if _, err := c.files.Folder(t.Context(), wire.Location{Connection: "c_readable", Path: "papers"}); err != nil {
		t.Errorf("a folder that is there, and no file with its name: %v", err)
	}
	if _, err := c.NewFolder(t.Context(), "c_bucket", wire.NewFolder{Path: "new"}); wire.CodeOf(err) != wire.CodeBadRequest {
		t.Errorf("a store in which filebridge cannot make one: got %v", err)
	}
	s.folderErr = wire.Errorf(wire.CodeRemoteDenied, "the key may not write here")
	if _, err := c.NewFolder(t.Context(), "c_bucket", wire.NewFolder{Path: "new"}); wire.CodeOf(err) != wire.CodeRemoteDenied {
		t.Errorf("without the right: got %v", err)
	}
}

// The folders above would stay, because they have markers, and nobody would know of them.
func TestNoFoldersAboveANameThatCannotBe(t *testing.T) {
	d := newDisk(t)
	server := s3test.Start(t)
	c, _, _ := d.core()
	c.queue = d.idleQueue(t)
	d.files.files = withDrives(transfer.New(d.runtime), d.runtime)
	if err := errors.Join(
		d.connections.Add(store.Connection{ID: "c_bucket", Type: "s3", Root: s3test.Bucket, Options: server.Options()}),
		d.connections.Add(store.Connection{ID: "c_buckets", Type: "s3", Options: server.Options()}),
	); err != nil {
		t.Fatal(err)
	}
	for connection, above := range map[string]string{"c_bucket": "", "c_buckets": s3test.Bucket + "/"} {
		for _, path := range []string{"a/b/" + strings.Repeat("x", 1020), "a/b/c\x01", "a/b\x01/c"} {
			_, err := c.NewFolder(t.Context(), connection, wire.NewFolder{Path: above + path, Parents: true})
			if made := server.Objects(); wire.CodeOf(err) != wire.CodeBadRequest || len(made) != 0 {
				t.Errorf("%s:%.10q: got %.60v, made %q", connection, path, err, made)
			}
		}
	}
	name := strings.Repeat("x", 1019) // the longest one
	if _, err := c.NewFolder(t.Context(), "c_bucket", wire.NewFolder{Path: "a/b/" + name, Parents: true}); err != nil {
		t.Fatal(err)
	}
	if made := slices.Sorted(maps.Keys(server.Objects())); !slices.Equal(made, []string{"a/", "a/b/", "a/b/" + name + "/"}) {
		t.Errorf("made %q", made)
	}
}
