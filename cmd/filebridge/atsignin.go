package main

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/autostart"
	"github.com/dogukanveziroglu/filebridge/internal/client"
	"github.com/dogukanveziroglu/filebridge/internal/engine"
	"github.com/dogukanveziroglu/filebridge/internal/home"
)

func (a *app) engineAtSignInCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "at-sign-in [on|off|status]",
		Short: "Start the engine whenever you sign in to this computer, or no more",
		Long: `Start the engine whenever you sign in to this computer, or no more. It is only about you, needs
no administrator, and starts or ends nothing now. Folders that you have mounted with
--at-start come back with the engine.

It starts the program where it is now. If you move the program, switch this on again. Before
you delete it, switch this off.`,
		Example: `  filebridge engine at-sign-in on
  filebridge engine at-sign-in`,
		ValidArgs: []string{"on", "off", "status"},
		Args:      usage(cobra.MatchAll(cobra.MaximumNArgs(1), cobra.OnlyValidArgs)),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, dirs, err := a.thisEngine()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			before, err := autostart.Look(ctx, e)
			if err != nil {
				return err
			}
			switch {
			case len(args) == 0 || args[0] == "status":
				return a.sayAtSignIn(ctx, before, dirs, "")
			case args[0] == "on":
				// Now, because an engine at the sign-in makes none. If it was on already, they have been there and their disk is away: an
				// empty home in its place would be the one of the next engine, and the disk would hide that later.
				if !before.On {
					if err := dirs.Create(); err != nil {
						return err
					}
				}
				if err := autostart.On(ctx, e); err != nil {
					return err
				}
			default:
				if err := autostart.Off(ctx, e); err != nil {
					return err
				}
			}
			now, err := autostart.Look(ctx, e)
			if err != nil {
				return err
			}
			return a.sayAtSignIn(ctx, now, dirs, before.Program)
		},
	}
}

// sayAtSignIn shows what happens at the next sign-in. replaced is the program that was started before, if it was another one.
func (a *app) sayAtSignIn(ctx context.Context, s autostart.State, dirs home.Dirs, replaced string) error {
	if a.json {
		return json.NewEncoder(a.out).Encode(engine.AtSignIn(s))
	}
	_, _, err := client.Find(ctx, dirs)
	isRunning := !errors.Is(err, home.ErrNoEngine)
	if !s.On {
		say(a.out, "The engine does not start when you sign in.\n")
		if s.Problem != "" {
			say(a.errOut, "NOTICE: %s\n", s.Problem)
		}
		return nil
	}
	say(a.out, "The engine starts when you sign in.\n")
	say(a.out, "This is written in: %s\n", s.File)
	if replaced != "" && s.Program == "" {
		say(a.out, "Before, that was another program: %s\n", replaced)
	}
	if s.Problem != "" {
		say(a.errOut, "NOTICE: %s\n", s.Problem)
	}
	if missing := missingFolder(dirs); missing != "" {
		say(a.errOut, "NOTICE: The folder %s is not there. At the sign-in, the engine waits for it.\n", missing)
	}
	for _, note := range s.Notes {
		say(a.errOut, "NOTICE: %s\n", note)
	}
	if !isRunning {
		if why := autostart.ReadAttempts(dirs.State).Problem; why != "" {
			say(a.errOut, "NOTICE: The last start in the background has failed: %s\n", why)
		}
		say(a.errOut, "No engine runs now. Start it with: %s\n", a.command("engine", "start"))
	}
	return nil
}
