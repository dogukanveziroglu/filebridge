//go:build !linux && !darwin && !windows

package rcl

// disksOf returns nothing: nobody has looked at how this system says it.
func disksOf(string) ([]Disk, error) { return nil, nil }
