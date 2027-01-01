//go:build !darwin && !windows

package engine

import (
	"log/slog"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/volume/fusefront"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// newFront returns what shows volumes on this system.
func newFront(logger *slog.Logger) volume.Front { return fusefront.New(logger) }

// nameShown is how programs see a name of a server.
func nameShown(name string) string { return rcl.NameToDisk(name) }

// asPrograms returns the names by which programs find the entries of a folder in a volume, for those that have another one at the server. Here none has.
func asPrograms([]wire.Entry) map[string]string { return nil }
