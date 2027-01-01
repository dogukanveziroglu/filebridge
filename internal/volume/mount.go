package volume

import (
	"cmp"
	"context"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file brings a volume into the file system and takes it out again.

// Mount returns when programs can use the folder.
func (s *Service) Mount(ctx context.Context, id string) (wire.Volume, error) {
	v, err := s.take(ctx, id)
	if err != nil {
		return wire.Volume{}, err
	}
	// It goes on if the client goes away, or nobody would know what has become of it.
	ended := make(chan error, 1)
	s.working.Go(func() {
		defer v.free()
		ended <- s.mount(v, false)
	})
	select {
	case err := <-ended:
		if err == nil {
			s.awaitAnswer(ctx, v)
		}
		return s.view(v), err
	case <-ctx.Done():
		return wire.Volume{}, wire.Errorf(wire.CodeInUse, "“%s” is still being mounted", s.nameOf(v))
	}
}

// Unmount returns when nothing is mounted there any more. in_use says which programs are in the way; with force, they are not.
func (s *Service) Unmount(ctx context.Context, id string, force bool) (wire.Volume, error) {
	v, err := s.take(ctx, id)
	if err != nil {
		return wire.Volume{}, err
	}
	defer v.free()
	s.mu.Lock()
	isOff := v.live == nil
	s.mu.Unlock()
	if isOff {
		if _, err := s.cleanUp(v); err != nil {
			return wire.Volume{}, err
		}
	}
	if err := s.unmount(ctx, v, force); err != nil {
		return wire.Volume{}, err
	}
	s.mu.Lock()
	comesBack := v.mounted
	s.mu.Unlock()
	if comesBack && s.noteSeen(v) { // it did not after a crash, and the next start would try it once more
		if err := s.setMounted(v, false); err != nil {
			return wire.Volume{}, err
		}
	}
	return s.view(v), nil
}

// comesBack mounts a volume at the start of the engine, for whoever has its turn, and gives that back. Right after a sign-in, a disk can be too
// busy for an answer in time, and nobody would ask for the volume once more.
func (s *Service) comesBack(v *volume, pauses []time.Duration) {
	err := s.mount(v, true)
	v.free()
	if err == nil {
		return
	}
	s.cfg.Logger.Warn("a volume has not come back", "volume", v.id, "error", err)
	if wire.CodeOf(err) == wire.CodeRemoteTimeout && len(pauses) > 0 {
		time.AfterFunc(pauses[0], func() { s.triesAgain(v, pauses[1:]) })
	}
}

// triesAgain is the next try of comesBack, unless somebody has done something with the volume meanwhile.
func (s *Service) triesAgain(v *volume, pauses []time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.isClosed || !v.isMissed || s.volumes[v.id] != v {
		return
	}
	if l := v.live; l != nil { // a late command is still being undone
		go func() {
			select {
			case <-l.gone:
				s.triesAgain(v, pauses)
			case <-s.running.Done():
			}
		}()
		return
	}
	select {
	case v.turn <- struct{}{}:
		s.working.Go(func() { s.comesBack(v, pauses) })
	default: // somebody is at work with it, and that can be just another name
		time.AfterFunc(time.Second, func() { s.triesAgain(v, pauses) })
	}
}

// mount is Mount for whoever has the turn of the volume. comesBack says that nobody has asked for it just now.
func (s *Service) mount(v *volume, comesBack bool) error {
	s.mu.Lock()
	now, isGoing := v.live, v.state == wire.VolumeStopping
	s.mu.Unlock()
	if now != nil && len(now.mounted.Places()) > 0 {
		if isGoing {
			return wire.Errorf(wire.CodeInUse, "“%s” is just being unmounted. Try again.", s.nameOf(v))
		}
		return now.mountErr
	}
	if now != nil { // somebody has unmounted it, and the front has not seen that yet
		s.finish(v, now)
	}
	s.mu.Lock()
	v.state, v.reason, v.warnings, v.isMissed = wire.VolumeStarting, nil, nil, false
	s.announce(v.id)
	left := v.left
	s.mu.Unlock()
	time.Sleep(s.cfg.closedFor - time.Since(left))
	mounted, err := s.show(v)
	keep := func() {}
	if mounted != nil {
		keep = sync.OnceFunc(s.cfg.Gates.Keep(v.at())) // a shutdown can race with finish
	} else if wire.CodeOf(err) != wire.CodeInUse {
		s.mu.Lock()
		r := v.row
		s.mu.Unlock()
		_ = s.onDisk(r.place, func(ctx context.Context) error { s.protect(ctx, r); return nil }) // a crash can have left it open
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v.coming = ""
	s.announce(v.id)
	if mounted == nil {
		v.state, v.reason, v.isMissed, v.space = wire.VolumeOff, reasonOf(err), comesBack, nil
		return err
	}
	l := &live{mounted: mounted, mountErr: err, keep: keep, gone: make(chan struct{})}
	v.state, v.live, v.isMissed = wire.VolumeOn, l, comesBack && err != nil
	s.working.Go(func() { s.follow(v, l) })
	if err == nil {
		s.asks(v)
	}
	return err
}

// asks finds out in the background whether the server lets anybody in, by a question about the folder of the volume. The volume waits
// until then. The caller holds the lock.
func (s *Service) asks(v *volume) {
	is := &question{done: make(chan struct{})}
	v.question = is
	go func() {
		defer func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			if v.question == is && v.live != nil { // or it would be news about a volume that is off, or removed
				s.announce(v.id)
			}
			close(is.done)
		}()
		if s.cfg.Locked != nil {
			if is.locked = s.cfg.Locked(); is.locked != nil {
				return // see StoreOpened
			}
		}
		_ = s.cfg.Gates.Ask(s.running, v.at(), func(ctx context.Context) error { // the gate learns from it
			_, err := s.cfg.Files.Look(ctx, v.at())
			return err
		})
	}()
}

// result does not wait. Without an answer, locked can say why.
func (q *question) result() (isAnswered bool, locked error) {
	select {
	case <-q.done:
		return q.locked == nil, q.locked
	default:
		return false, nil
	}
}

// awaitAnswer gives the server a moment to say whether it lets anybody in, for the answer to whoever has mounted the volume.
func (s *Service) awaitAnswer(ctx context.Context, v *volume) {
	s.mu.Lock()
	is := v.question
	s.mu.Unlock()
	timer := time.NewTimer(s.cfg.firstAnswer)
	defer timer.Stop()
	select {
	case <-is.done:
	case <-timer.C:
	case <-ctx.Done():
	}
}

// show checks everything once more, because much can have happened since the volume was made, and lets the front mount it.
func (s *Service) show(v *volume) (Mounted, error) {
	s.mu.Lock()
	r := v.row
	s.mu.Unlock()
	if err := s.cfg.Front.Problem(); err != nil {
		return nil, err
	}
	if err := s.movesHere(s.running, v); err != nil {
		return nil, err
	}
	s.mu.Lock()
	r = v.row
	s.mu.Unlock()
	if isOthers, err := s.cleanUp(v); isOthers {
		return nil, wire.Errorf(wire.CodeInUse, "Another engine of filebridge shows something in %s. Unmount it there first.", r.place)
	} else if err != nil {
		return nil, err
	}
	var place string // without the links that have come on the way since
	var isOurs bool
	closed := s.closedOthers(v)
	err := s.onDiskOf(r.place, func(ctx context.Context) (err error) {
		if s.letters() != nil {
			place, err = s.newLetter(ctx, r.place, r.at(), v)
			return err
		}
		real, isMissing, err := s.checkPlace(ctx, r.place, r.at(), v, closed)
		switch {
		case err != nil:
			return err
		case isMissing && !r.isOurs && !s.makesFolders():
			return badPlace("The folder %s is not there any more. Make it again, or choose another place.", r.place)
		}
		if !r.isOurs && s.makesFolders() { // the list comes from another computer. As with a new volume, the row comes first.
			if err := s.takesPlace(v); err != nil {
				return err
			}
		}
		if isMissing {
			err = s.makePlace(ctx, real)
		}
		place, isOurs = real, isMissing || s.isOwn(real, v)
		return err
	})
	if err != nil {
		return nil, err
	}

	s.mu.Lock()
	isClosed := s.isClosed
	v.coming = place
	s.mu.Unlock()
	if isClosed {
		return nil, errClosing
	}
	// From here on, a crash can leave a mount that nobody serves.
	if err := s.setMounted(v, true); err != nil {
		return nil, err
	}
	s.countsTop(r.at(), 1)
	mounted, err := s.cfg.Front.Mount(s.viewOf(v, r), Mount{Volume: r.id, Name: r.name, Place: place, IsOurs: isOurs})
	if mounted == nil {
		s.countsTop(r.at(), -1)
		s.noteMounted(v, r.mounted) // after a crash, the next start tries it once more
		return nil, err
	}
	// Keep the root protected even when the system could not undo a failed mount.
	if number := mounted.Number(); number != 0 {
		if err := s.fronts.add(r.id, number); err != nil {
			s.cfg.Logger.Warn("cannot write down a mount", "error", err)
		}
	}
	s.notes(v, place)
	return mounted, err
}

// cleanUp takes away what a crash has left of a volume that is off, because the start of the engine can have had too little time for it.
// isOthers says that another engine shows something there. That is not dead, and stays.
func (s *Service) cleanUp(v *volume) (isOthers bool, err error) {
	s.mu.Lock()
	place, left := v.place, v.leftover.Number
	s.mu.Unlock()
	number := left
	if s.fronts.isOfAnother(v.id, number) { // the system has given it to a mount of this engine
		number = 0
	}
	err = s.onDiskOf(place, func(context.Context) error {
		if err := s.cfg.Front.CleanUp(place, number); err != nil {
			return err
		}
		if s.makesFolders() { // while macOS takes a mount away, its table does not have that any more, and whoever looks at the place waits
			_, _ = os.Lstat(place)
		}
		return nil
	})
	if wire.CodeOf(err) == wire.CodeRemoteTimeout { // it can be the disk, but that has been there when the folder was made
		err = wire.Errorf(wire.CodeRemoteTimeout, "The system has not said in time that nothing is mounted at %s any more. After a crash, it can need some seconds to take that away. Try it again then.", place).WithField("place")
	}
	if isOthers = wire.CodeOf(err) == wire.CodeInUse; err != nil && !isOthers {
		return false, err
	}
	if left != 0 {
		if err := s.fronts.remove(v.id, left); err != nil {
			s.cfg.Logger.Warn("cannot write down that a dead mount is away", "error", err)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v.leftover = Leftover{}
	return isOthers, nil
}

// takesPlace writes down that the folder of a volume is one of the engine.
func (s *Service) takesPlace(v *volume) error {
	if err := s.write("UPDATE volumes SET ours = 1 WHERE id = ?", v.id); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v.isOurs = true
	return nil
}

func (s *Service) setMounted(v *volume, mounted bool) error {
	if err := s.write("UPDATE volumes SET mounted = ? WHERE id = ?", mounted, v.id); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v.mounted = mounted
	return nil
}

// noteMounted is setMounted for something that has happened already. If it cannot be written down, the next start finds nothing to clean up.
func (s *Service) noteMounted(v *volume, mounted bool) {
	if err := s.setMounted(v, mounted); err != nil {
		s.cfg.Logger.Error("cannot write down that a volume is not mounted", "volume", v.id, "error", err)
	}
}

// noteSeen writes down what programs have seen when a folder has gone, because they can go on for longer than the engine. If that fails, the row has
// to go on saying that the folder is mounted, as after a crash: then at least the next engine knows that it does not know it.
func (s *Service) noteSeen(v *volume) bool {
	if s.cfg.Writing == nil {
		return true
	}
	err := s.common.writing(s.cfg.Writing).savesSeen()
	if err != nil {
		s.cfg.Logger.Error("cannot write down which files programs have seen", "volume", v.id, "error", err)
	}
	return err == nil
}

// follow waits until a mount has gone, whoever has done that, and then until its front has ended.
func (s *Service) follow(v *volume, l *live) {
	select {
	case <-l.mounted.Gone():
	case <-s.running.Done(): // the engine could not take the mount away
		l.keep()
		return
	}
	s.finish(v, l)
	go func() {
		select {
		case <-l.mounted.Ended():
			s.countsTop(v.at(), -1)
			if number := l.mounted.Number(); number != 0 {
				if err := s.fronts.remove(v.id, number); err != nil {
					s.cfg.Logger.Warn("cannot write down the end of a mount", "error", err)
				}
			}
		case <-s.running.Done(): // the next engine may need the number, if this one cannot end
		}
	}()
}

// finish writes down that a mount has gone.
func (s *Service) finish(v *volume, l *live) {
	l.once.Do(func() {
		defer close(l.gone)
		l.keep()
		if s.noteSeen(v) { // before the row says that all ended well
			s.noteMounted(v, false)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		v.live, v.state, v.space, v.left = nil, wire.VolumeOff, nil, time.Now()
		switch {
		case l.isWanted:
			v.isMissed = false
		case l.mountErr != nil: // what it says holds only as long as something can be mounted there
			v.reason = &wire.ErrorPayload{Code: wire.CodeMountUnavailable, Message: "This computer could not mount the folder as it should, and has taken it away again. Try it once more."}
		default:
			why := ""
			if e, ok := l.mounted.(Explained); ok {
				why = e.WhyGone()
			}
			v.reason = &wire.ErrorPayload{Code: wire.CodeChanged, Message: cmp.Or(why, s.goneText())}
		}
		s.announce(v.id)
	})
	<-l.gone
}

// unmount is Unmount for whoever has the turn of the volume.
func (s *Service) unmount(ctx context.Context, v *volume, force bool) error {
	s.mu.Lock()
	l := v.live
	if l == nil {
		v.reason, v.isMissed = nil, false // the user wants it to be off
		s.announce(v.id)
		s.mu.Unlock()
		return nil
	}
	v.state, l.isWanted = wire.VolumeStopping, true
	l.going++
	s.announce(v.id)
	s.mu.Unlock()
	stays := func(err error) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if l.going--; v.live == l && l.going == 0 { // or another one is still at work, or has done it
			v.state, l.isWanted = wire.VolumeOn, false
			s.announce(v.id)
		}
		return err
	}
	if len(l.mounted.Places()) == 0 {
		s.finish(v, l)
		return nil
	}
	ended := make(chan error, 1)
	go func() { ended <- l.mounted.Unmount(force) }()
	timer := time.NewTimer(goneLimit)
	defer timer.Stop()
	for {
		select {
		case <-l.gone:
			return nil
		case err := <-ended:
			if err != nil {
				return stays(err)
			}
			ended = nil // the table can need a moment more
			continue
		case <-ctx.Done():
		case <-timer.C:
		}
		if ended != nil {
			go func() { // the answer still counts when it comes
				if err := <-ended; err != nil {
					_ = stays(err)
				}
			}()
		}
		return wire.Errorf(wire.CodeRemoteTimeout, "The system has not taken the %s of “%s” away yet.", s.thing(), s.nameOf(v))
	}
}

// warn adds a warning of the core, unless the user has it already.
func (s *Service) warn(v *volume, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if slices.Contains(v.warnings, text) {
		return
	}
	v.warnings = append(v.warnings[max(0, len(v.warnings)-mostWarnings+1):len(v.warnings):len(v.warnings)], text)
	s.announce(v.id)
}

// viewOf is what a front gets of a volume: a Writable only if programs can write there.
func (s *Service) viewOf(v *volume, r row) View {
	warn := func(text string) { s.warn(v, text) }
	if r.isReadOnly || s.cfg.Writing == nil {
		return &watched{NewView(s.common, r.at(), s.cfg.Shown, warn), s, v}
	}
	return &watchedWritable{NewWritable(s.common, s.cfg.Writing, r.id, r.at(), s.cfg.Shown, warn), s, v}
}

// watched is a view that remembers how much room there was when a program last asked, and watchedWritable the same for programs that write.
type watched struct {
	View
	service *Service
	v       *volume
}

func (w *watched) Space(ctx context.Context) wire.Space {
	return w.service.hasSpace(w.v, w.View.Space(ctx))
}

// Opened implements Noter.
func (w *watched) Opened(ctx context.Context, file Node, r Reader, by Program) {
	if v, ok := w.View.(Noter); ok {
		v.Opened(ctx, file, r, by)
	}
}

type watchedWritable struct {
	Writable
	service *Service
	v       *volume
}

func (w *watchedWritable) Space(ctx context.Context) wire.Space {
	return w.service.hasSpace(w.v, w.Writable.Space(ctx))
}

func (s *Service) hasSpace(v *volume, space wire.Space) wire.Space {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v.live == nil && v.coming == "" { // programs can use the folder before Mount has returned
		return space // the front goes on for a container that has a copy of the mount
	}
	if last := v.space; last == nil || !isSame(last.Total, space.Total) || !isSame(last.Free, space.Free) {
		v.space = &space
		s.announce(v.id)
	}
	return space
}

func isSame(a, b *int64) bool { return a == b || a != nil && b != nil && *a == *b }
