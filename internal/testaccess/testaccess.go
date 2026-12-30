// Package testaccess closes files and folders for tests, on each system in its own way.
package testaccess

// Shut lets nobody put something into a folder or take something out of it, until Unshut.
func Shut(folder string) error { return shut(folder) }

// Unshut takes back what Shut has done. Otherwise nobody could delete the folder at the end of a test.
func Unshut(folder string) error { return unshut(folder) }
