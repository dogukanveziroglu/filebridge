package rcl

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/opendrive"
	"github.com/rclone/rclone/backend/seafile"
	"github.com/rclone/rclone/fs"
)

// sessionOver is the error of a request for which the session had ended already. The next use of the connection begins another one.
type sessionOver struct{ reworded }

// endedSessions knows when a connection has lost its session for the last time.
type endedSessions struct {
	mu   sync.Mutex
	last map[string]time.Time // by connection id
}

func (e *endedSessions) forget(id string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.last, id)
}

// beginAnew looks whether err means that a service has ended the session of an open backend. If so, the next use opens the connection
// again, and the result is a sessionOver. Else it is nil.
//
// iCloud, OpenDrive and Seafile give out a session for a password, and rclone asks for one only while it opens a backend. What is saved
// is enough for that, so nobody has to do anything.
func (r *Runtime) beginAnew(ctx context.Context, err error, openings []*opening) error {
	var ended []*opening
	for _, o := range openings {
		if o.hasEndedSession(ctx, err) && r.canBeginAnew(o) {
			ended = append(ended, o)
		}
	}
	if len(ended) == 0 {
		return nil
	}
	r.retireIf(func(o *opening) bool { return slices.Contains(ended, o) })
	return wire.Errorf(wire.CodeRemoteUnreachable, "%w", sessionOver{reworded{err, "the service has ended the session of this connection, and filebridge begins another one; try again"}})
}

// canBeginAnew reports whether another session can help. If the service has refused a new one too, the reason is something else, and more
// sign-ins could lock the account.
func (r *Runtime) canBeginAnew(o *opening) bool {
	r.ends.mu.Lock()
	defer r.ends.mu.Unlock()
	last := r.ends.last[o.id]
	if o.started.Before(last) { // another request has seen it before this one
		return true
	}
	isNew := !r.forgetICloudServers(o)
	select {
	case <-o.done:
		isNew = false
	default: // it is still being opened
	}
	if isNew || time.Since(last) < r.limits.session {
		return false
	}
	r.ends.last[o.id] = time.Now()
	return true
}

// hasEndedSession reports whether err can only mean that the session of the opening is over.
func (o *opening) hasEndedSession(ctx context.Context, err error) bool {
	uses := func(provider string) bool {
		return anyProvider([]*opening{o}, func(p string) bool { return p == provider })
	}
	if e := (*opendrive.Error)(nil); errors.As(err, &e) {
		return e.Info.Code == http.StatusUnauthorized && said(err, noSession) == "" && uses("opendrive")
	}
	if endsICloud(err) {
		return uses("iclouddrive")
	}
	if !errors.Is(err, fs.ErrorPermissionDenied) {
		return false
	}
	// rclone makes the same error of 401 and 403 for Seafile. Everybody may ask about the own account.
	return o.any(func(f fs.Fs) bool {
		library, ok := f.(*seafile.Fs)
		if !ok {
			return false
		}
		_, err := library.About(ctx)
		return errors.Is(err, fs.ErrorPermissionDenied)
	})
}

// noSession is how the error of OpenDrive begins if it does not take the password.
const noSession = "failed to create session"

// endsICloud reports whether iCloud wants a new session. The last one comes if the account has got more protection since.
func endsICloud(err error) bool {
	return said(err, "HTTP error 401 (", "HTTP error 421 (", "HTTP error 423 (") != ""
}

// forgetICloudServers removes the file in which rclone keeps the servers of an account. As long as it is there, rclone takes every old
// session for a good one, also after a restart. It reports whether the file was there.
func (r *Runtime) forgetICloudServers(o *opening) (found bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for i, provider := range o.providers {
		if provider == "iclouddrive" && os.Remove(filepath.Join(r.cacheDir, "iclouddrive-photos", filepath.Base(o.connections[i]), "webservices.json")) == nil {
			found = true
		}
	}
	return found
}
