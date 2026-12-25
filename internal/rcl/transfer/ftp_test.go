package transfer

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/config/obscure"
)

// ftpConfig says how a server treats names.
type ftpConfig struct {
	hidesDots   bool // keeps quiet about names that start with a dot, unless it is asked for all
	ignoresCase bool // as with a disk that was formatted for Windows
	noRename    bool
	// onRename runs instead of a rename, and calls do to have it done. It returns the answer of the
	// server; without one, the connection ends.
	onRename func(do func() error) string
	// drops is asked before the server makes a folder or lists one, with the command and the name. If it
	// returns true, the connection ends.
	drops func(command, name string) bool
	// keeps makes the server refuse to delete a file, and takesAll makes it delete a folder with
	// everything in it when it is asked to remove an empty one.
	keeps, takesAll bool
}

// ftpServer serves a folder the way vsftpd does: it has no commands that describe one file,
// and replaces a file when another gets its name.
func ftpServer(t testing.TB, config ftpConfig) *target {
	t.Helper()
	root := t.TempDir()
	control := httptest.NewUnstartedServer(nil).Listener // on a free port of 127.0.0.1
	t.Cleanup(func() { _ = control.Close() })
	go func() {
		for {
			c, err := control.Accept()
			if err != nil {
				return
			}
			go serveFTP(c, root, config)
		}
	}()
	host, port, _ := net.SplitHostPort(control.Addr().String())
	return onDisk(t, connect(t, "ftp", "", map[string]string{
		"host": host, "port": port, "user": "u", "pass": obscure.MustObscure("ftp-pass-1"),
	}), root)
}

func serveFTP(c net.Conn, root string, config ftpConfig) {
	defer func() { _ = c.Close() }()
	data := httptest.NewUnstartedServer(nil).Listener
	defer func() { _ = data.Close() }()
	folder, from := "/", ""
	say := func(format string, args ...any) { fmt.Fprintf(c, format+"\r\n", args...) }
	onDisk := func(name string) string {
		if !path.IsAbs(name) {
			name = path.Join(folder, name)
		}
		at := root
		for part := range strings.SplitSeq(strings.Trim(path.Clean(name), "/"), "/") {
			entries, _ := os.ReadDir(at)
			for _, entry := range entries {
				if config.ignoresCase && strings.EqualFold(entry.Name(), part) {
					part = entry.Name()
				}
			}
			at = filepath.Join(at, part)
		}
		return at
	}
	result := func(err error) {
		if err != nil {
			say("550 failed")
		} else {
			say("250 done")
		}
	}
	transfer := func(fn func(net.Conn) error) {
		say("150 here it comes")
		conn, err := data.Accept()
		if err == nil {
			err = errors.Join(fn(conn), conn.Close())
		}
		if err != nil {
			say("451 failed")
		} else {
			say("226 done")
		}
	}
	say("220 ready")
	for lines := bufio.NewScanner(c); lines.Scan(); {
		command, argument, _ := strings.Cut(lines.Text(), " ")
		if (command == "MKD" || command == "LIST") && config.drops != nil && config.drops(command, argument) {
			return
		}
		switch command {
		case "USER":
			say("331 password")
		case "PASS":
			say("230 logged in")
		case "TYPE", "OPTS", "NOOP":
			say("200 ok")
		case "PWD":
			say("257 %q", folder)
		case "CWD":
			info, err := os.Stat(onDisk(argument))
			if err == nil && !info.IsDir() {
				err = os.ErrNotExist
			}
			if err == nil {
				folder = "/" + strings.TrimPrefix(filepath.ToSlash(strings.TrimPrefix(onDisk(argument), root)), "/")
			}
			result(err)
		case "MKD":
			if err := os.Mkdir(onDisk(argument), 0o700); err != nil {
				say("550 failed")
			} else {
				say("257 %q", argument)
			}
		case "DELE":
			if config.keeps {
				say("550 failed")
				break
			}
			result(os.Remove(onDisk(argument)))
		case "RMD":
			if config.takesAll {
				result(os.RemoveAll(onDisk(argument)))
				break
			}
			result(os.Remove(onDisk(argument)))
		case "RNFR":
			from = onDisk(argument)
			say("350 and to?")
		case "RNTO":
			if config.noRename {
				say("550 failed")
				break
			}
			do := func() error { return os.Rename(from, onDisk(argument)) }
			if config.onRename == nil {
				result(do())
				break
			}
			answer := config.onRename(do)
			if answer == "" {
				return
			}
			say("%s", answer)
		case "EPSV":
			// A connection from a command that was refused may still wait at the old port.
			_ = data.Close()
			data = httptest.NewUnstartedServer(nil).Listener
			say("229 (|||%d|)", data.Addr().(*net.TCPAddr).Port)
		case "LIST":
			argument, all := strings.CutPrefix(argument, "-a ")
			entries, err := os.ReadDir(onDisk(argument))
			if err != nil {
				say("550 failed")
				break
			}
			transfer(func(conn net.Conn) error {
				if all {
					fmt.Fprint(conn, "drwxr-xr-x    1 0        0        0 Jan 02  2006 .\r\n")
					fmt.Fprint(conn, "drwxr-xr-x    1 0        0        0 Jan 02  2006 ..\r\n")
				}
				for _, entry := range entries {
					info, err := entry.Info()
					if err != nil || config.hidesDots && !all && strings.HasPrefix(info.Name(), ".") {
						continue
					}
					kind := "-"
					if info.IsDir() {
						kind = "d"
					}
					fmt.Fprintf(conn, "%srw-r--r--    1 0        0        %d %s %s\r\n", kind, info.Size(), info.ModTime().UTC().Format("Jan 02  2006"), info.Name())
				}
				return nil
			})
		case "STOR":
			transfer(func(conn net.Conn) error {
				f, err := os.Create(onDisk(argument))
				if err != nil {
					return err
				}
				_, err = io.Copy(f, conn)
				return errors.Join(err, f.Close())
			})
		case "RETR":
			f, err := os.Open(onDisk(argument))
			if err != nil {
				say("550 failed")
				break
			}
			transfer(func(conn net.Conn) error {
				_, err := io.Copy(conn, f)
				return errors.Join(err, f.Close())
			})
		case "QUIT":
			say("221 bye")
			return
		default:
			say("502 unknown")
		}
	}
}

func TestFTP(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	source := localDisk(t)
	content := text(3 << 20)
	source.write("a.txt", content)
	to := ftpServer(t, ftpConfig{hidesDots: true})
	if err := files.MakeFolder(t.Context(), to.at("one/two")); err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{"", "one/two/"} {
		u := newUpload(t, files, source.at("a.txt"), to.at(folder+"a.txt"))
		r, err := files.Upload(t.Context(), u, ignore)
		if err != nil {
			t.Fatal(err)
		}
		if r.Verified != "readback" || r.Committed {
			t.Errorf("receipt %+v", r)
		}
		to.wantNone(t, folder+"a.txt")
		for range 2 {
			if err := files.Commit(t.Context(), u, r); err != nil {
				t.Fatal(err)
			}
		}
		to.wantFile(t, folder+"a.txt", content)
		_, err = files.Upload(t.Context(), u, ignore)
		wantExists(t, err)
		for range 2 {
			if err := files.Discard(t.Context(), u); err != nil {
				t.Error(err)
			}
		}
		to.wantFile(t, folder+"a.txt", content)
	}
	copyTo(t, files, to.at("a.txt"), source.at("back.txt"))
	source.wantFile(t, "back.txt", content)
}

// Nobody can ask such a server whether a name with a dot is taken, and it replaces what has
// the name.
func TestHiddenNames(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	source := localDisk(t)
	source.write(".htaccess", "new")
	silent, open := ftpServer(t, ftpConfig{hidesDots: true}), ftpServer(t, ftpConfig{})
	for _, to := range []*target{silent, open} {
		to.write(".htaccess", "old")
		u := newUpload(t, files, source.at(".htaccess"), to.at(".htaccess"))
		_, err := files.Upload(t.Context(), u, ignore)
		if to == open {
			wantExists(t, err)
		} else if wantCode(t, err, wire.CodeRemoteError); !strings.Contains(err.Error(), rcl.WhyHidden) {
			t.Errorf("the user cannot know why: %v", err)
		}
		to.wantFile(t, ".htaccess", "old")
		// The server has the whole copy, under a name that it does not show.
		for range 2 {
			if err := files.Discard(t.Context(), u); err != nil {
				t.Error(err)
			}
			if entries, err := os.ReadDir(to.root); err != nil || len(entries) != 1 {
				t.Errorf("%v, %v", entries, err)
			}
		}
	}
	// If it cannot be deleted, somebody has to know.
	strict := ftpServer(t, ftpConfig{hidesDots: true, noRename: true})
	u := newUpload(t, files, source.at(".htaccess"), strict.at(".htaccess"))
	if _, err := files.Upload(t.Context(), u, ignore); err == nil {
		t.Error("the server does not show the copy")
	}
	wantCode(t, files.Discard(t.Context(), u), wire.CodeRemoteError)
	copyTo(t, files, source.at(".htaccess"), open.at("one.htaccess"))
	copyTo(t, files, source.at(".htaccess"), open.at(".other"))
	open.wantFile(t, ".other", "new")
}

// The same for a thing that gets such a name. A server that shows names with a dot is one that can be
// asked.
func TestMoveToHiddenNames(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	silent, open := ftpServer(t, ftpConfig{hidesDots: true}), ftpServer(t, ftpConfig{})
	hidden, err := connections.Connection(silent.id)
	if err != nil {
		t.Fatal(err)
	}
	options := maps.Clone(hidden.Options)
	options["force_list_hidden"] = "true"
	all := &target{id: connect(t, "ftp", "", options)}
	for _, to := range []*target{silent, open} {
		to.write("site/.htaccess", "the only rules")
		to.write("site/new", "new")
		to.write("site/folder/x", "X")
		to.write("up/.htaccess", "other rules")
		to.write("plain/a", "A")
	}
	before := tree(t, silent.root)
	for _, m := range []queue.Move{
		newMove(silent, "site/new", "site/.htaccess", wire.File), newMove(silent, "up/.htaccess", "site/.htaccess", wire.File),
		newMove(silent, "site/folder", "site/.git", wire.Folder), newMove(silent, "site/new", "plain/.new", wire.File),
	} {
		err := files.Move(t.Context(), m)
		wantRefused(t, err, wire.CodeRemoteError)
		if !strings.Contains(err.Error(), rcl.WhyHidden) {
			t.Errorf("the user cannot know why: %v", err)
		}
	}
	for _, to := range []*target{open, all} {
		for _, from := range []string{"site/new", "up/.htaccess"} {
			if err := files.Move(t.Context(), newMove(to, from, "site/.htaccess", wire.File)); err != queue.ErrExists {
				t.Errorf("%s: got error %v, want ErrExists", from, err)
			}
		}
	}
	wantTree(t, silent.root, before)
	wantTree(t, open.root, before)
	// The option says that the server shows them, and so do a name with a dot in the folder and the
	// thing itself.
	for _, m := range []queue.Move{
		newMove(all, "site/new", "plain/.new", wire.File), newMove(open, "site/new", "site/.new", wire.File),
		newMove(open, "up/.htaccess", "plain/.htaccess", wire.File),
	} {
		if err := files.Move(t.Context(), m); err != nil {
			t.Errorf("%s to %s: %v", m.From, m.To, err)
		}
	}
}

// Such a server does not show a folder that is empty and whose name starts with a dot. Nothing can
// be copied into it, and the user has to learn why and what helps.
func TestHiddenFolder(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	source := localDisk(t)
	source.write("a", "new")
	to := ftpServer(t, ftpConfig{hidesDots: true})
	if err := files.MakeFolder(t.Context(), to.at("proj/.config")); err != nil {
		t.Fatal(err)
	}
	u := newUpload(t, files, source.at("a"), to.at("proj/.config/a"))
	_, err := files.Upload(t.Context(), u, ignore)
	wantCode(t, err, wire.CodeRemoteError)
	if text := err.Error(); !strings.Contains(text, `"proj/.config"`) || !strings.Contains(text, rcl.WhyHidden) {
		t.Errorf("the user cannot know why: %v", err)
	}
	// Nothing was uploaded, so there must be no warning that something may still be there.
	if err := files.Discard(t.Context(), u); err != nil {
		t.Errorf("Discard: %v", err)
	}
	if len(files.items) != 0 {
		t.Errorf("%d uploads are remembered", len(files.items))
	}
	// After a restart of the engine nobody knows that any more.
	wantCode(t, New(runtime).Discard(t.Context(), u), wire.CodeRemoteError)

	// What the text says does help.
	hidden, err := connections.Connection(to.id)
	if err != nil {
		t.Fatal(err)
	}
	options := maps.Clone(hidden.Options)
	options["force_list_hidden"] = "true"
	all := onDisk(t, connect(t, "ftp", "", options), to.root)
	for _, path := range []string{"proj/.config/a", "proj/.config/.env"} {
		copyTo(t, files, source.at("a"), all.at(path))
		all.wantFile(t, path, "new")
	}
	all.write("proj/.htaccess", "old")
	_, err = files.Upload(t.Context(), newUpload(t, files, source.at("a"), all.at("proj/.htaccess")), ignore)
	wantExists(t, err)
	all.wantFile(t, "proj/.htaccess", "old")
	if entries, err := os.ReadDir(filepath.Join(to.root, "proj", ".config")); err != nil || len(entries) != 2 {
		t.Errorf("%v, %v", entries, err)
	}
}

// rclone looks for exactly the same name in the list of such a server, but its disk replaces a
// file whose name differs only in case.
func TestFTPIgnoresCase(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	source := localDisk(t)
	source.write("a", "new")
	to := ftpServer(t, ftpConfig{ignoresCase: true})
	to.write("Report.txt", "old")
	to.write("Docs/file", "old")
	to.write("Übung", "old")
	for _, name := range []string{"report.txt", "Report.txt", "docs", "docs/FILE", "U\u0308bung"} {
		_, err := files.Upload(t.Context(), newUpload(t, files, source.at("a"), to.at(name)), ignore)
		if err != queue.ErrExists {
			t.Errorf("%s: %v", name, err)
		}
	}
	u := newUpload(t, files, source.at("a"), to.at("late.txt"))
	r, err := files.Upload(t.Context(), u, ignore)
	if err != nil {
		t.Fatal(err)
	}
	to.write("LATE.txt", "old")
	wantExists(t, files.Commit(t.Context(), u, r))
	u.Target.Path = "late (2).txt"
	if err := files.Commit(t.Context(), u, r); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Report.txt", "Docs/file", "Übung", "LATE.txt"} {
		to.wantFile(t, name, "old")
	}
	to.wantFile(t, "late (2).txt", "new")
	// So the queue gives two files that differ only in case different names.
	if names, err := files.Names(t.Context(), to.id); err != nil || !names.IgnoreCase {
		t.Errorf("%+v, %v", names, err)
	}
}
