//go:build !linux && !darwin

package rcl

// mountIn returns nothing: nobody has looked at how this system says it.
func mountIn(string) (string, error) { return "", nil }
