// Command filebridge is the engine and its command line client.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	// Cleans the environment before rclone is initialised.
	_ "github.com/dogukanveziroglu/filebridge/internal/rcenv"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	// Only the first signal asks for an orderly end. A second one ends a program that
	// hangs.
	context.AfterFunc(ctx, stop)
	os.Exit(run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
