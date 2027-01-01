package engine

import (
	"log/slog"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/volume/winfspfront"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// newFront returns what shows volumes on this system.
func newFront(logger *slog.Logger) volume.Front { return winfspfront.New(logger) }

// nameShown is how programs see a name of a server.
func nameShown(name string) string { return rcl.NameToDisk(name) }

// asPrograms returns the names by which programs find the entries of a folder in a volume, for those that have another one at the server. For Windows,
// two names that differ only in case are one, so programs see one of them with a number behind it, and its own name leads to the other one.
func asPrograms(entries []wire.Entry) map[string]string {
	again := winfspfront.Again(entries, nameShown)
	for own, name := range again {
		again[own] = rcl.NameFromDisk(name)
	}
	return again
}
