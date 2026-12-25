package transfer

import (
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests are about what gets a name of ours, and about what a call says of things that it has perhaps touched.

// listed describes a thing in the trash as the list has it.
func (s *eraseSMB) listed(t testing.TB, at, name string) queue.Erased {
	t.Helper()
	info, err := os.Stat(filepath.Join(s.base, at, name))
	if err != nil {
		t.Fatal(err)
	}
	if info.IsDir() {
		return queue.Erased{ID: "e-" + name, Name: name, Kind: wire.Folder}
	}
	size, mtime := info.Size(), info.ModTime()
	return queue.Erased{ID: "e-" + name, Name: name, Kind: wire.File, Size: &size, MTime: &mtime}
}

// contents returns the text of each file below a folder of the disk, and where each link leads to.
func (s *eraseSMB) contents(t testing.TB, path string) map[string]string {
	t.Helper()
	all := map[string]string{}
	err := filepath.WalkDir(filepath.Join(s.base, path), func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		if entry.Type()&os.ModeSymlink != 0 {
			all[path], err = os.Readlink(path)
			return err
		}
		text, err := os.ReadFile(path)
		all[path] = string(text)
		return err
	})
	if err != nil {
		t.Error(err)
	}
	return all
}

// A chosen file with the attribute "read-only" gets a name of ours before a file of ours takes its place. Somebody else
// exchanges it in just this moment, after the last look. What has come instead is not the thing, and neither its content nor
// what it leads to may be lost.
func TestEraseLooksAtWhatGetsANameOfOursOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"usual": "", "wide": "wide links = yes", "old": ""})
	const precious = "somebody else's"
	showsLinks := s.showsLinks(t, "usual")
	for share, address := range map[string]string{"usual": s.address, "wide": s.address, "old": s.asOld(t)} {
		for _, what := range []string{"a link", "a file", "a folder", "a file, and one more"} {
			at := "shares/" + share + "/" + smbTrash
			path, real := filepath.Join(s.base, at, "file"), filepath.Join(s.shares, share, "real")
			s.write(t, at+"/file", "x")
			s.write(t, "shares/"+share+"/real", precious)
			if err := s.open(t, share).Chmod(onShare("file"), 0o444); err != nil {
				t.Fatal(err)
			}
			chosen := []queue.Erased{s.listed(t, at, "file")}
			exchange := sync.OnceFunc(func() {
				err := os.Remove(path)
				switch what {
				case "a link":
					err = errors.Join(err, os.Symlink(real, path))
				case "a folder":
					err = errors.Join(err, os.Mkdir(path, 0o755), os.WriteFile(path+"/x", []byte(precious), 0o600))
				default:
					err = errors.Join(err, os.WriteFile(path, []byte(precious), 0o600))
				}
				if err != nil {
					t.Error(err)
				}
			})
			before, isExchanged := s.state(t, "shares/"+share+"/real"), atomic.Bool{}
			more := sync.OnceFunc(func() { // as soon as the name is free again
				if err := os.WriteFile(path, []byte("one more"), 0o600); err != nil {
					t.Error(err)
				}
			})
			x := &smbProxy{request: func(p smbPacket) bool {
				if p.deletes() == onShare("file") {
					exchange()
					isExchanged.Store(true)
				} else if what == "a file, and one more" && isExchanged.Load() && !s.has(at+"/file") {
					more()
				}
				return true
			}}
			var r smbEnds
			to := s.connection(t, share, x.listen(t, address))
			s.erase(t, t.Context(), to, &r, queue.Erase{Things: chosen})
			if text, err := os.ReadFile(real); err != nil || string(text) != precious {
				t.Errorf("%s, %s: the target is %q, %v", share, what, text, err)
			}
			if share == "usual" && showsLinks { // the others give it another attribute, because they take the link for it
				wantUntouched(t, before, s.state(t, "shares/"+share+"/real"))
			}
			end := map[string]string{"file": "changed"}
			switch {
			case what == "a link" && share == "usual" && showsLinks: // which goes itself
				end["file"] = "gone"
				s.wantIn(t, at)
			case what == "a file, and one more":
				end["file"] = "changed*"
				if !strings.Contains(r.texts["file"], `"file"`) || !strings.Contains(r.texts["file"], `"fb-`+smbOperation) {
					t.Errorf("the reason does not have both names: %s", r.texts["file"])
				}
			default:
				s.wantIn(t, at, "file")
			}
			r.want(t, end)

			// The next call does not take it for the thing either.
			if what == "a link" && share == "old" && showsLinks { // and it sees at once where that leads to
				end["file"] = "cannot_erase"
			}
			contents := s.contents(t, at)
			s.erase(t, t.Context(), to, &r, queue.Erase{Things: chosen})
			r.want(t, end)
			if after := s.contents(t, at); !maps.Equal(contents, after) {
				t.Errorf("%s, %s: the next call has made %q of %q", share, what, after, contents)
			}
			left := slices.Sorted(maps.Values(contents))
			want := map[string][]string{"a link": {real}, "a file, and one more": {"one more", precious}}[what]
			if want == nil {
				want = []string{precious}
			}
			if end["file"] != "gone" && !slices.Equal(left, want) {
				t.Errorf("%s, %s: left is %q", share, what, left)
			}
			if err := os.RemoveAll(filepath.Join(s.base, at)); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// Several links in a folder can lead to the same place, and they go side by side. While one request looks at one of them, Samba
// does not let a file of ours take the place of another one.
func TestEraseLinksToTheSamePlaceOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": "wide links = yes"})
	at := "shares/data/" + smbTrash
	s.write(t, "shares/data/real/x", "precious")
	s.link(t, at+"/thing/one", "../../../../real")
	s.link(t, at+"/thing/two", "../../../../real")
	var mu sync.Mutex
	looks, isOpen, isRefused := map[string]int{}, make(chan struct{}), make(chan struct{})
	about, opened, refused := map[uint64]string{}, sync.OnceFunc(func() { close(isOpen) }), sync.OnceFunc(func() { close(isRefused) })
	x := &smbProxy{
		request: func(p smbPacket) bool {
			mu.Lock()
			defer mu.Unlock()
			about[p.message()] = ""
			if name := strings.TrimPrefix(p.opens()+p.newName(), onShare("thing/")); name == "one" || name == "two" {
				if p.asksForLink() && p.deletes() == "" {
					looks[name]++
				}
				if looks[name] == 2 { // the first look is before anything goes
					about[p.message()] = name
				}
			}
			return true
		},
		answer: func(p smbPacket) <-chan struct{} {
			mu.Lock()
			defer mu.Unlock()
			switch name := about[p.message()]; {
			case p.command() == smbCreate && name == "one": // the server has it open until the answer is there
				opened()
				return isRefused
			case p.command() == smbCreate && name == "two":
				return isOpen
			case p.command() == smbSetInfo && name == "two":
				refused()
			}
			return nil
		},
	}
	var r smbEnds
	s.erase(t, t.Context(), s.connection(t, "data", x.listen(t, s.address)), &r, queue.Erase{Things: things("thing")})
	r.want(t, map[string]string{"thing": "gone"})
	s.wantIn(t, at)
	s.wantIn(t, "shares/data/real", "x")
}

// Two things have names that differ only in the case, and go side by side. When the engine looks for the first one, Samba
// shows the second one, which is gone too before the engine reads the list.
func TestEraseTwoNamesSideBySideOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": ""})
	at := "shares/data/" + smbTrash
	s.write(t, at+"/case", "x")
	s.write(t, at+"/Case", "x")
	other := sync.OnceFunc(func() {
		if err := os.Remove(filepath.Join(s.base, at, "Case")); err != nil {
			t.Error(err)
		}
	})
	var isGone atomic.Bool
	x := &smbProxy{request: func(p smbPacket) bool {
		if !s.has(at+"/case") && p.opens() == onShare("case") {
			isGone.Store(true)
		} else if isGone.Load() && p.command() == smbCreate { // the list is next
			other()
		}
		return true
	}}
	var r smbEnds
	s.erase(t, t.Context(), s.connection(t, "data", x.listen(t, s.address)), &r, queue.Erase{Things: things("case")})
	r.want(t, map[string]string{"case": "gone"})
	s.wantIn(t, at)
}

// The last call has given something a name of ours, and ended before it could look at that. Only the thing itself and what
// the engine has made goes.
func TestEraseKeepsWhatHasOnlyTheNameOfAThingOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"usual": "", "wide": "wide links = yes", "xfs": "wide links = yes"})
	for share, address := range map[string]string{"usual": s.address, "wide": s.address, "xfs": s.asXFS(t)} {
		at, ours := "shares/"+share+"/"+smbTrash, func(name string) string { return "fb-" + smbOperation + "-" + name + "abcdefghij" }
		var chosen []queue.Erased
		for _, name := range []string{"file", "taken", "folder", "file-to-folder", "empty", "link"} {
			if s.write(t, at+"/"+name, "x"); strings.HasPrefix(name, "folder") || name == "link" {
				if err := errors.Join(os.Remove(filepath.Join(s.base, at, name)), os.Mkdir(filepath.Join(s.base, at, name), 0o755)); err != nil {
					t.Fatal(err)
				}
			}
			chosen = append(chosen, s.listed(t, at, name))
			if name != "taken" {
				if err := os.Remove(filepath.Join(s.base, at, name)); err != nil {
					t.Fatal(err)
				}
			}
		}
		s.write(t, "shares/"+share+"/real/x", "precious")
		s.write(t, at+"/"+ours("e-file-"), "somebody else's")
		s.write(t, at+"/"+ours("e-taken-"), "somebody else's")
		s.write(t, at+"/"+ours("e-folder-")+"/x", "somebody else's") // a folder never gets such a name, only a link to one
		s.write(t, at+"/"+ours("e-file-to-folder-")+"/x", "somebody else's")
		s.write(t, at+"/"+ours("e-empty-"), "") // our file
		s.link(t, at+"/"+ours("e-link-"), "../../../real")
		s.write(t, at+"/"+ours("a"), "somebody else's")
		s.write(t, at+"/"+ours("b")+"/precious", "")
		s.write(t, at+"/"+ours("c"), "")
		s.write(t, at+"/"+ours("d")+"/x", "")
		s.folder(t, at+"/"+ours("e"))
		var r smbEnds
		s.erase(t, t.Context(), s.connection(t, share, address), &r, queue.Erase{Things: chosen})
		r.want(t, map[string]string{"file": "changed", "taken": "changed*", "folder": "changed*", "file-to-folder": "changed", "empty": "gone", "link": "gone"})
		s.wantIn(t, at, "file", "taken", ours("e-taken-"), "folder", "file-to-folder", ours("a"), ours("b"))
		for _, path := range []string{"file", ours("e-taken-"), "folder/x", "file-to-folder/x", ours("a"), "../../../real/x"} {
			if text, err := os.ReadFile(filepath.Join(s.base, at, path)); err != nil || string(text) != "somebody else's" && string(text) != "precious" {
				t.Errorf("%s, %s: %q, %v", share, path, text, err)
			}
		}
		if !strings.Contains(r.texts["taken"], `"taken"`) || !strings.Contains(r.texts["taken"], ours("e-taken-")) {
			t.Errorf("the reason does not have both names: %s", r.texts["taken"])
		}
	}
}

// Our empty folder has the name of a thing, because the last call has ended then. Somebody puts a file in its place right
// before it gets a name of ours again.
func TestEraseKeepsWhatHasReplacedOurFolderOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": ""})
	at := "shares/data/" + smbTrash
	path := filepath.Join(s.base, at, "file")
	s.folder(t, at+"/file")
	if err := os.Chtimes(path, smbOurTime(smbOperation), smbOurTime(smbOperation)); err != nil {
		t.Fatal(err)
	}
	exchange := sync.OnceFunc(func() {
		if err := errors.Join(os.Remove(path), os.WriteFile(path, []byte("precious"), 0o600)); err != nil {
			t.Error(err)
		}
	})
	x := &smbProxy{request: func(p smbPacket) bool {
		if p.deletes() == onShare("file") {
			exchange()
		}
		return true
	}}
	var r smbEnds
	s.erase(t, t.Context(), s.connection(t, "data", x.listen(t, s.address)), &r, queue.Erase{Things: things("file")})
	r.want(t, map[string]string{"file": "changed*"})
	if text, err := os.ReadFile(path); err != nil || string(text) != "precious" {
		t.Errorf("%q, %v", text, err)
	}
	s.wantIn(t, at, "file")
}

// A link that the server shows as a folder gets a name of ours too, on XFS from the question about it. By then somebody can
// have put a file or a folder there.
func TestEraseLooksAtWhatWasALinkOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": "wide links = yes"})
	at, address := "shares/data/"+smbTrash, s.asXFS(t)
	s.write(t, "shares/data/real/x", "precious")
	for _, name := range []string{"link", "thing/link"} { // chosen, or in a chosen folder
		s.link(t, at+"/"+name, s.shares+"/data/real")
		path := filepath.Join(s.base, at, name)
		exchange := sync.OnceFunc(func() {
			if err := errors.Join(os.Remove(path), os.WriteFile(path, []byte("somebody else's"), 0o600)); err != nil {
				t.Error(err)
			}
		})
		x := &smbProxy{request: func(p smbPacket) bool {
			if p.deletes() == onShare(name) {
				exchange()
			}
			return true
		}}
		thing, _, _ := strings.Cut(name, "/")
		var r smbEnds
		s.erase(t, t.Context(), s.connection(t, "data", x.listen(t, address)), &r, queue.Erase{Things: things(thing)})
		r.want(t, map[string]string{thing: "changed*"})
		if text, err := os.ReadFile(path); err != nil || string(text) != "somebody else's" {
			t.Errorf("%s: %q, %v", name, text, err)
		}
		if err := os.RemoveAll(filepath.Join(s.base, at)); err != nil {
			t.Fatal(err)
		}
	}

	// Without XFS, a chosen link gets a name of ours only when it goes, and a folder can have come instead.
	s.link(t, at+"/link", s.shares+"/data/real")
	path := filepath.Join(s.base, at, "link")
	exchange := sync.OnceFunc(func() {
		if err := errors.Join(os.Remove(path), os.Mkdir(path, 0o755), os.WriteFile(path+"/x", nil, 0o600)); err != nil {
			t.Error(err)
		}
	})
	x := &smbProxy{request: func(p smbPacket) bool {
		if p.deletes() == onShare("link") {
			exchange()
		}
		return true
	}}
	var r smbEnds
	s.erase(t, t.Context(), s.connection(t, "data", x.listen(t, s.address)), &r, queue.Erase{Things: things("link")})
	r.want(t, map[string]string{"link": "changed"})
	s.wantIn(t, at, "link")
	s.wantIn(t, at+"/link", "x")

	// A folder becomes a link after the walk, and the thing keeps it with its name.
	s.write(t, at+"/thing/sub/x", "x")
	path = filepath.Join(s.base, at, "thing/sub")
	var asked atomic.Int64
	x = &smbProxy{request: func(p smbPacket) bool {
		if p.newName() == onShare("thing/sub") && asked.Add(1) == 3 { // where it leads to, what it is, and what it is by now
			if err := errors.Join(os.RemoveAll(path), os.Symlink(s.shares+"/data/real", path)); err != nil {
				t.Error(err)
			}
		}
		return true
	}}
	s.erase(t, t.Context(), s.connection(t, "data", x.listen(t, address)), &r, queue.Erase{Things: things("thing")})
	r.want(t, map[string]string{"thing": "changed"})
	s.wantIn(t, at+"/thing", "sub")
	s.wantIn(t, "shares/data/real", "x")
}

// A disk is mounted in a folder, so all of it stays. But on XFS the questions have given the links in it other names by then,
// or a folder in it has become empty and is gone. The call must not say that it is as it was.
func TestEraseSaysThatAThingWhichStaysHasChangedOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"links": "wide links = yes", "empty": "", "nothing": ""})
	s.write(t, "shares/links/real/x", "precious")
	for share, want := range map[string]string{"links": "in_use*", "empty": "in_use*", "nothing": "in_use"} {
		at, address := "shares/"+share+"/"+smbTrash, s.address
		if share == "links" {
			address = s.asXFS(t)
		}
		for _, name := range []string{"a", "z", "b"} { // whatever the order of the list is, one is asked about before the disk
			if name == "z" {
				s.write(t, at+"/thing/z/disk/x", "x")
			} else if s.write(t, at+"/thing/"+name+"/x", "x"); share == "links" {
				s.link(t, at+"/thing/link-"+name, "../../../../real")
			}
		}
		var mu sync.Mutex
		mounted, asked := map[uint64]bool{}, map[string]int{}
		x := &smbProxy{
			request: func(p smbPacket) bool {
				mu.Lock()
				defer mu.Unlock()
				mounted[p.message()] = p.newName() == onShare("thing/z/disk")
				name := strings.TrimPrefix(p.newName(), onShare("thing/"))
				if asked[name]++; share == "empty" && asked[name] == 2 && (name == "a" || name == "b") { // the first question is where it leads to
					if err := os.Remove(filepath.Join(s.base, at, "thing", name, "x")); err != nil {
						t.Error(err)
					}
				}
				return true
			},
			answer: func(p smbPacket) <-chan struct{} {
				mu.Lock()
				defer mu.Unlock()
				if p.command() == smbSetInfo && mounted[p.message()] && p.status() != smbSharingViolation {
					binary.LittleEndian.PutUint32(p[4+8:], uint32(smbDenied)) // as the system says it about a disk
				}
				return nil
			},
		}
		chosen := things("thing")
		var r smbEnds
		s.erase(t, t.Context(), s.connection(t, share, x.listen(t, address)), &r, queue.Erase{Things: chosen})
		r.want(t, map[string]string{"thing": want})
		if !s.has(at + "/thing/z/disk/x") {
			t.Errorf("%s: what is on the disk is gone", share)
		}
	}
}

// The connection ends while many things go. The caller hears of each one for which no request was sent, and has to ask about
// the others only.
func TestEraseSaysWhatItHasNotTouchedOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": ""})
	var names []string
	for i := range 100 {
		names = append(names, fmt.Sprintf("file%d", i))
		s.write(t, "shares/data/"+smbTrash+"/"+names[i], "x")
	}
	for i := range 3 {
		names = append(names, fmt.Sprintf("folder%d", i))
		s.write(t, "shares/data/"+smbTrash+"/"+names[100+i]+"/x", "x")
	}
	var mu sync.Mutex
	asked, deletions := map[string]bool{}, 0
	x := &smbProxy{request: func(p smbPacket) bool {
		mu.Lock()
		defer mu.Unlock()
		if p.isDeletion() {
			deletions++
		}
		asked[p.deletes()] = true
		return deletions < 30
	}}
	told := map[string]bool{}
	r := smbEnds{ending: func(name string) { told[name] = true }}
	s.erase(t, t.Context(), s.connection(t, "data", x.listen(t, s.address)), &r, queue.Erase{Things: things(names...)})
	if wire.CodeOf(r.err) != wire.CodeRemoteUnreachable {
		t.Errorf("the connection has not ended: %v", r.err)
	}
	mu.Lock()
	defer mu.Unlock()
	unsure := 0
	for _, name := range names {
		if !told[name] {
			unsure++
		}
	}
	// Each worker can have begun with one thing, and with another one before it has seen the end.
	if unsure > 2*smbWorkers || len(told) == 0 {
		t.Errorf("the call says nothing about %d of %d things", unsure, len(names))
	}
	if i := slices.IndexFunc(names[100:], func(name string) bool { return !told[name] }); i >= 0 {
		t.Errorf("it says nothing about %s", names[100+i])
	}
}

// The network goes away between the request to delete a file and the end of that. The server does not notice it, so the file
// is there until it does, and nobody can put it back. A question must not say that this is over, but it must not wait for
// ever either: another program can have the file open.
func TestEraseAsksUntilTheServerHasGivenUpOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": ""})
	at := "shares/data/" + smbTrash
	s.write(t, at+"/file", "x")
	notices, isOpen := make(chan struct{}), atomic.Bool{}
	notice := sync.OnceFunc(func() { close(notices) })
	defer notice()
	x := &smbProxy{
		request: func(p smbPacket) bool {
			if p.deletes() == onShare("file") {
				isOpen.Store(true)
			}
			return true
		},
		last:    func(p smbPacket) bool { return p.isDeletion() && isOpen.Swap(false) },
		notices: notices,
	}
	to, r := s.connection(t, "data", x.listen(t, s.address)), smbEnds{}
	s.files.started = time.Now().Add(-time.Hour)
	s.erase(t, t.Context(), to, &r, queue.Erase{Things: things("file")})
	if wire.CodeOf(r.err) != wire.CodeRemoteUnreachable {
		t.Fatalf("the connection has not ended: %v, %v", r.err, r.ends)
	}
	for _, chosen := range [][]queue.Erased{things("file"), nil} { // without things, it is about all of them
		if s.erase(t, t.Context(), to, &r, queue.Erase{Things: chosen, Ask: true}); !errors.Is(r.err, queue.ErrAtWork) || len(r.ends) > 0 {
			t.Fatalf("a question about %d things: %v, %v", len(chosen), r.err, r.ends)
		}
	}
	last := s.files.reserved(to.id, smbTrash)
	s.erase(t, t.Context(), to, &r, queue.Erase{Things: things("file")})
	r.want(t, map[string]string{"file": "in_use"})
	begin := last.unanswered
	last.unanswered = begin.Add(-goesOnFor)
	s.erase(t, t.Context(), to, &r, queue.Erase{Things: things("file"), Ask: true})
	r.want(t, map[string]string{})
	last.unanswered = begin
	notice()
	eventually(t, "the server has deleted it", func() bool { return !s.has(at + "/file") })
	s.erase(t, t.Context(), to, &r, queue.Erase{Things: things("file"), Ask: true})
	r.want(t, map[string]string{"file": "gone"})
}
