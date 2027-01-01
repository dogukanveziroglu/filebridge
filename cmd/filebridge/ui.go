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
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/dogukanveziroglu/filebridge/internal/desktop"
	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// signInPort is where online services send the browser back to after a sign-in. They know the address, so it is always the
// same. With a second port forwarding, that also works from another computer.
const signInPort = "53682"

func (a *app) uiCommand() *cobra.Command {
	var start bool
	c := &cobra.Command{
		Use:   "ui [PATH]",
		Short: "Open the web screens of the running engine in the browser",
		Long: `Open the web screens of the running engine in the browser, and sign it in. With a folder, written as
for "filebridge cp", the left side shows that one.

Where no browser can be opened, for example over SSH, the command prints an address and a
code to type in there. It ends when the browser is signed in.

With --start, it starts the engine first if none runs, as the entry in the menu of your
desktop does.`,
		Example: `  filebridge ui
  filebridge ui --start
  filebridge ui c_abcdefghijkl:photos/2026`,
		Args: usage(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			hasReader := a.atTerminal() && !ownsWindow() // of what is written here
			fromMenu := start && !a.atTerminal() && hasBrowser(os.Getenv)
			open := func() error {
				if start {
					if err := a.startQuietly(cmd.Context()); err != nil {
						return err
					}
				}
				if len(args) == 0 {
					return a.openScreens(cmd.Context(), nil, fromMenu)
				}
				at, err := a.parseTarget(cmd.Context(), args[0])
				if err != nil {
					return err
				}
				return a.openScreens(cmd.Context(), &at, fromMenu)
			}
			err := open()
			if err != nil && start && !hasReader && hasBrowser(os.Getenv) && cmd.Context().Err() == nil {
				a.showError(cmd.Context(), err)
			}
			return err
		},
	}
	c.Flags().BoolVar(&start, "start", false, "start the engine first, if none runs")
	return c
}

// startQuietly starts the engine if none runs. What it says goes to where notices go, because the screens are what was asked for.
func (a *app) startQuietly(ctx context.Context) error {
	if _, err := a.engineDirs(ctx); !errors.Is(err, home.ErrNoEngine) {
		return err
	}
	e, dirs, err := a.thisEngine()
	if err != nil {
		return err
	}
	out := a.out
	a.out = a.errOut
	defer func() { a.out = out }()
	return a.startEngine(ctx, e, dirs)
}

// showError opens a page with an error in the browser: whoever has started this from the menu of a desktop has no terminal to read it in. What goes
// wrong with that is only said where the error itself is said too.
func (a *app) showError(ctx context.Context, problem error) {
	var text strings.Builder
	(&app{in: a.in, home: a.home, client: a.client, out: &text, errOut: &text}).report(ctx, problem)
	folder := os.TempDir()
	if dirs, err := a.dirs(); err == nil {
		if info, err := os.Stat(dirs.Runtime); err == nil && info.IsDir() {
			folder = dirs.Runtime
		}
	}
	// The next command that opens the screens deletes it, see removeOldRedirects, and the system what is in its folder for temporary files.
	file, err := writePage(folder, `<meta name="viewport" content="width=device-width">`, `<h1>filebridge could not open its screens</h1><pre style="white-space: pre-wrap">`+html.EscapeString(text.String())+`</pre>`)
	if err == nil {
		opener, ended := openInBrowser(file), make(chan error, 1)
		if err = opener.Start(); err == nil {
			go func() { ended <- opener.Wait() }()
			select {
			case err = <-ended:
			case <-ctx.Done():
			case <-time.After(5 * time.Second): // it can also be the browser itself, which goes on for hours
			}
		}
	}
	if err != nil {
		say(a.errOut, "Cannot show this in the browser: %s\n", err)
	}
}

// openScreens reports success only after the engine has seen the browser. at is the folder to begin with, or nil. fromMenu is for a start without
// a terminal: nobody would see a code there.
func (a *app) openScreens(ctx context.Context, at *wire.Location, fromMenu bool) error {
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
	if !signedIn && fromMenu {
		return errors.New("the browser has not opened the screens. Start filebridge once more")
	}
	if !signedIn {
		if err := a.signInByCode(ctx, address, enter); err != nil {
			return err
		}
	}
	a.done("The web screens are open.")
	return nil
}

// The first start of a browser can take as long as a ticket lives: Safari on a Mac that had just been started needed 13 to 15 seconds.
// It reads the file only then, so the file gets a new ticket while nobody has used the last one.
var browserStart, renewAfter = time.Minute, 10 * time.Second

// signInByFile opens the web screens in the browser, with a ticket. The result is false if the
// browser has not used the ticket.
func (a *app) signInByFile(ctx context.Context, address string, enter <-chan error) (signedIn bool, err error) {
	t, err := a.newTicket(ctx)
	if err != nil {
		return false, err
	}
	target := func(t wire.Ticket) string { return address + "#ticket=" + url.QueryEscape(t.Ticket) }
	p, err := a.openPage(ctx, target(t), "Open filebridge")
	if err != nil {
		return false, err
	}
	last := time.Now().Add(browserStart)
	renew := func() (wire.Ticket, bool, error) {
		if time.Now().After(last) {
			return wire.Ticket{}, false, nil
		}
		t, err := a.newTicket(ctx)
		if err != nil {
			return t, false, err
		}
		return t, true, p.change(target(t))
	}
	// Not before the browser had time to read it, which it does long after the command that
	// opens it has ended.
	defer func() { err = errors.Join(err, p.remove()) }()
	say(a.errOut, "Opening the web screens in your browser.\n")
	if a.atTerminal() {
		say(a.errOut, "If they do not appear, press Enter here.\n")
	}
	return a.waitForSignIn(ctx, t, renew, enter, p.failed)
}

// page is a file that leads the browser to a page.
type page struct {
	file, text string
	failed     <-chan error // gets an error if no browser was opened
}

// change lets the file lead somewhere else. The browser finds the old file or the new one, and never half of one. Windows can refuse it while
// the browser reads the old one, which is no error: then nobody needs the new one.
func (p *page) change(target string) error {
	file, err := writeRedirect(filepath.Dir(p.file), target, p.text)
	if err != nil {
		return fmt.Errorf("cannot write the file for the browser: %w", err)
	}
	if os.Rename(file, p.file) != nil {
		return os.Remove(file)
	}
	return nil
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
	opener := openInBrowser(file)
	failed := make(chan error, 1)
	if err := opener.Start(); err != nil {
		failed <- err
		return &page{file, text, failed}, nil
	}
	go func() {
		// It can also be the browser itself, which goes on for hours.
		if err := opener.Wait(); err != nil {
			failed <- err
		}
	}()
	return &page{file, text, failed}, nil
}

// forOthers is the environment for a program of the user. internal/rcenv has set a variable for this program only.
func forOthers() []string {
	return slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "RCLONE_CONFIG=") })
}

func openInBrowser(file string) *exec.Cmd {
	c := openCommand(file)
	c.Env = forOthers()
	return c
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

// writeRedirect makes a file that leads the browser to a page.
func writeRedirect(folder, target, text string) (name string, err error) {
	target = html.EscapeString(target)
	return writePage(folder, `<meta http-equiv="refresh" content="0;url=`+target+`">`, `<a href="`+target+`">`+html.EscapeString(text)+`</a>`)
}

// writePage makes a page that only the user can read, in the folder of the runtime file.
func writePage(folder, head, body string) (name string, err error) {
	f, err := os.CreateTemp(folder, "ui-*.html") // mode 0600
	if err != nil {
		return "", err
	}
	_, err = fmt.Fprintf(f, `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="referrer" content="no-referrer">
%s
<title>filebridge</title>
</head>
<body>%s</body>
</html>
`, head, body)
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
		signedIn, err := a.waitForSignIn(ctx, t, nil, nil, nil)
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
	_, err = a.call(ctx, http.MethodPost, "/v1/ui/tickets", wire.NewTicket{Desktop: desktop.From(os.Getenv)}, &t)
	return t, err
}

// waitForSignIn waits until a browser has used the ticket. It gives up when the ticket is
// too old, and when one of the channels gets something. With renew, there is a new ticket every
// few seconds, until renew gives none; the one before still counts, because the browser can have read it already.
func (a *app) waitForSignIn(ctx context.Context, t wire.Ticket, renew func() (wire.Ticket, bool, error), enter, failed <-chan error) (signedIn bool, err error) {
	tickets, renewed := []wire.Ticket{t}, time.Now()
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
			if renew != nil && time.Since(renewed) >= renewAfter {
				next, ok, err := renew()
				if err != nil {
					return false, err
				}
				if ok {
					tickets = append(tickets[len(tickets)-1:], next)
				}
				renewed = time.Now()
			}
			end = time.Now().After(tickets[len(tickets)-1].ExpiresAt)
		}
		// One more time after the end, because the ticket can have been used just before.
		for _, t := range tickets {
			var now wire.Ticket
			if _, err := a.call(ctx, http.MethodGet, "/v1/ui/tickets/"+url.PathEscape(t.ID), nil, &now); err != nil {
				return false, err
			}
			if now.Used {
				return true, nil
			}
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
