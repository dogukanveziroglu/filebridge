package transfer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding"
	"encoding/hex"
	"errors"
	stdhash "hash"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/pace"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/chunker"
	"github.com/rclone/rclone/backend/compress"
	"github.com/rclone/rclone/backend/crypt"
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
	kind    string // the type that the target hears, or "" for that of the file
	// last runs before the target gets the end of the file. Its error ends the upload.
	last func() error

	// goes makes what is read keep the limit for what goes out, or is nil: nothing is sent, or the requests count it. See rcl.Backend.Sending.
	goes func(content io.ReadCloser) io.ReadCloser
	// readsAhead says that the target need not wait for the source. The end of the file can be read long before it is sent then.
	readsAhead bool
	// asks says that each read is a request to the server, see largeRequest.
	asks bool
	// comes says that the file is not on this computer, so its content can wait for the limit for what comes.
	comes bool

	turn *queue.Turn // how the bytes are changed on their way, or nil
	size int64       // with turn: of what the target gets, or -1
	half *resumed    // what an earlier try has left and what this one leaves, or nil

	mu    sync.Mutex
	first *reading
	seal  func(plain io.Reader) io.Reader // that of turn.NewSeal, see again
}

// String is for the log of rclone, which says for example that this cannot be copied.
func (s *source) String() string { return rcl.NameInLog(s.Object) }

// reading is one way through a file. Its reader can be in another goroutine than those who
// want the result.
type reading struct {
	io.ReadCloser
	want   int64        // the size of the file, or -1
	last   func() error // see source; nil after it has run
	failed error        // what has ended the reading
	plain  *plainHash   // nil if nothing is sealed

	mu     sync.Mutex
	proof  stdhash.Hash      // SHA-256, whose state a half keeps
	hasher *hash.MultiHasher // the others; nil if nobody has read what is before the half
	begun  *resumed          // which has the hashes of what is there already, until the first byte is read
	size   int64
	ended  bool
	isOver bool   // nobody gets anything more, see reached
	sealed string // the hash of all that was sealed, once the target has all of it
}

// content is what somebody has read from a file, from its start to its end.
type content struct {
	size  int64
	sums  map[hash.Type]string
	plain string // see queue.Receipt
}

// turned makes the source one whose bytes are changed on their way. target is the path of the copy.
//
// From a source that is sealed, the target hears nothing about the plain file: no hash, no type and no range of it. Some services even look
// for a file with such a hash, and store that one instead (backend/pikpak/helper.go:286). From one that is opened, a hash would be that of
// other bytes than the target gets.
func (s *source) turned(turn *queue.Turn, target string) error {
	if turn == nil {
		return nil
	}
	s.turn, s.size, s.hidden, s.kind = turn, s.Object.Size(), true, unknownKind
	if turn.NewSeal == nil { // the source has a name that says nothing
		s.kind = fs.MimeTypeFromName(target)
	}
	if s.size < 0 {
		return nil
	}
	var err error
	s.size, err = turn.Size(s.size)
	return err
}

// unknownKind is the type of a file of which the target hears nothing else.
const unknownKind = "application/octet-stream"

var errNoRange = wire.Errorf(wire.CodeInternal, "an encrypted file can only be read from its start to its end")

// Size implements fs.ObjectInfo. It is that of the file at the target.
func (s *source) Size() int64 {
	if s.turn != nil {
		return s.size
	}
	return s.Object.Size()
}

// Open reads the file. The first time is rclone's Copy, which hands the data to the target.
// Some backends open a file again, to compute a hash of their own before the upload.
func (s *source) Open(ctx context.Context, options ...fs.OpenOption) (io.ReadCloser, error) {
	for _, option := range options {
		switch option.(type) {
		case *fs.RangeOption, *fs.SeekOption:
			if s.turn != nil {
				return nil, errNoRange
			}
			in, err := rcl.Paced(s.Object).Open(ctx, options...)
			if err != nil {
				return nil, err
			}
			return s.leaves(&noted{ReadCloser: in}), nil
		}
	}
	ctx, ci := fs.AddConfig(ctx)
	ci.LowLevelRetries = s.retries
	if s.Size() < 0 {
		// The server makes such a file anew each time, so the second half of another one
		// may not fit.
		ci.LowLevelRetries = 1
	}
	hasher, err := hash.NewMultiHasherTypes(s.sums)
	if err != nil {
		return nil, err
	}
	readsAhead := s.readsAhead && (s.Object.Size() < 0 || s.Object.Size() > smallPart)
	open := func(at int64) (io.ReadCloser, error) {
		if at > 0 {
			options = append(options, &fs.RangeOption{Start: at, End: -1})
		}
		opened, err := operations.Open(ctx, rcl.Paced(s.Object), options...)
		if err != nil {
			return nil, err
		}
		in := &noted{ReadCloser: opened}
		if err := in.compareWith(ctx, s.Object); err != nil {
			_ = in.Close()
			return nil, err
		}
		if half := s.half; half.at() > 0 && half.isHere && s.turn == nil {
			if err := half.readsHere(ctx, in, s.sums); err != nil {
				_ = in.Close()
				return nil, err
			}
		}
		if s.half.at() == 0 {
			in.ReadCloser = s.half.keepsBegin(in.ReadCloser)
		}
		if !readsAhead {
			return in, nil
		}
		most := pace.In(ctx).Piece
		if s.asks {
			most = pace.In(ctx).Request
		}
		return newAhead(in, s.asks, func() int { return most(pace.Down) }), nil
	}
	var from io.ReadCloser
	goesOn := s.half.at() > 0
	if goesOn && !s.half.isHere {
		if s.turn != nil {
			open = s.within(ctx, open)
		}
		from = &behindHalf{r: s.half, open: open}
	} else if from, err = open(0); err != nil {
		return nil, err
	}
	r := &reading{ReadCloser: from, want: s.Size(), hasher: hasher, proof: sha256.New(), size: s.half.at()}
	if goesOn {
		r.begun = s.half
	} else {
		r.ReadCloser = s.leaves(from)
	}
	if s.turn != nil && (!goesOn || s.half.isHere) {
		err := s.change(r)
		if err == nil && goesOn { // what the target has is the file as it is encrypted
			err = s.half.readsHere(ctx, r.ReadCloser, s.sums)
		}
		if err != nil {
			_ = from.Close()
			return nil, err
		}
	}
	if goesOn { // not before, because nothing up to here goes over a line
		r.ReadCloser = s.leaves(r.ReadCloser)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.first != nil {
		return r, nil
	}
	s.first, r.last = r, s.last
	if r.want == 0 && r.last != nil {
		// Encrypted, an empty file has a beginning, and that is all of it. The target has a whole file before anybody reads on.
		if _, err := r.Read(nil); !r.hasEnded() { // it looks for the end, and then runs last
			_ = from.Close()
			return nil, err
		}
	}
	return r, nil
}

// leaves returns content for the target. It waits here for its turn, and not behind last: between the last look at a name and the end of the
// upload, somebody else can take that name.
func (s *source) leaves(in io.ReadCloser) io.ReadCloser {
	if s.goes == nil {
		return in
	}
	return s.goes(in)
}

var errDamaged = wire.Errorf(wire.CodeRemoteError, "the file is damaged at the source: its content is not what was stored there")

// noted is the content of a source as rclone reads it.
type noted struct {
	io.ReadCloser
	sums   map[hash.Type]string // that the content should have
	hasher *hash.MultiHasher
	failed error
}

// compareWith makes the reading fail at its end if the content does not have the hash that a chunker or a compress has noted when it stored
// the file. Neither compares it by itself.
func (c *noted) compareWith(ctx context.Context, o fs.Object) error {
	c.sums = map[hash.Type]string{}
	for {
		switch part := o.(type) {
		case *crypt.Object:
			return nil // what is below has other content
		case *chunker.Object:
			note, parts := rcl.PartsOf(part)
			if len(parts) == 0 || note == nil && len(parts) == 1 { // it is not in parts, and only a compress below can have noted something
				o = part.UnWrap()
				continue
			}
			c.sums[hash.MD5], c.sums[hash.SHA1] = "", "" // not the types of the backend: it names none if the server below knows none
		case *compress.Object:
			c.sums[hash.MD5] = ""
		default:
			if wrapped, ok := o.(fs.ObjectUnWrapper); ok {
				o = wrapped.UnWrap()
				continue
			}
		}
		break
	}
	for t := range c.sums {
		if sum, err := askForHash(ctx, o, t); err == nil && sum != "" {
			c.sums[t] = sum
		} else {
			delete(c.sums, t)
		}
	}
	if len(c.sums) == 0 {
		return nil
	}
	var err error
	c.hasher, err = hash.NewMultiHasherTypes(hash.NewHashSet(slices.Collect(maps.Keys(c.sums))...))
	return err
}

func (c *noted) Read(p []byte) (n int, err error) {
	if c.failed != nil {
		return 0, c.failed
	}
	defer func() {
		// What unpacks a file of a compress can panic over one wrong byte (gunzip.go:623 in sgzip). rclone reads ahead in a goroutine of its
		// own, where this would end the engine.
		if cause := recover(); cause != nil {
			fs.Errorf(nil, "Reading a source has panicked: %v", cause)
			c.failed = errDamaged
			n, err = 0, errDamaged
		}
	}()
	n, err = c.ReadCloser.Read(p)
	if c.hasher == nil {
		return n, err
	}
	_, _ = c.hasher.Write(p[:n]) // cannot fail
	if err == io.EOF {
		for t, is := range c.hasher.Sums() {
			if !strings.EqualFold(is, c.sums[t]) {
				c.failed = errDamaged
				return n, errDamaged
			}
		}
	}
	return n, err
}

// change puts turn between the file and whoever reads it.
func (s *source) change(r *reading) (err error) {
	from := r.ReadCloser
	out := io.Reader(from)
	if s.turn.Open != nil {
		if out, err = s.turn.Open(out); err != nil {
			return err
		}
	}
	if s.turn.NewSeal != nil {
		seal, err := s.sealing(nil)
		if err != nil {
			return err
		}
		r.plain = &plainHash{out, sha256.New()}
		out = seal(r.plain)
	}
	r.ReadCloser = struct {
		io.Reader
		io.Closer
	}{out, from}
	return nil
}

// sealing returns what seals for the target. All that is read for one attempt goes through one, because some backends read a file twice, and
// both times it has to be the same. begin is that of queue.Turn: then nothing that is read may be sent, see takeUp.
func (s *source) sealing(begin []byte) (func(plain io.Reader) io.Reader, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seal != nil {
		return s.seal, nil
	}
	if begin == nil && s.half != nil && s.half.seal != nil {
		return s.half.seal, nil
	}
	seal, err := s.turn.NewSeal(begin)
	if err == nil {
		s.seal = seal
	}
	return seal, err
}

// plainHash takes the hash of what it reads.
type plainHash struct {
	io.Reader
	stdhash.Hash
}

func (p *plainHash) Read(b []byte) (int, error) {
	n, err := p.Reader.Read(b)
	_, _ = p.Write(b[:n]) // cannot fail
	return n, err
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
	if r.begun != nil {
		proof, hasher, err := r.begun.hashers()
		if err != nil {
			return 0, err
		}
		r.mu.Lock()
		r.proof, r.hasher, r.begun = proof, hasher, nil
		r.mu.Unlock()
	}
	n, err := r.ReadCloser.Read(p)
	size := r.size + int64(n)
	// With the last of the bytes that it was promised, the target has a whole file, and asks
	// too late whether there are more.
	for more := 0; size == r.want && err == nil; size += int64(more) {
		more, err = r.ReadCloser.Read(make([]byte, 1))
	}
	ended := err == io.EOF // a line that has broken over SFTP has it in its error too
	if errors.Is(err, errDamaged) {
		r.failed = err // and the target does not get the last bytes
	} else if r.want >= 0 && (size > r.want || ended && size < r.want) {
		r.failed = errChanged
	} else if r.last != nil && (ended || size == r.want) {
		r.failed, r.last = r.last(), nil // the target does not have these bytes yet
	}
	if r.failed != nil {
		return 0, r.failed
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.isOver {
		return 0, io.ErrClosedPipe
	}
	_, _ = r.proof.Write(p[:n]) // cannot fail
	if r.hasher != nil {
		_, _ = r.hasher.Write(p[:n])
	}
	r.size, r.ended = size, r.ended || ended
	if r.plain != nil && (ended || size == r.want) {
		r.sealed = hex.EncodeToString(r.plain.Sum(nil))
	}
	return n, err
}

func (r *reading) hasEnded() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ended
}

// sumAt returns the state of the proof after so many bytes, or nil if another number of them was read.
func (s *source) sumAt(size int64) []byte {
	s.mu.Lock()
	r := s.first
	s.mu.Unlock()
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.size != size || r.begun != nil {
		return nil
	}
	state, err := r.proof.(encoding.BinaryMarshaler).MarshalBinary()
	if err != nil {
		return nil
	}
	return state
}

// within is open for a source that is encrypted. The random number at its beginning says whether it is still the same file, and then each block that
// opens is one of that.
func (s *source) within(ctx context.Context, open func(from int64) (io.ReadCloser, error)) func(from int64) (io.ReadCloser, error) {
	return func(from int64) (io.ReadCloser, error) {
		begin, err := beginOf(ctx, s.Object, s.turn.OpenHead)
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(begin, s.half.from.Begins) {
			return nil, queue.BeginsAnew{Why: whyChanged}
		}
		start, opened, err := s.turn.Within(begin, from)
		if err != nil {
			return nil, err
		}
		in, err := open(start)
		if err != nil {
			return nil, err
		}
		out, err := opened(in)
		if err != nil {
			_ = in.Close()
			return nil, err
		}
		return struct {
			io.Reader
			io.Closer
		}{out, in}, nil
	}
}

// reached returns how much the target was given, and the hash of that. From then on it gets nothing: the library for SFTP can still read and send a part
// when it has said already that the upload has failed.
func (s *source) reached() (size int64, sum []byte) {
	s.mu.Lock()
	r := s.first
	s.mu.Unlock()
	if r == nil {
		return 0, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.isOver = !r.ended; r.begun != nil {
		return 0, nil
	}
	return r.size, r.proof.Sum(nil)
}

// again forgets what was read, for another try. That one seals with a new random number.
func (s *source) again() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.first, s.seal = nil, nil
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
	sums := map[hash.Type]string{}
	if r.hasher != nil {
		sums = r.hasher.Sums()
	}
	sums[proof] = hex.EncodeToString(r.proof.Sum(nil))
	return content{r.size, sums, r.sealed}, nil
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
	if t := s.Object.ModTime(ctx); rcl.SaysTime(t) {
		return t
	}
	return time.Now()
}

// MimeType comes from the real name, because a temporary one says nothing.
func (s *source) MimeType(ctx context.Context) string {
	if s.kind != "" {
		return s.kind
	}
	return fs.MimeType(ctx, s.Object)
}

// Metadata is only asked for if the target can keep the marker of the upload.
func (s *source) Metadata(context.Context) (fs.Metadata, error) {
	metadata := fs.Metadata{marker: s.item}
	if s.turn == nil || s.turn.NewSeal == nil || s.turn.Head == 0 || s.turn.Head > mostHead {
		return metadata, nil
	}
	if s.half != nil && s.half.seal != nil {
		metadata[headMarker] = hex.EncodeToString(s.half.head)
		return metadata, nil
	}
	seal, err := s.sealing(nil)
	if err != nil {
		return nil, err
	}
	head, err := io.ReadAll(io.LimitReader(seal(strings.NewReader("")), s.turn.Head))
	metadata[headMarker] = hex.EncodeToString(head)
	return metadata, err
}

// headMarker is the metadata with the first bytes of an encrypted file, for takeUp. It says nothing that the file does not say to everybody who
// can read it. mostHead is how long it can be: enough for a file with one key, and a store keeps little more than a thousand of such letters.
const (
	headMarker = "filebridgehead"
	mostHead   = 64
)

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
