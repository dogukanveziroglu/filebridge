package lens

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/crypt"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/obscure"
)

func at(place string) wire.Location {
	connection, path, _ := strings.Cut(place, ":")
	return wire.Location{Connection: connection, Path: path}
}

func on(places ...string) (all []wire.Reference) {
	for _, place := range places {
		name, rest, isNamed := strings.Cut(place, "=")
		if !isNamed {
			name, rest = "", place
		}
		at := at(rest)
		all = append(all, wire.Reference{Connection: at.Connection, Path: at.Path, Name: name})
	}
	return all
}

func text(all ...wire.Location) string {
	var places []string
	for _, at := range all {
		places = append(places, at.Connection+":"+at.Path)
	}
	return strings.Join(places, " ")
}

// newTable has two servers, and connections of each type that are built on them and on each other. An encrypted folder has no key yet.
func newTable(t *testing.T) (*Table, *store.Memory) {
	t.Helper()
	s := store.NewMemory()
	for _, c := range []store.Connection{
		{ID: "nas", Type: "sftp", Root: "/srv"},
		{ID: "box", Type: "webdav"},
		{ID: "docs", Type: "alias", BuildsOn: on("nas:work/docs")},
		{ID: "all", Type: "hasher", BuildsOn: on("nas:")},
		{ID: "deep", Type: "alias", BuildsOn: on("docs:2026")},
		{ID: "both", Type: "combine", BuildsOn: on("home=docs:", "cloud=box:team", "more=nas:work", "whole=box:")},
		{ID: "side", Type: "alias", BuildsOn: on("both:")},
		{ID: "part", Type: "alias", BuildsOn: on("both:cloud")},
		{ID: "union", Type: "union", BuildsOn: on("docs:a", "box:b")},
		{ID: "chunks", Type: "chunker", BuildsOn: on("nas:chunks")},
		{ID: "vault", Label: "Vault", Type: "crypt", BuildsOn: on("nas:backup/vault")},
		{ID: "old", Type: "alias", Options: map[string]string{"remote": "nas:x"}},
		{ID: "orphan", Type: "alias", BuildsOn: on("gone:x")},
		{ID: "l1", Type: "alias", BuildsOn: on("nas:1")},
	} {
		if err := s.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	for n := 2; n <= Most+1; n++ {
		if err := s.Add(store.Connection{ID: fmt.Sprint("l", n), Type: "alias", BuildsOn: on(fmt.Sprintf("l%d:%d", n-1, n))}); err != nil {
			t.Fatal(err)
		}
	}
	return New(s, func(store.Connection) {}), s
}

func TestBelow(t *testing.T) {
	table, _ := newTable(t)
	for from, want := range map[string]struct {
		to, base string
		isPart   bool
		code     wire.Code
	}{
		"nas:a/b":        {to: "nas:a/b"},
		"nas:../b":       {to: "nas:../b"}, // the server says what is wrong with it
		"local:a":        {to: "local:a"},
		"spool:7":        {to: "spool:7"},
		"old:a":          {to: "old:a"}, // rclone opens it
		"union:a":        {to: "union:a"},
		"docs:":          {to: "nas:work/docs", base: "work/docs"},
		"docs:a/b":       {to: "nas:work/docs/a/b", base: "work/docs"},
		"docs:a//b/":     {to: "nas:work/docs/a//b/", base: "work/docs"}, // an object store can have such names
		"all:a":          {to: "nas:a"},
		"deep:x":         {to: "nas:work/docs/2026/x", base: "work/docs/2026"},
		"both:home":      {to: "nas:work/docs", base: "work/docs", isPart: true},
		"both:cloud/a/b": {to: "box:team/a/b", base: "team"},
		"side:cloud":     {to: "box:team", base: "team", isPart: true},
		"side:cloud/a":   {to: "box:team/a", base: "team"},
		"part:":          {to: "box:team", base: "team"},
		"part:a":         {to: "box:team/a", base: "team"},
		"l10:x":          {to: "nas:1/2/3/4/5/6/7/8/9/10/x", base: "1/2/3/4/5/6/7/8/9/10"},
		"both:Home":      {code: wire.CodePathNotFound},
		"both:other/a":   {code: wire.CodePathNotFound},
		"both:cloud/":    {code: wire.CodeBadRequest},
		"docs:../x":      {code: wire.CodeBadRequest},
		"docs:a/．．/．．/x": {code: wire.CodeBadRequest},
		"docs:/a":        {code: wire.CodeBadRequest},
		"all:../x":       {code: wire.CodeBadRequest},
		"all:a/．．":       {code: wire.CodeBadRequest},
		"both:home/../x": {code: wire.CodeBadRequest},
		"both:．．/x":      {code: wire.CodeBadRequest},
		"l11:x":          {code: wire.CodeOptionInvalid},
		"none:x":         {code: wire.CodeNotFound},
		"orphan:x":       {code: wire.CodeNotFound},
	} {
		p, err := table.Below(t.Context(), at(from), wire.File)
		if want.code != "" {
			if wire.CodeOf(err) != want.code || err == nil {
				t.Errorf("%s: got %s, %v; want %s", from, text(p.Location), err, want.code)
			}
			continue
		}
		if err != nil || p.Location != at(want.to) || p.Asked != at(from) || p.Base != want.base || p.IsPart != want.isPart || p.Parts != nil || p.IsSealed() {
			t.Errorf("%s: got %+v, %v; want %+v", from, p, err, want)
		}
		if forms, err := table.Forms(t.Context(), at(from)); err != nil || len(forms) != 1 || forms[0].Location != p.Location {
			t.Errorf("%s: %d forms, %v", from, len(forms), err)
		}
	}
	for _, from := range []string{"both:", "side:"} {
		p, err := table.Below(t.Context(), at(from), wire.Folder)
		if err != nil || len(p.Parts) != 4 || p.Location != (wire.Location{}) || p.IsPart {
			t.Errorf("%s: got %+v, %v", from, p, err)
		}
		listing := p.List(wire.Listing{})
		if !listing.Complete || len(listing.Entries) != 4 || listing.Entries[1].Name != "cloud" || listing.Entries[1].Path != "cloud" || listing.Entries[1].Kind != wire.Folder {
			t.Errorf("%s: the list is %+v", from, listing)
		}
	}
}

func TestDependsAndCovers(t *testing.T) {
	table, _ := newTable(t)
	for from, want := range map[string]struct {
		depends string
		covers  string // of a file
		folder  string // if it is another one
	}{
		"nas:a":        {"nas", "nas:a", ""},
		"deep:a":       {"deep docs nas", "nas:work/docs/2026/a", ""},
		"both:":        {"both", "nas:work/docs box:team nas:work box:", ""},
		"both:cloud/a": {"both box", "box:team/a", ""},
		"side:home":    {"side both docs nas", "nas:work/docs", ""},
		"union:x":      {"union", "nas:work/docs/a/x box:b/x", ""},
		"chunks:a/b":   {"chunks", "nas:chunks/a", "nas:chunks/a/b"},
		"chunks:b":     {"chunks", "nas:chunks", "nas:chunks/b"},
		"both:none/a":  {"both", "both:none/a", ""}, // only the place itself is known
		"orphan:a":     {"orphan", "orphan:a", ""},
		"none:a":       {"none", "none:a", ""},
	} {
		if got := strings.Join(table.Depends(at(from)), " "); got != want.depends {
			t.Errorf("%s depends on %q, want %q", from, got, want.depends)
		}
		if got := text(table.Covers(at(from), wire.File)...); got != want.covers {
			t.Errorf("%s covers %q, want %q", from, got, want.covers)
		}
		folder := want.folder
		if folder == "" {
			folder = want.covers
		}
		if got := text(table.Covers(at(from), wire.Folder)...); got != folder {
			t.Errorf("the folder %s covers %q, want %q", from, got, folder)
		}
	}
}

// Whoever has done something at one place asks at which others somebody sees that: at the server, and through every connection that leads there.
func TestSeenAt(t *testing.T) {
	table, s := newTable(t)
	for _, c := range []store.Connection{
		{ID: "disk", Type: "local", Root: "/data/disk"},
		{ID: "mine", Type: "local", Root: "/data"},
		{ID: "own", Type: "alias", BuildsOn: on("mine:disk/own")},
	} {
		if err := s.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	for from, want := range map[string]string{
		"nas:work/docs/2026/a": "all:work/docs/2026/a both:home/2026/a both:more/docs/2026/a deep:a docs:2026/a side:home/2026/a side:more/docs/2026/a",
		"deep:a":               "all:work/docs/2026/a both:home/2026/a both:more/docs/2026/a docs:2026/a nas:work/docs/2026/a side:home/2026/a side:more/docs/2026/a",
		"nas:WORK/x":           "all:WORK/x both:more/x side:more/x", // nobody has asked the server whether that is the same folder
		"nas:other":            "all:other",
		"nas:work":             "all:work both:home both:more deep: docs: side:home side:more union:", // with all that is in it
		"box:b/x":              "both:whole/b/x side:whole/b/x union:x",
		"box:team/x":           "both:cloud/x both:whole/team/x part:x side:cloud/x side:whole/team/x",
		"nas:chunks/a/b":       "all:chunks/a/b", // in the other connection it has other names
		"nas:backup":           "all:backup vault:",
		"local:data/disk/own":  "disk:own mine:disk/own own:",
		"own:x":                "disk:own/x local:data/disk/own/x mine:disk/own/x",
		"none:a":               "",
	} {
		all := table.SeenAt(at(from), wire.File)
		if all[0] != at(from) {
			t.Errorf("%s is first seen at %s", from, text(all[0]))
		}
		slices.SortFunc(all, func(a, b wire.Location) int { return strings.Compare(text(a), text(b)) })
		if got := strings.TrimSpace(strings.Replace(" "+text(all...)+" ", " "+from+" ", " ", 1)); got != want {
			t.Errorf("%s is also seen at %q, want %q", from, got, want)
		}
	}
	if got := text(table.SeenAt(at("nas:chunks/a/b"), wire.Folder)...); !strings.Contains(got, "chunks:a/b") {
		t.Errorf("a folder is seen at %q", got)
	}
	locked := New(silentStore{brokenStore{s, store.Locked}, t}, func(store.Connection) {})
	if got := text(locked.SeenAt(at("local:a"), wire.File)...); got != "local:a" {
		t.Errorf("with a locked store, local:a is seen at %q", got)
	}
}

func TestMeet(t *testing.T) {
	table, _ := newTable(t)
	for _, test := range []struct{ thing, folder, one, other string }{
		{"nas:a", "nas:b", "nas:a", "nas:b"},
		{"docs:a", "docs:b", "docs:a", "docs:b"}, // both ways are the same from the beginning
		{"docs:a", "docs:", "docs:a", "docs:"},
		{"docs:a", "nas:b", "nas:work/docs/a", "nas:b"},
		{"nas:a", "docs:", "nas:a", "nas:work/docs"},
		{"deep:a", "docs:b", "docs:2026/a", "docs:b"},
		{"deep:a", "all:b", "nas:work/docs/2026/a", "nas:b"},
		{"both:home/a", "both:more/b", "nas:work/docs/a", "nas:work/b"}, // two parts at one server
		{"both:home/a", "both:home/b", "both:home/a", "both:home/b"},
		{"both:cloud/a", "part:", "both:cloud/a", "both:cloud"},
		{"both:cloud/a", "both:home", "", ""},
		{"nas:a", "box:b", "", ""},
		{"nas:", "nas:b", "", ""},
		{"docs:", "nas:b", "", ""},
		{"both:home", "nas:b", "", ""},
		{"side:home", "side:more", "", ""},
		{"nas:a", "both:", "", ""},
		{"none:a", "none:b", "none:a", "none:b"},
		{"none:a", "nas:b", "", ""},
	} {
		one, other, ok := table.Meet(at(test.thing), at(test.folder))
		if ok != (test.one != "") || ok && (one != at(test.one) || other != at(test.other)) {
			t.Errorf("%s and %s: got %s, %v", test.thing, test.folder, text(one, other), ok)
		}
	}
}

func TestBuiltOnAndPast(t *testing.T) {
	table, s := newTable(t)
	for places, want := range map[string]string{
		"nas:work":           "both deep docs side union",
		"nas:WORK/Docs":      "both deep docs side union", // nobody has asked the server whether that is the same folder
		"box:":               "both part side union",
		"nas:backup":         "vault",
		"nas:backup/vault":   "vault",
		"nas:backup/vault/a": "",
		"nas:backup/vau":     "",
		"docs:2026":          "deep",
		"both:cloud":         "both part side",
		"nas:chunks box:b":   "chunks union",
		"local:":             "",
	} {
		var all []wire.Location
		for place := range strings.FieldsSeq(places) {
			all = append(all, at(place))
		}
		got, err := table.BuiltOn(all...)
		slices.Sort(got)
		if err != nil || strings.Join(got, " ") != want {
			t.Errorf("on %s: %q, %v; want %q", places, got, err, want)
		}
	}
	for id, want := range map[string]string{"vault": "Vault", "nas": "nas", "gone": "gone", "local": "This computer"} {
		if got := table.Label(id); got != want {
			t.Errorf("%s is called %q", id, got)
		}
	}
	if err := s.Add(store.Connection{ID: "again", Type: "alias", BuildsOn: on("nas:backup")}); err != nil {
		t.Fatal(err)
	}
	for place, want := range map[string]string{
		"nas:backup/vault": "vault", "nas:backup/vault/a/b": "vault", "again:vault/a": "vault", "nas:BACKUP/vault": "vault",
		"nas:backup": "", "again:": "", "again:other": "", "nas:backup/vault2": "", "vault:a": "", "box:backup/vault": "",
	} {
		if got, err := table.Past(at(place), "", time.Time{}); err != nil || got != want {
			t.Errorf("%s is past %q, %v; want %q", place, got, err, want)
		}
	}
	for place, want := range map[string]string{
		"nas:backup": "vault", "nas:Backup/VAULT": "vault", "nas:": "vault", "again:": "vault", "again:vault": "vault",
		"nas:backup/vault/a": "", "vault:a": "", "nas:backup/vau": "", "nas:work": "", "box:backup": "",
	} {
		if got, err := table.Holds(at(place), time.Time{}); err != nil || strings.Join(got, " ") != want {
			t.Errorf("%s holds %q, %v; want %q", place, got, err, want)
		}
	}
	if got, err := table.Holds(at("nas:"), time.Now()); err != nil || len(got) != 0 {
		t.Errorf("since a moment ago, there are %q, %v", got, err)
	}

	locked := New(brokenStore{s, store.Locked}, func(store.Connection) {})
	if ids, err := locked.BuiltOn(at("nas:backup")); wire.CodeOf(err) != wire.CodeStoreLocked {
		t.Errorf("with a locked store: %q, %v", ids, err)
	}
	if id, err := locked.Past(at("nas:backup/vault/a"), "", time.Time{}); wire.CodeOf(err) != wire.CodeStoreLocked {
		t.Errorf("with a locked store: past %q, %v", id, err)
	}
	if ids, err := locked.Holds(at("nas:backup"), time.Time{}); err != nil || len(ids) != 0 { // files of this computer do not wait for it
		t.Errorf("with a locked store: holds %q, %v", ids, err)
	}
	if got := text(locked.Covers(at("docs:a"), "")...); got != "docs:a" {
		t.Errorf("with a locked store, docs:a covers %q", got)
	}
	if _, _, ok := locked.Meet(at("docs:a"), at("nas:")); ok {
		t.Error("with a locked store, two connections meet")
	}
	if _, err := locked.Passes(t.Context(), at("docs:a")); wire.CodeOf(err) != wire.CodeStoreLocked { // and Depends says only docs
		t.Errorf("with a locked store: %v", err)
	}
	if ids, err := table.Passes(t.Context(), at("deep:a")); err != nil || !slices.Equal(ids, table.Depends(at("deep:a"))) {
		t.Errorf("passes %q, %v", ids, err)
	}
	none := New(brokenStore{s, store.Uninitialised}, func(store.Connection) {})
	if ids, err := none.BuiltOn(at("local:home")); err != nil || len(ids) > 0 {
		t.Errorf("without a store: %q, %v", ids, err)
	}
}

// Links and other connections lead to the folders of this computer. A folder can be saved with a link on the way to it, and it is one folder all
// the same. No disk is asked for that because of a place at a server.
func TestLinksOnThisComputer(t *testing.T) {
	table, s := newTable(t)
	for _, c := range []store.Connection{
		{ID: "me", Type: "alias", BuildsOn: on("local:home/me")},
		{ID: "safe", Type: "crypt", BuildsOn: on("me:docs/safe")},
		{ID: "disk", Type: "local", Root: "/data"},
		{ID: "mine", Type: "local", Root: "/home/me"},
		{ID: "own", Type: "crypt", BuildsOn: on("mine:docs/own")},
	} {
		if err := s.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	var asked atomic.Int32
	table.WithoutLinks = func(is wire.Location) wire.Location { // home/me/docs is a link to data/docs
		asked.Add(1)
		if root := map[string]string{"disk": "data", "mine": "home/me"}[is.Connection]; root != "" {
			is = at("local:" + below(root, is.Path))
		}
		if rest, ok := strings.CutPrefix(is.Path+"/", "home/me/docs/"); ok {
			is.Path = strings.TrimSuffix("data/docs/"+rest, "/")
		}
		return is
	}
	for place, want := range map[string]string{
		"local:home/me/docs/safe/a": "safe", "local:data/docs/safe": "safe", "me:docs/safe/a": "safe", "disk:docs/safe/a": "safe", "mine:docs/safe/a": "safe",
		"local:home/me/docs/own/a": "own", "local:data/docs/own": "own", "me:docs/own": "own", "disk:docs/own/a": "own", "mine:docs/own": "own",
		"local:data/docs": "", "local:data/safe": "", "disk:": "", "me:docs/other": "", "nas:docs/safe": "",
	} {
		if got, err := table.Past(at(place), wire.Folder, time.Time{}); err != nil || got != want {
			t.Errorf("%s is past %q, %v; want %q", place, got, err, want)
		}
	}
	for place, want := range map[string]string{
		"local:data": "own safe", "local:data/docs/safe": "safe", "local:home/me/docs": "own safe", "local:home/me": "me own safe", "mine:docs": "own safe", "disk:docs/own": "own", "mine:": "me own safe",
		"local:data/other": "", "mine:docs/other": "", "nas:docs": "",
	} {
		got, err := table.BuiltOn(at(place))
		if slices.Sort(got); err != nil || strings.Join(got, " ") != want {
			t.Errorf("on %s: %q, %v; want %q", place, got, err, want)
		}
	}
	if got := text(table.Real(at("me:docs/safe"), at("me:photos"), at("mine:docs/own"), at("nas:docs"))...); got != "local:data/docs/safe local:home/me/docs/own local:data/docs/own" {
		t.Errorf("the other paths are %s", got)
	}
	for thing, want := range map[string]string{"me:docs/safe/a": "local:data/docs/safe/a", "me:docs": "", "mine:docs": "local:home/me/docs", "disk:": "local:data", "nas:docs/a": ""} { // a link goes as a link
		if got := text(table.Paths(at(thing), at("nas:"))[at(thing)]...); got != want {
			t.Errorf("the other paths of %s are %q, want %q", thing, got, want)
		}
	}
	asked.Store(0)
	past, err := table.Past(at("nas:backup/vault/a"), wire.File, time.Time{})
	ids, onErr := table.BuiltOn(at("nas:backup"))
	if err != nil || past != "vault" || onErr != nil || !slices.Equal(ids, []string{"vault"}) || asked.Load() != 0 {
		t.Errorf("past %q, %v; %q, %v; the disk was asked %d times about a place at a server", past, err, ids, onErr, asked.Load())
	}
}

// A network drive that does not answer can have many folders on which something is built, and nobody waits for one after the other.
func TestDisksAreAskedAtTheSameTime(t *testing.T) {
	table, s := newTable(t)
	const folders = 5
	for i := range folders {
		if err := s.Add(store.Connection{ID: fmt.Sprint("safe", i), Type: "crypt", BuildsOn: on(fmt.Sprintf("local:drive/%d", i))}); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	for what, ask := range map[string]func() error{
		"BuiltOn": func() error { _, err := table.BuiltOn(at("local:home/a")); return err },
		"Past":    func() error { _, err := table.Past(at("local:home/a"), wire.File, time.Time{}); return err },
	} {
		all, asked := make(chan struct{}), atomic.Int32{}
		table.WithoutLinks = func(is wire.Location) wire.Location {
			if strings.HasPrefix(is.Path, "drive/") {
				if asked.Add(1) == folders {
					close(all)
				}
				select {
				case <-all:
				case <-ctx.Done():
					t.Errorf("%s: %s is asked, and not all %d together", what, is.Path, folders)
				}
			}
			return is
		}
		if err := ask(); err != nil || asked.Load() != folders {
			t.Errorf("%s: %v, and %d folders were asked", what, err, asked.Load())
		}
	}
}

// The queue asks these in each of its passes, and holds a lock. Every question to a locked store could be a window that asks for a password.
func TestLockedStoreIsNotAsked(t *testing.T) {
	_, s := newTable(t)
	silent := New(silentStore{brokenStore{s, store.Locked}, t}, func(store.Connection) {})
	if got := silent.Depends(at("docs:a")); !slices.Equal(got, []string{"docs"}) {
		t.Errorf("docs:a depends on %q", got)
	}
	if _, _, ok := silent.Meet(at("docs:a"), at("docs:b")); !ok || silent.Label("vault") != "vault" || text(silent.Covers(at("vault:a"), "")...) != "vault:a" {
		t.Error("a place is not itself any more")
	}
}

type brokenStore struct {
	*store.Memory
	state store.State
}

var errLocked = wire.Errorf(wire.CodeStoreLocked, "locked")

func (b brokenStore) State() store.State                       { return b.state }
func (b brokenStore) Connections() ([]store.Connection, error) { return nil, errLocked }
func (b brokenStore) Connection(string) (store.Connection, error) {
	return store.Connection{}, errLocked
}

// silentStore is locked, and each question to it would ask the user for a password.
type silentStore struct {
	brokenStore
	t *testing.T
}

func (s silentStore) Connection(id string) (store.Connection, error) {
	s.t.Errorf("somebody has asked for %s, and the store for its key", id)
	return s.brokenStore.Connection(id)
}

func (table *Table) must(t *testing.T, place string, kind wire.EntryKind) Place {
	t.Helper()
	p, err := table.Below(t.Context(), at(place), kind)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// What comes from the server has the names and the paths that the user knows.
func TestTurnBack(t *testing.T) {
	table, _ := newTable(t)
	size := int64(3)
	for from, want := range map[string]string{
		"docs:a":          "a a",
		"docs:":           " ",
		"docs:x/a":        "a x/a",
		"both:cloud/x/a":  "a cloud/x/a",
		"both:cloud":      "cloud cloud",
		"side:cloud/a":    "a cloud/a",
		"nas:work/docs/a": "a work/docs/a",
	} {
		p := table.must(t, from, wire.File)
		name := p.Path[strings.LastIndex(p.Path, "/")+1:]
		got := p.Entry(wire.Entry{Name: name, Path: p.Path, Kind: wire.File, Size: &size})
		if got.Name+" "+got.Path != want {
			t.Errorf("%s: got %q at %q", from, got.Name, got.Path)
		}
		if from != "both:cloud" && (got.Kind != wire.File || *got.Size != 3) {
			t.Errorf("%s: got %+v", from, got)
		}
	}
	p := table.must(t, "docs:x", wire.Folder)
	below := wire.Listing{Entries: []wire.Entry{{Name: "a", Path: "work/docs/x/a", Kind: wire.File}, {Name: "\xff", Path: "work/docs/x/\xff", PathB64: "?", Kind: wire.File}},
		Warnings: []string{`"work/docs/x/b" is left out`}, Lost: "cannot read work/docs/x/c", Dead: []string{"d"}}
	got := p.List(below)
	if got.Entries[0].Path != "x/a" || got.Entries[1].Path != "x/\xff" || got.Entries[1].PathB64 != "eC__" || got.Warnings[0] != `"x/b" is left out` || got.Lost != "cannot read x/c" || got.Dead[0] != "d" {
		t.Errorf("the list is %+v", got)
	}
	if below.Entries[0].Path != "work/docs/x/a" || below.Warnings[0] != `"work/docs/x/b" is left out` {
		t.Errorf("the list below has changed: %+v", below)
	}
	if got := p.Above("work/docs/x/.filebridge-trash/t_1"); got != "x/.filebridge-trash/t_1" {
		t.Errorf("the trash is at %q", got)
	}
	if got := table.must(t, "docs:", wire.Folder).Above("work/docs/.filebridge-trash/t_1"); got != ".filebridge-trash/t_1" {
		t.Errorf("the trash is at %q", got)
	}
}

func TestTexts(t *testing.T) {
	table, _ := newTable(t)
	for _, test := range []struct{ place, text, want string }{
		{"docs:x", `"work/docs/x" does not exist`, `"x" does not exist`},
		{"docs:x", `“work/docs/x/y”: no`, `“x/y”: no`},
		{"docs:x", `cannot read work/docs/x: denied`, `cannot read x: denied`},
		{"docs:x", `"work/docs" does not exist`, `"work/docs" does not exist`}, // it has no other name
		{"docs:x", `/srv/work/docs/x and my-work/docs/x`, `/srv/work/docs/x and my-work/docs/x`},
		{"docs:x", `homework/docs/x`, `homework/docs/x`},
		{"docs:x", `work/docs2/x`, `work/docs2/x`},
		{"both:cloud/a", `"team" and "team/a" of the team`, `"cloud" and "cloud/a" of the team`},
		{"both:cloud/a", `"steam/a"`, `"steam/a"`},
		{"both:whole/a/b", `"a/b", "a" and a/c, but not b/a/b`, `"whole/a/b", "whole/a" and whole/a/c, but not b/a/b`},
		{"all:x", `"x"`, `"x"`},
		{"nas:x", `"x"`, `"x"`},
	} {
		if got := table.must(t, test.place, wire.File).Text(test.text); got != test.want {
			t.Errorf("%s: got %s, want %s", test.place, got, test.want)
		}
	}
	// What was turned already is a path at the server too, and must not be turned once more.
	both := []Place{table.must(t, "docs:work/docs/x", wire.File), table.must(t, "docs:work/docs/y", wire.File)}
	if got, want := both[0].Text(`"work/docs/work/docs/x" is not "work/docs/work/docs/y"`, both[1]), `"work/docs/x" is not "work/docs/y"`; got != want {
		t.Errorf("about two places: got %s, want %s", got, want)
	}
	if err := table.store.Add(store.Connection{ID: "odd", Type: "alias", BuildsOn: on("nas:a\"b")}); err != nil {
		t.Fatal(err)
	}
	if got := table.must(t, "odd:x", wire.File).Text(fmt.Sprintf("%q is missing", `a"b/x`)); got != `"x" is missing` {
		t.Errorf("in quotes: %s", got)
	}
}

func TestErrors(t *testing.T) {
	table, _ := newTable(t)
	p := table.must(t, "docs:x", wire.File)
	cause := errors.New("cause")
	missing := wire.Errorf(wire.CodePathNotFound, "%q does not exist%w", "work/docs/x", cause).WithField("path")
	refused := wire.Errorf(wire.CodeRemoteAuthFailed, "no")
	for what, err := range map[string]error{"alone": missing, "inside": fmt.Errorf("around: %w", missing)} {
		got := p.Error(err)
		e, ok := errors.AsType[*wire.Error](got)
		if !ok || e.Message != `"x" does not existcause` || e.Details.Field != "path" || e.Details.Connection != "" || !errors.Is(got, cause) || wire.CodeOf(got) != wire.CodePathNotFound {
			t.Errorf("%s: got %+v", what, got)
		}
	}
	if missing.Message != `"work/docs/x" does not existcause` {
		t.Errorf("the error has changed: %v", missing)
	}
	if e, _ := errors.AsType[*wire.Error](p.Error(refused)); e.Details == nil || e.Details.Connection != "nas" || refused.Details != nil {
		t.Errorf("got %+v of %+v", e, refused)
	}
	gate := wire.Errorf(wire.CodeRemoteAuthFailed, "no")
	gate.Details = &wire.Details{Connection: "gate"} // a server on the way
	if e, _ := errors.AsType[*wire.Error](p.Error(gate)); e.Details.Connection != "gate" {
		t.Errorf("got %+v", e.Details)
	}
	for _, err := range []error{nil, cause, context.Canceled, refused} {
		if got := table.must(t, "nas:x", wire.File).Error(err); got != err {
			t.Errorf("got %v for %v", got, err)
		}
	}
	if got := p.Error(cause); got != cause {
		t.Errorf("got %v", got)
	}
	other := table.must(t, "deep:y", wire.File)
	if got := p.Error(wire.Errorf(wire.CodeExists, "%q and %q", "work/docs/x", "work/docs/2026/y"), other); wire.CodeOf(got) != wire.CodeExists || !strings.HasSuffix(got.Error(), `"x" and "y"`) {
		t.Errorf("got %v", got)
	}
}

func TestFind(t *testing.T) {
	missing, broken := wire.Errorf(wire.CodePathNotFound, "missing"), errors.New("broken")
	unseen := wire.Errorf(wire.CodeRemoteError, "%w", wire.Unseen("nobody can tell"))                       // over FTP
	short := wire.Errorf(wire.CodeBadRequest, "%w", names.ShortName{Name: "LONGFO~1", Long: "long folder"}) // of something else on Windows
	file, folder := Place{Location: at("s:f"), Asked: at("c:x")}, Place{Location: at("s:d"), Asked: at("c:x")}
	for what, test := range map[string]struct {
		file, folder error
		want         string
		code         wire.Code
	}{
		"a file":                       {nil, missing, "f", ""},
		"a folder":                     {missing, nil, "d", ""},
		"both":                         {nil, nil, "", wire.CodeChanged},
		"nothing":                      {missing, missing, "", wire.CodePathNotFound},
		"one that nobody can see":      {missing, broken, "", wire.CodeInternal},
		"a file over FTP":              {nil, unseen, "f", ""},
		"a folder over FTP":            {unseen, nil, "d", ""},
		"nothing over FTP":             {unseen, unseen, "", wire.CodeRemoteError},
		"nothing, or perhaps a folder": {missing, unseen, "", wire.CodeRemoteError},
		"nothing, or perhaps a file":   {unseen, missing, "", wire.CodeRemoteError},
		"a file, and a short name":     {nil, short, "f", ""},
		"only a short name":            {missing, short, "", wire.CodeBadRequest},
	} {
		p, _, err := Find([]Place{file, folder}, func(p Place) (wire.Entry, error) {
			if p.Path == "f" {
				return wire.Entry{Name: "f", Path: "f", Kind: wire.File}, test.file
			}
			return wire.Entry{Name: "d", Path: "d", Kind: wire.Folder}, test.folder
		})
		if p.Path != test.want || (err != nil) != (test.code != "") || err != nil && wire.CodeOf(err) != test.code {
			t.Errorf("%s: got %q, %v", what, p.Path, err)
		}
	}
}

// The sizes are those of rclone.
func TestSizes(t *testing.T) {
	cipher, err := crypt.NewCipher(configmap.Simple{"password": obscure.MustObscure("a password"), "filename_encryption": "off", "directory_name_encryption": "false", "filename_encoding": "base32", "suffix": ".bin"})
	if err != nil {
		t.Fatal(err)
	}
	p, k := Place{Asked: at("c:x"), keys: []*Key{{}, {}}}, &Key{}
	sizes := []int64{0, 1, 15, 16, 17, 32, 48, 49, blockSize - 1, blockSize, blockSize + 1, 2 * blockSize, 2*blockSize + 1}
	for range 1000 {
		sizes = append(sizes, rand.Int64N(10*blockSize))
	}
	var last int64
	for _, size := range slices.Sorted(slices.Values(sizes)) {
		stored := k.stored(size)
		if want := cipher.EncryptedSize(size); stored != want {
			t.Fatalf("%d bytes are %d, want %d", size, stored, want)
		}
		if plain, ok := k.plain(stored); !ok || plain != size {
			t.Fatalf("%d bytes come back as %d, %v", size, plain, ok)
		}
		if plain, err := p.Plain(p.Stored(size)); err != nil || plain != size || p.SoFar(p.Stored(size)) != size {
			t.Fatalf("%d bytes come back as %d through two keys, %v", size, plain, err)
		}
		plain, err := cipher.DecryptedSize(size)
		if got, ok := k.plain(size); ok != (err == nil) || ok && got != plain {
			t.Fatalf("%d stored bytes are %d, %v; want %d, %v", size, got, ok, plain, err)
		}
		if soFar := p.SoFar(size); soFar < last || soFar > size {
			t.Fatalf("after %d bytes it is %d, and before that it was %d", size, soFar, last)
		} else {
			last = soFar
		}
	}
	if _, err := p.Plain(33); wire.CodeOf(err) != wire.CodeRemoteError {
		t.Errorf("got %v", err)
	}
}

// What rclone gets to read, for everything that it opens itself. TestWritten in rcl is about what it does with it.
func TestWritten(t *testing.T) {
	table, s := newTable(t)
	for _, c := range []store.Connection{
		{ID: "home", Type: "alias", BuildsOn: on("local:home/me")},
		{ID: "spaces", Type: "union", BuildsOn: on("nas:a b", "box:say \"no\"")},
	} {
		if err := s.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	table.RootOf = func(c store.Connection) (string, error) {
		if c.ID == wire.LocalID {
			return "/", nil
		}
		return c.Root, nil
	}
	for id, want := range map[string]string{
		"docs": "remote nas:/srv/work/docs", "all": "remote nas:/srv", "home": "remote /home/me", "deep": "remote docs:2026", "vault": "remote nas:/srv/backup/vault",
		"both": "upstreams home=docs: cloud=box:team more=nas:/srv/work whole=box:", "union": "upstreams docs:a:ro box:b:ro", "chunks": "remote nas:/srv/chunks",
		"spaces": `upstreams "nas:/srv/a b:ro" "box:say ""no"":ro"`,
	} {
		c, err := s.Connection(id)
		if err != nil {
			t.Fatal(err)
		}
		if option, value, err := table.Written(c); err != nil || option+" "+value != want {
			t.Errorf("%s: got %s %s, %v; want %s", id, option, value, err, want)
		}
	}
	for id, code := range map[string]wire.Code{"orphan": wire.CodeNotFound, "nas": wire.CodeInternal} {
		c, _ := s.Connection(id)
		if _, _, err := table.Written(c); wire.CodeOf(err) != code || err == nil {
			t.Errorf("%s: got %v", id, err)
		}
	}
}

// A clock can stand still for some milliseconds, as that of Windows does. What happens in the same moment as something else counts as later.
func TestEncryptedFolderOfTheSameMoment(t *testing.T) {
	table, s := newTable(t)
	now := time.Now()
	if err := s.Add(store.Connection{ID: "new", Type: "crypt", CreatedAt: now, BuildsOn: on("nas:letters"), Options: map[string]string{"password": obscure.MustObscure("a password")}}); err != nil {
		t.Fatal(err)
	}
	for since, want := range map[time.Time]string{now.Add(-time.Second): "new", now: "new", now.Add(time.Second): ""} {
		id, err := table.Past(at("nas:letters/a"), wire.File, since)
		held, holdsErr := table.Holds(at("nas:"), since)
		if err != nil || holdsErr != nil || id != want || slices.Contains(held, "new") != (want != "") {
			t.Errorf("since %v: past %q, holds %q, %v, %v; want %q", since.Sub(now), id, held, err, holdsErr, want)
		}
	}
}
