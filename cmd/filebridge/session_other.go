//go:build !windows

package main

// endWithSession is only for Windows. Everywhere else, the end of a session is a signal.
func endWithSession(func(), <-chan struct{}) error { return nil }
