package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// waiting says how long a command waits for the end of what it has begun. Without a limit it waits until then, also for days: whoever sits
// there sees why. A script would never say that its backup is missing.
type waiting struct {
	detach bool
	text   string // of --give-up-after
	limit  time.Duration
	words  string // the limit for people, such as "2 hours"
}

// aboutWaitingInAPause is for the help of each command that waits for its transfer.
const aboutWaitingInAPause = `While everything is paused ("filebridge pause"), the command ends at once with the exit code 6, and what it
has begun goes on by itself after the pause.`

// waitFlags adds the options that say how long a command waits.
func waitFlags(c *cobra.Command, w *waiting) {
	c.Flags().BoolVar(&w.detach, "detach", false, "do not wait for the end of the transfer")
	then := "the transfer is paused then"
	if c.Name() == "empty" || c.Name() == "delete" { // see app.cancel
		then = "what is still there then stays in the trash"
	}
	giveUpAfterFlag(c, w, then)
}

// giveUpAfterFlag adds --give-up-after alone. then says what becomes of the work.
func giveUpAfterFlag(c *cobra.Command, w *waiting, then string) {
	c.Flags().StringVar(&w.text, "give-up-after", "", "wait no longer than this `time`, such as 30m, 2h or 1d; "+then+", and the exit code is 5")
	c.PreRunE = func(cmd *cobra.Command, _ []string) (err error) {
		if !cmd.Flags().Changed("give-up-after") {
			return nil
		}
		if w.detach {
			return usageError{errors.New("with --detach, the command does not wait at all, so it cannot have --give-up-after too")}
		}
		w.limit, w.words, err = parseSpan("give-up-after", w.text, "smhd", "s, m, h or d, such as 30m or 2h")
		return err
	}
}

// within returns a context that ends when the time of a command is over. That begins with the command, and not with the transfer: a script
// that has to end by then does not care what has taken so long.
func (a *app) within(ctx context.Context, w waiting) (context.Context, context.CancelFunc) {
	if w.limit == 0 {
		return ctx, func() {}
	}
	return context.WithDeadline(ctx, a.began.Add(w.limit))
}

// isOver reports whether the time of a command is over, and nobody has pressed Ctrl+C.
func isOver(ctx, limited context.Context) bool {
	return ctx.Err() == nil && errors.Is(limited.Err(), context.DeadlineExceeded)
}

// gaveUp is the last word about a transfer for which the time was too short. t is how it was at that moment.
func (w waiting) gaveUp(t wire.Transfer) error {
	what := "was "
	if t.State == wire.TransferActive && t.Bytes.Total > 0 && t.Scanned && copiesFiles(t) { // it begins with a percentage
		what = "was at "
	}
	return endedError{fmt.Sprintf("gave up after %s; the transfer %s%s", w.words, what, describeTransfer(t)), exitGaveUp}
}

// inTime runs all of a command that compares two folders within its time. goWith has its own words for a run that has begun.
func (a *app) inTime(whole context.Context, w waiting, do func(ctx context.Context) error) error {
	ctx, end := a.within(whole, w)
	defer end()
	err := do(ctx)
	_, isAnswer := errors.AsType[*wire.Error](err)
	_, isEnd := errors.AsType[endedError](err)
	if err != nil && !isAnswer && !isEnd && isOver(whole, ctx) {
		return endedError{"gave up after " + w.words + ", because the engine has not answered", exitGaveUp}
	}
	return err
}

// gaveUpRun is gaveUp for the run of a comparison.
func (w waiting) gaveUpRun(r wire.Run) error {
	what := "the run was " + describeRun(r, time.Now())
	if r.State == wire.RunLooking && r.Reason == nil {
		what = "the two folders were still being read"
	}
	return endedError{fmt.Sprintf("gave up after %s; %s", w.words, what), exitGaveUp}
}

// spans are the units in which people write how long something is.
var spans = map[byte]struct {
	unit time.Duration
	name string
}{
	's': {time.Second, "second"}, 'm': {time.Minute, "minute"}, 'h': {time.Hour, "hour"}, 'd': {24 * time.Hour, "day"}, 'w': {7 * 24 * time.Hour, "week"},
}

// parseSpan reads a time such as 30m, with one of the letters in units. It also returns it in words.
func parseSpan(flag, text, units, such string) (length time.Duration, words string, err error) {
	number := strings.TrimRight(text, units)
	n, err := strconv.ParseUint(number, 10, 63)
	if err != nil || n == 0 || len(text) != len(number)+1 || n > uint64(math.MaxInt64/spans[text[len(number)]].unit) {
		return 0, "", usageError{fmt.Errorf("--%s needs a whole number with %s, and not %q", flag, such, text)}
	}
	span := spans[text[len(number)]]
	return time.Duration(n) * span.unit, count(int64(n), span.name, span.name+"s"), nil
}
