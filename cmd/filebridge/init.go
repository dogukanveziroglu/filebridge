package main

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/engine"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/vault"
)

func (a *app) initCommand() *cobra.Command {
	var keyFile string
	c := &cobra.Command{
		Use:   "init --key-file PATH",
		Short: "Create the store for connections, with its key in a file",
		Long: `Create the encrypted store for connections and passwords, with its key in a file.

This is for computers without a vault, such as servers. On a desktop you do not need it:
there, the engine creates the store when it starts and keeps the key in the vault of the
system. On Windows, that key is lost if an administrator resets your password or Windows is
installed anew. A key file is not.

The key file is not encrypted. It is created if it is missing, must be outside of the
folders of the engine, and only its owner may have access to it. The engine reads it at
every start. Without it, nobody can open the store, so keep a copy in a safe place.

The engine must not run.`,
		Example: `  filebridge init --key-file ~/filebridge.key`,
		Args:    usage(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if keyFile == "" {
				return usageError{errors.New("--key-file is missing")}
			}
			dirs, err := a.dirs()
			if err != nil {
				return err
			}
			path, err := filepath.Abs(keyFile)
			if err != nil {
				return err
			}
			err = engine.Init(cmd.Context(), dirs, vault.File{}, path)
			if errors.Is(err, engine.ErrAlreadyRunning) {
				return fmt.Errorf("the store can only be created while no engine runs: %w", err)
			}
			if err != nil {
				return err
			}
			a.done("The store is ready. Start the engine with: " + a.command("engine", "start"))
			a.done("Keep a copy of the key file in a safe place: without it, nobody can open the store.")
			say(a.errOut, "NOTICE: %s\n", store.KeyFileWarning(path))
			return nil
		},
	}
	c.Flags().StringVar(&keyFile, "key-file", "", "the `path` of the file with the key (required)")
	return c
}
