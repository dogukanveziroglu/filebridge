package rcl

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	rclone "github.com/rclone/rclone/backend/s3"
)

type newNameKey struct{}

// NewName returns the context for an upload to a name that nobody may have.
func NewName(ctx context.Context) context.Context {
	return context.WithValue(ctx, newNameKey{}, true)
}

type lastLookKey struct{}

// lastLook has, by address, why no server has said whether the name is free.
type lastLook struct {
	mu     sync.Mutex
	failed map[string]error
}

// LastLook returns the context for the question whether a name is still free, right before one of our uploads gives it to a new file.
// The answer says no more about a file than a list does. rclone can take an answer for "free" that is none, see Unanswered.
func LastLook(ctx context.Context) context.Context {
	return context.WithValue(ctx, lastLookKey{}, &lastLook{failed: map[string]error{}})
}

// Unanswered returns why a server has not answered a last look, or nil. rclone knows no difference between a name that is free and a
// question that is not allowed, and below a union it hides every error.
func Unanswered(ctx context.Context) error {
	l, ok := ctx.Value(lastLookKey{}).(*lastLook)
	if !ok {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, err := range l.failed {
		return err
	}
	return nil
}

// note keeps what the server has said last.
func (l *lastLook) note(address string, resp *http.Response, err error) {
	if err == nil && resp.StatusCode >= http.StatusBadRequest && resp.StatusCode != http.StatusNotFound {
		err = noAnswer(resp.StatusCode)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.failed, address)
	if err != nil {
		l.failed[address] = err
	}
}

// noAnswer is the status of a server that does not say whether a name is free. It is an awsError, so that people read only that.
type noAnswer int

func (e noAnswer) Error() string {
	return "the server does not say whether the name is free: " + e.ErrorCode()
}
func (e noAnswer) HTTPStatusCode() int  { return int(e) }
func (e noAnswer) ErrorCode() string    { return http.StatusText(int(e)) }
func (e noAnswer) ErrorMessage() string { return "" }

// keptNames sees the requests to one object store. An upload there can have a condition: that nobody has the name. MinIO then keeps
// everybody from the name until the upload has ended, also the last look, for which the upload waits. But a list still shows whether
// somebody has it. So during such an upload, the last look asks in both ways. If the server gives no such list, the upload has to do
// without the condition: this then answers as a server that does not know it.
//
// Which object gets the condition, and with which request, is up to rclone. With chunker it is not the one with the name. So nobody has
// to guess: this knows for which addresses such an upload is on its way.
type keptNames struct {
	next    http.RoundTripper
	store   *rclone.Fs
	locks   atomic.Bool // the server has kept a last look waiting until the upload had ended
	noLists atomic.Bool // and it gives no list that would help
	mu      sync.Mutex
	names   map[string]int
}

func (k *keptNames) RoundTrip(req *http.Request) (*http.Response, error) {
	address := req.URL.Host + req.URL.EscapedPath()
	switch look, isLook := req.Context().Value(lastLookKey{}).(*lastLook); {
	case req.Method == http.MethodHead && isLook:
		resp, err := k.look(req, address)
		look.note(address, resp, err)
		return resp, err
	case req.Method == http.MethodPut && req.Header.Get("If-None-Match") == "*" && req.Context().Value(newNameKey{}) != nil: // copies and folders need no list
		if k.noLists.Load() {
			return refuse(req, http.StatusNotImplemented), nil
		}
		k.count(address, 1)
		defer k.count(address, -1)
	case req.Method == http.MethodPost && req.URL.Query().Has("uploadId") && req.Context().Value(newNameKey{}) != nil:
		// This gives the name to an upload in parts. They can have been on their way for long since the last look.
		if isTaken, err := k.isTaken(req); err != nil {
			_ = req.Body.Close()
			return nil, err
		} else if isTaken {
			return refuse(req, http.StatusPreconditionFailed), nil
		}
	}
	return k.next.RoundTrip(req)
}

// refuse answers a request that the server does not get.
func refuse(req *http.Request, status int) *http.Response {
	if req.Body != nil {
		_ = req.Body.Close()
	}
	return &http.Response{StatusCode: status, ProtoMajor: 1, ProtoMinor: 1, Header: http.Header{}, Body: http.NoBody, Request: req}
}

// count changes the number of uploads to an address, and returns it.
func (k *keptNames) count(address string, by int) int {
	k.mu.Lock()
	defer k.mu.Unlock()
	n := k.names[address] + by
	if n > 0 {
		k.names[address] = n
	} else {
		delete(k.names, address)
	}
	return n
}

// secondQuestion is how long the last look waits for an answer before it asks in the other way too.
const secondQuestion = time.Second

// lateAnswer is how long the first question may go on after the upload. MinIO only looks now and then whether that has ended.
const lateAnswer = 5 * time.Second

// look answers a last look with what the server says first, to the question itself or to one for a list. Without any answer it waits,
// because the server may not know the condition, and would replace the file of somebody else.
func (k *keptNames) look(req *http.Request, address string) (*http.Response, error) {
	type answer struct {
		resp   *http.Response
		err    error
		isList bool
	}
	answers := make(chan answer, 2)
	var wasFree atomic.Bool
	ctx, stop := context.WithCancel(req.Context())
	defer stop()
	own, end := context.WithCancel(context.WithoutCancel(ctx))
	defer func() {
		if !wasFree.Load() {
			end()
			return
		}
		context.AfterFunc(req.Context(), func() { time.AfterFunc(lateAnswer, end) })
	}()
	ask := func() {
		resp, err := k.next.RoundTrip(req.Clone(own))
		if err == nil && resp.StatusCode == http.StatusOK && wasFree.Load() {
			k.locks.Store(true) // the server has kept the question waiting until there was a file
		}
		answers <- answer{resp, err, false}
	}
	list := func() {
		if resp := k.list(ctx, req); resp != nil {
			wasFree.Store(resp.StatusCode == http.StatusNotFound)
			answers <- answer{resp, nil, true}
		}
	}
	first, second := ask, list
	if k.locks.Load() && k.count(address, 0) > 0 {
		first, second = list, ask
	}
	go first()
	late := time.After(secondQuestion)
	for {
		select {
		case a := <-answers:
			if a.err == nil && a.resp.StatusCode == http.StatusNotImplemented {
				if !a.isList {
					// Whoever uploads would take this status for one about the condition, and do without it from now on.
					return nil, final{wire.Errorf(wire.CodeRemoteError, "%v", noAnswer(a.resp.StatusCode))}
				}
				k.noLists.Store(true)
			}
			return a.resp, a.err
		case <-late:
			if k.count(address, 0) == 0 { // below a union, the upload can begin after this question
				late = time.After(secondQuestion / 4)
				continue
			}
			go second()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// list answers a question about one object with a list, or with StatusNotImplemented if the server gives none that says it. It returns nil
// if nobody can tell the object, or if there is no answer before ctx ends.
func (k *keptNames) list(ctx context.Context, req *http.Request) *http.Response {
	client, options := s3Client(k.store)
	if client == nil {
		return nil
	}
	bucket, key, ok := objectAt(options.Endpoint, req.URL)
	if !ok {
		return nil
	}
	// All servers know this first form of lists.
	name := &s3.ListObjectsInput{Bucket: &bucket, Prefix: &key, MaxKeys: new(int32(1)), EncodingType: types.EncodingTypeUrl}
	if options.RequesterPays {
		name.RequestPayer = types.RequestPayerRequester
	}
	answers := make(chan *http.Response, 1)
	ask := func() {
		list, err := client.ListObjects(ctx, name)
		resp := refuse(req, http.StatusNotImplemented)
		switch status := httpStatus(err); {
		case err == nil:
			if o, ok := findKey(list, key); ok {
				resp = answerFor(req, o)
			}
		case status == http.StatusNotImplemented:
		case status < 400 || status >= 500 || status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || isTimeoutOfS3(err):
			return // it got lost, or can be another one next time
		}
		select {
		case answers <- resp:
		default:
		}
	}
	for pause := 4 * secondQuestion; ; pause = min(2*pause, time.Minute) {
		go ask()
		select {
		case resp := <-answers:
			return resp
		case <-time.After(pause): // An answer can get lost. But MinIO reads the whole folder for it, so it can also just need its time.
		case <-ctx.Done():
			return nil
		}
	}
}

// isTimeoutOfS3 reports whether a server has waited too long for a request. S3 says that with the status of a request that is wrong.
func isTimeoutOfS3(err error) bool {
	var said awsError
	return errors.As(err, &said) && said.ErrorCode() == "RequestTimeout"
}

// isTaken asks the server whether somebody has the name for which a request is. With a server of Amazon nobody can tell it, see objectAt.
// That one looks at the condition itself.
func (k *keptNames) isTaken(req *http.Request) (bool, error) {
	client, options := s3Client(k.store)
	if client == nil {
		return false, nil
	}
	bucket, key, ok := objectAt(options.Endpoint, req.URL)
	if !ok {
		return false, nil
	}
	name := &s3.HeadObjectInput{Bucket: &bucket, Key: &key}
	if options.RequesterPays {
		name.RequestPayer = types.RequestPayerRequester
	}
	if options.SSECustomerKeyBase64 != "" {
		name.SSECustomerAlgorithm, name.SSECustomerKey, name.SSECustomerKeyMD5 = &options.SSECustomerAlgorithm, &options.SSECustomerKeyBase64, &options.SSECustomerKeyMD5
	}
	// Whoever has sent the request tries it again after an error.
	_, err := client.HeadObject(req.Context(), name, func(o *s3.Options) { o.RetryMaxAttempts = 1 })
	if httpStatus(err) == http.StatusNotFound {
		return false, nil
	}
	return err == nil, err
}

// objectAt returns the bucket and the key of an address. The bucket is in the path or in front of the host. ok is false if nobody can
// tell them for certain. Without an endpoint, the server is Amazon's, and that one keeps nobody waiting.
func objectAt(endpoint string, address *url.URL) (bucket, key string, ok bool) {
	base, err := url.Parse(endpoint)
	if err != nil || base.Host == "" {
		return "", "", false
	}
	key, ok = strings.CutPrefix(address.EscapedPath(), strings.TrimSuffix(base.EscapedPath(), "/")+"/")
	if ok && address.Host == base.Host {
		bucket, key, ok = strings.Cut(key, "/")
	} else if ok {
		bucket, ok = strings.CutSuffix(address.Host, "."+base.Host)
	}
	bucket, bucketErr := url.PathUnescape(bucket)
	key, keyErr := url.PathUnescape(key)
	return bucket, key, ok && bucketErr == nil && keyErr == nil && bucket != "" && key != ""
}

// findKey looks for a key in the list of all that begin with it, where it comes before every longer one. ok is false if the list does
// not say whether it is there: some servers ignore what a list should begin with, or how its names should be encoded.
func findKey(list *s3.ListObjectsOutput, key string) (o *types.Object, ok bool) {
	if about := list.Prefix; about != nil && *about != key {
		if name, err := url.QueryUnescape(*about); err != nil || name != key {
			return nil, false // the answer to another question
		}
	}
	for _, listed := range list.Contents {
		if listed.Key == nil {
			return nil, false
		}
		name, err := url.QueryUnescape(*listed.Key)
		if err != nil || name != *listed.Key && !strings.EqualFold(string(list.EncodingType), "url") || !strings.HasPrefix(name, key) {
			return nil, false
		}
		if name == key {
			return &listed, true
		}
	}
	return nil, len(list.Contents) > 0 || list.IsTruncated != nil && !*list.IsTruncated
}

// answerFor makes the answer to a question about one object of what a list says about it. o is nil if it is not there.
func answerFor(req *http.Request, o *types.Object) *http.Response {
	resp := refuse(req, http.StatusNotFound)
	if o != nil {
		resp.StatusCode = http.StatusOK
		if o.Size != nil {
			resp.Header.Set("Content-Length", strconv.FormatInt(*o.Size, 10))
		}
		if o.LastModified != nil {
			resp.Header.Set("Last-Modified", o.LastModified.UTC().Format(http.TimeFormat))
		}
	}
	return resp
}
