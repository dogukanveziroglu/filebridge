package transfer

import (
	system "runtime"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// withLinks makes folders and links in them, and returns which paths are links.
func withLinks(t *testing.T, to *target) map[string]bool {
	t.Helper()
	to.write("shared/photos/1.jpg", "one")
	to.write("shared/photos/sub/2.jpg", "two")
	to.write("site/real/x", "x")
	to.write("site/file", "text")
	link(t, to.root, "site/photos", "../shared/photos")
	link(t, to.root, "site/further", "photos/sub")
	link(t, to.root, "site/a file", "file")
	return map[string]bool{"site": false, "site/real": false, "site/file": false, "site/photos": true, "site/further": true, "site/a file": true, "site/photos/sub": false}
}

// somethingIn has the name of something in each folder of withLinks.
var somethingIn = map[string]string{"site": "real", "site/real": "x", "site/photos": "1.jpg", "site/further": "2.jpg", "site/photos/sub": "2.jpg"}

// Programs see a link as what it leads to. Every server that knows what is one has to say it, also if it shows it in the same way.
func TestIsLink(t *testing.T) {
	t.Parallel()
	check := func(t *testing.T, to *target, want map[string]bool) {
		t.Helper()
		files := New(runtime)
		for path, isLink := range want {
			for _, child := range []string{somethingIn[path], ""} {
				if got, err := files.IsLink(t.Context(), to.at(path), child); got != isLink || err != nil {
					t.Errorf("%s with %q: %v, %v, want %v", path, child, got, err, isLink)
				}
			}
		}
		if got, err := files.IsLink(t.Context(), to.at(""), "site"); got || err != nil {
			t.Errorf("the connection itself: %v, %v", got, err)
		}
		_, err := files.IsLink(t.Context(), to.at("site/gone"), "")
		wantCode(t, err, wire.CodePathNotFound)
	}
	for _, habit := range []testssh.Links{testssh.Honest, testssh.LikeProFTPD, testssh.NoLstat} {
		to, _ := sftpOn(t, testssh.Config{Links: habit})
		want := withLinks(t, to)
		link(t, to.root, "site/dead", "nowhere")
		want["site/dead"] = true
		check(t, to, want)
	}
	t.Run("names that are no text", func(t *testing.T) {
		if system.GOOS == "darwin" {
			t.Skip("the disks of a Mac take only names in UTF-8")
		}
		to := openSSH(t, nil)
		to.write("site/real \xff/x", "x")
		link(t, to.root, "site/link \xff", "real \xff")
		listing, err := New(runtime).List(t.Context(), to.at("site"))
		if err != nil || len(listing.Entries) != 2 {
			t.Fatalf("%+v, %v", listing, err)
		}
		for _, e := range listing.Entries {
			got, err := New(runtime).IsLink(t.Context(), wire.Location{Connection: to.id, Path: e.Path}, "x")
			if got != strings.Contains(e.Path, "link") || err != nil {
				t.Errorf("%q: %v, %v", e.Path, got, err)
			}
		}
	})
	t.Run("OpenSSH", func(t *testing.T) {
		to := openSSH(t, nil)
		check(t, to, withLinks(t, to))
	})
	t.Run("a server that does not tell the target", func(t *testing.T) {
		const readlink = 19
		to := trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnAnswer: func(request byte, packet []byte) []byte {
			if request != readlink {
				return packet
			}
			denied := append([]byte{0, 0, 0, 17, 101}, packet[5:9]...)
			return append(denied, 0, 0, 0, 3, 0, 0, 0, 0, 0, 0, 0, 0)
		}})
		check(t, to, withLinks(t, to))
	})
	everyFTP(t, func(t *testing.T, to *target, name string) {
		if name == "proftpd" {
			needsDiskOfUnix(t)
		}
		check(t, to, withLinks(t, to))
	})
	t.Run("proftpd that hides links", func(t *testing.T) {
		to := realFTP(t, "proftpd", "ShowSymlinks off")
		want := withLinks(t, to)
		delete(want, "site/a file") // which nobody can tell from a file
		check(t, to, want)
	})
}

// A WebDAV server does not say what is a link, and that is no error: otherwise nobody could delete anything there.
func TestIsLinkWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	to := webDAV(t, nil)
	to.write("site/x", "x")
	link(t, to.root, "photos", "site")
	if got, err := New(runtime).IsLink(t.Context(), to.at("photos"), "x"); got || err != nil {
		t.Errorf("got %v, %v", got, err)
	}
}
