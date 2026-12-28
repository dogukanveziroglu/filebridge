package rcl

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/config/obscure"
)

// An absolute path can lead into the folder in which a connection begins, also by way of a link. Only the server knows it.
func TestBegins(t *testing.T) {
	r, s := testRuntime(t, nil)
	disk, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(disk, "home")
	if err := errors.Join(os.MkdirAll(filepath.Join(home, "vault"), 0o700), os.Mkdir(filepath.Join(disk, "srv"), 0o700), os.Symlink(filepath.Join(home, "vault"), filepath.Join(disk, "link"))); err != nil {
		t.Fatal(err)
	}
	trustedServer(t, s, "c_ssh", testssh.Config{Dir: home, Program: testssh.OpenSSH(t)})
	for path, want := range map[string]string{
		disk + "/srv": disk + "/srv", disk + "/srv/": disk + "/srv", home + "/vault": home + "/vault", disk + "/link": home + "/vault", "/": "/", home + "/../srv": disk + "/srv",
	} {
		if begin, written, err := r.Begins(t.Context(), "c_ssh", path); begin != home || written != want || err != nil {
			t.Errorf("%s: %q begins at %q, %v; want %q and %q", path, written, begin, err, want, home)
		}
	}
	if _, _, err := r.Begins(t.Context(), "c_ssh", disk+"/nothing/there"); wire.CodeOf(err) != wire.CodePathNotFound {
		t.Errorf("a folder that is not there: %v", err)
	}

	server := ftpServer(t, nil)
	host, port, _ := net.SplitHostPort(server.Addr().String())
	s.add("c_ftp", "ftp", map[string]string{"host": host, "port": port, "user": "u", "pass": obscure.MustObscure("ftp-pass-1")})
	if begin, written, err := r.Begins(t.Context(), "c_ftp", `/srv/a "b"/`); begin != "/" || written != `/srv/a "b"` || err != nil {
		t.Errorf("over FTP: %q begins at %q, %v", written, begin, err)
	}
	if begin, _, err := r.Begins(t.Context(), "c_ftp", `/srv`); begin != "/" || err != nil { // the connection before is in another folder
		t.Errorf("over FTP, once more: it begins at %q, %v", begin, err)
	}
	s.add("c_memory", "memory", nil)
	if _, _, err := r.Begins(t.Context(), "c_memory", "/a"); wire.CodeOf(err) != wire.CodeNotSupported {
		t.Errorf("elsewhere: %v", err)
	}
}

// With an answer that is no path from the top, nobody knows whether one folder is in the other.
func TestAnswersThatNobodyCanCompare(t *testing.T) {
	for _, answers := range [][2]string{{"", "/srv"}, {"/home/me", ""}, {"/home/me", "."}, {"home", "/srv"}} {
		if _, _, err := toCompare(answers[0], answers[1]); wire.CodeOf(err) != wire.CodeRemoteError {
			t.Errorf("%q: %v", answers, err)
		}
	}
	if begin, written, err := toCompare("/home/me/", "/home/me/../you//x"); begin != "/home/me" || written != "/home/you/x" || err != nil {
		t.Errorf("%q and %q, %v", begin, written, err)
	}
}

func TestQuotedIn(t *testing.T) {
	for answer, want := range map[string]string{
		`"/home/me"`: "/home/me", `"/home/me" is the current directory`: "/home/me", `"/a ""b"""`: `/a "b"`, `"/a ""b""" is current`: `/a "b"`, "/home/me": "", `"`: "", "": "",
	} {
		if got := quotedIn(answer); got != want {
			t.Errorf("%s: got %q, want %q", answer, got, want)
		}
	}
}
