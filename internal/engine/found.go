package engine

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/gofrs/flock"

	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// lookForRuntime is how often an engine looks whether clients can still find it. Tests change it.
var lookForRuntime = 5 * time.Second

// staysFound writes the runtime file again if it is gone. An engine that was started without systemd goes on after the session of its user, but the
// system deletes the runtime folder at that moment, and makes a new one at the next sign-in. Nobody could find this engine then, nor stop it, and its
// locks keep out every other one. It returns when ctx ends.
func staysFound(ctx context.Context, dirs home.Dirs, file wire.RuntimeFile, logger *slog.Logger) {
	path := filepath.Join(dirs.Runtime, runtimeLock)
	mine, _ := os.Stat(path) // Run has locked it
	var next *flock.Flock
	defer func() {
		if next != nil {
			_ = next.Unlock()
		}
	}()
	for pause(ctx, lookForRuntime); ctx.Err() == nil; pause(ctx, lookForRuntime) {
		if _, err := dirs.ReadRuntime(); !errors.Is(err, home.ErrNoEngine) {
			continue
		}
		if !isThere(dirs.Config) || !isThere(dirs.State) {
			continue // their disk is away, or they have another name now, and an empty folder in their place would be the home of the next engine
		}
		if dirs.CreateRuntime() != nil {
			continue // the user is not signed in
		}
		if now, err := os.Stat(path); err != nil || mine == nil || !os.SameFile(mine, now) { // the lock has gone with the folder
			l := flock.New(path, flock.SetPermissions(0o600))
			if isLocked, err := l.TryLock(); err != nil || !isLocked {
				_ = l.Close()
				continue // an engine with other settings has this folder now
			}
			next = l
			mine, _ = os.Stat(path)
		}
		if err := dirs.WriteRuntime(file); err != nil {
			logger.Warn("the runtime file is gone and cannot be written again, so nobody finds this engine", "error", err)
			continue
		}
		logger.Info("the runtime file was gone and is there again")
	}
}

func isThere(folder string) bool {
	info, err := os.Stat(folder)
	return err == nil && info.IsDir()
}
