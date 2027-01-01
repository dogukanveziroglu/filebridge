package engine

import (
	"context"
	"errors"
	"strings"
	"syscall"
	"time"

	"golang.org/x/text/unicode/norm"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// newLimit is the time for a new folder or a new file. The queue would wait longer for a server, but here
// somebody waits for the answer.
const newLimit = time.Minute

// newThing is a folder or a file that somebody wants to make.
type newThing struct {
	at, above wire.Location
	name      string
	isInStore bool // the server is an object store with names of its own for folders, see wire.Connection.Counts
	inList    bool // the names in the root of the connection at the server are those of buckets
}

// refuseNew returns an error about the path of the request.
func refuseNew(code wire.Code, format string, args ...any) error {
	return wire.Errorf(code, format, args...).WithField("path")
}

func errTaken(name string) error {
	return refuseNew(wire.CodeExists, "there is already something called %q in this folder", name)
}

// checkNew refuses a path at which nothing new can be, whatever is there. kind is "folder" or "file".
func (c *realCore) checkNew(ctx context.Context, id, path string, kind wire.EntryKind) (newThing, error) {
	n := newThing{at: wire.Location{Connection: id, Path: path}, above: wire.Location{Connection: id}, name: path}
	connection, err := c.Get(id)
	if err == nil {
		err = checkFiles("path", connection)
	}
	if err != nil {
		return n, err
	}
	switch {
	case path == "":
		err = refuseNew(wire.CodeBadRequest, "a new %s needs a name", kind)
	case strings.Contains("/"+path+"/", "//"):
		err = refuseNew(wire.CodeBadRequest, "the path must not contain empty names, or begin or end with /")
	case isReserved(path):
		err = refuseNew(wire.CodeBadRequest, "%s", reservedText(path))
	default:
		err = checkPath("path", path)
	}
	if err == nil {
		err = c.checkDrive(ctx, "path", n.at, false)
	}
	if err == nil {
		err = c.notInVolume(ctx, id, path)
	}
	if err == nil {
		err = c.queue.IsFree(ctx, n.at, kind)
	}
	if err != nil {
		return n, err
	}
	if i := strings.LastIndex(path, "/"); i >= 0 {
		n.above.Path, n.name = path[:i], path[i+1:]
	}
	if err := c.files.past("path", n.at, kind); err != nil {
		return n, err
	}
	p, err := c.files.toChange(ctx, n.at, kind, false)
	if err != nil {
		return n, wire.AboutField(err, "path")
	}
	if p.Parts != nil { // a part of a combine that is one itself, and has no server
		return n, errTaken(n.name)
	}
	if connection, err = c.Get(p.Connection); err != nil {
		return n, err
	}
	n.isInStore, n.inList = connection.Counts, listsBuckets(connection)
	if connection.Vault != nil { // what is at its server lies between, and nobody sees that here
		return n, nil
	}
	isTop := false // beside the buckets or the shares
	err = c.runtime.Use(ctx, []string{c.runtime.Anywhere(p.Connection)}, func(_ context.Context, b []*rcl.Backend) error {
		f := b[0].Fs
		isTop = f.Features().BucketBased && !strings.Contains(strings.Trim(f.Root()+"/"+p.Path, "/"), "/")
		return nil
	})
	switch {
	case err != nil:
		return n, err
	case isTop && kind == wire.File:
		err = refuseNew(wire.CodeBadRequest, "a file can only be in a bucket or a share; choose one of them first")
	case isTop:
		err = refuseNew(wire.CodeBadRequest, "a bucket or a share can only be made at the server itself")
	}
	return n, err
}

// NewFolder makes a folder and returns it as a listing shows it.
func (c *realCore) NewFolder(ctx context.Context, id string, n wire.NewFolder) (wire.Entry, error) {
	ctx, cancel := context.WithTimeout(ctx, newLimit)
	defer cancel()
	it, err := c.checkNew(ctx, id, n.Path, wire.Folder)
	if err != nil {
		return wire.Entry{}, err
	}
	at, above, name := it.at, it.above, it.name
	if it.isInStore {
		switch err := c.newFolderInStore(ctx, at, it.inList, n.Parents); {
		case err == nil:
			return wire.Entry{Name: name, Path: n.Path, Kind: wire.Folder}, nil
		case errors.Is(err, queue.ErrExists):
			return wire.Entry{}, errTaken(name)
		case !errors.Is(err, errors.ErrUnsupported):
			return wire.Entry{}, err
		}
	}
	names, err := c.files.Names(ctx, it.above)
	if err != nil {
		return wire.Entry{}, err
	}
	if names.VirtualFolders {
		return wire.Entry{}, refuseNew(wire.CodeBadRequest, "This storage has no empty folders. A folder appears with the first file in it.")
	}

	// The list says it also for servers that ignore case, or that take a file for a folder. If the folder
	// above is missing, and from FTP that is no clear answer, MakeFolder finds out what to make.
	listing, err := c.files.List(ctx, above)
	if code := wire.CodeOf(err); err != nil && !(n.Parents && (code == wire.CodePathNotFound || code == wire.CodeRemoteError)) {
		return wire.Entry{}, err
	}
	if entry := namedIn(listing, name, names); entry != nil {
		if n.Parents && entry.Kind == wire.Folder {
			return *entry, nil
		}
		return wire.Entry{}, errTaken(entry.Name)
	}
	if err := c.files.MakeFolder(ctx, at); err != nil {
		return wire.Entry{}, err
	}
	made, err := c.files.Stat(ctx, at)
	switch {
	case err == nil:
		return made, nil
	case wire.CodeOf(err) == wire.CodePathNotFound:
		return wire.Entry{}, wire.Errorf(wire.CodeRemoteError, "the server has reported no problem, but the folder %q is not there", n.Path)
	case errors.Is(err, syscall.ENAMETOOLONG): // rclone takes the answer of an FTP server to that for "it exists already"
		return wire.Entry{}, wire.AboutField(err, "path")
	}
	// It is there, but the list of an FTP server, for example, may not show it.
	return wire.Entry{Name: name, Path: n.Path, Kind: wire.Folder}, nil
}

// NewFile makes an empty file and returns it as a listing shows it. It replaces nothing.
func (c *realCore) NewFile(caller context.Context, id string, n wire.NewFile) (wire.Entry, error) {
	ctx, cancel := context.WithTimeout(caller, newLimit)
	defer cancel()
	it, err := c.checkNew(ctx, id, n.Path, wire.File)
	if err != nil {
		return wire.Entry{}, err
	}
	if it.isInStore {
		// It asks for the name itself, with fewer requests than the list of a large folder needs.
		err = c.foldersInStore(ctx, it.at, it.inList, false)
	} else {
		var names queue.Names
		var listing wire.Listing
		names, err = c.files.Names(ctx, it.above)
		if err == nil && names.VirtualFolders {
			// The list of a folder that is further below a file is only empty.
			err = c.foldersInStore(ctx, it.above, it.inList, false)
		}
		if err == nil {
			listing, err = c.files.List(ctx, it.above)
		}
		if entry := namedIn(listing, it.name, names); entry != nil && err == nil {
			return wire.Entry{}, errTaken(entry.Name)
		}
	}
	if err != nil {
		return wire.Entry{}, err
	}
	made, err := c.files.NewFile(ctx, it.at, nil)
	switch {
	case err == nil:
		return made, nil
	case errors.Is(err, queue.ErrExists):
		return wire.Entry{}, errTaken(it.name)
	case errors.As(err, new(*queue.Refused)), caller.Err() != nil:
		return wire.Entry{}, err
	}
	// Perhaps only the answer was lost. The name was free, so an empty file there is the new one, or as good as that.
	ctx, stop := context.WithTimeout(caller, moreLimit)
	defer stop()
	if found, lookErr := c.files.Look(ctx, it.at); lookErr == nil && found.Kind == wire.File && found.Size != nil && *found.Size == 0 {
		return found, nil
	}
	return wire.Entry{}, err
}

// namedIn returns what has a name in a folder, or nil.
func namedIn(listing wire.Listing, name string, names queue.Names) *wire.Entry {
	for _, entry := range listing.Entries {
		if entry.Kind != wire.Foreign && isSameName(entry.Name, name, names.IgnoreCase) { // that one has another name at the server
			return &entry
		}
	}
	return nil
}

// newFolderInStore is NewFolder for an object store, where a folder is an empty object, or only the beginning of names. So
// the folder above is never missing. But a file can have its name, and if a folder had it too, nobody could move or delete
// one of the two with filebridge. For inList, see newThing.
func (c *realCore) newFolderInStore(ctx context.Context, at wire.Location, inList, parents bool) error {
	if err := c.files.CanBeFolder(ctx, at); err != nil { // or those above it would be made for nothing
		return err
	}
	if err := c.foldersInStore(ctx, at, inList, parents); err != nil {
		return err
	}
	err := c.files.NewFolder(ctx, at)
	if parents && errors.Is(err, queue.ErrExists) {
		if _, err := c.files.Folder(ctx, at); err == nil {
			return nil
		}
	}
	return err
}

// foldersInStore refuses a path below a file of an object store. With parents, it makes the folders on the way.
func (c *realCore) foldersInStore(ctx context.Context, at wire.Location, inList, parents bool) error {
	for i, char := range at.Path {
		above := wire.Location{Connection: at.Connection, Path: at.Path[:i]}
		if char != '/' {
			continue
		}
		if p, err := c.files.Below(ctx, above, wire.Folder); err != nil {
			return err
		} else if inList && !strings.Contains(p.Path, "/") { // a bucket, or a connection with all of them that is a part of a combine
			continue
		}
		if _, err := c.files.Folder(ctx, above); err != nil && wire.CodeOf(err) != wire.CodePathNotFound {
			return err
		}
		if !parents {
			continue
		}
		if err := c.files.NewFolder(ctx, above); err != nil && !errors.Is(err, queue.ErrExists) {
			return err
		}
	}
	return nil
}

// isSameName compares names as the queue does.
func isSameName(a, b string, ignoreCase bool) bool {
	a, b = norm.NFC.String(a), norm.NFC.String(b)
	return a == b || ignoreCase && strings.EqualFold(a, b)
}
