//go:build !unix

package main

// neverPause does nothing, because no key stops a program here.
func neverPause(func()) {}
