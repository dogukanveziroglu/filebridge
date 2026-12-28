//go:build !linux

package spool

import (
	"errors"
	"math"
	"os"
	"time"
)

// free does not know it here. No volume can be written to on these systems.
func free(string) (int64, error) { return math.MaxInt64, nil }

func room(f *os.File) (int64, error) {
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

func own(*os.File) (int64, error) { return 0, errors.ErrUnsupported }

func setTime(f *os.File, at time.Time) error {
	if err := os.Chtimes(f.Name(), at, at); !isMissing(err) {
		return err
	}
	return nil // a file that has lost its name goes nowhere, so nobody asks for its time
}

func clone(f, from *os.File) error { return errors.ErrUnsupported }
