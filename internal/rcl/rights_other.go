//go:build !unix

package rcl

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"time"

	"github.com/rclone/rclone/lib/file"
)

// Here, nobody knows them.
func rightsOnDisk(string, fs.FileInfo) (*Rights, error) { return nil, nil }

func handleOf(*os.File) string { return "" }

func listWith(list []byte, _ fs.FileMode) []byte { return list }

func rightsOfOpened(*os.File) (*Rights, error) { return nil, nil }

func openOnDisk(context.Context, string, os.FileInfo, func(*os.File) error) (opened, error) {
	return nil, errors.ErrUnsupported
}

func openThing(context.Context, string) (changeable, error) { return nil, errors.ErrUnsupported }

// openToRead opens a file, and lets others rename it meanwhile.
func openToRead(ctx context.Context, name string, _ bool) (*os.File, os.FileInfo, error) {
	return openRegular(ctx, name, os.O_RDONLY, true)
}

func openRegular(_ context.Context, name string, mode int, _ bool) (*os.File, os.FileInfo, error) {
	f, err := file.OpenFile(name, mode, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := statOnDisk(f)
	if err != nil {
		return nil, nil, errors.Join(err, f.Close())
	}
	return f, info, nil
}

func setTimeOnDisk(file *os.File, t time.Time) error { return os.Chtimes(file.Name(), t, t) }

func setTimeOfName(name string, t time.Time) error { return os.Chtimes(name, t, t) }
