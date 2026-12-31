package nfsfront

import (
	"time"

	"golang.org/x/sys/unix"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
)

// table asks no file system: with MNT_NOWAIT, the kernel gives what it has in memory.
func (macOS) table() ([]line, error) {
	for {
		n, err := unix.Getfsstat(nil, unix.MNT_NOWAIT)
		if err != nil {
			return nil, err
		}
		mounts := make([]unix.Statfs_t, n+8) // for those that come meanwhile
		if n, err = unix.Getfsstat(mounts, unix.MNT_NOWAIT); err != nil {
			return nil, err
		}
		if n == len(mounts) {
			continue // there can be more
		}
		all := make([]line, n)
		for i := range all {
			m := &mounts[i]
			all[i] = line{
				kind: unix.ByteSliceToString(m.Fstypename[:]), from: unix.ByteSliceToString(m.Mntfromname[:]), at: unix.ByteSliceToString(m.Mntonname[:]),
				number: uint32(m.Fsid.Val[0]), owner: m.Owner,
			}.understood()
		}
		return all, nil
	}
}

func (macOS) isCovered(folder *volume.Own) bool {
	is, err := folder.IsCovered()
	return err == nil && is
}

// watch implements computer. The kernel tells whoever asks for it of everything that is mounted and unmounted (EVFILT_FS). If it does not, the table is only
// looked at now and then.
func (macOS) watch() (wait func(most time.Duration), end func()) {
	queue, err := unix.Kqueue()
	if err == nil {
		unix.CloseOnExec(queue)
		changes := []unix.Kevent_t{{Filter: unix.EVFILT_FS, Flags: unix.EV_ADD | unix.EV_CLEAR}}
		if _, err = unix.Kevent(queue, changes, nil, nil); err != nil {
			unix.Close(queue)
		}
	}
	if err != nil {
		return time.Sleep, func() {}
	}
	return func(most time.Duration) {
		limit := unix.NsecToTimespec(int64(most))
		if _, err := unix.Kevent(queue, nil, make([]unix.Kevent_t, 1), &limit); err != nil && err != unix.EINTR {
			time.Sleep(min(most, time.Second)) // or it would come again at once, without an end
		}
	}, func() { unix.Close(queue) }
}
