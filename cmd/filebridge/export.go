package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// exportRun is one run of "filebridge export".
type exportRun struct {
	*app
	file                         string
	all, noUsers, notes, replace bool
}

func (a *app) exportCommand() *cobra.Command {
	r := &exportRun{app: a}
	c := &cobra.Command{
		Use:   "export ID... -f FILE",
		Short: "Write connections into a file for another computer or another person, without passwords",
		Long: `Write connections into a file for another computer or another person. Where the command wants an ID, the whole
name of a connection does it too. "filebridge import FILE" reads the file.

There is no password in the file, no key and no sign-in: whoever takes the connections over enters their own.
A key file is named if it is in your home folder, but its content is not in the file. What a connection needs
to work comes along, such as the server that leads to it. The command says what was left out.

The names of the users are in the file, unless you add --no-users. The notes are not, unless you add --notes:
people write passwords into notes.`,
		Example: `  filebridge export NAS -f nas.json
  filebridge export --all --no-users -f servers.json`,
		Args: usage(cobra.ArbitraryArgs),
		RunE: func(cmd *cobra.Command, args []string) error { return r.run(cmd.Context(), args) },
	}
	c.Flags().StringVarP(&r.file, "file", "f", "", "write to this `file`; - is standard output")
	c.Flags().BoolVar(&r.all, "all", false, "all connections")
	c.Flags().BoolVar(&r.noUsers, "no-users", false, "leave the names of the users out")
	c.Flags().BoolVar(&r.notes, "notes", false, "with the notes; look at them first, because a password can be in one")
	c.Flags().BoolVar(&r.replace, "replace", false, "also if the file is there already")
	return c
}

func (r *exportRun) run(ctx context.Context, args []string) error {
	switch {
	case r.all && len(args) > 0:
		return usageError{errors.New("name some connections, or use --all")}
	case !r.all && len(args) == 0:
		return usageError{errors.New("say which connections: their names, or --all")}
	case r.file == "":
		return usageError{errors.New("say into which file: -f FILE")}
	case r.file == "-" && r.json:
		return usageError{errors.New("with --json, the answer goes to standard output, so the file cannot go there too")}
	}
	n := wire.NewExport{Users: !r.noUsers, Notes: r.notes}
	if r.all {
		all, err := r.saved(ctx)
		if err != nil {
			return err
		}
		for _, c := range all {
			if !c.BuiltIn {
				n.Connections = append(n.Connections, c.ID)
			}
		}
		if len(n.Connections) == 0 {
			return errors.New("there are no connections yet, so nothing was written")
		}
	}
	for _, name := range args {
		id, err := r.idOf(ctx, name)
		if err != nil {
			return err
		}
		n.Connections = append(n.Connections, id)
	}
	var done wire.Export
	answer, err := r.call(ctx, http.MethodPost, "/v1/exports", n, &done)
	if err != nil {
		return err
	}
	if r.file == "-" {
		if _, err := r.out.Write(plainJSON([]byte(done.File))); err != nil {
			return err
		}
		r.say(r.errOut, done)
		return nil
	}
	if err := writeNew(r.file, done.File, r.replace); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%s is there already, and nothing was written. To replace it, add: --replace", r.file)
		}
		return fmt.Errorf("cannot write the file: %w", err)
	}
	if r.json {
		_, err := fmt.Fprintf(r.out, "%s\n", answer)
		return err
	}
	say(r.out, "%s in %s. Take them over there with: filebridge import %s\n", count(int64(len(done.Names)), "connection is", "connections are"), r.file, quote(filepath.Base(r.file)))
	r.say(r.out, done)
	return nil
}

// say tells what is in the file beside what somebody has asked for, and what is not.
func (r *exportRun) say(w io.Writer, done wire.Export) {
	if len(done.Added) > 0 {
		say(w, "Also in it, because the others lead nowhere without them: %s\n", someNames(done.Added))
	}
	if r.notes { // which nobody has looked through
		say(w, "No password is in it, except for what people have written into the notes.\n")
	} else {
		say(w, "No password is in it.\n")
	}
	var texts []string
	about := map[string][]string{}
	for _, n := range done.LeftOut {
		if about[n.Message] == nil {
			texts = append(texts, n.Message)
		}
		if !slices.Contains(about[n.Message], n.Connection) {
			about[n.Message] = append(about[n.Message], n.Connection)
		}
	}
	if len(texts) > 0 {
		say(w, "Also left out:\n")
	}
	for _, text := range texts {
		say(w, "  %s: %s\n", someNames(about[text]), text)
	}
	if len(done.StillNamed) > 0 {
		say(w, "The name of the user is still in a folder or an address of: %s\n", someNames(done.StillNamed))
	}
}

// someNames lists names, but not hundreds of them.
func someNames(all []string) string {
	text := strings.Join(all[:min(len(all), mostNames)], ", ")
	if more := len(all) - mostNames; more > 0 {
		text += fmt.Sprintf(" and %d more", more)
	}
	return text
}

// writeNew writes a file that only the user can read, all of it or nothing. It replaces one only if somebody has said so.
func writeNew(name, text string, replace bool) error {
	path, err := absolute(name)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(path); err == nil && !replace {
		return os.ErrExist
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".filebridge-*") // with the mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(text)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if replace {
		return os.Rename(f.Name(), path)
	}
	// Unlike a rename, this fails if somebody has made the file meanwhile.
	if err := os.Link(f.Name(), path); err == nil || errors.Is(err, os.ErrExist) {
		return err
	}
	// A disk without second names, such as FAT.
	made, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err := made.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
