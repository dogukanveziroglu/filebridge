//go:build unix

package engine

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A volume shows the files of a server on this computer. Their versions are at the server, and what filebridge has replaced there too.
func TestVersionsInAVolume(t *testing.T) {
	n := newShownNAS(t)
	t.Setenv("XDG_CONFIG_HOME", "")
	n.server.WriteFile("/docs/old.txt", "the old one")
	if err := errors.Join(os.Mkdir(n.home+"/Downloads", 0o700), os.Mkdir(n.home+"/cellar", 0o700),
		n.runtime.Edit("c_nas", nil, func(c *store.Connection) error { c.DownloadTo = n.home + "/cellar"; return nil }),
		n.db.Write(t.Context(), func(tx *sql.Tx) error {
			_, err := tx.Exec("INSERT INTO trash (id, transfer, transfer_id, item, connection, path, place, place_key, kind, created_at, replaced) VALUES ('i_1', 0, '', 0, 'c_nas', 'docs/a.txt', 'docs/old.txt', 'docs/old.txt', 'file', 0, 1)")
			return err
		})); err != nil {
		t.Fatal(err)
	}
	s, shown := n.Services(), n.here("filebridge/NAS")
	// Each one goes into the folder of the connection that was asked, because the user knows that one.
	for folder, at := range map[string]wire.Location{"cellar": {Connection: "c_nas", Path: "docs/a.txt"}, "Downloads": {Connection: wire.LocalID, Path: shown.Path + "/a.txt"}} {
		found, err := s.Versions(t.Context(), at)
		if err != nil || len(found.Versions) != 1 || found.Versions[0].ID != "i_1" {
			t.Errorf("%+v: got %+v, %v", at, found, err)
		}
		saved, err := s.SaveVersion(t.Context(), at.Connection, wire.SaveVersion{Path: at.Path, Version: "i_1"})
		if content, _ := os.ReadFile(saved.File); err != nil || string(content) != "the old one" || saved.File != filepath.Join(n.home, folder, "a.txt") {
			t.Errorf("%+v: saved %+v with %q, %v", at, saved, content, err)
		}
	}
	into := func(folder string) error {
		_, err := s.SaveVersion(t.Context(), "c_nas", wire.SaveVersion{Path: "docs/a.txt", Version: "i_1", Folder: folder})
		return err
	}
	wantField(t, "into the volume", into("/"+shown.Path+"/more"), wire.CodeBadRequest, "folder", "shows the files of a server", "choose another one")
	if _, err := n.Volumes().Unmount(t.Context(), n.volume.ID, false); err != nil {
		t.Fatal(err)
	}
	wantField(t, "into the volume that is off", into("/"+shown.Path), wire.CodeBadRequest, "folder", "shows the files of a server")
	if _, err := s.Versions(t.Context(), wire.Location{Connection: wire.LocalID, Path: shown.Path + "/a.txt"}); wire.CodeOf(err) != wire.CodeBadRequest || !strings.Contains(err.Error(), "not mounted") {
		t.Errorf("in the volume that is off: %v", err)
	}
	if text := n.log.text.String(); strings.Contains(text, "trap") {
		t.Errorf("somebody has looked into the volume: %s", text)
	}
}
