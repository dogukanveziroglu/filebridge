package connection

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// on is what a connection is built on: places, or names and places.
func on(places ...string) (all []wire.Reference) {
	for _, place := range places {
		name, rest, isNamed := strings.Cut(place, "=")
		if !isNamed {
			name, rest = "", place
		}
		connection, path, _ := strings.Cut(rest, ":")
		all = append(all, wire.Reference{Connection: connection, Path: path, Name: name})
	}
	return all
}

func addServers(t *testing.T, f *fake) {
	t.Helper()
	addWays(t, f)
	if err := errors.Join(
		f.Store.Add(store.Connection{ID: "c_s3", Label: "bucket", Type: "s3"}),
		f.Store.Add(store.Connection{ID: "c_docs", Label: "docs", Type: "alias", BuildsOn: on("c_inner:docs")}),
		f.Store.Add(store.Connection{ID: "c_part", Label: "part", Type: "alias", BuildsOn: on("c_all:b/deep")}),
		f.Store.Add(store.Connection{ID: "c_store", Label: "store", Type: "alias", BuildsOn: on("c_s3:")}),
		f.Store.Add(store.Connection{ID: "c_smb", Label: "shares", Type: "smb", Root: "/"}),
		f.Store.Add(store.Connection{ID: "c_all", Label: "all", Type: "combine", BuildsOn: on("a=c_docs:x", "b=c_s3:y", "c=c_docs:z")}),
	); err != nil {
		t.Fatal(err)
	}
}

// Whoever asks for each entry of an import must not wait for the key of a saved folder each time. This one has no key at all.
func TestBelowWhatIsNew(t *testing.T) {
	s, f := newService()
	addServers(t, f)
	if err := f.Store.Add(store.Connection{ID: "c_vault", Label: "vault", Type: encrypted, BuildsOn: on("c_other:vault")}); err != nil {
		t.Fatal(err)
	}
	together := []store.Connection{
		{ID: "c_both", Type: "combine", BuildsOn: on("a=c_vault:in", "b=c_all:", "c=c_server:x")},
		{ID: "c_many", Type: "union", BuildsOn: on("c_both:a/deep", "c_docs:y")},
		{ID: "c_server", Type: "sftp"},
	}
	for place, want := range map[string][]wire.Reference{
		"c_vault:x":     on("c_vault:x"), // saved
		"c_both:":       nil,             // it is where its folders are
		"c_both:a/x":    on("c_vault:in/x"),
		"c_both:b/a/x":  on("c_all:a/x"),
		"c_both:c/x":    nil, // at a new server
		"c_many:z":      on("c_vault:in/deep/z", "c_docs:y/z"),
		"c_both:none/x": nil,
	} {
		if got := s.Below(on(place), together); !slices.Equal(got, want) {
			t.Errorf("%s: got %+v, want %+v", place, got, want)
		}
	}
}

func TestReferences(t *testing.T) {
	for name, test := range map[string]struct {
		typ  string
		on   []wire.Reference
		text string // empty: it is right
	}{
		"an alias":                       {"alias", on("c_other:a/b"), ""},
		"all of a connection":            {"hasher", on("c_other:"), ""},
		"this computer":                  {"alias", on("local:home/me"), ""},
		"on another one":                 {"alias", on("c_all:a"), ""},
		"several":                        {"combine", on("Fotoğraf=c_other:", "b=c_other:"), ""},
		"several folders as one":         {"union", on("c_other:a", "c_all:b", "local:srv"), ""},
		"files in parts":                 {"chunker", on("c_docs:a"), ""},
		"compressed ones":                {"compress", on("c_s3:a"), ""},
		"none":                           {"alias", nil, "choose the folder of another connection"},
		"too many":                       {"alias", on("c_other:a", "c_other:b"), "is built on one folder, and these are 2"},
		"only one folder as one":         {"union", on("c_other:a"), "is built on 2 folders or more"}, // rclone would never open it
		"a server":                       {"test", on("c_other:a"), "has files of its own"},
		"a type that rclone gives up":    {"cache", on("c_other:a"), "has files of its own"},
		"nothing is there":               {"alias", on("c_gone:a"), `no connection has the id "c_gone"`},
		"one without files":              {"alias", on("c_gate:"), "Nothing can be built on “gate”, because it has no files."},
		"a path that leaves it":          {"alias", on("c_other:../a"), "must not contain . or .."},
		"a path with a slash":            {"alias", on("c_other:/a"), "must not start with /"},
		"a path with an empty name":      {"alias", on("c_other:a//b"), "empty names"},
		"in a trash":                     {"alias", on("c_other:a/.filebridge-trash/t_1/b"), "in a trash"},
		"a name for the only one":        {"alias", on("a=c_other:"), "names of their own"},
		"a part without a name":          {"combine", on("c_other:"), "each folder needs a name"},
		"a part with a slash":            {"combine", on("a/b=c_other:"), "cannot be the name"},
		"a part with something like one": {"combine", on("a／b=c_other:"), "cannot be the name"},
		"a part that leaves it":          {"combine", on("..=c_other:"), "cannot be the name"},
		"a part like a trash":            {"combine", on(".filebridge-trash=c_other:"), "needs this name for itself"},
		"encrypted buckets":              {"crypt", on("c_s3:"), "Choose a bucket or a folder in it"},
		"through another one":            {"crypt", on("c_store:"), "the names of the buckets would be encrypted"},
		"encrypted shares":               {"crypt", on("c_smb:"), "Choose a share or a folder in it"},
		"encrypted parts":                {"crypt", on("c_all:"), "Choose one of the folders that “all” shows"},
		"two parts in other letters":     {"combine", on("Şarkı=c_other:", "şarkı=c_other:"), "two of the folders have the name"},
	} {
		t.Run(name, func(t *testing.T) {
			s, f := newService()
			addServers(t, f)
			alone := 0
			s.Alone = func(id string, save func([]string) error) error {
				if alone++; id != test.on[0].Connection {
					t.Errorf("nothing uses %q meanwhile", id)
				}
				return save(nil)
			}
			made, err := s.Create(t.Context(), wire.NewConnection{Label: "new", Type: test.typ, BuildsOn: test.on})
			if test.text != "" {
				e := wantCode(t, err, wire.CodeOptionInvalid)
				if e.Details == nil || e.Details.Field != "builds_on" || !strings.Contains(e.Message, test.text) {
					t.Errorf("got %v with %+v, want %q", e, e.Details, test.text)
				}
				if slices.Contains(f.calls, "add") {
					t.Error("it was saved")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			wantCalls(t, f, "validate", "add") // and no server is asked
			if alone != 1 || !reflect.DeepEqual(made.BuildsOn, test.on) || made.Recovery != nil {
				t.Errorf("got %+v, saved alone %d times", made, alone)
			}
		})
	}
}

// Each of a few connections with many folders is built on the one before. So a file with twenty lines would keep the engine at work for years.
func TestMoreFoldersThanAnybodyCanCount(t *testing.T) {
	for _, typ := range []string{"combine", "union"} {
		s, f := newService()
		addServers(t, f)
		many := func(connection string, folders int) (all []wire.Reference) {
			for i := range folders {
				r := wire.Reference{Connection: connection, Path: fmt.Sprint(i)}
				if typ == "combine" {
					r.Name = fmt.Sprint("folder ", i)
				}
				all = append(all, r)
			}
			return all
		}
		below := "c_other"
		for _, folders := range []int{30, 30} { // 30, and then 30 with 30 in each
			made, err := s.Create(t.Context(), wire.NewConnection{Label: "new", Type: typ, BuildsOn: many(below, folders)})
			if err != nil {
				t.Fatal(err)
			}
			below = made.ID
		}
		_, err := s.Create(t.Context(), wire.NewConnection{Label: "new", Type: typ, BuildsOn: many(below, 2)})
		if e := wantCode(t, err, wire.CodeOptionInvalid); !strings.Contains(e.Message, "more than 1000 folders") {
			t.Errorf("%s: got %v", typ, e)
		}
		// None of these is saved, as in an import, and nobody waits for the count.
		var together []store.Connection
		for i := range 9 {
			together = append(together, store.Connection{ID: fmt.Sprint("c_", i), Type: typ, BuildsOn: many(fmt.Sprint("c_", i-1), 50)})
		}
		if err := s.checkBases(store.Connection{Type: typ, BuildsOn: many("c_8", 50)}, together...); wire.CodeOf(err) != wire.CodeOptionInvalid {
			t.Errorf("%s: got %v", typ, err)
		}
	}
}

func TestLensHasNoRoot(t *testing.T) {
	s, f := newService()
	addServers(t, f)
	_, err := s.Create(t.Context(), wire.NewConnection{Label: "new", Type: "alias", Root: "a", BuildsOn: on("c_other:")})
	if e := wantCode(t, err, wire.CodeOptionInvalid); e.Details.Field != "root" {
		t.Errorf("got %+v", e.Details)
	}
	_, err = s.Update(t.Context(), "c_docs", wire.ConnectionChange{Root: new("a")})
	wantCode(t, err, wire.CodeOptionInvalid)
}

func TestWhatAConnectionIsBuiltOn(t *testing.T) {
	s, f := newService()
	s.HasDrives = false
	addServers(t, f)
	if err := f.Store.Add(store.Connection{ID: "c_here", Label: "here", Type: "alias", BuildsOn: on("local:srv")}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]struct {
		usedBy, servers []string
		counts          bool
	}{
		"c_gate":  {[]string{"c_all", "c_docs", "c_inner", "c_part", "c_second"}, []string{"c_gate"}, false}, // also what is built on a server behind it
		"c_inner": {[]string{"c_all", "c_docs", "c_part"}, []string{"c_inner"}, false},
		"c_s3":    {[]string{"c_all", "c_part", "c_store"}, []string{"c_s3"}, true},
		"c_docs":  {[]string{"c_all", "c_part"}, []string{"c_inner"}, false},
		"c_all":   {[]string{"c_part"}, []string{"c_inner", "c_s3"}, true},
		"c_part":  {[]string{}, []string{"c_s3"}, true},
		"local":   {[]string{"c_here"}, []string{"local"}, false},
	} {
		c, err := s.Get(id)
		if err != nil || !slices.Equal(c.UsedBy, want.usedBy) || !slices.Equal(c.Servers, want.servers) || c.Counts != want.counts {
			t.Errorf("%s: used by %q, servers %q, counts %v, %v", id, c.UsedBy, c.Servers, c.Counts, err)
		}
		listed, err := s.List()
		if i := slices.IndexFunc(listed, func(one wire.Connection) bool { return one.ID == id }); err != nil || !reflect.DeepEqual(listed[i], c) {
			t.Errorf("%s: the list has %+v, %v", id, listed[i], err)
		}
	}
	for _, force := range []bool{false, true} {
		if e := wantCode(t, s.Delete("c_inner", force), wire.CodeInUse); !slices.Equal(e.Details.Connections, []string{"c_all", "c_docs", "c_part"}) || !strings.Contains(e.Message, "“all”, “docs”, “part”; delete them first") {
			t.Errorf("got %v with %+v", e, e.Details)
		}
	}
	// A lens leads somewhere else as soon as what is below it does.
	docs, all := whereIs(s, "c_docs"), whereIs(s, "c_all")
	if err := f.Store.SetOption("c_inner", "host", "another.example"); err != nil {
		t.Fatal(err)
	}
	if whereIs(s, "c_docs") == docs || whereIs(s, "c_all") == all {
		t.Error("nobody sees that the server is another one")
	}
}

// Many in a row, and those that lead to each other, can only come with an import.
func TestReferencesTogether(t *testing.T) {
	s, f := newService()
	addServers(t, f)
	chain := func(typ string, n int) (all []store.Connection) {
		below := "c_other:"
		for i := range n {
			all = append(all, store.Connection{ID: fmt.Sprint("c_", i), Label: fmt.Sprint(i), Type: typ, BuildsOn: on(below)})
			below = fmt.Sprintf("c_%d:a", i)
		}
		return all
	}
	circle := func(typ string) []store.Connection {
		return []store.Connection{{ID: "c_a", Type: typ, BuildsOn: on("c_b:")}, {ID: "c_b", Type: typ, BuildsOn: on("c_a:")}}
	}
	for name, all := range map[string][]store.Connection{
		"too many": chain("alias", lens.Most+1), "a circle": circle("alias"),
		// Nobody could say any more where the files of these are.
		"too many that rclone opens": chain("chunker", lens.Most+1), "a circle that rclone opens": circle("compress"),
	} {
		_, err := s.AddAll(all, nil)
		if e := wantCode(t, err, wire.CodeOptionInvalid); !strings.Contains(e.Message, "in a circle") {
			t.Errorf("%s: got %v", name, e)
		}
	}
	f.taking, f.fills = "t_1", true // which is in the way of nobody here, and shows who asks
	many := []store.Connection{{ID: "c_30", Type: "union"}, {ID: "c_900", Type: "union"}, {ID: "c_1800", Type: "union"}}
	for i := range 30 {
		many[0].BuildsOn = append(many[0].BuildsOn, on(fmt.Sprintf("c_other:%d", i))...)
		many[1].BuildsOn = append(many[1].BuildsOn, on(fmt.Sprintf("c_30:%d", i))...)
	}
	many[2].BuildsOn = on("c_900:a", "c_900:b")
	if _, err := s.AddAll(many, nil); wire.CodeOf(err) != wire.CodeOptionInvalid {
		t.Errorf("too many folders: got %v", err)
	}
	if slices.Contains(f.calls, "takes") { // and nobody goes through all of these first, see mostFolders
		t.Errorf("the queue was asked about what cannot be: %q", f.calls)
	}
	views, err := s.AddAll(chain("alias", lens.Most), nil)
	if err != nil {
		t.Fatal(err)
	}
	if last := views[lens.Most-1]; !slices.Equal(last.Servers, []string{"c_other"}) {
		t.Errorf("got %+v", last)
	}
	table := lens.New(f, func(store.Connection) {})
	if p, err := table.Below(t.Context(), wire.Location{Connection: fmt.Sprint("c_", lens.Most-1), Path: "x"}, wire.File); err != nil || p.Connection != "c_other" {
		t.Errorf("got %+v, %v", p, err)
	}
}

// Only a damaged store has connections that lead to each other. The list of all is there all the same.
func TestListWithACircle(t *testing.T) {
	s, f := newService()
	addServers(t, f)
	if err := errors.Join(
		f.Store.Add(store.Connection{ID: "c_a", Label: "a", Type: "alias", BuildsOn: on("c_b:")}),
		f.Store.Add(store.Connection{ID: "c_b", Label: "b", Type: "alias", BuildsOn: on("c_a:")}),
		f.Store.Add(store.Connection{ID: "c_twice", Label: "twice", Type: "combine", BuildsOn: on("a=c_docs:", "b=c_docs:", "c=c_gone:")}),
	); err != nil {
		t.Fatal(err)
	}
	where := map[string]string{}
	for range 2 {
		all, err := s.List()
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range all {
			if was, isKnown := where[c.ID]; c.ID != wire.LocalID && c.Where == "" || isKnown && c.Where != was {
				t.Errorf("%s: where is %q, and was %q", c.ID, c.Where, was)
			}
			where[c.ID] = c.Where
		}
	}
	if where["c_a"] == "" || where["c_a"] == where["c_b"] {
		t.Errorf("got %q and %q", where["c_a"], where["c_b"])
	}
}

func TestCopyOfALens(t *testing.T) {
	s, f := newService()
	addServers(t, f)
	copied, err := s.Copy(t.Context(), "c_docs", wire.NewCopy{Label: "again"})
	if err != nil || copied.Connection.ID == "c_docs" || !reflect.DeepEqual(copied.Connection.BuildsOn, on("c_inner:docs")) {
		t.Errorf("got %+v, %v", copied, err)
	}
	if err := errors.Join(s.Delete("c_part", false), s.Delete("c_all", false)); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete("c_docs", false); err != nil { // the copy does not need it
		t.Error(err)
	}
}

func TestRecovery(t *testing.T) {
	s, f := newService()
	addServers(t, f)
	if err := f.Store.Add(store.Connection{ID: "c_vault", Label: "Vault", Type: "crypt", Options: map[string]string{"password": hidden + "one"}, BuildsOn: on("c_other:a")}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Recovery("c_vault"); err != nil || got.Password != "one" || got.Sheet != "the sheet of Vault, not tried yet" {
		t.Errorf("got %+v, %v", got, err)
	}
	f.noSheet = true // and perhaps nobody else has the password
	if got, err := s.Recovery("c_vault"); err != nil || got.Password != "one" || got.Sheet != "" {
		t.Errorf("without a sheet: got %+v, %v", got, err)
	}
	f.noSheet = false
	_, err := s.Recovery("c_docs")
	wantCode(t, err, wire.CodeBadRequest)
	_, err = s.Recovery(wire.LocalID)
	wantCode(t, err, wire.CodeBadRequest)
	_, err = s.Recovery("c_gone")
	wantCode(t, err, wire.CodeNotFound)
}
