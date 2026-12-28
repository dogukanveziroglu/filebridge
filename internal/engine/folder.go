package engine

import (
	"context"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// newFolderLimit is the time for a new folder. The queue would wait longer for a server, but here
// somebody waits for the answer.
const newFolderLimit = time.Minute

// NewFolder makes a folder and returns it as a listing shows it.
func (c *realCore) NewFolder(ctx context.Context, id string, n wire.NewFolder) (wire.Entry, error) {
	in, err := c.Get(id)
	if err == nil {
		err = checkFiles("path", in)
	}
	if err != nil {
		return wire.Entry{}, err
	}
	at := wire.Location{Connection: id, Path: n.Path}
	refuse := func(code wire.Code, format string, args ...any) (wire.Entry, error) {
		return wire.Entry{}, wire.Errorf(code, format, args...).WithField("path")
	}
	switch {
	case n.Path == "":
		return refuse(wire.CodeBadRequest, "a new folder needs a name")
	case strings.Contains("/"+n.Path+"/", "//"):
		return refuse(wire.CodeBadRequest, "the path must not contain empty names, or begin or end with /")
	case isReserved(n.Path):
		return refuse(wire.CodeBadRequest, "%s", reservedText(n.Path))
	}
	if err := checkPath("path", n.Path); err != nil {
		return wire.Entry{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, newFolderLimit)
	defer cancel()
	isTop := false // a bucket or a share
	err = c.runtime.Use(ctx, []string{id}, func(_ context.Context, b []*rcl.Backend) error {
		f := b[0].Fs
		isTop = f.Features().BucketBased && !strings.Contains(strings.Trim(f.Root()+"/"+n.Path, "/"), "/")
		return nil
	})
	if err != nil {
		return wire.Entry{}, err
	}
	if isTop {
		return refuse(wire.CodeBadRequest, "a bucket or a share can only be made at the server itself")
	}
	names, err := c.files.Names(ctx, id)
	if err != nil {
		return wire.Entry{}, err
	}
	if names.VirtualFolders {
		return refuse(wire.CodeBadRequest, "This storage has no empty folders. A folder appears with the first file in it.")
	}

	above, name := wire.Location{Connection: id}, n.Path
	if i := strings.LastIndex(n.Path, "/"); i >= 0 {
		above.Path, name = n.Path[:i], n.Path[i+1:]
	}
	// The list says it also for servers that ignore case, or that take a file for a folder. If the folder
	// above is missing, and from FTP that is no clear answer, MakeFolder finds out what to make.
	listing, err := c.files.List(ctx, above)
	if code := wire.CodeOf(err); err != nil && !(n.Parents && (code == wire.CodePathNotFound || code == wire.CodeRemoteError)) {
		return wire.Entry{}, err
	}
	for _, entry := range listing.Entries {
		if !isSameName(entry.Name, name, names.IgnoreCase) {
			continue
		}
		if n.Parents && entry.Kind == wire.Folder {
			return entry, nil
		}
		return refuse(wire.CodeExists, "there is already something called %q in this folder", entry.Name)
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
	}
	// It is there, but the list of an FTP server, for example, may not show it.
	return wire.Entry{Name: name, Path: n.Path, Kind: wire.Folder}, nil
}

// isSameName compares names as the queue does.
func isSameName(a, b string, ignoreCase bool) bool {
	a, b = norm.NFC.String(a), norm.NFC.String(b)
	return a == b || ignoreCase && strings.EqualFold(a, b)
}
