package transfer

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/testaccess"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/config/obscure"
)

// deeds are what other programs do to the files at any moment. An error means that there was nothing to do.
var deeds = map[string]func(s *scene) error{
	"edits it": func(s *scene) error {
		f, err := os.OpenFile(s.onDisk("a.txt"), os.O_WRONLY|os.O_TRUNC, 0)
		if err != nil {
			return err
		}
		_, err = f.WriteString(theirText)
		return errors.Join(err, f.Close())
	},
	"saves over it": func(s *scene) error {
		other := s.onDisk(".save")
		if err := os.WriteFile(other, []byte(theirText), 0o600); err != nil {
			return err
		}
		return os.Rename(other, s.onDisk("a.txt"))
	},
	"makes it": func(s *scene) error {
		f, err := os.OpenFile(s.onDisk("a.txt"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		_, err = f.WriteString(theirText)
		return errors.Join(err, f.Close())
	},
	"deletes it":       func(s *scene) error { return os.Remove(s.onDisk("a.txt")) },
	"deletes the copy": func(s *scene) error { return os.Remove(s.onDisk(s.temp())) },
	"damages the copy": func(s *scene) error {
		f, err := os.OpenFile(s.onDisk(s.temp()), os.O_WRONLY|os.O_TRUNC, 0)
		if err != nil {
			return err
		}
		_, err = f.WriteString("damaged")
		return errors.Join(err, f.Close())
	},
}

// Whatever others do between two requests, no version of theirs and no old one is lost, and the answer says
// what is there.
func TestReplaceWithOthers(t *testing.T) {
	eachFault(t, func(t *testing.T, make func(t testing.TB, f *faults) *target, at int, requests []string) {
		first := slices.IndexFunc(requests, isRename) + 1
		last := first
		for n, request := range requests {
			if isRename(request) {
				last = n + 1
			}
		}
		for name, do := range deeds {
			// These servers replace what gets the name right before the second rename. Nothing can ask them not to, and
			// the look before it does not see everything. See docs/design/engine.md, section 11.
			if replaces(strings.Split(t.Name(), "/")[1]) && at > first && at <= last && (name == "makes it" || name == "saves over it") {
				continue
			}
			if at < first && name != "saves over it" && !strings.Contains(t.Name(), "/openssh/") {
				continue // until then, all servers are alike
			}
			f := &faults{}
			s := newScene(t, make(t, f))
			if at%2 == 0 {
				s.old.Seen = nil
			}
			var versions map[string]int
			f.before = func(n int) {
				if n == at && do(s) == nil {
					versions = s.contents(t)
				}
			}
			f.arm(t, nil)
			kept, err := s.replace(t, nil)
			for content, n := range versions {
				if now := s.contents(t)[content]; content != theNew && content != "damaged" && now != n {
					t.Errorf("%s: %q was there %d times, and is there %d times", name, content, n, now)
				}
			}
			files := s.inFolder(t)
			if _, isThere := files[s.place()]; isThere != (kept.Old != nil) {
				t.Errorf("%s: it says %+v", name, kept.Old)
			}
			switch {
			case err == nil && name == "deletes it" && at > last:
			case err == nil:
				if files["a.txt"] != theNew && files["a.txt"] != theirText || files[s.temp()] != "" {
					t.Errorf("%s: it says that all is done", name)
				}
			case err == queue.ErrExists:
				if files["a.txt"] == "" || kept.Old == nil {
					t.Errorf("%s: it says that the name is taken", name)
				}
			case wire.CodeOf(err) != wire.CodeChanged && !errors.Is(err, queue.ErrDamaged):
				t.Errorf("%s: %v", name, err)
			case kept.Old == nil && files["a.txt"] == "":
				t.Errorf("%s: %v, and nothing has the name", name, err)
			}
			if t.Failed() {
				t.Fatalf("%+v, %v; %q; %q", kept, err, files, f.requests())
			}
		}
	})
}

// The server refuses to give the new file the name. The old one gets it back, and the answer is a refusal.
func TestReplaceRefused(t *testing.T) {
	t.Parallel()
	memory, server := sftpServer(t, testssh.Config{OnCommand: func(method, path, _ string, do func() error) error {
		if method == "Rename" && strings.HasSuffix(path, ".partial") {
			return os.ErrPermission
		}
		return do()
	}})
	dav := webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool {
		isRefused := r.Method == "MOVE" && strings.HasSuffix(r.URL.Path, ".partial")
		if isRefused {
			w.WriteHeader(http.StatusForbidden)
		}
		return isRefused
	})
	var renames atomic.Int32
	ftp := ftpServer(t, ftpConfig{onRename: func(do func() error) string {
		if renames.Add(1) == 2 {
			return "553 not allowed"
		}
		if do() != nil {
			return "550 failed"
		}
		return "250 done"
	}})
	server.Mkdir("/docs")
	server.WriteFile("/docs/a.txt", theOld)
	for name, to := range map[string]*target{"webdav": dav, "ftp": ftp} {
		s := newScene(t, to)
		kept, err := s.replace(t, nil)
		if !errors.As(err, new(*queue.Refused)) || kept != (queue.Kept{}) {
			t.Errorf("%s: %+v, %v", name, kept, err)
		}
		s.wantFiles(t, map[string]string{"a.txt": theOld, s.temp(): theNew})
	}

	files, source := New(runtime), localDisk(t)
	source.write("a.txt", theNew)
	u := newUpload(t, files, source.at("a.txt"), memory.at("docs/a.txt"))
	u.Replaces = true
	place, err := files.TrashFolder(t.Context(), memory.at("docs"), "op1")
	if err != nil {
		t.Fatal(err)
	}
	r, err := files.Upload(t.Context(), u, ignore)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := files.Replace(t.Context(), u, r, queue.Old{Place: place + "/a.txt"})
	if !errors.Is(err, queue.ErrCannotMove) || kept != (queue.Kept{}) { // it gives no reason
		t.Errorf("%+v, %v", kept, err)
	}
	memory.wantFile(t, "docs/a.txt", theOld)
	memory.wantNone(t, place+"/a.txt")
}

// If the old file cannot get its name back either, nobody may think that it is there. The next call goes on.
func TestReplaceStuckInBetween(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root may write into every folder")
	}
	f := &faults{}
	s := newScene(t, faultyServers["openssh"](t, f))
	renames := 0
	f.before = func(int) {
		if isRename(f.names[len(f.names)-1]) {
			if renames++; renames == 2 {
				if err := testaccess.Shut(s.onDisk("")); err != nil {
					t.Error(err)
				}
			}
		}
	}
	f.arm(t, nil)
	kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
	if err := testaccess.Unshut(s.onDisk("")); err != nil {
		t.Fatal(err)
	}
	if isAnswer(err) || kept != (queue.Kept{}) {
		t.Errorf("%+v, %v", kept, err)
	}
	s.wantFiles(t, map[string]string{s.place(): theOld, s.temp(): theNew})
	s.old.Ask = true
	kept, err = s.files.Replace(t.Context(), s.u, s.r, s.old)
	s.wantReplaced(t, kept, err)
}

// An SMB server refuses to rename a file that another client has open. Nothing has happened then.
func TestReplaceAnOpenFile(t *testing.T) {
	t.Parallel()
	to := smbShare(t, "data", nil)
	s := newScene(t, to)
	address, _ := startSMB(t)
	share := smbClient(t, address)
	f, err := share.OpenFile(filepath.Base(to.root)+`\`+s.folder+`\a.txt`, os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
	if refused := (*queue.Refused)(nil); !errors.As(err, &refused) || wire.CodeOf(err) != wire.CodeInUse || kept != (queue.Kept{}) {
		t.Errorf("%+v, %v", kept, err)
	}
	s.wantFiles(t, map[string]string{"a.txt": theOld, s.temp(): theNew})
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	kept, err = s.files.Replace(t.Context(), s.u, s.r, s.old)
	s.wantReplaced(t, kept, err)
}

// What has the name can be something else than a file of its own. Where a server says so, it stays. Where not,
// the thing itself goes to the trash, and what a link leads to stays as it is.
func TestReplaceSpecialThings(t *testing.T) {
	everyServer(t, func(t *testing.T, to *target) {
		isDAV := withBackend(t, to.id, func(b *rcl.Backend) bool { return b.Any(isWebDAV) })
		saysSo := !isDAV
		outside := localDisk(t)
		outside.write("x", theOld)
		for name, test := range map[string]struct {
			make  func(t *testing.T, name string) error
			stays bool
		}{
			"link to a file":       {func(_ *testing.T, name string) error { return os.Symlink("real.txt", name) }, saysSo},
			"link to a folder":     {func(_ *testing.T, name string) error { return os.Symlink("folder", name) }, true},
			"link out of the root": {func(_ *testing.T, name string) error { return os.Symlink(filepath.Join(outside.root, "x"), name) }, saysSo},
			"folder":               {func(_ *testing.T, name string) error { return os.Mkdir(name, 0o700) }, true},
			"hard link": {func(_ *testing.T, name string) error {
				return os.Link(filepath.Join(filepath.Dir(name), "real.txt"), name)
			}, false},
			"closed file": {func(t *testing.T, name string) error { return os.WriteFile(name, []byte(theOld), 0) }, false},
		} {
			if isDAV && name == "closed file" {
				continue // these servers say nothing about it
			}
			s := newScene(t, to)
			s.old.Seen = nil
			s.write("real.txt", theOld)
			s.write("folder/x", theirText)
			if err := errors.Join(os.Remove(s.onDisk("a.txt")), test.make(t, s.onDisk("a.txt"))); err != nil {
				t.Fatal(err)
			}
			kept, err := s.replace(t, nil)
			if !test.stays && name == "closed file" {
				if err := errors.Join(os.Chmod(s.onDisk(s.place()), 0o600), os.Chmod(s.onDisk("a.txt"), 0o600)); err != nil {
					t.Error(err)
				}
			}
			switch {
			case test.stays && (wire.CodeOf(err) != wire.CodeChanged || kept != (queue.Kept{})):
				t.Errorf("%s: %+v, %v", name, kept, err)
			case !test.stays && err != nil:
				t.Errorf("%s: %v", name, err)
			case !test.stays && kept.Unseen != (name == "link to a file"): // which leads nowhere from there
				t.Errorf("%s: %+v", name, kept)
			case kept.Unseen && (kept.Old != nil || !strings.Contains(kept.Warning, s.old.Place)), !test.stays && !kept.Unseen && kept.Old == nil:
				t.Errorf("%s: nobody knows where the old one is: %+v", name, kept)
			}
			if _, err := os.Lstat(s.onDisk(s.place())); (err == nil) == test.stays {
				t.Errorf("%s: in the trash: %v", name, err)
			}
			if test.stays { // and nothing is sent for the next copy
				s.u.Item += "b"
				if _, err := s.files.Upload(t.Context(), s.u, ignore); err != queue.ErrExists {
					t.Errorf("%s: Upload: got error %v, want ErrExists", name, err)
				}
			}
			s.to.wantFile(t, s.folder+"/real.txt", theOld)
			s.to.wantFile(t, s.folder+"/folder/x", theirText)
			outside.wantFile(t, "x", theOld)
		}
	})
}

// On FTP, nobody knows whether the disk of the server ignores case. The new file would replace the other one.
func TestReplaceAnotherSpelling(t *testing.T) {
	t.Parallel()
	to := ftpServer(t, ftpConfig{ignoresCase: true})
	s := newScene(t, to)
	if err := os.Rename(s.onDisk("a.txt"), s.onDisk("A.TXT")); err != nil {
		t.Fatal(err)
	}
	if kept, err := s.replace(t, nil); wire.CodeOf(err) != wire.CodeChanged || kept != (queue.Kept{}) {
		t.Errorf("%+v, %v", kept, err)
	}
	s.wantFiles(t, map[string]string{"A.TXT": theOld, s.temp(): theNew})
}

// A server that copies the new file to its name is still at it when a gateway gives up. What has the name by
// then is no file of somebody else.
func TestReplaceBehindAGateway(t *testing.T) {
	t.Parallel()
	to := webDAV(t, func(root string, w http.ResponseWriter, r *http.Request) bool {
		if r.Method != "MOVE" || !strings.HasSuffix(r.URL.Path, ".partial") {
			return false
		}
		half := filepath.Join(root, filepath.FromSlash(path.Dir(r.URL.Path)), "a.txt")
		if err := os.WriteFile(half, []byte(theNew[:5]), 0o600); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusGatewayTimeout)
		return true
	})
	s := newScene(t, to)
	for call := range 3 {
		kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
		// Whoever has sent the request knows what the gateway has said.
		if errors.Is(err, queue.ErrAtWork) != (call > 0) || isAnswer(err) || kept != (queue.Kept{}) {
			t.Errorf("call %d: %+v, %v", call, kept, err)
		}
		if call > 0 {
			s.restart()
		}
	}
	s.write("a.txt", theNew)
	kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old) // it has not deleted the old name yet
	s.wantReplaced(t, kept, err)
}

// To read a large file again can take hours. Meanwhile the old one has its name.
func TestReplaceReadsALargeFile(t *testing.T) {
	t.Parallel()
	source, to := localDisk(t), localDisk(t)
	source.write("a", text(readsSoon+1))
	for _, ask := range []bool{false, true} {
		name := fmt.Sprintf("ask %v", ask)
		to.write(name, theOld)
		files := New(runtime)
		u := newUpload(t, files, source.at("a"), to.at(name))
		u.Replaces = true
		folder, err := files.TrashFolder(t.Context(), to.at(""), "op1")
		if err != nil {
			t.Fatal(err)
		}
		r, err := files.Upload(t.Context(), u, ignore)
		if err != nil {
			t.Fatal(err)
		}
		place := folder + "/" + name
		if err := os.Rename(filepath.Join(to.root, name), filepath.Join(to.root, place)); err != nil {
			t.Fatal(err)
		}
		// The engine has stopped between the two renames.
		kept, err := New(runtime).Replace(t.Context(), u, r, queue.Old{Place: place, Ask: ask})
		if ask {
			if err != queue.ErrNotMoved || kept.Old != nil {
				t.Errorf("%+v, %v", kept, err)
			}
			to.wantFile(t, name, theOld)
			continue
		}
		if err != nil || kept.Old == nil {
			t.Errorf("%+v, %v", kept, err)
		}
		to.wantFile(t, place, theOld)
		if info, err := os.Stat(filepath.Join(to.root, name)); err != nil || info.Size() != r.Size {
			t.Errorf("%v, %v", info, err)
		}
	}
}

// Without its disk, a target can look as if all was done: the name can have the same content from an earlier
// copy.
func TestReplaceWithoutTheDisk(t *testing.T) {
	everyDisk(t, func(t *testing.T, to *target) {
		s := newScene(t, to)
		for _, name := range []string{"a.txt", s.temp()} {
			if err := os.Remove(s.onDisk(name)); err != nil {
				t.Fatal(err)
			}
		}
		trash := filepath.Dir(s.onDisk(s.place()))
		if err := os.Rename(trash, trash+"-elsewhere"); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"", "a.txt"} {
			if name != "" {
				s.write(name, theNew)
			}
			if kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old); isAnswer(err) || kept != (queue.Kept{}) {
				t.Errorf("%q: %+v, %v", name, kept, err)
			}
		}
		// With the temporary file, it is the right disk.
		s.write(s.temp(), theNew)
		kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
		if wantCode(t, err, wire.CodeChanged); kept != (queue.Kept{}) {
			t.Errorf("%+v", kept)
		}
		s.old.Seen = nil
		kept, err = s.files.Replace(t.Context(), s.u, s.r, s.old)
		if wantCode(t, err, wire.CodePathNotFound); kept != (queue.Kept{}) {
			t.Errorf("%+v", kept)
		}
		s.wantFiles(t, map[string]string{"a.txt": theNew, s.temp(): theNew})
	})
}

// A place that TrashFolder has not made is a mistake of the caller.
func TestReplaceNeedsATrash(t *testing.T) {
	t.Parallel()
	s := newScene(t, localDisk(t))
	s.old.Place = s.folder + "/b.txt"
	if kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old); isAnswer(err) || kept != (queue.Kept{}) {
		t.Errorf("%+v, %v", kept, err)
	}
	s.wantFiles(t, map[string]string{"a.txt": theOld, s.temp(): theNew})
}

// Somebody has made the file again after the old one had gone to the trash. That one goes there too, to
// another place.
func TestReplaceAtAnotherPlace(t *testing.T) {
	everyDisk(t, func(t *testing.T, to *target) {
		s := newScene(t, to)
		s.old.Seen = nil
		if err := os.Rename(s.onDisk("a.txt"), s.onDisk(s.place())); err != nil {
			t.Fatal(err)
		}
		s.write("a.txt", theirText)
		first := s.place()
		for range 2 {
			if kept, err := s.replace(t, nil); err != queue.ErrExists || kept.Old == nil || kept.Old.Path != s.old.Place {
				t.Fatalf("%+v, %v", kept, err)
			}
		}
		s.old.Place = path.Dir(s.old.Place) + "/a (2).txt"
		kept, err := s.replace(t, nil)
		if err != nil || kept.Old == nil || kept.Old.Path != s.old.Place || *kept.Old.Size != int64(len(theirText)) {
			t.Errorf("%+v, %v", kept, err)
		}
		s.wantFiles(t, map[string]string{"a.txt": theNew, first: theOld, s.place(): theirText})
	})
}

// ProFTPD says that a link is what it leads to, also if it is not asked to follow links, and would move that.
func TestReplaceWhereLinksAreFollowed(t *testing.T) {
	t.Parallel()
	to := trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
		const lstat, stat = 7, 17
		if packet[4] == lstat {
			packet[4] = stat
		}
		return testssh.Fate{}
	}})
	s := newScene(t, to)
	s.old.Seen = nil
	if err := errors.Join(os.Rename(s.onDisk("a.txt"), s.onDisk("real.txt")), os.Symlink("real.txt", s.onDisk("a.txt"))); err != nil {
		t.Fatal(err)
	}
	if kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old); wire.CodeOf(err) != wire.CodeChanged || kept != (queue.Kept{}) {
		t.Errorf("%+v, %v", kept, err)
	}
	s.u.Item += "b"
	if _, err := s.files.Upload(t.Context(), s.u, ignore); err != queue.ErrExists {
		t.Errorf("Upload: got error %v, want ErrExists", err)
	}
	s.wantFiles(t, map[string]string{"a.txt": "-> real.txt", "real.txt": theOld, strings.Replace(s.temp(), "b.partial", ".partial", 1): theNew})
}

// A server behind a wrapper works like the server itself, if that does not replace files.
func TestReplaceThroughAWrapper(t *testing.T) {
	t.Parallel()
	below, source, files := webDAV(t, nil), localDisk(t), New(runtime)
	to := throughRclone(t, connect(t, "crypt", "", map[string]string{
		"remote": below.id + ":", "password": obscure.MustObscure("crypt-pass-1"),
	}))
	source.write("a", theNew)
	if err := files.MakeFolder(t.Context(), to.at("dir")); err != nil {
		t.Fatal(err)
	}
	to.write("dir/a", theOld)
	seen, err := files.Look(t.Context(), to.at("dir/a"))
	if err != nil {
		t.Fatal(err)
	}
	folder, err := files.TrashFolder(t.Context(), to.at("dir"), "op1")
	if err != nil {
		t.Fatal(err)
	}
	u := newUpload(t, files, source.at("a"), to.at("dir/a"))
	u.Replaces = true
	r, err := files.Upload(t.Context(), u, ignore)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := files.Replace(t.Context(), u, r, queue.Old{Place: folder + "/a", Seen: &seen})
	if err != nil || kept.Old == nil || kept.Old.Path != folder+"/a" {
		t.Errorf("%+v, %v", kept, err)
	}
	to.wantFile(t, "dir/a", theNew)
	to.wantFile(t, folder+"/a", theOld)
	to.wantNone(t, partial(u))
}

// ProFTPD says "file" about a link, and only the list of its folder says more. Without that list, it could be one.
func TestKindOnFTPWithoutAList(t *testing.T) {
	needsDiskOfUnix(t)
	t.Parallel()
	var isRefused atomic.Bool
	to := ftpServer(t, ftpConfig{facts: "proftpd", before: func(command, _ string) string {
		if command == "MLSD" && isRefused.Load() {
			return "550 no"
		}
		return ""
	}})
	to.write("real", theOld)
	if err := errors.Join(os.Chmod(filepath.Join(to.root, "real"), 0o700), os.Symlink("real", filepath.Join(to.root, "a"))); err != nil {
		t.Fatal(err)
	}
	kindOf := func(name string) (kind wire.EntryKind, err error) {
		withBackend(t, to.id, func(b *rcl.Backend) bool { kind, err = b.KindOnFTP(t.Context(), name); return true })
		return kind, err
	}
	if kind, err := kindOf("a"); kind != wire.Link || err != nil {
		t.Errorf("with a list: %q, %v", kind, err)
	}
	isRefused.Store(true)
	if kind, err := kindOf("a"); kind == wire.File || err == nil {
		t.Errorf("without a list: %q, %v", kind, err)
	}
}
