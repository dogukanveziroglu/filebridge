package volume

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is about what programs that write wait for: the steps of the queue, and the disk of this computer. The kernel lets the computer
// go to sleep only when none of them waits any more, and it locks a folder for whoever deletes, renames or makes something in it.

// diskPatience is how long a program still waits for the disk when the computer goes to sleep, or the engine ends.
const diskPatience = 2 * time.Second

var errBeingSent = wire.Errorf(wire.CodeInUse, "the file is just being sent to the server")

// hurry is for a call during which the kernel locks a file or a folder. All that it waits for has the time of one answer together, because
// others wait behind it.
func hurry(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(ctx, answerLimit, errNoAnswer)
}

// patient are the steps of the queue. They count as something for which a program waits, and what was silent there stays so for a while.
type patient struct {
	Steps
	common *Common
}

// IgnoresCase implements Steps.
func (p *patient) IgnoresCase(ctx context.Context, at wire.Location) (is bool, err error) {
	is = true
	err = p.common.waitsForStep(ctx, func(ctx context.Context) (err error) {
		is, err = p.Steps.IgnoresCase(ctx, at)
		return err
	})
	return is, err
}

// Slash implements Steps.
func (p *patient) Slash(ctx context.Context, at wire.Location) (slash string, err error) {
	err = p.common.waitsForStep(ctx, func(ctx context.Context) (err error) {
		slash, err = p.Steps.Slash(ctx, at)
		return err
	})
	return slash, err
}

// IsLink implements Steps. It is a question like that for a list, and not a step: if the server does not answer it, nobody asks it for that
// folder again for a while, whatever for.
func (p *patient) IsLink(ctx context.Context, at wire.Location, child string) (is bool, err error) {
	c := p.common
	c.mu.Lock()
	err = c.isSilent(at, false)
	c.mu.Unlock()
	if err != nil {
		return false, err
	}
	sent := time.Now()
	err = c.waitsForStep(ctx, func(ctx context.Context) (err error) {
		is, err = p.Steps.IsLink(ctx, at, child)
		return err
	})
	// If the time of the whole call is over, the server can have had only a moment for this question.
	isLate := ctx.Err() != nil && time.Since(sent) < answerLimit/2
	if wire.CodeOf(err) == wire.CodeRemoteTimeout && err != nil && !isLate {
		_, o := c.roomOf(at)
		c.mu.Lock()
		defer c.mu.Unlock()
		c.goesSilent(at, o, err, sent, forAnswer)
	}
	return err == nil && is, err
}

// MakeFolder implements Steps.
func (p *patient) MakeFolder(ctx context.Context, at wire.Location) error {
	return p.common.waitsForStep(ctx, func(ctx context.Context) error { return p.Steps.MakeFolder(ctx, at) }, folderOf(at))
}

// SetMode implements Steps.
func (p *patient) SetMode(ctx context.Context, at wire.Location, kind wire.EntryKind, mode changes.Mode) (now fs.FileMode, err error) {
	err = p.common.waitsForStep(ctx, func(ctx context.Context) (err error) {
		now, err = p.Steps.SetMode(ctx, at, kind, mode)
		return err
	}, folderOf(at))
	return now, err
}

// SetsTimes implements Steps. It is a question like that of IgnoresCase.
func (p *patient) SetsTimes(ctx context.Context, at wire.Location) error {
	return p.common.waitsForStep(ctx, func(ctx context.Context) error { return p.Steps.SetsTimes(ctx, at) })
}

// SetTime implements Steps.
func (p *patient) SetTime(ctx context.Context, at wire.Location, seen wire.Entry, file string, to time.Time) (news changes.News, err error) {
	err = p.common.waitsForStep(ctx, func(ctx context.Context) (err error) {
		news, err = p.Steps.SetTime(ctx, at, seen, file, to)
		return err
	}, folderOf(at))
	return news, err
}

// HasTime implements Steps. It is a question about a step that was silent, and whoever asks for the file right after it goes past that silence too.
func (p *patient) HasTime(ctx context.Context, at wire.Location, seen wire.Entry, file string, to time.Time) (news changes.News, err error) {
	err = p.common.waitsForStep(ctx, func(ctx context.Context) (err error) {
		news, err = p.Steps.HasTime(ctx, at, seen, file, to)
		return err
	})
	return news, err
}

// Trash implements Steps.
func (p *patient) Trash(ctx context.Context, volume string, what changes.Thing) error {
	var folders []wire.Location
	if what.Seen != nil { // otherwise only this computer has it, and nobody asks the server
		folders = append(folders, folderOf(what.At))
	}
	return p.common.waitsForStep(ctx, func(ctx context.Context) error { return p.Steps.Trash(ctx, volume, what) }, folders...)
}

// Move implements Steps.
func (p *patient) Move(ctx context.Context, volume string, what changes.Thing, to wire.Location) error {
	return p.common.waitsForStep(ctx, func(ctx context.Context) error { return p.Steps.Move(ctx, volume, what, to) }, folderOf(what.At), folderOf(to))
}

// Stop implements Steps.
func (p *patient) Stop(ctx context.Context, change int64) error {
	c := p.common
	var folders []wire.Location
	c.mu.Lock()
	if e := c.writes.edits[change]; e != nil {
		folders = append(folders, folderOf(e.row.At))
	}
	c.mu.Unlock()
	err := c.waitsForStep(ctx, func(ctx context.Context) error { return p.Steps.Stop(ctx, change) }, folders...)
	if errors.Is(err, errNoAnswer) { // the time of the whole call is over, and nothing has happened
		return errBeingSent
	}
	return err
}

// waitsForStep makes a step that works in some folders. If one of them was silent a moment ago, nobody waits for it again: the kernel lets
// one program after the other into a folder, so the last of five deletions would wait for two minutes, and everybody else with it.
func (c *Common) waitsForStep(ctx context.Context, step func(ctx context.Context) error, folders ...wire.Location) error {
	c.mu.Lock()
	err := c.refusal
	for _, at := range folders {
		err = cmp.Or(err, c.isSilent(at, true))
	}
	if err != nil {
		c.mu.Unlock()
		return err
	}
	c.programs++
	refused := c.refused
	c.mu.Unlock()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	go func() {
		select {
		case <-refused:
			cancel(c.whyRefused())
		case <-ctx.Done():
		}
	}()
	sent := time.Now()
	err = step(ctx)
	if err != nil && ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		err = context.Cause(ctx)
	}
	isSilent := err != nil && (wire.CodeOf(err) == wire.CodeRemoteTimeout || time.Since(sent) >= answerLimit)
	outages := make([]*outage, len(folders))
	for i, at := range folders {
		if isSilent {
			_, outages[i] = c.roomOf(at)
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hasGone()
	for i, at := range folders {
		if isSilent {
			c.goesSilent(at, outages[i], err, sent, forStep)
		} else if is := c.silent[at]; err == nil && is != nil && is.isForSteps {
			delete(c.silent, at)
		}
	}
	return err
}

// whyRefused returns why nobody may wait. If the computer is awake again, that was the reason.
func (c *Common) whyRefused() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return cmp.Or(c.refusal, error(errAsleep))
}

// waitsForDisk does something that can take as long as the disk needs for a large file. If the program cannot wait any more, it gets an
// error, and the work goes on without it.
func (c *Common) waitsForDisk(do func() error) error {
	c.mu.Lock()
	refused, counts := c.refused, c.refusal == nil // whoever comes later cannot hold up the sleep: he has only a moment
	if counts {
		c.programs++
	}
	c.mu.Unlock()
	defer func() {
		if counts {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.hasGone()
		}
	}()
	ended := make(chan error, 1)
	go func() { ended <- do() }()
	select {
	case err := <-ended:
		return err
	case <-refused:
	}
	timer := time.NewTimer(diskPatience)
	defer timer.Stop()
	select {
	case err := <-ended:
		return err
	case <-timer.C:
		return c.whyRefused()
	}
}
