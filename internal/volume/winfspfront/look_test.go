package winfspfront

import (
	"context"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// gaps is a view with a list in which something is missing, and which knows of some names more than that.
type gaps struct {
	volume.View
	list  []volume.Named
	knows map[string]error
}

func (g gaps) List(context.Context, volume.Node) ([]volume.Named, error) {
	return g.list, wire.Errorf(wire.CodeRemoteError, "something is missing")
}

func (g gaps) Look(_ context.Context, _ volume.Node, name string) (volume.Node, error) {
	err, isKnown := g.knows[name]
	if !isKnown {
		err = wire.Errorf(wire.CodePathNotFound, "%s is not there", name)
	}
	return volume.Node{Path: "exact " + name, Kind: wire.File}, err
}

// A program has seen README and "readme (2)", and then the server lists only the second one, with an error. Whoever asks for README hears that error, and
// never gets the other file. A name that nobody has seen can still differ in case, as everywhere on Windows.
func TestLookInAListWithAGap(t *testing.T) {
	unsure := wire.Errorf(wire.CodeRemoteError, "nobody can say whether it is gone")
	tr := newTree(gaps{newServer().view(), named("readme", "Report.txt"), map[string]error{"README": unsure, "REPORT.TXT": nil}})
	for at, want := range map[string]string{`\readme`: "readme", `\README`: "", `\ReadMe`: "readme", `\report.txt`: "Report.txt", `\REPORT.TXT`: "exact REPORT.TXT"} {
		n, _, _, err := tr.look(t.Context(), at)
		if want == "" {
			if wire.CodeOf(err) != wire.CodeRemoteError {
				t.Errorf("%s: got %q, %v; want the error of the list", at, n.Path, err)
			}
		} else if err != nil || n.Path != want {
			t.Errorf("%s: got %q, %v; want %q", at, n.Path, err, want)
		}
	}
}

func TestTicks(t *testing.T) {
	const day = 24 * 60 * 60 * 1e7
	for when, want := range map[time.Time]uint64{
		time.Unix(0, 0):    116444736000000000,
		time.Unix(1, 200):  116444736010000002,
		time.Unix(-1, 100): 116444735990000001,
		time.Date(1601, 1, 2, 0, 0, 0, 0, time.UTC):         day,
		time.Date(1500, 1, 1, 0, 0, 0, 0, time.UTC):         0,
		time.Date(2300, 1, 1, 0, 0, 0, 0, time.UTC):         255304 * day,
		time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC):       3067670 * day,
		time.Date(292277020000, 1, 1, 0, 0, 0, 0, time.UTC): (900_000_000_000 + 11644473600) * 1e7,
	} {
		if got := ticks(when); got != want {
			t.Errorf("%v: got %d, want %d", when, got, want)
		}
	}
}
