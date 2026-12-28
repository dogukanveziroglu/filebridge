package lens

import (
	"encoding/base64"
	"strings"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/lib/encoder"
)

// CheckPath refuses paths that are wrong for every backend, with bad_request. It does not need
// the connection, so it can come before anything is asked of a server. rcl.Backend.Path knows more.
func CheckPath(path string) error {
	reason := ""
	switch {
	case strings.HasPrefix(path, "/"):
		reason = "must not start with /, because it is relative to the root of the connection"
	case strings.ContainsRune(path, 0):
		reason = "must not contain a NUL character"
	default:
		for segment := range strings.SplitSeq(path, "/") {
			// Some values of the option "encoding" make rclone turn look-alike characters
			// into dots and slashes, and the path would leave the root of the connection.
			// In a real name with such characters rclone puts a quote sign before them.
			// A server on Windows takes a backslash for a slash.
			isSeparator := func(c rune) bool { return c == '/' || c == '\\' }
			for part := range strings.FieldsFuncSeq(encoder.Standard.Decode(segment), isSeparator) {
				if part == "." || part == ".." {
					reason = "must not contain . or .."
				}
			}
		}
	}
	if reason == "" {
		return nil
	}
	return wire.Errorf(wire.CodeBadRequest, "the path %s", reason).WithField("path")
}

// WithPath returns an entry of a listing with another path, as if its folder had that one.
func WithPath(e wire.Entry, path string) wire.Entry {
	e.Path, e.PathB64 = path, ""
	if !utf8.ValidString(path) {
		e.PathB64 = base64.RawURLEncoding.EncodeToString([]byte(path))
	}
	return e
}
