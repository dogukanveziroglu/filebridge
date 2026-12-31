//go:build !darwin

package engine

import (
	"log/slog"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/volume/fusefront"
)

// newFront returns what shows volumes on this system.
func newFront(logger *slog.Logger) volume.Front { return fusefront.New(logger) }

// nameShown is how programs see a name of a server.
func nameShown(name string) string { return rcl.PathToDisk(name) }
