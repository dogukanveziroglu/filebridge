// On Windows and on a Mac the system says which servers this computer trusts, also if another program has set SSL_CERT_FILE for itself. Go would
// ask the system for nothing then.
//
//go:debug x509sslcertoverrideplatform=0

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
	called = calledAs(os.Args[0])
	ctx := context.Background()
	// Sent when the terminal window is closed, also several times, so another one never ends
	// the program at once. A program that was started with nohup does not listen to it.
	if !signal.Ignored(syscall.SIGHUP) {
		ctx, _ = signal.NotifyContext(ctx, syscall.SIGHUP)
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	// Only the first of these signals asks for an orderly end. A second one ends a program
	// that hangs.
	context.AfterFunc(ctx, stop)
	os.Exit(run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
