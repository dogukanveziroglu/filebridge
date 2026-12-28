//go:build !linux && !darwin

package main

import "errors"

// takeLongLines leaves the terminal as it is: Windows passes on lines that are long enough, and shows them itself.
func takeLongLines(int) (restore func(), err error) { return nil, errors.ErrUnsupported }

func waitForInput(int) {}
