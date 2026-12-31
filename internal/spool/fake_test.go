package spool

import (
	"errors"
	"io"
	"io/fs"
	"maps"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"
)

// fakeDisk is a disk in memory. It can fail at every call, and it forgets what was not synced when the power goes.
type fakeDisk struct {
	mu      sync.Mutex
	random  *rand.Rand
	folders map[string]map[string]*inode // as programs see them
	kept    map[string]map[string]*inode // as they are after a failure of the power
	renames []renaming
	now     time.Time

	size      int64 // of the whole disk
	canShare  bool
	cannotSay bool // what a file shares
	calls     int  // those that change something
	failAt    int  // which one of them fails
	failure   error
	diesAt    int  // which one of them is the last one
	isDead    bool // the engine has been ended: nothing it does counts any more
	engine    int
	keepsAll  bool              // no file can be deleted
	during    func(call string) // called right before the disk does something, without its lock; can be nil
	reading   func()            // the same before it reads
	naming    func()            // and before it makes the names in a folder last
	removed   func(path string) // called right after it has taken a name away, or not
	made      func(path string) // called right after it has made a file
	late      time.Duration     // how long it says nothing of room that somebody has given back
	given     []given
	says      func(free int64) (int64, error) // what the disk says of its room; nil is the truth
	loses     int                             // at this call to write, the disk says yes and loses it, and says so only at the next Sync of the file
}

// renaming is something that has happened to the names in a folder, or in two, and that is not on the disk yet.
type renaming struct {
	folders [2]string
	do      func(kept map[string]map[string]*inode)
}

type inode struct {
	data     []byte
	at       time.Time
	kept     []byte // what is there after a failure of the power
	keptAt   time.Time
	pending  []func(*inode) // what was written since the last sync
	isSynced bool           // at least once
	open     int
	lost     error // the next sync says this, and only that one
	holes    int64 // how much of it takes no room
	shared   int64 // and how much it has together with others
}

var (
	errDead = errors.New("the engine has ended")
	errIO   = syscall.EIO
)

func newFakeDisk(seed uint64) *fakeDisk {
	return &fakeDisk{
		random: rand.New(rand.NewPCG(seed, 7)), size: 1 << 40, now: time.Unix(1_800_000_000, 0),
		folders: map[string]map[string]*inode{filepath.FromSlash("/state"): {}}, kept: map[string]map[string]*inode{filepath.FromSlash("/state"): {}},
	}
}

func (d *fakeDisk) tells(call string) {
	if d.during != nil {
		d.during(call)
	}
}

// step counts a call. isHalf says that it fails after a part of its work.
func (d *fakeDisk) step() (isHalf bool, err error) {
	if d.isDead {
		return false, errDead
	}
	d.calls++
	d.now = d.now.Add(time.Millisecond)
	switch d.calls {
	case d.diesAt:
		d.isDead = true
		return d.random.IntN(2) == 0, errDead
	case d.failAt:
		return d.random.IntN(2) == 0, d.failure
	}
	return false, nil
}

// restart is a new engine on the same disk. If the power has failed too, any part of what was not synced is there, or nothing.
func (d *fakeDisk) restart(hasNoPower bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.isDead, d.diesAt, d.failAt, d.loses, d.calls = false, 0, 0, 0, 0
	d.engine++
	if !hasNoPower {
		return
	}
	some := func() bool { return d.random.IntN(2) == 0 }
	for _, rename := range d.renames {
		if some() {
			rename.do(d.kept)
		}
	}
	d.renames = nil
	for path, folder := range d.kept {
		for _, f := range folder {
			f.data, f.at = slices.Clone(f.kept), f.keptAt
			for _, change := range f.pending {
				if some() {
					change(f)
				}
			}
			f.kept, f.keptAt, f.pending, f.lost = slices.Clone(f.data), f.at, nil, nil
		}
		d.folders[path] = maps.Clone(folder)
	}
	for path := range d.folders {
		if d.kept[path] == nil {
			delete(d.folders, path)
		}
	}
}

func (d *fakeDisk) enter(path string) (folder map[string]*inode, name string, err error) {
	folder = d.folders[filepath.Dir(path)]
	if folder == nil {
		return nil, "", fs.ErrNotExist
	}
	return folder, filepath.Base(path), nil
}

func (d *fakeDisk) renamed(from, to string, do func(kept map[string]map[string]*inode)) {
	d.renames = append(d.renames, renaming{[2]string{filepath.Dir(from), filepath.Dir(to)}, do})
}

func (d *fakeDisk) Files(folder string) (map[string]found, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	files, ok := d.folders[folder]
	if !ok {
		return nil, fs.ErrNotExist
	}
	all := map[string]found{}
	for name, f := range files {
		all[name] = found{int64(len(f.data)), f.at}
	}
	return all, nil
}

func (d *fakeDisk) MakeFolder(path string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.folders[path] != nil {
		return fs.ErrExist
	}
	if isHalf, err := d.step(); err != nil && !isHalf {
		return err
	} else {
		d.folders[path] = map[string]*inode{}
		d.renamed(path, path, func(kept map[string]map[string]*inode) {
			if kept[path] == nil {
				kept[path] = map[string]*inode{}
			}
		})
		return err
	}
}

func (d *fakeDisk) Rename(from, to string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if folder := d.folders[from]; folder != nil {
		isHalf, err := d.step()
		if err != nil && !isHalf {
			return err
		}
		d.folders[to] = folder
		delete(d.folders, from)
		d.renamed(from, to, func(kept map[string]map[string]*inode) {
			if kept[from] != nil {
				kept[to] = kept[from]
				delete(kept, from)
			}
		})
		return err
	}
	source, name, err := d.enter(from)
	if err != nil || source[name] == nil {
		return errors.Join(err, fs.ErrNotExist)
	}
	target, newName, err := d.enter(to)
	if err != nil {
		return err
	}
	isHalf, err := d.step()
	if err != nil && !isHalf {
		return err
	}
	f := source[name]
	target[newName] = f
	delete(source, name)
	d.renamed(from, to, func(kept map[string]map[string]*inode) {
		if folder := kept[filepath.Dir(to)]; folder != nil && kept[filepath.Dir(from)] != nil {
			folder[newName] = f
			delete(kept[filepath.Dir(from)], name)
		}
	})
	return err
}

func (d *fakeDisk) Remove(path string) error {
	if d.removed != nil {
		defer func() { d.removed(path) }()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if files, ok := d.folders[path]; ok && len(files) == 0 {
		for other := range d.folders {
			if filepath.Dir(other) == path {
				return syscall.ENOTEMPTY
			}
		}
		if isHalf, err := d.step(); err != nil && !isHalf {
			return err
		} else {
			delete(d.folders, path)
			d.renamed(path, path, func(kept map[string]map[string]*inode) { delete(kept, path) })
			return err
		}
	}
	folder, name, err := d.enter(path)
	if err != nil || folder[name] == nil {
		return errors.Join(err, fs.ErrNotExist)
	}
	isHalf, err := d.step()
	if err != nil && !isHalf {
		return err
	}
	if d.keepsAll {
		return errIO
	}
	d.given = append(d.given, given{folder[name].room(), time.Now()})
	delete(folder, name)
	d.renamed(path, path, func(kept map[string]map[string]*inode) { delete(kept[filepath.Dir(path)], name) })
	return err
}

func (d *fakeDisk) Open(path string, isNew bool) (diskFile, error) {
	if isNew && d.made != nil {
		defer func() { d.made(path) }()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	folder, name, err := d.enter(path)
	if err != nil {
		return nil, err
	}
	f := folder[name]
	switch {
	case d.isDead:
		return nil, errDead
	case !isNew && f == nil:
		return nil, fs.ErrNotExist
	case isNew && f != nil:
		return nil, fs.ErrExist
	case isNew:
		isHalf, err := d.step()
		if err != nil && !isHalf {
			return nil, err
		}
		f = &inode{at: d.now, keptAt: d.now}
		folder[name] = f
		d.renamed(path, path, func(kept map[string]map[string]*inode) {
			if folder := kept[filepath.Dir(path)]; folder != nil {
				folder[name] = f
			}
		})
		if err != nil {
			return nil, err
		}
	}
	f.open++
	return &fakeFile{disk: d, inode: f, engine: d.engine}, nil
}

func (d *fakeDisk) Sync(folder string) error {
	if d.naming != nil {
		d.naming()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.folders[folder] == nil {
		return fs.ErrNotExist
	}
	_, err := d.step()
	if err == errDead {
		return err
	}
	var others []renaming
	for _, rename := range d.renames {
		if !slices.Contains(rename.folders[:], folder) {
			others = append(others, rename)
		} else if err == nil {
			rename.do(d.kept)
		} // else it is lost, and nobody says so a second time
	}
	d.renames = others
	return err
}

func (d *fakeDisk) Free(string) (int64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.says != nil {
		return d.says(d.free())
	}
	free := d.free()
	for _, g := range d.given {
		if time.Since(g.at) < d.late {
			free -= g.room
		}
	}
	return free, nil
}

func (f *inode) room() int64 { return int64(len(f.data)) - f.holes }

func (d *fakeDisk) free() int64 {
	left := d.size
	for _, folder := range d.folders {
		for _, f := range folder {
			left -= f.room()
		}
	}
	return left
}

type fakeFile struct {
	disk *fakeDisk
	*inode
	engine   int
	isClosed bool
}

// enter locks the disk for a call.
func (f *fakeFile) enter() (leave func(), err error) {
	f.disk.mu.Lock()
	switch {
	case f.isClosed:
		err = fs.ErrClosed
	case f.disk.isDead, f.engine != f.disk.engine:
		err = errDead
	}
	return f.disk.mu.Unlock, err
}

func (f *fakeFile) ReadAt(p []byte, off int64) (int, error) {
	if f.disk.reading != nil {
		f.disk.reading()
	}
	leave, err := f.enter()
	defer leave()
	if err != nil {
		return 0, err
	}
	if off >= int64(len(f.data)) {
		return 0, io.EOF
	}
	n := copy(p, f.data[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// does changes the file now, and perhaps after a failure of the power.
func (f *fakeFile) does(change func(*inode)) {
	change(f.inode)
	f.pending = append(f.pending, change)
}

func put(p []byte, off int64) func(*inode) {
	p = slices.Clone(p)
	return func(f *inode) {
		if more := off + int64(len(p)) - int64(len(f.data)); more > 0 {
			f.data = append(f.data, make([]byte, more)...)
		}
		copy(f.data[off:], p)
	}
}

func (f *fakeFile) WriteAt(p []byte, off int64) (int, error) {
	f.disk.tells("write")
	leave, err := f.enter()
	defer leave()
	if err != nil {
		return 0, err
	}
	if off+int64(len(p))-int64(len(f.data)) > f.disk.free() {
		half := p[:len(p)/2]
		f.does(put(half, off))
		return len(half), syscall.ENOSPC
	}
	isHalf, err := f.disk.step()
	if err != nil {
		if !isHalf {
			return 0, err
		}
		p = p[:len(p)/2]
	}
	at := f.disk.now
	if f.disk.calls == f.disk.loses {
		// The memory of the computer has it for a while, and then what is on the disk.
		f.lost = errIO
		return len(p), nil
	}
	f.does(put(p, off))
	f.does(func(f *inode) { f.at = at })
	return len(p), err
}

func (f *fakeFile) Truncate(size int64) error {
	leave, err := f.enter()
	defer leave()
	if err != nil {
		return err
	}
	if isHalf, err := f.disk.step(); err != nil && !isHalf {
		return err
	} else {
		at, had := f.disk.now, f.room()
		f.does(func(f *inode) {
			put(nil, size)(f)
			f.data, f.at, f.holes = f.data[:size:size], at, min(f.holes, size)
		})
		f.disk.given = append(f.disk.given, given{max(had-f.room(), 0), time.Now()})
		return err
	}
}

func (f *fakeFile) Stat() (int64, time.Time, error) {
	leave, err := f.enter()
	defer leave()
	if err != nil {
		return 0, time.Time{}, err
	}
	return int64(len(f.data)), f.at, nil
}

func (f *fakeFile) Room() (int64, error) {
	leave, err := f.enter()
	defer leave()
	return f.room(), err
}

func (f *fakeFile) Own() (int64, error) {
	leave, err := f.enter()
	defer leave()
	if f.disk.cannotSay {
		err = errors.ErrUnsupported
	}
	return f.room() - f.shared, err
}

func (f *fakeFile) SetTime(at time.Time) error {
	leave, err := f.enter()
	defer leave()
	if err != nil {
		return err
	}
	if _, err := f.disk.step(); err != nil {
		return err
	}
	f.does(func(f *inode) { f.at = at.Truncate(100 * time.Nanosecond) })
	return nil
}

func (f *fakeFile) Clone(from diskFile) error {
	leave, err := f.enter()
	defer leave()
	if err != nil {
		return err
	}
	if !f.disk.canShare {
		return errors.ErrUnsupported
	}
	if _, err := f.disk.step(); err != nil {
		return err
	}
	f.does(put(from.(*fakeFile).data, 0))
	return nil
}

func (f *fakeFile) Sync() error {
	f.disk.tells("sync")
	leave, err := f.enter()
	defer leave()
	if err != nil {
		return err
	}
	_, err = f.disk.step()
	if err == nil {
		err, f.lost = f.lost, nil
	}
	if err != nil {
		if err != errDead { // as Linux does it: what it could not write is as good as written from now on
			f.pending = nil
		}
		return err
	}
	f.kept, f.keptAt, f.pending, f.isSynced = slices.Clone(f.data), f.at, nil, true
	return nil
}

func (f *fakeFile) Close() error {
	leave, err := f.enter()
	defer leave()
	if err != nil {
		return err
	}
	f.isClosed = true
	if f.open--; f.open == 0 { // the system can forget the file with its error
		f.lost = nil
	}
	return nil
}
