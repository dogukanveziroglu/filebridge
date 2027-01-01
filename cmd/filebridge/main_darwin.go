package main

import (
	"os"
	"runtime"
	"slices"

	"github.com/dogukanveziroglu/filebridge/internal/tray"
)

func isPackage(folder string) bool { return tray.IsPackage(folder) }

// The icon in the menu bar has to be shown by the first thread of the program, and only before main begins does everything run on that one. All other
// commands stay free of it.
func init() {
	if slices.Contains(os.Args[1:], "tray") {
		runtime.LockOSThread()
	}
}
