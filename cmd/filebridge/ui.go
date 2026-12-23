package main

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (a *app) uiCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "ui",
		Short: "Open the web screens of the running engine in the browser",
		Long: `Open the web screens of the running engine in the browser, and sign it in.

Where no browser can be opened, for example over SSH, the command prints an address and a
code to type in there. It ends when the browser is signed in.`,
		Args: usage(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error { return a.openScreens(cmd.Context()) },
	}
}

// openScreens reports success only after the engine has seen the browser.
func (a *app) openScreens(ctx context.Context) error {
	// Also finds out whether an engine runs.
	if _, err := a.call(ctx, http.MethodGet, "/v1/engine", nil, nil); err != nil {
		return err
	}
	address, err := a.client.Screens(ctx)
	if err != nil {
		return err
	}
	enter, signedIn := a.enterKey(), false
	if hasBrowser(os.Getenv) {
		if signedIn, err = a.signInByFile(ctx, address, enter); err != nil {
			return err
		}
	} else {
		say(a.errOut, "No browser can be opened from here.\n")
	}
	if !signedIn {
		if err := a.signInByCode(ctx, address, enter); err != nil {
			return err
		}
	}
	a.done("The web screens are open.")
	return nil
}

// signInByFile opens a file in the browser that leads to the web screens. The ticket is in
// the file and not in the command, where other users of the computer could read it. The
// result is false if the browser has not used the ticket.
func (a *app) signInByFile(ctx context.Context, address string, enter <-chan error) (signedIn bool, err error) {
	dirs, err := a.dirs()
	if err != nil {
		return false, err
	}
	t, err := a.newTicket(ctx)
	if err != nil {
		return false, err
	}
	if err := removeOldRedirects(dirs.Runtime); err != nil {
		say(a.errOut, "Cannot delete an old file for the browser: %s\n", err)
	}
	file, err := writeRedirect(dirs.Runtime, address+"#ticket="+url.QueryEscape(t.Ticket))
	if err != nil {
		return false, fmt.Errorf("cannot write the file for the browser: %w", err)
	}
	// Not before the browser had time to read it, which it does long after the command that
	// opens it has ended.
	defer func() {
		if e := os.Remove(file); !errors.Is(e, fs.ErrNotExist) {
			err = errors.Join(err, e)
		}
	}()

	opener := openCommand(file)
	// Set by internal/rcenv for this program only.
	opener.Env = slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "RCLONE_CONFIG=") })
	if err := opener.Start(); err != nil {
		say(a.errOut, "Cannot open the browser: %s\n", err)
		return false, nil
	}
	failed := make(chan error, 1)
	go func() {
		// It can also be the browser itself, which goes on for hours.
		if err := opener.Wait(); err != nil {
			failed <- err
		}
	}()
	say(a.errOut, "Opening the web screens in your browser.\n")
	if a.atTerminal() {
		say(a.errOut, "If they do not appear, press Enter here.\n")
	}
	return a.waitForSignIn(ctx, t, enter, failed)
}

// redirectName matches what os.CreateTemp makes of the name in writeRedirect.
var redirectName = regexp.MustCompile(`^ui-\d+\.html$`)

// removeOldRedirects deletes what is left of commands that were killed. After a minute, the
// ticket in a file is useless and no command waits for it any more.
func removeOldRedirects(folder string) error {
	entries, err := os.ReadDir(folder)
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !redirectName.MatchString(entry.Name()) {
			continue
		}
		info, e := entry.Info()
		if e == nil && time.Since(info.ModTime()) > time.Minute {
			e = os.Remove(filepath.Join(folder, entry.Name()))
		}
		if !errors.Is(e, fs.ErrNotExist) { // another command can be faster
			err = errors.Join(err, e)
		}
	}
	return err
}

// writeRedirect makes a file that only the user can read, in the folder of the runtime file.
func writeRedirect(folder, target string) (name string, err error) {
	f, err := os.CreateTemp(folder, "ui-*.html") // mode 0600
	if err != nil {
		return "", err
	}
	target = html.EscapeString(target)
	_, err = fmt.Fprintf(f, `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="referrer" content="no-referrer">
<meta http-equiv="refresh" content="0;url=%s">
<title>filebridge</title>
</head>
<body><a href="%s">Open filebridge</a></body>
</html>
`, target, target)
	if err = errors.Join(err, f.Close()); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// signInByCode lets the user open the page and type the code. At a terminal, there is no
// code until the user asks for one, because it is valid for a few seconds only.
func (a *app) signInByCode(ctx context.Context, address string, enter <-chan error) error {
	parsed, err := url.Parse(address)
	if err != nil {
		return err
	}
	say(a.errOut, "Open this page in a browser:\n  %s\n", address)
	say(a.errOut, "If the browser is on another computer, run this there first, with the name of this computer:\n  ssh -L %s:%s NAME\n",
		parsed.Port(), parsed.Host)
	terminal := a.atTerminal()
	question := "The page asks for a code. When you see it, press Enter here to get one."
	for {
		if terminal {
			say(a.errOut, "%s\n", question)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case err := <-enter:
				if err != nil {
					return err
				}
			}
		}
		t, err := a.newTicket(ctx)
		if err != nil {
			return err
		}
		say(a.errOut, "Code, valid for %d seconds: %s\n", int(time.Until(t.ExpiresAt).Round(time.Second).Seconds()), t.Ticket)
		signedIn, err := a.waitForSignIn(ctx, t, nil, nil)
		if err != nil || signedIn {
			return err
		}
		if !terminal {
			return errors.New("the code was not used in time; run the command again")
		}
		question = "The code was not used in time. Press Enter to get a new one."
	}
}

func (a *app) newTicket(ctx context.Context) (t wire.Ticket, err error) {
	_, err = a.call(ctx, http.MethodPost, "/v1/ui/tickets", nil, &t)
	return t, err
}

// waitForSignIn waits until a browser has used the ticket. It gives up when the ticket is
// too old, and when one of the channels gets something.
func (a *app) waitForSignIn(ctx context.Context, t wire.Ticket, enter, failed <-chan error) (signedIn bool, err error) {
	for end := false; !end; {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case err := <-enter:
			if err != nil {
				return false, err
			}
			end = true
		case err := <-failed:
			say(a.errOut, "The browser did not open: %s\n", err)
			end = true
		case <-time.After(200 * time.Millisecond):
			end = time.Now().After(t.ExpiresAt)
		}
		// One more time after the end, because the ticket can have been used just before.
		var now wire.Ticket
		if _, err := a.call(ctx, http.MethodGet, "/v1/ui/tickets/"+url.PathEscape(t.ID), nil, &now); err != nil {
			return false, err
		}
		if now.Used {
			return true, nil
		}
	}
	return false, nil
}

func (a *app) atTerminal() bool { return term.IsTerminal(int(a.in.Fd())) }

// enterKey returns a channel that gets nil each time the user presses Enter, and an error
// when no more input can come. Without a terminal, it never gets anything.
func (a *app) enterKey() <-chan error {
	pressed := make(chan error)
	if a.atTerminal() {
		// It reads until the program ends.
		go func() {
			for {
				if _, err := readLine(a.lines); err != nil {
					pressed <- fmt.Errorf("cannot read from the terminal: %w", err)
					return
				}
				pressed <- nil
			}
		}()
	}
	return pressed
}
