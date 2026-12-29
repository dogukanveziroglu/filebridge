package main

import (
	"errors"
	"net/http"
	"strings"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (a *app) mkdirCommand() *cobra.Command {
	var parents bool
	c := &cobra.Command{
		Use:   "mkdir PATH...",
		Short: "Make folders",
		Long: `Make folders. Paths are written as for "filebridge cp". The folder above each one must exist,
and the name must be free, or the exit code is 1. The folders after that are made all the same.

In an S3 bucket, a folder is only the beginning of names, so the one above it need not exist. A folder
goes there with the last thing in it, except for one that was made with this command.`,
		Example: `  filebridge mkdir c_abcdefghijkl:backup
  filebridge mkdir -p c_abcdefghijkl:backup/2026/december`,
		Args: usage(cobra.MinimumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			places := make([]wire.Location, len(args))
			for i, arg := range args {
				// Here a slash at the end means nothing, but the engine would refuse it.
				if _, path, found := cutConnection(arg); found && strings.Trim(path, "/") != "" {
					arg = strings.TrimRight(arg, "/")
				}
				var err error
				if places[i], err = parsePlace(arg); err != nil {
					return err
				}
			}
			ctx := cmd.Context()
			failed := 0
			for _, at := range places {
				a.about = at.Connection
				n := wire.NewFolder{Path: at.Path, Parents: parents}
				err := a.withTrust(ctx, func() error {
					return a.show(ctx, http.MethodPost, connectionPath(at.Connection, "/folders"), n, nil)
				})
				if err == nil {
					continue
				}
				if len(places) == 1 || ctx.Err() != nil {
					return err
				}
				failed++
				if e, ok := errors.AsType[*wire.Error](err); ok && !a.json {
					err = &wire.Error{Code: e.Code, Message: printPlace(at) + ": " + e.Message, Details: e.Details}
				}
				a.report(ctx, err)
			}
			if failed > 0 {
				return errors.New("not every folder was made")
			}
			return nil
		},
	}
	c.Flags().BoolVarP(&parents, "parents", "p", false, "make the folders above as well, and accept a folder that exists")
	return c
}
