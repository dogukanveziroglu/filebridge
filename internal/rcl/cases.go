package rcl

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"slices"

	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/sftp"
)

// IgnoresCase reports whether two names in a folder are one if they differ only in case. What rclone says is about whole systems and services: no for every
// folder on Linux, although a stick with FAT and the share of a NAS do it there, and no for every SFTP server, although that can be a Mac. So the folder is
// asked for a name that it has, with the last letter in the other case. If nothing has a letter in its name, the answer is no. A folder that is not there yet
// is made on the disk of the one around it, so that is asked.
func (b *Backend) IgnoresCase(ctx context.Context, folder string) (bool, error) {
	folder, err := ownPath(b.Fs, folder)
	if err != nil || b.Fs.Features().CaseInsensitive {
		return err == nil, err
	}
	switch f := b.Fs.(type) {
	case *local.Fs:
		return ignoresCaseOnDisk(pathOnDisk(f, folder)), nil
	case *sftp.Fs:
		return ignoresCaseOnSFTP(b.opening.mark(ctx), f, folder)
	}
	return false, nil
}

// ignoresCaseOnDisk asks for something in the folder, because the folder itself can be the place of a disk, and its name is one of the disk around it. Only
// an empty one is asked for its own name, or for what kind of disk it is on.
func ignoresCaseOnDisk(folder string) bool {
	isOne := func(folder, name string) (isOne, isKnown bool) {
		other := inOtherCase(name)
		if other == "" {
			return false, false
		}
		found, err := os.Lstat(filepath.Join(folder, name))
		if err != nil {
			return false, false
		}
		same, err := os.Lstat(filepath.Join(folder, other))
		return err == nil && os.SameFile(found, same), err == nil || os.IsNotExist(err)
	}
	for {
		info, err := os.Stat(folder)
		if err == nil && info.IsDir() {
			break
		} else if !os.IsNotExist(err) || filepath.Dir(folder) == folder { // to open a pipe can take for ever
			return false
		}
		folder = filepath.Dir(folder) // on whose disk it will be made
	}
	if dir, err := os.Open(folder); err == nil {
		some, _ := dir.Readdirnames(100)
		_ = dir.Close()
		for _, name := range some {
			if slices.Contains(some, inOtherCase(name)) {
				return false // both are there
			}
			if is, isKnown := isOne(folder, name); isKnown {
				return is
			}
		}
	}
	is, _ := isOne(filepath.Dir(folder), filepath.Base(folder))
	return is || isOnDiskWithoutCase(folder)
}

// ignoresCaseOnSFTP asks for the folder by another name. The server does not tell whether two answers are about one thing, but nobody calls one folder backup
// and the one beside it backuP. What is in the folder comes only with a list, which can be a long one. If it is not there yet, or has no letters in its name,
// it is as the folder around it.
func ignoresCaseOnSFTP(ctx context.Context, f *sftp.Fs, folder string) (bool, error) {
	defer keepOpen(f)()
	client, _, err := askSFTP(ctx, f, folder)
	if client == nil {
		return false, err
	}
	at := pathOnSFTP(f, folder)
	for err != nil {
		if !IsAnswerOfSFTP(err) {
			return false, err
		} else if !errors.Is(err, os.ErrNotExist) || path.Dir(at) == at {
			return false, nil
		}
		at = path.Dir(at)
		_, err = client.Lstat(at)
	}
	at, err = client.RealPath(at) // the root of a connection can be a folder that has no name there
	for err == nil {
		if name := inOtherCase(path.Base(at)); len(name) >= 2 {
			_, err = client.Lstat(path.Join(path.Dir(at), name))
			break
		} else if path.Dir(at) == at {
			return false, nil
		}
		at = path.Dir(at)
	}
	if err != nil && !IsAnswerOfSFTP(err) {
		return false, err
	}
	return err == nil, nil
}

// inOtherCase returns a name with its last letter in the other case, and "" if it has none. Only those of ASCII count, because disks do not agree about the
// others.
func inOtherCase(name string) string {
	letters := []byte(name)
	for i := len(letters) - 1; i >= 0; i-- {
		if c := letters[i] | 0x20; c >= 'a' && c <= 'z' {
			letters[i] ^= 0x20
			return string(letters)
		}
	}
	return ""
}
