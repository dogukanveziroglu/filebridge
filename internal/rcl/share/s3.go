package share

import (
	"cmp"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
)

// A link to S3 is an address with a signature, which this computer makes with the key of the connection. The service does not hear of it,
// so nobody can take it back. It is for the name, and not for the file that has it now.

// longest is what S3 allows.
const longest = 7 * 24 * time.Hour

// object is a file in S3.
type object struct {
	*rcl.S3
	bucket, key string
}

// objectAt asks nobody, so what there can be no link to is refused at once. See locate.
func objectAt(b *rcl.Backend, path string) (o object, err error) {
	if path, err = b.Path(path); err != nil {
		return object{}, err
	}
	if o.S3, err = b.S3(); err != nil {
		return object{}, err
	}
	o.bucket, o.key = o.Key(path)
	return o, nil
}

// locate gets the client for the bucket. rclone finds the region of that first, which is a part of the signature.
func (o *object) locate(ctx context.Context, b *rcl.Backend, path string) (err error) {
	o.Client, err = b.Locate(ctx, path)
	return err
}

func offerS3(ctx context.Context, b *rcl.Backend, path string, kind wire.EntryKind) (wire.LinkOffer, error) {
	o, err := objectAt(b, path)
	switch {
	case err != nil:
		return wire.LinkOffer{}, err
	case o.InTheWay == "sse_customer_key":
		return refused("a link cannot open files that are encrypted with a key of your own (sse_customer_key)"), nil
	case o.InTheWay != "":
		return refused("this connection has the option %s on, and with that filebridge makes no links; use a connection without it", o.InTheWay), nil
	case kind == wire.Folder || o.key == "" || strings.HasSuffix(o.key, "/"):
		return refused("S3 has no links to folders; share the files in %q one by one, or pack them into one file", path), nil
	}
	if err := o.locate(ctx, b, path); err != nil {
		return wire.LinkOffer{}, err
	}
	keys, err := o.keys(ctx)
	if err != nil {
		return wire.LinkOffer{}, err
	}
	if _, err := o.Client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &o.bucket, Key: &o.key, RequestPayer: o.Payer}); err != nil {
		if answer := (interface{ HTTPStatusCode() int })(nil); errors.As(err, &answer) && answer.HTTPStatusCode() == http.StatusNotFound {
			return wire.LinkOffer{}, wire.Errorf(wire.CodePathNotFound, "there is no file %q", path)
		}
		return wire.LinkOffer{}, rcl.Said(err)
	}
	rcl.Progress(ctx)
	offer := wire.LinkOffer{Opens: []string{wire.OpensAnyone}, MustEnd: true, Pays: !o.isInside()}
	offer.Longest, offer.KeyEnds = lifeOf(keys)
	return offer, nil
}

// lifeOf returns for how many seconds a link can work that is signed with a key, and whether the key can end before that. The library knows
// the end of one that it has got for a role, but not of a temporary one that somebody has typed.
func lifeOf(keys aws.Credentials) (seconds int64, isUnknown bool) {
	seconds = int64(longest / time.Second)
	if keys.CanExpire {
		seconds = max(1, min(seconds, int64(time.Until(keys.Expires)/time.Second))) // never 0, which would mean without an end
	}
	return seconds, !keys.CanExpire && keys.SessionToken != ""
}

// keys returns the key with which a link is signed.
func (o object) keys(ctx context.Context) (aws.Credentials, error) {
	from := o.Client.Options().Credentials
	if from == nil {
		return aws.Credentials{}, wire.Errorf(wire.CodeNotSupported, "this connection has no access key, and without one nobody can make a link")
	}
	keys, err := from.Retrieve(ctx)
	if err != nil {
		// The key of a role comes from a service, which can be out of reach like any other.
		return aws.Credentials{}, fmt.Errorf("nobody can read the access key of this connection: %w", rcl.Said(err))
	}
	return keys, nil
}

// makeS3 signs an address and tries it out. If the service does not open the file with it, nobody gets it.
func makeS3(ctx context.Context, b *rcl.Backend, path string, ends time.Time) (wire.SharedLink, error) {
	o, err := objectAt(b, path)
	if err == nil {
		err = o.locate(ctx, b, path)
	}
	if err != nil {
		return wire.SharedLink{}, err
	}
	// The signature counts from the whole second in which it is made. With one second less, the link never works for longer than somebody
	// wants.
	length := (time.Until(ends) - time.Second).Truncate(time.Second)
	if length < time.Second {
		return wire.SharedLink{}, wire.Errorf(wire.CodeBadRequest, "the link would have ended already; choose a later time").WithField("ends")
	}
	signed, err := s3.NewPresignClient(o.Client).PresignGetObject(ctx, &s3.GetObjectInput{Bucket: &o.bucket, Key: &o.key, RequestPayer: o.Payer}, s3.WithPresignExpires(min(length, longest)))
	if err != nil {
		return wire.SharedLink{}, rcl.Said(err)
	}
	made := wire.SharedLink{Address: signed.URL, Warnings: o.warnings()}
	if made.Ends, err = endOf(signed.URL); err != nil {
		return wire.SharedLink{}, err
	}
	if err := o.opens(ctx, signed.URL, path); err != nil {
		// A server can repeat the address in what it says, and after "slow down" the link can work all the same.
		if _, signature, _ := strings.Cut(signed.URL, "&X-Amz-Signature="); strings.Contains(err.Error(), signature) {
			err = wire.Errorf(b.CodeOf(err), "the service does not open the file through a link, so nothing is shared")
		}
		return wire.SharedLink{}, err
	}
	return made, nil
}

// endOf reads from a signed address until when it works.
func endOf(address string) (*time.Time, error) {
	if u, err := url.Parse(address); err == nil {
		begins, err := time.Parse("20060102T150405Z", u.Query().Get("X-Amz-Date"))
		length, lengthErr := strconv.ParseInt(u.Query().Get("X-Amz-Expires"), 10, 32)
		if err == nil && lengthErr == nil {
			return new(begins.Add(time.Duration(length) * time.Second)), nil
		}
	}
	return nil, errors.New("the library has signed a link without an end")
}

// opens reads the first byte of the file through the link, as somebody without the key would.
func (o object) opens(ctx context.Context, address, name string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return errors.New("the library has signed an address that is none") // the error itself has the address
	}
	request.Header.Set("Range", "bytes=0-0")
	answer, err := o.Client.Options().HTTPClient.Do(request)
	if err == nil {
		defer answer.Body.Close()
		switch answer.StatusCode {
		case http.StatusRequestedRangeNotSatisfiable: // so says Amazon if the file is empty
			return o.isFile(ctx, answer, name, true)
		case http.StatusOK, http.StatusPartialContent:
			// A server can say yes before it finds out that it cannot read the file.
			if _, err = io.ReadFull(answer.Body, make([]byte, 1)); err == nil || err == io.EOF { // the second can be an empty file too
				return o.isFile(ctx, answer, name, err == io.EOF)
			}
		}
	}
	if err != nil {
		if sent, ok := errors.AsType[*url.Error](err); ok {
			err = sent.Err // without the address
		}
		lost := &smithy.OperationError{ServiceID: "S3", OperationName: "GetObject", Err: &url.Error{Op: "Get", URL: "the link", Err: err}}
		return fmt.Errorf("nothing is shared, because %w", rcl.Said(lost))
	}
	code := wire.CodeRemoteDenied
	if answer.StatusCode >= http.StatusInternalServerError || answer.StatusCode == http.StatusTooManyRequests {
		code = wire.CodeRemoteUnreachable // it can work later
	}
	return wire.Errorf(code, "the service does not open %q through a link, so nothing is shared: the server says %s", path.Base(name), saidBy(answer))
}

// isFile returns an error if an answer to a link is about something else than the file, such as the page for signing in to which a proxy leads
// everybody without the key. isEmpty says that nothing has come, and then nothing may be in the file either.
func (o object) isFile(ctx context.Context, answer *http.Response, name string, isEmpty bool) error {
	rcl.Progress(ctx)
	file, err := o.Client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &o.bucket, Key: &o.key, RequestPayer: o.Payer})
	if err != nil {
		return fmt.Errorf("nothing is shared, because nobody can tell whether the link opens the file: %w", rcl.Said(err))
	}
	if isEmpty && aws.ToInt64(file.ContentLength) > 0 {
		return wire.Errorf(wire.CodeRemoteDenied, "the service shows nothing of %q through a link, although the file is not empty, so nothing is shared", path.Base(name))
	}
	if answer.StatusCode == http.StatusRequestedRangeNotSatisfiable {
		return nil // which says nothing else about the file
	}
	// A proxy can mark one as weak.
	shown, etag := strings.TrimPrefix(answer.Header.Get("ETag"), "W/"), strings.TrimPrefix(aws.ToString(file.ETag), "W/")
	isSame := shown == etag
	if shown == "" && etag == "" { // the service has none, and still says how large the file is and when it was changed
		changed, _ := http.ParseTime(answer.Header.Get("Last-Modified"))
		isSame = file.ContentLength != nil && sizeOf(answer) == *file.ContentLength && changed.Equal(aws.ToTime(file.LastModified))
	}
	if !isSame {
		return wire.Errorf(wire.CodeRemoteDenied, "the service shows something else than %q through a link, perhaps a page for signing in, so nothing is shared", path.Base(name))
	}
	return nil
}

// sizeOf returns the size of all that an answer is about, also if it has only a part of that. It is -1 if the server does not say it.
func sizeOf(answer *http.Response) int64 {
	if answer.StatusCode != http.StatusPartialContent {
		return answer.ContentLength
	}
	_, all, _ := strings.Cut(answer.Header.Get("Content-Range"), "/")
	size, err := strconv.ParseInt(all, 10, 64)
	if err != nil {
		return -1
	}
	return size
}

// saidBy returns what the server says about a refusal.
func saidBy(answer *http.Response) string {
	var why struct{ Code, Message string }
	body, _ := io.ReadAll(io.LimitReader(answer.Body, 64<<10))
	if xml.Unmarshal(body, &why) != nil || why.Code == "" {
		return strconv.Quote(answer.Status)
	}
	return fmt.Sprintf("%q (%s)", cmp.Or(why.Message, why.Code), why.Code)
}

// warnings says who cannot open a link, and who else can read the file.
func (o object) warnings() (all []string) {
	at := o.server()
	switch {
	case isHere(at.Hostname()):
		return []string{"This link only works on this computer."} // and nothing leaves it
	case o.isInside():
		all = append(all, "This link only works inside of your network.")
	}
	if at.Scheme == "http" {
		all = append(all, "Everybody on the way can read the file.")
	}
	return all
}

// server returns the address of the service, which is empty for AWS.
func (o object) server() *url.URL {
	if u, err := url.Parse(strings.ToLower(o.Endpoint)); err == nil {
		return u
	}
	return &url.URL{}
}

// isHere reports whether a name or an address leads each computer to itself.
func isHere(host string) bool {
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback() || host == "localhost" || strings.HasSuffix(host, ".localhost")
}

// shared has the addresses that providers and private networks such as Tailscale give to computers behind them.
var shared = netip.MustParsePrefix("100.64.0.0/10")

// isInside reports whether nobody outside of this network can reach the service.
func (o object) isInside() bool {
	host := o.server().Hostname()
	if ip, err := netip.ParseAddr(host); err == nil {
		return isHere(host) || ip.IsPrivate() || ip.IsLinkLocalUnicast() || shared.Contains(ip)
	}
	isEnd := func(end string) bool { return strings.HasSuffix(host, end) }
	return host != "" && (isHere(host) || !strings.Contains(host, ".") || slices.ContainsFunc([]string{".local", ".lan", ".internal", ".home.arpa"}, isEnd))
}
