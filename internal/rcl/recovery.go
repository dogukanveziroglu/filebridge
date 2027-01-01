package rcl

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	ourNames "github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/lib/encoder"
	"github.com/unknwon/goconfig" // the reader of rclone
)

// This file makes the recovery sheet of an encrypted folder. See docs/design/lenses.md, "Passwords".

// The names in the lines for rclone, which does not take every label as one.
const (
	sheetFolder = "vault"
	sheetServer = "server"
)

// sheetSettings are the options that say how names and contents are written. The sheet has all of them, also those that nobody has set, so
// it does not depend on the defaults of a later rclone.
var sheetSettings = []string{"filename_encryption", "directory_name_encryption", "filename_encoding", "suffix", "no_data_encryption"}

// Recovery returns the passwords of an encrypted folder as somebody has typed them, and the sheet with which rclone can read it. The
// connection need not be saved, but those below it are. bad_request: rclone cannot write down the name of the folder, so a sheet would not
// work. It asks no server.
func (r *Runtime) Recovery(c store.Connection) (wire.Recovery, error) {
	if c.Type != "crypt" || len(c.BuildsOn) != 1 {
		return wire.Recovery{}, wire.Errorf(wire.CodeInternal, "“%s” is no encrypted folder", c.Label)
	}
	var recovery wire.Recovery
	for name, into := range map[string]*string{"password": &recovery.Password, "password2": &recovery.Password2} {
		if c.Options[name] == "" {
			continue
		}
		plain, err := obscure.Reveal(c.Options[name])
		if err != nil {
			return wire.Recovery{}, wire.Errorf(wire.CodeInternal, "the saved %s of “%s” cannot be read", name, c.Label) // the cause could have a part of it
		}
		r.redactor.Add(plain, c.Options[name])
		*into = plain
	}
	if recovery.Password == "" {
		return wire.Recovery{}, wire.Errorf(wire.CodeOptionInvalid, "“%s” has no password", c.Label).WithField("password")
	}
	at, err := r.lenses.Outside(context.Background(), wire.Location{Connection: c.BuildsOn[0].Connection, Path: c.BuildsOn[0].Path})
	if err != nil {
		return wire.Recovery{}, err
	}
	below, err := r.serverOf(at.Connection)
	if err != nil {
		return wire.Recovery{}, err
	}
	recovery.Sheet, err = r.sheet(c, below, at.Path, recovery)
	return recovery, err
}

func (r *Runtime) serverOf(id string) (store.Connection, error) {
	if id == wire.LocalID {
		return store.Connection{ID: id, Label: r.lenses.Label(id), Type: "local", Root: "/"}, nil
	}
	return r.store.Connection(id)
}

// sheet writes the sheet. All but the lines for rclone are comments for it, so it can read the file as it is.
func (r *Runtime) sheet(c, below store.Connection, path string, secrets wire.Recovery) (string, error) {
	whole, err := r.wholePath(below, path)
	if err != nil {
		return "", err
	}
	var sealed []store.Connection // the other encrypted folders on the way
	server, err := r.inWords(below, func(c store.Connection) {
		if !slices.ContainsFunc(sealed, func(other store.Connection) bool { return other.ID == c.ID }) {
			sealed = append(sealed, c)
		}
	})
	if err != nil {
		return "", err
	}
	remote := sheetServer + ":" + whole
	form, err := fs.Find(c.Type)
	if err != nil {
		return "", err
	}
	lines := []string{"type = crypt", "remote = " + remote}
	want := map[string]string{"type": "crypt", "remote": remote}
	add := func(name, value string) {
		lines, want[name] = append(lines, name+" = "+value), value
	}
	for _, name := range sheetSettings {
		add(name, cmp.Or(c.Options[name], byDefault(form.Options.Get(name))))
	}
	add("password", c.Options["password"])
	if c.Options["password2"] != "" {
		add("password2", c.Options["password2"])
	}
	if !readsBack(sheetFolder, lines, want) {
		return "", wire.Errorf(wire.CodeBadRequest, "rclone cannot write down the name of this folder, so a recovery sheet would not work. Rename it first.").WithField("builds_on")
	}

	var b strings.Builder
	say := func(format string, args ...any) {
		for line := range strings.Lines(fmt.Sprintf(format, args...) + "\n") {
			if line != "\n" {
				line = " " + line // a space at its end can belong to a password
			}
			b.WriteString("#" + line)
		}
	}
	say("Recovery sheet for the encrypted folder “%s”, made with filebridge on %s\n", c.Label, c.CreatedAt.Format(time.DateOnly))
	say("Whoever has this sheet and the files can read them. Without the password nobody can, also not filebridge\n" +
		"on another computer. So keep it in a safe place, and not in the folder itself.\n")
	say("Folder:           %s", cmp.Or(whole, "everything there"))
	say("Server:           %s", server)
	say("Password:         %s", secrets.Password)
	say("Second password:  %s\n", cmp.Or(secrets.Password2, "none"))
	if !c.Settled {
		say("NOT TRIED YET: filebridge does not know whether this password is the right one. As soon as a check of the\n" +
			"connection says that it fits, or something was written, make a new sheet, and throw this one away.\n")
	}
	say("In filebridge, open it with “Open as encrypted folder…”, or with: filebridge encrypt ID:PATH\n")
	say("The program rclone (https://rclone.org) can read it too. This file is a configuration for it:")
	say("  rclone --config THIS-FILE ls %s:", sheetFolder)
	switch below.Type {
	case "local":
	case "crypt":
		say("The folder is in another encrypted one, “%s”, so its recovery sheet is needed too. Put the lines of that one\n"+
			"below these, with other names: [%s] becomes [%s], [%[3]s] becomes [outside], and its “remote” begins with outside:", below.Label, sheetFolder, sheetServer)
	case "union", "chunker", "compress":
		say("Before that, add what “%s” is built on, and enter these folders there: rclone --config THIS-FILE config", sheetServer)
		for _, other := range sealed {
			say("“%s” is another encrypted folder, so its recovery sheet is needed too. Add its lines to these, with other names.", other.Label)
		}
	default:
		say("Before that, enter how you sign in at “%s”. It is not on this sheet: rclone --config THIS-FILE config", sheetServer)
	}
	fmt.Fprintf(&b, "\n[%s]\n%s\n", sheetFolder, strings.Join(lines, "\n"))
	// Names of these two kinds can have a ␀ or a ／ in them, which rclone finds only with its own encoding.
	hasSigns := c.Options["filename_encoding"] == "base32768" || c.Options["filename_encryption"] == "obfuscate"
	if server := linesFor(below, hasSigns && !slices.ContainsFunc(strings.Split(whole, "/"), func(name string) bool { return !isPlain(name) })); len(server) > 0 {
		fmt.Fprintf(&b, "\n[%s]\n%s\n", sheetServer, strings.Join(server, "\n"))
	}
	return b.String(), nil
}

// readsBack reports whether rclone finds in a section of its file what stands there. It takes the spaces around a value and some quotes away,
// and puts something else in the place of %(…)s.
func readsBack(section string, lines []string, want map[string]string) bool {
	text := "[" + section + "]\n" + strings.Join(lines, "\n") + "\n"
	file, err := goconfig.LoadFromReader(strings.NewReader(text))
	if err != nil {
		return false
	}
	for name, value := range want {
		if got, err := file.GetValue(section, name); err != nil || got != value {
			return false
		}
	}
	return true
}

// wholePath returns a path in a connection as rclone has to have it, which knows nothing of the root that a person has chosen in filebridge.
func (r *Runtime) wholePath(c store.Connection, path string) (string, error) {
	if lens.IsLens(c) {
		return path, nil
	}
	if c.ID == wire.LocalID && r.drives != nil {
		return r.pathOnDrive(path)
	}
	remote, err := r.remote(c.ID)
	if err != nil {
		return "", err
	}
	root := remote
	if c.ID != wire.LocalID {
		_, root, _ = strings.Cut(remote, ":")
	}
	if c.Type == "local" {
		root = filepath.ToSlash(ourNames.Usual(root))
	}
	if encoding, isOwn := encodingFor(c); isOwn && slashIn(c.Type, encoding) == realSlash {
		root = rootPath(root) // as in setNames
	}
	if root == "" || path == "" || strings.HasSuffix(root, "/") {
		return root + path, nil
	}
	return root + "/" + path, nil
}

// encodingFor returns how names are written at the server of a connection. isOwn says that this is not what rclone does by itself: then its
// lines need the option too, or a few names would be others there.
func encodingFor(c store.Connection) (encoding encoder.MultiEncoder, isOwn bool) {
	ri, err := fs.Find(c.Type)
	if err != nil || ri.Options.Get("encoding") == nil {
		return 0, false
	}
	var chosen encoder.MultiEncoder
	_ = chosen.Set(cmp.Or(c.Options["encoding"], byDefault(ri.Options.Get("encoding")))) // the backend has said what is wrong with it
	encoding = ownEncoding(c.Type, chosen)
	return encoding, encoding == encoder.EncodeRaw
}

// byDefault returns the value of an option that nobody has set.
func byDefault(o *fs.Option) string {
	o = o.Copy()
	o.Value = nil
	return o.String()
}

// inWords says for people which server it is, and on what a connection is built: the lines for rclone do not have that. It calls isSealed for
// each encrypted folder on the way. above are the ids of those that are built on this one. In a damaged store, one can be built on itself.
func (r *Runtime) inWords(c store.Connection, isSealed func(store.Connection), above ...string) (string, error) {
	if slices.Contains(above, c.ID) {
		return "“" + c.Label + "”", nil
	}
	if c.Type == "local" {
		return "the disk of the computer on which this sheet was made", nil
	}
	if c.Type == "crypt" {
		isSealed(c)
	}
	what := []string{c.Type}
	for _, name := range []string{"host", "url", "endpoint", "user"} {
		if value, _ := policy.SplitURL(c.Options[name]); value != "" {
			what = append(what, value)
		}
	}
	var folders []string
	for _, on := range c.BuildsOn {
		at, err := r.lenses.Outside(context.Background(), wire.Location{Connection: on.Connection, Path: on.Path})
		if err != nil { // such as the root of a combine: then its parts are named
			at = wire.Location{Connection: on.Connection, Path: on.Path}
		}
		below, err := r.serverOf(at.Connection)
		if err != nil {
			return "", err
		}
		folder, err := r.wholePath(below, at.Path)
		if err != nil {
			return "", err
		}
		server, err := r.inWords(below, isSealed, append(slices.Clone(above), c.ID)...)
		if err != nil {
			return "", err
		}
		if folder = "“" + folder + "”"; folder == "“”" {
			folder = "everything"
		}
		if folder += " of " + server; on.Name != "" {
			folder += " as “" + on.Name + "”"
		}
		folders = append(folders, folder)
	}
	if len(folders) > 0 { // in the brackets, so that nobody takes the next folder of another connection for one of this one
		what = append(what, "built on "+strings.Join(folders, " and "))
	}
	text := fmt.Sprintf("“%s” (%s)", c.Label, strings.Join(what, ", "))
	if c.Jump() != "" {
		text += fmt.Sprintf(", reached through “%s”", r.lenses.Label(c.Jump()))
	}
	return text, nil
}

// linesFor returns what rclone has to know about a server, without anything secret. There is nothing to say about another encrypted folder.
func linesFor(c store.Connection, asRclone bool) []string {
	ri, err := fs.Find(c.Type)
	if c.Type == "crypt" || err != nil {
		return nil
	}
	values := map[string]string{}
	for _, o := range ri.Options {
		value := c.Options[o.Name]
		switch policy.Classify(describe(c.Type, o)) {
		case policy.Plain, policy.File:
		case policy.URL:
			value, _ = policy.SplitURL(value)
		default:
			value = ""
		}
		isOurs := o.Name == store.NoteOption || policy.WrittenBack(c.Type, o.Name) == policy.Passing
		if value != "" && !isOurs && readsBack(sheetServer, []string{o.Name + " = " + value}, map[string]string{o.Name: value}) {
			values[o.Name] = value
		}
	}
	if encoding, isOwn := encodingFor(c); isOwn && !asRclone {
		values["encoding"] = encoding.String()
	}
	lines := []string{"type = " + c.Type}
	for _, name := range slices.Sorted(maps.Keys(values)) {
		lines = append(lines, name+" = "+values[name])
	}
	return lines
}
