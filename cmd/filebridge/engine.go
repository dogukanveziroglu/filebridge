package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/autostart"
	"github.com/dogukanveziroglu/filebridge/internal/engine"
	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/vault"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// stopWait is longer than the engine needs even if every step of its stop runs into
// its time limit.
const stopWait = 70 * time.Second

func (a *app) engineCommand() *cobra.Command {
	return a.group(&cobra.Command{Use: "engine", Short: "Start or stop the engine, now or whenever you sign in"},
		a.engineStartCommand(), a.engineRunCommand(), a.engineStopCommand(), a.engineAtSignInCommand(), a.engineGuardCommand())
}

// engineGuardCommand is the second process of the engine on a Mac. Nobody starts it by hand, and it is a command so that the list of processes says what it is.
func (a *app) engineGuardCommand() *cobra.Command {
	return &cobra.Command{
		Use:    "guard",
		Short:  "Answer programs in the folders of an engine that has crashed (the engine starts this itself)",
		Hidden: true,
		Args:   usage(cobra.NoArgs),
		RunE: func(*cobra.Command, []string) error {
			// It ends with the engine. Whoever ends both by their name means the engine, and that needs this one until its folders have gone.
			signal.Ignore(os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
			line := os.NewFile(3, "the line to the engine")
			if info, err := line.Stat(); err != nil || info.Mode().Type() != fs.ModeSocket {
				return errors.New("only the engine can start this")
			}
			return engine.Guard(line, slog.New(slog.NewTextHandler(a.errOut, nil)))
		},
	}
}

func (a *app) engineRunCommand() *cobra.Command {
	var debug, unattended bool
	c := &cobra.Command{
		Use:   "run",
		Short: "Run the engine in this terminal until it is stopped",
		Args:  usage(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			self, dirs, err := a.thisEngine()
			if err != nil {
				return err
			}
			if err := dirs.UseTemp(); err != nil {
				return err
			}
			options := engine.Options{
				Dirs:        dirs,
				KeyFiles:    vault.File{},
				Vault:       vault.System(dirs.Config),
				InitCommand: a.commandAnywhere("init", "--key-file", "PATH"),
				Program:     engine.LookAtProgram(self.Program, a.commandAnywhere("engine", "stop"), a.commandAnywhere("engine", "start")),
				Self:        self,
				Debug:       debug,
			}
			ctx, stop := context.WithCancel(cmd.Context())
			ended := make(chan struct{})
			defer close(ended)
			defer stop()
			if err := endWithSession(stop, ended); err != nil {
				say(a.errOut, "Windows will end the engine at once when you sign out: %s\n", err)
			}
			if unattended {
				options.Vault = vault.Patient(options.Vault, vaultWait)
				return a.runUnattended(ctx, self, dirs, func(ready func()) error {
					options.Ready = func(wire.Engine) {
						ready()
						if runtime.GOOS == "darwin" { // on Linux, the desktop brings the icon, and on Windows, what has started this
							bringIconLater(self, autostart.Beside)
						}
					}
					return engine.Run(ctx, options)
				})
			}
			neverPause(func() {
				say(a.errOut, "The engine goes on, because programs that use a folder of it could not even be ended while it is stopped. Stop it with Ctrl+C or: %s\n",
					a.command("engine", "stop"))
			})
			options.Ready = func(info wire.Engine) {
				_ = autostart.ReadAttempts(dirs.State).Forget() // what they say is over
				say(a.errOut, "The engine is running (process %d). Stop it with Ctrl+C or: %s\n",
					info.PID, a.command("engine", "stop"))
				for _, w := range info.Warnings {
					say(a.errOut, "NOTICE: %s\n", w)
				}
			}
			return engine.Run(ctx, options)
		},
	}
	c.Flags().BoolVar(&debug, "debug", false, "log every request and what rclone does")
	unattendedOption(c, &unattended)
	return c
}

func (a *app) engineStopCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "stop",
		Short: "Stop the running engine and wait until it has ended",
		Args:  usage(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if _, err := a.engineDirs(cmd.Context()); err != nil {
				return err
			}
			here := a.onlyHere(cmd.Context(), nil) // afterwards, nobody can say it any more
			if err := a.stopEngine(cmd.Context()); err != nil {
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

// stopEngine ends the engine and waits until it has ended.
func (a *app) stopEngine(ctx context.Context) error {
	dirs, err := a.engineDirs(ctx)
	if err != nil {
		return err
	}
	before, err := dirs.ReadRuntime()
	if err != nil {
		return err
	}
	if err := a.show(ctx, http.MethodPost, "/v1/engine/stop", nil, nil); err != nil {
		return err
	}
	return waitForEnd(ctx, dirs, before)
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
