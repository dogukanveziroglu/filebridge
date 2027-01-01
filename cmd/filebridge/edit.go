package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/desktop"
	"github.com/dogukanveziroglu/filebridge/internal/units"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has the commands for files of servers that are open in programs of this computer.

// editEvery is how often a command asks the engine how an edit is.
const editEvery = 300 * time.Millisecond

func (a *app) editCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "edit PATH",
		Short: "Edit a file of a server in the editor of this terminal",
		Long: `Edit a file of a server in this terminal, with the editor that $VISUAL or $EDITOR names. The file is fetched, and
each save goes to the server by itself. The old version goes to the trash there. The command ends when the editor has
ended and the server has everything. If the file was open before, its copy stays for the program that has it.

If somebody else has changed the file meanwhile, nothing is replaced, and the command asks which version stays.
Everything that is not at the server stays on this computer, see "filebridge edits".`,
		Example: `  filebridge edit NAS:docs/notes.txt
  EDITOR="code --wait" filebridge edit web:public/index.html`,
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if a.json {
				return usageError{errors.New("an editor needs this terminal, so there is no --json for it; use: filebridge open")}
			}
			e, wasOpen, err := a.fetchCopy(cmd.Context(), args[0], false)
			if err != nil {
				return err
			}
			if e.ID == "" { // it is on this computer
				_, err := a.runEditor(cmd.Context(), e.File)
				return err
			}
			return a.editHere(cmd.Context(), e, wasOpen)
		},
	}
}

func (a *app) openFileCommand() *cobra.Command {
	read := false
	c := &cobra.Command{
		Use:   "open PATH",
		Short: "Open a file of a server in its usual program, and send each save",
		Long: `Open a file of a server in the usual program of this computer. The file is fetched, and each save goes to the server
by itself, as long as the engine runs. The old version goes to the trash there. "filebridge edits" says what is open,
whether the last save is at the server, and whether somebody has to choose.

With --read, the copy is only to read, and no save goes to the server.

Programs are not opened, whatever they are called. Web pages and scripts open in the text editor.`,
		Example: `  filebridge open NAS:docs/report.docx
  filebridge open --read NAS:docs/manual.pdf`,
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			on := desktop.From(os.Getenv)
			if on == nil {
				return wire.Errorf(wire.CodeCannotOpen, "there is no desktop here on which a program could appear; in a terminal, use: filebridge edit")
			}
			if err := desktop.CheckName(args[0]); err != nil { // before anything is fetched
				return err
			}
			e, wasOpen, err := a.fetchCopy(cmd.Context(), args[0], read)
			if err != nil {
				return err
			}
			if err := desktop.Open(on, e.File); err != nil {
				if e.ID != "" && !wasOpen {
					_, _ = a.call(cmd.Context(), http.MethodDelete, editPath(e.ID, ""), nil, nil)
				}
				return err
			}
			switch {
			case a.json:
				return a.encode(e)
			case e.ID == "":
				a.done("Opened.")
			case read:
				a.done("Opened to read. To delete the copy when you are done: " + a.command("edits", "stop", e.ID))
			default:
				a.done("Opened. Each save goes to the server. When you are done: " + a.command("edits", "stop", e.ID))
			}
			return nil
		},
	}
	c.Flags().BoolVar(&read, "read", false, "only to read: no save goes to the server")
	return c
}

// copyStays is for an edit that is over while its copy is still there.
const copyStays = "The copy could not be deleted yet: %s\nfilebridge tries it again every minute.\n"

func editPath(id, rest string) string { return "/v1/edits/" + url.PathEscape(id) + rest }

// fetchCopy waits until the copy of a file is here. wasOpen: it was here before, so another program can have it in a window. Nobody can see that, and only
// the one who has opened it says when it can go.
func (a *app) fetchCopy(ctx context.Context, arg string, isReadOnly bool) (e wire.Edit, wasOpen bool, err error) {
	at, err := a.parsePlace(ctx, arg)
	if err != nil {
		return e, false, err
	}
	a.about = at.Connection
	var before wire.Edits
	if _, err := a.call(ctx, http.MethodGet, "/v1/edits", nil, &before); err != nil {
		return e, false, err
	}
	err = a.withTrust(ctx, func() error {
		_, err := a.call(ctx, http.MethodPost, "/v1/edits", wire.NewEdit{Connection: at.Connection, Path: at.Path, ReadOnly: isReadOnly}, &e)
		return err
	})
	if err != nil || e.ID == "" {
		return e, false, err
	}
	wasOpen = slices.ContainsFunc(before.Edits, func(one wire.Edit) bool { return one.ID == e.ID && one.File != "" })
	e, err = a.untilCopy(ctx, e)
	return e, wasOpen, err
}

// untilCopy waits until the copy of an edit is here.
func (a *app) untilCopy(ctx context.Context, e wire.Edit) (wire.Edit, error) {
	p, said := a.newProgress(), ""
	defer func() { p.end() }()
	for e.File == "" {
		switch {
		case e.State == wire.EditAsks:
			_, _ = a.call(context.WithoutCancel(ctx), http.MethodDelete, editPath(e.ID, ""), nil, nil) // nothing of it is here
			return e, e.Reason.AsError()
		case e.State == wire.EditWaiting && e.Reason != nil && e.Reason.Message != said:
			said = e.Reason.Message
			p.end()
			p = a.newProgress()
			say(a.errOut, "Waiting: %s\n", shortReason(e.Reason))
		case e.Bytes.Total > 0:
			p.write(fmt.Sprintf("Fetching %s of %s", units.Size(e.Bytes.Done), units.Size(e.Bytes.Total)), string(e.State), time.Now())
		}
		if err := sleep(ctx, editEvery); err != nil {
			_, _ = a.call(context.WithoutCancel(ctx), http.MethodDelete, editPath(e.ID, ""), nil, nil)
			return e, err
		}
		if _, err := a.call(ctx, http.MethodGet, editPath(e.ID, ""), nil, &e); err != nil {
			return e, err
		}
	}
	if e.IsEncrypted {
		say(a.errOut, "This file is encrypted at the server. Until you are done, a copy that can be read is on this computer: %s\n", e.File)
	}
	return e, nil
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// editHere runs the editor, waits until the server has everything, and ends the edit. With wasOpen, see fetchCopy, that goes on.
func (a *app) editHere(ctx context.Context, e wire.Edit, wasOpen bool) error {
	stays := func(why string) error {
		say(a.errOut, "The copy is here: %s\nSee: %s\n", e.File, a.command("edits"))
		return errors.New(why)
	}
	first, err := contentSum(e.File)
	if err != nil {
		return err
	}
	took, err := a.runEditor(ctx, e.File)
	if err != nil {
		if now, sumErr := contentSum(e.File); sumErr == nil && now == first {
			if !wasOpen {
				_, _ = a.call(context.WithoutCancel(ctx), http.MethodDelete, editPath(e.ID, ""), nil, nil)
			}
			return err
		}
		return errors.Join(err, stays("the editor has ended with an error after something was saved, and that goes to the server all the same"))
	}
	isSame := func() bool { now, err := contentSum(e.File); return err == nil && now == first }
	const quick = 3 * time.Second // nobody reads a file and closes it in so short a time, but a program that only hands it to another one has ended by then
	if took < quick && isSame() {
		if !a.atTerminal() {
			say(a.errOut, "Nothing was changed yet, and nobody can be asked here whether the file is still open in a window. So it stays open. When you are done: %s\n", a.command("edits", "stop", e.ID))
			return nil
		}
		say(a.errOut, "Nothing was changed. If the file is still open in a window, save it there. Press Enter when you are done.\n")
		if _, err := a.readLine(ctx); err != nil && !errors.Is(err, io.EOF) {
			return errors.Join(err, stays("the file is still open"))
		}
	}
	if wasOpen { // or the engine could look at the copy only in some seconds, and nobody would know that something was saved
		if _, err := a.call(ctx, http.MethodPost, editPath(e.ID, "/open"), wire.OpenEdit{Here: true}, nil); err != nil {
			return err
		}
	}
	return a.endsEdit(ctx, e, wasOpen, !isSame(), stays)
}

// heldText is what a command waits for when the server has everything.
const heldText = "a program still has the file open. Close it there"

// errNotYet is for an edit of which nobody knows yet whether the server has all of it.
var errNotYet = wire.Errorf(wire.CodeInUse, "the last save can still be on its way")

// endsEdit ends an edit as soon as the server has the last save, and asks at a terminal if somebody has to choose. With wasOpen it only waits for that.
// isChanged: something was saved, and the server can have it already, because the engine does not wait for the end of the editor.
func (a *app) endsEdit(ctx context.Context, e wire.Edit, wasOpen, isChanged bool, stays func(why string) error) error {
	p, said := a.newProgress(), ""
	defer func() { p.end() }()
	stop := func() {
		p.end()
		p = a.newProgress()
	}
	asked, atRest := time.Time{}, time.Now() // since when the server has everything, as far as the engine has said
	for {
		var ended wire.EndedEdit
		err := error(nil)
		switch {
		case !wasOpen:
			_, err = a.call(ctx, http.MethodDelete, editPath(e.ID, ""), nil, &ended)
		case time.Since(atRest) < 2*time.Second:
			err = errNotYet
		}
		if err == nil {
			stop()
			for _, file := range ended.Stays {
				say(a.errOut, "This file is beside the copy and stays on this computer: %s\n", file)
			}
			if ended.Copy != "" {
				say(a.errOut, copyStays, ended.Copy)
			}
			if isChanged {
				a.done("The server has what you have saved.")
			} else {
				a.done("Nothing was changed.")
			}
			if wasOpen {
				a.done("The file was open before, so its copy stays. When nobody needs it any more: " + a.command("edits", "stop", e.ID))
			}
			return nil
		}
		switch wire.CodeOf(err) {
		case wire.CodeChanged:
			isChanged = true
		case wire.CodeInUse: // a program has not closed it yet
		default:
			if ctx.Err() != nil {
				return errors.Join(err, stays("the last save goes to the server without this command"))
			}
			return err
		}
		if _, err := a.call(ctx, http.MethodGet, editPath(e.ID, ""), nil, &e); err != nil {
			return err
		}
		if e.State != wire.EditOpen {
			atRest = time.Now()
		}
		switch {
		case e.State == wire.EditOpen && !wasOpen && wire.CodeOf(err) == wire.CodeInUse && said != heldText:
			said = heldText
			stop()
			say(a.errOut, "Waiting: %s\nWith Ctrl+C the copy stays, and each save goes to the server.\n", heldText)
		case e.Question == wire.QuestionChanged && e.Theirs == nil && (asked.IsZero() || time.Since(asked) < 20*time.Second): // the engine is just asking the server what it has
			if asked.IsZero() {
				asked = time.Now()
			}
		case e.State == wire.EditAsks:
			asked = time.Time{}
			stop()
			if !a.atTerminal() {
				sayLines(a.errOut, "", questionOf(e))
				return stays("somebody has to choose what becomes of the last save")
			}
			was := e.ID
			isOver, err := a.askAboutEdit(ctx, &e)
			if err != nil {
				return errors.Join(err, stays("the last save is not at the server"))
			}
			atRest = time.Now() // whoever was asked can have thought about it for long
			if isOver && e.ID == was {
				return nil
			}
			if isOver { // the version of the server is a new copy, and whoever has chosen it wants to go on with that
				if e, err = a.untilCopy(ctx, e); err != nil {
					return err
				}
				return a.editHere(ctx, e, false)
			}
		case e.State == wire.EditWaiting && e.Reason != nil && e.Reason.Message != said:
			said = e.Reason.Message
			stop()
			say(a.errOut, "Waiting: %s\nWith Ctrl+C the save goes to the server without this command.\n", shortReason(e.Reason))
		case e.State == wire.EditSending, e.State == wire.EditSaved:
			p.write("Sending what was saved", string(e.State), time.Now())
		}
		if err := sleep(ctx, editEvery); err != nil {
			return errors.Join(err, stays("the last save goes to the server without this command"))
		}
	}
}

// contentSum tells two contents of a file apart.
func contentSum(file string) (sum [32]byte, err error) {
	f, err := os.Open(file)
	if err != nil {
		return sum, err
	}
	defer f.Close()
	h := sha256.New()
	_, err = io.Copy(h, f)
	return [32]byte(h.Sum(nil)), err
}

// runEditor runs the editor of the user in this terminal. The name of the file comes from a server, so no shell ever reads it: it is an argument of its own.
func (a *app) runEditor(ctx context.Context, file string) (took time.Duration, err error) {
	editor := cmp.Or(os.Getenv("VISUAL"), os.Getenv("EDITOR"))
	var c *exec.Cmd
	switch {
	case editor != "" && runtime.GOOS != "windows":
		// As git and others do it: what the user has written there can have arguments and quotes.
		c = exec.Command("/bin/sh", "-c", editor+` "$@"`, editor, file)
	case editor != "":
		program, args, _ := strings.Cut(strings.TrimSpace(editor), " ")
		if quoted, rest, ok := strings.Cut(strings.TrimPrefix(editor, `"`), `"`); ok && strings.HasPrefix(editor, `"`) { // the usual folders of programs have a blank in them
			program, args = quoted, rest
		}
		c = exec.Command(program, append(strings.Fields(args), file)...)
	case runtime.GOOS == "windows":
		c = exec.Command("notepad", file)
	default:
		for _, name := range []string{"editor", "nano", "vi"} {
			if found, err := exec.LookPath(name); err == nil {
				c = exec.Command(found, file)
				break
			}
		}
		if c == nil {
			return 0, errors.New("no editor was found; set $EDITOR to one")
		}
	}
	c.Stdin, c.Stdout, c.Stderr, c.Env = a.in, a.out, a.errOut, forOthers()
	began := time.Now()
	if err := c.Start(); err != nil {
		return 0, fmt.Errorf("the editor cannot be started: %w", err)
	}
	// Ctrl+C is for the editor, which shares this terminal. So nothing here ends it.
	if err := c.Wait(); err != nil {
		return time.Since(began), fmt.Errorf("the editor %q has failed: %w", cmp.Or(editor, filepath.Base(c.Path)), err)
	}
	return time.Since(began), ctx.Err()
}

// questionOf says what somebody has to decide.
func questionOf(e wire.Edit) string {
	name := "“" + escape(e.Path[strings.LastIndex(e.Path, "/")+1:]) + "”" // what follows is printed line by line
	version := func(of *wire.Entry) string {
		if of == nil || of.Size == nil {
			return "nobody knows more"
		}
		text := units.Size(*of.Size)
		if of.MTime != nil {
			text += ", saved at " + of.MTime.Local().Format(timeFormat)
		}
		return text
	}
	switch e.Question {
	case wire.QuestionChanged:
		return fmt.Sprintf("%s was changed at the server while you edited it.\n  at the server: %s\n  yours:         %s", name, version(e.Theirs), version(e.Mine))
	case wire.QuestionGone:
		return name + " is not at its place any more. Somebody has moved or deleted it, or its disk is not there."
	case wire.QuestionEmpty:
		return name + " is empty since the last save."
	case wire.QuestionMissing:
		return "The copy of " + name + " on this computer is gone. The server has the last version that was sent."
	case wire.QuestionReadOnly:
		return "You have changed a copy of " + name + " that was only for reading. It is not at the server."
	case wire.QuestionRefused:
		if e.Reason != nil {
			return name + " was not sent: " + shortReason(e.Reason)
		}
		return name + " was not sent."
	}
	return ""
}

// choiceText says what an answer does.
func choiceText(e wire.Edit, c wire.EditChoice) string {
	switch c {
	case wire.ChoiceMine:
		return map[wire.EditQuestion]string{
			wire.QuestionChanged:  "send yours; the one at the server goes to the trash there",
			wire.QuestionGone:     "put yours there",
			wire.QuestionEmpty:    "send the empty file",
			wire.QuestionReadOnly: "send it, and go on editing",
		}[e.Question]
	case wire.ChoiceTheirs:
		if e.Question == wire.QuestionEmpty {
			return "fetch the last version again"
		}
		return "fetch the one at the server; yours can be put back for 7 days, see “filebridge unsent”"
	case wire.ChoiceBoth:
		return "send yours under another name"
	case wire.ChoiceAgain:
		return "fetch the file once more"
	case wire.ChoiceRetry:
		return "try it again"
	case wire.ChoiceKeep:
		return "keep yours only on this computer"
	case wire.ChoiceStop:
		return "stop editing"
	}
	return string(c)
}

// askAboutEdit asks somebody at this terminal. isOver says that the edit has ended with the answer.
func (a *app) askAboutEdit(ctx context.Context, e *wire.Edit) (isOver bool, err error) {
	sayLines(a.errOut, "", questionOf(*e))
	for _, c := range e.Choices {
		say(a.errOut, "  %-7s %s\n", c, choiceText(*e, c))
	}
	for {
		say(a.errOut, "Your choice: ")
		line, err := a.readLine(ctx)
		if err != nil {
			return false, err
		}
		choice := wire.EditChoice(strings.ToLower(strings.TrimSpace(line)))
		for _, c := range e.Choices {
			if choice != "" && strings.HasPrefix(string(c), string(choice)) {
				return a.answerEdit(ctx, e, c, "")
			}
		}
	}
}

// answerEdit does what was chosen. After theirs and again, e is the new edit.
func (a *app) answerEdit(ctx context.Context, e *wire.Edit, choice wire.EditChoice, folder string) (isOver bool, err error) {
	switch choice {
	case wire.ChoiceKeep:
		return true, a.keepEdit(ctx, e.ID, folder)
	case wire.ChoiceStop:
		_, err := a.call(ctx, http.MethodDelete, editPath(e.ID, ""), nil, nil)
		return true, err
	}
	was := e.ID
	if _, err := a.call(ctx, http.MethodPost, editPath(e.ID, "/answer"), wire.EditAnswer{Question: e.Question, Choice: choice, Seen: e.Theirs}, e); err != nil {
		return false, err
	}
	if e.ID == was {
		return false, nil
	}
	return true, nil
}

// keepEdit puts a copy into a folder of this computer and ends the edit.
func (a *app) keepEdit(ctx context.Context, id, folder string) error {
	if folder == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		if folder = filepath.Join(home, "Downloads"); !isFolder(folder) {
			folder = home
		}
	}
	full, err := filepath.Abs(folder)
	if err != nil {
		return err
	}
	at, err := onComputer(full)
	if err != nil {
		return err
	}
	var ended wire.EndedEdit
	err = a.show(ctx, http.MethodDelete, editPath(id, "?"+url.Values{"connection": {at.Connection}, "keep": {at.Path}}.Encode()), nil, &ended)
	if err == nil {
		a.done("It is only on this computer now: " + escape(ended.File))
		if ended.Copy != "" {
			say(a.errOut, copyStays, ended.Copy)
		}
	}
	return err
}

func isFolder(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// seenOf is a short name for what the server had when somebody was asked. An answer that comes later gives it back, so that nobody replaces a version that
// has come since.
func seenOf(theirs *wire.Entry) string {
	if theirs == nil {
		return ""
	}
	text := "-"
	if theirs.Size != nil {
		text = fmt.Sprint(*theirs.Size)
	}
	if theirs.MTime != nil {
		text += theirs.MTime.UTC().Format(time.RFC3339Nano)
	}
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:4])
}

// answerCommand is what somebody types for an answer.
func (a *app) answerCommand(e wire.Edit, c wire.EditChoice) string {
	switch {
	case c == wire.ChoiceKeep:
		return a.command("edits", "keep", e.ID)
	case c == wire.ChoiceStop:
		return a.command("edits", "stop", e.ID)
	case replacesTheirs(e, c):
		return a.command("edits", "answer", e.ID, string(c), "--seen", seenOf(e.Theirs))
	}
	return a.command("edits", "answer", e.ID, string(c))
}

// replacesTheirs reports whether an answer replaces a version of somebody else.
func replacesTheirs(e wire.Edit, c wire.EditChoice) bool {
	return e.Question == wire.QuestionChanged && c == wire.ChoiceMine
}

func (a *app) editsCommand() *cobra.Command {
	list := func(cmd *cobra.Command, _ []string) error { return a.listEdits(cmd.Context()) }
	id := usage(cobra.ExactArgs(1))
	c := &cobra.Command{
		Use:   "edits",
		Short: "List the files of servers that are open in programs of this computer",
		Long: `List the files of servers that are open in programs of this computer, with what has become of the last save:
  open      the server has everything
  saved     it is sent in a moment, or is just being sent
  waiting   it is sent as soon as the server answers, or whatever else the list names
  asks      somebody has to choose, and nothing is sent before that`,
		Args: usage(cobra.NoArgs),
		RunE: list,
	}
	c.AddCommand(&cobra.Command{Use: "list", Short: "List them all", Args: usage(cobra.NoArgs), RunE: list},
		&cobra.Command{
			Use:   "open ID",
			Short: "Open the copy in its program again",
			Args:  id,
			RunE: func(cmd *cobra.Command, args []string) error {
				var e wire.Edit
				if _, err := a.call(cmd.Context(), http.MethodGet, editPath(args[0], ""), nil, &e); err != nil {
					return err
				}
				if _, err := a.call(cmd.Context(), http.MethodPost, editPath(args[0], "/open"), wire.OpenEdit{Here: true}, nil); err != nil {
					return err
				}
				return desktop.Open(desktop.From(os.Getenv), e.File)
			},
		},
		a.answerEditCommand(),
		&cobra.Command{
			Use:   "keep ID [FOLDER]",
			Short: "Keep the copy only on this computer, and end the edit",
			Long: `Put the copy into a folder of this computer, and end the edit. What is not at the server yet is not sent any more. Without
FOLDER, it is the one for downloads. Nothing that is there is replaced.`,
			Args: usage(cobra.RangeArgs(1, 2)),
			RunE: func(cmd *cobra.Command, args []string) error {
				return a.keepEdit(cmd.Context(), args[0], strings.Join(args[1:], ""))
			},
		},
		&cobra.Command{
			Use:   "stop ID",
			Short: "End an edit, and delete the copy on this computer",
			Long: `End an edit, and delete the copy on this computer. If the last save is not at the server yet, that is an error, and nothing
is deleted.`,
			Args: id,
			RunE: func(cmd *cobra.Command, args []string) error {
				var ended wire.EndedEdit
				if err := a.show(cmd.Context(), http.MethodDelete, editPath(args[0], ""), nil, &ended); err != nil || a.json {
					return err
				}
				for _, file := range ended.Stays {
					say(a.out, "This file is beside the copy and stays on this computer: %s\n", file)
				}
				if ended.Copy != "" {
					say(a.out, copyStays, ended.Copy)
					return nil
				}
				a.done("The copy on this computer is deleted.")
				return nil
			},
		})
	return c
}

func (a *app) answerEditCommand() *cobra.Command {
	seen := ""
	c := &cobra.Command{
		Use:   "answer ID ANSWER",
		Short: "Choose what becomes of a save: both, mine, theirs, again or retry",
		Long: `Choose what becomes of a save that is not at the server. "filebridge edits" says what the question is, and which answers
it has:
  both     send yours under another name, and go on with that
  mine     send yours. What the server has goes to the trash there. If somebody else has changed it, that needs --seen from
           the list, so that no version is replaced which you have not seen
  theirs   fetch what the server has. Yours can be put back for 7 days, see "filebridge unsent"
  again    fetch the file once more
  retry    try once more what the server has refused`,
		Args: usage(cobra.ExactArgs(2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			var e wire.Edit
			if _, err := a.call(cmd.Context(), http.MethodGet, editPath(args[0], ""), nil, &e); err != nil {
				return err
			}
			if e.Question == "" {
				return errors.New("there is no question about this file")
			}
			if choice := wire.EditChoice(args[1]); replacesTheirs(e, choice) && slices.Contains(e.Choices, choice) && seen != seenOf(e.Theirs) {
				sayLines(a.errOut, "", questionOf(e))
				say(a.errOut, "To send yours over that version, use: %s\n", a.answerCommand(e, choice))
				if seen == "" {
					return usageError{errors.New("say with --seen which version at the server yours may replace")}
				}
				return wire.Errorf(wire.CodeChanged, "the server has another version than the one that you have seen")
			}
			if _, err := a.answerEdit(cmd.Context(), &e, wire.EditChoice(args[1]), ""); err != nil {
				return err
			}
			if a.json {
				return a.encode(e)
			}
			if wire.EditChoice(args[1]) == wire.ChoiceTheirs || wire.EditChoice(args[1]) == wire.ChoiceAgain {
				say(a.errOut, "The version at the server is fetched as a new copy. To open it: %s\n", a.command("edits", "open", e.ID))
			}
			if wire.EditChoice(args[1]) != wire.ChoiceKeep {
				say(a.out, "%s: %s\n", printPlace(wire.Location{Connection: e.Connection, Path: e.Path}), stateOfEdit(e))
			}
			return nil
		},
	}
	c.Flags().StringVar(&seen, "seen", "", "for mine: the version at the server that you have seen, as the list names it")
	return c
}

func (a *app) listEdits(ctx context.Context) error {
	var all wire.Edits
	if err := a.show(ctx, http.MethodGet, "/v1/edits", nil, &all); err != nil || a.json {
		return err
	}
	if len(all.Edits) == 0 {
		say(a.out, "No file of a server is open.\n")
	} else {
		w := tabwriter.NewWriter(a.out, 0, 0, 2, ' ', 0)
		say(w, "ID\tFILE\tSTATE\n")
		for _, e := range all.Edits {
			say(w, "%s\t%s\t%s\n", e.ID, printPlace(wire.Location{Connection: e.Connection, Path: e.Path}), stateOfEdit(e))
		}
		if err := w.Flush(); err != nil {
			return err
		}
	}
	for _, e := range all.Edits {
		if e.Question == "" {
			continue
		}
		say(a.out, "\n%s\n", e.ID)
		sayLines(a.out, "  ", questionOf(e))
		for _, c := range e.Choices {
			say(a.out, "  %s   %s\n", a.answerCommand(e, c), choiceText(e, c))
		}
	}
	for _, file := range all.Left {
		say(a.out, "This file was beside a copy that is not open any more, and stays on this computer: %s\n", file)
	}
	for _, folder := range all.Strays {
		say(a.out, "This folder has a copy of which nobody knows any more where it belongs: %s\n", folder)
	}
	return nil
}

func stateOfEdit(e wire.Edit) string {
	at := func(t *time.Time) string { return t.Local().Format(timeFormat) }
	text := ""
	switch e.State {
	case wire.EditFetching:
		text = fmt.Sprintf("is being fetched, %s of %s", units.Size(e.Bytes.Done), units.Size(e.Bytes.Total))
	case wire.EditOpen:
		if text = "open, nothing was changed"; e.SentAt != nil {
			text = "open, the version of " + at(e.SentAt) + " is at the server"
		}
	case wire.EditSaved, wire.EditSending:
		if text = "saved, and not at the server yet"; e.State == wire.EditSending {
			text = "saved, and is being sent"
		}
	case wire.EditWaiting:
		text = "waiting, and not at the server yet"
	case wire.EditAsks:
		text = "asks, see below"
	}
	if e.ReadOnly {
		text = "to read: " + text
	}
	if e.Reason != nil && e.State != wire.EditAsks {
		text += ": " + shortReason(e.Reason)
	}
	return text
}
