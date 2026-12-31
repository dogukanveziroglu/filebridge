package rcl

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"

	"github.com/dogukanveziroglu/filebridge/internal/units"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/webdav"
	"github.com/rclone/rclone/fs"
	"golang.org/x/net/html"
)

// This file is about answers that would fill the memory. The length of an answer says little: what a program makes of three bytes of XML or HTML
// can take hundreds. So these limits are for what is in it. See docs/design/engine.md, section 7, "A list without an end".

const (
	// maxEntry is how long the part of a list about one name can be. It has less than a KiB, or a few with a long name.
	maxEntry = 1 << 20
	// maxAnswer is for what a store says to anything but a question for a list, and if it refuses something. The longest is a few MiB, about a
	// thousand objects that were deleted together.
	maxAnswer = 8 << 20
	// smallPage is how long a page of a store can be before somebody looks at its parts. A thousand names of the greatest length fit in.
	smallPage = 4 << 20
	// maxPiece is how long a script or a picture inside of a web page can be.
	maxPiece = 16 << 20
)

var errLongEntry = final{wire.Errorf(wire.CodeRemoteError, "the server has sent more than %s about one name in a list", units.Size(maxEntry))}

var errLongAnswer = final{wire.Errorf(wire.CodeRemoteError, "the server has answered with more than %s where no file and no list was asked for", units.Size(maxAnswer))}

// entries is XML that a decoder reads. It ends with an error if one entry is too long, or if there are too many of them.
type entries struct {
	body      []byte
	at, begin int
	count     int
	err       error
}

func (e *entries) ReadByte() (byte, error) {
	switch {
	case e.err != nil:
		return 0, e.err
	case e.at == len(e.body):
		return 0, io.EOF
	case e.at-e.begin >= maxEntry:
		e.err = errLongEntry
		return 0, e.err
	}
	e.at++
	return e.body[e.at-1], nil
}

// Read is only there because a decoder wants it. It takes ReadByte.
func (e *entries) Read(p []byte) (n int, err error) {
	for n < len(p) && err == nil {
		if p[n], err = e.ReadByte(); err == nil {
			n++
		}
	}
	return n, err
}

// next begins an entry.
func (e *entries) next() error {
	e.begin = e.at
	if e.count++; e.count > maxNames+1 { // one of them can be the folder itself
		e.err = final{errEndless}
	}
	return e.err
}

// fit returns an error if the entries of a list in XML are too long or too many. Whatever else is wrong with it, the backend says. In a list of
// buckets, they are one level deeper.
func fit(body []byte) error {
	in := &entries{body: body}
	decoder := xml.NewDecoder(in)
	decoder.Strict, decoder.Entity = false, xml.HTMLEntity // like rclone, and the library for S3 takes less
	for inside := 0; ; {
		token, err := decoder.Token()
		if err != nil {
			return in.err
		}
		switch token := token.(type) {
		case xml.EndElement:
			if inside--; inside == 0 {
				return nil
			}
		case xml.StartElement:
			if inside == 0 || inside == 1 && token.Name.Local == "Buckets" {
				inside++
			} else if decoder.Skip() != nil {
				return in.err
			}
			if err := in.next(); err != nil {
				return err
			}
		}
	}
}

// onlyLinks is about a web page. rclone makes a tree of all of it to find the links (backend/http/http.go, parse), and nobody knows how large that
// gets: signs of a few bytes are put into it again and again. So it only gets the links. That also takes less than half of the memory for the page
// that Apache makes of a large folder.
func onlyLinks(_ *http.Request, body []byte) (usable []byte, lost, err error) {
	var links bytes.Buffer
	page := html.NewTokenizer(bytes.NewReader(body))
	page.SetMaxBuf(maxPiece)
	for count := 0; ; {
		switch page.Next() {
		case html.ErrorToken:
			if errors.Is(page.Err(), html.ErrBufferExceeded) {
				return nil, nil, final{wire.Errorf(wire.CodeRemoteError, "the page of the server has a piece of more than %s", units.Size(maxPiece))}
			}
			return links.Bytes(), nil, nil
		case html.StartTagToken, html.SelfClosingTagToken:
			name, more := page.TagName()
			for isLink := string(name) == "a"; isLink && more; {
				var key, value []byte
				if key, value, more = page.TagAttr(); string(key) != "href" {
					continue
				}
				if count++; count > maxNames {
					return nil, nil, final{errEndless}
				}
				links.WriteString(`<a href="` + html.EscapeString(string(value)) + `"></a>`)
				break // rclone takes the first one
			}
		}
	}
}

// shortAnswers ends what an S3 server says after maxAnswer, unless it is a file or a list. The library reads the reason of a refusal as a whole,
// however long it is.
type shortAnswers struct{ next http.RoundTripper }

func (s shortAnswers) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := s.next.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	isFile := req.Method == http.MethodGet && req.URL.Query().Get("x-id") == "GetObject"
	begin := io.LimitReader(resp.Body, maxAnswer)
	switch {
	case resp.StatusCode/100 != 2: // the beginning of the reason will do
		resp.Body = shortBody{begin, resp.Body}
	case !isFile && !isListOfKeys(req):
		resp.Body = shortBody{io.MultiReader(begin, nothing{resp.Body}), resp.Body}
	}
	return resp, nil
}

// nothing is the rest of an answer that has to be empty. Nobody may take the beginning of one for all of it.
type nothing struct{ io.Reader }

func (n nothing) Read(p []byte) (int, error) {
	count, err := n.Reader.Read(p[:min(1, len(p))])
	if count > 0 {
		return 0, errLongAnswer
	}
	return 0, err
}

type shortBody struct {
	io.Reader
	io.Closer
}

// findIn is NewObject for a WebDAV backend that has no check of watchLists yet.
func findIn(ctx context.Context, f fs.Fs, name string) (fs.Object, error) {
	onDAV, ok := f.(*webdav.Fs)
	if !ok {
		return f.NewObject(ctx, name)
	}
	client := httpClient(onDAV, "srv", "c")
	if client == nil {
		return nil, errHiddenTransport
	}
	before := client.Transport
	defer func() { client.Transport = before }()
	client.Transport = listWatcher{next: before, isList: isPropfind, check: func(_ *http.Request, body []byte) (usable []byte, lost, err error) {
		return body, nil, fit(body)
	}}
	return f.NewObject(ctx, name)
}
