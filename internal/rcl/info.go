package rcl

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	pkgsftp "github.com/pkg/sftp"
	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/sftp"
	rclonefs "github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/hash"
)

// Info describes one thing with all that the server says about it when it is asked for this one alone. It reads no file, so a hash that a server
// would have to work out is missing. If the caller knows that it is a file, an object store needs no list for it. The error is that of Look.
func (b *Backend) Info(ctx context.Context, at string, kind wire.EntryKind) (wire.Info, error) {
	var (
		i   wire.Info
		o   rclonefs.Object
		err error
	)
	if kind == wire.File {
		o, i.Entry, err = b.Find(ctx, at)
	} else {
		i.Entry, err = b.Look(ctx, at)
	}
	if err != nil {
		return wire.Info{}, err
	}
	progress(ctx)
	if disk, isDisk := b.Fs.(*local.Fs); isDisk {
		return i, b.infoOnDisk(&i, disk)
	}
	if err := b.infoOnSFTP(ctx, at, &i); !errors.Is(err, errors.ErrUnsupported) {
		return i, err
	}
	if i.Kind != wire.File {
		return i, nil
	}
	if o == nil {
		if o, _, err = b.Find(ctx, at); err != nil {
			return i, err
		}
	}
	if i.MTime == nil {
		i.MTime = b.EntryOf(ctx, o, at).MTime
	}
	return i, b.infoOfObject(ctx, o, &i)
}

func (b *Backend) infoOnDisk(i *wire.Info, disk *local.Fs) error {
	name, err := b.OnDisk(i.Path)
	if err != nil {
		return err
	}
	info, err := os.Lstat(name)
	if err != nil {
		return err
	}
	if isLinkOnDisk(name, info.Mode()) {
		if i.LeadsTo, err = os.Readlink(name); err != nil {
			return err
		}
		if target, err := os.Stat(name); err == nil && i.Kind != wire.Link { // the list shows what it leads to
			info = target
		}
	}
	if runtime.GOOS != "windows" { // where Go makes them up
		i.Entry.Mode, i.Mode = shownMode(info.Mode()), modeText(info.Mode())
	}
	ownersOnDisk(info, i)
	return nil
}

// infoOnSFTP is errors.ErrUnsupported for everything that is no SFTP server.
func (b *Backend) infoOnSFTP(ctx context.Context, at string, i *wire.Info) error {
	info, isLink, err := b.lookOnSFTP(ctx, at)
	if errors.Is(err, errors.ErrUnsupported) || err != nil && !IsAnswerOfSFTP(err) {
		return err
	}
	if isLink {
		err := b.WithSFTP(ctx, at, func(c *pkgsftp.Client, onServer func(string) string) (err error) {
			if i.LeadsTo, err = c.ReadLink(onServer(at)); err == nil && i.Kind != wire.Link {
				info, err = c.Stat(onServer(at))
			}
			return err
		})
		if err != nil && !IsAnswerOfSFTP(err) {
			return err
		}
	}
	if f, ok := b.Fs.(*sftp.Fs); ok { // the connection can begin in the home folder of the user, whose name only the server knows
		i.Shown = pathOnSFTP(f, i.Path)
	}
	if info == nil || !saysMode(info) {
		return nil
	}
	if i.MTime == nil && saysTime(info) && i.Kind == wire.Folder {
		i.MTime = saidTime(info.ModTime())
	}
	i.Mode = modeText(info.Mode())
	if said, ok := info.Sys().(*pkgsftp.FileStat); ok { // the protocol has no names for them
		i.Owner, i.Group = strconv.FormatUint(uint64(said.UID), 10), strconv.FormatUint(uint64(said.GID), 10)
		i.Read = saidTime(time.Unix(int64(said.Atime), 0))
	}
	return nil
}

func (b *Backend) infoOfObject(ctx context.Context, o rclonefs.Object, i *wire.Info) error {
	if typed, ok := o.(rclonefs.MimeTyper); ok {
		i.Type = typed.MimeType(ctx)
	}
	// A hasher and a chunker do not say that what is below them has to read the whole file for a hash, and that once for each type of it.
	if !b.Any(func(f rclonefs.Fs) bool { return f.Features().SlowHash }) {
		i.Hashes = map[string]string{}
		for _, t := range b.Fs.Hashes().Array() {
			if sum, err := o.Hash(ctx, t); err == nil && sum != "" {
				i.Hashes[hashName(t)] = sum
			}
		}
	}
	said, err := rclonefs.GetMetadata(ctx, o)
	if err != nil {
		return err
	}
	i.More = map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(said)) {
		switch value := said[name]; name {
		case "mtime", "content-type":
		case "btime": // for a store, this is when it has got the object
			if at, err := time.Parse(time.RFC3339Nano, value); err == nil {
				i.Created = saidTime(at)
			}
		default:
			i.More[name] = value
		}
	}
	return nil
}

// saidTime returns nil for a time that says nothing, see SaysTime. One of them would take all the other details with it.
func saidTime(at time.Time) *time.Time {
	if !SaysTime(at) {
		return nil
	}
	return new(at.UTC())
}

// hashName is how people write the name of a hash.
func hashName(t hash.Type) string {
	switch t {
	case hash.MD5:
		return "MD5"
	case hash.SHA1:
		return "SHA-1"
	case hash.SHA256:
		return "SHA-256"
	case hash.SHA512:
		return "SHA-512"
	case hash.CRC32:
		return "CRC-32"
	}
	return t.String()
}

// modeText is "rwxr-x---", without the letter of the kind in front.
func modeText(mode fs.FileMode) string {
	text := []byte(mode.Perm().String()[1:])
	for bit, at := range map[fs.FileMode]int{fs.ModeSetuid: 2, fs.ModeSetgid: 5, fs.ModeSticky: 8} {
		if mode&bit == 0 {
			continue
		}
		letter := byte('s')
		if bit == fs.ModeSticky {
			letter = 't'
		}
		if text[at] == '-' {
			letter -= 'a' - 'A'
		}
		text[at] = letter
	}
	return string(text)
}

// ShownPath returns the whole path of something at a server, for people. root is the option of the connection.
func ShownPath(root, at string) string {
	if root == "" {
		return at
	}
	if at == "" {
		return root
	}
	return strings.TrimSuffix(path.Clean(root), "/") + "/" + at
}
