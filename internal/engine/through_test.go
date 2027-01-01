package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/testvault"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/transfer"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// recorder is what is below the layer. It writes down every place that it gets, and answers as a server does. It only has files, except for
// "folder".
type recorder struct {
	t     *testing.T
	calls []string
	err   error
	// writes returns how the server writes some names, and stored is what it has of a file with the content “abc”. They are nil if nothing is
	// encrypted.
	writes func(names string) string
	stored []byte
}

func (r *recorder) names(names string) string {
	if r.writes == nil {
		return names
	}
	return r.writes(names)
}

func (r *recorder) hasSize(what string, size int64) {
	if want := int64(len(r.content())); size != want {
		r.t.Errorf("the size of %s is %d, and the server has %d", what, size, want)
	}
}

func (r *recorder) content() []byte {
	if r.stored == nil {
		return []byte("abc")
	}
	return r.stored
}

func (r *recorder) note(call string, places ...wire.Location) error {
	for _, at := range places {
		call += " " + at.Connection + ":" + at.Path
	}
	r.calls = append(r.calls, call)
	return r.err
}

func (r *recorder) entry(at wire.Location) wire.Entry {
	kind := wire.File
	if strings.HasSuffix(at.Path, "folder") {
		kind = wire.Folder
	}
	return wire.Entry{Name: lastName(at.Path), Path: at.Path, Kind: kind, Size: new(int64(len(r.content())))}
}

func (r *recorder) Stat(_ context.Context, at wire.Location) (wire.Entry, error) {
	return r.entry(at), r.note("Stat", at)
}
func (r *recorder) Look(_ context.Context, at wire.Location) (wire.Entry, error) {
	return r.entry(at), r.note("Look", at)
}
func (r *recorder) List(_ context.Context, at wire.Location) (wire.Listing, error) {
	return wire.Listing{Entries: []wire.Entry{r.entry(wire.Location{Path: below(at.Path, r.names("a"))})}, Complete: true, Warnings: []string{"“" + below(at.Path, r.names("b")) + "” is left out"}}, r.note("List", at)
}
func (r *recorder) Folder(_ context.Context, at wire.Location) (string, error) {
	return "/mnt", r.note("Folder", at)
}
func (r *recorder) HasFolder(_ context.Context, at wire.Location) (bool, error) {
	return true, r.note("HasFolder", at)
}
func (r *recorder) Has(_ context.Context, at wire.Location) (bool, error) {
	return true, r.note("Has", at)
}
func (r *recorder) MakeFolder(_ context.Context, at wire.Location) error {
	return r.note("MakeFolder", at)
}
func (r *recorder) NewFile(_ context.Context, at wire.Location, content []byte) (wire.Entry, error) {
	if (content != nil) != (r.stored != nil) {
		r.t.Errorf("a new file has the content %q", content)
	}
	return r.entry(at), r.note("NewFile", at)
}
func (r *recorder) SetMode(_ context.Context, at wire.Location, mode changes.Mode) (fs.FileMode, error) {
	return mode.Bits, r.note("SetMode", at)
}
func (r *recorder) SetsTimes(_ context.Context, at wire.Location) error {
	return r.note("SetsTimes", at)
}
func (r *recorder) SetTime(_ context.Context, at wire.Location, seen wire.Entry, _ time.Time) (before, now wire.Entry, err error) {
	r.hasSize("a file that gets another time", *seen.Size)
	return r.entry(at), r.entry(at), r.note("SetTime", at)
}
func (r *recorder) Mark(_ context.Context, u queue.Upload) error { return r.note("Mark", u.Target) }
func (r *recorder) Names(_ context.Context, at wire.Location) (queue.Names, error) {
	return queue.Names{IgnoreCase: true}, r.note("Names", at)
}
func (r *recorder) IsLocal(at wire.Location) bool {
	_ = r.note("IsLocal", at)
	return true
}
func (r *recorder) Upload(_ context.Context, u queue.Upload, progress func(queue.Progress)) (queue.Receipt, error) {
	r.hasSize("the source", *u.Seen.Size)
	if (u.Turn != nil) != (r.stored != nil) {
		r.t.Errorf("the upload is %+v", u)
	}
	progress(queue.Progress{Bytes: 2})
	shown := r.entry(u.Target)
	shown.Stamp = "stamp"
	return queue.Receipt{Size: int64(len(r.content())), Shown: compare.Save(shown)}, r.note("Upload", u.Source, u.Target)
}
func (r *recorder) Commit(_ context.Context, u queue.Upload, _ queue.Receipt) error {
	return r.note("Commit", u.Source, u.Target)
}
func (r *recorder) Replace(_ context.Context, u queue.Upload, _ queue.Receipt, old queue.Old) (queue.Kept, error) {
	place := wire.Location{Connection: u.Target.Connection, Path: old.Place}
	if u.Renames {
		r.hasSize("the file that gets the name", *u.Seen.Size)
	}
	return queue.Kept{Old: new(r.entry(place)), Warning: "“" + u.Target.Path + "” is open"}, r.note("Replace", u.Source, u.Target, place)
}
func (r *recorder) TimeStep(_ context.Context, u queue.Upload) (time.Duration, error) {
	return time.Second, r.note("TimeStep", u.Target)
}
func (r *recorder) Discard(_ context.Context, u queue.Upload) error {
	return r.note("Discard", u.Source, u.Target)
}
func (r *recorder) SHA256(_ context.Context, at wire.Location, _ wire.Entry) (string, error) {
	return "sum", r.note("SHA256", at)
}
func (r *recorder) Read(_ context.Context, at wire.Location, _ wire.Entry, read func(io.Reader) error) error {
	return errors.Join(r.note("Read", at), read(bytes.NewReader(r.content())))
}
func (r *recorder) Info(_ context.Context, at wire.Location, kind wire.EntryKind) (wire.Info, error) {
	said := map[string]string{"MD5": "of what the server has"}
	return wire.Info{Entry: r.entry(at), LeadsTo: r.names("b"), Mode: "rw-r--r--", Type: "text/plain", Hashes: said, More: said}, r.note("Info "+string(kind), at)
}
func (r *recorder) Detail(_ context.Context, at wire.Location) (wire.Entry, error) {
	e := r.entry(at)
	e.Stamp, e.Hash = "stamp", "md5:123"
	return e, r.note("Detail", at)
}
func (r *recorder) Facts(_ context.Context, at wire.Location) (queue.Facts, error) {
	return queue.Facts{SideFacts: wire.SideFacts{Writes: true, IgnoreCase: true}}, r.note("Facts", at)
}
func (r *recorder) Disks(_ context.Context, at wire.Location) ([]queue.Disk, error) {
	return []queue.Disk{{ID: "one"}, {Inside: r.names("x/y"), ID: "other"}}, r.note("Disks", at)
}
func (r *recorder) IsLink(_ context.Context, at wire.Location, child string) (bool, error) {
	return true, r.note("IsLink "+child, at)
}
func (r *recorder) Move(_ context.Context, m queue.Move) error {
	return r.note("Move", wire.Location{Connection: m.Connection, Path: m.From}, wire.Location{Connection: m.Connection, Path: m.To})
}
func (r *recorder) CanMove(_ context.Context, at wire.Location, _ wire.EntryKind) error {
	return r.note("CanMove", at)
}
func (r *recorder) TrashFolder(_ context.Context, at wire.Location, operation string) (string, error) {
	return below(at.Path, ".filebridge-trash/"+operation), r.note("TrashFolder", at)
}
func (r *recorder) Tidy(_ context.Context, at wire.Location) { _ = r.note("Tidy", at) }
func (r *recorder) Erase(_ context.Context, e queue.Erase, on queue.Erasing) error {
	for _, thing := range e.Things {
		if thing.Size != nil {
			r.hasSize("an erased file", *thing.Size)
		}
		r.calls = append(r.calls, "erase "+thing.Name+" "+strings.Join(thing.Holds, " "))
		if len(thing.Holds) > 0 {
			if err := on.Link(thing.Name, folderAbove(wire.Location{Path: thing.Holds[0]}).Path); err != nil {
				return err
			}
		}
		on.Ended(thing.Name, false, r.err)
	}
	return r.note("Erase", e.Folder)
}
func (r *recorder) Store(_ context.Context, at wire.Location) (queue.Store, error) {
	return queue.Store{Way: wire.WayCopy}, r.note("Store", at)
}
func (r *recorder) Relocate(_ context.Context, m queue.Relocation, on queue.Relocating) error {
	if m.Size != nil {
		r.hasSize("what gets another place", *m.Size)
	}
	on.Warn("“" + m.From + "” is still there")
	if err := on.Counted(queue.Counted{Kind: wire.File, Bytes: int64(len(r.content()))}); err != nil {
		return err
	}
	return r.note("Relocate", wire.Location{Connection: m.Connection, Path: m.From}, wire.Location{Connection: m.Connection, Path: m.To})
}
func (r *recorder) Open(_ context.Context, at wire.Location, _ wire.Entry, from int64) (volume.Stream, wire.Entry, error) {
	return part{Reader: bytes.NewReader(r.content()[from:])}, r.entry(at), r.note("Open", at)
}
func (r *recorder) Whole(_ context.Context, at wire.Location, _ int64) ([]byte, wire.Entry, error) {
	return r.content(), r.entry(at), r.note("Whole", at)
}
func (r *recorder) Small(_ context.Context, connection string, paths []string, _ int64) ([][]byte, error) {
	return make([][]byte, len(paths)), r.note("Small", wire.Location{Connection: connection, Path: strings.Join(paths, " ")})
}
func (r *recorder) Space(_ context.Context, at wire.Location) (wire.Space, error) {
	return wire.Space{Free: new(int64(7))}, r.note("Space", at)
}
func (r *recorder) Room(at wire.Location) volume.Room {
	_ = r.note("Room", at)
	return volume.Room{Connection: at.Connection, Streams: 8, Lists: 4}
}
func (r *recorder) Size(_ context.Context, at wire.Location, _ wire.EntryKind, _ wire.Operation) (wire.Size, error) {
	return wire.Size{Bytes: int64(len(r.content()))}, r.note("Size", at)
}
func (r *recorder) CanBeFolder(_ context.Context, at wire.Location) error {
	return r.note("CanBeFolder", at)
}
func (r *recorder) NewFolder(_ context.Context, at wire.Location) error {
	return r.note("NewFolder", at)
}
func (r *recorder) Conditions(connection, path string) *bool {
	_ = r.note("Conditions", wire.Location{Connection: connection, Path: path})
	return new(true)
}
func (r *recorder) MayWrite(at wire.Location) error { return r.note("MayWrite", at) }
func (r *recorder) KnowsModes(at wire.Location) bool {
	_ = r.note("KnowsModes", at)
	return true
}

func reference(name, connection, path string) wire.Reference {
	return wire.Reference{Connection: connection, Path: path, Name: name}
}

// withLenses adds connections that are built on c_server, on c_shares and on this computer.
func (d *disk) withLenses(t *testing.T) *disk {
	t.Helper()
	for _, c := range []store.Connection{
		{ID: "c_docs", Label: "docs", Type: "alias", BuildsOn: []wire.Reference{reference("", "c_server", "work/docs")}},
		{ID: "c_side", Label: "side", Type: "combine", BuildsOn: []wire.Reference{reference("mine", "c_docs", "2026"), reference("music", "c_share", ""), reference("here", wire.LocalID, inBuiltIn(d.folder))}},
		{ID: "c_union", Label: "union", Type: "union", BuildsOn: []wire.Reference{reference("", "c_server", "a"), reference("", "c_share", "b")}},
		{ID: "c_in", Label: "in the union", Type: "alias", BuildsOn: []wire.Reference{reference("", "c_union", "x")}},
		{ID: "c_vault", Label: "Vault", Type: "crypt", BuildsOn: []wire.Reference{reference("", "c_server", "backup/vault")}},
	} {
		if err := d.connections.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

// every makes each call of the layer for something in a folder of a connection. What it returns is what the user gets to see.
func every(t *testing.T, l *through, connection, folder string) map[string]func() (string, error) {
	ctx := t.Context()
	in := func(path string) wire.Location {
		return wire.Location{Connection: connection, Path: below(folder, path)}
	}
	a, b := in("a"), in("b")
	u := queue.Upload{Item: "i", Source: a, Target: b, Seen: wire.Entry{Name: "a", Kind: wire.File, Size: new(int64(3))}}
	path := func(e wire.Entry, err error) (string, error) {
		if err == nil && (e.Size == nil || *e.Size != 3) {
			t.Errorf("the size of %+v is not that of the file", e)
		}
		return e.Name + " " + e.Path, err
	}
	is := func(_ any, err error) (string, error) { return "", err }
	return map[string]func() (string, error){
		"Stat": func() (string, error) { return path(l.Stat(ctx, a)) },
		"Look": func() (string, error) { return path(l.Look(ctx, a)) },
		"List": func() (string, error) {
			list, err := l.List(ctx, a)
			if err != nil {
				return "", err
			}
			name, _ := path(list.Entries[0], nil)
			return name + " " + list.Warnings[0], nil
		},
		"Detail": func() (string, error) {
			e, err := l.Detail(ctx, a)
			if p, _ := l.Below(ctx, a, wire.File); err == nil && (e.Stamp != "stamp" || (e.Hash == "") != p.IsSealed()) {
				t.Errorf("the stamp of a file is %q, and its hash %q", e.Stamp, e.Hash)
			}
			return path(e, err)
		},
		"Facts": func() (string, error) { return is(l.Facts(ctx, a)) },
		"Disks": func() (said string, err error) {
			disks, err := l.Disks(ctx, a)
			for _, disk := range disks {
				said += disk.Inside + "=" + disk.ID + " "
			}
			return said, err
		},
		"Folder":     func() (string, error) { return l.Folder(ctx, a) },
		"HasFolder":  func() (string, error) { return is(l.HasFolder(ctx, a)) },
		"Has":        func() (string, error) { return is(l.Has(ctx, a)) },
		"MakeFolder": func() (string, error) { return "", l.MakeFolder(ctx, a) },
		"NewFile":    func() (string, error) { return path(l.NewFile(ctx, a, nil)) },
		"SetMode":    func() (string, error) { return is(l.SetMode(ctx, a, changes.Mode{})) },
		"SetsTimes":  func() (string, error) { return "", l.SetsTimes(ctx, a) },
		"SetTime": func() (string, error) {
			_, now, err := l.SetTime(ctx, a, wire.Entry{Size: new(int64(3))}, time.Now())
			return path(now, err)
		},
		"Mark":  func() (string, error) { return "", l.Mark(ctx, queue.Upload{Item: "i", Target: a}) },
		"Names": func() (string, error) { return is(l.Names(ctx, a)) },
		"Upload": func() (string, error) {
			r, err := l.Upload(ctx, u, func(queue.Progress) {})
			if err == nil && (r.Size != 3 || r.Shown == nil || *r.Shown.Size != 3 || string(r.Shown.Path) != b.Path || r.Shown.Stamp != "stamp") {
				t.Errorf("the receipt is %+v with %+v", r, r.Shown)
			}
			return "", err
		},
		"Commit": func() (string, error) { return "", l.Commit(ctx, u, queue.Receipt{}) },
		"Replace": func() (string, error) {
			kept, err := l.Replace(ctx, u, queue.Receipt{}, queue.Old{Place: in(".filebridge-trash/t/b").Path})
			return kept.Old.Path + " " + kept.Warning, err
		},
		"Replace for a rename": func() (string, error) { // see queue.Upload.Renames
			u := u
			u.Renames = true
			kept, err := l.Replace(ctx, u, queue.Receipt{}, queue.Old{Place: in(".filebridge-trash/t/b").Path})
			if err != nil {
				return "", err
			}
			return kept.Old.Path + " " + kept.Warning, err
		},
		"TimeStep": func() (string, error) { return is(l.TimeStep(ctx, queue.Upload{Item: "i", Target: a})) },
		"Discard":  func() (string, error) { return "", l.Discard(ctx, u) },
		"SHA256":   func() (string, error) { return is(l.SHA256(ctx, a, wire.Entry{})) },
		"IsLink":   func() (string, error) { return is(l.IsLink(ctx, a, "child")) },
		"Info": func() (string, error) {
			i, err := l.Info(ctx, a, wire.File)
			if says := i.LeadsTo + i.Type + i.Hashes["MD5"] + i.More["MD5"]; err == nil && i.Encrypted != (says == "") {
				t.Errorf("the details are %+v, and what holds for the encrypted file is not true for this one", i)
			}
			return path(i.Entry, err)
		},
		"Move": func() (string, error) {
			return "", l.Move(ctx, queue.Move{Connection: connection, From: a.Path, To: b.Path})
		},
		"CanMove":     func() (string, error) { return "", l.CanMove(ctx, a, wire.File) },
		"TrashFolder": func() (string, error) { return l.TrashFolder(ctx, a, "t") },
		"Erase": func() (said string, err error) {
			err = l.Erase(ctx, queue.Erase{Folder: in(".filebridge-trash/t"), Operation: "t", Things: []queue.Erased{
				{Name: "a", Kind: wire.Folder, Holds: []string{"x/y/.filebridge-trash/u"}}, {Name: "b", Kind: wire.File, Size: new(int64(3))}}},
				queue.Erasing{Gone: func(int64) {}, Link: func(name, path string) error { said += name + "/" + path; return nil },
					Ended: func(name string, _ bool, err error) { said += " " + name }})
			return said, err
		},
		"Store": func() (string, error) { return is(l.Store(ctx, a)) },
		"Relocate": func() (said string, err error) {
			err = l.Relocate(ctx, queue.Relocation{Connection: connection, From: a.Path, To: b.Path, Kind: wire.File, Size: new(int64(3))},
				queue.Relocating{Warn: func(text string) { said = text }, Counted: func(c queue.Counted) error {
					if c.Bytes != 3 {
						t.Errorf("%d bytes were counted", c.Bytes)
					}
					return nil
				}})
			return said, err
		},
		"Open":  func() (string, error) { _, e, err := l.Open(ctx, a, wire.Entry{}, 0); return path(e, err) },
		"Whole": func() (string, error) { _, e, err := l.Whole(ctx, a, 9); return path(e, err) },
		"Space": func() (string, error) { return is(l.Space(ctx, a)) },
		"Size": func() (string, error) {
			size, err := l.Size(ctx, a, wire.File, wire.OperationMove)
			if err == nil && size.Bytes != 3 {
				t.Errorf("the size is %+v", size)
			}
			return "", err
		},
		"CanBeFolder": func() (string, error) { return "", l.CanBeFolder(ctx, a) },
		"NewFolder":   func() (string, error) { return "", l.NewFolder(ctx, a) },
		"MayWrite":    func() (string, error) { return "", l.MayWrite(a) },
	}
}

// Every call gets to the connection whose server has the place, with every name and size as the server has it, and what comes back says what
// the user knows.
func TestThrough(t *testing.T) {
	d := newDisk(t).withLenses(t)
	for _, c := range []store.Connection{encrypted("c_strong", "first", reference("", "c_docs", "deep")), encrypted("c_double", "second", reference("", "c_strong", "deeper"))} {
		if err := d.connections.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	r := &recorder{t: t}
	d.files.files = r
	l := newThrough(d.files, r, d.runtime)
	l.looks = anyPassword{d.runtime}
	type want struct{ calls, says string }
	// S and R are how the server writes what comes behind them: the whole path, or only these names. B is the folder on which it is built.
	expected := map[string]want{
		"Stat": {"Stat S/a", "a U/a"}, "Look": {"Look S/a", "a U/a"}, "List": {"List S/a", "a U/a/a “U/a/b” is left out"},
		"Detail": {"Detail S/a", "a U/a"}, "Facts": {"Facts S/a", ""}, "Disks": {"Disks S/a", "=one x/y=other "},
		"Folder": {"Folder S/a", "/mnt"}, "HasFolder": {"HasFolder S/a", ""}, "Has": {"Has S/a", ""},
		// Nobody makes the folder anew on which a connection is built.
		"MakeFolder": {"Names S/a|Folder B|MakeFolder S/a", ""},
		"NewFile":    {"NewFile S/a", "a U/a"}, "SetMode": {"SetMode S/a", ""}, "SetsTimes": {"SetsTimes S/a", ""}, "SetTime": {"SetTime S/a", "a U/a"}, "Mark": {"Mark S/a", ""}, "Names": {"Names S/a", ""},
		"Upload": {"Upload S/a S/b", ""}, "Commit": {"Commit S/a S/b", ""}, "Discard": {"Discard S/a S/b", ""},
		"Replace":              {"Replace S/a S/b S/.filebridge-trash/t/b", "U/.filebridge-trash/t/b “U/b” is open"},
		"Replace for a rename": {"Replace S/a S/b S/.filebridge-trash/t/b", "U/.filebridge-trash/t/b “U/b” is open"},
		"TimeStep":             {"TimeStep S/a", ""}, "SHA256": {"SHA256 S/a", ""}, "IsLink": {"IsLink R/child S/a", ""}, "Info": {"Info file S/a", "a U/a"}, "Move": {"Move S/a S/b", ""}, "CanMove": {"CanMove S/a", ""},
		"TrashFolder": {"TrashFolder S/a", "U/a/.filebridge-trash/t"},
		"Erase":       {"erase R/a R/x/y/.filebridge-trash/u|erase R/b |Erase S/.filebridge-trash/t", "a/x/y/.filebridge-trash a b"},
		"Store":       {"Store S/a", ""}, "Relocate": {"Relocate S/a S/b", "“U/a” is still there"},
		"Open": {"Open S/a", "a U/a"}, "Whole": {"Whole S/a", "a U/a"}, "Space": {"Space S/a", ""},
		"Size": {"Size S/a", ""}, "CanBeFolder": {"CanBeFolder S/a", ""}, "NewFolder": {"NewFolder S/a", ""}, "MayWrite": {"MayWrite S/a", ""},
	}
	type place struct{ connection, folder, server, base string } // server is empty where the names are encrypted
	places := []place{
		{"c_docs", "in", "c_server:work/docs/in", "c_server:work/docs"},
		{"c_side", "mine/in", "c_server:work/docs/2026/in", "c_server:work/docs/2026"},
		{"c_side", "music/in", "c_share:in", ""},
		{"c_server", "in", "c_server:in", ""},
		{"c_strong", "in", "", ""},
		{"c_double", "in", "", ""},
	}
	for range 30 { // folders with every kind of name
		at := place{connection: []string{"c_docs", "c_strong", "c_double"}[rand.IntN(3)], folder: randomPath()}
		if at.connection == "c_docs" {
			at.server, at.base = "c_server:work/docs/"+at.folder, "c_server:work/docs"
		}
		places = append(places, at)
	}
	marks := regexp.MustCompile(`\b([SR])/([^ |]+)`)
	for _, place := range places {
		below := func(path string) lens.Place {
			kind := wire.File
			if above, _, _ := strings.Cut(path, "/t"); strings.HasSuffix(path, "/u") || path == ".filebridge-trash/t" && above != "" {
				kind = wire.Folder
			}
			p, err := l.Below(t.Context(), wire.Location{Connection: place.connection, Path: place.folder + "/" + path}, kind)
			if err != nil {
				t.Fatal(err)
			}
			return p
		}
		names := func(path string) string {
			return strings.TrimPrefix(below(path).Path, folderAbove(below("a").Location).Path+"/")
		}
		r.writes, r.stored = nil, nil
		if place.server == "" {
			r.writes, r.stored = names, sealedAt(t, below("a"), "abc")
			place.base = below("a").Connection + ":" + below("a").Base
			if s := folderAbove(below("a").Location); s.Connection != "c_server" || strings.Contains(s.Path, place.folder) {
				t.Errorf("%s:%s is at %+v", place.connection, place.folder, s)
			}
		}
		all := every(t, l, place.connection, place.folder)
		for name, want := range expected {
			r.calls, r.err = nil, nil
			switch {
			case r.stored != nil && name == "SHA256":
				want.calls = "Read S/a" // the server knows nothing of the plain content
			case r.stored != nil && name == "Erase":
				want.calls = "List S/.filebridge-trash/t/a|" + want.calls // whether something of somebody else is in the folder
			}
			calls := marks.ReplaceAllStringFunc(want.calls, func(mark string) string {
				switch {
				case mark[0] == 'R':
					return names(mark[2:])
				case place.server != "":
					return place.server + mark[1:]
				}
				p := below(mark[2:])
				return p.Connection + ":" + p.Path
			})
			if place.base == "" { // it is the root of a connection, which nobody makes anyway
				calls = strings.Replace(calls, "Names "+place.server+"/a|Folder B|", "", 1)
			}
			calls = strings.Replace(calls, " B|", " "+place.base+"|", 1)
			says := strings.ReplaceAll(want.says, "U/", place.folder+"/")
			said, err := all[name]()
			if got := strings.Join(r.calls, "|"); err != nil || got != calls || said != says {
				t.Errorf("%s in %s:%s: %v\ncalls %s\nwant  %s\nsaid  %s\nwant  %s", name, place.connection, place.folder, err, got, calls, said, says)
			}
			if name == "Erase" { // it says so for each thing
				continue
			}

			server := below("a")
			r.err = wire.Errorf(wire.CodeRemoteAuthFailed, "%q: refused", server.Path)
			_, err = all[name]()
			e, ok := errors.AsType[*wire.Error](err)
			if !ok || e.Code != wire.CodeRemoteAuthFailed || !strings.Contains(e.Message, fmt.Sprintf("%q: refused", place.folder+"/a")) {
				t.Errorf("%s in %s:%s: got %v", name, place.connection, place.folder, err)
			} else if server.Connection != place.connection && name != "Upload" && (e.Details == nil || e.Details.Connection != server.Connection) {
				t.Errorf("%s in %s:%s: nobody knows which connection it is about: %+v", name, place.connection, place.folder, e.Details)
			}
		}
	}
	for name := range every(t, l, "", "") {
		if _, ok := expected[name]; !ok {
			t.Errorf("nobody has said what %s does", name)
		}
	}
	// So that a new method does not get past this test.
	others := []string{"IsLocal", "Tidy", "Room", "Conditions", "KnowsModes"}
	for _, of := range []reflect.Type{reflect.TypeFor[servers](), reflect.TypeFor[objects](), reflect.TypeFor[infos]()} {
		for i := range of.NumMethod() {
			if name := of.Method(i).Name; expected[name] == (want{}) && !slices.Contains(others, name) {
				t.Errorf("this test does not call %s", name)
			}
		}
	}
	r.err = nil
	for id, server := range map[string]string{"c_docs": "work/docs/a", "c_strong": ""} {
		at := wire.Location{Connection: id, Path: "a"}
		if server == "" {
			p, err := l.Below(t.Context(), at, wire.File)
			if err != nil {
				t.Fatal(err)
			}
			server = p.Path
			r.stored = sealedAt(t, p, "abc")
			if size, err := l.Size(t.Context(), at, "", wire.OperationDelete); err != nil || size.Bytes != 3 {
				t.Errorf("a file whose kind nobody has said has %+v, %v", size, err)
			}
		}
		r.calls = nil
		l.Tidy(t.Context(), at)
		if !l.IsLocal(at) || !l.KnowsModes(at) || l.Room(at).Connection != "c_server" || !*l.Conditions(at.Connection, at.Path) || len(r.calls) != 5 || slices.ContainsFunc(r.calls, func(call string) bool { return !strings.HasSuffix(call, " c_server:"+server) }) {
			t.Errorf("%s: got %q", id, r.calls)
		}
	}
}

// randomPath returns the path of a folder, with one to three names.
func randomPath() string {
	names := make([]string, 1+rand.IntN(3))
	for i := range names {
		odd := []string{"é", " ", "ş", "日本", ".", "-v2026-01-02-030405-678", "fb-", "x", "Y", "‛", "％", "~", "(1)", "“", "'"}
		for range 1 + rand.IntN(6) {
			names[i] += odd[rand.IntN(len(odd))] + string(rune('a'+rand.IntN(26)))
		}
	}
	return strings.Join(names, "/")
}

// An upload has two connections, and the queue has to hear which of them has refused it.
func TestThroughSaysWhoHasRefused(t *testing.T) {
	d := newDisk(t).withLenses(t)
	r := &recorder{t: t}
	d.files.files = r
	l := newThrough(d.files, r, d.runtime)
	u := queue.Upload{Item: "i", Source: wire.Location{Connection: "c_docs", Path: "a"}, Target: wire.Location{Connection: "c_side", Path: "music/b"}, Seen: wire.Entry{Size: new(int64(3))}}
	for _, id := range []string{"c_server", "c_share"} {
		r.err = &queue.ConnectionError{Connection: id, Err: wire.Errorf(wire.CodeRemoteAuthFailed, "no")}
		_, err := l.Upload(t.Context(), u, func(queue.Progress) {})
		about, ok := errors.AsType[*queue.ConnectionError](err)
		if e, isWire := errors.AsType[*wire.Error](err); !ok || !isWire || about.Connection != id || e.Details == nil || e.Details.Connection != id {
			t.Errorf("%s: got %+v", id, err)
		}
	}
}

// The root of a combine and its parts are there without a question, and stay as they are.
func TestSideBySide(t *testing.T) {
	d := newDisk(t).withLenses(t)
	r := &recorder{t: t}
	d.files.files = r
	l := newThrough(d.files, r, d.runtime)
	ctx := t.Context()
	at := func(path string) wire.Location { return wire.Location{Connection: "c_side", Path: path} }
	list, err := l.List(ctx, at(""))
	if err != nil || len(list.Entries) != 3 || !list.Complete {
		t.Errorf("the list is %+v, %v", list, err)
	}
	if e, err := l.Stat(ctx, at("mine")); err != nil || e.Name != "mine" || e.Path != "mine" || e.Kind != wire.Folder {
		t.Errorf("a part is %+v, %v", e, err)
	}
	_, folder := l.Folder(ctx, at(""))
	isThere, has := l.Has(ctx, at("music"))
	_, names := l.Names(ctx, at(""))
	_, space := l.Space(ctx, at(""))
	if err := errors.Join(folder, has, names, space, l.MakeFolder(ctx, at(""))); err != nil || !isThere {
		t.Errorf("%v, %v", err, isThere)
	}
	u := queue.Upload{Item: "i", Source: wire.Location{Connection: "c_server", Path: "a"}, Target: at("mine")}
	_, upload := l.Upload(ctx, u, nil)
	_, trash := l.TrashFolder(ctx, at(""), "t")
	_, file := l.NewFile(ctx, at("new"), nil)
	for what, err := range map[string]error{
		"a new folder beside them": l.MakeFolder(ctx, at("new")), "a new file beside them": file, "a file in the place of one": upload, "a trash beside them": trash,
		"another name for one": l.Move(ctx, queue.Move{Connection: "c_side", From: "mine", To: "music/x", Kind: wire.Folder}),
		"a move onto one":      l.Move(ctx, queue.Move{Connection: "c_side", From: "mine/x", To: "music", Kind: wire.Folder}),
	} {
		if wire.CodeOf(err) != wire.CodeBadRequest || err == nil {
			t.Errorf("%s: got %v", what, err)
		}
	}
	if len(r.calls) > 0 {
		t.Errorf("a server was asked: %q", r.calls)
	}
	// Each part goes through the gates of its own server, and what is in it goes through the same ones.
	if mine, music := l.Room(at("mine")), l.Room(at("music/a")); mine.Way == music.Way || mine.Way != l.Room(at("mine/a/b")).Way || mine.Way == l.Room(at("")).Way {
		t.Errorf("the rooms of the parts are %+v and %+v", mine, music)
	}
	if err := l.Move(ctx, queue.Move{Connection: "c_side", From: "mine/x", To: "music/x", Kind: wire.File}); !errors.Is(err, queue.ErrCannotMove) {
		t.Errorf("between two servers: %v", err)
	}
	if err := l.CanMove(ctx, at("mine"), wire.Folder); !errors.Is(err, queue.ErrCannotMove) {
		t.Errorf("a part can go to the trash: %v", err)
	}
	if err := l.MayWrite(at("")); err != nil {
		t.Errorf("programs cannot write there: %v", err)
	}
	for path, want := range map[string]wire.Code{"new": wire.CodeCannotWrite, "new/deeper": wire.CodePathNotFound} { // in the first one, only the name is new
		if err := l.MayWrite(at(path)); wire.CodeOf(err) != want || err == nil {
			t.Errorf("programs hear about %q: %v", path, err)
		}
	}
}

// What keeps one file in several places is only a source, also behind another lens, and whoever makes the call.
func TestNothingIsWrittenThroughAUnion(t *testing.T) {
	d := newDisk(t).withLenses(t)
	r := &recorder{t: t}
	d.files.files = r
	l := newThrough(d.files, r, d.runtime)
	changing := []string{"MakeFolder", "NewFile", "SetMode", "SetTime", "Mark", "Upload", "Commit", "Replace", "Replace for a rename", "Move", "TrashFolder", "Erase", "Relocate", "CanBeFolder", "NewFolder"}
	for name, call := range every(t, l, "c_in", "in") {
		r.calls = nil
		if name == "Replace" { // its answer is empty then
			_, err := l.Replace(t.Context(), queue.Upload{Target: wire.Location{Connection: "c_in", Path: "a"}}, queue.Receipt{}, queue.Old{Place: "b"})
			call = func() (string, error) { return "", err }
		}
		_, err := call()
		if isRefused := wire.CodeOf(err) == wire.CodeCannotWrite && errors.As(err, new(*queue.Refused)); isRefused != slices.Contains(changing, name) || isRefused && len(r.calls) > 0 {
			t.Errorf("%s: got %v after %q", name, err, r.calls)
		}
	}
}

// Whoever is built on the home folder does not get to the places of the engine.
func TestOwnFilesThroughLenses(t *testing.T) {
	d := newDisk(t)
	for _, c := range []store.Connection{
		{ID: "c_me", Label: "me", Type: "alias", BuildsOn: []wire.Reference{reference("", wire.LocalID, inBuiltIn(d.home))}},
		{ID: "c_twice", Label: "twice", Type: "combine", BuildsOn: []wire.Reference{reference("me", "c_me", ""), reference("disk", "c_home", "")}},
	} {
		if err := d.connections.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	l, ctx := d.through(), t.Context()
	d.files.files = &recorder{t: t}
	fine := at(filepath.Join(d.folder, "docs", "a.txt"))
	for _, own := range []wire.Location{{Connection: "c_me", Path: ".config/filebridge"}, {Connection: "c_twice", Path: "me/.config/filebridge/connections.sealed"}, {Connection: "c_twice", Path: "disk/.config/filebridge/new"}} {
		_, list := l.List(ctx, own)
		_, from := l.Upload(ctx, queue.Upload{Source: own, Target: fine}, nil)
		_, to := l.Upload(ctx, queue.Upload{Source: fine, Target: own}, nil)
		for what, err := range map[string]error{"List": list, "Upload from": from, "Upload to": to, "MakeFolder": l.MakeFolder(ctx, own), "check": l.check(ctx, own),
			"Move": l.Move(ctx, queue.Move{Connection: own.Connection, From: own.Path, To: own.Path + "x", Kind: wire.File}), "refused": l.refused(ctx, "sources", own.Connection, []string{own.Path}, false)} {
			if wire.CodeOf(err) != wire.CodeBadRequest || err == nil {
				t.Errorf("%s %+v: %v", what, own, err)
			}
		}
	}
	if err := l.Move(ctx, queue.Move{Connection: "c_me", From: "docs/x", To: "docs/y", Kind: wire.File}); err != nil {
		t.Error(err)
	}
	// Whoever forgets the lens hears of it, and gets nothing.
	if err := d.files.check(ctx, wire.Location{Connection: "c_me", Path: ".config/filebridge"}); wire.CodeOf(err) != wire.CodeInternal {
		t.Errorf("got %v", err)
	}
	c, _, _ := d.core()
	_, err := c.Create(ctx, wire.NewConnection{Label: "x", Type: "alias", BuildsOn: []wire.Reference{reference("", "c_me", ".config/filebridge")}})
	wantField(t, "a connection on a place of the engine", err, wire.CodeOptionInvalid, "builds_on", "belongs to the engine")
	_, err = c.Look(ctx, wire.NewLook{Connection: "c_me", Path: ".config/filebridge", Password: "x"})
	wantField(t, "a look at a place of the engine", err, wire.CodeOptionInvalid, "path", "belongs to the engine")
}

// The same for what rclone opens itself, with everything below it. No lens has seen those paths.
func TestOwnFilesThroughAUnion(t *testing.T) {
	d := newDisk(t)
	for _, c := range []store.Connection{
		{ID: "c_me", Label: "me", Type: "alias", BuildsOn: []wire.Reference{reference("", wire.LocalID, inBuiltIn(d.home))}},
		{ID: "c_union", Label: "union", Type: "union", BuildsOn: []wire.Reference{reference("", "c_home", "docs"), reference("", "c_me", "")}},
		{ID: "c_chunks", Label: "chunks", Type: "chunker", BuildsOn: []wire.Reference{reference("", "c_union", "")}},
		{ID: "c_small", Label: "small", Type: "compress", BuildsOn: []wire.Reference{reference("", wire.LocalID, inBuiltIn(d.home))}},
		{ID: "c_behind", Label: "behind", Type: "alias", BuildsOn: []wire.Reference{reference("", "c_small", "")}},
	} {
		if err := d.connections.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	l, ctx := d.through(), t.Context()
	d.files.files = &recorder{t: t}
	fine := at(filepath.Join(d.folder, "docs", "a.txt"))
	for _, id := range []string{"c_union", "c_chunks", "c_small", "c_behind"} {
		for _, path := range []string{".config/filebridge", ".config/filebridge/connections.sealed"} {
			own := wire.Location{Connection: id, Path: path}
			_, list := l.List(ctx, own)
			_, from := l.Upload(ctx, queue.Upload{Source: own, Target: fine}, nil)
			for what, err := range map[string]error{"List": list, "Upload from": from, "check": l.check(ctx, own),
				"refused": l.refused(ctx, "sources", id, []string{path}, false)} {
				if wire.CodeOf(err) != wire.CodeBadRequest || err == nil {
					t.Errorf("%s %+v: %v", what, own, err)
				}
			}
		}
		if _, err := l.List(ctx, wire.Location{Connection: id, Path: "docs"}); err != nil {
			t.Errorf("a list of something else in %s: %v", id, err)
		}
	}
}

// rclone writes names on the disk in another way than the engine. Whatever it finds there is what the engine has looked at.
func TestOwnFilesUnderOtherNames(t *testing.T) {
	d := newDisk(t)
	own := filepath.Join(d.home, ".config", "filebridge")
	song := filepath.Join(d.home, "AC／DC", "song.txt")
	if err := errors.Join(os.Symlink(own, filepath.Join(d.home, "a‛／b")), os.Symlink(own, filepath.Join(d.home, "c／d")), os.Mkdir(filepath.Dir(song), 0o700), os.WriteFile(song, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	for _, encoding := range []string{"", "None", "Raw"} {
		music := "AC‛／DC"
		if names.HasDrives && encoding == "" { // where such a sign stands for a slash, as rclone has it there
			music = "AC／DC"
		}
		on := func(path string) []wire.Reference { return []wire.Reference{reference("", "c_disk"+encoding, path)} }
		for _, c := range []store.Connection{
			{ID: "c_disk" + encoding, Type: "local", Root: d.home, Options: map[string]string{"encoding": encoding}},
			{ID: "c_union" + encoding, Type: "union", BuildsOn: append(on(""), reference("", "c_home", "docs"))},
			{ID: "c_chunks" + encoding, Type: "chunker", BuildsOn: on("")},
			{ID: "c_folder" + encoding, Type: "chunker", BuildsOn: on(".config／filebridge")},
			{ID: "c_link" + encoding, Type: "chunker", BuildsOn: on("a‛‛‛／b")},
			{ID: "c_music" + encoding, Type: "chunker", BuildsOn: on(music)},
			{ID: "c_root" + encoding, Type: "local", Root: filepath.Join(d.home, "c／d"), Options: map[string]string{"encoding": encoding}},
			{ID: "c_onroot" + encoding, Type: "chunker", BuildsOn: []wire.Reference{reference("", "c_root"+encoding, "")}},
		} {
			if err := d.connections.Add(c); err != nil {
				t.Fatal(err)
			}
		}
		for at, want := range map[[2]string]bool{
			{"c_union", ".config／filebridge/connections.sealed"}: false, {"c_chunks", ".config／filebridge/connections.sealed"}: false,
			{"c_union", "a‛／b/connections.sealed"}: false, {"c_chunks", "a‛／b/connections.sealed"}: false,
			{"c_folder", "connections.sealed"}: false, {"c_link", "connections.sealed"}: false, {"c_onroot", "connections.sealed"}: false, {"c_union", "AC／DC/song.txt"}: true, {"c_music", "song.txt"}: true,
		} {
			refused := d.files.refused(t.Context(), "sources", at[0]+encoding, []string{at[1]}, false)
			_, err := d.runtime.Stat(t.Context(), at[0]+encoding, at[1])
			if got := refused == nil && err == nil; got != want {
				t.Errorf("encoding %q, %s: can be used: %v; refused: %v; for rclone: %v", encoding, at, got, refused, err)
			}
		}
	}
}

// A file of a chunker is read from others, and nobody sees in its name which ones these are.
func TestOwnFilesAsParts(t *testing.T) {
	d := newDisk(t)
	folder := t.TempDir()
	for name, content := range map[string]string{"filebridge.key": "key", "notes.key": "fine", "filebridge-2026.key": "key", "notes-2026.key": "fine",
		"x": `{"ver":1,"size":3,"nchunks":1}`, "y": `{"ver":1,"size":4,"nchunks":1}`, "y.rclone_chunk.001": "fine",
		"z.json": `{"Mode":0,"Size":3,"CompressionMetadataGzip":{"Size":3}}`} {
		path := filepath.Join(folder, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if content == "key" {
			d.places = append(d.places, path)
		}
	}
	if err := errors.Join(os.Symlink(d.keyFile, filepath.Join(folder, "x.rclone_chunk.001")), os.Symlink(d.keyFile, filepath.Join(folder, "z.bin"))); err != nil {
		t.Fatal(err)
	}
	on := func(id string) []wire.Reference { return []wire.Reference{reference("", id, "")} }
	for _, c := range []store.Connection{
		{ID: "c_disk", Type: "local", Root: folder, Options: map[string]string{"copy_links": "true"}},
		{ID: "c_names", Type: "crypt", BuildsOn: on("c_disk"), Options: map[string]string{"filename_encryption": "off", "directory_name_encryption": "false",
			"suffix": ".key", "no_data_encryption": "true", "password": testvault.Hidden("one two")}},
		{ID: "c_suffix", Type: "chunker", BuildsOn: on("c_names")},
		{ID: "c_number", Type: "chunker", BuildsOn: on("c_disk"), Options: map[string]string{"name_format": "*-####.key", "start_from": "2026", "meta_format": "none", "hash_type": "none"}},
		{ID: "c_over", Type: "union", BuildsOn: append(on("c_number"), reference("", "c_home", "docs"))},
		{ID: "c_link", Type: "chunker", BuildsOn: on("c_disk")},
		{ID: "c_small", Type: "compress", BuildsOn: on("c_disk")},
	} {
		if err := d.connections.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	for at, isFine := range map[[2]string]bool{{"c_suffix", "filebridge"}: false, {"c_suffix", "notes"}: true, {"c_number", "filebridge"}: false, {"c_number", "notes"}: true,
		{"c_over", "filebridge"}: false, {"c_over", "notes"}: true, {"c_link", "x"}: false, {"c_link", "y"}: true, {"c_small", "z"}: false} {
		err := d.runtime.UseSoon(t.Context(), at[0], func(ctx context.Context, b *rcl.Backend) error {
			_, _, err := b.Find(ctx, at[1])
			return err
		})
		if isFine && err != nil || !isFine && (wire.CodeOf(err) != wire.CodeBadRequest || !strings.Contains(err.Error(), "belongs to the engine")) {
			t.Errorf("%s: got %v", at, err)
		}
	}
}

// An Oracle store gets what is in a file as the key with which it is to encrypt, and the key of our store has the form for that. The file is looked at
// each time that the connection is opened: it can be another one than when somebody has saved the connection.
func TestOwnFilesInOptions(t *testing.T) {
	d := newDisk(t)
	const key, fine = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=", "ZmVkY2JhOTg3NjU0MzIxMGZlZGNiYTk4NzY1NDMyMTA="
	var mu sync.Mutex
	var heard []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		heard = append(heard, r.Header.Get("opc-sse-customer-key"))
		w.Header().Set("Last-Modified", "Mon, 01 Jan 2024 00:00:00 GMT")
	}))
	t.Cleanup(server.Close)
	folder := t.TempDir()
	own, other, link, hard := filepath.Join(folder, "own.key"), filepath.Join(folder, "changes"), filepath.Join(folder, "link"), filepath.Join(folder, "hard")
	if err := errors.Join(os.WriteFile(d.keyFile, []byte(key), 0o600), os.WriteFile(own, []byte(fine), 0o600), os.WriteFile(other, []byte(fine), 0o600),
		os.Symlink(d.keyFile, link), os.Link(d.keyFile, hard)); err != nil {
		t.Fatal(err)
	}
	asks := func(file string) error {
		t.Helper()
		c := store.Connection{ID: "c_oracle", Label: "O", Type: "oracleobjectstorage", Root: "bucket", Options: map[string]string{
			"provider": "no_auth", "namespace": "n", "region": "eu-frankfurt-1", "endpoint": server.URL, "sse_customer_key_file": file}}
		if err := d.connections.Add(c); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = d.connections.Delete(c.ID) }()
		d.runtime.Invalidate(c.ID)
		mu.Lock()
		heard = nil
		mu.Unlock()
		return d.runtime.UseSoon(t.Context(), c.ID, func(ctx context.Context, b *rcl.Backend) error {
			_, err := b.Fs.NewObject(ctx, "a.txt")
			return err
		})
	}
	hears := func(what string) bool {
		mu.Lock()
		defer mu.Unlock()
		return slices.Contains(heard, what)
	}
	isRefused := func(name, file string) {
		t.Helper()
		err := asks(file)
		e, ok := errors.AsType[*wire.Error](err)
		if !ok || e.Code != wire.CodeOptionDenied || e.Details == nil || e.Details.Field != "sse_customer_key_file" || !strings.Contains(e.Message, "belongs to filebridge itself") {
			t.Errorf("%s: %v", name, err)
		}
		if hears(key) {
			t.Errorf("%s: the server has the key of the store", name)
		}
	}
	for name, file := range map[string]string{"the key": d.keyFile, "a link": link, "another name of the same file": hard, "from the home folder": "~/link to other/keys/key",
		"with a detour": strings.Join([]string{filepath.Dir(d.keyFile), "..", "keys", "key"}, string(filepath.Separator)), "the store itself": filepath.Join(d.places[0], "connections.sealed")} {
		isRefused(name, file)
	}
	if err := asks(own); err != nil || !hears(fine) {
		t.Errorf("a key of the user: %v; the server has heard %q", err, heard)
	}
	if err := asks(other); err != nil {
		t.Error(err)
	}
	if err := errors.Join(os.Remove(other), os.Symlink(d.keyFile, other)); err != nil {
		t.Fatal(err)
	}
	isRefused("one that has become a link since", other)
}

// If somebody has moved the folder of a reference, everything in it is missing, and nothing new gets there.
func TestFolderOfAReferenceIsGone(t *testing.T) {
	d := newDisk(t)
	d.files.files = withDrives(transfer.New(d.runtime), d.runtime)
	base := filepath.Join(d.folder, "docs")
	if err := d.connections.Add(store.Connection{ID: "c_docs", Label: "docs", Type: "alias", BuildsOn: []wire.Reference{reference("", wire.LocalID, inBuiltIn(base))}}); err != nil {
		t.Fatal(err)
	}
	c, _, _ := d.core()
	c.queue = d.idleQueue(t)
	in := func(path string) wire.Location { return wire.Location{Connection: "c_docs", Path: path} }
	if e, err := c.NewFolder(t.Context(), "c_docs", wire.NewFolder{Path: "one/two", Parents: true}); err != nil || e.Path != "one/two" {
		t.Errorf("got %+v, %v", e, err)
	}
	if e, err := c.NewFile(t.Context(), "c_docs", wire.NewFile{Path: "one/new.txt"}); err != nil || e.Path != "one/new.txt" {
		t.Errorf("got %+v, %v", e, err)
	}
	if err := c.files.MakeFolder(t.Context(), in("")); err != nil {
		t.Error(err)
	}
	if err := os.Rename(base, base+" moved"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"", "three", "one/two"} {
		if err := c.files.MakeFolder(t.Context(), in(path)); wire.CodeOf(err) != wire.CodePathNotFound {
			t.Errorf("a new folder %q: %v", path, err)
		}
	}
	_, folderErr := c.NewFolder(t.Context(), "c_docs", wire.NewFolder{Path: "four", Parents: true})
	_, fileErr := c.NewFile(t.Context(), "c_docs", wire.NewFile{Path: "five"})
	if _, err := os.Lstat(base); wire.CodeOf(folderErr) != wire.CodePathNotFound || wire.CodeOf(fileErr) != wire.CodePathNotFound || err == nil {
		t.Errorf("got %v and %v; the folder is there again: %v", folderErr, fileErr, err == nil)
	}
}

// What a request can say about lenses without asking a server.
func TestCreateThroughLenses(t *testing.T) {
	d := newDisk(t).withLenses(t)
	c, api, behind := d.core()
	c.queue = d.idleQueue(t)
	at := func(connection, path string) wire.Location { return wire.Location{Connection: connection, Path: path} }
	in := func(n wire.NewTransfer, target wire.Location) wire.NewTransfer { n.Target = &target; return n }
	copied := func(sources ...wire.Location) wire.NewTransfer {
		return wire.NewTransfer{Sources: wire.Sources(sources...)}
	}
	moved := func(sources ...wire.Location) wire.NewTransfer {
		return wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(sources...)}
	}
	unencrypted := in(copied(at("c_server", "a")), at("c_server", "backup/vault"))
	unencrypted.Unencrypted = true
	for name, test := range map[string]struct {
		n     wire.NewTransfer
		field string // empty: it is let through
		text  string
	}{
		"a copy between lenses":             {in(copied(at("c_docs", "a")), at("c_side", "mine/b")), "", ""},
		"beside the parts":                  {in(copied(at("c_docs", "a")), at("c_side", "")), "target", "choose one of them"},
		"into nothing":                      {in(copied(at("c_docs", "a")), at("c_side", "none")), "target", "does not exist"},
		"a part as a source of a copy":      {in(copied(at("c_side", "mine")), at("c_docs", "")), "", ""},
		"a part that is moved":              {in(moved(at("c_side", "mine")), at("c_docs", "")), "sources", "stays as it is"},
		"a part that is deleted":            {wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(at("c_side", "mine"))}, "sources", "stays as it is"},
		"a share behind a part":             {wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(at("c_shares", "music"))}, "sources", "is a share"},
		"past an encrypted folder":          {in(copied(at("c_server", "a")), at("c_server", "backup/vault/x")), "target", "Use “Vault”"},
		"into the place of one":             {in(copied(at("c_docs", "vault")), at("c_server", "backup")), "target", "Use “Vault”"},
		"beside one":                        {in(copied(at("c_docs", "other")), at("c_server", "backup")), "", ""},
		"past it, and somebody has said so": {unencrypted, "", ""},
		"into a union":                      {in(copied(at("c_server", "a")), at("c_in", "")), "target", "does not write through “union”"},
		"out of a union":                    {in(copied(at("c_in", "a")), at("c_server", "")), "", ""},
		"a move out of one":                 {in(moved(at("c_union", "a")), at("c_server", "")), "sources", "does not write through “union”"},
	} {
		_, err := api.Create(t.Context(), test.n)
		if test.field == "" {
			if err != nil || len(behind.created) != 1 {
				t.Errorf("%s: %v, %+v", name, err, behind.created)
			}
			behind.created = nil
			continue
		}
		e, ok := errors.AsType[*wire.Error](err)
		if !ok || e.Details == nil || e.Details.Field != test.field || !strings.Contains(e.Message, test.text) || len(behind.created) > 0 {
			t.Errorf("%s: got %v, want %q about %s", name, err, test.text, test.field)
		}
	}
	_, err := c.NewFolder(t.Context(), "c_server", wire.NewFolder{Path: "backup/vault/new"})
	wantField(t, "a new folder past it", err, wire.CodeBadRequest, "path", "Use “Vault”")
	// Somebody can have set one up in rclone that leaves the files as they are.
	if err := d.connections.Add(encrypted("c_names", "x", reference("", "c_server", "backup/names"), "no_data_encryption", "true")); err != nil {
		t.Fatal(err)
	}
	_, err = c.NewFolder(t.Context(), "c_server", wire.NewFolder{Path: "backup/names/new"})
	wantField(t, "a new folder past one that encrypts only names", err, wire.CodeBadRequest, "path", "This folder belongs to “c_names”, which cannot open what comes there directly. Use “c_names”.")
	d.files.files, c.files.objects = &recorder{t: t}, &recorder{t: t}
	if err := c.files.MayWrite(at("c_server", "backup/vault/x")); wire.CodeOf(err) != wire.CodeCannotWrite || !strings.Contains(err.Error(), "Use “Vault”") {
		t.Errorf("programs may write past it: %v", err)
	}
}

// A warning names what the user knows, also if a folder in the connection is called like the one on which that is built.
func TestWarningsNameTheRightPath(t *testing.T) {
	d := newDisk(t)
	if err := d.connections.Add(store.Connection{ID: "c_work", Label: "work", Type: "alias", BuildsOn: []wire.Reference{reference("", "c_server", "work")}}); err != nil {
		t.Fatal(err)
	}
	r := &recorder{t: t}
	d.files.files = r
	all := every(t, newThrough(d.files, r, d.runtime), "c_work", "work")
	for call, want := range map[string]string{"Replace": "work/.filebridge-trash/t/b “work/b” is open", "Relocate": "“work/a” is still there"} {
		if said, err := all[call](); said != want || err != nil {
			t.Errorf("%s: got %s, %v, want %s", call, said, err, want)
		}
	}
}

// A part of a combine can be another combine. There is something with this name then, and no server that could say so.
func TestNewThingWithTheNameOfAPart(t *testing.T) {
	d := newDisk(t).withLenses(t)
	if err := d.connections.Add(store.Connection{ID: "c_outer", Label: "outer", Type: "combine", BuildsOn: []wire.Reference{reference("sides", "c_side", ""), reference("docs", "c_docs", "")}}); err != nil {
		t.Fatal(err)
	}
	c, _, _ := d.core()
	c.queue = d.idleQueue(t)
	_, folder := c.NewFolder(t.Context(), "c_outer", wire.NewFolder{Path: "sides"})
	_, file := c.NewFile(t.Context(), "c_outer", wire.NewFile{Path: "sides"})
	for what, err := range map[string]error{"a folder": folder, "a file": file} {
		if wire.CodeOf(err) != wire.CodeExists || err == nil {
			t.Errorf("%s: %v", what, err)
		}
	}
}

// Files of this computer can be copied while the store of the connections is locked.
func TestCopyHereWithALockedStore(t *testing.T) {
	d := newDisk(t)
	_, api, behind := d.core()
	d.files.store = &lockedStore{Store: d.connections}
	api.core.files = d.through()
	target := at(filepath.Join(d.folder, "docs"))
	if _, err := api.Create(t.Context(), wire.NewTransfer{Sources: wire.Sources(at(filepath.Join(d.home, "docs"))), Target: &target}); err != nil || len(behind.created) != 1 {
		t.Errorf("%v, %+v", err, behind.created)
	}
	if held, err := api.core.files.Holds(target, time.Time{}); len(held) != 0 || err != nil { // what comes back from the trash does not wait either
		t.Errorf("the folder holds %q, %v", held, err)
	}
}

// What comes after the last byte of a copy works at the target, also if nobody can say where the source is: its connection is gone, or the store
// is locked, for which a copy to this computer does not wait.
func TestEndOfACopyNeedsNoSource(t *testing.T) {
	d := newDisk(t).withLenses(t)
	r := &recorder{t: t}
	d.files.files = r
	l := newThrough(d.files, r, d.runtime)
	in := func(connection, path string) wire.Location { return wire.Location{Connection: connection, Path: path} }
	for name, call := range map[string]func(u queue.Upload) error{
		"Discard": func(u queue.Upload) error { return l.Discard(t.Context(), u) },
		"Commit":  func(u queue.Upload) error { return l.Commit(t.Context(), u, queue.Receipt{Size: 3}) },
		"Replace": func(u queue.Upload) error {
			_, err := l.Replace(t.Context(), u, queue.Receipt{Size: 3}, queue.Old{Place: ".filebridge-trash/t/a"})
			return err
		},
	} {
		for target, below := range map[wire.Location]string{in(wire.LocalID, "a"): "local:a", in("c_docs", "a"): "c_server:work/docs/a"} {
			r.calls = nil
			if err := call(queue.Upload{Item: "i", Source: in("c_gone", "x/a"), Target: target}); err != nil || len(r.calls) != 1 || !strings.HasPrefix(r.calls[0], name+" c_gone:x/a "+below) {
				t.Errorf("%s: %v, %q", name, err, r.calls)
			}
		}
		if err := call(queue.Upload{Item: "i", Source: in("c_gone", "x/a"), Target: in("c_gone", "a")}); wire.CodeOf(err) != wire.CodeNotFound {
			t.Errorf("%s without a target: %v", name, err)
		}
	}
}

// wrongPassword is what rcl says as long as the password of an encrypted folder is wrong.
type wrongPassword struct {
	looks
	err *wire.Error
}

func (w wrongPassword) MayChange(context.Context, wire.Location, bool) error { return w.err }

// The queue waits for another password as it does for a new sign-in, and has to hear which connection needs it.
func TestWrongPasswordNamesItsConnection(t *testing.T) {
	d := newDisk(t).withLenses(t)
	r := &recorder{t: t}
	d.files.files = r
	behind := wire.Errorf(wire.CodeWrongPassword, "wrong")
	behind.Details = &wire.Details{Connection: "c_vault"}
	for want, err := range map[string]*wire.Error{"c_docs": wire.Errorf(wire.CodeWrongPassword, "wrong"), "c_vault": behind} {
		l := newThrough(d.files, r, d.runtime)
		l.looks = wrongPassword{d.runtime, err}
		got := l.MakeFolder(t.Context(), wire.Location{Connection: "c_docs", Path: "a"})
		if about, ok := errors.AsType[*queue.ConnectionError](got); !ok || about.Connection != want || wire.CodeOf(got) != wire.CodeWrongPassword || len(r.calls) > 0 {
			t.Errorf("got %+v after %q, want one about %s", got, r.calls, want)
		}
	}
	// rclone opens a union with all that is below it, and what goes through the union waits for nothing else. The root of a combine needs
	// nothing itself, so there it is the folder.
	for at, want := range map[wire.Location]string{
		{Connection: "c_union", Path: "a"}: "c_union", {Connection: "c_in", Path: "a"}: "c_union", {Connection: "c_vault", Path: "a"}: "c_vault", {Connection: "c_side"}: "c_vault",
	} {
		got := newThrough(d.files, r, d.runtime).blame(at, behind)
		if about, ok := errors.AsType[*queue.ConnectionError](got); !ok || about.Connection != want {
			t.Errorf("%+v: got %+v, want one about %s", at, got, want)
		}
	}
}
