package connection

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// addTwo saves two connections, of which the second one is in two groups.
func addTwo(t *testing.T, f *fake) {
	t.Helper()
	for _, c := range []store.Connection{
		{ID: "c_1", Label: "a", Type: "test", Root: "/srv", Options: map[string]string{"host": "a.example", "pass": "obscured:one"}},
		{ID: "c_2", Label: "b", Type: "test", Options: map[string]string{"host": "b.example"}, Details: store.Details{Groups: []string{"Home", "IŞIK"}}},
		{ID: "c_way", Label: "gate", Type: onlyAWay, Options: map[string]string{"host": "gate.example"}},
	} {
		if err := f.Store.Add(c); err != nil {
			t.Fatal(err)
		}
	}
}

// Nobody asks a server about a name or a note, and nothing that is open is closed for it: transfers go on.
func TestUpdateDetails(t *testing.T) {
	s, f := newService()
	addTwo(t, f)
	got, err := s.Update(t.Context(), "c_1", wire.ConnectionChange{Label: new("  Kamera "), Note: new("one\r\n\ttwo \n\n"),
		Groups: &[]string{" home", "Yeni", "HOME", "ışık"}, Start: new("photos/2026"), DownloadTo: new("/home/anna//In/")})
	if err != nil {
		t.Fatal(err)
	}
	wantCalls(t, f)
	want := wire.Connection{ID: "c_1", Label: "Kamera", Type: "test", Root: "/srv", Note: "one\n\ttwo", Groups: []string{"Home", "Yeni", "IŞIK"},
		Start: "photos/2026", DownloadTo: "/home/anna/In", CreatedAt: got.CreatedAt,
		Options: map[string]wire.OptionValue{"host": {Value: "a.example"}, "pass": {Set: true}}, Can: []string{}, Where: got.Where,
		BuildsOn: []wire.Reference{}, UsedBy: []string{}, Servers: []string{"c_1"}, Certificates: []wire.Certificate{}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}

	// What is not named stays, and an empty value takes something away.
	if got, err = s.Update(t.Context(), "c_1", wire.ConnectionChange{Note: new(""), Groups: &[]string{}}); err != nil {
		t.Fatal(err)
	}
	want.Note, want.Groups = "", []string{}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}

	// With a new password, all of it is one save, and what waits goes on.
	if got, err = s.Update(t.Context(), "c_1", wire.ConnectionChange{Label: new("NAS"), Options: map[string]string{"pass": secret}, Where: got.Where}); err != nil || got.Label != "NAS" {
		t.Errorf("got %+v, %v", got, err)
	}
	wantCalls(t, f, "validate", "prepare", "replace c_1", "changed c_1")
	if c, _ := f.Store.Connection("c_1"); c.Options["pass"] != "obscured:"+secret || c.Start != "photos/2026" {
		t.Errorf("stored %+v", c)
	}
}

// Every provider of rclone has an option for a note. Nobody could change an option, and the backup copy would keep it after a delete.
func TestDescriptionIsTheNote(t *testing.T) {
	const note = "The PIN is\n4711"
	options := func(text string) map[string]string {
		return map[string]string{"host": "a.example", "description": text}
	}
	wantNote := func(f *fake, c wire.Connection) {
		t.Helper()
		if saved, err := f.Store.Connection(c.ID); err != nil || saved.Note != note || c.Note != note || saved.Options["description"] != "" {
			t.Errorf("saved %+v, shown %+v, %v", saved, c, err)
		}
	}
	s, f := newService()
	given := options(note + " \n")
	c, err := s.Create(t.Context(), wire.NewConnection{Label: "NAS", Type: "test", Options: given})
	if err != nil {
		t.Fatal(err)
	}
	wantNote(f, c.Connection)
	if given["description"] == "" {
		t.Error("Create changed the caller's options")
	}
	_, err = s.Update(t.Context(), c.ID, wire.ConnectionChange{Options: map[string]string{"description": "x"}})
	if wire.CodeOf(err) != wire.CodeOptionDenied || !strings.Contains(err.Error(), "change the note") {
		t.Errorf("a change of the option: %v", err)
	}
	_, err = s.Create(t.Context(), wire.NewConnection{Label: "NAS", Type: "test", Options: options("a\x00b")})
	if e, ok := errors.AsType[*wire.Error](err); !ok || e.Code != wire.CodeBadRequest || e.Details.Field != "description" {
		t.Errorf("a note that cannot be saved: %v", err)
	}
	draftTest(t, func(t *testing.T, s *Service, f *fake, p *fakeSetup) {
		p.next <- theEnd
		d, err := s.CreateDraft(t.Context(), wire.NewDraft{Label: "Work", Type: "test", Options: options(note)})
		wantState(t, d, err, wire.DraftDone, 0)
		c, err := s.Get(*d.Connection)
		if err != nil {
			t.Fatal(err)
		}
		wantNote(f, c)
	})
}

func TestUpdateRefusesDetails(t *testing.T) {
	tooMany := make([]string, maxGroups+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprint(i)
	}
	for what, test := range map[string]struct {
		id     string
		change wire.ConnectionChange
		field  string
	}{
		"no label":                      {"c_1", wire.ConnectionChange{Label: new(" ")}, "label"},
		"a long label":                  {"c_1", wire.ConnectionChange{Label: new(strings.Repeat("ş", maxLabel+1))}, "label"},
		"a long note":                   {"c_1", wire.ConnectionChange{Note: new(strings.Repeat("ş", maxNote+1))}, "note"},
		"a control character":           {"c_1", wire.ConnectionChange{Note: new("my secret\x1b[2J")}, "note"},
		"a note damaged by JSON":        {"c_1", wire.ConnectionChange{Note: new("my secret\uFFFD")}, "note"},
		"a note that is no text":        {"c_1", wire.ConnectionChange{Note: new("my secret\xff")}, "note"},
		"too many groups":               {"c_1", wire.ConnectionChange{Groups: &tooMany}, "groups"},
		"a group without a name":        {"c_1", wire.ConnectionChange{Groups: &[]string{"a", ""}}, "groups"},
		"a long group":                  {"c_1", wire.ConnectionChange{Groups: &[]string{strings.Repeat("ş", maxGroup+1)}}, "groups"},
		"a group with a line break":     {"c_1", wire.ConnectionChange{Groups: &[]string{"a\nb"}}, "groups"},
		"a download folder of nowhere":  {"c_1", wire.ConnectionChange{DownloadTo: new("Downloads")}, "download_to"},
		"a start without folders":       {"c_way", wire.ConnectionChange{Start: new("a")}, "start"},
		"a download without files":      {"c_way", wire.ConnectionChange{DownloadTo: new("/a")}, "download_to"},
		"this computer":                 {"local", wire.ConnectionChange{Label: new("x")}, ""},
		"nothing":                       {"c_1", wire.ConnectionChange{}, "options"},
		"one part is right, one is not": {"c_1", wire.ConnectionChange{Label: new("x"), Note: new("\x00")}, "note"},
		"a password beside a bad group": {"c_1", wire.ConnectionChange{Options: map[string]string{"pass": secret}, Groups: &[]string{""}}, "groups"},
	} {
		s, f := newService()
		addTwo(t, f)
		before, _ := f.Store.Connections()
		_, err := s.Update(t.Context(), test.id, test.change)
		e := wantCode(t, err, wire.CodeBadRequest)
		if test.field != "" && (e.Details == nil || e.Details.Field != test.field) {
			t.Errorf("%s: %+v, want the field %q", what, e.Details, test.field)
		}
		if strings.Contains(e.Message, "secret") {
			t.Errorf("%s: the text repeats the note: %s", what, e.Message)
		}
		if after, _ := f.Store.Connections(); !reflect.DeepEqual(before, after) {
			t.Errorf("%s: something has changed", what)
		}
		wantCalls(t, f)
	}

	s, f := newService()
	addTwo(t, f)
	_, err := s.Update(t.Context(), "c_none", wire.ConnectionChange{Label: new("x")})
	wantCode(t, err, wire.CodeNotFound)
	// The longest ones are right, and so are empty folders of a server that only leads to others.
	longest := wire.ConnectionChange{Note: new(strings.Repeat("ş", maxNote)), Groups: &[]string{strings.Repeat("ş", maxGroup)}, Start: new(""), DownloadTo: new("")}
	if _, err := s.Update(t.Context(), "c_way", longest); err != nil {
		t.Error(err)
	}
	s.HasDrives = true
	for folder, want := range map[string]string{`c:\Users\me\Downloads\`: "/C:/Users/me/Downloads", "/D:/": "/D:", "": ""} {
		if c, err := s.Update(t.Context(), "c_1", wire.ConnectionChange{DownloadTo: new(folder)}); err != nil || c.DownloadTo != want {
			t.Errorf("a download into %q: got %q, %v; want %q", folder, c.DownloadTo, err, want)
		}
	}
	_, err = s.Update(t.Context(), "c_1", wire.ConnectionChange{DownloadTo: new("/a")})
	wantCode(t, err, wire.CodeBadRequest)
}

// Everybody in a group spells it in the same way, also if two windows make it in the same moment. Whoever is alone in it can still
// write it in another way.
func TestGroupsHaveOneSpelling(t *testing.T) {
	groupsOf := func(f *fake, id string) []string {
		c, err := f.Store.Connection(id)
		if err != nil {
			t.Fatal(err)
		}
		return c.Groups
	}
	s, f := newService()
	addTwo(t, f)
	for _, step := range []struct {
		id          string
		typed, want string
	}{
		{"c_1", "home", "Home"},
		{"c_2", "HOME", "Home"}, // the other one is in it
		{"c_1", "Büro", "Büro"},
		{"c_1", "BÜRO", "BÜRO"},               // nobody else is
		{"c_2", "Bu\u0308ro", "BÜRO"},         // as macOS writes it
		{"c_1", "işler", "işler"},             // of which a capital letter is İ
		{"c_2", "İŞLER", "işler"},             // for Turks
		{"c_2", "ISLER", "ISLER"},             // another word
		{"c_1", "ısler", "ISLER"},             // but this is not
		{"c_1", "Straße", "Straße"},           // ß has no capital letter that everybody uses
		{"c_2", " Straße\t", "Straße"},        // without the spaces
		{"c_2", "Straßenbahn", "Straßenbahn"}, // no part of a name counts
	} {
		if _, err := s.Update(t.Context(), step.id, wire.ConnectionChange{Groups: &[]string{step.typed}}); err != nil {
			t.Fatal(err)
		}
		if got := groupsOf(f, step.id); !slices.Equal(got, []string{step.want}) {
			t.Errorf("%s types %q: got %q, want %q", step.id, step.typed, got, step.want)
		}
	}

	// The second window comes while the first one has seen that nobody is in the group yet.
	s, f = newService()
	addTwo(t, f)
	put := func(id, name string) {
		if _, err := s.Update(t.Context(), id, wire.ConnectionChange{Groups: &[]string{name}}); err != nil {
			t.Error(err)
		}
	}
	second := make(chan struct{})
	f.listed = func() {
		f.listed = nil
		go func() {
			defer close(second)
			put("c_2", "WORK")
		}()
		select {
		case <-second:
		case <-time.After(50 * time.Millisecond): // it has to wait
		}
	}
	put("c_1", "work")
	<-second
	if one, two := groupsOf(f, "c_1"), groupsOf(f, "c_2"); !slices.Equal(one, two) {
		t.Errorf("one group is spelled %q and %q", one, two)
	}
}

func newCopy(label string, root *string) wire.NewCopy {
	return wire.NewCopy{Label: label, ConnectionChange: wire.ConnectionChange{Root: root}}
}

func TestCopyOfAConnection(t *testing.T) {
	s, f := newService()
	addTwo(t, f)
	first := store.Connection{ID: "c_first", Label: "NAS", Type: "test", Root: "/srv",
		Options: map[string]string{"host": "inner", "user": "me", "pass": "obscured:" + secret, "jump": "c_way", "not_listed": "session"},
		Details: store.Details{Note: "x", Groups: []string{"Home"}, Start: "photos", DownloadTo: "/in"}}
	if err := f.Store.Add(first); err != nil {
		t.Fatal(err)
	}
	copyOf := func(n wire.NewCopy) store.Connection {
		t.Helper()
		f.calls = nil
		got, err := s.Copy(t.Context(), "c_first", n)
		if err != nil {
			t.Fatal(err)
		}
		wantCalls(t, f, "add") // no server is asked, and nothing is closed
		c, err := f.Store.Connection(got.Connection.ID)
		if err != nil || c.ID == first.ID || c.CreatedAt.IsZero() {
			t.Fatalf("got %+v, %v", c, err)
		}
		if len(got.Notes) != 0 || got.Notes == nil || got.Connection.Options["pass"] != (wire.OptionValue{Set: true}) || strings.Contains(fmt.Sprintf("%+v", got), secret) {
			t.Errorf("the answer is %+v", got)
		}
		if !maps.Equal(c.Options, first.Options) || c.Type != first.Type || c.Label != n.Label {
			t.Errorf("the copy is %+v", c)
		}
		if original, _ := f.Store.Connection("c_first"); !reflect.DeepEqual(original, first) {
			t.Errorf("the first one is now %+v", original)
		}
		return c
	}
	if c := copyOf(wire.NewCopy{Label: "NAS, music"}); c.Root != "/srv" || !reflect.DeepEqual(c.Details, first.Details) {
		t.Errorf("the copy is %+v", c)
	}
	for _, root := range []string{"/srv/music", ""} {
		c := copyOf(newCopy("NAS", &root))
		if c.Root != root || c.Start != "" || c.Note != "x" { // the start folder is below the other root
			t.Errorf("the copy with the root %q is %+v", root, c)
		}
	}

	for what, test := range map[string]struct {
		id    string
		n     wire.NewCopy
		code  wire.Code
		field string
	}{
		"without a label":      {"c_first", wire.NewCopy{}, wire.CodeBadRequest, "label"},
		"with a broken root":   {"c_first", newCopy("x", new("a\x00")), wire.CodeBadRequest, "root"},
		"a way with a root":    {"c_way", newCopy("x", new("/a")), wire.CodeBadRequest, "root"},
		"this computer":        {"local", wire.NewCopy{Label: "x"}, wire.CodeBadRequest, ""},
		"one that is not here": {"c_none", wire.NewCopy{Label: "x"}, wire.CodeNotFound, ""},
	} {
		f.calls = nil
		_, err := s.Copy(t.Context(), test.id, test.n)
		if e := wantCode(t, err, test.code); test.field != "" && (e.Details == nil || e.Details.Field != test.field) {
			t.Errorf("%s: %+v", what, e.Details)
		}
		wantCalls(t, f)
	}
	f.addErr = wire.Errorf(wire.CodeStoreSaveFailed, "disk full")
	_, err := s.Copy(t.Context(), "c_first", wire.NewCopy{Label: "x"})
	wantCode(t, err, wire.CodeStoreSaveFailed)
}

// Box and Jottacloud end both sign-ins if two connections use the same one.
func TestCopyWithoutTheSignIn(t *testing.T) {
	for _, test := range []struct {
		typ     string
		options map[string]string
		noted   bool
		token   string // of the copy
	}{
		{"box", map[string]string{"token": secret, "client_id": "mine"}, true, ""},
		{"jottacloud", map[string]string{"token": secret, "device": "Jotta"}, true, ""},
		{"box", map[string]string{"client_id": "mine"}, false, ""},                              // the first one has none either
		{"box", map[string]string{"token": secret, "box_config_file": "~/box.json"}, false, ""}, // it gets one by itself
		{"dropbox", map[string]string{"token": secret}, false, secret},
	} {
		s, f := newService()
		if err := f.Store.Add(store.Connection{ID: "c_1", Label: "a", Type: test.typ, Options: test.options}); err != nil {
			t.Fatal(err)
		}
		got, err := s.Copy(t.Context(), "c_1", wire.NewCopy{Label: "b"})
		if err != nil {
			t.Fatal(err)
		}
		if noted := len(got.Notes) == 1 && got.Notes[0].Code == signInLater && got.Notes[0].Field == "token"; noted != test.noted || !noted && len(got.Notes) > 0 {
			t.Errorf("%s %v: the notes are %+v", test.typ, slices.Sorted(maps.Keys(test.options)), got.Notes)
		}
		c, err := f.Store.Connection(got.Connection.ID)
		if err != nil || c.Options["token"] != test.token || len(c.Options) < len(test.options)-1 {
			t.Errorf("%s: the copy has %v, %v", test.typ, slices.Sorted(maps.Keys(c.Options)), err)
		}
		if first, _ := f.Store.Connection("c_1"); !maps.Equal(first.Options, test.options) {
			t.Errorf("%s: the first one has lost something", test.typ)
		}
	}
}

func TestLastUsed(t *testing.T) {
	s, f := newService()
	addTwo(t, f)
	at := time.Date(2026, 12, 27, 1, 2, 3, 0, time.UTC)
	s.LastUsed = func(id string) *time.Time {
		if id == "c_1" {
			return &at
		}
		return nil
	}
	all, err := s.List()
	if err != nil || len(all) != 4 {
		t.Fatalf("got %+v, %v", all, err)
	}
	for _, c := range all {
		if used := c.UsedAt != nil; used != (c.ID == "c_1") || used && !c.UsedAt.Equal(at) {
			t.Errorf("%s was used at %v", c.ID, c.UsedAt)
		}
		if c.Groups == nil {
			t.Errorf("%s has null for its groups", c.ID)
		}
	}
}
