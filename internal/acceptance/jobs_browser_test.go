//go:build unix

package acceptance

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Somebody compares two folders in the browser, begins, and saves it as a job; ui/e2e/jobs.spec.ts. Only this side looks at what is there.
func TestJobsInBrowser(t *testing.T) {
	home := t.TempDir()
	s := startScreens(t, "HOME="+home)
	server := overSFTP(s.engine, t.TempDir(), openSSH())
	if err := s.do("PATCH", "/v1/connections/"+server.connection, map[string]string{"label": "NAS"}, nil); err != nil {
		t.Fatal(err)
	}
	a := &aSide{e: s.engine, disk: filepath.Join(home, "Pictures"), at: wire.Location{Connection: wire.LocalID, Path: home[1:] + "/Pictures"}}
	b := &aSide{e: s.engine, disk: server.disk("backup/Album"), at: server.at("backup/Album")}
	when := time.Now().Add(-1000 * time.Hour).Truncate(time.Second)
	for at, content := range map[string]string{"a.jpg": "new", "b.jpg": "a new version", "same.jpg": "the same", "new/c.jpg": "in a folder", "new/d.jpg": "beside it"} {
		a.write(at, content, when.Add(time.Hour))
	}
	for at, content := range map[string]string{"b.jpg": "the old one", "same.jpg": "the same", "only there.txt": "precious", "other/one.txt": "first", "other/two.txt": "second"} {
		b.write(at, content, when)
	}
	b.write("same.jpg", "the same", when.Add(time.Hour))
	kept := b.all()

	s.browse("jobs", map[string]func() any{
		"places": func() any { return map[string]string{"home": home[1:], "server": server.connection} },
		"target": func() any { return slices.Sorted(maps.Keys(b.files())) },
		"away":   func() any { server.server.setAway(true); return nil },
		"back":   func() any { server.server.setAway(false); return nil },
		"empty": func() any {
			for at := range a.files() {
				if err := os.Remove(filepath.Join(a.disk, at)); err != nil {
					t.Error(err)
				}
			}
			return nil
		},
	})

	is := map[string]bool{}
	for _, content := range b.all() {
		is[content] = true
	}
	for at, content := range kept {
		if !is[content] {
			t.Errorf("what %q had is nowhere any more", at)
		}
	}
}
