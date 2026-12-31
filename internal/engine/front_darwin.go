package engine

import (
	"log/slog"
	"os"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/volume/nfsfront"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// newFront returns what shows volumes on this system.
func newFront(logger *slog.Logger) volume.Front { return nfsfront.New(logger) }

// Guard is the second process of an engine whose folders programs can save in. line is what the engine has given it.
func Guard(line *os.File, logger *slog.Logger) error { return nfsfront.Guard(line, logger) }

// nameShown is how programs see a name of a server. Those of macOS ask for a letter with an accent in either form, whatever a list has shown. So all names have
// one form there, and the front turns each question into the same one.
func nameShown(name string) string { return nfsfront.Shown(rcl.NameToDisk(name)) }

// asPrograms returns the names by which programs find the entries of a folder in a volume, for those that have another one at the server. Here none has.
func asPrograms([]wire.Entry) map[string]string { return nil }

// isKept reports whether a name stays on this computer, whatever programs write there.
func isKept(name string) bool { return nfsfront.IsKept(name) }
