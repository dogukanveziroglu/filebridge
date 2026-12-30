package transfer

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Nothing new gets the name of a device, whichever way it comes. What has one already can be read, copied and moved, also to the trash.
func TestNamesOfDevices(t *testing.T) { // not beside others, because it changes what this computer is
	was := hasDevices
	defer func() { hasDevices = was }()
	hasDevices = true
	from, to, files := localDisk(t), localDisk(t), New(runtime)
	from.write("a.txt", "a")
	from.write("aux.c", "a program")
	to.write("folder/b.txt", "b")
	refused := func(what string, err error) {
		t.Helper()
		if wire.CodeOf(err) != wire.CodeBadRequest || !strings.Contains(err.Error(), "keeps that name for a device") {
			t.Errorf("%s: %v, want a refusal", what, err)
		}
	}
	for _, name := range []string{"CON", "folder/nul.txt", "aux.c", "COM1"} {
		u := newUpload(t, files, from.at("a.txt"), to.at(name))
		_, err := files.Upload(t.Context(), u, ignore)
		refused("a copy to "+name, err)
		refused("a new file "+name, second(files.NewFile(t.Context(), to.at(name), nil)))
		refused("a new folder "+name, files.MakeFolder(t.Context(), to.at(name)))
		refused("a new folder in "+name, files.MakeFolder(t.Context(), to.at(name+"/below/further")))
		m := queue.Move{Item: strings.ToLower("m" + strings.NewReplacer("/", "", ".", "").Replace(name)), Connection: to.id, From: "folder/b.txt", To: name, Kind: wire.File}
		err = files.Move(t.Context(), m)
		refused("another name "+name, err)
		if !errors.As(err, new(*queue.Refused)) {
			t.Errorf("another name %s: nobody says for certain that nothing has happened: %v", name, err)
		}
		if there, err := files.Has(t.Context(), to.at(name)); err != nil || there {
			t.Errorf("%s is there: %v, %v", name, there, err)
		}
	}
	to.wantFile(t, "folder/b.txt", "b")
	// An old version comes from a service that takes every name.
	g, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	server.Put("a.txt", "a")
	found, err := files.Versions(t.Context(), g.at("a.txt"))
	if err != nil || len(found.Versions) != 1 {
		t.Fatalf("got %+v, %v", found, err)
	}
	folder := filepath.ToSlash(t.TempDir())
	_, err = files.SaveVersion(t.Context(), Saving{At: g.at("a.txt"), Version: found.Versions[0].ID, Folder: inBuiltIn(folder), Name: "nul.txt"})
	refused("an old version as nul.txt", err)
	if e, ok := errors.AsType[*wire.Error](err); !ok || e.Details == nil || e.Details.Field != "name" {
		t.Errorf("an old version as nul.txt: %+v, want the field of the name", e)
	}
	wantHere(t, "an old version as nul.txt", folder, map[string]string{})
	// What was to go into a folder that nobody could make has the same reason, and not that its folder is gone. One that is there takes it.
	_, err = files.Upload(t.Context(), newUpload(t, files, from.at("a.txt"), to.at("aux/deep/a.txt")), ignore)
	refused("a copy into a folder that cannot be there", err)
	to.write("aux/old.txt", "old")
	copyTo(t, files, from.at("a.txt"), to.at("aux/a.txt"))
	to.wantFile(t, "aux/a.txt", "a")
	copyTo(t, files, from.at("aux.c"), to.at("folder/program.c"))
	to.wantFile(t, "folder/program.c", "a program")
	trash, err := files.TrashFolder(t.Context(), from.at(""), "0123456789")
	if err != nil {
		t.Fatal(err)
	}
	if err := files.Move(t.Context(), queue.Move{Item: "away", Connection: from.id, From: "aux.c", To: trash + "/aux.c", Kind: wire.File}); err != nil {
		t.Errorf("to the trash: %v", err)
	}
	from.wantFile(t, trash+"/aux.c", "a program")
}
