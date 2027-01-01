package nfsfront

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
	"github.com/dogukanveziroglu/filebridge/internal/nfs3/nfs3test"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
)

// partsOf returns where the server of a mount is, and the path that it wants to hear.
func partsOf(from string) (address, path string) {
	address, path, _ = strings.Cut(strings.TrimPrefix(from, "<"), ">:")
	return address, path
}

// The front, the server and the handler together, with a client in the place of macOS that asks in the same order.
func TestFrontWithItsServer(t *testing.T) {
	b := newMacBench(t)
	b.Parts = usual
	at := b.folder("NAS")
	film := bytes.Repeat([]byte("0123456789abcdef"), 64<<10) // 1 MiB
	view := newMemory()
	view.put("film", string(film))
	view.put("docs/a.txt", "one")
	var client *nfs3test.Client
	var top nfs3.Handle
	b.mac.mounting = func(from, at string) (string, error) {
		address, path := partsOf(from)
		ctx := t.Context()
		client = nfs3test.Dial(t, address)
		client.By = &nfs3.Caller{UID: uint32(os.Getuid()), GID: uint32(os.Getgid())}
		var err error
		if top, err = client.Mount(ctx, &nfs3.Caller{Groups: []uint32{0}}, path); err != nil {
			t.Fatal(err)
		}
		_, err1 := client.GetAttr(ctx, top)
		_, err2 := client.FSInfo(ctx, top)
		_, err3 := client.PathConf(ctx, top)
		_, err4 := client.FSStat(ctx, top)
		if err := errors.Join(err1, err2, err3, err4); err != nil {
			t.Errorf("while it mounts: %v", err)
		}
		b.mac.add("nfs", from, at)
		return "", nil
	}
	mounted, err := b.Mount(view, volume.Mount{Volume: "v_1", Name: "NAS", Place: at, IsOurs: true})
	if err != nil {
		t.Fatal(err)
	}
	names, err := client.ListAll(t.Context(), top, true)
	if err != nil || len(names) < 2 {
		t.Errorf("the list has %+v, %v", names, err)
	}
	found, err := client.Lookup(t.Context(), top, "film")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := client.ReadAll(t.Context(), found.Handle, 128<<10); err != nil || !bytes.Equal(got, film) {
		t.Errorf("the film has %d bytes, %v", len(got), err)
	}
	if err := mounted.Unmount(false); err != nil {
		t.Error(err)
	}
	wantClosedSoon(t, "ended", mounted.Ended())
	wantClosedSoon(t, "the connection", client.Gone())
}
