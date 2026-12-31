package engine

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// replacing is passed for Replace. It answers err to a call that only finishes what has begun.
type replacing struct {
	passed
	err error
}

func (r replacing) Replace(_ context.Context, _ queue.Upload, _ queue.Receipt, old queue.Old) (queue.Kept, error) {
	if old.Ask {
		r.note("ask")
		return queue.Kept{Warning: "asked"}, r.err
	}
	r.note("replace")
	return queue.Kept{}, nil
}

// A file is only replaced if it may go away and its place in the trash may be used, whatever the two are
// called and through whatever connection.
func TestReplaceInThePlacesOfTheEngine(t *testing.T) {
	d := newDisk(t)
	d.files.files = replacing{d.passed, queue.ErrNotMoved}
	const place = ".filebridge-trash/op/x"
	for _, test := range []struct {
		connection, target, place string
		isRefused                 bool
	}{
		{wire.LocalID, inBuiltIn(filepath.Join(d.folder, "docs", "a.txt")), inBuiltIn(filepath.Join(d.folder, "docs", place)), false},
		{wire.LocalID, inBuiltIn(filepath.Join(d.folder, "docs", "gone")), inBuiltIn(filepath.Join(d.folder, "docs", place)), false},
		{wire.LocalID, inBuiltIn(d.keyFile), inBuiltIn(filepath.Join(d.folder, "keys", place)), true},
		{wire.LocalID, inBuiltIn(filepath.Join(d.home, "link to other", "keys", "key")), inBuiltIn(filepath.Join(d.folder, "keys", place)), true},
		{wire.LocalID, inBuiltIn(filepath.Join(d.folder, "link to config", "connections.sealed")), inBuiltIn(filepath.Join(d.folder, "docs", place)), true},
		{wire.LocalID, inBuiltIn(filepath.Join(d.home, ".config", "filebridge")), inBuiltIn(filepath.Join(d.home, ".config", place)), true}, // a link on the way to a place
		{wire.LocalID, inBuiltIn(filepath.Join(d.folder, "docs", "a.txt")), inBuiltIn(filepath.Join(d.places[1], "x")), true},
		{"c_home", ".config/filebridge/connections.sealed", ".config/" + place, true},
		{"c_home", "docs/x", "docs/" + place, false},
		{"c_server", inBuiltIn(d.keyFile), place, false},
	} {
		d.calls()
		u := queue.Upload{Target: wire.Location{Connection: test.connection, Path: test.target}}
		_, err := d.files.Replace(t.Context(), u, queue.Receipt{}, queue.Old{Place: test.place})
		want := []string{"replace"}
		if test.isRefused {
			want = []string{"ask"} // nobody knows whether this is the first call
			wantRefused(t, test.target, err)
		} else if err != nil {
			t.Errorf("%s: %v", test.target, err)
		}
		if calls := d.calls(); !slices.Equal(calls, want) {
			t.Errorf("%s: the calls were %q", test.target, calls)
		}
	}
	// A file that a program gives the name of another one leaves its place too, see queue.Upload.Renames.
	for source, want := range map[string]string{filepath.Join(d.folder, "docs", "b.txt"): "replace", d.keyFile: "ask"} {
		d.calls()
		u := queue.Upload{Source: at(source), Target: at(filepath.Join(d.folder, "docs", "a.txt")), Renames: true}
		_, err := d.files.Replace(t.Context(), u, queue.Receipt{}, queue.Old{Place: inBuiltIn(filepath.Join(d.folder, "docs", place))})
		if calls := d.calls(); !slices.Equal(calls, []string{want}) || (err != nil) != (want == "ask") {
			t.Errorf("a rename of %s over another file: the calls were %q, %v", source, calls, err)
		}
	}
	u := queue.Upload{Target: wire.Location{Connection: "c_gone", Path: "a"}}
	if _, err := d.files.Replace(t.Context(), u, queue.Receipt{}, queue.Old{Place: "b"}); wire.CodeOf(err) != wire.CodeNotFound || errors.As(err, new(*queue.Refused)) {
		t.Errorf("a connection that is gone: %v", err)
	}
}

// The last call was allowed. If it has taken the old file away, a refusal must not say that nothing has
// happened.
func TestRefusedReplaceAfterALostAnswer(t *testing.T) {
	d := newDisk(t)
	u := queue.Upload{Target: at(d.keyFile)}
	old := queue.Old{Place: inBuiltIn(filepath.Join(filepath.Dir(d.keyFile), ".filebridge-trash/op/key"))}
	for _, test := range []struct {
		last         error
		ask, refused bool
	}{
		{nil, false, false},
		{queue.ErrExists, false, false},
		{wire.Errorf(wire.CodeRemoteTimeout, "no answer"), false, false},
		{queue.ErrNotMoved, false, true},
		{queue.ErrNotMoved, true, false}, // who only asks gets that answer
		{nil, true, false},
	} {
		d.files.files = replacing{d.passed, test.last}
		old.Ask = test.ask
		kept, err := d.files.Replace(t.Context(), u, queue.Receipt{}, old)
		if calls := d.calls(); !slices.Equal(calls, []string{"ask"}) {
			t.Errorf("%v: the calls were %q", test.last, calls)
		}
		if test.refused {
			wantRefused(t, test.last, err)
		} else if !errors.Is(err, test.last) || kept.Warning != "asked" {
			t.Errorf("%v: got %+v, %v", test.last, kept, err)
		}
	}
}
