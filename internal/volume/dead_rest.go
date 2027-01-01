//go:build !darwin

package volume

// Linux says all of this in /proc, see processesAt. On other systems nothing is mounted.

func bootOfSystem() string      { return "" }
func startInSystem(int) string  { return "" }
func isEndingInSystem(int) bool { return false }
