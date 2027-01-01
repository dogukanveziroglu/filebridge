package copies

import (
	"context"
	"errors"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	"github.com/dogukanveziroglu/filebridge/internal/spool"
)

// mortal is a disk on which the engine can end before any step, and which forgets what was not synced when the power fails. The database is a real one. What it
// has committed last can be missing then, because it does not wait for the disk.
type mortal struct {
	spool.Spool
	folder string

	mu      sync.Mutex
	random  *rand.Rand
	steps   int // that have changed something on the disk
	diesAt  int // which one of them does not happen any more, or only half of it; 0 is none
	isDead  bool
	room    int64 // for new bytes
	synced  map[int64][]byte
	deleted map[int64][]byte // what can come back
}

var errDead = errors.New("the engine has ended")

func newMortal(seed uint64) *mortal {
	return &mortal{random: rand.New(rand.NewPCG(seed, 3)), room: 1 << 40, synced: map[int64][]byte{}, deleted: map[int64][]byte{}}
}

// opens is Config.files.
func (d *mortal) opens(cfg spool.Config) (spool.Spool, string, error) {
	s, aside, err := spool.Open(cfg)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.Spool, d.folder = s, cfg.Folder
	return d, aside, err
}

// step returns an error if the engine has ended. isHalf says that some of the step happens all the same.
func (d *mortal) step() (isHalf bool, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.isDead {
		return false, errDead
	}
	if d.steps++; d.steps == d.diesAt {
		d.isDead = true
		return d.random.IntN(2) == 0, errDead
	}
	return false, nil
}

func (d *mortal) Make(n int64) (spool.File, error) {
	isHalf, err := d.step()
	if err != nil && !isHalf {
		return nil, err
	}
	f, makeErr := d.Spool.Make(n)
	if err = errors.Join(err, makeErr); err != nil {
		if f != nil {
			f.Close()
		}
		return nil, err
	}
	return &mortalFile{f, d, n}, nil
}

func (d *mortal) Bring(ctx context.Context, n int64, from spool.File) (spool.File, error) {
	if _, err := d.step(); err != nil {
		return nil, err
	}
	if err := d.takes(from.Size()); err != nil {
		return nil, err
	}
	f, err := d.Spool.Bring(ctx, n, from)
	if err != nil {
		return nil, err
	}
	return &mortalFile{f, d, n}, nil
}

func (d *mortal) Delete(n int64) error {
	isHalf, err := d.step()
	if err != nil && !isHalf {
		return err
	}
	path := filepath.Join(d.folder, strconv.FormatInt(n, 10))
	if info, statErr := os.Stat(path); statErr == nil {
		d.mu.Lock()
		if d.room += info.Size(); d.synced[n] != nil {
			d.deleted[n] = d.synced[n]
		}
		delete(d.synced, n)
		d.mu.Unlock()
	}
	return errors.Join(err, d.Spool.Delete(n))
}

func (d *mortal) Frees(n int64) int64 { return d.Spool.Frees(n) }

func (d *mortal) takes(more int64) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if more > d.room {
		return &spool.FullError{Missing: more - d.room, Disk: more - d.room}
	}
	d.room -= more
	return nil
}

type mortalFile struct {
	spool.File
	disk *mortal
	n    int64
}

func (f *mortalFile) Append(p []byte) (int64, error) {
	isHalf, err := f.disk.step()
	if err != nil {
		if isHalf {
			_, _ = f.File.Append(p[:len(p)/2])
		}
		return 0, err
	}
	if err := f.disk.takes(int64(len(p))); err != nil {
		return 0, err
	}
	return f.File.Append(p)
}

func (f *mortalFile) Sync() error {
	isHalf, err := f.disk.step()
	if err != nil && !isHalf {
		return err
	}
	if syncErr := f.File.Sync(); syncErr != nil {
		return syncErr
	}
	p := make([]byte, f.File.Size())
	_, _ = f.File.ReadAt(p, 0)
	f.disk.mu.Lock()
	f.disk.synced[f.n] = p
	f.disk.mu.Unlock()
	return err
}

// powerFails leaves in the folder what was synced, and of the rest anything.
func (d *mortal) powerFails() error {
	entries, err := os.ReadDir(d.folder)
	if err != nil {
		return err
	}
	for _, e := range entries {
		n := spool.Number(e.Name())
		if n == 0 || d.synced[n] != nil {
			continue
		}
		path := filepath.Join(d.folder, e.Name())
		switch d.random.IntN(3) {
		case 0:
			err = errors.Join(err, os.Remove(path))
		case 1:
			if info, statErr := e.Info(); statErr == nil && info.Size() > 0 {
				err = errors.Join(err, os.Truncate(path, d.random.Int64N(info.Size())))
			}
		}
	}
	for n, p := range d.deleted {
		if d.random.IntN(2) == 0 {
			err = errors.Join(err, os.WriteFile(filepath.Join(d.folder, strconv.FormatInt(n, 10)), p, 0o600))
			d.synced[n] = p
		}
	}
	clear(d.deleted)
	return err
}

// databaseFiles are the database at one moment.
type databaseFiles struct{ data, log []byte }

func readDatabase(path string) (is databaseFiles, err error) {
	if is.data, err = os.ReadFile(path); err != nil {
		return is, err
	}
	if is.log, err = os.ReadFile(path + "-wal"); errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	return is, err
}

func (is databaseFiles) writes(path string) error {
	for _, name := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	err := os.WriteFile(path, is.data, 0o600)
	if is.log != nil {
		err = errors.Join(err, os.WriteFile(path+"-wal", is.log, 0o600))
	}
	return err
}
