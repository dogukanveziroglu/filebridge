package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/term"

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
	state wire.TransferState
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
	line := escape(describeTransfer(t))
	if line == p.line {
		return
	}
	if p.width == 0 {
		if t.State == p.state && now.Before(p.next) {
			return
		}
		fmt.Fprintln(p.w, line)
		p.line, p.state, p.next = line, t.State, now.Add(plainInterval)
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
	return words{"copied", "files copied", "Files that were only half copied begin anew."}
}

// isCopy is also true for an engine that does not say what a transfer does.
func isCopy(t wire.Transfer) bool { return t.Operation == wire.OperationCopy || t.Operation == "" }

// describeTransfer says in one line what a transfer does and how far it is.
func describeTransfer(t wire.Transfer) string {
	if t.State == wire.TransferFinished && t.Files.Total == 0 && t.Files.Unchanged > 0 {
		// "0 of 0 files" would look as if nothing had been found.
		return "finished. Everything was up to date: " + count(t.Files.Unchanged, "file", "files")
	}
	parts := []string{string(t.State)}
	if t.State == wire.TransferWaiting && t.Reason != nil {
		parts[0] += ": " + t.Reason.Message
	}
	if !isCopy(t) { // the server does the work, and nobody sees how many bytes are done
		parts = append(parts, fmt.Sprintf("%d of %d %s", t.Files.Done, t.Files.Total, wordsFor(t).count))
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
			fmt.Sprintf("%s of %s", formatSize(t.Bytes.Done), formatSize(t.Bytes.Total)))
	}
	if reading { // nothing is copied before the end of that
		parts = append(parts, fmt.Sprintf("not all folders read yet, %d files with %s so far", t.Files.Total, formatSize(t.Bytes.Total)))
	}
	parts = append(parts, otherNumbers(t)...)
	if t.State == wire.TransferActive && t.Speed > 0 {
		parts = append(parts, formatSize(t.Speed)+"/s")
	}
	if t.State == wire.TransferActive && t.ETA != nil {
		parts = append(parts, (time.Duration(*t.ETA)*time.Second).String()+" left")
	}
	return strings.Join(parts, ", ")
}

// otherNumbers says what "3 of 10 files" does not, as far as there is something to say.
func otherNumbers(t wire.Transfer) (parts []string) {
	for _, number := range []struct {
		n    int64
		what string
	}{{t.Files.Replaced, "replaced"}, {t.Files.Unchanged, "unchanged"}, {t.Files.Skipped, "skipped"}, {t.Files.Failed, "failed"}} {
		if number.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", number.n, number.what))
		}
	}
	return parts
}

func formatSize(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	value, unit := float64(n)/1024, 0
	for value >= 1024 && unit < 4 {
		value, unit = value/1024, unit+1
	}
	return fmt.Sprintf("%.1f %ciB", value, "KMGTP"[unit])
}
