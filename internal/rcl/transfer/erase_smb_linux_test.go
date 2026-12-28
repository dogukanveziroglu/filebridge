package transfer

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/cloudsoda/go-smb2"
)

// eraseSMB is a Samba server for one test, with its files below the folder of the test. Nothing else can be
// deleted.
type eraseSMB struct {
	*smbServer
	base  string
	files *Files
}

// Samba allows links out of a share only with these settings.
const allowWideLinks = "smb3 unix extensions = no\nunix extensions = no\nallow insecure wide links = yes"

// linkShares are the ways in which Samba treats links. In the last one, its own request to delete a folder
// deletes what is hidden in it, and follows a hidden link.
var linkShares = map[string]string{
	"usual": "", "nofollow": "follow symlinks = no", "wide": "wide links = yes",
	"vetodel": "wide links = yes\nveto files = /secret*/\ndelete veto files = yes",
}

func startEraseSMB(t testing.TB, shares map[string]string, before ...string) *eraseSMB {
	t.Helper()
	base := t.TempDir()
	s, err := runSMB(base, allowWideLinks, shares, before...)
	if errors.Is(err, exec.ErrNotFound) {
		t.Skip("there is no SMB server")
	} else if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.close)
	return &eraseSMB{s, base, New(runtime)}
}

// asOld returns the address of something that makes Samba behave as 4.20 and 4.21 do: they never look whether
// somebody asks for a link itself, and always take what it leads to. The time of the last change of any kind
// is that of the content. before sees each request first.
func (s *eraseSMB) asOld(t testing.TB, before ...func(p smbPacket)) string {
	return (&smbProxy{
		request: func(p smbPacket) bool {
			for _, look := range before {
				look(p)
			}
			if p.asksForLink() {
				options := p[4+64+40:]
				binary.LittleEndian.PutUint32(options, binary.LittleEndian.Uint32(options)&^smbOpenLink)
			}
			return true
		},
		answer: func(p smbPacket) <-chan struct{} {
			if p.command() == smbCreate && p.status() == 0 {
				copy(p[4+64+32:4+64+40], p[4+64+24:])
			}
			return nil
		},
	}).listen(t, s.address)
}

// showsLinks reports whether this version of Samba shows a link to somebody who asks for it, as all do since
// 4.22. asOld needs one of these. An older one deletes a link itself, and says that it is what it leads to.
func (s *eraseSMB) showsLinks(t testing.TB, share string) bool {
	t.Helper()
	s.link(t, "shares/"+share+"/a-link", "nothing")
	info, err := s.open(t, share).Lstat("a-link")
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

const (
	smbOperation = "2026-12-23_140322_k3v9qx2m7abc"
	smbTrash     = "folder/.filebridge-trash/" + smbOperation
)

// write makes a file and the folders above it, for paths below the folder of the test.
func (s *eraseSMB) write(t testing.TB, path, content string) {
	t.Helper()
	path = filepath.Join(s.base, path)
	err := os.MkdirAll(filepath.Dir(path), 0o755)
	if err == nil {
		err = os.WriteFile(path, []byte(content), 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func (s *eraseSMB) folder(t testing.TB, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(s.base, path), 0o755); err != nil {
		t.Fatal(err)
	}
}

func (s *eraseSMB) link(t testing.TB, path, to string) {
	t.Helper()
	path = filepath.Join(s.base, path)
	err := os.MkdirAll(filepath.Dir(path), 0o755)
	if err == nil {
		err = os.Symlink(to, path)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func (s *eraseSMB) has(path string) bool {
	_, err := os.Lstat(filepath.Join(s.base, path))
	return err == nil
}

// state is everything below some folders: the content, and what tells whether anybody has touched it.
func (s *eraseSMB) state(t testing.TB, paths ...string) map[string]string {
	t.Helper()
	all := map[string]string{}
	for _, path := range paths {
		err := filepath.WalkDir(filepath.Join(s.base, path), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			stat, content := info.Sys().(*syscall.Stat_t), ""
			if info.Mode().IsRegular() {
				text, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				content = string(text)
			}
			all[strings.TrimPrefix(path, s.base+"/")] = fmt.Sprint(info.Mode(), stat.Ino, stat.Size, stat.Mtim, stat.Ctim, content)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return all
}

func wantUntouched(t testing.TB, before, after map[string]string) {
	t.Helper()
	for path, state := range before {
		if after[path] != state {
			t.Errorf("%s was %s, and is %q", path, state, after[path])
		}
	}
	for path := range after {
		if before[path] == "" {
			t.Errorf("%s was not there", path)
		}
	}
}

// connection is a share as an account of the engine sees it.
func (s *eraseSMB) connection(t testing.TB, share, address string) *target {
	t.Helper()
	return onDisk(t, connect(t, "smb", share, smbOptions(address)), filepath.Join(s.shares, share))
}

// open is a share past the engine.
func (s *eraseSMB) open(t testing.TB, share string) *smb2.Share {
	t.Helper()
	session, err := smbSession(s.address)
	if err != nil {
		t.Fatal(err)
	}
	mounted, err := session.Mount(share)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mounted.Umount(); _ = session.Logoff() })
	return mounted
}

// smbEnds is what a call of Erase has reported.
type smbEnds struct {
	gone   int64
	ends   map[string]string // for each thing: "gone", or the code of the error, with a star if a part is gone
	texts  map[string]string
	errs   map[string]error
	err    error
	ending func(name string)
	links  map[string]string // what the call has told of each, by the name of the thing and the path from it
	onLink func() error
}

func (e *smbEnds) want(t testing.TB, ends map[string]string) {
	t.Helper()
	if e.err != nil {
		t.Error("Erase:", e.err)
	}
	if !maps.Equal(e.ends, ends) {
		t.Errorf("ended: %v, want %v; %v", e.ends, ends, e.texts)
	}
}

// erase deletes things in the trash of a connection. It refuses to do that anywhere but below the folder of
// the test.
func (s *eraseSMB) erase(t testing.TB, ctx context.Context, to *target, r *smbEnds, e queue.Erase) {
	t.Helper()
	if e.Folder.Path == "" {
		e.Folder.Path = smbTrash
	}
	if e.Operation == "" {
		e.Operation = smbOperation
	}
	e.Folder.Connection = to.id
	real, err := filepath.EvalSymlinks(to.root)
	if err != nil || !strings.HasPrefix(real, s.base+"/") || !strings.HasPrefix(s.base, os.TempDir()+"/") {
		t.Fatalf("%s is not below the folder of the test: %v", to.root, err)
	}
	folder, ended := filepath.Join(to.root, filepath.FromSlash(e.Folder.Path)), map[string]error{}
	before := inFolder(folder)
	r.gone, r.ends, r.texts, r.errs, r.links = 0, map[string]string{}, map[string]string{}, ended, map[string]string{}
	r.err = s.files.Erase(ctx, e, queue.Erasing{
		Gone: func(things int64) {
			if things < r.gone {
				t.Errorf("%d are gone after %d", things, r.gone)
			}
			r.gone = things
		},
		Ended: func(name string, isPartly bool, err error) {
			if r.ends[name] != "" {
				t.Errorf("%s has ended twice", name)
			}
			ended[name] = err
			r.ends[name] = "gone"
			if err != nil {
				r.ends[name], r.texts[name] = string(wire.CodeOf(err)), err.Error()
			}
			if isPartly {
				r.ends[name] += "*"
			}
			if r.ending != nil {
				r.ending(name)
			}
		},
		Link: func(name, path string) error {
			if r.links[name+":"+path] += "told"; r.onLink != nil {
				return r.onLink()
			}
			return nil
		},
	})
	takeUntouched(t, folder, before, ended, r.err)
	for name := range r.ends {
		if _, isSaid := ended[name]; !isSaid {
			delete(r.ends, name)
		}
	}
}

// things describes things in the trash by their names alone, or as the disk has them.
func things(names ...string) []queue.Erased {
	all := make([]queue.Erased, len(names))
	for i, name := range names {
		all[i] = queue.Erased{ID: "e-" + name, Name: name}
	}
	return all
}

// plantLinks makes every kind of link in a folder of a share, and what they lead to.
func (s *eraseSMB) plantLinks(t testing.TB, share, in string) {
	t.Helper()
	at := "shares/" + share + "/"
	s.write(t, at+"real/full/a.txt", "a")
	s.write(t, at+"real/file.txt", "file")
	s.write(t, at+"real/read-only.txt", "r")
	s.write(t, "outside/"+share+"/full/a.txt", "o")
	s.write(t, "outside/"+share+"/file.txt", "outside")
	s.folder(t, at+"real/empty")
	s.folder(t, "outside/"+share+"/empty")
	up := strings.Repeat("../", strings.Count(in, "/")+1)
	for name, to := range map[string]string{
		"l-full": up + "real/full", "l-empty": up + "real/empty", "l-file": up + "real/file.txt", "l-read-only": up + "real/read-only.txt",
		"l-absolute": filepath.Join(s.shares, share, "real/full"), "l-self": ".", "l-up": "..",
		"o-full": s.base + "/outside/" + share + "/full", "o-empty": s.base + "/outside/" + share + "/empty",
		"o-file": s.base + "/outside/" + share + "/file.txt", "dead": "nothing", "dead-outside": up + "real/nothing", "loop": "loop",
	} {
		s.link(t, at+in+"/"+name, to)
	}
}

// Everything goes but what the server does not show, or would delete somewhere else. Nothing but what was
// chosen is touched.
func TestEraseOnSMB(t *testing.T) {
	t.Parallel()
	shares := maps.Clone(linkShares)
	shares["old"], shares["old-wide"] = "", "wide links = yes"
	s := startEraseSMB(t, shares)
	left := func(some ...[]string) []string { return slices.Sorted(slices.Values(slices.Concat(some...))) }
	hidden := []string{"dead", "dead-outside", "loop"} // no version shows these in a list
	outside := []string{"o-empty", "o-file", "o-full"} // nor these, if links may not leave the share
	inside := []string{"l-absolute", "l-empty", "l-file", "l-full", "l-read-only", "l-self", "l-up"}
	old := left(hidden, outside)
	if s.showsLinks(t, "old") {
		old = left(hidden, outside, inside)
	}
	for share, left := range map[string][]string{
		"usual": left(hidden, outside), "nofollow": left(hidden, outside, inside), "wide": hidden, "vetodel": hidden,
		"old": old, "old-wide": hidden,
	} {
		t.Run(share, func(t *testing.T) {
			address, root := s.address, "shares/"+share+"/"
			if strings.HasPrefix(share, "old") {
				address = s.asOld(t)
			}
			s.plantLinks(t, share, smbTrash+"/links/below")
			for i := range 40 {
				s.write(t, root+smbTrash+fmt.Sprintf("/plain/a%d/b/%d.txt", i%7, i), "x")
			}
			s.write(t, root+smbTrash+"/plain/read-only.txt", "x")
			s.write(t, root+smbTrash+"/plain/.hidden", "x")
			s.folder(t, root+smbTrash+"/plain/empty/empty")
			s.write(t, root+smbTrash+"/file", "x")
			s.write(t, root+smbTrash+"/read-only", "x")
			s.write(t, root+smbTrash+"/other/x", "stays")
			s.write(t, root+smbTrash+"/other-file", "stays")
			if share == "vetodel" {
				s.link(t, root+smbTrash+"/cellar/secret-link", "../../../../real")
			}
			// These are attributes of the server, which the disk does not show as a mode.
			past := s.open(t, share)
			for _, path := range []string{"real/read-only.txt", smbTrash + "/plain/read-only.txt", smbTrash + "/read-only"} {
				if err := past.Chmod(path, 0o444); err != nil {
					t.Fatal(err)
				}
			}
			others := []string{"outside/" + share, root + "real", root + smbTrash + "/other", root + smbTrash + "/other-file"}
			before := s.state(t, others...)

			to, r := s.connection(t, share, address), smbEnds{}
			want := map[string]string{"plain": "gone", "file": "gone", "read-only": "gone", "links": "cannot_erase*"}
			if len(left) == len(hidden)+len(outside)+len(inside) {
				want["links"] = "cannot_erase"
			}
			chosen := things("plain", "file", "links", "read-only")
			if share == "vetodel" {
				want["cellar"], chosen = "cannot_erase", append(chosen, things("cellar")...)
			}
			s.erase(t, t.Context(), to, &r, queue.Erase{Things: chosen})
			r.want(t, want)
			wantUntouched(t, before, s.state(t, others...))
			var names []string
			entries, err := os.ReadDir(filepath.Join(to.root, smbTrash, "links/below"))
			for _, entry := range entries {
				names = append(names, entry.Name())
			}
			if err != nil || !slices.Equal(names, left) {
				t.Errorf("left are %v, want %v; %v", names, left, err)
			}
		})
	}
}

// Entries of the list can seem to be inside of a thing although the way to them leads through a link. What is
// behind that stays, so the caller hears of each link before anything is gone.
func TestEraseTellsOfLinksOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": ""})
	const at, trash = "shares/data/" + smbTrash, ".filebridge-trash/2026-12-24_100000_a"
	s.write(t, "shares/data/far/"+trash+"/x", "X")
	s.write(t, "shares/data/far/sub/"+trash+"/y", "Y")
	s.write(t, at+"/home/real/"+trash+"/z", "Z")
	s.write(t, at+"/home/a", "A")
	s.link(t, at+"/home/far", "../../../../far")
	s.link(t, at+"/home/real/far", "../../../../../far/sub")
	s.link(t, at+"/home/other", "../../../../far")
	s.link(t, at+"/link", "../../../far")
	chosen := things("home", "link")
	chosen[0].Holds = []string{"far/" + trash, "far/sub/" + trash, "gone/" + trash, "real/" + trash, "real/far/" + trash}
	chosen[1].Holds = []string{trash, "sub/" + trash}
	far, to := s.state(t, "shares/data/far"), s.connection(t, "data", s.address)
	isAllThere := func() {
		for _, path := range []string{"home/a", "home/far", "home/other", "home/real/far", "home/real/" + trash + "/z", "link"} {
			if !s.has(at + "/" + path) {
				t.Errorf("%s is gone, and the caller has not heard of all links yet", path)
			}
		}
	}
	if !s.showsLinks(t, "data") { // then a whole thing with such a link stays
		r := smbEnds{}
		s.erase(t, t.Context(), to, &r, queue.Erase{Things: chosen[:1]})
		r.want(t, map[string]string{"home": "cannot_erase"})
		isAllThere()
		return
	}

	full := errors.New("the disk with the list is full")
	r := smbEnds{onLink: func() error { return full }}
	if s.erase(t, t.Context(), to, &r, queue.Erase{Things: chosen}); !errors.Is(r.err, full) || len(r.ends) > 0 {
		t.Errorf("without the list: %v, %v", r.err, r.ends)
	}
	isAllThere()
	r.onLink = func() error { isAllThere(); return nil }
	s.erase(t, t.Context(), to, &r, queue.Erase{Things: chosen})
	wantUntouched(t, far, s.state(t, "shares/data/far"))
	r.want(t, map[string]string{"home": "gone", "link": "gone"})
	if want := map[string]string{"home:far": "told", "home:real/far": "told", "link:": "told"}; !maps.Equal(r.links, want) {
		t.Errorf("links: %v, want %v", r.links, want)
	}
	s.wantIn(t, at)
}

// wantIn fails unless a folder of the disk has exactly these names in it.
func (s *eraseSMB) wantIn(t testing.TB, path string, names ...string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(s.base, path))
	if err != nil {
		t.Error(err)
	}
	var found []string
	for _, entry := range entries {
		found = append(found, entry.Name())
	}
	slices.Sort(names)
	if !slices.Equal(found, names) {
		t.Errorf("%s has %q in it, want %q", path, found, names)
	}
}

// A link to another part of the same folder, as in node_modules or a virtual environment, is not in any list
// after that part has gone.
func TestEraseLinksInAFolderOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, linkShares)
	for _, share := range []string{"usual", "wide"} {
		at := "shares/" + share + "/" + smbTrash
		for i := range 20 {
			s.write(t, fmt.Sprintf("%s/thing/package%d/cli.js", at, i), "x")
			s.write(t, fmt.Sprintf("%s/thing/package%d/lib/x.js", at, i), "x")
			for path, to := range map[string]string{
				".bin/cli%d": "../package%d/cli.js", ".lib/lib%d": "../package%d/lib", "z/lib%d": "../package%d/lib",
				"package%d/a": "cli.js", "package%d/z": "cli.js", "package%d/up": "..", "package%d/lib/up": "../cli.js",
			} {
				if strings.Contains(to, "%") {
					to = fmt.Sprintf(to, i)
				}
				s.link(t, at+"/thing/"+fmt.Sprintf(path, i), to)
			}
		}
		// The same between things.
		s.write(t, at+"/v2/x", "x")
		s.write(t, at+"/file", "x")
		s.link(t, at+"/current", "v2")
		s.link(t, at+"/same", "file")
		end, left := "cannot_erase", []string{"current", "file", "same", "v2"}
		if share == "usual" && s.showsLinks(t, share) {
			end, left = "gone", nil
		}
		var r smbEnds
		s.erase(t, t.Context(), s.connection(t, share, s.address), &r, queue.Erase{Things: things("thing", "file", "v2", "current", "same")})
		r.want(t, map[string]string{"thing": "gone", "file": end, "v2": end, "current": end, "same": end})
		s.wantIn(t, at, left...)
	}
}

// A disk that is mounted in a folder looks like a part of it. Nothing of the thing goes then.
func TestEraseWithADiskOnSMB(t *testing.T) {
	t.Parallel()
	inNamespace := []string{"unshare", "--map-current-user", "--mount", "--keep-caps"}
	if err := exec.Command(inNamespace[0], append(inNamespace[1:], "true")...).Run(); err != nil {
		t.Skip("this computer does not let a test mount anything:", err)
	}
	// The mounts vanish with the server. On the first disk is a file that nobody can see from here, and
	// the second one is a folder of the same disk. Nobody may read the third one, and the server does not show what
	// is on the fourth. The last one is a single file, which nobody notices before it shall be deleted. The links
	// come before and after the disk in the list.
	const script = `d=$1 beside=$2; shift 2
		mkdir -p "$d/a" && ln -s plain "$d/a/link" &&
		mkdir -p "$d/a/b/disk" "$d/a/same" "$d/a/plain" "$beside" && echo x >"$d/a/plain/x" && echo precious >"$beside/x" &&
		ln -s plain "$d/a/another" &&
		mount -t tmpfs none "$d/a/b/disk" && echo precious >"$d/a/b/disk/x" && echo precious >"$d/a/b/x" &&
		mkdir -p "$d/c/same" && mount --bind "$beside" "$d/c/same" &&
		mkdir -p "$d/closed/disk" "$d/hidden/disk" "$d/one" && echo x >"$d/closed/x" && echo x >"$d/hidden/x" &&
		mount -t tmpfs none "$d/closed/disk" && echo precious >"$d/closed/disk/x" && chmod 000 "$d/closed/disk" &&
		mount -t tmpfs none "$d/hidden/disk" && echo precious >"$d/hidden/disk/secret" &&
		touch "$d/one/file" && mount --bind "$beside/x" "$d/one/file" &&
		exec setpriv --bounding-set=-all --inh-caps=-all --ambient-caps=-all "$@"`
	base := t.TempDir()
	at, beside := filepath.Join(base, "shares/data", smbTrash), filepath.Join(base, "beside")
	server, err := runSMB(base, allowWideLinks, map[string]string{"data": "veto files = /secret/\nwide links = yes"}, append(inNamespace, "sh", "-c", script, "sh", at, beside)...)
	if errors.Is(err, exec.ErrNotFound) {
		t.Skip("there is no SMB server")
	} else if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.close)
	s := &eraseSMB{server, base, New(runtime)}
	s.write(t, "shares/data/"+smbTrash+"/file", "x")
	paths := []string{"beside"}
	for _, thing := range []string{"a", "c", "closed", "hidden", "one"} {
		paths = append(paths, "shares/data/"+smbTrash+"/"+thing)
	}
	before := s.state(t, paths...)
	var r smbEnds
	s.erase(t, t.Context(), s.connection(t, "data", s.address), &r, queue.Erase{Things: things("a", "c", "closed", "hidden", "one", "file")})
	r.want(t, map[string]string{"a": "in_use", "c": "in_use", "closed": "in_use", "hidden": "in_use", "one": "remote_denied", "file": "gone"})
	for thing, place := range map[string]string{"a": `"a/b/disk"`, "closed": `"closed/disk"`, "one": "mounted"} {
		if !strings.Contains(r.texts[thing], place) {
			t.Errorf("the reason does not name the place: %s", r.texts[thing])
		}
	}
	for path := range s.state(t, paths...) {
		if before[path] == "" {
			t.Errorf("%s was not there", path)
		}
		delete(before, path)
	}
	if len(before) > 0 {
		t.Errorf("gone are %v", before)
	}
	past := s.open(t, "data")
	if content, err := past.ReadFile(strings.ReplaceAll(smbTrash, "/", `\`) + `\a\b\disk\x`); err != nil || string(content) != "precious\n" {
		t.Errorf("on the disk is %q, %v", content, err)
	}
}

// The connection ends again and again, before and after a request that nobody hears of any more.
func TestEraseAfterLostConnectionsOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"wide": "wide links = yes", "usual": ""})
	for _, share := range []string{"wide", "usual"} {
		t.Run(share, func(t *testing.T) {
			root := "shares/" + share + "/"
			for i := range 100 {
				s.write(t, root+smbTrash+fmt.Sprintf("/thing/d%d/e%d/%d", i%3, i%6, i), "x")
			}
			s.write(t, root+"real/x", "precious")
			for i := range 6 {
				s.link(t, root+smbTrash+fmt.Sprintf("/thing/d%d/e%d/link", i%3, i), "../../../../../../real")
			}
			s.write(t, root+smbTrash+"/file", "x")
			before := s.state(t, root+"real")
			var left atomic.Int64
			x := &smbProxy{
				request: func(smbPacket) bool { return left.Add(-1) >= 0 || left.Load()%2 != 0 },
				last:    func(smbPacket) bool { return left.Load() <= 0 },
			}
			to := s.connection(t, share, x.listen(t, s.address))
			r, isGone := smbEnds{}, map[string]bool{}
			for run := int64(1); ; run++ {
				if run > 200 {
					t.Fatalf("it does not come to an end: %v, %v", r.err, r.ends)
				}
				left.Store(37 * run)
				s.erase(t, t.Context(), to, &r, queue.Erase{Things: things("thing", "file")})
				for name, end := range r.ends {
					// The server can still have open what the last connection had.
					if end != "gone" && strings.TrimSuffix(end, "*") != "in_use" {
						t.Errorf("%s: %s, %s", name, end, r.texts[name])
					}
					isGone[name] = isGone[name] || end == "gone"
				}
				if r.err == nil && len(isGone) == 2 && isGone["thing"] && isGone["file"] {
					t.Logf("after %d connections", run)
					break
				}
				if r.err != nil && wire.CodeOf(r.err) != wire.CodeRemoteUnreachable {
					t.Fatal(r.err)
				}
			}
			// The process of a connection that has ended can have had files of ours open until now.
			eventually(t, "our own files are gone", func() bool {
				left.Store(1000)
				s.erase(t, t.Context(), to, &r, queue.Erase{})
				entries, err := os.ReadDir(filepath.Join(to.root, smbTrash))
				return err == nil && len(entries) == 0
			})
			wantUntouched(t, before, s.state(t, root+"real"))
		})
	}
}

// After the end of its context, a call deletes nothing more. The next one goes on.
func TestEraseIsCancelledOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": ""})
	at := "shares/data/" + smbTrash
	for i := range 1000 {
		s.write(t, at+fmt.Sprintf("/thing/%d/%d", i%10, i), "x")
	}
	s.write(t, at+"/file", "x")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var deleted atomic.Int64
	x := &smbProxy{request: func(p smbPacket) bool {
		if p.isDeletion() && deleted.Add(1) == 100 {
			cancel()
		}
		return true
	}}
	to := s.connection(t, "data", x.listen(t, s.address))
	var r smbEnds
	chosen := things("thing", "file")
	s.erase(t, ctx, to, &r, queue.Erase{Things: chosen})
	if r.err == nil || r.ends["thing"] != "" {
		t.Errorf("%v, %v", r.err, r.ends)
	}
	s.erase(t, t.Context(), to, &r, queue.Erase{Things: chosen, Ask: true})
	r.want(t, map[string]string{"file": "gone"})
	before := s.state(t, at)
	if number := len(before); number < 500 || number > 1000 {
		t.Errorf("%d files and folders are left", number)
	}
	s.erase(t, t.Context(), to, &r, queue.Erase{Things: chosen, Ask: true})
	r.want(t, map[string]string{"file": "gone"})
	if len(s.state(t, at)) != len(before) {
		t.Error("a question has deleted something")
	}
	s.erase(t, t.Context(), to, &r, queue.Erase{Things: chosen})
	r.want(t, map[string]string{"thing": "gone", "file": "gone"})
	s.wantIn(t, at)
}

// What another program has open stays, and the rest goes. Since 4.22, the engine knows it before it deletes
// anything, and then the whole thing stays.
func TestEraseWhatIsOpenOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": ""})
	at := "shares/data/" + smbTrash
	s.write(t, at+"/thing/open", "x")
	s.write(t, at+"/thing/closed", "x")
	s.write(t, at+"/thing/folder/x", "x")
	s.write(t, at+"/file", "x")
	s.write(t, at+"/other", "x")
	var open []*smb2.File
	for _, path := range []string{"thing/open", "thing/folder", "file"} {
		file, err := s.open(t, "data").Open(onShare(path))
		if err != nil {
			t.Fatal(err)
		}
		open = append(open, file)
	}
	to, r := s.connection(t, "data", s.address), smbEnds{}
	s.erase(t, t.Context(), to, &r, queue.Erase{Things: things("thing", "file", "other")})
	want, left := map[string]string{"thing": "in_use*", "file": "in_use", "other": "gone"}, []string{"folder", "open"}
	if s.showsLinks(t, "data") {
		want["thing"], left = "in_use", []string{"closed", "folder", "open"}
		if !s.isRecent(t, "data") { // nobody can tell whether it is a link
			want["thing"], want["file"] = "cannot_erase", "cannot_erase"
		}
	}
	r.want(t, want)
	s.wantIn(t, at+"/thing", left...)
	s.wantIn(t, at+"/thing/folder", "x")
	for _, file := range open {
		_ = file.Close()
	}
	s.erase(t, t.Context(), to, &r, queue.Erase{Things: things("thing", "file")})
	r.want(t, map[string]string{"thing": "gone", "file": "gone"})
}

// While another program has a folder open, the server gives the answer that otherwise proves that a name does
// not lead out of it. Samba 4.20 would delete what the link leads to.
func TestEraseALinkInAnOpenFolderOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": ""})
	at := "shares/data/" + smbTrash
	s.write(t, at+"/thing/below/x", "x")
	s.link(t, at+"/thing/below/link", "../../../../../real/x")
	s.write(t, "shares/data/real/x", "precious")
	before, other, path := s.state(t, "shares/data/real"), s.open(t, "data"), strings.ReplaceAll(smbTrash+"/thing/below", "/", `\`)
	var once sync.Once
	var folder *smb2.File
	to := s.connection(t, "data", s.asOld(t, func(p smbPacket) {
		if p.deletes() == path { // the question about the names in it
			once.Do(func() {
				var err error
				if folder, err = other.Open(path); err != nil {
					t.Error(err)
				}
			})
		}
	}))
	var r smbEnds
	s.erase(t, t.Context(), to, &r, queue.Erase{Things: things("thing")})
	r.want(t, map[string]string{"thing": "in_use"})
	s.wantIn(t, at+"/thing/below", "link", "x")
	wantUntouched(t, before, s.state(t, "shares/data/real"))
	_ = folder.Close()

	want, left := "gone", []string(nil)
	if s.showsLinks(t, "data") { // then all of it stays
		want, left = "cannot_erase", []string{"thing"}
	}
	s.erase(t, t.Context(), to, &r, queue.Erase{Things: things("thing")})
	r.want(t, map[string]string{"thing": want})
	s.wantIn(t, at, left...)
	wantUntouched(t, before, s.state(t, "shares/data/real"))
}

// Somebody puts a link in the place of a folder after the walk has looked at it. What it leads to has files of
// the same names.
func TestEraseAFolderThatBecomesALinkOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"usual": "", "wide": "wide links = yes"})
	for _, share := range []string{"usual", "wide"} {
		at := "shares/" + share + "/"
		for _, folder := range []string{smbTrash + "/thing/a", smbTrash + "/thing/b", "real"} {
			s.write(t, at+folder+"/x", "precious")
		}
		before, path := s.state(t, at+"real"), strings.ReplaceAll(smbTrash+"/thing/", "/", `\`)
		var once sync.Once
		x := &smbProxy{request: func(p smbPacket) bool {
			folder, isInside := strings.CutPrefix(p.deletes(), path)
			if other := map[string]string{`a\x`: "b", `b\x`: "a"}[folder]; isInside && other != "" {
				once.Do(func() {
					was := filepath.Join(s.shares, share, smbTrash, "thing", other)
					if err := errors.Join(os.Rename(was, filepath.Join(s.base, share+"-was")), os.Symlink("../../../../real", was)); err != nil {
						t.Error(err)
					}
				})
			}
			return true
		}}
		var r smbEnds
		s.erase(t, t.Context(), s.connection(t, share, x.listen(t, s.address)), &r, queue.Erase{Things: things("thing")})
		r.want(t, map[string]string{"thing": "changed*"})
		wantUntouched(t, before, s.state(t, at+"real"))
	}
}

// Somebody exchanges a file with the attribute "read-only" for a link after the walk has looked at it, or even when our
// file is there already that shall take its place. It would replace what the link leads to.
func TestEraseAFileThatBecomesALinkOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": ""})
	at := "shares/data/" + smbTrash
	s.write(t, "shares/data/real/x", "precious")
	before := s.state(t, "shares/data/real")
	for _, isLate := range []bool{false, true} {
		s.write(t, at+"/thing/file", "x")
		if err := s.open(t, "data").Chmod(onShare("thing/file"), 0o444); err != nil {
			t.Fatal(err)
		}
		exchange := sync.OnceFunc(func() {
			was := filepath.Join(s.base, at, "thing/file")
			if err := errors.Join(os.Remove(was), os.Symlink("../../../../real/x", was)); err != nil {
				t.Error(err)
			}
		})
		var asked atomic.Int64
		x := &smbProxy{request: func(p smbPacket) bool {
			if p.newName() == onShare("thing") {
				asked.Add(1)
			}
			if asked.Load() == 3 && (!isLate || p.makes()) { // where it leads to, what it is, and what it is by now
				exchange()
			}
			return true
		}}
		var r smbEnds
		s.erase(t, t.Context(), s.connection(t, "data", x.listen(t, s.address)), &r, queue.Erase{Things: things("thing")})
		r.want(t, map[string]string{"thing": "gone"})
		wantUntouched(t, before, s.state(t, "shares/data/real"))
	}
}

// Somebody looks at something in the moment of its deletion. The server says yes, but it stays until that has
// ended, mostly at once. A link is in no list any more if what it leads to goes meanwhile.
func TestEraseLaterOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": ""})
	at := "shares/data/" + smbTrash
	s.write(t, at+"/file", "x")
	s.write(t, at+"/short", "x")
	s.write(t, "shares/data/real/x", "x")
	s.link(t, at+"/link", "../../../real/x")
	for name, onDisk := range map[string]string{"file": "file", "short": "short", "link": "link", "moved": "fb-" + smbOperation + "-e-moved-abcdefghij"} {
		if name == "link" && !s.showsLinks(t, "data") {
			continue // looking at the link would be looking at the file
		} else if name == "moved" { // an earlier call has begun with it
			s.write(t, at+"/"+onDisk, "x")
		}
		path := onShare(onDisk)
		isDone, hasLooked := make(chan struct{}), make(chan struct{})
		other := &eraseSMB{smbServer: &smbServer{address: (&smbProxy{request: func(p smbPacket) bool {
			if p.command() == smbClose {
				close(hasLooked)
				<-isDone
			}
			return true
		}}).listen(t, s.address)}}
		share := other.open(t, "data")
		var once sync.Once
		var pending atomic.Int64
		x := &smbProxy{
			request: func(p smbPacket) bool {
				if p.deletes() == path {
					once.Do(func() {
						go func() { _, _ = share.Lstat(path) }()
						<-hasLooked
						if name == "link" {
							if err := os.Remove(filepath.Join(s.base, "shares/data/real/x")); err != nil {
								t.Error(err)
							}
						}
					})
				}
				return true
			},
			answer: func(p smbPacket) <-chan struct{} {
				if name == "short" && p.command() == smbCreate && p.status() == smbDeletePending && pending.Add(1) == 1 {
					close(isDone)
				}
				return nil
			},
		}
		to, r := s.connection(t, "data", x.listen(t, s.address)), smbEnds{}
		s.erase(t, t.Context(), to, &r, queue.Erase{Things: things(name)})
		if name == "short" {
			r.want(t, map[string]string{name: "gone"})
			continue
		}
		r.want(t, map[string]string{name: "in_use*"})
		close(isDone)
		eventually(t, "it goes when nobody looks at it any more", func() bool { return !s.has(at + "/" + onDisk) })
		s.erase(t, t.Context(), to, &r, queue.Erase{Things: things(name)})
		r.want(t, map[string]string{name: "gone"})
	}
}

// The library tries again without the attribute "read-only" when the server refuses a deletion, and changes
// what a link leads to.
func TestEraseWhatTheServerRefusesOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": ""})
	at := "shares/data/" + smbTrash
	s.write(t, "shares/data/real/x", "precious")
	s.link(t, at+"/thing/link", "../../../../real/x")
	s.write(t, at+"/thing/file", "x")
	if err := s.open(t, "data").Chmod(`real\x`, 0o444); err != nil {
		t.Fatal(err)
	}
	before := s.state(t, "shares/data/real")
	var mu sync.Mutex
	refused := map[uint64]bool{}
	x := &smbProxy{
		request: func(p smbPacket) bool {
			if p.isDeletion() {
				mu.Lock()
				defer mu.Unlock()
				refused[p.message()] = true
				p.deny()
			}
			return true
		},
		answer: func(p smbPacket) <-chan struct{} {
			mu.Lock()
			defer mu.Unlock()
			if refused[p.message()] {
				binary.LittleEndian.PutUint32(p[4+8:], uint32(smbDenied))
			}
			return nil
		},
	}
	var r smbEnds
	s.erase(t, t.Context(), s.connection(t, "data", x.listen(t, s.address)), &r, queue.Erase{Things: things("thing")})
	r.want(t, map[string]string{"thing": "remote_denied"})
	wantUntouched(t, before, s.state(t, "shares/data/real"))
}

// A list that breaks off says nothing about what is not in it.
func TestEraseWithoutACompleteListOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": ""})
	at := "shares/data/" + smbTrash
	for i := range 2500 { // too many for one answer
		s.write(t, fmt.Sprintf("%s/thing/a file with a name that is not short, and with a number, %d", at, i), "x")
	}
	s.write(t, at+"/file", "x")
	var number, broken atomic.Int64
	x := &smbProxy{answer: func(p smbPacket) <-chan struct{} {
		if p.command() == smbList && number.Add(1) == broken.Load() {
			binary.LittleEndian.PutUint32(p[4+8:], uint32(smbDenied))
		}
		return nil
	}}
	to, before := s.connection(t, "data", x.listen(t, s.address)), len(s.state(t, at))
	for _, c := range []struct {
		broken int64
		ends   map[string]string
		code   wire.Code
	}{
		{1, map[string]string{}, wire.CodeRemoteDenied},                                     // of the things
		{4, map[string]string{"thing": "remote_denied", "file": "gone"}, wire.CodeInternal}, // of what is in one
	} {
		number.Store(0)
		broken.Store(c.broken)
		var r smbEnds
		s.erase(t, t.Context(), to, &r, queue.Erase{Things: things("thing", "file")})
		if c.code != wire.CodeOf(r.err) || !maps.Equal(r.ends, c.ends) {
			t.Errorf("without answer %d: %v, %v, %v", c.broken, r.err, r.ends, r.texts)
		}
	}
	if after := len(s.state(t, at)); after != before-1 {
		t.Errorf("of %d files and folders %d are left", before, after)
	}
}

// Samba 4.20 also deletes the thing to which a link beside it leads, and nobody can tell which of the two is the
// link. So both stay, also if both were chosen.
func TestEraseALinkToAnotherThingOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": ""})
	at := "shares/data/" + smbTrash
	s.write(t, at+"/v2/x", "x")
	s.link(t, at+"/current", "v2")
	s.write(t, at+"/file", "x")
	s.link(t, at+"/same", "file")
	before := s.state(t, at+"/v2", at+"/file")
	var r smbEnds
	s.erase(t, t.Context(), s.connection(t, "data", s.asOld(t)), &r, queue.Erase{Things: things("current", "same")})
	r.want(t, map[string]string{"current": "cannot_erase", "same": "cannot_erase"})
	wantUntouched(t, before, s.state(t, at+"/v2", at+"/file"))
	s.erase(t, t.Context(), s.connection(t, "data", s.asOld(t)), &r, queue.Erase{Things: things("v2", "current", "file", "same")})
	r.want(t, map[string]string{"v2": "cannot_erase", "current": "cannot_erase", "file": "cannot_erase", "same": "cannot_erase"})
	for name, err := range r.errs { // when one of the two is back, the other one can go
		if !errors.As(err, new(queue.AfterAChange)) {
			t.Errorf("%s: nobody offers another try: %v", name, err)
		}
	}
	wantUntouched(t, before, s.state(t, at+"/v2", at+"/file"))
	s.wantIn(t, at, "current", "file", "same", "v2")
	if !s.showsLinks(t, "data") {
		return
	}
	// A server that shows links deletes only the thing that was chosen.
	s.erase(t, t.Context(), s.connection(t, "data", s.address), &r, queue.Erase{Things: things("v2", "same")})
	r.want(t, map[string]string{"v2": "gone", "same": "gone"})
	s.wantIn(t, at, "current", "file")
}

// A link that leads nowhere is in no list, and some servers do not know it at all. Samba could take another one
// for it, so it stays. But nobody may say that it is gone.
func TestEraseDeadLinksOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"usual": "", "wide": "wide links = yes", "old": ""})
	links := map[string]string{"dead": "nothing", "dead-outside": "../../../real/nothing", "far": s.base + "/nothing", "self": "self", "one": "two", "two": "one"}
	names := slices.Collect(maps.Keys(links))
	for _, share := range []string{"usual", "wide", "old"} {
		root, address := "shares/"+share+"/", s.address
		if share == "old" {
			address = s.asOld(t)
		}
		s.folder(t, root+"real")
		want := map[string]string{"none": "gone"}
		for name, to := range links {
			s.link(t, root+smbTrash+"/"+name, to)
			want[name] = "cannot_erase"
		}
		s.write(t, root+smbTrash+"/other", "x")
		to, r := s.connection(t, share, address), smbEnds{}
		s.erase(t, t.Context(), to, &r, queue.Erase{Things: things(slices.Concat(names, []string{"none"})...), Ask: true})
		r.want(t, map[string]string{"none": "gone"})
		s.erase(t, t.Context(), to, &r, queue.Erase{Things: things(slices.Concat(names, []string{"none"})...)})
		r.want(t, want)
		s.wantIn(t, root+smbTrash, slices.Concat(names, []string{"other"})...)
		s.wantIn(t, root+"real")
	}
}

// Samba can also be set up not to show what an account cannot read.
func TestEraseWhatTheServerKeepsQuietAboutOnSMB(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("no folder is closed for root")
	}
	s := startEraseSMB(t, map[string]string{"data": "hide unreadable = yes"})
	at := "shares/data/" + smbTrash
	s.write(t, at+"/closed/x", "x")
	path := filepath.Join(s.base, at, "closed")
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o755) })
	var r smbEnds
	s.erase(t, t.Context(), s.connection(t, "data", s.address), &r, queue.Erase{Things: things("closed")})
	r.want(t, map[string]string{"closed": "cannot_erase"})
	if !strings.Contains(r.texts["closed"], "in its list") {
		t.Errorf("the reason is %s", r.texts["closed"])
	}
	s.wantIn(t, at, "closed")
}

// A program that only reads a folder lets go of it after a moment. The screens read the folder in which the
// trash is, and TrashFolder looks at the trash.
func TestEraseWaitsForAReaderOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": ""})
	path := strings.ReplaceAll(smbTrash, "/", `\`)
	for _, folder := range []string{"folder", `folder\.filebridge-trash`, path} {
		s.write(t, "shares/data/"+smbTrash+"/thing/x", "x")
		file, err := s.open(t, "data").Open(folder)
		if err != nil {
			t.Fatal(err)
		}
		var refused atomic.Int64
		x := &smbProxy{answer: func(p smbPacket) <-chan struct{} {
			isRefused := p.command() == smbCreate && p.status() == smbSharingViolation || p.command() == smbSetInfo && p.status() == uint32(smbDenied)
			if isRefused && refused.Add(1) == 3 {
				_ = file.Close()
			}
			return nil
		}}
		var r smbEnds
		s.erase(t, t.Context(), s.connection(t, "data", x.listen(t, s.address)), &r, queue.Erase{Things: things("thing")})
		r.want(t, map[string]string{"thing": "gone"})
		if refused.Load() < 3 && folder != "folder" {
			t.Errorf("nobody had to wait for the reader of %s", folder)
		}
		_ = file.Close()
	}
	// If it does not let go, that is the reason, and nothing has happened.
	s.write(t, "shares/data/"+smbTrash+"/thing/x", "x")
	for _, folder := range []string{`folder\.filebridge-trash`, path} {
		file, err := s.open(t, "data").Open(folder)
		if err != nil {
			t.Fatal(err)
		}
		var r smbEnds
		s.erase(t, t.Context(), s.connection(t, "data", s.address), &r, queue.Erase{Things: things("thing")})
		if wire.CodeOf(r.err) != wire.CodeInUse || len(r.ends) > 0 {
			t.Errorf("%s is open: %v, %v", folder, r.err, r.ends)
		}
		_ = file.Close()
	}
}

// To give a link another name, Samba opens what it leads to, if it does not show that it is a link. Somebody can look
// at that in this moment.
func TestEraseALinkToAFolderThatSomebodyReadsOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": "wide links = yes"})
	at, past := "shares/data/"+smbTrash, s.open(t, "data")
	s.write(t, "shares/data/real/x", "precious")
	before := s.state(t, "shares/data/real")
	for _, address := range []string{s.address, s.asXFS(t)} {
		s.link(t, at+"/link", "../../../real")
		var once sync.Once
		var folder *smb2.File
		var refused atomic.Int64
		x := &smbProxy{
			request: func(p smbPacket) bool {
				if p.deletes() == onShare("link") {
					once.Do(func() {
						var err error
						if folder, err = past.Open("real"); err != nil {
							t.Error(err)
						}
					})
				}
				return true
			},
			answer: func(p smbPacket) <-chan struct{} {
				if p.command() == smbCreate && p.status() == smbSharingViolation && refused.Add(1) == 2 {
					_ = folder.Close()
				}
				return nil
			},
		}
		var r smbEnds
		s.erase(t, t.Context(), s.connection(t, "data", x.listen(t, address)), &r, queue.Erase{Things: things("link")})
		r.want(t, map[string]string{"link": "gone"})
		if s.wantIn(t, at); refused.Load() < 2 {
			t.Error("nobody was in the way")
		}
	}
	wantUntouched(t, before, s.state(t, "shares/data/real"))
}

// Somebody begins to move the folder of the operation while the engine finds out what kind of server it is.
func TestEraseWhileTheFolderIsMovedOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": ""})
	if !s.isRecent(t, "data") {
		t.Skip("that is not in the way of older versions")
	}
	s.write(t, "shares/data/"+smbTrash+"/thing/x", "x")
	mover := &eraseSMB{smbServer: &smbServer{address: (&smbProxy{request: func(p smbPacket) bool {
		if p.command() == smbCreate {
			const deletes, sharesAll = 0x00010000, 7
			binary.LittleEndian.PutUint32(p[4+64+24:], deletes)
			binary.LittleEndian.PutUint32(p[4+64+32:], sharesAll)
		}
		return true
	}}).listen(t, s.address)}}
	share := mover.open(t, "data")
	var once sync.Once
	var folder *smb2.File
	x := &smbProxy{request: func(p smbPacket) bool {
		if p.isRename() {
			once.Do(func() {
				var err error
				if folder, err = share.Open(strings.ReplaceAll(smbTrash, "/", `\`)); err != nil {
					t.Error(err)
				}
			})
		}
		return true
	}}
	var r smbEnds
	s.erase(t, t.Context(), s.connection(t, "data", x.listen(t, s.address)), &r, queue.Erase{Things: things("thing")})
	if wire.CodeOf(r.err) != wire.CodeInUse || len(r.ends) > 0 {
		t.Errorf("%v, %v", r.err, r.ends)
	}
	_ = folder.Close()
	s.wantIn(t, "shares/data/"+smbTrash, "thing")
}

// Something else at the place of a thing stays, and what is not there is gone only if its folder is there.
func TestEraseOnlyTheThingsOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"usual": "", "wide": "wide links = yes", "old": ""})
	for _, share := range []string{"usual", "wide", "old"} {
		t.Run(share, func(t *testing.T) {
			address := s.address
			if share == "old" {
				address = s.asOld(t)
			}
			to, r, at := s.connection(t, share, address), smbEnds{}, "shares/"+share+"/"+smbTrash
			for _, name := range []string{"larger", "newer", "file", "right", "case", "neighbour"} {
				s.write(t, at+"/"+name, "x")
			}
			s.folder(t, at+"/folder")
			info, err := os.Stat(filepath.Join(s.base, at, "right"))
			if err != nil {
				t.Fatal(err)
			}
			one, two, hour, mtime := int64(1), int64(2), info.ModTime().Add(-time.Hour), info.ModTime()
			chosen := []queue.Erased{
				{Name: "larger", Kind: wire.File, Size: &two}, {Name: "newer", Kind: wire.File, Size: &one, MTime: &hour},
				{Name: "file", Kind: wire.Folder}, {Name: "folder", Kind: wire.File, Size: &one},
				{Name: "right", Kind: wire.File, Size: &one, MTime: &mtime}, {Name: "missing", Kind: wire.File}, {Name: "Case", Kind: wire.File},
			}
			s.erase(t, t.Context(), to, &r, queue.Erase{Things: chosen})
			r.want(t, map[string]string{
				"larger": "changed", "newer": "changed", "file": "changed", "folder": "changed", "right": "gone", "missing": "gone", "Case": "changed*",
			})
			s.wantIn(t, at, "case", "file", "folder", "larger", "neighbour", "newer")

			s.erase(t, t.Context(), to, &r, queue.Erase{Folder: wire.Location{Path: "gone/.filebridge-trash/" + smbOperation}, Things: things("x")})
			if wire.CodeOf(r.err) != wire.CodePathNotFound || len(r.ends) > 0 {
				t.Errorf("without the folder: %v, %v", r.err, r.ends)
			}
			// Somebody has put a link in the place of a folder of the trash.
			before := s.state(t, at)
			s.link(t, "shares/"+share+"/one/.filebridge-trash", "../folder/.filebridge-trash")
			s.link(t, "shares/"+share+"/two/.filebridge-trash/"+smbOperation, "../../"+smbTrash)
			s.link(t, "shares/"+share+"/three/.filebridge-trash-"+smbOperation, "../"+smbTrash)
			s.link(t, "shares/"+share+"/four", "one")
			for _, folder := range []string{"one/.filebridge-trash/", "two/.filebridge-trash/", "three/.filebridge-trash-", "four/.filebridge-trash/"} {
				for _, ask := range []bool{false, true} {
					s.erase(t, t.Context(), to, &r, queue.Erase{Folder: wire.Location{Path: folder + smbOperation}, Things: things("file", "folder", "x"), Ask: ask})
					if wire.CodeOf(r.err) != wire.CodeChanged || len(r.ends) > 0 {
						t.Errorf("through a link in %s: %v, %v", folder, r.err, r.ends)
					}
				}
			}
			after := s.state(t, at)
			for path, state := range before { // the folders have the time at which our own files were there
				if strings.HasPrefix(state, "d") {
					delete(before, path)
					delete(after, path)
				}
			}
			wantUntouched(t, before, after)
		})
	}
}

// The way to the trash can go through a link: that is how the user has seen the folder.
func TestEraseThroughAFolderThatIsALinkOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"usual": "", "wide": "wide links = yes", "old": ""})
	for _, share := range []string{"usual", "wide", "old"} {
		at := "shares/" + share + "/"
		s.write(t, at+smbTrash+"/thing/x", "x")
		s.write(t, at+"folder/.filebridge-trash-"+smbOperation+"/thing/x", "x")
		s.link(t, at+"way", "folder")
		address := s.address
		if share == "old" {
			address = s.asOld(t)
		}
		for _, folder := range []string{"way/.filebridge-trash/", "way/.filebridge-trash-"} {
			var r smbEnds
			s.erase(t, t.Context(), s.connection(t, share, address), &r, queue.Erase{Folder: wire.Location{Path: folder + smbOperation}, Things: things("thing")})
			r.want(t, map[string]string{"thing": "gone"})
			s.wantIn(t, at+folder+smbOperation)
		}
		s.wantIn(t, at, "folder", "way")
	}
}

// A thing can be directly below the root of the share, and the folder of the operation without one around it.
func TestEraseAtTheTopOfAShareOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": ""})
	for _, folder := range []string{".filebridge-trash/" + smbOperation, ".filebridge-trash-" + smbOperation, "a/filebridge-trash-" + smbOperation} {
		s.write(t, "shares/data/"+folder+"/thing/x", "x")
		var r smbEnds
		s.erase(t, t.Context(), s.connection(t, "data", s.address), &r, queue.Erase{Folder: wire.Location{Path: folder}, Things: things("thing")})
		r.want(t, map[string]string{"thing": "gone"})
		s.wantIn(t, "shares/data/"+folder)
	}
	// The root of the connection can be the server, and then the shares are folders in it.
	s.write(t, "shares/data/"+smbTrash+"/thing/x", "x")
	var r smbEnds
	to := onDisk(t, connect(t, "smb", "", smbOptions(s.address)), s.shares)
	s.erase(t, t.Context(), to, &r, queue.Erase{Folder: wire.Location{Path: "data/" + smbTrash}, Things: things("thing")})
	r.want(t, map[string]string{"thing": "gone"})
	s.wantIn(t, "shares/data/"+smbTrash)
}

// Samba gives a name that Windows does not allow another one, or shows it as it is. Then it can be a path.
func TestEraseOddNamesOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": "", "raw": "mangled names = no", "raw-wide": "mangled names = no\nwide links = yes"})
	names := []string{"a:b", "a?*", "dot.", "space ", "con", "bad\xff", "ünï", "Case", "case", "␊", "line\nbreak", ".hidden", "~x", "l\\x", "..\\..\\..\\real\\x"}
	for _, share := range []string{"data", "raw", "raw-wide"} {
		root := "shares/" + share + "/"
		s.write(t, root+"folder/real/x", "precious")
		s.link(t, root+smbTrash+"/thing/l", "../../../real")
		for _, name := range names {
			s.write(t, root+smbTrash+"/thing/"+name, "x")
		}
		before := s.state(t, root+"folder/real")
		var r smbEnds
		s.erase(t, t.Context(), s.connection(t, share, s.address), &r, queue.Erase{Things: things("thing")})
		r.want(t, map[string]string{"thing": "cannot_erase*"})
		if share == "data" { // no list has a name that is not UTF-8
			s.wantIn(t, root+smbTrash+"/thing", "bad\xff")
		} else {
			s.wantIn(t, root+smbTrash+"/thing", "bad\xff", "a:b", "a?*", "line\nbreak", "l\\x", "..\\..\\..\\real\\x")
		}
		wantUntouched(t, before, s.state(t, root+"folder/real"))
	}
}

// The names of the things are those of the engine. It writes some of them in another way on the server.
func TestEraseThingsWithOddNamesOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": "", "raw": "mangled names = no"})
	for _, share := range []string{"data", "raw"} {
		at := "shares/" + share + "/" + smbTrash
		for _, name := range []string{"dot．", "space␠", "colon：", "con", "ünï", "Case", "case", "␊", ".hidden", "‛．", "～"} {
			s.write(t, at+"/"+name, "x")
		}
		to := s.connection(t, share, s.address)
		listing, err := s.files.List(t.Context(), to.at(smbTrash))
		if err != nil || len(listing.Entries) != 11 {
			t.Fatalf("%d names, %v", len(listing.Entries), err)
		}
		var chosen []queue.Erased
		want := map[string]string{}
		for _, entry := range listing.Entries {
			chosen = append(chosen, queue.Erased{Name: entry.Name, Kind: entry.Kind, Size: entry.Size, MTime: entry.MTime})
			want[entry.Name] = "gone"
		}
		var r smbEnds
		s.erase(t, t.Context(), to, &r, queue.Erase{Things: chosen})
		r.want(t, want)
		s.wantIn(t, at)
	}
}

// Who may not write into a folder can delete nothing in it.
func TestEraseWithoutTheRightOnSMB(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("no folder is closed for root")
	}
	s := startEraseSMB(t, map[string]string{"data": ""})
	at := "shares/data/" + smbTrash + "/thing/"
	for _, name := range []string{"closed/a", "closed/b/c", "unreadable/a", "open/a"} {
		s.write(t, at+name, "x")
	}
	for name, mode := range map[string]os.FileMode{"closed": 0o555, "unreadable": 0o300} {
		path := filepath.Join(s.base, at, name)
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(path, 0o755) })
	}
	var r smbEnds
	s.erase(t, t.Context(), s.connection(t, "data", s.address), &r, queue.Erase{Things: things("thing")})
	r.want(t, map[string]string{"thing": "remote_denied*"})
	if !strings.Contains(r.texts["thing"], `"thing/`) || !strings.Contains(r.texts["thing"], "2 files and folders") {
		t.Errorf("the reason is %s", r.texts["thing"])
	}
	s.wantIn(t, at, "closed", "unreadable")
	s.wantIn(t, at+"closed", "a", "b")
}

// Servers with other rules than Samba, whose answers prove nothing.
func TestEraseOnAnotherSMBServer(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": ""})
	at := "shares/data/" + smbTrash
	s.write(t, at+"/thing/x", "x")
	s.write(t, at+"/file", "x")
	var hasReplaced atomic.Bool
	for name, x := range map[string]*smbProxy{
		"says yes to every rename": {request: func(p smbPacket) bool {
			if p.isRename() {
				p.deny()
			}
			return true
		}},
		"lets a folder replace a file": {request: func(p smbPacket) bool {
			if p.isRename() && !hasReplaced.Swap(true) {
				p.deny()
			}
			return true
		}},
		"gives one answer for every folder": {answer: func(p smbPacket) <-chan struct{} {
			if p.command() == smbSetInfo && p.status() == uint32(smbDenied) {
				binary.LittleEndian.PutUint32(p[4+8:], smbSharingViolation)
			}
			return nil
		}},
		"never says that a folder is open": {answer: func(p smbPacket) <-chan struct{} {
			if p.command() == smbSetInfo && p.status() == smbSharingViolation {
				binary.LittleEndian.PutUint32(p[4+8:], uint32(smbDenied))
			}
			return nil
		}},
	} {
		var r smbEnds
		s.erase(t, t.Context(), s.connection(t, "data", x.listen(t, s.address)), &r, queue.Erase{Things: things("thing", "file", "missing")})
		if wire.CodeOf(r.err) != wire.CodeCannotErase || len(r.ends) > 0 {
			t.Errorf("a server that %s: %v, %v", name, r.err, r.ends)
		}
		s.wantIn(t, at, "file", "thing")
		s.wantIn(t, at+"/thing", "x")
	}
}
