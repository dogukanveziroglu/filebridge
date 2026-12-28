package rcl

import (
	"errors"
	"math"

	"github.com/rclone/rclone/lib/diskusage"
)

// RoomOnDisk returns how many bytes this user can still write into a folder of this computer. It is an error if the disk has no limit or
// does not know it: such a disk has no size, and says that nothing is free.
func RoomOnDisk(folder string) (int64, error) {
	usage, err := diskusage.New(folder)
	if err == nil && usage.Total == 0 {
		err = errors.New("the disk does not say how much room it has")
	}
	return int64(min(usage.Available, math.MaxInt64)), err
}
