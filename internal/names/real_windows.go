package names

import (
	"io/fs"

	"golang.org/x/sys/windows"
)

// RealPath returns the path of something on this computer without links. It has to be there. filepath.EvalSymlinks cannot do that here: it
// fails for everything below a junction, and many people have one in place of their home folder, or of all of them, because that has moved
// to a larger disk.
func RealPath(path string) (string, error) {
	fail := func(err error) (string, error) { return "", &fs.PathError{Op: "open", Path: path, Err: err} }
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return fail(err)
	}
	const forAll = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	file, err := windows.CreateFile(name, 0, forAll, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return fail(err)
	}
	defer func() { _ = windows.CloseHandle(file) }()
	const withLetter, withNumber = 0, 1 // VOLUME_NAME_DOS, and VOLUME_NAME_GUID for a disk that has no letter
	for _, kind := range []uint32{withLetter, withNumber} {
		text := make([]uint16, windows.MAX_PATH)
		for {
			var n uint32
			if n, err = windows.GetFinalPathNameByHandle(file, &text[0], uint32(len(text)), kind); err != nil {
				break
			}
			if int(n) < len(text) {
				return Usual(windows.UTF16ToString(text[:n])), nil
			}
			text = make([]uint16, n+1)
		}
	}
	return fail(err)
}
