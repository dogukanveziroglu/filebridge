//go:build unix

package acceptance

import (
	"crypto/md5"
	"crypto/sha256"
	"fmt"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// What is known of a file comes from one question, and no file is read for it. The commands say it, and print what is in a file.
func TestInfoAndCat(t *testing.T) {
	t.Parallel()
	e := start(t)
	run := func(want int, args ...string) (out, errOut string) {
		t.Helper()
		out, errOut, code := e.run("", args...)
		if code != want {
			t.Errorf("%q: code %d, want %d; %s%s", args, code, want, out, errOut)
		}
		return out, errOut
	}
	large := strings.Repeat("0123456789abcdef", 600_000) // three pieces and a bit
	files := map[string]string{"docs/a b.txt": "one\x1b[2Jtwo\n", "large.bin": large, "empty": "", "link": "-> docs/a b.txt", "up": "-> docs"}
	check := func(p *place, whose, folder string) {
		t.Helper()
		put(t, p.root, files)
		if err := plain.Chmod(filepath.Join(p.root, "docs/a b.txt"), 0o640); err != nil {
			t.Fatal(err)
		}
		out, _ := run(0, "info", p.connection+":docs/a b.txt")
		wantTexts(t, "info", out, "Name: ", "a b.txt\n", "Kind: ", "File\n", "Size: ", "11 B\n", "Changed: ", "2019-05-17", "Permissions: ", "rw-r-----\n", "Owner: ", whose+"\n", "Place: ", p.root+"/docs/a b.txt\n")
		out, _ = run(0, "info", p.connection+":link")
		wantTexts(t, "info of a link", out, "Leads to: ", "docs/a b.txt\n")
		out, _ = run(0, "info", p.connection+":up")
		wantTexts(t, "info of a link to a folder", out, folder+"\n", "Leads to: ", "docs\n")
		out, _ = run(0, "info", "--hash", p.connection+":large.bin")
		wantTexts(t, "info --hash", out, "9.60 MB (9,600,000 bytes)\n", "SHA-256: ", fmt.Sprintf("%x", sha256.Sum256([]byte(large))))
		if _, errOut := run(1, "info", p.connection+":nothing"); !strings.Contains(errOut, `"nothing" does not exist`) {
			t.Errorf("info of nothing: %s", errOut)
		}
		for name, want := range map[string]string{"docs/a b.txt": files["docs/a b.txt"], "large.bin": large, "empty": ""} {
			if out, errOut := run(0, "cat", p.connection+":"+name); out != want || errOut != "" {
				t.Errorf("cat %s: %d bytes, want %d; %s", name, len(out), len(want), errOut)
			}
		}
		run(1, "cat", p.connection+":docs")
		run(2, "--json", "cat", p.connection+":empty")
	}
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	disk := t.TempDir()
	put(t, disk, files)
	here := &place{engine: e, root: disk, connection: wire.LocalID + ":" + disk[1:]}
	out, _ := run(0, "info", here.connection+"/large.bin")
	wantTexts(t, "info of a path of this computer", out, "Place: ", disk+"/large.bin\n")
	local := diskFor(e, t.TempDir())
	check(local, me.Username, "Link") // as in its lists
	server := t.TempDir()
	check(&place{engine: e, root: server, connection: e.addTrusted(testssh.Start(t, testssh.Config{Dir: server})), remote: true}, me.Uid, "Folder")

	b := inBucket(e, nil)
	b.server.Put("docs/a.txt", "content")
	out, _ = run(0, "info", b.connection+":docs/a.txt")
	wantTexts(t, "info in S3", out, "Size: ", "7 B\n", "MD5: ", fmt.Sprintf("%x", md5.Sum([]byte("content"))))
	if out, _ = run(0, "info", b.connection+":docs"); !strings.Contains(out, "Folder\n") {
		t.Errorf("info of a folder in S3: %s", out)
	}
	if n := b.server.Requests()["GetObject"]; n != 0 {
		t.Errorf("%d files were read for that", n)
	}
	if out, _ = run(0, "cat", b.connection+":docs/a.txt"); out != "content" {
		t.Errorf("cat in S3: %s", out)
	}
}
