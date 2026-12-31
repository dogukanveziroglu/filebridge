package main

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const aboutPause = `Copies, moves, deletions and comparisons wait, also new ones, and what programs save in mounted folders
stays on this computer until then. Nothing is lost and nothing counts as failed: a half file goes on
where it was. What was paused by itself before stays paused.

Not everything stands still. Programs can still open files in mounted folders, and that comes over the
line: to keep it free, unmount them. What programs rename and delete there happens at once at the server.
Lists and downloads that somebody asks for go on too.`

func (a *app) pauseCommand() *cobra.Command {
	var length time.Duration
	var until string
	c := &cobra.Command{
		Use:   "pause",
		Short: "Make everything wait, for a while or until \"filebridge resume\"",
		Long: `Make everything wait: until "filebridge resume", for a while, or until a time of the day.

` + aboutPause + `

It lasts over a restart of the engine and of the computer. A command that waits for its transfer or its
comparison, such as "filebridge cp" in a script, ends then with the exit code 6, and its work goes on by
itself after the pause. A second pause gives the first one another end. "filebridge status" says whether
everything is paused.`,
		Example: `  filebridge pause
  filebridge pause --for 1h
  filebridge pause --until 08:00`,
		Args: usage(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Flags().Changed("until") && until == "" { // a variable that a script has not set, and nobody would end that pause
				return usageError{errors.New("--until needs a time of the day such as 08:00")}
			}
			if cmd.Flags().Changed("for") && until != "" {
				return usageError{errors.New("--for and --until do not go together")}
			}
			if cmd.Flags().Changed("for") && length < time.Second {
				return usageError{errors.New("--for needs a time such as 30m or 1h")}
			}
			var is wire.Pause
			if err := a.show(cmd.Context(), http.MethodPost, "/v1/pause", wire.NewPause{Seconds: int64(length / time.Second), Until: until}, &is); err != nil || a.json {
				return err
			}
			say(a.out, "Everything is paused%s. Go on with: %s\n", untilWhen(is), a.command("resume"))
			if here := a.onlyHere(cmd.Context(), nil); here != "" {
				say(a.out, "Not sent yet: %s\n", here)
			}
			return nil
		},
	}
	c.Flags().DurationVar(&length, "for", 0, "go on by itself after this `time`, such as 1h; at most 7 days")
	c.Flags().StringVar(&until, "until", "", "go on by itself at this `time` of the day, such as 08:00")
	return c
}

func (a *app) resumeCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "resume",
		Short: "Go on after \"filebridge pause\"",
		Long: `End the pause for everything that "filebridge pause", the screens or the icon have begun. What was paused by
itself, with "filebridge transfers pause" or "filebridge runs pause", stays paused.`,
		Args: usage(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			var is wire.Pause
			if err := a.show(cmd.Context(), http.MethodDelete, "/v1/pause", nil, &is); err != nil || a.json {
				return err
			}
			say(a.out, "Everything goes on.\n")
			return nil
		},
	}
}

// untilWhen says when a pause ends by itself, with a space in front, or nothing.
func untilWhen(is wire.Pause) string {
	if is.Until == nil {
		return ""
	}
	end := is.Until.Local()
	if now := time.Now(); end.YearDay() == now.YearDay() && end.Year() == now.Year() {
		return " until " + end.Format("15:04")
	}
	return " until " + end.Format(timeFormat)
}

// allIsPaused is the error of a command whose work waits because everything is paused, or nil if that has just ended. The work stays where it is, so the
// command does not wait with it: in a script, nobody would hear of a pause that somebody has forgotten.
func (a *app) allIsPaused(ctx context.Context, what string) error {
	var is wire.Pause
	if _, err := a.call(ctx, http.MethodGet, "/v1/pause", nil, &is); err != nil {
		return err
	}
	if !is.Paused {
		return nil
	}
	return endedError{"everything is paused" + untilWhen(is) + ", so " + what + " waits", exitPaused}
}

// isAllPaused reports whether an error is one of allIsPaused.
func isAllPaused(err error) bool {
	e, ok := errors.AsType[endedError](err)
	return ok && e.code == exitPaused
}
