//go:build !darwin

package volume

import "strings"

// ofTheSystem are files that a system writes by itself into a folder that is empty for its user.
var ofTheSystem []string

// SamePlace reports whether two paths without links lead to one place.
func SamePlace(a, b string) bool { return a == b }

// sameName is SamePlace for the last names of two paths.
func sameName(a, b string) bool { return a == b }

// isWithin reports whether a path is a folder or something in it. Both must be without links.
func isWithin(path, folder string) bool {
	return strings.HasPrefix(path+"/", strings.TrimSuffix(folder, "/")+"/")
}

// notAllowed returns an error for a place that the system does not give to a user, as far as nobody finds that out by trying it.
func notAllowed(string, bool) error { return nil }
