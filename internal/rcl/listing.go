package rcl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"time"

	ourNames "github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/ftp"
	httpbackend "github.com/rclone/rclone/backend/http"
	"github.com/rclone/rclone/backend/internetarchive"
	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/s3"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/backend/smb"
	"github.com/rclone/rclone/backend/webdav"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/accounting"
)

// CheckPath is lens.CheckPath. Backend.Path knows more.
func CheckPath(path string) error { return lens.CheckPath(path) }

// hasEmptySegment reports whether a path that passed CheckPath ends with / or
// contains //.
func hasEmptySegment(path string) bool {
	return strings.HasSuffix(path, "/") || strings.Contains(path, "//")
}

// contents is what reading a folder has shown.
type contents struct {
	wire.Listing
	// dead has the names of links whose target cannot be opened, and of special files. They are
	// there, but the listing leaves them out.
	dead []string
	// twins has the names that several entries share, once for each. The listing leaves these out too.
	twins []string
	// allNames says that a name which is neither in the listing nor in dead or twins is certainly not
	// in the folder.
	allNames bool
}

// hasOnlyLeftOut reports whether the listing is empty only because it leaves out everything that is in
// the folder.
func (c contents) hasOnlyLeftOut() bool { return c.allNames && len(c.dead)+len(c.twins) > 0 }

// listFolder lists dir on an open backend and applies the completeness rules of
// docs/design/engine.md, section 7. It runs inside Do, so ctx carries the statistics
// group of the call.
func listFolder(ctx context.Context, f fs.Fs, dir string) (wire.Listing, error) {
	c, err := contentsOf(ctx, f, dir)
	if err != nil && !c.hasOnlyLeftOut() {
		return wire.Listing{}, err
	}
	if c.allNames && len(c.twins) == 0 {
		c.Dead = c.dead // the only names that are missing
	}
	c.FollowsLinks = slices.ContainsFunc(marked(ctx), func(o *opening) bool { return o.any(followsLinks) })
	return c.Listing, nil
}

// followsLinks reports whether a server can show the disk of a computer, where a folder can be a link. See wire.Listing.
func followsLinks(f fs.Fs) bool {
	switch f.(type) {
	case *ftp.Fs, *httpbackend.Fs, *sftp.Fs, *smb.Fs, *webdav.Fs:
		return true
	}
	return false
}

// contentsOf is listFolder with everything that is known about the folder. If the listing leaves out
// everything, there is an error and the names all the same.
func contentsOf(ctx context.Context, f fs.Fs, dir string) (contents, error) {
	if _, ok := f.(*internetarchive.Fs); ok && f.Root() == "" && dir == "" {
		// rclone answers with an empty list, without asking the server.
		return contents{}, wire.Errorf(wire.CodeRemoteError, "this provider cannot list its items; name one, as the root of the connection or in the path")
	}
	dir, err := ownPath(f, dir)
	if err != nil {
		return contents{}, err
	}
	listing, err := readFolder(ctx, f, dir)
	if isNotFound(err) {
		return contents{}, whyMissing(ctx, f, dir)
	}
	if err == nil {
		listing = withHidden(ctx, f, dir, listing)
	}
	if err != nil {
		err = mapError(lostFTP(err, marked(ctx)...), marked(ctx)...)
		if wire.CodeOf(err) == wire.CodeRemoteError {
			if file, _ := isFile(ctx, f, dir); file {
				return contents{}, errNotAFolder(f, dir)
			}
		}
		return listing, err
	}
	if len(listing.Entries) > 0 {
		return listing, nil
	}
	// For some backends, such as webdav, a file is a folder without entries.
	file, err := isFile(ctx, f, dir)
	if file {
		return contents{}, errNotAFolder(f, dir)
	}
	if err != nil && listing.Complete {
		return contents{}, wire.Errorf(wire.CodeRemoteError, "cannot tell whether %q is a file or an empty folder: %w", dir, err)
	}
	if reason := emptyRoot(f); reason != "" && dir == "" {
		listing.Complete, listing.allNames = false, false
		listing.Warnings = append(listing.Warnings, reason)
	}
	return listing, nil
}

// readFolder lists one folder. An error of the backend is returned as it is.
func readFolder(ctx context.Context, f fs.Fs, dir string) (contents, error) {
	stats := accounting.Stats(ctx)
	recorded := stats.GetErrors()
	start := time.Now()
	_, isSFTP := f.(*sftp.Fs)
	if ctx.Value(unhurriedKey{}) != nil {
		Patience(ctx, folderPatience)
	}
	if _, isS3 := f.(*s3.Fs); isS3 {
		ctx = WithStamps(ctx)
	}
	listing := contents{
		Listing:  wire.Listing{Entries: []wire.Entry{}, Complete: true, Warnings: []string{}},
		allNames: true,
	}
	unusable := 0
	disk, isLocal := f.(*local.Fs)
	var before os.FileInfo
	var mounts map[string]bool
	if isLocal {
		folder := pathOnDisk(disk, dir)
		before, _ = os.Stat(folder)
		_ = os.SameFile(before, before) // Windows looks up the number of the folder only now, and later another one can have the path
		if r := active.Load(); runtime.GOOS == "linux" && disk.Name() == wire.LocalID && r != nil && r.MountedIn != nil {
			mounts = r.MountedIn(folder)
		}
	}
	var count listCount
	add := func(entries fs.DirEntries) error {
		progress(ctx)
		for i, entry := range entries {
			if i > 0 && i%1000 == 0 { // some backends give all of a large folder at once
				progress(ctx)
			}
			if err := count.add(1, len(path.Base(entry.Remote()))); err != nil {
				return err
			}
			if entry.Remote() == dir {
				continue // some servers list the folder in itself
			}
			name, ok := entryName(f, dir, entry.Remote())
			if !ok {
				unusable++
				continue
			}
			if file, ok := entry.(fs.Object); ok && isSFTP && !file.Storable() {
				// A link that rclone could not follow, and which may be a folder, or a special
				// file (backend/sftp/sftp.go:1838).
				listing.dead = append(listing.dead, name)
				continue
			}
			listing.Entries = append(listing.Entries, newEntry(ctx, f, entry, name, start))
		}
		more(ctx, int64(count.names))
		return ctx.Err()
	}

	reading := ctx
	if isLocal {
		reading = &perThousand{Context: ctx}
	}
	if len(mounts) != 0 {
		if err := besideMounts(ctx, disk, dir, mounts, &listing); err != nil {
			return contents{}, err
		}
	} else if err := eachPart(reading, f, dir, add); err != nil {
		return contents{}, err
	}
	if isLocal {
		// rclone reads the names first and then looks at each. If the folder is moved or its
		// disk goes away meanwhile, it takes the rest of the files for deleted
		// (backend/local/local.go:756).
		if after, err := os.Stat(pathOnDisk(disk, dir)); err != nil || !os.SameFile(before, after) {
			return contents{}, wire.Errorf(wire.CodeRemoteError, "the folder %q has gone away while it was read", dir)
		}
	}

	var problem error
	errs := stats.GetErrors() - recorded
	if n := errs; n > 0 {
		// Some backends, such as local, only record what they could not read.
		problem = mapError(stats.GetLastError())
		listing.Complete, listing.allNames = false, false
		listing.Lost = fmt.Sprintf("%d errors while reading the folder, the last one: %v", n, stats.GetLastError())
		listing.Warnings = append(listing.Warnings, listing.Lost)
	}
	leftOut := func(n int, isLost bool, reason string) {
		if n == 0 {
			return
		}
		text := fmt.Sprintf("%d entries were left out because %s", n, reason)
		if isLost && listing.Lost == "" {
			listing.Lost = text
		}
		if problem == nil {
			problem = wire.Errorf(wire.CodeRemoteError, "%s", text)
		}
		listing.Complete = false
		listing.Warnings = append(listing.Warnings, text)
	}
	leftOut(unusable, true, "their names cannot be used in a path")
	leftOut(len(listing.dead), false, "they are links whose target cannot be opened, or special files")
	if isLocal && len(mounts) == 0 && (problem == nil || len(listing.Entries) > 0) {
		hidden, err := leftOutByLocal(disk, dir, listing.Entries)
		if err != nil {
			return contents{}, err
		}
		listing.Entries = append(listing.Entries, hidden...)
		for _, e := range hidden {
			if e.Kind == wire.Link && isOn(disk, "FollowSymlinks") { // then each of them is one of the errors
				errs--
			}
		}
	}
	listing.Entries, listing.twins = withoutTwins(f, listing.Entries)
	listing.Unseen = errs > 0 || unusable+len(listing.twins) > 0
	listing.allNames = listing.allNames && unusable == 0
	if n := len(listing.twins); n > 0 {
		leftOut(n, true, fmt.Sprintf("their paths, such as %q, lead to only one of several entries with this name", listing.twins[n-1]))
	}
	reasons := gaps(ctx)
	listing.allNames = listing.allNames && len(reasons) == 0
	if problem != nil && len(listing.Entries) == 0 {
		return listing, problem
	}
	for _, reason := range reasons {
		listing.Complete = false
		listing.Warnings = append(listing.Warnings, reason)
	}
	slices.SortStableFunc(listing.Entries, func(a, b wire.Entry) int { return strings.Compare(a.Name, b.Name) })
	return listing, nil
}

// On Linux rclone calls lstat on each child before it can filter names. A thread waiting for its own FUSE server can keep the device open
// even after SIGKILL. Read only the names first. Include links and special files here too, so no second directory read can ask the mount.
func besideMounts(ctx context.Context, disk *local.Fs, dir string, mounts map[string]bool, listing *contents) error {
	root, err := os.OpenRoot(pathOnDisk(disk, dir))
	if err != nil {
		return err
	}
	defer root.Close()
	f, err := root.Open(".")
	if err != nil {
		return err
	}
	defer f.Close()
	_, encoding := onDisk(disk)
	var count listCount
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		names, err := f.Readdirnames(1024)
		if err == io.EOF && len(names) == 0 {
			return nil
		}
		if err != nil && err != io.EOF {
			return err
		}
		progress(ctx)
		for _, raw := range names {
			name := encoding.ToStandardName(raw)
			remote := path.Join(dir, name)
			if _, ok := entryName(disk, dir, remote); !ok {
				return wire.Errorf(wire.CodeRemoteError, "a name in %q cannot be used in a path", dir)
			}
			if err := count.add(1, len(name)); err != nil {
				return err
			}
			e := withRawPath(wire.Entry{Name: name, Path: remote, Kind: wire.Folder})
			if !mounts[raw] {
				info, err := root.Lstat(raw)
				if errors.Is(err, os.ErrNotExist) {
					continue // deleted since its name was read, as the local backend takes it too. readFolder looks whether the folder itself is still there
				}
				if err != nil {
					// A missing child says nothing about the existence of the parent.
					return wire.Errorf(wire.CodeRemoteError, "cannot finish reading %q: %v", dir, err)
				}
				mode := info.Mode()
				switch {
				case mode.IsDir(), mode.IsRegular():
					if mode.IsRegular() {
						e.Kind, e.Size = wire.File, new(info.Size())
					}
					e.Mode = shownMode(mode)
					if at := info.ModTime().UTC(); SaysTime(at) {
						e.MTime = &at
					}
				case mode&os.ModeSymlink != 0:
					e.Kind = wire.Link
				default:
					e.Kind = wire.Special
				}
			}
			listing.Entries = append(listing.Entries, e)
		}
		more(ctx, int64(count.names))
	}
}

// entryName returns the name of an entry in dir. It is false for an entry that is not
// in dir, or whose path listFolder would refuse. A broken or hostile server can send
// such names, and an object store can hold keys that contain "..".
func entryName(f fs.Fs, dir, remote string) (string, bool) {
	name, ok := remote, true
	if dir != "" {
		name, ok = strings.CutPrefix(remote, dir+"/")
	}
	if !ok || strings.Contains(name, "/") || CheckPath(remote) != nil ||
		hasEmptySegment(remote) && !f.Features().DoubleSlash {
		return "", false
	}
	return name, true
}

// withRawPath adds the path in another form if JSON would damage it.
func withRawPath(e wire.Entry) wire.Entry { return lens.WithPath(e, e.Path) }

func newEntry(ctx context.Context, f fs.Fs, entry fs.DirEntry, name string, start time.Time) wire.Entry {
	e := withRawPath(wire.Entry{Name: name, Path: entry.Remote(), Kind: wire.File})
	if _, ok := entry.(fs.Directory); ok {
		e.Kind = wire.Folder
	} else if size := entry.Size(); size >= 0 {
		e.Size = &size
	}
	if e.Kind == wire.Folder || !f.Features().SlowModTime {
		e.MTime = modTime(ctx, f, entry, start)
	} else {
		e.Listed = listedTime(entry, start)
	}
	e.Mode = modeOf(entry)
	e.Stamp, e.Hash = saysOf(ctx, entry)
	return e
}

// modeOf returns wire.Entry.Mode. rclone keeps it in private fields, as for listedTime.
func modeOf(entry fs.DirEntry) uint32 {
	if o, isFile := entry.(fs.Object); isFile {
		if entry = fs.UnWrapObject(o); entry == nil {
			return 0
		}
	}
	kept := func(in any) os.FileMode { return os.FileMode(reflect.ValueOf(in).Elem().FieldByName("mode").Uint()) }
	switch o := entry.(type) {
	case folderOnSFTP:
		return shownMode(o.mode)
	case *sftp.Object:
		return uint32(kept(o).Perm()) // see newSFTPObject
	case *local.Object, *local.Directory:
		if runtime.GOOS != "windows" { // where rclone makes them up
			return shownMode(kept(o))
		}
	}
	return 0
}

// shownMode returns wire.Entry.Mode for a mode that somebody has really said. 0 means there that nobody has. So what nobody may use, such as
// a list of passwords that only root reads, looks as if only its owner may.
func shownMode(mode os.FileMode) uint32 {
	switch {
	case mode.Perm() != 0:
		return uint32(mode.Perm())
	case mode.IsDir():
		return 0o700
	}
	return 0o600
}

// SaysTime reports whether a time says anything. Backends have the zero time and the start of 1970 for one that they do not know. And JSON has only the
// years 0 to 9999: with any other one, which a damaged disk or a hostile server can show, nobody would get the list that it is in.
func SaysTime(t time.Time) bool {
	year := t.UTC().Year()
	return !t.IsZero() && t.Unix() != 0 && year >= 0 && year <= 9999
}

// modTime returns the modification time of an entry, or nil if there is none. Backends
// have three ways to say that: the zero time, the start of 1970 and the current time.
func modTime(ctx context.Context, f fs.Fs, entry fs.DirEntry, start time.Time) *time.Time {
	asked := time.Now()
	if f.Precision() == fs.ModTimeNotSupported {
		asked = start // the backend may have made the time up while it was listing
	}
	t := entry.ModTime(ctx)
	if isOnDisk(entry) && SaysTime(t) {
		// A disk makes nothing up. And the clock of Windows stands still for some milliseconds, so what was just written there has the time of
		// now. Without a time, it would be the same as an older file of its size.
		t = t.UTC()
		return &t
	}
	return knownTime(t, asked)
}

// isOnDisk reports whether something is on a disk of this computer, also below a wrapper such as crypt.
func isOnDisk(entry fs.DirEntry) bool {
	switch e := entry.(type) {
	case fs.Object:
		_, isLocal := fs.UnWrapObject(e).(*local.Object)
		return isLocal
	case *local.Directory:
		return true
	}
	return false
}

// knownTime returns nil for the times with which backends say that they know none. One of them is the current time, so nothing that is
// younger than asked counts.
func knownTime(t, asked time.Time) *time.Time {
	if !SaysTime(t) || !t.Before(asked) && !t.After(time.Now()) {
		return nil
	}
	t = t.UTC()
	return &t
}

// listedTime returns wire.Entry.Listed, without a question to the server. rclone keeps it in private fields, and a test fails when their
// names change.
func listedTime(entry fs.DirEntry, start time.Time) *time.Time {
	o, isFile := entry.(fs.Object)
	if !isFile {
		return nil
	}
	var at time.Time
	var step time.Duration
	switch o := fs.UnWrapObject(o).(type) {
	case *s3.Object:
		at = *(*time.Time)(reflect.ValueOf(o).Elem().FieldByName("lastModified").Addr().UnsafePointer())
		step = time.Second // the answer about one object has no parts of a second, and most lists have some
	case *ftp.Object:
		at = (*ftp.FileInfo)(reflect.ValueOf(o).Elem().FieldByName("info").UnsafePointer()).ModTime
		step = time.Minute
	default:
		return nil
	}
	known := knownTime(at, start)
	if known != nil {
		*known = known.Truncate(step)
	}
	return known
}

// whyMissing explains why rclone could not find dir. Several backends say "not found"
// whenever a lookup fails, also for a missing permission or an unmounted disk. So dir is
// only missing if a complete listing of the parent does not have that name, and if the
// backend is not one that leaves names out (see hiddenByLocal).
func whyMissing(ctx context.Context, f fs.Fs, dir string) error {
	progress(ctx) // the server has just answered
	entry, err := lookUp(ctx, f, dir)
	if err != nil {
		return err
	}
	if entry.Kind == wire.File {
		return errNotAFolder(f, dir)
	}
	if err := hiddenByLocal(f, dir); err != nil { // it knows more about a link
		return err
	}
	return wire.Errorf(wire.CodeRemoteError, "the folder %q is there but cannot be opened", shown(f, dir))
}

// WhyHidden explains why an FTP server does not show a name that starts with a dot.
const WhyHidden = "many FTP servers show names that start with a dot only if the option force_list_hidden of the connection is on"

// IsUnseen reports whether an error of Look means that the server has answered and does not show the
// name, but that it can be there all the same.
func IsUnseen(err error) bool { return lens.IsUnseen(err) }

// lookUp finds path by listing its parent.
func lookUp(ctx context.Context, f fs.Fs, path string) (wire.Entry, error) {
	entry, isDead, err := find(ctx, f, path)
	if err == nil && isDead {
		return wire.Entry{}, wire.Errorf(wire.CodeRemoteError, "%q is there but cannot be opened", shown(f, path))
	}
	return entry, err
}

// find is lookUp for all names that the server shows. A link whose target cannot be opened, or a
// special file, has no more than a name.
func find(ctx context.Context, f fs.Fs, path string) (entry wire.Entry, isDead bool, err error) {
	if path == "" {
		if disk, ok := f.(*local.Fs); ok { // of which there can be several in one connection, see OnDrive
			return wire.Entry{}, false, wire.Errorf(wire.CodeRemoteError, "%q was not found; perhaps its disk is not connected", filepath.ToSlash(ourNames.Usual(filepath.FromSlash(disk.Root()))))
		}
		return wire.Entry{}, false, wire.Errorf(wire.CodeRemoteError, "the root folder of the connection was not found")
	}
	parent, name := "", path
	if i := strings.LastIndex(path, "/"); i >= 0 {
		parent, name = path[:i], path[i+1:]
	}
	listing, err := contentsOf(ctx, f, parent)
	if slices.Contains(listing.dead, name) {
		return withRawPath(wire.Entry{Name: name, Path: path, Kind: wire.Link}), true, nil
	}
	if err != nil && !listing.hasOnlyLeftOut() {
		return wire.Entry{}, false, err // also if the parent does not exist or is a file
	}
	var found wire.Entry
	for _, entry := range listing.Entries {
		// Object stores can have a file and a folder of the same name.
		if entry.Path == path && entry.Kind != wire.Foreign && found.Kind != wire.Folder {
			found = entry
		}
	}
	switch {
	case found.Kind != "":
		return found, false, nil
	case slices.Contains(listing.twins, name):
		return wire.Entry{}, false, wire.Errorf(wire.CodeRemoteError, "cannot tell which %q is meant, because several entries have this name", path)
	case !listing.allNames:
		reason := strings.Join(listing.Warnings, "; ")
		if _, isFTP := f.(*ftp.Fs); isFTP && strings.HasPrefix(name, ".") {
			reason = WhyHidden // the usual reason, and one that the user can do something about
		}
		return wire.Entry{}, false, wire.Errorf(wire.CodeRemoteError, "%w", wire.Unseen(fmt.Sprintf("cannot tell whether %q exists: %s", path, reason)))
	}
	if err := hiddenByLocal(f, path); err != nil {
		return wire.Entry{}, false, err
	}
	return wire.Entry{}, false, errMissing(f, path)
}

func errMissing(f fs.Fs, path string) error {
	return wire.Errorf(wire.CodePathNotFound, "%q does not exist", shown(f, path))
}

// checkFolder returns nil only if dir is certainly a folder. Most backends say so without
// reading it. The error is path_not_found only if that is certain.
func checkFolder(ctx context.Context, f fs.Fs, dir string) error {
	dir, err := ownPath(f, dir)
	if err != nil {
		return err
	}
	// Not every backend expects a question about the root.
	_, isSFTP := f.(*sftp.Fs)
	if dir != "" || isSFTP || f.Features().IsLocal {
		_, err := newObject(ctx, f, dir)
		if errors.Is(err, fs.ErrorIsDir) {
			return nil
		} else if err != nil && (ctx.Err() != nil || isSignInFailure(err)) {
			return err // a list would keep another connection waiting, or send the wrong password once more
		}
		if errors.Is(err, fs.ErrorObjectNotFound) && isSFTP && dir != "" { // whose folder above can take minutes
			progress(ctx)
			if _, err := lstatOnServer(ctx, f, dir); errors.Is(err, os.ErrNotExist) {
				return errMissing(f, dir)
			}
		}
	}
	_, err = listFolder(ctx, f, dir)
	return err
}

// isFile reports whether path is certainly a file. NewObject is quick, but http for
// example takes a folder for a file, so the parent has to confirm it. The error says why
// nobody knows, and is nil if path is no file.
func isFile(ctx context.Context, f fs.Fs, path string) (bool, error) {
	if path == "" || hasEmptySegment(path) {
		return false, nil
	}
	if _, err := newObject(ctx, f, path); err != nil {
		// Object stores have no folders to mistake for files, and say 403 instead of 404 to
		// a user who may list but not read.
		if isNotFound(err) || errors.Is(err, fs.ErrorIsDir) || errors.Is(err, fs.ErrorNotAFile) || f.Features().BucketBased {
			err = nil
		}
		return false, err
	}
	progress(ctx) // the server has just answered
	entry, err := lookUp(ctx, f, path)
	return entry.Kind == wire.File, err
}

// shown is a path as people write it. Those in the API have no slash in front, also if they begin at the
// root of this computer.
func shown(f fs.Fs, path string) string {
	if disk, ok := f.(*local.Fs); ok {
		return shownOnDisk(disk.Root(), path)
	}
	return path
}

// Shown is a path of the backend as people write it.
func (b *Backend) Shown(path string) string { return shown(b.Fs, path) }

func errNotAFolder(f fs.Fs, path string) error {
	return wire.Errorf(wire.CodeNotAFolder, "%q is a file", shown(f, path))
}

// isNotFound is only true for an error of the backend itself, not for one that this
// package has already explained.
func isNotFound(err error) bool {
	var known *wire.Error
	if errors.As(err, &known) {
		return false
	}
	return errors.Is(err, fs.ErrorDirNotFound) || errors.Is(err, fs.ErrorObjectNotFound) || isMissing(err)
}
