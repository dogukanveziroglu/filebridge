package main

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io/fs"
	"net/http"
	"net/netip"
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

// signInPort is where online services send the browser back to after a sign-in. They know the address, so it is always the
// same. With a second port forwarding, that also works from another computer.
const signInPort = "53682"

func (a *app) uiCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "ui [PATH]",
		Short: "Open the web screens of the running engine in the browser",
		Long: `Open the web screens of the running engine in the browser, and sign it in. With a folder, written as
for "filebridge cp", the left side shows that one.

Where no browser can be opened, for example over SSH, the command prints an address and a
code to type in there. It ends when the browser is signed in.`,
		Example: `  filebridge ui
  filebridge ui c_abcdefghijkl:photos/2026`,
		Args: usage(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return a.openScreens(cmd.Context(), nil)
			}
			at, err := a.parseTarget(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return a.openScreens(cmd.Context(), &at)
		},
	}
}

// openScreens reports success only after the engine has seen the browser. at is the folder to begin with, or nil.
func (a *app) openScreens(ctx context.Context, at *wire.Location) error {
	// Also finds out whether an engine runs.
	if _, err := a.call(ctx, http.MethodGet, "/v1/engine", nil, nil); err != nil {
		return err
	}
	address, err := a.client.Screens(ctx)
	if err != nil {
		return err
	}
	if at != nil {
		// The page says everything else about the folder, and can also ask what is missing.
		if _, err := a.call(ctx, http.MethodGet, connectionPath(at.Connection, ""), nil, nil); wire.CodeOf(err) == wire.CodeNotFound {
			return err
		}
		address += "files?" + url.Values{"left": {at.Connection + ":" + at.Path}}.Encode() // see ui/src/app/router.ts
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

// signInByFile opens the web screens in the browser, with a ticket. The result is false if the
// browser has not used the ticket.
func (a *app) signInByFile(ctx context.Context, address string, enter <-chan error) (signedIn bool, err error) {
	t, err := a.newTicket(ctx)
	if err != nil {
		return false, err
	}
	p, err := a.openPage(ctx, address+"#ticket="+url.QueryEscape(t.Ticket), "Open filebridge")
	if err != nil {
		return false, err
	}
	// Not before the browser had time to read it, which it does long after the command that
	// opens it has ended.
	defer func() { err = errors.Join(err, p.remove()) }()
	say(a.errOut, "Opening the web screens in your browser.\n")
	if a.atTerminal() {
		say(a.errOut, "If they do not appear, press Enter here.\n")
	}
	return a.waitForSignIn(ctx, t, enter, p.failed)
}

// page is a file that leads the browser to a page.
type page struct {
	file   string
	failed <-chan error // gets an error if no browser was opened
}

// openPage opens a page in the browser whose address has a secret in it. The address is in a file and not in the
// command, where other users of the computer could read it. The text is for a browser that does not go on by itself.
func (a *app) openPage(ctx context.Context, target, text string) (*page, error) {
	if !isWebPage(target) {
		return nil, errors.New("the address does not lead to an encrypted page, nor to this computer")
	}
	dirs, err := a.engineDirs(ctx) // its folder is there
	if err != nil {
		return nil, err
	}
	if err := removeOldRedirects(dirs.Runtime); err != nil {
		say(a.errOut, "Cannot delete an old file for the browser: %s\n", err)
	}
	file, err := writeRedirect(dirs.Runtime, target, text)
	if err != nil {
		return nil, fmt.Errorf("cannot write the file for the browser: %w", err)
	}
	opener := openCommand(file)
	opener.Env = forOthers()
	failed := make(chan error, 1)
	if err := opener.Start(); err != nil {
		failed <- err
		return &page{file, failed}, nil
	}
	go func() {
		// It can also be the browser itself, which goes on for hours.
		if err := opener.Wait(); err != nil {
			failed <- err
		}
	}()
	return &page{file, failed}, nil
}

// forOthers is the environment for a program of the user. internal/rcenv has set a variable for this program only.
func forOthers() []string {
	return slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "RCLONE_CONFIG=") })
}

// isWebPage reports whether an address can be opened without danger. A browser would also open a file of this computer or
// start another program, and the address of a sign-in can come from the network.
func isWebPage(address string) bool {
	u, err := url.Parse(address)
	if err != nil || u.Hostname() == "" {
		return false
	}
	ip, err := netip.ParseAddr(u.Hostname())
	isHere := u.Hostname() == "localhost" || err == nil && ip.IsLoopback()
	return u.Scheme == "https" || u.Scheme == "http" && isHere
}

// remove deletes the file. Another command can have done it already.
func (p *page) remove() error {
	if err := os.Remove(p.file); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// redirectName matches what os.CreateTemp makes of the name in writeRedirect.
var redirectName = regexp.MustCompile(`^ui-\d+\.html$`)

// removeOldRedirects deletes what is left of commands that were killed. After a minute, every
// browser has read its file, also if the command still waits for the user.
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
func writeRedirect(folder, target, text string) (name string, err error) {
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
<body><a href="%s">%s</a></body>
</html>
`, target, target, html.EscapeString(text))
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
	say(a.errOut, "If the browser is on another computer, run this there first, with the name of this computer:\n  ssh -L %s:%s -L %s:127.0.0.1:%s NAME\n",
		parsed.Port(), parsed.Host, signInPort, signInPort)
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
