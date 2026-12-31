//go:build !darwin && !windows

package engine

import (
	"errors"
	"log/slog"
	"os"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/volume/fusefront"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// newFront returns what shows volumes on this system.
func newFront(logger *slog.Logger) volume.Front { return fusefront.New(logger) }

// Guard is only for a Mac: here the system itself says to programs that the engine has gone.
func Guard(*os.File, *slog.Logger) error { return errors.ErrUnsupported }

// nameShown is how programs see a name of a server.
func nameShown(name string) string { return rcl.NameToDisk(name) }

// asPrograms returns the names by which programs find the entries of a folder in a volume, for those that have another one at the server. Here none has.
func asPrograms([]wire.Entry) map[string]string { return nil }

// isKept reports whether a name stays on this computer, whatever programs write there.
func isKept(name string) bool { return fusefront.IsKept(name) }
