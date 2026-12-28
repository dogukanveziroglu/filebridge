//go:build unix && !linux

package rcl

import (
	"errors"
	"os"
)

// A Mac has access lists of another kind, which need calls that golang.org/x/sys does not have.

func handleOf(*os.File) string { return "" }

func accessList(string) ([]byte, error)     { return nil, nil }
func accessListOf(*os.File) ([]byte, error) { return nil, nil }
func setAccessList(*os.File, []byte) error  { return errors.ErrUnsupported }
