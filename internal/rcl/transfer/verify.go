package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/pace"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/box"
	"github.com/rclone/rclone/backend/drive"
	"github.com/rclone/rclone/backend/dropbox"
	"github.com/rclone/rclone/backend/googlecloudstorage"
	"github.com/rclone/rclone/backend/onedrive"
	"github.com/rclone/rclone/backend/s3"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/hash"
	"github.com/rclone/rclone/fs/operations"
)

// serverHash returns the kind of hash with which a server proves what it has stored, or
// hash.None. The value counts only if the server has computed it from the data. Many
// backends hand back what the client has sent instead: hasher keeps its own database,
// azureblob and b2 store the hash of a large file with it, and WebDAV servers the checksum
// from the header of the upload. So every backend that is not in this list, which includes
// all wrappers, is read back. Look at the source of rclone and at the documentation of the
// provider before you add one.
func serverHash(b *rcl.Backend) hash.Type {
	switch b.Fs.(type) {
	case *sftp.Fs, // the output of a program such as md5sum, which the server runs on the file
		*s3.Fs,                 // the ETag, as long as the source is hidden; see newSource
		*googlecloudstorage.Fs, // md5Hash; rclone sends none
		*drive.Fs,              // md5Checksum, "output only"
		*dropbox.Fs,            // content_hash, "server-generated"
		*onedrive.Fs,           // quickXorHash, "read-only"
		*box.Fs:                // sha1, which a client cannot set
		return b.Hashes().GetOne()
	}
	return hash.None
}

// newSource returns the source of an upload to a target.
func newSource(ctx context.Context, o fs.Object, to *rcl.Backend, item string) *source {
	// rclone stores the MD5 of the source with a large S3 object and later returns it as if
	// the server had computed it (backend/s3/s3.go:5131, :4237). If the source has none, a
	// hash can only come from the ETag.
	_, hidden := to.Fs.(*s3.Fs)
	return &source{
		Object:  o,
		retries: fs.GetConfig(ctx).LowLevelRetries,
		sums:    others(serverHash(to)),
		hidden:  hidden,
		item:    item,
	}
}

// proof is the hash that all copies are compared with when they are read back.
var proof = hash.SHA256

// others are the hashes that a source needs besides the proof.
func others(types ...hash.Type) (set hash.Set) {
	for _, t := range types {
		if t != proof && t != hash.None {
			set.Add(t)
		}
	}
	return set
}

var errDiffers = errors.New("the copy is not the same as the source")

// verify proves that a file at the target has the content, and says how. o must come from the
// server after the upload: the object that an upload returns can hold the hash of what was
// sent. If the content is another, the error is errDiffers.
func verify(ctx context.Context, b *rcl.Backend, o fs.Object, want content) (string, error) {
	if size := o.Size(); size >= 0 && size != want.size {
		return "", fmt.Errorf("%w: it has %d bytes instead of %d", errDiffers, size, want.size)
	}
	if t := serverHash(b); t != hash.None && want.sums[t] != "" {
		if got, err := askForHash(ctx, o, t); err == nil && got == want.sums[t] {
			return "hash:" + t.String(), nil
		}
		// Another hash is not the last word. The ETag of an S3 object, for example, can look
		// like an MD5 when the server encrypts the object and it is none.
	}
	return "readback", proveBack(ctx, b, o, want, nil)
}

func proveBack(ctx context.Context, b *rcl.Backend, o fs.Object, want content, look looker) error {
	got, err := readBack(ctx, b, o, look)
	if err != nil {
		return fmt.Errorf("cannot read the copy back: %w", err)
	}
	if got.size != want.size || got.sums[proof] != want.sums[proof] {
		return fmt.Errorf("%w: other bytes were read back", errDiffers)
	}
	return nil
}

// prove reads the temporary file once more, see commitSoon, and remembers which file that was. o comes from a look right before.
func (i *item) prove(ctx context.Context, b *rcl.Backend, o fs.Object, want content) error {
	var file os.FileInfo
	err := proveBack(ctx, b, o, want, func(in io.Reader) (_ os.FileInfo, err error) {
		file, err = b.OpenedBack(ctx, o.Remote(), in)
		// Some servers say only by the name what is open. So the look at the name before that counts too.
		if _, isOnSFTP := b.Fs.(*sftp.Fs); err == nil && isOnSFTP && !b.IsStill(ctx, o, file) {
			err = errNotSame(o.Remote())
		}
		return file, err
	})
	if err == nil {
		i.proven, i.file = wallClock(), file
	}
	return err
}

// proveOpened proves the temporary file once more through a file of the local disk that is open, see rcl.Backend.SetMode.
func (i *item) proveOpened(ctx context.Context, b *rcl.Backend, name string, want content, f *os.File) error {
	got, err := contentOf(ctx, f)
	if err == nil && (got.size != want.size || got.sums[proof] != want.sums[proof]) {
		err = errNotSame(name)
	}
	if err != nil {
		return err
	}
	file, err := b.OpenedBack(ctx, name, f)
	if err == nil {
		i.proven, i.file = wallClock(), file
	}
	return err
}

// doubt is called when something else can have the temporary name. The next call reads it again, and this process still knows that it has
// made the upload.
func (i *item) doubt() { i.proven = time.Unix(0, 0) }

func errNotSame(name string) error { return fmt.Errorf("%q %w", name, rcl.ErrOther) }

// readBack reads a whole file at the target. When the connection is lost, rclone opens the file again and goes on where it was. If
// that has taken long enough for a restart of the server, see commitSoon, the first part proves nothing, and all is read again. With
// look, which can be nil, it is an error if not all of it comes from one file.
func readBack(ctx context.Context, b *rcl.Backend, o fs.Object, look looker) (content, error) {
	hasParts := b.Any(isComposed)
	for range mostReadings {
		file := &watched{Object: o, look: look, hasParts: hasParts, flow: pace.In(ctx)}
		got, err := readOnce(ctx, file)
		if err != nil || !file.wasAway {
			return got, err
		}
	}
	return content{}, wire.Errorf(wire.CodeRemoteUnreachable, "the server was away each time while the copy was read")
}

// mostReadings is how often a file is read back if its server is away again and again.
const mostReadings = 3

func readOnce(ctx context.Context, file *watched) (content, error) {
	in, err := operations.Open(ctx, file)
	if err != nil {
		return content{}, err
	}
	file.Reader = in
	got, err := contentOf(ctx, file)
	if err == nil {
		err = file.check(true)
	}
	// Over FTP, a server that goes in the middle looks like the end of the file, and only the close says that this was not all. Then the copy is not
	// damaged, and nobody may throw it away.
	if lost := in.Close(); err == nil && got.size < file.Size() {
		err = lost
	}
	return got, err
}

// contentOf reads all that is left of a file.
func contentOf(ctx context.Context, in io.Reader) (content, error) {
	hasher, err := hash.NewMultiHasherTypes(hash.NewHashSet(proof))
	if err != nil {
		return content{}, err
	}
	if err := drain(ctx, in, hasher); err != nil {
		return content{}, err
	}
	return content{size: hasher.Size(), sums: hasher.Sums()}, nil
}

// looker describes a file that is open, see rcl.Backend.OpenedBack.
type looker func(io.Reader) (os.FileInfo, error)

// watched is a file that notices whether its server was away while it was read, and with look whether its name leads to another one when
// it is opened again.
type watched struct {
	fs.Object
	io.Reader // which opens the Object again
	look      looker
	file      os.FileInfo // what look has said last
	// hasParts says that a wrapper opens the parts of the file by itself, and nobody hears of a second try.
	hasParts bool
	flow     *pace.Flow // of the call: what waits for a limit is not away
	opened   int
	last     io.Reader // what was opened last
	isKnown  bool      // look has said something
	wasAway  bool
}

func (w *watched) Open(ctx context.Context, options ...fs.OpenOption) (io.ReadCloser, error) {
	w.opened++
	in, err := rcl.OpenBack(ctx, w.Object, options...)
	if err != nil {
		return nil, err
	}
	w.last = in
	if err := w.check(false); err != nil {
		_ = in.Close()
		return nil, err
	}
	return in, nil
}

// check looks at what is open. isStillOpen says that the last look was at the same one, before it was read.
func (w *watched) check(isStillOpen bool) error {
	if w.look == nil {
		return nil
	}
	now, err := w.look(w.last)
	if err == nil && w.isKnown && !rcl.IsSame(w.file, now, isStillOpen) {
		err = errNotSame(w.Remote())
	}
	if err == nil {
		w.file, w.isKnown = now, true
	}
	return err
}

func (w *watched) Read(p []byte) (int, error) {
	if w.hasParts {
		p = p[:min(len(p), 64<<10)] // which also a slow line brings in time, so that the time alone tells enough
	}
	opened, begin, waited := w.opened, wallClock(), w.flow.Waited()
	n, err := w.Reader.Read(p)
	if (w.hasParts || w.opened > opened) && isOld(begin.Add(w.flow.Waited()-waited)) {
		w.wasAway = true
	}
	return n, err
}

// drain reads in to its end. Every part is a sign of life.
func drain(ctx context.Context, in io.Reader, to io.Writer) error {
	buffer := make([]byte, 1<<20)
	for {
		n, err := in.Read(buffer)
		if n > 0 {
			rcl.Progress(ctx)
			if _, err := to.Write(buffer[:n]); err != nil {
				return err
			}
		}
		if err == io.EOF {
			return nil
		}
		if err == nil {
			err = ctx.Err()
		}
		if err != nil {
			return err
		}
	}
}

// stamp describes a version of a file by what the backend knows without reading it. hasID
// and hasHash say whether an id and a hash are a part of it.
func stamp(ctx context.Context, b *rcl.Backend, o fs.Object) (text string, hasID, hasHash bool) {
	id, sum := "", ""
	if do, ok := o.(fs.IDer); ok {
		id = do.ID()
	}
	if !b.Fs.Features().SlowHash {
		if t := b.Hashes().GetOne(); t != hash.None {
			sum, _ = o.Hash(ctx, t)
		}
	}
	text = fmt.Sprintf("%d %q %q", o.Size(), id, sum)
	if _, ok := b.Fs.(*s3.Fs); ok {
		// A large object has no hash, and its time below is the one of the source. This is when
		// the server has stored it.
		if metadata, err := fs.GetMetadata(ctx, o); err == nil {
			text += " " + metadata["btime"]
		}
	}
	// Some backends without such times return the current one.
	if f := b.Fs; f.Features().SlowModTime || f.Precision() != fs.ModTimeNotSupported {
		text += fmt.Sprintf(" %d", o.ModTime(ctx).UnixNano())
	}
	return text, id != "", sum != ""
}

// isSame reports whether two entries can be the same version of a file. The backend of the
// file may give its time in one of them with less precision. Two stamps that differ are certainly two versions, also if a program has kept the
// size and the time.
func isSame(f fs.Fs, a, b wire.Entry) bool {
	if a.Size != nil && b.Size != nil && *a.Size != *b.Size || a.Stamp != "" && b.Stamp != "" && a.Stamp != b.Stamp {
		return false
	}
	if a.MTime == nil || b.MTime == nil || a.MTime.Equal(*b.MTime) {
		return true
	}
	precision := f.Precision()
	return precision != fs.ModTimeNotSupported && a.MTime.Sub(*b.MTime).Abs() < precision
}
