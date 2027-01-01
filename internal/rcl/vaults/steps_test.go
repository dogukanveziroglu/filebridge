package vaults

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"
	"github.com/dogukanveziroglu/filebridge/internal/cryptomator/testvault"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/config/obscure"
)

// writer is the server of the other tests for somebody who changes something there. It does what the connection below promises in queue.Files, each
// time with one request or a few, and a test can have the engine end right before or right after every one of them.
type writer struct {
	*server
	source string // what every upload brings
	// stop ends the engine at a request that changes something: an even number is the time before it, and an odd one that after it.
	stop, changes int
	hasEnded      bool
	renames       bool // whether the server says no to a rename
	noGuard       bool // whether it would write over a name that is taken, as FTP does: then no file gets the same temporary name twice
	log           []string
	clock         time.Time
	times         map[string]time.Time
	meddles       func() // what another program does right before the next question or request
	yields        func() // gives another engine its turn in the middle of a call
	renamed       func(path string)
	noTimes       bool
	loses         func() (isLost, isSent bool) // whether the next request gets no answer, and whether the server does it all the same
	ahead         time.Duration                // how far the clock of this computer is ahead of the one of the server
}

var aLongName = strings.Repeat("a long name ", 15)

var (
	errEnded = errors.New("the engine has ended")
	errLine  = wire.Errorf(wire.CodeRemoteUnreachable, "the connection was lost")
)

// request is one that changes something.
func (w *writer) request(what string, do func()) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.hasEnded || w.stop == 2*w.changes {
		w.hasEnded = true
		return errEnded
	}
	if w.loses != nil {
		if isLost, isSent := w.loses(); isLost {
			if isSent {
				w.log = append(w.log, what+", and the answer is lost")
				do()
			}
			return errLine
		}
	}
	w.log = append(w.log, what)
	w.clock = w.clock.Add(time.Minute)
	do()
	w.changes++
	if w.stop == 2*w.changes-1 {
		w.hasEnded = true
		return errEnded
	}
	return nil
}

// turn is the moment before the server looks at what is there for a request. Between that look and what it does then, nobody else has a turn.
func (w *writer) turn() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.meddles != nil {
		w.meddles()
	}
}

func (w *writer) path(at wire.Location) string {
	path, isIn := strings.CutPrefix(at.Path+"/", base+"/")
	if at.Connection != "c_nas" || !isIn {
		panic(fmt.Sprintf("%+v is not in the vault", at))
	}
	return strings.TrimSuffix(path, "/")
}

func (w *writer) is(path string) (kind wire.EntryKind) {
	w.mu.Lock()
	defer w.mu.Unlock()
	e, isThere := w.entry(path)
	if !isThere {
		return ""
	}
	return e.Kind
}

func (w *writer) put(path string, content []byte) {
	w.tree[path] = content
	w.times[path] = w.clock
	folder, _ := split(path)
	w.times[folder] = w.clock
}

// moves needs the lock.
func (w *writer) moves(from, to string) {
	for path, content := range maps.Clone(w.tree) {
		if rest, isIn := strings.CutPrefix(path, from); isIn && (rest == "" || rest[0] == '/') {
			delete(w.tree, path)
			w.tree[to+rest] = content
			if delete(w.times, to+rest); !w.times[path].IsZero() {
				w.times[to+rest] = w.times[path]
			}
			delete(w.times, path)
		}
	}
	for _, path := range []string{from, to} {
		folder, _ := split(path)
		w.times[folder] = w.clock
	}
	if w.renamed != nil {
		w.renamed(to)
	}
}

// Entries have a time here, so that whoever deletes something for good can see what is newer.
func (w *writer) timed(e wire.Entry) wire.Entry {
	if at, is := w.times[w.path(wire.Location{Connection: "c_nas", Path: e.Path})]; is {
		e.MTime = &at
	}
	if w.noTimes {
		e.MTime = nil
	}
	return e
}

func (w *writer) List(ctx context.Context, at wire.Location) (wire.Listing, error) {
	l, err := w.server.List(ctx, at)
	if w.ended() {
		return wire.Listing{}, errEnded
	}
	for i, e := range l.Entries {
		l.Entries[i] = w.timed(e)
	}
	return l, err
}

func (w *writer) Look(ctx context.Context, at wire.Location) (wire.Entry, error) {
	e, err := w.server.Look(ctx, at)
	if w.ended() {
		return wire.Entry{}, errEnded
	}
	if err == nil {
		e = w.timed(e)
	}
	return e, err
}

func (w *writer) Whole(ctx context.Context, at wire.Location, most int64) ([]byte, wire.Entry, error) {
	if w.ended() {
		return nil, wire.Entry{}, errEnded
	}
	return w.server.Whole(ctx, at, most)
}

func (w *writer) ended() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.hasEnded
}

func (w *writer) MakeFolder(_ context.Context, at wire.Location) error {
	w.turn()
	path := w.path(at)
	for i, c := range path + "/" {
		if c != '/' {
			continue
		}
		switch part := path[:i]; w.is(part) {
		case wire.File:
			return wire.Errorf(wire.CodeNotAFolder, "%q is a file", part)
		case "":
			if err := w.request("mkdir "+part, func() { w.put(part, nil) }); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *writer) hasFolder(path string) error {
	if folder, _ := split(path); w.is(folder) != wire.Folder {
		return notThere(folder)
	}
	return nil
}

func (w *writer) NewFile(ctx context.Context, at wire.Location, content []byte) (wire.Entry, error) {
	w.turn()
	path := w.path(at)
	if err := w.hasFolder(path); err != nil {
		return wire.Entry{}, err
	}
	if w.is(path) != "" {
		return wire.Entry{}, queue.ErrExists
	}
	folder, _ := split(path)
	item := queue.NewFileItem(ctx)
	if item == "" || w.noGuard {
		item = letters(path, fmt.Sprint(w.changes)) // a fresh temporary name, as in transfer.NewFile
	}
	temp := join(folder, names.Temporary(item, ""))
	if w.is(temp) != "" && !bytes.Equal(w.tree[temp], content) {
		ctx, temp = queue.WithNewFileItem(ctx, ""), join(folder, names.Temporary(letters(path, fmt.Sprint(w.changes)), ""))
	}
	if w.is(temp) == "" {
		if err := w.request("write half of "+temp, func() { w.put(temp, bytes.Clone(content[:len(content)/2])) }); err != nil {
			return wire.Entry{}, err
		}
		if w.yields != nil {
			w.yields()
		}
		if err := w.request("write "+temp, func() { w.put(temp, bytes.Clone(content)) }); err != nil {
			return wire.Entry{}, err
		}
	}
	if w.yields != nil {
		w.yields()
	}
	if w.turn(); w.is(path) != "" {
		if queue.NewFileItem(ctx) == "" {
			_ = w.request("delete "+temp, func() { delete(w.tree, temp) })
		}
		return wire.Entry{}, queue.ErrExists
	} else if w.is(temp) == "" || !bytes.Equal(w.tree[temp], content) { // the connection below compares it right before the rename
		return wire.Entry{}, queue.ErrDamaged
	} else if err := w.hasFolder(path); err != nil {
		return wire.Entry{}, err
	}
	err := w.request("name "+path, func() { w.moves(temp, path) })
	return wire.Entry{Name: lastOf(path), Path: at.Path, Kind: wire.File, Size: new(int64(len(content)))}, err
}

func (w *writer) Move(_ context.Context, m queue.Move) error {
	w.turn()
	from, to := w.path(wire.Location{Connection: m.Connection, Path: m.From}), w.path(wire.Location{Connection: m.Connection, Path: m.To})
	isOld, isNew := w.is(from), w.is(to)
	if m.Again || m.Ask {
		switch {
		case isOld == "" && isNew != "":
			return nil
		case isOld != "" && isNew != "":
			return queue.ErrPartly
		case isOld == "":
			return queue.ErrNotShown
		case m.Ask:
			return queue.ErrNotMoved
		}
	}
	if isOld == "" {
		return notThere(from)
	}
	if (isOld == wire.Folder) != (m.Kind != wire.File) {
		panic(fmt.Sprintf("%s is a %s, and somebody moves a %s", from, isOld, m.Kind))
	}
	if err := w.hasFolder(to); err != nil {
		return err
	}
	if isNew != "" {
		return queue.ErrExists
	}
	if w.renames {
		return &queue.Refused{Err: wire.Errorf(wire.CodeRemoteDenied, "no")}
	}
	return w.request("rename "+from+" to "+to, func() { w.moves(from, to) })
}

func (w *writer) CanMove(context.Context, wire.Location, wire.EntryKind) error { return nil }

func (w *writer) TrashFolder(ctx context.Context, folder wire.Location, operation string) (string, error) {
	at := wire.Location{Connection: folder.Connection, Path: folder.Path + "/" + names.Trash + "/" + operation}
	return at.Path, w.MakeFolder(ctx, at)
}

func (w *writer) Tidy(_ context.Context, at wire.Location) {
	for path := w.path(at); strings.Contains(path, "trash"); path, _ = split(path) {
		w.mu.Lock()
		isEmpty := len(w.tree.Names(path)) == 0
		w.mu.Unlock()
		if w.is(path) == "" || !isEmpty || w.request("rmdir "+path, func() { delete(w.tree, path) }) != nil {
			return
		}
	}
}

func (w *writer) Erase(_ context.Context, e queue.Erase, on queue.Erasing) error {
	folder := w.path(e.Folder)
	if _, name := split(folder); name != e.Operation {
		panic(fmt.Sprintf("%q is not the folder of %q", folder, e.Operation))
	}
	if w.is(folder) == "" {
		return notThere(folder)
	}
	for _, thing := range e.Things {
		w.turn()
		path := folder + "/" + thing.Name
		switch is := w.is(path); {
		case is == "":
			on.Ended(thing.Name, false, nil)
			continue
		case e.Ask:
			continue
		case is != thing.Kind, is == wire.File && thing.Size != nil && *thing.Size != int64(len(w.tree[path])):
			on.Ended(thing.Name, false, wire.Errorf(wire.CodeChanged, "something else is there"))
			continue
		}
		w.mu.Lock()
		all := slices.Sorted(maps.Keys(w.tree))
		w.mu.Unlock()
		for _, one := range slices.Backward(all) {
			if one == path || strings.HasPrefix(one, path+"/") {
				if err := w.request("delete "+one, func() { delete(w.tree, one) }); err != nil {
					return err
				}
			}
		}
		on.Gone(1)
		on.Ended(thing.Name, false, nil)
	}
	return nil
}

func (w *writer) temp(u queue.Upload) string {
	folder, name := split(w.path(u.Target))
	return folder + "/" + names.Temporary(u.Item, name)
}

func (w *writer) Mark(_ context.Context, u queue.Upload) error {
	return w.request("mark "+w.temp(u), func() { w.put(w.temp(u), []byte("mark")) })
}

func (w *writer) TimeStep(context.Context, queue.Upload) (time.Duration, error) {
	return time.Second, nil
}

func (w *writer) Upload(_ context.Context, u queue.Upload, _ func(queue.Progress)) (r queue.Receipt, err error) {
	path := w.path(u.Target)
	if err := w.hasFolder(path); err != nil {
		return r, err
	}
	if is := w.is(path); is == wire.Folder || is != "" && !u.Replaces {
		return r, queue.ErrExists
	}
	seal, err := u.Turn.NewSeal(nil)
	if err != nil {
		return r, err
	}
	stored, err := io.ReadAll(seal(strings.NewReader(w.source)))
	if size, sizeErr := u.Turn.Size(int64(len(w.source))); err != nil || sizeErr != nil || size != int64(len(stored)) {
		return r, fmt.Errorf("%d bytes instead of %d, %v, %v", len(stored), size, err, sizeErr)
	}
	if err := w.request("write half of "+w.temp(u), func() { w.put(w.temp(u), stored[:len(stored)/2]) }); err != nil {
		return r, err
	}
	err = w.request("write "+w.temp(u), func() { w.put(w.temp(u), stored) })
	return queue.Receipt{Size: int64(len(stored)), SHA256: fmt.Sprintf("%x", sha256.Sum256(stored))}, err
}

func (w *writer) fits(path string, r queue.Receipt) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	content := w.tree[path]
	return content != nil && fmt.Sprintf("%x", sha256.Sum256(content)) == r.SHA256 && int64(len(content)) == r.Size
}

func (w *writer) Commit(_ context.Context, u queue.Upload, r queue.Receipt) error {
	w.turn()
	temp, path := w.temp(u), w.path(u.Target)
	switch {
	case w.is(temp) == "" && w.fits(path, r):
		return nil
	case w.is(temp) == "" || !w.fits(temp, r):
		return wire.Errorf(wire.CodeRemoteError, "%w", queue.ErrDamaged)
	case w.is(path) != "":
		return queue.ErrExists
	}
	return w.request("rename "+temp+" to "+path, func() { w.moves(temp, path) })
}

func (w *writer) Replace(_ context.Context, u queue.Upload, r queue.Receipt, old queue.Old) (kept queue.Kept, err error) {
	temp, path, place := w.temp(u), w.path(u.Target), w.path(wire.Location{Connection: u.Target.Connection, Path: old.Place})
	isGood := func(path string) bool { return w.fits(path, r) }
	if u.Renames {
		temp = w.path(u.Source)
		isGood = func(string) bool { return true }
	}
	shows := func() *wire.Entry {
		if w.is(place) == "" {
			return nil
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		e, _ := w.entry(place)
		return new(w.timed(e))
	}
	if w.turn(); w.is(place) == "" && w.is(temp) != "" && !old.Ask {
		if err := w.hasFolder(place); err != nil {
			return kept, err
		}
		if e, _ := w.entry(path); old.Seen != nil && (e.Size == nil || *e.Size != *old.Seen.Size) {
			return kept, wire.Errorf(wire.CodeChanged, "another file has the name")
		}
		if err := w.request("rename "+path+" to "+place, func() { w.moves(path, place) }); err != nil {
			return kept, err
		}
	}
	w.turn()
	switch kept.Old = shows(); {
	case kept.Old == nil:
		return kept, queue.ErrNotMoved
	case w.is(temp) == "" && w.is(path) != "":
		return kept, nil
	case w.is(temp) == "" || !isGood(temp):
		return kept, wire.Errorf(wire.CodeRemoteError, "%w", queue.ErrDamaged)
	case w.is(path) != "":
		return kept, queue.ErrExists
	}
	return kept, w.request("rename "+temp+" to "+path, func() { w.moves(temp, path) })
}

func (w *writer) Discard(_ context.Context, u queue.Upload) error {
	if temp := w.temp(u); w.is(temp) == wire.File {
		return w.request("delete "+temp, func() { delete(w.tree, temp) })
	}
	return nil
}

func (w *writer) SetTime(context.Context, wire.Location, wire.Entry, time.Time) (before, now wire.Entry, err error) {
	return before, now, errors.ErrUnsupported
}

// newWriter is a server with a vault, for an engine that ends at a request. 0 is the time before the first one, and -1 never.
func newWriter(tr testvault.Tree, stop int) *writer {
	return &writer{server: &server{tree: tr, atOnce: 1}, stop: stop, clock: written, times: map[string]time.Time{}}
}

// engine returns a new one, which knows nothing of the one before it. It has the keys already: to make them out of a passphrase takes long on purpose.
func (w *writer) engine(t *testing.T, keys *cryptomator.Vault) *Table {
	t.Helper()
	all := store.NewMemory()
	if err := all.Add(store.Connection{ID: "c_vault", Label: "Photos", Type: Type, BuildsOn: []wire.Reference{{Connection: "c_nas", Path: base}},
		Options: map[string]string{Passphrase: obscure.MustObscure("open sesame")}}); err != nil {
		t.Fatal(err)
	}
	table := New(all, w)
	table.now = func() time.Time {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.clock.Add(w.ahead)
	}
	table.To = func(string) Writes { return w }
	c, err := all.Connection("c_vault")
	must(t, err)
	table.vaultOf(c.ID).set(&opened{t: table, c: c, base: wire.Location{Connection: "c_nas", Path: base}, keys: keys,
		known: map[string]*child{}, homes: map[string]string{}, asks: map[string]*asking{}, trashes: map[string]string{}})
	return table
}

// seen is what an app shows of a vault in the middle of a step. An entry with only a long name is there for one request, and is "nothing". Whatever
// else is wrong fails.
func seen(t *testing.T, tr testvault.Tree, v *testvault.Vault) map[string]string {
	t.Helper()
	clean := testvault.Tree{}
	empty := map[string]bool{}
	for path, content := range tr {
		if _, name := split(path); names.IsTemporary(name) {
			continue
		}
		clean[path] = content
		if all := tr.Names(path); content == nil && cryptomator.IsShort(path) && slices.Equal(slices.DeleteFunc(all, names.IsTemporary), []string{cryptomator.NameFile}) {
			empty[path] = true
		}
	}
	for path := range empty {
		delete(clean, path)
		delete(clean, path+"/"+cryptomator.NameFile)
	}
	plain, err := clean.PlainWith(v.Vault)
	if err != nil {
		t.Errorf("no app would open this: %v", err)
	}
	return plain
}

// ids fails if two entries lead to one folder, in the vault or in its trash.
func ids(t *testing.T, tr testvault.Tree) {
	t.Helper()
	has := map[string]string{}
	for path, content := range tr {
		if folder, name := split(path); name == cryptomator.DirFile {
			if other := has[string(content)]; other != "" {
				t.Errorf("%s and %s are one folder", folder, other)
			}
			has[string(content)] = folder
		}
	}
}

// placesIn counts those in DataFolder.
func placesIn(tr testvault.Tree) (n int) {
	for path, content := range tr {
		if content == nil && strings.HasPrefix(path, "d/") && strings.Count(path, "/") == 2 {
			n++
		}
	}
	return n
}

const (
	anItem    = "abcdefghijklmnopqrstuvwxyz"
	operation = "2027-01-02_030405_abcdefghijkl"
)

// job is something that the queue asks for. again is how it asks after the engine has ended, until there is no error: it is what the queue does then.
type job struct {
	what   string
	before map[string]string // in the words of testvault.Tree.Plain
	after  map[string]string
	// gone says that a file can have no name for a moment, as on every server where it is replaced with two renames.
	gone  bool
	do    func(t *Table, isAgain bool) error
	trash int // how many things are in the trash in the end
}

// theJobs are all of them, each with short and with long names.
func theJobs() (all []job) {
	ctx := context.Background()
	one, other := strings.Repeat("a long name ", 15), strings.Repeat("another name ", 15)
	content := func(name string, kind wire.EntryKind) map[string]string {
		switch kind {
		case wire.Folder:
			return map[string]string{name: "folder", name + "/inside": "file x", name + "/" + one: "folder", name + "/" + one + "/" + other: "file y"}
		case wire.Link:
			return map[string]string{name: "link to somewhere"}
		}
		return map[string]string{name: "file old"}
	}
	both := func(maps ...map[string]string) map[string]string {
		all := map[string]string{"in": "folder", "to": "folder", "to/beside": "file z"}
		for _, m := range maps {
			for path, is := range m {
				all[path] = is
			}
		}
		return all
	}
	trashed := func(t *Table, name string) (string, error) {
		folder, err := t.TrashFolder(ctx, in("in"), operation)
		return folder + "/" + name, err
	}
	for i, name := range []string{"in/name", "in/" + one} {
		size := []string{"short", "long"}[i]
		upload := queue.Upload{Item: anItem, Target: in(name), Seen: wire.Entry{Kind: wire.File, Size: new(int64(3))}}
		all = append(all,
			job{"a new folder, " + size, both(), both(map[string]string{name: "folder", name + "/deep": "folder"}), false, func(t *Table, _ bool) error {
				return t.MakeFolder(ctx, in(name+"/deep"))
			}, 0},
			job{"a new file, " + size, both(), both(map[string]string{name: "file "}), false, func(t *Table, isAgain bool) error {
				_, err := t.NewFile(ctx, in(name), nil)
				if isAgain && errors.Is(err, queue.ErrExists) {
					return nil
				}
				return err
			}, 0},
			job{"a copy, " + size, both(), both(map[string]string{name: "file new"}), false, func(t *Table, isAgain bool) error {
				// Each step has a row: an engine that finds no receipt discards and begins again, and with one it only gives the name.
				return t.copies(ctx, upload, isAgain, func(r queue.Receipt) error { return t.Commit(ctx, upload, r) })
			}, 0},
			job{"a copy that is given up, " + size, both(), both(), false, func(t *Table, _ bool) error {
				_, err := t.Upload(ctx, upload, func(queue.Progress) {})
				if err != nil {
					return errors.Join(err, t.Discard(ctx, upload))
				}
				return t.Discard(ctx, upload)
			}, 0},
			job{"a replacement, " + size, both(content(name, wire.File)), both(map[string]string{name: "file new"}), true, func(t *Table, isAgain bool) error {
				u := upload
				u.Replaces = true
				place, err := trashed(t, lastOf(name))
				if err != nil {
					return err
				}
				return t.copies(ctx, u, isAgain, func(r queue.Receipt) error {
					kept, err := t.Replace(ctx, u, r, queue.Old{Place: place, Seen: &wire.Entry{Kind: wire.File, Size: new(int64(3))}})
					if err == nil && (kept.Old == nil || *kept.Old.Size != 3) {
						return fmt.Errorf("the old file is %+v", kept.Old)
					}
					return err
				})
			}, 1},
			job{"a file over another one, " + size, both(content(name, wire.File), map[string]string{"to/new": "file new"}), both(map[string]string{name: "file new"}), true, func(t *Table, isAgain bool) error {
				return t.over(ctx, trashed, "to/new", name, isAgain)
			}, 1},
			job{"a file with a long name over another one, " + size, both(content(name, wire.File), map[string]string{"to/" + other: "file new"}), both(map[string]string{name: "file new"}), true, func(t *Table, isAgain bool) error {
				return t.over(ctx, trashed, "to/"+other, name, isAgain)
			}, 1},
		)
		for _, kind := range []wire.EntryKind{wire.File, wire.Folder, wire.Link} {
			moves := func(from func(*Table) (string, error), to func(*Table) (string, error)) func(*Table, bool) error {
				return func(t *Table, isAgain bool) error {
					a, err := from(t)
					if err != nil {
						return err
					}
					b, err := to(t)
					if err != nil {
						return err
					}
					err = t.Move(ctx, queue.Move{Item: anItem, Connection: "c_vault", From: a, To: b, Kind: kind, Again: isAgain})
					return err
				}
			}
			is := func(path string) func(*Table) (string, error) {
				return func(*Table) (string, error) { return path, nil }
			}
			inTrash := func(t *Table) (string, error) { return trashed(t, lastOf(name)) }
			for j, goal := range []string{"to/new name", "to/" + other, "in/new name", "in/" + other} {
				all = append(all, job{fmt.Sprintf("a move of a %s, %s to %d", kind, size, j), both(content(name, kind)), both(content(goal, kind)), false, moves(is(name), is(goal)), 0})
			}
			all = append(all, job{fmt.Sprintf("a deletion of a %s, %s", kind, size), both(content(name, kind)), both(), false, moves(is(name), inTrash), 1})
		}
	}
	return all
}

// copies does what the queue does with a copy and its rows.
func (t *Table) copies(ctx context.Context, u queue.Upload, isAgain bool, ends func(queue.Receipt) error) error {
	r, known := receipts[t.store]
	if isAgain && !known {
		if err := t.Discard(ctx, u); err != nil {
			return err
		}
	}
	if !known {
		var err error
		if r, err = t.Upload(ctx, u, func(queue.Progress) {}); err != nil {
			return err
		}
		receipts[t.store] = r
	}
	return ends(r)
}

// receipts is the database of the queue.
var receipts = map[store.Store]queue.Receipt{}

func (t *Table) over(ctx context.Context, trashed func(*Table, string) (string, error), from, to string, isAgain bool) error {
	place, err := trashed(t, "old "+lastOf(to))
	if err != nil {
		return err
	}
	u := queue.Upload{Item: anItem, Source: in(from), Target: in(to), Renames: true, Again: isAgain, Seen: wire.Entry{Kind: wire.File, Size: new(int64(3))}}
	kept, err := t.Replace(ctx, u, queue.Receipt{}, queue.Old{Place: place, Seen: &wire.Entry{Kind: wire.File, Size: new(int64(3))}})
	if err == nil && kept.Old == nil {
		return errors.New("nobody says where the old file is")
	}
	return err
}

func (j job) vault(t *testing.T, empty *testvault.Vault) *testvault.Vault {
	t.Helper()
	v := &testvault.Vault{Tree: maps.Clone(empty.Tree), Vault: empty.Vault}
	for _, path := range slices.Sorted(maps.Keys(j.before)) {
		var err error
		switch what, content, _ := strings.Cut(j.before[path], " "); what {
		case "folder":
			_, err = v.Folder(path)
		case "link":
			err = v.Link(path, strings.TrimPrefix(content, "to "))
		default:
			err = v.Put(path, content)
		}
		must(t, err)
	}
	return v
}

// TestStepsEndAnywhere ends the engine before and after each request of each step. At that moment, an app sees the state before the step or the one
// after it, nothing twice, and no folder under two names. The next engine does what its database says, and then the step is done, with nothing left.
func TestStepsEndAnywhere(t *testing.T) {
	t.Run("a server that refuses a name", func(t *testing.T) { stepsEndAnywhere(t, false) })
	t.Run("a server that writes over it", func(t *testing.T) { stepsEndAnywhere(t, true) })
}

func stepsEndAnywhere(t *testing.T, noGuard bool) {
	stops, empty := 0, made(t)
	for _, j := range theJobs() {
		for stop := -1; ; stop++ {
			v := j.vault(t, empty)
			w := newWriter(v.Tree, stop)
			w.source, w.noGuard = "new", noGuard
			first := w.engine(t, v.Vault)
			err := j.do(first, false)
			if stop < 0 {
				must(t, err)
				if left := seen(t, w.tree, v); !maps.Equal(left, j.after) {
					t.Fatalf("%s: %v", j.what, left)
				}
			} else if !w.hasEnded {
				break // all of its requests were tried
			}
			stops++
			ended := strings.Join(w.log[max(len(w.log)-1, 0):], "")
			at := fmt.Sprintf("%s, ended at %d after %q", j.what, stop, ended)
			now := seen(t, w.tree, v)
			ids(t, w.tree)
			isBetween := maps.Equal(now, j.before) || maps.Equal(now, j.after)
			if j.gone && !isBetween {
				rest := maps.Clone(j.before)
				maps.DeleteFunc(rest, func(path, is string) bool { return is == "file old" })
				isBetween = maps.Equal(now, rest)
			}
			if strings.HasPrefix(j.what, "a new folder") {
				isBetween = isBetween || len(now) == len(j.before)+1 // the outer one comes first
			}
			if !isBetween {
				t.Errorf("%s: an app sees %v", at, now)
			}
			if stop >= 0 {
				w.stop, w.hasEnded = -1, false
				next := w.engine(t, v.Vault)
				if r, known := receipts[first.store]; known {
					receipts[next.store] = r
				}
				if err := j.do(next, true); err != nil {
					t.Errorf("%s: the next engine has %v", at, err)
					continue
				}
			}
			w.halfGoes(ended)
			if now := seen(t, w.tree, v); !maps.Equal(now, j.after) {
				t.Errorf("%s: in the end an app sees %v\nlog %s", at, now, strings.Join(w.log, "\n"))
			}
			ids(t, w.tree)
			if plain, err := w.tree.PlainWith(v.Vault); err != nil || !maps.Equal(plain, j.after) {
				t.Errorf("%s: something is left: %v", at, err)
			}
			// What is in the trash opens with nothing but the vault, and nothing of ours is beside it.
			var left []string
			things := 0
			for path := range w.tree {
				if rest, isIn := strings.CutPrefix(path, names.Trash+"/"); isIn && !strings.HasPrefix(rest, operation) && rest != steps {
					left = append(left, path)
				} else if isIn && strings.Count(rest, "/") == 1 && lastOf(rest) != cryptomator.BackupFile {
					things++
				}
			}
			if len(left) > 0 || things != j.trash {
				t.Errorf("%s: in the trash are %d things, and %q is left\nlog %s", at, things, left, strings.Join(w.log, "\n"))
			}
			// What a step has left in an entry must not be in the way of the next one.
			if stop >= 0 {
				again(t, at, w, v, j)
			}
			if folders := folderCount(j.after) + folderCount(j.before)*min(j.trash, 1); placesIn(w.tree) < 1+folderCount(j.after) || placesIn(w.tree) > 2+folders {
				t.Errorf("%s: there are %d places", at, placesIn(w.tree))
			}
		}
	}
	t.Logf("%d steps ended at %d moments", len(theJobs()), stops)
}

// again gives everything with a long name another long one after a step, and then there is nothing under the first one, also no entry with only a name.
func again(t *testing.T, at string, w *writer, v *testvault.Vault, j job) {
	t.Helper()
	table, want := w.engine(t, v.Vault), maps.Clone(j.after)
	for path, is := range j.after {
		kind, _, _ := strings.Cut(is, " ")
		if _, isInside := j.after[folderOf(folderOf(path))]; isInside || len(lastOf(path)) < 150 {
			continue
		}
		to := folderOf(path) + "/" + strings.Repeat("the next name ", 12)
		for old, is := range j.after {
			if rest, isIt := strings.CutPrefix(old, path); isIt && (rest == "" || rest[0] == '/') {
				delete(want, old)
				want[to+rest] = is
			}
		}
		if err := table.Move(t.Context(), queue.Move{Item: letters("the next item"), Connection: "c_vault", From: path, To: to, Kind: wire.EntryKind(kind)}); err != nil {
			t.Errorf("%s: the next name: %v", at, err)
		}
	}
	if plain, err := w.tree.PlainWith(v.Vault); err != nil || !maps.Equal(plain, want) {
		t.Errorf("%s: after the next name an app sees %v, %v", at, plain, err)
	}
}

func folderOf(path string) string {
	folder, _ := split(path)
	return folder
}

// halfGoes takes away the half of a small file with which the engine has ended, if it is still at its place. Nobody can say whose it is, so it stays there,
// where no app shows it, and goes with the folder around it. Without a guard, so does a whole one. What belongs to an upload is none: that has a row
// in the queue.
func (w *writer) halfGoes(last string) {
	half, is := strings.CutPrefix(last, "write half of ")
	if !is && w.noGuard {
		half, is = strings.CutPrefix(last, "write ")
	}
	if is && !strings.Contains(half, anItem) && !strings.Contains(half, "/"+steps+"/") {
		delete(w.tree, half)
	}
}

func folderCount(m map[string]string) (n int) {
	for _, is := range m {
		if is == "folder" {
			n++
		}
	}
	return n
}
