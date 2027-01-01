package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (a *app) providersCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "providers [TYPE]",
		Short: "List the storage providers, or the options of one",
		Args:  usage(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				return a.showProvider(cmd, args[0])
			}
			var all []wire.ProviderSummary
			if err := a.show(cmd.Context(), http.MethodGet, "/v1/providers", nil, &all); err != nil || a.json {
				return err
			}
			w := tabwriter.NewWriter(a.out, 0, 0, 2, ' ', 0)
			for _, p := range all {
				say(w, "%s\t%s\n", p.Type, p.Title)
			}
			return w.Flush()
		},
	}
}

func providerPath(typ string) string { return "/v1/providers/" + url.PathEscape(typ) }

func (a *app) showProvider(cmd *cobra.Command, typ string) error {
	var p wire.Provider
	if err := a.show(cmd.Context(), http.MethodGet, providerPath(typ), nil, &p); err != nil || a.json {
		return a.suggestType(cmd.Context(), typ, err)
	}
	say(a.out, "%s: %s\n", p.Type, p.Title)
	switch {
	case p.Type == encrypted, p.Type == policy.Vault:
		say(a.out, "It is built on a folder of another connection. Make or open one with: %s\n", a.command("encrypt", "ID:PATH"))
	case p.BuildsOn != nil && p.BuildsOn.Named:
		say(a.out, "It is built on folders of other connections, each with a name: --on NAME=ID:PATH\n")
	case p.BuildsOn != nil:
		say(a.out, "It is built on a folder of another connection: --on ID:PATH\n")
	}
	for _, f := range p.Fields {
		notes := []string{string(f.Kind)}
		if f.Class != string(policy.Plain) {
			notes = append(notes, f.Class)
		}
		if f.Required {
			notes = append(notes, "required")
		}
		if f.Advanced {
			notes = append(notes, "advanced")
		}
		if f.Provider != "" {
			notes = append(notes, "only for "+f.Provider)
		}
		if len(f.Accepts) > 0 {
			notes = append(notes, "of type "+strings.Join(f.Accepts, " or "))
		}
		if f.Default != "" {
			notes = append(notes, "default "+f.Default)
		}
		say(a.out, "\n%s (%s)\n", f.Name, strings.Join(notes, ", "))
		sayLines(a.out, "    ", f.Help)
		for _, c := range f.Choices {
			first, _, _ := strings.Cut(c.Help, "\n")
			say(a.out, "      %s  %s\n", c.Value, first)
		}
	}
	return nil
}

// suggestType adds to the error about an unknown type which one the user can have meant. People write the name of the service.
func (a *app) suggestType(ctx context.Context, typ string, err error) error {
	e, ok := errors.AsType[*wire.Error](err)
	var all []wire.ProviderSummary
	if !ok || e.Code != wire.CodeNotFound || a.json {
		return err
	}
	if _, listErr := a.call(ctx, http.MethodGet, "/v1/providers", nil, &all); listErr != nil {
		return err
	}
	plain := func(text string) string {
		return strings.NewReplacer(" ", "", "-", "", ".", "", "_", "").Replace(strings.ToLower(text))
	}
	wanted := plain(typ)
	var same, similar []string
	for _, p := range all {
		text := fmt.Sprintf("%s (%s)", quote(p.Type), p.Title)
		if plain(p.Type) == wanted || plain(p.Title) == wanted {
			same = append(same, text)
		} else if len(wanted) > 2 && strings.Contains(plain(p.Title), wanted) {
			similar = append(similar, text)
		}
	}
	if len(same) == 0 {
		same = similar
	}
	hinted := *e
	if len(same) > 0 {
		hinted.Message += ". Did you mean " + strings.Join(same, " or ") + "?"
	} else {
		hinted.Message += ". See all types with: " + a.command("providers")
	}
	return &hinted
}
