package transfer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is for what programs save in volumes.

const (
	noRename  = "this storage cannot rename files, so it cannot put the old version into the trash"
	inParts   = "this kind of connection keeps one file in several places, and replacing it can lose it"
	belowLens = "through this kind of connection, a file with the new name could be lost"
)

// cannotReplace says for a type of connection why canReplace always ends in an error, or "". Nobody may open one only to find that out.
// TestMayWrite compares it with what rclone can do.
func cannotReplace(typ string) string {
	switch typ {
	case "azureblob", "b2", "cloudinary", "doi", "google cloud storage", "google photos", "http", "imagekit", "internetarchive", "linkbox", "memory",
		"netstorage", "oracleobjectstorage", "qingstor", "s3", "sia", "storj", "swift", "tardigrade":
		return noRename
	case "archive", "cache", "chunker", "compress", "union": // see isComposed
		return inParts
	case "ssh": // see rcl
		return "it only leads to other servers, and has no files"
	}
	return ""
}

// MayWrite implements volume.Writing.MayWrite: it returns cannot_write if Replace never works at a place, so a program could not save
// there twice. It asks no server.
func (t *Files) MayWrite(at wire.Location) error { return t.mayWrite(at, false, 0) }

// mayWrite is MayWrite for a place that is perhaps only seen through a lens.
func (t *Files) mayWrite(at wire.Location, isBelow bool, depth int) error {
	const mostNested = 100
	c, places, err := t.runtime.BuiltOn(at, depth > 0)
	if err != nil {
		return err
	}
	why := cannotReplace(c.Type)
	switch c.Type {
	case "local", "sftp", "smb", "ftp": // see replacesFiles
		if isBelow {
			why = belowLens
		}
	case "alias": // rclone opens what is behind it in its place
	default:
		isBelow = true
	}
	if why != "" || depth > mostNested {
		return wire.Errorf(wire.CodeCannotWrite, "programs can only read there: %s", why).WithField("read_only")
	}
	for _, place := range places {
		if err := t.mayWrite(place, isBelow, depth+1); err != nil {
			return err
		}
	}
	return nil
}

// KnowsModes implements volume.Writing.KnowsModes. It asks no server.
func (t *Files) KnowsModes(at wire.Location) bool {
	const mostNested = 100
	for depth := range mostNested {
		c, places, err := t.runtime.BuiltOn(at, depth > 0)
		if err != nil {
			return false
		}
		if c.Type != "alias" || len(places) != 1 {
			return c.Type == "sftp" || c.Type == "local"
		}
		at = places[0]
	}
	return false
}

// SHA256 implements queue.Files.
func (t *Files) SHA256(ctx context.Context, at wire.Location, seen wire.Entry) (string, error) {
	hasher := sha256.New()
	err := t.runtime.Use(ctx, []string{at.Connection}, func(ctx context.Context, b []*rcl.Backend) error {
		f, err := findFile(ctx, b[0], at.Path)
		if err != nil {
			return err
		}
		defer func() { f.close(err) }()
		if f.now.Kind != wire.File || !isSeen(b[0], f.now, seen) {
			err = errIsAnother
			return err
		}
		rcl.Patience(ctx, 2*time.Minute) // as in Whole
		if f.in, err = f.whole(ctx); err != nil {
			return err
		}
		size, err := io.Copy(hasher, alive{ctx, f.in})
		if err != nil {
			return err
		}
		if err = f.stop(); err != nil && f.ftp != nil {
			return err
		}
		if f.now.Size != nil && *f.now.Size != size {
			err = errIsAnother
			return err
		}
		err = f.isStillThere(ctx)
		return err
	})
	if err != nil {
		return "", err // the function may still be running
	}
	t.hasAnswered(at.Connection)
	return hex.EncodeToString(hasher.Sum(nil)), nil
}
