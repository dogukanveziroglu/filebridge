package rcl

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	rclone "github.com/rclone/rclone/backend/s3"
	"github.com/rclone/rclone/fs"
	bucketpath "github.com/rclone/rclone/lib/bucket"
	"github.com/rclone/rclone/lib/encoder"
)

// S3 is an S3 server for the requests that filebridge sends itself, through the client that rclone has opened, with its
// keys, region, address and transport.
type S3 struct {
	Client *s3.Client
	// Connection is the id of the connection.
	Connection string
	// ID is another one after somebody has changed the connection.
	ID string
	// InTheWay is the name of an option of the connection with which nothing there can be moved or deleted, or empty.
	InTheWay string
	// PartsFrom is the size from which on the server copies an object only in parts, or 0 if it always does it at once.
	// MostParts is how many it takes for one object.
	PartsFrom, MostParts int64
	// FirstLists says that the server perhaps knows only the first form of lists, ListObjects.
	FirstLists bool
	// What the connection says about new objects and about each request.
	ACL        types.ObjectCannedACL
	Encryption types.ServerSideEncryption
	KMSKey     string
	Payer      types.RequestPayer

	root  string
	names encoder.MultiEncoder
}

// S3 returns the server of a backend. The error is errors.ErrUnsupported for everything that is not S3 itself, also for a
// wrapper over it.
func (b *Backend) S3() (*S3, error) {
	f, ok := b.Fs.(*rclone.Fs)
	if !ok {
		return nil, errors.ErrUnsupported
	}
	client, opt := s3Client(f)
	if client == nil {
		return nil, errors.ErrUnsupported
	}
	s := &S3{
		Client: client, Connection: b.opening.id, ID: fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%s %#v", f.Root(), *opt))),
		ACL: types.ObjectCannedACL(opt.ACL), Encryption: types.ServerSideEncryption(opt.ServerSideEncryption), KMSKey: opt.SSEKMSKeyID,
		MostParts: int64(opt.MaxUploadParts), FirstLists: opt.ListVersion == 1,
		root: f.Root(), names: opt.Enc,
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
	return s, nil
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

// Locate lets rclone find the region of the bucket that has a path. Only an answer to rclone itself makes it look for that
// (backend/s3/s3.go:1291), so this lists a folder that nobody has. It does that once for each bucket. A key that may not
// list that one gets an answer too.
func (b *Backend) Locate(ctx context.Context, path string) error {
	bucket, _, _ := strings.Cut(bucketpath.Join(b.Fs.Root(), path), "/")
	if _, isDone := b.located.Load(bucket); isDone {
		return nil
	}
	folder := "fb-nothing"
	if b.Fs.Root() == "" {
		folder = bucket + "/" + folder
	}
	if _, err := b.Fs.List(b.opening.mark(ctx), folder); err != nil && !errors.Is(err, fs.ErrorDirNotFound) && b.CodeOf(err) != wire.CodeRemoteDenied {
		return err
	}
	progress(ctx)
	b.located.Store(bucket, true)
	return nil
}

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
