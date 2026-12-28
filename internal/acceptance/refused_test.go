//go:build unix

package acceptance

import (
	"errors"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// refusedAtOnce sends a request that must not even become a transfer. The answer has to name the
// field that is wrong.
func (e *engine) refusedAtOnce(what string, n wire.NewTransfer, field string) {
	e.t.Helper()
	t, err := e.ask(n)
	if err == nil {
		t = e.await(t.ID, "at its end", hasStopped)
		e.t.Errorf("%s: not refused, but: %s", what, summary(t))
		return
	}
	code := wire.CodeOf(err)
	if code == wire.CodeInternal || code.Status() >= http.StatusInternalServerError {
		e.t.Errorf("%s: %v", what, err)
	}
	if answer, ok := errors.AsType[*wire.Error](err); !ok || answer.Details == nil || answer.Details.Field != field {
		e.t.Errorf("%s: the answer does not name %q: %v", what, field, err)
	}
}

// takingAway returns the requests that take something from its place.
func takingAway(at wire.Location, elsewhere wire.Location) map[string]wire.NewTransfer {
	all := map[string]wire.NewTransfer{
		"delete": {Operation: wire.OperationDelete, Sources: wire.Sources(at)},
		"move":   {Operation: wire.OperationMove, Sources: wire.Sources(at), Target: &elsewhere},
	}
	if at.Path != "" {
		folder := wire.Location{Connection: at.Connection, Path: folderOf(at.Path)}
		all["rename"] = wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at), Target: &folder, Name: "new name"}
	}
	return all
}

// The home folder, the places of the engine and every folder above them stay where they are, and
// nothing gets into the places of the engine. It does not matter which way leads there.
func TestPlacesThatStay(t *testing.T) {
	t.Parallel()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	put(t, base, map[string]string{
		"up/home/notes.txt": "notes", "up/home/docs/letter.txt": "letter", "up/home 2/a.txt": "a name that begins in the same way",
		"real/engine/": "", "real/engine.old/a.txt": "another one", "settings/home": "-> ../real/engine", "keys/": "",
		"way up": "-> up", "way to real": "-> real", "free/a.txt": "a", "free/b.txt": "b", "free/folder/": "",
	})
	e := prepare(t, "HOME="+filepath.Join(base, "up", "home"), "FILEBRIDGE_HOME="+filepath.Join(base, "settings", "home"))
	if e.dirs, err = home.Resolve(filepath.Join(base, "real", "engine")); err != nil {
		t.Fatal(err)
	}
	e.keyFile = filepath.Join(base, "keys", "key")
	e.init()
	e.launch()
	const engineAt = "real/engine"
	p, far := onThisComputer(e, base), onThisComputer(e, t.TempDir())
	put(t, far.root, map[string]string{"c.txt": "c"})
	farBefore := inventory(t, far.root)
	within := strings.TrimPrefix(base, "/") + "/"
	connect := func(folder string) string { return e.add("local", filepath.Join(base, folder), nil) }
	wayUp, atHome, atState := connect("way up"), connect("up/home"), connect(engineAt+"/state")
	places := func() (all []uint64) {
		for _, dir := range []string{"", "config", "state", "cache", "run"} {
			info, err := plain.Lstat(p.disk(engineAt + "/" + dir))
			if err != nil {
				t.Fatalf("a folder of the engine is gone: %v", err)
			}
			all = append(all, info.Sys().(*syscall.Stat_t).Ino)
		}
		return all
	}
	before, numbers := inventory(t, base, engineAt), places()
	unchanged := func(what string) {
		t.Helper()
		wantInventory(t, base, before, engineAt)
		far.want(farBefore)
		for i, number := range places() {
			if number != numbers[i] {
				t.Errorf("%s: a folder of the engine is another one now", what)
			}
		}
		if t.Failed() {
			t.Fatalf("stopped after %s, because the rest would only be a consequence", what)
		}
	}

	stay := map[string]wire.Location{
		"the root of a connection at the home folder": {Connection: atHome},
		"the root of a connection at the state":       {Connection: atState},
		"the root of this computer":                   {Connection: wire.LocalID},
		"the root of another connection":              p.at(""),
		"the database by its own connection":          {Connection: atState, Path: "state.db"},
		"the home folder below a link":                {Connection: wayUp, Path: "home"},
	}
	for _, at := range []string{
		"up/home", "up", engineAt, "real", engineAt + "/state", engineAt + "/state/state.db", engineAt + "/config",
		engineAt + "/config/connections.sealed", engineAt + "/run/engine.json", "settings/home", "settings", "keys/key", "keys",
		"way up/home", "way to real/engine", "way to real/engine/cache", "settings/home/state", "settings/home/state/state.db",
	} {
		stay[at] = p.at(at)
		stay[at+" by its whole path"] = wire.Location{Connection: wire.LocalID, Path: within + at}
	}
	stay["the folder above everything"] = wire.Location{Connection: wire.LocalID, Path: strings.TrimSuffix(within, "/")}
	for name, at := range stay {
		elsewhere := wire.Location{Connection: at.Connection}
		switch at.Connection {
		case wayUp:
			elsewhere.Path = "home 2"
		case atHome:
			elsewhere.Path = "docs"
		case wire.LocalID:
			elsewhere.Path = within + "free/folder"
		case p.connection:
			elsewhere.Path = "free/folder"
		}
		requests := takingAway(at, elsewhere)
		requests["move to another connection"] = wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at), Target: far.to("")}
		for operation, request := range requests {
			e.refusedAtOnce(operation+" "+name, request, "sources")
			unchanged(operation + " " + name)
		}
		// One bad thing among good ones is enough.
		if at.Connection == p.connection {
			e.refusedAtOnce("with others, "+name, wire.NewTransfer{Operation: wire.OperationDelete, Sources: append(p.sources("free/a.txt"), wire.Sources(at)...)}, "sources")
			unchanged("with others, " + name)
		}
	}
	for _, into := range []string{engineAt + "/config", engineAt + "/state", "settings/home/config", "settings/home/run", "way to real/engine/cache"} {
		e.refusedAtOnce("move into "+into, wire.NewTransfer{Operation: wire.OperationMove, Sources: p.sources("free/a.txt"), Target: p.to(into)}, "target")
		unchanged("move into " + into)
		e.refusedAtOnce("move from another connection into "+into, wire.NewTransfer{Operation: wire.OperationMove, Sources: far.sources("c.txt"), Target: p.to(into)}, "target")
		unchanged("move from another connection into " + into)
		err := e.do(http.MethodPost, "/v1/connections/"+p.connection+"/folders", wire.NewFolder{Path: into + "/new"}, nil)
		if err == nil {
			t.Errorf("a new folder in %s", into)
		}
		if _, err := plain.Lstat(p.disk(into + "/new")); !os.IsNotExist(err) {
			t.Errorf("there is a new folder in %s: %v", into, err)
		}
		unchanged("a new folder in " + into)
	}

	// Everything else can be moved and deleted, also what is in the home folder, what has nearly the
	// same name, and a link to one of these places.
	e.whole(p.move("up/home", p.sources("free/a.txt")...), 1)
	e.whole(p.move("free/folder", p.sources("up/home/docs", "way up", "way to real")...), 3)
	for _, at := range []string{"up/home/notes.txt", "up/home 2", "real/engine.old", "free"} {
		e.whole(p.remove(p.sources(at)...), 1)
		if _, err := plain.Lstat(p.disk(at)); !os.IsNotExist(err) {
			t.Errorf("%s is still there: %v", at, err)
		}
	}
	if text := readFile(t, p.disk("up/home/a.txt")); text != "a" {
		t.Errorf("the file in the home folder has %q", text)
	}

	// The engine still finds everything of its own.
	if code := e.stop(syscall.SIGTERM); code != 0 {
		t.Errorf("the engine ended with code %d", code)
	}
	e.launch()
	if _, err := p.list(p.connection, "up/home"); err != nil {
		t.Errorf("after a restart: %v", err)
	}
}

// What can never work is refused at once and leaves nothing behind.
func TestMovesThatAreRefused(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		put(t, p.root, map[string]string{
			"docs/a.txt": "a", "docs/b.txt": "b", "docs/sub/c.txt": "c", "there/": "", "old/.filebridge-trash/2026-01-02_030405_abcdefgh/d.txt": "d",
		})
		before := inventory(t, p.root)
		for operation, request := range takingAway(p.at(""), p.at("there")) {
			p.refusedAtOnce(operation+" the root", request, "sources")
		}
		source := p.sources("docs/a.txt")[0]
		for _, name := range []string{
			".", "..", "a/b", "/a", "a/", `a\b`, "../b.txt", "．．", "a／b", "a\x00b",
			".filebridge-trash", ".FileBridge-Trash", "filebridge-trash", ".filebridge-trash-2026", "fb-abcdef.partial", ".fb-abcdef.partial",
		} {
			p.refusedAtOnce("the name "+name, p.renaming(source, name), "name")
		}
		two := p.renaming(source, "new.txt")
		two.Sources = p.sources("docs/a.txt", "docs/b.txt")
		p.refusedAtOnce("one name for two things", two, "name")

		other := onThisComputer(p.engine, t.TempDir())
		put(t, other.root, map[string]string{"docs/e.txt": "e", "there/": ""})
		otherBefore := inventory(t, other.root)
		for what, n := range map[string]wire.NewTransfer{
			"no source":                    {Operation: wire.OperationDelete, Sources: []wire.Source{}},
			"a move without a target":      {Operation: wire.OperationMove, Sources: p.sources("docs/a.txt")},
			"a delete with a target":       {Operation: wire.OperationDelete, Sources: p.sources("docs/a.txt"), Target: p.to("there")},
			"a delete with a rule":         {Operation: wire.OperationDelete, Sources: p.sources("docs/a.txt"), OnConflict: wire.KeepBoth},
			"a delete with a name":         {Operation: wire.OperationDelete, Sources: p.sources("docs/a.txt"), Name: "b"},
			"a restore by the wrong route": {Operation: wire.OperationRestore, Sources: p.sources("docs/a.txt")},
			"an unknown operation":         {Operation: "shred", Sources: p.sources("docs/a.txt")},
			"an unknown rule":              {Operation: wire.OperationMove, Sources: p.sources("docs/a.txt"), Target: p.to("there"), OnConflict: "replace"},
			"from two connections":         {Operation: wire.OperationMove, Sources: append(p.sources("docs/a.txt"), other.sources("docs/e.txt")...), Target: p.to("there")},
		} {
			if _, err := p.ask(n); wire.CodeOf(err) != wire.CodeBadRequest {
				t.Errorf("%s: %v", what, err)
			}
		}

		// A move to another connection is a copy first, so other things are impossible there. Each answer says what
		// to do in its place.
		away := func(onConflict, name string, sources ...wire.Source) wire.NewTransfer {
			return wire.NewTransfer{Operation: wire.OperationMove, Sources: sources, Target: other.to("there"), OnConflict: onConflict, Name: name}
		}
		const trash = "old/.filebridge-trash"
		one := p.sources("docs/a.txt")
		for what, test := range map[string]struct {
			n           wire.NewTransfer
			field, text string
		}{
			"sources in two connections": {away("", "", append(p.sources("docs/a.txt"), other.sources("docs/e.txt")...)...), "sources", "use one transfer for each"},
			"a new name":                 {away("", "b.txt", one...), "name", "move it first, and then rename it"},
			"something in a trash":       {away("", "", p.sources("docs/b.txt", trash+"/2026-01-02_030405_abcdefgh/d.txt")...), "sources", "put it back first, or copy it"},
			"a folder in a trash":        {away("", "", p.sources(trash+"/2026-01-02_030405_abcdefgh")...), "sources", "put it back first, or copy it"},
			"a trash":                    {away("", "", p.sources(trash)...), "sources", "put it back first, or copy it"},
			"a whole connection":         {away("", "", p.sources("")...), "sources", ""},
			"the rule replace":           {away(wire.Replace, "", one...), "on_conflict", "keep_both, skip"},
			"the rule update":            {away(wire.Update, "", one...), "on_conflict", "keep_both, skip"},
			"the rule fail":              {away(wire.Fail, "", one...), "on_conflict", "keep_both, skip"},
		} {
			p.refusedAtOnce("to another connection, "+what, test.n, test.field)
			if _, err := p.ask(test.n); wire.CodeOf(err) != wire.CodeBadRequest || !strings.Contains(err.Error(), test.text) {
				t.Errorf("to another connection, %s: %v, want a text with %q", what, err, test.text)
			}
		}
		var all []wire.Transfer
		if err := p.do(http.MethodGet, "/v1/transfers", nil, &all); err != nil || len(all) != 0 {
			t.Errorf("the list has %d transfers, %v", len(all), err)
		}
		p.want(before)
		other.want(otherBefore)

		// These can turn out later. Nothing happens either.
		for what, n := range map[string]wire.NewTransfer{
			"a folder into itself":            {Operation: wire.OperationMove, Sources: p.sources("docs"), Target: p.to("docs")},
			"a folder into one that is in it": {Operation: wire.OperationMove, Sources: p.sources("docs"), Target: p.to("docs/sub")},
			"into a file":                     {Operation: wire.OperationMove, Sources: p.sources("docs/a.txt"), Target: p.to("docs/b.txt")},
			"a thing that is not there":       {Operation: wire.OperationDelete, Sources: p.sources("docs/none")},
		} {
			tr, err := p.ask(n)
			if err == nil {
				tr = p.finished(tr.ID)
			}
			if tr.Files.Done != 0 {
				t.Errorf("%s: %s", what, summary(tr))
			}
			p.tidyTrash("docs")
			before.anyTime("docs")
			p.want(before)
		}
	})
}

// A new folder is one request with an answer, and it takes nobody's name.
func TestNewFolder(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		put(t, p.root, map[string]string{"docs/a.txt": "a"})
		now := inventory(t, p.root)
		create := func(at string, parents bool) (wire.Entry, error) {
			var entry wire.Entry
			err := p.do(http.MethodPost, "/v1/connections/"+p.connection+"/folders", wire.NewFolder{Path: at, Parents: parents}, &entry)
			return entry, err
		}
		for _, at := range []string{"docs/new", "İstanbul: ş", "docs/new/sub"} {
			entry, err := create(at, false)
			if err != nil || entry.Kind != wire.Folder || entry.Path != at || entry.Name != path.Base(at) {
				t.Errorf("%q: %+v, %v", at, entry, err)
			}
			now = p.want(now.after(t, []string{at}))
		}
		for at, code := range map[string]wire.Code{
			"docs/new": wire.CodeExists, "docs/a.txt": wire.CodeExists, "docs/..": wire.CodeBadRequest, "docs/": wire.CodeBadRequest,
		} {
			if _, err := create(at, false); wire.CodeOf(err) != code {
				t.Errorf("%q: %v, want %s", at, err, code)
			}
		}
		if _, err := create("none/deep", false); err == nil {
			t.Error("a folder was made for a new folder, and nobody has asked for it")
		}
		p.want(now)
		for range 2 {
			if entry, err := create("one/two/three", true); err != nil || entry.Path != "one/two/three" {
				t.Errorf("with the folders above: %+v, %v", entry, err)
			}
		}
		p.want(now.after(t, []string{"one", "one/two", "one/two/three"}))
	})
}
