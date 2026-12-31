package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/engine"
	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/vault"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// stopWait is longer than the engine needs even if every step of its stop runs into
// its time limit.
const stopWait = 70 * time.Second

func (a *app) engineCommand() *cobra.Command {
	return a.group(&cobra.Command{Use: "engine", Short: "Run or stop the engine"},
		a.engineRunCommand(), a.engineStopCommand())
}

func (a *app) engineRunCommand() *cobra.Command {
	var debug bool
	c := &cobra.Command{
		Use:   "run",
		Short: "Run the engine in this terminal until it is stopped",
		Args:  usage(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			dirs, err := a.dirs()
			if err != nil {
				return err
			}
			if err := dirs.UseTemp(); err != nil {
				return err
			}
			neverPause(func() {
				say(a.errOut, "The engine goes on, because programs that use a folder of it could not even be ended while it is stopped. Stop it with Ctrl+C or: %s\n",
					a.command("engine", "stop"))
			})
			return engine.Run(cmd.Context(), engine.Options{
				Dirs:        dirs,
				KeyFiles:    vault.File{},
				Vault:       vault.System(dirs.Config),
				InitCommand: a.command("init", "--key-file", "PATH"),
				Debug:       debug,
				Ready: func(info wire.Engine) {
					say(a.errOut, "The engine is running (process %d). Stop it with Ctrl+C or: %s\n",
						info.PID, a.command("engine", "stop"))
					for _, w := range info.Warnings {
						say(a.errOut, "NOTICE: %s\n", w)
					}
				},
			})
		},
	}
	c.Flags().BoolVar(&debug, "debug", false, "log every request and what rclone does")
	return c
}

func (a *app) engineStopCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "stop",
		Short: "Stop the running engine and wait until it has ended",
		Args:  usage(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			dirs, err := a.dirs()
			if err != nil {
				return err
			}
			before, err := dirs.ReadRuntime()
			if err != nil {
				return err
			}
			here := a.onlyHere(cmd.Context(), nil) // afterwards, nobody can say it any more
			if err := a.show(cmd.Context(), http.MethodPost, "/v1/engine/stop", nil, nil); err != nil {
				return err
			}
			if err := waitForEnd(cmd.Context(), dirs, before); err != nil {
				return err
			}
			a.done("The engine has stopped.")
			if here != "" && !a.json {
				say(a.errOut, "NOTICE: %s\nWhat waits is sent after the next start of the engine.\n", here)
			}
			return nil
		},
	}
}

// waitForEnd waits until the runtime file is gone, which is the last thing an engine
// does, or belongs to the next engine.
func waitForEnd(ctx context.Context, dirs home.Dirs, before wire.RuntimeFile) error {
	limit := time.After(stopWait)
	for {
		now, err := dirs.ReadRuntime()
		if errors.Is(err, home.ErrNoEngine) || err == nil && now.Token != before.Token {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-limit:
			return fmt.Errorf("the engine (process %d) was asked to stop but is still running", before.PID)
		case <-time.After(20 * time.Millisecond):
		}
	}
}
