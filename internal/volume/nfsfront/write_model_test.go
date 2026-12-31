package nfsfront

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// TestWritingModel lets programs do random things in a volume, through the client that does what that of macOS does, and in a folder on a disk, and compares
// after each step what they see. Meanwhile the queue sends what it can, so each step also meets files that the server has, or that are on their way. At the end
// the server has what is on the disk.
//
// FILEBRIDGE_WRITE_SEEDS=100-200 runs others than usual.
func TestWritingModel(t *testing.T) {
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
	open   []pairOfFiles
}

// pairOfFiles is a file that a program has open in both.
type pairOfFiles struct {
	name string // at the moment, or "" if it has none any more
	o    *opened
	f    *os.File
}

// textOfError is the same for both.
func textOfError(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, fs.ErrNotExist) || err == nfs3.ErrNoEnt:
		return "not there"
	case errors.Is(err, fs.ErrExist) || err == nfs3.ErrExist || err == nfs3.ErrNotEmpty: // a disk says for a folder over one with files that it is not empty
		return "is there"
	case err == nfs3.ErrNotDir || err == nfs3.ErrIsDir || err == nfs3.ErrPerm || strings.HasSuffix(err.Error(), "not a directory") || strings.HasSuffix(err.Error(), "is a directory"):
		return "another kind"
	}
	return err.Error()
}

func (m *writeModel) both(what string, there func() (string, error), onDisk func() (string, error)) bool {
	if m.Failed() {
		return false
	}
	m.log = append(m.log, fmt.Sprintf("%s %s", time.Now().Format("05.000"), what))
	want, wantErr := onDisk()
	got, err := there()
	if got != want || textOfError(err) != textOfError(wantErr) {
		m.Errorf("%s: %.300q, %v; and on a disk %.300q, %v\n%s", what, got, err, want, wantErr, strings.Join(m.log[max(0, len(m.log)-40):], "\n"))
	}
	return wantErr == nil
}

func (m *writeModel) on(name string) string { return filepath.Join(m.disk, name) }

// writes is a program that opens a file, writes and closes it.
func (m *writeModel) writes(name, how, text string, at int64) bool {
	flags := map[string]int{"wct": os.O_WRONLY | os.O_CREATE | os.O_TRUNC, "ac": os.O_WRONLY | os.O_CREATE | os.O_APPEND, "w": os.O_WRONLY, "wcx": os.O_WRONLY | os.O_CREATE | os.O_EXCL}[how]
	return m.both(fmt.Sprintf("write %s (%s) %d bytes at %d", name, how, len(text), at), func() (string, error) {
		o, err := m.openFor(m.step+1000, name, how)
		if err != nil {
			return "", err
		}
		o.at = uint64(at)
		return "", errors.Join(o.write([]byte(text)), o.close())
	}, func() (string, error) {
		f, err := os.OpenFile(m.on(name), flags, 0o600)
		if err != nil {
			return "", err
		}
		if how == "ac" {
			_, err = f.WriteString(text)
		} else {
			_, err = f.WriteAt([]byte(text), at)
		}
		return "", errors.Join(err, f.Close())
	})
}

func (m *writeModel) reads(name string) {
	m.both("read "+name, func() (string, error) {
		o, err := m.openFor(1, name, "r")
		if err != nil {
			return "", err
		}
		text, err := o.read(1<<20, 0)
		return text, errors.Join(err, o.close())
	}, func() (string, error) {
		if info, err := os.Stat(m.on(name)); err != nil || info.IsDir() {
			return "", err
		}
		text, err := os.ReadFile(m.on(name))
		return string(text), err
	})
}

func (m *writeModel) renames(from, to string) bool {
	return m.both("rename "+from+" to "+to, func() (string, error) { return "", m.rename(from, to) }, func() (string, error) { return "", os.Rename(m.on(from), m.on(to)) })
}

func (m *writeModel) setTime(name string) bool {
	at := time.Unix(1_500_000_000+int64(m.step), 0)
	return m.both("a time for "+name, func() (string, error) { return "", m.setsTime(name, at) }, func() (string, error) { return "", os.Chtimes(m.on(name), at, at) })
}

func (m *writeModel) everything() {
	m.both("everything", func() (string, error) { all, err := m.lists(""); return strings.Join(all, "\n"), err }, func() (string, error) {
		all, err := listDisk(m.disk, "")
		return strings.Join(all, "\n"), err
	})
}

// listDisk is client.lists for a folder on a disk.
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
		when := "now"
		if info.ModTime().Unix() < 1600000000 {
			when = fmt.Sprint(info.ModTime().Unix())
		}
		all = append(all, fmt.Sprintf("%s %d %s", full, info.Size(), when))
	}
	return all, err
}

func pick[T any](m *writeModel, all []T) T { return all[m.random.IntN(len(all))] }

func (m *writeModel) isThere(name string) bool {
	_, err := os.Stat(m.on(name))
	return err == nil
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
			m.writes(name, "wct", text, 0)
		case 3:
			m.writes(name, "ac", text, 0)
		case 4:
			m.writes(name, "w", text, pick(m, []int64{0, 3, 6000}))
		case 5:
			size := pick(m, []int64{0, 2, 7000})
			m.both(fmt.Sprintf("cut %s to %d", name, size), func() (string, error) { return "", m.truncate(name, uint64(size)) }, func() (string, error) { return "", os.Truncate(m.on(name), size) })
		case 6, 7:
			if name != other && m.over(name, other) {
				m.loses(other)
				m.follows(name, other)
			}
		case 8:
			if m.both("remove "+name, func() (string, error) { return "", m.remove(name) }, func() (string, error) { return "", os.Remove(m.on(name)) }) {
				m.loses(name)
			}
		case 9:
			m.both("mkdir "+folder, func() (string, error) { return "", m.mkdir(folder) }, func() (string, error) { return "", os.Mkdir(m.on(folder), 0o700) })
		case 10:
			m.both("rmdir "+folder, func() (string, error) { return "", m.rmdir(folder) }, func() (string, error) { return "", os.Remove(m.on(folder)) })
		case 11:
			target := pick(m, folders)
			if target != folder && !strings.HasPrefix(target, folder+"/") && m.isThere(folder) && !m.isThere(target) && m.renames(folder, target) {
				m.follows(folder, target)
			}
		case 12:
			m.setTime(name)
		case 13, 14: // as rsync -t
			from := path.Join(path.Dir(name), ".new")
			if !m.writes(from, "wcx", text, 0) {
				continue
			}
			if m.setTime(from); m.random.IntN(6) == 0 {
				time.Sleep(2500 * time.Millisecond)
			}
			if m.over(from, name) {
				m.loses(name)
				m.follows(from, name)
			}
		case 15, 16, 17:
			o, err := m.openFor(m.step+1000, name, "w")
			f, diskErr := os.OpenFile(m.on(name), os.O_RDWR, 0)
			m.log = append(m.log, fmt.Sprintf("open %s: %v", name, diskErr))
			if textOfError(err) != textOfError(diskErr) {
				m.Errorf("open %s: %v, and on a disk %v\n%s", name, err, diskErr, strings.Join(m.log[max(0, len(m.log)-40):], "\n"))
			} else if err == nil {
				m.open = append(m.open, pairOfFiles{name, o, f})
			}
		default:
			if len(m.open) > 0 {
				m.goesOn(m.random.IntN(len(m.open)), text)
			}
		}
		if !m.isFolder(name) {
			m.reads(name)
		}
		if m.step%5 == 0 {
			m.everything()
		}
		if m.random.IntN(12) == 0 {
			time.Sleep(time.Duration(m.random.IntN(3000)) * time.Millisecond)
		}
	}
	for len(m.open) > 0 {
		m.closes(0)
	}
	if m.Failed() {
		return
	}
	m.everything()
	if left := m.to.sent(m.T); len(left) > 0 {
		m.Errorf("not sent: %+v", left)
	}
	if got, want := filesIn(m.T, m.root), filesIn(m.T, m.disk); !maps.Equal(got, want) {
		for name := range want {
			if got[name] != want[name] {
				m.Errorf("%s has %d bytes at the server, and %d on a disk", name, len(got[name]), len(want[name]))
			}
		}
		m.Errorf("the server has %q, and the disk %q\n%s", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)), strings.Join(m.log, "\n"))
	}
	m.everything()
}

func (m *writeModel) isFolder(name string) bool {
	info, err := os.Stat(m.on(name))
	return err == nil && info.IsDir()
}

// over gives a file the name of another one. What a program writes into that one afterwards gets the name of a conflict, as on Linux, and on a disk nobody finds
// it. The client can still have something of it that was written before. So whoever has it open to write only goes on reading.
func (m *writeModel) over(from, to string) bool {
	for _, p := range m.open {
		if p.name == to && from != to && m.isThere(from) {
			m.both("sync the open "+p.name, func() (string, error) { return "", p.o.sync() }, func() (string, error) { return "", p.f.Sync() })
		}
	}
	return m.renames(from, to)
}

// loses is for a file that has lost its name, to another one or because it was deleted. Its program can still read it, and closes it.
func (m *writeModel) loses(name string) {
	for i := len(m.open) - 1; i >= 0; i-- {
		if m.open[i].name == name {
			m.open[i].name = ""
			if m.random.IntN(2) == 0 {
				m.readsOpen(m.open[i])
			}
			m.closes(i)
		}
	}
}

func (m *writeModel) follows(from, to string) {
	for i := range m.open {
		if is := &m.open[i]; is.name == from {
			is.name = to
		} else if rest, isBelow := strings.CutPrefix(is.name, from+"/"); isBelow {
			is.name = to + "/" + rest
		}
	}
}

func (m *writeModel) readsOpen(p pairOfFiles) {
	m.both("read the open "+p.name, func() (string, error) { return p.o.read(1<<20, 0) }, func() (string, error) {
		text, err := io.ReadAll(io.NewSectionReader(p.f, 0, 1<<20))
		return string(text), err
	})
}

func (m *writeModel) closes(i int) {
	p := m.open[i]
	m.open = slices.Delete(m.open, i, i+1)
	m.both("close "+p.name, func() (string, error) { return "", p.o.close() }, func() (string, error) { return "", p.f.Close() })
}

// goesOn lets a program do something with a file that it has open.
func (m *writeModel) goesOn(i int, text string) {
	p := m.open[i]
	switch m.random.IntN(5) {
	case 0:
		at := pick(m, []int64{0, 100, 9000})
		m.both(fmt.Sprintf("write %d bytes into the open %s at %d", len(text), p.name, at), func() (string, error) {
			p.o.at = uint64(at)
			return "", p.o.write([]byte(text))
		}, func() (string, error) { _, err := p.f.WriteAt([]byte(text), at); return "", err })
	case 1:
		m.readsOpen(p)
	case 2:
		m.both("size of the open "+p.name, func() (string, error) { size, err := p.o.size(); return fmt.Sprint(size), err }, func() (string, error) {
			info, err := p.f.Stat()
			return fmt.Sprint(info.Size()), err
		})
	case 3:
		m.both("sync the open "+p.name, func() (string, error) { return "", p.o.sync() }, func() (string, error) { return "", p.f.Sync() })
	default:
		m.closes(i)
	}
}

// people gives something in the volume another name in the window, as "filebridge rename" does it.
func (m *writeModel) people(from, to string) {
	m.Helper()
	folder := wire.Location{Connection: m.to.id, Path: strings.TrimPrefix(path.Dir("/"+to), "/")}
	t, err := servers.queue.Create(m.Context(), wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(wire.Location{Connection: m.to.id, Path: from}),
		Target: &folder, Name: path.Base(to), OnConflict: wire.Fail})
	for end := time.Now().Add(time.Minute); err == nil && t.State != wire.TransferFinished; time.Sleep(10 * time.Millisecond) {
		if t, err = servers.queue.Get(m.Context(), t.ID); err == nil && time.Now().After(end) {
			err = fmt.Errorf("it is still %s", t.State)
		}
	}
	if err = errors.Join(err, os.Rename(m.on(from), m.on(to))); err != nil {
		m.Fatalf("people rename %s to %s: %v", from, to, err)
	}
	m.log = append(m.log, fmt.Sprintf("people rename %s to %s", from, to))
}

// TestWritingWhereFilesChangePlaces is TestVolumeWhereFilesChangePlaces for this client: files with the same size and the same time take each other's places,
// also with their folders, and in between people do the same in the window. FILEBRIDGE_WRITE_SEEDS chooses the runs.
func TestWritingWhereFilesChangePlaces(t *testing.T) {
	first, last := 0, 4
	if from, to, ok := strings.Cut(os.Getenv("FILEBRIDGE_WRITE_SEEDS"), "-"); ok {
		first, _ = strconv.Atoi(from)
		last, _ = strconv.Atoi(to)
	}
	files := []string{"d1/a", "d1/b", "d1/c", "d2/a", "d2/b", "d2/c"}
	for seed := first; seed < last; seed++ {
		t.Run(strconv.Itoa(seed), func(t *testing.T) {
			t.Parallel()
			packed, has := time.Date(2021, 2, 3, 4, 5, 6, 0, time.UTC), map[string]string{}
			for i, name := range files {
				has[name] = fmt.Sprintf("%02d\n", 90+i)
			}
			m := &writeModel{saving: newSaving(t, testssh.Config{}, has), disk: t.TempDir(), random: rand.New(rand.NewPCG(uint64(seed), 11))}
			for name, text := range has {
				m.put(name, text, packed)
				if err := errors.Join(os.MkdirAll(filepath.Dir(m.on(name)), 0o700), os.WriteFile(m.on(name), []byte(text), 0o600), os.Chtimes(m.on(name), packed, packed)); err != nil {
					t.Fatal(err)
				}
			}
			for round := range 4 {
				if round > 0 {
					m.to.sent(t)
					if one, two := "d1", "d2"; m.random.IntN(2) == 0 {
						m.people(one, "t")
						m.people(two, one)
						m.people("t", two)
					} else if one, two = "d1/a", "d1/b"; m.isThere(one) && m.isThere(two) {
						m.people(one, "d1/t")
						m.people(two, one)
						m.people("d1/t", two)
					}
					time.Sleep(1100 * time.Millisecond) // so long, the client shows what was there
					// Nobody knows which program has read what, so what people have done is a change for all of them, until one has read it.
					for _, name := range files {
						m.reads(name)
					}
				}
				for m.step = range 12 {
					m.changesPlaces(round, pick(m, files), pick(m, files), packed)
				}
				if left := m.to.sent(t); len(left) > 0 {
					t.Errorf("not sent: %+v", left)
				}
				if got, want := filesIn(t, m.root), filesIn(t, m.disk); !maps.Equal(got, want) {
					t.Errorf("round %d: the server has %q, and the disk %q\n%s", round, got, want, strings.Join(m.log, "\n"))
				}
				if t.Failed() {
					return
				}
			}
		})
	}
}

func (m *writeModel) changesPlaces(round int, one, two string, packed time.Time) {
	swaps := func(one, two string) {
		m.renames(one, "t")
		m.renames(two, one)
		m.renames("t", two)
	}
	isBoth := one != two && m.isThere(one) && m.isThere(two)
	setTime := func(at time.Time) {
		m.both("a time for "+one, func() (string, error) { return "", m.setsTime(one, at) }, func() (string, error) { return "", os.Chtimes(m.on(one), at, at) })
	}
	if m.random.IntN(6) == 0 {
		time.Sleep(1100 * time.Millisecond)
	}
	switch m.random.IntN(11) {
	case 0, 1, 2:
		if isBoth {
			swaps(one, two)
		}
	case 3:
		swaps("d1", "d2")
	case 4:
		if one != two && m.isThere(one) {
			if m.isThere(two) {
				m.both("remove "+two, func() (string, error) { return "", m.remove(two) }, func() (string, error) { return "", os.Remove(m.on(two)) })
			}
			m.renames(one, two)
		}
	case 5:
		if isBoth {
			m.renames(one, two)
		}
	case 6:
		m.both("remove "+one, func() (string, error) { return "", m.remove(one) }, func() (string, error) { return "", os.Remove(m.on(one)) })
	case 7:
		if m.isThere(one) {
			m.writes(one, "ac", fmt.Sprintln(m.step), 0)
		}
	case 8:
		m.writes(one, "wct", fmt.Sprintf("%d%d\n", round, m.step), 0)
		setTime(packed)
	case 9:
		if m.isThere(one) {
			setTime(packed.Add(time.Duration(m.step%2) * time.Hour))
		}
	}
	m.reads(two)
}
