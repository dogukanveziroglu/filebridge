package rcl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/lib/encoder"
)

// oddNames are different names on a disk that look much the same to rclone.
var oddNames = []string{
	"a‛b", "a‛‛b", "a‛‛‛b", "‛", "‛‛", "AC／DC", "AC‛／DC", "AC‛‛／DC", "␀", "‛␀", "‛‛␀", "．", "‛．", "．．", "‛．‛．", "．a",
	"line\nbreak", "line␊break", "line‛␊break", "\x7f", "␡", "‛␡", "␠", " ", "～", "‛FF", "a\\b", "a＼b", "a:b", "a：b",
}

// Every file has its name as its content. What a listing shows is what is read, and never another file.
func TestEveryNameLeadsToItsFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("such names cannot be on a disk")
	}
	r, s := testRuntime(t, nil)
	// The names of these folders are typed as they are, and must not be read as rclone's.
	disk := filepath.Join(t.TempDir(), "AC／DC", "a‛b", "x␊y")
	if err := os.MkdirAll(disk, 0o700); err != nil {
		t.Fatal(err)
	}
	server := trustedServer(t, s, "c_sftp", testssh.Config{})
	server.Mkdir("/AC／DC")
	server.Mkdir("/AC／DC/x␊y")
	sameTime := time.Unix(1_700_000_000, 0)
	content := func(name string) string { return fmt.Sprintf("%-30q", name)[:30] } // all of the same size
	for _, name := range oddNames {
		at := filepath.Join(disk, name)
		if err := errors.Join(os.WriteFile(at, []byte(content(name)), 0o600), os.Chtimes(at, sameTime, sameTime)); err != nil {
			t.Fatal(err)
		}
		server.WriteFile("/AC／DC/x␊y/"+name, content(name))
	}
	c, _ := s.Connection("c_sftp")
	c.Root = "/AC／DC/x␊y"
	_ = s.Add(c)
	_ = s.Add(store.Connection{ID: "c_disk", Type: "local", Root: disk})

	for id, folder := range map[string]string{"c_disk": "", "c_sftp": "", wire.LocalID: PathFromDisk(disk[1:])} {
		l, err := r.List(t.Context(), id, folder)
		if err != nil || !l.Complete || len(l.Entries) != len(oddNames) {
			t.Errorf("%s: %d of %d entries, complete %t, %q, %v", id, len(l.Entries), len(oddNames), l.Complete, l.Warnings, err)
		}
		err = r.Use(t.Context(), []string{id}, func(ctx context.Context, b []*Backend) error {
			var read []string
			for _, e := range l.Entries {
				o, found, err := b[0].Find(ctx, e.Path)
				if err != nil {
					t.Errorf("%s: %q: %v", id, e.Name, err)
					continue
				}
				if found.Path != e.Path {
					t.Errorf("%s: %q was found as %q", id, e.Path, found.Path)
				}
				in, err := o.Open(ctx)
				if err != nil {
					return err
				}
				got, err := io.ReadAll(in)
				if err := errors.Join(err, in.Close()); err != nil {
					return err
				}
				if want := content(PathToDisk(e.Name)); string(got) != want {
					t.Errorf("%s: %q has the content %s, want %s", id, e.Name, got, want)
				}
				read = append(read, string(got))
			}
			slices.Sort(read)
			if unique := slices.Compact(slices.Clone(read)); len(unique) != len(oddNames) {
				t.Errorf("%s: %d of %d files were read", id, len(unique), len(oddNames))
			}
			return nil
		})
		if err != nil {
			t.Error(err)
		}
	}
}

// Names as other programs show them come back as they were, and lead to the same file as the names in a list.
func TestNamesOfServers(t *testing.T) {
	for _, typ := range []string{"sftp", "smb", "webdav", "local"} {
		if typ == "local" && runtime.GOOS == "windows" {
			continue
		}
		for _, name := range oddNames {
			path := Names{}.FromServer(typ, "folder/"+name+"/"+name)
			if back := (Names{}).ToServer(typ, path); back != "folder/"+name+"/"+name {
				t.Errorf("%s: %q became %q and then %q", typ, name, path, back)
			}
			if typ == "sftp" && exactPath(path) != path {
				t.Errorf("%q is %q, and in a list %q", name, path, exactPath(path))
			}
		}
	}
}

func TestPathFromDisk(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("other characters are allowed there")
	}
	seen := map[string]string{}
	check := func(name string) {
		t.Helper()
		path := PathFromDisk(name)
		if back := PathToDisk(path); back != name {
			t.Fatalf("%q became %q and then %q", name, path, back)
		}
		if old, ok := seen[path]; ok && old != name {
			t.Fatalf("%q and %q are both %q", old, name, path)
		}
		seen[path] = name
		if exact := exactPath(path); exact != path {
			t.Fatalf("%q is written in another way: %q", path, exact)
		}
		if err := CheckPath(path); err != nil {
			t.Fatalf("%q: %v", path, err)
		}
	}
	for _, name := range oddNames {
		check(name)
		check("folder/" + name + "/" + name)
	}
	parts := append([]string{".", "\xe2", "\x80", "\x9b", "\xff", "\ufffd", "x"}, oddNames...)
	random := rand.New(rand.NewPCG(1, 2))
	for range 200_000 {
		name := ""
		for range 1 + random.IntN(5) {
			if random.IntN(3) > 0 {
				name += parts[random.IntN(len(parts))]
			} else if b := byte(1 + random.IntN(255)); b != '/' {
				name += string([]byte{b})
			}
		}
		// A backslash counts as a slash in paths, and "..\" is refused.
		if name != "" && !slices.Contains(strings.Split(name, `\`), "..") && !slices.Contains(strings.Split(name, `\`), ".") {
			check(name)
		}
	}
}

func TestValidPath(t *testing.T) {
	for path, want := range map[string]string{
		"a‛‛b/␊/ü": "a‛‛b/␊/ü", "a‛‛b/bad\xff\xfe": "a‛‛b/bad‛‛FF‛‛FE", "‛‛\xff": "‛‛‛‛‛‛FF",
	} {
		got := validPath(path)
		if got != want || exactPath(got) != got {
			t.Errorf("%q became %q, want %q", path, got, want)
		}
	}
}

// In a path, ／ can also stand for a slash in a name, which no name on a disk has. It must not
// lead to another folder.
func TestSlashInAName(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := trustedServer(t, s, "c_sftp", testssh.Config{})
	root := t.TempDir()
	_ = s.Add(store.Connection{ID: "c_disk", Type: "local", Root: root})
	server.Mkdir("/home")
	for _, folder := range []string{"a", "a／b"} {
		server.Mkdir("/home/" + folder)
		write(t, root, folder+"/")
	}
	server.Mkdir("/home/a/b")
	write(t, root, "a/b/", "a/b/inside", "a／b/right")
	server.WriteFile("/home/a/b/inside", "x")
	server.WriteFile("/home/a／b/right", "x")
	c, _ := s.Connection("c_sftp")
	c.Root = "/home"
	_ = s.Add(c)
	if runtime.GOOS == "windows" {
		return // the rest is about names that the engine does not change
	}
	for _, id := range []string{"c_disk", "c_sftp"} {
		for _, path := range []string{"a／b", "a‛／b"} {
			l, err := r.List(t.Context(), id, path)
			if err != nil || len(l.Entries) != 1 || l.Entries[0].Path != "a‛／b/right" {
				t.Errorf("%s: %q has %+v, %v", id, path, l.Entries, err)
			}
			if e, err := r.Stat(t.Context(), id, path); err != nil || e.Path != "a‛／b" || e.Kind != wire.Folder {
				t.Errorf("%s: %q is %+v, %v", id, path, e, err)
			}
			err = r.Use(t.Context(), []string{id}, func(ctx context.Context, b []*Backend) error {
				if own, err := b[0].Path(path); err != nil || own != "a‛／b" {
					t.Errorf("%s: %q is written as %q, %v", id, path, own, err)
				}
				if found, err := b[0].Has(ctx, path); err != nil || !found {
					t.Errorf("%s: %q: %t, %v", id, path, found, err)
				}
				_, err := b[0].Mount(path)
				return errors.Join(err, b[0].CheckFolder(ctx, path))
			})
			if err != nil {
				t.Error(err)
			}
		}
	}
}

// Below a wrapper, nobody looks at the paths any more. So rclone's own encoding stays there, which
// never makes a separator of a character.
func TestNamesBelowAWrapper(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := trustedServer(t, s, "c_sftp", testssh.Config{})
	s.add("c_top", "combine", map[string]string{"upstreams": "sftp=c_sftp:/"})
	for _, folder := range []string{"/AC", "/AC/DC", "/AC／DC", "/twins"} {
		server.Mkdir(folder)
	}
	for _, file := range []string{"/AC/DC/wrong", "/AC／DC/right", "/twins/a‛b", "/twins/a‛‛b", "/twins/c"} {
		server.WriteFile(file, "content")
	}
	if l, err := r.List(t.Context(), "c_top", "sftp/AC／DC"); err != nil || !slices.Equal(names(l), []string{"right"}) {
		t.Errorf("%+v, %v", l, err)
	}
	if l, err := r.List(t.Context(), "c_top", "sftp/twins"); err != nil || l.Complete || l.Lost == "" || !slices.Equal(names(l), []string{"c"}) {
		t.Errorf("%+v, %v", l, err)
	}
}

func TestSlash(t *testing.T) {
	r, s := testRuntime(t, nil)
	trustedServer(t, s, "c_sftp", testssh.Config{})
	c, _ := s.Connection("c_sftp")
	c.ID, c.Options["encoding"] = "c_chosen", "Slash,Dot,Colon"
	_ = s.Add(c)
	s.add("c_s3", "s3", map[string]string{"provider": "Minio", "endpoint": "http://127.0.0.1:1", "access_key_id": "key-id-1", "secret_access_key": "key-secret-1"})
	s.add("c_webdav", "webdav", map[string]string{"url": "http://127.0.0.1:1"})
	s.add("c_raw", "webdav", map[string]string{"url": "http://127.0.0.1:1", "encoding": "Raw"})
	s.add("c_memory", "memory", nil)
	s.add("c_combined", "combine", map[string]string{"upstreams": "a=c_sftp:/ b=c_memory:bucket"})
	for id, want := range map[string]string{
		wire.LocalID: "‛／", "c_sftp": "‛／", "c_chosen": "／", "c_s3": "／", "c_webdav": "／", "c_raw": "‛／", "c_memory": "", "c_combined": "",
	} {
		if id == wire.LocalID && runtime.GOOS == "windows" {
			want = "／"
		}
		err := r.Use(t.Context(), []string{r.Anywhere(id)}, func(_ context.Context, b []*Backend) error {
			if got := b[0].Slash(); got != want {
				t.Errorf("%s: %q, want %q", id, got, want)
			}
			// Where ／ would become a separator, it is never sent like that.
			if path, err := b[0].Path("AC／DC"); err != nil || want == realSlash && path != "AC‛／DC" || want != realSlash && path != "AC／DC" {
				t.Errorf("%s: the path is %q, %v", id, path, err)
			}
			return nil
		})
		if err != nil {
			t.Error(err)
		}
	}
}

// With every other encoding, two names on the server can become one path, which leads to only
// one of them. So none of them is shown, and the listing is not complete.
func TestTwoNamesWithOnePath(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := trustedServer(t, s, "c_chosen", testssh.Config{})
	server.Mkdir("/dir")
	for _, name := range []string{"a‛b", "a‛‛b", "c‛d", "good"} {
		server.WriteFile("/dir/"+name, "content")
	}
	server.Mkdir("/dir/x‛y")
	server.Mkdir("/dir/x‛‛y")
	server.Mkdir("/twins")
	server.WriteFile("/twins/a‛b", "content")
	server.WriteFile("/twins/a‛‛b", "content")
	c, _ := s.Connection("c_chosen")
	c.Options["encoding"] = "Slash,Dot,Colon"
	_ = s.Add(c)
	l, err := r.List(t.Context(), "c_chosen", "dir")
	if err != nil || l.Complete || len(l.Warnings) != 1 || !strings.Contains(l.Warnings[0], "4 entries") || !slices.Equal(names(l), []string{"c‛‛d", "good"}) {
		t.Errorf("%+v, %v", l, err)
	}
	for _, path := range []string{"dir/a‛‛b", "dir/x‛‛y"} {
		if e, err := r.Stat(t.Context(), "c_chosen", path); wire.CodeOf(err) != wire.CodeRemoteError {
			t.Errorf("%s: %+v, %v", path, e, err)
		}
	}
	if l, err := r.List(t.Context(), "c_chosen", "twins"); err != nil || l.Complete || l.Lost == "" || len(l.Entries) != 0 || len(l.Warnings) != 1 {
		t.Errorf("only twins: %+v, %v", l, err)
	}
	// They say nothing about other names.
	for _, path := range []string{"dir/gone", "twins/gone"} {
		_, err = r.Stat(t.Context(), "c_chosen", path)
		wantCode(t, err, wire.CodePathNotFound)
	}
	for dir, want := range map[string][]string{"dir": {"a‛‛b", "c‛‛d", "good", "x‛‛y"}, "twins": {"a‛‛b"}} {
		_ = r.Use(t.Context(), []string{"c_chosen"}, func(ctx context.Context, b []*Backend) error {
			all, isAll, err := b[0].NamesIn(ctx, dir)
			slices.Sort(all)
			if all = slices.Compact(all); err != nil || !isAll || !slices.Equal(all, want) {
				t.Errorf("%s: %q, %t, %v", dir, all, isAll, err)
			}
			return nil
		})
	}
	// This name leads nowhere. That is an error, and never another file.
	err = r.Use(t.Context(), []string{"c_chosen"}, func(ctx context.Context, b []*Backend) error {
		_, _, err := b[0].Find(ctx, "dir/c‛‛d")
		return err
	})
	wantCode(t, err, wire.CodeRemoteError)
}

func TestTwins(t *testing.T) {
	ctx := listingContext(t)
	f := &fakeFs{}
	list := func(entries ...fs.DirEntry) wire.Listing {
		t.Helper()
		f.list = func(string) (fs.DirEntries, error) { return append(files("z"), entries...), nil }
		l, err := listFolder(ctx, f, "")
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	file := func(name string) fs.DirEntry { return files(name)[0] }
	folder := func(name string) fs.DirEntry { return fs.NewDir(name, time.Time{}) }

	for _, isObjectStore := range []bool{false, true} {
		f.features.CanHaveEmptyDirectories = !isObjectStore
		// As in Google Drive, where a folder can have two files of the same name.
		if l := list(file("a"), file("b"), file("a"), file("a")); l.Complete || !slices.Equal(names(l), []string{"b", "z"}) || !strings.Contains(l.Warnings[0], "3 entries") {
			t.Errorf("files: %+v", l)
		}
		if l := list(file("a"), folder("a")); !l.Complete || !slices.Equal(names(l), []string{"a", "a", "z"}) {
			t.Errorf("a file and a folder: %+v", l)
		}
		if l := list(folder("a‛‛b"), folder("a‛‛b")); l.Complete || !slices.Equal(names(l), []string{"z"}) {
			t.Errorf("two folders: %+v", l)
		}
		// In an object store that is one folder, with an object that marks it.
		want := []string{"z"}
		if isObjectStore {
			want = []string{"a.b 1", "z"}
		}
		if l := list(folder("a.b 1"), folder("a.b 1")); l.Complete != isObjectStore || !slices.Equal(names(l), want) {
			t.Errorf("a folder and its marker: %+v", l)
		}
	}
	for name, want := range map[string]bool{"docs": true, "a.b-c_1 (2)": true, "Üç": true, "a‛b": false, "a／b": false, "a?": false, "␊": false, " a": false, "a.": false} {
		if got := isPlain(name); got != want {
			t.Errorf("isPlain(%q) = %t", name, got)
		}
	}
}

// Each answer costs one request, and none of them reads a folder.
func TestHas(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := trustedServer(t, s, "c_sftp", testssh.Config{OnList: func(path string) { t.Errorf("%s was listed", path) }})
	server.Mkdir("/dir")
	server.WriteFile("/dir/file", "x")
	root := t.TempDir()
	write(t, root, "dir/", "dir/file")
	_ = s.Add(store.Connection{ID: "c_disk", Type: "local", Root: root})
	_ = s.Add(store.Connection{ID: "c_gone", Type: "local", Root: filepath.Join(root, "gone")})
	s.add("c_smb", "smb", map[string]string{"host": "127.0.0.1", "port": "1"})
	s.add("c_memory", "memory", nil)
	s.add("c_crypt", "crypt", map[string]string{"remote": "c_sftp:/dir", "password": obscure.MustObscure("crypt-pass-1"), "directory_name_encryption": "false"})
	has := func(id, path string) (found bool, err error) {
		err = r.Use(t.Context(), []string{id}, func(ctx context.Context, b []*Backend) (err error) {
			found, err = b[0].Has(ctx, path)
			return err
		})
		return found, err
	}
	for _, id := range []string{"c_sftp", "c_disk"} {
		for path, want := range map[string]bool{"": true, "dir": true, "dir/file": true, "gone": false, "dir/gone": false, "gone/file": false} {
			if got, err := has(id, path); err != nil || got != want {
				t.Errorf("%s: %q: %t, %v", id, path, got, err)
			}
		}
		_, err := has(id, "../dir")
		wantCode(t, err, wire.CodeBadRequest)
	}
	if found, err := has("c_gone", ""); found || err != nil {
		t.Errorf("a root that is gone: %t, %v", found, err)
	}
	for id, path := range map[string]string{"c_memory": "dir", "c_crypt": "dir", "c_smb": "share"} {
		if found, err := has(id, path); found || !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("%s: %t, %v", id, found, err)
		}
	}
	// No answer is not a no.
	if found, err := has("c_smb", "share/dir"); found || wire.CodeOf(err) != wire.CodeRemoteUnreachable {
		t.Errorf("a server that is off: %t, %v", found, err)
	}
}

// A name of a server is one name on Windows too, also if it looks like the path of something on a drive, and leads back to the same thing.
func TestNamesOnWindows(t *testing.T) {
	last := localEncoding
	t.Cleanup(func() { localEncoding = last })
	localEncoding = encoder.Base | encoder.EncodeWin | encoder.EncodeBackSlash | encoder.EncodeCtl | encoder.EncodeRightSpace | encoder.EncodeRightPeriod | encoder.EncodeInvalidUtf8 // as encoder.OS there
	seen := map[string]string{}
	for name, want := range map[string]string{
		"a:b": "a：b", "a:": "a：", "C:": "C：", "a：b": "a‛：b", "a?*<>|\"b": "a？＊＜＞｜＂b", `a\b`: "a＼b", "a.": "a．", "a ": "a␠", "a␊b": "a␊b", "‛␊": "‛␊", "a\xffb": "a‛FFb",
		"aux": "aux", "a／b": "a／b", " a": " a", ".a": ".a", "ü": "ü", "a.b": "a.b", "...": "..．",
	} {
		got := NameToDisk(name)
		if got != want {
			t.Errorf("%q is shown as %q, want %q", name, got, want)
		}
		if back := NameFromDisk(got); back != name {
			t.Errorf("%q leads back to %q and not to %q", got, back, name)
		}
		if other, isTaken := seen[got]; isTaken {
			t.Errorf("%q and %q are both %q", name, other, got)
		}
		seen[got] = name
	}
	clear(seen)
	for _, raw := range oddNames { // on a server, and as a list of it has them
		if raw == "␀" || strings.Contains(raw, "\x00") {
			continue
		}
		name := exactPath(encoder.EncodeRaw.ToStandardName(raw))
		got := NameToDisk(name)
		if other, isTaken := seen[got]; isTaken || NameFromDisk(got) != name || strings.ContainsAny(got, "<>:\"|?*\\/\n") || strings.HasSuffix(got, " ") || strings.HasSuffix(got, ".") {
			t.Errorf("%q, listed as %q, is shown as %q, which leads back to %q; %q is there too", raw, name, got, NameFromDisk(got), other)
		}
		seen[got] = name
	}
}
