package rcl

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"path"
	"slices"
	"strings"
	"time"

	own "github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
)

// One look reads at most so many lists, and the beginning of so many files.
const (
	mostLists = 20
	mostFiles = 20
)

// firstBlock is how many bytes of a stored file have the first block that a password can open. A file of leastBlock bytes has none.
const (
	leastBlock = 48
	firstBlock = 32 + 64<<10 + 16
)

// search looks at what is in a folder that is perhaps encrypted, and in the folders in it, until the password is certain. It changes
// nothing. It can go on later with the folders that it has not seen.
type search struct {
	r      *Runtime
	folder wire.Location
	todo   []string // folders that nobody has listed yet, as paths in the connection; the next one is the last
	all    []*seen  // without what does not count
	// opener is the password that has opened a block, as its number in what run has got, or -1.
	opener    int
	isSettled bool // the password of a saved connection, with which something was written already
	isFound   bool // nobody has given a password, and something is encrypted
	isMissing bool
	isUnsure  bool // something could not be read
	hasOurs   bool // see wire.Look.Ours
	reads     int  // of files whose names open
	others    int  // of all other files
}

// seen is a file or a folder that a list has shown.
type seen struct {
	wire.Entry
	above    string // the name of its folder, or "" in the folder of the search itself
	isOurs   bool   // an unfinished copy of filebridge: it can speak for a password, but it is no file of the user
	isRead   bool
	isUnread bool // its beginning could not be read, and that says nothing about the password
	// What reading has shown. If somebody is still writing it, all of these are false, and it does not count.
	isPlain   bool // it does not begin like an encrypted file, although it is large enough
	isSealed  bool // it has a block, and none of the passwords has opened that
	isOpened  bool // the opener has opened its first block
	isGrowing bool
	length    int64 // how much was read
}

func (r *Runtime) newSearch(folder wire.Location) *search {
	return &search{r: r, folder: folder, todo: []string{folder.Path}, opener: -1}
}

// run goes on with the search. keys are for the names, and those of one password are together: owner says which password each belongs to.
// Without keys it only finds out whether something is encrypted.
func (s *search) run(ctx context.Context, keys []*lens.Key, owner []int) error {
	s.reads, s.others = 0, 0
	for lists := 0; lists < mostLists && len(s.todo) > 0 && !s.saysAll(keys); lists++ {
		folder := s.todo[len(s.todo)-1]
		found, err := s.list(ctx, folder)
		if err != nil {
			return err
		}
		s.todo = s.todo[:len(s.todo)-1]
		var folders, others []string
		for _, e := range found {
			if e.Kind == wire.Folder {
				if len(keys) == 0 || opensAny(keys, e) {
					folders = append(folders, e.Path)
				} else {
					others = append(others, e.Path) // a path through it leads nowhere, but it can say something about the password
				}
			}
		}
		slices.Reverse(folders)
		s.todo = append(append(s.todo, others...), folders...)
		most, more := mostFiles-s.reads, mostFiles-s.others // or plain files would use up what those that can be ours need
		if len(s.todo) > 0 {
			most, more = (most+1)/2, (more+1)/2 // the rest is for the files in there
		}
		s.isFound = len(keys) == 0 && slices.ContainsFunc(found, looksWritten)
		if s.oddFiles(keys) > 1 { // reading more of them says nothing, but the name of a file further down still can
			continue
		}
		if err := s.try(ctx, inOrder(found, keys, most, more), keys, owner); err != nil {
			return err
		}
	}
	return s.leaveOutGrowing(ctx)
}

// saysAll reports whether nothing that is still to come can say more: something is encrypted, if that was the question, or a password has
// opened a file, and a name says that it belongs to this folder.
func (s *search) saysAll(keys []*lens.Key) bool {
	return s.isFound || s.opener >= 0 && s.oddFiles(keys) == 0
}

// until goes on with run for up to a time, as long as nothing says whether the first key is right and there are folders left. It also ends when
// another key has settled it: run does nothing any more then, and this would ask it again and again until the time is over.
func (s *search) until(ctx context.Context, limit time.Duration, keys []*lens.Key, owner []int) (wire.LookState, error) {
	for begun := time.Now(); ; {
		if err := s.run(ctx, keys, owner); err != nil {
			return "", err
		}
		if state := s.judge(keys[0], s.opener >= 0).state; state != wire.LookUnknown || len(s.todo) == 0 || s.saysAll(keys) || time.Since(begun) >= limit {
			return state, nil
		}
	}
}

func opensAny(keys []*lens.Key, e *seen) bool {
	return slices.ContainsFunc(keys, func(k *lens.Key) bool { _, ok := k.Opens(e.above, e.Name, e.Kind); return ok })
}

// list reads one folder, and returns what counts in it.
func (s *search) list(ctx context.Context, folder string) (found []*seen, err error) {
	var listing wire.Listing
	err = s.r.mayEnter(ctx, wire.Location{Connection: s.folder.Connection, Path: folder})
	if wire.CodeOf(err) == wire.CodeBadRequest && folder != s.folder.Path {
		s.isUnsure = true // it shows a server, and what is there is no part of this folder
		return nil, nil
	} else if err == nil {
		listing, err = s.r.List(ctx, s.folder.Connection, folder)
	}
	switch code := wire.CodeOf(err); {
	case err == nil:
	case folder == s.folder.Path && code == wire.CodePathNotFound:
		s.isMissing = true
		return nil, nil
	case folder != s.folder.Path && isAboutFolder(code):
		s.isUnsure = s.isUnsure || code == wire.CodeRemoteDenied || code == wire.CodeRemoteError // and otherwise it has gone away
		return nil, nil
	default:
		return nil, err
	}
	s.isUnsure = s.isUnsure || listing.Lost != "" || len(listing.Dead) > 0 // the disk to which such a link leads can come back
	above := ""
	if folder != s.folder.Path {
		above = path.Base(folder)
	}
	for _, e := range listing.Entries {
		one := &seen{Entry: e, above: above}
		switch {
		case own.IsTemporary(e.Name) && e.Kind == wire.Folder: // in which a file of ours begins, and nothing in it has bytes
			s.hasOurs = true
			continue
		case own.IsTemporary(e.Name):
			s.hasOurs, one.isOurs = true, true
		case e.Kind == wire.Folder && own.IsTrash(e.Name):
			if !s.hasOurs {
				trash, err := s.r.List(ctx, s.folder.Connection, e.Path)
				s.hasOurs = err != nil || len(trash.Entries) > 0 || !trash.Complete // who cannot read it does not know
			}
			continue
		case own.IsJunk(e.Name):
			continue
		}
		found = append(found, one)
	}
	s.all = append(s.all, found...)
	return found, nil
}

// mayEnter asks MayEnter about a folder.
func (r *Runtime) mayEnter(ctx context.Context, at wire.Location) error {
	if r.MayEnter == nil {
		return nil
	}
	place, err := r.lenses.Below(ctx, at, wire.Folder)
	if err != nil || place.Parts != nil {
		return err
	}
	return place.Error(r.MayEnter(ctx, place.Location))
}

// isAboutFolder reports whether an error of a list says something about the folder, and not about its connection. The look goes on without it.
func isAboutFolder(code wire.Code) bool {
	return slices.Contains([]wire.Code{wire.CodePathNotFound, wire.CodeNotAFolder, wire.CodeRemoteDenied, wire.CodeRemoteError}, code)
}

// canHaveBlock reports whether a file can be large enough to try a password on it.
func (e *seen) canHaveBlock() bool {
	return (e.Kind == wire.File || e.isOurs && e.Kind == wire.Foreign) && (e.Size == nil || *e.Size > leastBlock)
}

// inOrder returns the files that a look tries: first those whose names open, and then all others, each time spread over all sizes. A few
// small files of somebody else say nothing about a hundred others.
func inOrder(all []*seen, keys []*lens.Key, most, others int) (some []*seen) {
	var first, second []*seen
	for _, e := range all {
		switch {
		case !e.canHaveBlock() || e.isRead:
		case !e.isOurs && opensAny(keys, e):
			first = append(first, e)
		default:
			second = append(second, e)
		}
	}
	some = spread(first, most)
	return append(some, spread(second, others)...)
}

func spread(all []*seen, most int) (some []*seen) {
	if most <= 0 {
		return nil
	}
	size := func(e *seen) int64 {
		if e.Size == nil {
			return 0
		}
		return *e.Size
	}
	slices.SortStableFunc(all, func(a, b *seen) int { return cmp.Compare(size(b), size(a)) })
	if len(all) <= most {
		return all
	}
	for i := range most {
		some = append(some, all[i*(len(all)-1)/max(most-1, 1)])
	}
	return some
}

// isRenamed reports whether another program has added something to an encrypted name, in front of it or behind it, as in “Copy of …” and
// “… (1)”. Behind a readable one it can also be the ending of other settings.
func isRenamed(e *seen, k *lens.Key) bool {
	for i := range e.Name {
		if k.KeepsNames() && hasEnding(e.Name[i:]) {
			continue
		}
		for _, part := range []string{e.Name[:i], e.Name[i:]} {
			if shown, ok := k.Opens(e.above, part, e.Kind); ok && (k.Proves(shown) || !k.HidesNames()) {
				return true
			}
		}
	}
	return false
}

// hasEnding reports whether what stands behind a readable name can be or have an ending that rclone was told to add, such as .enc: all of
// them begin with a dot. It can also belong to the name, as in “backup.bin.001”.
func hasEnding(behind string) bool { return strings.Contains(behind, ".") }

// oddFiles returns how many files have opened although their names do not. That can be other settings, or somebody has given a file a name of
// their own. So it is 0 as soon as any other name opens.
func (s *search) oddFiles(keys []*lens.Key) (count int) {
	if s.opener < 0 {
		return 0
	}
	for _, e := range s.all {
		if e.isOurs {
			continue
		}
		for _, k := range keys {
			shown, ok := k.Opens(e.above, e.Name, e.Kind)
			if ok && (e.Kind != wire.Folder || shown != e.Name) || e.isOpened && isRenamed(e, k) { // everybody can read the others
				return 0
			}
		}
		if e.isOpened {
			count++
		}
	}
	return count
}

func looksWritten(e *seen) bool {
	return !e.isOurs && e.Kind != wire.Foreign && lens.LooksWritten(e.Name)
}

// try reads how some files begin, until a password opens one of them.
func (s *search) try(ctx context.Context, files []*seen, keys []*lens.Key, owner []int) error {
	for _, e := range files {
		if s.isFound {
			break
		}
		begin, err := s.read(ctx, e, firstBlock)
		if err != nil {
			return err
		}
		if !e.isOurs && opensAny(keys, e) {
			s.reads++
		} else {
			s.others++
		}
		if e.length = int64(len(begin)); e.length <= leastBlock {
			continue
		}
		e.isPlain = !lens.HasHead(begin)
		// Somebody can still be writing an unfinished copy, also this engine: as long as its first block is not whole, no password opens it.
		e.isSealed = !e.isPlain && (!e.isOurs || e.length == firstBlock)
		s.isFound = e.isSealed && len(keys) == 0
		for i, k := range keys {
			if i > 0 && owner[i] == owner[i-1] {
				continue // the settings change nothing about the content
			}
			if opens, _ := k.OpensBlock(begin); opens && (s.opener < 0 || s.opener == owner[i]) {
				s.opener, e.isOpened, e.isSealed = owner[i], true, false
				break
			}
		}
		if s.opener >= 0 && s.oddFiles(keys) != 1 {
			break
		}
	}
	return nil
}

// read returns the first bytes of a file as the connection has them. A file that cannot be read, or not any more, says nothing. The error is
// one of the connection.
func (s *search) read(ctx context.Context, e *seen, most int64) ([]byte, error) {
	e.isRead = true
	place, err := s.r.lenses.Below(ctx, wire.Location{Connection: s.folder.Connection, Path: e.Path}, wire.File)
	if err != nil {
		return nil, err
	}
	if s.r.MayEnter != nil {
		err = s.r.MayEnter(ctx, place.Location)
	}
	if wire.CodeOf(err) == wire.CodeBadRequest { // a link can lead to a file in a folder that shows a server
		e.isUnread = true
		return nil, nil
	} else if err != nil {
		return nil, place.Error(err)
	}
	on, err := s.r.OnDrive(place.Location)
	if err != nil {
		return nil, place.Error(err)
	}
	var stored []byte
	err = s.r.UseSoon(ctx, on.Connection, func(ctx context.Context, b *Backend) error {
		o, _, err := b.Find(ctx, on.Path)
		if err != nil {
			return err
		}
		end := place.Upto(most) - 1
		if size := o.Size(); size > 0 { // some services refuse to go beyond it
			end = min(end, size-1)
		}
		in, err := OpenAlone(ctx, o, &fs.RangeOption{Start: 0, End: end})
		if err != nil {
			return err
		}
		stored, err = io.ReadAll(io.LimitReader(in, place.Upto(most)))
		return errors.Join(err, in.Close())
	})
	switch code := wire.CodeOf(err); code {
	case wire.CodePathNotFound, wire.CodeRemoteError, wire.CodeRemoteDenied:
		if err != nil {
			e.isUnread = code != wire.CodePathNotFound
			return nil, nil
		}
	}
	if err != nil {
		return nil, place.Error(on.Error(err))
	}
	plain, err := place.Open(bytes.NewReader(stored))
	if err != nil {
		return nil, nil
	}
	begin := make([]byte, most)
	n, _ := io.ReadFull(plain, begin) // what does not open says nothing
	return begin[:n], nil
}

// leaveOutGrowing takes away what a file has said that somebody is still writing: as long as its first block is not whole, the right password
// does not open it either.
func (s *search) leaveOutGrowing(ctx context.Context) error {
	folders := map[string][]*seen{}
	for _, e := range s.all {
		if e.isSealed && e.length < firstBlock {
			folder := e.Path[:max(strings.LastIndexByte(e.Path, '/'), 0)]
			folders[folder] = append(folders[folder], e)
		}
	}
	if s.opener >= 0 || s.isFound || len(folders) == 0 {
		return nil
	}
	select {
	case <-time.After(s.r.limits.growing):
	case <-ctx.Done():
		return endError(ctx)
	}
	for folder, files := range folders {
		listing, err := s.r.List(ctx, s.folder.Connection, folder)
		if err != nil && (folder == s.folder.Path || !isAboutFolder(wire.CodeOf(err))) { // see list
			return err
		}
		for _, e := range files {
			i := slices.IndexFunc(listing.Entries, func(now wire.Entry) bool { return now.Path == e.Path && now.Kind == e.Kind })
			if i < 0 || !isSameSize(listing.Entries[i].Size, e.Size) || e.Size != nil && *e.Size != e.length {
				e.isGrowing, e.isSealed = true, false
				s.isUnsure = true // so nobody takes the folder for an empty one
			}
		}
	}
	return nil
}

func isSameSize(a, b *int64) bool { return a == b || a != nil && b != nil && *a == *b }

// verdict is what a search says about one key.
type verdict struct {
	state wire.LookState
	names []wire.LookName
	// entries is how many things are in the folder itself, and foreign how many of them do not open.
	entries, foreign int64
	first            string // the first of those
	inside           string // the highest folder in which names open, if none in the folder itself does
}

// judge says what the search has found. k is nil if there is no password, and opens says that it has opened a block.
func (s *search) judge(k *lens.Key, opens bool) (v verdict) {
	var files, proven, looks, blocks, odd int
	isPlain := false // the name of a file opens, but nothing in it is sealed
	isTried := true  // every file that was chosen has said something
	for _, e := range s.all {
		if e.isSealed {
			blocks++
		}
		isTried = isTried && !e.isUnread
		if e.isOurs || e.isGrowing {
			continue
		}
		isIn := e.above == ""
		if isIn {
			v.entries++
		}
		if e.Kind != wire.Folder {
			files++
		}
		if k != nil {
			if shown, ok := k.Opens(e.above, e.Name, e.Kind); ok {
				if e.Kind != wire.Folder {
					isPlain = isPlain || e.isPlain && k.Proves(shown)
				}
				if k.Proves(shown) && shown != e.Name {
					proven++
				}
				if folder := path.Dir(e.Path); !isIn && k.Proves(shown) && shown != e.Name && (v.inside == "" || strings.Count(folder, "/") < strings.Count(v.inside, "/")) {
					v.inside = folder
				}
				if len(v.names) < 5 && shown != e.Name {
					v.names = append(v.names, wire.LookName{Written: e.Name, Shown: shown})
				}
				continue
			}
			if isIn {
				if v.foreign++; v.first == "" {
					v.first = e.Name
				}
			}
		}
		if looksWritten(e) {
			looks++
		}
	}
	if v.foreign < v.entries {
		v.inside = ""
	}
	if opens {
		odd = s.oddFiles([]*lens.Key{k})
	}
	switch {
	case s.isMissing:
		v.state = wire.LookMissing
	case opens && !k.KeepsContent() && odd == 1 && len(s.todo) > 0: // a name further down can still open
		v.state = wire.LookUnknown
	case opens && (k.KeepsContent() || odd > 0):
		v.state = wire.LookOther
	case opens:
		v.state = wire.LookFits
	case proven > 0 && (k.KeepsContent() || s.isSettled): // what does not open is damaged, as after a power failure, and can be replaced
		v.state = wire.LookFits
	case proven > 0 && blocks == 0 && isPlain:
		v.state = wire.LookOther
	case proven > 0 && blocks == 0:
		v.state = wire.LookFits
	case blocks > 0 || looks > 0:
		if v.state = wire.LookWrong; k == nil {
			v.state = wire.LookEncrypted
		}
	case len(s.todo) > 0 || s.isUnsure || !isTried:
		v.state = wire.LookUnknown
	case files > 0:
		v.state = wire.LookPlain
	default:
		v.state = wire.LookEmpty
	}
	return v
}
