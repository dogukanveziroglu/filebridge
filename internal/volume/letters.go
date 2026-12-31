package volume

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is about systems on which the place of a volume is a drive with a letter, see Lettered. Only the front asks the system about
// drives, so the tests run everywhere. See docs/design/volumes.md, section 13.

// letters returns the front if its places are drives, or nil.
func (s *Service) letters() Lettered {
	f, _ := s.cfg.Front.(Lettered)
	return f
}

// thing is what the user sees of a volume.
func (s *Service) thing() string {
	if s.letters() != nil {
		return "drive"
	}
	return "folder"
}

// driveOf returns a drive as the engine writes it, such as S:, from S:, s: or S:\. ok is false for everything else.
func driveOf(place string) (drive string, ok bool) {
	drive, rest, ok := names.CutDrive(strings.ReplaceAll(place, `\`, "/"))
	return drive, ok && rest == ""
}

// isElsewhere reports whether a place is one of another system: the list of the volumes can come from another computer.
func (s *Service) isElsewhere(place string) bool {
	_, isDrive := driveOf(place)
	return isDrive != (s.letters() != nil)
}

// newLetter checks a drive that somebody has chosen for a volume, or chooses one if place is empty. v is nil for a new volume.
func (s *Service) newLetter(ctx context.Context, place string, at wire.Location, v *volume) (drive string, err error) {
	has, err := s.letters().Drives()
	if err != nil {
		return "", wire.Errorf(wire.CodeInternal, "nobody can say which drives this computer has: %w", err)
	}
	others := map[string]string{} // the names of the volumes, also of those that are off
	s.mu.Lock()
	for _, other := range s.volumes {
		if other != v {
			others[other.place] = other.name
		}
	}
	s.mu.Unlock()
	if s.cfg.Shows != nil {
		if _, err := s.cfg.Shows(at); err != nil {
			return "", err
		}
	}
	mayUse := func(drive string) error {
		if s.cfg.MayUse == nil {
			return nil
		}
		return wire.AboutField(s.cfg.MayUse(ctx, drive), "place")
	}
	if place == "" {
		// From the end, as Windows does it for the drives of a network: a disk or a stick that somebody connects gets the first free letter.
		for letter := 'Z'; letter > 'C'; letter-- {
			drive = string(letter) + ":"
			if _, isTaken := has[drive]; !isTaken && others[drive] == "" && mayUse(drive) == nil {
				return drive, nil
			}
		}
		return "", badPlace("Every letter from D to Z belongs to a drive, or Windows keeps it for one. Name one that you do not need any more, such as S:.")
	}
	drive, ok := driveOf(place)
	if !ok {
		return "", badPlace("%s is not the letter of a drive, such as S:. On Windows, filebridge shows a server only as a drive: a folder would go away together with the engine, and a program that mirrors the folder above it would delete its copy of everything in it.", place)
	}
	is, isTaken := has[drive]
	switch {
	case others[drive] != "":
		return "", wire.Errorf(wire.CodeExists, "%s is the drive of “%s” already. Choose another letter.", drive, others[drive]).WithField("place")
	case isTaken && is.IsKept:
		return "", badPlace("Windows keeps %s for %s, which is not there now. Choose another letter, or disconnect that drive in the Explorer first.", drive, is.What)
	case isTaken && !is.IsAway:
		return "", badPlace("%s is %s. Choose another letter.", drive, is.What)
	}
	return drive, mayUse(drive)
}

// FreeDrives returns the drives that a new volume can get, with the one first that it gets if nobody names one. They are nil if the place of
// a volume is a folder on this system.
func (s *Service) FreeDrives() []string {
	letters := s.letters()
	if letters == nil {
		return nil
	}
	has, err := letters.Drives()
	free, away := []string{}, []string{}
	if err != nil {
		return free
	}
	s.mu.Lock()
	for _, v := range s.volumes {
		has[v.place] = Drive{}
	}
	s.mu.Unlock()
	for letter := 'Z'; letter > 'C'; letter-- {
		drive := string(letter) + ":"
		switch is, isTaken := has[drive]; {
		case !isTaken:
			free = append(free, drive)
		case is.IsAway && !is.IsKept:
			away = append(away, drive)
		}
	}
	return append(free, away...)
}

// movesHere gives a volume the usual place of this system if it has one of another: the list can come from another computer, and S: means
// nothing on Linux, as a folder means nothing here.
func (s *Service) movesHere(ctx context.Context, v *volume) error {
	s.mu.Lock()
	r := v.row
	s.mu.Unlock()
	if !s.isElsewhere(r.place) {
		return nil
	}
	free, err := s.place(ctx)
	if err != nil {
		return err
	}
	defer free()
	if r.place, r.isOurs, err = s.newPlace(ctx, "", r.name, r.at(), v); err != nil {
		return err
	}
	if err := s.save(r, false); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v.place, v.isOurs = r.place, r.isOurs
	s.announce(v.id)
	return nil
}

// drives finds out whether a path of Windows leads to one of some drives.
type drives struct {
	spots []spot
	leads func(drive string) string // see Lettered.Leads
	// link returns where something leads: a link or a junction, and "" for everything else. The error is fs.ErrNotExist if nothing is there.
	link func(path string) (target string, err error)
}

// enter is like the function of this name for folders. It goes to a path link by link, and stops where it comes to one of the drives, so nobody
// asks there. A drive has two names, S: and \\filebridge\NAS, and another drive can stand for one of them, or for a folder in it.
func (d drives) enter(path string) (in spot, rest []string, ok bool) {
	const mostLinks = 255 // as for folders
again:
	for range mostLinks {
		root, names := cutRoot(path)
		if in, rest, ok := d.at(root, names); ok {
			return in, rest, true
		}
		if drive, isDrive := driveOf(root); isDrive {
			if to := d.leads(drive); to != "" {
				path = to + `\` + strings.Join(names, `\`)
				continue
			}
		}
		here := root
		for i, name := range names {
			here += `\` + name
			target, err := d.link(here)
			if errors.Is(err, fs.ErrNotExist) && root != ofSystem {
				return spot{}, nil, false // the system does not get further either
			}
			if target == "" { // also if nobody may look at it: the system lets a program go through such a folder
				continue
			}
			switch above := here[:len(here)-len(name)-1]; {
			case strings.HasPrefix(target, `\\`), strings.HasPrefix(target, `\??\`), len(target) > 1 && target[1] == ':':
			case strings.HasPrefix(target, `\`): // the beginning of the same drive
				target = root + target
			default:
				target = above + `\` + target
			}
			path = target + `\` + strings.Join(names[i+1:], `\`)
			continue again
		}
		return spot{}, nil, false
	}
	return spot{}, nil, false
}

// ofSystem begins a path that has neither a drive nor a shared folder at its beginning, such as that of a disk without a letter.
const ofSystem = `\\?`

// at reports whether a path begins with one of the drives.
func (d drives) at(root string, names []string) (in spot, rest []string, ok bool) {
	for _, one := range d.spots {
		if strings.EqualFold(one.path, root) {
			return one, names, true
		}
		if root != ofSystem {
			continue
		}
		own := clean(strings.Split(one.path, `\`)) // somewhere in a path such as \\?\GLOBALROOT\Device\Mup\filebridge\NAS
		for i := range names {
			if end := i + len(own); end <= len(names) && slices.EqualFunc(own, names[i:end], strings.EqualFold) {
				return one, names[end:], true
			}
		}
	}
	return spot{}, nil, false
}

// cutRoot takes a full path of Windows apart: the drive or the shared folder at its beginning, such as S: or \\server\share, and the names
// below that. Windows takes . and .. out of a path before it looks at any link. For all other paths of the system, the root is ofSystem.
func cutRoot(path string) (root string, rest []string) {
	path = strings.ReplaceAll(path, "/", `\`)
	for _, before := range []string{`\\?\`, `\\.\`, `\??\`} {
		inside, found := strings.CutPrefix(path, before)
		if !found {
			continue
		}
		if _, isDrive := driveOf(inside[:min(2, len(inside))]); isDrive {
			path = inside
		} else if len(inside) > 4 && strings.EqualFold(inside[:4], `UNC\`) {
			path = `\\` + inside[4:]
		} else {
			return ofSystem, clean(strings.Split(inside, `\`))
		}
		break
	}
	if inside, isShared := strings.CutPrefix(path, `\\`); isShared {
		names := clean(strings.Split(inside, `\`))
		if len(names) < 2 {
			return `\\` + strings.Join(names, `\`), nil
		}
		return `\\` + names[0] + `\` + strings.TrimRight(names[1], ". "), names[2:]
	}
	if drive, isDrive := driveOf(path[:min(2, len(path))]); isDrive {
		return drive, clean(strings.Split(path[2:], `\`))
	}
	return "", clean(strings.Split(path, `\`))
}

func clean(all []string) (names []string) {
	for _, name := range all {
		switch name {
		case "", ".":
		case "..":
			names = names[:max(0, len(names)-1)]
		default:
			names = append(names, name)
		}
	}
	return names
}

// linkAt is drives.link for the disks of this computer.
func linkAt(path string) (target string, err error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) == 0 { // a junction is irregular
		return "", nil
	}
	target, _ = os.Readlink(path) // an online document is irregular too, and leads nowhere
	return target, nil
}

// Find returns the exact place at the server of what programs find at a path of this computer, which Behind has found to be at a place. Only
// where programs see other names than the server has, that asks it.
func (s *Service) Find(ctx context.Context, v wire.Volume, at wire.Location) (wire.Location, error) {
	s.mu.Lock()
	var found Finder
	if is := s.volumes[v.ID]; is != nil && is.live != nil {
		found, _ = is.live.mounted.(Finder)
	}
	s.mu.Unlock()
	below := strings.TrimPrefix(at.Path[min(len(v.Path), len(at.Path)):], "/")
	if found == nil || below == "" {
		return at, nil
	}
	names := strings.Split(below, "/")
	for i, name := range names {
		if s.cfg.Shown != nil {
			names[i] = s.cfg.Shown(name)
		}
	}
	path, err := found.Find(ctx, names)
	if err != nil {
		why := reasonOf(err)
		if why.Code == wire.CodePathNotFound || why.Code == wire.CodeNotAFolder {
			return at, nil // whoever uses the place finds that out too
		}
		unknown := wire.Errorf(why.Code, "Nobody can say now which file of “%s” that is: for Windows, names that differ only in case are one, and only the list of the server tells them apart. Try it again, or choose the file in its connection. %s", v.Name, why.Message)
		unknown.Details = why.Details // such as the question about a server key
		return at, unknown
	}
	at.Path = strings.Trim(v.Path+"/"+path, "/")
	return at, nil
}

// notes are what a user has to know about a drive.
func (s *Service) notes(v *volume, drive string) {
	if letters := s.letters(); letters != nil {
		for _, text := range letters.Notes(drive) {
			s.warn(v, text)
		}
	}
}

// goneText says that somebody else has taken a volume away.
func (s *Service) goneText() string {
	if s.makesFolders() { // there the system does it too, and nobody can say who it was
		return "Another program has unmounted this folder, or macOS has, which does that if filebridge stands still for half a minute."
	}
	return fmt.Sprintf("Another program has unmounted this %s.", s.thing())
}
