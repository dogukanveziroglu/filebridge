package rcl

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/crypt"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/fs/object"
	tree "github.com/rclone/rclone/fs/walk"
)

// The backend crypt of rclone and the engine read and write one tree, in every setting of names, also behind another lens.
func TestOneTreeWithRclone(t *testing.T) {
	files := map[string]string{
		"letter.txt": "hello", "empty": "", "photos/Bütçe 2026.jpg": strings.Repeat("x", 100_000), "photos/写真/one-v2026-01-02-030405-678.txt": strings.Repeat("y", 64<<10),
		"photos/a-v2026-01-02-030405-678/b.bin": "b", " spaces /.hidden": "c", "say \"no\"!": "d",
	}
	r, s := testRuntime(t, nil)
	for what, settings := range map[string]map[string]string{
		"standard": {}, "base64": {"filename_encoding": "base64"}, "long": {"filename_encoding": "base32768"}, "readable folders": {"directory_name_encryption": "false"},
		"obfuscated": {"filename_encryption": "obfuscate"}, "readable": {"filename_encryption": "off"}, "ending": {"filename_encryption": "off", "suffix": ".enc"},
		"no ending": {"filename_encryption": "off", "suffix": "none"}, "salt": {"password2": obscure.MustObscure("salt")}, "only names": {"no_data_encryption": "true"},
	} {
		root := t.TempDir()
		s.addDisk(t, "c_disk", root) // each time another one, with others on it
		for _, id := range []string{"c_disk", "c_vault", "c_rclone"} {
			r.Invalidate(id)
		}
		var others []string
		for name, value := range settings {
			others = append(others, name, value)
		}
		s.addVault("c_vault", "right", on("c_disk", "vault"), others...)
		s.lensOn("c_photos", "alias", on("c_vault", "photos"))
		rclones := maps.Clone(settings)
		rclones["password"], rclones["remote"] = obscure.MustObscure("right"), filepath.Join(root, "vault")
		s.add("c_rclone", "crypt", rclones)

		for path, content := range files {
			if len(path)%2 == 0 { // half of them comes from each of the two
				if err := r.use(t.Context(), "c_rclone", func(ctx context.Context, f fs.Fs) error {
					_, err := f.Put(ctx, strings.NewReader(content), object.NewStaticObjectInfo(path, time.Now(), int64(len(content)), true, nil, nil))
					return err
				}); err != nil {
					t.Fatal(what, err)
				}
				continue
			}
			place, err := r.Lenses().Below(t.Context(), wire.Location{Connection: "c_vault", Path: path}, wire.File)
			if err != nil {
				t.Fatal(what, err)
			}
			seal, err := place.NewSeal(nil)
			if err != nil {
				t.Fatal(what, err)
			}
			stored, err := io.ReadAll(seal(strings.NewReader(content)))
			if err != nil {
				t.Fatal(what, err)
			}
			writeFile(t, filepath.Join(root, PathToDisk(place.Path)), string(stored)) // not every disk can have a quote in a name
		}

		theirs := map[string]string{}
		if err := r.use(t.Context(), "c_rclone", func(ctx context.Context, f fs.Fs) error {
			return tree.ListR(ctx, f, "", true, -1, tree.ListObjects, func(entries fs.DirEntries) error {
				for _, e := range entries {
					in, err := e.(*crypt.Object).Open(ctx)
					if err != nil {
						return err
					}
					content, err := io.ReadAll(in)
					if theirs[e.Remote()] = string(content); errors.Join(err, in.Close()) != nil || e.Size() != int64(len(content)) {
						t.Errorf("%s: rclone reads %d of %d bytes of %q, %v", what, len(content), e.Size(), e.Remote(), err)
					}
				}
				return nil
			})
		}); err != nil {
			t.Fatal(what, err)
		}
		if !maps.Equal(theirs, files) {
			t.Errorf("%s: rclone has %q", what, slices.Sorted(maps.Keys(theirs)))
		}

		ours := map[string]string{}
		for id, folder := range map[string]string{"c_vault": "", "c_photos": "photos/"} {
			var look func(path string)
			look = func(path string) {
				l, err := r.List(t.Context(), id, path)
				if err != nil || !l.Complete {
					t.Errorf("%s: the list of %q: %+v, %v", what, path, l, err)
				}
				for _, e := range l.Entries {
					if e.Kind == wire.Folder {
						look(e.Path)
						continue
					}
					if again, err := r.Stat(t.Context(), id, e.Path); err != nil || again.Path != e.Path || *again.Size != *e.Size || again.Kind != wire.File {
						t.Errorf("%s: %q is %+v, %v", what, e.Path, again, err)
					}
					place, err := r.Lenses().Below(t.Context(), wire.Location{Connection: id, Path: e.Path}, wire.File)
					if err != nil {
						t.Fatal(what, err)
					}
					stored, err := os.ReadFile(filepath.Join(root, PathToDisk(place.Path)))
					if err != nil {
						t.Fatal(what, err)
					}
					in, err := place.Open(bytes.NewReader(stored))
					if err != nil {
						t.Fatal(what, err)
					}
					content, err := io.ReadAll(in)
					if ours[folder+e.Path] = string(content); err != nil || e.Kind != wire.File || *e.Size != int64(len(content)) {
						t.Errorf("%s: %+v has %d bytes, %v", what, e, len(content), err)
					}
				}
			}
			look("")
		}
		if !maps.Equal(ours, files) {
			t.Errorf("%s: the engine has %q", what, slices.Sorted(maps.Keys(ours)))
		}
	}
}
