package rcl

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"time"

	ourNames "github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/accounting"
	"github.com/rclone/rclone/fs/rc"
	"github.com/rclone/rclone/fs/rc/jobs"
)

// Do runs rclone work: in an rclone job, with its own statistics group, returning
// when ctx ends even if rclone does not. Fatal errors of rclone become errors. The
// result is always nil or a wire.Error.
func (r *Runtime) Do(ctx context.Context, fn func(ctx context.Context) error) error {
	return r.do(ctx, nil, fn)
}

// use runs fn on the backend of a connection, opened if necessary, with the time limit
// of an API call. fn only asks something, and can be called several times.
func (r *Runtime) use(ctx context.Context, id string, fn func(ctx context.Context, f fs.Fs) error) error {
	asked := time.Now()
	ctx, cancel := withIdleLimit(ctx, r.limits.call)
	defer cancel()
	for isAgain := false; ; isAgain = true {
		c, err := r.acquire(ctx, id, asked, r.limits.call)
		if err != nil {
			return err
		}
		// An open backend is no progress yet: some open without an answer from the server.
		err = r.run(ctx, []*call{c}, func(ctx context.Context) error {
			ctx = c.opening.mark(ctx)
			return askAgain(ctx, c.opening, func() error { return fn(ctx, c.fs) })
		})
		if isAgain || !errors.As(err, new(sessionOver)) {
			return err
		}
	}
}

// run is do for work on acquired backends. It releases them.
func (r *Runtime) run(ctx context.Context, calls []*call, fn func(ctx context.Context) error) error {
	openings, begun := make([]*opening, len(calls)), time.Now()
	for i, c := range calls {
		openings[i] = c.opening
	}
	err := r.do(ctx, openings, func(ctx context.Context) error {
		// Not outside of do: fn can still be running when do returns.
		context.AfterFunc(ctx, func() { r.leave(calls) })
		defer func() {
			for _, c := range calls {
				r.release(c, ctx.Err() == nil)
			}
		}()
		answered := func() {
			for _, c := range calls {
				r.answered(c) // first, so that the call has waited for the limit when ctx ends
			}
			r.hears(calls, begun, nil)
			progress(ctx)
		}
		pause := func(isPaused bool) {
			extra := time.Duration(0)
			if isPaused {
				extra = 24 * time.Hour
			}
			for _, c := range calls {
				r.asks(c, time.Now().Add(extra))
			}
			Patience(ctx, extra)
		}
		inner := context.WithValue(ctx, progressKey{}, answered) // answered and pause need the outer one
		return fn(context.WithValue(inner, pauseKey{}, pause))
	})
	if err != nil {
		r.hears(calls, begun, err)
	}
	return err
}

// hears passes on what work with a connection says about its server.
func (r *Runtime) hears(calls []*call, begun time.Time, err error) {
	if len(calls) == 1 {
		r.heard(calls[0].opening.id, begun, err)
	}
}

func (r *Runtime) heard(id string, begun time.Time, err error) {
	isHere := id == wire.LocalID || strings.HasPrefix(id, wire.LocalID+"/") // the last one is a drive
	if r.Heard != nil && !isHere && !errors.Is(err, context.Canceled) {     // whoever has given up knows nothing
		r.Heard(id, begun, err)
	}
}

// do is Do for work that uses the backends of openings. With openings, which the caller
// has acquired, it always calls fn.
func (r *Runtime) do(ctx context.Context, openings []*opening, fn func(ctx context.Context) error) error {
	ctx, cancel := context.WithCancelCause(context.WithValue(r.withFlow(ctx), startedKey{}, time.Now()))
	defer cancel(nil)
	unhook := context.AfterFunc(r.running, func() { cancel(context.Cause(r.running)) })
	defer unhook()

	r.mu.Lock()
	if r.closed && len(openings) == 0 {
		r.mu.Unlock()
		return errStopping
	}
	done := make(chan error, 1)
	r.work.Go(func() {
		err := runJob(ctx, "", fn)
		if err != nil && ctx.Err() == nil {
			// Here and not below, because it can wait for a server.
			err = r.explain(ctx, err, openings...)
			if r.drives != nil { // or whoever turns a path in the text would not find it
				err = lens.WithText(err, ourNames.PathsIn)
			}
			switch wire.CodeOf(err) {
			case wire.CodeTrustRequired:
				// Until the user has decided, the guard now answers without connecting.
				r.retireIf(func(o *opening) bool { return slices.Contains(openings, o) })
			case wire.CodeRemoteAuthFailed:
				err = r.readAgain(err, openings)
			}
		}
		done <- err
	})
	r.mu.Unlock()

	select {
	case err := <-done:
		if err != nil && ctx.Err() != nil {
			// The end of the context explains more than what rclone made of it.
			return endError(ctx)
		}
		return err
	case <-ctx.Done():
		if errors.Is(context.Cause(ctx), errNoProgress) {
			if err := r.waitsForAgent(openings...); err != nil {
				return err
			}
		}
		return endError(ctx)
	}
}

// explain is the common error path of all operations. If a server on the way to another one has
// failed, only the way knows that. An SSH server whose key has
// changed gives only a plain text error, so after a failed handshake we look at the
// keys of all servers behind the operation. The text of a server can repeat a secret, or be a
// whole web page, and the queue writes errors to its database, so it is filtered here and not
// only in the API.
func (r *Runtime) explain(ctx context.Context, err error, openings ...*opening) error {
	if failed := failureOnTheWay(ctx, err, openings); failed != nil {
		return r.Clean(failed)
	}
	if asked := r.newlyAsked(err, openings); asked != nil {
		return r.Clean(asked)
	}
	if len(openings) > 0 && isHandshakeError(err) {
		progress(ctx)
		for _, o := range openings {
			for _, server := range o.sshServers() {
				if changed := r.keys.changed(ctx, server); changed != nil {
					return notAbout(about(changed, server.leads), o.id)
				}
			}
		}
	}
	if asked := r.aboutCertificate(ctx, err, openings); asked != nil {
		return r.Clean(asked)
	}
	if over := r.beginAnew(ctx, err, openings); over != nil {
		return r.Clean(over)
	}
	err = r.Clean(mapError(lostFTP(err, openings...), openings...))
	if wire.CodeOf(err) != wire.CodeRemoteAuthFailed {
		return err
	}
	// First, because an attempt that ends between the two has saved its token before.
	mayRenew := slices.ContainsFunc(openings, r.hasOthers)
	switch {
	case slices.ContainsFunc(openings, (*opening).isBehind):
		// The refusal is about the old sign-in. The next use opens a backend with the new one.
		r.retireIf(func(o *opening) bool { return slices.Contains(openings, o) })
		return wire.Errorf(wire.CodeRemoteUnreachable, "%w", reworded{err, "the sign-in of this connection was renewed at the same moment; try again"})
	case mayRenew:
		// Nothing is retired, because then nobody would know of the other one any more.
		return wire.Errorf(wire.CodeRemoteUnreachable, "%w", reworded{err, "an earlier request may still be renewing the sign-in of this connection; try again"})
	}
	return err
}

// readAgain is for a refusal after a connection was opened. What was read for that, such as the file with a key or its
// certificate, or the sign-in of another program, can be another one by now, or after the user has looked. So the next use opens the
// connection again. All others stay, because everything else changes only through the engine, which ends their backends itself. Some
// servers refuse a sign-in when there are too many, and then the connections that a backend has are all that still work.
//
// A certificate comes to its end while it is used, and ssh would go on with the key alone. The next opening tries that too, so nobody
// has to do anything, unless the server has refused a password with it: that is not sent a second time.
func (r *Runtime) readAgain(err error, openings []*opening) error {
	r.retireIf(func(o *opening) bool { return slices.Contains(openings, o) && o.readsKeys() })
	e, _ := errors.AsType[*wire.Error](err)
	isOnTheWay := e != nil && e.Details != nil && e.Details.Connection != "" // a way reads its files anew each time that it signs in
	if strings.Contains(triedAtSSH(err), "publickey") && !triedPassword(err) && !isOnTheWay && slices.ContainsFunc(openings, (*opening).hasCertificate) {
		// Also if the key and the certificate are in the options, so that readsKeys is false.
		r.retireIf(func(o *opening) bool { return slices.Contains(openings, o) && o.hasCertificate() })
		return wire.Errorf(wire.CodeRemoteUnreachable, "%w", reworded{err, "the server does not take the certificate of this connection any more; try again"})
	}
	return err
}

// hasOthers reports whether an earlier backend of a connection with a token is still at work, although nobody waits for it any
// more. It can have used up the refresh token, and saves the new one when the service answers.
func (r *Runtime) hasOthers(o *opening) bool {
	if !o.hasToken() {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	g := r.generations[o.id]
	return g != nil && (len(g.abandoned) > 0 || g.stuck > 0)
}

// Clean makes a wire.Error of an error, without any secret that a server repeats in its text or in its
// question. Use does that with the error that it returns. All others that get to the queue need it too.
func (r *Runtime) Clean(err error) error {
	err = mapError(err)
	var known *wire.Error
	if !errors.As(err, &known) {
		return err
	}
	clean, filter := *known, func(text string) string { return wire.Shorten(r.redactor.String(text)) }
	clean.Message, clean.Details = filter(known.Message), known.Details.Cleaned(filter)
	if clean.Message == known.Message && clean.Details == known.Details {
		return err
	}
	return &clean
}

// lostFTP gives a lost connection to an FTP server its own code. The library says no more about it than
// that the answer has ended.
func lostFTP(err error, openings ...*opening) error {
	if errors.Is(err, io.EOF) && !errors.As(err, new(*wire.Error)) && slices.ContainsFunc(openings, (*opening).isFTP) {
		return wire.Errorf(wire.CodeRemoteUnreachable, "the server has closed the connection: %w", err)
	}
	return err
}

// runJob runs fn as an rclone job, in this goroutine. In a job, fs.Fatal panics instead
// of ending the process, and the job turns the panic into an error. An empty group
// makes a new statistics group, which ends with the job.
func runJob(ctx context.Context, group string, fn func(ctx context.Context) error) error {
	params := rc.Params{}
	if group != "" {
		params["_group"] = group
	}
	_, _, err := jobs.NewJobWithoutOptions(ctx, func(ctx context.Context, _ rc.Params) (rc.Params, error) {
		if group == "" {
			defer forgetStats(ctx)
		}
		return nil, fn(ctx)
	}, params)
	return err
}

// forgetStats removes the statistics group of a job. rclone would keep it, and once there
// are too many it drops the oldest, even one in use, together with the errors that a
// backend has recorded there.
func forgetStats(ctx context.Context) {
	group, _ := accounting.StatsGroupFromContext(ctx)
	_, _ = rc.Calls.Get("core/stats-delete").Fn(ctx, rc.Params{"group": group}) // cannot fail
}

// runNestedJob is runJob for work inside another job, whose statistics it shares.
func runNestedJob(ctx context.Context, fn func(ctx context.Context) error) error {
	group, _ := accounting.StatsGroupFromContext(ctx)
	return runJob(ctx, group, fn)
}

var errNoProgress = wire.Errorf(wire.CodeRemoteTimeout, "the server did not answer in time")

type (
	progressKey struct{}
	patienceKey struct{}
	pauseKey    struct{}
)

// withIdleLimit returns a context that ends with errNoProgress once nobody has called
// progress for the given time.
func withIdleLimit(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	timer := time.AfterFunc(limit, func() { cancel(errNoProgress) })
	ctx = context.WithValue(ctx, progressKey{}, func() { timer.Reset(limit) })
	ctx = context.WithValue(ctx, patienceKey{}, func(extra time.Duration) { timer.Reset(limit + extra) })
	return ctx, func() {
		timer.Stop()
		cancel(nil)
	}
}

// progress starts the time limit of a call again. Work that arrives in parts calls it
// for each part.
func progress(ctx context.Context) {
	if restart, ok := ctx.Value(progressKey{}).(func()); ok {
		restart()
	}
}

// endError says why a context has ended.
func endError(ctx context.Context) error {
	cause := context.Cause(ctx)
	var known *wire.Error
	if errors.As(cause, &known) {
		return known
	}
	return wire.Errorf(wire.CodeRemoteTimeout, "the request ended before the server had answered: %w", cause)
}
