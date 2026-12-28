package fusefront

import (
	"slices"
	"syscall"
	"time"
)

// forget tells the kernel to forget files if it knows too many. Each name costs memory here for as long, and the kernel gives them back
// only when it needs memory itself.
//
// For each name, the kernel locks the folder in which it is. If a program waits for a server in there, nobody else could go in, and no
// signal would reach them. So this is only for folders about which nobody has asked for longer than any call can take, and never for a
// folder itself: a shell that stands in it would lose it.
func (m *mounted) forget() {
	if m.tree.shown.Load() <= m.front.atMost || !m.forgets.TryLock() {
		return
	}
	go func() { // the kernel can let it wait
		defer time.AfterFunc(m.front.pause, m.forgets.Unlock)
		m.tree.shown.Store(0)
		folders, known := m.root.folders()
		slices.SortFunc(folders, func(a, b *inode) int { return int(a.asked.Load()/1e9 - b.asked.Load()/1e9) })
		for _, f := range folders {
			for name, child := range f.Children() {
				if known <= m.front.atMost/2 || !f.isQuiet(m.front.quiet) {
					break
				}
				if child.IsDir() {
					continue
				}
				if e := f.NotifyEntry(name); e != 0 && e != syscall.ENOENT {
					return // the mount has gone
				}
				known--
			}
		}
		m.tree.shown.Add(known)
	}()
}

func (i *inode) isQuiet(since time.Duration) bool {
	return time.Since(time.Unix(0, i.asked.Load())) > since
}

// folders returns the folder and all below it that the kernel knows, and how many names they have.
func (i *inode) folders() (all []*inode, names int64) {
	all = []*inode{i}
	for n := 0; n < len(all); n++ {
		for _, child := range all[n].Children() {
			names++
			if child.IsDir() {
				all = append(all, child.Operations().(*inode))
			}
		}
	}
	return all, names
}
