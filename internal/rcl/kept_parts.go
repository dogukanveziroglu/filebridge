package rcl

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	rclone "github.com/rclone/rclone/backend/s3"
)

// This file lets an upload to S3 go on with the parts that an earlier one has left there, see docs/design/resume.md. rclone cannot do that: it begins a
// new upload each time, and ends it after an error. So it sends the file from its start as always, and hears from here what the store would say to
// somebody who sends all of it again: the id of the upload that is there, and for a part that is there its ETag. That counts only if the ETag is the MD5
// of the very bytes which rclone has for this part. So a part of another content never gets into the object, whatever has changed since.

// Parts is what somebody knows about an upload in parts. See WithParts.
type Parts struct {
	// ID is the upload that an earlier try has left, or "". If the store has it no more, nothing is sent, and IsGone says so.
	ID string
	// Size is how much of the file the store has of it for certain, as the last one who has called Said knows it.
	Size int64
	// Most is how much was ever sent of it, or 0 if nobody needs to know. With more, somebody else has gone on with it, and that is the same.
	Most int64
	// GoesOn says that the parts stay after an error. Otherwise rclone ends the upload as always, and the id is only for what a crash leaves.
	GoesOn bool
	// Said is called with the id before the first part is sent, and then now and then with how much the store has of the file. Nobody calls it twice at a
	// time.
	Said func(id string, size int64)

	saying  sync.Mutex
	mu      sync.Mutex
	there   map[int]types.Part
	size    int64 // that the store has
	skipped int64 // of that, what nobody had to send now
	said    time.Time
	by      *keptParts // the store where it was begun, or nil
	isWhole bool       // the store has made an object of it
	isGone  bool
}

type partsKey struct{}

// WithParts returns the context for one upload with rclone. The caller calls Done after it.
func WithParts(ctx context.Context, p *Parts) context.Context {
	return context.WithValue(ctx, partsKey{}, p)
}

// Skipped is how much of the file the store had already.
func (p *Parts) Skipped() int64 {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.by == nil {
		return 0 // nobody has looked yet
	}
	return max(p.skipped, p.Size)
}

// IsGone reports whether the upload has failed because nobody can go on with what an earlier try has left.
func (p *Parts) IsGone() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.isGone
}

// Again makes the next upload with the same Parts a new one. It returns the last one, which the caller has to end.
func (p *Parts) Again() (last string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if last = p.ID; p.by != nil {
		p.by.kept.Delete(last)
	}
	p.ID, p.Size, p.Most, p.by = "", 0, 0, nil
	return last
}

// Left returns the upload if it has not become an object, or "". Somebody has to end it if nobody goes on with it.
func (p *Parts) Left() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.isWhole {
		return ""
	}
	return p.ID
}

func (p *Parts) add(size int64, isThere bool) {
	p.mu.Lock()
	p.size += size
	if isThere {
		p.skipped += size
	}
	isDue := time.Since(p.said) >= FlushEvery
	if isDue {
		p.said = time.Now()
	}
	p.mu.Unlock()
	if isDue && p.GoesOn {
		p.say()
	}
}

func (p *Parts) say() {
	p.saying.Lock()
	defer p.saying.Unlock()
	p.mu.Lock()
	id, size := p.ID, max(p.size, p.Size)
	p.mu.Unlock()
	p.Said(id, size)
}

// Done says for the last time how much there is. From then on, whoever ends the upload ends it.
func (p *Parts) Done() {
	p.mu.Lock()
	id, size, by := p.ID, max(p.size, p.Size), p.by
	p.mu.Unlock()
	if by == nil {
		return
	}
	by.kept.Delete(id)
	if p.GoesOn && size > 0 {
		p.say()
	}
}

// keptParts sees the requests to one object store.
type keptParts struct {
	next  http.RoundTripper
	store *rclone.Fs
	kept  sync.Map // the ids that rclone must not end
}

func (k *keptParts) RoundTrip(req *http.Request) (*http.Response, error) {
	q := req.URL.Query()
	if id := q.Get("uploadId"); id != "" && req.Method == http.MethodDelete {
		if _, isKept := k.kept.Load(id); isKept { // rclone sends this without the context of the upload
			return refuse(req, http.StatusNoContent), nil
		}
		return k.next.RoundTrip(req)
	}
	p, _ := req.Context().Value(partsKey{}).(*Parts)
	if p == nil {
		return k.next.RoundTrip(req)
	}
	switch {
	case req.Method == http.MethodPost && q.Has("uploads"):
		return k.begin(req, p)
	case req.Method == http.MethodPut && q.Has("uploadId") && q.Has("partNumber"):
		return k.part(req, p, q.Get("partNumber"))
	case req.Method == http.MethodPost && q.Has("uploadId"):
		resp, err := k.next.RoundTrip(req)
		if err == nil && resp.StatusCode == http.StatusOK { // with an error inside, the upload fails, and then nobody asks for this
			p.mu.Lock()
			p.isWhole = true
			p.mu.Unlock()
		}
		return resp, err
	}
	return k.next.RoundTrip(req)
}

// begun is the answer to a request for a new upload.
type begun struct {
	XMLName  xml.Name `xml:"InitiateMultipartUploadResult"`
	UploadID string   `xml:"UploadId"`
}

// begin answers the request for a new upload with the one that is there, or sends it.
func (k *keptParts) begin(req *http.Request, p *Parts) (*http.Response, error) {
	if p.ID != "" && p.GoesOn {
		if isThere, err := k.look(req, p); err != nil {
			if req.Body != nil {
				_ = req.Body.Close()
			}
			return nil, err
		} else if !isThere {
			p.mu.Lock()
			p.isGone = true
			p.mu.Unlock()
			return refuse(req, http.StatusGone), nil // after an answer, nobody asks again
		}
		k.kept.Store(p.ID, true)
		resp := refuse(req, http.StatusOK)
		text, _ := xml.Marshal(begun{UploadID: p.ID})
		resp.Body, resp.ContentLength = io.NopCloser(bytes.NewReader(text)), int64(len(text))
		resp.Header.Set("Content-Type", "application/xml")
		return resp, nil
	}
	resp, err := k.next.RoundTrip(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		return resp, err
	}
	text, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err = errors.Join(err, resp.Body.Close()); err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(text))
	var new begun
	if xml.Unmarshal(text, &new) != nil || new.UploadID == "" {
		return resp, nil // rclone says what is wrong
	}
	p.mu.Lock()
	p.ID, p.there, p.size, p.skipped, p.Size, p.by, p.isWhole = new.UploadID, nil, 0, 0, 0, k, false
	p.mu.Unlock()
	if p.GoesOn {
		k.kept.Store(new.UploadID, true)
	}
	p.say()
	if req.Context().Err() != nil { // perhaps because nobody could write that down, and then nobody else would ever end it
		k.kept.Delete(new.UploadID)
		k.end(req, new.UploadID)
	}
	return resp, nil
}

// end ends an upload that has just begun. The one who wanted it is gone, so nobody hears of an error.
func (k *keptParts) end(req *http.Request, id string) {
	client, options := s3Client(k.store)
	bucket, key, ok := k.objectOf(req)
	if client == nil || !ok {
		return
	}
	var payer types.RequestPayer
	if options.RequesterPays {
		payer = types.RequestPayerRequester
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(req.Context()), endsWithin)
	defer cancel()
	_, _ = client.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{Bucket: &bucket, Key: &key, UploadId: &id, RequestPayer: payer})
}

// objectOf returns the bucket and the key that a request is about.
func (k *keptParts) objectOf(req *http.Request) (bucket, key string, ok bool) {
	if _, options := s3Client(k.store); options != nil {
		bucket, key, ok = objectAt(options.Endpoint, req.URL)
	}
	if !ok {
		bucket, key, ok = objectOfAmazon(req)
	}
	return bucket, key, ok
}

// look asks which parts an upload has. It is false if there is no such upload any more, or if the server does not say it. Then somebody ends the old one,
// and only after that a new one begins, with another random number if it is encrypted.
func (k *keptParts) look(req *http.Request, p *Parts) (isThere bool, err error) {
	client, options := s3Client(k.store)
	if client == nil {
		return false, nil
	}
	bucket, key, ok := k.objectOf(req)
	if !ok {
		return false, nil
	}
	var payer types.RequestPayer
	if options.RequesterPays {
		payer = types.RequestPayerRequester
	}
	there, size := map[int]types.Part{}, int64(0)
	ask := &s3.ListPartsInput{Bucket: &bucket, Key: &key, UploadId: &p.ID, RequestPayer: payer}
	for {
		page, err := client.ListParts(req.Context(), ask)
		switch httpStatus(err) {
		case http.StatusNotFound, http.StatusForbidden, http.StatusNotImplemented, http.StatusMethodNotAllowed, http.StatusBadRequest:
			return false, nil
		}
		if err != nil {
			return false, err
		}
		for _, part := range page.Parts {
			if part.PartNumber != nil && part.ETag != nil && part.Size != nil {
				there[int(*part.PartNumber)] = part
				size += *part.Size
			}
		}
		if page.IsTruncated == nil || !*page.IsTruncated || page.NextPartNumberMarker == nil || ask.PartNumberMarker != nil && *ask.PartNumberMarker == *page.NextPartNumberMarker {
			break
		}
		ask.PartNumberMarker = page.NextPartNumberMarker
	}
	if p.Most > 0 && size > p.Most {
		return false, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.there, p.size, p.skipped, p.Size, p.by = there, 0, 0, min(p.Size, size), k
	return true, nil
}

// objectOfAmazon is objectAt for a connection without an endpoint: the bucket is in front of the host, or in the path.
func objectOfAmazon(req *http.Request) (bucket, key string, ok bool) {
	host, path := req.URL.Hostname(), strings.TrimPrefix(req.URL.Path, "/")
	if !strings.HasSuffix(host, ".amazonaws.com") && !strings.HasSuffix(host, ".amazonaws.com.cn") {
		return "", "", false
	}
	if bucket, _, ok = strings.Cut(host, ".s3"); ok && bucket != "" {
		return bucket, path, path != ""
	}
	bucket, key, ok = strings.Cut(path, "/")
	return bucket, key, ok && bucket != "" && key != ""
}

// part answers a part that the store has, or sends it.
func (k *keptParts) part(req *http.Request, p *Parts, number string) (*http.Response, error) {
	n, _ := strconv.Atoi(number)
	sum, err := base64.StdEncoding.DecodeString(req.Header.Get("Content-Md5"))
	is := hex.EncodeToString(sum)
	p.mu.Lock()
	part, isThere := p.there[n]
	delete(p.there, n) // if it is asked for again, something was wrong with it
	isSame := isThere && err == nil && is != "" && strings.EqualFold(strings.Trim(*part.ETag, `"`), is) && *part.Size == req.ContentLength
	if isThere && !isSame {
		p.Size = 0 // then only what was compared counts
	}
	p.mu.Unlock()
	if isSame {
		resp := refuse(req, http.StatusOK)
		resp.Header.Set("ETag", *part.ETag)
		p.add(req.ContentLength, true)
		Progress(req.Context())
		return resp, nil
	}
	resp, err := k.next.RoundTrip(req)
	if err == nil && resp.StatusCode == http.StatusOK && strings.EqualFold(strings.Trim(resp.Header.Get("ETag"), `"`), is) {
		p.add(req.ContentLength, false) // with a key of the bucket, the ETag is no MD5, and then nobody could tell this part again
	}
	return resp, err
}
