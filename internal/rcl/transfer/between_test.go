package transfer

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/config/obscure"
)

// This file is about what a move to another connection needs of the servers: they say before the copy whether the original
// can go, and after the rename it still looks as it was copied.

// everySource runs a test with the disk of this computer and with every real server that is installed. isKept says that
// Tidy leaves empty folders there, because the server could take along what is in them.
func everySource(t *testing.T, test func(t *testing.T, to *target, isKept bool)) {
	for name, make := range map[string]func(t testing.TB) *target{
		"local":   func(t testing.TB) *target { return localDisk(t) },
		"openssh": func(t testing.TB) *target { return openSSH(t, nil) },
		"like sftp of proftpd": func(t testing.TB) *target {
			to, _ := sftpOn(t, testssh.Config{Links: testssh.LikeProFTPD})
			return to
		},
		"samba":     func(t testing.TB) *target { return smbShare(t, "data", nil) },
		"apache":    func(t testing.TB) *target { return realApache(t).target },
		"vsftpd":    func(t testing.TB) *target { return realFTP(t, "vsftpd", "") },
		"proftpd":   func(t testing.TB) *target { return realFTP(t, "proftpd", "") },
		"pure-ftpd": func(t testing.TB) *target { return realFTP(t, "pure-ftpd", "") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test(t, make(t), name == "samba" || name == "apache")
		})
	}
}

// seen is what the lists of a server say about everything below a folder, by the path in it: the kind, and for a file the size
// and the time.
func seen(t testing.TB, files *Files, at wire.Location) map[string]string {
	t.Helper()
	all := map[string]string{}
	var read func(path string)
	read = func(path string) {
		listing, err := files.List(t.Context(), wire.Location{Connection: at.Connection, Path: path})
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		for _, e := range listing.Entries {
			name := strings.TrimPrefix(e.Path, at.Path+"/")
			if e.Kind == wire.Folder {
				all[name] = "folder"
				read(e.Path)
				continue
			}
			if e.Size == nil || e.MTime == nil && !strings.HasSuffix(t.Name(), "/vsftpd") { // which says it only for one file
				t.Fatalf("%s: the server says no size or no time: %+v", name, e)
			}
			all[name] = fmt.Sprint(e.Kind, *e.Size, e.MTime)
		}
	}
	read(at.Path)
	return all
}

// After the rename, the same names have to be in the folder, with the same sizes and times. Otherwise every original would
// look as if somebody had changed it at the last moment.
func TestOriginalsLookTheSameInTheTrash(t *testing.T) {
	t.Parallel()
	everySource(t, func(t *testing.T, to *target, _ bool) {
		files := New(runtime)
		to.write("papers/a.txt", "A")
		to.write("papers/sub/deeper/Ümlaut ğ 猫 #1%20.bin", "content")
		to.write("papers/sub/zero", "")
		to.write("single.txt", "single")
		folder(t, to.root, "papers/empty")
		for i, name := range []string{"papers/a.txt", "papers/sub/deeper/Ümlaut ğ 猫 #1%20.bin", "papers/sub/zero", "single.txt"} {
			at := time.Date(2019+i, 7, 3, 4, 5, 6, 0, time.UTC)
			if err := os.Chtimes(filepath.Join(to.root, name), at, at); err != nil {
				t.Fatal(err)
			}
		}
		before := seen(t, files, to.at("papers"))
		if len(before) != 6 {
			t.Fatalf("the server shows %q", before)
		}
		file, err := files.Look(t.Context(), to.at("single.txt"))
		if err != nil || file.Size == nil || file.MTime == nil || !strings.HasPrefix(file.MTime.Format(time.DateOnly), "2022-07-03") {
			t.Fatalf("%+v, %v", file, err)
		}
		trash, err := files.TrashFolder(t.Context(), to.at(""), "op1")
		if err != nil {
			t.Fatal(err)
		}
		for name, kind := range map[string]wire.EntryKind{"papers": wire.Folder, "single.txt": wire.File} {
			if err := moveAsForetold(t, files, to.root, newMove(to, name, trash+"/"+name, kind)); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
		if after := seen(t, files, to.at(trash+"/papers")); !maps.Equal(before, after) {
			t.Errorf("in the trash:\n%q\nwant\n%q", after, before)
		}
		moved, err := files.Look(t.Context(), to.at(trash+"/single.txt"))
		if err != nil || moved.Kind != file.Kind || moved.Size == nil || moved.MTime == nil || *moved.Size != *file.Size || !moved.MTime.Equal(*file.MTime) {
			t.Errorf("in the trash: %+v, %v, want %+v", moved, err, file)
		}
	})
}

// The folder for the originals is made before the copy, only to find out whether that is possible. If nothing goes there,
// nothing may stay, and what is there already is left alone.
func TestTrashOnlyToFindOut(t *testing.T) {
	t.Parallel()
	everySource(t, func(t *testing.T, to *target, isKept bool) {
		files := New(runtime)
		to.write("papers/a", "A")
		before := tree(t, to.root)
		trash, err := files.TrashFolder(t.Context(), to.at("papers"), "op1")
		if err != nil {
			t.Fatal(err)
		}
		files.Tidy(t.Context(), to.at(trash))
		if isKept {
			before[folderOf(trash)+"/"], before[trash+"/"] = "", ""
		}
		wantTree(t, to.root, before)

		other, err := files.TrashFolder(t.Context(), to.at("papers"), "op2")
		if err != nil {
			t.Fatal(err)
		}
		to.write(other+"/old", "deleted before")
		if trash, err = files.TrashFolder(t.Context(), to.at("papers"), "op1"); err != nil {
			t.Fatal(err)
		}
		files.Tidy(t.Context(), to.at(trash))
		files.Tidy(t.Context(), to.at(other))
		before[folderOf(other)+"/"], before[other+"/"], before[other+"/old"] = "", "", "deleted before"
		wantTree(t, to.root, before)
	})
}

// Whoever may not write into a folder can take nothing out of it either.
func TestTrashInAClosedFolder(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("no folder is closed")
	}
	everySource(t, func(t *testing.T, to *target, _ bool) {
		files := New(runtime)
		to.write("papers/a", "A")
		before, closed := tree(t, to.root), filepath.Join(to.root, "papers")
		if err := os.Chmod(closed, 0o500); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = os.Chmod(closed, 0o700) }()
		_, err := files.TrashFolder(t.Context(), to.at("papers"), "op1")
		wantCode(t, err, wire.CodeRemoteDenied)
		if !strings.Contains(err.Error(), "nobody may make a folder for the trash") || strings.Contains(err.Error(), "cannot tell") {
			t.Errorf("the reason: %v", err)
		}
		wantTree(t, to.root, before)
	})
}

// Through a wrapper, a file and a folder have different requests, and only WebDAV refuses to replace a file. That is known before.
func TestCanMoveThroughAWrapper(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	for name, below := range map[string]*target{"sftp": openSSH(t, nil), "smb": smbShare(t, "data", nil), "local": localDisk(t), "webdav": webDAV(t, nil)} {
		saved, err := connections.Connection(below.id)
		if err != nil {
			t.Fatal(err)
		}
		at := throughRclone(t, connect(t, "crypt", "", map[string]string{"remote": below.id + ":" + saved.Root, "password": obscure.MustObscure("crypt-pass-1")}))
		if err := files.MakeFolder(t.Context(), at.at("papers")); err != nil {
			t.Fatal(err)
		}
		at.write("papers/a", "A")
		at.write("b", "B")
		trash, err := files.TrashFolder(t.Context(), at.at(""), "op1")
		if err != nil {
			t.Fatal(err)
		}
		err = moveAsForetold(t, files, below.root, newMove(at, "b", trash+"/b", wire.File))
		if name == "webdav" { // which replaces nothing
			if err != nil {
				t.Errorf("%s: a file: %v", name, err)
			}
		} else if !errors.Is(err, queue.ErrCannotMove) {
			t.Errorf("%s: a file: got error %v, want ErrCannotMove", name, err)
		}
		if err := moveAsForetold(t, files, below.root, newMove(at, "papers", trash+"/papers", wire.Folder)); err != nil {
			t.Errorf("%s: a folder: %v", name, err)
		}
		at.wantFile(t, trash+"/papers/a", "A")
	}
}

// Nobody may take an error for a proof that says only that nobody knows, and the other way round.
func TestCanMoveWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	to, server := sftpServer(t, testssh.Config{})
	server.WriteFile("/a", "A")
	if err := files.CanMove(t.Context(), to.at("a"), wire.File); err != nil {
		t.Fatal(err)
	}
	server.Close()
	wantUnclear(t, files.CanMove(t.Context(), to.at("a"), wire.File))
	disk := localDisk(t)
	err := files.CanMove(t.Context(), disk.at("gone"), wire.File)
	if wantCode(t, err, wire.CodePathNotFound); errors.As(err, new(*queue.Refused)) {
		t.Errorf("%v says that the thing can never go", err)
	}
	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	if err := files.CanMove(stopped, disk.at("gone"), wire.File); err == nil {
		t.Error("an answer although nobody waits for it")
	}
}

// Without its time, nobody could tell later whether a file is still what was copied, and vsftpd shows none in its lists. Only
// the server can know it: an error that says nothing about the file must not look as if there was no time.
func TestTimeOfOneFileOnFTP(t *testing.T) {
	t.Parallel()
	to := realFTP(t, "vsftpd", "")
	to.write("papers/a", "A")
	at := time.Date(2021, 3, 4, 5, 6, 7, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(to.root, "papers/a"), at, at); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]*time.Time{"papers/a": &at, "papers/gone": nil} {
		err := runtime.Use(t.Context(), []string{to.id}, func(ctx context.Context, b []*rcl.Backend) error {
			got, err := b[0].TimeOnFTP(ctx, name)
			if (got == nil) != (want == nil) || got != nil && !got.Equal(*want) {
				t.Errorf("%s: %v, want %v", name, got, want)
			}
			return err
		})
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	if entry, err := New(runtime).Look(stopped, to.at("papers/a")); err == nil {
		t.Errorf("%+v, although nobody has answered", entry)
	}
}

// The server starts again with other settings, and the new connection cannot be asked for a time any more. The file is there all the same.
func TestServerThatForgetsHowToSayATime(t *testing.T) {
	t.Parallel()
	var hasStarted, ends atomic.Bool
	server := ftpServer(t, ftpConfig{
		hasSizes: true,
		drops:    func(command, _ string) bool { return command == "LIST" && ends.CompareAndSwap(true, false) },
		before: func(command, _ string) string {
			if command == "FEAT" && hasStarted.Load() {
				return "211-Features:\r\n SIZE\r\n211 End"
			}
			return ""
		},
	})
	server.write("a", "A")
	files := New(runtime)
	if entry, err := files.Look(t.Context(), server.at("a")); err != nil || entry.MTime == nil {
		t.Fatalf("before: %+v, %v", entry, err)
	}
	hasStarted.Store(true)
	ends.Store(true)
	if _, err := files.Look(t.Context(), server.at("a")); wire.CodeOf(err) != wire.CodeRemoteUnreachable || ends.Load() {
		t.Errorf("while the connection ends: %v", err)
	}
	if entry, err := files.Look(t.Context(), server.at("a")); err != nil || entry.Name != "a" || entry.MTime != nil {
		t.Errorf("after it: %+v, %v", entry, err)
	}
}
