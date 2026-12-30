package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	ourNames "github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (s *fakeServices) Versions(_ context.Context, at wire.Location) (wire.FileVersions, error) {
	s.asked = append(s.asked, "versions "+at.Connection+":"+at.Path)
	return s.versions, s.whyNot()
}

func (s *fakeServices) SaveVersion(_ context.Context, connection string, v wire.SaveVersion) (wire.SavedVersion, error) {
	s.asked = append(s.asked, fmt.Sprintf("save %s:%s %s %q %q", connection, v.Path, v.Version, v.Folder, v.Name))
	return wire.SavedVersion{File: "/in/a␊b.txt"}, s.whyNot()
}

func (s *fakeServices) whyNot() error {
	err := s.noVersion
	if wire.CodeOf(err) == wire.CodeTrustRequired { // only until somebody has answered
		s.noVersion = nil
	}
	return err
}

// The web screens use the same table.
func TestVersionsLikeTheWebScreens(t *testing.T) {
	table, err := os.ReadFile("../../ui/src/lib/versions.cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name        string
		Found       wire.FileVersions
		What, Notes []string
	}
	if err := json.Unmarshal(table, &cases); err != nil || len(cases) < 8 {
		t.Fatalf("%d cases, %v", len(cases), err)
	}
	for _, c := range cases {
		var what []string
		for _, v := range c.Found.Versions {
			what = append(what, whatVersion(v))
		}
		if got := versionNotes(c.Found); !slices.Equal(got, c.Notes) || !slices.Equal(what, append([]string(nil), c.What...)) {
			t.Errorf("%s: got %q and\n%s\nwant %q and\n%s", c.Name, what, strings.Join(got, "\n"), c.What, strings.Join(c.Notes, "\n"))
		}
	}
}

func TestVersionsCommand(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 30, 15, 0, time.Local)
	f := startFake(t)
	f.services.versions = wire.FileVersions{Complete: true, Kept: wire.VersionsNotKept, Versions: []wire.FileVersion{
		{ID: "3", Time: &at, Size: new(int64(5)), Current: true}, {ID: "2", Time: &at, Deleted: true}, {ID: "i_1", Trash: "i_1"},
	}}
	r := f.run(t, "", "versions", "c_1:docs/a.txt")
	if want := "VERSION  TIME                 SIZE  WHAT\n3        2026-12-01 10:30:15  5 B   Current\n2        2026-12-01 10:30:15  -     Deleted\ni_1      -                    -     Replaced by filebridge\n"; r.code != exitOK || r.out != want {
		t.Errorf("got %+v, want\n%s", r, want)
	}
	contains(t, "versions", r.errOut, "does not keep old versions of this file any more")
	if r := f.run(t, "", "--json", "versions", "c_1:docs/a.txt"); r.code != exitOK || !strings.HasPrefix(r.out, `{"versions":[{"id":"3",`) || r.errOut != "" {
		t.Errorf("as JSON: %+v", r)
	}

	work := t.TempDir()
	t.Chdir(work)
	if err := os.Mkdir("folder", 0o700); err != nil {
		t.Fatal(err)
	}
	work, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	kept := func(folder string) string { return "/" + strings.TrimSuffix(ours(folder), "/") } // as in wire.Connection.DownloadTo
	for _, test := range []struct{ file, folder, name string }{
		{"", "", ""}, {"old.txt", kept(work), "old.txt"}, {"folder", kept(work + "/folder"), ""}, {"new/", kept(work + "/new"), ""},
		{"folder/a\nb", kept(work + "/folder"), "a␊b"}, {"/x", kept("/"), "x"}, {"a:b", kept(work), "a:b"},
	} {
		if onWindows && strings.ContainsAny(test.file, "\n:") {
			continue // no name there can have one
		}
		f.services.asked = nil
		args := []string{"versions", "save", "c_1:docs/a.txt", "2"}
		if test.file != "" {
			args = append(args, test.file)
		}
		r := f.run(t, "", args...)
		if want := fmt.Sprintf("save c_1:docs/a.txt 2 %q %q", test.folder, test.name); r.code != exitOK || !slices.Equal(f.services.asked, []string{want}) {
			t.Errorf("%q: got %+v, asked %q, want %q", test.file, r, f.services.asked, want)
		}
		if want := escape(ourNames.OnThisComputer(toDisk("in/a␊b.txt"))) + "\n"; r.out != want {
			t.Errorf("%q: printed %q, want %q", test.file, r.out, want)
		}
	}
	for _, args := range [][]string{{"versions"}, {"versions", "save", "c_1:a"}, {"versions", "save", "c_1:a", "2", ""}} {
		f.services.asked = nil
		if r := f.run(t, "", args...); r.code != exitUsage || f.services.asked != nil {
			t.Errorf("%q: got %+v, asked %q", args, r, f.services.asked)
		}
	}
	f.services.noVersion = wire.Errorf(wire.CodeRemoteDenied, "this key may not")
	for _, args := range [][]string{{"versions", "c_1:a"}, {"versions", "save", "c_1:a", "2"}} {
		if r := f.run(t, "", args...); r.code != exitError || r.out != "" || !strings.Contains(r.errOut, "this key may not") {
			t.Errorf("%q: got %+v", args, r)
		}
	}
}
