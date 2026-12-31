package main

import (
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/term"

	"github.com/dogukanveziroglu/filebridge/internal/units"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// plainInterval is the time between two lines of progress that go to a file.
const plainInterval = 10 * time.Second

// progress shows how a transfer goes. At a terminal it writes one line again and again.
// Elsewhere it writes a new line when the state changes, and otherwise only now and then.
type progress struct {
	w     io.Writer
	width int // of the terminal; 0 if there is none
	line  string
	state string
	next  time.Time // for the next line without a terminal
}

func (a *app) newProgress() *progress {
	p := &progress{w: a.errOut}
	if a.json {
		p.w = io.Discard
	} else if f, ok := a.errOut.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		p.width = 80
		if width, _, err := term.GetSize(int(f.Fd())); err == nil && width > 0 {
			p.width = width
		}
	}
	return p
}

func (p *progress) show(t wire.Transfer, now time.Time) {
	p.write(describeTransfer(t), string(t.State), now)
}

// write is show for something else that has states.
func (p *progress) write(text, state string, now time.Time) {
	line := escape(text)
	if line == p.line {
		return
	}
	if p.width == 0 {
		if state == p.state && now.Before(p.next) {
			return
		}
		fmt.Fprintln(p.w, line)
		p.line, p.state, p.next = line, state, now.Add(plainInterval)
		return
	}
	// A line that wraps could not be written over.
	if runes := []rune(line); len(runes) >= p.width {
		line = string(runes[:p.width-1])
	}
	// The spaces cover what is left of the line before.
	rest := max(0, utf8.RuneCountInString(p.line)-utf8.RuneCountInString(line))
	fmt.Fprintf(p.w, "\r%s%s", line, strings.Repeat(" ", rest))
	p.line = line
}

// end moves on to a new line, so that other text can follow.
func (p *progress) end() {
	if p.width > 0 && p.line != "" {
		fmt.Fprintln(p.w)
	}
	p.line = ""
}

// words are the texts that differ by what a transfer does.
type words struct {
	done   string // completes "not everything was"
	count  string // completes "3 of 10"
	paused string // what is said about the work so far, also after a stop
}

// mayBeFinished comes before every promise about the rest. Of a rename or a deletion that has begun, nobody can say how
// it ends.
const mayBeFinished = "What the server is doing now may still be finished. "

func wordsFor(t wire.Transfer) words {
	switch {
	case t.Originals != nil:
		return words{"moved", "files copied", whereOriginalsAre(t)}
	case t.Operation == wire.OperationMove && t.Name != "":
		return words{"renamed", "entries renamed", mayBeFinished + "Otherwise it has its old name until then."}
	case t.Operation == wire.OperationMove:
		// A folder is moved as a whole and counts as one.
		return words{"moved", "entries moved", "What has been moved so far stays at its new place."}
	case t.Operation == wire.OperationDelete:
		return words{"deleted", "entries moved to the trash", "What has been deleted so far is in the trash."}
	case t.Operation == wire.OperationRestore:
		return words{"put back", "entries put back", mayBeFinished + "What is not back by then stays in the trash."}
	case t.Operation == wire.OperationErase:
		return words{"deleted for good", "entries deleted for good",
			mayBeFinished + "What is not gone by then stays in the trash; of a folder that is just being deleted, a part can be gone."}
	}
	return words{"copied", "files copied", "Files that were only half copied go on where they were, or begin anew if the server cannot do that."}
}

// isCopy is also true for an engine that does not say what a transfer does.
func isCopy(t wire.Transfer) bool { return t.Operation == wire.OperationCopy || t.Operation == "" }

// copiesFiles reports whether the numbers of a transfer are those of a copy. They are for a move to another
// connection too, which counts what was chosen by itself.
func copiesFiles(t wire.Transfer) bool { return isCopy(t) || t.Originals != nil }

func hasEnded(t wire.Transfer) bool {
	return t.State == wire.TransferFinished || t.State == wire.TransferCancelled
}

// hasCopied reports whether a move to another connection has nothing left to copy.
func hasCopied(t wire.Transfer) bool {
	return t.Originals != nil && t.Scanned && t.Files.Done+t.Files.Skipped+t.Files.Failed == t.Files.Total
}

// isAtOriginals reports whether such a move has only the originals left.
func isAtOriginals(t wire.Transfer) bool { return hasCopied(t) && !hasEnded(t) }

// notKnownYet is how the warning begins that says that the end of a rename is not known, and where to look for the thing
// until then. A warning has no code.
const notKnownYet = "It is not known yet whether "

// isNotKnownYet reports whether an original can be in the trash or at its old place, and a warning names it.
func isNotKnownYet(t wire.Transfer) bool {
	return slices.ContainsFunc(t.Warnings, func(warning string) bool { return strings.HasPrefix(warning, notKnownYet) })
}

// whereOriginalsAre says where the originals of a move to another connection are that was just paused or cancelled. If
// that is not known of one, a warning of the transfer or the list of the trash names it.
func whereOriginalsAre(t wire.Transfer) string {
	total, unclear := t.Originals.Total, t.Originals.Unclear
	// One with something new in it is in the trash too, and is not among those that are done. An unclear one is in the list
	// of the trash, and need not be there. Somebody can have put some back or deleted them for good before another try.
	inTrash := max(0, t.InTrash-unclear)
	gone := max(inTrash, min(t.Originals.Done, total-unclear))
	isOpen := isNotKnownYet(t)
	// A pause does not end a rename, and it takes the engine some time to say that it has no answer.
	isLate := hasCopied(t) && gone+unclear < total
	text, others := "", "The originals are all where they were"
	switch {
	case unclear > 0:
		text, others = originalsInTrash(inTrash, unclear, total), " The others are where they were"
	case inTrash > 0:
		text, others = fmt.Sprintf("%d of %d originals %s in the trash", inTrash, total, are(inTrash)), ", the others are where they were"
	case gone > 0:
		text, others = fmt.Sprintf("%d of %d originals went to the trash, and nothing of that is left to put back", gone, total), ". The others are where they were"
	}
	if gone > inTrash && inTrash+unclear > 0 {
		text, others = strings.TrimSuffix(text, ".")+". Others went there too, and nothing of these is left to put back.", " The rest is where it was"
	}
	switch {
	case gone+unclear >= total:
		others = ""
	case isOpen && text != "":
		text, others = strings.TrimSuffix(text, ".")+".", " It is not known yet where all of the others are"
	case isOpen:
		others = "It is not known yet where all of the originals are"
	case isLate:
		others += ", as far as is known"
	}
	if text += others; !strings.HasSuffix(text, ".") {
		text += "."
	}
	switch {
	case !hasCopied(t) && !hasEnded(t):
		text += " Files that were only half copied go on where they were, or begin anew if the server cannot do that."
	case isLate:
		text += " " + strings.TrimSpace(mayBeFinished)
	}
	return text
}

// originalsInTrash says how many originals are in the trash, and of how many nobody knows whether they are.
func originalsInTrash(gone, unclear, total int64) string {
	it := "it at its"
	if unclear > 1 {
		it = "them at their"
	}
	if gone == 0 {
		return fmt.Sprintf("Nobody knows whether %d of %d originals %s in the trash. Look for %s old place too.", unclear, total, are(unclear), it)
	}
	return fmt.Sprintf("%d of %d originals %s in the trash, and nobody knows whether %d more %s. Look for %s old place too.",
		gone, total, are(gone), unclear, are(unclear), it)
}

func are(n int64) string {
	if n == 1 {
		return "is"
	}
	return "are"
}

// describeOriginals is describeTransfer for the time in which the originals go to the trash. It has no percentage,
// because a full number would look like the end.
func describeOriginals(state string, t wire.Transfer) string {
	var parts []string
	if t.State != wire.TransferActive {
		parts = append(parts, state)
	}
	switch missing := t.Files.Skipped + t.Files.Failed; {
	case missing > 0:
		parts = append(parts, fmt.Sprintf("%d of %d files copied, %s not", t.Files.Done, t.Files.Total, count(missing, "was", "were")))
	case t.Files.Total == 1:
		parts = append(parts, "1 file copied")
	case t.Files.Total > 1: // there can be only empty folders
		parts = append(parts, fmt.Sprintf("all %d files copied", t.Files.Total))
	}
	if o := t.Originals; o.Done == 0 && o.Failed == 0 && t.State == wire.TransferActive {
		parts = append(parts, "looking at the originals once more")
	} else {
		parts = append(parts, moved(o))
		if o.Unclear > 0 || isNotKnownYet(t) { // the old place of one can be empty all the same
			parts = append(parts, "as far as is known")
		}
		if o.Failed > 0 {
			parts = append(parts, fmt.Sprintf("%d failed", o.Failed))
		}
	}
	return strings.Join(parts, ", ")
}

// moved does not say that they are there: somebody can have put them back or deleted them for good since.
func moved(o *wire.Originals) string {
	return fmt.Sprintf("%d of %d originals moved to the trash", o.Done, o.Total)
}

// describeTransfer says in one line what a transfer does and how far it is.
func describeTransfer(t wire.Transfer) string {
	if t.Volume != nil {
		return describeVolumeWork(t)
	}
	if t.State == wire.TransferFinished && t.Files.Total == 0 && t.Files.Unchanged > 0 {
		// "0 of 0 files" would look as if nothing had been found.
		return "finished. Everything was up to date: " + count(t.Files.Unchanged, "file", "files")
	}
	parts := []string{string(t.State)}
	if t.State == wire.TransferWaiting && t.Reason != nil {
		parts[0] += ": " + t.Reason.Message
	}
	if going, _ := goingOn(t); going > 0 && t.State == wire.TransferCancelled {
		parts = append(parts, "being finished")
	}
	if isAtOriginals(t) {
		return describeOriginals(parts[0], t)
	}
	if !copiesFiles(t) { // the server does the work, and nobody sees how many bytes are done
		if t.Objects == nil || t.Files.Total != 1 {
			parts = append(parts, fmt.Sprintf("%d of %d %s", t.Files.Done, t.Files.Total, wordsFor(t).count))
		}
		if t.Objects != nil {
			parts = append(parts, describeObjects(t))
		}
		if t.Erased > 0 { // nobody knows how many there are inside of the folders
			parts = append(parts, fmt.Sprintf("%d files and folders gone so far", t.Erased))
		}
		return strings.Join(append(parts, otherNumbers(t)...), ", ")
	}
	if t.State == wire.TransferActive && t.Bytes.Total > 0 && t.Scanned {
		// A copy that is not verified yet must not look like the end.
		parts[0] = fmt.Sprintf("%d%%", min(99, int(100*float64(t.Bytes.Done)/float64(t.Bytes.Total))))
	}
	reading := !t.Scanned && t.State != wire.TransferCancelled
	if !reading || t.Files.Done > 0 {
		parts = append(parts,
			fmt.Sprintf("%d of %d files copied", t.Files.Done, t.Files.Total),
			fmt.Sprintf("%s of %s", units.Size(t.Bytes.Done), units.Size(t.Bytes.Total)))
	}
	if reading { // nothing is copied before the end of that
		parts = append(parts, fmt.Sprintf("not all folders read yet, %d files with %s so far", t.Files.Total, units.Size(t.Bytes.Total)))
	}
	if t.Originals != nil && hasEnded(t) {
		parts = append(parts, moved(t.Originals))
	}
	parts = append(parts, otherNumbers(t)...)
	if t.State == wire.TransferActive && t.Speed > 0 {
		parts = append(parts, units.Size(t.Speed)+"/s")
	}
	if t.SpeedLimit > 0 && !hasEnded(t) {
		parts = append(parts, "limit "+formatSpeed(t.SpeedLimit))
	}
	if t.State == wire.TransferActive && t.ETA != nil {
		parts = append(parts, (time.Duration(*t.ETA)*time.Second).String()+" left")
	}
	return strings.Join(parts, ", ")
}

// otherNumbers says what "3 of 10 files" does not, as far as there is something to say. An original that has not
// gone as it was copied has a line in the list of files, so it counts as failed with them.
func otherNumbers(t wire.Transfer) (parts []string) {
	failed, conflicts := t.Files.Failed, int64(0)
	if t.Originals != nil {
		failed += t.Originals.Failed
	}
	if t.Volume != nil {
		conflicts = t.Volume.Conflicts
	}
	for _, number := range []struct {
		n    int64
		what string
	}{{t.Files.Replaced, "replaced"}, {t.Files.Unchanged, "unchanged"}, {t.Files.Skipped, "skipped"}, {conflicts, "under a new name"}, {failed, "failed"}} {
		if number.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", number.n, number.what))
		}
	}
	return parts
}
