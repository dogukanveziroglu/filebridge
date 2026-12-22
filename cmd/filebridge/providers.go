package main

import (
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
		return err
	}
	say(a.out, "%s: %s\n", p.Type, p.Title)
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
		if f.Default != "" {
			notes = append(notes, "default "+f.Default)
		}
		say(a.out, "\n%s (%s)\n", f.Name, strings.Join(notes, ", "))
		for line := range strings.Lines(f.Help) {
			// Escaped tabs would be shown as codes.
			say(a.out, "    %s\n", strings.ReplaceAll(strings.TrimRight(line, "\t\r\n"), "\t", "    "))
		}
		for _, c := range f.Choices {
			first, _, _ := strings.Cut(c.Help, "\n")
			say(a.out, "      %s  %s\n", c.Value, first)
		}
	}
	return nil
}
