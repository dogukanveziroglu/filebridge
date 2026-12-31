//go:build !windows

package rcl

import (
	"os"
	"time"
)

// takeAccess is only for Windows. Elsewhere, a new file that replaces another one is private until it has its permissions, see TakeRights.
func takeAccess(made *os.File, _ string) (*os.File, error) { return made, nil }

// isWiderThan is only for Windows too: putOnDisk compares the permissions of Unix itself.
func isWiderThan(_, _ string) (bool, error) { return false, nil }

// finishNew and hasTime are only for Windows too. Elsewhere, whoever owns a file can always do that later.
func finishNew(*os.File, *time.Time) error { return nil }

func hasTime(os.FileInfo, time.Time) bool { return false }
