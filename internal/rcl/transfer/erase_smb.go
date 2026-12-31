package transfer

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"hash/crc32"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/cloudsoda/go-smb2"
)

// This file deletes for good on an SMB server, which is mostly some version of Samba.
//
// None of them says for certain what is a link. Before 4.22, and later with "wide links", Samba shows a link
// as what it leads to, and nobody can ask which version it is. 4.20 and 4.21 even delete what a link leads
// to when they shall delete the link. And no version shows that a disk is mounted in a folder. But two
// renames that cannot happen have answers that give it away:
//
//   - Give a folder the name of something in itself. Samba follows the links in the new name as it does
//     when it deletes, and compares the id of the folder that it arrives in. See inside.
//   - Give an empty folder of ours a name. Samba leaves that to its system, which puts a folder only in the
//     place of an empty one, and says whether there is a full one, something else, or a disk. See askAbout.
//
// A server whose answers are not these, as those of Windows, is left alone.
//
// If nothing has exactly the name in a request, Samba takes something whose name differs only in the case,
// and does not say so. So a request to delete something names only what the lists of this call have shown, and
// nothing is asked for twice. What is in no list, such as a link that leads nowhere, stays, also if it was chosen.
//
// First everything is read and asked about. Until then only a folder goes that has become empty since its list, and
// on XFS links get names of ours. Then exactly the names of the lists are deleted. A link disappears from the lists as
// soon as what it leads to is gone, and nobody could delete it any more.

// onSMB deletes things on an SMB server.
func (w *erasing) onSMB(ctx context.Context) error {
	return w.b.OnSMB(ctx, w.folder, func(share *rcl.SMBShare, below string) error {
		ctx, stop := context.WithCancelCause(ctx)
		defer stop(nil)
		err := (&smbErase{erasing: w, ctx: ctx, stop: stop, share: share, at: below}).run()
		if ctx.Err() != nil {
			if !w.Ask {
				w.files.reserved(w.Folder.Connection, w.folder).lost = map[string]time.Time{"": {}} // until it answers again, see Files.hear
			}
			return context.Cause(ctx)
		}
		return err
	})
}

// smbErase is one call of Erase. Its paths are those of the server.
//
// When the connection is lost, or nobody waits any more, ctx ends. After that nothing is sent but what deletes
// our own files, and the answer to every question is smbOver. No code may take that for a success.
type smbErase struct {
	*erasing
	ctx   context.Context
	stop  context.CancelCauseFunc
	share *rcl.SMBShare
	at    string    // the folder of the operation
	empty string    // an empty folder of ours in it
	full  smbStatus // see askFull
	// entered is the thing in which enter looks at the moment.
	entered *smbThing
	// isRecent says that the server shows its times as Samba has done since 4.23, and all of these delete a
	// link itself. But somebody can have changed an older one, so only the question about the folder of the user
	// depends on it, see prepare, and the text of a reason.
	isRecent bool
}

// smbName is a name in a folder, as a list has shown it.
type smbName struct {
	name       string
	isFolder   bool // or a link that the server shows as a folder
	isReadOnly bool
	size       int64
	mtime      time.Time
	link       smbLink
	in         []*smbName // of a folder
	unread     error      // why nobody knows what is in the folder
	isGone     bool
	stays      error // why it cannot be deleted
	// ours is a name of ours that a thing can get. isMoved says that something has one, and old is its name before that.
	ours, old string
	isMoved   bool
}

type smbLink uint8

const (
	noLink     smbLink = iota // or one that goes with the same request as a file
	shownLink                 // the server knows it as a link, and deletes only that
	hiddenLink                // the server says that it is a folder
	elsewhere                 // perhaps the server would delete what it leads to
)

func newSMBName(info os.FileInfo) *smbName {
	return &smbName{
		name: info.Name(), old: info.Name(), isFolder: info.IsDir(), isReadOnly: info.Mode()&0o200 == 0,
		size: info.Size(), mtime: info.ModTime(),
	}
}

// isStill reports whether a look shows what the list has shown. The time of a folder says nothing: a link looks like the
// one that it leads to.
func (n *smbName) isStill(info os.FileInfo) bool {
	return info.IsDir() == n.isFolder && (n.isFolder || info.Size() == n.size && info.ModTime().Equal(n.mtime))
}

// isTree reports whether removeFolder is for this name, and not removeFile.
func (n *smbName) isTree() bool { return n.isFolder && n.link == noLink && n.stays == nil }

// left returns why something is still there, at how many places, and whether something is gone.
func (n *smbName) left() (why error, places int, isPartly bool) {
	isPartly = n.isMoved
	for _, below := range n.in {
		err, more, isLess := below.left()
		if why == nil {
			why = err
		}
		places += more
		isPartly = isPartly || isLess || below.isGone
	}
	if n.stays != nil {
		return n.stays, 1, isPartly
	}
	return why, places, isPartly
}

// smbThing is a thing that the user has chosen, or something of ours that an earlier call has left.
type smbThing struct {
	*smbName
	info   os.FileInfo
	chosen *queue.Erased // or nil
	// hasChanged says that a question of enter has perhaps changed something in it.
	hasChanged bool
}

func (d *smbErase) run() error {
	if info, status := d.look(d.at); status == smbNotFound {
		return d.errNoFolder(wire.CodePathNotFound)
	} else if status == 0 && isSMBLink(info) {
		return d.errLed()
	}
	list, status := d.list(d.at)
	if status != 0 {
		return d.why(status, d.at)
	}
	seen, moved := make(map[string]os.FileInfo, len(list)), map[string]string{}
	var things []*smbThing
	for _, info := range list {
		name := info.Name()
		seen[name] = info
		switch id, isOurs := d.idIn(name); {
		case id != "": // an earlier call has begun with this thing
			moved[id] = name
		case isOurs:
			n := newSMBName(info)
			n.isMoved = true
			things = append(things, &smbThing{smbName: n, info: info})
		}
	}
	var missing, replaced []*queue.Erased // our empty folder has the name of these, because the last call ended then
	for i := range d.Things {
		t := &d.Things[i]
		// Exactly this spelling, because another thing can have the same name but for the case.
		name := d.share.OnServer(t.Name)
		isMoved := moved[t.ID] != ""
		if isMoved {
			name = moved[t.ID]
		}
		info := seen[name]
		switch {
		case info == nil:
			missing = append(missing, t)
			continue
		case !isMoved && d.isOurEmpty(name, info):
			replaced = append(replaced, t)
			continue
		}
		n := newSMBName(info)
		if n.isMoved, n.old = isMoved, d.share.OnServer(t.Name); !isMoved {
			n.ours = d.newName(t.ID)
		}
		things = append(things, &smbThing{smbName: n, info: info, chosen: t})
	}
	if d.Ask {
		if d.mayGoOn(things, list) {
			return errStillAtIt
		}
		things = nil
	}
	if len(things)+len(missing)+len(replaced) == 0 {
		return nil
	}
	file := d.newName("")
	defer func() {
		_ = d.share.Remove(smbPath(d.at, file))
		_ = d.share.Remove(d.empty)
	}()
	if status := cmp.Or(d.makeEmpty(), d.makeFile(smbPath(d.at, file))); status != 0 {
		if d.Ask {
			return nil // without them nobody can say what is gone
		}
		return d.errNoRoom(status)
	}
	if err := d.prepare(file); err != nil {
		return err
	}
	for _, t := range replaced {
		// The server can still have it open for the last connection. If somebody has put a file there by now, that cannot
		// take the place of a folder.
		path := smbPath(d.at, d.share.OnServer(t.Name))
		switch status := d.renamePatiently(path, d.empty); status {
		case 0:
			missing = append(missing, t)
		case smbNameTaken:
			d.stays(t, true, errCame(t.Name))
		default:
			d.stays(t, true, d.why(status, path))
		}
	}
	if err := d.lookAt(things, seen); err != nil {
		return err
	}
	for _, t := range things {
		if err := d.tellLinksIn(t); err != nil {
			return err
		}
	}
	return d.findMissing(append(missing, d.removeThings(things)...))
}

// mayGoOn reports whether the server still has to delete something for the last call. It does that when it closes the file,
// and if only the network has gone away, it can take minutes until it does. Another program can have the file open too, for as
// long as it likes, so nobody waits for more than goesOnFor. Without things, the question is about everything in the list.
func (d *smbErase) mayGoOn(things []*smbThing, list []os.FileInfo) bool {
	last := d.files.reserved(d.Folder.Connection, d.folder)
	if d.files.hear(d.Folder.Connection, last).isOver(goesOnFor) && !last.mayDelete() { // the last call can be from the engine before this one
		return false
	}
	var names []string
	for _, t := range things {
		if t.chosen != nil {
			names = append(names, t.name)
		}
	}
	if len(d.Things) == 0 {
		for _, info := range list {
			names = append(names, info.Name())
		}
	}
	var isPending atomic.Bool
	each(names, smbWorkers, func(name string) {
		if isPending.Load() {
			return
		}
		if _, status := d.look(smbPath(d.at, name)); status == smbDeletePending {
			isPending.Store(true)
		}
	})
	return isPending.Load()
}

// ownNames is how all names begin that this file gives to something in the folder of the operation.
func (d *smbErase) ownNames() string { return "fb-" + d.Operation + "-" }

// newName returns a name of ours, for something that helps, or for the thing with this ID.
func (d *smbErase) newName(id string) string {
	if itemID.MatchString(id) {
		id += "-"
	} else {
		id = ""
	}
	return d.ownNames() + id + strings.ToLower(rand.Text()[:10])
}

// idIn returns the ID of a thing in a name of ours, or "" if it has none.
func (d *smbErase) idIn(name string) (id string, isOurs bool) {
	rest, isOurs := strings.CutPrefix(name, d.ownNames())
	if !isOurs { // the thing of a user can have a hyphen in its name too
		return "", false
	}
	return rest[:max(strings.LastIndex(rest, "-"), 0)], true
}

// smbOurTime is the time that our empty folder shows in an operation, somewhere between 1981 and 2000. If a call ends
// while the folder has the name of a thing, see askMissing, the next one knows by it that this is not the thing. An empty
// folder of the user can have any time, but hardly just this one.
func smbOurTime(operation string) time.Time {
	const years = 19 * 365 * 24 * 60 * 60
	since := time.Date(1981, 1, 1, 0, 0, 0, 0, time.UTC)
	return since.Add(time.Duration(crc32.ChecksumIEEE([]byte(operation))%years) * time.Second)
}

// isOurEmpty reports whether something with the name of a thing is our empty folder.
func (d *smbErase) isOurEmpty(name string, info os.FileInfo) bool {
	if !info.IsDir() || info.ModTime().Sub(smbOurTime(d.Operation)).Abs() > 2*time.Second {
		return false
	}
	list, status := d.list(smbPath(d.at, name))
	return status == 0 && len(list) == 0
}

// prepare finds out whether the answers of this server mean something, and whether a link leads to the
// folder of the operation. file is one of ours in it.
func (d *smbErase) prepare(file string) error {
	if info, status := d.look(d.empty); status == 0 {
		stat, ok := info.Sys().(*smb2.FileStat)
		d.isRecent = ok && stat.ChangeTime.Sub(stat.LastWriteTime) > 24*time.Hour
	}

	// Where the system of the server has the rules of Unix, a folder never replaces a file.
	switch status := d.rename(d.empty, smbPath(d.at, file)); status {
	case smbNameTaken:
	case smbDenied, smbSharingViolation:
		return d.whyBusy(status, d.at)
	default:
		return errOtherServer
	}
	_, empty := splitSMB(d.empty)
	if answers, status := d.inside(d.at, d.at, []string{file, smbPath(empty, file)}); status != 0 {
		return d.why(status, d.at)
	} else if answers[0] != isInside || answers[1] == isInside {
		return errOtherServer
	}

	above, name := splitSMB(d.at)
	top, trash := splitSMB(above)
	isInTrash := queue.IsTrash(trash)
	folder := folderOf(d.folder)
	if isInTrash {
		folder = folderOf(folder)
	}
	// Other calls for the same trash ask the same questions, and TrashFolder looks at it. Samba refuses some of
	// these requests while another one has the trash open.
	leave, err := d.files.reserve(d.ctx, d.Folder.Connection, below(folder, queue.TrashName))
	if err != nil {
		return err
	}
	defer leave()
	isLink := d.isLink(above)
	if isLink && isInTrash {
		return d.errLed()
	}
	full := []string{d.at}
	if isInTrash {
		full = append(full, above)
	}
	for _, folder := range full { // there is something of ours in it
		switch status := d.renamePatiently(d.empty, folder); status {
		case smbNotEmpty:
		case smbNameTaken:
			return d.errLed()
		default:
			return d.whyBusy(status, folder)
		}
	}
	// Only Samba 4.20 and 4.21 need more than that. While the question is on its way, nobody else can read the
	// folder or rename something in it, so it is asked about the folder of the user only if it has to be. If the
	// server shows a link here, it would have shown one before.
	if !isLink && (isInTrash || !d.isRecent) {
		answers, status := d.inside(above, d.at, []string{name})
		switch {
		case status != 0:
			return d.whyBusy(status, above)
		case answers[0] == isInside:
		case d.isRecent:
			return d.whyBusy(answers[0], d.at)
		default:
			return d.errLed()
		}
	}
	if isInTrash && !d.isRecent && !d.isLink(top) {
		// Often nobody may ask this about the root of a share, and older versions have no answer if a link leads to
		// the folder. A new name shows that.
		answers, status := d.inside(top, d.at, []string{trash, d.newName("")})
		if status == 0 && answers[1] == isInside && answers[0] != isInside {
			return d.errLed()
		}
	}
	return nil
}

// lookAt finds out what the things are and what is in them, and why some of them have to stay. It deletes nothing but
// folders that have become empty since their list.
func (d *smbErase) lookAt(things []*smbThing, seen map[string]os.FileInfo) error {
	names := make([]*smbName, len(things))
	for i, t := range things {
		names[i] = t.smbName
	}
	if status := d.sort(d.at, names); status != 0 {
		return d.why(status, d.at)
	}
	byID := map[uint64][]string{}
	for name, info := range seen {
		byID[smbID(info)] = append(byID[smbID(info)], name)
	}
	for _, t := range things {
		if err := d.isAnother(t, t.info); err != nil && t.link != shownLink && t.stays == nil {
			// A link looks like what it leads to, and that can have changed.
			switch {
			case d.isLink(smbPath(d.at, t.name)):
				t.link = shownLink
			case t.isMoved && t.chosen != nil && d.beginsWith(t): // it has got the name in the place of the thing
				d.giveBack(d.at, t.smbName)
			default:
				t.stays = err
			}
		}
		if same := byID[smbID(t.info)]; len(same) > 1 && t.link != shownLink && t.stays == nil {
			d.checkDouble(t, same)
		}
		if t.isTree() {
			d.entered = t
			if err := d.enter(d.at, t.smbName); err != nil {
				t.in, t.stays = nil, err
			}
			d.entered = nil
		}
	}
	return nil
}

// beginsWith is begins for a thing, and for something of ours. When the connection is lost, nothing begins any more.
func (d *smbErase) beginsWith(t *smbThing) bool {
	return t == nil || t.chosen == nil || d.ctx.Err() == nil && d.begins(t.chosen.Name)
}

// tellLinksIn says which links are on the way to other entries of the trash that are inside of a thing. One of which
// nobody knows that it is a link leads to something beside it, and goes together with that.
func (d *smbErase) tellLinksIn(t *smbThing) error {
	if t.chosen == nil || t.stays != nil {
		return nil
	}
	stays, err := d.tellLinks(*t.chosen, func(path string) (bool, error) {
		n := t.smbName
		for name := range strings.FieldsFuncSeq(path, func(r rune) bool { return r == '/' }) {
			i := slices.IndexFunc(n.in, func(below *smbName) bool { return below.name == d.share.OnServer(name) })
			if i < 0 {
				return false, nil
			}
			n = n.in[i]
		}
		return n.link != noLink, nil
	})
	if stays != nil {
		t.in, t.stays = nil, stays
	}
	return err
}

// checkDouble looks at a thing that has the same id as others beside it. A link to a thing in the same folder
// does, and leads to the right folder too. If the server does not show which of them is the link, nobody knows
// what it deletes, and which one is gone then.
func (d *smbErase) checkDouble(t *smbThing, same []string) {
	if d.isLink(smbPath(d.at, t.name)) {
		t.link = shownLink
		return
	}
	for _, other := range same {
		if other != t.name && !d.isLink(smbPath(d.at, other)) {
			t.stays = afterAChange(wire.CodeCannotErase, "%q and %q beside it are the same thing for the server, and one of them can be a link to the other; put one of them back, and delete them one after the other", t.name, other)
			return
		}
	}
}

// isAnother returns an error if what the server says about a thing is not that of the one which the user has chosen.
func (d *smbErase) isAnother(t *smbThing, info os.FileInfo) error {
	switch isEmpty := !info.IsDir() && info.Size() == 0; {
	case t.isMoved && isEmpty: // our own file, see replace
		return nil
	case t.chosen == nil && info.IsDir(): // enter looks at what is in it
		return nil
	case t.chosen == nil: // nothing of ours has any content
		return errCame(t.name)
	}
	size, mtime := info.Size(), info.ModTime()
	found := wire.Entry{Kind: wire.File, Size: &size}
	if rcl.SaysTime(mtime) {
		found.MTime = &mtime
	}
	if info.IsDir() {
		found.Kind = wire.Folder
	}
	return d.check(*t.chosen, found)
}

// lookAgain finds out whether a chosen file is still there right before it goes. Since the list, somebody can have put
// another one in its place: many other things may have come before it.
func (d *smbErase) lookAgain(t *smbThing) {
	if t.chosen == nil || t.isMoved || t.stays != nil {
		return
	}
	path := smbPath(d.at, t.name)
	switch info, status := d.look(path); {
	case status == smbNotFound: // or a link that leads nowhere by now; the answer to the deletion tells
	case status != 0:
		t.stays = d.why(status, path)
	case !isSMBLink(info): // which looks like what it leads to
		t.stays = d.isAnother(t, info)
	}
}

// sort finds out which of the names in a folder are links, and which ones the server would follow to somewhere
// else. If nobody can find that out, status says why.
func (d *smbErase) sort(folder string, all []*smbName) (status smbStatus) {
	sideBySide(len(all), smbWorkers, func(i int) {
		path := smbPath(folder, all[i].name)
		switch {
		case !isSMBName(all[i].name):
			all[i].stays = wire.Errorf(wire.CodeCannotErase, "nobody can ask this server for %q, because Windows allows no such name; delete it on the server itself", d.shown(path))
		case all[i].isFolder && d.isLink(path):
			all[i].link = shownLink
		}
	})
	var rest []*smbName
	var names []string
	for _, n := range all {
		if n.link == noLink && n.stays == nil {
			rest, names = append(rest, n), append(names, n.name)
		}
	}
	answers, status := d.inside(folder, folder, names)
	if status != 0 {
		return status
	}
	sideBySide(len(rest), smbWorkers, func(i int) {
		path := smbPath(folder, rest[i].name)
		switch {
		case answers[i] == isInside:
		case d.isLink(path):
			rest[i].link = shownLink
		// Since 4.22, the answer is also no if another program has it open.
		case answers[i] == smbDeletePending || d.isRecent && answers[i] == smbDenied:
			rest[i].link, rest[i].stays = elsewhere, d.why(smbSharingViolation, path)
		default:
			rest[i].link, rest[i].stays = elsewhere, d.errLeads(path)
		}
	})
	return 0
}

// isSMBName reports whether a name can be a part of a path. Samba can be set up to show others as they are, and
// then a\b is something else.
func isSMBName(name string) bool {
	return !strings.ContainsFunc(name, func(r rune) bool { return r < ' ' || strings.ContainsRune(`\/:*?"<>|`, r) })
}

// isInside is the answer of inside for a name that leads to something directly in the folder.
const isInside smbStatus = smbSharingViolation

// inside finds out which names in a folder lead to something that is directly in this folder, after the server
// has followed all links. If it cannot be asked, status says why.
//
// The question is a rename of the folder to this name. A file of ours is open in below meanwhile, which is
// the folder or one in it. So Samba moves the folder nowhere, whatever the names lead to. If the server knows
// the folder as a link, it must not be asked, because it would move the link.
//
// Samba says yes with a sharing violation, because the folder of the new name is open for deletion, and up to
// 4.22.0 only the opens of this connection count. So only one folder at a time may be asked about. Later
// versions count those of others too, but they show what is a link.
func (d *smbErase) inside(folder, below string, names []string) (answers []smbStatus, status smbStatus) {
	if len(names) == 0 {
		return nil, 0
	}
	path := smbPath(below, d.newName(""))
	var file *smb2.File
	status = d.ask(func() (err error) {
		file, err = d.share.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		return err
	})
	if status != 0 {
		return nil, status
	}
	defer func() { // also when nobody waits any more, because the connection would keep it open
		_ = file.Close()
		_ = d.share.Remove(path)
	}()
	answers = make([]smbStatus, len(names))
	status = d.patiently(func() smbStatus {
		before := d.share.Sent()
		sideBySide(len(names), smbWorkers, func(i int) {
			answers[i] = d.rename(folder, smbPath(folder, names[i]))
		})
		// One request opens the folder, one asks, and one closes it again. If another program has the folder
		// open, the first one already gets the answer that means yes to the second.
		switch {
		case d.ctx.Err() != nil:
			return smbOver
		case d.share.Sent()-before == 3*uint64(len(names)):
			return 0
		case slices.Contains(answers, smbSharingViolation):
			return smbSharingViolation
		}
		return cmp.Or(append(answers, smbSharingViolation)...)
	})
	return answers, status
}

// patiently asks again for a moment if another program is in the way, because most of them only look. Samba
// says the same to somebody who has no right.
func (d *smbErase) patiently(question func() smbStatus) smbStatus {
	for try := time.Duration(1); ; try++ {
		status := question()
		switch status {
		case smbSharingViolation, smbDenied, smbDeletePending:
		default:
			return status
		}
		if try > 3 {
			return status
		}
		select {
		case <-time.After(try * 100 * time.Millisecond):
		case <-d.ctx.Done():
		}
	}
}

func (d *smbErase) renamePatiently(from, to string) smbStatus {
	return d.patiently(func() smbStatus { return d.rename(from, to) })
}

// askAbout asks the system of the server what has a name that the server shows as a folder:
//
//   - smbNotEmpty: a folder with something in it, on the same disk.
//   - 0: an empty folder. It is gone, and ours has its name until takeBack.
//   - smbNameTaken: a link. It can have got a name of ours in the same folder.
//   - smbDenied: a disk can be mounted there.
func (d *smbErase) askAbout(folder string, n *smbName) (status smbStatus) {
	// The folder can be empty by now, and nobody may wait for the answer any more.
	if !d.beginsWith(d.entered) {
		return smbOver
	}
	defer func() {
		if t := d.entered; t != nil && t.chosen != nil {
			if t.hasChanged = t.hasChanged || status == 0 || status == smbOver || n.isMoved; !t.hasChanged {
				d.rests(t.chosen.Name)
			}
		}
	}()
	path := smbPath(folder, n.name)
	status = d.rename(d.empty, path)
	if status != smbNameTaken {
		return status
	}
	switch full := d.askFull(); full {
	case smbNotEmpty:
		return smbNameTaken
	case smbNameTaken: // that can be a folder too
	default:
		return full
	}
	// A folder never takes the place of a file, and a link does. So does a file that somebody has put there since the
	// list, see replace. It keeps this name, because Samba could take a similar one for the old one, and a look before
	// that would need more requests. The name has no ID, because at first the file is not the thing.
	name := d.newName("")
	file := smbPath(folder, name)
	if status = d.makeFile(file); status != 0 {
		return status
	}
	// Samba opens what a link leads to for that, and somebody can look at it.
	isHere := false // it leads to the folder that it is in, see inside
	status = d.patiently(func() smbStatus {
		before := d.share.Sent()
		status := d.rename(path, file)
		if isHere = status == smbSharingViolation && d.share.Sent()-before == 3; isHere {
			return smbNameTaken
		}
		return status
	})
	if status == 0 {
		n.name, n.isMoved = name, true
		return smbNameTaken
	}
	_ = d.share.Remove(file)
	if status == smbNameTaken && !isHere {
		return smbNotEmpty
	}
	return status
}

// smbFullName is the name of the file in the folder of askFull.
const smbFullName = "x"

// askFull returns what the disk of the server says if a folder shall take the place of one with something in it.
// Mostly this is smbNotEmpty, but XFS says smbNameTaken as for everything else.
func (d *smbErase) askFull() smbStatus {
	if d.full == 0 {
		folder := smbPath(d.at, d.newName(""))
		file := smbPath(folder, smbFullName)
		d.full = cmp.Or(d.ask(func() error { return d.share.Mkdir(folder, 0o700) }), d.makeFile(file))
		if d.full == 0 {
			d.full = d.rename(d.empty, folder)
		}
		_ = d.share.Remove(file)
		_ = d.share.Remove(folder)
	}
	return d.full
}

// enter reads a folder with everything in it, and finds out what these names are. An error means that the
// whole thing has to stay: a disk can be mounted in it, or the server would delete something somewhere else.
func (d *smbErase) enter(folder string, n *smbName) error {
	path := smbPath(folder, n.name)
	list, status := d.list(path)
	if status != 0 {
		n.unread = d.why(status, path)
		return nil
	}
	if len(list) == 0 {
		return nil // removeEmpty asks. If it is empty, the question deletes it.
	}
	switch status = d.askAbout(folder, n); status {
	case smbNotEmpty:
		// Only a link to a folder gets a name of ours, or a folder that askFull has made.
		if n.isMoved && (d.entered.chosen != nil || len(list) > 1 || list[0].Name() != smbFullName) {
			d.giveBack(folder, n)
			return nil
		}
	case smbNameTaken:
		n.link = hiddenLink
		return nil
	case 0: // it is empty by now
		d.takeBack(path, n)
		return nil
	case smbDenied:
		return d.errMounted(path)
	default:
		n.stays = d.why(status, path)
		return nil
	}
	n.in = make([]*smbName, len(list))
	for i, info := range list {
		n.in[i] = newSMBName(info)
	}
	if status = d.sort(path, n.in); status != 0 {
		n.in, n.stays = nil, d.why(status, path)
		return nil
	}
	for _, below := range n.in {
		if below.link == elsewhere {
			return below.stays
		}
		if below.isTree() {
			if err := d.enter(path, below); err != nil {
				return err
			}
		}
	}
	return nil
}

// removeThings deletes the things and reports the end of each. It returns those that findMissing has to look at.
func (d *smbErase) removeThings(things []*smbThing) (missing []*queue.Erased) {
	var mu sync.Mutex
	end := func(t *smbThing) {
		why, places, isPartly := t.left()
		isPartly = isPartly || t.hasChanged // t.in is empty if all of it stays
		switch {
		case t.chosen == nil:
		case places > 1:
			d.report(t.chosen, isPartly, wire.Errorf(wire.CodeOf(why), "%d files and folders cannot be deleted, the first one for this reason: %s", places, textOf(why)))
		case places == 1:
			d.report(t.chosen, isPartly, why)
		case t.isGone:
			d.confirm(t)
		default: // somebody else has taken it away
			mu.Lock()
			defer mu.Unlock()
			missing = append(missing, t.chosen)
		}
	}
	sideBySide(len(things), smbWorkers, func(i int) {
		if t := things[i]; !t.isTree() {
			if d.lookAgain(t); d.beginsWith(t) {
				d.removeFile(d.at, t.smbName)
				end(t)
			}
		}
	})
	for _, t := range things {
		if t.isTree() && d.beginsWith(t) {
			if err := d.removeEmpty(d.at, t.smbName); err != nil {
				t.stays = err
			}
			d.removeFolder(d.at, t.smbName)
			end(t)
		}
	}
	return missing
}

// removeEmpty begins with the folders in which no list has shown anything. The question about them deletes
// them, so nobody has asked before. An error means that a disk can be mounted there, and that the rest stays.
func (d *smbErase) removeEmpty(folder string, n *smbName) error {
	if !n.isTree() || n.isGone {
		return nil
	}
	if len(n.in) == 0 {
		if d.removeEnd(folder, n) == smbDenied {
			return n.stays
		}
		return nil
	}
	for _, below := range n.in {
		if err := d.removeEmpty(smbPath(folder, n.name), below); err != nil {
			return err
		}
	}
	return nil
}

// removeFolder deletes what enter has seen in a folder, and then the folder itself.
func (d *smbErase) removeFolder(folder string, n *smbName) {
	if !n.isTree() || n.isGone {
		return
	}
	// The names in it lead to other files if somebody has put a link here since enter has looked.
	path := smbPath(folder, n.name)
	status := smbNameTaken
	if !d.isLink(path) {
		status = d.askAbout(folder, n)
	}
	switch status {
	case smbNotEmpty:
	case 0: // somebody else has emptied it
		d.takeBack(path, n)
		return
	case smbNameTaken:
		d.giveBack(folder, n)
		return
	default:
		n.stays = d.why(status, path)
		return
	}
	sideBySide(len(n.in), smbWorkers, func(i int) {
		if !n.in[i].isTree() {
			d.removeFile(path, n.in[i])
		}
	})
	for _, below := range n.in {
		d.removeFolder(path, below)
	}
	if !slices.ContainsFunc(n.in, func(below *smbName) bool { return !below.isGone }) { // the others have a reason
		d.removeEnd(folder, n)
	}
}

// removeEnd deletes a folder in which nothing is left that a list has shown.
//
// Not with the request to delete it: some servers are set up to delete what they do not show with the folder,
// and may follow a link for that. The question only takes the place of a folder that is really empty.
func (d *smbErase) removeEnd(folder string, n *smbName) (status smbStatus) {
	path := smbPath(folder, n.name)
	switch status = d.askAbout(folder, n); status {
	case 0:
		d.takeBack(path, n)
	case smbNotEmpty:
		if n.stays = n.unread; n.stays == nil {
			n.stays = wire.Errorf(wire.CodeCannotErase, "there is still something in %q that the server does not show, such as a link that leads nowhere; delete the folder on the server itself", d.shown(path))
		}
	case smbNameTaken: // a link to an empty folder
		n.link = hiddenLink
		d.removeFile(folder, n)
	case smbDenied:
		n.stays = d.errMounted(path)
	default:
		n.stays = d.why(status, path)
	}
	return status
}

// removeFile deletes a file or a link. If the server says that there is no such thing in the folder of the
// operation, n is neither gone nor does it stay.
func (d *smbErase) removeFile(folder string, n *smbName) {
	if n.isGone || n.stays != nil {
		return
	}
	path := smbPath(folder, n.name)
	if n.link == shownLink || n.link == noLink && !n.isReadOnly {
		status := d.ask(func() error { return d.share.Remove(path) })
		switch {
		case status == smbNotFound && folder == d.at:
			return
		case status == smbNotFound && n.link == noLink: // a link to something that has gone before it
		case status == 0, status == smbNotFound:
			d.isGone(n)
			return
		default:
			n.stays = d.why(status, path)
			return
		}
	}
	// These go in no other way than under a file of ours: a link that the server shows as a folder, a file with
	// the attribute "read-only", and a link that the server does not show any more.
	if n.ours != "" { // if the call ends in between, the next one must not take our file for the thing
		switch status := d.renamePatiently(path, smbPath(d.at, n.ours)); status {
		case 0:
			n.name, n.ours, n.isMoved = n.ours, "", true
			path = smbPath(d.at, n.name)
		case smbNotFound:
			return
		default:
			n.stays = d.why(status, path)
			return
		}
	}
	switch status := d.replace(path, n); {
	case status == 0:
		d.isGone(n)
	case n.link == shownLink:
		d.removeFile(folder, n)
	case status == smbNameTaken:
		d.giveBack(folder, n)
	default:
		n.stays = d.why(status, path)
	}
}

// giveBack leaves something alone that is not what the list has shown, and gives it its old name back if it has one of ours
// by now. Samba would replace what has that name, also if only the case is different.
func (d *smbErase) giveBack(folder string, n *smbName) {
	path, old := smbPath(folder, n.name), smbPath(folder, n.old)
	if n.isMoved {
		_, status := d.look(old)
		if status != smbNotFound || d.renamePatiently(path, old) != 0 {
			n.stays = wire.Errorf(wire.CodeChanged, "something else has come to the place of %q meanwhile, and its name is %q now", d.shown(old), d.shown(path))
			return
		}
		n.name, n.isMoved = n.old, false
	}
	n.stays = errCame(d.shown(old))
}

// replace gives the name of n to a file of ours and deletes that. The answer is smbNameTaken if something else has the name.
func (d *smbErase) replace(path string, n *smbName) smbStatus {
	file := smbPath(d.at, d.newName(""))
	if status := d.makeFile(file); status != 0 {
		return status
	}
	// Until now, somebody can have put something else there. If it has a name of ours, nobody else knows that, so this look
	// shows what has really got it. A file in a folder never gets one, because Samba gives what it renames the attribute
	// "archive", and if that is a link that it does not show, what the link leads to gets it.
	//
	// Samba refuses the rename while another request of this call has something open that leads to the same place.
	status := d.patiently(func() smbStatus {
		info, status := d.look(path)
		switch {
		case status == 0 && isSMBLink(info): // our file would go where it leads to
			n.link = shownLink
			return smbNameTaken
		case !n.isMoved, status == smbNotFound: // or a link to something that has gone before it
		case status != 0:
			return status
		case !n.isStill(info):
			return smbNameTaken
		}
		return d.rename(file, path) // which says smbNameTaken if it is a folder
	})
	if status != 0 {
		_ = d.share.Remove(file)
		return status
	}
	return d.ask(func() error { return d.share.Remove(path) })
}

// confirm reports the end of a thing that the server has deleted, if a look says the same. If another program
// has a file open, the server says yes and deletes it later.
func (d *smbErase) confirm(t *smbThing) {
	look := func(path string) smbStatus {
		return d.patiently(func() smbStatus { _, status := d.look(path); return status })
	}
	name := d.share.OnServer(t.chosen.Name)
	if t.name != name { // it had a name of ours
		if status := look(smbPath(d.at, t.name)); status != smbNotFound {
			d.report(t.chosen, true, d.why(cmp.Or(status, smbDeletePending), smbPath(d.at, t.name)))
			return
		}
	}
	path := smbPath(d.at, name)
	switch status := look(path); status {
	case smbNotFound:
		if _, status = d.look(d.at); status == smbNotFound {
			d.stop(d.errNoFolder(wire.CodeRemoteError))
		} else if status != 0 {
			d.stop(d.why(status, d.at))
		}
		d.report(t.chosen, false, nil)
	case 0:
		// The look can also have found another thing, whose name differs only in the case. That can be gone too by now.
		list, status := d.list(d.at)
		if status != 0 {
			d.stop(d.why(status, d.at))
		}
		if isListed, isAlike := smbFind(list, name); !isListed && (isAlike || look(path) == smbNotFound) {
			d.report(t.chosen, false, nil)
		} else {
			d.report(t.chosen, true, errCame(t.chosen.Name))
		}
	default:
		d.report(t.chosen, true, d.why(status, path))
	}
}

// smbFind reports whether a list has a name, and whether it has another one that differs only in the case.
func smbFind(list []os.FileInfo, name string) (isListed, isAlike bool) {
	for _, info := range list {
		isListed = isListed || info.Name() == name
		isAlike = isAlike || info.Name() != name && folded(info.Name()) == folded(name)
	}
	return isListed, isAlike
}

// findMissing finds out whether things that are in no list are gone, and deletes nothing: Samba can take a
// link that it does not show for one of them, although its name differs in the case.
func (d *smbErase) findMissing(things []*queue.Erased) error {
	if len(things) == 0 {
		return nil
	}
	list, status := d.list(d.at)
	if status != 0 {
		return d.why(status, d.at)
	}
	isAlike := map[string]bool{}
	for _, info := range list {
		isAlike[folded(info.Name())] = true
	}
	var rest []*queue.Erased
	var names []string
	for _, t := range things {
		name := d.share.OnServer(t.Name)
		path := smbPath(d.at, name)
		if isAlike[folded(name)] {
			d.stays(t, true, wire.Errorf(wire.CodeChanged, "%q is not there any more, but something else that has the same name, or nearly the same, and the server can take one for the other; delete that one first", t.Name))
			continue
		}
		switch _, status := d.look(path); status {
		case smbNotFound:
			rest, names = append(rest, t), append(names, name)
		case 0:
			d.stays(t, false, errHidden(t.Name))
		default:
			d.stays(t, false, d.why(status, path))
		}
	}
	answers, status := d.inside(d.at, d.at, names)
	if status != 0 {
		return d.why(status, d.at)
	}
	for i, t := range rest {
		if answers[i] == isInside {
			d.askMissing(t, names[i])
		} else {
			d.stays(t, false, d.errLeads(smbPath(d.at, names[i])))
		}
	}
	return nil
}

// askMissing finds out whether a thing is gone that the server does not know. That can also be a link that leads
// nowhere, and only the system of the server sees it.
func (d *smbErase) askMissing(t *queue.Erased, name string) {
	path := smbPath(d.at, name)
	switch status := d.rename(d.empty, path); status {
	case 0:
		// Nothing was there, or a link, and ours has gone where that leads to. Then the list shows ours twice, and
		// only a server that shows links says which name is which.
		list, status := d.list(d.at)
		same := sameID(list, name)
		isOther := func(other string) bool { return other != name && !d.isLink(smbPath(d.at, other)) }
		isGone := len(same) > 0 && !slices.ContainsFunc(same, isOther)
		if status = cmp.Or(d.rename(path, d.empty), status); status != 0 {
			d.stop(d.why(status, path)) // the next call knows ours by its time
		}
		if isGone {
			d.report(t, false, nil)
		} else {
			d.stays(t, false, d.errLeads(path))
		}
	case smbNameTaken:
		if _, status = d.look(path); status == 0 {
			d.stays(t, true, errCame(t.Name)) // since the last look
		} else {
			d.stays(t, false, errHidden(t.Name))
		}
	default:
		d.stays(t, false, d.why(status, path))
	}
}

// report is ended, unless the call is over.
func (d *smbErase) report(t *queue.Erased, isPartly bool, err error) {
	if d.ctx.Err() == nil {
		d.ended(t.Name, isPartly, err)
	}
}

// stays reports why something is still there, but not to somebody who has only asked what is gone.
func (d *smbErase) stays(t *queue.Erased, isPartly bool, why error) {
	if !d.Ask {
		d.report(t, isPartly, why)
	}
}

func (d *smbErase) isGone(n *smbName) {
	n.isGone = true
	d.wentAway(context.Background(), 1) // ask has given the server more time than that
}

// ask sends the requests of one question, and returns the answer.
func (d *smbErase) ask(question func() error) smbStatus {
	if d.ctx.Err() != nil {
		return smbOver
	}
	err := question()
	switch status := smbStatusOf(err); status {
	case smbOver:
		d.stop(err)
		return smbOver
	case smbNameDeleted, smbSessionDeleted, smbDisconnected, smbSessionExpired:
		d.stop(wire.Errorf(wire.CodeRemoteUnreachable, "the server has ended the connection: %w", err))
		return smbOver
	default:
		rcl.Progress(d.ctx)
		// Samba waits for up to 35 seconds until a program on Windows has let go of a file that it only keeps
		// for the next time.
		rcl.Patience(d.ctx, moveLimit)
		return status
	}
}

func (d *smbErase) rename(from, to string) smbStatus {
	return d.ask(func() error { return d.share.Rename(from, to) })
}

// look describes something without following a link, as far as the server can do that. info is nil if the
// status is not 0.
func (d *smbErase) look(path string) (info os.FileInfo, status smbStatus) {
	status = d.ask(func() error {
		found, err := d.share.Lstat(path)
		if err == nil {
			info = found
		}
		return err
	})
	return info, status
}

func isSMBLink(info os.FileInfo) bool { return info.Mode()&os.ModeSymlink != 0 }

// isLink reports whether the server knows something as a link. If it says so, it also deletes the link itself.
func (d *smbErase) isLink(path string) bool {
	info, status := d.look(path)
	return status == 0 && isSMBLink(info)
}

// list reads a folder. It follows a link.
func (d *smbErase) list(path string) (all []os.FileInfo, status smbStatus) {
	var folder *smb2.File
	status = d.ask(func() (err error) {
		folder, err = d.share.Open(path)
		return err
	})
	if status != 0 {
		return nil, status
	}
	defer func() { _ = folder.Close() }()
	for isEnd := false; !isEnd; {
		status = d.ask(func() error {
			part, err := folder.Readdir(1000)
			if all = append(all, part...); err == io.EOF {
				isEnd = true
				return nil
			}
			return err
		})
		if status != 0 {
			return nil, status
		}
	}
	return all, 0
}

func (d *smbErase) makeFile(path string) smbStatus {
	return d.ask(func() error { return d.share.WriteFile(path, nil, 0o600) })
}

// makeEmpty makes our empty folder. If it cannot get its time, only isOurEmpty does not know it.
func (d *smbErase) makeEmpty() smbStatus {
	d.empty = smbPath(d.at, d.newName(""))
	status := d.ask(func() error { return d.share.Mkdir(d.empty, 0o700) })
	if status == 0 {
		ours := smbOurTime(d.Operation)
		_ = d.ask(func() error { return d.share.Chtimes(d.empty, ours, ours) })
	}
	return status
}

// takeBack takes our empty folder away from the place of n, a folder that was empty and is gone now. If the
// server refuses that, ours stays there, and there is a new one.
func (d *smbErase) takeBack(from string, n *smbName) {
	if status := d.rename(from, d.empty); status != 0 {
		n.stays = d.why(status, from)
		if status = d.makeEmpty(); status != 0 {
			d.stop(d.errNoRoom(status))
		}
		return
	}
	d.isGone(n)
}

var errOtherServer = wire.Errorf(wire.CodeCannotErase, "filebridge cannot find out on this server what is a link, and could delete what it leads to; delete the folders of the trash with another program")

// errNoFolder has the code path_not_found only if nothing has happened.
func (d *smbErase) errNoFolder(code wire.Code) error {
	return wire.Errorf(code, "%q does not exist; perhaps its disk is not mounted", d.b.Shown(d.folder))
}

func (d *smbErase) errNoRoom(status smbStatus) error {
	const needs = "to delete something, filebridge has to make an empty file and an empty folder in %q first, but "
	switch status {
	case smbDiskFull, smbQuotaExceeded:
		return wire.Errorf(wire.CodeRemoteError, needs+"the disk of the server is full; free a little space there in another way, and try again", d.b.Shown(d.folder))
	case smbDenied:
		return wire.Errorf(wire.CodeRemoteDenied, needs+"you have no right to do that", d.b.Shown(d.folder))
	}
	return wire.Errorf(wire.CodeRemoteError, needs+"the server refuses that: %w", d.b.Shown(d.folder), status)
}

func (d *smbErase) errLed() error {
	return wire.Errorf(wire.CodeChanged, "a link has taken the place of %q or of the folder above it", d.b.Shown(d.folder))
}

func (d *smbErase) errLeads(path string) error {
	return wire.Errorf(wire.CodeCannotErase, "%q leads somewhere else, and this server could delete what is there instead; delete it on the server itself, unless another program has it open", d.shown(path))
}

func (d *smbErase) errMounted(path string) error {
	return wire.Errorf(wire.CodeInUse, "another disk is mounted at %q, or another program has this folder open, or you have no right to delete it", d.shown(path))
}

func errHidden(name string) error {
	return wire.Errorf(wire.CodeCannotErase, "the server does not show %q in its list, as it does with a link that leads nowhere or out of the share, and could delete something else with a similar name; delete it on the server itself", name)
}

func errCame(name string) error {
	return wire.Errorf(wire.CodeChanged, "something else has come to the place of %q meanwhile", name)
}

// why makes an error for the user out of an answer.
func (d *smbErase) why(status smbStatus, path string) error {
	switch status {
	case smbSharingViolation, smbLockConflict, smbDeletePending:
		return wire.Errorf(wire.CodeInUse, "%q is open in another program", d.shown(path))
	case smbDenied:
		return wire.Errorf(wire.CodeRemoteDenied, "you have no right to delete %q, or something is mounted there", d.shown(path))
	}
	return wire.Errorf(wire.CodeRemoteError, "%q cannot be deleted: %w", d.shown(path), status)
}

// whyBusy is why for a folder on the way to the things. Samba says the same if another program has it open and
// if this account has no right.
func (d *smbErase) whyBusy(status smbStatus, folder string) error {
	if status == smbDenied || status == smbSharingViolation {
		return wire.Errorf(wire.CodeInUse, "%q is open in another program, or you have no right to rename it", d.shown(folder))
	}
	return d.why(status, folder)
}

// shown writes a path for the user. Below the folder of the operation, that is the name of the thing and
// what follows.
func (d *smbErase) shown(path string) string {
	return strings.ReplaceAll(strings.TrimPrefix(path, d.at+`\`), `\`, "/")
}

// smbPath and splitSMB join and split the paths of a share. The top of it has the path "".
func smbPath(folder, name string) string {
	if folder == "" {
		return name
	}
	return folder + `\` + name
}

func splitSMB(path string) (folder, name string) {
	i := strings.LastIndex(path, `\`)
	return path[:max(i, 0)], path[i+1:]
}

// sameID returns the names in a list that have the id of this one, which is one of them.
func sameID(list []os.FileInfo, name string) (names []string) {
	i := slices.IndexFunc(list, func(info os.FileInfo) bool { return info.Name() == name })
	for _, info := range list {
		if i >= 0 && smbID(info) == smbID(list[i]) {
			names = append(names, info.Name())
		}
	}
	return names
}

func smbID(info os.FileInfo) uint64 {
	if stat, ok := info.Sys().(*smb2.FileStat); ok {
		return stat.FileId
	}
	return 0
}

// smbStatus is an answer of an SMB server: 0 for yes, one of the numbers that smbVerdict knows too, or
// smbOver, which no server sends.
type smbStatus uint32

const (
	smbDenied         smbStatus = 0xC0000022
	smbNotFound       smbStatus = 0xC0000034
	smbNameTaken      smbStatus = 0xC0000035
	smbNameDeleted    smbStatus = 0xC00000C9
	smbSessionDeleted smbStatus = 0xC0000203
	smbDisconnected   smbStatus = 0xC000020C
	smbSessionExpired smbStatus = 0xC000035C
	smbOver           smbStatus = 0xFFFFFFFF
)

func (s smbStatus) Error() string { return (&smb2.ResponseError{Code: uint32(s)}).Error() }

func smbStatusOf(answer error) smbStatus {
	var status *smb2.ResponseError
	switch {
	case answer == nil:
		return 0
	case errors.As(answer, &status):
		return smbStatus(status.Code)
	case errors.Is(answer, os.ErrPermission):
		return smbDenied
	case errors.Is(answer, os.ErrNotExist):
		return smbNotFound
	case errors.Is(answer, os.ErrExist):
		return smbNameTaken
	}
	return smbOver
}

// smbWorkers is how many requests of one erase are on their way at a time. On a slow line, that makes it so
// many times faster.
const smbWorkers = 16
