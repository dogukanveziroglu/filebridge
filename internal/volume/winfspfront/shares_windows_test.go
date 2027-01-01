package winfspfront

import (
	"os"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
)

// A script mirrors the second path of a drive. It must not find another server there because the drives have come in another order.
func TestPlacesOnTheNetworkStay(t *testing.T) {
	f := needWinFsp(t)
	found := map[string]string{}
	for _, order := range [][]string{{"a:b", "a-b", "NAS.", "NAS"}, {"NAS", "NAS.", "a-b", "a:b"}} {
		var all []volume.Mounted
		for _, name := range order {
			m, err := f.Mount(someFiles().view(), volume.Mount{Volume: "v_" + name, Name: name, Place: freeDrive(t)})
			if err != nil {
				t.Fatal(err)
			}
			all = append(all, m)
			share := m.Places()[1]
			if before := found[name]; before != "" && share != before {
				t.Errorf("%q is at %s now, and was at %s", name, share, before)
			}
			found[name] = share
			if names, err := os.ReadDir(share + `\`); err != nil || len(names) != 5 {
				t.Errorf("%s: %v, %v", share, names, err)
			}
		}
		for _, m := range all {
			if err := m.Unmount(true); err != nil {
				t.Error(err)
			}
		}
	}
	if found["NAS"] != `\\filebridge\NAS` || found["a-b"] != `\\filebridge\a-b` {
		t.Errorf("they are at %q", found)
	}
}
