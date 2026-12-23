package engine

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// passed is what ownFiles lets through.
type passed struct{ queue.Files }

func (passed) List(context.Context, wire.Location) (wire.Listing, error) { return wire.Listing{}, nil }
func (passed) MakeFolder(context.Context, wire.Location) error           { return nil }
func (passed) Mark(context.Context, queue.Upload) error                  { return nil }
func (passed) Upload(context.Context, queue.Upload, func(queue.Progress)) (queue.Receipt, error) {
	return queue.Receipt{}, nil
}

// Nothing is copied from the folders of the engine or to them, whatever they are called.
func TestOwnFiles(t *testing.T) {
	if os.PathSeparator != '/' {
		t.Skip("there is no connection to the local disk here")
	}
	dirs, folder := tempDirs(t), t.TempDir()
	keyFile := filepath.Join(folder, "key")
	if err := errors.Join(
		dirs.Create(),
		os.WriteFile(filepath.Join(dirs.Config, "connections.sealed"), nil, 0o600),
		os.WriteFile(filepath.Join(dirs.Root, "note"), nil, 0o600),
		os.WriteFile(keyFile, nil, 0o600),
		os.WriteFile(filepath.Join(folder, "key.txt"), nil, 0o600),
		os.Symlink(dirs.Config, filepath.Join(folder, "link")),
		os.Symlink(keyFile, filepath.Join(folder, "link to key")),
	); err != nil {
		t.Fatal(err)
	}
	connections := store.NewMemory()
	if err := errors.Join(
		connections.Add(store.Connection{ID: "c_disk", Type: "local", Root: dirs.Root}),
		connections.Add(store.Connection{ID: "c_server", Type: "sftp"}),
	); err != nil {
		t.Fatal(err)
	}
	runtime, err := rcl.Start(rcl.Config{ConfigDir: dirs.Config, CacheDir: dirs.Cache, Store: connections,
		Logger: slog.New(slog.DiscardHandler), Redactor: redact.New()})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := runtime.Close(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	files := ownFiles{Files: passed{}, store: connections, runtime: runtime, places: func() []string {
		return []string{dirs.Config, dirs.State, dirs.Cache, dirs.Runtime, filepath.Join(folder, "gone"), "", keyFile}
	}}

	local := func(path string) wire.Location { return wire.Location{Connection: wire.LocalID, Path: path[1:]} }
	fine := local(filepath.Join(folder, "key.txt"))
	for _, test := range []struct {
		at  wire.Location
		own bool
	}{
		{local(dirs.Config), true},
		{local(filepath.Join(dirs.Config, "connections.sealed")), true},
		{local(filepath.Join(dirs.Runtime, "engine.json")), true},
		{local(filepath.Join(dirs.State, "not", "there", "yet")), true},
		{local(dirs.Cache), true},
		{local(keyFile), true},
		{local(filepath.Join(folder, "link", "connections.sealed")), true},
		{local(filepath.Join(folder, "link", "new")), true},
		{local(filepath.Join(folder, "link to key")), true},
		{wire.Location{Connection: "c_disk", Path: "config"}, true},
		{wire.Location{Connection: "c_disk", Path: "run/engine.json"}, true},
		{wire.Location{Connection: "c_disk"}, false},
		{wire.Location{Connection: "c_disk", Path: "note"}, false},
		{wire.Location{Connection: "c_server", Path: dirs.Config[1:]}, false},
		{local(folder), false},
		{fine, false},
		{local(filepath.Join(folder, "gone")), false},
	} {
		_, list := files.List(t.Context(), test.at)
		_, from := files.Upload(t.Context(), queue.Upload{Source: test.at, Target: fine}, nil)
		_, to := files.Upload(t.Context(), queue.Upload{Source: fine, Target: test.at}, nil)
		for what, err := range map[string]error{
			"List": list, "Upload from": from, "Upload to": to,
			"MakeFolder": files.MakeFolder(t.Context(), test.at),
			"Mark":       files.Mark(t.Context(), queue.Upload{Target: test.at}),
		} {
			if test.own && wire.CodeOf(err) != wire.CodeBadRequest || !test.own && err != nil {
				t.Errorf("%s %+v: %v", what, test.at, err)
			}
		}
	}
	if err := files.MakeFolder(t.Context(), wire.Location{Connection: "c_gone", Path: "a"}); wire.CodeOf(err) != wire.CodeNotFound {
		t.Errorf("a connection that is gone: %v", err)
	}
}

func TestLogOfRclone(t *testing.T) {
	const link = "Can't follow symlink without -L/--copy-links"
	say := func(level slog.Level) string {
		var out bytes.Buffer
		log := slog.New(calmer{slog.NewTextHandler(&out, &slog.HandlerOptions{Level: level})}).With("group", "a").WithGroup("b")
		log.Debug("details")
		log.Info("Copied (new)")
		log.Log(t.Context(), rcloneNotice, link)
		log.Log(t.Context(), rcloneNotice, "a notice")
		log.Error("an error")
		return out.String()
	}
	normal := say(slog.LevelInfo)
	if strings.Count(normal, "\n") != 2 || !strings.Contains(normal, "a notice") || !strings.Contains(normal, "an error") {
		t.Errorf("the log has %s", normal)
	}
	if all := say(slog.LevelDebug); strings.Count(all, "\n") != 5 {
		t.Errorf("the log for debugging has %s", all)
	}
}
