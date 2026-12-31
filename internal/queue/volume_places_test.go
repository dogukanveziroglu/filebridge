package queue

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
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
	common := volume.NewCommon(volume.Sure(lensedFiles{b.layer, shownFiles{b.files}}, of.tops...), b.Service)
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

// shown returns what programs find in a volume, without its folders.
func (p *placesBench) shown(v volume.Writable) map[string]string {
	p.t.Helper()
	files := map[string]string{}
	all, err := v.List(p.t.Context(), v.Root())
	if err != nil {
		p.t.Fatal(err)
	}
	for _, is := range all {
		f, err := v.Open(p.t.Context(), is.Node)
		if err != nil {
			p.t.Fatal(err)
		}
		files[is.Name], _ = contentOf(p.t.Context(), f)
		f.Close()
	}
	return files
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

// everything returns what the server has, also in its trash.
func (p *placesBench) everything() (all []string) {
	p.files.set(func() {
		for _, d := range p.files.servers[there].files {
			all = append(all, d.text)
		}
	})
	return all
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
						if after == 1 { // the first one has made a file at the old name, and the second one has replaced that
							all = p.everything()
						}
						if !slices.Contains(all, "91") || !slices.Contains(all, "90 more") || isSwapped != (now["a"+below] == "91") || !isSwapped && after != 1 {
							t.Errorf("the server has %q", now)
						}
					})
				})
			}
		}
	}
}

// A list takes three seconds, so it is good for half a minute. What a program saves meanwhile in one volume, or people put there, is in the list of the other
// ones as soon as the server has it: a new file, and one that gets the name of a conflict because another program has given its own to something else.
func TestVolumesShowWhatIsNew(t *testing.T) {
	for name, of := range onePlace {
		for _, how := range []string{"a program makes it", "it is a conflict", "people copy it"} {
			for from := range of.tops {
				if len(of.tops) == 1 && how != "people copy it" {
					continue // as in every other test
				}
				t.Run(fmt.Sprintf("%s, %s in %s", name, how, of.tops[from].Connection), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						p := newPlaces(t, name)
						p.puts("a", "90")
						p.puts("b", "91")
						p.put(here, "new", "new")
						p.files.set(func() {
							p.files.hook = func(_ context.Context, call string) error {
								if strings.HasPrefix(call, "list "+there) {
									time.Sleep(3 * time.Second)
								}
								return nil
							}
						})
						time.Sleep(time.Minute)
						in := (from + 1) % len(of.tops)
						var f volume.File
						if how == "it is a conflict" {
							f = p.opens(from, "a", volume.Access{Write: true, Append: true}, volume.Program{PID: 7, Start: time.Now()})
						}
						for i, v := range p.views {
							if got := p.shown(v); len(got) != 2 {
								t.Fatalf("volume %d shows %q", i, got)
							}
						}
						want := "new"
						switch how {
						case "a program makes it":
							f = p.opens(from, "new", volume.Access{Write: true}, volume.Program{PID: 7, Start: time.Now()})
							p.writes(f, want, 0)
							f.Close()
						case "it is a conflict":
							for _, step := range [][2]string{{"a", "t"}, {"b", "a"}, {"t", "b"}} {
								if !p.renames(in, step[0], step[1], volume.Program{PID: 8, Start: time.Now()}) {
									t.Fatalf("%s is still there", step[1])
								}
							}
							want = "90 more"
							p.writes(f, " more", volume.AtEnd)
							f.Close()
						default:
							p.finish(p.create(wire.Skip, p.tops[from], at(here, "new")).ID)
						}
						for begun := time.Now(); !slices.Contains(slices.Collect(maps.Values(p.now(""))), want); time.Sleep(100 * time.Millisecond) {
							if time.Since(begun) > 20*time.Second {
								t.Fatalf("the server has %q", p.now(""))
							}
						}
						synctest.Wait() // until the volumes have heard of it
						for i, v := range p.views {
							if got, is := p.shown(v), p.now(""); !maps.Equal(got, is) {
								t.Errorf("volume %d shows %q, and the server has %q", i, got, is)
							}
						}
					})
				})
			}
		}
	}
}

// A program saves a new file beside one that people or programs take away before that is sent, through whichever connection. The folder is still the right
// one, so the file is sent. But if somebody at another computer has done that, another disk can be in its place, and the file waits.
func TestVolumesSendBesideWhatWasTakenAway(t *testing.T) {
	for name, of := range onePlace {
		for _, isLate := range []bool{false, true} {
			in := len(of.tops) - 1 // and the program is in the first one
			for who, isSent := range map[string]bool{"people delete it": true, "people move it": true, "a program deletes it": true, "a program moves it": true, "somebody else deletes it": false,
				"somebody else deletes it after people have put it back": false} {
				if isLate && !isSent {
					continue // then it is another folder, or was one before
				}
				t.Run(fmt.Sprintf("%s, %s in %s, before the program has begun: %v", name, who, of.tops[in].Connection, isLate), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						p := newPlaces(t, name)
						p.puts("d/beside", "old")
						p.puts("more/x", "old")
						time.Sleep(time.Minute)
						folder := func(v volume.Writable, name string) volume.Node {
							n, err := v.Look(t.Context(), v.Root(), name)
							if err != nil {
								t.Fatal(err)
							}
							return n
						}
						if all, err := p.views[0].List(t.Context(), folder(p.views[0], "d")); err != nil || len(all) != 1 {
							t.Fatalf("%v, %v", all, err)
						}
						var f volume.File
						begins := func() {
							var err error
							if f, err = p.views[0].Create(t.Context(), folder(p.views[0], "d"), "new", volume.Access{Mode: 0o644}, volume.Program{PID: 7, Start: time.Now()}); err != nil {
								t.Fatal(err)
							}
							p.writes(f, "new", 0)
						}
						if !isLate {
							begins()
						}
						var err error
						v, two := p.views[in], volume.Program{PID: 8, Start: time.Now()}
						atServer := p.keyOf("d/beside").Path
						switch is := p.placeIn(v, "d/beside"); who {
						case "people delete it":
							p.finish(p.remove(is).ID)
						case "somebody else deletes it after people have put it back":
							p.finish(p.remove(is).ID)
							p.restoreAll()
							p.files.set(func() { delete(p.files.servers[there].files, atServer) })
						case "people move it":
							p.finish(p.move(p.placeIn(v, "more"), is).ID)
						case "a program deletes it":
							err = v.Remove(t.Context(), folder(v, "d"), "beside", two)
						case "a program moves it":
							err = v.Rename(t.Context(), folder(v, "d"), "beside", folder(v, "more"), "beside", false, two)
						default:
							p.files.set(func() { delete(p.files.servers[there].files, atServer) })
						}
						if err != nil {
							t.Fatal(err)
						}
						if isLate {
							synctest.Wait() // until the volumes have heard of it
							begins()
						}
						f.Close()
						time.Sleep(10 * time.Minute)
						if now := p.now(""); (now["d/new"] == "new") != isSent {
							t.Errorf("the server has %q", now)
						}
					})
				})
			}
		}
	}
}

// People take the only file beside another one away and bring it back, or replace it, and somebody else has deleted the other one, which a program opens
// before that or after it. What that saves is sent, because the file beside it shows that the folder is the right one.
func TestVolumesSendBesideWhatIsBack(t *testing.T) {
	for _, name := range []string{"itself", "plain", "hidden names"} {
		for what, isLate := range map[string]bool{"moved away and back": false, "moved away and back before": true, "deleted and put back before": true, "replaced before": true} {
			t.Run(name+", "+what, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					p := newPlaces(t, name)
					for _, path := range []string{"d/a", "d/beside", "more/x"} {
						p.puts(path, "old")
					}
					p.put(here, "beside", "old")
					time.Sleep(time.Minute)
					if folder, err := p.views[0].Look(t.Context(), p.views[0].Root(), "d"); err != nil {
						t.Fatal(err)
					} else if all, err := p.views[0].List(t.Context(), folder); err != nil || len(all) != 2 {
						t.Fatalf("%v, %v", all, err)
					}
					var f volume.File
					opens := func() {
						f = p.opens(0, "d/a", volume.Access{Write: true}, volume.Program{PID: 7, Start: time.Now()})
					}
					if !isLate {
						opens()
					}
					in := func(path string) wire.Location { return p.placeIn(p.views[len(p.views)-1], path) }
					switch what {
					case "deleted and put back before":
						p.finish(p.remove(in("d/beside")).ID)
						p.finish(p.restoreOne(in("d/beside").Path).ID)
					case "replaced before":
						p.finish(p.create(wire.Replace, in("d"), at(here, "beside")).ID)
					default:
						p.finish(p.move(in("more"), in("d/beside")).ID)
						p.finish(p.move(in("d"), in("more/beside")).ID)
					}
					if isLate {
						synctest.Wait() // until the volumes have heard of it
						opens()
					}
					stored := p.keyOf("d/a").Path
					p.files.set(func() { delete(p.files.servers[there].files, stored) })
					p.writes(f, "new", 0)
					f.Close()
					time.Sleep(10 * time.Minute)
					if now := p.now("d/"); now["a"] != "new" || now["beside"] != "old" {
						t.Errorf("the server has %q", now)
					}
				})
			})
		}
	}
}

// A program makes a file that the server does not have yet, because it is still open or there is no connection. Another one looks at it, and then it gets
// another name. Somebody else puts a file of the first name there, and the new file gets that name again. What the programs have seen under it is the new file
// itself, and not theirs. So it is a conflict, and the new file does not wait for itself. The same with two files that swap their names.
func TestVolumesSendWhatHasItsNameBack(t *testing.T) {
	for _, isOpen := range []bool{true, false} {
		for name, gives := range map[string]func(p *placesBench, one, other volume.Program){
			"the one that has seen it gives it back": func(p *placesBench, _, other volume.Program) { p.renames(0, "x", "a", other) },
			"over what that one has saved since": func(p *placesBench, one, other volume.Program) {
				f := p.opens(0, "a", volume.Access{Write: true, Empty: true}, other)
				p.writes(f, "between", 0)
				f.Close()
				p.renames(0, "x", "a", one)
			},
			"they swap their names": func(p *placesBench, one, other volume.Program) {
				p.renames(0, "x", "b", other)
				p.renames(0, "y", "a", other)
			},
		} {
			t.Run(fmt.Sprintf("%s, open: %v", name, isOpen), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					p := newPlaces(t, "itself")
					one, other := volume.Program{PID: 7, Start: time.Now()}, volume.Program{PID: 8, Start: time.Now()}
					var open []volume.File
					for _, name := range []string{"a", "b"} {
						f := p.opens(0, name, volume.Access{Write: true}, one)
						if p.writes(f, "our "+name, 0); isOpen {
							open = append(open, f)
						} else {
							f.Close()
						}
						p.opens(0, name, volume.Access{}, other).Close()
					}
					p.renames(0, "a", "x", one)
					p.renames(0, "b", "y", one)
					p.puts("a", "their a")
					p.puts("b", "their b")
					time.Sleep(time.Second)
					gives(p, one, other)
					for _, f := range open {
						f.Close()
					}
					time.Sleep(time.Hour)
					all := p.now("")
					if all["a"] != "their a" || all["b"] != "their b" {
						t.Errorf("their files are %q", all)
					}
					for _, ours := range []string{"our a", "our b"} {
						if !slices.Contains(slices.Collect(maps.Values(all)), ours) {
							t.Errorf("%q was never sent: %q", ours, all)
						}
					}
					if shown := p.shown(p.views[0]); !maps.Equal(shown, all) {
						t.Errorf("programs see %q, and the server has %q", shown, all)
					}
				})
			})
		}
	}
}

// An engine before this one has written down changes that wait for themselves, or for each other. The next one sends them. If somebody else has a file there,
// they are conflicts, because nobody knows what their programs have seen.
func TestProgramHasSavedWhatWaitsForItself(t *testing.T) {
	for name, before := range map[string][]int{"itself": {0}, "two": {1, 0}, "three": {1, 2, 0}, "one behind two": {1, 0, 0}, "a version that is gone": {9}, "nobody else": {1, 0}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				isAlone := name == "nobody else"
				p := withPrograms(t)
				p.put(there, "docs/z", "z")
				p.files.set(func() { p.files.servers[there].down = errUnreachable })
				var numbers []int64
				for i := range before {
					numbers = append(numbers, p.save(fmt.Sprint("docs/", i), fmt.Sprint("ours ", i), nil, "z"))
				}
				for i, n := range before {
					version := 1000
					if n < len(numbers) {
						version = p.count("SELECT whole FROM changes WHERE n = ?", numbers[n])
					}
					p.exec("UPDATE changes SET base = ? WHERE n = ?", fmt.Sprintf(`{"size":0,"version":%d}`, version), numbers[i])
				}
				time.Sleep(10 * time.Minute)
				p.crashes()
				p.files.set(func() { p.files.servers[there].down = nil })
				for i := range before {
					if !isAlone {
						p.put(there, fmt.Sprint("docs/", i), fmt.Sprint("theirs ", i))
					}
				}
				time.Sleep(10 * time.Minute)
				p.settled()
				if left := p.list(); len(left) > 0 {
					t.Errorf("not sent: %q", left)
				}
				p.files.set(func() {
					texts := map[string]string{}
					for path, d := range p.files.servers[there].files {
						texts[d.text] = path
					}
					for i := range before {
						is, path := texts[fmt.Sprint("ours ", i)], fmt.Sprint("docs/", i)
						if isAlone && is != path || !isAlone && (!strings.HasPrefix(is, path+" (conflict ") || texts[fmt.Sprint("theirs ", i)] != path) {
							t.Errorf("the server has %q", texts)
						}
					}
				})
			})
		})
	}
}

// People take the only file of a folder away while a program has it open, or a program does it through another connection. What the first one saves is sent
// all the same. But if somebody at another computer has taken it away, also later or after people have put it back, another disk can be in its place, and
// the file waits.
func TestVolumesSendWhatWasTakenAway(t *testing.T) {
	for _, name := range []string{"itself", "plain", "hidden names"} {
		for i, who := range []string{"people delete it", "people move it", "a program moves it", "somebody else deletes it", "people put it back", "people move it back", "people copy another one there"} {
			in := len(onePlace[name].tops) - 1 // and the program is in the first one
			if in == 0 && who == "a program moves it" {
				continue // then the file goes along
			}
			t.Run(name+", "+who, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					p := newPlaces(t, name)
					p.puts("d/a", "old")
					p.puts("more/x", "old")
					time.Sleep(time.Minute)
					goesAtTheServer := func() {
						stored := p.keyOf("d/a").Path
						p.files.set(func() { delete(p.files.servers[there].files, stored) })
					}
					one := volume.Program{PID: 7, Start: time.Now()}
					f := p.opens(0, "d/a", volume.Access{Write: true}, one)
					v := p.views[in]
					waits := i > 2
					switch is := p.placeIn(v, "d/a"); who {
					case "people delete it":
						p.finish(p.remove(is).ID)
					case "people put it back":
						p.finish(p.remove(is).ID)
						p.restoreAll()
						goesAtTheServer()
					case "people move it back":
						p.finish(p.move(p.placeIn(v, "more"), is).ID)
						p.finish(p.move(p.placeIn(v, "d"), p.placeIn(v, "more/a")).ID)
						goesAtTheServer()
					case "people copy another one there":
						p.puts("other/a", "another")
						p.finish(p.remove(is).ID)
						p.finish(p.create("", p.placeIn(v, "d"), p.placeIn(v, "other/a")).ID)
						goesAtTheServer()
					case "people move it":
						p.finish(p.move(p.placeIn(v, "more"), is).ID)
					case "a program moves it":
						d, err := v.Look(t.Context(), v.Root(), "d")
						more, moreErr := v.Look(t.Context(), v.Root(), "more")
						if err = cmp.Or(err, moreErr); err != nil {
							t.Fatal(err)
						}
						if err := v.Rename(t.Context(), d, "a", more, "a", false, volume.Program{PID: 8, Start: time.Now()}); err != nil {
							t.Fatal(err)
						}
					default:
						goesAtTheServer()
					}
					synctest.Wait()
					if i%2 == 0 {
						if err := f.Truncate(t.Context(), 0); err != nil {
							t.Fatal(err)
						}
					}
					saves := func(text string) string {
						p.writes(f, text, 0)
						f.Close()
						time.Sleep(10 * time.Minute)
						return p.now("d/")["a"]
					}
					if waits {
						if got := saves("new"); got != "" {
							t.Errorf("the server has %q", got)
						}
						return
					}
					if got := saves("new"); got != "new" {
						t.Errorf("the server has %q", got)
					}
					f = p.opens(0, "d/a", volume.Access{Write: true}, one)
					goesAtTheServer()
					if got := saves("more"); got != "" {
						t.Errorf("after somebody else has deleted it, the server has %q", got)
					}
				})
			})
		}
	}
}

// Programs work with the same few files in volumes that show them through different connections, all at once, and most files have one size and one time. All
// of it is random. Whatever they have saved is at the server afterwards, or in its trash, and each volume shows what the server has. FILEBRIDGE_MODEL_RUNS
// sets the number of runs, and FILEBRIDGE_MODEL_FIRST the first one.
func TestVolumesAtRandom(t *testing.T) {
	first, _ := strconv.Atoi(os.Getenv("FILEBRIDGE_MODEL_FIRST"))
	runs, err := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_RUNS"), "40"))
	if err != nil {
		t.Fatal(err)
	}
	all := slices.Sorted(maps.Keys(onePlace))
	for seed := first; seed < first+runs; seed++ {
		name := all[seed%len(all)]
		t.Run(fmt.Sprintf("seed=%d, %s", seed, name), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { placesAtRandom(t, newPlaces(t, name), rand.New(rand.NewPCG(uint64(seed), 77))) })
		})
	}
}

func placesAtRandom(t *testing.T, p *placesBench, random *rand.Rand) {
	type opened struct {
		volume.File
		view   int
		text   string // what it gets later
		isGone bool   // deleted through its own connection, so what it gets then has no place, as on a disk
	}
	var said []string
	var open []opened
	names, saved, used := []string{"a", "b", "c"}, map[string]bool{}, map[int]time.Time{}
	for i, name := range names {
		text := fmt.Sprintf("[%d]", 90+i)
		p.puts(name, text)
		saved[text] = true
	}
	time.Sleep(time.Minute)
	for n := range 25 {
		in := random.IntN(len(p.views))
		// What a program replaces before it was sent is nowhere, as on a disk. So each volume rests until that is over, and only the others are faster.
		time.Sleep(max(time.Duration(random.IntN(3000))*time.Millisecond, 10*time.Second-time.Since(used[in])))
		v, by, text := p.views[in], volume.Program{PID: 7 + random.IntN(3), Start: time.Unix(1, 0)}, fmt.Sprintf("[%02d]", n)
		one, two := names[random.IntN(3)], append(names, "t")[random.IntN(4)]
		opens := func(how volume.Access) (f volume.File, err error) {
			for range 5 { // as the system does it
				var is volume.Node
				if is, err = v.Look(t.Context(), v.Root(), one); err == nil {
					f, err = v.OpenFor(t.Context(), is, how, by)
				} else if wire.CodeOf(err) == wire.CodePathNotFound && how.Write {
					f, err = v.Create(t.Context(), v.Root(), one, volume.Access{Mode: 0o644, Append: how.Append}, by)
				}
				if err == nil || wire.CodeOf(err) != wire.CodeChanged {
					break
				}
			}
			return f, err
		}
		closes := func(f volume.File, text string, err error) error {
			if err == nil {
				err = f.Flush()
			}
			saved[text] = saved[text] || err == nil
			f.Close()
			return err
		}
		gives := func(from, to string) {
			err := v.Rename(t.Context(), v.Root(), from, v.Root(), to, false, by)
			said = append(said, fmt.Sprintf("volume %d, program %d: %s gets the name %s, %v", in, by.PID, from, to, err))
		}
		var err error
		var what string
		switch random.IntN(9) {
		case 0, 1:
			f, openErr := opens(volume.Access{Write: true, Empty: true})
			if err = openErr; err == nil {
				p.writes(f, text, 0)
				if random.IntN(2) == 0 {
					err = f.SetTime(t.Context(), time.Date(1999, 1, 2, 3, 4, 5, 0, time.UTC))
				}
				err = closes(f, text, err)
			}
			what = "saves " + text + " in " + one
		case 2:
			f, openErr := opens(volume.Access{Write: true, Append: true})
			if err = openErr; err == nil {
				p.writes(f, text, volume.AtEnd)
				err = closes(f, text, nil)
			}
			what = "adds " + text + " to " + one
		case 3:
			if len(open) == 0 {
				f, openErr := opens(volume.Access{Write: true, Append: true})
				if err = openErr; err == nil {
					open = append(open, opened{File: f, view: in, text: text})
				}
				what = "opens " + one + " for " + text
				break
			}
			f := open[0]
			_, _, err = f.Write(t.Context(), []byte(f.text), volume.AtEnd)
			if err = closes(f, f.text, err); f.isGone {
				delete(saved, f.text)
			}
			open, in, what = open[1:], f.view, fmt.Sprintf("adds %s to what is open in volume %d", f.text, f.view)
		case 4, 5:
			gives(one, two)
		case 6:
			if err = v.Remove(t.Context(), v.Root(), one, by); err == nil {
				for i := range open {
					open[i].isGone = open[i].isGone || open[i].view == in
				}
			}
			what = "deletes " + one
		case 7:
			f, openErr := opens(volume.Access{})
			if err = openErr; err == nil {
				what, err = contentOf(t.Context(), f)
				f.Close()
			}
			what = "reads " + one + ": " + what
		case 8:
			for _, step := range [][2]string{{one, "x"}, {two, one}, {"x", two}} {
				gives(step[0], step[1])
				time.Sleep(time.Duration(random.IntN(3)) * time.Second)
			}
		}
		if used[in] = time.Now(); what != "" {
			said = append(said, fmt.Sprintf("volume %d, program %d %s: %v", in, by.PID, what, err))
		}
	}
	for _, f := range open {
		f.Close()
	}
	time.Sleep(time.Hour)
	var everything []string
	p.files.set(func() {
		for path, d := range p.files.servers[there].files {
			everything = append(everything, path+": "+d.text)
		}
	})
	for text, isSaved := range saved {
		if isSaved && !slices.ContainsFunc(everything, func(file string) bool { return strings.Contains(file, text) }) {
			t.Errorf("%s was saved, and the server does not have it", text)
		}
	}
	now := p.now("")
	for i, v := range p.views {
		if shown := p.shown(v); !maps.Equal(shown, now) {
			t.Errorf("volume %d shows %q, and the server has %q", i, shown, now)
		}
	}
	if t.Failed() {
		slices.Sort(everything)
		t.Logf("%s\nThe server has\n%s", strings.Join(said, "\n"), strings.Join(everything, "\n"))
	}
}
