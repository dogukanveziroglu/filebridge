//go:build !linux && !darwin && !windows

package spool

// free does not know it here. No volume can be written to on these systems.
func free(string) (int64, error) { return mostFree, nil }
