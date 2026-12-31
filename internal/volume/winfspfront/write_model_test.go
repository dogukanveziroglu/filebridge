package winfspfront

import (
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
)

// TestWritingModel lets programs do random things in a volume, through the driver in memory, and in a folder on a disk, and compares after each step what they
// see. Meanwhile the queue sends what it can, so each step also meets files that the server has, or that are on their way. At the end the server has what is
// on the disk.
//
// FILEBRIDGE_WRITE_SEEDS=100-200 runs others than usual.
func TestWritingModel(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a file that a program has open cannot be renamed on a disk there; TestSavingOnADriveIsLikeADisk has the real driver")
	}
	first, last := 0, 6
	if from, to, ok := strings.Cut(os.Getenv("FILEBRIDGE_WRITE_SEEDS"), "-"); ok {
		first, _ = strconv.Atoi(from)
		last, _ = strconv.Atoi(to)
	}
	for seed := first; seed < last; seed++ {
		t.Run(strconv.Itoa(seed), func(t *testing.T) {
			t.Parallel()
			m := &writeModel{saving: newSaving(t, testssh.Config{}, nil), disk: t.TempDir(), random: rand.New(rand.NewPCG(uint64(seed), 7))}
			m.run(120)
		})
	}
}

type writeModel struct {
	*saving
	disk   string
	random *rand.Rand
	log    []string
	step   int
	held   []pairOfFiles
}

// pairOfFiles is a file that a program has open in both.
type pairOfFiles struct {
	name string // at the moment, or "" if it has none any more
	h    *handle
	f    *os.File
}

// both does something in the volume and on the disk, and compares what programs hear. It returns whether both have worked.
func (m *writeModel) both(what string, there, onDisk func() (string, error)) bool {
	m.Helper()
	want, wantErr := onDisk()
	got, err := there()
	m.log = append(m.log, fmt.Sprintf("%s %s: %.60q, %v", time.Now().Format("05.000"), what, want, wantErr))
	if got != want || (err == nil) != (wantErr == nil) {
		m.Errorf("step %d, %s: got %.300q, %v, and on a disk %.300q, %v\n%s", m.step, what, got, err, want, wantErr, strings.Join(m.log[max(0, len(m.log)-40):], "\n"))
	}
	return err == nil && wantErr == nil
}

func (m *writeModel) on(name string) string { return filepath.Join(m.disk, name) }

func pick[T any](m *writeModel, all []T) T { return all[m.random.IntN(len(all))] }

func (m *writeModel) isThere(name string) bool {
	_, err := os.Stat(m.on(name))
	return err == nil
}

// spelled is a name as some program could write it.
func (m *writeModel) spelled(name string) string {
	if m.random.IntN(3) == 0 && m.isThere(name) {
		return strings.ToUpper(name)
	}
	return name
}

// writes opens a file, writes into it and closes it. how is as in openFor.
func (m *writeModel) writes(name string, how uint32, text string, at int64) bool {
	flags := map[uint32]int{overwritesOrMakes: os.O_CREATE | os.O_TRUNC, opensOrMakes: os.O_CREATE, opensOld: 0, makesNew: os.O_CREATE | os.O_EXCL}[how]
	access, spelled := uint32(writesData), m.spelled(name)
	if at == volume.AtEnd {
		access, flags = appendsData, flags|os.O_APPEND
	}
	return m.both(fmt.Sprintf("write %d bytes to %s at %d, how %d", len(text), spelled, at, how), func() (string, error) {
		h, err := m.openFor(1, spelled, access, how, 0)
		if err != nil {
			return "", err
		}
		defer h.close()
		_, err = m.write(h.o, []byte(text), at, false)
		return "", err
	}, func() (string, error) {
		f, err := os.OpenFile(m.on(name), flags|os.O_WRONLY, 0o600)
		if err != nil {
			return "", err
		}
		defer f.Close()
		if at == volume.AtEnd {
			_, err = f.WriteString(text)
		} else {
			_, err = f.WriteAt([]byte(text), at)
		}
		return "", err
	})
}

func (m *writeModel) readsBoth(name string) {
	spelled := m.spelled(name)
	m.both("read "+spelled, func() (string, error) { return m.reads(2, spelled) }, func() (string, error) { text, err := os.ReadFile(m.on(name)); return string(text), err })
}

func (m *writeModel) renames(from, to string, isOver bool) bool {
	return m.both(fmt.Sprintf("rename %s to %s, over %t", from, to, isOver), func() (string, error) { return "", m.rename(1, m.spelled(from), to, isOver) }, func() (string, error) {
		if !isOver && m.isThere(to) {
			return "", os.ErrExist
		}
		return "", os.Rename(m.on(from), m.on(to))
	})
}

func (m *writeModel) sets(name string) {
	at := time.Date(2010+m.random.IntN(9), 1, 2, 3, 4, 5, 0, time.UTC)
	m.both("a time for "+name, func() (string, error) { return "", m.setsTime(name, at) }, func() (string, error) { return "", os.Chtimes(m.on(name), at, at) })
}

func (m *writeModel) everything() {
	m.both("everything", func() (string, error) { all, err := m.lists(""); slices.Sort(all); return strings.Join(all, "\n"), err }, func() (string, error) {
		all, err := listDisk(m.disk, "")
		slices.Sort(all)
		return strings.Join(all, "\n"), err
	})
}

// listDisk is saving.lists for a folder on a disk.
func listDisk(root, folder string) (all []string, err error) {
	entries, err := os.ReadDir(filepath.Join(root, folder))
	for _, e := range entries {
		full := path.Join(folder, e.Name())
		if e.IsDir() {
			below, err := listDisk(root, full)
			if err != nil {
				return nil, err
			}
			all = append(append(all, full+"/"), below...)
			continue
		}
		info, err := e.Info()
		if err != nil {
			return nil, err
		}
		all = append(all, lineOf(full, info.Size(), info.ModTime()))
	}
	return all, err
}

func (m *writeModel) run(steps int) {
	files := []string{"a", "b", "c", "d/a", "d/b", "e/a", "e/f/a"}
	folders := []string{"d", "e", "e/f", "g"}
	for m.step = range steps {
		if m.Failed() {
			break
		}
		name, other, folder := pick(m, files), pick(m, files), pick(m, folders)
		text := strings.Repeat(string(rune('a'+m.step%26)), pick(m, []int{1, 10, 5000, 60_000}))
		switch what := m.random.IntN(22); what {
		case 0, 1, 2:
			m.writes(name, overwritesOrMakes, text, 0)
		case 3:
			m.writes(name, opensOrMakes, text, volume.AtEnd)
		case 4:
			m.writes(name, opensOld, text, pick(m, []int64{0, 3, 6000}))
		case 5:
			size := pick(m, []int64{0, 2, 7000})
			m.both(fmt.Sprintf("cut %s to %d", name, size), func() (string, error) {
				h, err := m.openFor(1, name, writesData, opensOld, 0)
				if err != nil {
					return "", err
				}
				defer h.close()
				return "", m.setSize(h.o, size, false)
			}, func() (string, error) { return "", os.Truncate(m.on(name), size) })
		case 6, 7:
			if name != other && m.isThere(name) && m.renames(name, other, true) {
				m.loses(other)
				m.goesTo(name, other)
			}
		case 8:
			if m.both("remove "+name, func() (string, error) { return "", m.remove(1, m.spelled(name)) }, func() (string, error) { return "", os.Remove(m.on(name)) }) {
				m.loses(name)
			}
		case 9:
			m.both("mkdir "+folder, func() (string, error) { return "", m.mkdir(folder) }, func() (string, error) { return "", os.Mkdir(m.on(folder), 0o700) })
		case 10:
			m.both("rmdir "+folder, func() (string, error) { return "", m.remove(1, folder) }, func() (string, error) { return "", os.Remove(m.on(folder)) })
		case 11:
			target := pick(m, folders)
			if target != folder && !strings.HasPrefix(target, folder+"/") && m.isThere(folder) && !m.isThere(target) && m.renames(folder, target, false) {
				m.goesTo(folder, target)
			}
		case 12:
			if m.isThere(name) {
				m.sets(name)
			}
		case 13, 14: // as an editor saves, or rsync
			from := path.Join(path.Dir(name), "~new.tmp")
			if !m.writes(from, makesNew, text, 0) {
				continue
			}
			if m.sets(from); m.random.IntN(6) == 0 {
				time.Sleep(2500 * time.Millisecond)
			}
			if m.renames(from, name, true) {
				m.loses(name)
				m.goesTo(from, name)
			}
		case 15, 16, 17:
			spelled := m.spelled(name)
			h, err := m.openFor(m.step+1000, spelled, usual, opensOld, 0)
			f, diskErr := os.OpenFile(m.on(name), os.O_RDWR, 0)
			m.log = append(m.log, fmt.Sprintf("open %s: %v", spelled, diskErr))
			if (err == nil) != (diskErr == nil) {
				m.Errorf("open %s: %v, and on a disk %v\n%s", name, err, diskErr, strings.Join(m.log[max(0, len(m.log)-40):], "\n"))
			} else if err == nil {
				m.held = append(m.held, pairOfFiles{name, h, f})
			}
		default:
			if len(m.held) > 0 {
				m.goesOn(m.random.IntN(len(m.held)), text)
			}
		}
		if info, err := os.Stat(m.on(name)); err != nil || !info.IsDir() {
			m.readsBoth(name)
		}
		if m.step%5 == 0 {
			m.everything()
		}
		if m.random.IntN(12) == 0 {
			time.Sleep(time.Duration(m.random.IntN(3000)) * time.Millisecond)
		}
	}
	for len(m.held) > 0 {
		m.closesOne(0)
	}
	if m.Failed() {
		return
	}
	m.everything()
	if left := m.to.sent(m.T); len(left) > 0 {
		m.Errorf("not sent: %+v", left)
	}
	if got, want := filesIn(m.T, m.root), filesIn(m.T, m.disk); !maps.Equal(got, want) {
		m.Errorf("the server has %.300q, and the disk %.300q\n%s", got, want, strings.Join(m.log, "\n"))
	}
	m.everything()
}

// loses is for a file that has lost its name, to another one or because it was deleted. Its program can still read it, and closes it.
func (m *writeModel) loses(name string) {
	for i := len(m.held) - 1; i >= 0; i-- {
		if m.held[i].name == name {
			m.held[i].name = ""
			if m.random.IntN(2) == 0 {
				m.readsHeld(m.held[i])
			}
			m.closesOne(i)
		}
	}
}

func (m *writeModel) goesTo(from, to string) {
	for i := range m.held {
		if is := &m.held[i]; is.name == from {
			is.name = to
		} else if rest, isBelow := strings.CutPrefix(is.name, from+"/"); isBelow {
			is.name = to + "/" + rest
		}
	}
}

func (m *writeModel) readsHeld(p pairOfFiles) {
	m.both("read the open "+p.name, func() (string, error) { return p.h.readAll() }, func() (string, error) {
		text, err := io.ReadAll(io.NewSectionReader(p.f, 0, 1<<20))
		return string(text), err
	})
}

func (m *writeModel) closesOne(i int) {
	p := m.held[i]
	m.held = slices.Delete(m.held, i, i+1)
	m.both("close "+p.name, func() (string, error) { p.h.close(); return "", nil }, func() (string, error) { return "", p.f.Close() })
}

// goesOn lets a program do something with a file that it has open.
func (m *writeModel) goesOn(i int, text string) {
	p := m.held[i]
	switch m.random.IntN(7) {
	case 0:
		at := pick(m, []int64{0, 100, 9000})
		m.both(fmt.Sprintf("write %d bytes into the open %s at %d", len(text), p.name, at), func() (string, error) { return "", p.h.writeAt(text, at) },
			func() (string, error) { _, err := p.f.WriteAt([]byte(text), at); return "", err })
	case 1:
		m.readsHeld(p)
	case 2:
		m.both("size of the open "+p.name, func() (string, error) { return fmt.Sprint(p.h.size()), nil }, func() (string, error) {
			info, err := p.f.Stat()
			return fmt.Sprint(info.Size()), err
		})
	case 3:
		m.both("sync the open "+p.name, func() (string, error) { return "", m.flush(p.h.o) }, func() (string, error) { return "", p.f.Sync() })
	case 4: // it changes its memory of the file, and that comes after its close
		info, err := p.f.Stat()
		if err != nil || p.name == "" {
			return
		}
		if text = text[:min(int64(len(text)), info.Size())]; text == "" {
			return
		}
		m.held = slices.Delete(m.held, i, i+1)
		m.both(fmt.Sprintf("%d bytes from the memory of the closed %s", len(text), p.name), func() (string, error) {
			p.h.cleanUp()
			_, err := m.write(p.h.o, []byte(text), 0, true)
			p.h.release()
			return "", err
		}, func() (string, error) { _, err := p.f.WriteAt([]byte(text), 0); return "", err })
		p.f.Close()
	default:
		m.closesOne(i)
	}
}
