package main

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (a *app) notifyCommand() *cobra.Command {
	var names, without bool
	c := &cobra.Command{
		Use:   "notify [all | needs | off]",
		Short: "Show or change what the icon tells with notifications",
		Long: `Show or change what the icon of filebridge tells with notifications while nobody looks at the screens.

  all     what needs you, what is done if it took longer than a minute, and when a mounted folder is away
          for more than five minutes or is back; this is so at first
  needs   only what needs you, such as a sign-in, or files that could not be sent
  off     nothing; the icon still shows an exclamation mark if something needs you

They come from the icon, so there are none without it: see "filebridge tray". They never have the name of a
file or a folder. Those of connections and jobs are only in them with --names, because everybody who sees
the screen can read them, on some desktops also while it is locked. The end of a comparison that a script
has begun is not told.`,
		Example: `  filebridge notify
  filebridge notify needs
  filebridge notify all --names`,
		ValidArgs: []string{"all", "needs", "off"},
		Args:      usage(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if names && without {
				return usageError{errors.New("--names and --without-names do not go together")}
			}
			var is wire.Notices
			if len(args) == 0 && !names && !without {
				if err := a.show(cmd.Context(), http.MethodGet, "/v1/notices", nil, &is); err != nil || a.json {
					return err
				}
				return a.sayNotices(is)
			}
			if _, err := a.call(cmd.Context(), http.MethodGet, "/v1/notices", nil, &is); err != nil {
				return err
			}
			to := wire.NewNotices{Show: is.Show, Names: names || is.Names && !without}
			if len(args) == 1 {
				switch to.Show = wire.NoticeLevel(args[0]); to.Show {
				case wire.NoticesAll, wire.NoticesNeeds, wire.NoticesOff:
				default:
					return usageError{fmt.Errorf("%s is none of all, needs and off", shown(args[0]))}
				}
			}
			if err := a.show(cmd.Context(), http.MethodPut, "/v1/notices", to, &is); err != nil || a.json {
				return err
			}
			return a.sayNotices(is)
		},
	}
	c.Flags().BoolVar(&names, "names", false, "with the names of connections and jobs")
	c.Flags().BoolVar(&without, "without-names", false, "without any name, as at first")
	return c
}

func (a *app) sayNotices(is wire.Notices) error {
	text := map[wire.NoticeLevel]string{wire.NoticesAll: "everything", wire.NoticesNeeds: "only what needs you", wire.NoticesOff: "nothing"}[is.Show]
	with := "without names"
	if is.Names {
		with = "with the names of connections and jobs"
	}
	if is.Show == wire.NoticesOff {
		say(a.out, "The icon tells nothing with notifications.\n")
	} else {
		say(a.out, "The icon tells %s, %s.\n", text, with)
	}
	if is.Problem != "" {
		say(a.out, "This computer shows none: %s\n", is.Problem)
	}
	return nil
}
