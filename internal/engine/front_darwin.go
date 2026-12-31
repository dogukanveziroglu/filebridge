package engine

import (
	"log/slog"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/volume/nfsfront"
)

// newFront returns what shows volumes on this system.
func newFront(logger *slog.Logger) volume.Front { return nfsfront.New(logger) }

// nameShown is how programs see a name of a server. Those of macOS ask for a letter with an accent in either form, whatever a list has shown. So all names have
// one form there, and the front turns each question into the same one.
func nameShown(name string) string { return nfsfront.Shown(rcl.PathToDisk(name)) }
