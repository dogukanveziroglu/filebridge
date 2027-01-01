//go:build unix

package acceptance

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/testvault"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests are about encrypted folders, see docs/design/lenses.md. They look at the disk through the cipher of rclone, some of them with
// its program, and never believe what the engine says about names and contents.

// readableNames are the settings of an encrypted folder in which the server sees the names.
var readableNames = map[string]string{"filename_encryption": "off"}

// makeVault makes an encrypted folder in an empty one of a connection, and returns the new connection and the key.
func (e *engine) makeVault(in wire.Reference, settings map[string]string) (connection string, key *testvault.Key) {
	e.t.Helper()
	var made wire.Created
	n := wire.NewConnection{Label: "Vault", Type: "crypt", MakePassword: true, Options: settings, BuildsOn: []wire.Reference{in}}
	if err := e.do(http.MethodPost, "/v1/connections", n, &made); err != nil || made.Recovery == nil {
		e.t.Fatalf("making an encrypted folder: %v", err)
	}
	return made.ID, e.keyOf(made.Recovery.Password, settings)
}

// keyOf returns the key for a password, which the engine must not say from then on.
func (e *engine) keyOf(password string, settings map[string]string) *testvault.Key {
	e.t.Helper()
	key, err := testvault.New(password, "", settings)
	if err != nil {
		e.t.Fatal(err)
	}
	e.secrets = append(e.secrets, password)
	return key
}

// newVault makes an encrypted folder in a place, and returns it as a place of its own.
func (p *place) newVault(folder string) *place {
	p.t.Helper()
	v := p.newVaultWith(folder, nil)
	p.t.Cleanup(func() { nothingPlain(v.t, v.root) })
	return v
}

func (p *place) newVaultWith(folder string, settings map[string]string) *place {
	p.t.Helper()
	put(p.t, p.root, map[string]string{folder + "/": ""})
	connection, key := p.makeVault(wire.Reference{Connection: p.connection, Path: folder}, settings)
	return p.vaultWith(folder, connection, key)
}

// vaultWith is the encrypted folder in a place that a connection shows. From then on, the test looks through the key.
func (p *place) vaultWith(folder, connection string, key *testvault.Key) *place {
	p.t.Helper()
	v := *p
	v.root, v.connection = p.disk(folder), connection
	openVault(p.t, v.root, key)
	return &v
}

// here is a folder of this computer without a lens.
func (e *engine) here() *place {
	e.t.Helper()
	root := e.t.TempDir()
	return &place{engine: e, root: root, connection: e.add("local", root, nil)}
}

// files returns what the user knows of a place: the content of each file, and "" for a folder. Every file has to open. What is in a trash or
// was never encrypted is not there.
func (p *place) files() map[string]string {
	p.t.Helper()
	all := readFiles(p.t, p.root)
	maps.DeleteFunc(all, func(at, _ string) bool { return isInTrash(at) })
	return all
}

// isInTrash reports whether a path is that of a trash or of something in one.
func isInTrash(at string) bool { return slices.ContainsFunc(strings.Split(at, "/"), names.IsTrash) }

// stored returns what a server sees in a folder: the names, and the content of each file.
func stored(t *testing.T, root string) map[string][]byte {
	t.Helper()
	all := map[string][]byte{}
	err := filepath.WalkDir(root, func(full string, d os.DirEntry, err error) error {
		if full == root {
			return err
		}
		var content []byte
		if err == nil && d.Type().IsRegular() {
			content, err = os.ReadFile(full)
		}
		if errors.Is(err, os.ErrNotExist) { // others can be at work there
			delete(all, full[len(root)+1:])
			return nil
		}
		all[full[len(root)+1:]] = content
		return err
	})
	if err != nil {
		t.Error(err)
	}
	return all
}

// sealedName is how rclone writes a name that is encrypted.
var sealedName = regexp.MustCompile(`^[0-9a-v]{26,}$`)

// nothingPlain checks that a server sees nothing in an encrypted folder of what the user has there: every name is encrypted or one of
// filebridge itself, and so is every file. The marker of a transfer is the only one that is not: it says what filebridge is, and nothing
// about the files.
func nothingPlain(t *testing.T, root string) {
	t.Helper()
	const head = "RCLONE\x00\x00"
	for at, content := range stored(t, root) {
		above, name := path.Split(at)
		if !sealedName.MatchString(name) && !isOurs(strings.TrimSuffix(above, "/"), name, len(content) == 0) {
			t.Errorf("the server sees the name %q", at)
		}
		begin := string(content[:min(len(content), len(head))])
		switch {
		case names.IsTemporary(name) && bytes.HasPrefix(content, []byte("filebridge copies into this folder")):
			continue
		case names.IsTemporary(name) && strings.Trim(begin, "\x00") == "": // the parts of an upload arrive in any order
		case !strings.HasPrefix(head, begin):
			t.Errorf("%q does not begin like an encrypted file: %q", at, begin)
		}
		run := 0
		for i, b := range content {
			if run++; b < ' ' || b > '~' {
				run = 0
			}
			if run == 40 { // which never comes about by chance
				t.Errorf("the server can read in %q: %q", at, content[i-39:i+1])
				break
			}
		}
	}
}

// rclone runs the program with settings, such as a recovery sheet for something in a place, and returns what it prints.
func rclone(t *testing.T, sheet string, p *place, args ...string) string {
	t.Helper()
	c := exec.Command(rcloneProgram(t), append([]string{"--config", sheet}, args...)...)
	c.Env = []string{"HOME=" + t.TempDir()}
	if p != nil && p.server != nil {
		c.Env = append(c.Env, "RCLONE_SFTP_PASS="+testvault.Hidden(p.server.options()["pass"]), "RCLONE_SFTP_PORT="+p.server.options()["port"])
	}
	var said bytes.Buffer
	c.Stderr = &said
	out, err := c.Output()
	if err != nil {
		t.Fatalf("rclone %q: %v\n%s", args, err, said.String())
	}
	return string(out)
}

// Somebody makes an encrypted folder with the command line and works in it: files, folders and names of every kind go in, are replaced, moved,
// deleted, put back and deleted for good. The program rclone reads the same, with nothing but the recovery sheet.
func TestEncryptedFolder(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		source := p.here()
		makeTree(t, source.root, 200, 5<<20)
		// One name has no room, see the end, and two names in two forms of é get another name each time.
		for _, name := range []string{longName, "caf\u00e9.txt", "caf\u00e9"} {
			if err := os.RemoveAll(source.disk(name)); err != nil {
				t.Fatal(err)
			}
		}
		want := readTree(t, source.root)
		sheet := filepath.Join(t.TempDir(), "sheet.txt")
		out, errOut, code := p.run("", "encrypt", p.connection+":Vault", "--sheet", sheet)
		text, err := os.ReadFile(sheet)
		password := regexp.MustCompile(`(?m)^# Password: +([0-9A-Z-]{29})$`).FindStringSubmatch(string(text))
		if code != 0 || err != nil || password == nil {
			t.Fatalf("code %d, %v\n%s%s", code, err, out, errOut)
		}
		v := p.vaultWith("Vault", p.connectionNamed("Vault").ID, p.keyOf(password[1], nil))
		p.noSecret("the output of the command", out+errOut)

		// In, and the same tree for rclone.
		sources := func() []wire.Location {
			var all []wire.Location
			for _, s := range source.shown("") {
				all = append(all, s.Location)
			}
			return all
		}
		v.complete(v.copy("", v.at(""), sources()...))
		wantTree(t, v.root, want)
		rcloneReads := func() {
			t.Helper()
			read := t.TempDir()
			rclone(t, sheet, p, "copy", "--create-empty-src-dirs", "vault:", read)
			wantTree(t, read, want)
		}
		rcloneReads()
		nothingPlain(t, v.root)

		// What rclone writes, the engine reads.
		other := t.TempDir()
		put(t, other, map[string]string{"from rclone/letter.txt": "Dear reader", "from rclone/empty/": ""})
		rclone(t, sheet, p, "copy", "--create-empty-src-dirs", other, "vault:")
		back := p.here()
		v.complete(v.copy("", back.at(""), v.at("from rclone")))
		if got := back.files(); !maps.Equal(got, map[string]string{"from rclone/": "", "from rclone/empty/": "", "from rclone/letter.txt": "Dear reader"}) {
			t.Errorf("the files of rclone came as %q", got)
		}
		v.whole(v.remove(v.sources("from rclone")...), 1)

		// New versions: an update takes only those that have changed.
		put(t, source.root, map[string]string{"large.bin": "small by now", "empty.txt": "no more", "new/one.txt": "one"})
		later := time.Now().Add(time.Hour)
		if err := errors.Join(os.Chtimes(source.disk("large.bin"), later, later), os.Chtimes(source.disk("empty.txt"), later, later)); err != nil {
			t.Fatal(err)
		}
		want = readTree(t, source.root)
		tr := v.finished(v.copy(wire.Update, v.at(""), sources()...))
		if tr.Files.Done != 3 || tr.Files.Replaced != 2 || tr.Files.Failed+tr.Files.Skipped != 0 {
			t.Errorf("an update: %s", summary(tr))
		}
		inVault := func() tree {
			all := readTree(t, v.root)
			maps.DeleteFunc(all, func(at, _ string) bool { return isInTrash(at) })
			return all
		}
		compareTrees(t, "after an update", inVault(), want)

		// Another name, another folder, the trash, and back.
		moves := []rename{{"large.bin", "renamed.bin"}, {"many", "deep/many"}}
		v.whole(v.rename(v.sources("large.bin")[0], "renamed.bin"), 1)
		v.whole(v.move("deep", v.sources("many")...), 1)
		for _, m := range moves {
			for at, text := range maps.Clone(want) {
				if rest, ok := strings.CutPrefix(at, m.from); ok && (rest == "" || rest[0] == '/') {
					delete(want, at)
					want[m.to+rest] = text
				}
			}
		}
		compareTrees(t, "after two moves", inVault(), want)
		gone := v.remove(v.sources("deep", "renamed.bin")...)
		v.whole(gone, 2)
		for at := range v.files() {
			if at == "renamed.bin" || strings.HasPrefix(at, "deep/") {
				t.Errorf("%q was deleted, and is still there", at)
			}
		}
		v.whole(v.restore(gone), 2)
		compareTrees(t, "after a restore", inVault(), want)

		// Out again, all of it.
		taken := p.here()
		var things []wire.Location
		for _, s := range v.shown("") {
			if s.Path != names.Trash {
				things = append(things, s.Location)
			}
		}
		v.complete(v.copy("", taken.at(""), things...))
		wantTree(t, taken.root, want)

		// For good. Then nothing but the encrypted files is left at the server.
		v.finished(v.erase(v.trash()...))
		if left := v.trash(); len(left) != 0 {
			t.Errorf("the trash has %s", inJSON(left))
		}
		v.tidyTrash("")
		for at := range stored(t, v.root) {
			if names.IsTemporary(path.Base(at)) || isInTrash(at) {
				t.Errorf("%q is left", at)
			}
		}
		nothingPlain(t, v.root)
		compareTrees(t, "at the end", inVault(), want)
		rcloneReads()

		// A name that has no room says so, and the file is not lost on the way.
		put(t, source.root, map[string]string{longName: "long"})
		id := v.copy("", v.at(""), source.at(longName))
		v.finished(id)
		if left := v.items(id, wire.ItemSkipped); len(left) != 1 || left[0].Error == nil || !strings.Contains(left[0].Error.Message, "is too long for an encrypted folder") {
			t.Errorf("a name that is too long: %s", inJSON(v.items(id, "")))
		}
	})
}

// The same with the servers that people have, each of which copies, renames and deletes in its own way.
func TestEncryptedFolderOnRealServers(t *testing.T) {
	atEveryRealServer(t, func(t *testing.T, p *place, _ realServer) {
		v, readable := p.newVault("Vault"), p.newVaultWith("Readable", readableNames)
		wholeLife(t, v, func() map[string]string {
			nothingPlain(t, v.root)
			return v.files()
		})
		wholeLife(t, readable, readable.files)
	})
	t.Run("WebDAV", func(t *testing.T) {
		t.Parallel()
		e, root := start(t), t.TempDir()
		id := e.add("webdav", "", map[string]string{"url": startDavServer(t, root).URL, "user": "me", "pass": "dav-pass-1"})
		p := &place{engine: e, root: root, connection: id, remote: true, untidy: true}
		v, readable := p.newVault("Vault"), p.newVaultWith("Readable", readableNames)
		wholeLife(t, v, func() map[string]string {
			nothingPlain(t, v.root)
			return v.files()
		})
		wholeLife(t, readable, readable.files)
	})
}

// In a bucket a folder is only the beginning of names, and a rename is a copy of each object.
func TestEncryptedFolderInAnObjectStore(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]func(*s3test.Switches){"without versions": nil, "with versions": func(s *s3test.Switches) { s.Versions = s3test.Enabled }} {
		for names, settings := range map[string]map[string]string{"hidden names": nil, "readable names": readableNames} {
			t.Run(name+", "+names, func(t *testing.T) {
				t.Parallel()
				b := inBucket(start(t), set)
				if err := b.newFolder("Vault"); err != nil {
					t.Fatal(err)
				}
				v, key := *b.place, (*testvault.Key)(nil)
				v.connection, key = b.makeVault(wire.Reference{Connection: b.connection, Path: "Vault"}, settings)
				wholeLife(t, &v, func() map[string]string {
					all := map[string]string{}
					for at, stored := range b.objects() {
						at, isIn := strings.CutPrefix(at, "Vault/")
						if !isIn {
							t.Errorf("an object is beside the encrypted folder: %q", at)
						}
						if at != "" && !isInTrash(at) {
							openObject(t, key, all, at, stored)
						}
					}
					return all
				})
			})
		}
	}
}

// What was deleted stays readable for everybody at the server, also what a bucket only hides and shows in no list. Its folder does not become an
// encrypted one. And no whole folder gets a place in which there is one, although no list shows an encrypted folder without files.
func TestDeletedThingsAndANewEncryptedFolder(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]func(*s3test.Switches){"without versions": nil, "with versions": func(s *s3test.Switches) { s.Versions = s3test.Enabled }} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, hides := inBucket(start(t), set), set != nil
			b.put("docs/", "docs/a.txt", "work/docs/a.txt", "old/new/a.txt", "open/docs/a.txt")
			b.finished(b.remove(b.sources("docs/a.txt")...))
			work, opened := b.finished(b.remove(b.sources("work")...)), b.finished(b.remove(b.sources("open")...))
			encrypt := func(path string) error {
				n := wire.NewConnection{Label: "In " + path, Type: "crypt", MakePassword: true, BuildsOn: []wire.Reference{{Connection: b.connection, Path: path}}}
				return b.do(http.MethodPost, "/v1/connections", n, nil)
			}
			if err := encrypt("docs"); wire.CodeOf(err) != wire.CodeExists || !strings.Contains(err.Error(), "The trash in “docs” still has files") {
				t.Errorf("with something in its trash: %v", err)
			}
			if err := encrypt("work/docs"); hides && (wire.CodeOf(err) != wire.CodeExists || !strings.Contains(err.Error(), "Files of “work/docs” were deleted with “work”")) || !hides && err != nil {
				t.Errorf("with something that was deleted with the folder around it: %v", err)
			}
			if err := encrypt("work/new"); err != nil {
				t.Fatal(err)
			}
			wants := func(what string, tr wire.Transfer, text string) {
				failed := b.items(tr.ID, wire.ItemFailed)
				if text == "" && len(failed) != 0 || text != "" && (len(failed) != 1 || !strings.Contains(failed[0].Error.Message, text)) {
					t.Errorf("%s: %s, %s", what, summary(tr), inJSON(failed))
				}
			}
			renamed := b.finished(b.rename(b.sources("old")[0], "work"))
			wants("another name", renamed, "is an encrypted folder in “work”")
			back := b.finished(b.restore(work.ID))
			if hides { // nothing of it was in the encrypted folder
				wants("the folder comes back", back, "")
			} else {
				wants("the folder comes back", back, "“In work/docs” is an encrypted folder in this one")
			}
			// Somebody has made an encrypted folder there meanwhile, and the user opens it.
			password := map[string]string{"password": "that of somebody else"}
			key, err := testvault.New(password["password"], "", nil)
			if err != nil {
				t.Fatal(err)
			}
			theirs := "open/docs/" + key.Name("theirs.txt", false)
			sealed, err := key.Seal([]byte("theirs"))
			if err == nil {
				b.inside.Put(theirs, string(sealed))
				_, err = b.create(wire.NewConnection{Type: "crypt", Options: password, BuildsOn: []wire.Reference{{Connection: b.connection, Path: "open/docs"}}})
			}
			if err != nil {
				t.Fatal(err)
			}
			back = b.finished(b.restore(opened.ID))
			if hides {
				wants("around the folder of somebody else", back, "is an encrypted folder in this one by now")
			} else { // it gets another name
				wants("beside the folder of somebody else", back, "")
			}
			for at := range b.objects() {
				if strings.HasPrefix(at, "work/new/") || !hides && strings.HasPrefix(at, "work/") || strings.HasPrefix(at, "open/") && at != theirs {
					t.Errorf("everybody can read %q in an encrypted folder", at)
				}
			}
		})
	}
}

// openObject adds the file of an object and the folders above it to those that the user knows. An object with a slash at its end is a folder.
func openObject(t *testing.T, key *testvault.Key, all map[string]string, at, stored string) {
	t.Helper()
	parts, plain := strings.Split(at, "/"), ""
	for i, name := range parts {
		if name == "" {
			return
		}
		shown, err := key.Shown(name, i < len(parts)-1)
		if err != nil {
			t.Errorf("the server sees the name %q: %v", name, err)
		}
		if plain += shown; i < len(parts)-1 {
			plain += "/"
			all[plain] = ""
		}
	}
	r, err := key.Open(io.NopCloser(strings.NewReader(stored)))
	if err != nil {
		t.Errorf("%q is not encrypted: %v", plain, err)
		return
	}
	content, err := io.ReadAll(r)
	if err != nil {
		t.Errorf("%q does not open: %v", plain, err)
	}
	all[plain] = string(content)
}

// wholeLife does with an encrypted folder what people do. files returns what the server has there, as the password opens it, without the trash.
func wholeLife(t *testing.T, v *place, files func() map[string]string) {
	t.Helper()
	source := v.here()
	want := map[string]string{"docs/": "", "docs/2024/": "", "docs/letter.txt": "Dear reader", "docs/2024/Çay, şeker.txt": strings.Repeat("tea ", 50_000), "docs/empty.txt": "", "docs/more/": "", "docs/more/a.txt": "a"}
	put(t, source.root, want)
	compare := func(step string) {
		t.Helper()
		compareTrees(t, step, files(), want)
	}
	done := func(id string, things int64) {
		t.Helper()
		tr, failed := v.finished(id), v.items(id, wire.ItemFailed)
		failed = slices.DeleteFunc(failed, func(it wire.TransferItem) bool { // an FTP server never says that a list is whole
			return it.Kind != nil && *it.Kind == wire.Folder && strings.Contains(it.Error.Message, "a list from an FTP server can be missing entries")
		})
		if tr.Files.Done != things || len(failed) > 0 || tr.Files.Skipped > 0 || tr.Reason != nil {
			t.Fatalf("not all of %d things are done: %s; failed %s, skipped %s", things, summary(tr), inJSON(failed), inJSON(v.items(id, wire.ItemSkipped)))
		}
	}
	renamed := func(from, to string) {
		for at, content := range maps.Clone(want) {
			if rest, ok := strings.CutPrefix(at, from); ok && (rest == "" || rest[0] == '/') {
				delete(want, at)
				want[to+rest] = content
			}
		}
	}
	copied := v.copy("", v.at(""), source.at("docs"))
	done(copied, 4)
	compare("after the copy")

	if v.typeOfServer() != "s3" { // no file replaces another one in an object store yet
		put(t, source.root, map[string]string{"docs/letter.txt": "Dear reader, once more"})
		later := time.Now().Add(time.Hour)
		if err := os.Chtimes(source.disk("docs/letter.txt"), later, later); err != nil {
			t.Fatal(err)
		}
		done(v.copy(wire.Replace, v.at("docs"), source.at("docs/letter.txt")), 1)
		want["docs/letter.txt"] = "Dear reader, once more"
		compare("after a new version")
	}

	done(v.rename(v.sources("docs/letter.txt")[0], "mail.txt"), 1)
	renamed("docs/letter.txt", "docs/mail.txt")
	done(v.move("docs/more", v.sources("docs/2024")...), 1)
	renamed("docs/2024", "docs/more/2024")
	compare("after two moves")

	gone := v.remove(v.sources("docs/more", "docs/mail.txt")...)
	done(gone, 2)
	before := maps.Clone(want)
	maps.DeleteFunc(want, func(at, _ string) bool { return strings.HasPrefix(at, "docs/more/") || at == "docs/mail.txt" })
	compare("after a deletion")
	done(v.restore(gone), 2)
	want = before
	compare("when it is back")

	// Something newer has the name by then.
	gone = v.remove(v.sources("docs/mail.txt")...)
	done(gone, 1)
	put(t, source.root, map[string]string{"mail.txt": "Dear reader, again"})
	done(v.copy("", v.at("docs"), source.at("mail.txt")), 1)
	done(v.restore(gone), 1)
	want["docs/mail (2).txt"], want["docs/mail.txt"] = want["docs/mail.txt"], "Dear reader, again"
	compare("when it is back beside something newer")

	out := v.here()
	done(v.copy("", out.at(""), v.at("docs")), 5)
	compareTrees(t, "what came out", out.files(), want)

	// A file for good, and then all of it. On most WebDAV servers somebody has to do that at the server itself.
	server := v.typeOfServer()
	canErase := server != "webdav"
	done(v.remove(v.sources("docs/mail.txt")...), 1)
	delete(want, "docs/mail.txt")
	if file := slices.DeleteFunc(v.trash(), func(entry wire.TrashEntry) bool { return entry.Path != "docs/mail.txt" }); canErase {
		done(v.erase(file...), 1)
	}
	compare("without a file")
	done(v.remove(v.sources("docs")...), 1)
	before, want = want, map[string]string{}
	compare("without anything")
	if !canErase {
		return
	}
	// What was replaced is in a trash inside of the folder, and goes with it.
	trash := slices.DeleteFunc(v.trash(), func(entry wire.TrashEntry) bool { return entry.Path != "docs" })
	if server == "ftp" && isVault(v.root) {
		// Only a Cryptomator folder can have entries elsewhere that still need its files.
		want = restoreVaultFolderOnFTP(t, v, trash, before)
	} else {
		done(v.erase(trash...), 1)
	}
	if left := v.trash(); len(left) > 0 {
		t.Errorf("the trash has %s", inJSON(left))
	}
	compare("in the end")
}

// typeOfServer returns the type of the connection that has the files.
func (p *place) typeOfServer() string {
	p.t.Helper()
	var c wire.Connection
	if err := p.do(http.MethodGet, "/v1/connections/"+p.connection, nil, &c); err != nil {
		p.t.Fatal(err)
	}
	if err := p.do(http.MethodGet, "/v1/connections/"+c.Servers[0], nil, &c); err != nil {
		p.t.Fatal(err)
	}
	return c.Type
}

// Whatever ends the engine at whatever moment: no name in an encrypted folder has a file that does not open, nothing is lost, and in the end
// nothing unfinished is there. At a server, answers are lost too.
func TestKilledInAnEncryptedFolder(t *testing.T) {
	t.Parallel()
	killedIn(t, func(p *place) *place { return p.newVault("Vault") })
}

// killedIn is that test for a kind of encrypted folders.
func killedIn(t *testing.T, makes func(p *place) *place) {
	for i := range kills() {
		where := []string{"on this computer", "over SFTP"}[i%2]
		t.Run(fmt.Sprintf("%s %d", where, i), func(t *testing.T) {
			t.Parallel()
			seed := rand.Uint64()
			t.Logf("seed %d", seed)
			random := rand.New(rand.NewPCG(seed, 0))
			var p *place
			if where == "over SFTP" {
				p = overSFTP(start(t), t.TempDir(), openSSH())
				var mu sync.Mutex
				trouble := rand.New(rand.NewPCG(seed, 1))
				p.server.watch(func(_ request, do func()) bool {
					mu.Lock()
					dice := trouble.IntN(1000)
					mu.Unlock()
					if time.Sleep(time.Millisecond); dice == 0 {
						do() // and nobody hears of it
					}
					return dice > 1
				})
			} else {
				p = onThisComputer(start(t), t.TempDir())
			}
			v, source := makes(p), p.here()
			first, second := map[string]string{"empty/": ""}, map[string]string{}
			for n := range 200 {
				name := fmt.Sprintf("docs/%d/letter %03d.txt", n%7, n)
				first[name] = strings.Repeat(name, random.IntN(200))
				if n%3 == 0 {
					second[name] = strings.Repeat("the second version of "+name, 1+random.IntN(5000))
				}
			}
			put(t, source.root, first)
			// Every name has one of these contents, whatever happens.
			known := map[string][]string{}
			learn := func(all map[string]string) {
				for name, content := range all {
					known[path.Base(name)] = append(known[path.Base(name)], content)
				}
			}
			learn(first)
			whole := func() {
				t.Helper()
				if isVault(v.root) {
					for at, content := range filesMeanwhile(t, v.root) {
						if !strings.HasSuffix(at, "/") && !slices.Contains(known[path.Base(at)], content) {
							t.Errorf("%q is no version of this file: %d bytes", at, len(content))
						}
					}
					return
				}
				err := plain.WalkDir(v.root, func(full string, d os.DirEntry, err error) error {
					if errors.Is(err, os.ErrNotExist) && isInTrash(full[len(v.root):]) { // the engine takes an empty one away
						return nil
					}
					if err != nil || !d.Type().IsRegular() || names.IsTemporary(d.Name()) {
						return err
					}
					content, err := plain.ReadFile(full)
					if err != nil || !slices.Contains(known[d.Name()], string(content)) {
						t.Errorf("%q does not open, or is no version of this file: %v, %d bytes", full, err, len(content))
					}
					return nil
				})
				if err != nil {
					t.Error(err)
				}
			}
			killed := 0
			done := func(id string) wire.Transfer {
				t.Helper()
				if isIn := v.killSoon(random, id, whole); isIn {
					killed++
				}
				tr := v.finished(id)
				if tr.Files.Done != tr.Files.Total || tr.Reason != nil {
					t.Errorf("%s; failed %+v", summary(tr), v.items(id, wire.ItemFailed))
				}
				whole()
				return tr
			}
			want := maps.Clone(first)
			for name := range first {
				for folder := path.Dir(name); folder != "."; folder = path.Dir(folder) {
					want[folder+"/"] = ""
				}
			}
			compare := func(step string) {
				t.Helper()
				compareTrees(t, step, v.files(), want)
			}
			everything := func() []wire.Location { return []wire.Location{source.at("docs"), source.at("empty")} }

			done(v.copy("", v.at(""), everything()...))
			compare("after the copy")

			put(t, source.root, second)
			learn(second)
			maps.Copy(want, second)
			done(v.copy(wire.Replace, v.at(""), everything()...))
			compare("after new versions")

			var chosen []string
			for name := range second {
				chosen = append(chosen, name)
			}
			slices.Sort(chosen)
			gone := v.remove(v.sources(chosen...)...)
			done(gone)
			for _, name := range chosen {
				delete(want, name)
			}
			compare("after they were deleted")
			done(v.restore(gone))
			maps.Copy(want, second)
			compare("when they are back")

			done(v.move("empty", v.sources("docs")...))
			for name, content := range maps.Clone(want) {
				if strings.HasPrefix(name, "docs/") {
					delete(want, name)
					want["empty/"+name] = content
				}
			}
			compare("in another folder")
			done(v.erase(v.trash()...))
			compare("without a trash")

			// Unfinished copies that a dead engine has left go as soon as the next one gets to them.
			var left []string
			for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				left = nil
				for at := range stored(t, plain.atFolder(v.root)) {
					if names.IsTemporary(path.Base(at)) {
						left = append(left, at)
					}
				}
				if len(left) == 0 || time.Now().After(deadline) {
					break
				}
			}
			if len(left) > 0 {
				t.Errorf("these stay for ever: %q", left)
			}
			if isVault(v.root) {
				onlyAVault(t, v.root, killed, false)
			} else {
				nothingPlain(t, v.root)
			}
			if killed == 0 {
				t.Error("every step was faster than the kill, so this test proves nothing")
			}
		})
	}
}

// killSoon kills the engine at some moment of a transfer, looks at the disk if nobody can be at work there, and starts the next one. It
// reports whether the transfer had not ended.
func (p *place) killSoon(random *rand.Rand, id string, look func()) bool {
	p.t.Helper()
	part := random.Float64()
	p.await(id, "so far", func(tr wire.Transfer) bool {
		return tr.State == wire.TransferFinished || part < 0.1 || tr.Scanned && share(tr.Files.Done, tr.Files.Total) >= part
	})
	time.Sleep(time.Duration(random.IntN(3000)) * time.Microsecond)
	last := p.transfer(http.MethodGet, id, "")
	p.stop(syscall.SIGKILL)
	p.untidy = true
	if !p.remote {
		look()
	}
	p.launch()
	return last.State != wire.TransferFinished
}

// A password that somebody has typed wrong can only come with the settings of another program, because a new connection is refused. Then
// nothing changes at the server, whatever is asked, and all that waits goes on with the right one.
func TestEncryptedFolderWithAWrongPassword(t *testing.T) {
	overEverySFTP(t, func(t *testing.T, p *place) {
		const right, wrong = "the password of this folder", "the passwort of this folder"
		key, err := testvault.New(right, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		sealed := func(content string) string {
			all, err := key.Seal([]byte(content))
			if err != nil {
				t.Fatal(err)
			}
			return string(all)
		}
		letters, letter := key.Name("letters", true), key.Name("one.txt", false)
		put(t, p.root, map[string]string{"backup/Vault/" + letters + "/" + letter: sealed("Dear reader"), "backup/Vault/" + letter: sealed("another one"), "backup/plain.txt": "plain"})
		server := p.server.options()
		conf := filepath.Join(t.TempDir(), "rclone.conf")
		content := fmt.Sprintf("[nas]\ntype = sftp\nhost = %s\nport = %s\nuser = %s\npass = %s\n[Vault]\ntype = crypt\nremote = nas:backup/Vault\npassword = %s\n",
			server["host"], server["port"], server["user"], obscure(t, server["pass"]), obscure(t, wrong))
		if err := os.WriteFile(conf, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		p.secrets = append(p.secrets, right, wrong)
		if out, errOut, code := p.run("", "import", "rclone", conf, "--only", "Vault"); code != 0 {
			t.Fatalf("code %d\n%s%s", code, out, errOut)
		}
		v := p.connectionNamed("Vault")
		// The server is a connection that was there before.
		if len(v.BuildsOn) != 1 || v.BuildsOn[0].Connection != p.connection && os.Getenv(lensVariable) == "" {
			t.Fatalf("it is built on %+v, want %s", v.BuildsOn, p.connection)
		}
		source := p.here()
		put(t, source.root, map[string]string{"new/two.txt": "two", "three.txt": "three"})
		before := inventory(t, p.root)

		in := func(at string) wire.Location { return wire.Location{Connection: v.ID, Path: at} }
		for _, folder := range []string{"", "letters"} {
			_, err := p.list(v.ID, folder)
			wantCode(t, err, wire.CodeWrongPassword)
		}
		files := "/v1/connections/" + v.ID
		wantCode(t, p.do(http.MethodPost, files+"/folders", wire.NewFolder{Path: "a new one"}, nil), wire.CodeWrongPassword)
		wantCode(t, p.do(http.MethodPost, files+"/check", nil, nil), wire.CodeWrongPassword)
		var waiting []string
		target, elsewhere := in("letters"), p.at("backup")
		for _, n := range []wire.NewTransfer{
			{Operation: wire.OperationCopy, Sources: wire.Sources(source.at("new"), source.at("three.txt")), Target: &target},
			{Operation: wire.OperationMove, Sources: wire.Sources(p.at("backup/plain.txt")), Target: &target},
			{Operation: wire.OperationDelete, Sources: wire.Sources(in("letters/one.txt"))},
			{Operation: wire.OperationMove, Sources: wire.Sources(in("one.txt")), Target: &elsewhere},
		} {
			id := p.begin(n)
			tr := p.await(id, "waiting", func(tr wire.Transfer) bool { return tr.State != wire.TransferActive })
			if tr.State != wire.TransferWaiting || tr.Reason == nil || tr.Reason.Code != wire.CodeWrongPassword {
				t.Errorf("a %s with a wrong password: %s", n.Operation, summary(tr))
			}
			waiting = append(waiting, id)
		}
		p.want(before)
		change := []string{"connections", "change", v.ID, "--secret", "password"}
		if out, errOut, code := p.run("another wrong one\n", change...); code == 0 || !strings.Contains(errOut, "not the password") {
			t.Errorf("another wrong one: code %d\n%s%s", code, out, errOut)
		}
		p.want(before)

		if out, errOut, code := p.run(right+"\n", change...); code != 0 {
			t.Fatalf("the right one: code %d\n%s%s", code, out, errOut)
		}
		vault := p.vaultWith("backup/Vault", v.ID, p.keyOf(right, nil))
		for _, id := range waiting {
			if tr := p.finished(id); tr.Files.Done != tr.Files.Total || tr.Reason != nil {
				t.Errorf("after the right password: %s, %+v", summary(tr), p.items(id, wire.ItemFailed))
			}
		}
		compareTrees(t, "the encrypted folder", vault.files(), map[string]string{"letters/": "", "letters/new/": "", "letters/new/two.txt": "two", "letters/three.txt": "three", "letters/plain.txt": "plain"})
		if got := readFile(t, p.disk("backup/one.txt")); got != "another one" {
			t.Errorf("what came out is %q", got)
		}
		if gone := vault.trash(); len(gone) != 2 {
			t.Errorf("the trash has %s", inJSON(gone))
		}
	})
}

// connectionNamed returns the connection with a label.
func (e *engine) connectionNamed(label string) wire.Connection {
	e.t.Helper()
	var all []wire.Connection
	if err := e.do(http.MethodGet, "/v1/connections", nil, &all); err != nil {
		e.t.Fatal(err)
	}
	for _, c := range all {
		if c.Label == label {
			return c
		}
	}
	e.t.Fatalf("no connection is called %q", label)
	return wire.Connection{}
}

// A password with which something was written never becomes another one, also if nothing is there on which anybody could try it: everything is
// in the trash, or the disk of the folder is not there.
func TestPasswordOfAnEncryptedFolderStays(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		v, source := p.newVault("Vault"), p.here()
		put(t, source.root, map[string]string{"letter.txt": "Dear reader"})
		alias, err := p.create(wire.NewConnection{Label: "In it", Type: "alias", BuildsOn: []wire.Reference{{Connection: v.connection, Path: "docs"}}})
		if err != nil {
			t.Fatal(err)
		}
		if err := p.do(http.MethodPost, "/v1/connections/"+v.connection+"/folders", wire.NewFolder{Path: "docs"}, nil); err != nil {
			t.Fatal(err)
		}
		through := *v
		through.connection, through.root = alias.ID, v.disk("docs")
		p.complete(p.copy("", through.at(""), source.at("letter.txt")))
		gone := through.remove(through.sources("letter.txt")...)
		through.whole(gone, 1)

		stays := func(when string) {
			t.Helper()
			_, errOut, code := p.run("somebody else has another one\n", "connections", "change", v.connection, "--secret", "password")
			if code == 0 || !strings.Contains(errOut, "The password of “Vault” stays") {
				t.Errorf("%s: code %d, %s", when, code, errOut)
			}
		}
		stays("with everything in the trash")
		vault := p.disk("Vault")
		if err := errors.Join(os.Rename(vault, vault+" away"), os.Mkdir(vault, 0o700)); err != nil {
			t.Fatal(err)
		}
		stays("without the disk")
		if err := errors.Join(os.Remove(vault), os.Rename(vault+" away", vault)); err != nil {
			t.Fatal(err)
		}
		stays("when it is back")
		through.whole(through.restore(gone), 1)
		if got := readFile(t, v.disk("docs/letter.txt")); got != "Dear reader" {
			t.Errorf("the letter is %q", got)
		}
	})
}

// A gateway says 503 although the service behind it has done what it was asked for. That code says as little as a lost answer. So nobody may hear
// that something is in the trash as it was when it is not, and in the end nothing is there, unless somebody has cancelled meanwhile.
func TestEraseThatIsDoneInSpiteOfA503(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]func(*s3test.Switches){"without versions": nil, "with versions": func(s *s3test.Switches) { s.Versions = s3test.Enabled }} {
		for _, isCancelled := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, cancelled: %v", name, isCancelled), func(t *testing.T) {
				t.Parallel()
				b := inBucket(start(t), set)
				if err := b.newFolder("Vault"); err != nil {
					t.Fatal(err)
				}
				v, key := *b.place, (*testvault.Key)(nil)
				v.connection, key = b.makeVault(wire.Reference{Connection: b.connection, Path: "Vault"}, nil)
				source, bytes := b.here(), map[string]string{} // of each file, as the bucket has them
				put(t, source.root, map[string]string{"docs/a.txt": "a", "docs/more/b.txt": "b", "letter.txt": "Dear reader"})
				v.complete(v.copy("", v.at(""), source.at("docs"), source.at("letter.txt")))
				for at, stored := range b.objects() {
					opened := map[string]string{}
					if at = strings.TrimPrefix(at, "Vault/"); at != "" && !strings.HasSuffix(at, "/") {
						openObject(t, key, opened, at, stored)
					}
					for path := range opened {
						if !strings.HasSuffix(path, "/") {
							bytes[path] = stored
						}
					}
				}
				all := func(what, id string) {
					t.Helper()
					if tr := v.finished(id); tr.Files.Done != 2 || tr.Files.Total != 2 || len(bytes) != 3 {
						t.Errorf("%s: %s, failed %+v", what, summary(tr), v.items(id, wire.ItemFailed))
					}
				}
				all("deleted", v.remove(v.sources("docs", "letter.txt")...))
				var asked atomic.Int32
				b.server.Fail(func(r s3test.Request) s3test.Fault {
					if strings.HasPrefix(r.Operation, "DeleteObject") && asked.Add(1) <= 3 {
						return s3test.DoneBusy
					}
					return s3test.None
				})
				id := v.erase(v.trash()...)
				if !isCancelled {
					all("deleted for good", id)
				} else {
					for asked.Load() == 0 {
						time.Sleep(time.Millisecond)
					}
					v.transfer(http.MethodPost, id, "/cancel")
				}
				left := (&bucket{place: &v}).settled()
				if failed := v.items(id, wire.ItemFailed); len(failed) > 0 || !isCancelled && len(left) > 0 {
					t.Errorf("in the trash are %+v, failed %+v", left, failed)
				}
				for path, stored := range bytes {
					i := slices.IndexFunc(left, func(e wire.TrashEntry) bool { return path == e.Path || strings.HasPrefix(path, e.Path+"/") })
					if n := b.contents()[stored]; i < 0 && n > 0 || i >= 0 && !left[i].Incomplete && n != 1 {
						t.Errorf("%s: the bucket has it %d times, and the trash says %+v", path, n, left)
					}
				}
			})
		}
	}
}

// Another program had no space left and has cut a file in the middle of a block. Nobody can read it any more, or say how large its content was.
// It gets another name, goes to the trash, comes back and goes for good all the same.
func TestDamagedFileInAnEncryptedFolder(t *testing.T) {
	t.Parallel()
	try := func(t *testing.T, v *place, key *testvault.Key, put func(at, stored string)) {
		all, err := key.Seal([]byte("the letter"))
		if err != nil {
			t.Fatal(err)
		}
		put(key.Name("letter.txt", false), string(all[:37])) // the head of a file, and a piece of the tag of its first block
		done := func(what, id string) {
			t.Helper()
			if tr := v.finished(id); tr.Files.Done != 1 || tr.Files.Total != 1 {
				t.Errorf("%s: %s, %+v", what, summary(tr), v.items(id, ""))
			}
		}
		if l, err := v.list(v.connection, ""); err != nil || len(l.Entries) != 1 || l.Entries[0].Size != nil {
			t.Fatalf("got %+v, %v", l.Entries, err)
		}
		done("another name", v.begin(wire.NewTransfer{Operation: wire.OperationMove, Sources: v.sources("letter.txt"), Target: v.to(""), Name: "damaged.txt"}))
		gone := v.remove(v.sources("damaged.txt")...)
		done("deleted", gone)
		if trash := v.trash(); len(trash) != 1 || trash[0].Size != nil || trash[0].Path != "damaged.txt" {
			t.Errorf("in the trash are %+v", trash)
		}
		done("put back", v.restore(gone))
		done("deleted again", v.remove(v.sources("damaged.txt")...))
		done("deleted for good", v.erase(v.trash()...))
		if l, err := v.list(v.connection, ""); err != nil || len(l.Entries) != 0 || len(v.trash()) != 0 {
			t.Errorf("left are %+v and %+v, %v", l.Entries, v.trash(), err)
		}
	}
	t.Run("on this computer", func(t *testing.T) {
		t.Parallel()
		p := onThisComputer(start(t), t.TempDir())
		put(t, p.root, map[string]string{"Vault/": ""})
		connection, key := p.makeVault(wire.Reference{Connection: p.connection, Path: "Vault"}, nil)
		v := *p
		v.connection = connection
		try(t, &v, key, func(at, stored string) { put(t, p.root, map[string]string{"Vault/" + at: stored}) })
	})
	t.Run("in an object store", func(t *testing.T) {
		t.Parallel()
		b := inBucket(start(t), nil)
		if err := b.newFolder("Vault"); err != nil {
			t.Fatal(err)
		}
		connection, key := b.makeVault(wire.Reference{Connection: b.connection, Path: "Vault"}, nil)
		v := *b.place
		v.connection = connection
		try(t, &v, key, func(at, stored string) { b.server.Put("Vault/"+at, stored) })
	})
}

// After a power failure, a disk has the name and the time of a file, and not all of its content. An update copies that file again, also if no
// encrypted file can have the size that is left, and if the engine is a new one that has to find out whether the password is right.
func TestUpdateReplacesADamagedFile(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		const film = "docs/film.bin"
		content := strings.Repeat("a part of it", 10_000)
		for _, test := range []struct {
			*place
			beside map[string]string
		}{
			{p.newVaultWith("Vault", nil), nil}, // the name of the file is enough
			{p.newVaultWith("Readable", readableNames), map[string]string{"docs/note.txt": "a note"}}, // and here something has to open
		} {
			v, source, others := test.place, p.here(), int64(len(test.beside))
			put(t, source.root, map[string]string{film: content})
			put(t, source.root, test.beside)
			update := func(want wire.FileCounts) {
				t.Helper()
				v.ended(v.copy(wire.Update, v.at(""), source.at("docs")), want)
			}
			update(wire.FileCounts{Total: 1 + others, Done: 1 + others})
			for _, left := range []int64{0, 40, 60_000} {
				for name, now := range stored(t, v.root) {
					file := filepath.Join(v.root, name)
					is, err := os.Stat(file)
					if err != nil {
						t.Fatal(err)
					}
					if is.IsDir() || len(now) < len(content) || isInTrash(name) {
						continue
					}
					if err := errors.Join(os.Truncate(file, left), os.Chtimes(file, is.ModTime(), is.ModTime())); err != nil {
						t.Fatal(err)
					}
				}
				if code := p.stop(syscall.SIGTERM); code != 0 {
					t.Errorf("the engine ended with code %d", code)
				}
				p.launch()
				update(wire.FileCounts{Total: 1, Done: 1, Replaced: 1, Unchanged: others})
				if got := readFile(t, v.disk(film)); got != content {
					t.Errorf("cut to %d bytes: the file has %d bytes after the update", left, len(got))
				}
				update(wire.FileCounts{Unchanged: 1 + others})
			}
		}
	})
}

// A folder stays if something in it was deleted through another connection, because its entry would not go along, and if a connection is
// built on it. That holds in both orders, and also when a delete that has failed is tried again.
func TestFolderThatOthersNeedStays(t *testing.T) {
	overEverySFTP(t, func(t *testing.T, p *place) {
		put(t, p.root, map[string]string{"docs/a.txt": "a", "docs/b.txt": "b", "photos/1.jpg": "1", "busy/x.txt": "x", "locked/y.txt": "y", "there/": ""})
		on := func(label, folder string) (string, error) {
			c, err := p.create(wire.NewConnection{Label: label, Type: "alias", BuildsOn: []wire.Reference{{Connection: p.connection, Path: folder}}})
			return c.ID, err
		}
		whole, err := on("All of it", "")
		if err != nil {
			t.Fatal(err)
		}
		photos, err := on("Photos", "photos")
		if err != nil {
			t.Fatal(err)
		}
		refused := func(what string, err error, connection string) {
			t.Helper()
			e := wantCode(t, err, wire.CodeInUse)
			if e.Details == nil || !slices.Equal(e.Details.Connections, []string{connection}) {
				t.Errorf("%s: %+v names %+v, want %s", what, e, e.Details, connection)
			}
		}
		ask := func(operation wire.Operation, folder string) error {
			n := wire.NewTransfer{Operation: operation, Sources: p.sources(folder)}
			if operation == wire.OperationMove {
				n.Target = p.to("there")
			}
			_, err := p.ask(n)
			return err
		}
		other := *p
		other.connection = whole
		gone := other.remove(other.sources("docs/a.txt")...)
		other.whole(gone, 1)
		for _, operation := range []wire.Operation{wire.OperationMove, wire.OperationDelete} {
			refused(string(operation)+" with things of others", ask(operation, "docs"), whole)
			refused(string(operation)+" with a connection on it", ask(operation, "photos"), photos)
		}
		other.whole(other.restore(gone), 1)
		p.whole(p.remove(p.sources("docs")...), 1)

		// The other order: the folder is on its way into the trash when somebody wants to build on it.
		wait, goOn := gate(t)
		p.server.watch(func(r request, _ func()) bool {
			if r.isRename() && r.path == "busy" {
				waitFor(t, wait)
			}
			return true
		})
		id := p.remove(p.sources("busy")...)
		_, err = on("Too late", "busy")
		if e := wantCode(t, err, wire.CodeInUse); e.Details == nil || e.Details.Transfer != id {
			t.Errorf("%+v names %+v, want the transfer %s", e, e.Details, id)
		}
		goOn()
		p.whole(id, 1)

		// A delete that has failed leaves the folder, and then somebody builds on it.
		p.server.refuse(func(r request) bool { return r.isRename() && r.path == "locked" })
		failed := p.remove(p.sources("locked")...)
		p.leftAlone(failed)
		p.server.refuse(nil)
		locked, err := on("Meanwhile", "locked")
		if err != nil {
			t.Fatal(err)
		}
		refused("trying it again", p.do(http.MethodPost, "/v1/transfers/"+failed+"/retry", nil, nil), locked)
		if got := readFile(t, p.disk("locked/y.txt")); got != "y" {
			t.Errorf("the file in it is %q", got)
		}
	})
}

// A thing goes from a plain folder into an encrypted one of the same server and back. It is copied each time, the originals are in the trash
// beside them, and at no moment is a plain file in the encrypted folder.
func TestMoveIntoAnEncryptedFolder(t *testing.T) {
	overEverySFTP(t, func(t *testing.T, p *place) {
		v := p.newVault("backup/Vault")
		files := map[string]string{"photos/": "", "photos/2024/": "", "photos/empty.txt": ""}
		for n := range 60 {
			files[fmt.Sprintf("photos/2024/picture %02d.jpg", n)] = strings.Repeat("all plain ", n*400)
		}
		put(t, p.root, files)
		looked := make(chan int)
		stop, end := gate(t)
		go func() {
			n := 0
			for ; ; n++ {
				select {
				case <-stop:
					looked <- n
					return
				default:
					nothingPlain(t, v.root)
				}
			}
		}()
		p.server.watch(func(request, func()) bool { time.Sleep(time.Millisecond); return true })

		in := wire.NewTransfer{Operation: wire.OperationMove, Sources: p.sources("photos"), Target: v.to("")}
		tr, err := p.ask(in)
		if err != nil || tr.Originals == nil {
			t.Fatalf("a move into the encrypted folder is a copy: %s, %v", summary(tr), err)
		}
		if tr = p.finished(tr.ID); tr.Files.Done != 61 || tr.Files.Total != 61 || *tr.Originals != (wire.Originals{Total: 1, Done: 1, Bytes: tr.Originals.Bytes}) {
			t.Errorf("%s; originals %s", summary(tr), inJSON(tr.Originals))
		}
		compareTrees(t, "the encrypted folder", v.files(), files)
		if trash := p.trash(); len(trash) != 1 || trash[0].Path != "photos" || readFile(t, p.disk(trash[0].Place+"/2024/picture 03.jpg")) != files["photos/2024/picture 03.jpg"] {
			t.Errorf("the originals are not in the trash of the plain folder: %s", inJSON(trash))
		}
		if _, err := os.Lstat(p.disk("photos")); !os.IsNotExist(err) {
			t.Errorf("the original is still there: %v", err)
		}
		end()
		if n := <-looked; n < 3 {
			t.Errorf("nobody has looked at the folder meanwhile, or only %d times", n)
		}

		back := p.finished(p.begin(wire.NewTransfer{Operation: wire.OperationMove, Sources: v.sources("photos"), Target: p.to("")}))
		if back.Files.Done != 61 || back.Originals == nil || back.Originals.Done != 1 {
			t.Errorf("back: %s", summary(back))
		}
		all := p.files()
		maps.DeleteFunc(all, func(at, _ string) bool { return !strings.HasPrefix(at, "photos/") })
		compareTrees(t, "the plain folder", all, files)
		if trash := v.trash(); len(trash) != 1 || trash[0].Path != "photos" {
			t.Errorf("the encrypted originals are not in their trash: %s", inJSON(trash))
		}
		nothingPlain(t, v.root)
	})
}

// Two folders of two servers side by side: in one of them a move is a rename, and between them a copy with the original in the trash. One can
// be away, and the other works.
func TestMoveBetweenFoldersSideBySide(t *testing.T) {
	t.Parallel()
	e := start(t)
	one, two := overSFTP(e, t.TempDir(), openSSH()), overSFTP(e, t.TempDir(), "")
	put(t, one.root, map[string]string{"work/docs/a.txt": "a", "work/there/": ""})
	put(t, two.root, map[string]string{"old/": ""})
	c, err := e.create(wire.NewConnection{Label: "Both", Type: "combine", BuildsOn: []wire.Reference{{Connection: one.connection, Path: "work", Name: "Work"}, {Connection: two.connection, Path: "old", Name: "Old"}}})
	if err != nil {
		t.Fatal(err)
	}
	at := func(path string) wire.Location { return wire.Location{Connection: c.ID, Path: path} }
	move := func(from, to string) wire.Transfer {
		t.Helper()
		target := at(to)
		tr := e.finished(e.begin(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at(from)), Target: &target}))
		if tr.Files.Done != 1 || tr.Files.Total != 1 || tr.Reason != nil {
			t.Errorf("%s: %s", from, summary(tr))
		}
		return tr
	}
	before := inventory(t, one.root)
	if tr := move("Work/docs", "Work/there"); tr.Originals != nil {
		t.Errorf("a move in one folder is a rename: %s", summary(tr))
	}
	one.want(before.after(t, nil, rename{"work/docs", "work/there/docs"}))
	if tr := move("Work/there/docs", "Old"); tr.Originals == nil || tr.Originals.Done != 1 {
		t.Errorf("a move to another server is a copy: %s", summary(tr))
	}
	if got := readFile(t, two.disk("old/docs/a.txt")); got != "a" {
		t.Errorf("the copy is %q", got)
	}
	both := place{engine: e, connection: c.ID}
	trash := both.trash()
	if len(trash) != 1 || trash[0].Path != "Work/there/docs" || !strings.HasPrefix(trash[0].Place, "Work/there/.filebridge-trash/") {
		t.Fatalf("the trash has %s", inJSON(trash))
	}

	one.server.setAway(true)
	if l, err := e.list(c.ID, ""); err != nil || len(l.Entries) != 2 {
		t.Errorf("without the first server: %+v, %v", l, err)
	}
	if l, err := e.list(c.ID, "Old/docs"); err != nil || len(l.Entries) != 1 {
		t.Errorf("the other folder: %+v, %v", l, err)
	}
	source := e.here()
	put(t, source.root, map[string]string{"b.txt": "b"})
	waits, goes := e.copy("", at("Work/there"), source.at("b.txt")), e.copy("", at("Old"), source.at("b.txt"))
	e.complete(goes)
	if tr := e.transfer(http.MethodGet, waits, ""); tr.State == wire.TransferFinished {
		t.Errorf("the server was away: %s", summary(tr))
	}
	one.server.setAway(false)
	e.transfer(http.MethodPost, waits, "/resume")
	e.complete(waits)
}

// Everything that rclone can build on a server comes over with its settings, shows the same files, and rclone reads what the engine has
// written there.
func TestSettingsOfRcloneWithEverythingInThem(t *testing.T) {
	t.Parallel()
	e := start(t)
	nas, away, here := startDiskServer(t, t.TempDir(), openSSH()), startDiskServer(t, t.TempDir(), ""), t.TempDir()
	server := func(name string, s *diskServer) string {
		o := s.options()
		return fmt.Sprintf("[%s]\ntype = sftp\nhost = %s\nport = %s\nuser = %s\npass = %s\n", name, o["host"], o["port"], o["user"], obscure(t, o["pass"]))
	}
	const password, second = "a password for rclone", "and a second one"
	e.secrets = append(e.secrets, password, second)
	conf := filepath.Join(t.TempDir(), "rclone.conf")
	content := strings.NewReplacer("HERE", here, "PASS2", obscure(t, second), "PASS", obscure(t, password), "NAS", server("nas", nas), "AWAY", server("away", away)).Replace(`
[side by side]
type = combine
upstreams = "Private=vault:" "Photos=photos:" "Here=HERE/pictures"
[vault]
type = crypt
remote = photos:private/vault
password = PASS
password2 = PASS2
[readable]
type = crypt
remote = away:readable
filename_encryption = off
password = PASS
[photos]
type = alias
remote = nas:data/photos
[both]
type = union
upstreams = nas:data/one:ro away:two
[parts]
type = chunker
remote = away:parts
chunk_size = 1000
[small]
type = compress
remote = nas:data/small
[sums]
type = hasher
remote = away:sums
NAS
AWAY`)
	if err := errors.Join(os.WriteFile(conf, []byte(content), 0o600), os.MkdirAll(filepath.Join(here, "pictures"), 0o700)); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string { return rclone(t, conf, nil, args...) }
	files := map[string]string{"docs/": "", "docs/letter.txt": strings.Repeat("Dear reader. ", 400), "docs/2024/": "", "docs/2024/Çay.txt": "tea", "empty.txt": ""}
	made := t.TempDir()
	put(t, made, files)
	remotes := []string{"vault", "readable", "photos", "both", "parts", "small", "sums", "side by side"}
	in := func(remote string) string { // where a folder can be made
		if remote == "side by side" {
			return "Private/in one of them"
		}
		return "of rclone"
	}
	for _, folder := range []string{"data/photos/private/vault", "data/one", "data/small"} {
		put(t, nas.root, map[string]string{folder + "/": ""})
	}
	for _, folder := range []string{"readable", "two", "parts", "sums"} {
		put(t, away.root, map[string]string{folder + "/": ""})
	}
	for _, remote := range remotes {
		target := remote + ":" + in(remote)
		if remote == "both" {
			target = "away:two/" + in(remote)
		}
		run("copy", made, target)
	}

	out, errOut, code := e.run("", "import", "rclone", conf, "--all")
	if code != 0 || !strings.Contains(out+errOut, "Imported 10 connections") {
		t.Fatalf("code %d\n%s%s", code, out, errOut)
	}
	for _, name := range []string{"nas", "away"} {
		_, err := e.list(e.connectionNamed(name).ID, "")
		if err := e.trust(wantChallenge(t, err), wire.DecisionAccept); err != nil {
			t.Fatal(err)
		}
	}
	source := e.here()
	put(t, source.root, map[string]string{"from filebridge/new.txt": strings.Repeat("new ", 1000)})
	for _, remote := range remotes {
		c := e.connectionNamed(remote)
		var check wire.Check
		if err := e.do(http.MethodPost, "/v1/connections/"+c.ID+"/check", nil, &check); err != nil || (c.Type == "crypt") != (check.Encryption == wire.LookFits) {
			t.Errorf("a check of %s: %+v, %v", remote, check, err)
		}
		target := e.here()
		e.complete(e.copy("", target.at(""), wire.Location{Connection: c.ID, Path: in(remote)}))
		got := map[string]string{}
		for at, content := range target.files() {
			if rest := strings.TrimPrefix(at, path.Base(in(remote))+"/"); rest != "" {
				got[rest] = content
			}
		}
		compareTrees(t, remote, got, files)

		folder := wire.Location{Connection: c.ID, Path: path.Dir(in(remote) + "/x")}
		n := wire.NewTransfer{Operation: wire.OperationCopy, Sources: wire.Sources(source.at("from filebridge")), Target: &folder}
		if slices.Contains([]string{"both", "parts", "small"}, remote) {
			_, err := e.ask(n)
			wantCode(t, err, wire.CodeCannotWrite)
			continue
		}
		e.complete(e.begin(n))
		if got := run("cat", remote+":"+in(remote)+"/from filebridge/new.txt"); got != strings.Repeat("new ", 1000) {
			t.Errorf("%s: rclone reads %d bytes", remote, len(got))
		}
	}
	if data, err := os.ReadFile(conf); err != nil || !bytes.Contains(data, []byte("chunk_size = 1000")) {
		t.Errorf("the settings of rclone are not as they were: %v", err)
	}
}
