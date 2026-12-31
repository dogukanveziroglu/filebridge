package transfer

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"sync/atomic"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/sftp"
)

// TrashFolder implements queue.Files.
func (t *Files) TrashFolder(ctx context.Context, folder wire.Location, operation string) (string, error) {
	if !itemID.MatchString(operation) {
		return "", wire.Errorf(wire.CodeInternal, "%q cannot be the name of a folder in the trash", operation)
	}
	path := ""
	var waits atomic.Bool
	err := t.useSoon(ctx, folder.Connection, func(ctx context.Context, b *rcl.Backend) error {
		// One call at a time: if it fails, it removes what it has made, and that must not be what
		// another one has just returned. No server says for certain who has made a folder.
		waits.Store(true)
		leave, err := t.reserve(ctx, folder.Connection, below(folder.Path, queue.TrashName))
		if err != nil {
			return err
		}
		waits.Store(false)
		defer leave()
		path, err = trashFolder(ctx, b, folder.Path, operation)
		return err
	})
	switch {
	case err == nil:
		return path, nil
	case waits.Load() && wire.CodeOf(err) == wire.CodeRemoteTimeout:
		return "", errAtWork
	}
	return "", err // fn may still be running
}

func trashFolder(ctx context.Context, b *rcl.Backend, folder, operation string) (string, error) {
	if err := canMove(b); err != nil {
		return "", err
	}
	own := folder // as the connection writes it
	if folder != "" {
		var err error
		if own, err = b.Path(folder); err != nil {
			return "", err
		}
	}
	if isTop(b, below(own, queue.TrashName)) {
		return "", wire.Errorf(wire.CodeBadRequest, "the shares or other parts of the connection itself cannot be deleted")
	}
	// Otherwise rclone would make it, also on the disk below one that is not mounted.
	if err := b.CheckFolder(ctx, own); err != nil {
		return "", err
	}
	// The usual name comes first. If another account has made that folder, this one may not write into it
	// and needs a folder of its own. Some servers refuse a dot in front.
	names := []string{
		queue.TrashName + "/" + operation, queue.TrashName + "-" + operation,
		queue.VisibleTrashName + "/" + operation, queue.VisibleTrashName + "-" + operation,
	}
	if isFTP(b) {
		names = names[2:] // some of these servers take a name with a dot and do not show it
	}
	var reason error
	for _, name := range names {
		err := makeTrash(ctx, b, own, name)
		if err == nil {
			return below(folder, name), nil
		}
		switch code := b.CodeOf(err); {
		case ctx.Err() != nil, code.Retryable(), code == wire.CodeRemoteAuthFailed, code == wire.CodeTrustRequired, code == wire.CodeCodeRequired:
			return "", err // the next name would fare no better
		case reason == nil || code == wire.CodeRemoteDenied:
			reason = err
		}
	}
	code := b.CodeOf(reason)
	if code == wire.CodePathNotFound {
		code = wire.CodeRemoteError // that would be about the folder itself
	}
	return "", wire.Errorf(code, "nobody may make a folder for the trash in %q: %s", b.Shown(own), textOf(reason))
}

func below(folder, name string) string {
	if folder == "" {
		return name
	}
	return folder + "/" + name
}

// removesOnlyEmpty reports whether Rmdir certainly leaves a folder with something in it alone. WebDAV and
// some FTP servers delete a folder with everything in it, and so can Samba with what it does not show, such
// as a link that leads nowhere. For most others nobody has looked.
func removesOnlyEmpty(b *rcl.Backend) bool {
	switch b.Fs.(type) {
	case *local.Fs, *sftp.Fs:
		return true
	}
	return false
}

// makeTrash makes one or two folders below folder, and is content only if the server shows them
// afterwards. If it fails, it removes what it has made, where that is safe: another operation can have
// put something into the outer one.
func makeTrash(ctx context.Context, b *rcl.Backend, folder, name string) (err error) {
	var made []string
	defer func() {
		if err == nil || !removesOnlyEmpty(b) {
			return
		}
		for i := len(made) - 1; i >= 0; i-- {
			_ = b.Fs.Rmdir(ctx, made[i])
		}
	}()
	path := folder
	for part := range strings.SplitSeq(name, "/") {
		above := path
		path = below(path, part)
		err := checkTrash(ctx, b, path)
		if err == nil {
			continue
		}
		isGone := b.CodeOf(err) == wire.CodePathNotFound
		if !isGone && !rcl.IsUnseen(err) {
			return err
		}
		makeErr := b.Fs.Mkdir(ctx, path)
		if makeErr == nil && isGone {
			made = append(made, path)
		}
		if err := checkTrash(ctx, b, path); err != nil {
			if makeErr != nil {
				return makeErr
			}
			return cmp.Or(whyNotMade(ctx, b, path), err)
		}
		if err := flushFolder(b, above); err != nil {
			return err
		}
	}
	return nil
}

// whyNotMade returns the reason of an FTP server that has made no folder, or nil if it says none. rclone takes the usual
// answer for "it is there already", and says nothing.
func whyNotMade(ctx context.Context, b *rcl.Backend, folder string) error {
	conn, err := b.TakeFTP(ctx, folder)
	if errors.Is(err, errors.ErrUnsupported) {
		return nil // no FTP server, or one behind a wrapper
	} else if err != nil {
		return err
	}
	defer conn.Close()
	full := b.FTPPath(folder)
	if !strings.HasPrefix(full, "/") {
		full = "./" + full // a name can begin with a dash or a tilde
	}
	answers, err := conn.Send("MKD " + full)
	if err != nil {
		return err
	}
	if code := answers[0].Code / 100; code != 4 && code != 5 {
		return nil
	}
	return wire.Errorf(answers[0].CodeOr(wire.CodeRemoteDenied), "the server refuses to make a folder: %s", answers[0])
}

// checkTrash returns nil only if the server shows the folder. On the local disk and over SFTP it must not be a
// link: whoever has made that would decide where deleted things go, and Erase leaves them alone.
func checkTrash(ctx context.Context, b *rcl.Backend, path string) error {
	if _, ok := b.Fs.(*local.Fs); ok {
		if _, err := b.Look(ctx, path); err != nil {
			return err
		}
	} else if err := b.CheckFolder(ctx, path); err != nil {
		return err
	}
	isFolder, err := b.IsFolder(ctx, path)
	switch {
	case errors.Is(err, errors.ErrUnsupported):
		return nil
	case err == nil && !isFolder:
		err = wire.Errorf(wire.CodeNotAFolder, "%q is not a folder", path)
	}
	return err
}

// isInOperation reports whether a path is directly in a folder that TrashFolder has made. Such a folder
// belongs to one operation, so nobody else puts anything there.
func isInOperation(path string) bool { return isOperation(folderOf(path)) }

func isOperation(folder string) bool {
	return queue.IsTrash(nameOf(folderOf(folder))) ||
		queue.IsTrash(nameOf(folder)) && strings.Contains(strings.ToLower(nameOf(folder)), queue.VisibleTrashName+"-")
}

// Tidy implements queue.Files.
func (t *Files) Tidy(ctx context.Context, at wire.Location) {
	_ = t.runtime.UseSoon(ctx, at.Connection, func(ctx context.Context, b *rcl.Backend) error {
		path, err := b.Path(at.Path)
		if err != nil || !isOperation(path) {
			return err
		}
		// TrashFolder can be about to make a folder in the outer one.
		around := folderOf(at.Path)
		if queue.IsTrash(nameOf(around)) {
			around = folderOf(around)
		}
		leave, err := t.reserve(ctx, at.Connection, below(around, queue.TrashName))
		if err != nil {
			return err
		}
		defer leave()
		if isFTP(b) {
			return tidyFTP(ctx, b, path)
		}
		if !removesOnlyEmpty(b) {
			return nil
		}
		folders := []string{path}
		if above := folderOf(path); queue.IsTrash(nameOf(above)) {
			folders = append(folders, above)
		}
		for _, folder := range folders {
			// Somebody else can have put a link in its place.
			if isFolder, err := b.IsFolder(ctx, folder); err != nil || !isFolder {
				return err
			}
			if err := b.Fs.Rmdir(ctx, folder); err != nil {
				return err // something is in it
			}
		}
		return nil
	})
}
