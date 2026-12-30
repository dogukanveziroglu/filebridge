package queue

import (
	"fmt"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Whoever has made a transfer finds it again, and knows what it still needs: as long as it goes on, everything, and after that only what has
// failed.
func TestTransferOfAnOrigin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[here]
		for _, path := range []string{"in/good", "in/bad", "in/docs/good", "in/docs/bad", "in/closed/x"} {
			v.put(path, path)
		}
		wantLeft := func(what, origin string, hasEnded, isThere bool, want ...string) {
			t.Helper()
			left, ended, there, err := b.Left(t.Context(), origin)
			var got []string
			for _, at := range left {
				got = append(got, at.Path)
			}
			if slices.Sort(got); err != nil || ended != hasEnded || there != isThere || !slices.Equal(got, want) {
				t.Errorf("%s: %q, ended %t, there %t, %v; want %q, %t, %t", what, got, ended, there, err, want, hasEnded, isThere)
			}
		}
		isBad := true
		for _, call := range []string{"upload c_1:bad", "upload c_1:docs/bad", "list local:in/closed"} {
			b.files.before(call, func() error {
				if isBad {
					return wire.Errorf(wire.CodeRemoteDenied, "refused")
				}
				return nil
			})
		}
		n := wire.NewTransfer{Target: new(at(there, "")), Origin: "drop:d_1"}
		for _, name := range []string{"good", "bad", "docs", "closed"} {
			n.Sources = append(n.Sources, wire.Source{Location: at(here, "in/"+name)})
		}
		v.put("other", "other")
		b.finish(b.create("", at(there, ""), at(here, "other")).ID) // which has no origin

		wantLeft("before", "drop:d_1", false, false)
		wantLeft("no origin", "", false, false)
		if _, err := b.From(t.Context(), "drop:d_1"); wire.CodeOf(err) != wire.CodeNotFound {
			t.Errorf("before: %v", err)
		}
		if _, err := b.From(t.Context(), ""); wire.CodeOf(err) != wire.CodeNotFound {
			t.Errorf("no origin: %v", err)
		}
		b.files.waiting("upload")
		tr := b.request(n)
		wantLeft("on its way", "drop:d_1", false, true)
		if _, err := b.Pause(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		wantLeft("paused", "drop:d_1", false, true)
		b.crash()
		if _, err := b.Resume(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		b.finish(tr.ID)
		wantLeft("the end", "drop:d_1", true, true, "in/bad", "in/closed", "in/docs/bad")
		b.crash()
		if found, err := b.From(t.Context(), "drop:d_1"); err != nil || found.ID != tr.ID || found.Origin != "drop:d_1" {
			t.Errorf("after a restart: %+v %v", found, err)
		}
		// Nothing else is there any more when somebody tries it again.
		b.files.set(func() {
			for _, path := range []string{"in/good", "in/docs/good"} {
				delete(v.files, path)
			}
		})
		isBad = false
		if _, err := b.Retry(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		if got := b.finish(tr.ID); got.Files != (wire.FileCounts{Total: 5, Done: 5}) {
			t.Errorf("the second try: %+v", got.Files)
		}
		wantLeft("after the second try", "drop:d_1", true, true)
		b.wantTree(there, map[string]string{"other": "other", "good": "in/good", "bad": "in/bad", "docs/": "", "docs/good": "in/docs/good", "docs/bad": "in/docs/bad", "closed/": "", "closed/x": "in/closed/x"})
		if err := b.Remove(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		wantLeft("removed", "drop:d_1", false, false)

		isBad, n.Origin = true, "drop:d_2"
		tr = b.request(n)
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		wantLeft("cancelled", "drop:d_2", true, true)
	})
}

// The page would get all of these places with each event.
func TestSourcesOfAnOrigin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		n := wire.NewTransfer{Target: new(at(there, "")), Origin: "drop:d_1"}
		for i := range mostSources + 50 {
			path := fmt.Sprint("in/", i)
			b.files.servers[here].put(path, path)
			n.Sources = append(n.Sources, wire.Source{Location: at(here, path)})
		}
		if got := b.finish(b.request(n).ID); len(got.Sources) != mostSources || got.Files.Done != int64(len(n.Sources)) {
			t.Errorf("%d sources are named, and the files are %+v", len(got.Sources), got.Files)
		}
	})
}
