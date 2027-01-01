package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/dogukanveziroglu/filebridge/internal/units"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has the commands that go through all folders below a place. See docs/design/browser.md, section 3, "Search and size".

func (a *app) findCommand() *cobra.Command {
	var files, folders, long, yes bool
	var larger, newer string
	c := &cobra.Command{
		Use:   "find PATH [TEXT]",
		Short: "Look for files and folders in all folders below a place",
		Long: `Print the path of every file and folder below PATH whose name has TEXT in it. With * or ? in it, TEXT
has to fit the whole name: * stands for any characters, and ? for one. Case and accents do not matter. Without
TEXT, everything is listed. PATH is written as for "filebridge cp".

Links are not followed on this computer, and what is in a trash of filebridge is left out. A server
that shows no sizes or times in its lists has nothing that fits --larger or --newer. In a bucket, --newer
is about when a file was stored there, and folders have no time: use it with --files.

An object store can charge for each folder that is read. After 10,000 requests, you are asked whether
to go on. Without a terminal, or with --json, the search ends there, unless --yes has answered that.

The exit code is 1 if there can be more than what was printed, for example because a folder could not
be read. That is always so for FTP servers and web pages, which do not tell everything. With --json, the
answers of the engine follow each other, one in a line, each with up to 500 hits.`,
		Example: `  filebridge find c_abcdefghijkl:photos istanbul
  filebridge find c_abcdefghijkl: "*.iso" --larger 1G
  filebridge find ~/Documents --files --newer 2026-12-01 --long`,
		Args: usage(cobra.RangeArgs(1, 2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			at, err := a.parseTarget(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			what := wire.Find{Hidden: true}
			if len(args) > 1 {
				if args[1] == "" {
					return usageError{errors.New("the text is empty; leave it out to list everything")}
				}
				if what.Name = args[1]; checkUTF8(what.Name) != nil {
					return checkUTF8(what.Name)
				}
			}
			switch {
			case files && folders:
				return usageError{errors.New("use either --files or --folders; without them, both are found")}
			case files:
				what.Kind = wire.File
			case folders:
				what.Kind = wire.Folder
			}
			if cmd.Flags().Changed("larger") { // also an empty one, from a variable that is not set
				if what.Larger, err = parseSize(larger); err != nil {
					return err
				}
			}
			if cmd.Flags().Changed("newer") {
				if what.After, err = parseDay(newer); err != nil {
					return err
				}
			}
			a.about = at.Connection
			signal.Ignore(syscall.SIGPIPE) // or the engine would go on for minutes after "| head"
			defer signal.Reset(syscall.SIGPIPE)
			w, err := a.walk(cmd.Context(), wire.NewWalk{At: []wire.Location{at}, Find: &what}, yes, func(answer []byte, w wire.Walk) error {
				return a.printHits(answer, w, long)
			})
			if errors.Is(err, syscall.EPIPE) {
				return errors.New("nobody reads the list any more, so the search was stopped")
			}
			if err != nil {
				return err
			}
			if missing := notWhole(w); len(missing) > 0 {
				a.warn(missing)
				return errors.New("there can be more than what was found")
			}
			return nil
		},
	}
	c.Flags().BoolVar(&files, "files", false, "only files")
	c.Flags().BoolVar(&folders, "folders", false, "only folders")
	c.Flags().StringVar(&larger, "larger", "", "only files with more than this `size`, such as 10M; a K is 1024 bytes here, as in find and ls")
	c.Flags().StringVar(&newer, "newer", "", "only what was changed on this `day` or later, such as 2026-12-01")
	c.Flags().BoolVar(&long, "long", false, "also print the size and the time of the last change")
	yesFlag(c, &yes)
	return c
}

func (a *app) sizeCommand() *cobra.Command {
	var yes bool
	c := &cobra.Command{
		Use:   "size PATH...",
		Short: "Add up how much is in folders",
		Long: `Print how much is in some folders and files, with all folders below them, added up in one line. Paths
are written as for "filebridge cp".

On this computer that is the size of the content, and not the room on the disk. Links are not followed
there, and what is in a trash of filebridge is left out, except for those that you name. On a server,
links look like what they lead to, so a file can count twice. A folder that looks like one above it can be a
link that leads back. If the server cannot tell, it is not read, and named.

An object store can charge for each folder that is read. After 10,000 requests, you are asked whether
to go on. Without a terminal, or with --json, the counting ends there, unless --yes has answered that.

The exit code is 1 if it can be more, and then the line begins with "At least". That is always so for FTP
servers and web pages, which do not tell everything.`,
		Example: "  filebridge size c_abcdefghijkl:photos",
		Args:    usage(cobra.MinimumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			n := wire.NewWalk{Count: true}
			for _, arg := range args {
				at, err := a.parseTarget(cmd.Context(), arg)
				if err != nil {
					return err
				}
				n.At = append(n.At, at)
			}
			if len(args) == 1 {
				a.about = n.At[0].Connection
			}
			var last []byte
			w, err := a.walk(cmd.Context(), n, yes, func(answer []byte, _ wire.Walk) error {
				last = answer
				return nil
			})
			if cmd.Context().Err() != nil {
				return err
			}
			missing := notWhole(w)
			if w.Unsized > 0 {
				missing = append(missing, "The server does not show the size of "+countLarge(w.Unsized, "file", "files")+", such as documents of Google")
			}
			if a.json && err == nil {
				if _, err := fmt.Fprintf(a.out, "%s\n", last); err != nil {
					return err
				}
			} else if !a.json && (err == nil && w.Unread == 0 || w.Files+w.Folders > 0) { // or not even the first folder was read
				least := ""
				if err != nil || len(missing) > 0 {
					least = "At least "
				}
				if _, err := fmt.Fprintf(a.out, "%s%s in %s and %s\n", least, units.Size(w.Bytes), countLarge(w.Files, "file", "files"), countLarge(w.Folders, "folder", "folders")); err != nil {
					return err
				}
			}
			if err == nil && len(missing) > 0 {
				a.warn(missing)
				err = errors.New("it can be more than what was counted")
			}
			return err
		},
	}
	yesFlag(c, &yes)
	return c
}

// walkPause is the longest time between two questions about a walk, and stayPause how often the engine hears that somebody still waits for
// it, whatever else this program does. countPause is after how long somebody who sees nothing reads that it counts. Tests use less.
var walkPause, stayPause, countPause = 500 * time.Millisecond, time.Minute, time.Second

// fullPage is how many hits an answer has at most.
const fullPage = 500

// walk begins a walk and follows it to its end. show gets each answer that has something new for the user, and the last one. The engine keeps
// what was found until somebody asks for more, so show can take its time.
func (a *app) walk(ctx context.Context, n wire.NewWalk, yes bool, show func(answer []byte, w wire.Walk) error) (wire.Walk, error) {
	var w wire.Walk
	starting, cancel := outlive(ctx) // or a walk could have begun of which nobody knows the id to end it
	_, err := a.call(starting, http.MethodPost, "/v1/walks", n, &w)
	if cancel(); err != nil {
		return w, err
	}
	id := w.ID
	var cursor atomic.Value // the one that was sent last
	cursor.Store("")
	path := func() string { return walkPath(id, "?"+url.Values{"cursor": {cursor.Load().(string)}}.Encode()) }
	stays, leave := context.WithCancel(ctx)
	var staying sync.WaitGroup
	staying.Go(func() {
		for stays.Err() == nil {
			select {
			case <-stays.Done():
			case <-time.After(stayPause):
				_, _ = a.call(stays, http.MethodGet, path(), nil, nil)
			}
		}
	})
	defer func() { leave(); staying.Wait() }()
	defer func() { // it can still be at work, and nobody would hear of it
		longer, cancel := outlive(ctx)
		defer cancel()
		_, _ = a.call(longer, http.MethodDelete, walkPath(id, ""), nil, nil)
	}()
	named, waited, pause := 0, "", walkPause/10
	began, saysMore := time.Now(), n.Count && !a.json
	err = a.withTrust(ctx, func() error {
		for {
			w = wire.Walk{}
			answer, err := a.call(ctx, http.MethodGet, path(), nil, &w)
			if err != nil {
				return err
			}
			hasEnded := (w.State == wire.WalkDone || w.State == wire.WalkStopped) && w.Next == nil
			if len(w.Hits) > 0 || hasEnded {
				if err := show(answer, w); err != nil {
					return err
				}
			}
			for ; !a.json && named < len(w.Problems); named++ {
				p := w.Problems[named]
				say(a.errOut, "Not read: %s: %s\n", printPlace(p.Location), p.Error.Message)
			}
			if w.Next != nil {
				cursor.Store(*w.Next)
			}
			switch {
			case hasEnded:
				return nil
			case len(w.Hits) > 0: // the rest can wait until all of them are printed
				pause = walkPause / 10
			case w.State == wire.WalkWorking && saysMore && time.Since(began) >= countPause:
				saysMore = false
				if f, ok := a.errOut.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
					say(f, "Counting ...\n")
				}
			case w.State == wire.WalkAsks:
				if err := a.mayCost(ctx, w, yes); err != nil {
					return err
				}
				if _, err := a.call(ctx, http.MethodPost, walkPath(id, "/go_on"), nil, nil); err != nil {
					return err
				}
			case w.State == wire.WalkWaiting && w.Reason != nil:
				if code := w.Reason.Code; code != wire.CodeInUse && !code.Retryable() { // only the user can do something about it
					return w.Reason.AsError()
				}
				if waited != w.Reason.Message && !a.json {
					waited = w.Reason.Message
					say(a.errOut, "Waiting: %s\n", waited)
				}
			}
			if w.State == wire.WalkStopped || w.State == wire.WalkDone || len(w.Hits) >= fullPage {
				continue // there is more already
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(pause):
			}
			pause = min(2*pause, walkPause)
		}
	})
	return w, err
}

func walkPath(id, rest string) string { return "/v1/walks/" + url.PathEscape(id) + rest }

// mayCost asks whether a walk may send more requests to a service that can charge for them.
func (a *app) mayCost(ctx context.Context, w wire.Walk, yes bool) error {
	sent := "This has sent " + countLarge(w.Requests, "request", "requests") + ", and the service may charge for them."
	switch {
	case yes:
		return nil
	case a.json || !term.IsTerminal(int(a.in.Fd())):
		return fmt.Errorf("%s It ends here; to go on without a question, use --yes", sent)
	}
	say(a.errOut, "%s Go on? [y/N] ", sent)
	reply, err := a.readLine(ctx)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	switch strings.ToLower(strings.TrimSpace(reply)) {
	case "y", "yes":
		return nil
	}
	return fmt.Errorf("stopped after %s, so there can be more", countLarge(w.Requests, "request", "requests"))
}

// notWhole says why there can be more than what a walk has found.
func notWhole(w wire.Walk) (reasons []string) {
	switch {
	case w.State != wire.WalkStopped || w.Reason == nil:
	case w.Reason.Code == wire.CodeChanged:
		reasons = append(reasons, w.Reason.Message)
	default:
		reasons = append(reasons, "The server was away for too long: "+w.Reason.Message)
	}
	if w.Unread > 0 {
		reasons = append(reasons, countLarge(w.Unread, "folder was not read, or not wholly", "folders were not read, or not wholly"))
	}
	if w.Unknown > 0 {
		reasons = append(reasons, "The server does not show the size or the time of "+countLarge(w.Unknown, "file or folder", "files and folders")+", so nobody knows whether they fit")
	}
	if !w.IsProven {
		reasons = append(reasons, "This server never says whether a list is complete")
	}
	return reasons
}

// printHits prints what was found, one in a line.
func (a *app) printHits(answer []byte, w wire.Walk, long bool) error {
	if a.json {
		_, err := fmt.Fprintf(a.out, "%s\n", answer)
		return err
	}
	if long {
		entries := make([]wire.Entry, len(w.Hits))
		for i, hit := range w.Hits {
			entries[i] = hit.Entry
			entries[i].Name = placeOfHit(hit)
		}
		return a.printEntries(entries)
	}
	out := bufio.NewWriter(a.out)
	for _, hit := range w.Hits {
		fmt.Fprintln(out, escape(placeOfHit(hit)))
	}
	return out.Flush()
}

func placeOfHit(hit wire.Hit) string {
	return printPlace(wire.Location{Connection: hit.Connection, Path: hit.Path})
}

// parseSize reads a size such as 10M, 1.5G or 300. Its units are those of find and ls, with 1024 bytes in a K, and scripts have them, so they stay
// although this program prints units of 1000.
func parseSize(text string) (*int64, error) {
	number := strings.TrimRight(strings.ToUpper(text), "KMGTPIB ")
	unit := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(strings.ToUpper(text)[len(number):]), "B"), "I")
	power := strings.Index("BKMGTP", unit)
	value, err := strconv.ParseFloat(number, 64)
	bytes := value * math.Pow(1024, float64(max(power, 0)))
	if err != nil || power < 0 || len(unit) > 1 || !(bytes >= 0 && bytes < math.MaxInt64) {
		return nil, usageError{fmt.Errorf("--larger needs a size such as 10M, 1.5G or 300, and not %q", text)}
	}
	return new(int64(bytes)), nil
}

// parseDay reads a day, or a moment, in the time of this computer.
func parseDay(text string) (*time.Time, error) {
	for _, format := range []string{time.DateOnly, "2006-01-02 15:04", time.RFC3339} {
		if at, err := time.ParseInLocation(format, text, time.Local); err == nil {
			return &at, nil
		}
	}
	return nil, usageError{fmt.Errorf(`--newer needs a day such as 2026-12-01, or a time such as "2026-12-01 18:00", and not %q`, text)}
}
