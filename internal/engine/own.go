package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// servers is what the queue and the volumes need from the connections.
type servers interface {
	queue.Files
	volume.Files
}

// ownFiles keeps the places of the engine out of every transfer and every volume: its folders and the key file. Who has
// them can open the store and has all rights at the engine, more than a web session. They would also
// leave the computer when a user copies the whole home folder. And without them the engine would begin
// anew, with an empty store. So nothing that the engine needs to find them can be moved or deleted
// either, and the home folder of the user cannot.
//
// What is not checked for that only says whether something exists, or ends what an Upload has begun.
//
// It sees no connection that is built on another one: through, which is in front of it, has turned these places.
//
// It also keeps the engine out of the folders at which it shows volumes. There, not even a look is allowed, see shown.
type ownFiles struct {
	files   servers // not embedded, so that a new method does not get past the check unseen
	store   store.Store
	runtime *rcl.Runtime
	places  func() []string
	home    string // the home folder of the user, or empty
	shown   *shown
	// incoming is the folder for files that a page hands over, see incomingFolder. A transfer can read there, but nothing is mounted there.
	incoming string
	// open is the folder with the copies of files that are open in programs, see openFolder. Nothing is mounted there either.
	open string
	// patience is how long a request may wait for the answers of refused. A network drive whose server is off
	// never gives one.
	patience time.Duration
	// flush is rcl.Backend.Flush. Tests change it.
	flush func(b *rcl.Backend, path string) error
	// slow has a leads for each place of which a disk has taken long to say it, see withoutLinks.
	slow sync.Map

	mu    sync.Mutex
	first map[string]fs.FileInfo // what the places were when they were first seen
	// held are the folders among them. They stay open as long as the engine runs, so that no other folder gets
	// the number of one that somebody deletes.
	held []*os.File
}

// newOwnFiles also remembers what the places are now. Another program can give one of them another
// name while the engine runs.
func newOwnFiles(files servers, s store.Store, r *rcl.Runtime, places func() []string) *ownFiles {
	o := &ownFiles{files: files, store: s, runtime: r, places: places, shown: &shown{}, patience: 3 * time.Second, flush: (*rcl.Backend).Flush, first: map[string]fs.FileInfo{}}
	if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) {
		o.home = filepath.Clean(home)
	}
	_, _ = o.look() // whoever needs a place asks again, and gets the error
	r.MayRead, r.MayName = o.mayRead, o.mayName
	r.MayEnter = func(ctx context.Context, at wire.Location) error { return o.outside(ctx, at.Connection, at.Path) }
	r.MountedIn = func(folder string) map[string]bool {
		if all := o.shown.all(); all != nil {
			return all.MountedIn(folder)
		}
		return nil
	}
	return o
}

// List implements queue.Files.
func (o *ownFiles) List(ctx context.Context, at wire.Location) (wire.Listing, error) {
	if err := o.check(ctx, at); err != nil {
		return wire.Listing{}, err
	}
	return o.files.List(ctx, at)
}

// HasFolder implements queue.Files.
func (o *ownFiles) HasFolder(ctx context.Context, at wire.Location) (bool, error) {
	return o.files.HasFolder(ctx, at)
}

// MakeFolder implements queue.Files.
func (o *ownFiles) MakeFolder(ctx context.Context, at wire.Location) error {
	if err := o.check(ctx, at); err != nil {
		return err
	}
	return o.files.MakeFolder(ctx, at)
}

// NewFile implements queue.Files.
func (o *ownFiles) NewFile(ctx context.Context, at wire.Location, content []byte) (wire.Entry, error) {
	if err := o.check(ctx, at); err != nil {
		return wire.Entry{}, err
	}
	return o.files.NewFile(ctx, at, content)
}

// SetMode implements queue.Files.
func (o *ownFiles) SetMode(ctx context.Context, at wire.Location, mode changes.Mode) (fs.FileMode, error) {
	if err := o.check(ctx, at); err != nil {
		return 0, err
	}
	return o.files.SetMode(ctx, at, mode)
}

// SetsTimes implements queue.Files.
func (o *ownFiles) SetsTimes(ctx context.Context, at wire.Location) error {
	return o.files.SetsTimes(ctx, at)
}

// SetTime implements queue.Files.
func (o *ownFiles) SetTime(ctx context.Context, at wire.Location, seen wire.Entry, to time.Time) (before, now wire.Entry, err error) {
	if err := o.check(ctx, at); err != nil {
		return wire.Entry{}, wire.Entry{}, err
	}
	return o.files.SetTime(ctx, at, seen, to)
}

// Mark implements queue.Files.
func (o *ownFiles) Mark(ctx context.Context, u queue.Upload) error {
	if err := o.check(ctx, u.Target); err != nil {
		return err
	}
	return o.files.Mark(ctx, u)
}

// Upload implements queue.Files.
func (o *ownFiles) Upload(ctx context.Context, u queue.Upload, progress func(queue.Progress)) (queue.Receipt, error) {
	if isInSpool(u.Source) {
		// Nobody writes to a version that is whole. Its time can be another one than the program has set, because not every disk takes
		// every time.
		u.Seen.MTime = nil
	} else if err := o.check(ctx, u.Source); err != nil {
		return queue.Receipt{}, err
	}
	if err := o.check(ctx, u.Target); err != nil {
		return queue.Receipt{}, err
	}
	return o.files.Upload(ctx, u, progress)
}

// Move implements queue.Files. Both places are checked each time and not only when the transfer is
// made: until then, a folder on the way can have become a link that leads to a place of the engine.
func (o *ownFiles) Move(ctx context.Context, m queue.Move) error {
	if m.Ask { // changes nothing
		if err := o.outside(ctx, m.Connection, m.From, m.To); err != nil {
			return err
		}
		return o.files.Move(ctx, m)
	}
	err := o.onDisk(ctx, m.Connection, []string{m.From, m.To}, func(_ context.Context, now *places, names []string) error {
		if err := now.mayLeave(names[0]); err != nil {
			return err
		}
		return now.mayUse(names[1])
	})
	switch {
	case err == nil:
		return o.files.Move(ctx, m)
	case wire.CodeOf(err) != wire.CodeBadRequest, m.Again && isInVolume(err):
		return err
	case m.Again:
		// The last call was allowed, and it can have done its work.
		m.Ask = true
		if last := o.files.Move(ctx, m); !errors.Is(last, queue.ErrNotMoved) {
			return last
		}
	}
	return &queue.Refused{Err: err}
}

// CanMove implements queue.Files.
func (o *ownFiles) CanMove(ctx context.Context, at wire.Location, kind wire.EntryKind) error {
	err := o.onDisk(ctx, at.Connection, []string{at.Path}, func(_ context.Context, now *places, names []string) error {
		return now.mayLeave(names[0])
	})
	if err != nil {
		return err
	}
	return o.files.CanMove(ctx, at, kind)
}

// TrashFolder implements queue.Files.
func (o *ownFiles) TrashFolder(ctx context.Context, folder wire.Location, operation string) (string, error) {
	if err := o.check(ctx, folder); err != nil {
		return "", err
	}
	return o.files.TrashFolder(ctx, folder, operation)
}

// Tidy implements queue.Files.
func (o *ownFiles) Tidy(ctx context.Context, at wire.Location) {
	if o.check(ctx, at) == nil {
		o.files.Tidy(ctx, at)
	}
}

// Erase implements queue.Files. As for Move, everything is checked right before each call. What is refused
// here stays, and the others go.
func (o *ownFiles) Erase(ctx context.Context, e queue.Erase, on queue.Erasing) error {
	if e.Ask { // deletes nothing
		if err := o.outside(ctx, e.Folder.Connection, e.Folder.Path); err != nil {
			return err
		}
		return o.files.Erase(ctx, e, on)
	}
	paths := []string{e.Folder.Path}
	for _, thing := range e.Things {
		paths = append(paths, e.Folder.Path+"/"+thing.Name)
	}
	refused := map[string]error{} // by the name of the thing
	err := o.named(ctx, e.Folder.Connection, paths, func(ctx context.Context, names []string) error {
		mayEnter := o.shown.mayEnter()
		if err := mayEnter(names[0]); err != nil {
			return err
		}
		now, err := o.look()
		if err != nil {
			return err
		}
		for i, name := range names[1:] {
			err := mayEnter(name) // a link can lead into a volume, and then only that one stays
			if err == nil {
				err = now.mayErase(ctx, name)
			}
			if _, isRefusal := errors.AsType[*wire.Error](err); isRefusal {
				refused[e.Things[i].Name] = err
			} else if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil { // the function can still be running, so refused cannot be read
		return interrupted(ctx, e.Things, on, err)
	}
	if len(refused) == 0 {
		return o.files.Erase(ctx, e, on)
	}
	// The last call was perhaps allowed to take them. It can still be at work, or have done it.
	last := e
	last.Ask = true
	last.Things = slices.DeleteFunc(slices.Clone(e.Things), func(thing queue.Erased) bool { return refused[thing.Name] == nil })
	e.Things = slices.DeleteFunc(slices.Clone(e.Things), func(thing queue.Erased) bool { return refused[thing.Name] != nil })
	err = o.files.Erase(ctx, last, queue.Erasing{Gone: on.Gone, Ended: func(name string, partly bool, err error) {
		delete(refused, name)
		on.Ended(name, partly, err)
	}})
	last.Things = slices.DeleteFunc(last.Things, func(thing queue.Erased) bool { return refused[thing.Name] == nil }) // which has ended
	if err != nil {
		return interrupted(ctx, append(last.Things, e.Things...), on, err)
	}
	for _, thing := range last.Things {
		on.Ended(thing.Name, false, refused[thing.Name])
	}
	if len(e.Things) == 0 {
		return nil
	}
	e.Whole = false // what stays is in the folder too
	return o.files.Erase(ctx, e, on)
}

// interrupted returns the error that has ended an Erase before it has touched any of these things. If that was only an
// interruption, it says so for each of them, see queue.Erasing.
func interrupted(ctx context.Context, things []queue.Erased, on queue.Erasing, err error) error {
	if queue.WasInterrupted(ctx, err) {
		for _, thing := range things {
			on.Ended(thing.Name, false, err)
		}
	}
	return err
}

// Store implements queue.Files.
func (o *ownFiles) Store(ctx context.Context, at wire.Location) (queue.Store, error) {
	return o.files.Store(ctx, at)
}

// Relocate implements queue.Files. It is only for object stores, and the engine has no place there.
func (o *ownFiles) Relocate(ctx context.Context, r queue.Relocation, on queue.Relocating) error {
	return o.files.Relocate(ctx, r, on)
}

// Stat implements queue.Files.
func (o *ownFiles) Stat(ctx context.Context, at wire.Location) (wire.Entry, error) {
	if err := o.outside(ctx, at.Connection, at.Path); err != nil {
		return wire.Entry{}, err
	}
	return o.files.Stat(ctx, at)
}

// Look implements queue.Files.
func (o *ownFiles) Look(ctx context.Context, at wire.Location) (wire.Entry, error) {
	if err := o.outside(ctx, at.Connection, at.Path); err != nil {
		return wire.Entry{}, err
	}
	return o.files.Look(ctx, at)
}

// Detail implements queue.Files.
func (o *ownFiles) Detail(ctx context.Context, at wire.Location) (wire.Entry, error) {
	if err := o.outside(ctx, at.Connection, at.Path); err != nil {
		return wire.Entry{}, err
	}
	return o.files.Detail(ctx, at)
}

// Facts implements queue.Files.
func (o *ownFiles) Facts(ctx context.Context, at wire.Location) (queue.Facts, error) {
	if err := o.outside(ctx, at.Connection, at.Path); err != nil {
		return queue.Facts{}, err
	}
	return o.files.Facts(ctx, at)
}

// Disks implements queue.Files.
func (o *ownFiles) Disks(ctx context.Context, at wire.Location) ([]queue.Disk, error) {
	if err := o.outside(ctx, at.Connection, at.Path); err != nil {
		return nil, err
	}
	return o.files.Disks(ctx, at)
}

// IsLink implements queue.Files.
func (o *ownFiles) IsLink(ctx context.Context, at wire.Location, child string) (bool, error) {
	if err := o.outside(ctx, at.Connection, at.Path); err != nil {
		return false, err
	}
	return o.files.IsLink(ctx, at, child)
}

// Folder implements queue.Files.
func (o *ownFiles) Folder(ctx context.Context, at wire.Location) (string, error) {
	if err := o.outside(ctx, at.Connection, at.Path); err != nil {
		return "", err
	}
	return o.files.Folder(ctx, at)
}

// Has implements queue.Files.
func (o *ownFiles) Has(ctx context.Context, at wire.Location) (bool, error) {
	if err := o.outside(ctx, at.Connection, at.Path); err != nil {
		return false, err
	}
	return o.files.Has(ctx, at)
}

// IsLocal implements queue.Files.
func (o *ownFiles) IsLocal(at wire.Location) bool { return o.files.IsLocal(at) }

// Names implements queue.Files.
func (o *ownFiles) Names(ctx context.Context, at wire.Location) (queue.Names, error) {
	return o.files.Names(ctx, at)
}

// Commit implements queue.Files.
func (o *ownFiles) Commit(ctx context.Context, u queue.Upload, r queue.Receipt) error {
	if err := o.outside(ctx, u.Target.Connection, u.Target.Path); err != nil {
		return err
	}
	return o.files.Commit(ctx, u, r)
}

// Replace implements queue.Files. It takes one file away and puts another one there, so both places are
// checked each time, as for Move.
func (o *ownFiles) Replace(ctx context.Context, u queue.Upload, r queue.Receipt, old queue.Old) (queue.Kept, error) {
	paths := []string{old.Place, u.Target.Path}
	if u.Renames { // it leaves its place too
		paths = append(paths, u.Source.Path)
	}
	err := o.onDisk(ctx, u.Target.Connection, paths, func(_ context.Context, now *places, names []string) error {
		for _, name := range names[1:] {
			if err := now.mayLeave(name); err != nil {
				return err
			}
		}
		return now.mayUse(names[0])
	})
	switch {
	case err == nil:
		return o.files.Replace(ctx, u, r, old)
	case wire.CodeOf(err) != wire.CodeBadRequest, isInVolume(err):
		return queue.Kept{}, err
	}
	// The last call was allowed, and it can have taken the old file away. What has begun is finished, or no
	// file would have the name. On another way than before, nobody finds the two names that only the engine
	// has given, and then nothing happens.
	isAsked := old.Ask
	old.Ask = true
	kept, last := o.files.Replace(ctx, u, r, old)
	if isAsked || !errors.Is(last, queue.ErrNotMoved) {
		return kept, last
	}
	return queue.Kept{}, &queue.Refused{Err: err, Lasting: true}
}

// TimeStep implements queue.Files. Mark has checked the place of the marker.
func (o *ownFiles) TimeStep(ctx context.Context, marker queue.Upload) (time.Duration, error) {
	if err := o.outside(ctx, marker.Target.Connection, marker.Target.Path); err != nil {
		return 0, err
	}
	return o.files.TimeStep(ctx, marker)
}

// Discard implements queue.Files.
func (o *ownFiles) Discard(ctx context.Context, u queue.Upload) error {
	if err := o.outside(ctx, u.Target.Connection, u.Target.Path); err != nil {
		return err
	}
	return o.files.Discard(ctx, u)
}

// Open implements volume.Files.
func (o *ownFiles) Open(ctx context.Context, at wire.Location, seen wire.Entry, from int64) (volume.Stream, wire.Entry, error) {
	if err := o.check(ctx, at); err != nil {
		return nil, wire.Entry{}, err
	}
	return o.files.Open(ctx, at, seen, from)
}

// Whole implements volume.Files.
func (o *ownFiles) Whole(ctx context.Context, at wire.Location, most int64) ([]byte, wire.Entry, error) {
	if err := o.check(ctx, at); err != nil {
		return nil, wire.Entry{}, err
	}
	return o.files.Whole(ctx, at, most)
}

// SHA256 implements queue.Files.
func (o *ownFiles) SHA256(ctx context.Context, at wire.Location, seen wire.Entry) (string, error) {
	if err := o.check(ctx, at); err != nil {
		return "", err
	}
	return o.files.SHA256(ctx, at, seen)
}

// Space implements volume.Files.
func (o *ownFiles) Space(ctx context.Context, at wire.Location) (wire.Space, error) {
	if err := o.outside(ctx, at.Connection, at.Path); err != nil {
		return wire.Space{}, err
	}
	return o.files.Space(ctx, at)
}

// Room implements volume.Files.
func (o *ownFiles) Room(at wire.Location) volume.Room { return o.files.Room(at) }

// check returns bad_request for a path that leads to a place of the engine. Then the queue skips
// what is there, with this text as the reason.
func (o *ownFiles) check(ctx context.Context, at wire.Location) error {
	return o.onDisk(ctx, at.Connection, []string{at.Path}, func(_ context.Context, now *places, names []string) error {
		return now.mayUse(names[0])
	})
}

// refused returns why a transfer can certainly not take one of these paths away or, with into, not use
// it as its target. If nobody can say so yet, it returns nil, because every step asks again. The field
// is that of the request with the paths. ctx ends with the patience for the whole request.
func (o *ownFiles) refused(ctx context.Context, field, connection string, paths []string, into bool) error {
	if ctx.Err() != nil { // one more question would only be one more that hangs
		return nil
	}
	may := (*places).mayLeave
	if into {
		may = (*places).mayUse
	}
	var reason error
	err := o.onDisk(ctx, connection, paths, func(_ context.Context, now *places, names []string) error {
		for _, name := range names {
			if e, ok := errors.AsType[*wire.Error](may(now, name)); ok {
				reason = e.WithField(field)
				break
			}
		}
		return nil
	})
	if e, ok := errors.AsType[inVolume](err); ok {
		return e.err.WithField(field)
	}
	if err != nil { // the function can still be running, so reason cannot be read
		return nil
	}
	return reason
}

// onDisk calls fn with the full names of paths of a connection and with the places as they are now. It
// does nothing for a connection that does not lead to the local disk. If one of the paths is in a volume, the error is inVolume.
func (o *ownFiles) onDisk(ctx context.Context, connection string, paths []string, fn func(ctx context.Context, now *places, names []string) error) error {
	if below, isRead := o.readBelow(connection, paths...); isRead {
		for _, at := range below {
			if err := o.onDisk(ctx, at.Connection, []string{at.Path}, fn); err != nil {
				return err
			}
		}
		return nil
	}
	found := make(chan error, 1)
	err := o.named(ctx, connection, paths, func(ctx context.Context, names []string) error {
		if err := o.shown.has(names); err != nil {
			found <- err
			return nil
		}
		now, err := o.look()
		if err != nil {
			return err
		}
		return fn(ctx, now, names)
	})
	select {
	case refused := <-found:
		return refused
	default:
		return err
	}
}

// mayRead is check for files that rclone has found below a union, a chunker or a compress, see rcl.Runtime. The key file, for example, can
// look like a part of another file, and no path that check gets says so.
func (o *ownFiles) mayRead(files []string) error {
	if err := o.shown.has(files); err != nil {
		return err
	}
	now, err := o.look()
	if err != nil {
		return err
	}
	for _, name := range files {
		if err := now.mayUse(name); err != nil {
			return err
		}
	}
	return nil
}

// mayName is check for a file that an option of a connection names, see rcl.Runtime.
func (o *ownFiles) mayName(file string) error {
	// On Unix the parent of a link's target can differ from the parent of the
	// link. Keep ".." until follow has seen the link, just as os.Open does.
	if filepath.Separator == '\\' {
		absolute, err := filepath.Abs(file)
		if err != nil {
			return err
		}
		file = absolute
	} else if !filepath.IsAbs(file) {
		here, err := os.Getwd()
		if err != nil {
			return err
		}
		file = here + "/" + file
	}
	now, err := o.look()
	if err != nil {
		return err
	}
	own, err := now.ownAt(file)
	if err == nil && own != "" {
		err = wire.Errorf(wire.CodeBadRequest, "%q belongs to filebridge itself, which keeps its own files out of every connection", asWritten(own))
	}
	return err
}

// leads is a place without the links on the way to it, and until when that counts. As long as the disk has not answered, it has no end.
type leads struct {
	to    wire.Location
	until time.Time
}

// withoutLinks returns a place on this computer as it is in the built-in connection, without the links on the way, and on Windows without short
// names. A place at a server stays as it is, and so does one of which nobody can say that now.
//
// Every step asks for the folders of all connections, so a network drive whose server is off would hold up copies that have nothing to do
// with it. So nobody asks a second time before the disk has answered, also not for something below, and after a slow answer not for a minute.
// The question that is still open uses no connection, or the engine would wait for it when it stops.
func (o *ownFiles) withoutLinks(ctx context.Context, at wire.Location) wire.Location {
	if known, ok := o.slow.Load(at); ok && time.Now().Before(known.(leads).until) {
		return known.(leads).to
	}
	for folder, isAbove := at, true; isAbove; folder, isAbove = folderAbove(folder), folder.Path != "" {
		if known, ok := o.slow.Load(folder); ok && known.(leads).until.IsZero() {
			return at
		}
	}
	named := make(chan string, 1) // after an error, the function can still be running
	err := o.named(ctx, at.Connection, []string{at.Path}, func(_ context.Context, names []string) error {
		named <- names[0]
		return nil
	})
	if err != nil || len(named) == 0 {
		return at
	}
	name, answer := <-named, make(chan wire.Location, 1)
	begun, isAsking := time.Now(), atomic.Bool{}
	isAsking.Store(true)
	go func() {
		to := at
		defer func() {
			isAsking.Store(false)
			if now := time.Now(); now.Sub(begun) > time.Second {
				o.slow.Store(at, leads{to, now.Add(time.Minute)})
			} else {
				o.slow.Delete(at)
			}
			answer <- to
		}()
		if behind := o.shown.behind(); behind != nil {
			if _, _, isShown := behind(name); isShown {
				return
			}
		}
		here, rest := follow(name, func(fs.FileInfo) {})
		ways := []string{here}
		if names.HasDrives { // where a folder on the way can have a second name for old programs, as in C:/Users/ANNAMA~1
			if long, err := names.RealPath(here); err == nil {
				ways = []string{long, names.WithLongNames(here, long)}
			}
		}
		for _, way := range ways {
			if real, ok := o.runtime.FromDisk(filepath.Join(way, rest)); ok { // or a drive stands for a shared folder, and then it is only on that one
				to = real
				return
			}
		}
	}()
	select {
	case to := <-answer:
		return to
	case <-ctx.Done():
	}
	o.slow.Store(at, leads{to: at})
	if !isAsking.Load() { // it has answered just now, and nobody else takes this away
		o.slow.Delete(at)
	}
	return at
}

// readBelow returns where some paths of a union, a chunker or a compress are in the connections on which it is built. rclone opens these with
// everything below them, so no lens has turned the paths. isRead is false for all other connections.
func (o *ownFiles) readBelow(connection string, paths ...string) (below []wire.Location, isRead bool) {
	if connection == wire.LocalID || connection == wire.SpoolID {
		return nil, false
	}
	c, err := o.store.Connection(connection)
	if err != nil || !policy.IsReadOnly(c.Type) || len(c.BuildsOn) == 0 {
		return nil, false
	}
	for _, path := range paths {
		place := wire.Location{Connection: connection, Path: path}
		// For a file in a chunker or a compress, the first is only the folder with its parts, and the second is the file itself.
		for _, at := range slices.Concat(o.runtime.Lenses().Covers(place, ""), o.runtime.Lenses().Covers(place, wire.Folder)) {
			if at.Connection != connection && !slices.Contains(below, at) { // or the store was locked a moment ago
				below = append(below, at)
			}
		}
	}
	return below, true
}

// named calls fn with the full names of paths of a connection on this computer, and not at all for other connections. Nobody has asked
// the system about these names yet.
func (o *ownFiles) named(ctx context.Context, connection string, paths []string, fn func(ctx context.Context, names []string) error) error {
	if connection != wire.LocalID {
		// Not with an open backend: to use one without asking its server would look like an answer.
		c, err := o.store.Connection(connection)
		if err != nil {
			return err
		}
		if lens.IsLens(c) { // its files can be on this disk
			return wire.Errorf(wire.CodeInternal, "nobody has asked where the files of %q are, which is built on another connection", c.Label)
		}
		if c.Type != "local" {
			return nil
		}
	}
	places := make([]rcl.Place, len(paths))
	ids := make([]string, len(paths)) // the same one for all, except on Windows
	for i, path := range paths {
		var err error
		if places[i], err = o.runtime.OnDrive(wire.Location{Connection: connection, Path: path}); err != nil {
			return err
		}
		if places[i].IsList() {
			if len(paths) == 1 {
				return nil // no disk has that, so nothing of the engine is there
			}
			return errBesideDrives()
		}
		ids[i] = places[i].Connection
	}
	open := slices.Compact(slices.Sorted(slices.Values(ids)))
	if o.runtime.HasDrives() && connection == wire.LocalID {
		open = nil // rclone looks at a drive when it opens it, and this one can show a volume
	}
	return o.runtime.Use(ctx, open, func(ctx context.Context, b []*rcl.Backend) error {
		names := make([]string, len(paths))
		for i, place := range places {
			var err error
			if len(open) == 0 {
				names[i], err = o.runtime.OnDisk(place)
			} else {
				names[i], err = b[slices.Index(open, ids[i])].OnDisk(place.Path)
			}
			if err != nil {
				return err
			}
		}
		return fn(ctx, names)
	})
}

// places is what the disk has at one moment.
type places struct {
	own  []place
	ways []way
	// steps are those of all ways, see needed.
	steps []step
	shown *shown
}

// way is the path to something that has to be found again: a place, or the home folder.
type way struct {
	path string
	to   string // for the user
}

// place is a folder or a file that belongs to the engine.
type place struct {
	path string
	// now is what is there, and first what was there when the engine has seen it for the first time. A
	// place at which there has never been anything does not count.
	now, first fs.FileInfo
	// gone is where the place was, without links, if there is nothing now.
	gone string
}

// step is a folder, a file or a link on a way, or what is at its end.
type step struct {
	info fs.FileInfo // not embedded: os.SameFile takes no other type for it, and says nothing
	to   string      // as in way
}

// homeFolder is way.to of the only one that does not lead to the engine.
const homeFolder = "your home folder"

func placeAt(path string) (place, error) {
	info, err := os.Stat(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return place{}, err
	}
	return place{path: path, now: info}, nil // info is nil after an error
}

// is does not go by name: the same folder can have several.
func (p place) is(here fs.FileInfo) bool {
	if p.now != nil && os.SameFile(here, p.now) {
		return true
	}
	// A file system gives the number of a deleted file to the next one, see also ownFiles.held.
	return p.first != nil && os.SameFile(here, p.first) &&
		(here.IsDir() || here.Size() == p.first.Size() && here.ModTime().Equal(p.first.ModTime()))
}

// close is for the end of the engine. On Windows, nobody can delete or rename a folder that is open.
func (o *ownFiles) close() {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, folder := range o.held {
		_ = folder.Close()
	}
	o.held = nil
}

// look finds the places. It also remembers those that it sees for the first time, such as a key file
// that appears later.
func (o *ownFiles) look() (*places, error) {
	now := &places{shown: o.shown}
	if o.home != "" { // first, because most people know it better than the places
		now.ways = append(now.ways, way{o.home, homeFolder})
	}
	for _, path := range o.places() {
		if path == "" {
			continue
		}
		p, err := placeAt(path)
		if err != nil {
			return nil, err
		}
		p.first = o.remember(path, p.now)
		if p.now == nil && p.first != nil {
			here, rest := follow(path, func(fs.FileInfo) {})
			p.gone = filepath.Join(here, rest)
		}
		now.own = append(now.own, p)
		now.ways = append(now.ways, way{path, fmt.Sprintf("%q, which belongs to the engine of filebridge itself", asWritten(path))})
	}
	return now, nil
}

// remember returns what a place was when it was first seen, which can be now.
func (o *ownFiles) remember(path string, now fs.FileInfo) (first fs.FileInfo) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.first[path] != nil || now == nil {
		return o.first[path]
	}
	if now.IsDir() {
		if folder, err := os.Open(path); err == nil {
			o.held = append(o.held, folder)
			if info, err := folder.Stat(); err == nil {
				now = info // that of the open one, whatever has the path by now
			}
		}
	}
	_ = os.SameFile(now, now) // Windows looks up the number of a file only now, and later another one can have the path
	o.first[path] = now
	return now
}

// needed returns every step of the ways, also of those that lead to the same ends elsewhere.
func (p *places) needed() []step {
	if p.steps == nil {
		disks := mounts()
		for _, way := range p.ways {
			pass := func(info fs.FileInfo) { p.steps = append(p.steps, step{info, way.to}) }
			here, _ := follow(way.path, pass)
			for _, other := range otherPaths(disks, here) {
				follow(other, pass)
			}
		}
	}
	return p.steps
}

// needs says for the user what would be lost with something, or "" if that is nothing.
func (p *places) needs(here fs.FileInfo) string {
	for _, step := range p.needed() {
		if os.SameFile(here, step.info) {
			return step.to
		}
	}
	if i := slices.IndexFunc(p.own, func(one place) bool { return one.is(here) }); i >= 0 {
		return fmt.Sprintf("what was at %q and belongs to the engine of filebridge itself", asWritten(p.own[i].path))
	}
	return ""
}

// mayUse refuses a path that leads to a place of the engine or to something in it. It follows links. A
// folder above a place is fine: the home folder is one, and people list it and put things there.
func (p *places) mayUse(name string) error {
	own, err := p.ownAt(name)
	if err == nil && own != "" {
		err = wire.Errorf(wire.CodeBadRequest, "%q belongs to the engine of filebridge itself; nothing is copied, moved or deleted there", asWritten(own))
	}
	return err
}

// ownAt returns the place of the engine to which a path leads, or "".
func (p *places) ownAt(name string) (own string, err error) {
	if err := meansWhatItSays(name); err != nil {
		return "", err
	}
	here, rest := follow(name, func(fs.FileInfo) {})
	if own, err = placeAbove(here, p.own); err != nil {
		return "", err
	}
	// What gets the name of a place that is gone would be the place of the next engine.
	real := filepath.Join(here, rest)
	for _, place := range p.own {
		if place.gone != "" && (isWithin(real, place.gone) || rest != "" && isWithin(place.gone, real)) {
			own = place.path
		}
	}
	return own, nil
}

// meansWhatItSays refuses a path at which the system finds something else than follow does, or something
// that nobody can go up from. What the places of the engine are called says nothing there. On Linux,
// /proc/<pid>/root leads into the world of another program, in which every folder can have another path.
// macOS knows paths that are no folders, such as /.vol/<disk>/<number>.
func meansWhatItSays(name string) error {
	// Somebody can move what a link leads to between the two looks, so once is not enough to say that they differ.
	for range 50 {
		// What does not exist yet will be in the folder above it.
		found, err := os.Stat(name)
		for above := filepath.Dir(name); err != nil && above != name; above = filepath.Dir(name) {
			name = above
			found, err = os.Stat(name)
		}
		if err != nil {
			return err
		}
		if here, rest := follow(name, func(fs.FileInfo) {}); rest == "" && !strings.HasPrefix(here, "/.vol/") {
			if info, err := os.Stat(here); err == nil && os.SameFile(info, found) {
				return nil
			}
		}
	}
	return wire.Errorf(wire.CodeBadRequest, "%q leads to another place than it says; nothing is copied, moved or deleted there", asWritten(name))
}

// mayLeave refuses what mayUse refuses, and everything that is needed to find a place of the engine or
// the home folder. A link that is not needed can go, because it is moved as a link.
func (p *places) mayLeave(name string) error {
	if err := p.mayUse(name); err != nil {
		return err
	}
	info, err := os.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if lost := p.needs(info); lost != "" {
		return wire.Errorf(wire.CodeBadRequest, "%q cannot be moved or deleted: it is, or leads to, %s", asWritten(name), lost)
	}
	if info.IsDir() { // a link is moved as a link
		// A volume would go along, into the trash and to whoever empties that.
		here, _ := follow(name, func(fs.FileInfo) {})
		if v, ok := p.shown.holds(here); ok && v.State == wire.VolumeOff {
			return wire.Errorf(wire.CodeBadRequest, "%q cannot be moved or deleted: the folder of “%s” is in it, and is closed. Remove “%s” from the list of folders first.", name, v.Name, v.Name)
		} else if ok {
			return wire.Errorf(wire.CodeBadRequest, "%q cannot be moved or deleted while “%s” is shown in it; unmount that first", name, v.Name)
		}
	}
	return nil
}

// mayErase refuses what mayLeave refuses, and a folder that has something like that anywhere in it. The ways do
// not always show it: another program can have moved a place there while the engine runs, and a folder of a
// server can be mounted twice without a sign of that.
func (p *places) mayErase(ctx context.Context, name string) error {
	if err := p.mayLeave(name); err != nil {
		return err
	}
	return filepath.WalkDir(name, func(path string, _ fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rcl.Progress(ctx)
		closed := path
		here, lookErr := os.Lstat(path)
		if lookErr != nil {
			closed, err = filepath.Dir(path), lookErr
		}
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil
		case errors.Is(err, fs.ErrPermission) && isOfOthers(closed):
			return nil // an erase cannot look into it either, so it leaves what is in there
		case err != nil:
			return wire.Errorf(wire.CodeBadRequest, "%q cannot be deleted, because nobody can say whether something that filebridge needs is in it: %w", asWritten(name), err)
		}
		if lost := p.needs(here); lost != "" {
			return wire.Errorf(wire.CodeBadRequest, "%q cannot be deleted: %q in it is, or leads to, %s", asWritten(name), asWritten(path), lost)
		}
		return nil
	})
}

// follow goes to a path, through every link on the way, and shows pass everything that it meets: the
// folders and the links, and at the end what has the path. here is how far it gets, without links, and
// rest is what is missing there.
func follow(path string, pass func(fs.FileInfo)) (here, rest string) {
	const mostLinks = 255 // as in the standard library
	begin := func(path string) (root string, names []string) {
		volume := filepath.VolumeName(path)
		return volume + string(filepath.Separator), strings.Split(filepath.ToSlash(path[len(volume):]), "/")
	}
	here, names := begin(path)
	for links := 0; len(names) > 0; names = names[1:] {
		switch names[0] {
		case "", ".":
			continue
		case "..":
			here = filepath.Dir(here)
			continue
		}
		next := filepath.Join(here, names[0])
		info, err := os.Lstat(next)
		if err != nil {
			break
		}
		pass(info)
		target, err := "", error(nil)
		switch mode := info.Mode(); {
		case mode&fs.ModeSymlink != 0:
			target, err = os.Readlink(next)
		case mode&fs.ModeIrregular != 0: // on Windows, this can be a junction, which leads to another folder as a link does
			target, _ = os.Readlink(next)
		}
		if err == nil && target == "" {
			here = next
			continue
		}
		if links++; err != nil || links > mostLinks {
			break
		}
		root, way := begin(target)
		switch {
		case filepath.IsAbs(target):
			here = root
		case os.IsPathSeparator(target[0]): // on Windows, a link can say \Data for a folder on its own drive, and that is not absolute
			here = filepath.VolumeName(here) + string(filepath.Separator)
		}
		names = append(append([]string{""}, way...), names[1:]...) // the loop takes the first one away
	}
	return here, filepath.Join(names...)
}

// asWritten is a full path of this computer as people write it, in a text of the engine.
func asWritten(path string) string { return filepath.ToSlash(names.Usual(path)) }

// isWithin reports whether a path is a folder or something in it. Both must be without links. It is
// about folders that are gone, so nobody can say whether their disk ignores case.
func isWithin(path, folder string) bool {
	const separator = string(filepath.Separator)
	path, folder = names.Usual(path), names.Usual(folder)
	path, folder = strings.TrimSuffix(path, separator)+separator, strings.TrimSuffix(folder, separator)+separator
	return len(path) >= len(folder) && strings.EqualFold(path[:len(folder)], folder)
}

// placeAbove returns the first of the places that is the file or folder path or a folder above it, or
// "". The path must exist and not contain links.
func placeAbove(path string, places []place) (string, error) {
	for {
		here, err := os.Stat(path)
		if err != nil {
			return "", err
		}
		if i := slices.IndexFunc(places, func(p place) bool { return p.is(here) }); i >= 0 {
			return places[i].path, nil
		}
		if path == filepath.Dir(path) {
			return "", nil
		}
		path = filepath.Dir(path)
	}
}
