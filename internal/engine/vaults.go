package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/vaults"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// inVaults has the vaults of Cryptomator in front of the backends, as onDrives has the drives. For whoever asks here, a vault is a server like any
// other. It finds out where something is in the connection below, and asks for that through through, so the vault can be in an encrypted folder or in
// another vault, and the places of the engine stay out of reach. See docs/design/cryptomator.md.
//
// What changes something in a vault is several steps at the connection below, and vaults.Table has them. They get there through writing, the only way to
// the folder of a vault that is open for a change. Where the server cannot give a folder another name, as an object store, nothing is changed at all: see
// readsOnly.
type inVaults struct {
	files  disks // not embedded, so that a new method does not get past the vaults unseen
	table  *vaults.Table
	store  store.Store
	around *through // set once it is there; whatever is below a vault goes through it
	heads  heads
	// No edit can begin between the check for local copies and the lock of a vault.
	opening sync.RWMutex
}

var _ disks = (*inVaults)(nil)

func withVaults(files disks, s store.Store) *inVaults {
	v := &inVaults{files: files, store: s}
	v.table = vaults.New(s, belowVaults{v})
	v.table.To = func(vault string) vaults.Writes { return writing{v, vault} }
	return v
}

// insideVault is the key in a context for the id of the vault whose steps make a call.
type insideVault struct{}

// inside returns the ids of the vaults whose own steps make a call. Only these may change something in their folders.
func inside(ctx context.Context) []string {
	if id, is := ctx.Value(insideVault{}).(string); is {
		return []string{id}
	}
	return nil
}

// writing is how the steps of one vault change something in its folder. Everything goes through through, as for everybody.
type writing struct {
	v     *inVaults
	vault string
}

var _ vaults.Writes = writing{}

func (w writing) to(ctx context.Context) context.Context {
	return context.WithValue(ctx, insideVault{}, w.vault)
}

func (w writing) MakeFolder(ctx context.Context, at wire.Location) error {
	return w.v.around.MakeFolder(w.to(ctx), at)
}

func (w writing) NewFile(ctx context.Context, at wire.Location, content []byte) (wire.Entry, error) {
	return w.v.around.NewFile(w.to(ctx), at, content)
}

func (w writing) Move(ctx context.Context, m queue.Move) error { return w.v.around.Move(w.to(ctx), m) }

func (w writing) CanMove(ctx context.Context, at wire.Location, kind wire.EntryKind) error {
	return w.v.around.CanMove(w.to(ctx), at, kind)
}

func (w writing) TrashFolder(ctx context.Context, folder wire.Location, operation string) (string, error) {
	return w.v.around.TrashFolder(w.to(ctx), folder, operation)
}

func (w writing) Tidy(ctx context.Context, at wire.Location) { w.v.around.Tidy(w.to(ctx), at) }

func (w writing) Erase(ctx context.Context, e queue.Erase, on queue.Erasing) error {
	return w.v.around.Erase(w.to(ctx), e, on)
}

func (w writing) Mark(ctx context.Context, u queue.Upload) error {
	return w.v.around.Mark(w.to(ctx), u)
}

func (w writing) TimeStep(ctx context.Context, marker queue.Upload) (time.Duration, error) {
	return w.v.around.TimeStep(w.to(ctx), marker)
}

func (w writing) Upload(ctx context.Context, u queue.Upload, progress func(queue.Progress)) (queue.Receipt, error) {
	return w.v.around.Upload(w.to(ctx), u, progress)
}

func (w writing) Commit(ctx context.Context, u queue.Upload, r queue.Receipt) error {
	return w.v.around.Commit(w.to(ctx), u, r)
}

func (w writing) Replace(ctx context.Context, u queue.Upload, r queue.Receipt, old queue.Old) (queue.Kept, error) {
	return w.v.around.Replace(w.to(ctx), u, r, old)
}

func (w writing) Discard(ctx context.Context, u queue.Upload) error {
	return w.v.around.Discard(w.to(ctx), u)
}

func (w writing) SetTime(ctx context.Context, at wire.Location, seen wire.Entry, to time.Time) (before, now wire.Entry, err error) {
	return w.v.around.SetTime(w.to(ctx), at, seen, to)
}

// belowVaults is how a vault reads what the connection below has.
type belowVaults struct{ v *inVaults }

func (b belowVaults) IsLink(ctx context.Context, at wire.Location) (bool, error) {
	return b.v.around.IsLink(ctx, at, "")
}

func (b belowVaults) List(ctx context.Context, at wire.Location) (wire.Listing, error) {
	return b.v.around.List(ctx, at)
}

func (b belowVaults) Look(ctx context.Context, at wire.Location) (wire.Entry, error) {
	return b.v.around.Look(ctx, at)
}

func (b belowVaults) Whole(ctx context.Context, at wire.Location, most int64) ([]byte, wire.Entry, error) {
	content, now, err := b.v.around.Whole(ctx, at, most)
	if errors.Is(err, volume.ErrTooLarge) {
		err = wire.Errorf(wire.CodeRemoteError, "“%s” is damaged, or was changed on the server: it is much too large", at.Path)
	}
	return content, now, err
}

// Small implements vaults.Below.
func (b belowVaults) Small(ctx context.Context, connection string, paths []string, most int64) ([][]byte, error) {
	return b.v.around.small(ctx, connection, paths, most)
}

// AtOnce leaves the transfers what an option of the connection allows.
func (b belowVaults) AtOnce(at wire.Location) int {
	room := b.v.around.Room(at)
	if room.IsLimited {
		return 1
	}
	return max(room.Streams, room.Lists)
}

// isVault reports whether a place is in a vault. If nobody can say it, whoever uses the connection gets the error.
func (v *inVaults) isVault(at wire.Location) bool {
	_, is := v.vault(at.Connection)
	return is
}

func (v *inVaults) vault(id string) (store.Connection, bool) {
	if id == wire.LocalID || id == wire.SpoolID || strings.HasPrefix(id, wire.LocalID+"/") {
		return store.Connection{}, false
	}
	c, err := v.store.Connection(id)
	return c, err == nil && vaults.Is(c)
}

// base returns the folder in which a vault is.
func (v *inVaults) base(at wire.Location) (folder wire.Location, isVault bool) {
	c, is := v.vault(at.Connection)
	if !is {
		return at, false
	}
	return wire.Location{Connection: c.BuildsOn[0].Connection, Path: c.BuildsOn[0].Path}, true
}

// readsOnly is the answer to every call that would change something in a vault at a server where nobody has thought through how. Nothing has happened
// then. nil: it can be changed.
func (v *inVaults) readsOnly(at wire.Location) error {
	c, _ := v.vault(at.Connection)
	if v.canRename(at) {
		return nil
	}
	return &queue.Refused{Err: errVaultReads(c.Label), Lasting: true}
}

// canRename reports whether the server of a vault gives a file and a folder another name with one request. Every change in a vault is made of such
// requests: without them, a folder would be there twice for a moment, and whoever tidies up would delete both.
//
// A vault in another one stays as it is too: its trash would be in the outer one, as a folder of that.
func (v *inVaults) canRename(at wire.Location) bool {
	passes := v.around.Depends(at)
	for _, id := range passes[1:] {
		if _, isVault := v.vault(id); isVault && id != at.Connection {
			return false
		}
	}
	id := passes[len(passes)-1]
	if id == wire.LocalID || strings.HasPrefix(id, wire.LocalID+"/") {
		return true
	}
	c, err := v.store.Connection(id)
	return err == nil && slices.Contains([]string{"local", "sftp", "ftp", "smb", "webdav"}, c.Type)
}

// newVaultLimit checks the base before there is a vault connection. An encrypted parent may have room for only 143 characters.
func (v *inVaults) newVaultLimit(ctx context.Context, at wire.Location) (int, error) {
	if v.isVault(at) || !v.canRename(at) {
		return 0, wire.Errorf(wire.CodeCannotWrite, "a new vault needs a local folder or a server that can rename files and folders. Choose a place outside any other vault").WithField("builds_on")
	}
	if err := v.around.readOnly(at); err != nil {
		return 0, err
	}
	p, err := v.around.Below(ctx, at, wire.Folder)
	if err != nil {
		return 0, err
	}
	if p.Parts != nil {
		return 0, wire.Errorf(wire.CodeCannotWrite, "choose a folder in one of the parts of this connection").WithField("builds_on")
	}
	_, longest := p.Names()
	switch {
	case longest == 0 || longest >= 220:
		return 0, nil
	case longest < 32:
		return 0, wire.Errorf(wire.CodeCannotWrite, "the server cannot store the file names of a vault in this folder").WithField("builds_on")
	}
	return min(140, longest), nil
}

func errVaultReads(label string) *wire.Error {
	return wire.Errorf(wire.CodeCannotWrite, "filebridge only reads in “%s”: it does not write into a vault of Cryptomator in an object store or in another vault yet. You can copy out of it. To change something in it, use the app of Cryptomator.", label)
}

// entryOf is Stat, Look and Detail.
func (v *inVaults) entryOf(ctx context.Context, at wire.Location, look func(context.Context, wire.Location) (wire.Entry, error)) (wire.Entry, error) {
	_, e, err := v.table.Look(ctx, at, look)
	return e, err
}

// Stat implements queue.Files.
func (v *inVaults) Stat(ctx context.Context, at wire.Location) (wire.Entry, error) {
	if !v.isVault(at) {
		return v.files.Stat(ctx, at)
	}
	return v.entryOf(ctx, at, v.around.Stat)
}

// Look implements queue.Files.
func (v *inVaults) Look(ctx context.Context, at wire.Location) (wire.Entry, error) {
	if !v.isVault(at) {
		return v.files.Look(ctx, at)
	}
	return v.entryOf(ctx, at, v.around.Look)
}

// Detail implements queue.Files.
func (v *inVaults) Detail(ctx context.Context, at wire.Location) (wire.Entry, error) {
	if !v.isVault(at) {
		return v.files.Detail(ctx, at)
	}
	return v.entryOf(ctx, at, v.around.Detail)
}

// List implements queue.Files.
func (v *inVaults) List(ctx context.Context, at wire.Location) (wire.Listing, error) {
	if !v.isVault(at) {
		return v.files.List(ctx, at)
	}
	return v.table.List(ctx, at)
}

// Folder implements queue.Files.
func (v *inVaults) Folder(ctx context.Context, at wire.Location) (mount string, err error) {
	if !v.isVault(at) {
		return v.files.Folder(ctx, at)
	}
	place, err := v.table.Folder(ctx, at)
	if err != nil {
		return "", err
	}
	mount, err = v.around.Folder(ctx, place.Location)
	return mount, place.Missing(ctx, err)
}

// HasFolder implements queue.Files. Also in an object store, a folder of a vault is there only if something says so.
func (v *inVaults) HasFolder(ctx context.Context, at wire.Location) (bool, error) {
	if !v.isVault(at) {
		return v.files.HasFolder(ctx, at)
	}
	return false, errors.ErrUnsupported
}

// Has implements queue.Files.
func (v *inVaults) Has(ctx context.Context, at wire.Location) (bool, error) {
	if !v.isVault(at) {
		return v.files.Has(ctx, at)
	}
	_, err := v.entryOf(ctx, at, v.around.Look)
	if err != nil && wire.CodeOf(err) == wire.CodePathNotFound {
		return false, nil
	}
	return err == nil, err
}

// MakeFolder implements queue.Files.
func (v *inVaults) MakeFolder(ctx context.Context, at wire.Location) error {
	if v.isVault(at) {
		if err := v.readsOnly(at); err != nil {
			return err
		}
		return v.table.MakeFolder(ctx, at)
	}
	return v.files.MakeFolder(ctx, at)
}

// NewFile implements queue.Files.
func (v *inVaults) NewFile(ctx context.Context, at wire.Location, content []byte) (wire.Entry, error) {
	if v.isVault(at) {
		if err := v.readsOnly(at); err != nil {
			return wire.Entry{}, err
		}
		return v.table.NewFile(ctx, at, content)
	}
	return v.files.NewFile(ctx, at, content)
}

// Mark implements queue.Files.
func (v *inVaults) Mark(ctx context.Context, u queue.Upload) error {
	if v.isVault(u.Target) {
		if err := v.readsOnly(u.Target); err != nil {
			return err
		}
		return v.table.Mark(ctx, u)
	}
	return v.files.Mark(ctx, u)
}

// Names implements queue.Files. The names at the server say nothing about those in the vault, so two that differ only in case are two.
func (v *inVaults) Names(ctx context.Context, at wire.Location) (queue.Names, error) {
	base, is := v.base(at)
	if !is {
		return v.files.Names(ctx, at)
	}
	_, err := v.around.Names(ctx, base)
	return queue.Names{Longest: volume.LongestName, ListsLinks: true}, err
}

// IsLocal implements queue.Files.
func (v *inVaults) IsLocal(at wire.Location) bool {
	if base, is := v.base(at); is {
		return v.around.IsLocal(base)
	}
	return v.files.IsLocal(at)
}

// fromVault turns an upload whose source is in a vault, or in a vault in a vault, into one from the server that has it. from is what the user knows.
func (v *inVaults) fromVault(ctx context.Context, u queue.Upload, why *failure) (turned queue.Upload, from []vaults.Thing, err error) {
	for v.isVault(u.Source) {
		file, err := v.table.File(ctx, u.Source)
		if err != nil {
			return u, from, err
		}
		if u.Seen.Size == nil {
			return u, from, wire.Errorf(wire.CodeRemoteError, "“%s” is damaged: no file of a vault has the size that it has on the server", u.Source.Path)
		}
		below, err := v.around.Below(ctx, file.Location, wire.File)
		if err == nil {
			err = v.around.own.check(ctx, below.Location)
		}
		if err != nil {
			return u, from, file.Error(err)
		}
		from = append(from, file)
		stored, before := file.Seen(u.Seen), u.Turn
		size := *stored.Size
		turn := &queue.Turn{
			Open: func(in io.Reader) (io.Reader, error) {
				in, err := below.Open(in)
				if err == nil {
					in, err = openVaulted(file, in, size)
				}
				if err == nil && before != nil && before.Open != nil {
					in, err = before.Open(in)
				}
				return &opened{in, why}, why.notes(err)
			},
			Size: func(stored int64) (int64, error) {
				plain, err := below.Plain(stored)
				if err == nil {
					plain, err = file.Plain(plain)
				}
				if err == nil && before != nil {
					plain, err = before.Size(plain)
				}
				return plain, err
			},
		}
		if before != nil {
			turn.NewSeal, turn.Head = before.NewSeal, before.Head
		}
		u.Turn, u.Source, u.Seen = turn, below.Location, *below.Turned(&stored)
	}
	return u, from, nil
}

// openVaulted returns the plain content of a whole file of a vault, whose stored bytes are in in. Each part comes only once its tag was right.
func openVaulted(file vaults.Thing, in io.Reader, size int64) (io.Reader, error) {
	begin := make([]byte, min(file.Head(), size))
	if _, err := io.ReadFull(in, begin); err != nil {
		return nil, err
	}
	content, err := file.Content(begin, size)
	if err != nil {
		return nil, err
	}
	return explained{content.Reader(in, 0), file}, nil
}

// explained is a reader whose errors have the name that the user knows.
type explained struct {
	io.Reader
	file vaults.Thing
}

func (e explained) Read(p []byte) (int, error) {
	n, err := e.Reader.Read(p)
	return n, e.file.Explained(err)
}

// Upload implements queue.Files. The source can be in a vault. The proof is about what was read out of it, as for every other source.
func (v *inVaults) Upload(ctx context.Context, u queue.Upload, progress func(queue.Progress)) (queue.Receipt, error) {
	if v.isVault(u.Target) { // the source comes afterwards: the steps ask through for the rest
		if err := v.readsOnly(u.Target); err != nil {
			return queue.Receipt{}, err
		}
		return v.table.Upload(ctx, u, progress)
	}
	if !v.isVault(u.Source) {
		return v.files.Upload(ctx, u, progress)
	}
	source, why := u.Source, &failure{}
	turned, from, err := v.fromVault(ctx, u, why)
	if err != nil {
		if wire.CodeOf(err) == wire.CodeLocked || wire.CodeOf(err) == wire.CodeWrongVault {
			return queue.Receipt{}, asRefused(v.around.blame(source, err))
		}
		return queue.Receipt{}, asRefused(err)
	}
	r, err := v.files.Upload(ctx, turned, progress)
	switch {
	case err == nil:
		return r, nil
	case why.err() != nil: // whatever the target has made of it
		// Without the name of the vault, the queue would ask both servers, find that they work, and take one of them for locked.
		return queue.Receipt{}, v.around.blame(source, why.err())
	}
	for _, file := range from {
		err = file.Error(err)
	}
	return queue.Receipt{}, err
}

// Commit implements queue.Files. The source has done its part by then.
func (v *inVaults) Commit(ctx context.Context, u queue.Upload, r queue.Receipt) error {
	if v.isVault(u.Target) {
		if err := v.readsOnly(u.Target); err != nil {
			return err
		}
		return v.table.Commit(ctx, u, r)
	}
	return v.files.Commit(ctx, u, r)
}

// Replace implements queue.Files.
func (v *inVaults) Replace(ctx context.Context, u queue.Upload, r queue.Receipt, old queue.Old) (queue.Kept, error) {
	if v.isVault(u.Target) {
		if err := v.readsOnly(u.Target); err != nil {
			return queue.Kept{}, err
		}
		return v.table.Replace(ctx, u, r, old)
	}
	return v.files.Replace(ctx, u, r, old)
}

// TimeStep implements queue.Files.
func (v *inVaults) TimeStep(ctx context.Context, marker queue.Upload) (time.Duration, error) {
	if v.isVault(marker.Target) {
		marked, err := v.table.Stepped(ctx, marker)
		if err != nil {
			return 0, err
		}
		return v.around.TimeStep(ctx, marked)
	}
	return v.files.TimeStep(ctx, marker)
}

// Discard implements queue.Files. If it has to know whether the source is there, it asks here.
func (v *inVaults) Discard(ctx context.Context, u queue.Upload) error {
	if v.isVault(u.Target) {
		if !v.canRename(u.Target) { // nothing of ours is there
			return nil
		}
		return v.table.Discard(ctx, u)
	}
	if v.isVault(u.Source) {
		if turned, _, err := v.fromVault(ctx, queue.Upload{Source: u.Source, Seen: wire.Entry{Size: new(int64)}}, &failure{}); err == nil {
			u.Source = turned.Source
		}
	}
	return v.files.Discard(ctx, u)
}

// SHA256 implements queue.Files. It is the hash of the plain content.
func (v *inVaults) SHA256(ctx context.Context, at wire.Location, seen wire.Entry) (string, error) {
	if !v.isVault(at) {
		return v.files.SHA256(ctx, at, seen)
	}
	hasher := sha256.New()
	err := v.Read(ctx, at, seen, func(content io.Reader) error {
		_, err := io.Copy(hasher, content)
		return err
	})
	if errors.Is(err, lens.ErrDamaged) {
		err = queue.Unreadable{Err: err}
	}
	if err != nil {
		return "", err // the function may still be running
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

// Read implements content.
func (v *inVaults) Read(ctx context.Context, at wire.Location, seen wire.Entry, read func(content io.Reader) error) error {
	if !v.isVault(at) {
		return v.files.Read(ctx, at, seen, read)
	}
	file, err := v.table.File(ctx, at)
	if err != nil {
		return err
	}
	stored := file.Seen(seen)
	if stored.Size == nil {
		return wire.Errorf(wire.CodeRemoteError, "“%s” is damaged: no file of a vault has the size that it has on the server%w", at.Path, damaged{})
	}
	return file.Error(v.around.read(ctx, file.Location, stored, func(in io.Reader) error {
		content, err := openVaulted(file, in, *stored.Size)
		if err != nil {
			return err
		}
		return read(content)
	}))
}

// damaged is lens.ErrDamaged for code, and nothing for people.
type damaged struct{}

func (damaged) Error() string { return "" }
func (damaged) Unwrap() error { return lens.ErrDamaged }

// read is content.Read for a place that can be in an encrypted folder.
func (t *through) read(ctx context.Context, at wire.Location, seen wire.Entry, read func(content io.Reader) error) error {
	p, err := t.Below(ctx, at, wire.File)
	if err == nil {
		err = t.own.check(ctx, p.Location)
	}
	if err != nil {
		return t.errorAt(ctx, err, p)
	}
	return t.errorAt(ctx, t.content.Read(ctx, p.Location, *p.Turned(&seen), func(stored io.Reader) error {
		in, err := p.Open(stored)
		if err != nil {
			return err
		}
		return read(in)
	}), p)
}

// Small implements small. Below another vault nobody has this many questions.
func (v *inVaults) Small(ctx context.Context, connection string, paths []string, most int64) ([][]byte, error) {
	if v.isVault(wire.Location{Connection: connection}) || v.files.IsLocal(wire.Location{Connection: connection}) {
		return nil, errors.ErrUnsupported
	}
	return v.files.Small(ctx, connection, paths, most)
}

// small is Small for places that can be in an encrypted folder. All of them have to be at one server.
func (t *through) small(ctx context.Context, connection string, paths []string, most int64) ([][]byte, error) {
	places, below := make([]lens.Place, len(paths)), make([]string, len(paths))
	stored := most
	for i, path := range paths {
		p, err := t.Below(ctx, wire.Location{Connection: connection, Path: path}, wire.File)
		if err != nil {
			return nil, err
		}
		if places[i], below[i] = p, p.Path; p.Connection != places[0].Connection || p.Parts != nil {
			return nil, errors.ErrUnsupported
		}
		stored = p.Stored(most)
	}
	if len(places) == 0 {
		return nil, nil
	}
	contents, err := t.vaults.Small(ctx, places[0].Connection, below, stored)
	if err != nil {
		return nil, t.errorAt(ctx, err, places[0])
	}
	for i, content := range contents {
		if content == nil || !places[i].IsSealed() {
			continue
		}
		contents[i] = nil // whoever asks for it alone hears what is wrong
		if in, err := places[i].Open(bytes.NewReader(content)); err == nil {
			if plain, err := io.ReadAll(in); err == nil && int64(len(plain)) <= most {
				contents[i] = plain
			}
		}
	}
	return contents, nil
}

// Facts implements queue.Files.
func (v *inVaults) Facts(ctx context.Context, at wire.Location) (queue.Facts, error) {
	if !v.isVault(at) {
		return v.files.Facts(ctx, at)
	}
	folder, err := v.table.Folder(ctx, at)
	if err != nil {
		return queue.Facts{}, err
	}
	facts, err := v.around.Facts(context.WithValue(ctx, insideVault{}, at.Connection), folder.Location)
	facts.IgnoreCase, facts.Folders = false, true
	if !v.canRename(at) {
		facts.Writes, facts.Replaces, facts.Deletes, facts.Erases = false, false, false, false
	}
	return facts, folder.Missing(ctx, err)
}

// Disks implements queue.Files. All folders of a vault are side by side in one, so a disk that is mounted in it is below no folder that the user knows.
func (v *inVaults) Disks(ctx context.Context, at wire.Location) ([]queue.Disk, error) {
	base, is := v.base(at)
	if !is {
		return v.files.Disks(ctx, at)
	}
	return v.around.Disks(ctx, base)
}

// IsLink implements queue.Files.
func (v *inVaults) IsLink(ctx context.Context, at wire.Location, child string) (bool, error) {
	if !v.isVault(at) {
		return v.files.IsLink(ctx, at, child)
	}
	at.Path = strings.Trim(at.Path+"/"+child, "/")
	e, err := v.entryOf(ctx, at, v.around.Look)
	return e.Kind == wire.Link, err
}

// SetMode implements queue.Files.
func (v *inVaults) SetMode(ctx context.Context, at wire.Location, mode changes.Mode) (fs.FileMode, error) {
	if v.isVault(at) { // what somebody else can read there is encrypted, and no app shows permissions
		return 0, errors.ErrUnsupported
	}
	return v.files.SetMode(ctx, at, mode)
}

// SetsTimes implements queue.Files.
func (v *inVaults) SetsTimes(ctx context.Context, at wire.Location) error {
	if base, is := v.base(at); is {
		if !v.canRename(at) {
			return errors.ErrUnsupported
		}
		base.Path = strings.Trim(base.Path+"/x", "/") // of any file there
		return v.around.SetsTimes(ctx, base)
	}
	return v.files.SetsTimes(ctx, at)
}

// SetTime implements queue.Files.
func (v *inVaults) SetTime(ctx context.Context, at wire.Location, seen wire.Entry, to time.Time) (before, now wire.Entry, err error) {
	if v.isVault(at) {
		if err := v.readsOnly(at); err != nil {
			return wire.Entry{}, wire.Entry{}, err
		}
		return v.table.SetTime(ctx, at, seen, to)
	}
	return v.files.SetTime(ctx, at, seen, to)
}

// Move implements queue.Files.
func (v *inVaults) Move(ctx context.Context, m queue.Move) error {
	if at := (wire.Location{Connection: m.Connection}); v.isVault(at) {
		if err := v.readsOnly(at); err != nil {
			return err
		}
		return v.table.Move(ctx, m)
	}
	return v.files.Move(ctx, m)
}

// CanMove implements queue.Files.
func (v *inVaults) CanMove(ctx context.Context, at wire.Location, kind wire.EntryKind) error {
	if v.isVault(at) {
		if err := v.readsOnly(at); err != nil {
			return err
		}
		return v.table.CanMove(ctx, at, kind)
	}
	return v.files.CanMove(ctx, at, kind)
}

// TrashFolder implements queue.Files.
func (v *inVaults) TrashFolder(ctx context.Context, folder wire.Location, operation string) (string, error) {
	if v.isVault(folder) {
		if err := v.readsOnly(folder); err != nil {
			return "", err
		}
		return v.table.TrashFolder(ctx, folder, operation)
	}
	return v.files.TrashFolder(ctx, folder, operation)
}

// Tidy implements queue.Files.
func (v *inVaults) Tidy(ctx context.Context, at wire.Location) {
	if !v.isVault(at) {
		v.files.Tidy(ctx, at)
	} else if v.canRename(at) {
		v.table.Tidy(ctx, at)
	}
}

// Erase implements queue.Files.
func (v *inVaults) Erase(ctx context.Context, e queue.Erase, on queue.Erasing) error {
	if v.isVault(e.Folder) {
		if err := v.readsOnly(e.Folder); err != nil {
			return err
		}
		return v.table.Erase(ctx, e, on)
	}
	return v.files.Erase(ctx, e, on)
}

// Store implements queue.Files.
func (v *inVaults) Store(ctx context.Context, at wire.Location) (queue.Store, error) {
	if v.isVault(at) {
		return queue.Store{}, errors.ErrUnsupported
	}
	return v.files.Store(ctx, at)
}

// Relocate implements queue.Files.
func (v *inVaults) Relocate(ctx context.Context, r queue.Relocation, on queue.Relocating) error {
	if at := (wire.Location{Connection: r.Connection}); v.isVault(at) {
		return v.readsOnly(at)
	}
	return v.files.Relocate(ctx, r, on)
}

// Open implements volume.Files.
func (v *inVaults) Open(ctx context.Context, at wire.Location, seen wire.Entry, from int64) (volume.Stream, wire.Entry, error) {
	if !v.isVault(at) {
		return v.files.Open(ctx, at, seen, from)
	}
	file, err := v.table.File(ctx, at)
	if err != nil {
		return nil, wire.Entry{}, err
	}
	seen = file.Seen(seen)
	var begin []byte
	if seen.Size != nil && !isAtBegin(file, from, *seen.Size) {
		begin = v.heads.of(file.Location, seen)
	}
	for isRepeated := false; ; {
		s, now, err := v.openOnce(ctx, file, seen, from, begin)
		if err == nil {
			return s, file.Entry(now), nil
		}
		// If it does not open, another version can have come since somebody has read its beginning.
		if !errors.Is(err, lens.ErrDamaged) || isRepeated || begin == nil || ctx.Err() != nil {
			return nil, file.Entry(now), file.Error(err)
		}
		isRepeated, begin = true, nil
	}
}

// partOfVault is how much of the plain content opens only together, and storedPart what the server has of it at most.
const (
	partOfVault = 32 << 10
	storedPart  = partOfVault + 48
)

// isAtBegin reports whether the part with a position comes with the first bytes of a stream that begins at the start of the file. size is that at the
// server.
func isAtBegin(file vaults.Thing, from, size int64) bool {
	return min(file.Stored((from/partOfVault+1)*partOfVault), size) <= volume.FirstPart
}

// openOnce is as through.openOnce, for a file of a vault.
func (v *inVaults) openOnce(ctx context.Context, file vaults.Thing, seen wire.Entry, from int64, begin []byte) (s volume.Stream, now wire.Entry, err error) {
	defer func() {
		if err != nil && s != nil {
			_ = s.Close()
			s = nil
		}
	}()
	if begin == nil {
		if s, now, err = v.around.Open(ctx, file.Location, seen, 0); err != nil {
			return nil, now, err
		}
		if now.Size == nil {
			return s, now, wire.Errorf(wire.CodeRemoteError, "“%s” is damaged: the server does not say its size%w", file.Shown.Path, damaged{})
		}
		begin = make([]byte, min(file.Head(), *now.Size))
		if _, err = io.ReadFull(s, begin); err != nil {
			return s, now, err
		}
		v.heads.keep(file.Location, now, begin)
		seen = now
	}
	content, err := file.Content(begin, *seen.Size)
	if err != nil {
		return s, now, err
	}
	start := content.Begin(from)
	var stored io.Reader
	if s != nil && isAtBegin(file, from, *now.Size) {
		stored = io.MultiReader(bytes.NewReader(begin), s)
		if _, err = io.CopyN(io.Discard, stored, start); err != nil {
			return s, now, err
		}
	} else {
		if s != nil {
			_ = s.Close()
		}
		if s, now, err = v.around.Open(ctx, file.Location, seen, start); err != nil {
			return nil, now, err
		}
		stored = s
	}
	plain := explained{content.Reader(stored, from), file}
	first := make([]byte, partOfVault)
	n, err := plain.Read(first)
	if err != nil && err != io.EOF {
		return s, now, err
	}
	return &plainStream{s, first[:n], plain}, now, nil
}

// firstPart returns how much of a file comes with the first bytes of a stream, as through.firstPart does it for an encrypted folder.
func (v *inVaults) firstPart(at wire.Location) (size int64, isVault bool) {
	if !v.isVault(at) {
		return 0, false
	}
	return (volume.FirstPart/storedPart - 1) * partOfVault, true
}

// Whole implements volume.Files.
func (v *inVaults) Whole(ctx context.Context, at wire.Location, most int64) ([]byte, wire.Entry, error) {
	if !v.isVault(at) {
		return v.files.Whole(ctx, at, most)
	}
	file, err := v.table.File(ctx, at)
	if err != nil {
		return nil, wire.Entry{}, err
	}
	stored, now, err := v.around.Whole(ctx, file.Location, file.Stored(most))
	var content []byte
	if err == nil {
		var in io.Reader
		if in, err = openVaulted(file, bytes.NewReader(stored), int64(len(stored))); err == nil {
			content, err = io.ReadAll(in)
		}
	}
	if err != nil {
		return nil, file.Entry(now), file.Error(err)
	}
	return content, file.Entry(now), nil
}

// Space implements volume.Files.
func (v *inVaults) Space(ctx context.Context, at wire.Location) (wire.Space, error) {
	if base, is := v.base(at); is {
		return v.around.Space(ctx, base)
	}
	return v.files.Space(ctx, at)
}

// Room implements volume.Files.
func (v *inVaults) Room(at wire.Location) volume.Room {
	base, is := v.base(at)
	if !is {
		return v.files.Room(at)
	}
	room := v.around.Room(base)
	room.Longest = volume.LongestName
	return room
}

// Info implements infos. What the server says about a file is about what it has, so only what holds for both is left.
func (v *inVaults) Info(ctx context.Context, at wire.Location, kind wire.EntryKind) (wire.Info, error) {
	if !v.isVault(at) {
		return v.files.Info(ctx, at, kind)
	}
	place, e, err := v.table.Look(ctx, at, v.around.Look)
	if err != nil {
		return wire.Info{}, err
	}
	info := wire.Info{Entry: e, Encrypted: true}
	if e.Kind != wire.File {
		return info, nil
	}
	below, err := v.around.Info(ctx, place.Location, wire.File)
	if err != nil {
		return info, place.Error(err)
	}
	below.Entry, below.Encrypted = place.Entry(below.Entry), true
	below.Shown, below.LeadsTo, below.Type, below.Hashes, below.More = "", "", "", nil, nil
	return below, nil
}

// Size implements objects.
func (v *inVaults) Size(ctx context.Context, at wire.Location, kind wire.EntryKind, operation wire.Operation) (wire.Size, error) {
	if v.isVault(at) {
		return wire.Size{}, errors.ErrUnsupported
	}
	return v.files.Size(ctx, at, kind, operation)
}

// NewFolder implements objects.
func (v *inVaults) NewFolder(ctx context.Context, at wire.Location) error {
	if v.isVault(at) { // it is no object store: whoever makes a folder there uses MakeFolder
		if err := v.readsOnly(at); err != nil {
			return err
		}
		return errors.ErrUnsupported
	}
	return v.files.NewFolder(ctx, at)
}

// CanBeFolder implements objects.
func (v *inVaults) CanBeFolder(ctx context.Context, at wire.Location) error {
	if v.isVault(at) {
		if err := v.readsOnly(at); err != nil {
			return err
		}
		return errors.ErrUnsupported
	}
	return v.files.CanBeFolder(ctx, at)
}

// Conditions implements objects.
func (v *inVaults) Conditions(connection, path string) *bool {
	if v.isVault(wire.Location{Connection: connection}) {
		return nil
	}
	return v.files.Conditions(connection, path)
}

// MayWrite implements objects.
func (v *inVaults) MayWrite(at wire.Location) error {
	if base, is := v.base(at); is {
		if err := v.readsOnly(at); err != nil {
			return err.(*queue.Refused).Err
		}
		return v.around.objects.MayWrite(v.around.belowOf(base))
	}
	return v.files.MayWrite(at)
}

// KnowsModes implements objects.
func (v *inVaults) KnowsModes(at wire.Location) bool { return !v.isVault(at) && v.files.KnowsModes(at) }

// Unlock opens a vault, and lets everything go on that has waited for it. The volumes that were unmounted when somebody has locked it come back.
func (c *realCore) Unlock(ctx context.Context, id string, with wire.Unlock) (wire.Connection, error) {
	if with.Password == "" {
		return wire.Connection{}, wire.Errorf(wire.CodeBadRequest, "Type the passphrase of the vault.").WithField(vaults.Passphrase)
	}
	var err error
	if with.FinishNew {
		err = c.Service.FinishVault(ctx, id, with.Password, with.Remember)
	} else {
		err = c.files.vaults.table.Unlock(ctx, id, with.Password, with.Remember)
	}
	if err != nil {
		return wire.Connection{}, err
	}
	if c.queue != nil {
		c.queue.Works(id)
	}
	kept, err := c.files.own.store.Connection(id)
	if err != nil || len(kept.Vault.Unmounted) == 0 || c.volumes == nil {
		return c.Get(id)
	}
	ctx = context.WithoutCancel(ctx) // all of them come back, also if the page is gone by now
	for _, volume := range kept.Vault.Unmounted {
		_, _ = c.Volumes().Mount(ctx, volume) // the list of the volumes says what is wrong with one that does not come back
	}
	_ = c.files.own.store.KeepVault(id, func(kept *store.Vault) { kept.Unmounted = nil }) // or the next unlock brings them back once more
	return c.Get(id)
}

// Lock takes the volumes of a vault away and forgets its keys. With anyway, transfers wait for the next unlock.
// A local copy in an editor would still be readable, so its owner has to finish with it first.
func (c *realCore) Lock(ctx context.Context, id string, anyway bool) (wire.Connection, error) {
	known, err := c.Get(id)
	if err != nil {
		return known, err
	}
	if known.Vault == nil {
		return known, wire.Errorf(wire.CodeBadRequest, "“%s” is no vault, so it cannot be locked", known.Label)
	}
	c.files.vaults.opening.Lock()
	defer c.files.vaults.opening.Unlock()
	leadsThere := func(at wire.Location) bool { // also from the root of a combine, of which the vault is only a part
		all, _ := walked{through: c.files}.behind(at)
		return slices.ContainsFunc(all, func(c store.Connection) bool { return c.ID == id })
	}
	if c.edits != nil {
		open, err := c.edits.List(ctx)
		if err != nil {
			return known, err
		}
		for _, edit := range open.Edits {
			if leadsThere(wire.Location{Connection: edit.Connection, Path: edit.Path}) {
				return known, wire.Errorf(wire.CodeInUse, "A copy from “%s” would stay readable on this computer. Save your work, close the file, then choose “Stop editing” or run filebridge edits stop %s.", known.Label, edit.ID).WithField("anyway")
			}
		}
	}
	if c.edits != nil && !anyway && !known.Vault.Locked {
		remaining, err := c.edits.Remaining(ctx)
		if err != nil {
			return known, err
		}
		for _, file := range remaining {
			if leadsThere(file.At) {
				return known, wire.Errorf(wire.CodeInUse, "A copy from “%s” can still be read on this computer: %s. It is not open any more, and filebridge deletes it as soon as it can. Wait for that, or lock the vault anyway.", known.Label, file.File)
			}
			if _, err := c.Get(file.At.Connection); file.IsEncrypted && wire.CodeOf(err) == wire.CodeNotFound { // such as an alias that is deleted
				return known, wire.Errorf(wire.CodeInUse, "A copy of an encrypted file can still be read on this computer: %s. Its connection was deleted, so nobody knows whether it is from “%s”. It is not open any more, and filebridge deletes it as soon as it can. Wait for that, or lock the vault anyway.", file.File, known.Label)
			}
		}
	}
	if c.queue != nil && !anyway {
		all, err := c.queue.List(ctx)
		if err != nil {
			return known, err
		}
		for _, t := range all {
			if t.State == wire.TransferActive && (slices.ContainsFunc(t.Sources, leadsThere) || t.Target != nil && leadsThere(*t.Target)) {
				inUse := wire.Errorf(wire.CodeInUse, "A transfer still uses “%s”. Wait for it to finish, or lock the vault anyway. The transfer then waits until you unlock it.", known.Label)
				inUse.Details = &wire.Details{Transfer: t.ID}
				return known, inUse
			}
		}
	}
	ctx = context.WithoutCancel(ctx) // from here on it goes to its end, also if the page is gone by now, or some volumes would be away and the vault open
	var gone []string
	comeBack := func() { // the vault stays open, so its volumes stay too
		for _, v := range gone {
			_, _ = c.Volumes().Mount(ctx, v)
		}
	}
	if c.volumes != nil {
		all, err := c.volumes.List(ctx)
		if err != nil {
			return known, err
		}
		for _, v := range all {
			if v.State == wire.VolumeOff || !leadsThere(wire.Location{Connection: v.Connection, Path: v.Path}) {
				continue
			}
			if _, err := c.volumes.Unmount(ctx, v.ID, anyway); err != nil {
				comeBack()
				return known, err
			}
			gone = append(gone, v.ID)
		}
	}
	if err := c.files.vaults.table.Lock(ctx, id, gone...); err != nil {
		comeBack()
		return known, err
	}
	// Names that were read before are in two more places, and somebody could ask for them.
	c.walks.Forget(leadsThere)
	if c.volumes != nil {
		behind, _ := c.Service.Dependents(id)
		c.volumes.Changed(id, behind...)
	}
	return c.Get(id)
}
