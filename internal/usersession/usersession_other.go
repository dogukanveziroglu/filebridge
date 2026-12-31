//go:build !linux

// Package usersession finds what belongs to the session of the user on Linux. The other systems keep it at places that everybody knows.
package usersession

// Folder returns the runtime folder of the user, which only Linux has.
func Folder() string { return "" }
