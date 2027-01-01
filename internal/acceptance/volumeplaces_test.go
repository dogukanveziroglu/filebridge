//go:build unix

package acceptance

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// One place at a server can be seen through several connections, and each of them can be a mounted folder. Two files with one size and one time swap
// their names, by people or by a program, through one connection after the other, and a program saves another text of the same length. Every folder shows
// soon what is there now, although the system has kept what was there before, and nothing at the server tells the two apart.
func TestVolumesOverOnePlace(t *testing.T) {
	t.Parallel()
	for name, settings := range map[string][]map[string]string{
		"a plain folder": {}, "an encrypted folder": {nil}, "with readable names": {readableNames}, "one in another one": {nil, readableNames}, "the other way round": {readableNames, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, _ := startAtHome(t)
			// view is one of the connections, and how it shows a path that begins with "docs/".
			type view struct {
				connection string
				shows      func(at string) string
				isSealed   bool // behind an encrypted folder that has its own connection
				place      wire.Volume
			}
			server := onServer(e, t.TempDir())
			views := []*view{{connection: server, shows: func(at string) string { return at }, isSealed: len(settings) > 0}}
			builds := func(kind string, on ...wire.Reference) string {
				c, err := e.create(wire.NewConnection{Label: fmt.Sprintf("%s %d", kind, len(views)), Type: kind, BuildsOn: on})
				if err != nil {
					t.Fatal(err)
				}
				return c.ID
			}
			for i, with := range settings {
				last := views[len(views)-1]
				folder := fmt.Sprintf("vault %d", i)
				if err := e.do(http.MethodPost, "/v1/connections/"+last.connection+"/folders", wire.NewFolder{Path: folder}, nil); err != nil {
					t.Fatal(err)
				}
				connection, key := e.makeVault(wire.Reference{Connection: last.connection, Path: folder}, with)
				for _, below := range views {
					shows := below.shows
					below.shows = func(at string) string { return shows(folder + "/" + vault{key: key}.stored(at, false)) }
				}
				views = append(views, &view{connection: connection, shows: func(at string) string { return at }, isSealed: i < len(settings)-1})
			}
			top := views[len(views)-1].connection
			source := e.here()
			put(t, source.root, map[string]string{"docs/a": "the one\n", "docs/b": "another\n"})
			e.complete(e.copy("", wire.Location{Connection: top}, source.at("docs")))
			alias := builds("alias", wire.Reference{Connection: top, Path: "docs"})
			views = append(views, &view{connection: alias, shows: func(at string) string { return strings.TrimPrefix(at, "docs/") }})
			views = append(views, &view{connection: builds("combine", wire.Reference{Connection: alias, Name: "part"}, wire.Reference{Connection: wire.LocalID, Path: strings.TrimPrefix(t.TempDir(), "/"), Name: "other"}),
				shows: func(at string) string { return "part/" + strings.TrimPrefix(at, "docs/") }})
			for i, v := range views {
				v.place = e.mounted(v.connection, "--name", fmt.Sprintf("view %d", i), "--write")
			}
			reads := func(v *view) []string {
				return strings.Split(sh(t, v.place, `cd "$M"; for f; do cksum <"$f" 2>&1; done`, v.shows("docs/a"), v.shows("docs/b")), "\n")[:2]
			}
			was := map[*view][]string{}
			for _, v := range views {
				if was[v] = reads(v); was[v][0] == was[v][1] {
					t.Fatalf("%s shows %q", v.connection, was[v])
				}
			}
			patience := 10 * time.Second
			if isMac { // for so long after a read, nobody there looks whether the file is still the same
				patience *= 2
			}
			// shows waits until each of them has what isRight says about the two files.
			shows := func(how string, isRight func(v *view, now []string) bool) {
				t.Helper()
				time.Sleep(1100 * time.Millisecond) // so long, the system shows what was there
				for i, v := range views {
					for end := time.Now().Add(patience); ; time.Sleep(100 * time.Millisecond) { // the news goes to the volumes on its own
						now := reads(v)
						if isStale := strings.Contains(strings.Join(now, ""), "Stale"); !isStale && isRight(v, now) { // on a Mac, the first one who reads a new version can hear that
							was[v] = now
							break
						} else if time.Now().After(end) {
							t.Errorf("%s: view %d shows %q, and had %q", how, i, now, was[v])
							break
						}
					}
				}
			}
			swapped := func(v *view, now []string) bool { return now[0] == was[v][1] && now[1] == was[v][0] }
			for i, v := range views {
				a, b, other := v.shows("docs/a"), v.shows("docs/b"), v.shows("docs/t")
				for _, step := range [][2]string{{a, other}, {b, a}, {other, b}} {
					from, folder := wire.Location{Connection: v.connection, Path: step[0]}, wire.Location{Connection: v.connection, Path: strings.TrimPrefix(path.Dir(step[0]), ".")}
					e.complete(e.begin(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(from), Target: &folder, Name: path.Base(step[1]), Unencrypted: v.isSealed}))
				}
				shows(fmt.Sprintf("people swap them in view %d", i), swapped)
				if v.isSealed { // where programs only read
					continue
				}
				if out := sh(t, v.place, `cd "$M"; mv "$1" "$3" && mv "$2" "$1" && mv "$3" "$2"`, a, b, other); out != "" {
					t.Fatalf("view %d: %s", i, out)
				}
				shows(fmt.Sprintf("a program swaps them in view %d", i), swapped)
				if out := sh(t, v.place, `cd "$M"; echo "saved $3" >"$1"; touch -r "$2" "$1"`, a, b, fmt.Sprint(i)); out != "" { // as long as before, with the same time
					t.Fatalf("view %d: %s", i, out)
				} else if left := e.sent(); len(left) > 0 {
					t.Fatalf("not sent: %+v", left)
				}
				shows(fmt.Sprintf("a program saves in view %d", i), func(v *view, now []string) bool { return now[0] != was[v][0] && now[1] == was[v][1] })
			}
			// A shell has a file open in one of them, while a program in another one lets two files swap their names. What the shell adds then goes
			// into its own file, or that gets another name. The other one is never replaced.
			writable := slices.DeleteFunc(slices.Clone(views), func(v *view) bool { return v.isSealed })
			for i, v := range writable {
				other := writable[(i+1)%len(writable)]
				out := sh(t, v.place, `cd "$M"; mkdir "$1"; printf 90 >"$1/a"; printf 91 >"$1/b"; touch -r "$1/a" "$1/b"`, v.shows(fmt.Sprintf("docs/%d", i)))
				if left := e.sent(); out != "" || len(left) > 0 {
					t.Fatalf("view %d: %s, not sent: %+v", i, out, left)
				}
				time.Sleep(1100 * time.Millisecond)
				// On a Mac nobody hears that the shell has it open, and for another connection the file has another number. Then what is added is an error.
				adds := here(`echo " more" >&3`, `{ python3 -c 'import os; os.write(3, b" more\n"); os.fsync(3)' 2>/dev/null || echo refused; }`)
				out = sh(t, other.place, `cd "$M/$2" && cat a b && exec 3>>a && cd "$1" && mv a t && mv b a && mv t b && `+adds+`; exec 3>&-`,
					path.Join(v.place.Place, v.shows(fmt.Sprintf("docs/%d", i))), other.shows(fmt.Sprintf("docs/%d", i)))
				isRefused := isMac && strings.HasSuffix(out, "refused\n")
				if left := e.sent(); !isRefused && out != "9091" || len(left) > 0 {
					t.Fatalf("view %d: %s, not sent: %+v", i, out, left)
				}
				time.Sleep(5 * time.Second) // until a list from before is too old
				if out := sh(t, v.place, `cd "$M/$1"; for f in *; do printf "%s: " "$f"; cat "$f"; echo; done`, v.shows(fmt.Sprintf("docs/%d", i))); !strings.Contains(out, "a: 91\n") || !strings.Contains(out, here(": 90 more\n", ": 90")) ||
					isMac && isRefused == strings.Contains(out, ": 90 more\n") {
					t.Errorf("while a shell in view %d had a file open, a program in the next one has made this of two: %s", i, out)
				}
			}
		})
	}
}

// TestVolumeWhereFilesChangePlaces with two volumes that show one folder through two connections, whose programs take turns: each one begins when the
// server has what the one before it has done, and has seen nothing before. Both volumes show what a disk would have after each step.
func TestVolumesWhereFilesChangePlaces(t *testing.T) {
	t.Parallel()
	first, _ := strconv.Atoi(os.Getenv("FILEBRIDGE_MODEL_FIRST"))
	runs, err := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_RUNS"), "6"))
	if err != nil {
		t.Fatal(err)
	}
	for seed := first; seed < first+runs; seed++ {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			t.Parallel()
			e, _ := startAtHome(t)
			p := &changingPlaces{engine: e, random: rand.New(rand.NewPCG(uint64(seed), 12)), folders: []string{t.TempDir(), t.TempDir()},
				names: []string{"d1/a", "d1/b", "d2/a", "d2/b"}}
			p.connects(seed)
			second, err := e.create([]wire.NewConnection{
				{Type: "alias", BuildsOn: []wire.Reference{{Connection: p.connection}}},
				{Type: "combine", BuildsOn: []wire.Reference{{Connection: p.connection, Name: "part"}}},
			}[seed/3%2])
			if err != nil {
				t.Fatal(err)
			}
			p.second, p.part = second.ID, []string{"", "part"}[seed/3%2]
			for i := range p.names {
				p.puts(i)
			}
			v := p.mountedBoth()
			for round := range 3 {
				if round > 0 {
					v = p.meanwhile(v)
				}
				onDisk := v
				onDisk.Place = p.folders[1]
				all := p.volumes(v)
				look := `cd "$M"; for f in ` + strings.Join(p.names, " ") + `; do echo $f; cat $f; done 2>&1`
				var said []string
				for number := range 6 {
					one, two := p.names[p.random.IntN(len(p.names))], p.names[p.random.IntN(len(p.names))]
					in, what := p.random.IntN(len(all)), p.random.IntN(8)
					if what >= 3 {
						what++ // no swap of the folders: one that holds what was deleted through another connection stays where it is
					}
					step := `cd "$M"; exec 2>&1; ` + p.step(what, round, number, one, two)
					said = append(said, fmt.Sprintf("in volume %d: %s", in, step))
					if got, want := sh(t, all[in], step), sh(t, onDisk, step); got != want {
						t.Fatalf("round %d: %s\nsays: %q\nand on a disk: %q", round, strings.Join(said, "\n"), got, want)
					}
					if left := e.sent(); len(left) > 0 {
						t.Fatalf("not sent: %+v", left)
					}
					compareTrees(t, fmt.Sprintf("the server in round %d", round), texts(t, p.folders[0]), texts(t, p.folders[1]))
					time.Sleep(1100 * time.Millisecond) // so long, the system shows what was there
					want := sh(t, onDisk, look)
					for i, v := range all {
						for end := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
							got := sh(t, v, look)
							if got == want {
								break
							} else if time.Now().After(end) {
								t.Fatalf("round %d, in between %q: %s\nvolume %d shows: %q\nand a disk: %q", round, p.said, strings.Join(said, "\n"), i, got, want)
							}
						}
					}
				}
			}
		})
	}
}

// mountedBoth mounts the volume of the first connection, and that of the second one if there is one.
func (p *changingPlaces) mountedBoth() wire.Volume {
	p.t.Helper()
	if p.second != "" {
		p.other = p.mounted(p.second, "--name", "the other one", "--write")
		p.other.Place = filepath.Join(p.other.Place, p.part)
	}
	return p.mounted(p.connection, "--name", "NAS", "--write")
}

func (p *changingPlaces) volumes(v wire.Volume) []wire.Volume {
	if p.second == "" {
		return []wire.Volume{v}
	}
	return []wire.Volume{v, p.other}
}
