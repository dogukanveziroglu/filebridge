//go:build !linux && !darwin

package main

// takeLongLines does nothing: Windows passes on lines that are long enough.
func takeLongLines(int) (restore func(), err error) { return func() {}, nil }
