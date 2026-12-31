package transfer

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding"
	"errors"
	"fmt"
	stdhash "hash"
	"io"
	iofs "io/fs"
	"math/rand/v2"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/rclone/rclone/backend/ftp"
	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/s3"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/backend/smb"
	"github.com/rclone/rclone/backend/webdav"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/hash"
)

// This file is for a copy that goes on with what an earlier try has left, see docs/design/resume.md. Whatever it has found out about that, the whole
// file is proven afterwards like every other one. That does not help against a source that has changed between two tries, because the copy is compared
// with what was read. So before anything is written, the two have to fit together.

// Why a copy begins anew, for people.
const (
	whyChanged   = "its source has changed"
	whySecretly  = "its source has changed, although its size and its time have not"
	whyGone      = "the unfinished copy is not there any more, or was changed"
	whyNoWay     = "nobody can go on with it there"
	whyOtherKind = "the unfinished copy is from another version of filebridge"
	whyUnknown   = "it is encrypted, and filebridge has ended in the middle of it"
)

const (
	// overlap is how much of the end of a half is compared with the source, or with what was sent. It finds a server that has lost the end.
	overlap = 1 << 20
	// aSample is how much is compared at each of the other places, if only size and time say that the source is the same.
	aSample = 64 << 10
	samples = 15
	// samplesOfFTP is the same for an FTP server. There each one is a transfer that is broken off, and mostly another sign-in after it.
	samplesOfFTP = 4
)

// resumed is what an upload knows about its half.
type resumed struct {
	source string           // see sourceStamp
	first  time.Time        // when the source was looked at first
	grain  time.Duration    // see grainOf
	over   bool             // see queue.Half
	say    func(queue.Half) // nil if nobody keeps halves, or if this way has none

	// Only when the upload goes on.
	from      *queue.Half // nil: it begins
	mode      iofs.FileMode
	isHere    bool // the source is on this computer
	isDoubted bool // only size and time say that the source is the same
	sum       []byte
	tail      []byte // what is before the place, as the first one who has read it has found it
	hashed    []hashed
	content   fs.Object // the source, for samples

	parts *rcl.Parts // only for S3, and then nothing else but source and what is below

	before, last *queue.Half // what the last try has left, and what somebody has said since, or before
	// Only for an encrypted source: how many bytes tell which one it is, and these bytes as they have come. A target that reads ahead can have another goroutine.
	openHead int64
	mu       sync.Mutex
	opened   []byte
	// Only for an encrypted target: whether it is one, its first bytes, and what encrypts it once more with the number of the half.
	seals bool
	head  []byte
	seal  func(plain io.Reader) io.Reader
}

// hashed is what somebody has read of the file: all that the half has.
type hashed struct {
	proof stdhash.Hash
	more  *hash.MultiHasher
}

// canGiveFrom reports whether a source gives a file from a place on, and always the same one. Someone has looked at each of these.
func canGiveFrom(b *rcl.Backend) bool {
	switch b.Fs.(type) {
	case *local.Fs, *sftp.Fs, *smb.Fs, *ftp.Fs, *webdav.Fs, *s3.Fs:
		return true
	}
	return b.HasStamps()
}

// canTakeFrom reports whether an upload to a target can go on.
func canTakeFrom(b *rcl.Backend) bool {
	switch b.Fs.(type) {
	case *local.Fs, *sftp.Fs, *smb.Fs:
		return true
	}
	return false
}

// grainOf is how long a source has to be known until every later change of it has another time. Its server can have full seconds, and an FTP server full
// minutes in its lists, if it does not know the commands for the exact time. Nobody compares two clocks for that: whatever is changed later than this after the first look has a later time than that look has
// found.
func grainOf(b *rcl.Backend) time.Duration {
	switch {
	case isLocal(b):
		return 0 // all of it is read again
	case isFTP(b) && !saysSeconds(b.Fs):
		return grainOfLists
	}
	return grainOfTimes
}

// saysSeconds reports whether rclone has found out that an FTP server knows MDTM or MLSD.
func saysSeconds(f fs.Fs) bool {
	server, ok := f.(*ftp.Fs)
	if !ok {
		return false
	}
	is := reflect.ValueOf(server).Elem()
	asked, listed := is.FieldByName("fGetTime"), is.FieldByName("fLstTime")
	return asked.IsValid() && asked.Bool() || listed.IsValid() && listed.Bool()
}

var grainOfTimes, grainOfLists = 2 * time.Second, 61 * time.Second // the tests have less time

func isLocal(b *rcl.Backend) bool { _, ok := b.Fs.(*local.Fs); return ok }

func isSFTP(f fs.Fs) bool { _, ok := f.(*sftp.Fs); return ok }

func isS3(f fs.Fs) bool { _, ok := f.(*s3.Fs); return ok }

// sourceStamp is stamp with everything else that says which version of a file it is. SMB has the time of the last change of anything, which no
// program sets. tag is the stamp of a store.
func sourceStamp(ctx context.Context, b *rcl.Backend, o fs.Object, tag string) string {
	text, _, _ := stamp(ctx, b, o)
	if _, ok := b.Fs.(*smb.Fs); ok {
		if info := reflect.Indirect(reflect.ValueOf(o)).FieldByName("statResult"); info.IsValid() && !info.IsNil() {
			if at := reflect.Indirect(info.Elem()).FieldByName("ChangeTime"); at.IsValid() {
				text += fmt.Sprintf(" %v", at)
			}
		}
	}
	if t := o.ModTime(ctx); rcl.SaysTime(t) { // also over FTP, where nobody can set one. If a server has none, it is another one each time
		text += fmt.Sprintf(" %d.%d", t.Unix(), t.Nanosecond())
	}
	return text + " " + tag
}

// resume prepares an upload whose half somebody keeps. It is nil if this way has none. The error is BeginsAnew if there is one that is of no use.
func resume(ctx context.Context, from, to *rcl.Backend, u queue.Upload, src *source, before wire.Entry, stamp string, first time.Time, say func(queue.Progress)) (*resumed, error) {
	h, o := u.Half, src.Object
	if h == nil {
		return nil, nil
	}
	if isS3(to.Fs) {
		return resumeParts(ctx, from, u, src, stamp, say)
	}
	isBound := before.Stamp != "" // which changes with the content
	opens, seals, canTurn := turns(from, u.Turn)
	if !canTurn || !canGiveFrom(from) || !canTakeFrom(to) || src.Size() < 0 || !isBound && !rcl.SaysTime(o.ModTime(ctx)) {
		if h.GoesOn {
			return nil, queue.BeginsAnew{Why: whyNoWay}
		}
		return nil, nil
	}
	r := &resumed{source: stamp, first: first, grain: grainOf(from), over: u.Replaces, content: o, seals: seals}
	r.isHere = isLocal(from) && !opens
	if r.isDoubted = !isBound && !isLocal(from) && !opens; opens {
		r.openHead = u.Turn.OpenHead
	}
	at := int64(0)
	if h.GoesOn {
		switch {
		case h.Source != stamp:
			return nil, queue.BeginsAnew{Why: whyChanged}
		case h.Over != u.Replaces || h.Size > src.Size() || opens && len(h.Begins) == 0: // its permissions are those of another case
			return nil, queue.BeginsAnew{Why: whyNoWay}
		}
		proof := sha256.New()
		if err := proof.(encoding.BinaryUnmarshaler).UnmarshalBinary(h.Sum); err != nil {
			return nil, queue.BeginsAnew{Why: whyOtherKind}
		}
		r.from, r.before, r.last, r.mode, r.sum, r.grain = h, h, h, iofs.FileMode(h.Mode), proof.Sum(nil), 0
		at = h.Size
		say(queue.Progress{State: wire.ItemCopying, Bytes: at, From: at})
		if seals {
			if err := r.sealAgain(ctx, u.Turn, o); err != nil {
				return nil, err
			}
		}
	}
	r.say = func(h queue.Half) {
		h.GoesOn, h.Source, h.Over = true, r.source, r.over
		h.Head, h.Begins = r.headFor(src), r.begin()
		if opens && len(h.Begins) == 0 || seals && len(h.Head) == 0 {
			return
		}
		r.last = &h
		say(queue.Progress{State: wire.ItemCopying, Bytes: h.Size, From: at, Half: &h})
	}
	return r, nil
}

// turns says whether the source is encrypted and whether the target will be, and whether an upload can go on then. For the target, somebody has to read
// the source once more, so that has to be on this computer. And only a file that is encrypted once has a head that is short enough to keep.
func turns(from *rcl.Backend, turn *queue.Turn) (opens, seals, canGoOn bool) {
	if turn == nil {
		return false, false, true
	}
	opens, seals = turn.Open != nil, turn.NewSeal != nil
	switch {
	case opens && seals:
		return opens, seals, false
	case opens:
		return opens, seals, turn.Within != nil && turn.OpenHead > 0 && turn.OpenHead <= mostHead
	}
	return opens, seals, isLocal(from) && turn.Head > 0 && turn.Head <= mostHead
}

// sealAgain prepares the only case in which something is encrypted with a random number that was used already: all that was ever encrypted with it is the
// same again. That is more than the half, because something was on its way when the last try has ended. Only that try knows how far it was, so after a
// crash there is no other way than to begin anew. The source is read twice for that, and can change in between, so sameAgain looks at each part once more.
func (r *resumed) sealAgain(ctx context.Context, turn *queue.Turn, o fs.Object) error {
	h := r.last
	if h.Reach < h.Size || h.Reach <= 0 || len(h.ReachSum) == 0 || int64(len(h.Head)) != turn.Head {
		return queue.BeginsAnew{Why: whyUnknown}
	}
	seal, err := turn.NewSeal(h.Head)
	if err != nil {
		return queue.BeginsAnew{Why: whyGone}
	}
	in, err := rcl.Paced(o).Open(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	sealed, sum, parts := io.LimitReader(seal(in), h.Reach), sha256.New(), [][sha256.Size]byte(nil)
	for part := make([]byte, sealedPart); ; {
		n, err := io.ReadFull(sealed, part)
		if n > 0 {
			rcl.Progress(ctx)
			_, _ = sum.Write(part[:n])
			parts = append(parts, sha256.Sum256(part[:n]))
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			break
		}
		if err := cmp.Or(err, ctx.Err()); err != nil {
			return err
		}
	}
	if !bytes.Equal(sum.Sum(nil), h.ReachSum) {
		return queue.BeginsAnew{Why: whySecretly}
	}
	r.head = h.Head
	r.seal = func(plain io.Reader) io.Reader { return &sameAgain{in: seal(plain), parts: parts, left: h.Reach} }
	return nil
}

// sealedPart is how much of an encrypted file has a hash of its own in sameAgain. For a file of 1 TB, these are 32 MB.
const sealedPart = 1 << 20

// sameAgain is an encrypted file whose beginning has to be what it was before. It gives away no part of that before it has seen that all of the part is so.
type sameAgain struct {
	in    io.Reader
	parts [][sha256.Size]byte // the hash of each part, see sealedPart
	left  int64               // of the beginning
	part  []byte              // that is right, and that nobody has yet
	err   error
}

func (s *sameAgain) Read(p []byte) (int, error) {
	if len(s.part) == 0 && s.err == nil && s.left > 0 {
		part := make([]byte, min(s.left, sealedPart))
		n, err := io.ReadFull(s.in, part)
		switch {
		case n == len(part) && sha256.Sum256(part) == s.parts[0]:
			s.part, s.parts, s.left = part, s.parts[1:], s.left-int64(n)
		case err == nil, errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
			s.err = queue.BeginsAnew{Why: whySecretly}
		default:
			s.err = err
		}
	}
	if s.err != nil {
		return 0, s.err
	}
	if len(s.part) == 0 {
		return s.in.Read(p)
	}
	n := copy(p, s.part)
	s.part = s.part[n:]
	return n, nil
}

// begins is called before the target gets anything. From here on, nobody knows how far the file was encrypted, until ends says it. If the engine ends in
// between, the next one finds that, and begins anew.
func (r *resumed) begins(ctx context.Context, say func(queue.Progress)) error {
	if r == nil || r.seal == nil {
		return nil
	}
	h := *r.before
	h.Reach, h.ReachSum = 0, nil
	r.last = &h
	say(queue.Progress{State: wire.ItemCopying, Bytes: r.at(), From: r.at(), Half: &h})
	return context.Cause(ctx) // which has ended if nobody could write that down
}

// ends is called when nothing more of the file is given to the target. It says how far it was encrypted, see sealAgain.
func (r *resumed) ends(src *source, say func(queue.Progress)) {
	if r == nil || !r.seals || r.last == nil {
		return
	}
	h := *r.last
	h.Reach, h.ReachSum = src.reached()
	if r.before != nil && r.before.Reach >= h.Reach { // this try has not come as far as the one before
		h.Reach, h.ReachSum = r.before.Reach, r.before.ReachSum
	}
	if h.Reach >= h.Size && h.Reach > 0 {
		h.GoesOn = true
		say(queue.Progress{State: wire.ItemCopying, Half: &h})
	}
}

// again is for a second copy to S3 in the same call. The source can be another one by then, so it is encrypted with a random number of its own, and that
// is in what the store was told when the first upload began.
func (r *resumed) again(ctx context.Context, to *rcl.Backend, path string) error {
	if r == nil || !r.seals {
		return nil
	}
	r.seal, r.head, r.before, r.last = nil, nil, nil, nil
	return endUnused(ctx, to, path, r.parts.Again())
}

// headFor returns the first bytes that an encrypted target has got.
func (r *resumed) headFor(src *source) []byte {
	if !r.seals || r.head != nil {
		return r.head
	}
	seal, err := src.sealing(nil)
	if err != nil {
		return nil
	}
	if head, err := io.ReadAll(io.LimitReader(seal(strings.NewReader("")), src.turn.Head)); err == nil {
		r.head = head
	}
	return r.head
}

// keepsBegin keeps the first bytes of an encrypted source.
func (r *resumed) keepsBegin(in io.ReadCloser) io.ReadCloser {
	if r == nil || r.openHead == 0 {
		return in
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.opened = nil
	return struct {
		io.Reader
		io.Closer
	}{io.TeeReader(in, beginning{r}), in}
}

type beginning struct{ r *resumed }

func (b beginning) Write(p []byte) (int, error) {
	b.r.mu.Lock()
	defer b.r.mu.Unlock()
	if missing := b.r.openHead - int64(len(b.r.opened)); missing > 0 {
		b.r.opened = append(b.r.opened, p[:min(int64(len(p)), missing)]...)
	}
	return len(p), nil
}

// begin returns what keepsBegin has kept, or nil as long as that is not all.
func (r *resumed) begin() []byte {
	if r.from != nil {
		return r.from.Begins
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if int64(len(r.opened)) < r.openHead {
		return nil
	}
	return r.opened
}

// resumeParts is resume for an upload in parts to S3, see rcl.Parts: a part that the store has proves itself. For that, somebody has to read all of the
// source, so only one on this computer goes on. The id is kept for every upload, because after a crash nobody else could end it.
func resumeParts(ctx context.Context, from *rcl.Backend, u queue.Upload, src *source, stamp string, say func(queue.Progress)) (*resumed, error) {
	h := u.Half
	opens, seals, goesOn := turns(from, u.Turn)
	goesOn = goesOn && isLocal(from) && !opens
	if h.GoesOn && !goesOn {
		return nil, queue.BeginsAnew{Why: whyNoWay}
	} else if h.GoesOn && h.Source != stamp {
		return nil, queue.BeginsAnew{Why: whyChanged}
	}
	r := &resumed{source: stamp, seals: seals && goesOn, parts: &rcl.Parts{GoesOn: goesOn}}
	if h.GoesOn {
		if r.parts.ID, r.parts.Size, r.before, r.last = h.Parts, h.Size, h, h; seals {
			if err := r.sealAgain(ctx, u.Turn, src.Object); err != nil {
				return nil, err
			}
			r.parts.Most = h.Reach
		}
	}
	r.parts.Said = func(id string, size int64) {
		half := &queue.Half{Size: size, Source: stamp, Parts: id, GoesOn: goesOn, Head: r.headFor(src)}
		r.last = half
		say(queue.Progress{State: wire.ItemCopying, Half: half})
	}
	return r, nil
}

// there is how much of the file nobody has to send, as far as that is known yet.
func (r *resumed) there() int64 {
	if r != nil && r.parts != nil {
		return r.parts.Skipped()
	}
	return r.at()
}

// at is where the upload goes on.
func (r *resumed) at() int64 {
	if r == nil || r.from == nil {
		return 0
	}
	return r.from.Size
}

// readAll reads what the half has of one of its two sides, and proves it. The hashes of the first one go on behind it, see hashers.
func (r *resumed) readAll(ctx context.Context, in io.Reader, sums hash.Set) error {
	more, err := hash.NewMultiHasherTypes(sums)
	if err != nil {
		return err
	}
	proof, end := sha256.New(), &lastBytes{}
	if err := drain(ctx, io.LimitReader(in, r.at()), io.MultiWriter(proof, more, end)); err != nil {
		return err
	}
	if more.Size() != r.at() || !bytes.Equal(proof.Sum(nil), r.sum) {
		return errOtherHalf
	}
	r.hashed, r.tail = append(r.hashed, hashed{proof, more}), end.b
	return nil
}

// errOtherHalf says that what is there is not what the half has.
var errOtherHalf = errors.New("other bytes than those of the half")

// lastBytes keeps the end of what is written to it.
type lastBytes struct{ b []byte }

func (l *lastBytes) Write(p []byte) (int, error) {
	if len(p) >= overlap {
		l.b = append(l.b[:0], p[len(p)-overlap:]...)
		return len(p), nil
	}
	if more := len(l.b) + len(p) - overlap; more > 0 {
		l.b = append(l.b[:0], l.b[more:]...)
	}
	l.b = append(l.b, p...)
	return len(p), nil
}

// hashers returns those that go on behind the half. more is nil if nobody has read all of it: then only the proof is known.
func (r *resumed) hashers() (proof stdhash.Hash, more *hash.MultiHasher, err error) {
	if len(r.hashed) > 0 {
		return r.hashed[0].proof, r.hashed[0].more, nil
	}
	proof = sha256.New()
	return proof, nil, proof.(encoding.BinaryUnmarshaler).UnmarshalBinary(r.from.Sum)
}

// check looks at the half at the target, before anything is written behind it. What is on this computer is read as a whole. At a server, only its end is:
// to read all of it back would take as long as to send it, and the proof at the end does that anyway.
func (r *resumed) check(ctx context.Context, to *rcl.Backend, half io.ReaderAt, sums hash.Set) error {
	if r.seal != nil {
		// More than was ever encrypted: somebody else has gone on with it, such as this filebridge before its state was put back to an earlier one. What
		// was encrypted then can be something else than what comes now.
		n, err := readAt(half, make([]byte, 1), r.from.Reach)
		if n > 0 {
			return queue.BeginsAnew{Why: whyGone}
		} else if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
	}
	if isLocal(to) {
		err := r.readAll(ctx, io.NewSectionReader(half, 0, r.at()), sums)
		if errors.Is(err, errOtherHalf) {
			return queue.BeginsAnew{Why: whyGone}
		} else if err != nil {
			return err
		}
	} else {
		end := make([]byte, min(r.at(), overlap))
		if _, err := readAt(half, end, r.at()-int64(len(end))); errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return queue.BeginsAnew{Why: whyGone}
		} else if err != nil {
			return err
		}
		if r.tail != nil && !bytes.Equal(r.tail, end) {
			return queue.BeginsAnew{Why: whyGone}
		}
		r.tail = end
	}
	rcl.Progress(ctx)
	if r.isDoubted {
		return r.compareSamples(ctx, half)
	}
	return nil
}

func readAt(from io.ReaderAt, b []byte, at int64) (int, error) {
	n, err := from.ReadAt(b, at)
	if n == len(b) {
		err = nil
	}
	return n, err
}

// compareSamples compares some places of the half with the source: its beginning, and others that are chosen anew each time. The end comes with the
// content, see source.Open. That finds every other file that is compressed or encrypted, and many that were changed here and there. What is left is in
// section 11 of docs/design/engine.md.
func (r *resumed) compareSamples(ctx context.Context, half io.ReaderAt) error {
	last, places := r.at()-overlap-aSample, samples
	if _, isOnFTP := r.content.(*ftp.Object); isOnFTP {
		places = samplesOfFTP
	}
	for i := range places {
		at := int64(0)
		if i > 0 {
			if last <= 0 {
				return nil // the end is all of it, or nearly
			}
			at = rand.Int64N(last)
		}
		length := min(aSample, r.at()-at)
		mine := make([]byte, length)
		if _, err := readAt(half, mine, at); err != nil {
			return err
		}
		in, err := rcl.OpenAlone(ctx, r.content, &fs.RangeOption{Start: at, End: at + length - 1}) // which asks for no more than that
		if err != nil {
			return err
		}
		theirs, err := io.ReadAll(io.LimitReader(in, length))
		_ = in.Close() // over FTP, the server complains that nobody has read on
		if err != nil {
			return err
		}
		rcl.Progress(ctx)
		if !bytes.Equal(mine, theirs) {
			return queue.BeginsAnew{Why: whySecretly}
		}
	}
	return nil
}

// behindHalf is the rest of a source behind the half. open opens the source: one on this computer from its start, and that has to be what was sent, and one
// at a server a little before the place, because it has to be the same there.
//
// It is opened only when somebody reads it. By then the half was compared with the source, and that can need the only connection which a server allows.
type behindHalf struct {
	r      *resumed
	open   func(from int64) (io.ReadCloser, error)
	in     io.ReadCloser
	failed error
}

func (j *behindHalf) Read(p []byte) (int, error) {
	if j.in == nil && j.failed == nil {
		j.failed = j.begin()
	}
	if j.failed != nil {
		return 0, j.failed
	}
	return j.in.Read(p)
}

func (j *behindHalf) begin() (err error) {
	back := min(j.r.at(), overlap)
	if j.in, err = j.open(j.r.at() - back); err != nil {
		return err
	}
	again := make([]byte, back)
	if _, err := io.ReadFull(j.in, again); errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return errChanged // see reading
	} else if err != nil {
		return err
	}
	if !bytes.Equal(again, j.r.tail) {
		return queue.BeginsAnew{Why: whySecretly}
	}
	return nil
}

func (j *behindHalf) Close() error {
	if j.in == nil {
		return nil
	}
	return j.in.Close()
}

// readsHere reads what the half has from a source on this computer, which is open. That has to be what was sent.
func (r *resumed) readsHere(ctx context.Context, in io.Reader, sums hash.Set) error {
	err := r.readAll(ctx, in, sums)
	if errors.Is(err, errOtherHalf) {
		return queue.BeginsAnew{Why: whySecretly}
	}
	return err
}

// begun is what rcl.NewFile needs to go on, or nil.
func (r *resumed) begun(ctx context.Context, to *rcl.Backend, sums hash.Set) *rcl.Begun {
	if r == nil || r.from == nil {
		return nil
	}
	return &rcl.Begun{At: r.at(), Mode: r.mode, Check: func(half io.ReaderAt) error { return r.check(ctx, to, half, sums) }}
}

// flushed returns what rcl.NewFile calls when a part of the file is on the disk of the target.
func (r *resumed) flushed(src *source) func(int64, iofs.FileMode) {
	if r == nil || r.say == nil {
		return nil
	}
	return func(size int64, mode iofs.FileMode) {
		if time.Since(r.first) < r.grain {
			return // the source can still change without another time
		}
		if sum := src.sumAt(size); sum != nil {
			r.say(queue.Half{Size: size, Sum: sum, Mode: uint32(mode)})
		}
	}
}

// proveSource asks the server of the source for the hash of the file, if the copy has gone on and only size and time have said that the source is still
// the same. Some programs change a file and put its time back.
func (r *resumed) proveSource(ctx context.Context, from *rcl.Backend, o fs.Object, copied content) error {
	if r == nil || r.from == nil || !r.isDoubted {
		return nil
	}
	t := serverHash(from)
	if t == hash.None || copied.sums[t] == "" {
		return nil
	}
	if got, err := askForHash(ctx, o, t); err == nil && got != "" && got != copied.sums[t] {
		return queue.BeginsAnew{Why: whySecretly}
	}
	return nil
}

// endParts takes away the parts that an upload to S3 has left. No list shows them, and they cost as much as a file.
func endParts(ctx context.Context, b *rcl.Backend, path, id string) error {
	server, err := b.S3()
	if errors.Is(err, errors.ErrUnsupported) {
		return nil
	} else if err != nil {
		return err
	}
	if server.Client, err = b.Locate(ctx, path); err != nil {
		return err
	}
	name, key := server.Key(path)
	_, err = send(ctx, answersWithin, server.Client.AbortMultipartUpload, &awss3.AbortMultipartUploadInput{
		Bucket: &name, Key: &key, UploadId: &id, RequestPayer: server.Payer,
	})
	if outcomeOf(err) == isMissing {
		return nil
	}
	return err
}

// endUnused is endParts for an upload that nobody needs any more, and that nobody knows from here on. If the store refuses that, the copy is good all the same.
func endUnused(ctx context.Context, b *rcl.Backend, path, id string) error {
	if id == "" {
		return nil
	}
	err := endParts(ctx, b, path, id)
	if outcomeOf(err) == isRefused {
		fs.Errorf(b.Fs, "Cannot end the upload %q in parts, which costs money as long as it is there: %v", id, err)
		return nil
	}
	return err
}

// left is the upload in parts that is still there although the copy is: somebody else has put the same file there, or it went there in one piece.
func (r *resumed) left() string {
	if r == nil || r.parts == nil {
		return ""
	}
	return r.parts.Left()
}
