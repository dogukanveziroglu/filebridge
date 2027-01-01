package transfer

import (
	"context"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/archive"
	"github.com/rclone/rclone/backend/doi"
	"github.com/rclone/rclone/backend/ftp"
	httpbackend "github.com/rclone/rclone/backend/http"
	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/backend/smb"
	"github.com/rclone/rclone/fs"
)

// Facts implements queue.Files. All of it is known as soon as the connection is made, but for whether the folder ignores case. What an account may do is
// another matter: no server says that before somebody tries it.
func (t *Files) Facts(ctx context.Context, at wire.Location) (queue.Facts, error) {
	var facts queue.Facts
	err := t.runtime.UseSoon(ctx, at.Connection, func(ctx context.Context, b *rcl.Backend) error {
		if at.Path != "" {
			if _, err := b.Path(at.Path); err != nil {
				return err
			}
		}
		ignoresCase, err := b.IgnoresCase(ctx, at.Path)
		if err != nil {
			return err
		}
		facts = factsOf(b, at.Path)
		facts.IgnoreCase = facts.IgnoreCase || ignoresCase
		return nil
	})
	if err != nil {
		return queue.Facts{}, err // fn may still be running
	}
	return facts, nil
}

func factsOf(b *rcl.Backend, path string) queue.Facts {
	isStore := isOurStore(b)
	facts := queue.Facts{
		SideFacts: wire.SideFacts{
			Writes:     !b.Any(onlyReads),
			Replaces:   isStore || hasOwnRename(b) || canReplace(b) == nil && checkRequest(b, true) == nil,
			Deletes:    isStore || hasOwnRename(b) || canMove(b) == nil && checkRequest(b, true) == nil && checkRequest(b, false) == nil,
			Erases:     isStore || hasOwnRename(b) || isWebDAV(b.Fs), // see erasing.run
			Proves:     b.CanBeComplete() && (isStore || b.CanDetail()),
			Sees:       seenBy(b),
			KeepsTimes: b.KeepsTimes(),
			IgnoreCase: b.Fs.Features().CaseInsensitive || isFTP(b), // as in Names, where nobody can ask over FTP; Facts asks others
			Folders:    !hasVirtualFolders(b),
		},
		// The time that a copy keeps is in a note beside an object, and so is what says that its ETag is an MD5. vsftpd tells a time only for a
		// single file too, but Detail is not for FTP.
		OneByOne: isStore,
	}
	if path == "" && isTop(b, "x") { // the shares of a server, its buckets, or the parts of a combine
		facts.Writes, facts.Replaces, facts.Deletes, facts.Erases = false, false, false, false
	}
	return facts
}

// isOurStore reports whether a connection leads to an object store that filebridge can change, see bucketOf.
func isOurStore(b *rcl.Backend) bool {
	server, err := b.S3()
	return err == nil && server.InTheWay == ""
}

// hasOwnRename reports whether filebridge itself gives things another name there, and does not leave that to rclone. These can also replace a
// file, and delete one for good.
func hasOwnRename(b *rcl.Backend) bool {
	switch b.Fs.(type) {
	case *local.Fs, *sftp.Fs, *smb.Fs, *ftp.Fs:
		return true
	}
	return false
}

// onlyReads reports whether nothing can be written through a backend. See policy.OnlyReads for the types that filebridge itself only reads.
func onlyReads(f fs.Fs) bool {
	switch f.(type) {
	case *httpbackend.Fs, *doi.Fs, *archive.Fs:
		return true
	}
	return isComposed(f)
}

// seenBy returns by what the lists of a connection show that a file has changed.
func seenBy(b *rcl.Backend) string {
	switch {
	case b.HasStamps():
		return "stamp"
	case b.Fs.Features().SlowModTime: // the lists have no time that belongs to the file
		return "size"
	}
	return "time"
}
