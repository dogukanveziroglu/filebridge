package transfer

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// FTP has no request that tells a folder from a link to one, or whether a disk is mounted in it, and no list is
// certainly complete. So things are deleted only on servers of which we know what they do:
//
//   - vsftpd says its name. Its lists have everything and show every link as one, and it tells where the current
//     folder really is. It never says why it refuses something.
//   - ProFTPD and Pure-FTPd give numbers to the folders in their lists, and say why they refuse something. With
//     some settings they show a link as what it leads to, or do not show it at all, and a list can end too early.
//
// DELE takes away a link and never what it leads to, and RMD an empty folder and nothing else. A few other
// servers delete a folder with everything in it, so every call tries RMD with a folder of its own first. With the
// words for a folder that is not empty, the servers of the second kind then prove that something is a real folder,
// no link and no place where a disk is mounted.
//
// A folder is emptied in a work folder beside it. There nobody else can put a link in the place of something, and not in
// the place of the work folder either, because the folder of the operation is closed first, see closeTrash and isShut.
// And that it can be moved there is the only proof on vsftpd that it is not the place of a mounted disk.

// ftpSession is a connection to a server for work in the folder of one operation.
type ftpSession struct {
	*rcl.FTPConnection
	backend  *rcl.Backend
	remote   string // the folder of the operation, as the connection writes it
	base     string // the same, as the server writes it
	top      string // the folder that has the trash; "" for the root of the server
	isVsftpd bool
	folders  []string // those of the trash: that of the operation, and the one around it if that is the trash
	listings []string // to list a folder, until everything in it was seen
	notEmpty string   // the answer to RMD for a folder with something in it, see withoutPath
	missing  string   // the same for one that is not there
	number   string   // of the folder of the operation, see ftpList
	named    string   // the connection in a text, see rcl.Runtime.Named; only for an error that somebody reads
}

// dialFTP opens the connection. It does not look at the folder of the operation.
func dialFTP(ctx context.Context, b *rcl.Backend, folder string) (*ftpSession, error) {
	conn, err := b.TakeFTP(ctx, folder)
	if err != nil {
		return nil, err
	}
	s := &ftpSession{FTPConnection: conn, backend: b, remote: folder}
	if err := s.arrive(); err != nil {
		conn.Close()
		return nil, err
	}
	return s, nil
}

func (s *ftpSession) arrive() error {
	full := s.backend.FTPPath(s.remote)
	above := folderOf(full)
	if queue.IsTrash(nameOf(above)) && !queue.IsTrash(nameOf(full)) {
		above = folderOf(above)
	}
	inside := strings.TrimPrefix(strings.TrimPrefix(full, above), "/")
	if !strings.HasPrefix(full, "/") {
		above = "./" + above // a name can begin with a dash or a tilde
	}
	answers, err := s.Send("CWD "+cmp.Or(above, "/"), "PWD", "STAT")
	if err != nil {
		return err
	}
	if !answers[0].IsDone() {
		return wire.Errorf(answers[0].CodeOr(wire.CodePathNotFound), "the server does not open the folder in which %q was; perhaps its disk is not mounted: %s", s.backend.Shown(s.remote), answers[0])
	}
	top, ok := currentFolder(answers[1])
	if !ok {
		return wire.Errorf(wire.CodeCannotErase, "the server does not say which folder is the current one: %s", answers[1])
	}
	s.top = strings.TrimSuffix(top, "/")
	s.base = s.top + "/" + inside
	s.isVsftpd = answers[2].IsDone() && strings.Contains(answers[2].Text, "vsFTPd")
	return nil
}

// currentFolder reads the answer to PWD, in which a quote sign in a name is written twice.
func currentFolder(answer rcl.FTPAnswer) (path string, ok bool) {
	first, last := strings.Index(answer.Text, `"`), strings.LastIndex(answer.Text, `"`)
	if answer.Code != 257 || last <= first+1 {
		return "", false
	}
	return strings.ReplaceAll(answer.Text[first+1:last], `""`, `"`), true
}

// prove finds out which server this is, and makes sure that no link leads to the folder of the operation, and
// that RMD can be trusted. Nothing may be deleted before that.
func (s *ftpSession) prove() error {
	s.folders = []string{s.base}
	if above := folderOf(s.base); above != s.top {
		s.folders = append(s.folders, above)
	}
	var commands []string
	for _, folder := range s.folders {
		commands = append(commands, "MLST "+folder)
	}
	answers, err := s.Send(commands...)
	if err != nil {
		return err
	}
	for i, folder := range s.folders {
		for line := range strings.Lines(answers[i].Text) {
			if facts, _ := rcl.CutFTPFacts(strings.TrimSpace(line)); rcl.IsFTPLink(facts) {
				return s.isElsewhere(folder, answers[i])
			}
		}
	}
	if err := s.enter(s.base); err != nil {
		return err
	}
	if s.isVsftpd {
		s.listings = []string{rcl.FTPAll}
		if err = s.tryRMD(nil); isAboutTry(err) {
			err = s.tryRMD(nil)
		}
		return err
	}
	s.listings = []string{rcl.FTPFacts, rcl.FTPAll} // the first one can leave out links that lead nowhere
	has, isOff := s.HasFacts()
	list := ftpList{}
	if has {
		if list, err = s.read(s.base, rcl.FTPFacts); err != nil {
			return err
		}
	}
	switch {
	case isOff:
		return afterAChange(wire.CodeCannotErase, "%s has the option disable_mlsd on, and without these lists filebridge cannot find out how this FTP server deletes, so everything stays; turn it off there, and try again", s.named)
	case list.number == "":
		return wire.Errorf(wire.CodeCannotErase, "filebridge knows only of vsftpd, ProFTPD and Pure-FTPd how they delete, and this is another FTP server, so everything stays; delete it on the server, and take it off the list")
	}
	s.number = list.number // of a real folder, or tryRMD returns an error
	if err = s.tryRMD(list.entries); isAboutTry(err) {
		if list, err = s.look(s.base, rcl.FTPFacts); err == nil {
			err = s.tryRMD(list.entries)
		}
	}
	return err
}

// isAboutTry reports whether an answer in tryRMD was not as it should be. Then it is done once more: if the connection of an earlier call
// was lost, the server can still do what that has asked for, with the same folders and at just this moment.
func isAboutTry(err error) bool {
	return wire.CodeOf(err) == wire.CodeCannotErase || errors.As(err, new(queue.AfterAChange))
}

// ftpTry is the name of the folder of tryRMD, and of the one in it.
const ftpTry = "fb-empty.partial"

// tryRMD finds out whether RMD leaves a folder alone that has something in it. It tries that with a folder of its
// own. While that is there, areReal can ask about the folders of the trash. listed is what a list has just shown in the
// folder of the operation.
func (s *ftpSession) tryRMD(listed []ftpEntry) error {
	outer := s.base + "/" + ftpTry
	inner := outer + "/" + ftpTry
	// Something with the name can be a link of somebody else, and nobody knows yet what this server does with it. So the
	// first RMD waits until the server has made the folder. ProFTPD says that it has also if something has the name.
	isTaken, isLink := false, false
	for _, entry := range listed {
		if entry.name == ftpTry {
			isTaken, isLink = true, entry.kind == wire.Link
		}
	}
	var made []rcl.FTPAnswer
	for try := 1; ; try++ {
		if isTaken {
			if err := s.clearTry(outer, inner, isLink); err != nil {
				return err
			}
		}
		var err error
		if made, err = s.Send("MKD "+outer, "MKD "+inner, "CWD "+outer, "CWD "+s.base); err != nil {
			return err
		}
		if isTaken = !made[0].IsDone() && made[2].IsDone(); !isTaken {
			break
		}
		if made[1].IsDone() { // perhaps where a link leads to
			if _, err := s.Send("RMD " + inner); err != nil {
				return err
			}
		}
		if try == 2 {
			break
		}
	}
	code, wrong := wire.CodeCannotErase, []string{} // the answers that are not as they should be
	expect := func(answers []rcl.FTPAnswer, hundreds ...int) {
		for i, hundred := range hundreds {
			if answer := answers[i]; answer.Code/100 != hundred {
				code, wrong = answer.CodeOr(code), append(wrong, answer.String())
			}
		}
	}
	expect(made, 2, 2)
	areMade := len(wrong) == 0
	var tried []rcl.FTPAnswer
	if areMade {
		var err error
		if tried, err = s.Send("RMD "+outer, "CWD "+inner, "CWD "+s.base); err != nil {
			return err
		}
		expect(tried, 5, 2, 2) // that it was refused proves something only if inner is still there
	}
	isProven := len(wrong) == 0
	var commands []string
	if isProven {
		commands = s.askForReal()
	}
	asked := len(commands)
	var answers, last []rcl.FTPAnswer
	if made[0].IsDone() {
		var err error
		if answers, err = s.Send(append(commands, "RMD "+inner, "RMD "+inner, "RMD "+outer)...); err != nil {
			return err
		}
		last = answers[asked:]
	}
	if isProven {
		expect(last, 2, 5, 2)
	}
	if len(wrong) > 0 {
		const text = "filebridge cannot make sure that this FTP server deletes only empty folders, so everything stays; it has tried that with folders of its own, which also fails if the disk is full, or if this account may not make and delete folders: %s"
		if areMade && !isProven { // it deletes folders with everything in them
			return wire.Errorf(code, text, strings.Join(wrong, "; "))
		}
		return afterAChange(code, text, strings.Join(wrong, "; "))
	}
	s.notEmpty, s.missing = withoutPath(tried[0], outer), withoutPath(last[1], inner)
	if s.missing == s.notEmpty && !s.isVsftpd { // which always says the same
		return wire.Errorf(wire.CodeCannotErase, "the FTP server does not say why it refuses to delete a folder, so nobody can tell a folder from a link to one, and everything stays; delete it on the server, and take it off the list")
	}
	return s.areReal(answers)
}

// askForReal returns the commands for areReal. There has to be something in the folder of the operation, and RMD has to be
// known to leave such a folder alone.
func (s *ftpSession) askForReal() (commands []string) {
	if s.isVsftpd {
		return []string{"CWD " + s.base, "PWD"}
	}
	for _, folder := range s.folders {
		commands = append(commands, "RMD "+folder)
	}
	return commands
}

// areReal returns an error unless the folders of the trash are real ones: vsftpd shows where they are, and of the others
// only a real folder gets the words for one that is not empty, and a link others.
func (s *ftpSession) areReal(answers []rcl.FTPAnswer) error {
	if s.isVsftpd {
		return s.isEntered(s.base, answers)
	}
	for i, folder := range s.folders {
		if withoutPath(answers[i], folder) != s.notEmpty {
			return s.isElsewhere(folder, answers[i])
		}
	}
	return nil
}

// stillReal sends commands, and lets the server prove after them that the folders of the trash are still real ones, see
// askForReal. The answers are those to the commands, also if there is no proof.
func (s *ftpSession) stillReal(commands ...string) ([]rcl.FTPAnswer, error) {
	answers, err := s.Send(append(commands, s.askForReal()...)...)
	if err != nil {
		return nil, err
	}
	return answers[:len(commands)], s.areReal(answers[len(commands):])
}

// clearTry removes the folders of tryRMD that an earlier call has left. What has the name can also lead somewhere else, and
// this server can delete everything there. So the lists have to show first that there is nothing to lose. isLink says that
// one has shown a link.
func (s *ftpSession) clearTry(outer, inner string, isLink bool) error {
	list, err := s.look(outer, s.listings[0])
	if err == nil && len(list.entries) == 1 { // the inner one, or the next look fails
		list, err = s.look(inner, s.listings[0])
	}
	code, why := wire.CodeCannotErase, "something else is in it"
	switch {
	case isLink:
		why = "it is a link"
	case isUnseen(err):
		why = textOf(err)
	case err != nil:
		return err
	case len(list.entries) == 0:
		answers, err := s.Send("CWD "+s.base, "RMD "+inner, "RMD "+outer)
		if err != nil || answers[2].IsDone() {
			return err
		}
		code, why = answers[2].CodeOr(code), answers[2].String()
	}
	return afterAChange(code, "filebridge has to make a folder with the name %q first, and cannot delete what has this name; delete it on the server: %s", s.name(outer), why)
}

// isNoFolder reports whether a server has refused RMD because there is no folder, but a link to one, for example.
// Not every server says so.
func isNoFolder(answer rcl.FTPAnswer) bool {
	return strings.Contains(strings.ToLower(answer.Text), "not a directory")
}

// withoutPath is an answer in words that are the same for every path.
func withoutPath(answer rcl.FTPAnswer, path string) string {
	return strings.ReplaceAll(answer.String(), path, "")
}

// isElsewhere is the error for a folder that does not prove to be a real one.
func (s *ftpSession) isElsewhere(path string, answer rcl.FTPAnswer) error {
	return wire.Errorf(answer.CodeOr(wire.CodeChanged), "%q does not seem to be a real folder; perhaps it is a link to another one: %s", s.name(path), answer)
}

// name is a path of the server as the user knows it.
func (s *ftpSession) name(path string) string {
	if inside, isInside := strings.CutPrefix(path, s.base); isInside {
		return s.backend.Shown(s.remote + s.backend.FromFTPPath(inside))
	}
	return s.backend.Shown(folderOf(s.remote))
}

// enter makes a folder the current one. A server that tells the real path shows here that there is a link.
func (s *ftpSession) enter(path string) error {
	answers, err := s.Send("CWD "+path, "PWD")
	if err != nil {
		return err
	}
	return s.isEntered(path, answers)
}

// isEntered is for the answers to the commands of enter.
func (s *ftpSession) isEntered(path string, answers []rcl.FTPAnswer) error {
	if !answers[0].IsDone() {
		return wire.Errorf(answers[0].CodeOr(wire.CodePathNotFound), "the server does not open the folder %q; perhaps its disk is not mounted: %s", s.name(path), answers[0])
	}
	if is, ok := currentFolder(answers[1]); !ok || is != path {
		return s.isElsewhere(path, answers[1])
	}
	return nil
}

// ftpEntry is something in a folder as the server shows it.
type ftpEntry struct {
	name string
	// kind is Folder also for a link that the server shows as what it leads to. File is everything that is
	// neither a folder nor a link.
	kind  wire.EntryKind
	size  *int64
	mtime *time.Time
	// timeless is the answer to askTimes if there was no time in it.
	timeless *rcl.FTPAnswer
}

// ftpList is the list of a folder.
type ftpList struct {
	entries []ftpEntry
	// hasItself says that the folder is in its own list, as ".". It is missing if the server could not read
	// the folder, and some say nothing else about that.
	hasItself bool
	// number stands for the folder, and above for the one that it is in. vsftpd gives no numbers, so there it is who owns
	// them: that is the same for many folders, but another account cannot make one that belongs to us.
	number, above string
	// mode has the permissions of the folder, and modeAbove those of the one that it is in. If the server does not
	// tell them, everybody may do everything there.
	mode, modeAbove os.FileMode
}

// look reads a folder.
func (s *ftpSession) look(path, way string) (ftpList, error) {
	if way == rcl.FTPAll { // this one takes no path
		if err := s.enter(path); err != nil {
			return ftpList{}, err
		}
	}
	list, err := s.read(path, way)
	if err == nil && !list.hasItself && way == s.listings[0] {
		err = wire.Errorf(wire.CodeRemoteDenied, "the server does not show what is in the folder %q; perhaps nobody may read it", s.name(path))
	}
	if err == nil && path == s.base {
		s.number = cmp.Or(s.number, list.number)
		err = s.isSame(list.number)
	}
	return list, err
}

// isSame returns an error if a number is not that of the folder of the operation. A list can follow a link without a word,
// or show another folder that somebody has put there.
func (s *ftpSession) isSame(number string) error {
	if number == "" || number == s.number {
		return nil
	}
	return wire.Errorf(wire.CodeChanged, "another folder is at the place of %q by now; perhaps a link leads to it", s.name(s.base))
}

// isUnseen reports whether an error of look is about the folder, and not about the connection.
func isUnseen(err error) bool {
	code := wire.CodeOf(err)
	return code == wire.CodeRemoteDenied || code == wire.CodePathNotFound || code == wire.CodeChanged
}

// read asks for a list, with FTPAll for that of the current folder, which has to be the one with the path.
func (s *ftpSession) read(path, way string) (ftpList, error) {
	at := path
	if way == rcl.FTPAll {
		at = ""
	}
	lines, err := s.List(way, at)
	if refused := (*rcl.FTPRefused)(nil); errors.As(err, &refused) {
		return ftpList{}, wire.Errorf(refused.CodeOr(wire.CodeRemoteDenied), "the server does not send the list of the folder %q: %s", s.name(path), refused)
	}
	if err != nil {
		return ftpList{}, err
	}
	list := readFTPList(lines)
	if way == rcl.FTPAll && !s.isVsftpd { // the numbers are in the other list
		list.number, list.above = "", ""
	}
	return list, nil
}

// readMode reads the permissions of a folder, which look like 0755 or drwxr-xr-x.
func readMode(text string) (mode os.FileMode) {
	if number, err := strconv.ParseUint(text, 8, 16); err == nil {
		return os.FileMode(number) & 0o777
	}
	if len(text) != 10 {
		return 0o777
	}
	for _, letter := range text[1:] {
		if mode <<= 1; letter != '-' {
			mode |= 1
		}
	}
	return mode
}

// readFTPList reads the lines of a list. It leaves out what nobody understands, and names that would lead
// out of the folder.
func readFTPList(lines []string) ftpList {
	list := ftpList{mode: 0o777, modeAbove: 0o777}
	for _, line := range lines {
		facts, name := rcl.CutFTPFacts(line)
		entry, ok := ftpEntry{name: name, kind: wire.File}, true
		switch strings.ToLower(facts["type"]) {
		case "":
			switch entry, ok = readLongLine(line); entry.name {
			case ".":
				list.hasItself, list.number, list.mode = true, ownersIn(line), readMode(line[:10])
			case "..":
				list.above, list.modeAbove = ownersIn(line), readMode(line[:10])
			}
		case "cdir":
			list.hasItself, list.number, list.mode = true, facts["unique"], readMode(facts["unix.mode"])
			continue
		case "pdir":
			list.above, list.modeAbove = facts["unique"], readMode(facts["unix.mode"])
			continue
		case "dir":
			entry.kind = wire.Folder
		default:
			if rcl.IsFTPLink(facts) {
				entry.kind = wire.Link
			}
			if size, err := strconv.ParseInt(facts["size"], 10, 64); err == nil {
				entry.size = &size
			}
			modified, _, _ := strings.Cut(facts["modify"], ".")
			if t, err := time.Parse("20060102150405", modified); err == nil {
				entry.mtime = &t
			}
		}
		if ok && entry.name != "" && entry.name != "." && entry.name != ".." && !strings.Contains(entry.name, "/") {
			list.entries = append(list.entries, entry)
		}
	}
	return list
}

// longLine is a line of the lists that are made for people. Owners can have a space in their names, so only the
// date shows where the name begins.
var longLine = regexp.MustCompile(`^(\S)\S{9,11}\s+\d+\s+(?:.*?\s)??(\d+)\s+(?:[^\s\d]\S*\s+\d{1,2}|\d{1,2}\s+[^\s\d]\S*)\s+(?:\d{1,2}:\d{2}|\d{4}) (.+)$`)

// ownersIn returns the account and the group in such a line. They come after the permissions and the number of links.
func ownersIn(line string) string { return strings.Join(strings.Fields(line)[2:4], " ") }

func readLongLine(line string) (entry ftpEntry, ok bool) {
	m := longLine.FindStringSubmatch(line)
	if m == nil {
		return ftpEntry{}, false
	}
	entry = ftpEntry{name: m[3], kind: wire.File}
	size, err := strconv.ParseInt(m[2], 10, 64)
	switch {
	case m[1] == "d":
		entry.kind = wire.Folder
	case m[1] == "l":
		// Then comes what it leads to. The size of a link is the length of that, and tells which arrow it is if
		// there is one in a name.
		const arrow = " -> "
		end := int64(len(entry.name)-len(arrow)) - size
		if err != nil || end < 0 || !strings.HasPrefix(entry.name[end:], arrow) {
			end = int64(strings.Index(entry.name, arrow))
		}
		if end < 0 {
			return ftpEntry{}, false
		}
		entry.name, entry.kind = entry.name[:end], wire.Link
	case m[1] == "-" && err == nil:
		entry.size = &size
	}
	return entry, true
}

// tidyFTP removes the empty folder of an operation, and the trash above it if nothing else is in there. Nobody
// calls it again. So if the connection is lost, it tries once more, or what prove has made could stay for ever. The
// server can have done everything already. That does no harm: the second try looks for the folder and tries out RMD
// again before it asks for anything, and RMD takes only empty folders. If only the folder of the operation is gone, the
// trash above it is left to do. What was sent over the lost connection can also be done just then, and be in the way of
// the second try. So there is a third one a moment later.
func tidyFTP(ctx context.Context, b *rcl.Backend, folder string) error {
	err := tidyFTPOnce(ctx, b, folder)
	if err == nil || !b.CodeOf(err).Retryable() {
		return err
	}
	again := func() error {
		err := tidyFTPOnce(ctx, b, folder)
		if above := folderOf(folder); b.CodeOf(err) == wire.CodePathNotFound && queue.IsTrash(nameOf(above)) {
			return tidyFTPOnce(ctx, b, above)
		}
		return err
	}
	if err = again(); err == nil || b.CodeOf(err) == wire.CodePathNotFound {
		return err
	}
	select {
	case <-time.After(time.Second):
		return again()
	case <-ctx.Done():
		return err
	}
}

func tidyFTPOnce(ctx context.Context, b *rcl.Backend, folder string) error {
	s, err := dialFTP(ctx, b, folder)
	if err != nil {
		return err
	}
	defer s.Close()
	if err := s.prove(); err != nil {
		return err
	}
	commands := []string{"CWD " + cmp.Or(s.top, "/"), "RMD " + s.base}
	if above := folderOf(s.base); above != s.top {
		commands = append(commands, "RMD "+above)
	}
	_, err = s.Send(commands...)
	return err
}

// ftpErase is one call of Erase on an FTP server.
type ftpErase struct {
	*erasing
	*ftpSession
	prefix string // of the names in the work folders, another one in every call
	moved  int
	closed *rcl.FTPAnswer // the answer to closeTrash
	others *ftpOthers     // both are nil as long as nobody has asked
	waits  error          // why the server has no time for a thing; the call ends with it when all others are done
}

// ftpThing is one thing to delete.
type ftpThing struct {
	queue.Erased
	path   string // on the server
	work   string // the folder in which a folder is emptied
	number string // of the work folder, if the server gives numbers
	// tried says that this call has done what it can, and isDeleted that the server has said yes to it.
	tried, isDeleted bool
	// wasCleared says that this call has emptied the work folder of an earlier one.
	wasCleared bool
	// hasBegunAgain is about a request of an earlier call that comes late, see beginAgain.
	hasBegunAgain bool
	wasMoved      bool     // it is in the work folder, or was, perhaps only a part of it
	hasLess       bool     // isLink has deleted a folder of it
	ends          []string // where isLink has found no folder, or has deleted it, so nothing is further below
	stays         int      // how many files and folders cannot be deleted
	why           error    // the reason for the first of them
}

func (t *ftpThing) stay(why error) {
	if t.stays++; t.why == nil {
		t.why = why
	}
}

// beginAgain is called if the work folder is not as this call has left it. The server can do what an earlier call has asked for at any
// moment, if the connection was lost before the answer: make the folder, take it away, or move the thing there. So the next look goes on
// with the thing, but only once.
func (t *ftpThing) beginAgain() bool {
	if t.hasBegunAgain {
		return false
	}
	t.hasBegunAgain, t.tried, t.wasCleared = true, false, false
	return true
}

func (t *ftpThing) reason() error {
	switch {
	case t.stays == 1:
		return t.why
	case t.stays > 1:
		return wire.Errorf(wire.CodeOf(t.why), "%d files and folders cannot be deleted, the first one for this reason: %s", t.stays, textOf(t.why))
	}
	return wire.Errorf(wire.CodeRemoteError, "the server says that it has deleted %q, but still shows it", t.Name)
}

// onFTP deletes things on an FTP server.
func (w *erasing) onFTP(ctx context.Context) error {
	s, err := dialFTP(ctx, w.b, w.folder)
	if err != nil {
		return err
	}
	defer s.Close()
	s.named = w.files.runtime.Named(w.Folder.Connection)
	if err := s.prove(); err != nil {
		if w.Ask && wire.CodeOf(err) == wire.CodeCannotErase {
			return nil // the server is not at work, and nobody can tell what is gone
		}
		return err
	}
	open := make([]*ftpThing, 0, len(w.Things))
	for _, t := range w.Things {
		path, err := w.b.Path(below(w.folder, t.Name))
		if err == nil && (folderOf(path) != w.folder || !itemID.MatchString(t.ID)) {
			err = wire.Errorf(wire.CodeInternal, "%q cannot be a thing in the trash", t.Name)
		}
		name := ""
		if err == nil {
			if name = nameOf(w.b.FTPPath(path)); !rcl.CanSendFTP(name) {
				err = errFTPName(w.b.Shown(path))
			}
		}
		if err == nil {
			open = append(open, &ftpThing{Erased: t, path: s.base + "/" + name, work: s.base + "/fb-" + t.ID + ".partial"})
		} else if !w.Ask {
			w.ended(t.Name, false, err)
		}
	}
	e := &ftpErase{erasing: w, ftpSession: s, prefix: strings.ToLower(rand.Text()[:8])}
	err = e.erase(ctx, open)
	switch wire.CodeOf(err) {
	case wire.CodePathNotFound, wire.CodeChanged, wire.CodeCannotErase: // they mean that nothing has happened
		return wire.Errorf(wire.CodeRemoteError, "the trash has changed while things in it were deleted: %s", textOf(err))
	}
	return err
}

func errFTPName(path string) error {
	return wire.Errorf(wire.CodeRemoteError, "the name of %q has a character that cannot be sent to an FTP server; delete it on the server", path)
}

const (
	// commandsAtOnce is how many commands are sent before the first answer. If the connection is lost, the
	// server can still carry out so many. Each of them takes a moment and names one place in the trash, so
	// nobody has to wait for that.
	commandsAtOnce = 32
	// thingsPerLook is after how many things a look tells which of them are gone. Until then, the caller hears
	// only their number. If there are very many, it is a tenth of them, because every look shows them all.
	thingsPerLook = 100
)

// erase tries once to delete each thing. Only a look after that tells which of them are gone.
func (e *ftpErase) erase(ctx context.Context, open []*ftpThing) error {
	for {
		shown, err := e.shown(open)
		if err != nil {
			return err
		}
		var gone, missing, begun, later []*ftpThing
		var next []ftpItem
		var tools []string
		atOnce := max(thingsPerLook, len(open)/10)
		for i, t := range open {
			entry, isThere := shown[nameOf(t.path)]
			_, hasWork := shown[nameOf(t.work)]
			switch {
			case !isThere && !hasWork && t.isDeleted:
				gone = append(gone, t)
			case !isThere && !hasWork:
				missing = append(missing, t)
			case e.Ask:
				if isThere && hasWork { // the last call was perhaps interrupted before it has moved anything there
					tools = append(tools, "RMD "+t.work)
				}
			case t.tried, hasWork && t.wasCleared:
				e.ended(t.Name, hasWork || t.hasLess, t.reason())
			case len(begun)+len(next) >= atOnce:
				later = append(later, t)
			case hasWork:
				begun = append(begun, t)
			case t.wasMoved: // and is gone, so this is another one
				e.ended(t.Name, false, wire.Errorf(wire.CodeChanged, "something else is at the place of %q by now", t.Name))
			default:
				if err := e.askTimes(open[i:], shown); err != nil {
					return err
				}
				isGone, err := e.compare(t, shown[nameOf(t.path)])
				if isGone {
					missing = append(missing, t)
					continue
				}
				var badName error
				if err == nil {
					var ends error
					if err, ends = e.tellLinks(t.Erased, func(path string) (bool, error) {
						path = e.pathIn(t, path)
						if !rcl.CanSendFTP(path) {
							badName = errFTPName(e.name(path))
							return false, badName
						}
						return e.isLink(ctx, t, path, entry.kind)
					}); ends != nil {
						return ends
					}
				}
				switch {
				case err == nil:
					next = append(next, ftpItem{t, t.path, entry.kind == wire.Folder})
				case err == badName, isUnseen(err), wire.CodeOf(err) == wire.CodeInUse:
					e.ended(t.Name, t.hasLess, err)
				case wire.CodeOf(err) == wire.CodeRemoteUnreachable && !e.IsLost(): // the server has no time for this one
					e.waits = cmp.Or(e.waits, err)
				default: // not about this thing, and nobody knows what has become of it
					return err
				}
			}
		}
		if err := e.areGone(gone); err != nil {
			return err
		}
		for some := range slices.Chunk(tools, commandsAtOnce) { // refused if something is in it
			if _, err := e.Send(some...); err != nil {
				return err
			}
		}
		if len(begun)+len(next) == 0 {
			return cmp.Or(e.settle(missing), e.waits)
		}
		full, err := e.take(ctx, next)
		if err != nil {
			return err
		}
		for _, item := range full { // what the server has refused has changed nothing
			e.rests(item.thing)
		}
		if err := e.clearHidden(ctx, next); err != nil {
			return err
		}
		for _, item := range full {
			if err := e.whole(ctx, item.thing); err != nil {
				return err
			}
		}
		for _, t := range begun { // this can take hours, and what was chosen has to go right after the look
			if err := e.clear(ctx, t); err != nil {
				return err
			}
		}
		open = slices.Concat(begun, later, missing)
		for _, item := range next {
			open = append(open, item.thing)
		}
	}
}

// askTimes asks for the time of the first of these things, if the row has one and the list has not, as that of vsftpd. So that
// not each of them takes a round trip, it asks for others after it at the same time.
func (e *ftpErase) askTimes(open []*ftpThing, shown map[string]ftpEntry) error {
	lacksTime := func(t *ftpThing) bool {
		entry, isThere := shown[nameOf(t.path)]
		return isThere && entry.kind == wire.File && entry.mtime == nil && entry.timeless == nil && t.MTime != nil && !t.tried
	}
	if !e.HasTimes() || !lacksTime(open[0]) {
		return nil
	}
	var names, commands []string
	for _, t := range open {
		if len(commands) == commandsAtOnce {
			break
		}
		if lacksTime(t) {
			names, commands = append(names, nameOf(t.path)), append(commands, "MDTM "+t.path)
		}
	}
	answers, err := e.Send(commands...)
	if err != nil {
		return err
	}
	for i, name := range names {
		entry := shown[name]
		if entry.mtime = answers[i].Time(); entry.mtime == nil {
			entry.timeless = &answers[i]
		}
		shown[name] = entry
	}
	return nil
}

// compare returns an error unless what the list has shown at the place of a thing is this thing. isGone says that nothing is
// there any more: somebody has deleted it since the list, perhaps a late request of an earlier call.
func (e *ftpErase) compare(t *ftpThing, entry ftpEntry) (isGone bool, err error) {
	err = e.check(t.Erased, wire.Entry{Kind: entry.kind, Size: entry.size, MTime: entry.mtime})
	answer := entry.timeless
	switch {
	case err != nil || answer == nil:
		return false, err
	case answer.Code/100 == 4:
		return false, wire.Errorf(wire.CodeRemoteUnreachable, "the server does not say now when %q was changed: %s", e.name(t.path), answer)
	}
	kind, err := e.kindOf(t.path)
	if err == nil && kind != "" { // the server has said the time before, so this is something else
		err = errOther(t.Name)
	}
	return err == nil, err
}

// rests takes back that something can have happened to a thing.
func (e *ftpErase) rests(t *ftpThing) {
	if !t.hasLess {
		e.erasing.rests(t.Name)
	}
}

// pathIn returns a place in a thing as the server writes it. Holds has it as the connection does.
func (e *ftpErase) pathIn(t *ftpThing, path string) string {
	return t.path + strings.TrimPrefix(e.b.FTPPath(below(e.folder, path)), e.b.FTPPath(e.folder))
}

// isLink reports whether a path in a thing that the server shows is a link. Everything above it is a real folder, and if
// this is one too, there is something in it. kind is what a list has just shown at the place of the thing itself.
func (e *ftpErase) isLink(ctx context.Context, t *ftpThing, path string, kind wire.EntryKind) (bool, error) {
	if slices.ContainsFunc(t.ends, func(above string) bool { return strings.HasPrefix(path, above+"/") }) {
		return false, nil
	}
	err := e.enter(path)
	switch code := wire.CodeOf(err); {
	case code == wire.CodeChanged:
		return true, nil
	case code == wire.CodePathNotFound: // so says also a link to a disk that is not mounted now, or to a closed folder
		if path != t.path {
			if kind, err = e.kindOf(path); err != nil {
				return false, err
			}
		}
		if kind != wire.Folder {
			t.ends = append(t.ends, path)
			return kind == wire.Link, nil
		}
		if e.isVsftpd { // which shows every link as one
			return false, nil
		}
	case err != nil || e.isVsftpd:
		return false, err
	default: // with some settings, the others do not say where the current folder really is
		list, err := e.look(path, e.listings[0])
		if isUnseen(err) { // somebody can have deleted it after it was entered, also a late request of our own
			if kind, unknown := e.kindOf(path); unknown != nil {
				return false, unknown
			} else if kind == "" {
				t.ends = append(t.ends, path)
				return false, nil
			}
		}
		if err != nil || len(list.entries) == 0 {
			return false, err
		}
	}
	if !e.begins(t.Name) { // it can be empty by now, and then this deletes it
		return false, cmp.Or(context.Cause(ctx), context.Canceled)
	}
	answers, err := e.Send("CWD "+e.base, "RMD "+path)
	if err != nil {
		return false, err
	}
	if answers[1].IsDone() {
		t.hasLess, t.isDeleted, t.ends = true, path == t.path, append(t.ends, path)
		e.wentAway(ctx, 1)
		return false, nil
	}
	e.rests(t)
	switch {
	case withoutPath(answers[1], path) == e.notEmpty:
		return false, nil
	case isNoFolder(answers[1]):
		return true, nil
	}
	return false, wire.Errorf(answers[1].CodeOr(wire.CodeInUse), "nobody can tell whether %q is a real folder, so nothing around it is deleted; perhaps a disk is mounted there, or it belongs to somebody else: %s", e.name(path), answers[1])
}

// kindOf returns what the lists of the folder around it show at a path, or "" if none has it.
func (e *ftpErase) kindOf(path string) (wire.EntryKind, error) {
	for _, way := range e.listings {
		list, err := e.look(folderOf(path), way)
		if isUnseen(err) { // of something that is there
			err = wire.Errorf(wire.CodeRemoteDenied, "%s", textOf(err))
		}
		if err != nil {
			return "", err
		}
		for _, entry := range list.entries {
			if entry.name == nameOf(path) {
				return entry.kind, nil
			}
		}
	}
	return "", nil
}

// shown returns what the server shows in the folder of the operation, by the names. It asks in the next way as
// long as a thing is missing.
func (e *ftpErase) shown(open []*ftpThing) (map[string]ftpEntry, error) {
	all := map[string]ftpEntry{}
	for _, way := range e.listings {
		list, err := e.look(e.base, way)
		if err != nil {
			return nil, err
		}
		for _, entry := range list.entries {
			if _, isKnown := all[entry.name]; !isKnown {
				all[entry.name] = entry
			}
		}
		if !slices.ContainsFunc(open, func(t *ftpThing) bool { _, isThere := all[nameOf(t.path)]; return !isThere }) {
			break
		}
	}
	return all, nil
}

// areGone ends things that the server does not have any more, if their folder is still there: without its
// disk, everything seems to be gone.
func (e *ftpErase) areGone(things []*ftpThing) error {
	if len(things) == 0 {
		return nil
	}
	if err := e.enter(e.base); err != nil {
		return err
	}
	for _, t := range things {
		e.ended(t.Name, false, nil)
	}
	return nil
}

// settle ends the things that no list shows and that this call has not deleted. The lists of vsftpd have
// everything. The others are asked for the names, with renames that change nothing. Only the answer that a name
// gets which nobody has means that a thing is gone, and only if the server allows renames at all.
func (e *ftpErase) settle(things []*ftpThing) error {
	if e.isVsftpd || len(things) == 0 {
		return e.areGone(things)
	}
	nobody := e.base + "/fb-" + e.prefix + ".partial"
	answers, err := e.Send("RNFR "+e.base, "RNTO "+e.base, "RNFR "+nobody)
	if err != nil {
		return err
	}
	canTell, words := hasName(answers[0]) && answers[2].Code/100 == 5, withoutPath(answers[2], nobody)
	whyNot := answers[0].CodeOr(answers[2].CodeOr(wire.CodeRemoteError))
	var gone, hidden []*ftpThing
	for some := range slices.Chunk(things, commandsAtOnce/4) {
		var commands []string
		for _, t := range some {
			commands = append(commands, "RNFR "+t.path, "RNTO "+t.path, "RNFR "+t.work, "RNTO "+t.work)
		}
		answers, err := e.Send(commands...)
		if err != nil {
			return err
		}
		for i, t := range some {
			atPath, atWork := answers[4*i], answers[4*i+2]
			t.wasMoved = t.wasMoved || hasName(atWork)
			switch {
			case canTell && withoutPath(atPath, t.path) == words && withoutPath(atWork, t.work) == words:
				gone = append(gone, t)
				continue
			case t.stays > 0:
				t.why = t.reason()
			case hasName(atPath), hasName(atWork):
				t.why = wire.Errorf(wire.CodeRemoteError, "%q is still there, but the server does not show it, so nobody can tell what it is; perhaps it is a link that leads nowhere, or too many things are beside it; delete it on the server, and take it off the list", t.Name)
			default:
				code := atPath.CodeOr(atWork.CodeOr(whyNot))
				t.why = wire.Errorf(code, "the server does not show %q, and nobody can tell whether it is still there; look for it on the server, and take it off the list if it is gone", t.Name)
			}
			hidden = append(hidden, t)
		}
	}
	if err := e.areGone(gone); err != nil || e.Ask {
		return err
	}
	for _, t := range hidden {
		e.ended(t.Name, t.wasMoved || t.hasLess, t.why)
	}
	return nil
}

// hasName reports whether an answer to RNFR says that something has the name.
func hasName(answer rcl.FTPAnswer) bool { return answer.Code/100 == 3 }

// ftpItem is something that take deletes: a thing, or a part of one.
type ftpItem struct {
	thing    *ftpThing
	path     string
	isFolder bool // or a link that the server shows as one
}

// take deletes files, links and empty folders. It returns the folders that have something in them.
func (e *ftpErase) take(ctx context.Context, items []ftpItem) (full []ftpItem, err error) {
	for some := range slices.Chunk(items, commandsAtOnce/2) {
		var commands []string
		for _, item := range some {
			if item.path == item.thing.path {
				if item.thing.tried = true; !e.begins(item.thing.Name) {
					return nil, cmp.Or(context.Cause(ctx), context.Canceled)
				}
			}
			commands = append(commands, "DELE "+item.path)
			if item.isFolder {
				commands = append(commands, "RMD "+item.path)
			}
		}
		answers, err := e.Send(commands...)
		if err != nil {
			return nil, err
		}
		gone := int64(0)
		for _, item := range some {
			answer := answers[0]
			answers = answers[1:]
			if item.isFolder {
				if !answer.IsDone() { // it is no link
					answer = answers[0]
				}
				answers = answers[1:]
			}
			switch t := item.thing; {
			case answer.IsDone():
				if item.path != t.work { // which was no part of the thing
					gone++
				}
				t.isDeleted = t.isDeleted || item.path == t.path
			case !item.isFolder:
				t.stay(wire.Errorf(answer.CodeOr(wire.CodeRemoteDenied), "the server refuses to delete %q: %s", e.name(item.path), answer))
			case withoutPath(answer, item.path) == e.notEmpty:
				full = append(full, item)
			default:
				t.stay(wire.Errorf(answer.CodeOr(wire.CodeInUse), "the server refuses to delete the folder %q; perhaps a disk is mounted there, or it is a link or belongs to somebody else: %s", e.name(item.path), answer))
			}
		}
		if gone > 0 {
			e.wentAway(ctx, gone)
		}
	}
	return full, nil
}

// closeTrash closes the folder of the operation for all other accounts, once in a call and before anything gets a work
// folder in it: whoever may write there could put a link in the place of that. It stays closed.
func (e *ftpErase) closeTrash() error {
	if e.closed != nil {
		return nil
	}
	if _, err := e.stillReal(); err != nil { // or a folder that a link leads to would be closed
		return err
	}
	answers, err := e.Send("SITE CHMOD 700 " + e.base)
	if err == nil {
		e.closed = &answers[0]
	}
	return err
}

// isShut reports whether no other account can put a link in the place of a work folder or of something in it. If the
// server has refused to close the folder around it, the permissions have to tell.
func (e *ftpErase) isShut(work string) (bool, error) {
	if e.closed.IsDone() {
		return true, nil
	}
	if e.others == nil {
		var err error
		if e.others, err = e.askForOthers(); err != nil {
			return false, err
		}
	}
	if e.others.canWrite {
		return false, nil
	}
	list, err := e.look(work, e.listings[0])
	if isUnseen(err) || err == nil && list.mode&writeOfOthers != 0 {
		return false, nil
	}
	return err == nil && (!e.others.canLook || !e.others.canExchange), err
}

// ftpOthers is what other accounts may do with the folder of the operation, if nobody can say it: everything.
type ftpOthers struct {
	canLook, canWrite bool // into it, and in it
	canExchange       bool // it, or the trash around it, for something else
}

// These are permissions of other accounts.
const (
	allOfOthers   = 0o077
	writeOfOthers = 0o022
)

// askForOthers begins above: a link in the place of a folder shows the permissions of what it leads to, and only where
// others may not write, they cannot have put one there.
func (e *ftpErase) askForOthers() (*ftpOthers, error) {
	around := e.base
	if above := folderOf(around); above != e.top {
		around = above
	}
	var lists []ftpList
	for _, folder := range []string{around, e.base} {
		list, err := e.look(folder, e.listings[0])
		if isUnseen(err) {
			return &ftpOthers{true, true, true}, nil
		}
		if err != nil {
			return nil, err
		}
		lists = append(lists, list)
	}
	trash, base := lists[0], lists[1].mode
	return &ftpOthers{
		canLook: base&allOfOthers != 0, canWrite: base&writeOfOthers != 0,
		// Whoever may write further up can only exchange everything there at once, and has to know the names in it for
		// that.
		canExchange: trash.mode&allOfOthers != 0 && (trash.mode|trash.modeAbove)&writeOfOthers != 0,
	}, nil
}

// whole deletes a folder that has something in it.
func (e *ftpErase) whole(ctx context.Context, t *ftpThing) error {
	if err := e.closeTrash(); err != nil {
		return err
	}
	// That the server says yes to MKD does not mean that nothing was there, see tryRMD. So the rename asks first. Since the
	// look at the beginning, somebody can have put a link in the place of the folder of the operation.
	answers, err := e.stillReal("RNFR "+t.work, "RNTO "+t.work, "MKD "+t.work)
	if err != nil {
		if answers != nil {
			_, _ = e.Send("RMD " + t.work)
		}
		return err
	}
	switch isThere, made := hasName(answers[0]), answers[2]; {
	case isThere && !t.wasCleared: // what an earlier call has left, or a link of somebody else, and no list has shown it
		t.tried = false
		return e.clear(ctx, t)
	case isThere, !made.IsDone():
		if !isThere {
			if answers, err = e.Send("RNFR "+t.work, "RNTO "+t.work); err != nil || hasName(answers[0]) && t.beginAgain() {
				return err
			}
		}
		t.stay(wire.Errorf(made.CodeOr(wire.CodeRemoteDenied), "the server refuses to make a folder beside %q, which is needed to delete it: %s", e.name(t.path), made))
		return nil
	}
	isShut, err := e.isShut(t.work)
	if err != nil {
		return err
	}
	if !isShut {
		t.stay(errOpen)
		_, err := e.Send("CWD "+e.base, "RMD "+t.work)
		return err
	}
	if !e.begins(t.Name) {
		return cmp.Or(context.Cause(ctx), context.Canceled)
	}
	answers, err = e.Send("SITE CHMOD 700 "+t.work, "RNFR "+t.path, "RNTO "+e.newName(t))
	if err != nil {
		return err
	}
	if !answers[2].IsDone() {
		why := e.cannotMove(t.path, answers[1], answers[2])
		answers, err := e.Send("RNFR "+t.work, "RNTO "+t.work, "RMD "+t.work)
		if err != nil || (!hasName(answers[0]) || !answers[2].IsDone()) && t.beginAgain() { // it is gone, or has something in it
			return err
		}
		t.stay(why)
		return nil
	}
	t.wasMoved = true
	if err := e.remove(ctx, t, t.work); err != nil {
		return err
	}
	t.isDeleted = t.stays == 0
	return nil
}

// clear deletes the work folder that an earlier call has left, with everything in it. If something was in it, the
// thing had been moved there. Otherwise the next look tells whether it is still at its place.
func (e *ftpErase) clear(ctx context.Context, t *ftpThing) error {
	if t.wasCleared = true; !e.begins(t.Name) {
		return cmp.Or(context.Cause(ctx), context.Canceled)
	}
	if err := e.closeTrash(); err != nil {
		return err
	}
	before := t.stays
	full, err := e.take(ctx, []ftpItem{{t, t.work, true}}) // somebody can have put a link there
	if err == nil && (len(full) > 0 || t.stays > before) {
		// vsftpd says the same of a folder with something in it and of one that is not there.
		answers, err := e.Send("RNFR "+t.work, "RNTO "+t.work)
		if err != nil {
			return err
		}
		if !hasName(answers[0]) && t.beginAgain() {
			if t.stays = before; before == 0 {
				t.why = nil
			}
			return nil
		}
	}
	if err == nil && len(full) > 0 {
		err = e.empty(ctx, t)
	}
	t.tried = t.stays > 0
	return err
}

// empty deletes a work folder with something in it for clear. Before anything in it goes, remove lets the server prove that
// it is still in the trash.
func (e *ftpErase) empty(ctx context.Context, t *ftpThing) error {
	isShut, err := e.isShut(t.work)
	if err != nil {
		return err
	}
	if !isShut {
		t.stay(errOpen)
		return nil
	}
	return e.remove(ctx, t, t.work)
}

// clearHidden asks for the work folders of things that the server has just deleted at once. An earlier call can have
// moved the thing there, and something else has its place by now. The lists of vsftpd would have shown that. Only
// folders are ever moved there, and one with something in it needs its work folder anyway, see whole.
func (e *ftpErase) clearHidden(ctx context.Context, items []ftpItem) error {
	if e.isVsftpd {
		return nil
	}
	items = slices.DeleteFunc(slices.Clone(items), func(item ftpItem) bool {
		return !item.thing.isDeleted || item.thing.Kind == wire.File
	})
	for some := range slices.Chunk(items, commandsAtOnce) {
		var commands []string
		for _, item := range some {
			commands = append(commands, "RMD "+item.thing.work)
		}
		answers, err := e.Send(commands...)
		if err != nil {
			return err
		}
		for i, item := range some {
			switch t, answer := item.thing, answers[i]; {
			case answer.IsDone(), withoutPath(answer, t.work) == e.missing:
			case withoutPath(answer, t.work) == e.notEmpty:
				if err := e.clear(ctx, t); err != nil {
					return err
				}
				t.isDeleted = t.stays == 0
			default:
				t.isDeleted = false // settle asks in another way
			}
		}
	}
	return nil
}

// newName returns a path in the work folder that nothing has.
func (e *ftpErase) newName(t *ftpThing) string {
	e.moved++
	return fmt.Sprintf("%s/%s-%d", t.work, e.prefix, e.moved)
}

func (e *ftpErase) cannotMove(path string, from, to rcl.FTPAnswer) error {
	if !hasName(from) {
		to = from
	}
	return wire.Errorf(wire.CodeInUse, "the server refuses to move the folder %q, so it is not deleted; perhaps a disk is mounted there, or it belongs to somebody else: %s", e.name(path), to)
}

// remove deletes the work folder of a thing or a folder in it, with everything in it. It is a real folder, and has
// been moved to where it is. What is further below comes up into the work folder first. So no path gets longer
// than a server takes, and after an interruption all that is left is in the work folder.
func (e *ftpErase) remove(ctx context.Context, t *ftpThing, path string) error {
	seen := map[string]bool{}
	before := t.stays
	for way := 0; ; way++ {
		isLast := way >= len(e.listings)-1
		list, err := e.look(path, e.listings[min(way, len(e.listings)-1)])
		switch {
		case isUnseen(err):
			t.stay(wire.Errorf(wire.CodeRemoteDenied, "%s", textOf(err)))
			return nil
		case err != nil:
			return err
		case path == t.work:
			t.number = cmp.Or(t.number, list.number) // the last way does not tell it
			// The last proof can be hours old, and this can be the list of whatever a link leads to by now. vsftpd needs no
			// new proof: look has entered the folder and asked where that is.
			err := e.isSame(list.above)
			if err == nil && !e.isVsftpd {
				_, err = e.stillReal()
			}
			if err != nil {
				return err
			}
		case t.number != "" && list.above != "" && list.above != t.number:
			t.stay(wire.Errorf(wire.CodeRemoteDenied, "%q does not seem to be a real folder; perhaps it is a link to another one", e.name(path)))
			return nil
		}
		// Links go before anything here gets another place. After that, those to something beside them would lead
		// nowhere, and some servers do not show such links.
		items := e.unseen(t, path, list.entries, seen)
		isNew := len(items) > 0
		t.wasMoved = t.wasMoved || isNew
		full, err := e.take(ctx, items)
		if err != nil {
			return err
		}
		if path != t.work {
			err = e.moveUp(t, full)
		} else {
			for _, item := range full {
				if err = e.remove(ctx, t, item.path); err != nil {
					break
				}
			}
		}
		if err != nil {
			return err
		}
		// Some servers do not delete the current folder, or end the connection after that.
		answers, err := e.Send("CWD "+e.base, "RMD "+path)
		if err != nil {
			return err
		}
		if answers[1].IsDone() {
			if path != t.work {
				e.wentAway(ctx, 1)
			}
			if t.stays = before; before == 0 { // somebody else has deleted what was refused
				t.why = nil
			}
			return nil
		}
		if isLast && !isNew {
			if t.stays == before {
				t.stay(wire.Errorf(answers[1].CodeOr(wire.CodeRemoteError), "the server refuses to delete the folder %q, although it shows nothing in it; perhaps there is a link that leads nowhere, which some servers do not show; delete it on the server: %s", e.name(path), answers[1]))
			}
			return nil
		}
	}
}

// unseen returns what is new in the list of a folder.
func (e *ftpErase) unseen(t *ftpThing, path string, entries []ftpEntry, seen map[string]bool) (items []ftpItem) {
	for _, entry := range entries {
		if seen[entry.name] {
			continue
		}
		seen[entry.name] = true
		item := ftpItem{t, path + "/" + entry.name, entry.kind == wire.Folder}
		if rcl.CanSendFTP(entry.name) {
			items = append(items, item)
		} else {
			t.stay(errFTPName(e.name(item.path)))
		}
	}
	return items
}

// moveUp moves folders into the work folder of the thing.
func (e *ftpErase) moveUp(t *ftpThing, folders []ftpItem) error {
	for some := range slices.Chunk(folders, commandsAtOnce/2) {
		var commands []string
		for _, item := range some {
			commands = append(commands, "RNFR "+item.path, "RNTO "+e.newName(t))
		}
		answers, err := e.Send(commands...)
		if err != nil {
			return err
		}
		for i, item := range some {
			if !answers[2*i+1].IsDone() {
				t.stay(e.cannotMove(item.path, answers[2*i], answers[2*i+1]))
			}
		}
	}
	return nil
}
