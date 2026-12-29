package queue

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/testspool"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has volumes that show one folder of a server through different connections, with one core, as in the program.

// onePlace are such connections, and the folder that each volume shows. All of these have the same files.
var onePlace = map[string]struct {
	lenses []string
	tops   []wire.Location
}{
	"itself":         {nil, []wire.Location{at(there, "")}},
	"plain":          {[]string{"a alias c_1:in", "both combine p=c_1:in q=c_2:"}, []wire.Location{at(there, "in"), at("a", ""), at("both", "p")}},
	"hidden names":   {[]string{"v crypt c_1:in", "a alias v:", "both combine p=a: q=c_2:"}, []wire.Location{at("v", ""), at("a", ""), at("both", "p")}},
	"readable names": {[]string{"v readable c_1:in", "a alias v:"}, []wire.Location{at("v", ""), at("a", "")}},
	"opened twice":   {[]string{"v crypt c_1:in", "w crypt c_1:in"}, []wire.Location{at("v", ""), at("w", "")}},
	"in another one": {[]string{"o readable c_1:in", "v crypt o:x", "both combine p=v: q=c_2:"}, []wire.Location{at("v", ""), at("both", "p")}},
}

// placesBench has a volume for each of these folders.
type placesBench struct {
	*bench
	tops  []wire.Location
	views []volume.Writable
}

func newPlaces(t *testing.T, name string) *placesBench {
	of := onePlace[name]
	b, _ := withLenses(t, []string{here, there, otherServer, wire.SpoolID}, of.lenses...)
	b.files.set(func() { b.files.hashes, b.files.servers[there].timeStep = true, time.Nanosecond })
	common := volume.NewCommon(lensedFiles{b.layer, shownFiles{b.files}}, b.Service)
	t.Cleanup(func() {
		common.Close()
		time.Sleep(2 * time.Second)
	})
	p := &placesBench{bench: b, tops: of.tops}
	with := &volume.Writing{DB: b.db, Spool: sharedSpool{testspool.New(), b.files, 0}, Steps: b.Steps(), MayWrite: func(wire.Location) error { return nil },
		KnowsModes: func(wire.Location) bool { return false }, IsKept: func(string) bool { return false }}
	for i, top := range of.tops {
		id := fmt.Sprintf("vol_%d", i)
		b.exec("INSERT INTO volumes (id, connection, path, name, name_key, place, ours, read_only, at_start, created_at) VALUES (?, ?, ?, ?, ?, ?, 1, 0, 1, 1)", id, top.Connection, top.Path, id, id, "/"+id)
		p.views = append(p.views, volume.NewWritable(common, with, id, top, func(name string) string { return name }, func(string) {}))
	}
	return p
}

// placeIn returns where a volume has something.
func (p *placesBench) placeIn(v volume.Writable, path string) wire.Location {
	top := p.tops[slices.Index(p.views, v)]
	return at(top.Connection, join(top.Path, path))
}

// stored returns the place of a file at the server, as the calls there have it.
func (p *placesBench) stored(path string) string {
	is := p.keyOf(path)
	return is.Connection + ":" + is.Path
}

func (p *placesBench) keyOf(path string) lens.Place {
	is, err := p.layer.Below(p.t.Context(), p.placeIn(p.views[0], path), wire.File)
	if err != nil {
		p.t.Fatal(err)
	}
	return is
}

// puts lets somebody else save a file with one time that all have, as those from an archive.
func (p *placesBench) puts(path, text string) {
	is := p.keyOf(path)
	p.put(is.Connection, is.Path, seal(is, text))
	p.files.set(func() {
		p.files.servers[is.Connection].files[is.Path].mtime = time.Date(1999, 1, 2, 3, 4, 5, 0, time.UTC)
	})
}

// now returns the files that the server has in this folder below a path, which is empty or ends with /.
func (p *placesBench) now(below string) map[string]string {
	all := map[string]string{}
	top := p.tops[0]
	for path, text := range p.layer.at(p.t, top.Connection) {
		if name, isIn := strings.CutPrefix(path, join(top.Path, below)); isIn && name != "" && !strings.HasSuffix(name, "/") {
			all[strings.TrimPrefix(name, "/")] = text
		}
	}
	return all
}

// opens opens a file, or makes it to write. As the system does it, it looks again if that is another one meanwhile.
func (p *placesBench) opens(view int, path string, how volume.Access, by volume.Program) volume.File {
	p.t.Helper()
	v := p.views[view]
	above, name := split(path)
	for range 5 {
		folder := v.Root()
		if above != "" {
			var err error
			if folder, err = v.Look(p.t.Context(), folder, above); err != nil {
				p.t.Fatal(err)
			}
		}
		var f volume.File
		n, err := v.Look(p.t.Context(), folder, name)
		if err != nil && wire.CodeOf(err) == wire.CodePathNotFound && how.Write {
			f, err = v.Create(p.t.Context(), folder, name, volume.Access{Mode: 0o644}, by)
		} else if err == nil {
			f, err = v.OpenFor(p.t.Context(), n, how, by)
		}
		if err == nil {
			return f
		} else if wire.CodeOf(err) != wire.CodeChanged {
			p.t.Fatal(err)
		}
	}
	p.t.Fatalf("%s is another file each time", path)
	return nil
}

func (p *placesBench) writes(f volume.File, text string, at int64) {
	p.t.Helper()
	if _, _, err := f.Write(p.t.Context(), []byte(text), at); err != nil {
		p.t.Fatal(err)
	}
}

// renames waits as long as something that a program has saved in another volume is still to be sent there. It is false if the server had to replace
// something.
func (p *placesBench) renames(view int, from, to string, by volume.Program) bool {
	p.t.Helper()
	v := p.views[view]
	for range 10 {
		err := v.Rename(p.t.Context(), v.Root(), from, v.Root(), to, false, by)
		if err == nil || wire.CodeOf(err) == wire.CodeExists {
			return err == nil
		} else if wire.CodeOf(err) != wire.CodeInUse {
			p.t.Fatal(err)
		}
		time.Sleep(10 * time.Second)
	}
	p.t.Fatalf("%s can never get the name %s", from, to)
	return false
}

// A program knows a file in one volume, and in another one that shows the same folder through another connection, two files with one size and one time swap
// their names, or two folders with such files do. What the first one writes, whenever that is, goes to the file that it knows, or gets a name of its own, and
// never replaces the other one.
func TestVolumesSwapWhatIsKnown(t *testing.T) {
	packed := time.Date(1999, 1, 2, 3, 4, 5, 0, time.UTC)
	for name, of := range onePlace {
		if len(of.tops) == 1 {
			continue
		}
		for i, how := range []string{"appends to what it has open", "changes what it has open", "empties what it has open", "has read it", "has saved it"} {
			for n, after := range []int{3, 6, 1, 5} { // steps, and in between until the volumes have heard of them
				from, in := 0, len(of.tops)-1
				if (i+n)%2 == 0 {
					from, in = in, from
				}
				if name != "plain" && n > 1 {
					continue // the first two are those in which the other one has the place, and each key takes its time
				}
				below := "" // of what gets another name
				if after > 1 && i%2 == 1 {
					below = "/x"
				}
				t.Run(fmt.Sprintf("%s, a program %s in %s, after %d steps in %s with a%s", name, how, of.tops[in].Connection, after, of.tops[from].Connection, below), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						p := newPlaces(t, name)
						p.puts("a"+below, "90")
						p.puts("b"+below, "91")
						time.Sleep(time.Minute)
						one, two := volume.Program{PID: 7, Start: time.Now()}, volume.Program{PID: 8, Start: time.Now()}
						f := p.opens(in, "a"+below, volume.Access{Write: how != "has read it", Append: how == "appends to what it has open"}, one)
						if text, err := contentOf(t.Context(), f); err != nil || text != "90" {
							t.Fatalf("it has %q, %v", text, err)
						}
						if how == "has saved it" {
							p.writes(f, "90", 0)
							if err := f.SetTime(t.Context(), packed); err != nil {
								t.Fatal(err)
							}
						}
						isOpen := strings.HasSuffix(how, "open")
						if !isOpen {
							f.Close()
							time.Sleep(time.Minute)
						}
						writes := func() {
							if !isOpen {
								f = p.opens(in, "a"+below, volume.Access{Write: true, Empty: true}, one)
							} else if how == "empties what it has open" {
								if err := f.Truncate(t.Context(), 0); err != nil {
									t.Fatal(err)
								}
							}
							switch how {
							case "appends to what it has open":
								p.writes(f, " more", volume.AtEnd)
							case "changes what it has open":
								p.writes(f, " more", 2)
							default:
								p.writes(f, "90 more", 0)
							}
							f.Close()
						}
						isSwapped := true
						for i, step := range [][2]string{{"a", "t"}, {"b", "a"}, {"t", "b"}} {
							isSwapped = isSwapped && p.renames(from, step[0], step[1], two)
							if 2*i+1 == after {
								writes()
							}
							time.Sleep(time.Second)
						}
						if after == 6 {
							writes()
						}
						time.Sleep(10 * time.Minute)
						now := p.now("")
						all := slices.Collect(maps.Values(now))
						if !slices.Contains(all, "91") || !slices.Contains(all, "90 more") || isSwapped != (now["a"+below] == "91") || !isSwapped && after != 1 {
							t.Errorf("the server has %q", now)
						}
					})
				})
			}
		}
	}
}
