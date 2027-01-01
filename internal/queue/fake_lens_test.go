package queue

import (
	"cmp"
	"context"
	"io"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/testvault"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// layer is in front of the servers of a test, and leads there from the connections that are built on them. It does what internal/engine does,
// with the real table of the lenses, so the names in an encrypted folder are those of rclone. What a file has there only looks encrypted: it
// has the right size, and a sign for each byte that is more than before.
type layer struct {
	*fakeFiles
	*lens.Table
	store *lockable
	wrong map[string]bool // the encrypted folders with a password that does not fit
	// untried are those of which nobody knows yet whether the password fits: everybody can read there, and nobody changes anything.
	untried map[string]bool
	// unsure is how often nobody gets a good answer when they want to change something there.
	unsure map[string]int
	// saysWhole is whether a call of Erase has said that the list has nothing else in the folder.
	saysWhole bool

	counting sync.Mutex
	covered  map[wire.Location]int // how often somebody has asked for the places of something, see counts
}

// counts begins to count the calls of Covers, or ends that, and returns what was counted.
func (l *layer) counts(next map[wire.Location]int) (last map[wire.Location]int) {
	l.counting.Lock()
	defer l.counting.Unlock()
	last, l.covered = l.covered, next
	return last
}

func (l *layer) Covers(at wire.Location, kind wire.EntryKind) []wire.Location {
	l.counting.Lock()
	if l.covered != nil {
		l.covered[at]++
	}
	l.counting.Unlock()
	return l.Table.Covers(at, kind)
}

// lockable is a store that can be locked, and then nobody may ask it for a connection.
type lockable struct {
	*store.Memory
	isLocked bool
}

var errStoreLocked = wire.Errorf(wire.CodeStoreLocked, "the store is locked")

func (l *lockable) State() store.State {
	if l.isLocked {
		return store.Locked
	}
	return l.Memory.State()
}

func (l *lockable) Connection(id string) (store.Connection, error) {
	if l.isLocked {
		return store.Connection{}, errStoreLocked
	}
	return l.Memory.Connection(id)
}

func (l *lockable) Connections() ([]store.Connection, error) {
	if l.isLocked {
		return nil, errStoreLocked
	}
	return l.Memory.Connections()
}

// withLenses returns a bench with some servers and with connections that are built on them. Each is written as "photos alias c_1:pictures"
// or "both combine a=c_1:x b=c_2:".
func withLenses(t *testing.T, servers []string, lenses ...string) (*bench, *layer) {
	t.Helper()
	b := newBench(t, servers...)
	b.close()
	l := &layer{fakeFiles: b.files, store: &lockable{Memory: store.NewMemory()}, wrong: map[string]bool{}, untried: map[string]bool{}, unsure: map[string]int{}}
	for _, id := range servers {
		isBuilt := slices.ContainsFunc(lenses, func(text string) bool { return strings.HasPrefix(text, id+" ") }) // a union, which rclone opens
		if id != here && id != wire.SpoolID && !isBuilt {
			l.add(t, store.Connection{ID: id, Label: "Server " + id, Type: "sftp"})
		}
	}
	for _, text := range lenses {
		l.build(t, text)
	}
	l.Table = lens.New(l.store, func(store.Connection) {})
	b.layer = l
	b.open()
	return b, l
}

func (l *layer) Exposes(at wire.Location, kind wire.EntryKind, since time.Time) error {
	if l.store.isLocked {
		return nil
	}
	id, err := l.Past(at, kind, since)
	if err != nil || id == "" {
		return err
	}
	refused := wire.Errorf(wire.CodeBadRequest, "This folder is encrypted. Use “%s”.", l.Label(id))
	refused.Details = &wire.Details{Connection: id}
	return refused
}

func (l *layer) Holds(folder wire.Location, since time.Time) ([]string, error) {
	if l.store.isLocked {
		return nil, nil
	}
	return l.Table.Holds(folder, since)
}

func (l *layer) add(t *testing.T, c store.Connection) {
	t.Helper()
	if err := l.store.Add(c); err != nil {
		t.Fatal(err)
	}
}

// build adds a connection as withLenses has it.
func (l *layer) build(t *testing.T, text string) {
	t.Helper()
	time.Sleep(time.Millisecond) // what was deleted before that has an earlier time, also if the queue was faster than the test
	parts := strings.Fields(text)
	c := store.Connection{ID: parts[0], Label: "The " + parts[0], Type: parts[1], Options: map[string]string{}, CreatedAt: time.Now()}
	for _, place := range parts[2:] {
		name, rest, isNamed := strings.Cut(place, "=")
		if !isNamed {
			name, rest = "", place
		}
		id, path, _ := strings.Cut(rest, ":")
		c.BuildsOn = append(c.BuildsOn, wire.Reference{Connection: id, Path: path, Name: name})
	}
	switch c.Type {
	case "crypt", "readable":
		if c.Type == "readable" {
			c.Type, c.Options["filename_encryption"], c.Options["directory_name_encryption"] = "crypt", "off", "false"
		}
		c.Options["password"] = testvault.Hidden("of " + c.BuildsOn[0].Path)
	}
	l.add(t, c)
}

// seal returns what a server gets of a file.
func seal(p lens.Place, plain string) string {
	return strings.Repeat("#", int(p.Stored(int64(len(plain))))-len(plain)) + plain
}

func unseal(p lens.Place, stored string) (string, error) {
	size, err := p.Plain(int64(len(stored)))
	if err != nil {
		return "", err
	}
	more := len(stored) - int(size)
	if stored[:more] != strings.Repeat("#", more) || !p.IsSealed() && more > 0 {
		return "", wire.Errorf(wire.CodeRemoteError, "it is not encrypted")
	}
	return stored[more:], nil
}

// at returns what somebody finds through a connection at a place: the files with their plain content, and nothing of the trash.
func (l *layer) at(t *testing.T, connection string) map[string]string {
	t.Helper()
	all := map[string]string{}
	todo := []string{""}
	for len(todo) > 0 {
		folder := todo[0]
		todo = todo[1:]
		listing, err := l.List(context.Background(), at(connection, folder))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range listing.Entries {
			switch {
			case e.Kind == wire.Folder && !IsTrash(e.Name):
				todo = append(todo, e.Path)
				all[e.Path+"/"] = ""
			case e.Kind == wire.File:
				p, err := l.Below(context.Background(), at(connection, e.Path), wire.File)
				if err != nil {
					t.Fatal(err)
				}
				l.mu.Lock()
				text, err := unseal(p, l.servers[p.Connection].files[p.Path].text)
				l.mu.Unlock()
				if err != nil {
					text = "damaged: " + err.Error()
				}
				all[e.Path] = text
			}
		}
	}
	return all
}

// place returns where something is. Without a kind it is the form that is there.
func (l *layer) place(at wire.Location, kind wire.EntryKind) (lens.Place, error) {
	if kind == wire.File || kind == wire.Folder {
		return l.Below(context.Background(), at, kind)
	}
	forms, err := l.Forms(context.Background(), at)
	if err != nil {
		return lens.Place{}, err
	}
	for _, p := range forms[1:] {
		l.mu.Lock()
		v := l.servers[p.Connection]
		isThere := v != nil && v.folders[p.Path]
		l.mu.Unlock()
		if isThere {
			return p, nil
		}
	}
	return forms[0], nil
}

// fits returns wrong_password if an encrypted folder on the way has another password.
func (l *layer) fits(places ...wire.Location) error {
	for _, at := range places {
		for _, id := range l.Depends(at) {
			l.mu.Lock()
			isWrong := l.wrong[id]
			l.mu.Unlock()
			if isWrong {
				return &ConnectionError{id, wire.Errorf(wire.CodeWrongPassword, "this is not the password of “%s”", l.Label(id))}
			}
		}
	}
	return nil
}

// mayChange returns wrong_password also if nobody knows yet whether the password fits. Whoever only reads does not hear of that.
func (l *layer) mayChange(at wire.Location) error {
	for _, id := range l.Depends(at) {
		if l.is(func() bool { l.unsure[id]--; return l.unsure[id] >= 0 }) {
			return errBadLuck
		}
		if l.is(func() bool { return l.untried[id] }) {
			return &ConnectionError{id, wire.Errorf(wire.CodeWrongPassword, "nothing in “%s” has shown whether its password fits", l.Label(id))}
		}
	}
	return l.fits(at)
}

// to returns the place for a call that needs the password.
func (l *layer) to(at wire.Location, kind wire.EntryKind) (lens.Place, error) {
	p, err := l.place(at, kind)
	if err == nil {
		err = l.fits(at)
	}
	return p, err
}

func isFixed(p lens.Place) bool { return p.Parts != nil || p.IsPart }

var errFixed = &Refused{Err: wire.Errorf(wire.CodeBadRequest, "it is one of several folders side by side"), Lasting: true}

func (l *layer) IsLocal(at wire.Location) bool {
	p, err := l.Below(context.Background(), at, wire.Folder)
	return err == nil && p.Parts == nil && l.fakeFiles.IsLocal(p.Location)
}

func (l *layer) look(at wire.Location, look func(wire.Location) (wire.Entry, error)) (wire.Entry, error) {
	p, err := l.to(at, "")
	if err != nil || isFixed(p) {
		return p.Entry(wire.Entry{Path: p.Path}), err
	}
	e, err := look(p.Location)
	return p.Entry(e), p.Error(err)
}

func (l *layer) Stat(ctx context.Context, at wire.Location) (wire.Entry, error) {
	return l.look(at, func(at wire.Location) (wire.Entry, error) { return l.fakeFiles.Stat(ctx, at) })
}

func (l *layer) Look(ctx context.Context, at wire.Location) (wire.Entry, error) {
	return l.look(at, func(at wire.Location) (wire.Entry, error) { return l.fakeFiles.Look(ctx, at) })
}

func (l *layer) Detail(ctx context.Context, at wire.Location) (wire.Entry, error) {
	return l.look(at, func(at wire.Location) (wire.Entry, error) { return l.fakeFiles.Detail(ctx, at) })
}

func (l *layer) Facts(ctx context.Context, at wire.Location) (Facts, error) {
	p, err := l.place(at, wire.Folder)
	if err != nil {
		return Facts{}, err
	}
	facts, err := l.fakeFiles.Facts(ctx, p.Location)
	if isHidden, _ := p.Names(); isHidden {
		facts.IgnoreCase = false
	}
	return facts, p.Error(err)
}

func (l *layer) Disks(ctx context.Context, at wire.Location) ([]Disk, error) {
	p, err := l.place(at, wire.Folder)
	if err != nil {
		return nil, err
	}
	disks, err := l.fakeFiles.Disks(ctx, p.Location)
	return disks, p.Error(err)
}

func (l *layer) List(ctx context.Context, at wire.Location) (wire.Listing, error) {
	p, err := l.to(at, wire.Folder)
	if err != nil || p.Parts != nil {
		return p.List(wire.Listing{}), err
	}
	listing, err := l.fakeFiles.List(ctx, p.Location)
	return p.List(listing), p.Error(err)
}

func (l *layer) Folder(ctx context.Context, at wire.Location) (string, error) {
	p, err := l.place(at, wire.Folder)
	if err != nil || p.Parts != nil {
		return "", err
	}
	mount, err := l.fakeFiles.Folder(ctx, p.Location)
	return mount, p.Error(err)
}

func (l *layer) HasFolder(ctx context.Context, at wire.Location) (bool, error) {
	p, err := l.place(at, wire.Folder)
	if err != nil {
		return false, err
	}
	isThere, err := l.fakeFiles.HasFolder(ctx, p.Location)
	return isThere, p.Error(err)
}

func (l *layer) Has(ctx context.Context, at wire.Location) (bool, error) {
	p, err := l.place(at, "")
	if err != nil || isFixed(p) {
		return err == nil, err
	}
	isThere, err := l.fakeFiles.Has(ctx, p.Location)
	return isThere, p.Error(err)
}

func (l *layer) MakeFolder(ctx context.Context, at wire.Location) error {
	p, err := l.to(at, wire.Folder)
	if err != nil || isFixed(p) {
		return err
	}
	return p.Error(l.fakeFiles.MakeFolder(ctx, p.Location))
}

func (l *layer) SetMode(ctx context.Context, at wire.Location, mode changes.Mode) (fs.FileMode, error) {
	p, err := l.place(at, "")
	if err != nil {
		return 0, err
	}
	now, err := l.fakeFiles.SetMode(ctx, p.Location, mode)
	return now, p.Error(err)
}

func (l *layer) SetsTimes(ctx context.Context, at wire.Location) error {
	p, err := l.place(at, wire.File)
	if err != nil {
		return err
	}
	return p.Error(l.fakeFiles.SetsTimes(ctx, p.Location))
}

func (l *layer) SetTime(ctx context.Context, at wire.Location, seen wire.Entry, to time.Time) (before, now wire.Entry, err error) {
	p, err := l.place(at, wire.File)
	if err != nil {
		return before, now, err
	}
	before, now, err = l.fakeFiles.SetTime(ctx, p.Location, *p.Turned(&seen), to)
	return p.Entry(before), p.Entry(now), p.Error(err)
}

func (l *layer) IsLink(ctx context.Context, at wire.Location, child string) (bool, error) {
	p, err := l.place(at, "")
	if err != nil {
		return false, err
	}
	if child != "" {
		in, err := l.place(wire.Location{Connection: at.Connection, Path: join(at.Path, child)}, "")
		if err != nil {
			return false, err
		}
		_, child = split(in.Path)
	}
	is, err := l.fakeFiles.IsLink(ctx, p.Location, child)
	return is, p.Error(err)
}

func (l *layer) SHA256(ctx context.Context, at wire.Location, seen wire.Entry) (string, error) {
	p, err := l.to(at, wire.File)
	if err != nil {
		return "", err
	}
	stored, err := l.contentAt(ctx, p.Location, *p.Turned(&seen))
	if err != nil {
		return "", p.Error(err)
	}
	plain, err := unseal(p, stored)
	if err != nil {
		return "", Unreadable{err}
	}
	return l.hash(plain), nil
}

func (l *layer) Names(ctx context.Context, at wire.Location) (Names, error) {
	p, err := l.Below(ctx, at, wire.Folder)
	if err != nil || p.Parts != nil {
		return Names{}, err
	}
	n, err := l.fakeFiles.Names(ctx, p.Location)
	isHidden, longest := p.Names()
	if n.Longest = longest; isHidden {
		n.IgnoreCase, n.CaseUnknown, n.Slash = false, false, ""
	}
	return n, p.Error(err)
}

// upload turns an upload, as the layer of the engine does it.
func (l *layer) upload(u Upload) (Upload, lens.Place, lens.Place, error) {
	var from lens.Place
	if u.Source.Connection != "" { // a marker has none
		var err error
		if from, err = l.Below(context.Background(), u.Source, wire.File); err != nil {
			return u, from, from, err
		}
	}
	to, err := l.Below(context.Background(), u.Target, wire.File)
	if err != nil {
		return u, from, to, err
	}
	u.Source, u.Target, u.Seen = from.Location, to.Location, *from.Turned(&u.Seen)
	turned := func(turn func(string) (string, error)) func(io.Reader) (io.Reader, error) {
		return func(in io.Reader) (io.Reader, error) {
			text, _ := io.ReadAll(in)
			out, err := turn(string(text))
			return strings.NewReader(out), err
		}
	}
	if from.IsSealed() || to.IsSealed() {
		u.Turn = &Turn{}
		if from.IsSealed() {
			u.Turn.Open = turned(func(stored string) (string, error) { return unseal(from, stored) })
		}
		if to.IsSealed() {
			u.Turn.NewSeal = func([]byte) (func(io.Reader) io.Reader, error) {
				return func(in io.Reader) io.Reader {
					out, _ := turned(func(plain string) (string, error) { return seal(to, plain), nil })(in)
					return out
				}, nil
			}
		}
	}
	return u, from, to, nil
}

// ending is upload for what comes after the last byte, which needs no source.
func (l *layer) ending(u Upload) (Upload, lens.Place, error) {
	source := u.Source
	turned, _, to, err := l.upload(u)
	if err != nil {
		u.Source = wire.Location{}
		turned, _, to, err = l.upload(u)
		turned.Source = source
	}
	return turned, to, err
}

func (l *layer) Mark(ctx context.Context, u Upload) error {
	target := u.Target
	u, _, to, err := l.upload(u)
	if err == nil {
		err = l.mayChange(target)
	}
	if err != nil {
		return &Refused{Err: err, Unsent: true}
	}
	return to.Error(l.fakeFiles.Mark(ctx, u))
}

func (l *layer) TimeStep(ctx context.Context, u Upload) (time.Duration, error) {
	u, _, to, err := l.upload(u)
	if err != nil {
		return 0, err
	}
	step, err := l.fakeFiles.TimeStep(ctx, u)
	return step, to.Error(err)
}

func (l *layer) Upload(ctx context.Context, u Upload, progress func(Progress)) (Receipt, error) {
	source, target := u.Source, u.Target
	u, from, to, err := l.upload(u)
	if err == nil {
		err = l.mayChange(target)
	}
	if err != nil {
		return Receipt{}, &Refused{Err: err, Unsent: true}
	}
	if err := l.fits(source); err != nil { // which is only seen in the first block
		return Receipt{}, err
	}
	r, err := l.fakeFiles.Upload(ctx, u, func(p Progress) {
		p.Bytes = to.SoFar(p.Bytes)
		progress(p)
	})
	if err != nil {
		return Receipt{}, lens.Place{}.Error(err, from, to)
	}
	r.Size, err = to.Plain(r.Size)
	return r, err
}

func (l *layer) Commit(ctx context.Context, u Upload, r Receipt) error {
	target := u.Target
	u, to, err := l.ending(u)
	if err == nil {
		err = l.fits(target)
	}
	if err != nil {
		return err
	}
	r.Size = to.Stored(r.Size)
	return to.Error(l.fakeFiles.Commit(ctx, u, r))
}

func (l *layer) Replace(ctx context.Context, u Upload, r Receipt, old Old) (Kept, error) {
	target := u.Target
	u, to, err := l.ending(u)
	if err == nil {
		err = l.fits(target)
	}
	if err != nil {
		return Kept{}, err
	}
	place, err := l.Below(ctx, at(target.Connection, old.Place), wire.File)
	if err != nil {
		return Kept{}, err
	}
	r.Size, old.Place, old.Seen = to.Stored(r.Size), place.Path, to.Turned(old.Seen)
	kept, err := l.fakeFiles.Replace(ctx, u, r, old)
	if kept.Old != nil {
		kept.Old = new(place.Entry(*kept.Old))
	}
	return kept, to.Error(err, place)
}

func (l *layer) Discard(ctx context.Context, u Upload) error {
	u, to, err := l.ending(u)
	if err != nil {
		return err
	}
	return to.Error(l.fakeFiles.Discard(ctx, u))
}

func (l *layer) Move(ctx context.Context, m Move) error {
	from, err := l.to(at(m.Connection, m.From), m.Kind)
	if err == nil {
		err = l.mayChange(from.Asked)
	}
	if err != nil && !m.Again && wire.CodeOf(err) != wire.CodePathNotFound {
		err = &Refused{Err: err, Unsent: true}
	}
	if err != nil {
		return err
	}
	kind := m.Kind
	if kind != wire.File && kind != wire.Folder {
		kind = wire.File
	}
	to, err := l.Below(ctx, at(m.Connection, m.To), kind)
	switch {
	case err != nil:
		return err
	case isFixed(from) || isFixed(to):
		return errFixed
	case !from.IsWith(to):
		return ErrCannotMove
	}
	m.Connection, m.From, m.To = from.Connection, from.Path, to.Path
	return from.Error(l.fakeFiles.Move(ctx, m), to)
}

func (l *layer) CanMove(ctx context.Context, at wire.Location, kind wire.EntryKind) error {
	p, err := l.place(at, kind)
	if err == nil && isFixed(p) {
		err = ErrCannotMove
	}
	if err != nil {
		return err
	}
	return p.Error(l.fakeFiles.CanMove(ctx, p.Location, kind))
}

func (l *layer) TrashFolder(ctx context.Context, folder wire.Location, operation string) (string, error) {
	p, err := l.to(folder, wire.Folder)
	if err == nil {
		err = l.mayChange(folder)
	}
	if err != nil {
		return "", err
	}
	path, err := l.fakeFiles.TrashFolder(ctx, p.Location, operation)
	return p.Above(path), p.Error(err)
}

func (l *layer) Tidy(ctx context.Context, at wire.Location) {
	if p, err := l.Below(ctx, at, wire.Folder); err == nil {
		l.fakeFiles.Tidy(ctx, p.Location)
	}
}

func (l *layer) Erase(ctx context.Context, e Erase, on Erasing) error {
	folder, err := l.to(e.Folder, wire.Folder)
	if err != nil {
		return err
	}
	names := map[string]string{}
	things := slices.Clone(e.Things)
	for i, thing := range things {
		in := at(e.Folder.Connection, e.Folder.Path+"/"+thing.Name)
		p, err := l.place(in, thing.Kind)
		if err != nil {
			return err
		}
		_, name := split(p.Path)
		names[name], things[i].Name, things[i].Holds = thing.Name, name, nil
		if thing.Size != nil {
			things[i].Size = new(p.Stored(*thing.Size))
		}
		if thing.Hidden != nil {
			hidden, err := l.place(at(in.Connection, thing.Hidden.Path), thing.Kind)
			if err != nil {
				return err
			}
			things[i].Hidden = &Hidden{Path: hidden.Path, Known: thing.Hidden.Known}
		}
		for _, holds := range thing.Holds {
			held, err := l.Below(ctx, at(in.Connection, in.Path+"/"+holds), wire.Folder)
			if err != nil {
				return err
			}
			things[i].Holds = append(things[i].Holds, strings.TrimPrefix(held.Path, p.Path+"/"))
		}
	}
	l.set(func() { l.saysWhole = l.saysWhole || e.Whole })
	e.Folder, e.Things = folder.Location, things
	ended := on.Ended
	on.Ended = func(name string, partly bool, err error) { ended(names[name], partly, folder.Error(err)) }
	return folder.Error(l.fakeFiles.Erase(ctx, e, on))
}

func (l *layer) Store(ctx context.Context, at wire.Location) (Store, error) {
	p, err := l.Below(ctx, at, wire.File)
	if err != nil {
		return Store{}, err
	}
	s, err := l.fakeFiles.Store(ctx, p.Location)
	return s, p.Error(err)
}

func (l *layer) Relocate(ctx context.Context, r Relocation, on Relocating) error {
	from, err := l.place(at(r.Connection, cmp.Or(r.From, r.To)), r.Kind) // one of the two can be empty
	if err != nil {
		return err
	}
	to, err := l.place(at(r.Connection, cmp.Or(r.To, r.From)), r.Kind)
	if err != nil {
		return err
	}
	if r.From != "" {
		r.From = from.Path
	}
	if r.To != "" {
		r.To = to.Path
	}
	r.Connection = from.Connection
	return from.Error(l.fakeFiles.Relocate(ctx, r, on), to)
}

// calledFor returns the calls that have reached a server.
func (f *fakeFiles) calledFor(server string) (all []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, call := range f.calls {
		if strings.Contains(call, " "+server+":") {
			all = append(all, call)
		}
	}
	return all
}

// refused makes a transfer that has to be refused at once.
func (b *bench) refused(n wire.NewTransfer, code wire.Code, field, text string) *wire.Error {
	b.t.Helper()
	tr, err := b.Create(b.t.Context(), n)
	if err == nil {
		b.t.Errorf("%s of %v was not refused, want %q", n.Operation, n.Sources, text)
		b.finish(tr.ID)
		return &wire.Error{Details: &wire.Details{}}
	}
	e := wantCode(b.t, err, code)
	if !strings.Contains(e.Message, text) || field != "" && (e.Details == nil || e.Details.Field != field) {
		b.t.Errorf("%s of %v: got %q about %+v, want %q about %s", n.Operation, n.Sources, e.Message, e.Details, text, field)
	}
	if e.Details == nil {
		e.Details = &wire.Details{}
	}
	return e
}

func toDelete(sources ...wire.Location) wire.NewTransfer {
	return wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(sources...)}
}

func toMove(target wire.Location, sources ...wire.Location) wire.NewTransfer {
	return wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(sources...), Target: &target}
}

func toCopy(target wire.Location, sources ...wire.Location) wire.NewTransfer {
	return wire.NewTransfer{Sources: wire.Sources(sources...), Target: &target}
}

// ofKind says what the client has shown of the only source.
func ofKind(n wire.NewTransfer, kind wire.EntryKind) wire.NewTransfer {
	n.Sources[0].Kind = kind
	return n
}
