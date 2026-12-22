package rcl

import (
	"context"
	"errors"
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
// of an API call.
func (r *Runtime) use(ctx context.Context, id string, fn func(ctx context.Context, f fs.Fs) error) error {
	asked := time.Now()
	ctx, cancel := withIdleLimit(ctx, r.limits.call)
	defer cancel()
	c, err := r.acquire(ctx, id, asked)
	if err != nil {
		return err
	}
	// An open backend is no progress yet: some open without an answer from the server.
	return r.do(ctx, c.opening, func(ctx context.Context) error {
		// Not outside of do: fn can still be running when do returns.
		defer func() { r.release(c, ctx.Err() == nil) }()
		answered := func() {
			r.answered(c) // first, so that the call has waited for the limit when ctx ends
			progress(ctx)
		}
		return fn(context.WithValue(ctx, progressKey{}, answered), c.fs)
	})
}

type openingKey struct{}

// do is Do for work that uses the backends of an opening. With an opening, which the
// caller has acquired, it always calls fn.
func (r *Runtime) do(ctx context.Context, o *opening, fn func(ctx context.Context) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	if o != nil {
		ctx = context.WithValue(ctx, openingKey{}, o)
	}
	unhook := context.AfterFunc(r.running, func() { cancel(context.Cause(r.running)) })
	defer unhook()

	r.mu.Lock()
	if r.closed && o == nil {
		r.mu.Unlock()
		return errStopping
	}
	done := make(chan error, 1)
	r.work.Go(func() {
		err := runJob(ctx, "", fn)
		if err != nil && ctx.Err() == nil {
			// Here and not below, because it can wait for a server.
			err = r.explain(ctx, err, o)
			if wire.CodeOf(err) == wire.CodeTrustRequired {
				// Until the user has decided, the guard now answers without connecting.
				r.retireIf(func(other *opening) bool { return other == o })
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
// keys of all servers behind the operation.
func (r *Runtime) explain(ctx context.Context, err error, o *opening) error {
	if o != nil && isHandshakeError(err) {
		progress(ctx)
		for _, server := range o.sshServers() {
			if changed := r.keys.changed(ctx, server); changed != nil {
				return changed
			}
		}
	}
	return mapError(err)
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

type progressKey struct{}

// withIdleLimit returns a context that ends with errNoProgress once nobody has called
// progress for the given time.
func withIdleLimit(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	timer := time.AfterFunc(limit, func() { cancel(errNoProgress) })
	ctx = context.WithValue(ctx, progressKey{}, func() { timer.Reset(limit) })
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
