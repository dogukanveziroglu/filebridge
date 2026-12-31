package rcl

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	rclone "github.com/rclone/rclone/backend/s3"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/accounting"
	bucketpath "github.com/rclone/rclone/lib/bucket"
	"github.com/rclone/rclone/lib/encoder"
)

// S3 is an S3 server for the requests that filebridge sends itself, through the client that rclone has opened, with its
// keys, region, address and transport.
type S3 struct {
	Client *s3.Client // from Locate
	// Connection is the id of the connection.
	Connection string
	// ID is another one after somebody has changed the connection.
	ID string
	// Endpoint is the address of the server, or empty for AWS.
	Endpoint string
	// InTheWay is the name of an option of the connection with which nothing there can be moved or deleted, or empty.
	InTheWay string
	// PartsFrom is the size from which on the server copies an object only in parts, or 0 if it always does it at once.
	// MostParts is how many it takes for one object.
	PartsFrom, MostParts int64
	// FirstLists says that the server perhaps knows only the first form of lists, ListObjects.
	FirstLists bool
	// OldSignature is the option v2_auth.
	OldSignature bool
	// HasSums is false if rclone knows of the provider or of an option that no ETag is the MD5 of an object.
	HasSums bool
	// What the connection says about new objects and about each request.
	ACL        types.ObjectCannedACL
	Encryption types.ServerSideEncryption
	KMSKey     string
	Payer      types.RequestPayer
	Class      types.StorageClass // only of files

	root  string
	names encoder.MultiEncoder
	// canMove says that rclone looks for the region of the bucket if it hears that this is another one. It does so only for a bucket that
	// is the root, and at Amazon.
	canMove bool
}

// S3 returns the server of a backend, but for its client. The error is errors.ErrUnsupported for everything that is not S3 itself,
// also for a wrapper over it.
func (b *Backend) S3() (*S3, error) {
	if b.s3 == nil {
		return nil, errors.ErrUnsupported
	}
	s := *b.s3
	return &s, nil
}

// optionsOfS3 has to come before the first request, because rclone changes the options when it finds the region of the bucket. It returns
// nil for everything that S3 refuses.
func optionsOfS3(o *opening, of fs.Fs) *S3 {
	f, ok := of.(*rclone.Fs)
	if !ok {
		return nil
	}
	client, opt := s3Client(f)
	if client == nil {
		return nil
	}
	s := &S3{
		Connection: o.id, ID: fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%s %#v", f.Root(), *opt))),
		Endpoint: aws.ToString(client.Options().BaseEndpoint),
		ACL:      types.ObjectCannedACL(opt.ACL), Encryption: types.ServerSideEncryption(opt.ServerSideEncryption), KMSKey: opt.SSEKMSKeyID,
		Class:     types.StorageClass(opt.StorageClass),
		MostParts: int64(opt.MaxUploadParts), FirstLists: opt.ListVersion == 1, OldSignature: opt.V2Auth,
		root: f.Root(), names: opt.Enc, canMove: f.Root() != "" && opt.Endpoint == "",
	}
	if other := reflect.ValueOf(f).Elem().FieldByName("etagIsNotMD5"); other.IsValid() {
		s.HasSums = !other.Bool()
	}
	if opt.RequesterPays {
		s.Payer = types.RequestPayerRequester
	}
	if opt.CopyCutoff > 0 && opt.CopyCutoff < math.MaxInt64 {
		s.PartsFrom = int64(opt.CopyCutoff)
	}
	for name, isOn := range map[string]bool{
		"directory_bucket": opt.DirectoryBucket, "versions": opt.Versions, "version_at": opt.VersionAt.IsSet(), "version_deleted": opt.VersionDeleted,
		"sse_customer_key": opt.SSECustomerAlgorithm != "" || opt.SSECustomerKey != "",
	} {
		if isOn {
			s.InTheWay = max(s.InTheWay, name) // always the same one
		}
	}
	return s
}

// s3Client returns the client and the options of an s3 backend. See httpClient. rclone makes another client when it has
// found the region of the bucket.
func s3Client(f *rclone.Fs) (*s3.Client, *rclone.Options) {
	client, opt := reflect.ValueOf(f).Elem().FieldByName("c"), reflect.ValueOf(f).Elem().FieldByName("opt")
	if !client.IsValid() || client.Type() != reflect.TypeFor[*s3.Client]() || !opt.IsValid() || opt.Type() != reflect.TypeFor[rclone.Options]() {
		return nil, nil
	}
	return (*s3.Client)(client.UnsafePointer()), (*rclone.Options)(opt.Addr().UnsafePointer())
}

// Locate returns the client for the bucket that has a path. rclone makes another one when it has found the region of that.
func (b *Backend) Locate(ctx context.Context, path string) (*s3.Client, error) {
	f, ok := b.Fs.(*rclone.Fs)
	if !ok || b.s3 == nil {
		return nil, errors.ErrUnsupported
	}
	bucket, _, _ := strings.Cut(bucketpath.Join(b.Fs.Root(), path), "/")
	if _, isDone := b.located.Load(bucket); !isDone {
		if err := b.locate(ctx, f, bucket); err != nil {
			return nil, err
		}
	}
	client, _ := s3Client(f)
	return client, nil
}

// Tests use other times.
var (
	// locatesWithin is how long the question for the region of a bucket waits for its answer.
	locatesWithin = 30 * time.Second
	// turnWithin is how long the others wait for the one that asks first. Its question can have been lost, and theirs not.
	turnWithin = 5 * time.Second
)

// locate lets rclone find the region of a bucket. Only an answer to rclone itself makes it look for that (backend/s3/s3.go:1291),
// so this lists a folder that nobody has, and no more than the first page if somebody has it all the same. A key that may not list
// that one gets an answer too.
func (b *Backend) locate(ctx context.Context, f *rclone.Fs, bucket string) error {
	if b.s3.canMove {
		select {
		case b.locating <- struct{}{}:
			leave := sync.OnceFunc(func() { <-b.locating })
			defer leave()
			defer time.AfterFunc(turnWithin, leave).Stop()
		case <-ctx.Done():
			return context.Cause(ctx)
		}
		if _, isDone := b.located.Load(bucket); isDone {
			return nil
		}
	}
	ctx, cancel := context.WithTimeoutCause(ctx, locatesWithin, wire.Errorf(wire.CodeRemoteTimeout, "the service has not answered in time"))
	defer cancel()
	folder := "fb-nothing"
	if f.Root() == "" {
		folder = bucket + "/" + folder
	}
	ask := func() error {
		err := f.ListP(b.opening.mark(ctx), folder, func(fs.DirEntries) error { return errAnswered })
		if errors.Is(err, errAnswered) {
			return nil
		}
		return err
	}
	stats := accounting.Stats(ctx)
	before := stats.GetErrors()
	err := ask()
	if httpStatus(err) == http.StatusMovedPermanently { // rclone has just changed the region for somebody else
		err = ask()
	}
	switch {
	case err != nil && ctx.Err() != nil:
		return context.Cause(ctx)
	case err != nil && !errors.Is(err, fs.ErrorDirNotFound) && b.CodeOf(err) != wire.CodeRemoteDenied:
		return err
	case stats.GetErrors() > before && errors.Is(stats.GetLastError(), errOtherRegion): // which rclone hides below the list of all buckets
		return errOtherRegion
	}
	progress(ctx)
	b.located.Store(bucket, true)
	return nil
}

// errAnswered ends a list of which nobody needs the rest.
var errAnswered = errors.New("the service has answered")

// Key returns the bucket and the key of a path, as rclone writes them (backend/s3/s3.go:1321). The key is empty for the
// bucket itself.
func (s *S3) Key(path string) (bucket, key string) {
	bucket, key = bucketpath.Split(bucketpath.Join(s.root, path))
	return s.names.FromStandardName(bucket), s.names.FromStandardPath(key)
}

// IsInRoot reports whether the root of the connection says which bucket it is, and not each path.
func (s *S3) IsInRoot() bool { return s.root != "" }

// Shown returns a part of a key as the paths of the connection have it.
func (s *S3) Shown(key string) string { return s.names.ToStandardPath(key) }

// Written is the opposite of Shown for one name.
func (s *S3) Written(name string) string { return s.names.FromStandardName(name) }
