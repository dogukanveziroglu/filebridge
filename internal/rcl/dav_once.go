package rcl

import (
	"encoding/xml"
	"errors"
	"net"
	"net/http"

	davapi "github.com/rclone/rclone/backend/webdav/api"
	"github.com/rclone/rclone/fs/fserrors"
	"github.com/rclone/rclone/lib/rest"
)

// deleteOnce sees to it that rclone sends a DELETE only once, and that nobody takes an answer for a success
// after which something is still there. rclone would repeat it after a lost answer and after many statuses
// (backend/webdav/webdav.go:286), while the server may still be at work on the first one. It takes 207 for a
// success, which means that a part could not be deleted (webdav.go:1213). And after a redirect, Go would ask
// the other address with GET, whose answer looks like a success too, or delete what is there.
type deleteOnce struct{ next http.RoundTripper }

func (d deleteOnce) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := d.next.RoundTrip(req)
	if req.Method != http.MethodDelete || WasNotSent(err) {
		return resp, err
	}
	if err != nil {
		return nil, fserrors.NoLowLevelRetryError(err)
	}
	if resp.StatusCode/100 != 3 && !isUnclear(resp.StatusCode) {
		return resp, nil
	}
	return nil, fserrors.NoLowLevelRetryError(whyNotDone(resp))
}

// whyNotDone reads what a server says about something that it has not done or not completely, such as who has
// locked a file. With the status 207 it says that for each thing, and the first one is enough here.
func whyNotDone(resp *http.Response) *davapi.Error {
	text, _ := rest.ReadBody(resp)
	var why struct {
		davapi.Error
		Parts []string `xml:"response>status"`
	}
	_ = xml.Unmarshal(text, &why) // the status alone has to do then
	if why.Message == "" && len(why.Parts) > 0 {
		why.Message = why.Parts[0]
	}
	why.Status, why.StatusCode = resp.Status, resp.StatusCode
	return &why.Error
}

// WasNotSent reports whether an error says that there was no connection for a request, so that the server
// knows nothing of it.
func WasNotSent(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}
