package rcl

import (
	"context"
	"errors"
	"maps"
	"math"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file finds out whether a password opens an encrypted folder. See docs/design/lenses.md, "The look for a wrong password".

// Lenses says where the things of all connections are that are built on others.
func (r *Runtime) Lenses() *lens.Table { return r.lenses }

// looks remembers what was found in the encrypted folders of saved connections.
type looks struct {
	mu  sync.Mutex
	all map[string]*looked // by the id of the connection
}

// looked is the last look at one folder.
type looked struct {
	options map[string]string // of the connection, with which it was made
	needs   []string          // the connections after whose change it is worth nothing
	state   wire.LookState    // "" as long as there is no answer
	at      time.Time
	took    time.Duration
	isEmpty bool    // a look has got to the end once and has found nothing
	search  *search // goes on from here after LookUnknown
	running *looking
}

// looking is a look that has not ended yet. All who ask meanwhile get its answer.
type looking struct {
	done    chan struct{}
	long    chan struct{} // is closed when it goes on for longer than somebody waits who only reads
	state   wire.LookState
	err     error
	isStale bool // something has changed meanwhile, or nobody has waited any more
	waiting int
	stop    context.CancelFunc
	limit   time.Duration // see search.until
}

// needsOf returns a connection and all without which it leads nowhere.
func (r *Runtime) needsOf(id string) []string {
	ids := []string{id}
	for i := 0; i < len(ids); i++ {
		c, err := r.store.Connection(ids[i])
		if err != nil {
			continue
		}
		for _, need := range c.Needs() {
			if !slices.Contains(ids, need) {
				ids = append(ids, need)
			}
		}
	}
	return ids
}

// forget makes every look begin anew that has gone through a connection.
func (l *looks) forget(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for folder, last := range l.all {
		if slices.Contains(last.needs, id) {
			if last.running != nil {
				last.running.isStale = true
				last.running.stop() // whoever waits for it asks once more
			}
			delete(l.all, folder)
		}
	}
}

// errStale means that an answer is about something that has changed meanwhile, such as the password. withVault asks once more then.
var errStale = errors.New("the connection has changed meanwhile")

// withVault calls do with an encrypted folder, and once more if it has changed meanwhile. For every other connection it does nothing.
func (r *Runtime) withVault(id string, do func(c store.Connection) error) error {
	for {
		if id == wire.LocalID || r.isSpool(id) { // these are in no store
			return nil
		}
		c, err := r.store.Connection(id)
		if err != nil || c.Type != "crypt" || !lens.IsLens(c) {
			return err
		}
		if err = do(c); !errors.Is(err, errStale) {
			return err
		}
	}
}

// stateOf says whether the password of an encrypted folder opens something there. It is called in withVault. An answer that is good enough
// comes without asking the server. Otherwise it looks, and only once at a time.
//
// As long as nothing has settled the password, a look goes on after 20 lists for whoever checks the connection or wants to change something.
// patience is how long the caller waits for that, and 0 for all who only read: they get LookUnknown as soon as it takes longer, also from the
// look of somebody else. It goes on without them, so that whoever asks once more is nearer to the end.
func (r *Runtime) stateOf(ctx context.Context, c store.Connection, patience time.Duration, isEnough func(*looked) bool) (wire.LookState, error) {
	limit := r.limits.typed
	if patience == 0 || c.Settled {
		patience, limit = 0, 0
	}
	r.looks.mu.Lock()
	last := r.looks.all[c.ID]
	if last == nil || !maps.Equal(last.options, c.Options) {
		last = &looked{options: maps.Clone(c.Options), needs: r.needsOf(c.ID)}
		r.looks.all[c.ID] = last
	}
	if last.state != "" && isEnough(last) {
		defer r.looks.mu.Unlock()
		return last.state, nil
	}
	if last.running == nil && !r.beginLook(c, last, limit, patience > 0) {
		defer r.looks.mu.Unlock()
		return "", errStopping
	}
	now := last.running
	now.waiting++
	r.looks.mu.Unlock()

	long, isOver := now.long, (<-chan time.Time)(nil)
	if patience > 0 {
		timer := time.NewTimer(patience)
		defer timer.Stop()
		long, isOver = nil, timer.C
	}
	select {
	case <-now.done:
	case <-long:
	case <-isOver:
	case <-ctx.Done():
	}
	r.looks.mu.Lock()
	defer r.looks.mu.Unlock()
	isStale, hasEnded := now.isStale, last.running != now
	if now.waiting--; now.waiting == 0 && ctx.Err() != nil {
		now.isStale = true
		now.stop()
	}
	switch {
	case ctx.Err() != nil:
		return "", endError(ctx)
	case isStale, hasEnded && now.state == wire.LookUnknown && now.limit < limit: // the look of a reader has ended too early
		return "", errStale
	case !hasEnded:
		return wire.LookUnknown, nil
	}
	return now.state, now.err
}

// beginLook starts to look. It outlives whoever has asked first, unless they go away and nobody else waits for it. isPatient is false if
// they only read. The caller holds looks.mu.
func (r *Runtime) beginLook(c store.Connection, last *looked, limit time.Duration, isPatient bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return false
	}
	if isPatient && last.isEmpty { // so this one gets there too, and what others have read since says nothing about all of it
		limit, last.search = math.MaxInt64, nil
	}
	ctx, stop := context.WithCancel(r.running)
	now := &looking{done: make(chan struct{}), long: make(chan struct{}), stop: stop, limit: limit}
	last.running = now
	r.work.Go(func() {
		defer stop()
		begun, goOn := time.Now(), sync.OnceFunc(func() { close(now.long) })
		s, folder := last.search, wire.Location{Connection: c.BuildsOn[0].Connection, Path: c.BuildsOn[0].Path}
		if s == nil {
			s = r.newSearch(folder)
		}
		s.isSettled = c.Settled
		key, err := r.lenses.KeyOf(c)
		state := wire.LookState("")
		if err == nil {
			state, err = s.until(ctx, 0, []*lens.Key{key}, []int{0})
		}
		if state == wire.LookUnknown && len(s.todo) > 0 && limit > 0 {
			goOn()
			state, err = s.until(ctx, limit, []*lens.Key{key}, []int{0})
		}
		// An empty folder settles the password, and somebody can have written into those that an earlier look has seen. So one look has to see
		// all of them, however long that takes, and not for somebody who only reads.
		if last.search != nil && !c.Settled && state == wire.LookEmpty {
			if state = wire.LookUnknown; isPatient {
				goOn()
				s = r.newSearch(folder)
				state, err = s.until(ctx, math.MaxInt64, []*lens.Key{key}, []int{0})
			}
		}
		r.looks.mu.Lock()
		defer r.looks.mu.Unlock()
		now.state, now.err = state, err
		last.running, last.state, last.at, last.took, last.search = nil, state, time.Now(), time.Since(begun), nil
		last.isEmpty = last.isEmpty || state == wire.LookEmpty
		if state == wire.LookUnknown && len(s.todo) > 0 {
			last.search = s
		}
		close(now.done)
	})
	return true
}

// canTry reports whether something in the folder of a connection can say that its password is wrong. If only the names are encrypted, and
// everybody can read them, nothing can.
func canTry(c store.Connection) bool {
	keepsContent, _ := strconv.ParseBool(c.Options["no_data_encryption"])
	return !keepsContent || c.Options["filename_encryption"] == "" || c.Options["filename_encryption"] == "standard"
}

// Encryption looks once more at the folder of a saved connection with its own password, whatever was found there before. After LookUnknown it
// goes on where the last look has ended. A password that fits is settled. It is "" for everything that is not encrypted.
func (r *Runtime) Encryption(ctx context.Context, id string) (wire.LookState, error) {
	state := wire.LookState("")
	err := r.withVault(id, func(c store.Connection) (err error) {
		if state = wire.LookPlain; canTry(c) {
			state, err = r.stateOf(ctx, c, math.MaxInt64, func(*looked) bool { return false })
		}
		if state == wire.LookFits && !c.Settled {
			// Whatever else keeps the store from noting that, the answer is right, and the first change tries it again.
			if err := r.store.Settle(c); err != nil && wire.CodeOf(err) == wire.CodeChanged {
				return errStale
			}
		}
		return r.belowOf(ctx, c, err)
	})
	return state, err
}

// belowOf returns the error of a look: if it is about the connection below, it names that.
func (r *Runtime) belowOf(ctx context.Context, c store.Connection, err error) error {
	if err == nil {
		return nil
	}
	place, placeErr := r.lenses.Below(ctx, wire.Location{Connection: c.ID}, wire.Folder)
	if placeErr != nil {
		return err
	}
	return place.Error(err)
}

// MayChange returns an error if one of the encrypted folders on the way to a place has a password with which nothing may be written:
// wrong_password, which goes away with another password, or cannot_write if the password is settled. seals is true for what makes a new file
// with content, and only that can be refused with a settled one. Before it says yes, each password on the way is settled in the store.
//
// It asks the server until the answer was that the password fits, and then not again until Invalidate, which concerns all that need the
// changed connection. For everything without a password it is nil, and asks nobody.
func (r *Runtime) MayChange(ctx context.Context, at wire.Location, seals bool) error {
	return r.eachVault(ctx, at, func(c store.Connection) error {
		err := r.mayWrite(ctx, c, at, seals)
		if err != nil || c.Settled {
			return err
		}
		if err = r.store.Settle(c); err != nil && wire.CodeOf(err) == wire.CodeChanged {
			return errStale
		}
		return err
	})
}

// eachVault calls do for each encrypted folder on the way to a place. The one at the server comes first, because without its password
// nobody can say anything about the others.
func (r *Runtime) eachVault(ctx context.Context, at wire.Location, do func(c store.Connection) error) error {
	ids, err := r.lenses.Passes(ctx, at) // not Depends, which leaves out what a locked store does not tell
	if err != nil {
		return err
	}
	for _, id := range slices.Backward(ids) {
		if err := r.withVault(id, do); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runtime) mayWrite(ctx context.Context, c store.Connection, at wire.Location, seals bool) error {
	if c.Settled && !seals || !canTry(c) {
		return nil
	}
	state, err := r.stateOf(ctx, c, r.limits.changes, func(l *looked) bool {
		// All others can take many lists, and a transfer has many files. In an empty folder, somebody else can begin at any moment. But if it
		// has taken long to see all of it, whoever was sent away meanwhile has to get the answer: the first folders are as old as that anyway.
		isRecent := c.Settled && l.state != wire.LookEmpty && l.state != wire.LookMissing && time.Since(l.at) < r.limits.looked
		return l.state == wire.LookFits || isRecent || !c.Settled && l.state == wire.LookEmpty && time.Since(l.at) < l.took
	})
	if err != nil {
		return r.belowOf(ctx, c, err)
	}
	if state == wire.LookMissing && !c.Settled {
		if err := r.needFolder(ctx, c); err != nil {
			return err
		}
	}
	switch {
	case state == wire.LookUnknown && !c.Settled:
		return aboutVault(c, at, wire.CodeWrongPassword, "Nothing that filebridge could read in “%s” so far shows whether its password is right, so nothing was written yet. Check the connection to look further.", c.Label)
	case state == wire.LookPlain && !c.Settled:
		return aboutVault(c, at, wire.CodeWrongPassword, "There are files in the folder of “%s”, and none of them is encrypted, so nothing was written. Move them out of it first, or remove the connection and make a new encrypted folder.", c.Label)
	case state != wire.LookWrong && state != wire.LookOther:
		return nil
	case c.Settled && state == wire.LookOther:
		return aboutVault(c, at, wire.CodeCannotWrite, "The files in the folder of “%s” were written with other settings, so nothing new is written there. What was deleted through it can still be put back.", c.Label)
	case c.Settled:
		return aboutVault(c, at, wire.CodeCannotWrite, "Nothing in the folder of “%s” opens with its password any more, so nothing new is written there. If its files are damaged, delete them, and copy them again. What was deleted through it can still be put back.", c.Label)
	case state == wire.LookOther:
		return aboutVault(c, at, wire.CodeWrongPassword, "The password of “%s” is right, but the files were written with other settings. Nothing was written. Remove the connection, and open the folder once more.", c.Label)
	}
	return r.wrongPassword(c, at)
}

// wrongPassword returns the error for a password that opens nothing, unless somebody has entered another one meanwhile: whoever waits for
// that would not hear of it any more.
func (r *Runtime) wrongPassword(c store.Connection, at wire.Location) error {
	if now, err := r.store.Connection(c.ID); err == nil && !maps.Equal(now.Options, c.Options) {
		return errStale
	}
	return aboutVault(c, at, wire.CodeWrongPassword, "This is not the password of “%s”, or its second password is missing or wrong. Nothing was written. Enter the right one, and everything that waits goes on.", c.Label)
}

// aboutVault makes an error that names the encrypted folder, unless it is the connection that was asked for.
func aboutVault(c store.Connection, at wire.Location, code wire.Code, format string, args ...any) error {
	err := wire.Errorf(code, format, args...)
	if c.ID != at.Connection {
		err.Details = &wire.Details{Connection: c.ID}
	}
	return err
}

// fits returns wrong_password if one of the encrypted folders on the way to a place has a password that opens nothing there. It settles
// nothing, and asks the server even less than MayChange: a settled password is never the reason, and any answer is good for a while. If the
// folder is not the connection of the place, the details name it, and so they do for MayChange.
func (r *Runtime) fits(ctx context.Context, at wire.Location) error {
	return r.eachVault(ctx, at, func(c store.Connection) error {
		if c.Settled || !canTry(c) {
			return nil
		}
		state, err := r.stateOf(ctx, c, 0, func(l *looked) bool {
			return l.state == wire.LookFits || time.Since(l.at) < max(r.limits.looked, l.took)
		})
		if err == nil && state == wire.LookWrong {
			return r.wrongPassword(c, at)
		}
		return r.belowOf(ctx, c, err)
	})
}

// ListOf returns the list that a server has given for a place as the user sees it. The error is wrong_password if nothing in it opens
// because of that, and never an empty folder.
func (r *Runtime) ListOf(ctx context.Context, p lens.Place, l wire.Listing) (wire.Listing, error) {
	shown := p.List(l)
	if p.IsSealed() && isStrange(p, shown) {
		if err := r.fits(ctx, p.Asked); err != nil {
			return wire.Listing{}, err
		}
	}
	return shown, nil
}

// isStrange reports whether names in a list look encrypted and do not open, or open to noise, and none that opens says that the password is right.
func isStrange(p lens.Place, l wire.Listing) bool {
	looks := false
	for _, e := range l.Entries {
		if e.Kind != wire.Foreign && p.Proves(e) {
			return false
		}
		looks = looks || e.Kind == wire.Foreign && p.LooksWritten(e.Name) || e.Kind != wire.Foreign && p.IsNoise(e)
	}
	return looks
}

// ErrorAt returns the error of a call at a server as the user has to see it. The first place is that to which the error belongs, and the
// others are those that its text can name too. With a wrong password nothing is found and nothing opens, so before it says that, it finds
// out whether that is the reason.
func (r *Runtime) ErrorAt(ctx context.Context, err error, places ...lens.Place) error {
	if places[0].IsSealed() && err != nil && (wire.CodeOf(err) == wire.CodePathNotFound || errors.Is(err, lens.ErrDamaged)) {
		if wrong := r.fits(ctx, places[0].Asked); wrong != nil {
			return wrong
		}
	}
	return places[0].Error(err, places[1:]...)
}

// needFolder returns path_not_found for an encrypted folder that is not there, unless its server makes folders with the first file in them.
// Nothing can be written then, so its password must not be settled: perhaps its disk comes back with files of another one.
func (r *Runtime) needFolder(ctx context.Context, c store.Connection) error {
	place, err := r.lenses.Below(ctx, wire.Location{Connection: c.ID}, wire.Folder)
	if err != nil {
		return err
	}
	isMade := false
	err = r.UseSoon(ctx, r.Anywhere(place.Connection), func(_ context.Context, b *Backend) error {
		isMade = !b.Fs.Features().CanHaveEmptyDirectories
		return nil
	})
	if err == nil && !isMade {
		err = wire.Errorf(wire.CodePathNotFound, "the folder of “%s” is not there", c.Label)
	}
	return err
}
