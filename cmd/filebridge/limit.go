package main

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (a *app) limitCommand() *cobra.Command {
	var up, down string
	c := &cobra.Command{
		Use:   "limit",
		Short: "Show or change the limits for the speed",
		Long: `Show the limits for the speed, or change them. They hold for everything that filebridge sends to
servers and gets from them, all of it together: copies, files that programs read and save in the
folders of "filebridge mount", and copies that are read back to prove them. They hold at once, also
for what is on its way, and after a restart.

--up is for what leaves this computer, and --down for what comes. A speed is a number with k, M or G
for one second, such as 500k or 2M, or the word none. The lowest one is 10k for --up and 50k for --down.

"filebridge limit add" gives some hours of the day limits of their own. "filebridge limit off" turns all
of them off, for a while or until "filebridge limit on".

A copy within this computer has no limit, and neither has what a server does by itself. Lists, sign-ins
and other questions do not wait. A file that a program opens goes before the copies, and gets most of
the speed as long as both want something. What goes from one server to another comes through this
computer, so it counts for both limits. One transfer can have a limit of its own: "filebridge transfers
limit".`,
		Example: `  filebridge limit --up 2M
  filebridge limit --up none --down none
  filebridge limit add --up 2M --from 08:00 --to 23:00
  filebridge limit off --for 1h`,
		Args: usage(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			var is wire.Speed
			if !cmd.Flags().Changed("up") && !cmd.Flags().Changed("down") {
				return a.speed(cmd, http.MethodGet, "", nil, &is)
			}
			limits, err := a.limits(cmd)
			if err == nil {
				err = errors.Join(changeSpeed(cmd, "up", up, &limits.Up), changeSpeed(cmd, "down", down, &limits.Down))
			}
			if err != nil {
				return err
			}
			return a.speed(cmd, http.MethodPut, "", limits, &is)
		},
	}
	c.Flags().StringVar(&up, "up", "", "the limit for what leaves this computer, a `speed` or none")
	c.Flags().StringVar(&down, "down", "", "the limit for what comes, a `speed` or none")
	c.AddCommand(a.limitAddCommand(), a.limitRmCommand(), a.limitOffCommand(), &cobra.Command{
		Use:   "on",
		Short: "Turn the limits on again",
		Args:  usage(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.speed(cmd, http.MethodPost, "/on", nil, new(wire.Speed))
		},
	})
	return c
}

func (a *app) limitAddCommand() *cobra.Command {
	var up, down, from, to, days string
	c := &cobra.Command{
		Use:   "add",
		Short: "Give some hours of the day limits of their own",
		Long: `Give some hours of the day limits of their own. In these hours they take the place of the limits that
"filebridge limit --up" and "--down" set, both of them: if you give only --up, there is no limit for
what comes in these hours. If two times are about the same hour, the first one in the list counts.

The clock of this computer decides. If --to is not later than --from, it is on the next day, and --days
says on which days it begins: "--days fri --from 22:00 --to 06:00" ends on Saturday. The days are mon,
tue, wed, thu, fri, sat and sun, with a comma between them, or a range such as mon-fri. Without --days
it is every day.`,
		Example: `  filebridge limit add --up 2M --from 08:00 --to 23:00
  filebridge limit add --down 5M --from 09:00 --to 17:30 --days mon-fri`,
		Args: usage(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if from == "" || to == "" {
				return usageError{errors.New("--from and --to are missing")}
			}
			if up == "" && down == "" {
				return usageError{errors.New("--up or --down is missing")}
			}
			limits, err := a.limits(cmd)
			if err != nil {
				return err
			}
			one := wire.SpeedTime{From: from, To: to}
			if one.Days, err = parseDays(days); err == nil {
				err = errors.Join(changeSpeed(cmd, "up", up, &one.Up), changeSpeed(cmd, "down", down, &one.Down))
			}
			if err != nil {
				return err
			}
			limits.Times = append(limits.Times, one)
			return a.speed(cmd, http.MethodPut, "", limits, new(wire.Speed))
		},
	}
	c.Flags().StringVar(&up, "up", "", "the limit for what leaves this computer, a `speed` or none")
	c.Flags().StringVar(&down, "down", "", "the limit for what comes, a `speed` or none")
	c.Flags().StringVar(&from, "from", "", "when it begins, a `time` such as 08:00")
	c.Flags().StringVar(&to, "to", "", "when it ends, a `time` such as 23:00")
	c.Flags().StringVar(&days, "days", "", "only on these `days`, such as mon-fri or sat,sun")
	return c
}

func (a *app) limitRmCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "rm NUMBER",
		Short: "Take one of these times off the list",
		Args:  usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			limits, err := a.limits(cmd)
			if err != nil {
				return err
			}
			n, err := strconv.Atoi(args[0])
			if err != nil || n < 1 || n > len(limits.Times) {
				return usageError{fmt.Errorf("there is no time with the number %s; \"filebridge limit\" shows them", args[0])}
			}
			limits.Times = slices.Delete(limits.Times, n-1, n)
			return a.speed(cmd, http.MethodPut, "", limits, new(wire.Speed))
		},
	}
}

func (a *app) limitOffCommand() *cobra.Command {
	var length time.Duration
	c := &cobra.Command{
		Use:   "off",
		Short: "Turn all limits off, for a while or until they are turned on again",
		Args:  usage(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Flags().Changed("for") && length < time.Second {
				return usageError{errors.New("--for needs a time such as 30m or 1h")}
			}
			return a.speed(cmd, http.MethodPost, "/off", wire.SpeedOff{Seconds: int64(length / time.Second)}, new(wire.Speed))
		},
	}
	c.Flags().DurationVar(&length, "for", 0, "turn them on again by itself after this `time`, such as 1h")
	return c
}

func (a *app) transfersLimitCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "limit ID SPEED",
		Short: "Give one transfer a limit for its speed, also while it runs",
		Long: `Give one transfer a limit for its speed, also while it runs, for example 500k or 2M, or none. It holds
for all files of the transfer together, for what it reads and for what it sends, and beside the limits
for everything, which "filebridge limit" sets. The lowest one is 10k.`,
		Args: usage(cobra.ExactArgs(2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			limit, err := parseSpeed(args[1])
			if err != nil {
				return usageError{err}
			}
			var t wire.Transfer
			if err := a.show(cmd.Context(), http.MethodPut, transferPath(args[0], "/speed"), wire.TransferSpeed{Limit: limit}, &t); err != nil || a.json {
				return err
			}
			say(a.out, "%s: %s\n", t.ID, describeTransfer(t))
			return nil
		},
	}
}

// limits returns what is set now, to change something of it.
func (a *app) limits(cmd *cobra.Command) (wire.SpeedLimits, error) {
	var is wire.Speed
	_, err := a.call(cmd.Context(), http.MethodGet, "/v1/speed", nil, &is)
	return is.SpeedLimits, err
}

func (a *app) speed(cmd *cobra.Command, method, path string, body any, is *wire.Speed) error {
	if err := a.show(cmd.Context(), method, "/v1/speed"+path, body, is); err != nil || a.json {
		return err
	}
	if len(is.Times) == 0 {
		say(a.out, "Speed: %s\n", describeLimits(is.Up, is.Down))
	} else {
		if !is.Off {
			say(a.out, "Speed now: %s\n", describeLimits(is.Now.Up, is.Now.Down))
		}
		say(a.out, "Limits for some hours; the first one that fits counts:\n")
		for i, t := range is.Times {
			say(a.out, "  %d. %s, %s to %s: %s\n", i+1, describeDays(t.Days), t.From, t.To, describeLimits(t.Up, t.Down))
		}
		say(a.out, "  At all other times: %s\n", describeLimits(is.Up, is.Down))
	}
	switch {
	case is.Off && is.Until != nil:
		say(a.out, "All limits are off until %s. Turn them on with: %s\n", is.Until.Local().Format(timeFormat), a.command("limit", "on"))
	case is.Off:
		say(a.out, "All limits are off. Turn them on with: %s\n", a.command("limit", "on"))
	case is.Changes != nil:
		say(a.out, "The limits change at %s.\n", is.Changes.Local().Format(timeFormat))
	}
	return nil
}

// describeLimits says "at most 2 MB/s up, no limit down".
func describeLimits(up, down int64) string {
	switch {
	case up == 0 && down == 0:
		return "no limit"
	case up == 0:
		return "no limit up, at most " + formatSpeed(down) + " down"
	case down == 0:
		return "at most " + formatSpeed(up) + " up, no limit down"
	}
	return "at most " + formatSpeed(up) + " up and " + formatSpeed(down) + " down"
}

// formatSpeed writes a limit as somebody types it, in units of 1000, as providers do for a line.
func formatSpeed(limit int64) string {
	value, unit := float64(limit), "B"
	for _, larger := range []string{"kB", "MB", "GB"} {
		if value < 1000 {
			break
		}
		value, unit = value/1000, larger
	}
	return strconv.FormatFloat(math.Round(value*100)/100, 'f', -1, 64) + " " + unit + "/s"
}

// parseSpeed reads "2M", "500 kB/s" and "none".
func parseSpeed(text string) (int64, error) {
	typed := strings.ToLower(strings.TrimSpace(text))
	if typed == "none" || typed == "0" {
		return 0, nil
	}
	typed = strings.TrimSuffix(strings.TrimSuffix(typed, "/s"), "b")
	factor := 0.0
	for unit, size := range map[string]float64{"k": 1e3, "m": 1e6, "g": 1e9, "ki": 1 << 10, "mi": 1 << 20, "gi": 1 << 30} {
		if number, found := strings.CutSuffix(typed, unit); found && factor == 0 {
			typed, factor = strings.TrimSpace(number), size
		}
	}
	value, err := strconv.ParseFloat(typed, 64)
	if err != nil || factor == 0 || value*factor < 1 || value*factor > 1e15 || math.IsNaN(value) {
		return 0, fmt.Errorf("%q is no speed; write a number with k, M or G for one second, such as 500k or 2M, or none", text)
	}
	return int64(value * factor), nil
}

// changeSpeed reads a flag, if it is there.
func changeSpeed(cmd *cobra.Command, flag, text string, limit *int64) (err error) {
	if !cmd.Flags().Changed(flag) {
		return nil
	}
	if *limit, err = parseSpeed(text); err != nil {
		return usageError{fmt.Errorf("--%s: %w", flag, err)}
	}
	return nil
}

var weekDays = []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}

// parseDays reads "mon-fri" and "sat,sun".
func parseDays(text string) (days []string, err error) {
	if text == "" {
		return nil, nil
	}
	for part := range strings.SplitSeq(strings.ToLower(text), ",") {
		first, last, isRange := strings.Cut(strings.TrimSpace(part), "-")
		if !isRange {
			last = first
		}
		from, to := slices.Index(weekDays, first), slices.Index(weekDays, last)
		if from < 0 || to < 0 {
			return nil, usageError{fmt.Errorf("%q is no day; the days are mon, tue, wed, thu, fri, sat and sun, and mon-fri is all from one to the other", part)}
		}
		for i := from; ; i = (i + 1) % 7 { // sat-mon goes over the end of the week
			days = append(days, weekDays[i])
			if i == to {
				break
			}
		}
	}
	return days, nil
}

func describeDays(days []string) string {
	if len(days) == 0 || len(days) == 7 {
		return "every day"
	}
	return strings.Join(days, ", ")
}
