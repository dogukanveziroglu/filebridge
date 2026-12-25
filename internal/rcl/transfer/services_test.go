package transfer

import (
	"context"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configmap"
)

// The backend "testservice" is a wrapper around a folder for what cloud services do with names.
type testService struct {
	fs.Fs
	features *fs.Features
}

func init() {
	fs.Register(&fs.RegInfo{Name: "testservice", Description: "test", Options: fs.Options{
		// It looks for a name without its case, as Azure Files and OpenDrive do, and Move replaces what
		// it finds.
		{Name: "ignores_case", Default: false},
	}, NewFs: func(ctx context.Context, name, root string, m configmap.Mapper) (fs.Fs, error) {
		f, err := local.NewFs(ctx, name, root, configmap.Simple{})
		if err != nil {
			return nil, err
		}
		ignoresCase, _ := m.Get("ignores_case")
		s := &testService{Fs: f}
		s.features = (&fs.Features{CanHaveEmptyDirectories: true, CaseInsensitive: ignoresCase == "true"}).Fill(ctx, s)
		return s, nil
	}})
}

func (s *testService) Features() *fs.Features { return s.features }

// List shows a file with the name "twin" two times, as Google Drive does if there are two of them.
func (s *testService) List(ctx context.Context, dir string) (all fs.DirEntries, err error) {
	entries, err := s.Fs.List(ctx, dir)
	for _, entry := range entries {
		all = append(all, entry)
		if nameOf(entry.Remote()) == "twin" {
			all = append(all, entry)
		}
	}
	return all, err
}

func (s *testService) Move(ctx context.Context, o fs.Object, to string) (fs.Object, error) {
	entries, err := s.Fs.List(ctx, folderOf(to))
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if other, ok := entry.(fs.Object); ok && s.features.CaseInsensitive && isAlike(entry.Remote(), to) {
			if err := other.Remove(ctx); err != nil {
				return nil, err
			}
		}
	}
	return s.Fs.Features().Move(ctx, o, to)
}

func (s *testService) DirMove(ctx context.Context, _ fs.Fs, from, to string) error {
	return s.Fs.Features().DirMove(ctx, s.Fs, from, to)
}

func service(t *testing.T, options map[string]string) *target {
	root := t.TempDir()
	return onDisk(t, connect(t, "testservice", root, options), root)
}

func TestMoveOnAServiceThatIgnoresCase(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	to := service(t, map[string]string{"ignores_case": "true"})
	to.write("docs/Readme.txt", "precious")
	to.write("inbox/README.txt", "new")
	to.write("inbox/folder/x", "X")
	before := tree(t, to.root)
	for from, kind := range map[string]wire.EntryKind{"inbox/README.txt": wire.File, "inbox/folder": wire.Folder} {
		for _, name := range []string{"README.txt", "readme.TXT", "Readme.txt"} {
			if err := files.Move(t.Context(), newMove(to, from, "docs/"+name, kind)); err != queue.ErrExists {
				t.Errorf("%s to %s: got error %v, want ErrExists", from, name, err)
			}
		}
	}
	wantTree(t, to.root, before)
	for _, m := range []queue.Move{
		newMove(to, "inbox/README.txt", "docs/other.txt", wire.File), newMove(to, "docs/Readme.txt", "docs/README.txt", wire.File),
	} {
		if err := files.Move(t.Context(), m); err != nil {
			t.Errorf("%s to %s: %v", m.From, m.To, err)
		}
	}
	wantTree(t, to.root, map[string]string{
		"docs/": "", "docs/README.txt": "precious", "docs/other.txt": "new", "inbox/": "", "inbox/folder/": "", "inbox/folder/x": "X",
	})
}

// Two files with one name say nothing about other names in their folder.
func TestMoveInAFolderWithTwins(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	to := service(t, nil)
	to.write("a", "A")
	to.write("docs/b", "B")
	to.write("docs/twin", "T")
	for _, m := range []queue.Move{newMove(to, "a", "docs/a", wire.File), newMove(to, "docs/b", "docs/c", wire.File)} {
		if err := files.Move(t.Context(), m); err != nil {
			t.Errorf("%s to %s: %v", m.From, m.To, err)
		}
		m.Again = true
		if err := files.Move(t.Context(), m); err != nil {
			t.Errorf("%s to %s, once more: %v", m.From, m.To, err)
		}
	}
	if err := files.Move(t.Context(), newMove(to, "docs/a", "docs/twin", wire.File)); err != queue.ErrExists {
		t.Errorf("got error %v, want ErrExists", err)
	}
	_, err := files.Look(t.Context(), to.at("docs/twin")) // nobody can say which of them is meant
	wantCode(t, err, wire.CodeRemoteError)
	wantTree(t, to.root, map[string]string{"docs/": "", "docs/a": "A", "docs/c": "B", "docs/twin": "T"})
}
