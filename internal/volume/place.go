package volume

import (
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// placeLimit is how long the disk with the place of a volume may take. onMac is how many times as long that is there for whoever wants to have a volume or to mount
// it: whoever looks at a place waits while macOS takes a dead folder away from it, and a Mac with much to do has said nothing about any folder for six seconds (tried).
const (
	placeLimit = 3 * time.Second
	onMac      = 7
)

const (
	// Closed is the mode of a folder that the engine has made, whenever nothing is mounted there. Every look into it is an error then. A
	// program that mirrors a folder which is only empty deletes its copies, and one that writes there believes that the file is at the server.
	Closed fs.FileMode = 0
	// ToMount is its mode for the moment in which the front mounts there, and toLook for that in which the engine looks whether it is empty.
	ToMount fs.FileMode = 0o300
	toLook  fs.FileMode = 0o400
	// maxName is in characters, like that of the label of a connection.
	maxName = 100
	// maxFileName is how many bytes the usual disks take in a name.
	maxFileName = 255
)

// spot is a folder at which the system asks a volume.
type spot struct {
	path  string // without links, but for a closed folder as it was when that was made
	v     *volume
	isOff bool // nothing is mounted there. It counts only as long as it is closed: somebody can have opened it, and uses it.
	// real returns where the closed folder is now, see realPlace. The first call for one of several asks the disks of all of them.
	real func() string
}

// spotAt returns the spot with a path, which must be without links. It asks other disks only if this can be a closed folder from there.
func spotAt(path string, spots []spot) (at spot, ok bool) {
	i := slices.IndexFunc(spots, func(s spot) bool { return SamePlace(s.path, path) && (!s.isOff || isClosed(path)) })
	if i < 0 {
		i = slices.IndexFunc(spots, func(s spot) bool {
			return s.isOff && sameName(filepath.Base(s.path), filepath.Base(path)) && isClosed(path) && SamePlace(s.real(), path)
		})
	}
	if i < 0 {
		return spot{}, false
	}
	return spots[i], true
}

// MountedIn returns the names a local listing must get from the mount table. Looking up a child with stat could ask this process for an answer.
func (s *Service) MountedIn(folder string) map[string]bool {
	all := s.spots()
	if len(all) == 0 {
		return nil
	}
	if real, err := filepath.EvalSymlinks(folder); err == nil {
		folder = real
	}
	var names map[string]bool
	for _, at := range all {
		if SamePlace(filepath.Dir(at.path), folder) {
			if names == nil {
				names = map[string]bool{}
			}
			names[filepath.Base(at.path)] = true
		}
	}
	return names
}

// spots are those of all volumes that are mounted, wherever the system has them at the moment.
func (s *Service) spots() (all []spot) {
	type found struct {
		v     *volume
		live  *live
		place string
	}
	var mounted []found
	s.mu.Lock()
	for _, v := range s.volumes {
		if v.live != nil || v.coming != "" {
			mounted = append(mounted, found{v, v.live, v.coming})
		}
	}
	s.mu.Unlock()
	for _, f := range mounted {
		if f.place != "" {
			all = append(all, spot{path: f.place, v: f.v})
		}
		if f.live != nil {
			for _, place := range f.live.mounted.Places() {
				all = append(all, spot{path: place, v: f.v})
			}
		}
	}
	return all
}

// closedSpots are the folders that the engine has made for volumes that are off, without that of except. Whoever needs those of mounted
// volumes too gets them after these, and looks at them first: a volume can be mounted in between.
func (s *Service) closedSpots(except *volume) (all []spot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, v := range s.volumes {
		if v != except && v.isOurs && v.live == nil && v.coming == "" && !s.isElsewhere(v.place) {
			all = append(all, spot{path: v.place, v: v, isOff: true})
		}
	}
	places := sync.OnceValue(func() []string { return s.realPlaces(all) })
	for i := range all {
		all[i].real = func() string { return places()[i] }
	}
	return all
}

// realPlaces asks all disks at the same time, because several of them can be silent.
func (s *Service) realPlaces(closed []spot) []string {
	mounted, places := s.spots(), make([]string, len(closed))
	var asking sync.WaitGroup
	for i, one := range closed {
		asking.Go(func() { places[i] = s.realPlace(one, mounted) })
	}
	asking.Wait()
	return places
}

// realPlace is that of a volume that is off, without the links that have come on the way to it: somebody has moved the folder above it to a
// larger disk, and has put a link in its place. It is empty if such a link leads into a volume that is mounted, because the engine never asks
// its own mounts. A link in the place itself is not followed. Every move and every deletion of a folder asks for it. So a disk that has not
// answered is left alone for a while, and then this is the place as it was.
func (s *Service) realPlace(one spot, mounted []spot) string {
	s.mu.Lock()
	isSilent := time.Since(one.v.silent) < silentFor
	s.mu.Unlock()
	if isSilent {
		return one.path
	}
	var place string
	err := s.onDisk(one.path, func(context.Context) error {
		if isBehind(filepath.Dir(one.path), mounted) {
			return nil
		}
		above, err := filepath.EvalSymlinks(filepath.Dir(one.path))
		place = filepath.Join(above, filepath.Base(one.path))
		return err
	})
	if wire.CodeOf(err) == wire.CodeRemoteTimeout {
		s.mu.Lock()
		one.v.silent = time.Now()
		s.mu.Unlock()
	}
	if err != nil {
		return one.path
	}
	return place
}

// isClosed reports whether there is a folder that nobody can look into, see Closed.
func isClosed(place string) bool {
	info, err := os.Lstat(place)
	return err == nil && info.IsDir() && info.Mode().Perm() == Closed
}

// enter goes to a path link by link, as the system does, and stops where it enters one of the spots: whoever asks there or below waits
// for this engine, and if the engine ends in that moment, nobody can end the one who waits. rest are the names below that spot.
func enter(path string, spots []spot) (in spot, rest []string, ok bool) {
	const mostLinks = 255 // as in the standard library
	if len(spots) == 0 {
		return spot{}, nil, false
	}
	here, names := string(filepath.Separator), strings.Split(path, "/")
	for links := 0; len(names) > 0; {
		name := names[0]
		names = names[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			here = filepath.Dir(here)
			continue
		}
		next := filepath.Join(here, name)
		if at, ok := spotAt(next, spots); ok {
			var leavesAgain bool
			if rest, names, leavesAgain = below(names); !leavesAgain {
				return at, rest, true
			}
			continue // here is the folder above
		}
		info, err := os.Lstat(next)
		if err != nil {
			return spot{}, nil, false // the system does not get further either
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			here = next
			continue
		}
		target, err := os.Readlink(next)
		if links++; err != nil || links > mostLinks {
			return spot{}, nil, false
		}
		if filepath.IsAbs(target) {
			here = string(filepath.Separator)
		}
		names = append(strings.Split(target, "/"), names...)
	}
	return spot{}, nil, false
}

// isBehind reports whether a path leads to one of some spots, or below it. A folder above the place of a volume can have become a link to that.
func isBehind(path string, spots []spot) bool {
	_, _, is := enter(path, spots)
	return is
}

// below takes the names below a volume as they stand, because no volume shows links. leaves says that they lead out of it again, and then
// left are those that come after that.
func below(names []string) (rest, left []string, leaves bool) {
	for i, name := range names {
		switch {
		case name == "" || name == ".":
		case name != "..":
			rest = append(rest, name)
		case len(rest) == 0:
			return nil, names[i+1:], true
		default:
			rest = rest[:len(rest)-1]
		}
	}
	return rest, nil, false
}

// Behind returns a function for questions of one moment, or nil if there is no volume to ask about. It returns the place at a server for
// an absolute path of this computer, if that is the place of a volume, or below one. The volume can also be off: then its folder is closed,
// and what was said about it holds, but nobody can read there. It follows links itself, and asks the system about nothing at or below a
// place at which something is mounted. As every look at a disk it can take long. The table of mounts is read only once for all questions:
// a transfer asks before each step.
func (s *Service) Behind() func(path string) (v wire.Volume, at wire.Location, ok bool) {
	closed := s.closedSpots(nil)
	spots := append(s.spots(), closed...)
	if len(spots) == 0 {
		return nil
	}
	enter := func(path string) (in spot, rest []string, ok bool) { return enter(path, spots) }
	if letters := s.letters(); letters != nil {
		enter = drives{spots, letters.Leads, linkAt}.enter
	}
	return func(path string) (v wire.Volume, at wire.Location, ok bool) {
		in, rest, ok := enter(path)
		if !ok {
			return wire.Volume{}, wire.Location{}, false
		}
		s.mu.Lock()
		v = in.v.plain()
		if l := in.v.live; l != nil && l.mountErr != nil {
			// Reserve the place but refuse a transfer through it. Nobody has
			// confirmed that what the user sees there comes from this server.
			v.State = wire.VolumeOff
		}
		s.mu.Unlock()
		at = wire.Location{Connection: v.Connection, Path: v.Path}
		for _, name := range rest {
			if s.cfg.Listed != nil {
				name = s.cfg.Listed(name)
			}
			at.Path = strings.TrimPrefix(at.Path+"/"+name, "/")
		}
		return v, at, true
	}
}

// Holds returns a volume that is mounted somewhere in a folder, or at it, or one that is off and has its closed folder there. The path must
// be without links.
func (s *Service) Holds(folder string) (v wire.Volume, ok bool) {
	closed := s.closedSpots(nil)
	for _, one := range append(s.spots(), closed...) {
		place := one.path
		if one.isOff {
			place = one.real()
		}
		if isWithin(place, folder) && (!one.isOff || isClosed(place)) {
			s.mu.Lock()
			defer s.mu.Unlock()
			return one.v.plain(), true
		}
	}
	return wire.Volume{}, false
}

// onDisk runs work that asks a disk of this computer. A disk that does not answer keeps nobody waiting for longer than placeLimit. Then f
// can go on, so nobody may look at what it writes, and it may not change anything any more, see tooLate.
func (s *Service) onDisk(place string, f func(ctx context.Context) error) error {
	return s.onDiskFor(s.cfg.placeLimit, place, f)
}

// onDiskOf is onDisk for the place of a volume that somebody wants to have or to mount.
func (s *Service) onDiskOf(place string, f func(ctx context.Context) error) error {
	limit := s.cfg.placeLimit
	if s.makesFolders() {
		limit *= onMac
	}
	return s.onDiskFor(limit, place, f)
}

func (s *Service) onDiskFor(limit time.Duration, place string, f func(ctx context.Context) error) error {
	ctx, cancel := context.WithTimeout(s.running, limit)
	done := make(chan error, 1)
	go func() {
		defer cancel()
		done <- f(ctx)
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	select {
	case err := <-done: // it has just ended, and that has ended ctx
		return err
	default:
	}
	if s.running.Err() != nil {
		return errClosing
	}
	return tooLate(ctx, place)
}

// tooLate is an error if nobody waits any more for work that has to do with a place. All who have waited for a disk get their answers at the
// same moment, and then the next try can be at work there, or the volume is removed.
func tooLate(ctx context.Context, place string) error {
	if ctx.Err() == nil {
		return nil
	}
	return wire.Errorf(wire.CodeRemoteTimeout, "The disk with %s does not answer.", place).WithField("place")
}

func badPlace(format string, args ...any) error {
	return wire.Errorf(wire.CodeBadRequest, format, args...).WithField("place")
}

func isMountedAt(place string) error {
	return badPlace("Something else is mounted at %s. Unmount that first, or choose another place.", place)
}

// checkPlace returns a place without links, and whether there is nothing yet. It asks the disk. except is the volume that gets the place,
// or nil if it is new, and closed are the spots of the others, from closedOthers.
func (s *Service) checkPlace(ctx context.Context, place string, at wire.Location, except *volume, closed []spot) (real string, isMissing bool, err error) {
	if !filepath.IsAbs(place) || strings.ContainsRune(place, 0) {
		return "", false, badPlace("%q is not a full path. Write it from its beginning, such as /home/ada/NAS.", place)
	}
	place = filepath.Clean(place)
	inOther := func(other string) error {
		return badPlace("%s is in the folder of “%s”, or has it in it. Choose another folder.", place, other)
	}
	isTaken := func(other string) error {
		return wire.Errorf(wire.CodeExists, "%s is the folder of “%s” already. Choose another one.", place, other).WithField("place")
	}
	if in, rest, ok := enter(place, append(s.spots(), closed...)); ok && len(rest) == 0 {
		return "", false, isTaken(s.nameOf(in.v))
	} else if ok {
		return "", false, inOther(s.nameOf(in.v))
	}
	if s.cfg.Folder != "" && filepath.Dir(place) == filepath.Clean(s.cfg.Folder) {
		switch err := os.Mkdir(filepath.Dir(place), 0o700); {
		case errors.Is(err, fs.ErrExist):
			if err := isNoFolder(filepath.Dir(place)); err != nil {
				return "", false, err
			}
		case err != nil:
			return "", false, badPlace("cannot make the folder %s: %w", filepath.Dir(place), err)
		}
	}
	real, err = filepath.EvalSymlinks(place)
	if errors.Is(err, fs.ErrNotExist) {
		if _, err := os.Lstat(place); err == nil {
			return "", false, badPlace("%s is a link that leads nowhere. Choose a folder.", place)
		}
		above, err := filepath.EvalSymlinks(filepath.Dir(place))
		if errors.Is(err, fs.ErrNotExist) {
			return "", false, badPlace("There is no folder %s. Make it first, or choose another place.", filepath.Dir(place))
		} else if err != nil {
			return "", false, badPlace("cannot use %s: %w", place, err)
		}
		real, isMissing = filepath.Join(above, filepath.Base(place)), true
	} else if err != nil {
		return "", false, badPlace("cannot use %s: %w", place, err)
	}

	s.mu.Lock()
	var others []row
	for _, other := range s.volumes {
		if other != except {
			others = append(others, other.row)
		}
	}
	s.mu.Unlock()
	for _, other := range others { // without the lock, because on a Mac this can ask a disk
		if SamePlace(other.place, real) {
			return "", false, isTaken(other.name)
		} else if isWithin(real, other.place) || isWithin(other.place, real) {
			return "", false, inOther(other.name)
		}
	}
	if err := notAllowed(real, isMissing); err != nil {
		return "", false, err
	}
	if s.cfg.MayUse != nil {
		if err := s.cfg.MayUse(ctx, real); err != nil {
			return "", false, wire.AboutField(err, "place")
		}
	}
	if s.cfg.Shows != nil {
		shown, err := s.cfg.Shows(at)
		if err != nil {
			return "", false, err
		}
		for _, folder := range shown {
			if without, err := filepath.EvalSymlinks(folder); err == nil {
				folder = without
			}
			if isWithin(real, folder) {
				return "", false, badPlace("%s is in the folder that it would show, so it would contain itself. Choose another place.", real)
			}
		}
	}
	if isMissing {
		return real, true, nil
	}
	isOurs := s.isOwn(real, except)
	if !isOurs && s.makesFolders() {
		return "", false, isThereAt(real)
	}
	if err := checkEmpty(ctx, real, isOurs); err != nil {
		return "", false, err
	}
	if s.makesFolders() && !isShut(real) { // somebody has given programs a right to it
		return "", false, staysOpen(real)
	}
	return real, false, nil
}

// makesFolders reports whether only a folder that the engine has made can be the place of a volume, see Limited.
func (s *Service) makesFolders() bool {
	f, ok := s.cfg.Front.(Limited)
	return ok && f.MakesFolders()
}

// isThereAt is the error for a place where something is that the engine has not made. Nobody looks into it, and nothing of it is changed.
func isThereAt(place string) error {
	info, err := os.Lstat(place)
	switch {
	case err != nil:
		return badPlace("cannot use %s: %w", place, err)
	case !info.IsDir():
		return badPlace("%s is not a folder. Choose a place where nothing is yet.", place)
	case isOtherDisk(place, info):
		return isMountedAt(place)
	}
	return badPlace("%s is there already, and on a Mac filebridge has to make this folder itself. If the engine was killed, programs would see your own folder there again, and one that mirrors it would delete all its copies. Choose another place, or delete the folder if nothing is in it.", place)
}

// closedOthers are the closed spots for checkPlace. It has asked the disks of the other volumes already: one of them can be silent, and the
// disk with the place that is checked has only a short time.
func (s *Service) closedOthers(except *volume) []spot {
	closed := s.closedSpots(except)
	if len(closed) > 0 {
		closed[0].real()
	}
	return closed
}

// isNoFolder returns an error if the usual folder of the volumes is a file. Whoever has put the program into the home folder has one there,
// and does not guess that this is in the way.
func isNoFolder(folder string) error {
	info, err := os.Stat(folder)
	if err != nil || info.IsDir() {
		return nil // whoever goes on finds out what is wrong
	}
	if program, err := os.Executable(); err == nil {
		if own, err := os.Stat(program); err == nil && os.SameFile(own, info) {
			return badPlace("%s is the program filebridge itself, so there can be no folder with this name. Move the program to another folder, such as ~/.local/bin, or choose another place.", folder)
		}
	}
	return badPlace("%s is a file, so there can be no folder with this name. Give the file another name, or choose another place.", folder)
}

// isOwn reports whether the engine has made a folder that exists, for this volume or for one of which nobody knows any more: with its mode,
// such a folder can only be left over from a list of volumes that was lost, and nobody could use it otherwise.
func (s *Service) isOwn(place string, v *volume) bool {
	if v != nil {
		s.mu.Lock()
		r := v.row
		s.mu.Unlock()
		if r.isOurs && r.place == place && (!s.makesFolders() || hasOwnMode(place)) {
			return true
		}
		// The disk with the last place can be one that does not answer. It is asked only if this can be the folder from there.
		if hasOwnMode(place) {
			if own, ok := s.folder(&r); ok && own == place {
				return true
			}
		}
	}
	if !isClosed(place) || isBehind(s.cfg.Folder, s.spots()) {
		return false
	}
	folder, err := filepath.EvalSymlinks(cmp.Or(s.cfg.Folder, "/"))
	return err == nil && filepath.Dir(place) == folder
}

// folder returns where the folder is that the engine has made for a volume. A link can have come on the way to it since. What is there then
// can also be a folder of the user, and ok is only true if it has a mode that the engine gives. Where the engine makes all folders, that counts
// without a link too: somebody can have put his own there, or has opened this one, and then it is his. A link in the place itself is never followed,
// and neither is one into a volume that is mounted: the engine never asks its own mounts.
func (s *Service) folder(r *row) (place string, ok bool) {
	if !r.isOurs || isBehind(filepath.Dir(r.place), s.spots()) {
		return "", false
	}
	above, err := filepath.EvalSymlinks(filepath.Dir(r.place))
	if err != nil {
		return "", false
	}
	place = filepath.Join(above, filepath.Base(r.place))
	return place, place == r.place && !s.makesFolders() || hasOwnMode(place)
}

// hasOwnMode reports whether there is a folder with a mode that the engine gives.
func hasOwnMode(place string) bool {
	info, err := os.Lstat(place)
	return err == nil && info.IsDir() && slices.Contains([]fs.FileMode{Closed, toLook, ToMount}, info.Mode().Perm())
}

// checkEmpty makes sure that a folder which exists has nothing in it and belongs to this user: a mount hides what is below it. One that the
// engine has made is closed afterwards, also if a crash has left it open.
func checkEmpty(ctx context.Context, place string, isOurs bool) error {
	info, err := os.Lstat(place)
	switch {
	case err != nil:
		return badPlace("cannot use %s: %w", place, err)
	case !info.IsDir():
		return badPlace("%s is not a folder. Choose an empty folder, or one that does not exist yet.", place)
	case isOurs:
		return closeOwn(ctx, place)
	case isOfOthers(info):
		return badPlace("%s belongs to another user of this computer. Choose a folder of your own.", place)
	}
	isUsed, err := hasFiles(place)
	switch {
	case err != nil:
		return badPlace("cannot use %s: %w", place, err)
	case isUsed:
		return badPlace("There are files in %s already, which are on this computer and not at the server. Choose an empty folder.", place)
	}
	return nil
}

func hasFiles(place string) (bool, error) {
	folder, err := os.Open(place)
	if err != nil {
		return false, err
	}
	defer folder.Close()
	return hasMore(folder)
}

// hasMore reports whether an open folder has anything that nobody has read yet, besides what the system puts there by itself.
func hasMore(folder *os.File) (bool, error) {
	for {
		names, err := folder.Readdirnames(1)
		if err == io.EOF {
			return false, nil
		}
		if err != nil || !slices.Contains(ofTheSystem, names[0]) {
			return err == nil, err
		}
	}
}

// closeOwn closes a folder that the engine has made. It is an error if something is in it. If the user has opened it for that, it stays as it
// is: he can be at work there.
func closeOwn(ctx context.Context, place string) error {
	own, err := OpenOwn(place)
	if err != nil {
		return cannotUse(place, err)
	}
	defer own.Close()
	info, err := own.Stat()
	if err != nil {
		return cannotUse(place, err)
	}
	isOpen := info.Mode().Perm()&0o700 == 0o700
	inOpen := badPlace("There are files in %s, which are on this computer and not at the server. Move them to another folder.", place)
	if isOpen {
		if folder, err := own.Open(); err == nil {
			isUsed, _ := hasMore(folder)
			folder.Close()
			if isUsed {
				return inOpen
			}
		}
	}
	if err := tooLate(ctx, place); err != nil {
		return err
	}
	if !isOpen && own.closesEmpty() {
		return nil
	}
	var folder *os.File
	if err = own.Chmod(toLook); err == nil {
		folder, err = own.Open()
	}
	err = cmp.Or(err, own.Chmod(Closed)) // before the look, because whoever opens it now finds an empty folder
	if folder != nil {
		defer folder.Close()
	}
	if err != nil {
		return cannotUse(place, err)
	}
	switch isUsed, err := hasMore(folder); {
	case err != nil:
		return cannotUse(place, err)
	case !isUsed:
		return nil
	case isOpen: // something has come in between
		_ = own.Chmod(info.Mode())
		return inOpen
	}
	return badPlace("There are files in %s, which are on this computer and not at the server. This folder is closed while nothing is mounted there. Open it with chmod 700, and move them to another folder.", place)
}

// cannotUse passes an error on that says already what is wrong with a place.
func cannotUse(place string, err error) error {
	if _, ok := errors.AsType[*wire.Error](err); ok {
		return err
	}
	return badPlace("cannot use %s: %w", place, err)
}

// makePlace makes the folder of a volume.
func (s *Service) makePlace(ctx context.Context, place string) error {
	if err := tooLate(ctx, place); err != nil {
		return err
	}
	if err := os.Mkdir(place, Closed); err != nil {
		return badPlace("cannot make the folder %s: %w", place, err)
	}
	if s.makesFolders() && !isShut(place) {
		_ = syscall.Rmdir(place)
		return staysOpen(place)
	}
	return nil
}

// isShut reports whether programs can neither look into a folder that is closed, nor find out that a name is not there. The mode does not say that on a Mac:
// on some disks, such as exFAT, every folder is open for everybody, and an access list counts before the mode. A new folder can get one from the folder above.
func isShut(place string) bool {
	if os.Geteuid() == 0 { // who can look into everything
		return isClosed(place)
	}
	folder, err := os.Open(place)
	if err == nil {
		folder.Close()
	}
	_, inside := os.Lstat(filepath.Join(place, "a"))
	return isClosed(place) && errors.Is(err, fs.ErrPermission) && errors.Is(inside, fs.ErrPermission)
}

func staysOpen(place string) error {
	return badPlace("Programs could look into %s while nothing is mounted there, and would take it for an empty folder: its disk cannot close a folder, or an access list gives them the right to look. Choose another place, such as in your home folder.", place)
}

// protect puts the folder that the engine has made for a volume back into the state in which it has to be while nothing is mounted there.
// A crash can have left it open, or not made yet.
func (s *Service) protect(ctx context.Context, r row) {
	if !r.isOurs || s.isElsewhere(r.place) || isBehind(filepath.Dir(r.place), s.spots()) {
		return
	}
	switch info, err := os.Lstat(r.place); {
	case errors.Is(err, fs.ErrNotExist):
		_ = s.makePlace(ctx, r.place) // fails if the folder above it is gone, and the next mount says so
	case err == nil && info.IsDir() && info.Mode().Perm() != Closed:
		if place, ok := s.folder(&r); ok {
			_ = closeOwn(ctx, place) // the next mount says what is in the way
		}
	}
}

// cleanName removes the spaces around the name of a volume and checks the rest.
func cleanName(name string) (string, error) {
	name = strings.TrimSpace(name)
	problem := ""
	switch {
	case name == "":
		problem = "the folder needs a name"
	case utf8.RuneCountInString(name) > maxName || len(name) > maxFileName:
		problem = "the name is too long"
	case !utf8.ValidString(name):
		problem = "the name is not valid text"
	case strings.ContainsFunc(name, unicode.IsControl):
		problem = "the name contains a control character"
	case strings.Contains(name, "/"):
		problem = "the name must not contain a slash, because the folder gets it"
	case strings.HasPrefix(name, "."):
		problem = "the name must not begin with a dot, because file managers would hide the folder"
	default:
		return name, nil
	}
	return "", wire.Errorf(wire.CodeBadRequest, "%s", problem).WithField("name")
}

// nameFor makes a name out of a text that can have anything in it. It leaves room for a number behind it.
func nameFor(text string) string {
	text = strings.TrimSpace(strings.ToValidUTF8(text, "-"))
	text = strings.Map(func(r rune) rune {
		if r == '/' || unicode.IsControl(r) {
			return '-'
		}
		return r
	}, text)
	if strings.HasPrefix(text, ".") {
		text = "-" + text[1:]
	}
	const room = 8
	for utf8.RuneCountInString(text) > maxName-room || len(text) > maxFileName-room {
		_, size := utf8.DecodeLastRuneInString(text)
		text = text[:len(text)-size]
	}
	if text = strings.TrimSpace(text); text == "" {
		return "-"
	}
	return text
}
