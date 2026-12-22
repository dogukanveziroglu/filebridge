package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (a *app) connectionsCommand() *cobra.Command {
	list := func(cmd *cobra.Command, _ []string) error { return a.listConnections(cmd.Context()) }
	c := &cobra.Command{
		Use:   "connections",
		Short: "List, add, check and remove connections",
		Args:  usage(cobra.NoArgs),
		RunE:  list,
	}
	c.AddCommand(
		&cobra.Command{Use: "list", Short: "List all connections", Args: usage(cobra.NoArgs), RunE: list},
		a.connectionsAddCommand(),
		&cobra.Command{
			Use:   "check ID",
			Short: "Contact the server and read the first folder",
			Args:  usage(cobra.ExactArgs(1)),
			RunE:  func(cmd *cobra.Command, args []string) error { return a.checkConnection(cmd.Context(), args[0]) },
		},
		&cobra.Command{
			Use:   "rm ID",
			Short: "Remove a connection; files on the server are not touched",
			Args:  usage(cobra.ExactArgs(1)),
			RunE: func(cmd *cobra.Command, args []string) error {
				err := a.show(cmd.Context(), http.MethodDelete, connectionPath(args[0], ""), nil, nil)
				if err == nil {
					a.done("Removed.")
				}
				return err
			},
		})
	return c
}

func (a *app) listConnections(ctx context.Context) error {
	var all []wire.Connection
	if err := a.show(ctx, http.MethodGet, "/v1/connections", nil, &all); err != nil || a.json {
		return err
	}
	w := tabwriter.NewWriter(a.out, 0, 0, 2, ' ', 0)
	say(w, "ID\tTYPE\tROOT\tLABEL\n")
	for _, c := range all {
		say(w, "%s\t%s\t%s\t%s\n", c.ID, c.Type, c.Root, c.Label)
	}
	return w.Flush()
}

func (a *app) checkConnection(ctx context.Context, id string) error {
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
	return nil
}

func (a *app) connectionsAddCommand() *cobra.Command {
	var n wire.NewConnection
	var options, secrets []string
	c := &cobra.Command{
		Use:   "add TYPE --label NAME",
		Short: "Add a connection",
		Long: `Add a connection. "filebridge providers TYPE" shows the options of a provider.

Passwords and other secrets are never given as arguments, because other users of this
computer can read those. Name them with --secret: the program asks for each value on the
terminal, or reads one line for each, in the same order, from standard input.

Adding a connection does not test it; "filebridge connections check" does. A few
providers sign in while they are added.`,
		Example: `  filebridge connections add sftp --label NAS -o host=nas.example -o user=me --secret pass`,
		Args:    usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			n.Type = args[0]
			return a.addConnection(cmd.Context(), n, options, secrets)
		},
	}
	c.Flags().StringVar(&n.Label, "label", "", "the `name` shown to people (required)")
	c.Flags().StringVar(&n.Root, "root", "", "the `path` to start from (default: the provider's own)")
	// Not a StringSlice, which would split values at commas.
	c.Flags().StringArrayVarP(&options, "option", "o", nil, "set an option, as `name=value`; can be repeated")
	c.Flags().StringArrayVar(&secrets, "secret", nil, "ask for the value of the option `name`; can be repeated")
	return c
}

func (a *app) addConnection(ctx context.Context, n wire.NewConnection, options, secrets []string) error {
	if n.Label == "" {
		return usageError{errors.New("--label is missing")}
	}
	n.Options = make(map[string]string, len(options)+len(secrets))
	for _, option := range options {
		name, value, ok := strings.Cut(option, "=")
		if !ok || name == "" {
			// The text is not repeated, because it could be a secret in the wrong place.
			return usageError{errors.New("-o needs name=value")}
		}
		if _, ok := n.Options[name]; ok {
			return usageError{fmt.Errorf("the option %s is given twice", name)}
		}
		n.Options[name] = value
	}

	// Ask only when the rest is right.
	var form wire.Provider
	if _, err := a.call(ctx, http.MethodGet, providerPath(n.Type), nil, &form); err != nil {
		return err
	}
	for _, f := range form.Fields {
		if value, ok := n.Options[f.Name]; ok && isSecret(f, value) {
			return usageError{fmt.Errorf("the value of %s is secret and must not be an argument; use --secret %s", f.Name, f.Name)}
		}
	}
	for _, name := range secrets {
		if _, ok := n.Options[name]; ok {
			return usageError{fmt.Errorf("the option %s is given twice", name)}
		}
		value, err := a.askSecret(ctx, name)
		if err != nil {
			return err
		}
		n.Options[name] = value
	}

	var created wire.Connection
	if err := a.show(ctx, http.MethodPost, "/v1/connections", n, &created); err != nil || a.json {
		return err
	}
	say(a.out, "Added %s (%s). Test it with: %s\n", created.ID, created.Label, a.command("connections", "check", created.ID))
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
