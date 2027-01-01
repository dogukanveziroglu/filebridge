package transfer

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	iofs "io/fs"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/crypt"
	"github.com/rclone/rclone/backend/ftp"
	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/backend/smb"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/accounting"
	"github.com/rclone/rclone/fs/hash"
	"github.com/rclone/rclone/fs/object"
	"github.com/rclone/rclone/fs/operations"
)

var itemID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// partial returns the temporary name of an upload, in the folder of the target. Nextcloud
// refuses names that end with ".part". And some FTP servers do not show names that start
// with a dot. Where the final name has one, the temporary name has one too, so that the
// upload to such a server fails: it could not say that the final name is taken.
func partial(u queue.Upload) string {
	folder, dot, name := partsOfPartial(u)
	return folder + dot + name
}

func partsOfPartial(u queue.Upload) (folder, dot, name string) {
	i := strings.LastIndex(u.Target.Path, "/") + 1
	name, isHidden := strings.CutPrefix(names.Temporary(u.Item, u.Target.Path[i:]), ".")
	if isHidden {
		dot = "."
	}
	return u.Target.Path[:i], dot, name
}

// Upload implements queue.Files. If ctx ends, progress can still be called a last time
// afterwards.
func (t *Files) Upload(ctx context.Context, u queue.Upload, progress func(queue.Progress)) (queue.Receipt, error) {
	var receipt queue.Receipt
	ids := []string{u.Source.Connection, u.Target.Connection}
	var hasBegun atomic.Bool
	ended := make(chan struct{})
	err := t.runtime.Use(ctx, ids, func(ctx context.Context, b []*rcl.Backend) error {
		hasBegun.Store(true)
		defer close(ended)
		return t.alone(ctx, b[1], u, func(u queue.Upload, i *item) (err error) {
			receipt, err = upload(ctx, b[0], b[1], u, i, progress)
			return err
		})
	})
	if u.Half != nil && errors.Is(context.Cause(ctx), queue.ErrStops) && hasBegun.Load() {
		select { // the call goes on without us, and nobody can write down what it says when the engine has ended
		case <-ended:
		case <-time.After(lastWord):
		}
	}
	if open := (*rcl.OpenError)(nil); errors.As(err, &open) {
		return queue.Receipt{}, &queue.ConnectionError{Connection: open.Connection, Err: open.Err}
	} else if err != nil {
		return queue.Receipt{}, plain(err)
	}
	t.hasAnswered(ids...)
	return receipt, nil
}

// lastWord is how long an upload that was stopped waits until it knows what it has left. A server that has frozen never says it.
const lastWord = 2 * time.Second

// Commit implements queue.Files.
func (t *Files) Commit(ctx context.Context, u queue.Upload, r queue.Receipt) error {
	if r.Committed {
		return nil
	}
	return plain(t.unopened(u, t.runtime.Use(ctx, []string{u.Target.Connection}, func(ctx context.Context, b []*rcl.Backend) error {
		return t.alone(ctx, b[0], u, func(u queue.Upload, i *item) error {
			leave, err := t.reserve(ctx, u.Target.Connection, u.Target.Path)
			if err != nil {
				return err
			}
			defer leave()
			if err := t.commit(ctx, b[0], u, r, i); err != nil {
				return err
			}
			i.settle()
			i.isNamed = true // if nobody has heard of this, the next call has to know it
			return b[0].Flush(folderOf(u.Target.Path))
		})
	})))
}

// Discard implements queue.Files.
func (t *Files) Discard(ctx context.Context, u queue.Upload) error {
	return t.runtime.Use(ctx, []string{u.Target.Connection}, func(ctx context.Context, b []*rcl.Backend) error {
		return t.alone(ctx, b[0], u, func(u queue.Upload, i *item) error {
			return discard(ctx, b[0], u, i, func() bool {
				source, err := t.Stat(ctx, u.Source)
				return err == nil && source.Kind == wire.File
			})
		})
	})
}

// alone runs fn as the only call that works on the upload. fn gets the upload with the path of
// the target as the target writes it.
func (t *Files) alone(ctx context.Context, to *rcl.Backend, u queue.Upload, fn func(queue.Upload, *item) error) error {
	if !itemID.MatchString(u.Item) {
		return wire.Errorf(wire.CodeInternal, "%q cannot be a part of a file name", u.Item)
	}
	path, err := to.Path(u.Target.Path)
	if err != nil {
		return err
	}
	u.Target.Path = path
	i, leave, err := t.take(ctx, u.Item)
	if err != nil {
		return err
	}
	defer leave()
	defer func() { i.isUnheard = ctx.Err() != nil }()
	return fn(u, i)
}

// plain takes ErrExists out of the wire.Error that Use has put around it.
func plain(err error) error {
	if errors.Is(err, queue.ErrExists) {
		return queue.ErrExists
	}
	return err
}

func upload(ctx context.Context, from, to *rcl.Backend, u queue.Upload, i *item, say func(queue.Progress)) (receipt queue.Receipt, err error) {
	// The stamps are only for Receipt.Shown. Nobody compares that of the source with the one of a list: a server that writes an ETag in another
	// way there could never be copied from.
	onSource := ctx
	ctx = rcl.WithStamps(ctx)
	name, direct := partial(u), to.IsDirect()
	if direct {
		name = u.Target.Path
	}
	i.unused = true
	defer func() {
		// Discard comes only after an error, and not after ErrExists.
		i.unused = i.unused && err != nil && !errors.Is(err, queue.ErrExists)
	}()
	if err := mayBePut(ctx, to, u.Target.Path); err != nil {
		return receipt, err
	}
	if u.Replaces {
		if err := canReplace(to); err != nil {
			return receipt, err
		}
	}
	if !hasVirtualFolders(to) {
		// Otherwise rclone would make it, also on the disk below one that is not mounted.
		if err := to.CheckFolder(ctx, folderOf(u.Target.Path)); err != nil {
			return receipt, err
		}
	}
	first := time.Now()
	o, before, err := from.Find(ctx, u.Source.Path)
	if err != nil {
		return receipt, err
	}
	version := before // with the ETag of a store
	if from.Any(isS3) {
		before.Stamp = ""
	}
	if !isSame(from.Fs, before, u.Seen) {
		return receipt, errChanged
	}
	stampBefore, _, _ := stamp(ctx, from, o)
	// The source has answered, even if the copy is already at the target. Comparing it there can take a long time.
	say(queue.Progress{State: wire.ItemCopying})
	src := newSource(ctx, o, to, u.Item)
	src.asks, src.comes = from.Any(isSMB), from.IsAway()
	if err := src.turned(u.Turn, u.Target.Path); err != nil {
		return receipt, err
	}
	if src.half, err = resume(ctx, from, to, u, src, version, sourceStamp(ctx, from, o, version.Stamp), first, say); err != nil {
		i.unused = false // what is there is from an earlier call
		return receipt, err
	} else if src.half.at() > 0 {
		i.unused = false
		src.sums = others(serverHash(to), serverHash(from))
	}

	var uploaded fs.Object
	replaces := false
	if u.Replaces {
		replaces, err = hasFile(ctx, to, u.Target.Path)
	} else {
		uploaded, err = holder(ctx, to, u.Target.Path)
	}
	if err != nil {
		return receipt, err
	}
	found := uploaded != nil
	if found {
		if err := takeUp(ctx, uploaded, src, direct); err != nil {
			return receipt, err
		}
	}
	if !found {
		i.unused = false
		old := ""
		if replaces {
			old = u.Target.Path
		}
		if err := src.half.begins(ctx, say); err != nil {
			return receipt, err
		}
		uploaded, err = put(ctx, to, src, name, old, forOthers&^u.Mode.Most(), direct, i, say)
		if !errors.As(err, new(queue.BeginsAnew)) {
			src.half.ends(src, say)
		}
		if direct && errors.Is(err, queue.ErrExists) {
			uploaded, err = arrived(ctx, to, name, src)
			found = err == nil
		}
		if errors.Is(err, rcl.ErrTooOpen) && src.half.at() > 0 { // a new one is closed from its first byte on
			return receipt, queue.BeginsAnew{Why: whyNoWay}
		} else if errors.Is(err, rcl.ErrTooOpen) {
			return receipt, errOpenMeanwhile(to, u)
		} else if err != nil {
			return receipt, err
		}
	}
	if !found {
		defer func() {
			// Under its final name, a bad copy is visible to everybody, so it does not wait for
			// Discard. After any other error, the target may not even answer.
			if errors.Is(err, errDiffers) || errors.Is(err, errChanged) {
				if src.half != nil {
					say(queue.Progress{State: wire.ItemVerifying, Half: &queue.Half{}}) // nobody shall go on with it
				}
				// Nobody else would upload the same broken data.
				i.sure, i.suspect = i.sure || errors.Is(err, errDiffers), direct
				if discardErr := discard(ctx, to, u, i, nil); discardErr != nil {
					fs.Errorf(uploaded, "Cannot delete the failed copy: %v", discardErr)
				}
			}
		}()
	}

	copied, err := src.content()
	if err != nil {
		return receipt, err
	}
	say(queue.Progress{State: wire.ItemVerifying, Bytes: copied.size})
	verified, err := verify(ctx, to, uploaded, copied)
	if found && (errors.Is(err, errDiffers) || isNoCopy(err)) {
		return receipt, queue.ErrExists
	}
	if direct && errors.Is(err, errDiffers) {
		last, lookErr := earlierTry(ctx, to, name, src)
		if lookErr != nil {
			return receipt, lookErr // so only the proof is missing
		}
		if last != nil {
			i.forget() // what this try has written is not there
			uploaded = last
			if copied, err = src.content(); err == nil {
				verified, err = verify(ctx, to, last, copied)
			}
		}
	}
	if err != nil {
		return receipt, err
	}
	if err := to.Flush(name); err != nil {
		return receipt, err
	}
	proven := wallClock() // the look at the source can take long
	shown := compare.Save(to.ShownAs(ctx, uploaded, u.Target.Path))
	o, after, err := from.Find(onSource, u.Source.Path)
	if err != nil {
		if direct && !found && wire.CodeOf(err) == wire.CodePathNotFound {
			i.sure, i.suspect = false, true // nobody else may have the content now
		}
		return receipt, err
	}
	if from.Any(isS3) {
		after.Stamp = ""
	}
	if stampAfter, _, _ := stamp(ctx, from, o); stampAfter != stampBefore || !isSame(from.Fs, before, after) {
		return receipt, errChanged
	}
	if err := src.half.proveSource(ctx, from, o, copied); err != nil {
		return receipt, err
	}
	if err := endUnused(ctx, to, u.Target.Path, src.half.left()); err != nil {
		return receipt, err
	}
	i.forget()
	i.isKnown = true
	if !direct {
		i.proven = proven
	}
	return queue.Receipt{Verified: verified, Committed: direct, Size: copied.size, SHA256: copied.sums[proof], Plain: copied.plain, Shown: shown}, nil
}

// takeUp decides what to do about a file that already has the final name. The engine may have
// been stopped after the upload and before it could say so. If the content is the same, the
// copy is done, whoever has made it. Without an error, the source has been read, and the
// caller has to compare the two.
//
// Two encryptions of one file are never alike. So the source is sealed with the random number of the file that is there, and all bytes are
// the same if the content is. That is only for comparing: these bytes are never sent.
func takeUp(ctx context.Context, o fs.Object, src *source, direct bool) error {
	if !direct || o.Size() < 0 || o.Size() != src.Size() {
		return queue.ErrExists
	}
	if src.turn != nil && src.turn.NewSeal != nil {
		begin, err := beginOf(ctx, o, src.turn.Head)
		if err != nil {
			if begin = markedHead(ctx, o); begin == nil {
				return err
			}
		}
		if _, err := src.sealing(begin); err != nil {
			return err
		}
	}
	in, err := src.Open(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	return drain(ctx, in, io.Discard)
}

// isNoCopy reports whether a file at a target that encrypts was not even written with that, so somebody else has put it there.
func isNoCopy(err error) bool {
	return errors.Is(err, crypt.ErrorEncryptedFileTooShort) || errors.Is(err, crypt.ErrorEncryptedBadMagic)
}

// arrived returns what has got the final name since an upload has begun, if it can be the copy of an earlier try: if the answer to that was lost, the
// store can do it during the next one. Each try has an id of its own, so only the content says that, as for a file that was there before.
func arrived(ctx context.Context, to *rcl.Backend, name string, src *source) (fs.Object, error) {
	o, err := lookAt(ctx, to, name)
	if err == nil && o == nil {
		err = queue.ErrExists
	}
	if err != nil {
		return nil, err
	}
	src.again()    // it was not read to its end
	src.last = nil // nothing is sent, so it does not matter that the name is taken
	return o, takeUp(ctx, o, src, true)
}

// earlierTry returns what a store has under the final name if it is the copy of an earlier try, and nil otherwise. If the answer to that was lost,
// it can come at any moment, also during the next one. Both have the content of the source, but another random number each, so the bytes of this
// try prove nothing about it. Each try has an id of its own, so no marker says that it is one: as for a file that was there before, the copy is done
// if the content is the same. As after takeUp, the source has been read then with the number of that file. After an error nobody can say what it is.
func earlierTry(ctx context.Context, to *rcl.Backend, name string, src *source) (fs.Object, error) {
	if src.turn == nil || src.turn.NewSeal == nil {
		return nil, nil
	}
	o, err := lookAt(ctx, to, name)
	if errors.Is(err, queue.ErrExists) || err == nil && o == nil {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	if isOfThisOne, err := isMarked(ctx, to, o, src.item); err != nil || isOfThisOne { // and then it is damaged
		return nil, err
	}
	src.again()
	src.last = nil // nothing is sent, so it does not matter that the name is taken
	if err := takeUp(ctx, o, src, true); errors.Is(err, queue.ErrExists) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return o, nil
}

// markedHead returns what source.Metadata has said about the first bytes of a file, or nil. Nobody can read a file in an archive, but its hash
// is there. If somebody has written the file anew since, that is another one than these bytes give.
func markedHead(ctx context.Context, o fs.Object) []byte {
	metadata, err := fs.GetMetadata(ctx, o)
	if err != nil {
		return nil
	}
	head, err := hex.DecodeString(metadata[headMarker])
	if err != nil || len(head) == 0 {
		return nil
	}
	return head
}

// beginOf returns the first bytes of a file, or all of a smaller one.
func beginOf(ctx context.Context, o fs.Object, most int64) ([]byte, error) {
	if most == 0 { // a range cannot say that
		return []byte{}, nil
	}
	in, err := operations.Open(ctx, rcl.Paced(o), &fs.RangeOption{Start: 0, End: most - 1})
	if err != nil {
		return nil, err
	}
	begin, err := io.ReadAll(io.LimitReader(in, most))
	if err := errors.Join(err, in.Close()); err != nil {
		return nil, err
	}
	rcl.Progress(ctx)
	return begin, nil
}

// put copies the source to a name at the target and returns the new file as the server
// describes it. old is the file that it will replace, or "", and shuts are the bits of others that it must not have, see rcl.NewFile.
func put(ctx context.Context, to *rcl.Backend, src *source, name, old string, shuts iofs.FileMode, direct bool, i *item, say func(queue.Progress)) (fs.Object, error) {
	src.again() // nothing is sent with a random number that something else has
	isStore := direct && to.Fs.Features().BucketBased && !to.ShowsUploads()
	isStoreS3 := to.Any(isS3) // which is looked at once more before an upload in parts gets its name
	ctx, sending := to.Sending(ctx, isStore && !isStoreS3)
	stop := follow(ctx, src.Size(), src.half.there, sending.Sent, say)
	defer stop()
	if half := src.half; half != nil && half.parts != nil {
		ctx = rcl.WithParts(ctx, half.parts)
		defer half.parts.Done()
	}
	ctx, ci := fs.AddConfig(ctx)
	ci.Inplace = true // no temporary name of rclone's own
	// rclone deletes the target if its own checks fail, and if a time cannot be set. Without
	// them, all it still compares is that a stream has arrived. See verify for ours.
	ci.IgnoreChecksum, ci.IgnoreSize, ci.SizeOnly = true, true, true
	// The queue tries again, after a look at the name. source reads on after an error itself.
	ci.LowLevelRetries = 1
	ci.MultiThreadStreams = 0 // source needs the data in its order
	ci.Metadata = direct && keepsMarker(to)
	ci.BufferSize, src.readsAhead = 0, true // see ahead
	defer func() { src.readsAhead = false }()
	// The name can be taken after we have looked, and an upload can last for hours.
	if isStore { // or this could see our own unfinished upload
		ctx = rcl.NewName(ctx)
		src.readsAhead = false // or the last look would come long before the end is sent
		src.last = func() error {
			ctx := rcl.LastLook(ctx)
			o, err := lookAt(ctx, to, name)
			if err == nil && o != nil {
				err = queue.ErrExists
			} else if err == nil {
				err = rcl.Unanswered(ctx)
			}
			return err
		}
	}
	if direct && isStoreS3 {
		// The server refuses the upload if the name is taken when it ends. That is not enough by
		// itself: chunker sends such a condition with its parts, but not with the object that
		// gets the name.
		ci.UploadHeaders = []*fs.HTTPOption{{Key: "If-None-Match", Value: "*"}}
	}
	target := newFiles(ctx, to, old, shuts, i, src)
	src.goes = sending.Leaves
	defer func() { src.goes = nil }()
	o, err := operations.Copy(ctx, target, nil, name, src)
	if status(err) == http.StatusNotImplemented && ci.UploadHeaders != nil {
		ci.UploadHeaders = nil // some servers do not know such conditions, and with some the last look gets no answer then
		if err := src.half.again(ctx, to, name); err != nil {
			return nil, err
		}
		src.again()
		o, err = operations.Copy(ctx, to.Fs, nil, name, src)
	}
	if err != nil && src.half != nil && src.half.parts != nil && src.half.parts.IsGone() {
		return nil, queue.BeginsAnew{Why: whyGone}
	}
	if err == nil {
		if err = sending.Done(src.Size() - src.half.there()); err != nil {
			return nil, err
		}
	}
	if direct && (status(err) == http.StatusPreconditionFailed || status(err) == http.StatusConflict) {
		// Also if the answer to our own upload was lost and rclone has sent it again.
		found, lookErr := lookAt(ctx, to, name)
		if lookErr != nil || found == nil {
			return nil, errors.Join(err, lookErr)
		}
		// The name was free when this call began, so nobody can have changed a file with the
		// marker since.
		if marked, markErr := isMarked(ctx, to, found, src.item); markErr != nil {
			return nil, markErr
		} else if !marked {
			return nil, queue.ErrExists
		}
		i.remember(ctx, to, found)
		return found, nil
	}
	if _, unread := src.content(); errors.Is(err, fs.ErrorObjectNotFound) && unread == nil {
		// The ftp backend looks for the file itself after it has sent it.
		return nil, errNotThere(to, name)
	}
	if err != nil {
		return nil, err
	}
	if direct {
		i.remember(ctx, to, o)
	}
	if _, isNew := target.(newTarget); isNew {
		return o, nil // which has just looked
	}
	found, err := lookAt(ctx, to, name)
	if err == nil && found == nil {
		err = errNotThere(to, name)
	}
	return found, err
}

// errNotThere is the error for a file that the target has accepted and does not show.
func errNotThere(to *rcl.Backend, name string) error {
	if isFTP(to) && strings.HasPrefix(name[strings.LastIndex(name, "/")+1:], ".") {
		return wire.Errorf(wire.CodeRemoteError, "the server accepted the file, but does not show it, so nobody can check the copy and it does not stay there; %s", rcl.WhyHidden)
	}
	return wire.Errorf(wire.CodeRemoteError, "the target accepted the file, but does not have it")
}

// status returns the HTTP status of an S3 error, or 0. A request that was not sent to its end has none, but the last look that has ended
// it can have one.
func status(err error) int {
	var aws interface {
		error
		HTTPStatusCode() int
	}
	for ; errors.As(err, &aws); err = errors.Unwrap(aws) {
		if status := aws.HTTPStatusCode(); status != 0 {
			return status
		}
	}
	return 0
}

// follow reports how much the target has taken, until stop is called. That is also what
// tells a slow copy from one that hangs.
//
// sent says how much of what was read has gone. A backend can collect a part of a file before it sends it, and with a limit for the speed that takes
// far longer than to read it. A source that is still read shows life too: some services get 48 MiB at once, and some take the hash of a whole file before
// they send any of it.
//
// there says how much of the file the target has already, see resume.go.
func follow(ctx context.Context, size int64, there func() int64, sent func(read int64) int64, say func(queue.Progress)) (stop func()) {
	stats := accounting.Stats(ctx)
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		tick := time.NewTicker(250 * time.Millisecond)
		defer tick.Stop()
		last, lastRead, lastThere := int64(0), int64(0), int64(0)
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			read := stats.GetBytes()
			now, at := sent(read), there()
			if now == last && read == lastRead && at == lastThere {
				continue
			}
			last, lastRead, lastThere = now, read, at
			rcl.Progress(ctx)
			if now += at; size >= 0 {
				now = min(now, size) // a part that was sent twice counts twice
			}
			say(queue.Progress{State: wire.ItemCopying, Bytes: now, Read: at + read, From: at})
		}
	})
	return func() {
		close(done)
		wg.Wait()
		if at := there(); at > 0 { // what comes next says that all of the file is there, and this must not look like speed
			read := stats.GetBytes()
			say(queue.Progress{State: wire.ItemCopying, Bytes: min(at+sent(read), max(size, 0)), Read: at + read, From: at})
		}
	}
}

// owner says who has written a file that has the final name of an upload.
type owner int

const (
	unknown owner = iota
	ours
	changed // it has the marker of the upload, but looks different
	theirs
)

// marker is the name of a metadata entry with the id of the upload. It has only letters
// because Azure and some web servers refuse other characters.
const marker = "filebridgeitem"

// keepsMarker reports whether the target can store the marker with a file.
func keepsMarker(b *rcl.Backend) bool {
	f := b.Fs.Features()
	return f.UserMetadata && f.WriteMetadata && f.ReadMetadata
}

func isMarked(ctx context.Context, b *rcl.Backend, o fs.Object, id string) (bool, error) {
	if !keepsMarker(b) {
		return false, nil
	}
	metadata, err := fs.GetMetadata(ctx, o)
	return metadata[marker] == id, err
}

// remember notes how the file looks that the upload has just put under its final name. o has to
// come from the upload itself: a later look could already show the file of somebody else. For S3,
// internal/rcl sees to it that rclone has asked the server about o and did not make it up.
func (i *item) remember(ctx context.Context, b *rcl.Backend, o fs.Object) {
	text, hasID, hasHash := stamp(ctx, b, o)
	if i.sure = hasID || keepsMarker(b); i.sure || hasHash {
		i.wrote = o.Remote() + " " + text
	}
}

// ownerOf compares a file with what this process has seen right after the upload. The marker
// alone is not enough: many programs keep it when they change the file. After a crash the
// upload may also have been complete, and its source may be gone since. So then nobody knows,
// and the file stays.
func ownerOf(ctx context.Context, b *rcl.Backend, o fs.Object, id string, i *item) (owner, error) {
	if keepsMarker(b) {
		if marked, err := isMarked(ctx, b, o, id); err != nil {
			return unknown, err
		} else if !marked {
			return theirs, nil
		}
	}
	if i.wrote == "" {
		return unknown, nil
	}
	if text, _, _ := stamp(ctx, b, o); i.wrote != o.Remote()+" "+text {
		if keepsMarker(b) {
			return changed, nil
		}
		return theirs, nil
	}
	if !i.sure {
		return unknown, nil
	}
	return ours, nil
}

// commitSoon is how long the proof of a temporary file counts. A server that has restarted
// meanwhile can have lost what it had not yet written to its disk, and show a file of the
// right size without its content. No server restarts that fast.
//
// Nobody can ask whether that has happened: rclone sends a lost question again by itself, so a server that was away only seems to
// be slow.
const commitSoon = 10 * time.Second

// isOld reports whether a proof from then does not count any more. The clock can have been set back.
func isOld(proven time.Time) bool {
	age := wallClock().Sub(proven)
	return age < 0 || age > commitSoon
}

// commitPause is how long commit waits before it sends a rename again, and mostRenames is how many it
// sends. Some WebDAV servers lock a new file for a moment, or are busy.
const (
	commitPause = 500 * time.Millisecond
	mostRenames = 3
)

// wallClock is the time without what Go adds to compare times, which stands still while the computer
// sleeps.
func wallClock() time.Time { return time.Now().Round(0) }

// commit renames the temporary file. The caller cannot know whether an earlier try has done
// it, because the answer of the server can have been lost.
func (t *Files) commit(ctx context.Context, b *rcl.Backend, u queue.Upload, r queue.Receipt, i *item) error {
	from, to := partial(u), u.Target.Path
	want := content{size: r.Size, sums: map[hash.Type]string{proof: r.SHA256}}
	o, err := lookAt(ctx, b, from)
	if err != nil {
		return i.unproven(b, err)
	}
	if o != nil {
		size := o.Size()
		damaged := size >= 0 && size != r.Size
		if !damaged && isOld(i.proven) {
			err := i.prove(ctx, b, o, want)
			if damaged = errors.Is(err, errDiffers); err != nil && !damaged {
				return i.unproven(b, err)
			}
		}
		if damaged {
			i.proven = time.Time{}
			return wire.Errorf(wire.CodeRemoteError, "%w and before it got its name", queue.ErrDamaged)
		}
	}
	// The next call finds out whether the server only shows the copy late, or has lost the rename.
	errNotShown := wire.Errorf(wire.CodeRemoteError, "the target has renamed the copy, but does not have it")
	hasTried := false
	for try := 1; o != nil; try++ {
		final, err := holder(ctx, b, to)
		if err != nil && !errors.Is(err, queue.ErrExists) {
			return i.unproven(b, err)
		}
		if final != nil || err != nil {
			if err := t.whoHasIt(ctx, b, u, i, final); err != nil {
				return err
			}
			break
		}
		prove := func(f *os.File) error { return i.proveOpened(ctx, b, from, want, f) }
		if err := openForAll(ctx, b, u, i, prove); err != nil {
			return i.unproven(b, err)
		}
		begin := time.Now()
		i.isNamed, hasTried = true, true
		ctx, watched := rcl.WatchMove(ctx)
		renameErr := rename(ctx, b, o, from, to)
		if renameErr == nil {
			final, err := lookAt(ctx, b, to)
			switch {
			case err != nil:
				return i.unproven(b, err)
			case final == nil || final.Size() >= 0 && final.Size() != r.Size:
				return i.unproven(b, errNotShown)
			case !isOld(i.proven) && b.IsStill(ctx, final, i.file):
				return nil
			}
			break // the server can have started again since the proof, or something else had the temporary name in the last moment
		}
		if errors.Is(renameErr, queue.ErrExists) {
			if err := t.whoHasIt(ctx, b, u, i, nil); err != nil {
				return err
			}
			break
		}
		// Either the target has refused, or it has done it and the answer was lost, or it is still at it.
		status, isSent := watched.Answer()
		if v := verdictOf(b, renameErr); v == unclear && (!b.Any(isWebDAV) || davVerdict(status, isSent, renameErr) == unclear) {
			i.late = lateAfter(b, putNew, time.Since(begin), renameErr)
		}
		if o, err = lookAt(ctx, b, from); err != nil {
			return i.unproven(b, renameErr)
		}
		if o == nil {
			break
		}
		if final, err := lookAt(ctx, b, to); errors.Is(err, queue.ErrExists) {
			return queue.ErrExists
		} else if final != nil {
			if err := t.whoHasIt(ctx, b, u, i, final); err != nil {
				return err
			}
			break
		} else if err == nil && !i.late.isOpen() {
			_, isLocal := b.Fs.(*local.Fs)
			i.isNamed, i.isClear = false, isLocal || isAtOnce(b) && t.hear(u.Target.Connection, i).isOver(onItsWayFor)
			if !i.isKnown && !i.isClear && isAtOnce(b) {
				// One of the engine before this one can still be on its way. The code stays: this is no outage, so nothing else has to wait.
				return wire.Errorf(b.CodeOf(renameErr), "%w", because{textOf(renameErr), queue.ErrAtWork})
			}
		}
		// rclone would send it again at once, without a look. See keepTarget.
		if try == mostRenames || !isSent || status != 0 {
			return i.unproven(b, renameErr)
		}
		select {
		case <-time.After(commitPause):
		case <-ctx.Done():
			return i.unproven(b, renameErr)
		}
	}
	// The temporary file is gone, or nobody knows whether the final one is good. It has its name now, or somebody has deleted it.
	final, err := lookAt(ctx, b, to)
	if err != nil {
		return i.unproven(b, err)
	}
	if final == nil {
		if !hasVirtualFolders(b) {
			if err := b.CheckFolder(ctx, folderOf(to)); err != nil {
				return i.unproven(b, err)
			}
		}
		if hasTried {
			return i.unproven(b, errNotShown)
		}
		return wire.Errorf(wire.CodeRemoteError, "the temporary file is gone: %w", queue.ErrDamaged)
	}
	_, err = verify(ctx, b, final, want)
	switch {
	case err == nil:
		return nil
	case !errors.Is(err, errDiffers):
		return i.unproven(b, err)
	case i.hasNoName():
		return queue.ErrExists
	}
	// It is not deleted, because nobody can tell a damaged copy from one that somebody has changed.
	return wire.Errorf(wire.CodeChanged, "%q is not the copy that was verified: the server has damaged it since, or somebody has changed it or put another file there; look at it, and delete it if you want to copy the file again", b.Shown(to))
}

// hasNoName reports whether nothing that was ever sent can have given the copy its final name.
func (i *item) hasNoName() bool { return (i.isKnown || i.isClear) && !i.isNamed }

// unproven is an error after which nobody knows where the copy is, for example because one of its two names cannot be looked at. If
// the rename to the final name was sent, perhaps by the engine before this one, it says that the copy can have that: nobody has proven
// it there.
func (i *item) unproven(b *rcl.Backend, err error) error {
	if i.hasNoName() || errors.Is(err, queue.ErrExists) {
		return err
	}
	return unproven(b.CodeOf(err), err)
}

// unopened is the same for a call that has not begun, because its connection cannot be opened. Other errors stay as they are.
func (t *Files) unopened(u queue.Upload, err error) error {
	open := (*rcl.OpenError)(nil)
	if !errors.As(err, &open) {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if i := t.items[u.Item]; i != nil {
		select {
		case i.turn <- struct{}{}:
			defer func() { <-i.turn }()
			if i.hasNoName() {
				return err
			}
		default: // an earlier call is still at work, and can have sent the rename
		}
	}
	return unproven(wire.CodeOf(err), open.Err)
}

func unproven(code wire.Code, err error) error {
	open := wire.Errorf(code, "%w", queue.Unproven{Err: err})
	if known := (*wire.Error)(nil); errors.As(err, &known) {
		open.Message, open.Details = known.Message, known.Details
	}
	return open
}

// whoHasIt is called when something has the final name, and the look before that one has seen the temporary file. Without an error, that is
// gone by now: a rename whose answer was lost has happened meanwhile, so what has the name can be the copy. final is nil if only the server
// has said so.
func (t *Files) whoHasIt(ctx context.Context, b *rcl.Backend, u queue.Upload, i *item, final fs.Object) error {
	if i.hasNoName() {
		return queue.ErrExists
	}
	temp, err := lookAt(ctx, b, partial(u))
	if err == nil && temp != nil && final == nil {
		if final, err = lookAt(ctx, b, u.Target.Path); err == nil && final == nil {
			err = queue.ErrExists // such as a link that leads nowhere, or another spelling of the name
		}
	}
	if err != nil {
		return i.unproven(b, err)
	}
	if temp == nil {
		return nil
	}
	return t.errTaken(ctx, b, u.Target.Connection, i, final, temp)
}

// errTaken is the error for a file with the final name while the temporary one is there too. Some servers
// copy a file to give it another name, and then delete the old one. They can still be at it when a gateway
// has given up, or when the connection was lost. Then the file is the first part of our own copy.
func (t *Files) errTaken(ctx context.Context, b *rcl.Backend, connection string, i *item, final, temp fs.Object) error {
	last := t.hear(connection, i)
	if _, isLocal := b.Fs.(*local.Fs); isLocal || i.isKnown && !i.late.isOpen() { // nothing is on its way
		return queue.ErrExists
	}
	if isAtOnce(b) {
		// OpenSSH gives a file its new name as a second one, and then takes the old one away.
		if last.isOver(last.limit()) || final.Size() != temp.Size() || !final.ModTime(ctx).Equal(temp.ModTime(ctx)) {
			return queue.ErrExists
		}
		return wire.Errorf(wire.CodeRemoteTimeout, "%w", because{"the server may still be at work on the last request, and what has the name can be the copy", queue.ErrAtWork})
	}
	if last.isOver(goesOnFor) {
		return queue.ErrExists
	}
	if isPart, err := canBePart(ctx, final, temp); err == nil && !isPart {
		return queue.ErrExists
	}
	return wire.Errorf(wire.CodeRemoteTimeout, "%w", because{"the server may still be at work on the last request, and what has the name can be the first part of the copy", queue.ErrAtWork})
}

// canBePart reports whether a file can be a copy of another one that has not come to its end: it has the same
// bytes, or none yet. The beginning tells enough.
func canBePart(ctx context.Context, file, whole fs.Object) (bool, error) {
	if file.Size() == 0 || file.Size() > whole.Size() {
		return file.Size() == 0, nil
	}
	const enough = 1 << 20
	var parts [2][]byte
	for i, o := range []fs.Object{file, whole} {
		var err error
		if parts[i], err = beginOf(ctx, o, enough); err != nil {
			return false, err
		}
	}
	for i, is := range parts[0] {
		if is != 0 && (i >= len(parts[1]) || is != parts[1][i]) {
			return false, nil
		}
	}
	return true, nil
}

// rename gives a file another name in its folder, and must not replace what has that name.
// Nearly every server replaces it, and for some rclone deletes it first, so all callers have
// looked before. Where rclone has a way that is safe in the last moment too, it is used. And where rclone would make the folder again if that has just
// gone with its disk, see rcl.InItsFolder, it is not asked.
func rename(ctx context.Context, b *rcl.Backend, o fs.Object, from, to string) error {
	switch b.Fs.(type) {
	case *local.Fs:
		err := b.RenameOnDisk(from, to)
		if errors.Is(err, os.ErrExist) {
			return queue.ErrExists
		}
		return err
	case *smb.Fs:
		_, err := b.RenameOnSMB(ctx, from, to, true)
		if errors.Is(err, os.ErrExist) {
			return queue.ErrExists
		}
		return err
	case *sftp.Fs:
		// The simple rename, which the protocol does not allow to replace a file, although some servers do it. Move would delete that file, or ask the server
		// to replace it (backend/sftp/sftp.go:1977).
		if isTaken, err := b.Has(ctx, to); err != nil {
			return err
		} else if isTaken {
			return queue.ErrExists
		}
		_, err := b.RenameOnSFTP(ctx, from, to)
		return err
	case *ftp.Fs:
		_, err := b.RenameOnFTP(ctx, from, to)
		return err
	}
	// Not operations.Move: it would copy the file if it cannot be renamed. For webdav,
	// internal/rcl changes the request so that the server refuses to replace a file.
	_, err := b.Fs.Features().Move(rcl.InItsFolder(ctx, b.Fs, to), o, to)
	return err
}

// discard deletes what an upload has left. hasSource reports whether the source is certainly
// still there. It is not asked about a copy that is known to be bad.
func discard(ctx context.Context, b *rcl.Backend, u queue.Upload, i *item, hasSource func() bool) error {
	if i.unused && (u.Half == nil || u.Half.Size == 0 && u.Half.Parts == "") {
		i.unused = false
		return nil
	}
	if u.Half != nil && u.Half.Parts != "" {
		if err := endParts(ctx, b, u.Target.Path, u.Half.Parts); err != nil {
			return err
		}
	}
	if !b.IsDirect() {
		if err := discardPartial(ctx, b, u); err != nil {
			return err
		}
		if err := b.RemoveApart(ctx, partial(u)); err != nil {
			return err
		}
		i.settle()
		return nil
	}
	return discardDirect(ctx, b, u, i, hasSource, true)
}

// discardDirect is discard for a file under its final name. With isAsked, an S3 store is asked to delete it only if it is still the same object.
func discardDirect(ctx context.Context, b *rcl.Backend, u queue.Upload, i *item, hasSource func() bool, isAsked bool) error {
	var store *bucket
	var now stored
	if isAsked {
		store, now = storedAt(ctx, b, u.Target.Path)
	}
	o, err := lookAt(ctx, b, u.Target.Path)
	if errors.Is(err, queue.ErrExists) || err == nil && o == nil {
		i.forget()
		return nil
	}
	if err != nil {
		return err
	}
	owner, err := ownerOf(ctx, b, o, u.Item, i)
	if err != nil {
		return err
	}
	kept := wire.Errorf(wire.CodeRemoteError, "%q can be a broken, old or half-written copy, but also a file of somebody else or the last copy, so it was not deleted", u.Target.Path)
	switch owner {
	case theirs:
		return nil // i still knows that, for the next call
	case changed:
		// Either somebody has edited it, or the server describes the same file in another way
		// now. Then it is still the bad copy.
		if i.suspect {
			return kept
		}
		return nil
	case ours:
		// If only the proof is missing, the file looks complete to everybody, and the user may
		// have deleted the source meanwhile.
		if !i.suspect && !hasSource() {
			return kept
		}
		if store == nil {
			err = remove(ctx, b, o)
		} else if _, err = store.removeOne(ctx, now); errors.Is(err, errAnother) || outcomeOf(err) == isUnmet {
			// Somebody has just saved another one, or a gateway shows another ETag than the store compares. The next look tells which.
			return discardDirect(ctx, b, u, i, hasSource, false)
		}
		if err != nil {
			return err
		}
	case unknown:
		if i.suspect || b.ShowsUploads() {
			return kept
		}
		// In an object store such a file is complete, even if it is from this upload. The next
		// Upload compares it with the source.
	}
	i.forget()
	return nil
}

func discardPartial(ctx context.Context, b *rcl.Backend, u queue.Upload) error {
	name := partial(u)
	o, err := lookAt(ctx, b, name)
	if err != nil {
		return err
	}
	if o != nil {
		return remove(ctx, b, o)
	}
	if hasVirtualFolders(b) {
		return nil
	}
	// If the folder cannot be read, or its disk is not mounted, the file may still be there.
	if err := b.CheckFolder(ctx, folderOf(name)); err != nil {
		if wire.CodeOf(err) == wire.CodePathNotFound {
			return nil
		}
		return err
	}
	if folder, dot, shown := partsOfPartial(u); dot != "" && isFTP(b) {
		return discardHidden(ctx, b, name, folder+shown)
	}
	return nil
}

// discardHidden deletes a temporary file that an FTP server may only keep quiet about, because
// its name starts with a dot. rclone deletes nothing that it does not see, but it renames
// without looking, so the file gets a name that the server shows.
func discardHidden(ctx context.Context, b *rcl.Backend, name, shown string) error {
	if o, err := lookAt(ctx, b, shown); err != nil {
		return err
	} else if o != nil { // from an earlier try
		if err := remove(ctx, b, o); err != nil {
			return err
		}
	}
	// Most servers refuse to rename a file with the same words whether it is not there or for
	// another reason. So it is made anew first. rclone says that this has failed, because it
	// does not see the file; the rename shows the truth.
	info := object.NewStaticObjectInfo(name, time.Now(), 0, true, nil, nil)
	_, _ = toFTP(b.Fs).Put(ctx, strings.NewReader(""), info)
	// Nothing else has such a name, and it was free a moment ago.
	_, err := b.RenameOnFTP(ctx, name, shown)
	if errors.Is(err, errors.ErrUnsupported) { // another connection, such as crypt, is between the server and us
		err = b.Fs.Features().DirMove(ctx, b.Fs, name, shown)
	}
	if err != nil {
		return err
	}
	o, err := lookAt(ctx, b, shown)
	if err == nil && o == nil {
		err = wire.Errorf(wire.CodeRemoteError, "the server does not show %q", shown)
	}
	if err != nil {
		return err
	}
	return remove(ctx, b, o)
}

// remove deletes a file that an upload has written. rclone says that this has worked although an FTP server
// has refused it (backend/ftp/ftp.go:1496), or a WebDAV server has answered with a list of what it could not
// delete, or with another address. So there, somebody has to look.
func remove(ctx context.Context, b *rcl.Backend, o fs.Object) error {
	if err := o.Remove(ctx); err != nil {
		return err
	}
	if !isFTP(b) && !b.Any(isWebDAV) {
		return nil
	}
	left, err := lookAt(ctx, b, o.Remote())
	switch {
	case errors.Is(err, queue.ErrExists):
		return nil // a folder of somebody else
	case err == nil && left != nil:
		return wire.Errorf(wire.CodeRemoteError, "the server still has %q, although it was asked to delete it", o.Remote())
	}
	return err
}
