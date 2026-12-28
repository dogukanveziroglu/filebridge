package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	// jumpOption names another connection, through which a server is reached.
	jumpOption = "jump"
	// onlyAWay is the type of an SSH server that only leads to others.
	onlyAWay = "ssh"
)

func (a *app) connectionsCommand() *cobra.Command {
	c := &cobra.Command{
		Use:   "connections",
		Short: "List, add, check, change, copy and remove connections, and sign in again",
		Long: `List, add, check, change, copy and remove connections, and sign in again.

Where a command wants the ID of a connection here, its whole name does it too.`,
		Args: usage(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error { return a.listConnections(cmd.Context(), "", "") },
	}
	var force bool
	rm := &cobra.Command{
		Use:   "rm ID",
		Short: "Remove a connection; files on the server are not touched",
		Long: `Remove a connection, with its password and its note. Files on the server are not touched.

This is refused while a transfer uses the connection, while the engine still has to delete an
unfinished copy there, and while something is in the trash of the connection. With --force,
the unfinished copy and the trash stay on the server, and filebridge can neither put anything back
nor delete it for good.

It is always refused while other connections lead through this one, and while a folder of this computer shows
it. Such folders that are unmounted are taken off the list too, and the lock files of office programs in them,
which are only on this computer, are deleted. So are links to files taken off the list, but those go on working.`,
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := a.idOf(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			rest := ""
			if force {
				rest = "?force=true"
			}
			var volumes []wire.Volume
			var links []wire.MadeLink
			_, _ = a.call(cmd.Context(), http.MethodGet, "/v1/volumes", nil, &volumes) // nobody can ask for them afterwards
			_, _ = a.call(cmd.Context(), http.MethodGet, linksPath(id, ""), nil, &links)
			if !slices.ContainsFunc(volumes, func(v wire.Volume) bool { return v.Connection == id && v.State != wire.VolumeOff }) {
				if err := a.sayKept(cmd.Context(), wire.Volume{Connection: id}, "connection"); err != nil {
					return err
				}
			}
			err = a.show(cmd.Context(), http.MethodDelete, connectionPath(id, rest), nil, nil)
			if err == nil {
				a.done("Removed.")
				for _, v := range volumes {
					if v.Connection == id {
						a.done(fmt.Sprintf("The folder “%s” in %s is off the list too.", v.Name, v.Place))
					}
				}
				if len(links) > 0 {
					a.done(stillShared(links))
				}
			}
			// A transfer that uses the connection has to end first.
			if e := (*wire.Error)(nil); errors.As(err, &e) && e.Code == wire.CodeInUse && e.Details == nil {
				hinted := *e
				hinted.Message = strings.TrimSuffix(e.Message, ".") + ". To remove the connection anyway and leave everything there as it is, use: " + a.command("connections", "rm", "--force", id)
				return &hinted
			}
			return err
		},
	}
	rm.Flags().BoolVar(&force, "force", false, "also if an unfinished copy or something in the trash stays on the server")
	c.AddCommand(
		a.connectionsListCommand(),
		a.connectionsAddCommand(),
		a.connectionsChangeCommand(),
		a.connectionsCopyCommand(),
		a.connectionsSignInCommand(),
		&cobra.Command{
			Use:   "check ID",
			Short: "Contact the server and read the first folder",
			Args:  usage(cobra.ExactArgs(1)),
			RunE: func(cmd *cobra.Command, args []string) error {
				id, err := a.idOf(cmd.Context(), args[0])
				if err != nil {
					return err
				}
				return a.checkConnection(cmd.Context(), id)
			},
		},
		rm)
	return c
}

// sayNeededBy names the connections that lead through one that cannot be removed for that.
func (a *app) sayNeededBy(ctx context.Context, ids []string) {
	var all []wire.Connection
	_, _ = a.call(ctx, http.MethodGet, "/v1/connections", nil, &all) // the ids have to do then
	byID := map[string]wire.Connection{}
	for _, c := range all {
		byID[c.ID] = c
	}
	length := func(id string) (n int) {
		for ; id != "" && n < len(all); n++ {
			id = byID[id].Options[jumpOption].Value
		}
		return n
	}
	// One of them can lead through another one.
	ids = slices.SortedStableFunc(slices.Values(ids), func(x, y string) int { return length(y) - length(x) })
	if len(ids) == 1 {
		say(a.errOut, "This connection leads through it. Remove it first:\n")
	} else {
		say(a.errOut, "These connections lead through it. Remove them first, in this order:\n")
	}
	for _, id := range ids {
		say(a.errOut, "  %s: %s\n", cmp.Or(byID[id].Label, id), a.command("connections", "rm", id))
	}
}

func (a *app) checkConnection(ctx context.Context, id string) error {
	a.about = id
	var c wire.Check
	err := a.withTrust(ctx, func() error {
		return a.show(ctx, http.MethodPost, connectionPath(id, "/check"), nil, &c)
	})
	if err != nil {
		return err
	}
	// Not an error: FTP servers and web pages never give a list that is surely complete.
	a.warn(c.Warnings)
	a.done("The connection works.")
	if !a.json {
		a.sayHowThingsAreDeleted(c)
	}
	return nil
}

func (a *app) connectionsAddCommand() *cobra.Command {
	var n wire.NewDraft
	var options []string
	var flags setupFlags
	c := &cobra.Command{
		Use:   "add TYPE|ADDRESS --label NAME",
		Short: "Add a connection, and sign in if the service needs that",
		Long: `Add a connection. "filebridge providers TYPE" shows the options of a provider.

In place of the type and its options you can give an address, such as sftp://anna@nas.example/srv/photos.
Then the connection begins at the top of the server and shows that folder first. With /~/ or without a
folder it begins in the home folder there, with https:// and davs:// at the address itself, and with
s3:// in the bucket. Without --label it gets the name of the server. filebridge knows sftp://, ftps://,
ftpes://, ftp://, davs://, https://, smb:// and s3://. Without that, anna@nas.example means SSH, and the
home folder there.

Passwords and other secrets are never given as arguments, because other users of this
computer can read those. Name them with --secret: the program asks for each value on the
terminal, or reads one line for each, in the same order, from standard input.

Services such as OneDrive and Dropbox open their page in your browser, where you sign in. If the
browser is on another computer, open the address there that is shown. At the end, that browser
says that it cannot open a page. Copy the address of this page and paste it here. Then some
services ask questions, for example which drive you mean. Nothing is saved before the last answer,
and Ctrl+C gives everything up.

If you can reach a server only through another SSH server, as with ProxyJump in SSH, add that other one
first: with the type ssh if it only leads to others, or with sftp if you want its files too. Then
name its ID: -o jump=ID. filebridge signs in there and goes on to your server from there.

Google Drive and Google Photos need a client ID of your own. The README says how to get one.

Without a terminal and with --json, nobody is asked. Then --answer NAME=VALUE answers the question
NAME, and --secret NAME does it with a line from standard input. These lines come after those for
options, in the order in which the service asks. If an answer is missing, the command shows the
question and ends with exit code 1. An address that you paste also comes from standard input. With
--json, each question and each sign-in is printed as the engine describes it, and the new
connection at the end.

Adding a connection does not test it; "filebridge connections check" does.`,
		Example: `  filebridge connections add sftp --label NAS -o host=nas.example -o user=me --secret pass
  filebridge connections add sftp://me@nas.example/srv/photos --secret pass
  filebridge connections add ssh --label Gate -o host=gate.example -o user=me -o key_file=~/.ssh/id_ed25519
  filebridge connections add sftp --label Inner -o host=inner -o user=me --secret pass -o jump=c_abcdefghijkl
  filebridge connections add dropbox --label Dropbox
  filebridge connections add drive --label Drive -o client_id=ID --secret client_secret
  filebridge connections add onedrive --label Work --no-browser --answer config_type=onedrive`,
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if n.Type = args[0]; looksLikeAddress(n.Type) {
				if n.Root != "" {
					return usageError{errors.New("the address says already where the connection begins; leave --root out, or give the type and its options in place of the address")}
				}
				more, err := a.fromAddress(cmd.Context(), args[0], &n)
				if err != nil {
					return err
				}
				options = append(more, options...)
			}
			return a.addConnection(cmd.Context(), n, options, flags)
		},
	}
	c.Flags().StringVar(&n.Label, "label", "", "the `name` shown to people (required without an address)")
	c.Flags().StringVar(&n.Root, "root", "", "the `path` to start from (default: the provider's own)")
	c.Flags().BoolVar(&n.MakePublic, "make-public", false, makePublicHelp)
	// Not a StringSlice, which would split values at commas.
	c.Flags().StringArrayVarP(&options, "option", "o", nil, "set an option, as `name=value`; can be repeated")
	flags.add(c)
	return c
}

// keyPassphrase is the option for the passphrase of a key file. The SSH agent can take its place.
const keyPassphrase = "key_file_pass"

func isAboutClientID(err error) bool {
	e, ok := errors.AsType[*wire.Error](err)
	return ok && e.Details != nil && e.Details.Field == "client_id"
}

// usesBrowser reports whether people sign in to a provider on a page in the browser.
func usesBrowser(typ string) bool {
	given, _ := policy.SignInOf(typ)
	return given.Browser
}

// signInOf returns what a new sign-in gives a connection. ok is false if its provider asks nothing with these options.
func signInOf(c wire.Connection) (given policy.SignIn, ok bool) {
	options := make(map[string]string, len(c.Options))
	for name, value := range c.Options {
		if options[name] = value.Value; value.Set {
			options[name] = "a secret"
		}
	}
	if on, _ := strconv.ParseBool(options["2fa"]); c.Type == "seafile" && !on {
		return given, false
	}
	given, ok = policy.SignInOf(c.Type)
	return given, ok && !policy.SignsInOtherwise(options)
}

// connection returns a connection with the options that its type can have.
func (a *app) connection(ctx context.Context, id string) (c wire.Connection, form wire.Provider, err error) {
	if _, err = a.call(ctx, http.MethodGet, connectionPath(id, ""), nil, &c); err == nil {
		form, err = a.provider(ctx, c.Type)
	}
	return c, form, err
}

// renewal has the commands that repair what a connection signs in with. One that cannot help it is "".
type renewal struct{ signIn, password string }

func (a *app) renewalOf(c wire.Connection, form wire.Provider) (r renewal) {
	_, canSignIn := signInOf(c)
	if canSignIn {
		r.signIn = a.command("connections", "sign-in", c.ID)
	}
	if c.Type == "sugarsync" { // it keeps no password, and its other secrets are for people who write programs
		return r
	}
	// What is advanced comes from the provider itself, but for one, and where there is nothing else, such as the headers of http.
	var saved, advanced []string // names of secrets that the connection has
	first := ""
	isProgram, _ := strconv.ParseBool(c.Options["client_credentials"].Value) // its client secret is its password
	given, _ := policy.SignInOf(c.Type)                                      // nobody can enter what a sign-in gives
	for _, f := range form.Fields {
		if f.Class != string(policy.Secret) || f.Name == given.Option || f.Name == "client_secret" && usesBrowser(c.Type) && !isProgram {
			continue
		}
		into := &saved
		if f.Advanced && f.Name != "service_account_credentials" {
			into = &advanced
		} else {
			first = cmp.Or(first, f.Name)
		}
		if c.Options[f.Name].Set && !slices.Contains(*into, f.Name) { // a name can be there several times
			*into = append(*into, f.Name)
		}
	}
	switch {
	case len(saved) > 0:
	case !canSignIn && first == "":
		saved = advanced
	case !canSignIn && !usesBrowser(c.Type): // where that is in the browser, a connection without it has a file or needs nothing
		saved = []string{first}
	}
	if len(saved) > 0 {
		args := []string{"connections", "change", c.ID}
		for _, name := range saved {
			args = append(args, "--secret", name)
		}
		r.password = a.command(args...)
	}
	return r
}

func (a *app) provider(ctx context.Context, typ string) (form wire.Provider, err error) {
	_, err = a.call(ctx, http.MethodGet, providerPath(typ), nil, &form)
	return form, err
}

func parseOptions(options []string) (map[string]string, error) {
	values := make(map[string]string, len(options))
	for _, option := range options {
		name, value, ok := strings.Cut(option, "=")
		if !ok || name == "" {
			// The text is not repeated, because it could be a secret in the wrong place.
			return nil, usageError{errors.New("-o needs name=value")}
		}
		if _, ok := values[name]; ok {
			return nil, usageError{fmt.Errorf("the option %s is given twice", name)}
		}
		values[name] = value
	}
	return values, nil
}

// readOptions returns the options that -o and --secret give. Of --secret, only the names of questions stay in the flags: their
// answers are read when the provider asks. All other names go to the engine, which knows whether they are wrong.
func (a *app) readOptions(ctx context.Context, form wire.Provider, options []string, flags *setupFlags) (map[string]string, error) {
	values, err := parseOptions(options)
	if err != nil {
		return nil, err
	}
	var names, questions []string
	for _, name := range flags.secrets {
		isOption := slices.ContainsFunc(form.Fields, func(f wire.Field) bool { return f.Name == name })
		if !isOption && strings.HasPrefix(name, questionPrefix) {
			questions = append(questions, name)
		} else {
			names = append(names, name)
		}
	}
	flags.secrets = questions
	for _, f := range form.Fields {
		if value, ok := values[f.Name]; ok && isSecret(f, value) {
			return nil, usageError{fmt.Errorf("the value of %s is secret and must not be an argument; use --secret %s", f.Name, f.Name)}
		}
	}
	return values, a.askSecrets(ctx, values, names)
}

// askSecrets asks for options that are secret, and adds them to the values of the others.
func (a *app) askSecrets(ctx context.Context, values map[string]string, secrets []string) error {
	for _, name := range secrets {
		if _, ok := values[name]; ok {
			return usageError{fmt.Errorf("the option %s is given twice", name)}
		}
		ask := a.askSecret
		if name == keyPassphrase { // the key can have none, or none any more
			ask = a.readSecret
		}
		value, err := ask(ctx, name)
		if errors.Is(err, io.EOF) {
			err = fmt.Errorf("no value for %s on standard input", name)
		}
		if err != nil {
			return err
		}
		values[name] = value
	}
	return nil
}

func (a *app) addConnection(ctx context.Context, n wire.NewDraft, options []string, flags setupFlags) error {
	if n.Label == "" {
		return usageError{errors.New("--label is missing")}
	}
	// For the engine, this is a direct connection. But a script can have an empty variable there, and in the network of this
	// computer another server can have the same address.
	if slices.Contains(options, jumpOption+"=") {
		return usageError{fmt.Errorf("%s needs the ID of a connection; leave the option out to connect directly", jumpOption)}
	}
	// Ask only when the rest is right.
	if _, err := parseAnswers(flags.answers); err != nil {
		return err
	}
	form, err := a.provider(ctx, n.Type)
	if err != nil {
		return a.suggestType(ctx, n.Type, err)
	}
	if n.Options, err = a.readOptions(ctx, form, options, &flags); err != nil {
		return err
	}
	created, err := a.setUp(ctx, n, flags)
	if err != nil || a.json {
		return err
	}
	say(a.out, "Added %s (%s). Test it with: %s\n", created.ID, created.Label, a.command("connections", "check", created.ID))
	if n.Type == onlyAWay {
		say(a.out, "Reach other servers through it with: %s\n", a.command("connections", "add", "sftp", "--label", "NAME", "-o", "host=SERVER", "-o", jumpOption+"="+created.ID))
	}
	return nil
}

func isSecret(f wire.Field, value string) bool {
	switch policy.Class(f.Class) {
	case policy.Secret:
		return true
	case policy.URL:
		_, password := policy.SplitURL(value)
		return password != ""
	default:
		return false
	}
}
