package engine

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/api"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

type fakeVolumes struct{ api.Volumes }

func (fakeVolumes) Subscribe(func(wire.Volume), func(string)) {}

// reading notes what gets through the checks.
type reading struct {
	servers
	read *[]string
}

func (r reading) Open(_ context.Context, at wire.Location, _ wire.Entry, _ int64) (volume.Stream, wire.Entry, error) {
	*r.read = append(*r.read, at.Path)
	return nil, wire.Entry{}, nil
}

func (r reading) Whole(_ context.Context, at wire.Location, _ int64) ([]byte, wire.Entry, error) {
	*r.read = append(*r.read, at.Path)
	return nil, wire.Entry{}, nil
}

// A volume can show a folder of this computer through a lens. The store must not get to other programs in this way.
func TestVolumesCannotReadThePlacesOfTheEngine(t *testing.T) {
	d := newDisk(t)
	var read []string
	d.files.files = reading{d.passed, &read}
	for name, open := range map[string]func(at wire.Location) error{
		"open":  func(at wire.Location) error { _, _, err := d.files.Open(t.Context(), at, wire.Entry{}, 0); return err },
		"whole": func(at wire.Location) error { _, _, err := d.files.Whole(t.Context(), at, 1); return err },
	} {
		for _, path := range []string{d.places[0] + "/connections.sealed", d.keyFile} {
			if err := open(at(path)); wire.CodeOf(err) != wire.CodeBadRequest {
				t.Errorf("%s of %s: %v", name, path, err)
			}
		}
		if len(read) > 0 {
			t.Errorf("%s was read", read)
		}
		if err := open(at(d.home + "/docs/a.txt")); err != nil || len(read) != 1 {
			t.Errorf("%s of a file of the user: %v, %v", name, err, read)
		}
		read = nil
	}
}

// broken is a front on a computer that cannot show volumes.
type broken struct{ volume.Front }

func (broken) Problem() error {
	return &wire.Error{Code: wire.CodeMountUnavailable, Message: "no", Details: &wire.Details{Missing: []string{"fuse3"}}}
}

func TestVolumeSupport(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // the name of the same on Windows
	got := (&realCore{front: broken{}}).VolumeSupport()
	if got.Folder != filepath.Join(home, "filebridge") || got.Problem == nil || got.Problem.Code != wire.CodeMountUnavailable || got.Problem.Details.Missing[0] != "fuse3" {
		t.Errorf("got %+v with %+v", got, got.Problem)
	}
}
