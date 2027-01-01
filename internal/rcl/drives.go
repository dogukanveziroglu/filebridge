package rcl

import (
	"path"
	"path/filepath"
	"runtime"
	"strings"

	ourNames "github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/lib/encoder"
)

// This file is about the built-in connection on Windows. This computer has no root folder there, but a list of drives, and rclone can open
// only one of them. So for the backends each drive is a connection of its own, with an id that no saved one can have, and whoever has a
// place of the built-in connection asks OnDrive where that is. Nothing is opened with the built-in id itself: a path such as "C:/Users"
// would lead to a folder with the name "C：" on the drive on which the engine happens to run.

// Drives are what a system has in place of one root folder.
type Drives interface {
	// Names returns those that are there, such as "C:". There need not be a disk in each of them.
	Names() ([]string, error)
	// System returns the one that is always there.
	System() string
	// Root returns the folder of a drive as rclone opens it. The drive need not be there.
	Root(drive string) string
	// Path returns the path that a full one of this computer has in the built-in connection. ok is false if it is on none of the drives.
	Path(full string) (path string, ok bool)
}

// beforeDrive begins the id of a drive. No saved connection has a slash in its id, see store.Sealed.
const beforeDrive = wire.LocalID + "/"

// Place is where the backends have a place of a connection.
type Place struct {
	wire.Location
	drive  string // as the caller has written it, or "" for all other places
	isList bool
}

// IsList says that the place is the list of the drives. No disk has that.
func (p Place) IsList() bool { return p.isList }

// IsDrive says that the place is a whole drive.
func (p Place) IsDrive() bool { return p.drive != "" && p.Path == "" }

// Back returns a path of the backend as the caller of OnDrive writes it.
func (p Place) Back(path string) string {
	switch {
	case p.drive == "":
		return path
	case path == "":
		return p.drive
	}
	return p.drive + "/" + path
}

// Entry is Back for an entry, if there is one. A whole drive has no name of its own there.
func (p Place) Entry(e wire.Entry) wire.Entry {
	if p.drive == "" || e.Kind == "" {
		return e
	}
	if e.Path == "" && e.Name == "" {
		e.Name = p.drive
	}
	return WithPath(e, p.Back(e.Path))
}

// Listing is Entry for everything in a list that names something.
func (p Place) Listing(l wire.Listing) wire.Listing {
	if p.drive == "" {
		return l
	}
	for i, entry := range l.Entries {
		l.Entries[i] = p.Entry(entry)
	}
	for i, warning := range l.Warnings {
		l.Warnings[i] = p.Text(warning)
	}
	l.Lost = p.Text(l.Lost)
	return l
}

// Text returns a text for people with the paths of the built-in connection in place of those on the drive. others are more places that it
// can name, and can be on another one. If both drives have what it names, it is about p.
func (p Place) Text(text string, others ...Place) string {
	var all []lens.Place
	for _, one := range append([]Place{p}, others...) {
		if one.drive != "" { // the thing itself, what is beside it, and everything else that begins in the same folder
			for _, folder := range []string{one.Path, path.Dir("/" + one.Path)[1:], ""} {
				all = append(all, lens.Renamed(one.Path, one.Back(one.Path), folder))
			}
		}
	}
	if len(all) == 0 {
		return text
	}
	return lens.Place{}.Text(ourNames.PathsIn(text), all...)
}

// Error is Text for an error.
func (p Place) Error(err error, others ...Place) error {
	return lens.WithText(err, func(text string) string { return p.Text(text, others...) })
}

// HasDrives reports whether the built-in connection begins with a list of drives.
func (r *Runtime) HasDrives() bool { return r.drives != nil }

// OnDrive returns where the backends have a place. That is the place itself, except for one of the built-in connection on Windows.
func (r *Runtime) OnDrive(at wire.Location) (Place, error) {
	if at.Connection != wire.LocalID || r.drives == nil {
		return Place{Location: at}, nil
	}
	if at.Path == "" {
		return Place{Location: at, isList: true}, nil
	}
	drive, rest, ok := ourNames.CutDrive(at.Path)
	switch {
	case ok:
		return Place{Location: wire.Location{Connection: beforeDrive + drive, Path: rest}, drive: at.Path[:len(drive)]}, nil
	case ourNames.IsNetworkPath(at.Path):
		return Place{}, wire.Errorf(wire.CodeBadRequest, "%s", NetworkPath(at.Path)).WithField("path")
	}
	return Place{}, wire.Errorf(wire.CodeBadRequest, "%q does not begin with a drive of this computer, as C:/Users does", at.Path).WithField("path")
}

// FromDisk returns where a file of this computer is in the built-in connection. ok is false if it is on none of its drives.
func (r *Runtime) FromDisk(full string) (at wire.Location, ok bool) {
	path, ok := strings.CutPrefix(filepath.ToSlash(full), "/")
	if r.drives != nil {
		path, ok = r.drives.Path(full)
	}
	if !ok {
		return wire.Location{}, false
	}
	return wire.Location{Connection: wire.LocalID, Path: PathFromDisk(path)}, true
}

// pathOnDrive returns the full path of one in the built-in connection, see lens.Table.OnDisk.
func (r *Runtime) pathOnDrive(path string) (string, error) {
	place, err := r.OnDrive(wire.Location{Connection: wire.LocalID, Path: path})
	if err != nil {
		return "", err
	}
	if place.IsList() {
		return "", wire.Errorf(wire.CodeBadRequest, "rclone cannot open all drives of this computer as one folder; choose one of them, or a folder on it")
	}
	root, _ := r.rootOfDrive(place.Connection)
	return strings.TrimSuffix(root, "/") + "/" + place.Path, nil // with the slash also for a whole drive, or it would be the folder in which that was left
}

// OnDisk is Backend.OnDisk for a place on a drive, without a look at the drive. To open its backend would be one already, and the drive can be one
// that this engine shows itself.
func (r *Runtime) OnDisk(p Place) (string, error) {
	root, isDrive := r.rootOfDrive(p.Connection)
	if !isDrive {
		return "", wire.Errorf(wire.CodeInternal, "%q is no drive of this computer", p.Connection)
	}
	if hasEmptySegment(p.Path) {
		return "", wire.Errorf(wire.CodeBadRequest, "the path must not contain empty names or end with /").WithField("path")
	}
	path := p.Path
	if !localEncoding.Has(encoder.EncodeSlash) {
		path = exactPath(path)
	}
	if runtime.GOOS == "windows" {
		root = `\\?\` + root // as rclone does it, so that a path can be long
	}
	return filepath.Join(filepath.FromSlash(root), filepath.FromSlash(localEncoding.FromStandardPath(path))), nil
}

// NetworkPath says why the path of a shared folder does not lead anywhere in the built-in connection.
func NetworkPath(path string) string {
	if ours := `\\filebridge\`; len(path) > len(ours) && strings.EqualFold(strings.ReplaceAll(path[:len(ours)], "/", `\`), ours) {
		return path + " is a server that filebridge shows on this computer. Choose its connection, or the letter of its drive"
	}
	return path + " is not on a drive of this computer. For a shared folder of another one, make a connection of the type SMB, or give the folder a drive letter in Windows"
}

// Anywhere returns the id with which a connection is opened by somebody who wants to know what holds for all of its places.
func (r *Runtime) Anywhere(connection string) string {
	if connection == wire.LocalID && r.drives != nil {
		return beforeDrive + r.drives.System()
	}
	return connection
}

// Somewhere returns the path below a folder, with a slash at its end, of one in which things can be, or "" if they can be in the folder
// itself. Only drives can be in the root of the built-in connection on Windows.
func (r *Runtime) Somewhere(folder wire.Location) string {
	if folder == (wire.Location{Connection: wire.LocalID}) && r.drives != nil {
		return r.drives.System() + "/"
	}
	return ""
}

// rootOfDrive returns the folder of a drive, if the id is that of one.
func (r *Runtime) rootOfDrive(id string) (root string, ok bool) {
	drive, isDrive := strings.CutPrefix(id, beforeDrive)
	if !isDrive || r.drives == nil {
		return "", false
	}
	return r.drives.Root(drive), true
}

// listDrives is List for the list of the drives.
func (r *Runtime) listDrives() (wire.Listing, error) {
	drives, err := r.drives.Names()
	if err != nil {
		return wire.Listing{}, wire.Errorf(wire.CodeInternal, "this computer does not say which drives it has: %w", err)
	}
	listing := wire.Listing{Entries: []wire.Entry{}, Complete: true, Warnings: []string{}}
	for _, drive := range drives {
		listing.Entries = append(listing.Entries, wire.Entry{Name: drive, Path: drive, Kind: wire.Folder})
	}
	return listing, nil
}

// shownOnDisk is a path below a folder of this computer as people write it, if that folder is where the disk begins.
func shownOnDisk(root, path string) string {
	if root == "/" {
		return "/" + path
	}
	if drive, rest, ok := ourNames.CutDrive(strings.ReplaceAll(ourNames.Usual(root), `\`, "/")); ok && rest == "" {
		return drive + "/" + path
	}
	return path
}
