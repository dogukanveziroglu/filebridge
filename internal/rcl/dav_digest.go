package rcl

import (
	"net/http"
	"regexp"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/fserrors"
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
