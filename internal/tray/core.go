package tray

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/client"
	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/visible"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The times of the core. Tests have shorter ones.
var (
	lookSlowly  = 5 * time.Second // for an engine
	lookQuickly = 500 * time.Millisecond
	// quickFor is how long that is after an engine has ended, or after somebody has asked for one.
	quickFor = 10 * time.Second
	// startsFor is how long an engine that was just started may need before the icon says that none runs.
	startsFor = time.Minute
	// staysFor is how long the icon waits for another engine if the last one has ended in good order. Nobody can replace a program on Windows that runs.
	staysFor = map[bool]time.Duration{true: 2 * time.Second, false: 10 * time.Second}[names.HasDrives]
	// drawEvery is how often the picture and the lines change at most, if nobody has clicked.
	drawEvery = time.Second
	// noteFor is how long the menu says why a click did not work, if nobody opens it.
	noteFor = 5 * time.Minute
	// readsFor is how long somebody may look at the menu before the next look counts as another one.
	readsFor = 3 * time.Second
	// oneClick is how long another click on the same line counts as a part of the last one.
	oneClick = time.Second
	// askLimit is for all questions with which the icon begins.
	askLimit = 30 * time.Second
	// askAgain is how long the list of the connections counts as new.
	askAgain = time.Second
	// frontLimit is for the question whether somebody looks at a page of ours.
	frontLimit = 3 * time.Second
	// askAllEvery is how often everything is asked for without an event: that a job is late, or has waited for a whole day, is only a matter of time.
	askAllEvery = time.Hour
)

// Core knows what the engine does and what the menu has to say about it. It knows nothing of the system that shows it.
type Core struct {
	Dirs home.Dirs
	Icon Icon
	// Act does what a line is for. Its error is what the menu says then.
	Act func(ctx context.Context, a Action) error
	// AtSignIn says whether filebridge starts when the user signs in.
	AtSignIn func(ctx context.Context) bool
	// IsExpected says that an engine is about to come.
	IsExpected bool
	// HadEngine says that one has run when this icon was asked for. If it has ended in good order since, the icon goes too.
	HadEngine bool

	mu    sync.Mutex
	state State
	menu  menu
	last  View
	busy  map[Action]bool
	note  int       // counts the notes, so that the end of one does not take away the next
	seen  time.Time // when somebody has opened the menu with this note
	asked time.Time // when the connections were read
	// asking says that somebody looks whether filebridge starts at the sign-in.
	asking bool
	stop   context.CancelFunc
	wake   chan struct{}

	expected time.Time // when an engine that is about to come was asked for

	teller  *teller
	leadsTo string // where a click on the last notification goes
}

// Run follows the engine until ctx ends, somebody has ended the icon, or the engine has ended for good.
func (c *Core) Run(ctx context.Context) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	c.mu.Lock()
	c.stop, c.wake, c.busy = stop, make(chan struct{}, 1), map[Action]bool{}
	c.teller = newTeller(c.Dirs.State)
	if c.HadEngine {
		c.state.Engine = Starting
	} else if c.IsExpected {
		c.state.Engine, c.expected = Starting, time.Now()
	}
	c.draw()
	c.mu.Unlock()
	go c.askAtSignIn(ctx)
	var isGone, brokeOff time.Time   // when the last engine has ended in good order, and when it has stopped answering
	had, last := c.HadEngine, c.Dirs // and where the last one has its runtime file
	for ctx.Err() == nil {
		engine, dirs, err := client.Find(ctx, c.Dirs)
		if err == nil {
			had, last, isGone = true, dirs, time.Time{}
			c.follow(ctx, engine)
			brokeOff = time.Now()
			select { // an engine that answers and says nothing is no reason to ask it without an end
			case <-ctx.Done():
			case <-time.After(lookQuickly):
			}
			continue
		}
		if ctx.Err() != nil {
			return
		}
		if _, err := last.ReadRuntime(); had && errors.Is(err, home.ErrNoEngine) {
			if isGone.IsZero() {
				isGone = time.Now()
			}
		} else {
			isGone = time.Time{}
		}
		isAsked := c.without(err)
		if !isGone.IsZero() && time.Since(isGone) >= staysFor && !isAsked {
			return
		}
		pause := lookSlowly
		if isAsked || time.Since(brokeOff) < quickFor || !isGone.IsZero() {
			pause = lookQuickly
		}
		select {
		case <-ctx.Done():
		case <-c.wake:
		case <-time.After(pause):
		}
	}
}

// without says why there is no engine, and returns whether somebody waits for one.
func (c *Core) without(err error) (isAsked bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	isAsked = !c.expected.IsZero() && time.Since(c.expected) < startsFor
	_, isOther := errors.AsType[client.OtherVersionError](err)
	switch {
	case c.state.Engine == Ending:
	case isOther:
		c.state.Engine = OtherVersion
	case isAsked:
		c.state.Engine = Starting
	case errors.Is(err, home.ErrNoEngine):
		c.state.Engine = NotRunning
	default:
		c.state.Engine = NotAnswering
	}
	c.draw()
	return isAsked
}

// follow shows what an engine does until it does not answer any more.
func (c *Core) follow(ctx context.Context, engine *client.Client) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	events, began, ended := make(chan client.Event), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		_ = engine.Events(ctx, func() error { close(began); return nil }, func(e client.Event) error {
			select {
			case events <- e:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	defer func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.state.clear(); c.state.Engine == Running {
			c.state.Engine = NotAnswering // until the next look
		}
	}()
	select {
	case <-began:
	case <-ended:
		return
	}
	if c.askAll(ctx, engine) != nil {
		return
	}
	again := time.NewTicker(askAllEvery)
	defer again.Stop()
	var draw, retry <-chan time.Time
	var drawn time.Time
	say := time.NewTimer(0)
	defer say.Stop()
	for {
		select {
		case <-say.C:
			say.Reset(c.tells(ctx, engine))
		case <-ended:
			return
		case e := <-events:
			c.mu.Lock()
			isKnown := c.state.hear(e.Name, e.Data)
			c.mu.Unlock()
			if !isKnown {
				retry = nil
				if c.askAll(ctx, engine) != nil {
					return
				}
				say.Reset(0)
			} else if draw == nil && e.Name != wire.EventContact && e.Name != wire.EventSpeed {
				draw = time.After(max(0, drawEvery-time.Since(drawn)))
			}
		case <-draw:
			draw, drawn = nil, time.Now()
			c.mu.Lock()
			c.draw()
			knows := c.state.knows()
			c.mu.Unlock()
			say.Reset(0)
			if !knows {
				c.askConnections(ctx, engine)
			}
		case <-again.C:
			retry = nil
			if c.askAll(ctx, engine) != nil {
				return
			}
			say.Reset(0)
		case <-c.wake: // somebody has opened the menu
			c.mu.Lock()
			isWhole, wait := len(c.state.unread) == 0, askAgain-time.Since(c.asked)
			c.mu.Unlock()
			if isWhole {
				c.askConnections(ctx, engine)
			} else if retry == nil {
				// Keep one request for the failed lists, even if the menu
				// opened just after the last try. No event may follow.
				retry = time.After(wait)
			}
		case <-retry:
			retry = nil
			if c.askAll(ctx, engine) != nil {
				return
			}
		}
	}
}

func (c *Core) askAll(ctx context.Context, engine *client.Client) error {
	ctx, cancel := context.WithTimeout(ctx, askLimit)
	defer cancel()
	var a answers
	for path, answer := range map[string]any{"engine": &a.engine, "connections": &a.connections, "volumes": &a.volumes, "transfers": &a.transfers, "changes": &a.changes, "edits": &a.edits, "jobs": &a.jobs,
		"pause": &a.pause, "changes/room": &a.room, "notices": &a.notices} {
		err := ask(ctx, engine, path, answer)
		said, ok := errors.AsType[*wire.Error](err)
		switch {
		case err == nil || ok && said.Code == wire.CodeBadRequest: // an older engine does not know all of them
		case ok && said.Code != wire.CodeEngineStopping && (path == "changes/room" || path == "notices"): // the list of the files says it, and nobody has to hear of the other one
		case ok && said.Code != wire.CodeEngineStopping:
			a.unread = append(a.unread, path)
		default:
			return err
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	isEnding := c.state.Engine == Ending // it has not ended yet, and perhaps it cannot
	c.expected, c.asked = time.Time{}, time.Now()
	c.state.begin(a)
	if isEnding {
		c.state.Engine = Ending
	}
	c.draw()
	return nil
}

// askConnections reads what no event tells: which connections there are, and their names.
func (c *Core) askConnections(ctx context.Context, engine *client.Client) {
	c.mu.Lock()
	isNew := time.Since(c.asked) < askAgain
	if !isNew {
		c.asked = time.Now()
	}
	c.mu.Unlock()
	if isNew {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, askLimit)
	defer cancel()
	var a answers
	if ask(ctx, engine, "connections", &a.connections) != nil || ask(ctx, engine, "engine", &a.engine) != nil {
		return // the end of the stream says it
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state.Engine == Running {
		c.state.Connections, c.state.Store, c.state.CanMount = a.connections, a.engine.Store, a.engine.Volumes.Problem == nil
		c.draw()
	}
}

func ask(ctx context.Context, engine *client.Client, path string, answer any) error {
	data, err := engine.Raw(ctx, http.MethodGet, "/v1/"+path, nil)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, answer)
}

// askAtSignIn looks once at a time: every program of the user can say that a menu opens, as often as it likes.
func (c *Core) askAtSignIn(ctx context.Context) {
	c.mu.Lock()
	isAsking := c.asking || c.AtSignIn == nil
	c.asking = true
	c.mu.Unlock()
	if isAsking {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, askLimit)
	defer cancel()
	on := c.AtSignIn(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asking, c.state.AtSignIn = false, on
	c.draw()
}

// tells makes a notification if there is something to say, and returns after how long to ask again. While somebody looks at a page of ours, that says it.
func (c *Core) tells(ctx context.Context, engine *client.Client) (again time.Duration) {
	c.mu.Lock()
	c.teller.notes(c.state.ends)
	c.state.ends = nil
	due, again := c.teller.look(&c.state, time.Now())
	c.mu.Unlock()
	if len(due) == 0 {
		return again
	}
	ctx, cancel := context.WithTimeout(ctx, frontLimit)
	defer cancel()
	var is wire.Front
	err := ask(ctx, engine, "front", &is)
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	c.teller.says(due, now)
	if err := c.teller.save(); err != nil { // without that, the next icon would say all of it once more, and this one each time that it is asked
		return growsAgain
	}
	if err == nil && is.Front {
		return again
	}
	n, leadsTo := notice(due)
	c.teller.last, c.leadsTo = now, leadsTo
	c.Icon.Tell(n)
	return again
}

// Told is a click on the last notification.
func (c *Core) Told() {
	c.mu.Lock()
	isRunning, a := c.state.Engine == Running, Action{DoScreen, c.leadsTo}
	isAtWork := c.busy == nil || c.busy[a]
	if isRunning && !isAtWork {
		c.busy[a] = true
		go c.act(a, Running)
	}
	c.mu.Unlock()
}

// draw shows the state if it says something else than before. Whoever calls it has the lock.
func (c *Core) draw() {
	v := c.menu.view(&c.state)
	if !reflect.DeepEqual(v, c.last) {
		c.last = v
		c.Icon.Show(v)
	}
}

// Opens says that somebody is opening the menu.
func (c *Core) Opens() { c.refresh(true) }

// Refresh asks for the latest lines without assuming that somebody has seen them.
func (c *Core) Refresh() { c.refresh(false) }

func (c *Core) refresh(opening bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.wake == nil {
		return
	}
	switch {
	case c.state.Note == "":
	case c.seen.IsZero():
		if opening {
			c.seen = time.Now()
		}
	case time.Since(c.seen) > readsFor:
		c.state.Note = ""
		c.draw()
	}
	c.look()
	go c.askAtSignIn(context.Background())
}

func (c *Core) look() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// Press opens the screens.
func (c *Core) Press() {
	c.mu.Lock()
	isRunning := c.state.Engine == Running
	id := c.menu.number(Action{DoScreen, ""})
	c.mu.Unlock()
	if isRunning {
		c.Click(id)
	}
}

// Click does what the line with this number says. If it is gone, nothing happens, and also if it is at work already.
func (c *Core) Click(id int32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	a, isThere := c.menu.shown[id]
	if !isThere || c.busy == nil || c.busy[a] {
		return
	}
	c.busy[a] = true
	c.state.Note = ""
	before := c.state.Engine
	switch a.Do {
	case DoLeave:
		c.stop()
		return
	case DoQuit:
		c.state.Engine = Ending
	case DoStart:
		c.state.Engine, c.expected = Starting, time.Now()
		c.look()
	}
	c.draw()
	go c.act(a, before)
}

func (c *Core) act(a Action, before Engine) {
	err := c.Act(context.Background(), a)
	c.mu.Lock()
	defer c.mu.Unlock()
	time.AfterFunc(oneClick, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.busy, a)
	})
	switch a.Do {
	case DoQuit, DoHide:
		if err == nil {
			c.stop()
			return
		}
		if a.Do == DoQuit && c.state.Engine == Ending {
			if c.state.Engine = before; c.state.Volumes == nil { // nobody knows anything of it any more, and that is not the same as nothing
				c.state.Engine = NotAnswering
			}
			c.look()
		}
	case DoSignInOn, DoSignInOff:
		go c.askAtSignIn(context.Background())
	case DoStart:
		c.expected = time.Time{}
		c.look()
	}
	if err != nil {
		c.says(err.Error())
	}
	c.draw()
}

// says puts a note above all other lines. Whoever calls it has the lock.
func (c *Core) says(text string) {
	if first, size := utf8.DecodeRuneInString(text); !strings.HasPrefix(text, "filebridge") { // which nobody writes with a capital letter
		text = string(unicode.ToUpper(first)) + text[size:]
	}
	c.state.Note, c.seen = visible.Text(text), time.Time{}
	c.note++
	this := c.note
	time.AfterFunc(noteFor, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.note == this && c.state.Note != "" {
			c.state.Note = ""
			c.draw()
		}
	})
}
