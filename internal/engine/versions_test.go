package engine

import (
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The list has what the service has kept and what filebridge has replaced, and both can be saved to this computer.
func TestVersionsOfTheEngine(t *testing.T) {
	home, own := t.TempDir(), t.TempDir()
	said := "/" + inBuiltIn(home) // in an answer, see wire.Connection.DownloadTo
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // the name of the same on Windows
	t.Setenv("XDG_CONFIG_HOME", "")
	server := s3test.Start(t)
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	server.Put("docs/a.txt", "one")
	server.Put("docs/a.txt", "two")
	connections := store.NewMemory()
	for id, c := range map[string]store.Connection{
		"c_s3":    {Type: "s3", Root: s3test.Bucket, Options: server.Options(), Details: store.Details{DownloadTo: home + "/in"}},
		"c_all":   {Type: "s3", Options: server.Options()},
		"c_off":   {Type: "sftp", Options: map[string]string{"host": "127.0.0.1", "port": "1"}},
		"c_way":   {Type: "ssh"},
		"c_docs":  {Type: "local", Root: home + "/docs"},
		"c_dav":   {Type: "webdav", Root: "docs", Options: map[string]string{"url": "http://127.0.0.1:1/dav/", "vendor": "other"}},
		"c_cloud": {Type: "webdav", Options: map[string]string{"url": "http://127.0.0.1:1/remote.php/dav/files/ada", "vendor": "nextcloud"}},
	} {
		c.ID, c.Label = id, id
		if err := connections.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	core, err := startCore(rcl.Config{ConfigDir: t.TempDir(), CacheDir: t.TempDir(), Store: connections, Redactor: redact.New(), Logger: slog.New(slog.DiscardHandler)},
		"", t.TempDir(), "", func() []string { return []string{own, home + "/in/key"} })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := core.Close(); err != nil {
			t.Error(err)
		}
	})
	s := core.Services()
	place := func(id, path string) wire.Location { return wire.Location{Connection: id, Path: path} }

	// Two copies replace the same file.
	first := time.Unix(1_700_000_000, 0)
	for _, folder := range []string{"docs", "new", "in", "in/file"} {
		if err := os.Mkdir(filepath.Join(home, folder), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(home+"/in/key", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for i, content := range []string{"first", "the second", "now"} {
		file := filepath.Join(home, "new", "İş.txt")
		if err := errors.Join(os.WriteFile(file, []byte(content), 0o600), os.Chtimes(file, first, first.Add(-time.Duration(i)*time.Hour))); err != nil {
			t.Fatal(err)
		}
		transfer, err := core.Transfers().Create(t.Context(), wire.NewTransfer{Operation: wire.OperationCopy, OnConflict: wire.Replace,
			Sources: wire.Sources(place(wire.LocalID, inBuiltIn(file))), Target: new(place("c_docs", ""))})
		for end := time.Now().Add(20 * time.Second); err == nil && transfer.State != wire.TransferFinished; transfer, err = core.Transfers().Get(t.Context(), transfer.ID) {
			if time.Now().After(end) {
				t.Fatalf("the copy does not end: %+v", transfer)
			}
			time.Sleep(5 * time.Millisecond)
		}
		if err != nil || transfer.Files.Failed > 0 {
			t.Fatalf("%+v, %v", transfer, err)
		}
	}
	found, err := s.Versions(t.Context(), place("c_docs", "İş.txt"))
	if err != nil || len(found.Versions) != 2 || !found.Complete || found.Kept != "" || found.Refused == nil || found.Refused.Code != wire.CodeNotSupported {
		t.Fatalf("got %+v, %v", found, err)
	}
	// The last one that was replaced comes first, although its time is older.
	for i, want := range []struct {
		content string
		time    time.Time
	}{{"the second", first.Add(-time.Hour)}, {"first", first}} {
		v := found.Versions[i]
		if v.Trash == "" || v.Trash != v.ID || v.Current || v.Deleted || *v.Size != int64(len(want.content)) || !v.Time.Equal(want.time) {
			t.Errorf("got %+v, want %q", v, want.content)
		}
		saved, err := s.SaveVersion(t.Context(), "c_docs", wire.SaveVersion{Path: "İş.txt", Version: v.ID, Folder: home + "/in"})
		if content, _ := os.ReadFile(fullPath(strings.TrimPrefix(saved.File, "/"))); err != nil || string(content) != want.content || saved.File != said+"/in/İş ("+want.time.Format("2006-01-02 15.04.05")+").txt" {
			t.Errorf("saved %+v with %q, %v", saved, content, err)
		}
	}
	if found, err := s.Versions(t.Context(), place("c_docs", "iş.txt")); err != nil || len(found.Versions) > 0 {
		t.Errorf("another name has %+v, %v", found, err)
	}
	// No server is asked if it has no such list, so it can also be off.
	for _, id := range []string{"c_off", "c_dav"} {
		if found, err := s.Versions(t.Context(), place(id, "a")); err != nil || found.Refused == nil {
			t.Errorf("a server that is off, %s: %+v, %v", id, found, err)
		}
	}
	if found, err := s.Versions(t.Context(), place("c_cloud", "a")); wire.CodeOf(err) != wire.CodeRemoteUnreachable {
		t.Errorf("a Nextcloud that is off: %+v, %v", found, err)
	}

	found, err = s.Versions(t.Context(), place("c_s3", "docs/a.txt"))
	if err != nil || len(found.Versions) != 2 || found.Kept != wire.VersionsKept || found.Refused != nil {
		t.Fatalf("got %+v, %v", found, err)
	}
	old := wire.SaveVersion{Path: "docs/a.txt", Version: found.Versions[1].ID, Name: "a"}
	if saved, err := s.SaveVersion(t.Context(), "c_s3", old); err != nil || saved.File != said+"/in/a" { // the folder of the connection
		t.Errorf("got %+v, %v", saved, err)
	}
	// Without one, that of this computer, whatever it is called there.
	old.Path = s3test.Bucket + "/docs/a.txt"
	_, err = s.SaveVersion(t.Context(), "c_all", old)
	wantField(t, "no folder for downloads", err, wire.CodePathNotFound, "folder", strings.TrimPrefix(said, "/")+"/Downloads", "choose another one")
	downloads := home + "/İndirilen \"$1"
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" { // where it always has this name, and only the desktop shows another one
		downloads = home + "/Downloads"
	}
	if err := errors.Join(os.MkdirAll(home+"/.config", 0o700), os.MkdirAll(downloads, 0o700),
		os.WriteFile(home+"/.config/user-dirs.dirs", []byte("# x\nXDG_DESKTOP_DIR=\"$HOME/D\"\nXDG_DOWNLOAD_DIR=\"$HOME/İndirilen \\\"\\$1\"\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if saved, err := s.SaveVersion(t.Context(), "c_all", old); err != nil || saved.File != "/"+inBuiltIn(downloads)+"/a" {
		t.Errorf("got %+v, %v", saved, err)
	}

	// What filebridge has replaced stands between the versions of the service, by its time. If the file is gone there, that is the reason
	// why the list has nothing else.
	kept := server.Versions()["docs/a.txt"]
	for n, e := range []struct {
		path                     string
		time                     *time.Time
		replaced, erased, upload int
	}{
		{"docs/a.txt", new(kept[1].Time.Add(-time.Hour)), 1, 0, 0}, {"docs/a.txt", new(kept[1].Time.Add(time.Hour)), 1, 0, 0}, {"docs/a.txt", nil, 1, 0, 0}, {"docs/gone.txt", &first, 1, 0, 0},
		// Somebody has deleted this one, the next one goes for good, and nobody knows yet whether the last one is there.
		{"docs/a.txt", &first, 0, 0, 0}, {"docs/a.txt", &first, 1, 1, 0}, {"docs/a.txt", &first, 1, 0, 1},
	} {
		var at any
		if e.time != nil {
			at = fmt.Sprintf("%d %d", e.time.Unix(), e.time.Nanosecond())
		}
		if err := core.(*realCore).db.Write(t.Context(), func(tx *sql.Tx) error {
			_, err := tx.Exec("INSERT INTO trash (id, transfer, transfer_id, item, connection, path, place, place_key, kind, created_at, mtime, replaced, erased, upload) VALUES (?, 0, '', 0, 'c_s3', ?, ?, ?, 'file', 0, ?, ?, ?, ?)",
				fmt.Sprint("i_", n), e.path, fmt.Sprint("x", n), fmt.Sprint("x", n), at, e.replaced, e.erased, e.upload)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	found, err = s.Versions(t.Context(), place("c_s3", "docs/a.txt"))
	var order []string
	for _, v := range found.Versions {
		order = append(order, v.ID)
	}
	if want := []string{kept[0].ID, "i_1", kept[1].ID, "i_0", "i_2"}; err != nil || !slices.Equal(order, want) || found.Kept != wire.VersionsKept || found.Refused != nil {
		t.Errorf("got %q, %+v, %v, want %q", order, found, err, want)
	}
	found, err = s.Versions(t.Context(), place("c_s3", "docs/gone.txt"))
	if err != nil || len(found.Versions) != 1 || found.Refused == nil || found.Refused.Code != wire.CodePathNotFound {
		t.Errorf("a file that is gone: %+v, %v", found, err)
	}

	// The list shows this one because of its time, although a thousand others were replaced after it.
	sooner := server.Put("docs/kept", "replaced first")
	if err := core.(*realCore).db.Write(t.Context(), func(tx *sql.Tx) error {
		for n := range mostVersions + 1 {
			at := first
			if n == 0 {
				at = sooner.Time
			}
			if _, err := tx.Exec("INSERT INTO trash (id, transfer, transfer_id, item, connection, path, place, place_key, kind, created_at, mtime, replaced) VALUES (?, 0, '', 0, 'c_s3', 'docs/a.txt', ?, ?, 'file', 0, ?, 1)",
				fmt.Sprint("i_many", n), "docs/kept", "docs/kept", fmt.Sprintf("%d %d", at.Unix(), at.Nanosecond())); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	found, err = s.Versions(t.Context(), place("c_s3", "docs/a.txt"))
	if err != nil || len(found.Versions) != mostVersions || found.Complete || !slices.ContainsFunc(found.Versions, func(v wire.FileVersion) bool { return v.ID == "i_many0" }) {
		t.Errorf("a full list: got %d versions, %t, %v", len(found.Versions), found.Complete, err)
	}
	saved, err := s.SaveVersion(t.Context(), "c_s3", wire.SaveVersion{Path: "docs/a.txt", Version: "i_many0", Name: "many"})
	if content, _ := os.ReadFile(fullPath(strings.TrimPrefix(saved.File, "/"))); err != nil || string(content) != "replaced first" {
		t.Errorf("one of a full list: got %+v with %q, %v", saved, content, err)
	}

	// Nobody knows whether the folder of this one is at x or at y.
	if err := core.(*realCore).db.Write(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO trash (id, transfer, transfer_id, item, connection, path, place, place_key, kind, created_at, replaced) VALUES ('i_moved', 0, '', 0, 'c_docs', 'x/b', 'x/t/b', 'x/t/b', 'file', 0, 1);
			INSERT INTO doubts (id, item, step, connection, source, target, ignore_case, last) VALUES ('i_x/1', 0, 'move', 'c_docs', 'x/t', 'y/t', 0, ?)`, int64(math.MaxInt64))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := errors.Join(os.WriteFile(home+"/in/b", nil, 0o600), os.Remove(home+"/in/key")); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		what, connection string
		v                wire.SaveVersion
		code             wire.Code
		field, text      string
	}{
		{"no version", "c_s3", wire.SaveVersion{Path: "docs/a.txt"}, wire.CodeBadRequest, "version", ""},
		{"no path", "c_s3", wire.SaveVersion{Version: "x"}, wire.CodeBadRequest, "path", "only files"},
		{"a folder", "c_s3", wire.SaveVersion{Path: "docs/", Version: "x"}, wire.CodeBadRequest, "path", ""},
		{"a path that is written in another way", "c_docs", wire.SaveVersion{Path: "docs//a.txt", Version: "x"}, wire.CodeBadRequest, "path", "empty names"},
		{"a way", "c_way", wire.SaveVersion{Path: "a", Version: "x"}, wire.CodeBadRequest, "path", ""},
		{"a name with a slash", "c_s3", wire.SaveVersion{Path: "docs/a.txt", Version: "x", Name: "../b"}, wire.CodeBadRequest, "name", ""},
		{"a name of our own", "c_s3", wire.SaveVersion{Path: "docs/a.txt", Version: "x", Name: ".fb-1.partial"}, wire.CodeBadRequest, "name", ""},
		{"half a path", "c_s3", wire.SaveVersion{Path: "docs/a.txt", Version: "x", Folder: "in"}, wire.CodeBadRequest, "folder", ""},
		{"a path that goes up", "c_s3", wire.SaveVersion{Path: "docs/a.txt", Version: "x", Folder: home + "/in/../docs"}, wire.CodeBadRequest, "folder", ""},
		{"no folder", "c_s3", wire.SaveVersion{Path: "docs/a.txt", Version: "x", Folder: home + "/none"}, wire.CodePathNotFound, "folder", "choose another one"},
		{"a file", "c_s3", wire.SaveVersion{Path: "docs/a.txt", Version: "x", Folder: home + "/in/b"}, wire.CodeNotAFolder, "folder", "choose another one"},
		{"a place of the engine", "c_s3", wire.SaveVersion{Path: "docs/a.txt", Version: old.Version, Folder: own}, wire.CodeBadRequest, "folder", "belongs to the engine"},
		{"a place that is gone", "c_s3", wire.SaveVersion{Path: "docs/a.txt", Version: old.Version, Name: "key"}, wire.CodeBadRequest, "name", "belongs to the engine"},
	} {
		saved, err := s.SaveVersion(t.Context(), test.connection, test.v)
		wantField(t, test.what, err, test.code, test.field, test.text)
		if saved.File != "" {
			t.Errorf("%s: got %+v", test.what, saved)
		}
	}
	for _, test := range []struct {
		what, connection string
		v                wire.SaveVersion
		code             wire.Code
		text             string
	}{
		{"a version of nobody", "c_s3", wire.SaveVersion{Path: "docs/a.txt", Version: "x"}, wire.CodePathNotFound, "look at the list again"},
		{"what the server cannot have", "c_docs", wire.SaveVersion{Path: "İş.txt", Version: "x", Folder: home + "/in"}, wire.CodePathNotFound, "look at the list again"},
		{"one in a folder that was moved, or not", "c_docs", wire.SaveVersion{Path: "x/b", Version: "i_moved", Folder: home + "/in"}, wire.CodePathNotFound, "nobody knows yet where this version is"},
		{"no connection", "c_none", wire.SaveVersion{Path: "a", Version: "x"}, wire.CodeNotFound, ""},
	} {
		if _, err := s.SaveVersion(t.Context(), test.connection, test.v); wire.CodeOf(err) != test.code || !strings.Contains(err.Error(), test.text) {
			t.Errorf("%s: got %v", test.what, err)
		}
	}
	if entries, err := os.ReadDir(own); err != nil || len(entries) > 0 {
		t.Errorf("the folder of the engine has %v, %v", entries, err)
	}
}

// Through a connection that is built on another one, the versions of the service are those of the file below, and what filebridge has replaced
// is there for the connection through which it was replaced.
func TestVersionsThroughLenses(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // the name of the same on Windows
	server := s3test.Start(t)
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	server.Put("docs/a.txt", "one")
	server.Put("docs/a.txt", "two")
	connections := store.NewMemory()
	for _, c := range []store.Connection{
		{ID: "c_s3", Type: "s3", Root: s3test.Bucket, Options: server.Options()},
		{ID: "c_cloud", Type: "alias", BuildsOn: []wire.Reference{{Connection: "c_s3", Path: "docs"}}},
		{ID: "c_here", Type: "alias", BuildsOn: []wire.Reference{{Connection: wire.LocalID, Path: inBuiltIn(home)}}},
		{ID: "c_vault", Label: "Vault", Type: "crypt", BuildsOn: []wire.Reference{{Connection: wire.LocalID, Path: inBuiltIn(home) + "/vault"}}},
	} {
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
	if err := errors.Join(os.MkdirAll(home+"/docs", 0o700), os.Mkdir(home+"/in", 0o700), os.Mkdir(home+"/new", 0o700), os.Mkdir(home+"/vault", 0o700),
		os.WriteFile(home+"/docs/b.txt", []byte("old"), 0o600), os.WriteFile(home+"/new/b.txt", []byte("newer"), 0o600)); err != nil {
		t.Fatal(err)
	}
	transfer, err := core.Transfers().Create(t.Context(), wire.NewTransfer{OnConflict: wire.Replace, Sources: wire.Sources(wire.Location{Connection: "c_here", Path: "new/b.txt"}),
		Target: &wire.Location{Connection: "c_here", Path: "docs"}})
	for end := time.Now().Add(20 * time.Second); err == nil && transfer.State != wire.TransferFinished; transfer, err = core.Transfers().Get(t.Context(), transfer.ID) {
		if time.Now().After(end) {
			t.Fatalf("the copy does not end: %+v", transfer)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err != nil || transfer.Files.Replaced != 1 {
		t.Fatalf("%+v, %v", transfer, err)
	}
	for _, test := range []struct{ connection, path, saved, content string }{{"c_cloud", "a.txt", "a.txt", "one"}, {"c_here", "docs/b.txt", "b.txt", "old"}} {
		found, err := s.Versions(t.Context(), wire.Location{Connection: test.connection, Path: test.path})
		if err != nil || len(found.Versions) == 0 {
			t.Fatalf("%s: got %+v, %v", test.connection, found, err)
		}
		saved, err := s.SaveVersion(t.Context(), test.connection, wire.SaveVersion{Path: test.path, Version: found.Versions[len(found.Versions)-1].ID, Name: test.saved, Folder: home + "/in"})
		if content, _ := os.ReadFile(home + "/in/" + test.saved); err != nil || string(content) != test.content {
			t.Errorf("%s: saved %+v with %q, %v", test.connection, saved, content, err)
		}
	}
	_, err = s.SaveVersion(t.Context(), "c_cloud", wire.SaveVersion{Path: "a.txt", Version: "x", Folder: home + "/vault"})
	wantField(t, "past an encrypted folder", err, wire.CodeBadRequest, "folder", "Use “Vault”")
	if at, err := s.LinksAt(t.Context(), wire.Location{Connection: "c_cloud", Path: "a.txt"}, wire.File); err != nil || at.Offer.Refused == nil || at.Offer.Refused.Code != wire.CodeNotSupported || !strings.Contains(at.Offer.Refused.Message, "is built on another connection") {
		t.Errorf("a link: %+v, %v", at, err)
	}
}
