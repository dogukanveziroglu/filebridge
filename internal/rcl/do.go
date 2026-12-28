package rcl

import (
	"context"
	"errors"
	"io"
	"slices"
	"time"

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
	c, err := r.acquire(ctx, id, asked, r.limits.call)
	if err != nil {
		return err
	}
	// An open backend is no progress yet: some open without an answer from the server.
	return r.run(ctx, []*call{c}, func(ctx context.Context) error {
		ctx = c.opening.mark(ctx)
		return askAgain(ctx, c.opening, func() error { return fn(ctx, c.fs) })
	})
}

// run is do for work on acquired backends. It releases them.
func (r *Runtime) run(ctx context.Context, calls []*call, fn func(ctx context.Context) error) error {
	openings := make([]*opening, len(calls))
	for i, c := range calls {
		openings[i] = c.opening
	}
	return r.do(ctx, openings, func(ctx context.Context) error {
		// Not outside of do: fn can still be running when do returns.
		defer func() {
			for _, c := range calls {
				r.release(c, ctx.Err() == nil)
			}
		}()
		answered := func() {
			for _, c := range calls {
				r.answered(c) // first, so that the call has waited for the limit when ctx ends
			}
			progress(ctx)
		}
		return fn(context.WithValue(ctx, progressKey{}, answered))
	})
}

// do is Do for work that uses the backends of openings. With openings, which the caller
// has acquired, it always calls fn.
func (r *Runtime) do(ctx context.Context, openings []*opening, fn func(ctx context.Context) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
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
			if wire.CodeOf(err) == wire.CodeTrustRequired {
				// Until the user has decided, the guard now answers without connecting.
				r.retireIf(func(o *opening) bool { return slices.Contains(openings, o) })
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
		return endError(ctx)
	}
}

// explain is the common error path of all operations. An SSH server whose key has
// changed gives only a plain text error, so after a failed handshake we look at the
// keys of all servers behind the operation. The text of a server can repeat a secret, or be a
// whole web page, and the queue writes errors to its database, so it is filtered here and not
// only in the API.
func (r *Runtime) explain(ctx context.Context, err error, openings ...*opening) error {
	if len(openings) > 0 && isHandshakeError(err) {
		progress(ctx)
		for _, o := range openings {
			for _, server := range o.sshServers() {
				if changed := r.keys.changed(ctx, server); changed != nil {
					return changed
				}
			}
		}
	}
	return r.Clean(lostFTP(err, openings...))
}

// Clean makes a wire.Error of an error, without any secret that a server repeats in its text. Use does
// that with the error that it returns. All others that get to the queue need it too.
func (r *Runtime) Clean(err error) error {
	err = mapError(err)
	var known *wire.Error
	if errors.As(err, &known) {
		if text := wire.Shorten(r.redactor.String(known.Message)); text != known.Message {
			clean := *known
			clean.Message = text
			return &clean
		}
	}
	return err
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
