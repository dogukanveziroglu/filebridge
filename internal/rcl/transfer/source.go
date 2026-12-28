package transfer

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/hash"
	"github.com/rclone/rclone/fs/operations"
)

var errChanged = wire.Errorf(wire.CodeRemoteError, "the source file has changed since it was listed, or while it was copied")

// source is the file to copy, as rclone's Copy and the backend of the target see it. It
// takes the hashes of what is read from it. Because no backend knows this type, none can
// copy a file within one connection by itself. Then nobody would read the source, and with
// some options sftp makes a hard link instead of a copy.
type source struct {
	fs.Object
	retries int      // to go on reading after an error
	sums    hash.Set // which hashes to take
	hidden  bool     // do not tell the target the hash that the server of the source knows
	item    string
	// last runs before the target gets the end of the file. Its error ends the upload.
	last func() error

	mu    sync.Mutex
	first *reading
}

// reading is one way through a file. Its reader can be in another goroutine than those who
// want the result.
type reading struct {
	io.ReadCloser
	want   int64        // the size of the file, or -1
	last   func() error // see source; nil after it has run
	failed error        // what has ended the reading

	mu     sync.Mutex
	hasher *hash.MultiHasher
	size   int64
	ended  bool
}

// content is what somebody has read from a file, from its start to its end.
type content struct {
	size int64
	sums map[hash.Type]string
}

// Open reads the file. The first time is rclone's Copy, which hands the data to the target.
// Some backends open a file again, to compute a hash of their own before the upload.
func (s *source) Open(ctx context.Context, options ...fs.OpenOption) (io.ReadCloser, error) {
	for _, option := range options {
		switch option.(type) {
		case *fs.RangeOption, *fs.SeekOption:
			return s.Object.Open(ctx, options...)
		}
	}
	ctx, ci := fs.AddConfig(ctx)
	ci.LowLevelRetries = s.retries
	if s.Size() < 0 {
		// The server makes such a file anew each time, so the second half of another one
		// may not fit.
		ci.LowLevelRetries = 1
	}
	in, err := operations.Open(ctx, s.Object, options...)
	if err != nil {
		return nil, err
	}
	hasher, err := hash.NewMultiHasherTypes(s.sums)
	if err != nil {
		_ = in.Close()
		return nil, err
	}
	r := &reading{ReadCloser: in, want: s.Size(), hasher: hasher}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.first != nil {
		return r, nil
	}
	s.first, r.last = r, s.last
	if r.want == 0 && r.last != nil {
		// Encrypted, an empty file has a beginning, and that is all of it. The target has a whole file before anybody reads on.
		if _, err := r.Read(nil); !r.hasEnded() { // it looks for the end, and then runs last
			_ = in.Close()
			return nil, err
		}
	}
	return r, nil
}

// Read ends with an error if the file does not have the size that it should have. After a
// normal end, an object store would keep what it has got as a whole file, under the final name.
func (r *reading) Read(p []byte) (int, error) {
	if r.failed != nil {
		return 0, r.failed
	}
	if r.hasEnded() {
		// The HTTP library looks for the end once more after it has sent everything. If the file has grown since, that would be the
		// error of an upload that the target has complete. Whoever has read the file compares it at the end anyway.
		return 0, io.EOF
	}
	n, err := r.ReadCloser.Read(p)
	size := r.size + int64(n)
	// With the last of the bytes that it was promised, the target has a whole file, and asks
	// too late whether there are more.
	for more := 0; size == r.want && err == nil; size += int64(more) {
		more, err = r.ReadCloser.Read(make([]byte, 1))
	}
	ended := errors.Is(err, io.EOF)
	if r.want >= 0 && (size > r.want || ended && size < r.want) {
		r.failed = errChanged
	} else if r.last != nil && (ended || size == r.want) {
		r.failed, r.last = r.last(), nil // the target does not have these bytes yet
	}
	if r.failed != nil {
		return 0, r.failed
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	_, _ = r.hasher.Write(p[:n]) // cannot fail
	r.size, r.ended = size, r.ended || ended
	return n, err
}

func (r *reading) hasEnded() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ended
}

// again forgets what was read, for another try.
func (s *source) again() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.first = nil
}

// content returns what the target was given.
func (s *source) content() (content, error) {
	s.mu.Lock()
	r := s.first
	s.mu.Unlock()
	if r == nil {
		return content{}, wire.Errorf(wire.CodeInternal, "the source was never read")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	// A backend may stop at the size it knows without looking for the end.
	if want := s.Size(); want >= 0 && r.size != want {
		return content{}, errChanged
	} else if want < 0 && !r.ended {
		return content{}, wire.Errorf(wire.CodeRemoteError, "the source was not read to its end")
	}
	return content{r.size, r.hasher.Sums()}, nil
}

// Hash is for backends that want to know a hash before the upload.
func (s *source) Hash(ctx context.Context, t hash.Type) (string, error) {
	if s.hidden {
		return "", nil
	}
	return askForHash(ctx, s.Object, t)
}

// ModTime returns the current time if the source has none. Backends say so with the zero time
// or the start of 1970, which nobody wants to see at the copy.
func (s *source) ModTime(ctx context.Context) time.Time {
	if t := s.Object.ModTime(ctx); !t.IsZero() && t.Unix() != 0 {
		return t
	}
	return time.Now()
}

// MimeType comes from the real name, because a temporary one says nothing.
func (s *source) MimeType(ctx context.Context) string { return fs.MimeType(ctx, s.Object) }

// Metadata is only asked for if the target can keep the marker of the upload.
func (s *source) Metadata(context.Context) (fs.Metadata, error) {
	return fs.Metadata{marker: s.item}, nil
}

// slowestDisk is how many bytes per second a server reads at least to compute a hash.
const slowestDisk = 10 << 20

// askForHash asks a backend for the hash of a file. It returns "" if there is none.
func askForHash(ctx context.Context, o fs.Object, t hash.Type) (string, error) {
	// The server may read the whole file for it, without a sign of life. If the connection is
	// lost meanwhile, rclone notices.
	rcl.Patience(ctx, time.Duration(max(o.Size(), 0)/slowestDisk)*time.Second)
	defer rcl.Progress(ctx)
	return o.Hash(ctx, t)
}
