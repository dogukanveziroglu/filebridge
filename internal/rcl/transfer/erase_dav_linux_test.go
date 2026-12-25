package transfer

import (
	"net/http"
	"path/filepath"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A disk is mounted deep in a chosen folder. The rename into the trash has taken it along, and the server shows it
// as a folder like any other.
func TestEraseWithDisksOnWebDAV(t *testing.T) {
	if !withDisks(t) {
		return
	}
	for _, serve := range []func(s *davServer, w http.ResponseWriter, r *http.Request){serveApache, serveNextcloud} {
		s := newDAVServer(t, serve)
		s.write(davTrash+"/photos/1.jpg", "1")
		folder(t, s.root, davTrash+"/photos/usb")
		mount(t, "tmpfs", filepath.Join(s.root, davTrash, "photos/usb"), "tmpfs", "")
		s.write(davTrash+"/photos/usb/important", "I")
		// A file can be the place for another one too.
		s.write(davTrash+"/mounted", "")
		mount(t, filepath.Join(s.base, "outside/precious"), filepath.Join(s.root, davTrash, "mounted"), "", "")
		s.write(davTrash+"/file", "F")
		before := tree(t, s.base)
		got := s.erase(t.Context(), New(runtime), false, s.things("photos", "mounted", "file")...)
		got.wantStays(t, "photos", wire.CodeCannotErase, "another disk")
		got.wantStays(t, "mounted", wire.CodeRemoteDenied, "403 Forbidden")
		if len(got.ended) != 3 || got.ended["file"] != nil {
			t.Errorf("%+v", got)
		}
		wantTree(t, s.base, without(before, served("file")...))
	}
}
