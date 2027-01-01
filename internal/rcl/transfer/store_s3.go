package transfer

import (
	"bytes"
	"cmp"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/rclone/rclone/lib/rest"
)

const (
	// atOnce is how many copies, or other requests about one object each, run at a time for one connection.
	atOnce = 16
	// manyKeys is how many objects one request can list or delete.
	manyKeys = 1000
	// answersWithin is how long a service may take for a request, and copiesWithin for one that copies. The second is a bit
	// shorter than the time limit of the whole call without progress, which would end everything.
	answersWithin = 30 * time.Second
	copiesWithin  = 9*time.Minute + 30*time.Second
	// goesWithin is how much longer a request that deletes many objects may take for each of them. For 1,000 that is a bit
	// shorter than the five minutes after which rclone gives up a silent connection.
	goesWithin = 250 * time.Millisecond
	// partSize is that of the parts of a copy, unless there would be more than manyParts, or than the service allows.
	partSize  = 512 << 20
	manyParts = 10_000
	// partsAtOnce is how many parts of one object are copied at a time.
	partsAtOnce = 4
	// mostChanges is how many times others may change something while it is copied, and how many times the service may show
	// something that it has deleted.
	mostChanges = 5
	// longestKey is that of a key, in bytes.
	longestKey = 1024
	// noVersion is the id of what was written while the bucket kept no versions. The next one of that time replaces it, and
	// gets the same id.
	noVersion = "null"
)

// smallestPart is what a service takes for every part but the last one. Tests use less.
var smallestPart int64 = 5 << 20

// bucket sends the requests of filebridge itself to one bucket. Each one is sent once. It belongs to one call.
type bucket struct {
	s3   *rcl.S3
	name string
	// Both are from the try-out: the server does not keep all conditions, or nobody can take a marker away.
	ignores, noWayBack bool
	// partsStay says that the service refuses to take away the parts of a copy that has not come to its end. No list shows them.
	partsStay *atomic.Bool
	sizes     *sizes             // some tests have none
	class     types.StorageClass // of what put makes

	state *bucketState    // what all calls for this bucket share
	turns chan struct{}   // has room for the requests that run at a time, or is nil
	stop  <-chan struct{} // see queue.Relocating
}

// bucketState is what this engine has found out about a bucket.
type bucketState struct {
	turn chan struct{} // has room for the one who tries the bucket out
	left []stored      // what an interrupted try-out could not take away; only for that one

	mu                 sync.Mutex
	isTried            bool
	ignores, noWayBack bool
	// hadVersions says that the bucket kept versions then, so that somebody knows whether a marker can go. If it keeps some
	// only since then, or if the answer was no, triesAgain says that this has to be found out before anything else.
	hadVersions, triesAgain bool
	noMarkers               bool // a deletion hides the old version without a marker, as at Google
	hasVersions             bool // an answer has named a version, or a marker
	saysVersions            bool // the service has answered the question whether the bucket keeps some
	noIDs                   bool // the ids of versions in its answers mean nothing, because the bucket keeps none
	oneByOne                bool // the server does not know DeleteObjects
	// looksAlone says that it has refused a DeleteObject because of the ETag. As long as nobody has seen that, it counts as one
	// that does not look there, also if it does for DeleteObjects.
	looksAlone bool
	noSource   bool // it copies an original also if that has another ETag than the request says
	// It refuses to look whether something has the name of a copy, or which ETag a part of the original has, or an object
	// that goes. noRestored: it does not say what is restored from an archive.
	noNewIf, noPartIf, noDeleteIf, noRestored bool
	rules                                     []rule
	hasRules, isRulesDenied                   bool
	rulesRead                                 time.Time
}

func newBucketState() *bucketState { return &bucketState{turn: make(chan struct{}, 1)} }

func (b *bucketState) get(value *bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return *value
}

func (b *bucketState) set(value *bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	*value = true
}

// ignoresSome reports whether the server does not keep all conditions, as far as somebody has seen that by now.
func (b *bucketState) ignoresSome() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ignores || b.oneByOne && !b.looksAlone
}

// shared returns the state. Tests make buckets without one.
func (s *bucket) shared() *bucketState {
	if s.state == nil {
		s.state = newBucketState()
	}
	return s.state
}

// stored is one object, with its whole key.
type stored struct {
	key, etag, class string
	size             int64
	version          string // only in a list of versions, or if the service has just said it
	isMarker         bool
	isRestored       bool // from an archive, for some days
	isUnsized        bool // the list has left the size out
	isUnsaid         bool // and nobody has said it since then either, so it is 0; see measure
}

// isArchived reports whether nobody can read or copy an object before somebody has restored it.
func (o stored) isArchived() bool {
	return !o.isRestored && (o.class == string(types.StorageClassGlacier) || o.class == string(types.StorageClassDeepArchive))
}

// fits reports whether an object can have the size that somebody has seen before, if that is known. rclone takes 0 for one that a
// list has left out.
func (o stored) fits(size *int64) bool {
	return size == nil || *size == o.size || *size == 0 && o.isUnsized
}

// canBeAsLarge reports whether two objects can have the same size, as far as somebody has said it.
func (o stored) canBeAsLarge(as stored) bool {
	return o.size == as.size || o.isUnsaid || as.isUnsaid
}

// isMark is isFolderMark for an object of a list.
func (o stored) isMark() bool {
	return isFolderMark(queue.Object{Name: o.key, Size: o.size, ETag: o.etag, Unsized: o.isUnsaid})
}

// isTag reports whether two ETags are the same. Some answers have them without quotes. An empty one says nothing.
func isTag(one, other string) bool {
	one, other = strings.Trim(one, `"`), strings.Trim(other, `"`)
	return one != "" && one == other
}

// storeState is what all buckets of a connection share.
type storeState struct {
	id       string // see rcl.S3
	isInRoot bool
	turns    chan struct{}
	buckets  map[string]*bucketState
}

// bucketOf also translates a path into its key, with the rules of rclone for characters. The error is
// errors.ErrUnsupported if the connection is no object store that filebridge can change, and a refusal if the path is that
// of the bucket itself, or if an option of the connection is in the way.
func (t *Files) bucketOf(ctx context.Context, b *rcl.Backend, path string) (s *bucket, key string, err error) {
	server, err := b.S3()
	switch {
	case err != nil:
		return nil, "", err
	case server.InTheWay != "":
		return nil, "", refuseForGood(wire.CodeCannotMove, "%s has the option %s on, and with that filebridge cannot move or delete anything, or make folders or empty files; make a connection without it", t.runtime.Named(server.Connection), server.InTheWay)
	case path != "":
		if path, err = b.Path(path); err != nil {
			return nil, "", err
		}
	}
	name, key := server.Key(path)
	if path == "" || key == "" {
		return nil, "", refuseForGood(wire.CodeBadRequest, "%q is the bucket or the root of the connection itself, and filebridge only changes what is in it", cmp.Or(path, name))
	}
	if server.Client, err = b.Locate(ctx, path); err != nil {
		return nil, "", err
	}
	if server.PartsFrom > 0 {
		server.PartsFrom = max(server.PartsFrom, smallestPart)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	store := t.stores[server.Connection]
	if store == nil || store.id != server.ID {
		store = &storeState{id: server.ID, isInRoot: server.IsInRoot(), turns: make(chan struct{}, atOnce), buckets: map[string]*bucketState{}}
		t.stores[server.Connection] = store
	}
	place := store.place(path)
	if store.buckets[place] == nil {
		store.buckets[place] = newBucketState()
	}
	return &bucket{s3: server, name: name, state: store.buckets[place], turns: store.turns, partsStay: new(atomic.Bool), sizes: new(sizes)}, key, nil
}

// storedAt returns what an S3 store has under a name, before somebody finds out whose it is. Only that one is deleted then: a program can save a new file
// there between the look and the deletion, and rclone names no condition, and even asks a second time if an answer is lost. The bucket is nil if the server
// does not say it, and for everything else than S3.
func storedAt(ctx context.Context, b *rcl.Backend, path string) (*bucket, stored) {
	server, err := b.S3()
	if err != nil || server.InTheWay != "" {
		return nil, stored{}
	}
	if server.Client, err = b.Locate(ctx, path); err != nil {
		return nil, stored{}
	}
	name, key := server.Key(path)
	about, err := send(ctx, answersWithin, server.Client.HeadObject, &s3.HeadObjectInput{Bucket: &name, Key: &key, RequestPayer: server.Payer})
	if err != nil || strings.Trim(aws.ToString(about.ETag), `"`) == "" {
		return nil, stored{}
	}
	return &bucket{s3: server, name: name}, stored{key: key, etag: aws.ToString(about.ETag)}
}

// place returns the key of storeState.buckets for a path.
func (s *storeState) place(path string) string {
	if s.isInRoot {
		return ""
	}
	name, _, _ := strings.Cut(path, "/")
	return name
}

// once makes the library send a request only once. After a lost answer it would send a deletion again, and that could
// delete what somebody has written meanwhile.
func once(o *s3.Options) { o.Retryer, o.HTTPClient = aws.NopRetryer{}, bodyReader{o.HTTPClient} }

// bodyReader is a client that only reads the body of a request, although that could write itself. The library closes the body
// when an answer begins. If the service was so fast that Go is still asking whether the body has an end, writing itself is an
// error then (smithy-go 1.28.5, transport/http/internal/io, WriteTo), and Go closes the connection in the middle of the answer.
type bodyReader struct{ next s3.HTTPClient }

func (c bodyReader) Do(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		r.Body = struct{ io.ReadCloser }{r.Body}
	}
	return c.next.Do(r)
}

// withMD5 adds the checksum that all servers know. The library itself sends another one, or none.
func withMD5(o *s3.Options) {
	o.APIOptions = append(o.APIOptions, smithyhttp.AddContentChecksumMiddleware)
}

// withExpires adds this header as the original has it. Many programs write 0 there, and the library only takes a time.
func withExpires(value string) func(*s3.Options) {
	return func(o *s3.Options) {
		if value != "" {
			o.APIOptions = append(o.APIOptions, smithyhttp.SetHeaderValue("Expires", value))
		}
	}
}

// errStopped is what a call ends with when somebody has paused or cancelled.
var errStopped = wire.Errorf(wire.CodeRemoteTimeout, "%w", as{context.Canceled})

// as marks an error that the caller of Relocate gets as it is.
type as struct{ error }

func (a as) Unwrap() error { return a.error }

func (s *bucket) isStopped() bool {
	select {
	case <-s.stop:
		return true
	default:
		return false
	}
}

// send sends one request. An answer is a sign of life for the call.
func send[I, O any](ctx context.Context, limit time.Duration, request func(context.Context, *I, ...func(*s3.Options)) (*O, error), in *I, more ...func(*s3.Options)) (*O, error) {
	own, cancel := context.WithTimeoutCause(ctx, limit, errSilent)
	defer cancel()
	out, err := request(own, in, append(more, once)...)
	switch {
	case ctx.Err() != nil:
		if err != nil {
			err = context.Cause(ctx)
		}
	case err != nil && own.Err() != nil:
		err = errSilent
	case rcl.WasNotSent(err):
		err = notSent{rcl.Said(err)}
	default:
		rcl.Progress(ctx)
	}
	return out, rcl.Said(err)
}

var errSilent = wire.Errorf(wire.CodeRemoteTimeout, "the service has not answered in time")

// takeTurn waits until fewer than atOnce requests run.
func (s *bucket) takeTurn(ctx context.Context) (leave func(), err error) {
	if s.turns == nil {
		return func() {}, nil
	}
	select {
	case s.turns <- struct{}{}:
		return func() { <-s.turns }, nil
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

// outcome is what an error says about a request that changes something.
type outcome int

const (
	isDone    outcome = iota
	isUnmet           // a condition was not kept, so nothing has happened
	isMissing         // there is no such object
	isBusy            // the service has no time, and has done nothing
	isUnclear         // nobody knows
	isRefused         // the service will say the same next time
)

func outcomeOf(err error) outcome {
	switch {
	case err == nil:
		return isDone
	case errors.As(err, new(noTime)):
		return isBusy
	case errors.As(err, new(refusal)): // of our own, so it has no status
		return isRefused
	}
	return outcomeOfCode(statusOf(err), serviceCode(err))
}

// statusOf returns the status of an answer, or 0 if there was none.
func statusOf(err error) int {
	var answer interface{ HTTPStatusCode() int }
	if !errors.As(err, &answer) {
		return 0
	}
	// The library makes 500 of 200 if there is an error in the answer. But then it is from the service itself, and not from a
	// gateway that has given up.
	if own, isIt := answer.(interface{ HTTPResponse() *smithyhttp.Response }); isIt && strings.HasPrefix(own.HTTPResponse().Status, "200") {
		return http.StatusOK
	}
	return answer.HTTPStatusCode()
}

// serviceCode returns what the service has said about a request or about one object of it, or "".
func serviceCode(err error) string {
	var answer smithy.APIError
	if errors.As(err, &answer) {
		return answer.ErrorCode()
	}
	return ""
}

// outcomeOfCode is outcomeOf for an answer about one of many objects too, which has no status.
func outcomeOfCode(status int, code string) outcome {
	switch code {
	case "PreconditionFailed":
		return isUnmet
	case "NoSuchKey", "NoSuchVersion", "NotFound", "NoSuchUpload":
		return isMissing
	case "SlowDown", "SlowDownRead", "SlowDownWrite", "ServiceUnavailable", "TooManyRequests", "ThrottlingException":
		if status/100 == 5 && status != http.StatusServiceUnavailable { // see isOnItsWay
			return isUnclear
		}
		return isBusy
	case "InternalError", "RequestTimeout", "OperationAborted", "ConditionalRequestConflict":
		return isUnclear
	}
	switch {
	case status == http.StatusPreconditionFailed:
		return isUnmet
	case status == http.StatusNotFound:
		return isMissing
	case status == http.StatusNotImplemented, status == http.StatusInsufficientStorage, status/100 == 4 && status != http.StatusConflict && status != http.StatusRequestTimeout && status != http.StatusTooManyRequests:
		return isRefused
	case status == 0 && code != "" && code != "UnknownError": // which Ceph says with the status 500, and that is not there for one of many
		return isRefused
	}
	return isUnclear
}

// noTime is about a service that has done nothing for now, like an answer with the status 503.
type noTime struct{ error }

func (n noTime) HTTPStatusCode() int { return http.StatusServiceUnavailable }

// isPassing reports whether the same request can have another answer soon.
func isPassing(err error) bool { f := outcomeOf(err); return f == isBusy || f == isUnclear }

// isNoAnswer reports whether an error says nothing about what was asked for: the same request can have another answer soon, or
// something is wrong with the sign-in.
func isNoAnswer(err error) bool {
	return err != nil && (isPassing(err) || !isForbidden(err) && !isUnknown(err) && outcomeOf(err) != isMissing)
}

// isOnItsWay reports whether a request can still do something after its error. An answer with 4xx, 501, 503 or 507 says that
// nothing has happened. A gateway that has given up says 500, 502 or 504, and the server behind it can still be at work.
func isOnItsWay(err error) bool {
	status := statusOf(err)
	return err != nil && !errors.Is(err, errStopped) && !rcl.WasNotSent(err) && outcomeOf(err) != isRefused && status/100 != 4 && status != http.StatusServiceUnavailable
}

// isForbidden reports whether the key may not do something. A wrong key is another matter.
func isForbidden(err error) bool {
	return slices.Contains([]string{"AccessDenied", "Forbidden", "AllAccessDisabled"}, serviceCode(err))
}

// isAboutSignIn reports whether a service refuses every request, because something is wrong with the key or the clock.
func isAboutSignIn(err error) bool {
	return statusOf(err) == http.StatusUnauthorized || slices.Contains([]string{"ExpiredToken", "InvalidToken", "TokenRefreshRequired",
		"AuthorizationHeaderMalformed", "InvalidAccessKeyId", "SignatureDoesNotMatch", "RequestTimeTooSkewed"}, serviceCode(err))
}

// isFull reports whether the storage has no room for anything new.
func isFull(err error) bool {
	return statusOf(err) == http.StatusInsufficientStorage || slices.Contains([]string{"XMinioStorageFull", "XMinioAdminBucketQuotaExceeded", "QuotaExceeded"}, serviceCode(err))
}

// isUnknown reports whether a server does not know a request. Services also say 400 if something is wrong with the sign-in,
// the connection or the encryption key, and that has nothing to do with the kind of the request.
func isUnknown(err error) bool {
	code := serviceCode(err)
	if strings.HasPrefix(code, "KMS.") || isFull(err) || isAboutSignIn(err) || slices.Contains([]string{"RequestTimeout", "IncompleteBody", "BadDigest"}, code) {
		return false
	}
	return slices.Contains([]int{http.StatusBadRequest, http.StatusMethodNotAllowed, http.StatusNotImplemented}, statusOf(err))
}

// optional returns nil for an empty text, so that the request does not have it.
func optional(text string) *string {
	if text == "" {
		return nil
	}
	return &text
}

// recorder keeps the answer to one request as the service has sent it. The library leaves out what it does not know, and
// the order in which versions and markers come.
type recorder struct {
	next s3.HTTPClient
	body []byte
}

func (r *recorder) Do(req *http.Request) (*http.Response, error) {
	resp, err := r.next.Do(req)
	if err != nil {
		return resp, err
	}
	defer resp.Body.Close()
	if r.body, err = io.ReadAll(io.LimitReader(resp.Body, maxAnswer)); err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(r.body))
	return resp, nil
}

// maxAnswer is much more than a page of a list needs.
const maxAnswer = 64 << 20

func (r *recorder) use(o *s3.Options) { r.next, o.HTTPClient = o.HTTPClient, r }

// list calls each for every object whose key begins with prefix, in the order of the keys, and for no more than most if
// that is not 0. The service can leave the sizes out, see sized.
func (s *bucket) list(ctx context.Context, prefix string, most int, each func(stored) error) error {
	return s.pages(ctx, prefix, most, func(all []stored) error {
		for _, o := range all {
			if err := each(o); err != nil {
				return err
			}
		}
		return nil
	})
}

// sized is list for those who need the sizes too, see measure. The prefix is that of a file or of a folder.
func (s *bucket) sized(ctx context.Context, prefix string, most int, each func(stored) error) error {
	return s.pages(ctx, prefix, most, func(all []stored) error {
		ours := all
		if !strings.HasSuffix(prefix, "/") { // all others only begin like the file, and come after it
			ours = all[:min(1, len(all))]
			if len(ours) > 0 && ours[0].key != prefix {
				ours = nil
			}
		}
		if err := s.measure(ctx, ours); err != nil {
			return err
		}
		for _, o := range all {
			if err := each(o); err != nil {
				return err
			}
		}
		return nil
	})
}

// pages is list with everything of a page at once.
func (s *bucket) pages(ctx context.Context, prefix string, most int, each func(all []stored) error) error {
	about := []types.OptionalObjectAttributes{types.OptionalObjectAttributesRestoreStatus}
	state := s.shared()
	if state.get(&state.noRestored) {
		about = nil
	}
	size := int32(manyKeys)
	if most > 0 {
		size = int32(min(most, manyKeys))
	}
	after := ""
	for n := 0; ; {
		if s.isStopped() {
			return errStopped
		}
		page, err := s.page(ctx, prefix, after, size, about)
		if isUnknown(err) && about != nil {
			about = nil
			if page, err = s.page(ctx, prefix, after, size, nil); err == nil {
				state.set(&state.noRestored)
			}
		}
		if err != nil {
			return err
		}
		if most > 0 { // not every server keeps to that
			page.objects = page.objects[:min(most-n, len(page.objects))]
		}
		entries := make([]stored, len(page.objects))
		for i, o := range page.objects {
			key, err := nameIn(aws.ToString(o.Key), page.encoding, prefix)
			if err != nil {
				return err
			}
			entries[i] = stored{key: key, etag: aws.ToString(o.ETag), class: string(o.StorageClass), size: aws.ToInt64(o.Size), isUnsized: o.Size == nil, isUnsaid: o.Size == nil}
			entries[i].isRestored = o.RestoreStatus != nil && !aws.ToBool(o.RestoreStatus.IsRestoreInProgress) && o.RestoreStatus.RestoreExpiryDate != nil
		}
		if err := each(entries); err != nil {
			return err
		}
		if n += len(entries); page.isLast || most > 0 && n == most {
			return nil
		}
		if page.next == "" || page.next == after {
			return s.errOnePage(prefix)
		}
		after = page.next
	}
}

// measure asks for each size that a list has left out. The lists do not do that themselves: most of those who read one do not need
// the sizes, and nobody who has a turn may ask, because each question takes one. If the service does not say a size here either, it
// isUnsaid, and only the ETags say what is the same. As long as somebody gets an answer, the others are asked for again, with fewer at
// a time.
func (s *bucket) measure(ctx context.Context, all []stored) error {
	var open []*stored
	for i := range all {
		if o := &all[i]; o.isUnsaid && !s.sizes.know(o) {
			open = append(open, o)
		}
	}
	for most, lost := atOnce, 0; len(open) > 0; most = max(1, most/2) {
		var silent atomic.Int64 // how many in a row have got no answer
		var isAny, ends atomic.Bool
		errs := make([]error, len(open))
		sideBySide(len(open), most, func(i int) {
			if errs[i] = errNotAsked; ends.Load() || silent.Load() >= 2*atOnce || s.isStopped() || ctx.Err() != nil {
				return
			}
			switch errs[i] = s.askSize(ctx, open[i]); {
			case errs[i] == nil:
				isAny.Store(true)
				silent.Store(0)
			case isPassing(errs[i]):
				silent.Add(1)
			default:
				ends.Store(true)
			}
		})
		if ctx.Err() != nil {
			return context.Cause(ctx)
		} else if s.isStopped() {
			return errStopped
		}
		var last error
		left := open[:0]
		for i, err := range errs {
			switch {
			case err == nil:
				continue
			case err == errNotAsked:
			case !isPassing(err):
				return err
			default:
				last = err
			}
			left = append(left, open[i])
		}
		if lost++; isAny.Load() {
			lost = 0
		}
		if lost == mostChanges || lost > 0 && outcomeOf(last) != isBusy {
			return last
		}
		if open = left; len(open) > 0 {
			if err := pause(ctx, s.stop, lost+1); err != nil {
				return err
			}
		}
	}
	return nil
}

var errNotAsked = errors.New("nobody has asked for this one yet")

// askSize is measure for one object. If that is another one by now, or has gone, the next list says so.
func (s *bucket) askSize(ctx context.Context, o *stored) error {
	leave, err := s.takeTurn(ctx)
	if err != nil {
		return err
	}
	defer leave()
	now, err := s.about(ctx, o.key, o.version)
	if isNoAnswer(err) {
		return err
	}
	if outcomeOf(err) == isMissing || err == nil && !isTag(now.etag, o.etag) {
		return nil
	}
	if err == nil && now.size >= 0 {
		o.size, o.isUnsaid = now.size, false
	}
	s.sizes.keep(*o)
	return nil
}

// sizes is what one call has heard from measure, because it reads each place several times. As long as an ETag is the same, the size
// is too.
type sizes struct {
	mu  sync.Mutex
	all map[sizeKey]int64 // -1 is for one that the service does not say
}

type sizeKey struct{ key, etag, version string }

func (s *sizes) know(o *stored) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	size, isKnown := s.all[sizeKey{o.key, o.etag, o.version}]
	if isKnown {
		o.size, o.isUnsaid = max(0, size), size < 0
	}
	return isKnown
}

func (s *sizes) keep(o stored) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.all == nil {
		s.all = map[sizeKey]int64{}
	}
	if o.isUnsaid {
		o.size = -1
	}
	s.all[sizeKey{o.key, o.etag, o.version}] = o.size
}

// page is one answer to a list. One that is no list, such as an empty body or the page of a proxy, never gets here, because the client
// has refused it (checkKeys in rcl). Here it would look like an empty list, and so prove that everything is gone.
type page struct {
	objects  []types.Object
	encoding string
	isLast   bool
	next     string // how to ask for the next one, if the service has said that
}

func (s *bucket) page(ctx context.Context, prefix, after string, size int32, about []types.OptionalObjectAttributes) (page, error) {
	if s.s3.FirstLists {
		out, err := send(ctx, answersWithin, s.s3.Client.ListObjects, &s3.ListObjectsInput{
			Bucket: &s.name, Prefix: &prefix, Marker: optional(after), EncodingType: types.EncodingTypeUrl, MaxKeys: &size, RequestPayer: s.s3.Payer, OptionalObjectAttributes: about,
		})
		if err != nil {
			return page{}, err
		}
		// Only a list of folders has to name the next page, and Ceph up to version 18 does not encode that name as it says.
		next := aws.ToString(out.NextMarker)
		if n := len(out.Contents); n > 0 {
			next = aws.ToString(out.Contents[n-1].Key)
		}
		next, err = nameIn(next, string(out.EncodingType), "")
		return page{out.Contents, string(out.EncodingType), !aws.ToBool(out.IsTruncated), next}, err
	}
	out, err := send(ctx, answersWithin, s.s3.Client.ListObjectsV2, &s3.ListObjectsV2Input{
		Bucket: &s.name, Prefix: &prefix, ContinuationToken: optional(after), EncodingType: types.EncodingTypeUrl, MaxKeys: &size, RequestPayer: s.s3.Payer, OptionalObjectAttributes: about,
	})
	if err != nil {
		return page{}, err
	}
	return page{out.Contents, string(out.EncodingType), !aws.ToBool(out.IsTruncated), aws.ToString(out.NextContinuationToken)}, nil
}

// errOnePage is about a page that is not the last one and does not say how to get the next one.
func (s *bucket) errOnePage(prefix string) error {
	return wire.Errorf(wire.CodeCannotMove, "this server cannot list more than 1,000 files, so %q cannot be moved or deleted", strings.TrimSuffix(s.shown(prefix), "/"))
}

// nameIn returns a name of a list.
func nameIn(name, encoding, prefix string) (string, error) {
	if encoding == string(types.EncodingTypeUrl) {
		plain, err := url.QueryUnescape(name)
		if err != nil {
			return "", wire.Errorf(wire.CodeRemoteError, "the service has sent the name %q, which nobody can read", name)
		}
		name = plain
	}
	if !strings.HasPrefix(name, prefix) {
		return "", wire.Errorf(wire.CodeRemoteError, "the service was asked for names that begin with %q, and has sent %q", prefix, name)
	}
	return name, nil
}

// errNoMarkers is the answer to every question for versions where a deletion sets no marker. It counts as one of a server that
// does not know versions, because nobody could bring anything back there.
var errNoMarkers = wire.Errorf(wire.CodeRemoteError, "%w", unknownThere{errors.New("this service keeps what is deleted, but not so that somebody could bring it back; filebridge copies it to the trash with the next try")})

type unknownThere struct{ error }

func (unknownThere) HTTPStatusCode() int { return http.StatusNotImplemented }

// versions calls each once for every such key, with its versions and markers, the newest first. The service can leave the sizes out,
// see measure.
func (s *bucket) versions(ctx context.Context, prefix string, each func(all []stored) error) error {
	return s.versionsAfter(ctx, prefix, "", each)
}

// versionsAfter is versions without what is in the list up to the key after, unless the server does not look at that.
func (s *bucket) versionsAfter(ctx context.Context, prefix, after string, each func(all []stored) error) error {
	state := s.shared()
	if state.get(&state.noMarkers) {
		return errNoMarkers
	}
	in := &s3.ListObjectVersionsInput{Bucket: &s.name, Prefix: &prefix, KeyMarker: optional(after), EncodingType: types.EncodingTypeUrl, MaxKeys: aws.Int32(manyKeys), RequestPayer: s.s3.Payer}
	var all []stored // of the last key, in the order of the service
	latest := -1     // the one that it calls the latest
	before := after  // the key before that one
	repeats := 0     // in a row, without getting to another key
	end := func() error {
		if len(all) == 0 {
			return nil
		}
		switch {
		case latest == 0:
		case latest == len(all)-1:
			slices.Reverse(all)
		case repeats == mostChanges && latest < 0 && !state.get(&state.hadVersions) && !slices.ContainsFunc(all, func(v stored) bool { return v.isMarker }):
			// It was deleted, and no marker says so. After a try-out with versions, that would be known. One list alone proves
			// nothing about the whole bucket, so nobody remembers it.
			return errNoMarkers
		default:
			return errNoOrder(s.shown(all[0].key))
		}
		last := all
		all, latest, before, repeats = nil, -1, last[0].key, 0
		return each(last)
	}
	for {
		if s.isStopped() {
			return errStopped
		}
		answer := &recorder{}
		out, err := send(ctx, answersWithin, s.s3.Client.ListObjectVersions, in, answer.use)
		if err != nil {
			return err
		}
		var page struct {
			Entries []versionEntry `xml:",any"`
		}
		if err := xml.Unmarshal(answer.body, &page); err != nil {
			return wire.Errorf(wire.CodeRemoteError, "nobody can read the list of versions: %w", err)
		}
		encoding := string(out.EncodingType)
		entries := slices.DeleteFunc(page.Entries, func(e versionEntry) bool { return !e.isMarker() && e.XMLName.Local != "Version" })
		for i := range entries {
			if entries[i].Key, err = nameIn(entries[i].Key, encoding, prefix); err != nil {
				return err
			}
		}
		next := aws.ToString(out.NextKeyMarker)
		if n := len(entries); n == 0 || entries[n-1].Key != next { // Ceph up to version 18 and Swift do not encode this one
			if next, err = nameIn(next, encoding, ""); err != nil {
				return err
			}
		}
		entries, isInOrder := inOrder(entries, next)
		if !isInOrder {
			return errNoOrder(strings.TrimSuffix(s.shown(prefix), "/"))
		}
		isFirst, isTwice := true, false
		var unknown error // see errNoOrder
		for _, e := range entries {
			key := e.Key
			if isTwice = isFirst && slices.ContainsFunc(all, func(v stored) bool { return v.key == key && v.version == e.VersionId }); isTwice {
				break
			}
			isFirst = false
			if len(all) > 0 && all[0].key != key {
				if err := end(); errors.As(err, new(noOrder)) {
					unknown = err
					break
				} else if err != nil {
					return err
				}
			}
			if e.IsLatest {
				latest = len(all)
			}
			isUnsized := e.Size == nil && !e.isMarker()
			all = append(all, stored{key: key, etag: e.ETag, class: e.StorageClass, size: aws.ToInt64(e.Size), isUnsized: isUnsized, isUnsaid: isUnsized, version: e.VersionId, isMarker: e.isMarker()})
		}
		if unknown == nil && !isTwice && !aws.ToBool(out.IsTruncated) {
			err := end()
			if !errors.As(err, new(noOrder)) {
				return err
			}
			unknown = err
		}
		if unknown != nil {
			// SeaweedFS says that while it is at work on the name. So it gets some time before that counts.
			if repeats++; repeats > mostChanges {
				return unknown
			}
			select {
			case <-time.After(orderAgain):
			case <-ctx.Done():
				return context.Cause(ctx)
			}
			all, latest, in.KeyMarker, in.VersionIdMarker = nil, -1, optional(before), nil
			continue
		}
		if isTwice {
			// Somebody has just written the version with the id "null" anew, with which the last page has ended. So it is on top by
			// now, and what was above it comes once more. Nobody could tell from that what is below what.
			if repeats++; repeats > mostChanges {
				return s.errOnePage(prefix)
			}
			all, latest, in.KeyMarker, in.VersionIdMarker = nil, -1, optional(before), nil
			continue
		}
		if next == "" || next == aws.ToString(in.KeyMarker) && aws.ToString(out.NextVersionIdMarker) == aws.ToString(in.VersionIdMarker) {
			return s.errOnePage(prefix)
		}
		in.KeyMarker, in.VersionIdMarker = &next, optional(aws.ToString(out.NextVersionIdMarker))
	}
}

// errNoOrder is about a name of which nobody can say what is on top.
func errNoOrder(name string) error {
	return wire.Errorf(wire.CodeCannotMove, "%w", noOrder{fmt.Errorf("the service does not say which version of %q is the latest one, so nothing can be moved or deleted here", name)})
}

type noOrder struct{ error }

// orderAgain is how long the next question for the versions of such a name waits.
const orderAgain = 500 * time.Millisecond

// shown returns a key, or a part of one, as the user knows it.
func (s *bucket) shown(key string) string { return s.s3.Shown(key) }

func (s *bucket) written(name string) string { return s.s3.Written(name) }

// source is an original as the header of a copy wants it.
func (s *bucket) source(from stored) *string {
	name := strings.ReplaceAll(rest.URLPathEscape(s.name+"/"+from.key), "+", "%2B")
	if from.version != "" {
		name += "?versionId=" + url.QueryEscape(from.version)
	}
	return &name
}

// ifSource is the condition that an original is still what the last list has shown. A version with an id of its own never
// changes, and a server could look at the ETag of what can be seen in its place.
func ifSource(from stored) *string {
	if from.version != "" && from.version != noVersion {
		return nil
	}
	return &from.etag
}

// classFor returns the class for the copy of an object, or nothing. Some servers show a name there that they would not take.
func classFor(from stored) types.StorageClass {
	class := types.StorageClass(from.class)
	if class == types.StorageClassStandard || !slices.Contains(class.Values(), class) {
		return ""
	}
	return class
}

// isHidden reports whether nobody but filebridge knows a key, because it is in the trash, with the random name of an
// operation.
func (s *bucket) isHidden(key string) bool { return isInTrash(s.shown(key)) }

// isInTrash reports whether a path is that of a thing, or in one, that filebridge has put into the trash.
func isInTrash(path string) bool {
	parts := strings.Split(path, "/")
	n := slices.IndexFunc(parts, func(part string) bool { return part == queue.TrashName })
	return n >= 0 && n+2 < len(parts) && itemID.MatchString(parts[n+1])
}

// head asks for everything about an object but its content. The error says so if it is another one by now. See whyRefused.
func (s *bucket) head(ctx context.Context, o stored) (*s3.HeadObjectOutput, error) {
	out, err := s.look(ctx, o)
	if err = s.whyRefused(ctx, o.key, err); outcomeOf(err) == isRefused && !isNoAnswer(err) { // the sign-in can work again by now
		out, err = s.look(ctx, o)
	}
	return out, err
}

// whyRefused returns the error of a HeadObject, or a better one if perhaps only the sign-in is over: the answer to a HeadObject
// has no text for that, and the one to a list has.
func (s *bucket) whyRefused(ctx context.Context, key string, err error) error {
	if outcomeOf(err) == isRefused {
		if why := s.list(ctx, key, 1, func(stored) error { return nil }); isNoAnswer(why) {
			return why
		}
	}
	return err
}

// about asks what is at a key, or what one version of it is. The size is -1 if the answer does not name it.
func (s *bucket) about(ctx context.Context, key, version string) (stored, error) {
	ask := func() (*s3.HeadObjectOutput, error) {
		return send(ctx, answersWithin, s.s3.Client.HeadObject, &s3.HeadObjectInput{Bucket: &s.name, Key: &key, VersionId: optional(version), RequestPayer: s.s3.Payer})
	}
	out, err := ask()
	if err = s.whyRefused(ctx, key, err); outcomeOf(err) == isRefused && !isNoAnswer(err) { // see head
		out, err = ask()
	}
	if err != nil {
		return stored{}, err
	}
	o := stored{key: key, etag: aws.ToString(out.ETag), class: string(out.StorageClass), size: -1, version: aws.ToString(out.VersionId)}
	if out.ContentLength != nil {
		o.size = *out.ContentLength
	}
	return o, nil
}

// look is head for many objects, where the caller asks for the list after all of them.
func (s *bucket) look(ctx context.Context, o stored) (*s3.HeadObjectOutput, error) {
	out, err := send(ctx, answersWithin, s.s3.Client.HeadObject, &s3.HeadObjectInput{
		Bucket: &s.name, Key: &o.key, VersionId: optional(o.version), RequestPayer: s.s3.Payer, ChecksumMode: types.ChecksumModeEnabled,
	})
	if err == nil && !isTag(aws.ToString(out.ETag), o.etag) {
		return nil, errAnother
	}
	return out, err
}

// errAnother means that an object is not the one that was meant.
var errAnother = errors.New("somebody has changed it")

// copy makes and proves one copy, and never replaces anything: queue.ErrExists. That is also the answer if the original has
// changed, because the service says no more than that a condition was not kept. saved gets the id of a copy in parts
// before the first one. The size of the copy is only what it should be; a list says what it is.
func (s *bucket) copy(ctx context.Context, from stored, to string, saved func(parts string) error) (stored, error) {
	if from.size >= s.s3.PartsFrom && s.s3.PartsFrom > 0 {
		return s.copyInParts(ctx, from, to, saved)
	}
	copied, err := s.copyAtOnce(ctx, from, to)
	if state := s.shared(); err == nil && state.get(&state.noSource) && ifSource(from) != nil && !isTag(copied.etag, from.etag) {
		return s.compared(ctx, from, copied)
	}
	return copied, err
}

// compared returns a copy if it has the content of its original, for a server that copies whatever is there. Somebody can have
// changed the original and then changed it back, and then its ETag says nothing. A copy of something else goes again.
func (s *bucket) compared(ctx context.Context, from, copied stored) (stored, error) {
	isSame, err := s.isSame(ctx, from, copied)
	if isSame {
		return copied, nil
	}
	if err == nil {
		wrong := copied
		if wrong.version == noVersion { // what somebody else writes there gets the same one
			wrong.version = ""
		}
		_, refused, err := s.remove(ctx, []stored{wrong})
		if err == nil && refused[wrong.key] == nil {
			return stored{}, queue.ErrExists
		} else if isOnItsWay(err) {
			return stored{}, err
		}
	}
	copied.etag = "" // it is there, and nobody knows what it is; see relocation.prove
	return copied, nil
}

// copyAtOnce is copy with one request, and does not ask what the server has copied.
func (s *bucket) copyAtOnce(ctx context.Context, from stored, to string) (stored, error) {
	leave, err := s.takeTurn(ctx)
	if err != nil {
		return stored{}, err
	}
	defer leave()
	if s.ignores {
		if err := s.isFree(ctx, to); err != nil {
			return stored{}, err
		}
	}
	out, err := s.copyOnce(ctx, from, to, s.ifNew())
	if outcomeOf(err) == isUnmet {
		return stored{}, queue.ErrExists
	}
	if outcomeOf(err) == isMissing && from.isMark() {
		return s.copyFolder(ctx, from, to)
	}
	if err != nil {
		return stored{}, err
	}
	copied := stored{key: to, size: from.size, isUnsaid: from.isUnsaid, class: from.class, version: s.versionOf(out.VersionId)}
	if out.CopyObjectResult != nil {
		copied.etag = aws.ToString(out.CopyObjectResult.ETag)
	}
	return copied, nil
}

// copyFolder makes the marker of a folder anew at another place. SeaweedFS shows such markers, but says that there is
// nothing to copy.
func (s *bucket) copyFolder(ctx context.Context, from stored, to string) (stored, error) {
	about, err := s.head(ctx, from)
	if errors.Is(err, errAnother) {
		return stored{}, queue.ErrExists
	}
	if err != nil {
		return stored{}, err // now it is certain that it has gone
	}
	made, err := s.putNewFolder(ctx, to, aws.ToString(about.ContentType), about.Metadata)
	if err != nil {
		return stored{}, err
	}
	made.class = from.class
	return made, nil
}

// putNewFolder makes a marker, but does not replace one that is there: queue.ErrExists. To SeaweedFS the name of a folder is
// also taken if only something is in it, or was. Other servers refuse the condition. So then a look decides, and the marker
// comes without a condition. Where conditions are not kept, there is a look before the first request too.
func (s *bucket) putNewFolder(ctx context.Context, key, kind string, metadata map[string]string) (stored, error) {
	if (s.ignores || s.shared().ignoresSome()) && !s.isHidden(key) {
		if err := s.hasNoMarker(ctx, key, false); err != nil {
			return stored{}, err
		}
	}
	made, err := s.put(ctx, key, kind, metadata, true)
	if outcomeOf(err) != isUnmet && !isUnknown(err) {
		return made, err
	}
	if err := s.hasNoMarker(ctx, key, outcomeOf(err) == isUnmet); err != nil {
		return stored{}, err
	}
	return s.put(ctx, key, kind, metadata, false)
}

// hasNoMarker returns queue.ErrExists if a folder has a marker, or if something with content has that name and no list shows it.
// Something without content that no list shows does not count: nothing is lost if the new marker replaces it. A key that may not
// read gets no answer about one name. Then the list has to do, unless the service itself has said that something is there.
func (s *bucket) hasNoMarker(ctx context.Context, key string, isTaken bool) error {
	isThere := false
	if err := s.list(ctx, key, 1, func(o stored) error { isThere = o.key == key; return nil }); err != nil {
		return notSent{err}
	}
	if !isThere { // but perhaps the list is late
		o, err := s.about(ctx, key, "")
		if isForbidden(err) && isTaken {
			err = wire.Errorf(wire.CodeRemoteDenied, "the service says that something has the name %q already, and this key may not look at it (s3:GetObject), so nothing was made there: %w", s.shown(key), err)
		}
		if err != nil && outcomeOf(err) != isMissing && (isTaken || !isForbidden(err)) {
			return notSent{err}
		}
		isThere = err == nil && o.size != 0
	}
	if isThere {
		return queue.ErrExists
	}
	return nil
}

// isStill looks whether an original is still the one that was copied: queue.ErrExists. If somebody has changed it and then
// changed it back, the parts can be of two contents, and only the time tells.
func (s *bucket) isStill(ctx context.Context, from stored, about *s3.HeadObjectOutput) error {
	now, err := s.head(ctx, from)
	if errors.Is(err, errAnother) || err == nil && !aws.ToTime(now.LastModified).Equal(aws.ToTime(about.LastModified)) {
		return queue.ErrExists
	}
	return err
}

// isFree looks whether something has the name of a copy, for a server that would replace it.
func (s *bucket) isFree(ctx context.Context, to string) error {
	if s.isHidden(to) {
		return nil
	}
	switch _, err := s.head(ctx, stored{key: to}); {
	case err == nil, errors.Is(err, errAnother):
		return queue.ErrExists
	case outcomeOf(err) == isMissing:
		return nil
	default:
		return notSent{err}
	}
}

// notSent is about a question before a request, or about the way to the service, so that the request itself was not sent.
type notSent struct{ error }

func (n notSent) Unwrap() error { return n.error }

// ifNew is the condition for a new object, that nothing has its name.
func (s *bucket) ifNew() *string {
	if state := s.shared(); state.get(&state.noNewIf) {
		return nil
	}
	return aws.String("*")
}

func (s *bucket) copyOnce(ctx context.Context, from stored, to string, ifNew *string) (*s3.CopyObjectOutput, error) {
	return send(ctx, copiesWithin, s.s3.Client.CopyObject, &s3.CopyObjectInput{
		Bucket: &s.name, Key: &to, CopySource: s.source(from), CopySourceIfMatch: ifSource(from), IfNoneMatch: ifNew,
		StorageClass: classFor(from), ACL: s.s3.ACL, ServerSideEncryption: s.s3.Encryption, SSEKMSKeyId: optional(s.s3.KMSKey), RequestPayer: s.s3.Payer,
	})
}

// copyInParts is copy for an object that is too large for one request. Unlike there, the service does not take anything
// over by itself.
func (s *bucket) copyInParts(ctx context.Context, from stored, to string, saved func(parts string) error) (stored, error) {
	about, err := s.head(ctx, from)
	if errors.Is(err, errAnother) {
		return stored{}, queue.ErrExists
	}
	if err != nil {
		return stored{}, notSent{err}
	}
	tags, err := s.tags(ctx, from)
	if err != nil {
		return stored{}, notSent{err}
	}
	begun, err := send(ctx, answersWithin, s.s3.Client.CreateMultipartUpload, &s3.CreateMultipartUploadInput{
		Bucket: &s.name, Key: &to, Metadata: about.Metadata, CacheControl: about.CacheControl, ContentDisposition: about.ContentDisposition,
		ContentEncoding: about.ContentEncoding, ContentLanguage: about.ContentLanguage, ContentType: about.ContentType,
		Tagging: tags, StorageClass: classFor(from), ACL: s.s3.ACL, ServerSideEncryption: s.s3.Encryption, SSEKMSKeyId: optional(s.s3.KMSKey), RequestPayer: s.s3.Payer,
	}, withExpires(aws.ToString(about.ExpiresString)))
	if err != nil {
		return stored{}, notSent{err} // without a last request, nothing appears
	}
	id := aws.ToString(begun.UploadId)
	if err := saved(id); err != nil {
		if s.abort(ctx, to, id) != nil { // nobody will know the id
			s.leavesParts()
		}
		return stored{}, err
	}
	parts, err := s.parts(ctx, from, to, id)
	// Also on a server that keeps both conditions for a copy with one request: perhaps it does not look at them here, and the
	// parts can have taken hours.
	if err == nil {
		err = s.isStill(ctx, from, about)
	}
	if err == nil {
		err = s.isFree(ctx, to)
	}
	switch f := outcomeOf(err); {
	case err == nil:
	case f == isUnmet, errors.Is(err, queue.ErrExists):
		return stored{}, s.giveUp(ctx, to, id, queue.ErrExists)
	case f == isRefused, f == isMissing:
		return stored{}, s.giveUp(ctx, to, id, notSent{err})
	default:
		return stored{}, notSent{err}
	}
	in := &s3.CompleteMultipartUploadInput{
		Bucket: &s.name, Key: &to, UploadId: &id, IfNoneMatch: s.ifNew(), MultipartUpload: &types.CompletedMultipartUpload{Parts: parts}, RequestPayer: s.s3.Payer,
	}
	out, err := send(ctx, copiesWithin, s.s3.Client.CompleteMultipartUpload, in)
	if isUnknown(err) && in.IfNoneMatch != nil { // perhaps only the condition is, although a copy with one request can have it
		if free := s.isFree(ctx, to); errors.Is(free, queue.ErrExists) {
			return stored{}, s.giveUp(ctx, to, id, free)
		} else if free != nil {
			return stored{}, free
		}
		in.IfNoneMatch = nil
		out, err = send(ctx, copiesWithin, s.s3.Client.CompleteMultipartUpload, in)
	}
	switch outcomeOf(err) {
	case isDone:
		return stored{key: to, etag: aws.ToString(out.ETag), size: from.size, class: from.class, version: s.versionOf(out.VersionId)}, nil
	case isUnmet:
		return stored{}, s.giveUp(ctx, to, id, queue.ErrExists)
	}
	return stored{}, err
}

// giveUp takes away the parts of a copy that cannot come to its end, and returns why that is so. If the service has no
// time for it, that is the error, and the next call does it.
func (s *bucket) giveUp(ctx context.Context, key, id string, why error) error {
	if err := s.abort(ctx, key, id); isNoAnswer(err) {
		return notSent{err}
	}
	return why
}

func (s *bucket) leavesParts() {
	if s.partsStay != nil { // some tests have none
		s.partsStay.Store(true)
	}
}

// tags returns the tags of an object as a request for a new one wants them.
func (s *bucket) tags(ctx context.Context, of stored) (*string, error) {
	out, err := send(ctx, answersWithin, s.s3.Client.GetObjectTagging, &s3.GetObjectTaggingInput{Bucket: &s.name, Key: &of.key, VersionId: optional(of.version), RequestPayer: s.s3.Payer})
	// So it has none. rclone leaves this question out of an old signature, and the service calls that a wrong one then.
	if code := serviceCode(err); isUnknown(err) || code == "NoSuchTagSet" || code == "SignatureDoesNotMatch" && s.s3.OldSignature {
		return nil, nil
	}
	if err != nil || len(out.TagSet) == 0 {
		return nil, err
	}
	tags := url.Values{}
	for _, tag := range out.TagSet {
		tags.Set(aws.ToString(tag.Key), aws.ToString(tag.Value))
	}
	return aws.String(tags.Encode()), nil
}

// partsOf returns how large the parts of an object are, and how many it has.
func (s *bucket) partsOf(size int64) (each, count int64) {
	most := min(manyParts, cmp.Or(s.s3.MostParts, manyParts))
	each = max(min(partSize, s.s3.PartsFrom), (size-1)/most+1)
	return each, (size-1)/each + 1
}

// parts copies all parts of an object. It ends early if somebody stops the call; then the copy has not ended, and the next
// call takes it away.
func (s *bucket) parts(ctx context.Context, from stored, to, id string) ([]types.CompletedPart, error) {
	size, count := s.partsOf(from.size)
	parts := make([]types.CompletedPart, count)
	var mu sync.Mutex
	var failed error
	next := 0
	take := func() int {
		mu.Lock()
		defer mu.Unlock()
		if failed == nil && s.isStopped() {
			failed = errStopped
		}
		if failed != nil || next == len(parts) {
			return -1
		}
		next++
		return next - 1
	}
	var wait sync.WaitGroup
	for range min(partsAtOnce, len(parts)) {
		wait.Go(func() {
			for n := take(); n >= 0; n = take() {
				begin := int64(n) * size
				etag, err := s.part(ctx, from, to, id, int32(n+1), begin, min(begin+size, from.size)-1)
				mu.Lock()
				if err != nil {
					failed = cmp.Or(failed, err)
				}
				parts[n] = types.CompletedPart{PartNumber: aws.Int32(int32(n + 1)), ETag: etag}
				mu.Unlock()
			}
		})
	}
	wait.Wait()
	return parts, failed
}

func (s *bucket) part(ctx context.Context, from stored, to, id string, number int32, begin, end int64) (*string, error) {
	leave, err := s.takeTurn(ctx)
	if err != nil {
		return nil, err
	}
	defer leave()
	in := &s3.UploadPartCopyInput{
		Bucket: &s.name, Key: &to, UploadId: &id, PartNumber: &number, CopySource: s.source(from), CopySourceIfMatch: ifSource(from),
		CopySourceRange: aws.String(fmt.Sprintf("bytes=%d-%d", begin, end)), RequestPayer: s.s3.Payer,
	}
	state := s.shared()
	if state.get(&state.noPartIf) {
		in.CopySourceIfMatch = nil
	}
	out, err := send(ctx, copiesWithin, s.s3.Client.UploadPartCopy, in)
	if isUnknown(err) && in.CopySourceIfMatch != nil {
		// Perhaps only the condition is unknown. An original that was changed is found at the end, see isStill.
		in.CopySourceIfMatch = nil
		if out, err = send(ctx, copiesWithin, s.s3.Client.UploadPartCopy, in); err == nil {
			state.set(&state.noPartIf)
		}
	}
	if err != nil {
		return nil, err
	}
	if out.CopyPartResult == nil {
		return nil, wire.Errorf(wire.CodeRemoteError, "the service has not said what it has copied")
	}
	return out.CopyPartResult.ETag, nil
}

// abort takes away the parts of a copy that has not ended. If there is none, all is well. For a refusal see partsStay.
func (s *bucket) abort(ctx context.Context, key, id string) error {
	_, err := send(ctx, answersWithin, s.s3.Client.AbortMultipartUpload, &s3.AbortMultipartUploadInput{Bucket: &s.name, Key: &key, UploadId: &id, RequestPayer: s.s3.Payer})
	if outcomeOf(err) == isMissing {
		return nil
	}
	if err != nil && !isNoAnswer(err) {
		s.leavesParts()
	}
	return err
}

// step is how many objects go before somebody hears of it, if all are like the first one. One by one, a thousand can take
// minutes.
func (s *bucket) step(first stored) int {
	if state := s.shared(); state.get(&state.oneByOne) || s.ignores && first.version == "" { // see remove
		return 4 * atOnce
	}
	return manyKeys
}

// remove takes up to 1,000 objects away, by their version if they have one here, and otherwise by their ETag, which can
// also set a marker. markers has the ids of those by key, and refused why the service has kept one and will do so again.
// One that has changed is in neither: the next list shows it. If the error is isBusy, the service has kept some of the
// others for now, and has answered. If it isOnItsWay, some can still go. refused has no name of which a version waits for its answer,
// because it is about all versions of a name.
func (s *bucket) remove(ctx context.Context, all []stored) (markers map[string]string, refused map[string]error, err error) {
	markers, refused, _, err = s.removeTouched(ctx, all)
	return markers, refused, err
}

// removeTouched is remove for those who have to know about each object whether it can have a marker, also if the answer names none.
// touched has those to which something has happened, or can have, by key. Of all others the service has said that nothing has, or
// no request was sent for them.
func (s *bucket) removeTouched(ctx context.Context, all []stored) (markers map[string]string, refused map[string]error, touched map[string]bool, err error) {
	markers, refused, touched = map[string]string{}, map[string]error{}, map[string]bool{}
	state := s.shared()
	defer func() {
		if len(markers) > 0 {
			state.set(&state.hasVersions)
		}
	}()
	var together, alone []stored
	for _, o := range all {
		switch {
		case o.version == "" && strings.Trim(o.etag, `"`) == "":
			refused[o.key] = wire.Errorf(wire.CodeRemoteError, "the service does not say which content it has (ETag)")
		case s.ignores && o.version == "", state.get(&state.oneByOne):
			alone = append(alone, o)
		default:
			together = append(together, o)
		}
	}
	if len(together) > 0 {
		kept, err := s.removeMany(ctx, together, markers, refused)
		for _, o := range together { // without kept, the answer is about the request as a whole
			touched[o.key] = !kept[o.key] && (kept != nil || isOnItsWay(err))
		}
		switch {
		case err == nil:
		case isForbidden(err):
			for _, o := range together {
				refused[o.key] = err
			}
		case isUnknown(err):
			// Perhaps the server only knows them one by one. The first one tells, before all others get the same answer.
			first := together[0]
			if err := s.removeEach(ctx, together[:1], markers, refused, touched); err != nil {
				return markers, refused, touched, err
			}
			if why := refused[first.key]; isUnknown(why) {
				for _, o := range together {
					refused[o.key] = why
				}
			} else {
				state.set(&state.oneByOne)
				alone = append(alone, together[1:]...)
			}
		case outcomeOf(err) != isBusy || len(alone) == 0:
			return markers, refused, touched, err
		default:
			return markers, refused, touched, cmp.Or(s.removeEach(ctx, alone, markers, refused, touched), err)
		}
	}
	return markers, refused, touched, s.removeEach(ctx, alone, markers, refused, touched)
}

// removeMany also returns which objects the service has certainly kept, or nil if it has not said anything about each of them.
// Without an ETag there is no condition.
func (s *bucket) removeMany(ctx context.Context, all []stored, markers map[string]string, refused map[string]error) (kept map[string]bool, err error) {
	list, isByVersion := make([]types.ObjectIdentifier, len(all)), map[string]bool{}
	for i, o := range all {
		list[i] = types.ObjectIdentifier{Key: &o.key}
		if o.version != "" {
			list[i].VersionId, isByVersion[o.key] = &o.version, true
		} else {
			list[i].ETag = optional(o.etag)
		}
	}
	limit := answersWithin + time.Duration(len(all))*goesWithin
	rcl.Patience(ctx, limit) // the request has a limit of its own
	out, err := send(ctx, limit, s.s3.Client.DeleteObjects, &s3.DeleteObjectsInput{Bucket: &s.name, Delete: &types.Delete{Objects: list}, RequestPayer: s.s3.Payer}, withMD5)
	if err != nil {
		return nil, err
	}
	for _, gone := range out.Deleted {
		if key := aws.ToString(gone.Key); aws.ToBool(gone.DeleteMarker) && !isByVersion[key] {
			markers[key] = aws.ToString(gone.DeleteMarkerVersionId)
		}
	}
	kept = map[string]bool{}
	var busy error
	open := map[string]bool{}
	for _, e := range out.Errors {
		key, code := aws.ToString(e.Key), aws.ToString(e.Code)
		kept[key] = !slices.Contains([]string{"", "InternalError", "UnknownError"}, code) // which can also come after the deletion
		switch outcomeOfCode(0, code) {
		case isRefused:
			refused[key] = rcl.Said(&smithy.GenericAPIError{Code: code, Message: aws.ToString(e.Message)})
		case isBusy, isUnclear: // it has answered, so nothing of it is still on its way
			busy, open[key] = noTime{errors.New(cmp.Or(aws.ToString(e.Message), code))}, true
		}
	}
	maps.DeleteFunc(refused, func(key string, _ error) bool { return open[key] })
	return kept, busy
}

// removeEach is removeMany with a request for each object. Where nobody knows that the server looks at the condition, each one
// goes right after a look. For touched see removeTouched.
func (s *bucket) removeEach(ctx context.Context, all []stored, markers map[string]string, refused map[string]error, touched map[string]bool) error {
	var mu sync.Mutex
	var failed error
	open := map[string]int{} // how many versions of a name have no answer that counts
	for _, o := range all {
		open[o.key]++
	}
	var wait sync.WaitGroup
	next := make(chan stored)
	for range min(atOnce, len(all)) {
		wait.Go(func() {
			for o := range next {
				marker, err := s.removeOne(ctx, o)
				mu.Lock()
				isAnother := errors.Is(err, errAnother) // the next list shows it
				if isAnother || !isPassing(err) {
					open[o.key]--
				}
				touched[o.key] = err == nil || isOnItsWay(err) && !isAnother
				switch f := outcomeOf(err); {
				case isAnother:
				case f == isDone && marker != "":
					markers[o.key] = marker
				case f == isRefused:
					refused[o.key] = err
				case isPassing(err) && (failed == nil || isOnItsWay(err) && !isOnItsWay(failed)): // the caller has to hear of that one
					failed = err
				}
				mu.Unlock()
			}
		})
	}
	for _, o := range all {
		mu.Lock()
		if failed == nil && s.isStopped() {
			failed = errStopped
		}
		ends := failed != nil
		mu.Unlock()
		if ends {
			break
		}
		next <- o
	}
	close(next)
	wait.Wait()
	maps.DeleteFunc(refused, func(key string, _ error) bool { return open[key] > 0 })
	return failed
}

// removeOne returns the id of the marker that it has set, if any, and errAnother if that object is not there any more.
func (s *bucket) removeOne(ctx context.Context, o stored) (marker string, err error) {
	leave, err := s.takeTurn(ctx)
	if err != nil {
		return "", err
	}
	defer leave()
	if o.version != "" {
		return s.removeIf(ctx, o, nil)
	}
	state, ifMatch := s.shared(), &o.etag
	if !s.ignores && state.get(&state.looksAlone) {
		return s.removeIf(ctx, o, ifMatch)
	}
	if state.get(&state.noDeleteIf) {
		ifMatch = nil
	}
	for {
		if _, err := s.look(ctx, o); err != nil {
			if errors.Is(err, errAnother) || outcomeOf(err) == isMissing {
				return "", errAnother
			}
			if outcomeOf(err) == isUnclear && ctx.Err() == nil { // only the question was lost
				return "", noTime{err}
			}
			return "", notSent{err}
		}
		marker, err := s.removeIf(ctx, o, ifMatch)
		if ifMatch == nil && err == nil {
			state.set(&state.noDeleteIf)
		}
		if ifMatch == nil || !isUnknown(err) {
			return marker, err
		}
		ifMatch = nil // perhaps only the condition is unknown
	}
}

// removeIf is removeOne without a look.
func (s *bucket) removeIf(ctx context.Context, o stored, ifMatch *string) (marker string, err error) {
	out, err := send(ctx, answersWithin, s.s3.Client.DeleteObject, &s3.DeleteObjectInput{Bucket: &s.name, Key: &o.key, VersionId: optional(o.version), IfMatch: ifMatch, RequestPayer: s.s3.Payer})
	if state := s.shared(); outcomeOf(err) == isUnmet {
		state.set(&state.looksAlone)
	}
	if err != nil || o.version != "" || !aws.ToBool(out.DeleteMarker) {
		return "", err
	}
	return aws.ToString(out.VersionId), nil
}

// isSame reports whether two objects have the same content. It asks the service for checksums, and reads both if there
// are none.
func (s *bucket) isSame(ctx context.Context, one, other stored) (bool, error) {
	if !one.canBeAsLarge(other) {
		return false, nil
	}
	leave, err := s.takeTurn(ctx)
	if err != nil {
		return false, err
	}
	defer leave()
	var sums [2][]string
	for i, o := range []*stored{&one, &other} {
		about, err := s.head(ctx, *o)
		if errors.Is(err, errAnother) || outcomeOf(err) == isMissing {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if size := about.ContentLength; size != nil {
			if !o.isUnsaid && *size != o.size { // nobody has asked for that of a new copy, see copy
				return false, nil
			}
			o.size, o.isUnsaid = *size, false
		}
		kind := string(about.ChecksumType) // one of all parts together, or of the sums of the parts
		for name, sum := range map[string]*string{"sha256": about.ChecksumSHA256, "crc64": about.ChecksumCRC64NVME, "sha1": about.ChecksumSHA1, "crc32c": about.ChecksumCRC32C, "crc32": about.ChecksumCRC32} {
			if sum != nil {
				sums[i] = append(sums[i], name+" "+kind+" "+*sum)
			}
		}
	}
	if !one.canBeAsLarge(other) {
		return false, nil
	}
	if one.isUnsaid { // then both have to end where the other one does
		one.size = other.size
	}
	if slices.ContainsFunc(sums[0], func(sum string) bool { return slices.Contains(sums[1], sum) }) {
		return true, nil
	}
	return s.readBoth(ctx, one, other)
}

// readBoth compares two objects byte by byte. Both should have the size of the first one.
func (s *bucket) readBoth(ctx context.Context, one, other stored) (bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var bodies [2]io.Reader
	for i, o := range []stored{one, other} {
		out, err := s.s3.Client.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.name, Key: &o.key, VersionId: optional(o.version), IfMatch: &o.etag, RequestPayer: s.s3.Payer}, once)
		if f := outcomeOf(err); f == isUnmet || f == isMissing {
			return false, nil
		}
		if err != nil {
			return false, rcl.Said(err)
		}
		defer out.Body.Close()
		if one.isUnsaid && out.ContentLength != nil { // neither a list nor a HeadObject has said it, of both
			one.size, one.isUnsaid = *out.ContentLength, false
		}
		if !isTag(aws.ToString(out.ETag), o.etag) || out.ContentLength != nil && *out.ContentLength != one.size { // see isSame
			return false, nil
		}
		bodies[i] = rcl.Comes(ctx, out.Body)
	}
	buffers := [2][]byte{make([]byte, 256<<10), make([]byte, 256<<10)}
	for left := one.size; left > 0; {
		if s.isStopped() {
			return false, errStopped
		}
		n := min(left, int64(len(buffers[0])))
		for i, body := range bodies {
			if _, err := io.ReadFull(body, buffers[i][:n]); err != nil {
				return false, wire.Errorf(wire.CodeRemoteUnreachable, "the connection was lost while two files were compared: %w", err)
			}
		}
		rcl.Progress(ctx)
		if !bytes.Equal(buffers[0][:n], buffers[1][:n]) {
			return false, nil
		}
		left -= n
	}
	for _, body := range bodies { // perhaps nobody has said how large it is, see isSame
		if n, err := io.ReadFull(body, buffers[0][:1]); n > 0 {
			return false, nil
		} else if err != io.EOF {
			return false, wire.Errorf(wire.CodeRemoteUnreachable, "the connection was lost while two files were compared: %w", err)
		}
	}
	return true, nil
}

// versioning is what a bucket says about versions. The library leaves out the exceptions, for which a deletion is for good.
type versioning struct {
	XMLName          xml.Name `xml:"VersioningConfiguration"` // and not the page of a proxy, which would say that it keeps none
	Status           string
	ExcludeFolders   bool
	ExcludedPrefixes []struct{ Prefix string }
	isGuess          bool // see versioning of bucket
}

// hidesAll reports whether a deletion only hides, everywhere in the bucket.
func (v versioning) hidesAll() bool {
	return v.Status == string(types.BucketVersioningStatusEnabled) && !v.ExcludeFolders && len(v.ExcludedPrefixes) == 0
}

// hides is hidesAll for one key. In an excluded prefix, * and ? stand for other characters. What comes before the first of
// them decides, so in doubt the key counts as excluded.
func (v versioning) hides(key string) bool {
	return v.Status == string(types.BucketVersioningStatusEnabled) && !(v.ExcludeFolders && strings.HasSuffix(key, "/")) &&
		!slices.ContainsFunc(v.ExcludedPrefixes, func(excluded struct{ Prefix string }) bool {
			begin, _, _ := strings.Cut(strings.ReplaceAll(excluded.Prefix, "?", "*"), "*")
			return strings.HasPrefix(key, begin)
		})
}

// whyLost says why hides is false, and what the user can do about it.
func (v versioning) whyLost() string {
	switch {
	case v.isGuess:
		return "perhaps it does not keep all versions any more, and this key may not ask for that (s3:GetBucketVersioning); give the key that right"
	case v.Status == string(types.BucketVersioningStatusEnabled):
		return "it does not keep versions of all names any more; take away the exceptions of the bucket"
	}
	return "it does not keep all versions any more; switch the versions of the bucket on again"
}

// versioning asks the service. If the key may not do that and another answer has named a version, there are some, and nobody
// knows whether the bucket still keeps new ones.
func (s *bucket) versioning(ctx context.Context) (versioning, error) {
	v, err := s.askVersioning(ctx)
	if state := s.shared(); isForbidden(err) && state.get(&state.hasVersions) {
		return versioning{Status: string(types.BucketVersioningStatusSuspended), isGuess: true}, nil
	}
	v.isGuess = isForbidden(err)
	return v, err
}

func (s *bucket) askVersioning(ctx context.Context) (v versioning, err error) {
	defer func() {
		if state := s.shared(); err == nil || isForbidden(err) {
			state.set(&state.saysVersions)
		}
	}()
	answer := &recorder{}
	if _, err := send(ctx, answersWithin, s.s3.Client.GetBucketVersioning, &s3.GetBucketVersioningInput{Bucket: &s.name}, answer.use); err != nil {
		return v, err
	}
	if err := xml.Unmarshal(answer.body, &v); err != nil {
		return versioning{}, wire.Errorf(wire.CodeRemoteError, "nobody can read what the service says about versions: %w", err)
	}
	return v, nil
}

// keepsVersions asks the service whether a deletion only hides, everywhere in the bucket.
func (s *bucket) keepsVersions(ctx context.Context) (bool, error) {
	v, err := s.askVersioning(ctx)
	state := s.shared()
	return v.hidesAll() && !state.get(&state.noMarkers), err
}

// rule is one of the bucket about when it deletes something by itself.
type rule struct {
	Status, Prefix string
	Filter         struct {
		Prefix string
		And    struct{ Prefix string }
	}
	// Expiration is of what can be seen. After its Date, that goes within a day, also what comes later.
	Expiration struct {
		Days int
		Date time.Time
	}
	NoncurrentVersionExpiration struct{ NoncurrentDays int }
	// DelMarkerExpiration is only in MinIO, and the library leaves it out: all versions go some days after a deletion.
	DelMarkerExpiration struct{ Days int }
}

// days returns after how many days the rules can delete what is at a key, or below it: 0 if they never do, and nil if nobody
// knows them. date is from when on others delete all of that, see queue.Store. isHidden says that it is behind a marker there.
func (s *bucket) days(ctx context.Context, key string, isHidden bool) (days *int, date time.Time, err error) {
	days, err = s.soonest(ctx, isHidden, func(r rule) []int {
		switch prefix, from := r.prefix(), r.Expiration.Date; {
		case !strings.HasPrefix(key, prefix) && !strings.HasPrefix(prefix, key+"/"):
			return nil
		case isHidden:
			return []int{r.NoncurrentVersionExpiration.NoncurrentDays, r.DelMarkerExpiration.Days}
		case !from.IsZero() && (date.IsZero() || from.Before(date)):
			date = from
		}
		return []int{r.Expiration.Days}
	})
	return days, date, err
}

// daysOfOld is days for the old versions of one file. isGone says that somebody has deleted it since.
func (s *bucket) daysOfOld(ctx context.Context, key string, isGone bool) (*int, error) {
	return s.soonest(ctx, true, func(r rule) []int {
		switch {
		case !strings.HasPrefix(key, r.prefix()):
			return nil
		case isGone:
			return []int{r.NoncurrentVersionExpiration.NoncurrentDays, r.DelMarkerExpiration.Days}
		}
		return []int{r.NoncurrentVersionExpiration.NoncurrentDays}
	})
}

func (r rule) prefix() string { return cmp.Or(r.Filter.And.Prefix, r.Filter.Prefix, r.Prefix) }

// soonest returns the smallest number of days that after gives for one of the rules, as days does. An answer of the service counts for an
// hour, also that this key may not read them, but not an error. With needsAnswer, it is an error if the service has none at the moment.
func (s *bucket) soonest(ctx context.Context, needsAnswer bool, after func(r rule) []int) (*int, error) {
	state := s.shared()
	state.mu.Lock()
	rules, isDenied, isOld := state.rules, state.isRulesDenied, !state.hasRules || time.Since(state.rulesRead) > time.Hour
	state.mu.Unlock()
	if isOld {
		answer := &recorder{}
		_, err := send(ctx, answersWithin, s.s3.Client.GetBucketLifecycleConfiguration, &s3.GetBucketLifecycleConfigurationInput{Bucket: &s.name}, answer.use)
		// By copy, nobody waits for a server that has no good answer to this, and needsAnswer is false.
		if isPassing(err) && (needsAnswer || ctx.Err() != nil) {
			return nil, err
		}
		var all struct {
			XMLName xml.Name `xml:"LifecycleConfiguration"`
			Rule    []rule
		}
		if err == nil {
			err = xml.Unmarshal(answer.body, &all)
		}
		isDenied = isForbidden(err)
		if err != nil && !isDenied && outcomeOf(err) != isMissing && !isUnknown(err) {
			return nil, nil
		}
		rules = all.Rule
		state.mu.Lock()
		state.rules, state.isRulesDenied, state.hasRules, state.rulesRead = rules, isDenied, true, time.Now()
		state.mu.Unlock()
	}
	if isDenied {
		return nil, nil
	}
	shortest := 0
	for _, r := range rules {
		if r.Status != "Enabled" {
			continue
		}
		for _, days := range after(r) {
			if days > 0 && (shortest == 0 || days < shortest) {
				shortest = days
			}
		}
	}
	return &shortest, nil
}

// putFolder makes the marker of a folder. The error is queue.ErrExists if it is there already.
func (s *bucket) putFolder(ctx context.Context, key string) error {
	_, err := s.putNewFolder(ctx, key, "application/x-directory", nil)
	return err
}

// lockedUntil returns until when a version is locked, and the zero time if it is not.
func (s *bucket) lockedUntil(ctx context.Context, v stored) (time.Time, error) {
	out, err := send(ctx, answersWithin, s.s3.Client.GetObjectRetention, &s3.GetObjectRetentionInput{Bucket: &s.name, Key: &v.key, VersionId: &v.version, RequestPayer: s.s3.Payer})
	if err != nil || out.Retention == nil {
		return time.Time{}, err
	}
	return aws.ToTime(out.Retention.RetainUntilDate), nil
}

// put makes an empty object. isNew says that nothing may have the name.
func (s *bucket) put(ctx context.Context, key, kind string, metadata map[string]string, isNew bool) (stored, error) {
	in := &s3.PutObjectInput{
		Bucket: &s.name, Key: &key, Body: bytes.NewReader(nil), ContentType: optional(kind), Metadata: metadata,
		StorageClass: s.class, ACL: s.s3.ACL, ServerSideEncryption: s.s3.Encryption, SSEKMSKeyId: optional(s.s3.KMSKey), RequestPayer: s.s3.Payer,
	}
	if isNew {
		in.IfNoneMatch = aws.String("*")
	}
	out, err := send(ctx, answersWithin, s.s3.Client.PutObject, in, withMD5) // which buckets with locks want
	if err != nil {
		return stored{}, err
	}
	return stored{key: key, etag: aws.ToString(out.ETag), version: s.versionOf(out.VersionId)}, nil
}

// versionOf returns the id of the version that an answer names. Garage keeps no versions, but names one for everything new,
// and deletes what can be seen if somebody asks for the deletion of that one. So there only the ETag says what is meant.
func (s *bucket) versionOf(id *string) string {
	if state := s.shared(); state.get(&state.noIDs) {
		return ""
	}
	return aws.ToString(id)
}
