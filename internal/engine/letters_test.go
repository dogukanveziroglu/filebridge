package engine

import (
	"context"
	"crypto/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// letterFront shows volumes as drives that are only in its table, so whoever asks the system about one of them finds nothing there.
type letterFront struct{ volume.Front }

type letterMount struct {
	volume.Mounted
	name string
	view volume.View
	gone chan struct{}
}

func (letterFront) Problem() error                    { return nil }
func (letterFront) CleanUp(string, uint32) error      { return nil }
func (letterFront) MayWrite() error                   { return wire.Errorf(wire.CodeCannotWrite, "only to read") }
func (letterFront) ClosesFiles() bool                 { return true }
func (letterFront) MakesFolders() bool                { return false }
func (letterFront) Notes(string) []string             { return nil }
func (letterFront) OnNetwork(m volume.Mounted) string { return `\\filebridge\` + m.(*letterMount).name }
func (letterFront) Leads(drive string) string {
	return map[string]string{"T:": `S:\more`}[drive]
}

func (letterFront) Drives() (map[string]volume.Drive, error) {
	return map[string]volume.Drive{"C:": {What: "a disk"}, "D:": {What: "a disk"}, "T:": {What: `another name for S:\more`}}, nil
}

func (letterFront) Mount(v volume.View, m volume.Mount) (volume.Mounted, error) {
	return &letterMount{name: m.Name, view: v, gone: make(chan struct{})}, nil
}
func (m *letterMount) Places() []string {
	select {
	case <-m.gone:
		return nil
	default:
		return []string{"S:", `\\filebridge\` + m.name}
	}
}
func (m *letterMount) Unmount(bool) error     { close(m.gone); return nil }
func (m *letterMount) Gone() <-chan struct{}  { return m.gone }
func (m *letterMount) Ended() <-chan struct{} { return m.gone }
func (m *letterMount) Number() uint32         { return 1 }

// Find finds names as Windows does: in any case.
func (m *letterMount) Find(ctx context.Context, names []string) (string, error) {
	at := m.view.Root()
	for _, name := range names {
		all, err := m.view.List(ctx, at)
		if err != nil {
			return "", err
		}
		i := slices.IndexFunc(all, func(n volume.Named) bool { return strings.EqualFold(n.Name, name) })
		if i < 0 {
			return "", wire.Errorf(wire.CodePathNotFound, "%s is not there", name)
		}
		at = all[i].Node
	}
	return at.Path, nil
}

// A volume is the drive S:, and T: leads into it. The engine never looks at either of them: it goes to the server, or says no.
func TestVolumeThatIsADrive(t *testing.T) {
	d := newOnDrives(t, letterFront{})
	bucket := rand.Text()
	for name, content := range map[string]string{"a.txt": "a", "more/b.txt": "b"} {
		if err := d.put("c_objects", bucket+"/"+name, content); err != nil {
			t.Fatal(err)
		}
	}
	d.write(t, 0, "own.txt", "own")
	v, err := d.Volumes().Create(t.Context(), wire.NewVolume{Connection: "c_objects", Path: bucket, Name: "NAS", Place: `s:\`, ReadOnly: true})
	if err == nil {
		v, err = d.Volumes().Mount(t.Context(), v.ID)
	}
	if err != nil || v.Place != "S:" || v.NetworkPath != `\\filebridge\NAS` {
		t.Fatalf("mounted as %+v, %v", v, err)
	}
	if has := d.VolumeSupport(); has.Folder != "" || !slices.Contains(has.Drives, "Z:") || slices.Contains(has.Drives, "S:") || slices.Contains(has.Drives, "T:") || has.OnlyRead == "" {
		t.Errorf("this computer can have %+v", has)
	}

	at := func(path string) wire.Location { return wire.Location{Connection: wire.LocalID, Path: path} }
	list := func(path string, want ...string) {
		t.Helper()
		listing, err := d.Files(t.Context(), wire.LocalID, path)
		var got []string
		for _, e := range listing.Entries {
			got = append(got, e.Path+"="+e.Volume)
		}
		if slices.Sort(got); err != nil || !slices.Equal(got, want) {
			t.Errorf("in %q are %q, %v; want %q", path, got, err, want)
		}
	}
	if !names.HasDrives { // or the system says which there are, and this S: is not one
		list("", "C:=", "D:=", "E:=", "S:=NAS", "T:=NAS")
	}
	list("S:", "S:/a.txt=", "S:/more=")
	list("s:/more", "s:/more/b.txt=")
	list("S:/MORE", "S:/MORE/b.txt=") // Windows does not mind

	// The old versions are those of the file that programs see at that path, and not of one that nobody can see there.
	if p, _, err := (services{core: d.core.(*realCore)}).withVersions(t.Context(), at("S:/MORE/B.txt")); err != nil || p.Asked != (wire.Location{Connection: "c_objects", Path: bucket + "/more/b.txt"}) {
		t.Errorf("the old versions are those of %+v, %v", p.Asked, err)
	}

	w, err := d.Walks().Start(t.Context(), wire.NewWalk{At: []wire.Location{at("S:/MORE")}, Find: &wire.Find{Name: "b.txt"}})
	for end := time.Now().Add(time.Minute); err == nil && w.State != wire.WalkDone && time.Now().Before(end); time.Sleep(time.Millisecond) {
		w, err = d.Walks().Get(w.ID, "")
	}
	if err != nil || len(w.Hits) != 1 || w.Hits[0].Path != "S:/MORE/b.txt" {
		t.Errorf("a search in a folder of the drive finds %+v, %v", w.Hits, err)
	}

	target := d.here(1, "copies")
	d.mkdir(t, 1, "copies")
	d.do(t, wire.NewTransfer{Sources: wire.Sources(at("S:/A.TXT"), at("T:/b.txt"), d.here(0, "own.txt")), Target: &target})
	d.want(t, "after the copies", 1, map[string]string{"copies/a.txt": "a", "copies/b.txt": "b", "copies/own.txt": "own"})

	drive, below, link, own := at("S:"), at("S:/more"), at("T:"), d.here(0, "own.txt")
	for what, test := range map[string]struct {
		n           wire.NewTransfer
		field, text string
	}{
		"all of it":                 {wire.NewTransfer{Sources: wire.Sources(drive), Target: &target}, "sources", "This is all of “NAS”"},
		"a target":                  {wire.NewTransfer{Sources: wire.Sources(own), Target: &drive}, "target", "This drive shows “NAS”"},
		"a target below":            {wire.NewTransfer{Sources: wire.Sources(own), Target: &below}, "target", "choose the connection"},
		"a target on another drive": {wire.NewTransfer{Sources: wire.Sources(own), Target: &link}, "target", "This drive shows “NAS”"},
		"a move":                    {wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at("S:/a.txt")), Target: &target}, "sources", "To change something there"},
		"a deletion":                {wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(own, at("T:/b.txt"))}, "sources", "To change something there"},
	} {
		_, err := d.Transfers().Create(t.Context(), test.n)
		wantField(t, what, err, wire.CodeBadRequest, test.field, test.text)
	}
	_, err = d.NewFolder(t.Context(), wire.LocalID, wire.NewFolder{Path: "S:/new"})
	wantField(t, "a new folder", err, wire.CodeBadRequest, "path", "This drive shows “NAS”")
	if _, err := d.Create(t.Context(), wire.NewConnection{Type: "crypt", Label: "secret", BuildsOn: []wire.Reference{{Connection: wire.LocalID, Path: "S:/more"}}}); err == nil || !strings.Contains(err.Error(), "NAS") {
		t.Errorf("an encrypted folder on it: %v", err)
	}
	files := d.core.(*realCore).files
	if err := files.check(t.Context(), at("S:/a.txt")); !isInVolume(err) {
		t.Errorf("a step of the queue there: %v", err)
	}
	if err := files.own.mayShow(t.Context(), "C:"); !names.HasDrives && wire.CodeOf(err) != wire.CodeBadRequest {
		t.Errorf("the drive with the folder of the engine as a place: %v", err)
	}
	if err := files.own.mayShow(t.Context(), "Q:"); err != nil {
		t.Errorf("another drive as a place: %v", err)
	}

	if !names.HasDrives { // or it would look at every file of this computer
		w, err := d.Walks().Start(t.Context(), wire.NewWalk{At: []wire.Location{at("")}, Find: &wire.Find{Name: "b.txt"}})
		for end := time.Now().Add(time.Minute); err == nil && w.State != wire.WalkDone && time.Now().Before(end); time.Sleep(time.Millisecond) {
			w, err = d.Walks().Get(w.ID, "")
		}
		if err != nil || len(w.Hits) != 1 || w.Hits[0].Path != d.folder[1]+"/copies/b.txt" {
			t.Errorf("a search in all drives finds %+v, %v", w.Hits, err)
		}
	}

	// Without the volume it is a drive as any other. No disk is there.
	if _, err := d.Volumes().Unmount(t.Context(), v.ID, false); err != nil {
		t.Fatal(err)
	}
	if listing, err := d.Files(t.Context(), wire.LocalID, "S:"); err == nil {
		t.Errorf("after the end: %+v", listing)
	}
}
