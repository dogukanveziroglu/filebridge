package rcl

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/webdav/api"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/fserrors"
	"github.com/rclone/rclone/fs/fshttp"
	"github.com/rclone/rclone/lib/encoder"
	"github.com/rclone/rclone/lib/rest"
)

// basicToo finds Basic behind another way to sign in. It can stand there without a space before it and without anything after it.
var basicToo = regexp.MustCompile(`,\s*basic(\s|,|$)`)

// tellDigest explains why a WebDAV server refuses the right password: it takes it only as Digest, which rclone cannot do. Without
// this, everybody would look for a mistake in the password.
type tellDigest struct{ next http.RoundTripper }

func (d tellDigest) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := d.next.RoundTrip(req)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		return resp, err
	}
	ways := strings.ToLower(strings.Join(resp.Header.Values("WWW-Authenticate"), ", "))
	if !strings.HasPrefix(ways, "digest ") || basicToo.MatchString(ways) {
		return resp, nil
	}
	_ = resp.Body.Close()
	return nil, fserrors.NoLowLevelRetryError(wire.Errorf(wire.CodeRemoteAuthFailed,
		"this server takes a password only as \"Digest\", which filebridge cannot do yet; let the server take \"Basic\" too, over https"))
}

// digestWithin is how long digestAtTheRoot may take. Without an answer, everybody still hears that the sign-in was refused.
const digestWithin = 3 * time.Second

// digestAtTheRoot is tellDigest for the one question that comes too early for it. If a connection has a root, rclone asks the server
// about that while it opens the connection. This asks once more, and without the password, so that no server counts a second refusal. change
// makes the transport like that of the connection.
func digestAtTheRoot(ctx context.Context, refused error, root string, m configmap.Getter, change func(*http.Transport)) error {
	answer, ok := errors.AsType[*api.Error](refused)
	if socket, _ := m.Get("unix_socket"); !ok || answer.StatusCode != http.StatusUnauthorized || socket != "" {
		return refused
	}
	// The address is the one that rclone has asked, see filePath in backend/webdav/webdav.go, and it follows a redirect in the same way.
	address, _ := m.Get("url")
	path := strings.Trim(root, "/")
	var encoding encoder.MultiEncoder
	if value, _ := m.Get("encoding"); encoding.Set(value) == nil {
		path = encoding.FromStandardPath(path)
	}
	ctx, end := context.WithTimeout(ctx, digestWithin)
	defer end()
	req, err := http.NewRequestWithContext(ctx, "PROPFIND", strings.TrimRight(address, "/")+"/"+rest.URLPathEscapeAll(path), nil)
	if err != nil {
		return refused
	}
	req.URL.User = nil
	req.Header.Set("Depth", "0")
	client := http.Client{Transport: tellDigest{fshttp.NewTransportCustom(ctx, change)}, CheckRedirect: rest.PreserveMethodRedirectFn}
	resp, err := client.Do(req)
	if err == nil {
		_ = resp.Body.Close()
	} else if told, ok := errors.AsType[*wire.Error](err); ok {
		return fserrors.NoLowLevelRetryError(told)
	}
	return refused
}
