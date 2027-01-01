package vaults

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"
	"github.com/dogukanveziroglu/filebridge/internal/cryptomator/testvault"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// turns lets two engines work at one server, one at a time. After each question and request, a random number decides which of them goes on.
type turns struct {
	random *rand.Rand
	waits  [2]chan struct{}
	over   [2]bool
}

func (t *turns) yields(me int) {
	if other := 1 - me; !t.over[other] && t.random.IntN(3) > 0 {
		t.waits[other] <- struct{}{}
		<-t.waits[me]
	}
}

// both runs two calls until their end.
func (t *turns) both(do func(me int)) {
	t.waits, t.over = [2]chan struct{}{make(chan struct{}, 1), make(chan struct{}, 1)}, [2]bool{}
	done := make(chan struct{})
	for me := range 2 {
		go func() {
			<-t.waits[me]
			do(me)
			if t.over[me] = true; t.over[1-me] {
				close(done)
			} else {
				t.waits[1-me] <- struct{}{}
			}
		}()
	}
	t.waits[t.random.IntN(2)] <- struct{}{}
	<-done
}

// turning is the server for one of them.
type turning struct {
	*writer
	turns *turns
	me    int
	left  *int // how many questions and requests it still sends before it ends, or nil
}

func (w turning) isOver() bool {
	if w.left == nil {
		return false
	}
	*w.left--
	return *w.left < 0
}

func (w turning) next() *writer {
	w.turns.yields(w.me)
	w.writer.yields = func() { w.next() } // and after its turn, the other one has left its own there
	return w.writer
}

func (w turning) List(ctx context.Context, at wire.Location) (wire.Listing, error) {
	if w.isOver() {
		return wire.Listing{}, errEnded
	}
	return w.next().List(ctx, at)
}
func (w turning) Look(ctx context.Context, at wire.Location) (wire.Entry, error) {
	if w.isOver() {
		return wire.Entry{}, errEnded
	}
	return w.next().Look(ctx, at)
}
func (w turning) Whole(ctx context.Context, at wire.Location, most int64) ([]byte, wire.Entry, error) {
	if w.isOver() {
		return nil, wire.Entry{}, errEnded
	}
	return w.next().Whole(ctx, at, most)
}
func (w turning) MakeFolder(ctx context.Context, at wire.Location) error {
	if w.isOver() {
		return errEnded
	}
	return w.next().MakeFolder(ctx, at)
}
func (w turning) NewFile(ctx context.Context, at wire.Location, content []byte) (wire.Entry, error) {
	if w.isOver() {
		return wire.Entry{}, errEnded
	}
	return w.next().NewFile(ctx, at, content)
}
func (w turning) Move(ctx context.Context, m queue.Move) error {
	if w.isOver() {
		return errEnded
	}
	return w.next().Move(ctx, m)
}
func (w turning) TrashFolder(ctx context.Context, folder wire.Location, operation string) (string, error) {
	if w.isOver() {
		return "", errEnded
	}
	return w.next().TrashFolder(ctx, folder, operation)
}
func (w turning) Tidy(ctx context.Context, at wire.Location) {
	if !w.isOver() {
		w.next().Tidy(ctx, at)
	}
}
func (w turning) Erase(ctx context.Context, e queue.Erase, on queue.Erasing) error {
	if w.isOver() {
		return errEnded
	}
	return w.next().Erase(ctx, e, on)
}

// TestTwoEnginesAtOnce has two engines do things with the same names at the same time. Their stores have the same ids, as after somebody has copied the folder of an
// engine to another computer, so their temporary names are the same too. What one of them says has worked is there, and nothing is there twice.
func TestTwoEnginesAtOnce(t *testing.T) {
	ctx, empty := t.Context(), made(t)
	long := strings.Repeat("a long name ", 15)
	things := map[string]string{"in": "folder", "in/one": "file 1", "in/two": "file 2", "in/" + long + "1": "folder", "in/" + long + "1/deep": "file 3", "to": "folder"}
	results := map[string]int{}
	for seed := range uint64(6000) {
		random := rand.New(rand.NewPCG(seed, 0))
		v := job{before: things}.vault(t, empty)
		w := newWriter(v.Tree, -1)
		w.noGuard = seed%3 == 0
		turn := &turns{random: random}
		all := []string{"in/new", "in/" + long, "to/" + long}
		makes := []string{all[random.IntN(3)], all[random.IntN(3)]}
		if random.IntN(2) == 0 {
			makes[1] = makes[0]
		}
		moves := slices.Sorted(maps.Keys(things))[1:5]
		kinds := []int{random.IntN(4), random.IntN(4)}
		sources := []string{moves[random.IntN(4)], moves[random.IntN(4)]}
		var said [2]error
		dies, isAgain := random.IntN(4), false // one of them ends somewhere in every second run, and then the next engine goes on
		left := random.IntN(40)
		does := func(me int) {
			table := w.engine(t, v.Vault)
			server := turning{writer: w, turns: turn, me: me}
			if dies == me && !isAgain {
				server.left = &left
			}
			table.below, table.To = server, func(string) Writes { return server }
			to := in(makes[me])
			switch kinds[me] {
			case 0:
				_, said[me] = table.NewFile(ctx, to, nil)
			case 1:
				said[me] = table.MakeFolder(ctx, to)
			case 2:
				kind, _, _ := strings.Cut(things[sources[me]], " ")
				said[me] = table.Move(ctx, queue.Move{Item: letters(fmt.Sprint("item", me)), Connection: "c_vault", From: sources[me], To: makes[me], Kind: wire.EntryKind(kind), Again: isAgain})
			case 3: // the same operation in both, as two steps of one transfer
				kind, _, _ := strings.Cut(things[sources[me]], " ")
				var trash string
				if trash, said[me] = table.TrashFolder(ctx, in("in"), operation); said[me] == nil {
					said[me] = table.Move(ctx, queue.Move{Item: letters(fmt.Sprint("item", me)), Connection: "c_vault", From: sources[me], To: trash + "/" + lastOf(sources[me]), Kind: wire.EntryKind(kind), Again: isAgain})
				}
			}
		}
		turn.both(does)
		if isAgain = dies < 2 && left < 0; isAgain {
			turn.over = [2]bool{true, true}
			for range 3 {
				if does(dies); said[dies] == nil || errors.Is(said[dies], queue.ErrExists) {
					break
				}
			}
		}
		w.yields = nil
		now, wrong := reaches(w.tree, v)
		if kinds[0] > 1 && kinds[1] > 1 && sources[0] == sources[1] { // one has just taken out what the other one takes away: that is an entry with only a name
			wrong = slices.DeleteFunc(wrong, func(what string) bool { return strings.HasPrefix(what, `only the name of "trash/`) })
		}
		if isAgain && said[dies] != nil { // the folder around it has gone in between, and nobody finds the name again that was ready for it
			wrong = slices.DeleteFunc(wrong, func(what string) bool { return strings.HasPrefix(what, "only the name of ") })
		}
		at := fmt.Sprintf("seed %d: %v with %q and %q say %v", seed, kinds, makes, sources, said)
		at = strings.ReplaceAll(at, long, "LONG")
		if len(wrong) > 0 {
			t.Errorf("%s: %q\nlog %s", at, wrong, strings.Join(w.log, "\n"))
		}
		count := map[string]int{}
		for _, is := range now {
			count[is]++
		}
		for _, is := range []string{"file 1", "file 2", "file 3"} {
			if count[is] != 1 {
				t.Errorf("%s: %q is there %d times\nlog %s", at, is, count[is], strings.Join(w.log, "\n"))
			}
		}
		for me := range 2 {
			kind := []string{"file ", "folder", "", ""}[kinds[me]]
			if said[me] == nil && kind != "" && now[makes[me]] != kind && (kinds[1-me] < 2 || kinds[1-me] == 3) {
				t.Errorf("%s: it has made %q, which is %q now", at, kind, now[makes[me]])
			}
			isNested := kinds[1-me] > 1 && strings.HasPrefix(sources[me], sources[1-me]) // the other one has taken the folder around it
			if said[me] != nil && !errors.Is(said[me], queue.ErrExists) {
				results[fmt.Sprintf("%d: %s", kinds[me], wire.CodeOf(said[me]))]++
				isFile := kinds[me] == 1 && wire.CodeOf(said[me]) == wire.CodeNotAFolder && strings.HasPrefix(now[makes[me]], "file ")
				isComing := kinds[me] == 1 && kinds[1-me] == 2 && makes[0] == makes[1] && wire.CodeOf(said[me]) == wire.CodeRemoteError // only its name is there yet
				if kinds[me] < 2 && !isFile && !isComing || kinds[me] == 3 && !isNested {
					t.Errorf("%s: one cannot do it because of the other: %v\nlog %s", at, said[me], strings.Join(w.log, "\n"))
				}
			}
		}
		for path, content := range w.tree {
			if rest, isIn := strings.CutPrefix(path, names.Trash+"/"+steps+"/"); isIn && !strings.Contains(rest, "/") && said[0] == nil && said[1] == nil && !isAgain {
				t.Errorf("%s: %q is left", at, path)
			} else if content == nil && cryptomator.IsShort(path) && len(w.tree.Names(path)) == 0 {
				t.Errorf("%s: %q is empty", at, path)
			}
		}
	}
	t.Logf("the errors: %v", results)
}

// TestTwoNewVaultsInOneFolder has two engines make a vault in the same empty folder at the same time, each with a plan of its own. Whoever says that it is ready has a
// vault that opens with its passphrase, and both never say so. If nobody has, nothing there looks like a vault that is complete.
func TestTwoNewVaultsInOneFolder(t *testing.T) {
	var plans [2]store.Connection
	for me := range 2 {
		plans[me] = creationPlan(t)
		plans[me].ID = []string{"c_vault", "c_other"}[me]
	}
	ready := 0
	for seed := range uint64(60) {
		w := newWriter(testvault.Tree{}, -1)
		turn := &turns{random: rand.New(rand.NewPCG(seed, 1))}
		var said [2]error
		turn.both(func(me int) {
			s := store.NewMemory()
			must(t, s.Add(plans[me]))
			server := turning{writer: w, turns: turn, me: me}
			table := New(s, server)
			table.To = func(string) Writes { return server }
			if said[me] = table.FinishNew(t.Context(), plans[me].ID, openingPhrase, false); said[me] == nil {
				table.Close()
			}
		})
		w.yields = nil
		_, hasConfig := w.tree[cryptomator.ConfigFile]
		if said[0] == nil && said[1] == nil || hasConfig != (said[0] == nil || said[1] == nil) {
			t.Errorf("seed %d: both say %v, and the last file is there: %t", seed, said, hasConfig)
		}
		for me := range 2 {
			if said[me] != nil {
				continue
			}
			ready++
			for name, want := range map[string][]byte{cryptomator.ConfigFile: plans[me].Vault.Config, cryptomator.KeyFile: plans[me].Vault.Key} {
				if string(w.tree[name]) != string(want) {
					t.Errorf("seed %d: %d is ready with %s of the other one", seed, me, name)
				}
			}
		}
	}
	t.Logf("%d of 60 times one of them got ready", ready)
}
