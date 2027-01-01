package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/gofrs/flock"
	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/autostart"
	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/tray"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has the icon in the menu bar or in the tray: who starts it, and what a click does. What it says is in internal/tray. See docs/design/tray.md.

const (
	// iconWait is how long "filebridge tray" waits for the icon.
	iconWait = 20 * time.Second
	// deskWait is how long an icon that nobody has asked for waits for a desktop that has a place for it: some have one only a while after the sign-in.
	deskWait = 2 * time.Minute
	// lastIconWait is how long an icon waits for the end of another one.
	lastIconWait = 15 * time.Second
	// serverWait is how long a click waits for the server of a new folder.
	serverWait = 20 * time.Second
	// iconSays is what the icon tells whoever waits for it. Everything else is why there is none.
	iconSays     = "the icon is there"
	iconVariable = autostart.IconVariable
)

func (a *app) trayCommand() *cobra.Command {
	c := &cobra.Command{
		Use:   "tray",
		Short: "Show the icon of filebridge in the " + trayHere,
		Long: `Show the icon of filebridge in the ` + trayHere + `. It says whether something is on its way or needs you, and its
menu opens the folders of your servers and the screens, and makes everything wait ("filebridge pause"). What
it tells with notifications is up to "filebridge notify".

It comes by itself with "filebridge engine start", and when you sign in if the engine does. Its menu can hide
it. Then it stays away until you use this command. It ends with the engine.

It never comes over SSH or on a computer without a screen. If it shall never come by itself, set ` + iconVariable + `=off.`,
		Args: usage(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error { return a.showIcon(cmd.Context()) },
	}
	var unattended, hadEngine bool
	run := &cobra.Command{
		Use:    "run",
		Short:  "Show the icon until it is ended (the program starts this itself)",
		Hidden: true,
		Args:   usage(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			err := a.runIcon(cmd.Context(), unattended, hadEngine)
			if err != nil && !unattended { // for whoever waits
				say(a.out, "%s\n", why(err))
			}
			return err
		},
	}
	unattendedOption(run, &unattended)
	run.Flags().BoolVar(&hadEngine, autostart.Beside[2:], false, "an engine runs already")
	c.AddCommand(run)
	return c
}

// iconSettings are what the icon remembers.
type iconSettings struct {
	Hidden bool `json:"hidden"` // somebody has chosen that in its menu
	Told   bool `json:"told"`   // that this desktop has no place for it
}

func iconSettingsFile(dirs home.Dirs) string { return filepath.Join(dirs.State, "tray.json") }

// readIconSettings takes a file that nobody can read for none.
func readIconSettings(dirs home.Dirs) (s iconSettings) {
	if data, err := os.ReadFile(iconSettingsFile(dirs)); err == nil {
		_ = json.Unmarshal(data, &s)
	}
	return s
}

func (s iconSettings) write(dirs home.Dirs) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return os.WriteFile(iconSettingsFile(dirs), data, 0o600)
}

// iconLock is held as long as an icon is there.
func iconLock(dirs home.Dirs) *flock.Flock {
	return flock.New(filepath.Join(dirs.State, "tray.lock"), flock.SetPermissions(0o600))
}

// hasIcon reports whether there is an icon for this home folder.
func hasIcon(dirs home.Dirs) bool {
	lock := iconLock(dirs)
	isFree, err := lock.TryLock()
	if isFree {
		_ = lock.Unlock()
	}
	return err == nil && !isFree
}

// showIcon starts the icon and waits until it is there.
func (a *app) showIcon(ctx context.Context) error {
	e, dirs, err := a.thisEngine()
	if err != nil {
		return err
	}
	if missing := missingFolder(dirs); missing != "" {
		return fmt.Errorf("the folder %s is not there. If filebridge has never run here, start with: %s", missing, a.command("engine", "start"))
	}
	if !hasBrowser(os.Getenv) {
		return errors.New("there is no screen here on which you could see the icon. Use this command in a terminal of the desktop, and not over SSH")
	}
	if err := tray.CanShow(ctx); err != nil {
		return err
	}
	s := readIconSettings(dirs)
	if s.Hidden {
		s.Hidden = false
		if err := s.write(dirs); err != nil {
			return err
		}
	}
	if hasIcon(dirs) {
		a.done("The icon is there already.")
		return nil
	}
	out, err := autostart.SpawnIcon(e, true)
	if err != nil {
		return err
	}
	defer out.Close()
	said := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(out).ReadString('\n')
		said <- strings.TrimSpace(line)
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(iconWait):
		return errors.New("the icon has not come. It can still do so")
	case text := <-said:
		if text != iconSays {
			return errors.New(cmp.Or(text, "the icon has ended before it was there"))
		}
	}
	a.done("The icon is there. Click it to see the menu.")
	return nil
}

// bringIcon starts the icon beside an engine that somebody has started, if there is a screen. It is no error if there is none. Only that a desktop
// shows no icons is said, once.
func (a *app) bringIcon(ctx context.Context, e autostart.Engine, dirs home.Dirs) {
	s := readIconSettings(dirs)
	if s.Hidden || !mayBringIcon() || hasIcon(dirs) {
		return
	}
	if err := tray.CanShow(ctx); err != nil {
		if none, ok := errors.AsType[*tray.NoPlaceError](err); ok && none.HasDesktop && !s.Told && !a.json {
			s.Told = true
			if s.write(dirs) == nil { // or it would be said each time
				say(a.errOut, "NOTICE: %s\n", none.Text)
			}
		}
		return
	}
	_, _ = autostart.SpawnIcon(e, false, autostart.Beside)
}

// bringIconLater is bringIcon for the sign-in, where the desktop may still be on its way.
func bringIconLater(e autostart.Engine, options ...string) {
	if mayBringIcon() {
		_, _ = autostart.SpawnIcon(e, false, options...)
	}
}

func mayBringIcon() bool { return os.Getenv(iconVariable) != "off" && hasBrowser(os.Getenv) }

// runIcon is the process of the icon. Without unattended, somebody waits for a line of it. hadEngine says that an engine has run when it was started.
func (a *app) runIcon(ctx context.Context, unattended, hadEngine bool) error {
	e, dirs, err := a.thisEngine()
	if err != nil {
		return err
	}
	if unattended && (os.Getenv(iconVariable) == "off" || !a.waitForHome(ctx, dirs) || readIconSettings(dirs).Hidden) {
		return nil
	}
	if !unattended { // whoever waits can be gone before the line comes, and that must not end the icon
		signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	}
	lock := iconLock(dirs)
	waits, stop := context.WithTimeout(ctx, lastIconWait)
	isOurs, err := lock.TryLockContext(waits, 200*time.Millisecond)
	stop()
	switch {
	case isOurs:
	case ctx.Err() != nil:
		return nil
	case !errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("nobody can say whether there is an icon already: %w", err)
	default:
		if !unattended {
			say(a.out, "%s\n", iconSays) // the one of somebody who was faster
		}
		return nil
	}
	defer lock.Unlock()
	if unattended && readIconSettings(dirs).Hidden { // somebody has hidden the one that was there until now
		return nil
	}

	core := &tray.Core{
		Dirs:       dirs,
		IsExpected: unattended,
		HadEngine:  hadEngine,
		Act:        func(ctx context.Context, action tray.Action) error { return a.act(ctx, e, dirs, action) },
		AtSignIn: func(ctx context.Context) bool {
			s, err := autostart.Look(ctx, e)
			return err == nil && s.On && s.Problem == ""
		},
	}
	options := tray.Options{Asks: tray.Asks{Click: core.Click, Refresh: core.Refresh, Opens: core.Opens, Press: core.Press, Told: core.Told, Shown: func() {
		if !unattended {
			say(a.out, "%s\n", iconSays)
			unattended = true
		}
	}}}
	if unattended {
		options.Patience = deskWait
	}
	if core.Icon, err = tray.NewIcon(options); err != nil {
		return a.noIcon(err, unattended)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	end := make(chan struct{})
	go func() {
		core.Run(ctx)
		close(end)
	}()
	return a.noIcon(core.Icon.Run(end), unattended)
}

// noIcon is why there is no icon. Where nobody has asked for one, it is no error that nobody could see it.
func (a *app) noIcon(err error, unattended bool) error {
	if _, ok := errors.AsType[*tray.NoPlaceError](err); ok && unattended {
		return nil
	}
	return err
}

// act does what a click on a line of the menu means. Its error is for the menu, in which no text has a code.
func (a *app) act(ctx context.Context, e autostart.Engine, dirs home.Dirs, action tray.Action) error {
	err := a.do(ctx, e, dirs, action)
	if errors.Is(err, home.ErrNoEngine) {
		return errors.New("filebridge is not running")
	}
	if err != nil {
		return errors.New(why(err))
	}
	return nil
}

func (a *app) do(ctx context.Context, e autostart.Engine, dirs home.Dirs, action tray.Action) error {
	b := &app{in: a.in, lines: a.lines, out: io.Discard, errOut: io.Discard, home: a.home} // it looks for the engine anew
	switch action.Do {
	case tray.DoOpen:
		v, err := b.volumeWith(ctx, action.About)
		if err != nil {
			return err
		}
		return openFolder(v)
	case tray.DoMount:
		_, err := b.mountAndOpen(ctx, action.About)
		return err
	case tray.DoShow:
		var v wire.Volume
		if _, err := b.call(ctx, http.MethodPost, "/v1/volumes", wire.NewVolume{Connection: action.About, ReadOnly: true}, &v); err != nil {
			return fmt.Errorf("that did not work: %s", why(err))
		}
		isMounted, err := b.mountAndOpen(ctx, v.ID)
		if !isMounted {
			b.takeBack(ctx, v, false) // a click never uses force
		}
		return err
	case tray.DoUnmount:
		v, err := b.volumeWith(ctx, action.About)
		if err != nil {
			return err
		}
		_, err = b.call(ctx, http.MethodPost, volumePath(v.ID, "/unmount"), wire.Unmount{}, nil)
		return staysMounted(v, err)
	case tray.DoScreen:
		address, _, _ := strings.Cut(action.About, "#") // what is behind it only tells two lines apart
		return b.openInBrowser(ctx, address)
	case tray.DoStart:
		if err := b.startEngine(ctx, e, dirs); err != nil {
			return fmt.Errorf("filebridge did not start: %s", why(err))
		}
		return nil
	case tray.DoPause:
		n := wire.NewPause{Until: action.About}
		if length, err := time.ParseDuration(action.About); err == nil {
			n = wire.NewPause{Seconds: int64(length / time.Second)}
		}
		if _, err := b.call(ctx, http.MethodPost, "/v1/pause", n, nil); err != nil {
			return fmt.Errorf("nothing was paused: %s", why(err))
		}
		return nil
	case tray.DoResume:
		if _, err := b.call(ctx, http.MethodDelete, "/v1/pause", nil, nil); err != nil {
			return fmt.Errorf("everything is still paused: %s", why(err))
		}
		return nil
	case tray.DoSignInOn, tray.DoSignInOff:
		turn := autostart.On
		if action.Do == tray.DoSignInOff {
			turn = autostart.Off
		}
		if err := turn(ctx, e); err != nil {
			return fmt.Errorf("that could not be changed: %s", why(err))
		}
		return nil
	case tray.DoQuit:
		if err := b.stopEngine(ctx); errors.Is(err, context.DeadlineExceeded) {
			return err
		} else if err != nil && !errors.Is(err, home.ErrNoEngine) {
			return fmt.Errorf("filebridge has not ended: %s", why(err))
		}
		return nil
	case tray.DoHide:
		s := readIconSettings(dirs)
		s.Hidden = true
		if err := s.write(dirs); err != nil {
			return fmt.Errorf("the icon could not be hidden: %s", why(err))
		}
	}
	return nil
}

// why is the text of an error without its code, which says nothing to whoever has only clicked.
func why(err error) string {
	if e, ok := errors.AsType[*wire.Error](err); ok {
		return e.Message
	}
	if errors.Is(err, context.DeadlineExceeded) { // such as an engine that stands still
		return "filebridge does not answer"
	}
	return err.Error()
}

func (a *app) volumeWith(ctx context.Context, id string) (v wire.Volume, err error) {
	_, err = a.call(ctx, http.MethodGet, volumePath(id, ""), nil, &v)
	if wire.CodeOf(err) == wire.CodeNotFound {
		return v, fmt.Errorf("this %s is not there any more", thingHere)
	}
	return v, err
}

// mountAndOpen mounts a volume and shows it in the file manager. If its server wants something from a person, that would only be an error there, so the
// screens open at the connection instead.
func (a *app) mountAndOpen(ctx context.Context, id string) (isMounted bool, err error) {
	var v wire.Volume
	if _, err := a.call(ctx, http.MethodPost, volumePath(id, "/mount"), nil, &v); err != nil {
		return false, fmt.Errorf("the %s could not be mounted: %s", thingHere, why(err))
	}
	limited, cancel := context.WithTimeout(ctx, serverWait)
	defer cancel()
	_, err = a.call(limited, http.MethodPost, connectionPath(v.Connection, "/check"), nil, nil)
	switch code := wire.CodeOf(err); {
	case err == nil:
	case tray.NeedsPerson(code):
		return true, a.openInBrowser(ctx, "connections?at="+url.QueryEscape(v.Connection))
	case limited.Err() != nil, code == wire.CodeRemoteUnreachable, code == wire.CodeRemoteTimeout:
		return true, fmt.Errorf("the server of “%s” does not answer. The %s works as soon as it does", v.Name, thingHere)
	}
	if v, err = a.volumeWith(ctx, id); err != nil { // the server can have needed long for its answer, and without the mount, the folder is an empty one of this computer
		return true, err
	}
	return true, openFolder(v)
}

// staysMounted says which programs keep a folder from being unmounted.
func staysMounted(v wire.Volume, err error) error {
	said, ok := errors.AsType[*wire.Error](err)
	if !ok || said.Code != wire.CodeInUse || said.Details == nil || len(said.Details.Programs) == 0 {
		if err != nil {
			err = fmt.Errorf("“%s” could not be unmounted: %s", v.Name, why(err))
		}
		return err
	}
	var programs []string
	for _, p := range said.Details.Programs {
		if !slices.Contains(programs, p.Name) {
			programs = append(programs, p.Name)
		}
	}
	more := ""
	if len(programs) > 2 {
		programs, more = programs[:2], " and others"
	}
	return fmt.Errorf("“%s” stays, because it is used by %s%s", v.Name, strings.Join(programs, ", "), more)
}

// openFolder shows the folder of a volume in the file manager.
func openFolder(v wire.Volume) error {
	if v.State != wire.VolumeOn && v.State != wire.VolumeWaiting {
		return fmt.Errorf("“%s” is not mounted now", v.Name)
	}
	opener := folderCommand(v.Place)
	opener.Env = forOthers()
	failed := make(chan error, 1)
	if err := opener.Start(); err != nil {
		return fmt.Errorf("“%s” could not be opened: %s", v.Name, why(err))
	}
	go func() { failed <- opener.Wait() }() // it can also be the file manager itself, which goes on for hours
	select {
	case err := <-failed:
		if _, isCode := errors.AsType[*exec.ExitError](err); isCode && folderCommandTells {
			return fmt.Errorf("no program has opened the folder %s", v.Place)
		}
	case <-time.After(5 * time.Second):
	}
	return nil
}

// openInBrowser opens a place on the screens, such as "unsent", and signs the browser in. It needs no terminal.
func (a *app) openInBrowser(ctx context.Context, place string) error {
	if _, err := a.call(ctx, http.MethodGet, "/v1/engine", nil, nil); err != nil {
		return err
	}
	address, err := a.client.Screens(ctx)
	if err != nil {
		return err
	}
	signedIn, err := a.signInByFile(ctx, address+place, nil)
	if err == nil && !signedIn {
		err = errors.New("the browser has not opened filebridge")
	}
	return err
}
