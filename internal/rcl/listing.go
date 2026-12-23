package rcl

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/ftp"
	"github.com/rclone/rclone/backend/internetarchive"
	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/accounting"
	"github.com/rclone/rclone/lib/encoder"
)

// CheckPath refuses paths that are wrong for every backend, with bad_request. It does not need
// the connection, so it can come before anything is asked of a server. Backend.Path knows more.
func CheckPath(path string) error {
	reason := ""
	switch {
	case strings.HasPrefix(path, "/"):
		reason = "must not start with /, because it is relative to the root of the connection"
	case strings.ContainsRune(path, 0):
		reason = "must not contain a NUL character"
	default:
		for segment := range strings.SplitSeq(path, "/") {
			// Some values of the option "encoding" make rclone turn look-alike characters
			// into dots and slashes, and the path would leave the root of the connection.
			// In a real name with such characters rclone puts a quote sign before them.
			// A server on Windows takes a backslash for a slash.
			isSeparator := func(c rune) bool { return c == '/' || c == '\\' }
			for part := range strings.FieldsFuncSeq(encoder.Standard.Decode(segment), isSeparator) {
				if part == "." || part == ".." {
					reason = "must not contain . or .."
				}
			}
		}
	}
	if reason == "" {
		return nil
	}
	return wire.Errorf(wire.CodeBadRequest, "the path %s", reason).WithField("path")
}

// hasEmptySegment reports whether a path that passed CheckPath ends with / or
// contains //.
func hasEmptySegment(path string) bool {
	return strings.HasSuffix(path, "/") || strings.Contains(path, "//")
}

// listFolder lists dir on an open backend and applies the completeness rules of
// docs/design/engine.md, section 7. It runs inside Do, so ctx carries the statistics
// group of the call.
func listFolder(ctx context.Context, f fs.Fs, dir string) (wire.Listing, error) {
	if _, ok := f.(*internetarchive.Fs); ok && f.Root() == "" && dir == "" {
		// rclone answers with an empty list, without asking the server.
		return wire.Listing{}, wire.Errorf(wire.CodeRemoteError, "this provider cannot list its items; name one, as the root of the connection or in the path")
	}
	dir, err := ownPath(f, dir)
	if err != nil {
		return wire.Listing{}, err
	}
	listing, err := readFolder(ctx, f, dir)
	if isNotFound(err) {
		return wire.Listing{}, whyMissing(ctx, f, dir)
	}
	if err != nil {
		err = mapError(err)
		if wire.CodeOf(err) == wire.CodeRemoteError {
			if file, _ := isFile(ctx, f, dir); file {
				err = errNotAFolder(dir)
			}
		}
		return wire.Listing{}, err
	}
	if len(listing.Entries) > 0 {
		return listing, nil
	}
	// For some backends, such as webdav, a file is a folder without entries.
	file, err := isFile(ctx, f, dir)
	if file {
		return wire.Listing{}, errNotAFolder(dir)
	}
	if err != nil && listing.Complete {
		return wire.Listing{}, wire.Errorf(wire.CodeRemoteError, "cannot tell whether %q is a file or an empty folder: %w", dir, err)
	}
	if reason := emptyRoot(f); reason != "" && dir == "" {
		listing.Complete = false
		listing.Warnings = append(listing.Warnings, reason)
	}
	return listing, nil
}

// readFolder lists one folder. An error of the backend is returned as it is.
func readFolder(ctx context.Context, f fs.Fs, dir string) (wire.Listing, error) {
	stats := accounting.Stats(ctx)
	recorded := stats.GetErrors()
	start := time.Now()
	listing := wire.Listing{Entries: []wire.Entry{}, Complete: true, Warnings: []string{}}
	unusable, unknown := 0, 0
	_, isSFTP := f.(*sftp.Fs)
	disk, isLocal := f.(*local.Fs)
	var before os.FileInfo
	if isLocal {
		before, _ = os.Stat(pathOnDisk(disk, dir))
	}
	add := func(entries fs.DirEntries) error {
		progress(ctx)
		for _, entry := range entries {
			if entry.Remote() == dir {
				continue // some servers list the folder in itself
			}
			if file, ok := entry.(fs.Object); ok && isSFTP && !file.Storable() {
				// A link that rclone could not follow, and which may be a folder, or a special
				// file (backend/sftp/sftp.go:1838).
				unknown++
				continue
			}
			name, ok := entryName(f, dir, entry.Remote())
			if !ok {
				unusable++
				continue
			}
			listing.Entries = append(listing.Entries, newEntry(ctx, f, entry, name, start))
		}
		return ctx.Err()
	}

	var err error
	if listP := f.Features().ListP; listP != nil {
		err = listP(ctx, dir, add)
	} else {
		var entries fs.DirEntries
		if entries, err = f.List(ctx, dir); err == nil {
			err = add(entries)
		}
	}
	if err != nil {
		return wire.Listing{}, err
	}
	if isLocal {
		// rclone reads the names first and then looks at each. If the folder is moved or its
		// disk goes away meanwhile, it takes the rest of the files for deleted
		// (backend/local/local.go:756).
		if after, err := os.Stat(pathOnDisk(disk, dir)); err != nil || !os.SameFile(before, after) {
			return wire.Listing{}, wire.Errorf(wire.CodeRemoteError, "the folder %q has gone away while it was read", dir)
		}
	}

	var problem error
	if n := stats.GetErrors() - recorded; n > 0 {
		// Some backends, such as local, only record what they could not read.
		problem = mapError(stats.GetLastError())
		listing.Complete = false
		listing.Warnings = append(listing.Warnings, fmt.Sprintf("%d errors while reading the folder, the last one: %v", n, stats.GetLastError()))
	}
	leftOut := func(n int, reason string) {
		if n == 0 {
			return
		}
		text := fmt.Sprintf("%d entries were left out because %s", n, reason)
		if problem == nil {
			problem = wire.Errorf(wire.CodeRemoteError, "%s", text)
		}
		listing.Complete = false
		listing.Warnings = append(listing.Warnings, text)
	}
	leftOut(unusable, "their names cannot be used in a path")
	leftOut(unknown, "they are links whose target cannot be opened, or special files")
	if isLocal && (problem == nil || len(listing.Entries) > 0) {
		hidden, err := leftOutByLocal(disk, dir, listing.Entries)
		if err != nil {
			return wire.Listing{}, err
		}
		listing.Entries = append(listing.Entries, hidden...)
	}
	var twins int
	var twin string
	listing.Entries, twins, twin = withoutTwins(f, listing.Entries)
	leftOut(twins, fmt.Sprintf("their paths, such as %q, lead to only one of several entries with this name", twin))
	if problem != nil && len(listing.Entries) == 0 {
		return wire.Listing{}, problem
	}
	for _, reason := range gaps(ctx) {
		listing.Complete = false
		listing.Warnings = append(listing.Warnings, reason)
	}
	slices.SortStableFunc(listing.Entries, func(a, b wire.Entry) int { return strings.Compare(a.Name, b.Name) })
	return listing, nil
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
func withRawPath(e wire.Entry) wire.Entry {
	if !utf8.ValidString(e.Path) {
		e.PathB64 = base64.RawURLEncoding.EncodeToString([]byte(e.Path))
	}
	return e
}

func newEntry(ctx context.Context, f fs.Fs, entry fs.DirEntry, name string, start time.Time) wire.Entry {
	e := withRawPath(wire.Entry{Name: name, Path: entry.Remote(), Kind: wire.File})
	if _, ok := entry.(fs.Directory); ok {
		e.Kind = wire.Folder
	} else if size := entry.Size(); size >= 0 {
		e.Size = &size
	}
	if e.Kind == wire.Folder || !f.Features().SlowModTime {
		e.MTime = modTime(ctx, f, entry, start)
	}
	return e
}

// modTime returns the modification time of an entry, or nil if there is none. Backends
// have three ways to say that: the zero time, the start of 1970 and the current time.
func modTime(ctx context.Context, f fs.Fs, entry fs.DirEntry, start time.Time) *time.Time {
	asked := time.Now()
	if f.Precision() == fs.ModTimeNotSupported {
		asked = start // the backend may have made the time up while it was listing
	}
	t := entry.ModTime(ctx)
	if t.IsZero() || t.Unix() == 0 || !t.Before(asked) && !t.After(time.Now()) {
		return nil
	}
	t = t.UTC()
	return &t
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
		return errNotAFolder(dir)
	}
	if err := hiddenByLocal(f, dir); err != nil { // it knows more about a link
		return err
	}
	return wire.Errorf(wire.CodeRemoteError, "the folder %q is there but cannot be opened", dir)
}

// WhyHidden explains why an FTP server does not show a name that starts with a dot.
const WhyHidden = "many FTP servers show names that start with a dot only if the option force_list_hidden of the connection is on"

// lookUp finds path by listing its parent.
func lookUp(ctx context.Context, f fs.Fs, path string) (wire.Entry, error) {
	if path == "" {
		return wire.Entry{}, wire.Errorf(wire.CodeRemoteError, "the root folder of the connection was not found")
	}
	parent := ""
	if i := strings.LastIndex(path, "/"); i >= 0 {
		parent = path[:i]
	}
	listing, err := listFolder(ctx, f, parent)
	if err != nil {
		return wire.Entry{}, err // also if the parent does not exist or is a file
	}
	var found wire.Entry
	for _, entry := range listing.Entries {
		// Object stores can have a file and a folder of the same name.
		if entry.Path == path && found.Kind != wire.Folder {
			found = entry
		}
	}
	switch {
	case found.Kind != "":
		return found, nil
	case !listing.Complete:
		reason := strings.Join(listing.Warnings, "; ")
		if _, isFTP := f.(*ftp.Fs); isFTP && strings.HasPrefix(path[strings.LastIndex(path, "/")+1:], ".") {
			reason = WhyHidden // the usual reason, and one that the user can do something about
		}
		return wire.Entry{}, wire.Errorf(wire.CodeRemoteError, "cannot tell whether %q exists: %s", path, reason)
	}
	if err := hiddenByLocal(f, path); err != nil {
		return wire.Entry{}, err
	}
	return wire.Entry{}, wire.Errorf(wire.CodePathNotFound, "%q does not exist", path)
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
		if _, err := f.NewObject(ctx, dir); errors.Is(err, fs.ErrorIsDir) {
			return nil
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
	if _, err := f.NewObject(ctx, path); err != nil {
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

func errNotAFolder(path string) error {
	return wire.Errorf(wire.CodeNotAFolder, "%q is a file", path)
}

// isNotFound is only true for an error of the backend itself, not for one that this
// package has already explained.
func isNotFound(err error) bool {
	var known *wire.Error
	if errors.As(err, &known) {
		return false
	}
	return errors.Is(err, fs.ErrorDirNotFound) || errors.Is(err, fs.ErrorObjectNotFound) || errors.Is(err, os.ErrNotExist)
}
