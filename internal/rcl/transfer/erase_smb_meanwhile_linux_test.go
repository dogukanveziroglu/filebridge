package transfer

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/cloudsoda/go-smb2"
)

// These tests are about what others do while something is deleted for good, about calls that end in the middle,
// and about names that Samba takes for each other.

// onShare is a path in the folder of the operation as the server writes it.
func onShare(path string) string { return strings.ReplaceAll(smbTrash+"/"+path, "/", `\`) }

// isRecent reports whether the times are those of Samba 4.23 or later.
func (s *eraseSMB) isRecent(t testing.TB, share string) bool {
	t.Helper()
	past, old := s.open(t, share), time.Date(2002, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := errors.Join(past.WriteFile("a-file", nil, 0o600), past.Chtimes("a-file", old, old)); err != nil {
		t.Fatal(err)
	}
	info, err := past.Lstat("a-file")
	if err != nil {
		t.Fatal(err)
	}
	return info.Sys().(*smb2.FileStat).ChangeTime.After(old.Add(time.Hour))
}

// Samba takes a name for another one if only the case is different and nothing has exactly this name. Nobody has
// chosen the other one.
func TestEraseNamesThatDifferInTheCaseOnSMB(t *testing.T) {
	t.Parallel()
	shares := maps.Clone(linkShares)
	shares["old"], shares["old-wide"] = "", "wide links = yes"
	s := startEraseSMB(t, shares)
	for share := range shares {
		t.Run(share, func(t *testing.T) {
			address, root := s.address, "shares/"+share+"/"
			if strings.HasPrefix(share, "old") {
				address = s.asOld(t)
			}
			at, isShown := root+smbTrash, address == s.address && !strings.Contains(shares[share], "wide") && s.showsLinks(t, share)
			to, r := s.connection(t, share, address), smbEnds{}
			erase := func(want map[string]string) {
				t.Helper()
				s.erase(t, t.Context(), to, &r, queue.Erase{Things: things(slices.Collect(maps.Keys(want))...)})
				r.want(t, want)
			}
			// The thing is gone, and a link that no list shows has nearly the same name.
			s.link(t, at+"/report", "../docs/nothing")
			s.link(t, at+"/minutes", s.base+"/outside/x")
			erase(map[string]string{"Report": "cannot_erase", "Minutes": "cannot_erase"})
			s.wantIn(t, at, "minutes", "report")
			if share == "nofollow" { // no list there shows a link
				return
			}

			// One thing is a link to another one, which goes first: there are more things than workers.
			s.write(t, at+"/x", "x")
			s.link(t, at+"/Case", "x")
			s.write(t, at+"/case", "precious")
			s.write(t, at+"/v2/x", "x")
			s.link(t, at+"/Latest", "v2")
			s.write(t, at+"/latest/x", "precious")
			before := s.state(t, at+"/case", at+"/latest")
			end, left := "cannot_erase", []string{"Case", "Latest", "case", "latest", "minutes", "report", "v2", "x"}
			if isShown {
				end, left = "gone", []string{"case", "latest", "minutes", "report"}
			}
			want := map[string]string{"x": end, "Case": end, "v2": end, "Latest": end}
			for i := range 20 {
				s.write(t, fmt.Sprintf("%s/file%d", at, i), "x")
				want[fmt.Sprintf("file%d", i)] = "gone"
			}
			erase(want)
			wantUntouched(t, before, s.state(t, at+"/case", at+"/latest"))
			s.wantIn(t, at, left...)

			// The same in a chosen folder. Samba 4.20 deletes readme with the link to it, and then takes README for it.
			s.write(t, root+"real/readme", "precious")
			s.write(t, at+"/project/readme", "x")
			s.link(t, at+"/project/README", "../../../../real/readme")
			for i := range 40 {
				s.write(t, fmt.Sprintf("%s/project/%d", at, i), "x")
			}
			s.link(t, at+"/project/INDEX", "readme")
			before = s.state(t, root+"real", at+"/project")
			if isOld := strings.HasPrefix(share, "old") && s.showsLinks(t, share) && share != "old-wide"; isOld {
				erase(map[string]string{"project": "cannot_erase"})
				after := s.state(t, root+"real", at+"/project")
				delete(before, at+"/project") // our own files were there
				delete(after, at+"/project")
				wantUntouched(t, before, after)
				return
			}
			before = s.state(t, root+"real")
			erase(map[string]string{"project": "gone"})
			wantUntouched(t, before, s.state(t, root+"real"))
		})
	}
}

// The connection ends, or nobody waits any more, after each request in turn that makes something, gives it another
// name or deletes it. The next call goes on with what is left, and takes nothing of ours for the thing.
func TestEraseGoesOnAfterEveryRequestOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"usual": "", "wide": "wide links = yes"})
	s.write(t, "shares/wide/real/x", "precious")
	before, one := s.state(t, "shares/wide/real"), int64(1)
	file, folder := queue.Erased{ID: "e1", Name: "t", Kind: wire.File, Size: &one}, queue.Erased{ID: "e1", Name: "t", Kind: wire.Folder}
	link := func(at string) { s.link(t, at+"/t", "../../../real") }
	for _, c := range []struct {
		what, share, address string
		plant                func(at string)
		thing                queue.Erased
		ask                  bool
	}{
		{"a file", "usual", s.address, func(at string) { s.write(t, at+"/t", "x") }, file, false},
		{"a read-only file", "usual", s.address, func(at string) {
			s.write(t, at+"/t", "x")
			path := strings.ReplaceAll(strings.TrimPrefix(at, "shares/usual/")+"/t", "/", `\`)
			if err := s.open(t, "usual").Chmod(path, 0o444); err != nil {
				t.Error(err)
			}
		}, file, false},
		{"a link", "wide", s.address, link, folder, false},
		{"a link on XFS", "wide", s.asXFS(t), link, folder, false},
		{"a folder", "usual", s.address, func(at string) { s.write(t, at+"/t/a/b", "x") }, folder, false},
		{"nothing", "wide", s.address, func(string) {}, file, false},
		{"nothing, and somebody only asks", "usual", s.address, func(string) {}, file, true},
	} {
		t.Run(c.what, func(t *testing.T) {
			t.Parallel()
			for _, isCancelled := range []bool{false, true} {
				var count, last atomic.Int64
				var cancel context.CancelFunc
				x := &smbProxy{last: func(p smbPacket) bool {
					if !p.makes() && !p.isRename() && !p.isDeletion() || count.Add(1) != last.Load() {
						return false
					}
					if isCancelled {
						cancel()
					}
					return !isCancelled
				}}
				to := s.connection(t, c.share, x.listen(t, c.address))
				for number := int64(1); ; number++ {
					folder := fmt.Sprintf("%s-%v-%d/.filebridge-trash/%s", c.what, isCancelled, number, smbOperation)
					at := "shares/" + c.share + "/" + folder
					s.write(t, at+"/other", "precious")
					c.plant(at)
					ctx, stop := context.WithCancel(t.Context())
					cancel = stop
					last.Store(number)
					count.Store(0)
					var r smbEnds
					e := queue.Erase{Folder: wire.Location{Path: folder}, Things: []queue.Erased{c.thing}, Ask: c.ask}
					s.erase(t, ctx, to, &r, e)
					stop()
					last.Store(0)
					isDone := count.Load() < number
					if isDone {
						r.want(t, map[string]string{"t": "gone"})
					}
					e.Ask = true
					if s.erase(t, t.Context(), to, &r, e); r.ends["t"] == "gone" && s.has(at+"/t") {
						t.Errorf("after request %d it is called gone, and is there", number)
					}
					e.Ask = c.ask
					eventually(t, fmt.Sprintf("request %d was the last one", number), func() bool {
						s.erase(t, t.Context(), to, &r, e)
						// The server can still have open what the last connection had.
						if end := strings.TrimSuffix(r.ends["t"], "*"); r.err != nil || end != "gone" && end != "in_use" {
							t.Fatalf("after request %d: %v, %v, %v", number, r.err, r.ends, r.texts)
						}
						return r.ends["t"] == "gone"
					})
					e.Ask = false // takes away what the end of the connection has left
					eventually(t, "nothing of ours is left", func() bool {
						s.erase(t, t.Context(), to, &r, e)
						entries, err := os.ReadDir(filepath.Join(s.base, at))
						return err == nil && len(entries) == 1
					})
					s.wantIn(t, at, "other")
					if isDone {
						break
					}
				}
			}
		})
	}
	t.Cleanup(func() { wantUntouched(t, before, s.state(t, "shares/wide/real")) })
}

// A thing can have a name of ours by now, because an earlier call has begun with it. As long as that is there,
// the thing is not gone. The rest of another thing stays until somebody chooses that.
func TestEraseWhatHasANameOfOursOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": ""})
	at, name := "shares/data/"+smbTrash, "fb-"+smbOperation+"-"
	s.write(t, at+"/"+name+"e-one-abcdefghij", "x")
	s.write(t, at+"/"+name+"e-two-abcdefghij", "x")
	s.write(t, at+"/"+name+"abcdefghij", "")
	file, err := s.open(t, "data").Open(onShare(name + "e-one-abcdefghij"))
	if err != nil {
		t.Fatal(err)
	}
	to, r := s.connection(t, "data", s.address), smbEnds{}
	s.erase(t, t.Context(), to, &r, queue.Erase{Things: things("one")})
	if end := r.ends["one"]; r.err != nil || !strings.HasSuffix(end, "*") {
		t.Errorf("%v, %v", r.err, r.ends)
	}
	s.erase(t, t.Context(), to, &r, queue.Erase{Things: things("one"), Ask: true})
	r.want(t, map[string]string{})
	_ = file.Close()
	s.erase(t, t.Context(), to, &r, queue.Erase{Things: things("one")})
	r.want(t, map[string]string{"one": "gone"})
	s.wantIn(t, at, name+"e-two-abcdefghij")

	// The last call has ended while our empty folder had the name of a file, and the server still has it open for a
	// moment, or longer.
	chosen, refused := []queue.Erased{{ID: "e-file", Name: "file", Kind: wire.File}}, atomic.Int64{}
	for _, isLong := range []bool{false, true} {
		s.folder(t, at+"/file")
		if err := os.Chtimes(filepath.Join(s.base, at, "file"), smbOurTime(smbOperation), smbOurTime(smbOperation)); err != nil {
			t.Fatal(err)
		}
		if file, err = s.open(t, "data").Open(onShare("file")); err != nil {
			t.Fatal(err)
		}
		if !isLong {
			to = s.connection(t, "data", (&smbProxy{answer: func(p smbPacket) <-chan struct{} {
				if p.command() == smbCreate && p.status() == smbSharingViolation && refused.Add(1) == 2 {
					_ = file.Close()
				}
				return nil
			}}).listen(t, s.address))
		} else {
			s.erase(t, t.Context(), to, &r, queue.Erase{Things: chosen})
			r.want(t, map[string]string{"file": "in_use*"})
			_ = file.Close()
		}
		s.erase(t, t.Context(), to, &r, queue.Erase{Things: chosen, Ask: true})
		r.want(t, map[string]string{"file": "gone"})
		s.wantIn(t, at, name+"e-two-abcdefghij")
	}
}

// These only look like something that an earlier call has left.
func TestEraseKeepsWhatIsNotOursOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": ""})
	at := "shares/data/" + smbTrash
	to, r := s.connection(t, "data", s.address), smbEnds{}
	s.write(t, at+"/e-one-backup", "precious")
	s.write(t, at+"/one", "x")
	s.erase(t, t.Context(), to, &r, queue.Erase{Things: things("one")})
	r.want(t, map[string]string{"one": "gone"})
	s.wantIn(t, at, "e-one-backup")

	s.folder(t, at+"/dated")
	old := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(s.base, at, "dated"), old, old); err != nil {
		t.Fatal(err)
	}
	s.erase(t, t.Context(), to, &r, queue.Erase{Things: things("dated"), Ask: true})
	r.want(t, map[string]string{})
	s.wantIn(t, at, "dated", "e-one-backup")

	// Other operations have other times.
	seen := map[int64]bool{}
	for i := range 1000 {
		time := smbOurTime(fmt.Sprintf("2026-12-23_140322_%04dqx2m7abc", i))
		if seen[time.Unix()/10] || time.Year() < 1981 || time.Year() > 2000 {
			t.Fatalf("operation %d has the time %v", i, time)
		}
		seen[time.Unix()/10] = true
	}
}

// The folder becomes empty after the engine has read it, so its question about the folder deletes it. If nobody waits for
// the answer any more, the call must not say that it has not touched the thing.
func TestEraseSaysNothingOfAFolderThatItMayHaveReplacedOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": ""})
	at := "shares/data/" + smbTrash
	for _, thing := range []struct{ path, inside string }{{"thing", "thing/x"}, {"thing/sub", "thing/sub/x"}} {
		for _, name := range []string{thing.inside, "earlier/x", "later"} { // for the one before, the question has an answer
			s.write(t, at+"/"+name, "x")
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var mu sync.Mutex
		asked, message, over := 0, uint64(0), make(chan struct{})
		x := &smbProxy{
			request: func(p smbPacket) bool {
				mu.Lock()
				defer mu.Unlock()
				if p.newName() != onShare(thing.path) {
					return true
				}
				if asked++; asked == 2 { // the first question is where the name leads to
					message = p.message()
					if err := os.Remove(filepath.Join(s.base, at, thing.inside)); err != nil {
						t.Error(err)
					}
				}
				return true
			},
			answer: func(p smbPacket) <-chan struct{} {
				mu.Lock()
				defer mu.Unlock()
				if message == 0 || p.message() != message {
					return nil
				}
				if p.status() != 0 {
					t.Errorf("the folder is not replaced: %x", p.status())
				}
				cancel()
				return over
			},
		}
		var told []string
		r := smbEnds{ending: func(name string) { told = append(told, name) }}
		to := s.connection(t, "data", x.listen(t, s.address))
		s.erase(t, ctx, to, &r, queue.Erase{Things: things("earlier", "thing", "later")})
		if !errors.Is(r.err, context.Canceled) || !slices.Equal(told, []string{"earlier", "later"}) {
			t.Errorf("%s: %v, and the call says that it has not touched %q", thing.path, r.err, told)
		}
		close(over)
		r.ending = nil
		s.erase(t, t.Context(), to, &r, queue.Erase{Things: things("earlier", "thing", "later")})
		r.want(t, map[string]string{"earlier": "gone", "thing": "gone", "later": "gone"})
		s.wantIn(t, at)
	}
}

// The engine makes files in a thing to ask about what is in it, on XFS also about a folder. Nobody waits any more when the
// server has made one. The next call knows only the names that are beside the things, so this one has to delete it.
func TestEraseLeavesNoFileInAThingOnXFSOverSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": ""})
	at, address := "shares/data/"+smbTrash, s.asXFS(t)
	for last := 1; last <= 2; last++ {
		s.write(t, at+"/thing/sub/x", "x")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var mu sync.Mutex
		made, message, over := 0, uint64(0), make(chan struct{})
		x := &smbProxy{
			request: func(p smbPacket) bool {
				mu.Lock()
				defer mu.Unlock()
				if p.makes() && strings.HasPrefix(p.opens(), onShare("thing/fb-"+smbOperation)) {
					if made++; made == last {
						message = p.message()
					}
				}
				return true
			},
			answer: func(p smbPacket) <-chan struct{} {
				mu.Lock()
				defer mu.Unlock()
				if message == 0 || p.message() != message {
					return nil
				}
				cancel()
				return over
			},
		}
		var r smbEnds
		s.erase(t, ctx, s.connection(t, "data", x.listen(t, address)), &r, queue.Erase{Things: things("thing")})
		if !errors.Is(r.err, context.Canceled) {
			t.Errorf("the call was not cancelled after file %d: %v, %v", last, r.err, r.ends)
		}
		close(over)
		eventually(t, "only the thing is there", func() bool {
			entries, err := os.ReadDir(filepath.Join(s.base, at, "thing"))
			return err == nil && len(entries) == 1 && entries[0].Name() == "sub"
		})
	}
}

// Whoever empties the trash deletes several operations of one folder at a time, and meanwhile something else can
// come into the same trash.
func TestEraseSideBySideOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"usual": "", "wide": "wide links = yes"})
	for _, share := range []string{"usual", "wide"} {
		to := s.connection(t, share, s.address)
		for round := range 6 {
			var wg sync.WaitGroup
			for i := range 4 {
				operation := fmt.Sprintf("2026-12-23_140322_%02d%02dqx2m7abc", round, i)
				folder := "folder/.filebridge-trash/" + operation
				s.write(t, "shares/"+share+"/"+folder+"/thing/x", "x")
				wg.Go(func() {
					var r smbEnds
					s.erase(t, t.Context(), to, &r, queue.Erase{Folder: wire.Location{Path: folder}, Operation: operation, Things: things("thing")})
					r.want(t, map[string]string{"thing": "gone"})
				})
			}
			wg.Go(func() {
				for i := range 4 {
					if _, err := s.files.TrashFolder(t.Context(), to.at("folder"), fmt.Sprintf("2026-12-24_%02d%02d", round, i)); err != nil {
						t.Error(err)
					}
				}
			})
			wg.Wait()
		}
	}
}

// While one call asks about the trash, the server refuses the question of another one. That can take long on a slow
// line, so the calls ask one after the other.
func TestEraseAsksOneAfterTheOtherOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": ""})
	var mu sync.Mutex
	held, isAsked, goesOn, once := map[uint64]bool{}, make(chan struct{}), make(chan struct{}), sync.Once{}
	x := &smbProxy{
		request: func(p smbPacket) bool {
			mu.Lock()
			defer mu.Unlock()
			held[p.message()] = p.isRename() && strings.HasPrefix(p.newName(), `folder\.filebridge-trash\`) && !strings.Contains(p.newName(), `\fb-`)
			return true
		},
		answer: func(p smbPacket) (wait <-chan struct{}) {
			mu.Lock()
			defer mu.Unlock()
			if p.command() == smbSetInfo && p.status() == smbSharingViolation && held[p.message()] {
				once.Do(func() {
					close(isAsked)
					wait = goesOn
				})
			}
			return wait
		},
	}
	to := s.connection(t, "data", x.listen(t, s.address))
	erase := func(operation string) {
		folder := "folder/.filebridge-trash/" + operation
		s.write(t, "shares/data/"+folder+"/thing/x", "x")
		var r smbEnds
		s.erase(t, t.Context(), to, &r, queue.Erase{Folder: wire.Location{Path: folder}, Operation: operation, Things: things("thing")})
		r.want(t, map[string]string{"thing": "gone"})
	}
	var calls sync.WaitGroup
	defer calls.Wait()
	defer close(goesOn)
	calls.Go(func() { erase("2026-12-23_140322_00qx2m7abc") })
	awaits(t, "the first call asks", isAsked)
	var isOver atomic.Bool
	calls.Go(func() { defer isOver.Store(true); erase("2026-12-23_140322_01qx2m7abc") })
	// It would be over without waiting for its turn, and without its thing.
	eventually(t, "the second call waits or is over", func() bool {
		trash := s.files.reserved(to.id, "folder/.filebridge-trash")
		s.files.mu.Lock()
		defer s.files.mu.Unlock()
		return isOver.Load() || trash != nil && trash.calls > 1
	})
}

// asXFS returns the address of something that makes the disk of the server answer as XFS does. It says that a name
// is taken also if a folder with something in it has it, and other systems say that it is not empty. Before that,
// every system says so itself if this folder is above the other one.
func (s *eraseSMB) asXFS(t testing.TB) string {
	var mu sync.Mutex
	asked := map[uint64]bool{}
	return (&smbProxy{
		request: func(p smbPacket) bool {
			mu.Lock()
			defer mu.Unlock()
			asked[p.message()] = strings.Contains(p.newName(), `\`+smbOperation+`\`)
			return true
		},
		answer: func(p smbPacket) <-chan struct{} {
			mu.Lock()
			defer mu.Unlock()
			if p.command() == smbSetInfo && p.status() == smbNotEmpty && asked[p.message()] {
				binary.LittleEndian.PutUint32(p[4+8:], uint32(smbNameTaken))
			}
			return nil
		},
	}).listen(t, s.address)
}

func TestEraseOnXFSOverSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"usual": "", "wide": "wide links = yes"})
	address := s.asXFS(t)
	for _, share := range []string{"usual", "wide"} {
		root := "shares/" + share + "/"
		at := root + smbTrash
		s.write(t, root+"real/full/x", "precious")
		s.folder(t, root+"real/empty")
		for _, path := range []string{"a/x", "a/b/c/x", "z/x"} {
			s.write(t, at+"/thing/"+path, "x")
		}
		s.folder(t, at+"/thing/empty")
		for name, to := range map[string]string{"full": "../../../../real/full", "none": "../../../../real/empty", "a/z": "../z", "a/dot": ".", "a/up": ".."} {
			s.link(t, at+"/thing/"+name, to)
		}
		s.link(t, at+"/Current", "../../../real/full")
		s.write(t, at+"/current", "precious") // Samba could take it for the link when that has another name
		s.write(t, at+"/file", "x")
		before := s.state(t, root+"real", at+"/current")
		var r smbEnds
		s.erase(t, t.Context(), s.connection(t, share, address), &r, queue.Erase{Things: things("thing", "Current", "file")})
		r.want(t, map[string]string{"thing": "gone", "Current": "gone", "file": "gone"})
		s.wantIn(t, at, "current")
		wantUntouched(t, before, s.state(t, root+"real", at+"/current"))
	}
}

// While the engine asks about a folder, nobody else can read it or give something in it another name. That must not
// happen to the folder in which the user works, unless the server is an old one.
func TestEraseLeavesTheFolderOfTheUserAloneOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": ""})
	if !s.isRecent(t, "data") {
		t.Skip("this version of Samba is asked about it")
	}
	var asked atomic.Int64
	address := (&smbProxy{request: func(p smbPacket) bool {
		if p.deletes() == "folder" {
			asked.Add(1)
		}
		return true
	}}).listen(t, s.address)
	for _, folder := range []string{smbTrash, "folder/.filebridge-trash-" + smbOperation} {
		s.write(t, "shares/data/"+folder+"/thing/x", "x")
		var r smbEnds
		s.erase(t, t.Context(), s.connection(t, "data", address), &r, queue.Erase{Folder: wire.Location{Path: folder}, Things: things("thing")})
		r.want(t, map[string]string{"thing": "gone"})
	}
	if number := asked.Load(); number > 0 {
		t.Errorf("%d requests about the folder", number)
	}
}

// Every question about a file opens it for a moment, only to read its attributes. Since 4.22, Samba then gives the
// answer that otherwise says that a name leads somewhere else.
func TestEraseWhatSomebodyLooksAtOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": ""})
	if !s.isRecent(t, "data") {
		t.Skip("this version of Samba cannot tell the two apart")
	}
	at := "shares/data/" + smbTrash
	other := &eraseSMB{smbServer: &smbServer{address: (&smbProxy{request: func(p smbPacket) bool {
		if p.command() == smbCreate { // for the attributes, and everybody may do everything meanwhile
			binary.LittleEndian.PutUint32(p[4+64+24:], 0x80)
			binary.LittleEndian.PutUint32(p[4+64+32:], 7)
		}
		return true
	}}).listen(t, s.address)}}
	for path, want := range map[string]map[string]string{
		"thing/file":   {"thing": "in_use", "top": "gone"},
		"thing/folder": {"thing": "in_use", "top": "gone"},
		"top":          {"thing": "gone", "top": "in_use"},
	} {
		for _, name := range []string{"thing/file", "thing/folder/x", "top"} {
			s.write(t, at+"/"+name, "x")
		}
		file, err := other.open(t, "data").Open(onShare(path))
		if err != nil {
			t.Fatal(err)
		}
		var r smbEnds
		s.erase(t, t.Context(), s.connection(t, "data", s.address), &r, queue.Erase{Things: things("thing", "top")})
		r.want(t, want)
		_ = file.Close()
	}
}

// whenGone calls fn once, before the first request after the server has deleted something.
func (s *eraseSMB) whenGone(path string, fn func()) *smbProxy {
	var once sync.Once
	return &smbProxy{request: func(smbPacket) bool {
		if _, err := os.Lstat(filepath.Join(s.base, path)); errors.Is(err, os.ErrNotExist) {
			once.Do(fn)
		}
		return true
	}}
}

// Something new gets the name of a thing during the call. It stays, whether the thing was there before or not.
func TestEraseWhatHasJustComeOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": ""})
	at := "shares/data/" + smbTrash
	s.write(t, at+"/other", "x")
	size, looked, once := int64(5), atomic.Bool{}, sync.Once{}
	x := &smbProxy{request: func(p smbPacket) bool {
		if p.opens() == onShare("t") {
			looked.Store(true)
		} else if p.isRename() && looked.Load() {
			once.Do(func() { s.write(t, at+"/t", "somebody else's") })
		}
		return true
	}}
	var r smbEnds
	s.erase(t, t.Context(), s.connection(t, "data", x.listen(t, s.address)), &r, queue.Erase{Things: []queue.Erased{{Name: "t", Kind: wire.File, Size: &size}}})
	r.want(t, map[string]string{"t": "changed*"})
	s.wantIn(t, at, "other", "t")

	s.write(t, at+"/thing/a", "x")
	s.write(t, at+"/thing/b", "x")
	s.write(t, at+"/Thing", "x")
	x = s.whenGone(at+"/thing", func() { s.write(t, at+"/thing", "somebody else's") })
	s.erase(t, t.Context(), s.connection(t, "data", x.listen(t, s.address)), &r, queue.Erase{Things: things("thing")})
	r.want(t, map[string]string{"thing": "changed*"})
	s.wantIn(t, at, "Thing", "other", "t", "thing")
}

// Many files are chosen, and somebody writes a new one in the place of the last while the first ones go. The list that the
// engine has read by then has the old one.
func TestEraseOnlyTheThingsAtTheLastMomentOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"usual": "", "wide": "wide links = yes", "old": ""})
	const many = 2 * smbWorkers // so the last one comes after some that are gone
	for _, share := range []string{"usual", "wide", "old"} {
		for _, last := range []string{"file", "read-only", "link", "becomes a link"} {
			at := "shares/" + share + "/" + smbTrash
			s.write(t, "shares/"+share+"/real", "a target of just this size")
			before := time.Now().Add(-time.Hour).Truncate(time.Second)
			var chosen []queue.Erased
			want := map[string]string{last: "changed"}
			for i := range many {
				name := fmt.Sprintf("%02d", i)
				if i == many-1 {
					name = last
				}
				if name == "link" {
					s.link(t, at+"/link", "../../../real")
				} else {
					s.write(t, at+"/"+name, "x")
					if err := os.Chtimes(filepath.Join(s.base, at, name), before, before); err != nil {
						t.Fatal(err)
					}
				}
				if name != last {
					want[name] = "gone"
				}
				info, err := os.Stat(filepath.Join(s.base, at, name))
				if err != nil {
					t.Fatal(err)
				}
				size, mtime := info.Size(), info.ModTime()
				chosen = append(chosen, queue.Erased{ID: fmt.Sprintf("e%d", i), Name: name, Kind: wire.File, Size: &size, MTime: &mtime})
			}
			if last == "read-only" {
				if err := s.open(t, share).Chmod(onShare(last), 0o444); err != nil {
					t.Fatal(err)
				}
			}
			isLink := last == "becomes a link"
			if isLink && share == "usual" { // the others show what it leads to
				want[last] = "gone"
			}
			if last == "link" && share == "old" { // which would delete what it leads to
				want[last] = "cannot_erase"
			}
			exchange := sync.OnceFunc(func() { // as a program that writes a new file and then gives it the name
				path := filepath.Join(s.base, at, last)
				err := os.WriteFile(path+".new", []byte("somebody else's"), 0o600)
				if isLink {
					err = errors.Join(err, os.Remove(path+".new"), os.Symlink("../../../real", path+".new"))
				}
				if err := errors.Join(err, os.Rename(path+".new", path)); err != nil {
					t.Error(err)
				}
			})
			look := func(p smbPacket) {
				if p.deletes() != "" && want[strings.TrimPrefix(p.deletes(), onShare(""))] == "gone" {
					exchange()
				}
			}
			address := (&smbProxy{request: func(p smbPacket) bool { look(p); return true }}).listen(t, s.address)
			if share == "old" {
				address = s.asOld(t, look)
			}
			var r smbEnds
			s.erase(t, t.Context(), s.connection(t, share, address), &r, queue.Erase{Things: chosen})
			r.want(t, want)
			if want[last] == "gone" {
				s.wantIn(t, at)
			} else if s.wantIn(t, at, last); !isLink {
				if text, err := os.ReadFile(filepath.Join(s.base, at, last)); err != nil || string(text) != "somebody else's" {
					t.Errorf("%s, %s: %q, %v", share, last, text, err)
				}
			}
			if text, err := os.ReadFile(filepath.Join(s.base, "shares", share, "real")); err != nil || len(text) != 26 {
				t.Errorf("%s, %s: the target is %q, %v", share, last, text, err)
			}
			if err := os.RemoveAll(filepath.Join(s.base, at)); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// Somebody else takes a part of the things away during the call.
func TestEraseWhatSomebodyElseTakesAwayOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": ""})
	at := "shares/data/" + smbTrash
	take := func(path string) func() {
		s.write(t, at+"/"+path, "x")
		return sync.OnceFunc(func() {
			if err := os.Remove(filepath.Join(s.base, at, path)); err != nil {
				t.Error(err)
			}
		})
	}
	// The file right before the request to delete it, and what is in the folder after the list.
	file, inFolder := take("file"), take("thing/sub/x")
	var asked atomic.Int64
	x := &smbProxy{request: func(p smbPacket) bool {
		switch {
		case p.deletes() == onShare("file"):
			file()
		case p.newName() == onShare("thing/sub") && asked.Add(1) == 2: // the first question is where the name leads to
			inFolder()
		}
		return true
	}}
	var r smbEnds
	s.erase(t, t.Context(), s.connection(t, "data", x.listen(t, s.address)), &r, queue.Erase{Things: things("file", "thing")})
	r.want(t, map[string]string{"file": "gone", "thing": "gone"})
	s.wantIn(t, at)

	// The folder of the operation itself, for example with its disk. By then something is gone.
	s.write(t, at+"/a", "x")
	s.write(t, at+"/b/c", "x")
	x = s.whenGone(at+"/a", func() {
		if err := os.Rename(filepath.Join(s.shares, "data/folder"), filepath.Join(s.shares, "data/moved")); err != nil {
			t.Error(err)
		}
	})
	s.erase(t, t.Context(), s.connection(t, "data", x.listen(t, s.address)), &r, queue.Erase{Things: things("a", "b")})
	if wire.CodeOf(r.err) != wire.CodeRemoteError || len(r.ends) > 0 {
		t.Errorf("without the folder: %v, %v", r.err, r.ends)
	}
}

// rclone keeps a connection for each request that was sent at the same time, and does not notice when they end.
func TestEraseAfterTheEndOfConnectionsOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": ""})
	s.write(t, "shares/data/"+smbTrash+"/file", "x")
	s.link(t, "shares/data/nowhere", "gone")
	const number = 5
	var ends atomic.Int64
	var asked sync.WaitGroup
	asked.Add(number)
	x := &smbProxy{request: func(p smbPacket) bool {
		switch left := ends.Load(); {
		case left > 0:
			return ends.Add(-1) == 0 // each of them ends with the next request
		case p.asksForLink() && p.opens() == "nowhere" && left == 0:
			asked.Done()
			asked.Wait() // so nobody uses a connection for the second time
		}
		return true
	}}
	to := s.connection(t, "data", x.listen(t, s.address))
	var wg sync.WaitGroup
	for range number {
		wg.Go(func() {
			if _, err := s.files.Look(t.Context(), to.at("nowhere")); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	ends.Store(number + 1)
	var r smbEnds
	s.erase(t, t.Context(), to, &r, queue.Erase{Things: things("file")})
	r.want(t, map[string]string{"file": "gone"})
	if left := ends.Load(); left > 0 {
		t.Errorf("%d connections have not ended", left)
	}
}

// The server ends the session in its own way, and the connection stays open.
func TestEraseAfterTheEndOfTheSessionOnSMB(t *testing.T) {
	t.Parallel()
	s := startEraseSMB(t, map[string]string{"data": ""})
	at := "shares/data/" + smbTrash
	for i := range 40 {
		s.write(t, fmt.Sprintf("%s/thing/%d", at, i), "x")
	}
	var isOver atomic.Bool
	x := &smbProxy{request: func(p smbPacket) bool {
		if p.isDeletion() {
			isOver.Store(true)
		}
		return true
	}, answer: func(p smbPacket) <-chan struct{} {
		if isOver.Load() && p.command() == smbCreate { // the only one here that is long enough for an error
			binary.LittleEndian.PutUint32(p[4+8:], uint32(smbSessionExpired))
			copy(p[4+64:], []byte{9, 0, 0, 0, 0, 0, 0, 0, 0})
		}
		return nil
	}}
	var r smbEnds
	s.erase(t, t.Context(), s.connection(t, "data", x.listen(t, s.address)), &r, queue.Erase{Things: things("thing")})
	if wire.CodeOf(r.err) != wire.CodeRemoteUnreachable || len(r.ends) > 0 {
		t.Errorf("%v, %v", r.err, r.ends)
	}
}

// Samba waits for up to 35 seconds until a program on Windows has let go of a file. The answers about others that
// come meanwhile do not make the time shorter.
func TestEraseWaitsForASlowAnswerOnSMB(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("it takes half a minute")
	}
	s := startEraseSMB(t, map[string]string{"data": ""})
	for i := range 5 {
		s.write(t, fmt.Sprintf("shares/data/%s/thing/%d", smbTrash, i), "x")
	}
	var mu sync.Mutex
	held := map[uint64]bool{}
	x := &smbProxy{
		request: func(p smbPacket) bool {
			mu.Lock()
			defer mu.Unlock()
			held[p.message()] = p.deletes() == onShare("thing/2")
			return true
		},
		answer: func(p smbPacket) <-chan struct{} {
			mu.Lock()
			defer mu.Unlock()
			if !held[p.message()] {
				return nil
			}
			wait := make(chan struct{})
			time.AfterFunc(32*time.Second, func() { close(wait) }) // the limit of a call is 30 seconds
			return wait
		},
	}
	var r smbEnds
	s.erase(t, t.Context(), s.connection(t, "data", x.listen(t, s.address)), &r, queue.Erase{Things: things("thing")})
	r.want(t, map[string]string{"thing": "gone"})
}

// Without room for two empty files nothing can be deleted, and the reason says so. A question gets no error, because
// it would be asked for ever.
func TestEraseOnAFullDiskOverSMB(t *testing.T) {
	t.Parallel()
	inNamespace := []string{"unshare", "--map-current-user", "--mount", "--keep-caps"}
	if err := exec.Command(inNamespace[0], append(inNamespace[1:], "true")...).Run(); err != nil {
		t.Skip("this computer does not let a test mount anything:", err)
	}
	const script = `d=$1 at=$1/$2; shift 2
		mount -t tmpfs -o nr_inodes=30,mode=0777 none "$d" && mkdir -p "$at" && echo x >"$at/file" &&
		for i in $(seq 40); do touch "$d/fill$i" 2>/dev/null; done; exec "$@"`
	base := t.TempDir()
	server, err := runSMB(base, "", map[string]string{"data": ""}, append(inNamespace, "sh", "-c", script, "sh", filepath.Join(base, "shares/data"), smbTrash)...)
	if errors.Is(err, exec.ErrNotFound) {
		t.Skip("there is no SMB server")
	} else if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.close)
	s := &eraseSMB{server, base, New(runtime)}
	to, r := s.connection(t, "data", s.address), smbEnds{}
	s.erase(t, t.Context(), to, &r, queue.Erase{Things: things("file")})
	if r.err == nil || !strings.Contains(r.err.Error(), "disk of the server is full") || len(r.ends) > 0 {
		t.Errorf("%v, %v", r.err, r.ends)
	}
	s.erase(t, t.Context(), to, &r, queue.Erase{Things: things("missing"), Ask: true})
	r.want(t, map[string]string{})
	for i := range 5 {
		if err := s.open(t, "data").Remove(fmt.Sprintf("fill%d", i+1)); err != nil {
			t.Fatal(err)
		}
	}
	s.erase(t, t.Context(), to, &r, queue.Erase{Things: things("file", "missing")})
	r.want(t, map[string]string{"file": "gone", "missing": "gone"})
}
