//go:build !unix

package rcl

import (
	"errors"
	"io/fs"
)

// Here, nobody knows them.
func rightsOnDisk(string, fs.FileInfo) (*Rights, error) { return nil, nil }

func openOnDisk(string) (opened, error) { return nil, errors.ErrUnsupported }

func makePrivateOnDisk(string) (first, now fs.FileMode, err error) {
	return 0, 0, errors.ErrUnsupported
}
