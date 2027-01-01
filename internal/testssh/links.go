package testssh

import (
	"cmp"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/pkg/sftp"
)

// Links says what a server makes of the symbolic links in Config.Dir. No server that somebody has read
// follows a link when it gets the request to remove a file.
type Links int

const (
	// NoHabit leaves the folder to the server of package sftp, without the functions of Config.
	NoHabit Links = iota
	// Honest servers, such as OpenSSH, call a link a link wherever they are not asked to follow it.
	Honest
	// LikeProFTPD shows links in lists and has READLINK, but takes a link for what it leads to when it
	// describes it with LSTAT, renames it, removes it as a folder or changes its permissions
	// (contrib/mod_sftp/fxp.c of ProFTPD 1.3.9).
	LikeProFTPD
	// ListsTargets shows links in lists as what they lead to, like the servers that begin with the example of
	// paramiko. LSTAT is honest.
	ListsTargets
	// NoLstat is ListsTargets, and LSTAT follows links too, as with a handler for package sftp that has none.
	NoLstat
	// NoReadlink is NoLstat without READLINK, so that nothing shows a link.
	NoReadlink
)

// disk serves a folder with the habit of a server. It changes nothing outside of the folder.
type disk struct {
	root  string // without links
	links Links
	cfg   *Config
	fail  func(format string, args ...any)
}

func (d disk) handlers() sftp.Handlers {
	return sftp.Handlers{FileGet: d, FilePut: d, FileCmd: d, FileList: d}
}

// here gives a request the paths as this computer has them: on Windows, a client says /C:/folder.
func here(r *sftp.Request) *sftp.Request {
	for _, path := range []*string{&r.Filepath, &r.Target} {
		if withDrive := strings.TrimPrefix(*path, "/"); filepath.VolumeName(withDrive) != "" {
			*path = withDrive
		}
		*path = filepath.FromSlash(*path)
	}
	return r
}

func followed(path string) string {
	if target, err := filepath.EvalSymlinks(path); err == nil {
		return target
	}
	return path
}

// owns reports whether a place is in the folder of the test, whatever links are on the way to it.
func (d disk) owns(path string) bool {
	const end = string(filepath.Separator)
	return strings.HasPrefix(followed(filepath.Dir(path))+end, d.root+end)
}

func (d disk) Fileread(r *sftp.Request) (io.ReaderAt, error) { return os.Open(here(r).Filepath) }

func (d disk) Filewrite(r *sftp.Request) (io.WriterAt, error) {
	if !d.owns(here(r).Filepath) {
		return nil, os.ErrPermission
	}
	return os.OpenFile(r.Filepath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
}

func (d disk) Filecmd(r *sftp.Request) error {
	at := here(r).Filepath
	if d.links == LikeProFTPD && r.Method != "Remove" && r.Method != "Symlink" {
		at = followed(at)
	}
	if r.Method == "Symlink" {
		at = r.Target // the link; the path is where it leads to
		if _, err := os.Lstat(at); err == nil {
			return sftp.ErrSSHFxFailure
		}
	}
	if !d.owns(at) || r.Target != "" && !d.owns(r.Target) {
		d.fail("testssh: %s of %q would change something outside of the test", r.Method, at)
		return sftp.ErrSSHFxOpUnsupported
	}
	err := d.command(r, at)
	if errors.Is(err, os.ErrPermission) {
		return sftp.ErrSSHFxPermissionDenied // the number of Windows would only be a failure
	}
	if number := syscall.Errno(0); errors.As(err, &number) {
		if number == syscall.ENOTDIR || number == syscall.ELOOP {
			number = syscall.ENOENT // OpenSSH says so too (sftp-server.c, errno_to_portable)
		}
		return number
	}
	return err
}

func (d disk) command(r *sftp.Request, at string) error {
	switch r.Method {
	case "Remove":
		info, err := os.Lstat(at)
		switch {
		case err != nil:
			return err
		case info.IsDir():
			return sftp.ErrSSHFxFailure
		}
		return os.Remove(at)
	case "Rmdir":
		if info, err := os.Lstat(at); err == nil && !info.IsDir() {
			return syscall.ENOTDIR // Windows would remove a link to a folder
		}
		return syscall.Rmdir(at)
	case "Rename":
		if _, err := os.Lstat(r.Target); err == nil {
			return sftp.ErrSSHFxFailure
		}
		return os.Rename(at, r.Target)
	case "Mkdir":
		return os.Mkdir(at, 0o755)
	case "Symlink":
		return os.Symlink(r.Filepath, at)
	case "Setstat":
		if r.AttrFlags().Permissions {
			return os.Chmod(at, r.Attributes().FileMode().Perm())
		}
		return nil // the size and the times of a new file
	}
	return sftp.ErrSSHFxOpUnsupported
}

func (d disk) PosixRename(*sftp.Request) error { return sftp.ErrSSHFxOpUnsupported }

// StatVFS says no more than the number of the disk.
func (d disk) StatVFS(r *sftp.Request) (*sftp.StatVFS, error) {
	if d.cfg.OnDisk == nil {
		return nil, sftp.ErrSSHFxOpUnsupported
	}
	return &sftp.StatVFS{Fsid: d.cfg.OnDisk(here(r).Filepath)}, nil
}

func (d disk) Lstat(r *sftp.Request) (sftp.ListerAt, error) {
	look := os.Lstat
	if d.links != Honest && d.links != ListsTargets {
		look = os.Stat
	}
	info, err := look(here(r).Filepath)
	if err != nil {
		return nil, err
	}
	if d.cfg.Owner != nil {
		info = owned{info, d.cfg.Owner(r.Filepath)}
	}
	return entries{info}, nil
}

// owned is a file or folder of a certain account.
type owned struct {
	os.FileInfo
	owner uint32
}

func (o owned) Uid() uint32 { return o.owner }
func (o owned) Gid() uint32 { return 0 }

func (d disk) Filelist(r *sftp.Request) (sftp.ListerAt, error) {
	r = here(r)
	switch r.Method {
	case "Stat":
		info, err := os.Stat(r.Filepath)
		if err != nil {
			return nil, err
		}
		return entries{info}, nil
	case "Readlink":
		if d.links == NoReadlink {
			return nil, cmp.Or[error](d.cfg.NoLink, sftp.ErrSSHFxOpUnsupported)
		}
		info, err := os.Lstat(r.Filepath)
		if err != nil {
			return nil, err
		}
		target, err := os.Readlink(r.Filepath)
		if err != nil {
			return nil, cmp.Or[error](d.cfg.NoLink, sftp.ErrSSHFxBadMessage)
		}
		return entries{entry{info, filepath.ToSlash(target)}}, nil
	case "List":
		return d.list(r.Filepath)
	}
	return nil, sftp.ErrSSHFxOpUnsupported
}

func (d disk) list(folder string) (sftp.ListerAt, error) {
	names, err := os.ReadDir(folder)
	if err != nil {
		return nil, err
	}
	all := entries{}
	for _, name := range names {
		info, err := name.Info()
		if err != nil {
			continue // deleted meanwhile
		}
		if d.links != Honest && d.links != LikeProFTPD {
			if target, err := os.Stat(filepath.Join(folder, name.Name())); err == nil {
				info = target
			}
		}
		shown := name.Name()
		if d.cfg.Garbles {
			shown = strings.ToValidUTF8(shown, "\ufffd")
		}
		all = append(all, entry{info, shown})
	}
	if above, err := os.Stat(filepath.Dir(folder)); err == nil {
		for _, name := range d.cfg.AlsoLists {
			all = append(all, entry{above, name})
		}
	}
	if d.cfg.OnNames != nil {
		return watchedNames{all, func(offset int64) { d.cfg.OnNames(folder, offset) }}, nil
	}
	return all, nil
}

// watchedNames runs a function before it gives away the names from a place in the list on.
type watchedNames struct {
	entries
	before func(offset int64)
}

func (w watchedNames) ListAt(to []os.FileInfo, offset int64) (int, error) {
	w.before(offset)
	return w.entries.ListAt(to, offset)
}
