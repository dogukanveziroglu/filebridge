package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/connection"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/catalog"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/transfer"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// asked is a queue that notes what gets through the checks.
type asked struct {
	created []wire.NewTransfer
	calls   []string
	during  func() // called by those that use a connection
}

func (a *asked) Create(ctx context.Context, n wire.NewTransfer) (wire.Transfer, error) {
	a.created = append(a.created, n)
	return wire.Transfer{ID: "t_new"}, ctx.Err()
}

func (a *asked) Restore(_ context.Context, id string) (wire.Transfer, error) {
	a.calls = append(a.calls, "restore "+id)
	a.during()
	return wire.Transfer{ID: "t_new"}, nil
}

func (a *asked) RestoreTrash(_ context.Context, ids []string) (wire.Transfer, error) {
	a.calls = append(a.calls, "restore "+strings.Join(ids, " "))
	a.during()
	return wire.Transfer{ID: "t_new"}, nil
}

func (a *asked) Trash(_ context.Context, which wire.TrashFilter, cursor string) (wire.Trash, error) {
	connection := ""
	if which.Connection != nil {
		connection = *which.Connection
	}
	a.calls = append(a.calls, "trash "+connection+" "+cursor)
	return wire.Trash{}, nil
}

func (a *asked) EraseTrash(_ context.Context, e wire.EraseTrash) (wire.Transfer, error) {
	if e.All != nil {
		e.IDs = []string{"all", e.All.Seen}
	}
	a.calls = append(a.calls, "erase "+strings.Join(e.IDs, " "))
	a.during()
	return wire.Transfer{ID: "t_new"}, nil
}

func (a *asked) Get(_ context.Context, id string) (wire.Transfer, error) {
	return wire.Transfer{ID: id}, nil
}

func (a *asked) ForgetEntries(_ context.Context, f wire.ForgetTrash) (wire.ForgottenTrash, error) {
	a.calls = append(a.calls, "forget "+strings.Join(f.IDs, " "))
	a.during()
	return wire.ForgottenTrash{Removed: len(f.IDs)}, nil
}

// quiet is a queue without a transfer, for the connections.
type quiet struct{ connection.Queue }

func (quiet) List(context.Context) ([]wire.Transfer, error)      { return nil, nil }
func (quiet) Unfinished(context.Context, string) (string, error) { return "", nil }
func (quiet) InTrash(context.Context, string) (int, error)       { return 0, nil }
func (quiet) ForgetTrash(context.Context, string) error          { return nil }

func (d *disk) through() *through {
	return newThrough(d.files, withDrives(transfer.New(d.runtime), d.runtime), d.runtime)
}

func (d *disk) core() (*realCore, *transfers, *asked) {
	c := &realCore{Service: connection.New(d.connections, runtimeOf{d.runtime}, catalog.Catalog{}, quiet{}), runtime: d.runtime, files: d.through(), uses: d.uses, trusted: d.trusted, contacts: newContacts()}
	a := &asked{during: func() {}}
	return c, &transfers{core: c, behind: a}, a
}

// wantField checks that an error is about a field of the request, and names it.
func wantField(t *testing.T, what string, err error, code wire.Code, field string, texts ...string) {
	t.Helper()
	e, ok := errors.AsType[*wire.Error](err)
	if !ok || e.Code != code || e.Details == nil || e.Details.Field != field {
		t.Errorf("%s: got %+v, want %s about %s", what, err, code, field)
		return
	}
	for _, text := range texts {
		if !strings.Contains(e.Message, text) {
			t.Errorf("%s: the message has no %q: %s", what, text, e.Message)
		}
	}
}

func TestCreateChecksTheRequest(t *testing.T) {
	d := newDisk(t)
	_, api, behind := d.core()
	server := func(path string) wire.Location { return wire.Location{Connection: "c_server", Path: path} }
	share := func(connection, path string) wire.Location { return wire.Location{Connection: connection, Path: path} }
	docs := at(filepath.Join(d.home, "docs"))
	fine := at(filepath.Join(d.folder, "docs", "a.txt"))
	move := func(target wire.Location, sources ...wire.Location) wire.NewTransfer {
		return wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(sources...), Target: &target}
	}
	remove := func(sources ...wire.Location) wire.NewTransfer {
		return wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(sources...)}
	}
	seen := func(name string, n wire.NewTransfer) wire.NewTransfer { n.TargetHas = name; return n }
	named := func(name string, n wire.NewTransfer) wire.NewTransfer { n.Name = name; return n }
	for name, test := range map[string]struct {
		request wire.NewTransfer
		field   string // empty: it is let through
		text    string
	}{
		"move":                      {move(docs, fine), "", ""},
		"move at a server":          {move(server("b"), server("a")), "", ""},
		"delete":                    {remove(fine, at(filepath.Join(d.home, "docs"))), "", ""},
		"delete at a server":        {remove(server("home"), server("etc")), "", ""},
		"delete something gone":     {remove(at(filepath.Join(d.folder, "gone"))), "", ""},
		"delete a link to the home": {remove(at(filepath.Join(d.folder, "link to home"))), "", ""},
		"move into the home folder": {move(at(d.home), fine), "", ""},
		"a copy of a place":         {wire.NewTransfer{Sources: wire.Sources(at(d.places[0])), Target: &docs}, "", ""}, // the item says why

		"a path that leaves the connection": {remove(server("a/../../b")), "sources", "a/../../b"},
		"a target with a slash in front":    {move(server("/b"), server("a")), "target", "/b"},
		"the root of a connection":          {remove(server("")), "sources", "whole connection"},
		"the root of another one":           {move(docs, wire.Location{Connection: "c_home"}), "sources", "whole connection"},
		"the home folder":                   {remove(fine, at(d.home)), "sources", "your home folder"},
		"the folder above it":               {move(docs, at(filepath.Dir(d.home))), "sources", "your home folder"},
		"through a link":                    {remove(at(filepath.Join(d.folder, "link to base", "people"))), "sources", "your home folder"},
		"through another connection":        {remove(wire.Location{Connection: "c_home", Path: "docs"}, wire.Location{Connection: "c_home", Path: ".config"}), "sources", d.places[0]},
		"a place":                           {remove(at(d.keyFile)), "sources", "belongs to the engine"},
		"into a place":                      {move(at(d.places[1]), fine), "target", "belongs to the engine"},

		"the trash":                 {remove(server("docs/.filebridge-trash")), "sources", "in the trash already"},
		"something in the trash":    {remove(server("a"), server("docs/.Filebridge-Trash/x/b")), "sources", "docs/.Filebridge-Trash/x/b"},
		"a trash of its own":        {remove(server(".filebridge-trash-2026-12-23_140322_x/b")), "sources", "in the trash already"},
		"moved out of the trash":    {move(server(""), server("docs/.filebridge-trash/x/b")), "", ""},
		"a share":                   {remove(share("c_shares", "music")), "sources", "share"},
		"in a share":                {remove(share("c_shares", "music/a")), "", ""},
		"below a share as the root": {remove(share("c_share", "a")), "", ""},
		"to the list of shares":     {move(share("c_shares", ""), share("c_shares", "music/a")), "target", "shares"},
		"to a share":                {move(share("c_shares", "music"), share("c_shares", "music/a/b")), "", ""},

		// What is moved to another connection goes to the trash in the end, so everything stays that a delete leaves.
		"moved to a server":              {move(server("b"), fine, at(filepath.Join(d.home, "docs"))), "", ""},
		"moved from a server":            {move(docs, server("a")), "", ""},
		"a connection, to a server":      {move(server("b"), wire.Location{Connection: "c_home"}), "sources", "whole connection"},
		"a server, to this computer":     {move(docs, server("")), "sources", "whole connection"},
		"a place, to a server":           {move(server("b"), fine, at(d.keyFile)), "sources", "belongs to the engine"},
		"a folder with places":           {move(server("b"), at(filepath.Dir(d.home))), "sources", "your home folder"},
		"by its other name, to a server": {move(server("b"), wire.Location{Connection: "c_home", Path: ".config"}), "sources", d.places[0]},
		"from a server into a place":     {move(at(d.places[1]), server("a")), "target", "belongs to the engine"},
		"a share, to a server":           {move(server("b"), share("c_shares", "music")), "sources", "share"},
		"from a server to the shares":    {move(share("c_shares", ""), server("a")), "target", "shares"},
		"from a server into a share":     {move(share("c_shares", "music"), server("a")), "", ""},
		"from a server without files":    {move(server(""), server("a"), share("c_way", "a")), "sources", `"gate" only leads to other servers`},
		"to a server without files":      {move(share("c_way", "a"), server("a")), "target", `"gate" only leads to other servers`},

		"a new name":             {named("b.txt", move(server(""), server("a.txt"))), "", ""},
		"a name of every kind":   {named(`‛a␊ş:"*?`, move(server(""), server("a.txt"))), "", ""},
		"a real look-alike":      {named("AC‛／DC", move(server(""), server("a.txt"))), "", ""}, // rclone has quoted it
		"a name with dots":       {named("...", move(server(""), server("a.txt"))), "", ""},
		"a slash":                {named("sub/b.txt", move(server(""), server("a.txt"))), "name", "slash"},
		"a slash at the end":     {named("b/", move(server(""), server("a.txt"))), "name", "slash"},
		"a slash, for Windows":   {named(`sub\b.txt`, move(server(""), server("a.txt"))), "name", "backslash"},
		"a slash, for rclone":    {named("sub／b.txt", move(server(""), server("a.txt"))), "name", "slash"},
		"one behind a quote":     {named("sub‛‛／b.txt", move(server(""), server("a.txt"))), "name", "slash"},
		"the folder above":       {named("..", move(server(""), server("a.txt"))), "name", ".."},
		"look-alikes":            {named("．．", move(server(""), server("a.txt"))), "name", ""},
		"above, for Windows":     {named(`..\b`, move(server(""), server("a.txt"))), "name", ""},
		"a dot":                  {named(".", move(server(""), server("a.txt"))), "name", ""},
		"a NUL":                  {named("a\x00", move(server(""), server("a.txt"))), "name", ""},
		"the name of the trash":  {named("Filebridge-trash", move(server(""), server("a.txt"))), "name", "uses itself"},
		"a hidden name of it":    {named(".filebridge-trash-x", move(server(""), server("a.txt"))), "name", "uses itself"},
		"a temporary name":       {named("fb-x7.partial", move(server(""), server("a.txt"))), "name", "uses itself"},
		"a hidden temporary one": {named(".FB-x7.Partial", move(server(""), server("a.txt"))), "name", "uses itself"},
		"almost a temporary one": {named("fb-x7.partial.txt", move(server(""), server("a.txt"))), "", ""},
		"seen in the target":     {seen("b ş", move(server(""), server("a"))), "", ""},
		"seen, of every kind":    {seen(`a\b／c`, move(server(""), server("a"))), "", ""}, // names that exist can have both
		"moved, of every kind":   {move(server(`x\y`), server(`a\b／c`)), "", ""},
		"seen in another folder": {seen("b/c", move(server(""), server("a"))), "target_has", "b/c"},
		"seen above the target":  {seen("..", move(server(""), server("a"))), "target_has", ".."},
		"a name for two":         {named("b", move(server(""), server("a"), server("c"))), "name", "one source"},
		"a name for a copy":      {named("b", wire.NewTransfer{Sources: wire.Sources(server("a")), Target: &docs}), "name", "only a move"},
		"a name for a delete":    {named("b", remove(server("a"))), "name", "only a move"},
	} {
		behind.created = nil
		_, err := api.Create(t.Context(), test.request)
		if test.field == "" {
			if err != nil || len(behind.created) != 1 {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		wantField(t, name, err, wire.CodeBadRequest, test.field, filepath.ToSlash(test.text))
		if len(behind.created) > 0 {
			t.Errorf("%s: the queue was asked", name)
		}
	}
	for _, n := range []wire.NewTransfer{remove(wire.Location{Connection: "c_gone", Path: "a"}), move(wire.Location{Connection: "c_gone"}, server("a"))} {
		if _, err := api.Create(t.Context(), n); wire.CodeOf(err) != wire.CodeNotFound {
			t.Errorf("a connection that does not exist: %v", err)
		}
	}
}

// A copy that replaces files takes the old ones away, so it is refused like a delete if that would be a place of
// the engine. One that replaces nothing is let through as before, and its items say why.
func TestCreateChecksWhatIsReplaced(t *testing.T) {
	d := newDisk(t)
	_, api, behind := d.core()
	server := func(path string) wire.Location { return wire.Location{Connection: "c_server", Path: path} }
	inHome := func(path string) wire.Location { return wire.Location{Connection: "c_home", Path: path} }
	copied := func(target wire.Location, sources ...wire.Location) wire.NewTransfer {
		return wire.NewTransfer{Sources: wire.Sources(sources...), Target: &target}
	}
	config, keys := filepath.Dir(d.places[0]), filepath.Dir(d.keyFile)
	for name, test := range map[string]struct {
		request wire.NewTransfer
		field   string // empty: it is let through
		text    string
	}{
		"a file":                             {copied(at(filepath.Join(d.folder, "docs")), server("x/a.txt")), "", ""},
		"at a server":                        {copied(server(".config"), at(filepath.Join(d.folder, "docs"))), "", ""},
		"into the home folder":               {copied(at(d.home), server("docs")), "", ""},
		"over the home folder":               {copied(at(filepath.Dir(d.home)), server("backup/me")), "", ""}, // the two are joined
		"over a folder around a place":       {copied(at(d.home), server("backup/.config")), "", ""},
		"everything into the home folder":    {copied(inHome(""), server("")), "", ""},
		"beside a place":                     {copied(at(config), server("filebridge2"), server("key")), "", ""},
		"a place, into another folder":       {copied(at(filepath.Join(d.folder, "docs")), at(d.keyFile)), "", ""}, // the item says why
		"over a link that leads nowhere":     {copied(at(d.folder), server("dead link")), "", ""},
		"an odd name":                        {copied(at(d.folder), server("a␊b‛／")), "", ""},
		"over the key file":                  {copied(at(keys), server("a.txt"), server("backup/key")), "sources", d.keyFile},
		"over a place":                       {copied(at(config), server("a"), server("backup/filebridge")), "sources", "belongs to the engine"},
		"over a place at the root":           {copied(at(keys), server("key")), "sources", "belongs to the engine"},
		"over the folder that is behind one": {copied(at(filepath.Join(d.home, "dotfiles")), server("filebridge")), "sources", "belongs to the engine"},
		"over a link to one":                 {copied(at(d.folder), server("link to config")), "sources", "belongs to the engine"},
		"through a link":                     {copied(at(filepath.Join(d.home, "link to other", "keys")), server("key")), "sources", "belongs to the engine"},
		"through another connection":         {copied(inHome(".config"), server("filebridge")), "sources", "belongs to the engine"},
		"into a place":                       {copied(at(d.places[1]), server("a")), "target", "belongs to the engine"},
		"everything into a place":            {copied(at(d.places[1]), server("")), "target", "belongs to the engine"},
		"into a folder in a place":           {copied(inHome(".config/filebridge/below"), server("a")), "target", "belongs to the engine"},
		"a trash":                            {copied(server("docs"), server("a"), server("old/.filebridge-trash")), "sources", `"old/.filebridge-trash" is a trash`},
		"a trash with another name":          {copied(at(filepath.Join(d.folder, "docs")), server("Filebridge-Trash-2026-12-23_140322_x")), "sources", "is a trash"},
		"what is in a trash":                 {copied(server("docs"), server("old/.filebridge-trash/x"), server(".filebridge-trash/y/b")), "", ""},
	} {
		for _, rule := range []string{wire.Replace, wire.Update, wire.Skip, wire.KeepBoth, "", "something else"} {
			behind.created = nil
			test.request.OnConflict = rule
			_, err := api.Create(t.Context(), test.request)
			if test.field == "" || rule != wire.Replace && rule != wire.Update {
				if err != nil || len(behind.created) != 1 || behind.created[0].OnConflict != rule {
					t.Errorf("%s, %q: %v", name, rule, err)
				}
				continue
			}
			wantField(t, name+", "+rule, err, wire.CodeBadRequest, test.field, filepath.ToSlash(test.text))
			if len(behind.created) > 0 {
				t.Errorf("%s, %s: the queue was asked", name, rule)
			}
		}
	}
	// The queue says what is missing.
	if _, err := api.Create(t.Context(), wire.NewTransfer{Sources: wire.Sources(server("a")), OnConflict: wire.Replace}); err != nil {
		t.Errorf("without a target: %v", err)
	}
	gone := wire.Location{Connection: "c_gone"}
	for _, n := range []wire.NewTransfer{copied(gone, server("a")), copied(server("a"), gone)} {
		n.OnConflict = wire.Update
		if _, err := api.Create(t.Context(), n); wire.CodeOf(err) != wire.CodeNotFound {
			t.Errorf("a connection that does not exist: %v", err)
		}
	}
}

// A network drive whose server is off never answers. A request that waited for it would not be in the list, so nobody
// could give it up, and it would keep others waiting.
func TestCreateDoesNotWaitForADisk(t *testing.T) {
	var requests, questions atomic.Int32
	t.Cleanup(func() { // after that of the disk, which waits for the end of all questions
		if questions.Load() > requests.Load() {
			t.Errorf("%d requests have asked %d times", requests.Load(), questions.Load())
		}
	})
	d := newDisk(t)
	_, api, behind := d.core()
	docs, inHome := at(filepath.Join(d.folder, "docs")), wire.Location{Connection: "c_home", Path: "docs"}
	remove := wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(docs, inHome)}
	if _, err := api.Create(t.Context(), remove); err != nil { // opens both connections
		t.Fatal(err)
	}
	silence := make(chan struct{})
	t.Cleanup(func() { close(silence) })
	d.files.patience = time.Millisecond
	d.files.places = func() []string {
		questions.Add(1)
		<-silence
		return d.places
	}
	server := wire.Location{Connection: "c_server", Path: "a"}
	for name, n := range map[string]wire.NewTransfer{
		"replace": {Sources: wire.Sources(server), Target: &docs, OnConflict: wire.Replace},
		"update":  {Sources: wire.Sources(server), Target: &inHome, OnConflict: wire.Update},
		"move":    {Operation: wire.OperationMove, Sources: wire.Sources(at(filepath.Join(d.folder, "docs", "a.txt"))), Target: &docs},
		"delete":  remove,
	} {
		requests.Add(1)
		behind.created = nil
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		_, err := api.Create(ctx, n)
		if err != nil || len(behind.created) != 1 || ctx.Err() != nil {
			t.Errorf("%s: %v, %d created, %v", name, err, len(behind.created), ctx.Err())
		}
		cancel()
	}
}

// Nobody deletes a connection while a new transfer begins to use it.
func TestTrashKeepsItsConnections(t *testing.T) {
	d := newDisk(t)
	c, api, behind := d.core()
	home := "c_home"
	for what, call := range map[string]func() (wire.Transfer, error){
		"restore t_1":     func() (wire.Transfer, error) { return api.Restore(t.Context(), "t_1") },
		"restore e_1 e_2": func() (wire.Transfer, error) { return api.RestoreTrash(t.Context(), []string{"e_1", "e_2"}) },
		"erase e_1 e_2": func() (wire.Transfer, error) {
			return api.EraseTrash(t.Context(), wire.EraseTrash{IDs: []string{"e_1", "e_2"}})
		},
		"erase all 9-5": func() (wire.Transfer, error) {
			return api.EraseTrash(t.Context(), wire.EraseTrash{All: &wire.AllTrash{TrashFilter: wire.TrashFilter{Connection: &home}, Seen: "9-5"}})
		},
		"forget e_1": func() (wire.Transfer, error) {
			got, err := api.ForgetEntries(t.Context(), wire.ForgetTrash{IDs: []string{"e_1"}})
			if got.Removed != 1 {
				t.Errorf("forgot %+v", got)
			}
			return wire.Transfer{ID: "t_new"}, err
		},
	} {
		behind.calls = nil
		behind.during = func() {
			if c.using.TryLock() {
				c.using.Unlock()
				t.Errorf("%s: a connection could be deleted meanwhile", what)
			}
		}
		if got, err := call(); err != nil || got.ID != "t_new" || !slices.Equal(behind.calls, []string{what}) {
			t.Errorf("%s: got %+v, %v after %q", what, got, err, behind.calls)
		}
	}
}

func TestTrashOfAConnection(t *testing.T) {
	d := newDisk(t)
	_, api, behind := d.core()
	of := func(connection string) wire.TrashFilter { return wire.TrashFilter{Connection: &connection} }
	for _, which := range []wire.TrashFilter{{}, of(wire.LocalID), of("c_home")} {
		if _, err := api.Trash(t.Context(), which, "x"); err != nil {
			t.Errorf("%+v: %v", which, err)
		}
	}
	if want := []string{"trash  x", "trash local x", "trash c_home x"}; !slices.Equal(behind.calls, want) {
		t.Errorf("the calls were %q", behind.calls)
	}
	behind.calls = nil
	gone := of("c_gone")
	_, show := api.Trash(t.Context(), gone, "")
	_, erase := api.EraseTrash(t.Context(), wire.EraseTrash{All: &wire.AllTrash{TrashFilter: gone, Seen: "9-5"}})
	_, forget := api.ForgetEntries(t.Context(), wire.ForgetTrash{Missing: true, Connection: gone.Connection})
	for what, err := range map[string]error{"show": show, "erase": erase, "forget": forget} {
		if wire.CodeOf(err) != wire.CodeNotFound {
			t.Errorf("%s, of a connection that does not exist: %v", what, err)
		}
	}
	if len(behind.calls) > 0 {
		t.Errorf("the queue was asked: %q", behind.calls)
	}
}

// Whoever clears the list must not lose the only line that says which original has stayed, or has something new in it.
func TestWhatClearLeaves(t *testing.T) {
	originals := func(o wire.Originals) *wire.Originals { return &o }
	for name, test := range map[string]struct {
		transfer wire.Transfer
		want     bool
	}{
		"a copy":                    {wire.Transfer{State: wire.TransferFinished, Files: wire.FileCounts{Total: 2, Done: 1, Skipped: 1}}, true},
		"a file has failed":         {wire.Transfer{State: wire.TransferFinished, Files: wire.FileCounts{Total: 2, Done: 1, Failed: 1}}, false},
		"a warning":                 {wire.Transfer{State: wire.TransferFinished, Warnings: []string{"x"}}, false},
		"cancelled":                 {wire.Transfer{State: wire.TransferCancelled}, false},
		"not at its end":            {wire.Transfer{State: wire.TransferWaiting}, false},
		"all originals went":        {wire.Transfer{State: wire.TransferFinished, Originals: originals(wire.Originals{Total: 2, Done: 2})}, true},
		"one was left out":          {wire.Transfer{State: wire.TransferFinished, Files: wire.FileCounts{Skipped: 1}, Originals: originals(wire.Originals{Total: 2, Done: 1})}, true},
		"one original has a reason": {wire.Transfer{State: wire.TransferFinished, Files: wire.FileCounts{Total: 9, Done: 9}, Originals: originals(wire.Originals{Total: 2, Done: 1, Failed: 1})}, false},
		"a part of a run":           {wire.Transfer{State: wire.TransferFinished, Origin: wire.RunOrigin + "r_1"}, false},
		"nobody knows where one is": {wire.Transfer{State: wire.TransferFinished, Files: wire.FileCounts{Skipped: 1}, Originals: originals(wire.Originals{Total: 1, Unclear: 1})}, false},
	} {
		if got := isWithoutProblem(test.transfer); got != test.want {
			t.Errorf("%s: got %v", name, got)
		}
	}
}

func TestNewFolder(t *testing.T) {
	d := newDisk(t)
	d.files.files = withDrives(transfer.New(d.runtime), d.runtime)
	c, _, _ := d.core()
	c.queue = d.idleQueue(t)
	if err := errors.Join(
		d.connections.Add(store.Connection{ID: "c_objects", Type: "memory"}),
		os.WriteFile(filepath.Join(d.folder, "docs", "ü"), nil, 0o600), // one character
	); err != nil {
		t.Fatal(err)
	}
	docs := filepath.Join(d.folder, "docs")
	for _, test := range []struct {
		path    string
		parents bool
	}{
		{docs + "/new", false},
		{docs + "/new/New", false},
		{docs + "/new", true}, // it exists
		{docs + "/a/b␊c/d", true},
		{docs + "/fb-notes", false},
	} {
		entry, err := c.NewFolder(t.Context(), wire.LocalID, wire.NewFolder{Path: inBuiltIn(test.path), Parents: test.parents})
		if err != nil || entry.Path != inBuiltIn(test.path) || entry.Name != filepath.Base(test.path) || entry.Kind != wire.Folder || entry.MTime == nil {
			t.Errorf("%+v: got %+v, %v", test, entry, err)
		}
		if info, err := os.Stat(withLineBreaks(test.path)); err != nil || !info.IsDir() {
			t.Errorf("%+v: %v", test, err)
		}
	}
	for _, test := range []struct {
		name, connection, path string
		parents                bool
		code                   wire.Code
		text                   string
	}{
		{"it exists", wire.LocalID, inBuiltIn(docs) + "/new", false, wire.CodeExists, "new"},
		{"a file", wire.LocalID, inBuiltIn(docs) + "/a.txt", false, wire.CodeExists, "a.txt"},
		{"a file, with the folders above", wire.LocalID, inBuiltIn(docs) + "/a.txt", true, wire.CodeExists, "a.txt"},
		{"the same characters in another form", wire.LocalID, inBuiltIn(docs) + "/u\u0308", false, wire.CodeExists, "ü"},
		{"a link to nowhere", wire.LocalID, inBuiltIn(d.folder) + "/dead link", true, wire.CodeExists, "dead link"},
		{"the root", wire.LocalID, "", true, wire.CodeBadRequest, "name"},
		{"a slash in front", wire.LocalID, docs, false, wire.CodeBadRequest, ""},
		{"a slash at the end", wire.LocalID, inBuiltIn(docs) + "/x/", false, wire.CodeBadRequest, ""},
		{"an empty name", wire.LocalID, inBuiltIn(docs) + "//x", true, wire.CodeBadRequest, ""},
		{"the folder above", wire.LocalID, inBuiltIn(docs) + "/../x", false, wire.CodeBadRequest, ".."},
		{"the trash", wire.LocalID, inBuiltIn(docs) + "/.filebridge-trash", false, wire.CodeBadRequest, "uses itself"},
		{"in the trash", wire.LocalID, inBuiltIn(docs) + "/filebridge-trash/x", true, wire.CodeBadRequest, "uses itself"},
		{"the trash, for Windows", wire.LocalID, inBuiltIn(docs) + `/x\.filebridge-trash`, true, wire.CodeBadRequest, "uses itself"},
		{"a temporary name behind a look-alike", wire.LocalID, inBuiltIn(docs) + "/x／fb-x.partial", true, wire.CodeBadRequest, "uses itself"},
		{"a temporary name", wire.LocalID, inBuiltIn(docs) + "/fb-x.partial", false, wire.CodeBadRequest, "uses itself"},
		{"a server without files", "c_way", "x", true, wire.CodeBadRequest, `"gate" only leads to other servers`},
		{"a bucket", "c_objects", "bucket", true, wire.CodeBadRequest, "at the server itself"},
		{"in a bucket", "c_objects", "bucket/a", true, wire.CodeBadRequest, "This storage has no empty folders. A folder appears with the first file in it."},
	} {
		_, err := c.NewFolder(t.Context(), test.connection, wire.NewFolder{Path: test.path, Parents: test.parents})
		wantField(t, test.name, err, test.code, "path", test.text)
	}
	for _, test := range []struct {
		name, connection, path string
		parents                bool
		code                   wire.Code
	}{
		{"the folder above is missing", wire.LocalID, inBuiltIn(docs) + "/gone/x", false, wire.CodePathNotFound},
		{"the folder above is a file", wire.LocalID, inBuiltIn(docs) + "/a.txt/x", false, wire.CodeNotAFolder},
		{"the folder above is a file, with parents", wire.LocalID, inBuiltIn(docs) + "/a.txt/x", true, wire.CodeNotAFolder},
		{"a place of the engine", wire.LocalID, inBuiltIn(d.places[1]) + "/x", false, wire.CodeBadRequest},
		{"in one of them", wire.LocalID, inBuiltIn(d.places[1]) + "/x/y", true, wire.CodeBadRequest},
		{"no connection", "c_gone", "x", false, wire.CodeNotFound},
	} {
		if _, err := c.NewFolder(t.Context(), test.connection, wire.NewFolder{Path: test.path, Parents: test.parents}); wire.CodeOf(err) != test.code {
			t.Errorf("%s: got %v, want %s", test.name, err, test.code)
		}
	}
	names, err := os.ReadDir(d.places[1])
	if err != nil || len(names) > 0 {
		t.Errorf("a folder of the engine has %v, %v", names, err)
	}
}

// vagueServer is a server that does not tell everything, like one for FTP.
type vagueServer struct {
	servers
	names   queue.Names
	listing wire.Listing
	listErr error
	statErr error
	made    []string
}

func (s *vagueServer) Names(context.Context, wire.Location) (queue.Names, error) { return s.names, nil }
func (s *vagueServer) List(context.Context, wire.Location) (wire.Listing, error) {
	return s.listing, s.listErr
}
func (s *vagueServer) Stat(context.Context, wire.Location) (wire.Entry, error) {
	return wire.Entry{}, s.statErr
}
func (s *vagueServer) MakeFolder(_ context.Context, at wire.Location) error {
	s.made = append(s.made, at.Path)
	return nil
}

func TestNewFolderAtAVagueServer(t *testing.T) {
	d := newDisk(t)
	c, _, _ := d.core()
	c.queue = d.idleQueue(t)
	unclear, missing := wire.Errorf(wire.CodeRemoteError, "cannot tell"), wire.Errorf(wire.CodePathNotFound, "it does not exist")
	photos := wire.Listing{Entries: []wire.Entry{{Name: "Photos", Path: "Photos", Kind: wire.Folder}}}
	for name, test := range map[string]struct {
		server  vagueServer
		parents bool
		want    wire.Code // empty: it is made
		text    string
	}{
		"its list does not show the new folder":        {vagueServer{statErr: unclear}, false, "", ""},
		"nobody knows whether the folder above exists": {vagueServer{listErr: unclear, statErr: unclear}, false, wire.CodeRemoteError, "cannot tell"},
		"the same, but it may be made":                 {vagueServer{listErr: unclear, statErr: unclear}, true, "", ""},
		"it does not answer":                           {vagueServer{listErr: wire.Errorf(wire.CodeRemoteUnreachable, "no route")}, true, wire.CodeRemoteUnreachable, "no route"},
		"it says yes and does nothing":                 {vagueServer{statErr: missing}, false, wire.CodeRemoteError, "is not there"},
		"it says yes to a name that is too long":       {vagueServer{statErr: wire.Errorf(wire.CodeBadRequest, "too long: %w", syscall.ENAMETOOLONG)}, false, wire.CodeBadRequest, "too long"},
		"another case":                                 {vagueServer{listing: photos, statErr: unclear}, false, "", ""},
		"another case, and the server ignores that":    {vagueServer{listing: photos, names: queue.Names{IgnoreCase: true}}, false, wire.CodeExists, "Photos"},
	} {
		d.files.files = &test.server
		entry, err := c.NewFolder(t.Context(), "c_home", wire.NewFolder{Path: "photos", Parents: test.parents})
		if test.want == "" {
			if err != nil || entry.Name != "photos" || entry.Path != "photos" || entry.Kind != wire.Folder || !slices.Equal(test.server.made, []string{"photos"}) {
				t.Errorf("%s: got %+v, %v; made %q", name, entry, err, test.server.made)
			}
		} else if wire.CodeOf(err) != test.want || !strings.Contains(err.Error(), test.text) {
			t.Errorf("%s: got %v, want %s", name, err, test.want)
		}
	}
	// The entry is that of the server: its name can be written in another way.
	d.files.files = &vagueServer{listing: photos, names: queue.Names{IgnoreCase: true}}
	if entry, err := c.NewFolder(t.Context(), "c_home", wire.NewFolder{Path: "photos", Parents: true}); err != nil || entry.Path != "Photos" {
		t.Errorf("a folder that exists: %+v, %v", entry, err)
	}
}

// newSecret is a change of options with a secret, from somebody who has just looked at the connection.
func newSecret(of interface {
	Get(id string) (wire.Connection, error)
}, id string, options map[string]string) wire.ConnectionChange {
	c, _ := of.Get(id)
	return wire.ConnectionChange{Options: options, Where: c.Where}
}
