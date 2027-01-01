package vaults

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
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"
	"github.com/dogukanveziroglu/filebridge/internal/cryptomator/testvault"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// losing is a server to which one of the renames gets late: the engine hears that the connection is lost, and the rename happens at some later moment.
type losing struct {
	*writer
	left *int // how many renames there are before that
	late *queue.Move
}

func (w losing) Move(ctx context.Context, m queue.Move) error {
	if *w.left--; *w.left == 0 {
		*w.late = m
		return wire.Errorf(wire.CodeRemoteUnreachable, "the connection was lost")
	}
	return w.writer.Move(ctx, m)
}

// arrives does such a rename, if the server still can.
func (w losing) arrives() {
	from, to := strings.TrimPrefix(w.late.From, base+"/"), strings.TrimPrefix(w.late.To, base+"/")
	_, isOld := w.tree[from]
	_, isNew := w.tree[to]
	_, hasFolder := w.tree[folderOf(to)]
	if isOld && !isNew && hasFolder {
		w.moves(from, to)
	}
}

// TestEraseInAnyOrder deletes two folders for good while an app still has them open and does up to four things at random moments. Our engines end at random, a
// rename arrives late, and sometimes two engines do the same at the same time. Whatever the app has saved is somewhere under a name, no folder that people can
// see has lost what was in it, and a folder of which the answer says that nothing is gone comes back whole.
//
// FILEBRIDGE_RANDOM is the number of runs.
func TestEraseInAnyOrder(t *testing.T) {
	runs, err := strconv.ParseUint(cmp.Or(os.Getenv("FILEBRIDGE_RANDOM"), "1500"), 10, 64)
	must(t, err)
	begin, err := strconv.ParseUint(cmp.Or(os.Getenv("FILEBRIDGE_RANDOM_FROM"), "0"), 10, 64)
	must(t, err)
	things := map[string]string{"stays": "folder", "stays/old": "file s", "x": "folder", "y": "folder", "goes": "folder", "goes/file": "file a", "goes/deep": "folder", "goes/deep/file": "file b",
		"goes/" + aLongName: "file c", "also": "folder", "also/file": "file d", "goes/held": "folder", "goes/held/file": "file e"}
	empty, results, bad := made(t), map[string]int{}, 0
	for seed := begin; seed < begin+runs && bad < 5; seed++ {
		random := rand.New(rand.NewPCG(seed, 7))
		v := job{before: things}.vault(t, empty)
		w := newWriter(v.Tree, -1)
		table := w.engine(t, v.Vault)
		s := opens(t, v, w, things)
		held, err := table.TrashFolder(t.Context(), in("goes"), operation)
		must(t, err)
		must(t, table.Move(t.Context(), queue.Move{Item: letters("held"), Connection: "c_vault", From: "goes/held", To: held + "/held", Kind: wire.Folder}))
		trash, first := trashes(t, table, "goes")
		_, second := trashes(t, table, "also")
		first.Holds = []string{strings.TrimPrefix(held, "goes/")}
		w.clock = w.clock.Add(time.Hour)

		did, wants, twins, changed := []string{}, []string{"file s"}, []string{}, map[string]bool{}
		does := func() {
			w.clock = w.clock.Add(time.Duration(random.IntN(100)) * time.Second)
			folders := []string{"goes", "goes/deep", "also", "goes/held"}
			folder := folders[random.IntN(len(folders))]
			what := ""
			switch random.IntN(7) {
			case 0, 1:
				at := time.Time{}
				if random.IntN(2) == 0 {
					at = written.Add(-1000 * time.Hour)
				}
				name := folder + "/" + []string{"new", "file", aLongName + "2"}[random.IntN(3)]
				if !s.has(folder) {
					break
				}
				content := fmt.Sprint("saved ", len(did))
				sealed, err := s.SealSmall([]byte(content))
				must(t, err)
				if s.puts(name, at); w.tree[s.entry(name)] != nil {
					w.tree[s.entry(name)] = sealed
				} else {
					w.tree[s.entry(name)+"/"+cryptomator.ContentFile] = sealed
				}
				wants = append(slices.DeleteFunc(wants, func(one string) bool { return changed[name+one] }), "file "+content)
				changed[name+"file "+content], changed[name] = true, true
				what = "saves " + name
			case 2: // over a file with one rename
				to := s.entry("goes/"+aLongName) + "/" + cryptomator.ContentFile
				if from := s.entry("stays/old"); s.has("goes") && w.tree[from] != nil && w.tree[to] != nil {
					delete(w.tree, to)
					w.moves(from, to)
					changed["goes/"+aLongName], what = true, "moves over the long one"
				}
			case 3:
				if s.has("goes") && w.tree[s.entry("goes/deep")+"/"+cryptomator.DirFile] != nil && w.tree[s.entry("taken out")+"/"+cryptomator.DirFile] == nil {
					s.takesOut("goes/deep")
					twins, what = append(twins, "taken out"), "takes goes/deep out"
				}
			case 4: // makes an entry with an id that it remembers
				entry := s.entry([]string{"x/", "y/", ""}[random.IntN(3)] + "twin")
				if s.has(folder) && w.tree[entry+"/"+cryptomator.DirFile] == nil {
					w.put(entry, nil)
					w.put(entry+"/"+cryptomator.DirFile, []byte(s.folders[folder].ID()))
					twins, what = append(twins, folder), "makes a twin of "+folder
				}
			default: // gives one of these another name or another place
				all := []string{"x/twin", "y/twin", "twin", "x/next", "y/next", "next"}
				from, to := s.entry(all[random.IntN(len(all))]), s.entry(all[random.IntN(len(all))])
				if w.tree[from+"/"+cryptomator.DirFile] != nil && w.tree[to+"/"+cryptomator.DirFile] == nil && from != to {
					w.moves(from, to)
					what = "renames a twin"
				}
			}
			if what != "" {
				did = append(did, fmt.Sprintf("%s (%d)", what, len(w.log)))
			}
		}
		asked, moments, arrival := 0, map[int]bool{}, -1
		for range random.IntN(5) {
			moments[random.IntN(200)] = true
		}
		late := losing{w, new(int), &queue.Move{}}
		if random.IntN(3) == 0 {
			*late.left = 1 + random.IntN(8)
		}
		w.meddles = func() {
			if asked++; moments[asked] {
				does()
			}
			if arrival < 0 && late.late.Item != "" {
				arrival = asked + random.IntN(60)
			} else if asked == arrival {
				late.arrives()
				did = append(did, fmt.Sprintf("a rename arrives (%d)", len(w.log)))
			}
		}
		w.before = func(int, string) error { w.meddles(); return nil }
		server := func(t *Table) { t.To = func(string) Writes { return late } }
		server(table)
		w.changes, w.log = 0, nil
		var ends map[string]error
		for round := range 4 {
			if w.stop = -1; round < 3 && random.IntN(2) == 0 {
				w.stop = 2*w.changes + random.IntN(60)
			} else if round == 3 { // the last one comes to its end
				*late.left = 0
			}
			if random.IntN(4) == 0 && *late.left <= 0 && w.stop < 0 {
				turn := &turns{random: random}
				turn.both(func(me int) {
					other := w.engine(t, v.Vault)
					server := turning{writer: w, turns: turn, me: me}
					other.below, other.To = server, func(string) Writes { return server }
					all, oneErr := erases(other, trash, false, first, second)
					if me == 1 {
						ends, err = all, oneErr
					}
				})
				w.yields = nil
			} else {
				ends, err = erases(table, trash, false, first, second)
			}
			hasEnded := w.hasEnded
			w.stop, w.hasEnded = -1, false
			if !hasEnded && err == nil && round > 0 {
				break
			}
			table = w.engine(t, v.Vault)
			server(table)
		}
		if arrival < 0 && late.late.Item != "" {
			late.arrives()
		}
		w.meddles, w.before, *late.left = nil, nil, 0
		at := func() string {
			return fmt.Sprintf("seed %d, the app %q: %v, %v", seed, did, ends, err)
		}
		fails := func(format string, all ...any) {
			bad++
			t.Error(strings.ReplaceAll(at()+": "+fmt.Sprintf(format, all...), aLongName, "LONG"))
		}
		for name, why := range ends {
			results[map[bool]string{true: "gone", false: "stays"}[why == nil]]++
			if why == nil || !isWhole(why) {
				continue
			}
			results["whole"]++
			if entry, err := testvault.Entry(v.Root(), name); err != nil || w.is(trash+"/"+lastPart(entry)) == "" {
				continue
			}
			if err := table.Move(t.Context(), queue.Move{Item: letters("back", name), Connection: "c_vault", From: trash + "/" + name, To: name, Kind: wire.Folder}); err != nil {
				fails("%q does not come back: %v", name, err)
				continue
			}
			if now, _ := reaches(w.tree, v); now["goes"] != "" && now["trash/held"] != "" {
				if err := table.Move(t.Context(), queue.Move{Item: letters("back", "held"), Connection: "c_vault", From: held + "/held", To: "goes/held", Kind: wire.Folder}); err != nil {
					fails("held does not come back: %v", err)
				}
			}
			now, _ := reaches(w.tree, v)
			for path, is := range things {
				if strings.HasPrefix(path, name+"/") && strings.HasPrefix(is, "file ") && !changed[path] && !slices.Contains(slices.Collect(maps.Values(now)), is) {
					fails("%q is back, and %q is missing: %v", name, path, now)
				}
			}
		}
		now, wrong := reaches(w.tree, v)
		has := slices.Collect(maps.Values(now))
		for _, want := range wants {
			if !slices.Contains(has, want) {
				fails("%q is gone: %v\nlog %s", want, now, strings.Join(w.log, "\n"))
			}
		}
		for _, one := range wrong {
			if strings.HasSuffix(one, "leads nowhere") && !strings.HasPrefix(one, `"trash/`) {
				fails("%s\n%v\nlog %s", one, now, strings.Join(w.log, "\n"))
			}
		}
	}
	t.Logf("%v", results)
}
