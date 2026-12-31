package transfer

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// Detail implements queue.Files.
func (t *Files) Detail(ctx context.Context, at wire.Location) (wire.Entry, error) {
	var entry wire.Entry
	err := t.useSoon(ctx, at.Connection, func(ctx context.Context, b *rcl.Backend) error {
		if !isOurStore(b) {
			return b.AskAgain(ctx, func() (err error) {
				entry, err = b.Detail(ctx, at.Path)
				return err
			})
		}
		path, err := b.Path(at.Path)
		if err != nil {
			return err
		}
		s, key, err := t.bucketOf(ctx, b, path)
		if err != nil {
			return err
		}
		entry, err = s.detail(ctx, key, path)
		return err
	})
	if err != nil {
		return wire.Entry{}, err // fn may still be running
	}
	return entry, nil
}

// detail is Detail for an object store. If a file and a folder have the name, it is the file: about a folder nobody can say more than that it is
// there. The answer about a missing object has no text, so it can come from a gateway whose service is away. So then the service has to list
// what has this name, with one name at most, and an answer to that proves that nothing has it.
func (s *bucket) detail(ctx context.Context, key, path string) (wire.Entry, error) {
	name := path[strings.LastIndex(path, "/")+1:]
	const mostLooks = 3 // it can come between the two questions
	for tries := 1; ; tries++ {
		out, err := s.describe(ctx, key)
		if err == nil {
			return rcl.WithPath(entryOf(out, name, s.s3.HasSums), path), nil
		} else if outcomeOf(err) != isMissing {
			return wire.Entry{}, err
		}
		isFile, err := s.hasObject(ctx, key)
		if err != nil {
			return wire.Entry{}, s.unlisted(path, err)
		} else if isFile && tries < mostLooks {
			continue
		} else if isFile {
			return wire.Entry{}, wire.Errorf(wire.CodeRemoteError, "the service lists %q, but says nothing about it", path)
		}
		isFolder, err := s.hasFolder(ctx, key)
		if err != nil {
			return wire.Entry{}, s.unlisted(path, err)
		} else if isFolder {
			return rcl.WithPath(wire.Entry{Name: name, Kind: wire.Folder}, path), nil
		}
		return wire.Entry{}, wire.Errorf(wire.CodePathNotFound, "%q does not exist", path)
	}
}

// unlisted is for a list that has not come. If the whole bucket is missing, that is an answer too, but it is no proof that somebody has deleted
// this one thing.
func (s *bucket) unlisted(path string, err error) error {
	if outcomeOf(err) == isMissing {
		return wire.Errorf(wire.CodeRemoteError, "the service does not find the bucket of %q: %w", path, err)
	}
	return err
}

// describe asks for everything about an object but its content, whichever it is. See head.
func (s *bucket) describe(ctx context.Context, key string) (*s3.HeadObjectOutput, error) {
	ask := func() (*s3.HeadObjectOutput, error) {
		return send(ctx, answersWithin, s.s3.Client.HeadObject, &s3.HeadObjectInput{Bucket: &s.name, Key: &key, RequestPayer: s.s3.Payer})
	}
	out, err := ask()
	if err = s.whyRefused(ctx, key, err); outcomeOf(err) == isRefused && !isNoAnswer(err) {
		out, err = ask()
	}
	return out, err
}

// entryOf returns what a store says about an object. The time is only there if a copy has brought it along: when the store has got the object
// says nothing about the file.
func entryOf(out *s3.HeadObjectOutput, name string, hasSums bool) wire.Entry {
	e := wire.Entry{Name: name, Kind: wire.File, Size: out.ContentLength, Stamp: rcl.TagStamp(aws.ToString(out.ETag))}
	if out.LastModified != nil {
		at := out.LastModified.UTC().Truncate(time.Second)
		e.Listed = &at
	}
	for name, value := range out.Metadata {
		if t := timeIn(value); strings.EqualFold(name, "mtime") && t != nil && rcl.SaysTime(*t) {
			e.MTime = t
		}
	}
	// Of an object in one part the ETag is the MD5, unless it is encrypted with a key that is not the one of the service. What is stored in a
	// compressed form can be something else for whoever reads it.
	isZipped := strings.Contains(strings.ToLower(aws.ToString(out.ContentEncoding)), "gzip")
	isPlain := !isZipped && (out.ServerSideEncryption == "" || out.ServerSideEncryption == types.ServerSideEncryptionAes256) && out.SSECustomerAlgorithm == nil
	if tag := strings.ToLower(strings.Trim(aws.ToString(out.ETag), `"`)); hasSums && isPlain && isMD5(tag) {
		e.Hash = "md5:" + tag
	}
	return e
}

// timeIn reads the time that rclone and other programs write beside an object: the seconds since 1970, such as "1136239445.123456789". It is nil
// for everything else.
func timeIn(text string) *time.Time {
	whole, digits, _ := strings.Cut(text, ".")
	seconds, err := strconv.ParseInt(whole, 10, 64)
	parts, digitsErr := strconv.ParseUint((digits + "000000000")[:9], 10, 32)
	if err != nil || digitsErr != nil {
		return nil
	}
	if strings.HasPrefix(whole, "-") {
		return new(time.Unix(seconds, -int64(parts)).UTC())
	}
	return new(time.Unix(seconds, int64(parts)).UTC())
}

func isMD5(text string) bool {
	return len(text) == 32 && strings.Trim(text, "0123456789abcdef") == ""
}
