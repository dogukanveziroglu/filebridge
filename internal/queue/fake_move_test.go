package queue

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// renaming is what a server does when it is asked to rename something.
type renaming struct {
	noMove bool // it cannot rename
	// piecewise says that a rename can stop half-way, as with some WebDAV servers. If it cannot, and
	// something is at both places, the one at the new place is of somebody else.
	piecewise bool
	// noDot refuses names with a dot in front, and closed are folders in which nobody can make another
	// one, such as the trash of somebody else.
	noDot  bool
	closed map[string]bool
	// relative has links that can only be seen in the folder that is written here.
	relative map[string]string
	// lists says what a list makes of such a link that cannot be seen: "dead" names it and is not complete, as over SFTP,
	// and "silent" leaves it out without a word, as Samba does. If it is empty, the list shows everything.
	lists string
	// asLink are links of which Look says what they are, although their target cannot be seen.
	asLink map[string]bool
	// noTime are files without a time, noSize are those without a size, and secret is a folder that no list shows, wherever it goes.
	noTime map[string]bool
	noSize map[string]bool
	secret string
	// asksForTime is a server whose lists have no time, as those of vsftpd. Only Look asks for it.
	asksForTime bool
	// unseen is a folder that no answer shows at the moment, nor anything in it.
	unseen string
	// stays has the things that cannot get another place, with the reason that CanMove gives.
	stays map[string]error
	// stamps are the times of the folders, if each one is to have its own.
	stamps map[string]time.Time
	// outside is the mount point if the server has things on the disk below, too, see unplug. With
	// oneWay, nothing can leave the disk by a rename. In truth, nothing could go there either.
	outside string
	oneWay  bool
}

// unplug is swapDisk for a server on which only the folder outside is on the disk. Everything else stays
// where it is, and is there on both sides.
func (v *server) unplug() {
	v.swapDisk()
	isInside := func(path string) bool { return within(path, v.outside, false) }
	share(v.files, v.below.files, isInside)
	share(v.folders, v.below.folders, isInside)
	share(v.others, v.below.others, isInside)
	share(v.stamps, v.below.stamps, isInside)
}

// share gives now what is on the common disk, as old has it.
func share[V any](now, old map[string]V, isInside func(string) bool) {
	maps.DeleteFunc(now, func(path string, _ V) bool { return !isInside(path) })
	for path, value := range old {
		if !isInside(path) {
			now[path] = value
		}
	}
}

// randomOperation matches the name of the folder for one delete.
var randomOperation = regexp.MustCompile(`\d{4}-\d\d-\d\d_\d{6}_[a-z0-9]+`)

// plainPath is a path without what is different in every run.
func plainPath(path string) string {
	return randomOperation.ReplaceAllString(randomName.ReplaceAllString(path, "marker"), "op")
}

// isShown is false for a link that leads nowhere at the place where it is now.
func (v *server) isShown(path string) bool {
	folder, isRelative := v.relative[path]
	dir, _ := split(path)
	return (!isRelative || folder == dir) && !v.isUnseen(path)
}

func (v *server) isUnseen(path string) bool { return v.unseen != "" && within(path, v.unseen, false) }

// rename gives a file or a folder with everything in it another path.
func (v *server) rename(from, to string) {
	change(v.files, from, to)
	change(v.folders, from, to)
	change(v.others, from, to)
	change(v.links, from, to)
	change(v.hidden, from, to)
	change(v.closed, from, to)
	change(v.stamps, from, to)
	change(v.relative, from, to)
	change(v.asLink, from, to)
	change(v.stuck, from, to)
	change(v.disks, from, to)
	if v.secret != "" && within(v.secret, from, false) {
		v.secret = rebase(v.secret, from, to)
	}
}

func change[V any](all map[string]V, from, to string) {
	for path, value := range maps.Clone(all) {
		if path == from || strings.HasPrefix(path, from+"/") {
			delete(all, path)
			defer func() { all[to+strings.TrimPrefix(path, from)] = value }()
		}
	}
}

func (f *fakeFiles) Look(ctx context.Context, at wire.Location) (wire.Entry, error) {
	at = f.real(at)
	v, err := f.begin(ctx, "look", at)
	if err != nil {
		return wire.Entry{}, err
	}
	defer f.mu.Unlock()
	if err := v.refuseShort(at.Path); err != nil {
		return wire.Entry{}, err
	}
	path := v.actual(at.Path)
	e, found := v.entry(path)
	if !found || !v.isShown(path) && !v.asLink[path] {
		return e, v.missing(at.Path)
	}
	v.show(path)
	return e, nil
}

// Detail implements Files.
func (f *fakeFiles) Detail(ctx context.Context, at wire.Location) (wire.Entry, error) {
	at = f.real(at)
	v, err := f.begin(ctx, "detail", at)
	if err != nil {
		return wire.Entry{}, err
	}
	defer f.mu.Unlock()
	if v.noHas {
		return wire.Entry{}, errors.ErrUnsupported
	}
	path := v.actual(at.Path)
	e, found := v.entry(path)
	if !found || !v.isShown(path) && !v.asLink[path] {
		return wire.Entry{}, missing(at.Path)
	}
	if e.Kind == wire.File && !v.keptTime.IsZero() {
		e.MTime = &v.keptTime
	}
	return e, nil
}

// Facts implements Files.
func (f *fakeFiles) Facts(ctx context.Context, at wire.Location) (Facts, error) {
	v, err := f.begin(ctx, "facts", f.real(at))
	if err != nil {
		return Facts{}, err
	}
	defer f.mu.Unlock()
	return Facts{OneByOne: v.asksForTime, SideFacts: wire.SideFacts{
		Writes: true, Replaces: !v.direct || v.storing.way != "", Deletes: true, Erases: true, Proves: !v.vague, Sees: "time",
		KeepsTimes: v.timeStep != 0, IgnoreCase: v.names.IgnoreCase || v.names.CaseUnknown, Folders: !v.names.VirtualFolders,
	}}, nil
}

// Disks implements Files. Only the disk of this computer has any.
func (f *fakeFiles) Disks(_ context.Context, at wire.Location) ([]Disk, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if at = f.real(at); at.Connection != here || f.servers[here] == nil {
		return nil, nil
	}
	return []Disk{{ID: "disk at " + f.servers[here].mount}}, nil
}

// IsLink implements Files.
func (f *fakeFiles) IsLink(ctx context.Context, at wire.Location, child string) (bool, error) {
	at = f.real(at)
	v, err := f.begin(ctx, "is link", at)
	if err != nil {
		return false, err
	}
	is := v.links[at.Path] != ""
	for _, path := range []string{at.Path, strings.TrimSuffix(join(at.Path, child), "/")} { // without a child, it is about the thing alone
		if _, found := v.entry(v.actual(path)); !found && err == nil {
			err = v.missing(path)
		}
	}
	f.mu.Unlock()
	if err != nil {
		return false, err
	}
	return is, f.pass(ctx, fmt.Sprintf("after is link %s:%s", at.Connection, plainPath(at.Path)))
}

// alone waits until no other call for the same item is at work, also if nobody waits for that one any more.
func (f *fakeFiles) alone(ctx context.Context, item string) (leave func(), err error) {
	f.mu.Lock()
	if f.items == nil {
		f.items = map[string]chan struct{}{}
	}
	turn := f.items[item]
	if turn == nil {
		turn = make(chan struct{}, 1)
		f.items[item] = turn
	}
	f.mu.Unlock()
	select {
	case turn <- struct{}{}:
		return func() { <-turn }, nil
	case <-ctx.Done():
		return nil, wire.Errorf(wire.CodeRemoteTimeout, "%w", ctx.Err())
	case <-time.After(30 * time.Second):
		return nil, wire.Errorf(wire.CodeRemoteTimeout, "%w", ErrAtWork)
	}
}

// CanMove implements Files.
func (f *fakeFiles) CanMove(ctx context.Context, at wire.Location, kind wire.EntryKind) error {
	at = f.real(at)
	v, err := f.begin(ctx, "canmove", at)
	if err != nil {
		return err
	}
	defer f.mu.Unlock()
	if e, found := v.entry(v.actual(at.Path)); found && e.Kind != kind {
		f.broken = append(f.broken, fmt.Sprintf("%s is not a %s", at.Path, kind))
	}
	return v.stays[at.Path]
}

// Move implements Files.
func (f *fakeFiles) Move(ctx context.Context, m Move) error {
	leave, err := f.alone(ctx, m.Item)
	if err != nil {
		return err
	}
	isLate := false
	defer func() {
		if !isLate {
			leave()
		}
	}()
	from := f.real(wire.Location{Connection: m.Connection, Path: m.From})
	to := f.real(wire.Location{Connection: m.Connection, Path: m.To})
	v, err := f.begin(ctx, "move", from)
	if err != nil {
		return err
	}
	if v.storing.way != "" {
		f.broken = append(f.broken, "a rename in an object store: "+m.From)
	}
	if m.Kind == "" && !m.Ask {
		f.broken = append(f.broken, "a move without a kind: "+m.From)
	}
	if !m.Ask {
		f.checkMove(v, from.Path, to.Path)
	}
	err, ready := v.check(m, from.Path, to.Path)
	if ready && f.refuse != nil {
		err = f.refuse(m)
		ready = err == nil
	}
	var late, stray time.Duration
	if ready && f.late != nil {
		late = f.late(m)
	}
	if ready && late == 0 && f.stray != nil {
		stray = f.stray(m)
	}
	switch {
	case !ready:
	case stray > 0:
		go func() {
			time.Sleep(stray)
			var hook func(context.Context, string) error
			f.set(func() {
				hook = f.hook
				if _, ready := v.check(Move{}, from.Path, to.Path); ready {
					v.rename(v.actual(from.Path), v.goal(to.Path))
				}
			})
			if hook != nil { // nobody waits for this one, so nobody gets its error
				_ = hook(context.Background(), fmt.Sprintf("after stray move %s:%s", from.Connection, plainPath(from.Path)))
			}
		}()
		err = wire.Errorf(wire.CodeRemoteTimeout, "no answer in time")
	case late > 0:
		// The engine gives up, but the server is still at it.
		isLate = true
		era := f.era
		go func() {
			defer leave()
			time.Sleep(late)
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.era != era {
				return // the connection of an engine that has crashed is closed
			}
			if _, ready := v.check(Move{}, from.Path, to.Path); ready {
				v.rename(v.actual(from.Path), v.goal(to.Path))
			}
		}()
		err = wire.Errorf(wire.CodeRemoteTimeout, "no answer in time")
	default:
		v.rename(v.actual(from.Path), v.goal(to.Path))
	}
	f.mu.Unlock()
	return cmp.Or(err, f.pass(ctx, fmt.Sprintf("after move %s:%s", from.Connection, plainPath(from.Path))))
}

// goal is the path that something gets, with its folder as the server writes it.
func (v *server) goal(path string) string {
	dir, name := split(path)
	dir = v.actual(dir)
	return join(cmp.Or(v.links[dir], dir), name)
}

// check is what Move does before it asks for the rename. The result is true if that can be done.
func (v *server) check(m Move, from, to string) (error, bool) {
	from, to = v.actual(from), v.goal(to)
	_, isThere := v.entry(from)
	isThere = isThere && v.isShown(from)
	holder := v.holder(to)
	hasArrived := holder != "" && holder != from && v.isShown(holder)
	dir, _ := split(to)
	switch {
	case v.noMove:
		return ErrCannotMove, false
	case v.oneWay && v.mount != "/" && within(from, v.outside, false) && !within(to, v.outside, false):
		return ErrCannotMove, false
	case m.Again && !isThere && hasArrived:
		return nil, false
	case m.Again && isThere && hasArrived && v.piecewise:
		return ErrPartly, false
	case m.Again && isThere && hasArrived:
		return ErrExists, false
	case m.Again && !isThere && !v.folders[dir]:
		return wire.Errorf(wire.CodeRemoteError, "neither the thing nor its new folder is there"), false
	case m.Again && !isThere:
		return ErrNotShown, false
	case !isThere:
		return missing(from), false
	case m.Ask:
		return ErrNotMoved, false
	case !v.folders[dir]:
		return missing(dir), false
	case holder != "" && holder != from:
		return ErrExists, false
	}
	return nil, true
}

// TrashFolder implements Files.
func (f *fakeFiles) TrashFolder(ctx context.Context, folder wire.Location, operation string) (string, error) {
	folder = f.real(folder)
	v, err := f.begin(ctx, "trash", folder)
	if err != nil {
		return "", err
	}
	name := TrashName
	if v.noDot {
		name = VisibleTrashName
	}
	given := v.actual(folder.Path)
	dir := cmp.Or(v.links[given], given)
	path := join(dir, name)
	switch {
	case v.noMove || v.storing.way != "":
		err = ErrCannotMove
	case !v.folders[dir]:
		err = missing(folder.Path)
	case v.closed[dir]:
		err = wire.Errorf(wire.CodeRemoteDenied, "nobody may write here")
	case v.closed[path]:
		path += "-" + operation
		v.folders[path] = true
	default:
		v.folders[path] = true
		path = join(path, operation)
		v.folders[path] = true
	}
	f.mu.Unlock()
	path = given + strings.TrimPrefix(path, dir) // whoever comes through a link does not notice that
	return path, cmp.Or(err, f.pass(ctx, "after trash "+folder.Connection+":"+folder.Path))
}

// Tidy implements Files.
func (f *fakeFiles) Tidy(ctx context.Context, at wire.Location) {
	at = f.real(at)
	v, err := f.begin(ctx, "tidy", at)
	if err != nil {
		return
	}
	defer f.mu.Unlock()
	if !randomOperation.MatchString(at.Path) {
		f.broken = append(f.broken, "a folder of the user was to be removed: "+at.Path)
	}
	path := v.actual(at.Path)
	if len(v.inside(path)) > 1 {
		return
	}
	delete(v.folders, path)
	delete(v.stamps, path)
}

// timeOf returns the time of a folder.
func (v *server) timeOf(folder string) *time.Time {
	if v.stamps == nil {
		return v.folderTime
	}
	at, found := v.stamps[folder]
	if !found {
		at = time.Unix(rand.Int64N(1<<30), 1)
		v.stamps[folder] = at
	}
	return &at
}

// is asks about something that the hook changes with the lock held.
func (f *fakeFiles) is(ok func() bool) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return ok()
}

// everything is tree with links and other things, and without what is different in every run.
func (v *server) everything() map[string]string {
	all := map[string]string{}
	for path, text := range v.tree() {
		all[plainPath(path)] = text
	}
	for path, kind := range v.others {
		all[plainPath(path)] = "<" + kind + ">"
	}
	return all
}

// wantAll compares everything at a connection, also links and what is in the trash.
func (b *bench) wantAll(connection string, want map[string]string) {
	b.t.Helper()
	b.files.mu.Lock()
	defer b.files.mu.Unlock()
	if got := b.files.servers[connection].everything(); !maps.Equal(got, want) {
		b.t.Errorf("%s has\n%v, want\n%v", connection, got, want)
	}
}

// request makes a transfer.
func (b *bench) request(n wire.NewTransfer) wire.Transfer {
	b.t.Helper()
	tr, err := b.Create(b.t.Context(), n)
	if err != nil {
		b.t.Fatal(err)
	}
	return tr
}

// move moves things into a folder of their connection.
func (b *bench) move(target wire.Location, sources ...wire.Location) wire.Transfer {
	b.t.Helper()
	return b.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(sources...), Target: &target})
}

// remove puts things into the trash.
func (b *bench) remove(sources ...wire.Location) wire.Transfer {
	b.t.Helper()
	return b.request(wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(sources...)})
}

func (b *bench) putBack(id string) wire.Transfer {
	b.t.Helper()
	tr, err := b.Restore(b.t.Context(), id)
	if err != nil {
		b.t.Fatal(err)
	}
	return tr
}

// trashOfConnection stands for the entries of one connection, or of all of them if it is empty.
func trashOfConnection(connection string) (which wire.TrashFilter) {
	if connection != "" {
		which.Connection = &connection
	}
	return which
}

func (b *bench) trash(connection string) []wire.TrashEntry {
	b.t.Helper()
	page, err := b.Trash(b.t.Context(), trashOfConnection(connection), "")
	if err != nil {
		b.t.Fatal(err)
	}
	return page.Entries
}

// clean makes sure that the queue has kept its promises and that nothing is left to do.
func (b *bench) clean(t *testing.T) {
	t.Helper()
	b.files.set(func() {
		if b.files.broken != nil {
			t.Errorf("broken promises: %q", b.files.broken)
		}
	})
	if n := b.count("SELECT count(*) FROM uploads WHERE step <> 'copy'"); n != 0 {
		t.Errorf("%d moves are left", n)
	}
	if n := b.count("SELECT count(*) FROM (SELECT 1 FROM trash GROUP BY connection, place HAVING count(*) > 1)"); n != 0 {
		t.Errorf("%d places have more than one entry", n)
	}
	// Clients take these codes for a proof that nothing has happened.
	proofs := []wire.Code{wire.CodeExists, wire.CodeChanged, wire.CodeCannotMove, wire.CodePathNotFound, wire.CodeNotAFolder, wire.CodeRemoteDenied, wire.CodeBadRequest, wire.CodeInUse}
	err := b.db.Read(b.t.Context(), func(tx *sql.Tx) error {
		_, err := list(tx, func(row scanner) (it item, err error) {
			var text sql.NullString
			if err = row.Scan(&text); err == nil {
				it.reason, err = unpackReason(text)
			}
			if err == nil && strings.Contains(it.reason.Message, "nobody knows") && slices.Contains(proofs, it.reason.Code) {
				t.Errorf("the code %s says too much: %s", it.reason.Code, it.reason.Message)
			}
			return it, err
		}, "SELECT error FROM items WHERE state = 'failed'")
		return err
	})
	if err != nil {
		t.Error(err)
	}
}

func (b *bench) count(query string, args ...any) (n int) {
	b.t.Helper()
	if err := b.db.Read(b.t.Context(), func(tx *sql.Tx) error { return tx.QueryRow(query, args...).Scan(&n) }); err != nil {
		b.t.Fatal(err)
	}
	return n
}
