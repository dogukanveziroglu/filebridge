package rcl

import (
	"context"
	"errors"
	"maps"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/lib/encoder"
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

	// What this server writes in another way than rclone shows it is one path all the same.
	if err := errors.Join(os.MkdirAll(filepath.Join(disk, "a：b", "in"), 0o700), os.Mkdir(filepath.Join(disk, "a／b"), 0o700),
		os.Mkdir(filepath.Join(disk, "a‛b"), 0o700), os.Mkdir(filepath.Join(disk, "a‛‛b"), 0o700)); err != nil {
		t.Fatal(err)
	}
	c, err := s.Connection("c_ssh")
	if err != nil {
		t.Fatal(err)
	}
	c.ID, c.Options = "c_colon", maps.Clone(c.Options)
	c.Options["encoding"] = "Colon"
	if err := s.Add(c); err != nil {
		t.Fatal(err)
	}
	for _, test := range [][3]string{{"c_colon", "/a:b/in", "/a:b/in"}, {"c_ssh", "/a：b", "/a：b"}, {"c_ssh", "/a／b", "/a‛／b"},
		{"c_ssh", "/a‛b", encoder.EncodeRaw.ToStandardPath("/a‛‛b")}, {"c_ssh", "/a‛‛b", encoder.EncodeRaw.ToStandardPath("/a‛‛b")}} { // for both, rclone opens the second one
		if _, written, err := r.Begins(t.Context(), test[0], disk+test[1]); written != disk+test[2] || err != nil {
			t.Errorf("%s: %q is %q, %v", test[0], test[1], written, err)
		}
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
	s.add("c_ftp_colon", "ftp", map[string]string{"host": host, "port": port, "user": "u", "pass": obscure.MustObscure("ftp-pass-1"), "encoding": "Colon"})
	if err := r.UseSoon(t.Context(), "c_ftp_colon", func(_ context.Context, b *Backend) error {
		if got := sentAs(b.Fs, "Colon", "/a:b"); got != "/a：b" {
			t.Errorf("over FTP, the server hears %q", got)
		}
		return nil
	}); err != nil {
		t.Error(err)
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
