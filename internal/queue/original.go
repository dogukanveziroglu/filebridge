package queue

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A move to another connection is a copy of everything, and then the originals go to the trash beside them, each with
// one rename. Everything that was chosen has two items: that of the copy, which goes the way of every copy, and one for
// the original, which waits until nothing is left to copy.
//
// Nobody can compare a whole folder and rename it in one moment. So an original is looked at three times: when it is
// copied, right before the rename, and after it, in the trash. Only the last look finds what was written while the
// server did the rename. What cannot be known counts as a difference. And what a program writes later, because it still
// has a file open, is found by the seal: a hash over all that the last look has seen, which an erase compares.
//
// Before the copy, everything is refused that certainly could not go. A folder goes as a whole or not at all.

// noSeal is the seal of an original that nobody has found in the trash as it was copied. It fits nothing.
const noSeal = ""

// countOriginals says what has become of the originals of a transfer.
func countOriginals(tx *sql.Tx, transfer int64) (*wire.Originals, error) {
	var all wire.Originals
	err := tx.QueryRow("SELECT count(*), coalesce(sum(state = 'done'), 0), coalesce(sum(state = 'failed'), 0) FROM items INDEXED BY items_by_place WHERE transfer = ? AND place = -1", transfer).
		Scan(&all.Total, &all.Done, &all.Failed)
	if err == nil {
		err = tx.QueryRow(`SELECT coalesce(sum(isUnclear), 0), coalesce(sum(iif(isUnclear, 0, size)), 0)
			FROM (SELECT size, EXISTS (SELECT 1 FROM doubts WHERE doubts.id = trash.id) AS isUnclear FROM trash WHERE transfer = ? AND upload = 0 AND erased = 0)`, transfer).
			Scan(&all.Unclear, &all.Bytes)
	}
	return &all, err
}

// cannotGo is the reason why nothing of a chosen thing is copied, because of something in it.
type cannotGo struct {
	format string // with the name of the chosen thing and the reason
	reason string
	// canHelp says that somebody can change that and try again.
	canHelp bool
}

func (c cannotGo) Error() string { return c.reason }

func (c cannotGo) about(chosen wire.Location) error {
	err := wire.Errorf(wire.CodeCannotMove, c.format, shown(chosen), c.reason)
	if c.canHelp {
		return AfterAChange{err}
	}
	return err
}

const (
	takeOut     = "Take it out of the folder"
	giveNewName = "Give it another name"
)

// cannotCopy is for something in a chosen folder that a copy leaves out. help says what the user can do.
func cannotCopy(help, format string, args ...any) error {
	return cannotGo{"nothing of %q was copied, because something in it cannot be: %s. " + help + ", and try again. If you copy the folder instead, that is left out, and only the original has it",
		fmt.Sprintf(format, args...), true}
}

const notAllSeen = "nobody can be sure that all of %q would be copied, so nothing of it was: %s. When that is solved, try again. If you copy it instead, something can be missing there that only the original has"

// lookForTime asks for the time of a file that was chosen, or its size, if the list of the server does not have it.
func (s *Service) lookForTime(ctx context.Context, r *run, at wire.Location, found []wire.Entry) ([]wire.Entry, error) {
	if len(found) != 1 || unknownOf(found[0]) == "" {
		return found, nil
	}
	one, err := s.lookAt(ctx, r, at)
	return []wire.Entry{one}, err
}

// mayLeave returns an error if something that was chosen certainly cannot be taken away from its place. trashes has what
// was found out about the folders above such things.
func (s *Service) mayLeave(ctx context.Context, r *run, t transfer, it item, before seen, found []wire.Entry, trashes map[wire.Location]error) error {
	e, at := found[0], it.source
	if err := before.compare(e); err != nil {
		return err
	}
	switch {
	case len(found) > 1:
		return wire.Errorf(wire.CodeCannotMove, "a folder and a file have the name %q, so nobody can say which of them to take away; copy them, and then delete the originals", shown(at))
	case e.Kind == wire.Link:
		return wire.Errorf(wire.CodeCannotMove, "%q is a symbolic link, and only files and folders can go to another connection", shown(at))
	case e.Kind != wire.File && e.Kind != wire.Folder:
		return wire.Errorf(wire.CodeCannotMove, "%q is neither a file nor a folder, and only these can go to another connection", shown(at))
	}
	if what := unknownOf(e); what != "" {
		return cannotGo{format: what, reason: shown(at)}.about(at)
	}
	err := s.ask(ctx, r, func() error { return s.files.CanMove(ctx, at, e.Kind) }, at)
	if err != nil {
		return cannotLeave(at, err)
	}
	s.alive(r) // there can be a thousand of them in one step
	folder := above(at)
	err, known := trashes[folder]
	if !known {
		if err = s.tryTrash(ctx, r, t, folder); unsettled(err) || errors.As(err, new(held)) {
			return err
		}
		trashes[folder] = err
	}
	if wire.CodeOf(err) == wire.CodeCannotMove { // it says all
		return err
	}
	return cannotLeave(at, err)
}

// unknownOf returns the text for a file that nobody could compare later, or "".
func unknownOf(e wire.Entry) string {
	const text = "so nobody could tell later whether it is still what was copied; copy %[1]q, and then delete the original"
	switch {
	case e.Kind != wire.File:
	case e.MTime == nil:
		return "the server does not say when %[2]q was changed, " + text
	case e.Size == nil:
		return "the server does not say how large %[2]q is, " + text
	}
	return ""
}

// cannotLeave is the error for a thing that the server would not give another place.
func cannotLeave(at wire.Location, err error) error {
	if err == nil || unsettled(err) || errors.As(err, new(held)) || errors.Is(err, ErrAtWork) {
		return err
	}
	code, reason := wire.CodeOf(err), message(err)
	if errors.Is(err, ErrCannotMove) && code != wire.CodeCannotMove {
		code, reason = wire.CodeCannotMove, "the server cannot give it another place"
	}
	isLasting := errors.As(err, new(lasting)) || code == wire.CodeInUse
	err = wire.Errorf(code, "%q cannot be taken away from there, so nothing of it was copied: %s", shown(at), reason)
	if isLasting {
		return lasting{err}
	}
	return err
}

// errStays is for an original that the server does not give away although everything of it was copied.
func errStays(u upload, err error) error {
	reason, help := message(err), "Try again"
	if link := new(os.LinkError); errors.As(err, &link) { // it names both places once more
		reason = link.Err.Error()
	}
	if wire.CodeOf(err) == wire.CodeRemoteDenied {
		help = "Change its rights, and try again"
	}
	return wire.Errorf(wire.CodeOf(err), "everything of %q was copied, but it cannot be taken away from there, so it stays where it is: %s. %s", shown(u.Source), reason, help)
}

// tryTrash makes a folder in the trash beside some things, only to find out whether that is possible, and removes it.
func (s *Service) tryTrash(ctx context.Context, r *run, t transfer, folder wire.Location) error {
	path, err := s.trashFolder(ctx, r, t, folder)
	if err == nil {
		s.tidyFolder(r, wire.Location{Connection: folder.Connection, Path: path})
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r.folder = wire.Location{}
	return err
}

// allCanGo returns an error if something in a folder is not copied, or cannot be compared later.
func allCanGo(it item, listing wire.Listing) error {
	for _, e := range listing.Entries {
		path := shown(wire.Location{Connection: it.source.Connection, Path: e.Path})
		switch {
		case e.Kind == wire.Link:
			return cannotCopy(takeOut, "%q is a symbolic link", path)
		case e.Kind == wire.Foreign:
			return cannotCopy(takeOut, "%q %s", path, whyForeign(e.Name))
		case e.Kind != wire.File && e.Kind != wire.Folder:
			return cannotCopy(takeOut, "%q is neither a file nor a folder", path)
		case e.Kind == wire.Folder && IsTrash(e.Name):
			return cannotCopy(giveNewName, "%q has a name that filebridge uses for its trash", path)
		case unknownOf(e) != "":
			return cannotGo{format: unknownOf(e), reason: path}
		}
	}
	if !listing.Complete || listing.Next != nil {
		return cannotGo{format: notAllSeen, reason: fmt.Sprintf("the folder %q could not be read completely: %s", shown(it.source), strings.Join(listing.Warnings, "; ")), canHelp: true}
	}
	return nil
}

// isGivenUp reports whether nobody tries again to read a folder after an error.
func isGivenUp(it item, err error) bool {
	if err == nil || unsettled(err) || errors.As(err, new(held)) || errors.Is(err, ErrAtWork) || errors.Is(err, errWaits) {
		return false
	}
	return errors.As(err, new(cannotGo)) || errors.As(err, new(lasting)) || hopeless(wire.CodeOf(err)) || it.attempts >= len(retryPauses)
}

// below are the items below a chosen thing. The order of the tables is fixed, because SQLite would begin with all items of
// the transfer. The arguments are the thing and the transfer.
const below = `WITH RECURSIVE below(n) AS (SELECT n FROM items INDEXED BY items_by_place WHERE transfer = ?2 AND place = ?1
	UNION ALL SELECT items.n FROM below CROSS JOIN items INDEXED BY items_by_place ON items.transfer = ?2 AND items.place = below.n) `

// refuse gives up a chosen thing because of a folder in it. All folders are read before the first copy, so nothing of the
// thing is at the target. Its item is again as it was before anybody has looked, so another try reads all of it.
func (s *Service) refuse(ctx context.Context, r *run, t transfer, it item, err error) {
	var problem cannotGo
	_ = s.writeUntil(ctx, r, func(tx *sql.Tx) error {
		chosen := it
		for chosen.parent != 0 {
			var err error
			if chosen, err = itemByNumber(tx, chosen.parent); err != nil {
				return err
			}
		}
		switch {
		case errors.As(err, &problem):
			err = problem.about(chosen.source)
		case it.n != chosen.n:
			err = wire.Errorf(wire.CodeOf(err), notAllSeen, shown(chosen.source), message(err))
		}
		if text := newNameText(chosen); text != "" {
			if err := unwarn(tx, t.n, text); err != nil {
				return err
			}
		}
		_, name := split(chosen.source.Path)
		// First the thing itself, which fails if nobody wants it any more. Then what is below it goes out of the numbers.
		err := expectOne(tx.Exec(`UPDATE items SET kind = '', state = 'failed', error = ?, target_path = ?, size = NULL, mtime = NULL, inside = 0, existed = 0, problem = NULL,
			attempts = attempts + 1, not_before = 0, starts = 0 WHERE n = ? AND (SELECT state FROM items AS other WHERE other.n = ?) = 'scan' AND `+transferIsActive,
			packReason(s.payload(err)), join(t.target.Path, name), chosen.n, it.n))
		if err != nil {
			return err
		}
		return exec(tx,
			sqlf(below+`UPDATE transfers SET total = total - gone.shown, skipped = transfers.skipped - gone.skipped, failed = transfers.failed - gone.failed, bytes_total = bytes_total - gone.bytes
				FROM (SELECT coalesce(sum(shown), 0) AS shown, coalesce(sum(state = 'skipped'), 0) AS skipped, coalesce(sum(state = 'failed'), 0) AS failed,
					coalesce(sum(bytes), 0) AS bytes FROM items WHERE n IN (SELECT n FROM below)) AS gone
				WHERE transfers.n = ?2`, chosen.n, t.n),
			sqlf(below+"DELETE FROM items WHERE n IN (SELECT n FROM below)", chosen.n, t.n))
	})
}

// freeOriginals lets the originals go whose copies are done, when nothing is left to copy. The others stay where they
// are, and the items of their copies say why.
func (s *Service) freeOriginals(r *run, t transfer) {
	_ = s.write(r, func(tx *sql.Tx) error {
		return exec(tx, sqlf("UPDATE items SET state = 'queued', not_before = 0, starts = 0 WHERE n IN (SELECT original.n"+fromReady+` = ?)
			AND (SELECT state FROM transfers WHERE n = ?) = 'active' AND NOT EXISTS (`+unfinishedItems+" UNION ALL SELECT 1 FROM uploads WHERE transfer = ? AND item <> 0)", t.n, t.n, t.n, t.n))
	})
}

// takeAway takes one original to the trash, from queued to done.
func (s *Service) takeAway(ctx context.Context, r *run) {
	var t transfer
	var it item
	err := s.begun(r, s.write(r, func(tx *sql.Tx) (err error) {
		if it, err = r.begin(tx, queued); err != nil {
			return err
		}
		t, err = transferByNumber(tx, it.transfer)
		return err
	}))
	if err != nil {
		return
	}
	s.show(r, wire.ItemMoving)
	u, isTried, err := s.triedMove(ctx, r, t, &it)
	isThere := false // whether it is certainly in the trash, and only nobody has looked at it there
	if err == nil && isTried {
		err = s.read(r, func(tx *sql.Tx) (err error) {
			isThere, err = has(tx, "SELECT 1 FROM trash WHERE id = ?1 AND upload = 0 AND NOT EXISTS (SELECT 1 FROM doubts WHERE id = ?1)", u.Item)
			return err
		})
	}
	isLeft := false // whether there is still something at both places, which the user has read
	if err == nil && isTried && !isThere && it.seen.Left {
		asked := s.askTried(r, it, u)
		isLeft = errors.Is(asked, ErrPartly) || errors.Is(asked, ErrExists)
		isTried = !isLeft // so this is a new move, see goesOn, and what is in the trash has an entry of its own
	}
	if err == nil && !isTried {
		u = upload{}
		if err = s.prepareOriginal(ctx, r, t, &it, &u); errors.Is(err, errWaits) {
			err = s.wait(r, it, 0, nil)
		}
	}
	if err == nil {
		err = s.beginMove(r, t, &it, &u)
	}
	switch {
	case errors.Is(err, errWaits), errors.Is(err, errArrived):
		return
	case err != nil:
		more := append(missingCopies(s, err), sqlf("UPDATE items SET kind = ? WHERE n = ?", it.kind, it.n))
		if isLeft { // the next try asks once more what is at both places: by then, it can be only in the trash
			it.seen.Left = true
			more = append(more, sqlf("UPDATE items SET seen = ? WHERE n = ?", packSeen(it.seen), it.n))
		}
		s.conclude(r, it, queued, err, more...)
		if u.Target.Path != "" {
			s.tidy(r, u.Target)
		}
	case isThere:
		s.moved(r, t, it, u, "")
	case isTried:
		s.settleOriginal(ctx, r, t, it, u)
	default:
		s.finishMove(r, t, it, u, false, false)
	}
}

// prepareOriginal looks at the copy and at the original. It returns nil only if everything was copied, all of it is at the
// target, and all of the original is still what was copied. With an upload that has begun, its place in the trash stays.
func (s *Service) prepareOriginal(ctx context.Context, r *run, t transfer, it *item, u *upload) error {
	copied, err := s.allCopied(r, *it)
	if copied.n != 0 {
		it.kind = storedKind(wire.EntryKind(copied.kind)) // clients see that, also if nobody looks at the original any more
	}
	if err != nil {
		return err
	}
	if err := s.copyIsThere(ctx, r, t, *it, copied); err != nil {
		return err
	}
	if u.n == 0 {
		*u = moveOf(t, *it)
		folder, err := s.trashFolder(ctx, r, t, above(it.source))
		if u.Target.Path = join(folder, it.targetPath); err == nil && it.seen.Left {
			err = s.otherPlace(ctx, r, it, u)
		}
		switch {
		case isMissing(err): // the folder around it is gone, so it is gone too
			return s.errOriginalGone(r, t, *it)
		case err != nil:
			return err
		}
	}
	if err := s.isAsCopied(ctx, r, t, it, copied); err != nil {
		return err
	}
	u.Seen = entry(it.source.Path, it.size, it.mtime)
	return nil
}

// allCopied returns the item of a copy, or an error if something of the original was not copied. The error is errWaits if
// that goes on again.
func (s *Service) allCopied(r *run, it item) (copied item, err error) {
	var files, noFiles, others, busy int64
	var firstFile, firstOther string
	err = s.readCopied(r, it.parent, func(tx *sql.Tx) (err error) {
		if copied, err = itemByNumber(tx, it.parent); err != nil {
			return err
		}
		return tx.QueryRow(below+`SELECT coalesce(sum(kind = 'file'), 0), coalesce(sum(kind = 'file' AND state <> 'done'), 0), coalesce(sum(kind <> 'file' AND state <> 'done'), 0),
			coalesce(sum(state IN ('scan', 'make', 'queued', 'copying', 'committing')), 0),
			coalesce(min(iif(kind = 'file' AND state <> 'done', source_path, NULL)), ''), coalesce(min(iif(kind <> 'file' AND state <> 'done', source_path, NULL)), '')
			FROM items WHERE n = ?1 OR n IN (SELECT n FROM below)`, it.parent, it.transfer).Scan(&files, &noFiles, &others, &busy, &firstFile, &firstOther)
	})
	name := shown(it.source)
	all := fmt.Sprintf("all of %q", name)
	path := func(path string) string { return shown(wire.Location{Connection: it.source.Connection, Path: path}) }
	switch {
	case err != nil:
	case busy > 0: // somebody has just asked for another try
		err = errWaits
	case noFiles == 0 && others == 0:
	case copied.kind == file:
		err = notCopied("it", "", "%q was not copied", name)
	case noFiles == 0:
		err = notCopied(all, "", "the folder %q could not be made at the target", path(firstOther))
	case noFiles == 1:
		err = notCopied(all, "", "1 of the %d files in %q was not copied, %q", files, name, path(firstFile))
	default:
		err = notCopied(all, "", "%d of the %d files in %q were not copied, such as %q", noFiles, files, name, path(firstFile))
	}
	return copied, err
}

// notCopied is the error for an original of which the target does not have everything. name is what the text calls it, and
// help is what the user can do.
func notCopied(name, help, format string, args ...any) error {
	reason := fmt.Sprintf(format, args...)
	return stays{wire.Errorf(wire.CodeNotCopied, "%s, so %s stays where it is%s", reason, name, help), reason + help}
}

// notThere is the error for a copy that is not complete at the target any more. The items are those of what is missing.
type notThere struct {
	error
	items []int64
}

func (n notThere) Unwrap() error { return n.error }

// missingCopies makes these items fail, so that another try copies them again.
func missingCopies(s *Service, err error) []statement {
	var missing notThere
	if !errors.As(err, &missing) {
		return nil
	}
	reason := packReason(s.payload(wire.Errorf(wire.CodeNotCopied, "it was copied, but it is not at the target any more, or has another size there")))
	return []statement{sqlf("UPDATE items SET state = 'failed', verified = '', error = ? WHERE state = 'done' AND n IN (SELECT value FROM json_each(?))", reason, packJSON(missing.items))}
}

// copyIsThere looks for everything that was copied. It is an error if the target folder is not proven, or if something is
// missing or has another size.
func (s *Service) copyIsThere(ctx context.Context, r *run, t transfer, it, copied item) error {
	rules, err := s.rules(ctx, r, t.target)
	if err != nil {
		return err
	}
	if !rules.VirtualFolders {
		if err := s.provesTarget(ctx, r, t, it); err != nil {
			return err
		}
	}
	gone, files, first, err := s.findMissing(ctx, r, copied, wire.Location{Connection: t.target.Connection}, rules)
	if err != nil || len(gone) == 0 {
		return err
	}
	if !rules.VirtualFolders { // its disk can have gone just now
		if err := s.provesTarget(ctx, r, t, it); err != nil {
			return err
		}
	}
	name, path := shown(it.source), shown(wire.Location{Connection: it.source.Connection, Path: first})
	const help = ". To copy it once more, try again"
	what := fmt.Sprintf("%q", name)
	switch {
	case copied.kind == file:
		err = notCopied(what, help, "the copy of %q is not at the target any more, or has another size there", name)
	case files == 0:
		err = notCopied(what, help, "the copy of the folder %q is not at the target any more", path)
	case files == 1:
		err = notCopied(what, help, "1 file of %q is not at the target any more, or has another size there, %q", name, path)
	default:
		err = notCopied(what, ". To copy them once more, try again", "%d files of %q are not at the target any more, or have another size there, such as %q", files, name, path)
	}
	return notThere{err, gone}
}

// provesTarget is needTarget for an original. If only the user says that the folder is the right one, that is good enough
// for a copy, but the disk can come back and hide the copies. On this computer, the place where the disk is mounted
// still proves it.
func (s *Service) provesTarget(ctx context.Context, r *run, t transfer, it item) error {
	if err := s.needTarget(ctx, r, t); err != nil {
		return err
	}
	err := s.readCopied(r, it.parent, func(tx *sql.Tx) (err error) {
		t, err = transferByNumber(tx, t.n) // the question can have been answered just now
		return err
	})
	if err == nil && t.emptied == takenAway && t.mount.String == "" {
		err = wire.Errorf(wire.CodeCannotMove, "the target folder has lost its marker, so nobody can prove that the copy of %q is on the right disk. Copy it once more, look at the new copy, and then delete the original", shown(it.source))
	}
	return err
}

// nameAndKind is something in a folder: an object store can have a file and a folder of the same name.
type nameAndKind struct{ name, kind string }

// findMissing returns the items of what is not at the target, how many of them are files, and the source of the first
// file, or of the first folder if there is no file. at has only the connection of the target.
func (s *Service) findMissing(ctx context.Context, r *run, copied item, at wire.Location, rules Names) (gone []int64, files int, first string, err error) {
	firstFolder := ""
	isGone := func(it item) {
		gone = append(gone, it.n)
		if it.kind != file {
			firstFolder = cmp.Or(firstFolder, it.source.Path)
			return
		}
		files++
		first = cmp.Or(first, it.source.Path)
	}
	at.Path = copied.targetPath
	if copied.kind == file {
		found, err := s.lookAt(ctx, r, at)
		if err != nil && !isMissing(err) {
			return nil, 0, "", err
		}
		if err != nil || !isCopy(found, copied) {
			isGone(copied)
		}
		return gone, files, first, nil
	}

	type part struct {
		item
		isGone bool
	}
	isWhole := false // whether the list of a folder has all names; some servers do not show those with a dot
	for todo := []part{{item: copied}}; len(todo) > 0; {
		folder := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		here := map[nameAndKind]wire.Entry{}
		if !folder.isGone {
			at.Path = folder.targetPath
			listing, err := s.list(ctx, r, at)
			isWhole = listing.Complete && listing.Next == nil
			switch {
			case err == nil:
				s.alive(r)
			case unsettled(err), errors.As(err, new(held)):
				return nil, 0, "", err
			case isMissing(err), wire.CodeOf(err) == wire.CodeNotAFolder:
				folder.isGone = true
			default: // some servers do not say what is missing
				isThere, hasErr := s.has(ctx, r, at)
				if hasErr != nil || isThere {
					return nil, 0, "", err
				}
				folder.isGone = true
			}
			for _, e := range listing.Entries {
				k := nameAndKind{key(e.Name, rules.IgnoreCase), string(e.Kind)}
				if _, known := here[k]; !known {
					here[k] = e
				}
				here[nameAndKind{e.Name, string(e.Kind)}] = e // two names can be apart after all
			}
		}
		if folder.isGone && !rules.VirtualFolders {
			isGone(folder.item)
		}
		inside, err := s.rowsIn(r, copied, folder.n)
		if err != nil {
			return nil, 0, "", err
		}
		slices.SortFunc(inside, func(a, b item) int { return -strings.Compare(a.source.Path, b.source.Path) })
		var filesHere []item
		for _, it := range inside {
			_, name := split(it.targetPath)
			e, isThere := here[nameAndKind{name, it.kind}]
			if !isThere {
				e, isThere = here[nameAndKind{key(name, rules.IgnoreCase), it.kind}]
			}
			switch {
			case it.kind == dir:
				todo = append(todo, part{it, !isThere && !rules.VirtualFolders && (isWhole || folder.isGone)}) // an object store need not show it
			case !isThere || !isCopy(e, it):
				filesHere = append(filesHere, it)
			}
		}
		slices.Reverse(filesHere)
		for _, it := range filesHere {
			isGone(it)
		}
	}
	return gone, files, cmp.Or(first, firstFolder), nil
}

// isCopy reports whether a file at the target has the size of what was copied.
func isCopy(found wire.Entry, it item) bool {
	return found.Kind == wire.File && found.Size != nil && it.size != nil && *found.Size == *it.size
}

// isStill reports whether something is what was copied. The time of a folder says nothing.
func isStill(found wire.Entry, copied item) bool {
	if string(found.Kind) != copied.kind {
		return false
	}
	return copied.kind != file || isCopy(found, copied) && found.MTime != nil && copied.mtime != nil && isSameTime(*found.MTime, *copied.mtime)
}

// difference is what tells an original from its copy.
type difference struct {
	path  string // of the first thing that differs
	gone  bool   // it is not there any more
	isOwn bool   // the marker of the transfer is beside it, so it is the copy itself
	// isUncopied says that it is what the transfer has read last, but has not come to the target.
	isUncopied bool
}

// contents are the items of the copy of a folder. They tell what was in the original.
type contents struct {
	copied  item
	folders map[string]item // by their paths from the first one; the walk takes them out one after the other
	marker  string          // the name of the marker
	size    int64           // of all files that were seen and have not changed
}

// hasMarker reports whether the marker of the transfer is in a folder. Then that is the target folder.
func (c *contents) hasMarker(l wire.Listing) bool {
	return c.marker != "" && slices.ContainsFunc(l.Entries, func(e wire.Entry) bool { return e.Name == c.marker })
}

// goOn returns nil if the other folders have to be read after a difference was found, only to look for the marker.
func (c *contents) goOn(first *difference) error {
	if first.isOwn || c.marker == "" {
		return errDiffers
	}
	return nil
}

// compare looks for the first difference between a folder and what was copied of it. The names that were copied and are
// not in the list are returned: nobody can say yet what that means.
func (c *contents) compare(inside string, l wire.Listing, rows []item) (first *difference, missing []item) {
	here := map[string]item{}
	for _, it := range rows {
		_, name := split(it.source.Path) // which never changes, unlike the one at the target
		here[name] = it
	}
	differs := func(path string, isUncopied bool) {
		if first == nil || path < first.path {
			first = &difference{path: path, isUncopied: isUncopied}
		}
	}
	for _, e := range l.Entries {
		it, isKnown := here[e.Name]
		delete(here, e.Name)
		switch {
		case !isKnown || !isStill(e, it):
			differs(join(inside, e.Name), false)
		case it.state != done: // it was about to be copied once more, so its row says what is here and not what is there
			differs(join(inside, e.Name), true)
		case it.kind == dir:
			c.folders[join(inside, e.Name)] = it
		default:
			c.size += *it.size
		}
	}
	for _, name := range l.Dead {
		if _, isKnown := here[name]; !isKnown {
			differs(join(inside, name), false)
		}
	}
	if first != nil {
		first.isOwn = c.hasMarker(l)
	}
	for _, it := range here {
		missing = append(missing, it)
	}
	slices.SortFunc(missing, func(a, b item) int { return strings.Compare(a.source.Path, b.source.Path) })
	return first, missing
}

// walk reads a folder and everything in it, and calls each for every folder in the order of the names, with its path from
// the first one. A trash is left out, and comes back as a result. If something cannot be read, each gets the error and
// decides.
func (s *Service) walk(ctx context.Context, r *run, at wire.Location, each func(inside string, l wire.Listing, err error) error) (trashes []wire.Location, err error) {
	for todo := []string{""}; len(todo) > 0; {
		inside := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		folder := at
		if inside != "" {
			folder.Path = join(at.Path, inside)
		}
		l, err := s.list(ctx, r, folder)
		if saysNothing(err) {
			return trashes, err
		}
		s.alive(r)
		l.Entries = slices.DeleteFunc(slices.Clone(l.Entries), func(e wire.Entry) bool {
			isTrash := e.Kind == wire.Folder && isMadeByUs(e.Name)
			if isTrash {
				trashes = append(trashes, wire.Location{Connection: at.Connection, Path: join(folder.Path, e.Name)})
			}
			return isTrash
		})
		slices.SortStableFunc(l.Entries, func(a, b wire.Entry) int { return strings.Compare(a.Name, b.Name) })
		if err := each(inside, l, err); err != nil {
			return trashes, err
		}
		for _, e := range slices.Backward(l.Entries) {
			if e.Kind == wire.Folder {
				todo = append(todo, join(inside, e.Name))
			}
		}
	}
	return trashes, nil
}

// holdsThings reports whether something is in one of these trashes. Some servers keep the empty folder of an operation
// there. If nobody can say it, the answer is yes.
func (s *Service) holdsThings(r *run, trashes []wire.Location) bool {
	for _, trash := range trashes {
		folders := []wire.Location{trash} // the first one is not that of an operation, unless its name says so
		for i := 0; i < len(folders); i++ {
			l, err := s.list(s.ctx, r, folders[i])
			switch {
			case isMissing(err):
				continue
			case err != nil, !l.Complete, l.Next != nil:
				return true
			}
			s.alive(r)
			if i > 0 && len(l.Entries) > 0 {
				return true
			}
			for _, e := range l.Entries {
				if e.Kind != wire.Folder || isOperation(trash.Path) {
					return true
				}
				folders = append(folders, wire.Location{Connection: trash.Connection, Path: join(trash.Path, e.Name)})
			}
		}
	}
	return false
}

// mostLooks is how many more missing names of an original are looked for after one has certainly gone. Only something that a list has
// left out can still be found so, and many servers read the whole folder to say that a name is not there.
const mostLooks = 10

// errDiffers ends a walk that has found a difference.
var errDiffers = errors.New("it is not what was copied")

func incomplete(at wire.Location, l wire.Listing) error {
	return wire.Errorf(wire.CodeRemoteError, "the folder %q could not be read completely: %s", shown(at), strings.Join(l.Warnings, "; "))
}

// isAsCopied compares an original with what was copied of it. It fills in what the item is and how large, for its entry in
// the trash.
func (s *Service) isAsCopied(ctx context.Context, r *run, t transfer, it *item, copied item) error {
	rules, err := s.rules(ctx, r, it.source)
	if err != nil {
		return err
	}
	found, err := s.lookAt(ctx, r, it.source)
	switch {
	case isMissing(err):
		return s.errOriginalGone(r, t, *it)
	case err != nil:
		return err
	case rules.isBareLink(found):
		// What it leads to went first. Its content was copied, and a link has nothing to lose.
		it.kind, it.size, it.mtime = string(wire.Link), nil, found.MTime
		return nil
	case !isStill(found, copied):
		return difference{path: ""}.staysAs(*it, copied)
	case copied.kind == file:
		it.kind, it.size, it.mtime = storedKind(found.Kind), found.Size, found.MTime
		return nil
	}

	// What is missing is no loss, because the target has it. So something new or changed counts more, wherever it is.
	var first, gone *difference
	isGone := func(path string) {
		if gone == nil {
			gone = &difference{path: path, gone: true}
		}
	}
	looks := 0 // since the first one that has gone
	c := contents{copied: copied, folders: map[string]item{"": copied}}
	_, c.marker = split(t.marker)
	_, err = s.walk(ctx, r, it.source, func(inside string, l wire.Listing, err error) error {
		folder := wire.Location{Connection: it.source.Connection, Path: strings.TrimSuffix(it.source.Path+"/"+inside, "/")}
		if first != nil {
			// It stays anyway. But if the target is inside of it, whoever deletes it deletes the copy too, and has to know.
			if first.isOwn = c.hasMarker(l); first.isOwn {
				return errDiffers
			}
			return nil
		}
		if isMissing(err) {
			isGone(inside)
			return nil
		}
		var rows []item
		if err == nil {
			rows, err = s.rowsIn(r, copied, c.folders[inside].n)
		}
		if err != nil {
			return err
		}
		delete(c.folders, inside)
		var missing []item
		if first, missing = c.compare(inside, l, rows); first != nil {
			return c.goOn(first)
		}
		for _, one := range missing {
			if gone != nil { // so it stays anyway
				if looks++; looks > mostLooks {
					break
				}
			}
			_, name := split(one.source.Path)
			// Most servers do not list a link that leads nowhere.
			switch found, err := s.lookAt(ctx, r, wire.Location{Connection: it.source.Connection, Path: folder.Path + "/" + name}); {
			case err != nil && !isMissing(err):
				return err
			case err == nil && rules.isBareLink(found):
			case err == nil && isStill(found, one): // so the list has left it out, and can have left out more
				return incomplete(folder, l)
			case err != nil:
				isGone(join(inside, name))
			default:
				first = &difference{path: join(inside, name), isOwn: c.hasMarker(l)}
				return c.goOn(first)
			}
		}
		if (!l.Complete || l.Next != nil) && l.Dead == nil {
			return incomplete(folder, l)
		}
		return nil
	})
	if err == nil {
		if first = cmp.Or(first, gone); first != nil {
			err = errDiffers
		}
	}
	if errors.Is(err, errDiffers) {
		if first.gone { // if all of it has gone, that is something else: a rename without an answer can have come to its end
			if _, err := s.lookAt(ctx, r, it.source); isMissing(err) {
				return s.errOriginalGone(r, t, *it)
			} else if err != nil {
				return err
			}
		}
		return first.staysAs(*it, copied)
	}
	if err != nil {
		return err
	}
	it.kind, it.size, it.mtime = storedKind(found.Kind), &c.size, found.MTime
	return nil
}

// readCopied is read for what is known about a copy. If the transfer was taken off the list meanwhile, nothing is known,
// and everything would look as if it was new. Then the error is errInterrupted.
func (s *Service) readCopied(r *run, copied int64, f func(*sql.Tx) error) error {
	isKnown := false
	err := s.read(r, func(tx *sql.Tx) (err error) {
		if isKnown, err = has(tx, "SELECT 1 FROM items WHERE n = ?", copied); err != nil || !isKnown {
			return err
		}
		return f(tx)
	})
	if err == nil && !isKnown {
		return errInterrupted
	}
	return err
}

// rowsIn returns what was copied of one folder.
func (s *Service) rowsIn(r *run, copied item, folder int64) (rows []item, err error) {
	err = s.readCopied(r, copied.n, func(tx *sql.Tx) (err error) {
		rows, err = ownItems(tx, copied.transfer, folder)
		return err
	})
	return rows, err
}

func (s *Service) errOriginalGone(r *run, t transfer, it item) error {
	var goal string
	err := s.readCopied(r, it.parent, func(tx *sql.Tx) error {
		return tx.QueryRow("SELECT target_path FROM items WHERE n = ?", it.parent).Scan(&goal)
	})
	if err != nil {
		return err
	}
	return wire.Errorf(wire.CodePathNotFound, "%q is not at its place any more, so nothing was taken away. Its copy is at %q", shown(it.source), shown(wire.Location{Connection: t.target.Connection, Path: goal}))
}

// stays is the error for an original that stays where it is. short is the reason alone, for as long as nobody knows whether it
// has stayed.
type stays struct {
	error
	short string
}

func (s stays) Unwrap() error { return s.error }

// hasOtherName reports whether the copy has another name than the original. Then an update would go into a folder of
// somebody else.
func hasOtherName(it, copied item) bool {
	_, own := split(it.source.Path)
	_, given := split(copied.targetPath)
	return writeSlash(own, "／") != writeSlash(given, "／")
}

// staysAs says that an original stays where it is, and what the user can do.
func (d difference) staysAs(it, copied item) error {
	name := shown(it.source)
	path := strings.TrimSuffix(name+"/"+d.path, "/")
	help := "Copy it again with the rule that replaces older files (--update). If that leaves nothing out, look at the copy, and then delete the original"
	if hasOtherName(it, copied) {
		help = "Copy it once more, look at the new copy, and then delete the original"
	}
	switch {
	case d.isOwn:
		return stays{wire.Errorf(wire.CodeCannotMove, "the target folder is inside of %q, by another way, so %q stays where it is. Whoever deletes %q deletes its copy too", name, name, name),
			"the target folder is inside of it, by another way"}
	case d.gone:
		return stays{wire.Errorf(wire.CodeChanged, "%q is not there any more since %q was copied, so %q stays where it is. The target still has it. Look at the copy, and then delete the original", path, name, name),
			fmt.Sprintf("%q is not there any more", path)}
	case d.path == "":
		return stays{wire.Errorf(wire.CodeChanged, "%q was changed since it was copied, so it stays where it is. %s", name, help), "it was changed since it was copied"}
	}
	return stays{wire.Errorf(wire.CodeChanged, "%q is new, or was changed, since %q was copied, so %q stays where it is. %s", path, name, name, help),
		fmt.Sprintf("%q is new, or was changed, since it was copied", path)}
}

// settleOriginal finds out what has become of the rename of an original that was interrupted or whose answer was lost. The
// server is only asked. If the original is still at its old place, all looks begin anew before the same rename is sent
// again, because meanwhile anything can have changed. Until its end is known, the database keeps both places.
func (s *Service) settleOriginal(ctx context.Context, r *run, t transfer, it item, u upload) {
	s.mu.Lock()
	r.folder = above(u.Target)
	s.mu.Unlock()
	if u.receipt != nil { // the server has said that it has gone, and only the last look has not come to its end
		s.moved(r, t, it, u, "")
		return
	}
	r.silent = r.silent || it.reason != nil && waits(it.reason.Code) || it.seen.Tried == u.Item
	found, err := s.lookBack(r, &u)
	if saysNothing(err) {
		s.unclear(r, t, it, u, err)
		return
	}
	isOther := err == nil && u.isOther(found, it)
	if isOther { // it can have been copied once more since the rename was sent
		var copied item
		readErr := s.readCopied(r, it.parent, func(tx *sql.Tx) (err error) {
			copied, err = itemByNumber(tx, it.parent)
			return err
		})
		if readErr != nil {
			s.unclear(r, t, it, u, readErr)
			return
		}
		isOther = !isStill(found, copied)
	}
	if err == nil && u.looksOther(found, it) { // somebody can have used the old name again after the thing had gone
		there, err := s.lookAt(s.ctx, r, u.Target)
		switch {
		case saysNothing(err):
			s.unclear(r, t, it, u, err)
			return
		case err == nil && (isOther && !u.isOther(there, it) || u.isSame(there, it)):
			s.moved(r, t, it, u, "")
			return
		}
	}
	err = s.askMove(r, it, u, true, true)
	switch {
	case !errors.Is(err, ErrNotMoved):
		s.finishMove(r, t, it, u, true, true, err)
	case t.state != active:
		s.notMoved(r, t, it, u, nil)
	case isOther && it.seen.Tried != u.Item: // the server can still do it, so the list keeps the place
		s.giveUp(r, t, it, u, wire.Errorf(wire.CodeRemoteError, "the server has given no answer, and it was changed since it was copied"))
	case isOther: // it is only one file, and the next look would say no more
		s.notMoved(r, t, it, u, s.errOtherOriginal(r, it))
	default:
		s.sendAgain(ctx, r, t, it, u)
	}
}

// errOtherOriginal is for something else at the old place of an original that has certainly not gone.
func (s *Service) errOtherOriginal(r *run, it item) error {
	var copied item
	err := s.readCopied(r, it.parent, func(tx *sql.Tx) (err error) {
		copied, err = itemByNumber(tx, it.parent)
		return err
	})
	if err != nil {
		return err
	}
	return difference{}.staysAs(it, copied)
}

// sendAgain is settleOriginal for one that is still at its old place.
func (s *Service) sendAgain(ctx context.Context, r *run, t transfer, it item, u upload) {
	later := func() {
		_ = s.write(r, func(tx *sql.Tx) error {
			return exec(tx, sqlf("UPDATE uploads SET not_before = ?, starts = 0 WHERE n = ?", time.Now().Add(takenPause).UnixMilli(), u.n))
		})
	}
	if !s.takesPlace(r) {
		later()
		return
	}
	// The user can have ended the transfer while the server was asked. From here on, a pause ends the looks.
	err := s.read(r, func(tx *sql.Tx) (err error) {
		t, err = transferByNumber(tx, t.n)
		return err
	})
	if err == nil && t.state != active {
		s.mu.Lock()
		r.looks = false
		s.mu.Unlock()
		s.notMoved(r, t, it, u, nil)
		return
	}
	if err == nil {
		err = s.prepareOriginal(ctx, r, t, &it, &u)
	}
	s.mu.Lock()
	r.looks = false // from here on, nothing stops it
	s.mu.Unlock()
	if err == nil {
		err = s.write(r, func(tx *sql.Tx) error {
			// It can have been copied once more, so this is about what goes this time.
			err := expectOne(tx.Exec("UPDATE items SET kind = ?, size = ?, mtime = ? WHERE n = ? AND "+transferIsActive, it.kind, packSize(it.size), packTime(it.mtime), it.n))
			if err != nil {
				return err
			}
			return exec(tx,
				sqlf("UPDATE uploads SET size = ?, mtime = ? WHERE n = ?", packSize(it.size), packTime(it.mtime), u.n),
				sqlf("UPDATE trash SET kind = ?1, size = ?2, mtime = iif(?1 = 'file', ?3, NULL) WHERE id = ?4", it.kind, packSize(it.size), packTime(it.mtime), u.Item))
		})
	}
	var short stays
	switch {
	case err == nil:
		s.finishMove(r, t, it, u, true, false)
	case errors.Is(err, errWaits), isMissing(err): // it has gone just now, or there is more to copy
		later()
	case unsettled(err), errors.As(err, new(held)), errors.Is(err, ErrAtWork):
		s.unclear(r, t, it, u, err)
	case it.seen.Tried == u.Item && (hopeless(wire.CodeOf(err)) || errors.As(err, new(lasting))):
		// It was given up before, and the user has asked again. Since then, the server has said that it is still there.
		s.notMoved(r, t, it, u, err, missingCopies(s, err)...)
	case errors.As(err, &short):
		s.giveUp(r, t, it, u, wire.Errorf(wire.CodeRemoteError, "the server has given no answer, and %s", short.short), missingCopies(s, err)...)
	case hopeless(wire.CodeOf(err)) || errors.As(err, new(lasting)):
		s.giveUp(r, t, it, u, err)
	default:
		s.unclear(r, t, it, u, err)
	}
}

// takesPlace gives a settling step one of the places for the looks at originals, see share.
func (s *Service) takesPlace(r *run) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	own, total := 0, 0
	for other := range s.runs {
		if other == r || other.kind != leaving && !other.looks {
			continue
		}
		if other.transfer == r.transfer {
			own++
		}
		if time.Since(other.moved) < quietLimit {
			total++
		}
	}
	if own >= workers || total >= 2*workers || total >= workers && own > 0 {
		return false
	}
	r.looks = true
	return true
}

// proof is what the last look at an original has found, after it has got into the trash.
type proof struct {
	isAbout bool // whether it is about an original at all, or about something of a part that is not as in the plan
	isOfRun bool // the second of these
	seal    any  // for its entry: noSeal if it is not proven, NULL for a file or a link, and a hash for a folder
	// size and mtime are those of what is in the trash, as far as somebody has seen all of it, see trashRow.
	size  *int64
	mtime *time.Time
	// err says why the item has failed although the thing is in the trash, and problem why the entry is not proven. If
	// nobody could look, another try looks once more.
	err, problem error
	tryAgain     bool
	warning      string
	hasTrash     bool // whether something is in a trash inside of it
}

// lastLook looks at the copy and at the original in the trash. It returns false if that has to be done later, and has
// written that down then.
func (s *Service) lastLook(r *run, t transfer, it item, u upload) (p proof, hasEnded bool) {
	if it.n == 0 { // the transfer was removed, so nobody knows what was copied
		err := s.read(r, func(tx *sql.Tx) (err error) {
			p.isAbout, err = has(tx, "SELECT 1 FROM trash WHERE id = ? AND moved_to IS NOT NULL", u.Item)
			return err
		})
		p.seal, p.problem = noSeal, wire.Errorf(wire.CodeChanged,
			"%q went to the trash, but its transfer was taken off the list before anybody could look at it there. Look at it, and at its copy, before you delete it for good", shown(u.Source))
		return p, err == nil
	}
	if it.isLookedInto(u) {
		return s.lookOfRun(r, t, it, u)
	}
	if t.isPart() && r.kind == settling && u.way == "" {
		return s.lookAtLate(r, it, u)
	}
	if !it.isOriginal() {
		return p, true
	}
	p = proof{isAbout: true, seal: noSeal}
	name := shown(u.Source)
	var copied item
	err := s.readCopied(r, it.parent, func(tx *sql.Tx) (err error) {
		if copied, err = itemByNumber(tx, it.parent); err == nil {
			t, err = transferByNumber(tx, t.n) // it can have been cancelled since
		}
		return err
	})
	if err != nil {
		_ = s.postpone(r, u, err)
		return p, false
	}
	isThere, copyErr := s.seesCopy(r, t, copied)
	if copyErr != nil && t.state != cancelled { // a cancellation ends the waiting for the target
		if s.postpone(r, u, copyErr) {
			return p, false
		}
	}
	if copyErr == nil && !isThere {
		p.err = wire.Errorf(wire.CodeChanged, "%q went to the trash, and its copy cannot be seen any more; the two connections may lead to the same place. Put %q back", name, name)
		p.problem = p.err
		return p, true
	}
	first, err := s.lookInTrash(r, it, copied, u, &p)
	switch {
	case err != nil && s.postpone(r, u, err):
		return p, false
	case err != nil:
		p.err, p.tryAgain = errNobodyLooked(it, err), true
	case first != nil:
		path, what := strings.TrimSuffix(name+"/"+first.path, "/"), "written at the last moment"
		if first.isUncopied {
			what = "not copied"
		}
		help := "copy it again with the rule that replaces older files (--update)"
		if hasOtherName(it, copied) {
			help = "copy it once more, as a new copy"
		}
		p.err = wire.Errorf(wire.CodeChanged, "%q went to the trash, but %q was %s, and the target does not have that. Put %q back, and %s", name, path, what, name, help)
	case copyErr != nil:
		p.err, p.tryAgain = errNobodyLooked(it, copyErr), true
	case p.warning != "": // the server shows nothing, so nobody can say that it is as it was copied
		p.problem = wire.Errorf(wire.CodeChanged, "%s", p.warning)
	}
	if p.err != nil {
		p.seal, p.problem = noSeal, p.err
	}
	return p, true
}

// errTwoPlaces is for an original of which nobody knew for some time where it is.
var errTwoPlaces = wire.Errorf(wire.CodeRemoteError, "the server has given no answer, and something around it was moved since")

func errNobodyLooked(it item, err error) error {
	return wire.Errorf(wire.CodeOf(err), "%q went to the trash, but nobody could look at it there, or at its copy: %s. Look at both before you delete it for good", shown(it.source), message(err))
}

// seesCopy reports whether the copy can still be seen after its original has gone. If it has gone too, the two
// connections lead to one place.
func (s *Service) seesCopy(r *run, t transfer, copied item) (bool, error) {
	at := wire.Location{Connection: t.target.Connection, Path: copied.targetPath}
	if t.state == cancelled { // nobody wants to wait for a connection that is known not to answer
		s.mu.Lock()
		isShut := slices.ContainsFunc(s.places.Depends(at), func(c string) bool { return s.gates[c] != nil && s.gates[c].reason != nil })
		s.mu.Unlock()
		if isShut {
			return false, wire.Errorf(wire.CodeRemoteUnreachable, "the target does not answer")
		}
	}
	rules, err := s.rules(s.ctx, r, at)
	if err != nil || rules.VirtualFolders && copied.kind != file {
		return err == nil, err
	}
	isThere, err := s.has(s.ctx, r, at)
	if err != nil || isThere || t.state == cancelled {
		return isThere, err
	}
	if !rules.VirtualFolders { // its disk can have gone just now
		err = s.needTarget(s.ctx, r, t)
	}
	return false, err
}

// lookInTrash compares an original in the trash with what was copied. Something that is missing is no difference: the copy
// has it, and a relative link that leads out of the folder leads nowhere from there. It fills in the seal, or a warning if
// the server shows nothing.
func (s *Service) lookInTrash(r *run, it, copied item, u upload, p *proof) (first *difference, err error) {
	rules, err := s.rules(s.ctx, r, u.Target)
	if err != nil {
		return nil, err
	}
	found, err := s.lookAt(s.ctx, r, u.Target)
	if found.Kind == wire.File && copied.kind == file {
		p.size, p.mtime = found.Size, found.MTime
	}
	switch {
	case isMissing(err):
		if _, err := s.folder(s.ctx, r, above(u.Target)); err != nil {
			if isMissing(err) {
				err = wire.Errorf(wire.CodeRemoteError, "its folder in the trash is missing too, so its disk may not be mounted")
			}
			return nil, err
		}
		p.warning = notShownText(u)
		return nil, nil
	case err != nil:
		return nil, err
	case rules.isBareLink(found):
		p.seal = nil
		return nil, nil
	case !isStill(found, copied):
		return &difference{}, nil
	case copied.state != done:
		return &difference{isUncopied: true}, nil
	case copied.kind == file:
		p.seal = nil
		return nil, nil
	}
	c, sealed := contents{copied: copied, folders: map[string]item{"": copied}}, newSealer()
	trashes, err := s.walk(s.ctx, r, u.Target, func(inside string, l wire.Listing, err error) error {
		if isMissing(err) && inside != "" { // since its folder was read
			return nil
		}
		var rows []item
		if err == nil {
			rows, err = s.rowsIn(r, copied, c.folders[inside].n)
		}
		if err != nil {
			return err
		}
		delete(c.folders, inside)
		if first, _ = c.compare(inside, l, rows); first != nil {
			return errDiffers
		}
		if (!l.Complete || l.Next != nil) && l.Dead == nil {
			return incomplete(wire.Location{Connection: u.Target.Connection, Path: strings.TrimSuffix(u.Target.Path+"/"+inside, "/")}, l)
		}
		sealed.add(inside, l, nil)
		return nil
	})
	p.hasTrash = s.holdsThings(r, trashes)
	if errors.Is(err, errDiffers) {
		return first, nil
	}
	if err == nil {
		p.seal, p.size = sealed.String(), &sealed.size
	}
	return nil, err
}

// writeProof writes down what the last look has found, after the thing was written down as arrived. The number of things
// that were in a trash inside of it is only for the user: they go along without a copy. isAlong is from goesAlong.
func (s *Service) writeProof(tx *sql.Tx, u upload, p proof, isAlong func(path string) bool) error {
	var problem *wire.ErrorPayload
	if p.problem != nil {
		problem = s.payload(p.problem)
	}
	changes := []statement{sqlf("UPDATE trash SET seal = ?, problem = ?, size = coalesce(?, size), mtime = coalesce(?, mtime) WHERE id = ?",
		p.seal, packReason(problem), packSize(p.size), packTime(p.mtime), u.Item)}
	if p.err != nil {
		next := seen{Trashed: true}
		if p.tryAgain {
			next.Tried = u.Item
			// By then, there can be other things in the trash below the old place. They have not gone along, see namesakes.
			if err := tx.QueryRow("SELECT coalesce(max(n), -1) FROM trash").Scan(&next.Last); err != nil {
				return err
			}
		}
		changes = append(changes, sqlf("UPDATE items SET state = 'failed', verified = '', error = ?, attempts = attempts + 1, seen = ? WHERE n = ?", packReason(problem), packSeen(next), u.item))
	}
	if err := exec(tx, changes...); err != nil || p.isOfRun {
		return err
	}
	rows, err := inTrashOf(tx, u.Source)
	if err != nil {
		return err
	}
	there, err := inTrashOf(tx, u.Target) // since an earlier look, or because somebody else has found out where it is
	if err != nil {
		return err
	}
	holds := 0
	for _, e := range append(rows, there...) {
		if isAlong(e.place) && strings.Count(e.place, "/") > strings.Count(u.Source.Path, "/") || strings.HasPrefix(e.place, u.Target.Path+"/") {
			holds++
		}
	}
	switch holds {
	case 0:
		if !p.hasTrash {
			return nil
		}
		return warn(tx, u.transfer, mostWarnings, fmt.Sprintf("%q went to the trash with a trash in it that was there already. What is in that was not copied.", shown(u.Source)))
	case 1:
		return warn(tx, u.transfer, mostWarnings, fmt.Sprintf("%q went to the trash with 1 thing in it that was there already. It was not copied.", shown(u.Source)))
	}
	return warn(tx, u.transfer, mostWarnings, fmt.Sprintf("%q went to the trash with %d things in it that were there already. They were not copied.", shown(u.Source), holds))
}

// sealer makes the seal of a folder: a hash over the paths, kinds, sizes and times of everything in it. The times of the
// folders say nothing, because they change with everything that is done there.
type sealer struct {
	hash hash.Hash
	size int64 // of all files
}

func newSealer() *sealer { return &sealer{hash: sha256.New()} }

// add adds one folder, in the order in which walk reads them. One that cannot be read has a mark of its own, so that it
// has a seal too, and the same one the next time.
func (s *sealer) add(inside string, l wire.Listing, err error) {
	fmt.Fprintf(s.hash, "%q %s %t\n", inside, wire.CodeOf(err), l.Complete && l.Next == nil || l.Dead != nil)
	for _, e := range l.Entries {
		size, mtime := "-", "-"
		if e.Kind == wire.File {
			if e.Size != nil {
				size = fmt.Sprint(*e.Size)
				s.size += *e.Size
			}
			if e.MTime != nil {
				mtime = packTime(e.MTime).(string)
			}
		}
		fmt.Fprintf(s.hash, "%q %s %s %s\n", e.Name, e.Kind, size, mtime)
	}
	for _, name := range slices.Sorted(slices.Values(l.Dead)) {
		fmt.Fprintf(s.hash, "%q dead\n", name)
	}
}

func (s *sealer) String() string { return hex.EncodeToString(s.hash.Sum(nil)) }

// lastingProblem is the problem of an entry that stays when another transfer works with it, also if that fails for another
// reason. Every other one is about the last try. But if the problem of an original that is not proven went, an erase of
// everything would take it, see isUnproven. And if that of something that canBeHidden went, the next erase would find nothing,
// and take that for a proof. The items of the other transfer have its own reason.
const lastingProblem = "iif((moved_to IS NOT NULL OR seal = '') AND erased = 0 AND problem ->> '$.code' = 'changed' OR " + canBeHidden + ", problem, NULL)"

// canBeHidden is true for an entry that the server has perhaps only hidden, see Erased.CanBeHidden, and otherwise NULL. An erase
// writes that into the problem, see writeEnd: the code and the text can also be those of a server that hides nothing.
const canBeHidden = "problem ->> '$.hidden'"

// asHidden is a reason, which is an expression, for an entry that canBeHidden.
func asHidden(reason string) string { return "json_set(" + reason + ", '$.hidden', json('true'))" }

// theProblem is a reason, which is an expression, for an entry that has perhaps another one already. What canBeHidden stays so, whatever
// else is wrong with it by now. So everything that writes a problem over another one goes through this.
func theProblem(reason string) string {
	return "json_patch(" + reason + ", iif(" + canBeHidden + ", '{\"hidden\":true}', '{}'))"
}

// newProblem is the change of an entry after a try that has failed for a reason, which is an expression. That nothing is
// at its place is news also for an original that was not proven: its seal says that from then on, if it comes back. And if
// nothing can be deleted there, somebody has looked at it by then and has chosen it again, so he needs to know what to do.
func newProblem(reason string) string {
	return fmt.Sprintf(`seal = iif(%[1]s ->> '$.code' = 'path_not_found' AND %[2]s IS NOT NULL AND (%[3]s) IS NOT TRUE, '', seal),
		problem = iif(%[1]s ->> '$.code' IN ('changed', 'cannot_erase') OR %[1]s ->> '$.code' = 'path_not_found' AND (%[3]s) IS NOT TRUE, %[4]s, coalesce(%[2]s, %[1]s))`,
		reason, lastingProblem, canBeHidden, theProblem(reason))
}

// isUnproven reports whether an entry is the original of a move to another connection that was not found in the trash as
// it was copied, or that has changed since. Only somebody who chooses it by itself deletes it for good. Otherwise a script
// that empties the trash every night would delete in the second night what it was refused in the first. As soon as a part of
// it can be gone, it is like everything else: somebody has chosen it. If such an entry was taken off the list, the same is
// so for everything around it, see keepAround. And a folder that a run has deleted is like that if something new was in it, see lookOfRun.
func (e trashRow) isUnproven() bool {
	isOpen := e.seal.Valid && e.seal.String == noSeal || e.movedTo != nil && e.problem != nil && e.problem.Code == wire.CodeChanged
	return e.erased == 0 && (isOpen || e.forgotten != "")
}

// unproven returns the places of such entries and of everything around them.
func unproven(rows []trashRow) map[wire.Location]bool {
	all := map[wire.Location]bool{}
	for _, e := range rows {
		if !e.isUnproven() {
			continue
		}
		for at := e.at(); at.Path != "" && !all[at]; at = above(at) {
			all[at] = true
		}
	}
	return all
}

// mostRefused is how often an erase leaves an original into which something was written. Otherwise a program that never
// stops writing there would keep it for ever. By then, somebody has been told twice, and has chosen it once more.
const mostRefused = 2

// isCompared reports whether an erase has to look at an entry before it begins. A file has no seal, because its size and
// its time say as much. As soon as a part of a folder can be gone, there is nothing to compare any more, and what is left
// has to go.
func (e trashRow) isCompared(isInside bool) bool {
	switch {
	case e.movedTo == nil || e.erased != 0:
		return false
	case e.refused >= mostRefused:
		return e.kind == file && !isInside // Erase compares it too, so it has to know what is there by now
	}
	return e.seal.Valid || e.kind == file
}

// comparedItems are the items of a group for whose things an erase has to read folders first, or to look at files in them.
// Files beside each other are compared with one list of their folder. The 2 is mostRefused.
const comparedItems = "SELECT n FROM items WHERE " + inGroup + ` AND state = 'queued' AND EXISTS (SELECT 1 FROM trash AS own JOIN trash AS one
	ON one.connection = own.connection AND one.place_key >= own.place_key AND one.place_key < own.place_key || '0' AND (one.n = own.n OR one.place > own.place || '/' AND one.place < own.place || '0')
	WHERE own.n = items.trash AND one.moved_to IS NOT NULL AND one.erased = 0 AND one.refused < 2 AND (one.seal IS NOT NULL OR one.kind = 'file' AND one.n <> own.n))`

// findStep finds the items for one step of an erase. If the thing of an item has to be compared first, that is the only
// one, and otherwise those around it that have not. To read many large folders before the first one goes would take hours,
// and what a program writes into that one meanwhile would go without a word.
func findStep(tx *sql.Tx, transfer int64, folder wire.Location, item int64) (group, error) {
	g := group{transfer: transfer, folder: folder, first: item, last: item}
	if isOne, err := has(tx, comparedItems, g.args()...); err != nil || isOne {
		return g, err
	}
	g, err := findGroup(tx, transfer, folder, item)
	if err != nil {
		return g, err
	}
	next := func(query string) (n sql.NullInt64, err error) {
		err = tx.QueryRow("SELECT n FROM ("+comparedItems+query, append(g.args(), item)...).Scan(&n)
		if errors.Is(err, sql.ErrNoRows) {
			return n, nil
		}
		return n, err
	}
	before, err := next(" AND n < ?) ORDER BY n DESC LIMIT 1")
	if err != nil {
		return g, err
	}
	after, err := next(" AND n > ?) ORDER BY n LIMIT 1")
	if err != nil {
		return g, err
	}
	if before.Valid {
		g.first = before.Int64 + 1
	}
	if after.Valid { // which can also be the last one of the group
		g.last = after.Int64 - 1
	}
	return g, nil
}

// sealed is what an erase has found at the place of an entry with a seal.
type sealed struct {
	isMissing bool
	asks      bool // of a thing: nobody can see it, so the step only asks whether it is gone, see eraseFolder
	seal      sql.NullString
	kind      string
	size      *int64
	mtime     *time.Time
	isBare    bool // a link that has nothing to lose, see isBareLink
}

// readSeals looks at everything with a seal that the next step of an erase would delete.
func (s *Service) readSeals(ctx context.Context, r *run, g group) (map[int64]sealed, error) {
	e := erasure{group: g}
	err := s.read(r, func(tx *sql.Tx) error {
		_, err := s.readErase(tx, &e, "state = 'queued'")
		return err
	})
	if err != nil {
		return nil, err
	}
	seals := map[int64]sealed{}
	var files map[string]wire.Entry // of the folder, by their names
	for _, th := range e.things {
		lacks := false
		for _, e := range append([]trashRow{th.trashRow}, th.inside...) {
			if !e.isCompared(e.n != th.n) {
				continue
			}
			if e.n == th.n && e.kind == file && files == nil {
				l, err := s.list(ctx, r, g.folder)
				if saysNothing(err) {
					return nil, err
				}
				files = map[string]wire.Entry{}
				for _, e := range l.Entries {
					files[e.Name] = e
				}
			}
			_, name := split(e.place)
			now, err := sealOf(files[name]), error(nil)
			if e.n != th.n || e.kind != file || now.kind != file || now.size == nil || now.mtime == nil { // some lists have no times
				now, err = s.readSeal(ctx, r, wire.Location{Connection: g.folder.Connection, Path: e.place})
			}
			if err != nil {
				return nil, err
			}
			seals[e.n], lacks = now, lacks || now.isMissing
		}
		if lacks && !seals[th.n].isMissing { // perhaps because all of the thing has gone
			_, err := s.lookAt(ctx, r, th.at())
			if saysNothing(err) {
				return nil, err
			}
			if isMissing(err) {
				seals[th.n] = sealed{isMissing: true}
			}
		}
		// Nobody can see a file that canBeHidden either, and a question does not say what has become of it. An erase does, and it
		// compares what is there with the entry. A folder of which a part can be gone is not in the seals at all.
		if now := seals[th.n]; now.isMissing && !(th.canBeHidden && th.kind == file) {
			now.asks = true
			seals[th.n] = now
		}
	}
	return seals, nil
}

func (s *Service) readSeal(ctx context.Context, r *run, at wire.Location) (now sealed, err error) {
	found, err := s.lookAt(ctx, r, at)
	hash := newSealer()
	switch {
	case saysNothing(err):
		return now, err
	case isMissing(err):
		return sealed{isMissing: true}, nil
	case err != nil:
		hash.add("", wire.Listing{}, err)
		return sealed{kind: unknown, seal: sql.NullString{String: hash.String(), Valid: true}}, nil
	case found.Kind == wire.Link:
		rules, err := s.rules(ctx, r, at)
		now = sealOf(found)
		now.isBare = rules.isBareLink(found)
		return now, err
	case found.Kind != wire.Folder:
		return sealOf(found), nil
	}
	_, err = s.walk(ctx, r, at, func(inside string, l wire.Listing, err error) error {
		hash.add(inside, l, err)
		return nil
	})
	return sealed{kind: tree, seal: sql.NullString{String: hash.String(), Valid: true}, size: &hash.size}, err
}

// sealOf is for everything but a folder.
func sealOf(found wire.Entry) (now sealed) {
	if now.kind = storedKind(found.Kind); found.Kind == wire.File {
		now.size, now.mtime = found.Size, found.MTime
	}
	return now
}

// isFile reports whether an entry without a seal is still the same file.
func (now sealed) isFile(e trashRow) bool {
	return now.kind == file && now.size != nil && e.size != nil && *now.size == *e.size && now.mtime != nil && e.mtime != nil && isSameTime(*now.mtime, *e.mtime)
}

// isUnread reports whether a thing has a seal that nobody has compared yet, because it has come since.
func (th *thing) isUnread(seals map[int64]sealed) bool {
	return slices.ContainsFunc(append([]trashRow{th.trashRow}, th.inside...), func(e trashRow) bool {
		_, isRead := seals[e.n]
		return e.isCompared(e.n != th.n) && !isRead
	})
}

// compareSeals returns an error if something was written into a thing since it was copied. Then the thing stays, and its
// entry has what is there by now: whoever chooses it again deletes that.
func (th *thing) compareSeals(tx *sql.Tx, seals map[int64]sealed, payload func(error) *wire.ErrorPayload) (why, err error) {
	if seals[th.n].asks {
		return nil, nil
	}
	for _, e := range append([]trashRow{th.trashRow}, th.inside...) {
		now, isInside := seals[e.n], e.n != th.n
		name := shown(wire.Location{Connection: th.connection, Path: e.path})
		switch {
		case !e.isCompared(isInside):
			continue
		case now.isMissing && (!isInside || e.refused > 0): // Erase finds out what a missing file means, and of the others the user was told
			continue
		case now.isBare: // what it leads to is somewhere else
			continue
		case now.isMissing:
			// It can be hidden for a moment, and then it would go without a look at it.
			reason := wire.Errorf(wire.CodeChanged, "%q is inside of %q, and is not at its place there, so nobody can say whether something was written into it, and nothing was deleted; look for it, and choose %[2]q again if you do not need that",
				name, shown(th.was()))
			why = cmp.Or(why, error(reason))
			if err := exec(tx, sqlf("UPDATE trash SET problem = "+theProblem("?")+", refused = refused + 1 WHERE n = ?", packReason(payload(reason)), e.n), keepNews("n = ?", e.n)); err != nil {
				return nil, err
			}
			continue
		case e.refused >= mostRefused:
			if now.kind == file {
				th.size, th.mtime = now.size, now.mtime
			}
			continue
		case e.seal.Valid && now.seal == e.seal, !e.seal.Valid && now.isFile(e):
			continue
		}
		reason := wire.Errorf(wire.CodeChanged, "something in %q may have been written after it was copied, so nothing was deleted; look at it, and choose it again if you do not need that", name)
		if e.refused+1 == mostRefused {
			reason = wire.Errorf(wire.CodeChanged, "something writes into %q again and again, so nothing was deleted. End that program, or choose %q once more: then it goes with whatever is in it by then", name, shown(th.was()))
		}
		why = cmp.Or(why, error(reason))
		// Whoever has counted the trash before has not seen this.
		if err := exec(tx, sqlf("UPDATE trash SET seal = ?, kind = iif(? = 'unknown', kind, ?), size = ?, mtime = ?, problem = "+theProblem("?")+", refused = refused + 1, created_at = max(?, "+afterAll+") WHERE n = ?",
			now.seal, now.kind, now.kind, packSize(now.size), packTime(now.mtime), packReason(payload(reason)), time.Now().UnixMilli(), e.n), keepNews("n = ?", e.n)); err != nil {
			return nil, err
		}
	}
	return why, nil
}
