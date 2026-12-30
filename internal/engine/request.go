package engine

import (
	"cmp"
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/connection"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has the checks of a request that need no server.

func checkPath(field, path string) error {
	if err, ok := errors.AsType[*wire.Error](rcl.CheckPath(path)); ok {
		return wire.Errorf(err.Code, "%q: %s", path, err.Message).WithField(field)
	}
	return nil
}

// checkFolder is checkPath for a folder that is kept, where each one has to be written in one way.
func checkFolder(field, path string) error {
	if err := checkPath(field, path); err != nil {
		return err
	}
	if path != "" && strings.Contains("/"+path+"/", "//") {
		return wire.Errorf(wire.CodeBadRequest, "the path must not contain empty names, or begin or end with /").WithField(field)
	}
	return nil
}

// onDrive is rcl.Runtime.OnDrive for a place that can also be seen through connections which are built on others. If nobody can say where that
// is, it is on no drive, and whoever uses it gets the error.
func (c *realCore) onDrive(ctx context.Context, at wire.Location) (rcl.Place, error) {
	p, err := c.files.Below(ctx, at, wire.Folder)
	if err != nil || p.Parts != nil {
		return rcl.Place{}, nil
	}
	place, err := c.runtime.OnDrive(p.Location)
	return place, p.Error(err)
}

// checkDrive refuses a place of this computer that is on no drive, if it has drives. The list of them can be read and be a source.
func (c *realCore) checkDrive(ctx context.Context, field string, at wire.Location, isSource bool) error {
	place, err := c.onDrive(ctx, at)
	if err == nil && place.IsList() && !isSource {
		err = errBesideDrives()
	}
	if e, ok := errors.AsType[*wire.Error](err); ok {
		return e.WithField(field)
	}
	return err
}

// checkFiles refuses a connection that only leads to others.
func checkFiles(field string, c wire.Connection) error {
	if err, ok := errors.AsType[*wire.Error](connection.HasFiles(c.Label, c.Type)); ok {
		return err.WithField(field)
	}
	return nil
}

// checkNames refuses names that are none, and a new name that filebridge needs for itself.
func checkNames(n wire.NewTransfer) error {
	if strings.Contains(n.TargetHas, "/") || rcl.CheckPath(n.TargetHas) != nil {
		return wire.Errorf(wire.CodeBadRequest, "%q cannot be the name of something in the target folder", n.TargetHas).WithField("target_has")
	}
	refuse := func(format string, args ...any) error {
		return wire.Errorf(wire.CodeBadRequest, format, args...).WithField("name")
	}
	switch {
	case n.Name == "":
		return nil
	case n.Operation != wire.OperationMove:
		return refuse("only a move can give something a new name")
	case len(n.Sources) != 1:
		return refuse("a new name needs exactly one source")
	// With the characters that rcl.CheckPath takes for a slash, the thing could leave its folder.
	case rcl.HasSlash(n.Name):
		return refuse("the new name must not contain a slash or a backslash; to put something into another folder, name that as the target")
	case rcl.CheckPath(n.Name) != nil:
		return refuse("%q cannot be a name", n.Name)
	case isReserved(n.Name):
		return refuse("%s", reservedText(n.Name))
	}
	return nil
}

// temporary is the name of a file that is only half copied. Whatever has the name of one can be deleted
// when that copy ends.
var temporary = regexp.MustCompile(`(?is)^\.?fb-.*\.partial$`)

// isReserved reports whether filebridge would take a name for a trash or for a file of its own. A server
// can take some characters for a slash, and then the last part is the name.
func isReserved(name string) bool {
	for _, part := range strings.FieldsFunc(name, func(c rune) bool { return c == '/' || c == '\\' || c == '／' }) {
		if queue.IsTrash(part) || temporary.MatchString(part) {
			return true
		}
	}
	return false
}

func reservedText(name string) string {
	return `"` + name + `" is a name that filebridge uses itself, for its trash and for copies that are not complete`
}

// mayMove refuses a move or a delete that would take away or change something that has to stay where it
// is.
func (c *realCore) mayMove(ctx context.Context, n wire.NewTransfer) error {
	refuse := func(field, format string, args ...any) error {
		return wire.Errorf(wire.CodeBadRequest, format, args...).WithField(field)
	}
	paths := map[string][]string{} // by connection
	for _, source := range n.Sources {
		if err := c.files.readOnly(source.Location); err != nil {
			return wire.AboutField(err, "sources")
		}
		switch {
		case source.Path == "":
			return refuse("sources", "a whole connection cannot be moved or deleted; choose what is in it")
		case c.isDrive(ctx, source.Location):
			return refuse("sources", "%q is a drive, which cannot be moved or deleted", source.Path)
		case c.isShare(ctx, source.Location):
			return refuse("sources", "%q is a share, which cannot be moved or deleted", source.Path)
		case n.Operation == wire.OperationDelete && isInTrash(source.Path):
			return refuse("sources", "%q is in the trash already; to delete it for good, choose it in the list of the trash", source.Path)
		}
		paths[source.Connection] = append(paths[source.Connection], source.Path)
	}
	for connection, all := range paths {
		if err := c.files.refused(ctx, "sources", connection, all, false); err != nil {
			return err
		}
	}
	if n.Target == nil {
		return nil
	}
	if c.isShare(ctx, wire.Location{Connection: n.Target.Connection, Path: below(n.Target.Path, "name")}) {
		return refuse("target", "only shares can be there; choose a folder in one of them")
	}
	return c.files.refused(ctx, "target", n.Target.Connection, []string{n.Target.Path}, true)
}

// mayReplace refuses a copy that would replace something of the engine, or join what it copies with a trash. It goes
// by the names of the sources, which the target can write in another way, and says nothing about what is in their
// folders: before each file, the queue asks again. A folder that has a place of the engine in it, as the home folder
// has, can be a goal like any other, because folders are joined and only files are taken away.
func (c *realCore) mayReplace(ctx context.Context, n wire.NewTransfer) error {
	if n.Target == nil {
		return nil // the queue says that it is missing
	}
	goals := make([]string, len(n.Sources))
	for i, source := range n.Sources {
		name := source.Path[strings.LastIndex(source.Path, "/")+1:]
		if queue.IsTrash(name) {
			return wire.Errorf(wire.CodeBadRequest, "%q is a trash, or has a name like that of one; a copy that replaces files cannot take it, because no list would show it at the target; choose what is in it, or give it another name", source.Path).WithField("sources")
		}
		goals[i] = strings.Trim(n.Target.Path+"/"+name, "/") // what is in a whole connection goes right into the target
	}
	if err := c.files.refused(ctx, "target", n.Target.Connection, []string{n.Target.Path}, true); err != nil {
		return err
	}
	return c.files.refused(ctx, "sources", n.Target.Connection, goals, true)
}

// isInTrash is also true for the trash itself, which would have to go into itself.
func isInTrash(path string) bool {
	for part := range strings.SplitSeq(path, "/") {
		if queue.IsTrash(part) {
			return true
		}
	}
	return false
}

// isDrive reports whether a place is a whole drive of this computer.
func (c *realCore) isDrive(ctx context.Context, at wire.Location) bool {
	place, err := c.onDrive(ctx, at)
	return err == nil && place.IsDrive()
}

// isShare reports whether a place is a whole share of an SMB server. The root of a connection can
// be the list of all shares.
func (c *realCore) isShare(ctx context.Context, at wire.Location) bool {
	p, err := c.files.Below(ctx, at, wire.Folder)
	if err != nil || p.Parts != nil {
		return false
	}
	server, err := c.files.own.store.Connection(p.Connection)
	return err == nil && server.Type == "smb" && !strings.Contains(strings.Trim(server.Root+"/"+p.Path, "/"), "/")
}

// mayGoTo refuses a target into which nothing can go, and one that is in an encrypted folder without leading through it, unless somebody has
// said that this is meant.
func (c *realCore) mayGoTo(ctx context.Context, n wire.NewTransfer) error {
	if n.Target == nil {
		return nil // the queue says that it is missing, or that there must be none
	}
	p, err := c.files.Below(ctx, *n.Target, wire.Folder)
	if e, ok := errors.AsType[*wire.Error](err); ok { // it names the path of a request that has only one
		return e.WithMessage(e.Message).WithField("target")
	}
	if err != nil {
		return err
	}
	if p.Parts != nil {
		return wire.Errorf(wire.CodeBadRequest, "nothing can be beside the folders that this connection shows side by side; choose one of them").WithField("target")
	}
	if err := c.files.own.mayKeep(ctx, p.Location); err != nil {
		return p.Error(err)
	}
	if err := c.files.readOnly(*n.Target); err != nil {
		return wire.AboutField(err, "target")
	}
	if n.Unencrypted {
		return nil
	}
	if err := c.files.past("target", *n.Target, wire.Folder); err != nil {
		return err
	}
	if in, err := c.files.BuiltOn(*n.Target); err != nil || len(in) == 0 {
		return nil // or the store cannot be read, see past
	}
	for _, source := range n.Sources { // the folder of a source can be joined with an encrypted one
		name := cmp.Or(n.Name, lastName(source.Path))
		if err := c.files.past("target", wire.Location{Connection: n.Target.Connection, Path: strings.Trim(below(n.Target.Path, name), "/")}, source.Kind); err != nil {
			return err
		}
	}
	return nil
}
