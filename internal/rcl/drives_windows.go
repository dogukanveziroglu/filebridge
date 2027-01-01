package rcl

import (
	"math/bits"
	"os"
	"path/filepath"

	ourNames "github.com/dogukanveziroglu/filebridge/internal/names"

	"golang.org/x/sys/windows"
)

// systemDrives are the drives of this computer.
type systemDrives struct{}

func drivesOfSystem() Drives { return systemDrives{} }

func (systemDrives) Names() (drives []string, err error) {
	letters, err := windows.GetLogicalDrives()
	if err != nil {
		return nil, err
	}
	for ; letters != 0; letters &= letters - 1 {
		drives = append(drives, string(rune('A'+bits.TrailingZeros32(letters)))+":")
	}
	return drives, nil
}

func (systemDrives) System() string {
	if folder, err := windows.GetWindowsDirectory(); err == nil && len(filepath.VolumeName(folder)) == 2 {
		return filepath.VolumeName(folder)
	}
	return os.Getenv("SystemDrive")
}

func (systemDrives) Root(drive string) string { return drive + "/" }

func (systemDrives) Path(full string) (path string, ok bool) { return ourNames.InBuiltIn(full, true) }
