package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/address"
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
			for i, arg := range args {
				// Here a slash at the end means nothing, but the engine would refuse it.
				if _, path, found := cutConnection(arg); found && !address.HasScheme(arg) && strings.Trim(path, "/") != "" {
					args[i] = strings.TrimRight(arg, "/")
				}
			}
			return a.makeEach(cmd.Context(), args, "/folders", "not every folder was made", func(path string) any {
				return wire.NewFolder{Path: path, Parents: parents}
			})
		},
	}
	c.Flags().BoolVarP(&parents, "parents", "p", false, "make the folders above as well, and accept a folder that exists")
	return c
}

func (a *app) touchCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "touch PATH...",
		Short: "Make empty files",
		Long: `Make empty files. Paths are written as for "filebridge cp". The folder above each one must exist,
except in an object store such as S3, and the name must be free, or the exit code is 1. The files
after that are made all the same.

Unlike the command of the system, this one never changes a file that is there, not even its time.`,
		Example: `  filebridge touch c_abcdefghijkl:web/robots.txt`,
		Args:    usage(cobra.MinimumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			for _, arg := range args {
				if strings.HasSuffix(arg, "/") {
					return usageError{fmt.Errorf("%s ends with a slash, as only the name of a folder does; make a folder with: filebridge mkdir", shown(arg))}
				}
			}
			return a.makeEach(cmd.Context(), args, "/files", "not every file was made", func(path string) any {
				return wire.NewFile{Path: path}
			})
		},
	}
}

// makeEach asks the engine for something new at each place, also after one that has failed. route is the part of the address
// behind the connection, and body returns what to send for a path.
func (a *app) makeEach(ctx context.Context, args []string, route, notAll string, body func(path string) any) error {
	places := make([]wire.Location, len(args))
	for i, arg := range args {
		var err error
		if places[i], err = a.parsePlace(ctx, arg); err != nil {
			return err
		}
	}
	failed := 0
	for _, at := range places {
		a.about = at.Connection
		err := a.withTrust(ctx, func() error {
			return a.show(ctx, http.MethodPost, connectionPath(at.Connection, route), body(at.Path), nil)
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
		return errors.New(notAll)
	}
	return nil
}
