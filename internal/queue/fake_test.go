package queue

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// fakeFiles has the connections of a test in memory and does what queue.Files promises.
type fakeFiles struct {
	mu      sync.Mutex
	servers map[string]*server
	// aliases are connections that lead to a folder of another one.
	aliases map[string]wire.Location
	calls   []string // every call that has begun
	broken  []string // promises of the queue that it has broken
	// mode is what each call about a file of a program has to bring, if it is not nil.
	mode   *changes.Mode
	active int // uploads at the moment
	most   int // uploads at one time
	// resumed counts the uploads that went on with a half.
	resumed int

	// hook is called at the start of each call, between the parts of an upload, and after a
	// call has changed something, then with "after " in front. What it returns ends the call.
	hook       func(ctx context.Context, call string) error
	inPause    func(ctx context.Context, call string) // see sendsInAPause
	pausedNow  func() bool
	service    *Service // the one of now, see pausesAtRandom
	unverified bool     // uploads do not say how they were verified
	// hashes says that a hash is one. Otherwise the content is its own, which is easier to read.
	hashes bool
	// dead is set when the engine has crashed. Nothing changes any more. era counts the crashes.
	dead bool
	era  int
	// late says how long a server goes on with a rename after the engine has given it up.
	late func(Move) time.Duration
	// stray says when a server does a rename by itself of which nobody knows any more that it was sent: the
	// calls after it do not wait for it, and a crash of the engine does not end it.
	stray func(Move) time.Duration
	// refuse can make a server refuse a rename that would be possible.
	refuse func(Move) error
	items  map[string]chan struct{} // see alone
	// wished are the files that somebody wants to be deleted for good, if a test says so, and erased those
	// that are.
	wished, erased map[*data]bool
	// mayGo is asked before a file is deleted for good, with the lock held, and returns what speaks against it.
	mayGo func(v *server, path string) string
	// lateNames runs between the look at the names of a server and the answer.
	lateNames func()
}

// server is one connection.
type server struct {
	mode    uint32 // of every file, as a server says it that keeps no permissions; 0: it says nothing
	files   map[string]*data
	folders map[string]bool
	links   map[string]string // folders that are the same as another one, which nobody can tell
	others  map[string]string // path to kind, for what is neither
	hidden  map[string]string // folders that cannot be listed completely, with the reason
	down    error             // the answer to everything
	names   Names
	mount   string // where its disk is mounted, or "" if it does not tell
	noHas   bool   // it cannot be asked for one file
	vague   bool   // with noHas: like FTP, it never says for certain that something is missing
	noMark  bool   // it refuses the marker of a transfer
	direct  bool   // no half-written files, so no temporary names
	marks   bool   // with direct: every file says which upload it is from
	// folderTime is the time of all folders, if it is set.
	folderTime *time.Time
	// exact is true if "é" in two forms are two names, as on most servers with Linux.
	exact bool
	// keepsNoTimes says that nobody can set the time of a file that is there.
	keepsNoTimes bool
	// short has paths with a second name that no list shows, and what they lead to, see Names.ShortNames.
	short map[string]string
	// hasModes says that it keeps the permissions of each file.
	hasModes bool
	// hidesSizes says that it tells no size of a file that we have not sent, such as a document of an online service.
	hidesSizes bool
	// stampsFiles says that its lists have a stamp for each file, see compare.Print. keptTime is what only Detail says of each file, if it is set: a
	// store can have the time of the original beside the one of its lists.
	stampsFiles bool
	keptTime    time.Time
	// goesOn says that an upload goes on with what an earlier one has left, see Half.
	goesOn bool
	// below is the disk below the mount point, while this one is mounted there.
	below *server
	renaming
	deleting
	replacing
	storing
}

// swapDisk unmounts the disk, or mounts it again. The connection stays as it is.
func (v *server) swapDisk() {
	v.swaps++
	v.files, v.below.files = v.below.files, v.files
	v.folders, v.below.folders = v.below.folders, v.folders
	v.others, v.below.others = v.below.others, v.others
	v.stamps, v.below.stamps = v.below.stamps, v.stamps
	v.mount, v.below.mount = v.below.mount, v.mount
}

type data struct {
	text  string
	mtime time.Time
	mode  fs.FileMode // 0 is newMode
	// upload is the id of the upload that has written it.
	upload string
	// shownAs is what the last look at it has shown, if it was in the trash then.
	shownAs string
}

// show notes that somebody sees a file as it is there.
func (v *server) show(path string) {
	if d := v.files[path]; d != nil {
		d.shownAs = ""
		if isInTrash(path) {
			d.shownAs = d.text
		}
	}
}

// newMode are the permissions of every new file.
const newMode = fs.FileMode(0o644)

// allows says who may use a file that an upload has written, if it takes the place of one with some permissions, or of none (0).
func (u Upload) allows(old fs.FileMode) fs.FileMode {
	return u.Mode.Of(cmp.Or(old, newMode), old == 0)
}

// markerText is the content of the files that Mark writes.
const markerText = "marker"

func newFake(connections ...string) *fakeFiles {
	f := &fakeFiles{servers: map[string]*server{}}
	for _, c := range connections {
		f.servers[c] = &server{files: map[string]*data{}, folders: map[string]bool{"": true}, others: map[string]string{}, hidden: map[string]string{},
			names: Names{ListsLinks: c == wire.LocalID}}
	}
	return f
}

// makeAbove makes the folders above a path, as rclone does for every file.
func (v *server) makeAbove(path string) {
	for i, c := range path {
		if c == '/' && !v.names.VirtualFolders {
			v.folders[path[:i]] = true
		}
	}
}

// put makes a file and the folders above it. A path that ends with / is a folder.
func (v *server) put(path, text string) {
	v.makeAbove(path)
	if !strings.HasSuffix(path, "/") {
		v.files[path] = &data{text: text, mtime: time.Unix(1000+int64(len(v.files)), 123456789).UTC()}
	}
}

// tree returns all paths with their content, in the form of put.
func (v *server) tree() map[string]string {
	all := map[string]string{}
	for path := range v.folders {
		if path != "" {
			all[path+"/"] = ""
		}
	}
	for path, d := range v.files {
		all[path] = d.text
	}
	return all
}

func (v *server) entry(path string) (wire.Entry, bool) {
	_, name := split(path)
	e := wire.Entry{Name: name, Path: path}
	if d := v.files[path]; d != nil {
		size, mtime := int64(len(d.text)), d.mtime
		e.Stamp = v.stamp(d.text)
		if e.Kind, e.Size, e.Mode = wire.File, &size, v.mode; !v.noTime[path] {
			e.MTime = &mtime
		}
		if v.hidesSizes && d.upload == "" || v.noSize[path] {
			e.Size = nil
		}
		if v.hasModes {
			e.Mode = uint32(cmp.Or(d.mode, newMode))
		}
		return e, true
	}
	if kind := v.others[path]; kind != "" {
		e.Kind = wire.EntryKind(kind)
		return e, true
	}
	e.Kind, e.MTime = wire.Folder, v.timeOf(path)
	return e, v.folders[path] || v.links[path] != "" || v.storing.way != "" && len(v.objects(path, wire.Folder)) > 0
}

// stamp is that of a file, if the server has any.
func (v *server) stamp(text string) string {
	if !v.stampsFiles {
		return ""
	}
	return "stamp of " + text
}

// follow returns the path of a file or folder without the links on the way to it.
func (v *server) follow(path string) string {
	result := ""
	for name := range strings.SplitSeq(path, "/") {
		result = join(result, name)
		if to, found := v.links[result]; found {
			result = to
		}
	}
	return result
}

// actual returns a path as the server writes it.
func (v *server) actual(path string) string {
	if path == "" {
		return ""
	}
	dir, name := split(path)
	dir = v.actual(dir)
	path = join(cmp.Or(v.links[dir], dir), name) // nobody can tell a link from the folder it leads to
	return cmp.Or(v.holder(path), path)
}

// holder returns the path under which a name is in use, or "".
func (v *server) holder(path string) string {
	dir, name := split(path)
	for _, paths := range []func(func(string) bool){keys(v.files), keys(v.folders), keys(v.others)} {
		for other := range paths {
			if otherDir, otherName := split(other); other != "" && otherDir == dir &&
				(otherName == name || !v.exact && key(otherName, v.names.IgnoreCase) == key(name, v.names.IgnoreCase)) {
				return other
			}
		}
	}
	return v.short[path]
}

// refuseShort is the answer to somebody who has found something only by its second name.
func (v *server) refuseShort(path string) error {
	if v.short[path] == "" {
		return nil
	}
	return wire.Errorf(wire.CodeBadRequest, "%w", names.ShortName{Name: path, Long: v.short[path]})
}

func keys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// randomName matches the name of a marker. No other call has a temporary name in it.
var randomName = regexp.MustCompile(`fb-[a-z2-7]{26}\.partial`)

// begin notes a call and returns with the lock held, if the call can go on.
func (f *fakeFiles) begin(ctx context.Context, name string, at wire.Location) (*server, error) {
	call := fmt.Sprintf("%s %s:%s", name, at.Connection, plainPath(at.Path))
	f.mu.Lock()
	f.calls = append(f.calls, call)
	f.mu.Unlock()
	return f.goOn(ctx, call, at)
}

func (f *fakeFiles) goOn(ctx context.Context, call string, at wire.Location) (*server, error) {
	if err := f.pass(ctx, call); err != nil {
		return nil, err
	}
	f.mu.Lock()
	if f.dead { // the engine has ended since the hook, and an answer could still be written down
		f.mu.Unlock()
		<-ctx.Done()
		return nil, wire.Errorf(wire.CodeRemoteTimeout, "%w", ctx.Err())
	}
	v := f.servers[at.Connection]
	var err error
	if v == nil {
		err = wire.Errorf(wire.CodeNotFound, "no connection has the id %q", at.Connection)
	} else {
		err = v.down
	}
	if err != nil {
		f.mu.Unlock()
		return nil, err
	}
	return v, nil
}

// pass runs the hook.
func (f *fakeFiles) pass(ctx context.Context, call string) error {
	f.mu.Lock()
	hook, inPause := f.hook, f.inPause
	f.mu.Unlock()
	if inPause != nil {
		inPause(ctx, call)
	}
	if hook != nil {
		if err := hook(ctx, call); err != nil {
			return err
		}
	}
	f.mu.Lock()
	dead := f.dead
	f.mu.Unlock()
	if dead {
		<-ctx.Done()
	}
	if ctx.Err() != nil {
		return wire.Errorf(wire.CodeRemoteTimeout, "%w", ctx.Err())
	}
	return nil
}

// real follows an alias.
func (f *fakeFiles) real(at wire.Location) wire.Location {
	if a, found := f.aliases[at.Connection]; found {
		return wire.Location{Connection: a.Connection, Path: strings.TrimSuffix(join(a.Path, at.Path), "/")}
	}
	return at
}

func (f *fakeFiles) IsLocal(at wire.Location) bool { return f.real(at).Connection == here }

func (v *server) missing(path string) error {
	if v.vague {
		return wire.Errorf(wire.CodeRemoteError, "%w", wire.Unseen(fmt.Sprintf("cannot tell whether %q exists", path)))
	}
	return missing(path)
}

func missing(path string) error {
	return wire.Errorf(wire.CodePathNotFound, "%q does not exist", path)
}

func (f *fakeFiles) Stat(ctx context.Context, at wire.Location) (wire.Entry, error) {
	at = f.real(at)
	v, err := f.begin(ctx, "stat", at)
	if err != nil {
		return wire.Entry{}, err
	}
	defer f.mu.Unlock()
	path := v.actual(at.Path)
	e, found := v.entry(path)
	if !found || v.isUnseen(path) {
		return e, v.missing(at.Path)
	}
	if v.asksForTime {
		e.MTime = nil
	}
	return e, nil
}

// hash returns what stands for the content of a file.
func (f *fakeFiles) hash(text string) string {
	if !f.hashes {
		return text
	}
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// SHA256 implements Files.
func (f *fakeFiles) SHA256(ctx context.Context, at wire.Location, seen wire.Entry) (string, error) {
	text, err := f.contentAt(ctx, at, seen)
	if err != nil {
		return "", err
	}
	return f.hash(text), nil
}

// contentAt reads all of a file for its hash.
func (f *fakeFiles) contentAt(ctx context.Context, at wire.Location, seen wire.Entry) (string, error) {
	at = f.real(at)
	v, err := f.begin(ctx, "sha256", at)
	if err != nil {
		return "", err
	}
	path, text := v.actual(at.Path), ""
	e, found := v.entry(path)
	switch {
	case !found:
		err = v.missing(at.Path)
	case e.Kind != wire.File, seen.Size == nil || *seen.Size != *e.Size, seen.MTime != nil && e.MTime != nil && !seen.MTime.Equal(*e.MTime):
		err = wire.Errorf(wire.CodeChanged, "it is not what was seen")
	default:
		text = v.files[path].text
	}
	f.mu.Unlock()
	return text, cmp.Or(err, f.pass(ctx, "after sha256 "+at.Connection+":"+at.Path))
}

func (f *fakeFiles) List(ctx context.Context, at wire.Location) (wire.Listing, error) {
	at = f.real(at)
	v, err := f.begin(ctx, "list", at)
	if err != nil {
		return wire.Listing{}, err
	}
	defer f.mu.Unlock()
	asked := at.Path
	at.Path = v.actual(v.follow(at.Path))
	l := wire.Listing{Complete: true, FollowsLinks: len(v.links) > 0}
	if v.files[at.Path] != nil && !v.folders[at.Path] && (v.storing.way == "" || len(v.objects(at.Path, wire.Folder)) == 0) {
		return l, wire.Errorf(wire.CodeNotAFolder, "%q is a file", at.Path)
	}
	isEmpty := v.storing.way != "" && at.Path != "" && len(v.objects(at.Path, wire.Folder)) == 0 // so it is not there
	if (!v.folders[at.Path] || v.isUnseen(at.Path)) && !v.names.VirtualFolders || isEmpty {
		return l, v.missing(at.Path)
	}
	for i, paths := range []func(func(string) bool){keys(v.files), keys(v.folders), keys(v.links), keys(v.others)} {
		for path := range paths {
			if dir, _ := split(path); path != "" && dir == at.Path {
				e, _ := v.entry(path)
				if v.secret != "" && path == v.secret || v.isUnseen(path) {
					continue
				}
				v.show(path)
				if v.lists != "" && !v.isShown(path) {
					if v.lists == "dead" {
						l.Complete, l.Dead = false, append(l.Dead, e.Name)
						l.Warnings = append(l.Warnings, e.Name+" leads nowhere")
					}
					continue
				}
				if i == 1 && e.Kind == wire.File { // an object store can have both
					e = wire.Entry{Name: e.Name, Path: path, Kind: wire.Folder}
				}
				if len(v.links) > 0 {
					e.Path = join(asked, e.Name)
				}
				if v.asksForTime {
					e.MTime = nil
				}
				l.Entries = append(l.Entries, e)
			}
		}
	}
	if v.storing.way != "" {
		folders := map[string]bool{}
		for _, name := range v.objects(at.Path, wire.Folder) {
			if first, _, isFolder := strings.Cut(name[1:], "/"); isFolder && !folders[first] {
				folders[first] = true
				l.Entries = append(l.Entries, wire.Entry{Name: first, Path: join(at.Path, first), Kind: wire.Folder})
			}
		}
	}
	slices.SortFunc(l.Entries, func(a, b wire.Entry) int { return cmp.Compare(a.Name, b.Name) })
	if reason := v.hidden[at.Path]; reason != "" {
		l.Complete, l.Warnings, l.Dead = false, []string{reason}, nil
	}
	return l, nil
}

// Folder implements Files.
func (f *fakeFiles) Folder(ctx context.Context, at wire.Location) (string, error) {
	at = f.real(at)
	v, err := f.begin(ctx, "folder", at)
	if err != nil {
		return "", err
	}
	defer f.mu.Unlock()
	path, mount := v.actual(v.follow(at.Path)), v.mount
	if v.outside != "" && !within(path, v.outside, false) {
		mount = "/"
	}
	if v.stick != "" && within(path, v.stick, false) && mount != "" {
		mount = "/" + v.stick
	}
	if v.files[path] != nil && (v.storing.way == "" || len(v.objects(path, wire.Folder)) == 0) { // which can have both
		return mount, wire.Errorf(wire.CodeNotAFolder, "%q is a file", at.Path)
	}
	if (!v.folders[path] || v.isUnseen(path)) && !v.names.VirtualFolders {
		return mount, v.missing(at.Path)
	}
	return mount, nil
}

// HasFolder implements Files.
func (f *fakeFiles) HasFolder(ctx context.Context, at wire.Location) (bool, error) {
	at = f.real(at)
	v, err := f.begin(ctx, "has folder", at)
	if err != nil {
		return false, err
	}
	defer f.mu.Unlock()
	if v.storing.way == "" {
		return false, errors.ErrUnsupported
	}
	return len(v.objects(at.Path, wire.Folder)) > 0, nil
}

// Has implements Files.
func (f *fakeFiles) Has(ctx context.Context, at wire.Location) (bool, error) {
	at = f.real(at)
	v, err := f.begin(ctx, "has", at)
	if err != nil {
		return false, err
	}
	defer f.mu.Unlock()
	if v.names.VirtualFolders || v.noHas {
		return false, wire.Errorf(wire.CodeRemoteError, "%w", errors.ErrUnsupported)
	}
	path := v.actual(v.follow(at.Path))
	_, found := v.entry(path)
	return found && v.isShown(path), nil
}

// Mark implements Files.
func (f *fakeFiles) Mark(ctx context.Context, u Upload) error {
	u.Target = f.real(u.Target)
	v, err := f.begin(ctx, "mark", u.Target)
	if err != nil {
		return err
	}
	final, name := v.places(u)
	dir, _ := split(name)
	if final != name {
		f.broken = append(f.broken, "a marker with another name than its temporary one: "+final)
	}
	switch {
	case v.noMark:
		err = wire.Errorf(wire.CodeRemoteDenied, "no files here")
	case v.direct:
		err = wire.Errorf(wire.CodeRemoteError, "%w", errors.ErrUnsupported)
	case !v.folders[dir]:
		err = v.missing(dir)
	default:
		v.files[name] = &data{text: markerText, upload: u.Item, mtime: time.Now()}
	}
	f.mu.Unlock()
	return cmp.Or(err, f.pass(ctx, "after mark"))
}

func (f *fakeFiles) NewFile(context.Context, wire.Location, []byte) (wire.Entry, error) {
	panic("an empty new file does not go through the queue")
}

func (f *fakeFiles) MakeFolder(ctx context.Context, at wire.Location) error {
	at = f.real(at)
	v, err := f.begin(ctx, "mkdir", at)
	if err != nil {
		return err
	}
	if err := v.refuseShort(at.Path); err != nil {
		f.mu.Unlock()
		return err
	}
	dir := ""
	for name := range strings.SplitSeq(at.Path, "/") {
		dir = v.actual(join(dir, name))
		if v.files[dir] != nil || v.others[dir] != "" {
			err = wire.Errorf(wire.CodeNotAFolder, "%q is a file", dir)
			break
		}
		if !v.names.VirtualFolders && v.links[dir] == "" {
			v.folders[dir] = true
		}
	}
	f.mu.Unlock()
	return cmp.Or(err, f.pass(ctx, "after mkdir"))
}

// SetMode implements Files.
func (f *fakeFiles) SetMode(ctx context.Context, at wire.Location, mode changes.Mode) (fs.FileMode, error) {
	at = f.real(at)
	v, err := f.begin(ctx, "mode", at)
	if err != nil {
		return 0, err
	}
	defer f.mu.Unlock()
	path := v.actual(at.Path)
	if _, isThere := v.entry(path); !isThere {
		return 0, v.missing(at.Path)
	}
	if d := v.files[path]; d != nil {
		d.mode = mode.Bits
	}
	return mode.Bits, nil
}

// SetsTimes implements Files.
func (f *fakeFiles) SetsTimes(_ context.Context, at wire.Location) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if v := f.servers[f.real(at).Connection]; v != nil && (v.keepsNoTimes || v.names.VirtualFolders) {
		return errors.ErrUnsupported
	}
	return nil
}

// SetTime implements Files.
func (f *fakeFiles) SetTime(ctx context.Context, at wire.Location, seen wire.Entry, to time.Time) (before, now wire.Entry, err error) {
	at = f.real(at)
	v, err := f.begin(ctx, "time", at)
	if err != nil {
		return before, now, err
	}
	path := v.actual(at.Path)
	before, isThere := v.entry(path)
	d := v.files[path]
	switch {
	case !isThere:
		err = v.missing(at.Path)
	case d == nil, seen.Size != nil && before.Size != nil && *seen.Size != *before.Size,
		seen.MTime != nil && before.MTime != nil && !isSameTime(*seen.MTime, *before.MTime) && !isSameTime(to, *before.MTime):
		err = wire.Errorf(wire.CodeChanged, "%q is another one", at.Path)
	default:
		d.mtime = to.Truncate(cmp.Or(v.timeStep, 1))
		now, _ = v.entry(path)
	}
	f.mu.Unlock()
	return before, now, cmp.Or(err, f.pass(ctx, "after time"))
}

func (f *fakeFiles) Names(ctx context.Context, at wire.Location) (Names, error) {
	v, err := f.begin(ctx, "names", f.real(at))
	if err != nil {
		return Names{}, err
	}
	names, late := v.names, f.lateNames
	f.mu.Unlock()
	if late != nil {
		late()
	}
	return names, nil
}

// places returns the final and the temporary path of an upload, in the folder as the server
// writes it.
func (v *server) places(u Upload) (final, partial string) {
	dir, name := split(u.Target.Path)
	dir = v.actual(dir)
	return join(dir, name), join(dir, "fb-"+u.Item+".partial")
}

// partSize is how much an upload writes at once.
const partSize = 4

func (f *fakeFiles) Upload(ctx context.Context, u Upload, progress func(Progress)) (Receipt, error) {
	f.hasMode("upload", u)
	shownAs := u.Target.Path
	u.Source, u.Target = f.real(u.Source), f.real(u.Target)
	call := fmt.Sprintf("upload %s:%s", u.Target.Connection, u.Target.Path)
	if _, err := f.begin(ctx, "upload", u.Target); err != nil {
		return Receipt{}, err
	}
	f.active++
	f.most = max(f.most, f.active)
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.active--
		f.mu.Unlock()
	}()

	from, err := f.goOn(ctx, call, u.Source)
	if err != nil {
		return Receipt{}, err
	}
	path := from.follow(u.Source.Path)
	e, found := from.entry(path)
	changed := !found || e.Kind != wire.File || u.Seen.Size != nil && *e.Size != *u.Seen.Size || !e.MTime.Equal(*u.Seen.MTime)
	var text string
	if !changed {
		text = from.files[path].text
	}
	f.mu.Unlock()
	if !found {
		return Receipt{}, missing(u.Source.Path)
	}
	if changed {
		return Receipt{}, wire.Errorf(wire.CodeRemoteError, "the source file has changed")
	}
	progress(Progress{State: wire.ItemCopying})
	plain := ""
	if turn := u.Turn; turn != nil {
		if turn.Open != nil {
			in, err := turn.Open(strings.NewReader(text))
			if err != nil {
				return Receipt{}, err
			}
			opened, _ := io.ReadAll(in)
			text = string(opened)
		}
		if turn.NewSeal != nil {
			plain = f.hash(text)
			sealed, _ := turn.NewSeal(nil)
			stored, _ := io.ReadAll(sealed(strings.NewReader(text)))
			text = string(stored)
		}
	}

	to, err := f.goOn(ctx, call, u.Target)
	if err != nil {
		return Receipt{}, err
	}
	final, name := to.places(u)
	dir, _ := split(final)
	noFolder, holder := !to.folders[dir] && !to.names.VirtualFolders, to.holder(final)
	isFile, mtime := to.files[holder] != nil, to.timeFor(final, *e.MTime)
	receipt := Receipt{Verified: "readback", Committed: to.direct, Size: int64(len(text)), SHA256: f.hash(text), Plain: plain}
	receipt.Shown = compare.Save(wire.Entry{Path: shownAs, Kind: wire.File, Size: &receipt.Size, MTime: &mtime, Stamp: to.stamp(text)})
	if f.unverified {
		receipt.Verified = ""
	}
	isCopy := holder != "" && to.direct && !to.marks && to.files[holder] != nil && to.files[holder].text == text
	f.mu.Unlock()
	switch {
	case noFolder:
		return Receipt{}, to.missing(dir)
	case u.Replaces && (to.direct || to.noMove):
		return Receipt{}, ErrCannotMove
	case isCopy: // it was complete before the last interruption
		return receipt, nil
	case holder != "" && !(u.Replaces && isFile):
		return Receipt{}, ErrExists
	}

	half := Half{Source: fmt.Sprint(packTime(e.MTime), packSize(e.Size)), Over: u.Replaces, GoesOn: true}
	from0, keeps := 0, u.Half != nil && to.goesOn && !to.direct && u.Turn == nil
	if !to.direct {
		if to, err = f.goOn(ctx, "put"+strings.TrimPrefix(call, "upload"), u.Target); err != nil {
			return Receipt{}, err
		}
		if u.Half != nil && u.Half.GoesOn {
			from0 = int(u.Half.Size)
			switch d := to.files[name]; {
			case !keeps || half.Source != u.Half.Source || half.Over != u.Half.Over:
				err = BeginsAnew{"its source has changed"}
			case d == nil || len(d.text) < from0 || d.text[:from0] != text[:from0]:
				err = BeginsAnew{"the unfinished copy is not there any more"}
			}
			if err != nil {
				f.mu.Unlock()
				return Receipt{}, err
			}
			f.resumed++
		} else {
			if to.files[name] != nil {
				f.broken = append(f.broken, "two uploads have the id "+u.Item)
			}
			to.makeAbove(name)
			to.files[name] = &data{upload: u.Item, mtime: mtime, mode: u.allows(0)}
		}
		f.mu.Unlock()
	}
	for sent := from0; sent < len(text); {
		if sent > 0 {
			progress(Progress{State: wire.ItemCopying, Bytes: int64(sent), From: int64(from0)})
		}
		if half.Size = int64(sent); keeps && sent > from0 {
			progress(Progress{State: wire.ItemCopying, Bytes: int64(sent), From: int64(from0), Half: new(half)})
		}
		if to, err = f.goOn(ctx, call, u.Target); err != nil {
			return Receipt{}, err
		}
		sent = min(sent+partSize, len(text))
		if !to.direct {
			if d := to.files[name]; d != nil {
				d.text = text[:sent]
			}
		}
		f.mu.Unlock()
	}
	progress(Progress{State: wire.ItemVerifying})
	if to, err = f.goOn(ctx, call, u.Target); err != nil {
		return Receipt{}, err
	}
	if to.direct {
		if to.holder(final) != "" {
			err = ErrExists
		} else {
			to.files[final] = &data{text: text, upload: u.Item, mtime: mtime}
		}
	} else if d := to.files[name]; d == nil || d.text != text {
		err = wire.Errorf(wire.CodeRemoteError, "the copy differs")
	}
	f.mu.Unlock()
	if err != nil && keeps {
		progress(Progress{State: wire.ItemVerifying, Half: &Half{}})
	}
	return receipt, cmp.Or(err, f.pass(ctx, "after "+call))
}

// hasMode notes a call that does not say who may use the file.
func (f *fakeFiles) hasMode(call string, u Upload) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.mode != nil && u.Source.Connection == wire.SpoolID && (u.Mode == nil || *u.Mode != *f.mode) {
		f.broken = append(f.broken, fmt.Sprintf("the %s of %s does not say who may read it", call, u.Target.Path))
	}
}

func (f *fakeFiles) Commit(ctx context.Context, u Upload, r Receipt) error {
	f.hasMode("commit", u)
	u.Target = f.real(u.Target)
	v, err := f.begin(ctx, "commit", u.Target)
	if err != nil {
		return err
	}
	final, name := v.places(u)
	holder := v.holder(final)
	if v.files[name] != nil && holder == "" && !r.Committed {
		f.mu.Unlock()
		if v, err = f.goOn(ctx, fmt.Sprintf("rename %s:%s", u.Target.Connection, u.Target.Path), u.Target); err != nil {
			return err
		}
		v.makeAbove(final)
		holder = v.holder(final)
	}
	dir, _ := split(final)
	switch d := v.files[name]; {
	case r.Committed:
	case d == nil && holder == "" && !v.folders[dir]:
		err = v.missing(dir)
	case d == nil && holder == "" || d != nil && f.hash(d.text) != r.SHA256:
		err = wire.Errorf(wire.CodeRemoteError, "the temporary file is not right: %w", ErrDamaged)
	case d == nil && v.files[holder] == nil:
		err = ErrExists
	case d == nil && f.hash(v.files[holder].text) != r.SHA256: // the real one compares the content too
		err = wire.Errorf(wire.CodeChanged, "%q is not the copy that was verified", holder)
	case d == nil:
	case holder != "":
		err = ErrExists
	default:
		delete(v.files, name)
		v.files[final], d.mode = d, u.allows(0)
	}
	f.mu.Unlock()
	return cmp.Or(err, f.pass(ctx, fmt.Sprintf("after commit %s:%s", u.Target.Connection, u.Target.Path)))
}

func (f *fakeFiles) Discard(ctx context.Context, u Upload) error {
	u.Target = f.real(u.Target)
	v, err := f.begin(ctx, "discard", u.Target)
	if err != nil {
		return err
	}
	final, name := v.places(u)
	delete(v.files, name)
	if d := v.files[final]; d != nil && v.marks && d.upload == u.Item {
		delete(v.files, final)
	}
	f.mu.Unlock()
	return f.pass(ctx, "after discard "+u.Target.Connection+":"+randomName.ReplaceAllString(u.Target.Path, "marker"))
}
