package transfer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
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
	case policy.Vault: // rclone knows none, and internal/engine only reads in one
		return "filebridge only reads in a vault of Cryptomator"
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
	hasher, said := sha256.New(), queue.NewsOf(ctx)
	err := t.Read(ctx, at, seen, func(content io.Reader) error {
		if said != nil {
			content = &told{Reader: content, said: said}
		}
		_, err := io.Copy(hasher, content)
		return err
	})
	if err != nil {
		return "", err // the function may still be running
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

// told says how many bytes somebody has read.
type told struct {
	io.Reader
	size int64
	said func(soFar int64)
}

func (t *told) Read(p []byte) (int, error) {
	n, err := t.Reader.Read(p)
	if n > 0 {
		t.size += int64(n)
		t.said(t.size)
	}
	return n, err
}

// Read gives a whole file to a function, which has to read it to its end. The error is changed if it is another one than seen, or if it
// changes meanwhile. After an error, what the function has read says nothing, and if ctx has ended, it may still be running.
func (t *Files) Read(ctx context.Context, at wire.Location, seen wire.Entry, read func(content io.Reader) error) error {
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
		content := &counted{Reader: alive{ctx, f.in}}
		readErr := read(content)
		if err = content.failed; err != nil {
			return err
		}
		if err = f.stop(); err != nil && f.ftp != nil {
			return err
		}
		if err = f.isStillThere(ctx); err != nil {
			return err
		}
		// A function that has got less than the whole file can take that for a damaged one.
		if err = readErr; (err == nil || content.hasEnded) && f.now.Size != nil && *f.now.Size != content.size {
			err = errIsAnother
		}
		return err
	})
	if err == nil {
		t.hasAnswered(at.Connection)
	}
	return err
}

// counted notes how many bytes were read, and why nothing more comes, unless that is the end.
type counted struct {
	io.Reader
	size     int64
	hasEnded bool
	failed   error
}

func (c *counted) Read(p []byte) (int, error) {
	n, err := c.Reader.Read(p)
	c.size += int64(n)
	if errors.Is(err, io.EOF) {
		c.hasEnded = true
	} else if err != nil {
		c.failed = err
	}
	return n, err
}
