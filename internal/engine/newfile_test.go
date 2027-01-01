package engine

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/transfer"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func TestNewFile(t *testing.T) {
	d := newDisk(t)
	files := transfer.New(d.runtime)
	d.files.files = withDrives(files, d.runtime)
	c, _, _ := d.core()
	c.queue = d.idleQueue(t)
	docs, bucket := filepath.Join(d.folder, "docs"), rand.Text() // rclone keeps what is in memory until the program ends
	if err := errors.Join(
		d.connections.Add(store.Connection{ID: "c_objects", Type: "memory"}),
		os.WriteFile(filepath.Join(docs, "ü"), []byte("precious"), 0o600), // one character
		os.WriteFile(filepath.Join(docs, "empty"), nil, 0o600),
		files.MakeFolder(t.Context(), wire.Location{Connection: "c_objects", Path: bucket}),
	); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{docs + "/new", docs + "/İki␊satır.txt", docs + "/fb-notes", docs + "/.hidden"} {
		entry, err := c.NewFile(t.Context(), wire.LocalID, wire.NewFile{Path: inBuiltIn(path)})
		if err != nil || entry.Path != inBuiltIn(path) || entry.Name != filepath.Base(path) || entry.Kind != wire.File || entry.Size == nil || *entry.Size != 0 || entry.MTime == nil {
			t.Errorf("%s: got %+v, %v", path, entry, err)
		}
	}
	if entry, err := c.NewFile(t.Context(), "c_objects", wire.NewFile{Path: bucket + "/a/new"}); err != nil || entry.Path != bucket+"/a/new" || entry.Kind != wire.File {
		t.Errorf("in a store: got %+v, %v", entry, err)
	}
	for _, test := range []struct {
		name, connection, path string
		code                   wire.Code
		text                   string
	}{
		{"it exists", wire.LocalID, inBuiltIn(docs) + "/a.txt", wire.CodeExists, "a.txt"},
		{"it exists and is empty", wire.LocalID, inBuiltIn(docs) + "/empty", wire.CodeExists, "empty"},
		{"it exists in a store, and is empty", "c_objects", bucket + "/a/new", wire.CodeExists, "new"},
		{"a folder", wire.LocalID, inBuiltIn(d.folder) + "/docs", wire.CodeExists, "docs"},
		{"a folder in a store", "c_objects", bucket + "/a", wire.CodeExists, "a"},
		{"the same characters in another form", wire.LocalID, inBuiltIn(docs) + "/u\u0308", wire.CodeExists, "ü"},
		{"a link to nowhere", wire.LocalID, inBuiltIn(d.folder) + "/dead link", wire.CodeExists, "dead link"},
		{"the root", wire.LocalID, "", wire.CodeBadRequest, "a new file needs a name"},
		{"a slash at the end", wire.LocalID, inBuiltIn(docs) + "/x/", wire.CodeBadRequest, ""},
		{"the folder above", wire.LocalID, inBuiltIn(docs) + "/../x", wire.CodeBadRequest, ".."},
		{"in the trash", wire.LocalID, inBuiltIn(docs) + "/filebridge-trash/x", wire.CodeBadRequest, "uses itself"},
		{"a temporary name", wire.LocalID, inBuiltIn(docs) + "/fb-x.partial", wire.CodeBadRequest, "uses itself"},
		{"a server without files", "c_way", "x", wire.CodeBadRequest, `"gate" only leads to other servers`},
		{"beside the buckets", "c_objects", "bucket", wire.CodeBadRequest, "a file can only be in a bucket or a share; choose one of them first"},
	} {
		_, err := c.NewFile(t.Context(), test.connection, wire.NewFile{Path: test.path})
		wantField(t, test.name, err, test.code, "path", test.text)
	}
	for _, test := range []struct {
		name, connection, path string
		code                   wire.Code
	}{
		{"the folder above is missing", wire.LocalID, inBuiltIn(docs) + "/gone/x", wire.CodePathNotFound},
		{"the folder above is a file", wire.LocalID, inBuiltIn(docs) + "/a.txt/x", wire.CodeNotAFolder},
		{"a place of the engine", wire.LocalID, inBuiltIn(d.places[1]) + "/x", wire.CodeBadRequest},
		{"further below a file in a store", "c_objects", bucket + "/a/new/b/c", wire.CodeNotAFolder},
		{"no connection", "c_gone", "x", wire.CodeNotFound},
	} {
		if _, err := c.NewFile(t.Context(), test.connection, wire.NewFile{Path: test.path}); wire.CodeOf(err) != test.code {
			t.Errorf("%s: got %v, want %s", test.name, err, test.code)
		}
	}
	for path, want := range map[string]string{docs + "/ü": "precious", withLineBreaks(docs + "/İki␊satır.txt"): ""} {
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Errorf("%q has %q, %v", path, got, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(d.folder, "nothing here")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("behind the link: %v", err)
	}
	if names, err := os.ReadDir(d.places[1]); err != nil || len(names) > 0 {
		t.Errorf("a folder of the engine has %v, %v", names, err)
	}
}

// oneAnswer is a server whose answer to a new file a test chooses, and what a look finds afterwards.
type oneAnswer struct {
	vagueServer
	err     error
	found   wire.Entry
	lookErr error
	looks   int
}

func (s *oneAnswer) NewFile(_ context.Context, at wire.Location, _ []byte) (wire.Entry, error) {
	s.made = append(s.made, at.Path)
	return wire.Entry{Name: at.Path, Path: at.Path, Kind: wire.File}, s.err
}

func (s *oneAnswer) Look(context.Context, wire.Location) (wire.Entry, error) {
	s.looks++
	return s.found, s.lookErr
}

func TestNewFileWithoutAnAnswer(t *testing.T) {
	d := newDisk(t)
	c, _, _ := d.core()
	c.queue = d.idleQueue(t)
	lost, denied := wire.Errorf(wire.CodeRemoteUnreachable, "the connection has ended"), wire.Errorf(wire.CodeRemoteDenied, "not here")
	file := func(size int64) wire.Entry { return wire.Entry{Name: "new", Path: "new", Kind: wire.File, Size: &size} }
	taken := wire.Listing{Entries: []wire.Entry{{Name: "New", Path: "New", Kind: wire.File, Size: new(int64)}}}
	for name, test := range map[string]struct {
		server oneAnswer
		want   wire.Code // empty: it is made
		text   string
		looks  int
	}{
		"it is made":                                     {oneAnswer{}, "", "", 0},
		"it is made without an answer":                   {oneAnswer{err: lost, found: file(0)}, "", "", 1},
		"the server does not answer again":               {oneAnswer{err: lost, lookErr: lost}, wire.CodeRemoteUnreachable, "has ended", 1},
		"it is not there":                                {oneAnswer{err: denied, lookErr: wire.Errorf(wire.CodePathNotFound, "nothing")}, wire.CodeRemoteDenied, "not here", 1},
		"somebody else has made another one meanwhile":   {oneAnswer{err: lost, found: file(7)}, wire.CodeRemoteUnreachable, "has ended", 1},
		"or a folder":                                    {oneAnswer{err: lost, found: wire.Entry{Name: "new", Path: "new", Kind: wire.Folder}}, wire.CodeRemoteUnreachable, "has ended", 1},
		"nobody knows the size of what is there":         {oneAnswer{err: lost, found: wire.Entry{Kind: wire.File}}, wire.CodeRemoteUnreachable, "has ended", 1},
		"somebody has been faster":                       {oneAnswer{err: queue.ErrExists, found: file(0)}, wire.CodeExists, `"new"`, 0},
		"nothing was sent, and an empty one was there":   {oneAnswer{err: &queue.Refused{Err: lost}, found: file(0)}, wire.CodeRemoteUnreachable, "has ended", 0},
		"another case, and the server ignores that":      {oneAnswer{vagueServer: vagueServer{listing: taken, names: queue.Names{IgnoreCase: true}}}, wire.CodeExists, `"New"`, 0},
		"another case":                                   {oneAnswer{vagueServer: vagueServer{listing: taken}}, "", "", 0},
		"nobody knows whether the folder above is there": {oneAnswer{vagueServer: vagueServer{listErr: denied}}, wire.CodeRemoteDenied, "not here", 0},
	} {
		d.files.files = &test.server
		entry, err := c.NewFile(t.Context(), "c_home", wire.NewFile{Path: "new"})
		if test.want == "" && (err != nil || entry.Name != "new" || entry.Kind != wire.File) ||
			test.want != "" && (wire.CodeOf(err) != test.want || !strings.Contains(err.Error(), test.text)) {
			t.Errorf("%s: got %+v, %v, want %s", name, entry, err, test.want)
		}
		if test.server.looks != test.looks || len(test.server.made) > 1 {
			t.Errorf("%s: %d looks, want %d; made %q", name, test.server.looks, test.looks, test.server.made)
		}
	}
	// Whoever does not wait any more gets no late answer.
	server := &oneAnswer{err: lost, found: file(0)}
	ctx, cancel := context.WithCancel(t.Context())
	d.files.files = &cancels{server, cancel}
	if _, err := c.NewFile(ctx, "c_home", wire.NewFile{Path: "new"}); err == nil || server.looks != 0 {
		t.Errorf("after the end of the request: %v, %d looks", err, server.looks)
	}
}

// cancels ends the request before the server answers.
type cancels struct {
	*oneAnswer
	cancel context.CancelFunc
}

func (s *cancels) NewFile(ctx context.Context, at wire.Location, content []byte) (wire.Entry, error) {
	s.cancel()
	return s.oneAnswer.NewFile(ctx, at, content)
}

func (s *bucketStore) NewFile(_ context.Context, at wire.Location, _ []byte) (wire.Entry, error) {
	if slices.Contains(s.keys, at.Path) || s.has(at.Path+"/") {
		return wire.Entry{}, queue.ErrExists
	}
	s.keys = append(s.keys, at.Path)
	return wire.Entry{Name: at.Path[strings.LastIndex(at.Path, "/")+1:], Path: at.Path, Kind: wire.File, Size: new(int64)}, nil
}

// In a bucket nobody reads the folder, which can have a million files.
func TestNewFileInABucket(t *testing.T) {
	d := newDisk(t)
	s := &bucketStore{}
	c := d.withBuckets(t, s)
	for name, test := range map[string]struct {
		connection, path string
		refused          wire.Code
	}{
		"a new one":                    {"c_bucket", "new", ""},
		"in a folder":                  {"c_bucket", "photos/new", ""},
		"in one that nothing is in":    {"c_bucket", "a/b/c", ""},
		"in one of all buckets":        {"c_buckets", "bucket/a/b", ""},
		"it exists":                    {"c_bucket", "file", wire.CodeExists},
		"a folder":                     {"c_bucket", "photos", wire.CodeExists},
		"in a file":                    {"c_bucket", "file/new", wire.CodeNotAFolder},
		"further below a file":         {"c_bucket", "file/a/b", wire.CodeNotAFolder},
		"beside the buckets":           {"c_buckets", "new", wire.CodeBadRequest},
		"a name that programs misread": {"c_bucket", "photos/..", wire.CodeBadRequest},
	} {
		s.keys = []string{"file", "photos/a.jpg"}
		entry, err := c.NewFile(t.Context(), test.connection, wire.NewFile{Path: test.path})
		if wire.CodeOf(err) != test.refused && (err != nil || test.refused != "") {
			t.Errorf("%s: got %+v, %v, want %q", name, entry, err, test.refused)
		}
		want := []string{"file", "photos/a.jpg"}
		if test.refused == "" {
			want = append(want, test.path)
		}
		if !slices.Equal(s.keys, want) {
			t.Errorf("%s: there is %q, want %q", name, s.keys, want)
		}
	}
}
