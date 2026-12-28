package transfer

import (
	"encoding/binary"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf16"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/config/obscure"
)

// linkedSMB is a share with links of every kind in the folder docs, and what they lead to.
func linkedSMB(t testing.TB, share string, isOld bool) *target {
	t.Helper()
	s := startEraseSMB(t, linkShares)
	address := s.address
	if isOld {
		address = s.asOld(t)
	}
	to := s.connection(t, share, address)
	to.write("docs/real.txt", "precious")
	to.write("docs/sub/deep.txt", "precious too")
	to.write("other/far.txt", "far")
	for name, leads := range map[string]string{
		"file": "real.txt", "absolute": filepath.Join(to.root, "docs/real.txt"), "into a folder": "sub/deep.txt", "far": "../other/far.txt",
		"folder": "sub", "folder far": "../other", "to a link": "file",
	} {
		link(t, to.root, "docs/"+name, leads)
	}
	link(t, to.root, "linked", "docs/sub")
	return to
}

var smbLinks = []string{"file", "absolute", "into a folder", "far", "folder", "folder far", "to a link"}

// Samba 4.20 and 4.21 move what a link leads to, and no request shows that it is a link. Then nothing may move. Where the
// link itself moves, what it leads to stays.
func TestMoveLinksOnSMB(t *testing.T) {
	t.Parallel()
	for _, share := range []string{"usual", "nofollow", "wide"} {
		for _, isOld := range []bool{false, true} {
			if share == "nofollow" && isOld {
				continue // which refuses everything about a link
			}
			t.Run(share+map[bool]string{true: ", old"}[isOld], func(t *testing.T) {
				to, files := linkedSMB(t, share, isOld), New(runtime)
				folder(t, to.root, "new")
				trash, err := files.TrashFolder(t.Context(), to.at("docs"), "op1")
				if err != nil {
					t.Fatal(err)
				}
				before := tree(t, to.root)
				for _, name := range smbLinks {
					for _, place := range []string{trash + "/" + name, "new/" + name, "docs/" + strings.ToUpper(name)} {
						if share == "nofollow" && folderOf(place) == "docs" {
							continue // for that, somebody has to look without the request about links
						}
						err := moveAsForetold(t, files, to.root, newMove(to, "docs/"+name, place, wire.File))
						if isOld && share == "usual" {
							if !errors.Is(err, queue.ErrCannotMove) || !strings.Contains(err.Error(), "is a link") {
								t.Errorf("%s to %s: %v", name, place, err)
							}
							continue
						}
						if err != nil {
							t.Errorf("%s to %s: %v", name, place, err)
						}
						got := tree(t, to.root)
						if got[place] != before["docs/"+name] {
							t.Errorf("%s has not gone to %s: %q", name, place, got)
						}
						if err := os.Rename(filepath.Join(to.root, place), filepath.Join(to.root, "docs", name)); err != nil {
							t.Fatal(err)
						}
					}
				}
				wantTree(t, to.root, before)
			})
		}
	}
}

// What is no link has to move on every version, whatever its name is and whatever way leads to it.
func TestMoveOrdinaryThingsOnSMB(t *testing.T) {
	t.Parallel()
	for _, isOld := range []bool{false, true} {
		to, files := linkedSMB(t, "usual", isOld), New(runtime)
		for _, name := range []string{"at the top", "docs/plain.txt", "docs/Ümlaut ğ 猫.txt", "docs/UPPER.txt", "docs/with ~ a tilde~1.txt", "docs/hard", "linked/behind a link"} {
			to.write(name, name)
		}
		if err := os.Link(filepath.Join(to.root, "docs/hard"), filepath.Join(to.root, "docs/hard too")); err != nil {
			t.Fatal(err)
		}
		to.write("docs/a folder/x", "x")
		to.write("docs/a:b?.txt", "not for Windows")
		folder(t, to.root, "new")
		mangled := ""
		listing, err := files.List(t.Context(), to.at("docs"))
		for _, entry := range listing.Entries {
			if strings.HasPrefix(entry.Name, "A") && strings.Contains(entry.Name, "~") {
				mangled = "docs/" + entry.Name
			}
		}
		if mangled == "" {
			t.Fatalf("the server shows %+v, %v", listing.Entries, err)
		}
		if err := os.Chmod(filepath.Join(to.root, "docs"), 0o700); err != nil {
			t.Fatal(err)
		}
		for name, now := range map[string]string{
			"at the top": "", "docs/plain.txt": "", "docs/Ümlaut ğ 猫.txt": "", "docs/upper.txt": "docs/UPPER.txt", "docs/with ~ a tilde~1.txt": "",
			"docs/hard": "", "linked/behind a link": "docs/sub/behind a link", mangled: "docs/a:b?.txt", "docs/a folder": "",
		} {
			if now == "" {
				now = name
			}
			if _, err := os.Lstat(filepath.Join(to.root, now)); err != nil {
				t.Fatal(err)
			}
			if err := moveAsForetold(t, files, to.root, newMove(to, name, "new/"+nameOf(name), wire.File)); err != nil {
				t.Errorf("old %t, %s: %v", isOld, name, err)
			}
			place := "new/" + nameOf(name)
			if name == mangled { // Samba knows it again, except for the letters of the extension
				place = "new/a:b?.TXT"
			}
			_, oldErr := os.Lstat(filepath.Join(to.root, now))
			if _, err := os.Lstat(filepath.Join(to.root, place)); err != nil || !errors.Is(oldErr, os.ErrNotExist) {
				t.Errorf("old %t, %s: at the new place: %v, at the old one: %v", isOld, name, err, oldErr)
			}
		}
	}
}

// A server on Linux can have names with a backslash, as badly unpacked archives leave them. Their paths look as if they were in a
// folder, which can also be there. They are no links, and a link to something further below has such a path too.
func TestMoveNamesWithABackslashOnSMB(t *testing.T) {
	t.Parallel()
	for _, isOld := range []bool{false, true} {
		to, files := linkedSMB(t, "usual", isOld), New(runtime)
		folder(t, to.root, "new")
		folder(t, to.root, "names/dir/sub")
		// The first one is directly at the top of the share, and has to have its own list.
		things := []string{`top\file.txt`, `names/none\x.txt`, `names/dir\x.txt`, `names/dir\sub\y.txt`, `names/dir\sub`, `names/a:b\z.txt`, `names/dir/in\it`, `names/linked\x`}
		for i, name := range things {
			to.write(name, strings.Repeat("x", i+1)) // so that everybody can tell them apart
		}
		to.write("names/dir/x.txt", "beside")
		for name, leads := range map[string]string{"to plain": "dir/x.txt", "to below": `dir/in\it`, "to beside": `linked\x`} {
			link(t, to.root, "names/"+name, leads)
		}
		moved := 0
		for _, dir := range []string{"", "names", "names/dir"} {
			listing, err := files.List(t.Context(), to.at(dir))
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range listing.Entries {
				if entry.Size == nil || !strings.Contains(entry.Name, "~") {
					continue
				}
				name := things[*entry.Size-1]
				err := moveAsForetold(t, files, to.root, newMove(to, entry.Path, "new/"+entry.Name, wire.File))
				_, oldErr := os.Lstat(filepath.Join(to.root, name))
				// Nobody can look into a folder with the name a:b, or tell the last one from the link that leads to it.
				if strings.Contains(name, ":") || strings.Contains(name, "linked") {
					if !errors.Is(err, queue.ErrCannotMove) || !strings.Contains(err.Error(), "whether this is a link") || oldErr != nil {
						t.Errorf("old %t, %s: %v, at the old place: %v", isOld, name, err, oldErr)
					}
				} else if err != nil || !errors.Is(oldErr, os.ErrNotExist) {
					t.Errorf("old %t, %s: %v, at the old place: %v", isOld, name, err, oldErr)
				}
				moved++
			}
		}
		if moved != len(things) {
			t.Errorf("old %t: the server has shown %d of these names, want %d", isOld, moved, len(things))
		}

		// What the links lead to stays, however its path looks. Some of it has just gone.
		to.write(`names/dir/in\it`, "I")
		to.write(`names/linked\x`, "L")
		before := tree(t, to.root)
		for _, name := range []string{"to plain", "to below", "to beside"} {
			err := files.Move(t.Context(), newMove(to, "names/"+name, "new/"+name, wire.Link))
			if isOld {
				if !errors.Is(err, queue.ErrCannotMove) {
					t.Errorf("%s: %v", name, err)
				}
				continue
			}
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			before["new/"+name] = before["names/"+name]
			delete(before, "names/"+name)
		}
		wantTree(t, to.root, before)
	}
}

// A wrapper has its own request for a folder, and only what is below knows its name on the server. A link to a folder looks like
// one everywhere.
func TestMoveLinksThroughAWrapper(t *testing.T) {
	t.Parallel()
	wrappers := map[string]func(id, root string) string{
		"combine": func(id, root string) string {
			return connect(t, "combine", "", map[string]string{"upstreams": "a=" + id + ":" + root})
		},
		"hasher": func(id, root string) string {
			return connect(t, "hasher", "", map[string]string{"remote": id + ":" + root})
		},
		"crypt": func(id, root string) string {
			return connect(t, "crypt", "", map[string]string{
				"remote": id + ":" + root, "password": obscure.MustObscure("crypt-pass-1"),
				"filename_encryption": "off", "suffix": "none", "directory_name_encryption": "false",
			})
		},
	}
	for _, server := range []string{"Samba", "old Samba", "OpenSSH", "ProFTPD"} {
		for wrapper, wrap := range wrappers {
			var to *target
			if strings.HasSuffix(server, "Samba") {
				to = linkedSMB(t, "usual", server == "old Samba")
			} else {
				to, _ = sftpOn(t, testssh.Config{Links: map[string]testssh.Links{"OpenSSH": testssh.Honest, "ProFTPD": testssh.LikeProFTPD}[server]})
				to.write("docs/sub/deep.txt", "precious too")
				link(t, to.root, "docs/folder", "sub")
			}
			saved, err := connections.Connection(to.id)
			if err != nil {
				t.Fatal(err)
			}
			above := ""
			if wrapper == "combine" {
				above = "a/"
			}
			files, at := New(runtime), &target{id: wrap(to.id, saved.Root)}
			trash, err := files.TrashFolder(t.Context(), at.at(above+"docs"), "op1")
			if err != nil {
				t.Fatal(err)
			}
			want := tree(t, to.root)
			place := strings.TrimPrefix(trash, above)
			err = moveAsForetold(t, files, to.root, newMove(at, above+"docs/folder", trash+"/folder", wire.Folder))
			if server == "old Samba" || server == "ProFTPD" {
				if !errors.Is(err, queue.ErrCannotMove) || !strings.Contains(err.Error(), "is a link") {
					t.Errorf("%s over %s: got error %v, want ErrCannotMove with the reason", wrapper, server, err)
				}
			} else {
				if err != nil {
					t.Errorf("%s over %s: %v", wrapper, server, err)
				}
				want[place+"/folder"] = want["docs/folder"]
				delete(want, "docs/folder")
			}
			wantTree(t, to.root, want)
			if err := moveAsForetold(t, files, to.root, newMove(at, above+"docs/sub", trash+"/sub", wire.Folder)); err != nil {
				t.Errorf("%s over %s: a folder: %v", wrapper, server, err)
			}
			to.wantFile(t, place+"/sub/deep.txt", "precious too")
		}
	}
}

// If somebody opens a folder that is a link, Samba 4.17 to 4.19 say its own path, and for what is in there that of what it leads
// to (read in the source of 4.19.5, open.c, non_widelink_open). It is no link all the same.
func TestMoveBehindALinkOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": ""})
	address, changed := s.likeDebian(t, "linked")
	to, files := s.connection(t, "data", address), New(runtime)
	to.write("docs/sub/a", "A")
	to.write("docs/sub/b", "B")
	link(t, to.root, "linked", "docs/sub")
	folder(t, to.root, "new")
	for _, name := range []string{"a", "b"} {
		if err := files.Move(t.Context(), newMove(to, "linked/"+name, "new/"+name, wire.File)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if changed() == 0 {
		t.Error("nobody has asked for the path of the folder")
	}
}

// likeDebian returns the address of something that makes Samba say the own path of a folder, although it is a link, and how often it
// has done so. It also follows a link if somebody asks for the link itself. The versions of Debian 12 and Ubuntu 24.04 do that.
func (s *eraseSMB) likeDebian(t testing.TB, folder string) (address string, changed func() int) {
	t.Helper()
	var mu sync.Mutex
	opens, asks, folders := map[uint64]bool{}, map[uint64]bool{}, map[string]bool{}
	count := 0
	address = (&smbProxy{
		request: func(p smbPacket) bool {
			mu.Lock()
			defer mu.Unlock()
			opens[p.message()] = p.opens() == folder
			if p.asksForLink() {
				options := p[4+64+40:]
				binary.LittleEndian.PutUint32(options, binary.LittleEndian.Uint32(options)&^smbOpenLink)
			}
			asks[p.message()] = p.command() == smbQueryInfo && folders[string(p[4+64+24:][:16])]
			return true
		},
		answer: func(p smbPacket) <-chan struct{} {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case p.status() != 0:
			case p.command() == smbCreate && opens[p.message()]:
				folders[string(p[4+64+64:][:16])] = true
			case p.command() == smbQueryInfo && asks[p.message()]:
				const nameAt = 4 + 64 + 8 + 96
				name := utf16.Encode([]rune(`\` + folder))
				binary.LittleEndian.PutUint32(p[nameAt:], uint32(2*len(name)))
				for i, char := range name {
					binary.LittleEndian.PutUint16(p[nameAt+4+2*i:], char)
				}
				count++
			}
			return nil
		},
	}).listen(t, s.address)
	return address, func() int {
		mu.Lock()
		defer mu.Unlock()
		return count
	}
}

// Whoever wants to delete what is in a folder has to know whether that is a link. Samba 4.17 to 4.21 do not show it as one, but the path of
// what is in there tells. With "wide links", nobody can see it.
func TestIsLinkOnSMB(t *testing.T) {
	t.Parallel()
	for kind, isOld := range map[string]bool{"Samba": false, "old Samba": true} {
		to, files := linkedSMB(t, "usual", isOld), New(runtime)
		link(t, to.root, "docs/a file", "real.txt")
		for path, one := range map[string]struct {
			child  string
			isLink bool
		}{
			"docs": {"real.txt", false}, "docs/sub": {"deep.txt", false}, "docs/folder": {"deep.txt", true}, "docs/folder far": {"far.txt", true},
			"linked": {"deep.txt", true}, "docs/real.txt": {"", false}, "docs/file": {"", true}, "docs/far": {"", true},
		} {
			if got, err := files.IsLink(t.Context(), to.at(path), one.child); got != one.isLink || err != nil {
				t.Errorf("%s, %s: %v, %v, want %v", kind, path, got, err, one.isLink)
			}
		}
		_, err := files.IsLink(t.Context(), to.at("docs"), "gone")
		wantCode(t, err, wire.CodePathNotFound)
	}
	s := startEraseSMB(t, map[string]string{"data": ""})
	address, _ := s.likeDebian(t, "linked")
	to, files := s.connection(t, "data", address), New(runtime)
	to.write("docs/sub/a", "A")
	to.write("docs/sub/below/b", "B")
	link(t, to.root, "linked", "docs/sub")
	link(t, to.root, "docs/sub/file", "../../top")
	to.write("top", "top")
	for path, one := range map[string]struct {
		child  string
		isLink bool
	}{"linked": {"a", true}, "docs/sub": {"a", false}, "docs": {"sub", false}, "linked/below": {"b", false}} {
		if got, err := files.IsLink(t.Context(), to.at(path), one.child); got != one.isLink || err != nil {
			t.Errorf("Samba 4.17, %s: %v, %v, want %v", path, got, err, one.isLink)
		}
	}
}

// Whoever may move a file needs no other right to find out what it is: not to the folder around it, nor to its content.
func TestMoveWithFewRightsOnSMB(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root has all rights")
	}
	to, files := linkedSMB(t, "usual", true), New(runtime)
	to.write("closed/open/a", "A")
	folder(t, to.root, "closed/open/new")
	for name, mode := range map[string]os.FileMode{"closed/open/a": 0, "closed": 0o500} {
		if err := os.Chmod(filepath.Join(to.root, name), mode); err != nil {
			t.Fatal(err)
		}
	}
	defer func() { _ = os.Chmod(filepath.Join(to.root, "closed"), 0o700) }()
	if err := files.Move(t.Context(), newMove(to, "closed/open/a", "closed/open/new/a", wire.File)); err != nil {
		t.Error(err)
	}
	if err := os.Chmod(filepath.Join(to.root, "closed/open/new/a"), 0o600); err != nil {
		t.Error(err)
	}
}

// The new version of a file must not replace what a link leads to. If the link itself can go to the trash, the answer says
// that it is there, also if no list shows it.
func TestReplaceLinksOnSMB(t *testing.T) {
	t.Parallel()
	for _, share := range []string{"usual", "wide"} {
		for _, isOld := range []bool{false, true} {
			t.Run(share+map[bool]string{true: ", old"}[isOld], func(t *testing.T) {
				to, files, source := linkedSMB(t, share, isOld), New(runtime), localDisk(t)
				source.write("x", theNew)
				trash, err := files.TrashFolder(t.Context(), to.at("docs"), "op1")
				if err != nil {
					t.Fatal(err)
				}
				for _, name := range smbLinks {
					before := tree(t, to.root)
					u := newUpload(t, files, source.at("x"), to.at("docs/"+name))
					u.Replaces = true
					old := queue.Old{Place: trash + "/" + name}
					r, err := files.Upload(t.Context(), u, ignore)
					if share == "wide" && !strings.HasPrefix(name, "folder") {
						if err != nil {
							t.Fatal(err)
						}
						kept, err := files.Replace(t.Context(), u, r, old)
						leadsOn := name == "absolute"
						if err != nil || (kept.Old != nil) != leadsOn || kept.Unseen == leadsOn || kept.Unseen != strings.Contains(kept.Warning, old.Place) {
							t.Errorf("%s: %+v, %v", name, kept, err)
						}
						want := maps.Clone(before)
						want["docs/"+name], want[old.Place] = theNew, before["docs/"+name]
						wantTree(t, to.root, want)
						continue
					}
					if err != queue.ErrExists {
						t.Errorf("%s: Upload: %v, want ErrExists", name, err)
					}
					wantTree(t, to.root, before)

					// Somebody has put the link there since the upload.
					u.Item += "b"
					if err := os.Rename(filepath.Join(to.root, "docs", name), filepath.Join(to.root, "aside")); err != nil {
						t.Fatal(err)
					}
					if r, err = files.Upload(t.Context(), u, ignore); err != nil {
						t.Fatal(err)
					}
					if err := os.Rename(filepath.Join(to.root, "aside"), filepath.Join(to.root, "docs", name)); err != nil {
						t.Fatal(err)
					}
					if kept, err := files.Replace(t.Context(), u, r, old); wire.CodeOf(err) != wire.CodeChanged || kept != (queue.Kept{}) {
						t.Errorf("%s: %+v, %v", name, kept, err)
					}
					if err := files.Discard(t.Context(), u); err != nil {
						t.Error(err)
					}
					wantTree(t, to.root, before)
				}
			})
		}
	}
}

// quiet stands before an SMB server and lets it say less about the path of an open file: by the specification, one
// of the two answers should be without it, and some servers may not know the other.
func (s *eraseSMB) quiet(t testing.TB, knowsName bool) string {
	const allInfo, nameInfo, notSupported = 18, 48, 0xC00000BB
	var mu sync.Mutex
	asked := map[uint64]uint8{}
	return (&smbProxy{
		request: func(p smbPacket) bool {
			if p.command() == smbQueryInfo && p[4+64+2] == 1 {
				mu.Lock()
				defer mu.Unlock()
				asked[p.message()] = p[4+64+3]
			}
			return true
		},
		answer: func(p smbPacket) <-chan struct{} {
			mu.Lock()
			defer mu.Unlock()
			if p.command() != smbQueryInfo || p.status() != 0 {
				return nil
			}
			switch asked[p.message()] {
			case allInfo:
				const nameAt = 4 + 64 + 8 + 96
				binary.LittleEndian.PutUint32(p[nameAt:], 0)
			case nameInfo:
				if !knowsName {
					binary.LittleEndian.PutUint32(p[4+8:], notSupported)
					copy(p[4+64:], []byte{9, 0, 0, 0, 0, 0, 0, 0, 0})
				}
			}
			return nil
		},
	}).listen(t, s.address)
}

const smbQueryInfo = 0x10

// If a server never says what it has opened, nobody knows what a rename would move. So nothing that the user has goes away,
// but new files still get their names.
func TestServerThatDoesNotSayWhatItMoves(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"windows": "", "other": ""})
	for share, knowsName := range map[string]bool{"windows": true, "other": false} {
		to, files, source := s.connection(t, share, s.quiet(t, knowsName)), New(runtime), localDisk(t)
		source.write("x", theNew)
		to.write("docs/a", theOld)
		to.write("docs/b", theOld)
		trash, err := files.TrashFolder(t.Context(), to.at("docs"), "op1")
		if err != nil {
			t.Fatal(err)
		}
		copyTo(t, files, source.at("x"), to.at("docs/new"))
		to.wantFile(t, "docs/new", theNew)
		moveErr := files.Move(t.Context(), newMove(to, "docs/a", trash+"/a", wire.File))
		u := newUpload(t, files, source.at("x"), to.at("docs/b"))
		u.Replaces = true
		r, err := files.Upload(t.Context(), u, ignore)
		if knowsName {
			kept, replaceErr := files.Replace(t.Context(), u, r, queue.Old{Place: trash + "/b"})
			if err := errors.Join(moveErr, err, replaceErr); err != nil || kept.Old == nil {
				t.Errorf("%+v, %v", kept, err)
			}
			to.wantFile(t, trash+"/a", theOld)
			to.wantFile(t, trash+"/b", theOld)
			continue
		}
		for _, err := range []error{moveErr, err} {
			if !errors.Is(err, queue.ErrCannotMove) || !strings.Contains(err.Error(), "whether this is a link") {
				t.Errorf("got error %v, want ErrCannotMove with the reason", err)
			}
		}
		to.wantFile(t, "docs/a", theOld)
		to.wantFile(t, "docs/b", theOld)
	}
}

// Something gets the new name right before the rename. The server has to refuse that, and says so.
func TestNothingIsReplacedOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": ""})
	var to *target
	var once sync.Once
	address := (&smbProxy{request: func(p smbPacket) bool {
		if p.isRename() {
			once.Do(func() { to.write("new/a", theirText) })
		}
		return true
	}}).listen(t, s.address)
	for name, move := range map[string]func(files *Files) error{
		"move": func(files *Files) error {
			return files.Move(t.Context(), newMove(to, "a", "new/a", wire.File))
		},
		"move a folder": func(files *Files) error {
			return files.Move(t.Context(), newMove(to, "folder", "new/a", wire.Folder))
		},
		"copy": func(files *Files) error {
			u := newUpload(t, files, to.at("a"), to.at("new/a"))
			r, err := files.Upload(t.Context(), u, ignore)
			if err != nil {
				t.Fatal(err)
			}
			err = files.Commit(t.Context(), u, r)
			if err := files.Discard(t.Context(), u); err != nil {
				t.Error(err)
			}
			return err
		},
	} {
		to, once = s.connection(t, "data", address), sync.Once{}
		to.write("a", "A")
		to.write("folder/x", "X")
		folder(t, to.root, "new")
		if err := move(New(runtime)); err != queue.ErrExists {
			t.Errorf("%s: got error %v, want ErrExists", name, err)
		}
		wantTree(t, to.root, map[string]string{"a": "A", "folder/": "", "folder/x": "X", "new/": "", "new/a": theirText})
		if err := os.Remove(filepath.Join(to.root, "new/a")); err != nil {
			t.Fatal(err)
		}
	}
}

// To know what a rename moves costs one more request, and a rename itself has fewer than one of rclone.
func TestRequestsOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": ""})
	var mu sync.Mutex
	var requests []uint16
	address := (&smbProxy{request: func(p smbPacket) bool {
		mu.Lock()
		defer mu.Unlock()
		requests = append(requests, p.command())
		return true
	}}).listen(t, s.address)
	to := s.connection(t, "data", address)
	to.write("a", "A")
	folder(t, to.root, "new")
	files := New(runtime)
	if _, err := files.Look(t.Context(), to.at("a")); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	requests = nil
	mu.Unlock()
	if err := files.Move(t.Context(), newMove(to, "a", "new/a", wire.File)); err != nil {
		t.Fatal(err)
	}
	const echo = 0x0d
	mu.Lock()
	defer mu.Unlock()
	last := requests[:0:0]
	for i, command := range requests {
		if command == smbSetInfo {
			last = requests[i-3 : i+2]
		}
	}
	want := []uint16{echo, smbCreate, smbQueryInfo, smbSetInfo, smbClose}
	if len(last) != len(want) {
		t.Fatalf("got the requests %x", requests)
	}
	for i := range want {
		if last[i] != want[i] {
			t.Errorf("got the requests %x around the rename, want %x", last, want)
			break
		}
	}
}
