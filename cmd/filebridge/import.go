package main

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/api"
	"github.com/dogukanveziroglu/filebridge/internal/rcenv"
	"github.com/dogukanveziroglu/filebridge/internal/units"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has the commands that take connections over from other programs. What they show is in import_preview.go.

const (
	importsPath = "/v1/imports"
	// answerReady is what a user types for everything that needs nothing more.
	answerReady = "ready"
)

// The codes of notes about which this program does more than show their text.
const (
	signInLater = "sign_in_later" // it comes without the sign-in of an online service
	otherSecret = "other_secret"  // the saved connection has another password or key
	otherSignIn = "other_sign_in" // the saved connection has another sign-in
	usesAgent   = "agent"         // what the SSH agent is good for
)

func (a *app) importCommand() *cobra.Command {
	r := &importRun{app: a}
	c := &cobra.Command{
		Use:   "import [FILE...]",
		Short: "Take over connections that other programs know already",
		Long: `Take over connections from rclone, SSH, FileZilla, Cyberduck, Mountain Duck and WinSCP, and from a file that
"filebridge export" has written. Without another word, the command shows which of these programs have
settings on this computer. They stay as they are: filebridge only reads them, and later changes there do
not come over.

With a FILE, filebridge finds out itself from which program it is. The words below name one program, and
"filebridge import PROGRAM --help" says what comes from it.`,
		Example: `  filebridge import
  filebridge import rclone
  filebridge import filezilla --preview
  filebridge import WinSCP.ini --only "Clients/Web shop"
  filebridge import from-anna.json`,
		Args: usage(cobra.ArbitraryArgs),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return r.runWith(cmd.Context(), args)
			}
			if r.isAsked() {
				return usageError{errors.New("name a program or a file, such as: " + a.command("import", "rclone"))}
			}
			return a.importSources(cmd.Context())
		},
	}
	r.addFlags(c)
	c.AddCommand(
		a.importFromCommand(wire.ImportRclone, "Take over connections from rclone", `Take over connections from the configuration of rclone. Without FILE, the file is the one that the
variable RCLONE_CONFIG names, or the one at the usual place.`),
		a.importFromCommand(wire.ImportSSH, "Take over servers from the configuration of SSH", `Take over servers from the configuration of SSH. Without FILE, that is ~/.ssh/config with all files that
it includes. Of any other FILE, only the file itself is read.`),
		a.importFromCommand(wire.ImportFileZilla, "Take over the sites of FileZilla", `Take over the sites of FileZilla. Without FILE, that is sitemanager.xml at its usual place. A FILE can also be
one that FileZilla has exported.

The passwords in the file come along. If FileZilla has locked them with a master password, the command asks
for that. Only Enter goes on without it, and then the passwords have to be entered one by one.`),
		a.importFromCommand(wire.ImportCyberduck, "Take over the bookmarks of Cyberduck and Mountain Duck", `Take over the bookmarks of Cyberduck and Mountain Duck. Without FILE, these are all bookmarks of this
computer. A FILE is a bookmark, which ends with .duck, or a folder with some.

The passwords do not come along: both programs keep them in the key store of the system, where filebridge does
not look. The command asks for them.`),
		a.importFromCommand(wire.ImportWinSCP, "Take over the sites of WinSCP", `Take over the sites of WinSCP. An installed WinSCP keeps them in the registry of Windows, where filebridge does
not look. "Tools, Export/Backup Configuration" of its window for signing in writes them into a FILE. Without
FILE, on Windows, that is WinSCP.ini at its usual place.

The passwords in the file come along, unless there is a master password.`),
		a.importFromCommand(wire.ImportFilebridge, "Take over connections from a file of \"filebridge export\"", `Take over connections from a FILE that "filebridge export" has written, here or on another computer. There are no
passwords in it, so the command asks for them.`))
	return c
}

func (r *importRun) addFlags(c *cobra.Command) {
	c.Flags().StringArrayVar(&r.only, "only", nil, "take the connection with this `name`, without a question; can be repeated")
	c.Flags().StringArrayVar(&r.secrets, "secret", nil, "read what a connection lacks from a line of standard input, as `NAME:OPTION`; can be repeated")
	switch r.source {
	case wire.ImportRclone, "":
		c.Flags().BoolVar(&r.filePassword, "file-password", false, "the first line of standard input is the password of the file, if it has one")
	case wire.ImportFileZilla:
		c.Flags().BoolVar(&r.filePassword, "file-password", false, "the first line of standard input is the master password of FileZilla, if there is one")
	}
	c.Flags().BoolVar(&r.all, "all", false, "take everything that is ready and makes sense, without a question")
	c.Flags().BoolVar(&r.preview, "preview", false, "only show what is there")
	c.Flags().BoolVar(&r.noKeys, "no-server-keys", false, "do not take over the server keys that are known already")
}

// isAsked reports whether a flag wants something of a file.
func (r *importRun) isAsked() bool {
	return r.all || r.preview || r.noKeys || r.filePassword || len(r.only) > 0 || len(r.secrets) > 0
}

// runWith runs with the files that somebody has named.
func (r *importRun) runWith(ctx context.Context, files []string) error {
	if slices.Contains(files, "") { // such as a variable that a script has not set
		return usageError{errors.New("the name of the file is empty; leave it out for the usual place")}
	}
	r.files = files
	return r.run(ctx)
}

func (a *app) importFromCommand(source, short, long string) *cobra.Command {
	r := &importRun{app: a, source: source}
	ofFileToo, use, args := "", source+" [FILE]", cobra.MaximumNArgs(1)
	switch source {
	case wire.ImportRclone:
		ofFileToo = " If the\nfile itself has a password, it is the first line, and --file-password says so."
	case wire.ImportFileZilla:
		ofFileToo = " The master\npassword of FileZilla is the first line, and --file-password says so. Without that, the passwords are missing."
	case wire.ImportCyberduck:
		use, args = source+" [FILE...]", cobra.ArbitraryArgs
	case wire.ImportFilebridge:
		use, args = source+" FILE", cobra.ExactArgs(1)
	}
	c := &cobra.Command{
		Use:   use,
		Short: short,
		Long: long + `

The command shows what is there, what filebridge leaves out and why, and asks what to take. It saves
everything that you have chosen, or nothing. It does not test the connections; "filebridge connections
check" does.

Scripts say with --only or --all what to take. What leads to the same place as a saved connection is not
taken again then, and that is no error. If the address or the user name in the file has changed, it is
another connection, and the old one stays.

` + aboutWays(source) + `

The exit code is 1 if something that --only names cannot be taken, or is there already, but with another
password than in the file. Nothing is saved then, and the command says how to give the saved connection
the new one. With --all, it says that too, but takes the others and ends with 0. So it does if only the
sign-in at a service is another one, which can be normal: many services renew it all the time.

--all leaves out what makes no sense, such as the same server under a second name, or a saved connection
that has a few other settings in the file. --only takes whatever you name, so it saves these a second time.

Passwords are never given as arguments. At a terminal, the command asks for what is missing. A script
gives one line of standard input for each --secret, in the same order. Each --secret says for whom its
line is, and what: --secret nas:pass for the password of nas, and --secret nas:key_file_pass for the
passphrase of its key, which counts for all servers with that key. So a password never goes to another
server, whatever has changed in the file. An empty line takes the key from the SSH agent, if the engine
can use that and the key has no certificate. If a connection is there already or lacks nothing any more,
its line is not used, and a script can run each time with the same input. If something is missing and has
no --secret, nothing is saved, and the command says which one to add.` + ofFileToo + `

If SSH or rclone know the key of a server already, filebridge can trust the same key. The preview shows
its fingerprint. The command asks for that at the terminal, and does it with --only and --all. With
--no-server-keys, filebridge asks at the first contact instead.`,
		Example: fmt.Sprintf(`  filebridge import %[1]s%[2]s
  filebridge import %[1]s%[2]s --preview
  filebridge import %[1]s%[2]s --only nas --only backup
  filebridge import %[1]s%[2]s --only nas --secret nas:pass <password.txt`, source, map[string]string{wire.ImportFilebridge: " FILE", wire.ImportWinSCP: " WinSCP.ini"}[source]),
		Args: usage(args),
		RunE: func(cmd *cobra.Command, args []string) error { return r.runWith(cmd.Context(), args) },
	}
	r.addFlags(c)
	return c
}

// aboutWays says what comes together.
func aboutWays(source string) string {
	switch source {
	case wire.ImportRclone, wire.ImportSSH, wire.ImportFilebridge:
		return `A server that SSH reaches through another one comes together with that one. So does an encrypted folder of
rclone, or everything else that is built on another connection, together with what it is built on.`
	case wire.ImportWinSCP:
		return `A server that WinSCP reaches through a tunnel comes together with the server on the way. The folders of the
sites become groups.`
	case wire.ImportCyberduck:
		return "The labels of a bookmark become groups, and its comment the note."
	}
	return "The folders of the sites become groups, and a comment becomes the note."
}

func (a *app) importSources(ctx context.Context) error {
	var all []wire.ImportSource
	if err := a.show(ctx, http.MethodGet, importsPath+"/sources", nil, &all); err != nil || a.json {
		return err
	}
	w := tabwriter.NewWriter(a.out, 0, 0, 2, ' ', 0)
	say(w, "FROM\tFILE\tSTATE\n")
	found := ""
	for _, s := range all {
		state := "not there"
		switch {
		case s.Found && s.Encrypted:
			state = "there, protected with a password"
		case s.Found:
			state = "there"
		}
		if s.Found {
			found = cmp.Or(found, s.Source)
		}
		say(w, "%s\t%s\t%s\n", s.Source, s.Path, state)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if file := rcenv.UserConfig; file != "" {
		say(a.out, "\nFor rclone, the variable RCLONE_CONFIG names a file, which is taken instead: %s\n", file)
		found = cmp.Or(found, wire.ImportRclone)
	}
	if found != "" {
		say(a.out, "\nSee what can be taken over with: %s\n", a.command("import", found))
	}
	return nil
}

// importRun is one run of a command that imports.
type importRun struct {
	*app
	source string   // "" as long as nobody knows it
	files  []string // none for the usual place
	only   []string
	all    bool
	// preview is true if nothing shall be taken over.
	preview bool
	noKeys  bool
	// secrets and filePassword say for whom the lines of standard input are. At a terminal, the command asks instead.
	secrets      []string // each one as NAME:OPTION
	filePassword bool

	forms map[string]wire.Provider
	lines map[string]string  // what a script has given, by its flags, see readLines
	taken []wire.ImportEntry // what the engine was asked to save, in that order
}

func (r *importRun) run(ctx context.Context) error {
	if err := r.checkFlags(); err != nil {
		return err
	}
	if !r.atTerminal() {
		if err := r.readLines(ctx); err != nil {
			return err
		}
	}
	request, err := r.read(ctx)
	if err != nil {
		return err
	}
	preview, answer, err := r.open(ctx, request)
	if err != nil {
		return r.explain(err)
	}
	// The engine keeps the passwords of the file in memory as long as the preview lives.
	defer r.forget(ctx, preview.ID)
	r.source = cmp.Or(r.source, preview.Source)
	if r.preview {
		if r.json {
			_, err := fmt.Fprintf(r.out, "%s\n", answer)
			return err
		}
		return r.showPreview(ctx, r.out, preview, preview.Entries)
	}
	chosen, err := r.choose(ctx, preview)
	if err != nil {
		return err
	}
	done, answer, err := r.takeOver(ctx, preview, chosen)
	if err != nil {
		return r.explain(err)
	}
	if r.json {
		_, err := fmt.Fprintf(r.out, "%s\n", answer)
		return err
	}
	r.sayDone(done)
	return nil
}

func (r *importRun) sayDone(done wire.Imported) {
	if len(done.Connections) == 0 {
		say(r.out, "Nothing was imported.\n")
		return
	}
	say(r.out, "Imported %s:\n", count(int64(len(done.Connections)), "connection", "connections"))
	for _, c := range done.Connections {
		say(r.out, "  %s  %s\n", c.ID, c.Label)
	}
	var ready, ways, later []wire.Connection
	for i, c := range done.Connections {
		switch {
		case i >= len(r.taken): // servers on the way that were saved when the preview was made, and are gone
			ways = append(ways, c)
		case hasNote(r.taken[i], signInLater):
			later = append(later, c)
		case slices.ContainsFunc(r.taken, func(e wire.ImportEntry) bool { return slices.Contains(e.LeadsTo, r.taken[i].Key) }):
			ways = append(ways, c)
		default:
			ready = append(ready, c)
		}
	}
	// A server on the way can lead to others and have no files, and a test of the one behind it tests both.
	if ready = append(ready, ways...); len(ready) > 0 {
		say(r.out, "They were not tested. Test one with: %s\n", r.command("connections", "check", ready[0].ID))
	}
	for _, c := range later {
		say(r.out, "%s has no sign-in yet. Sign in with: %s\n", c.Label, r.command("connections", "sign-in", c.ID))
	}
}

func (r *importRun) checkFlags() error {
	switch {
	case slices.ContainsFunc(r.only, isBlank): // such as a variable that a script has not set
		return usageError{errors.New("the name after --only is empty")}
	case r.all && len(r.only) > 0:
		return usageError{errors.New("use either --only or --all")}
	case r.preview && (r.all || len(r.only) > 0):
		return usageError{errors.New("--preview takes nothing over, so it does not go with --only or --all")}
	case len(r.secrets) > 0 && len(r.only) == 0:
		return usageError{errors.New("--secret goes only with --only, because nothing else takes a connection that lacks something")}
	}
	for i, secret := range r.secrets {
		if name, option := cutSecret(secret); name == "" || option == "" {
			return usageError{fmt.Errorf("--secret needs a name and an option, such as --secret nas:pass; %q is something else", secret)}
		}
		if slices.Contains(r.secrets[:i], secret) {
			return usageError{fmt.Errorf("%s is there twice", flagOf(secret))}
		}
	}
	switch {
	case r.preview || r.all || len(r.only) > 0:
		return nil
	case r.json || !r.atTerminal():
		return usageError{errors.New("this command asks what to take; without a terminal or with --json, use --only, --all or --preview")}
	}
	return nil
}

// cutSecret takes a value of --secret apart. A name can have the sign in it, and an option has none.
func cutSecret(secret string) (name, option string) {
	at := strings.LastIndexByte(secret, ':')
	return secret[:max(at, 0)], secret[at+1:]
}

// isBlank reports whether a text for pick has no name in it.
func isBlank(text string) bool { return strings.TrimSpace(strings.ReplaceAll(text, ",", " ")) == "" }

// usual returns the source of which the named file, or the folder with bookmarks, is at the usual place, or "". The engine reads that one
// itself, with the files that it includes.
func (r *importRun) usual(ctx context.Context, name string) (string, error) {
	look := func(path string) (os.FileInfo, error) { // its disk can be one that does not answer
		return wait(ctx, func() (os.FileInfo, error) { return os.Stat(path) })
	}
	named, err := look(name)
	if err != nil {
		return "", ctx.Err() // whoever reads it says why
	}
	var all []wire.ImportSource
	if _, err := r.call(ctx, http.MethodGet, importsPath+"/sources", nil, &all); err != nil {
		return "", err
	}
	for _, s := range all {
		if r.source != "" && s.Source != r.source || !s.Found {
			continue
		}
		if usual, err := look(s.Path); err == nil && os.SameFile(named, usual) {
			return s.Source, nil
		}
	}
	return "", ctx.Err()
}

// read returns the request for the preview. It has the content of the files if they are not at the usual place.
func (r *importRun) read(ctx context.Context) (wire.NewImport, error) {
	request := wire.NewImport{Source: r.source}
	what := "the file"
	// The engine does not know this variable, because it can have been started without the settings of the user's shell.
	if len(r.files) == 0 && r.source == wire.ImportRclone && rcenv.UserConfig != "" {
		r.files, what = []string{rcenv.UserConfig}, "the file that RCLONE_CONFIG names"
	}
	if len(r.files) == 0 {
		return request, nil
	}
	if len(r.files) == 1 {
		if usual, err := r.usual(ctx, r.files[0]); err != nil || usual != "" {
			r.files, request.Source = nil, usual
			return request, err
		}
	}
	files, err := r.bookmarks(ctx)
	if err != nil {
		return request, err
	}
	together := 0
	for _, name := range files {
		data, err := r.content(ctx, name, what)
		if err != nil {
			return request, err
		}
		if together += len(data); together > api.MaxImports {
			return request, fmt.Errorf("the files have more than %s together; name fewer of them", units.Size(api.MaxImports))
		}
		if len(files) == 1 {
			request.Data = new(base64.StdEncoding.EncodeToString([]byte(data)))
			break
		}
		request.Files = append(request.Files, wire.ImportFile{Name: filepath.Base(name), Data: base64.StdEncoding.EncodeToString([]byte(data))})
	}
	return request, nil
}

// bookmarks returns the named files, with the bookmarks in a folder in place of the folder.
func (r *importRun) bookmarks(ctx context.Context) (files []string, err error) {
	if r.source != "" && r.source != wire.ImportCyberduck {
		return r.files, nil
	}
	for _, name := range r.files {
		inside, err := wait(ctx, func() ([]os.DirEntry, error) { return os.ReadDir(name) })
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil { // it is a file, or whoever reads it says why that does not work
			files = append(files, name)
			continue
		}
		before := len(files)
		for _, e := range inside {
			if strings.EqualFold(filepath.Ext(e.Name()), ".duck") && !strings.HasPrefix(e.Name(), ".") {
				files = append(files, filepath.Join(name, e.Name()))
			}
		}
		if len(files) == before {
			return nil, fmt.Errorf("the folder %s has no bookmarks of Cyberduck or Mountain Duck, which end with .duck", name)
		}
	}
	return files, nil
}

func (r *importRun) content(ctx context.Context, name, what string) (string, error) {
	// A pipe can be a file too, and then nobody knows when it ends.
	data, err := wait(ctx, func() (string, error) {
		f, err := os.Open(name)
		if err != nil {
			return "", err
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, api.MaxImport+1))
		return string(data), err
	})
	switch {
	case ctx.Err() != nil && err != nil:
		return "", err
	case err != nil && r.source == "" && errors.Is(err, os.ErrNotExist) && len(r.files) == 1 && !strings.ContainsAny(name, "./\\"):
		return "", usageError{fmt.Errorf("there is no program %q that filebridge knows, and no such file; to see the programs, use: %s", name, r.command("import"))}
	case err != nil:
		return "", fmt.Errorf("cannot read %s: %w", what, err)
	case len(data) > api.MaxImport:
		return "", fmt.Errorf("%s has more than %s, so it is no such configuration: %s", what, units.Size(api.MaxImport), name)
	case data == "":
		return "", fmt.Errorf("%s is empty: %s", what, name)
	}
	return data, nil
}

// open asks the engine for the preview, and the user for the password of the file if it has one.
func (r *importRun) open(ctx context.Context, request wire.NewImport) (preview wire.Import, answer []byte, err error) {
	// If a Ctrl+C ended this request, a preview could stay that nobody ends.
	longer, cancel := outlive(ctx)
	defer cancel()
	for try := 0; ; try++ {
		answer, err = r.call(longer, http.MethodPost, importsPath, request, &preview)
		if wire.CodeOf(err) != wire.CodePasswordRequired || try > 0 && !r.atTerminal() || try == 3 {
			return preview, answer, err
		}
		onlyPasswords := false // the file can be read without it
		if e, ok := errors.AsType[*wire.Error](err); ok && e.Details != nil {
			onlyPasswords = e.Details.Source != ""
		}
		if !r.atTerminal() {
			password, isThere := r.lines[ofFile]
			switch {
			case !isThere && onlyPasswords:
				if !r.json {
					say(r.errOut, "The passwords in this file are locked with the master password of FileZilla, so they do not come along. To give it as the first line of standard input, add: %s\n", flagOf(ofFile))
				}
				request.WithoutPassword = true
				continue
			case !isThere:
				return preview, nil, fmt.Errorf("the file is protected with a password. Give it as the first line of standard input, and say so with: %s", flagOf(ofFile))
			case password == "":
				return preview, nil, fmt.Errorf("the file is protected with a password, and the line for %s is empty", flagOf(ofFile))
			}
			request.Password = password
			continue
		}
		question := "Password of the file"
		switch {
		case onlyPasswords && try == 0:
			say(r.errOut, "The passwords in this file are locked with the master password of FileZilla. filebridge needs it once and does not keep it.\n")
		case onlyPasswords:
			say(r.errOut, "This is not the master password of this file.\n")
		case try == 0:
			say(r.errOut, "This file is protected with a password. filebridge needs it once and does not keep it.\n")
		default:
			say(r.errOut, "This password does not open the file.\n")
		}
		if onlyPasswords {
			question = "Master password (only Enter goes on without it, and then you enter the passwords one by one)"
		}
		request.Password, err = r.readSecret(ctx, question)
		if onlyPasswords && err == nil && request.Password == "" {
			request.WithoutPassword = true
			continue
		}
		if errors.Is(err, io.EOF) || err == nil && request.Password == "" {
			err = errors.New("the file needs a password, and none was given")
		}
		if err != nil {
			return preview, nil, err
		}
	}
}

// forget ends a preview. If that fails, the engine does it some minutes later.
func (r *importRun) forget(ctx context.Context, id string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	_, _ = r.call(ctx, http.MethodDelete, importPath(id), nil, nil)
}

func importPath(id string) string { return importsPath + "/" + url.PathEscape(id) }

// explain adds to an error what helps.
func (r *importRun) explain(err error) error {
	e, ok := errors.AsType[*wire.Error](err)
	if !ok {
		return err
	}
	if d := e.Details; d != nil && d.Entry != "" && !hasEntry(r.taken, d.Entry) {
		// It was there at the time of the preview, so nobody was asked for what it lacks. The engine wanted to save it once more.
		e = wire.Errorf(wire.CodeChanged, "the connection for %s was deleted meanwhile, and others need it", d.Entry)
	}
	args := []string{"import"}
	if r.source != "" {
		args = append(args, r.source)
	}
	hint := ""
	switch e.Code {
	case wire.CodePathNotFound:
		hint = "If the file is somewhere else, name it: " + r.command(append(args, "FILE")...)
	case wire.CodeChanged, wire.CodeNotFound: // the file or a saved connection is another one, or the preview is over
		for _, name := range r.files {
			args = append(args, quote(name))
		}
		hint = "Nothing was imported. Begin again with: " + r.command(args...)
	default:
		return err
	}
	hinted := *e
	hinted.Message = strings.TrimSuffix(e.Message, ".") + ". " + hint
	return &hinted
}

// choose returns the entries that the user wants.
func (r *importRun) choose(ctx context.Context, preview wire.Import) ([]wire.ImportEntry, error) {
	switch {
	case r.all:
		if err := r.sayBefore(ctx, preview, preview.Entries); err != nil {
			return nil, err
		}
		if !r.json && len(withState(preview.Entries, wire.ImportNeeds)) > 0 {
			say(r.errOut, "This leaves out what has something missing. Without --all, the command asks for that; in a script, --secret gives it.\n")
		}
		return suggested(preview.Entries), nil
	case len(r.only) > 0:
		return r.chooseOnly(ctx, preview)
	}

	if err := r.showPreview(ctx, r.errOut, preview, preview.Entries); err != nil {
		return nil, err
	}
	if len(withState(preview.Entries, wire.ImportReady, wire.ImportNeeds, wire.ImportKnown)) == 0 {
		return nil, nil
	}
	ready := suggested(preview.Entries)
	question := "Import which? Type names with commas between them"
	switch n := len(ready); {
	case n == 1:
		question += fmt.Sprintf(", or %q for the one that is ready", answerReady)
	case n > 1:
		question += fmt.Sprintf(", or %q for the %d that are ready", answerReady, n)
	}
	for {
		say(r.errOut, "\n%s. Only Enter imports nothing: ", question)
		reply, err := r.readLine(ctx)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if strings.TrimSpace(reply) == "" {
			return nil, nil
		}
		chosen, err := pick(preview.Entries, ready, reply)
		if err == nil {
			return chosen, nil
		}
		say(r.errOut, "%s\n", err)
	}
}

// sayBefore says about some entries what a script or its owner has to know, and with --json only what needs somebody.
func (r *importRun) sayBefore(ctx context.Context, preview wire.Import, entries []wire.ImportEntry) error {
	if !r.json {
		return r.showPreview(ctx, r.errOut, preview, entries)
	}
	sayWarnings(r.errOut, preview)
	return r.sayRenewals(ctx, r.errOut, entries)
}

// chooseOnly returns what --only names. What is there already is not taken a second time, so a script can run
// again.
func (r *importRun) chooseOnly(ctx context.Context, preview wire.Import) ([]wire.ImportEntry, error) {
	chosen, err := pick(preview.Entries, nil, r.only...)
	if err != nil {
		sayWarnings(r.errOut, preview) // one of them can say why a name is not there
		return nil, fmt.Errorf("%w. Nothing was imported", err)
	}
	for _, secret := range r.secrets {
		if name, _ := cutSecret(secret); !hasEntry(preview.Entries, name) {
			sayWarnings(r.errOut, preview)
			return nil, fmt.Errorf("there is no %q in the file, which is in %s. Nothing was imported", name, flagOf(secret))
		}
	}
	if err := r.sayBefore(ctx, preview, withAllWays(preview.Entries, chosen)); err != nil {
		return nil, err
	}
	// The caller must not take that for a connection that works. Another sign-in is no error: many services renew it, and after a
	// new one at filebridge it is another one for good, so the script would never end well again.
	if other := knownWith(chosen, otherSecret); len(other) > 0 {
		return nil, fmt.Errorf("there already, but with another password: %s. Nothing was imported", names(other))
	}
	if known := withState(chosen, wire.ImportKnown); len(known) > 0 && !r.json {
		say(r.errOut, "\nNot taken again, because it is there already: %s\n", names(known))
	}
	return withState(chosen, wire.ImportReady, wire.ImportNeeds), nil
}

// suggested returns what a user gets who names nothing. The engine suggests nothing that leads through a server that needs an
// answer.
func suggested(entries []wire.ImportEntry) []wire.ImportEntry {
	return withWays(entries, slices.DeleteFunc(withState(entries, wire.ImportReady), func(e wire.ImportEntry) bool { return !e.Suggested }))
}

// waysOf returns the entries that come along with one, but for those that are saved already: the servers on the way, and what it is built on.
func waysOf(entries []wire.ImportEntry, e wire.ImportEntry) (ways []wire.ImportEntry) {
	return waysWith(entries, e, func(e wire.ImportEntry) bool { return e.State == wire.ImportReady || e.State == wire.ImportNeeds })
}

func waysWith(entries []wire.ImportEntry, e wire.ImportEntry, possible func(wire.ImportEntry) bool) (ways []wire.ImportEntry) {
	for next := []wire.ImportEntry{e}; len(next) > 0; next = next[1:] {
		for _, key := range next[0].LeadsTo {
			at := slices.IndexFunc(entries, func(e wire.ImportEntry) bool { return e.Key == key && possible(e) })
			if at >= 0 && !hasEntry(ways, key) {
				ways, next = append(ways, entries[at]), append(next, entries[at])
			}
		}
	}
	return ways
}

// withWays adds the servers through which the chosen ones lead, after them.
func withWays(entries, chosen []wire.ImportEntry) []wire.ImportEntry {
	all := slices.Clone(chosen)
	for _, e := range chosen {
		for _, way := range waysOf(entries, e) {
			if !hasEntry(all, way.Key) {
				all = append(all, way)
			}
		}
	}
	return all
}

// withAllWays also has the servers on the way that are saved already. The file can have another password for them by now, and whoever
// takes what is behind them has to hear of that.
func withAllWays(entries, chosen []wire.ImportEntry) []wire.ImportEntry {
	all := withWays(entries, chosen)
	for _, e := range chosen {
		for _, way := range waysWith(entries, e, func(e wire.ImportEntry) bool { return e.State != wire.ImportBlocked }) {
			if !hasEntry(all, way.Key) {
				all = append(all, way)
			}
		}
	}
	return all
}

func hasEntry(entries []wire.ImportEntry, key string) bool {
	return slices.ContainsFunc(entries, func(e wire.ImportEntry) bool { return e.Key == key })
}

// knownWith returns what is there already and has a note with this code.
func knownWith(entries []wire.ImportEntry, code string) []wire.ImportEntry {
	return slices.DeleteFunc(withState(entries, wire.ImportKnown), func(e wire.ImportEntry) bool { return !hasNote(e, code) || !bringsSecret(e) })
}

// bringsSecret reports whether the file has a password, a key or a sign-in for an entry. Without one, a saved connection that
// has got its password at filebridge lacks nothing.
func bringsSecret(e wire.ImportEntry) bool {
	return len(e.Needs) > 0 || e.Options["key_file"].Value != "" ||
		slices.ContainsFunc(slices.Collect(maps.Values(e.Options)), func(o wire.OptionValue) bool { return o.Set })
}

// hasCertificate reports whether the key of an entry has a certificate. If the key came from the SSH agent, no server would get to
// see that one. So the engine wants the passphrase.
func hasCertificate(e wire.ImportEntry) bool { return e.Options["pubkey_file"].Value != "" }

func hasNote(e wire.ImportEntry, code string) bool {
	return slices.ContainsFunc(e.Notes, func(n wire.ImportNote) bool { return n.Code == code })
}

func withState(entries []wire.ImportEntry, states ...wire.ImportState) (found []wire.ImportEntry) {
	for _, e := range entries {
		if slices.Contains(states, e.State) {
			found = append(found, e)
		}
	}
	return found
}

// pick returns the entries with these names, in the order in which they are named. A text can hold several names, with commas or spaces
// between them, and the word for all entries in ready, if there are any.
func pick(entries, ready []wire.ImportEntry, texts ...string) (found []wire.ImportEntry, err error) {
	take := func(some ...wire.ImportEntry) error {
		for _, e := range some {
			if e.State == wire.ImportBlocked {
				return fmt.Errorf("%q cannot be imported%s", e.Key, reasons(e))
			}
			if !slices.ContainsFunc(found, func(other wire.ImportEntry) bool { return other.Key == e.Key }) {
				found = append(found, e)
			}
		}
		return nil
	}
	var want func(text string, separators ...byte) error
	want = func(text string, separators ...byte) error {
		text = strings.TrimSpace(text)
		// Names can have spaces and commas too, so the whole text comes first.
		for _, name := range []string{text, unquoted(text)} {
			if i := slices.IndexFunc(entries, func(e wire.ImportEntry) bool { return e.Key == name }); i >= 0 {
				return take(entries[i])
			}
		}
		if len(ready) > 0 && strings.EqualFold(unquoted(text), answerReady) {
			return take(ready...)
		}
		if len(separators) == 0 {
			return fmt.Errorf("there is no %q in the file", text)
		}
		for _, part := range partsOf(text, separators[0]) {
			if strings.TrimSpace(part) == "" {
				continue
			}
			if err := want(part, separators[1:]...); err != nil {
				return err
			}
		}
		return nil
	}
	for _, text := range texts {
		if err := want(text, ',', ' '); err != nil {
			return nil, err
		}
	}
	return found, nil
}

// partsOf cuts a text at a separator, but not inside of the marks that people put around a name. An apostrophe in a name is no such mark.
func partsOf(text string, separator byte) (parts []string) {
	isEdge := func(i int) bool { return i < 0 || i >= len(text) || text[i] == ' ' || text[i] == ',' }
	begin := 0
	for i := 0; i < len(text); i++ {
		switch c := text[i]; {
		case (c == '"' || c == '\'') && isEdge(i-1):
			if end := strings.IndexByte(text[i+1:], c); end >= 0 && isEdge(i+end+2) {
				i += end + 1
			}
		case c == separator:
			parts, begin = append(parts, text[begin:i]), i+1
		}
	}
	return append(parts, text[begin:])
}

// unquoted removes the marks that people put around a name with spaces.
func unquoted(text string) string {
	if n := len(text); n > 1 && text[0] == text[n-1] && (text[0] == '"' || text[0] == '\'') {
		return text[1 : n-1]
	}
	return text
}

// missing is something that has to be asked for. A passphrase is one question for all entries with the same key file.
type missing struct {
	field   string
	file    string // the key file, or ""
	entries []wire.ImportEntry
	behind  []wire.ImportEntry // others that lead through one of these

	value   string
	agent   bool // the SSH agent has the key
	noAgent bool // the engine has refused that
	out     bool // the user does not want these entries without an answer
}

// has reports whether the question is about an entry.
func (m *missing) has(key string) bool { return hasEntry(m.entries, key) }

func missingIn(entries []wire.ImportEntry) (all []*missing) {
	for _, e := range entries {
		for _, field := range e.Needs {
			file := ""
			if field == keyPassphrase {
				file = e.Options["key_file"].Value
			}
			i := slices.IndexFunc(all, func(m *missing) bool { return file != "" && m.file == file })
			if i < 0 {
				i, all = len(all), append(all, &missing{field: field, file: file})
			}
			all[i].entries = append(all[i].entries, e)
		}
	}
	for _, e := range entries {
		ways := waysOf(entries, e)
		for _, m := range all {
			if !m.has(e.Key) && slices.ContainsFunc(ways, func(way wire.ImportEntry) bool { return m.has(way.Key) }) {
				m.behind = append(m.behind, e)
			}
		}
	}
	return all
}

// takeOver asks for what is missing and saves the chosen entries with the servers on their way, all or none.
func (r *importRun) takeOver(ctx context.Context, preview wire.Import, chosen []wire.ImportEntry) (done wire.Imported, answer []byte, err error) {
	questions := missingIn(withWays(preview.Entries, chosen))
	// A server that only comes as the way to others is left out together with them.
	left := func() []wire.ImportEntry {
		return withWays(preview.Entries, slices.DeleteFunc(slices.Clone(chosen), func(e wire.ImportEntry) bool { return isOut(questions, e) }))
	}
	for _, m := range questions {
		if entries := left(); !slices.ContainsFunc(m.entries, func(e wire.ImportEntry) bool { return hasEntry(entries, e.Key) }) {
			continue
		}
		if r.atTerminal() {
			err = r.askMissing(ctx, m, preview.Agent)
		} else {
			err = r.answer(m, preview.Agent)
		}
		if err != nil {
			return done, nil, err
		}
	}
	trust, err := r.askKeys(ctx, left())
	if err != nil {
		return done, nil, err
	}
	for {
		choice := wire.ImportChoice{Entries: []wire.ChosenEntry{}}
		r.taken = left()
		for _, e := range r.taken {
			choice.Entries = append(choice.Entries, chosenEntry(e, questions, trust))
		}
		if len(choice.Entries) == 0 {
			return done, []byte(`{"connections":[]}`), nil
		}
		answer, err = r.save(ctx, preview.ID, choice, &done)
		again := r.wrong(err, questions)
		if again == nil {
			return done, answer, err
		}
		if err := r.askMissing(ctx, again, preview.Agent); err != nil {
			return done, nil, err
		}
	}
}

// readLines reads what a script gives: one line for each of its flags, in their order. The flags say for whom a line is, and not what is
// missing in the file: that can have changed since somebody wrote the script, and a password must not go to another server then.
func (r *importRun) readLines(ctx context.Context) error {
	flags := make([]string, 0, len(r.secrets)+1)
	if r.filePassword {
		flags = append(flags, ofFile)
	}
	r.lines = map[string]string{}
	for _, flag := range append(flags, r.secrets...) {
		line, err := r.readLine(ctx)
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("standard input has no line for %s. Nothing was imported", flagOf(flag))
		} else if err != nil {
			return err
		}
		if err := checkText(flagOf(flag), line); err != nil {
			return err
		}
		r.lines[flag] = line
	}
	return nil
}

// ofFile stands for the password of the file among the lines. No entry has such a name with an option behind it.
const ofFile = ""

// flagOf returns the flag that a line belongs to, as somebody would type it.
func flagOf(secret string) string {
	if secret == ofFile {
		return "--file-password"
	}
	return "--secret " + quote(secret)
}

// answer takes the line of a script that is for one of the entries. Without one, the command ends, because nobody can be asked.
func (r *importRun) answer(m *missing, agent bool) error {
	for _, e := range m.entries {
		secret := e.Key + ":" + m.field
		value, isThere := r.lines[secret]
		if !isThere {
			continue
		}
		m.value, m.agent = value, value == "" && r.canUseAgent(m, agent)
		if value == "" && !m.agent {
			return fmt.Errorf("the line for %s is empty. Nothing was imported", flagOf(secret))
		}
		return nil
	}
	behind := ""
	if len(m.behind) > 0 {
		behind = ", and is on the way to " + names(m.behind)
	}
	return fmt.Errorf("%s needs %s%s. Give it as a line of standard input, and say so with: %s. Nothing was imported",
		names(m.entries), needWords(m.field), behind, flagOf(m.entries[0].Key+":"+m.field))
}

// canUseAgent reports whether the SSH agent can stand in for what is missing.
func (r *importRun) canUseAgent(m *missing, agent bool) bool {
	return agent && !m.noAgent && r.agentHelps(m.field) && !slices.ContainsFunc(m.entries, func(e wire.ImportEntry) bool { return hasCertificate(e) || !isSSH(e) })
}

func isOut(questions []*missing, e wire.ImportEntry) bool {
	return slices.ContainsFunc(questions, func(m *missing) bool { return m.out && (m.has(e.Key) || hasEntry(m.behind, e.Key)) })
}

func chosenEntry(e wire.ImportEntry, questions []*missing, trust bool) wire.ChosenEntry {
	c := wire.ChosenEntry{Key: e.Key, Trust: trust && e.ServerKey != nil}
	for _, m := range questions {
		switch {
		case !m.has(e.Key):
		case m.agent:
			c.UseAgent = true
		default:
			if c.Secrets == nil {
				c.Secrets = map[string]string{}
			}
			c.Secrets[m.field] = m.value
		}
	}
	return c
}

func (r *importRun) save(ctx context.Context, id string, choice wire.ImportChoice, done *wire.Imported) ([]byte, error) {
	if ctx.Err() != nil { // Ctrl+C can have come while the engine read the file, and nothing has noticed it since
		return nil, ctx.Err()
	}
	// If a Ctrl+C ended this request, nobody would know whether the connections are there.
	longer, cancel := outlive(ctx)
	defer cancel()
	answer, err := r.call(longer, http.MethodPost, importPath(id)+"/connections", choice, done)
	if _, isAnswer := errors.AsType[*wire.Error](err); err != nil && !isAnswer && ctx.Err() != nil {
		say(r.errOut, "The engine has not answered. See what is there with: %s\n", r.command("connections"))
	}
	return answer, err
}

// wrong says what is wrong with an answer of the user, and returns its question. It returns nil if err is about
// something else, or if nobody can answer again.
func (r *importRun) wrong(err error, questions []*missing) *missing {
	e, ok := errors.AsType[*wire.Error](err)
	if !ok || e.Code != wire.CodeOptionInvalid || e.Details == nil || !r.atTerminal() {
		return nil
	}
	aboutAgent := e.Details.Field == "use_agent"
	for _, m := range questions {
		if (m.field == e.Details.Field || aboutAgent && m.agent) && m.has(e.Details.Entry) {
			say(r.errOut, "%s: %s\n", e.Details.Entry, e.Message)
			m.noAgent = m.noAgent || aboutAgent
			return m
		}
	}
	return nil
}

// askMissing asks one question at the terminal. Only Enter takes the key from the SSH agent, or leaves the entries out. What --only
// names is never left out: the script around this command would take it for saved.
func (r *importRun) askMissing(ctx context.Context, m *missing, agent bool) error {
	agent = r.canUseAgent(m, agent)
	what, prompt := needWords(m.field)+" of "+names(m.entries), "Value"
	if m.field == keyPassphrase {
		what, prompt = "the passphrase of the key of "+names(m.entries), "Passphrase"
		if m.file != "" {
			what = "the passphrase of the key " + m.file
		}
	}
	if m.file != "" {
		say(r.errOut, "\nThe key %s has a passphrase. It is for: %s\n", m.file, names(m.entries))
		if agent {
			sayAboutAgent(r.errOut, m)
		}
	} else {
		say(r.errOut, "\n%s needs %s.\n", names(m.entries), needWords(m.field))
		for _, n := range m.entries[0].Notes {
			if n.Field == m.field {
				say(r.errOut, "%s\n", n.Message)
			}
		}
	}
	if len(m.behind) > 0 {
		say(r.errOut, "It is on the way to: %s\n", names(m.behind))
	}
	switch {
	case agent:
		prompt += " (only Enter takes the key from the SSH agent)"
	case len(r.only) > 0:
		prompt += " (only Enter ends this, and nothing is imported)"
	default:
		prompt += " (only Enter leaves this out)"
	}
	var value string
	var err error
	if isOpen[m.field] && r.atTerminal() { // no secret, and people want to see what they type
		say(r.errOut, "%s: ", prompt)
		if value, err = r.readLine(ctx); err == nil {
			value, err = strings.TrimSpace(value), checkText(prompt, value)
		}
	} else {
		value, err = r.readSecret(ctx, prompt)
	}
	if err != nil {
		return err
	}
	// Any password fits an encrypted folder without a file, and the first file keeps it there for ever.
	if value != "" && r.atTerminal() && slices.ContainsFunc(m.entries, func(e wire.ImportEntry) bool { return e.Type == encrypted }) {
		again, err := r.readSecret(ctx, "Once more")
		if err != nil {
			return err
		}
		if again != value {
			say(r.errOut, "These are two different passwords.\n")
			return r.askMissing(ctx, m, agent)
		}
	}
	m.value, m.agent, m.out = value, value == "" && agent, value == "" && !agent
	if !m.out {
		return nil
	}
	if len(r.only) > 0 {
		return fmt.Errorf("no value for %s. Nothing was imported", what)
	}
	say(r.errOut, "Left out: %s\n", names(slices.Concat(m.entries, m.behind)))
	return nil
}

// sayAboutAgent says what the engine knows about the SSH agent and a passphrase, such as that the agent does not have the key.
func sayAboutAgent(w io.Writer, m *missing) {
	said := map[string]bool{}
	for _, e := range m.entries {
		for _, n := range e.Notes {
			if n.Code == usesAgent && n.Field == m.field && !said[n.Message] {
				said[n.Message] = true
				say(w, "%s\n", n.Message)
			}
		}
	}
}

// askKeys reports whether to trust the server keys that the other program knows.
func (r *importRun) askKeys(ctx context.Context, entries []wire.ImportEntry) (trust bool, err error) {
	var keys []string
	for _, e := range entries {
		if e.ServerKey != nil {
			keys = append(keys, keyWords(*e.ServerKey))
		}
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	switch {
	case r.noKeys || len(keys) == 0:
		return false, nil
	case r.all || len(r.only) > 0:
		return true, nil // the help says so, and the fingerprints were shown
	}
	say(r.errOut, "\nThe keys of these servers are known already:\n")
	for _, k := range keys {
		say(r.errOut, "  %s\n", k)
	}
	say(r.errOut, "To trust them from now on, type %q. Otherwise filebridge asks at the first contact: ", "yes")
	reply, err := r.readLine(ctx)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	return strings.TrimSpace(reply) == "yes", nil
}
