package rcl

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/b2"
	"github.com/rclone/rclone/backend/box"
	"github.com/rclone/rclone/backend/drive"
	"github.com/rclone/rclone/backend/dropbox"
	"github.com/rclone/rclone/backend/googlecloudstorage"
	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/onedrive"
	"github.com/rclone/rclone/backend/s3"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/hash"
	bucketpath "github.com/rclone/rclone/lib/bucket"
)

// This file is about wire.Entry.Stamp and wire.Entry.Hash: what a list says about the content of a file, besides its size and its time. Both
// come without any request. A stamp that stays the same although the content has changed would hide an edit from every later comparison, and a
// hash that is not that of the content would make two files the same that are not. So nothing counts but what is named here, after a look at the
// source of rclone and at the documentation of the service:
//
//   - S3: the ETag. It is no hash, because it only looks like an MD5 if the bucket encrypts with a key of its own, and no list says so.
//   - Google Cloud Storage, Google Drive, OneDrive, Dropbox and Box: the hash that the service itself has made. It is the stamp too.
//   - Backblaze B2: the id of the file, which each upload gets anew. The hash of a large file is only what somebody has said about it.
//
// The ETag of a WebDAV server is none, because it can change with a rename, and the hashes there and at Azure are what the last client has sent.

// hashInLists returns the hash that a service has made itself and has in its lists, and hash.None for all others. No wrapper has one.
func (b *Backend) hashInLists() hash.Type {
	switch b.Fs.(type) {
	case *googlecloudstorage.Fs, *drive.Fs:
		return hash.MD5
	case *box.Fs:
		return hash.SHA1
	case *dropbox.Fs, *onedrive.Fs: // an option of the second says which one, or none
		return b.Hashes().GetOne()
	}
	return hash.None
}

// HasStamps reports whether the lists have a stamp for each file whose content somebody can read.
func (b *Backend) HasStamps() bool {
	switch f := b.Fs.(type) {
	case *s3.Fs:
		return !listsVersions(f)
	case *b2.Fs:
		return true
	}
	return b.hashInLists() != hash.None
}

// listsVersions reports whether an option makes rclone ask for the list of all versions. One name can be there several times then.
func listsVersions(f *s3.Fs) bool {
	_, opt := s3Client(f)
	return opt == nil || opt.Versions || opt.VersionAt.IsSet() || opt.VersionDeleted
}

// saysOf returns the stamp and the hash of something in a list.
func saysOf(ctx context.Context, entry fs.DirEntry) (stamp, sum string) {
	kind := hash.None
	switch o := entry.(type) {
	case *s3.Object:
		if f, ok := o.Fs().(*s3.Fs); ok && !listsVersions(f) {
			stamp = tagsOf(ctx).tagOf(f, o.Remote())
		}
		return stamp, ""
	case *b2.Object:
		if id := o.ID(); id != "" {
			stamp = "id:" + id
		}
		return stamp, ""
	case *googlecloudstorage.Object, *drive.Object:
		kind = hash.MD5
	case *box.Object:
		kind = hash.SHA1
	case *dropbox.Object, *onedrive.Object:
		kind = o.(fs.Object).Fs().Hashes().GetOne()
	}
	if kind == hash.None {
		return "", ""
	}
	// None of these asks for it. Not every file has one, such as a document of Google or a large object that was put together.
	if value, err := entry.(fs.Object).Hash(ctx, kind); err == nil && value != "" {
		sum = kind.String() + ":" + strings.ToLower(value)
	}
	return sum, sum
}

// tags are the ETags that an S3 server has sent during one call. rclone forgets each that does not look like an MD5, and those are the ones
// of all files that have come in parts.
type tags struct {
	mu     sync.Mutex
	listed map[string]string // by the key
	asked  map[string]string // by the address of the object, from the answer about this one alone
}

type tagsKey struct{}

// WithStamps returns a context in which ShownAs knows the stamps of what a store says from now on.
func WithStamps(ctx context.Context) context.Context {
	return context.WithValue(ctx, tagsKey{}, &tags{listed: map[string]string{}, asked: map[string]string{}})
}

// tagsOf returns nil if nobody wants to know them.
func tagsOf(ctx context.Context) *tags {
	t, _ := ctx.Value(tagsKey{}).(*tags)
	return t
}

func (t *tags) list(key, tag string) {
	if t != nil && tag != "" {
		t.mu.Lock()
		defer t.mu.Unlock()
		t.listed[key] = tag
	}
}

// TagStamp returns the stamp of an object in S3. Some servers write the ETag in quotes in one kind of answer and without them in another one, and a
// gateway can put W/ in front of one that is in the header.
func TagStamp(tag string) string {
	if tag = strings.Trim(strings.TrimPrefix(tag, "W/"), `"`); tag == "" {
		return ""
	}
	return "etag:" + tag
}

// tagOf returns the stamp of an object, or "" if nobody has said one. What the server has said about this object alone comes first: that was
// after the list, if there was one.
func (t *tags) tagOf(f *s3.Fs, remote string) string {
	if t == nil {
		return ""
	}
	_, opt := s3Client(f)
	if opt == nil {
		return ""
	}
	bucket, key := bucketpath.Split(bucketpath.Join(f.Root(), remote))
	bucket, key = opt.Enc.FromStandardName(bucket), opt.Enc.FromStandardPath(key)
	t.mu.Lock()
	defer t.mu.Unlock()
	base := ""
	if at, err := url.Parse(opt.Endpoint); err == nil && at.Host != "" {
		base = strings.Trim(at.Path, "/") + "/"
	}
	for address, tag := range t.asked {
		host, path, _ := strings.Cut(address, "/")
		path = strings.TrimPrefix(path, base)
		if !opt.ForcePathStyle && strings.HasPrefix(host, bucket+".") {
			path = bucket + "/" + path
		}
		if path == bucket+"/"+key {
			return TagStamp(tag)
		}
	}
	return TagStamp(t.listed[key])
}

// tellTag notes the ETag that a server says of one object.
type tellTag struct{ next http.RoundTripper }

func (n tellTag) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := n.next.RoundTrip(req)
	if t := tagsOf(req.Context()); t != nil && err == nil && req.Method == http.MethodHead {
		t.mu.Lock()
		defer t.mu.Unlock()
		address := req.URL.Host + req.URL.Path
		delete(t.asked, address)
		if tag := resp.Header.Get("ETag"); tag != "" && resp.StatusCode == http.StatusOK {
			t.asked[address] = tag
		}
	}
	return resp, err
}

// ShownAs returns a file, which the backend has just found, as a list will show it under a path in the same connection: without a time if that
// needs a question of its own. In S3 it only has a stamp if the question came with a context of WithStamps.
func (b *Backend) ShownAs(ctx context.Context, o fs.Object, path string) wire.Entry {
	e := newEntry(ctx, b.Fs, o, path[strings.LastIndex(path, "/")+1:], time.Now())
	return lens.WithPath(e, path)
}

// CanBeComplete reports whether a list of this connection can prove that something is missing. For some servers and with some options it never
// does, see gap.
func (b *Backend) CanBeComplete() bool {
	b.opening.mu.Lock()
	defer b.opening.mu.Unlock()
	return len(b.opening.gaps) == 0
}

// KeepsTimes reports whether a copy gets the time of the original, where somebody can see it: in the lists or, in an object store, with a
// question for this one file. Nobody asks the server, so one can still ignore it.
func (b *Backend) KeepsTimes() bool {
	switch f := b.Fs.(type) {
	case *local.Fs:
		return !isOn(f, "NoSetModTime") // to find out how exactly, rclone would write a file
	case *sftp.Fs:
		return isOn(f, "SetModTime")
	}
	return b.Fs.Precision() != fs.ModTimeNotSupported
}
