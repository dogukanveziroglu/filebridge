package transfer

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/webdav"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/testaccess"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// What can go wrong with a request. In all cases the client gets no answer, and the connection ends.
type fate int

const (
	fine  fate = iota
	lost       // the server never sees it
	mute       // the server does it
	tardy      // the server does it long after the connection has ended
)

// faults counts the requests to a server from arm on, and lets some of them go wrong.
type faults struct {
	mu    sync.Mutex
	armed bool
	names []string     // of all requests
	fates map[int]fate // by the number of the request, from 1
	// renames are the fates of requests that rename something, by the number of the rename.
	renames map[int]fate
	// isChange says which requests change something, and changes are the fates of these, by the number of the change. passed is how many
	// there were, and late the number of the last request that was tardy, among all of them.
	isChange     func(name string) bool
	changes      map[int]fate
	passed, late int
	// refuse holds the numbers of the renames that the server refuses, because nobody may change the folder closed.
	refuse   []int
	closed   string
	isClosed bool
	// before runs before each request, and beforeRename before each rename.
	before       func(n int)
	beforeRename func(n int)
	open         chan struct{} // closed when the tardy ones happen
	tardy        sync.WaitGroup
	// closesDead makes the WebDAV server say of a link that leads nowhere that nobody may see it, as Apache does.
	closesDead bool
}

func (f *faults) arm(t testing.TB, fates map[int]fate) {
	t.Cleanup(f.release) // or the servers would never end
	f.mu.Lock()
	defer f.mu.Unlock()
	f.armed, f.fates, f.names, f.passed, f.late, f.open = true, fates, nil, 0, 0, make(chan struct{})
}

// plan changes what becomes of the renames from now on. The numbers go on.
func (f *faults) plan(renames map[int]fate, refuse []int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.renames, f.refuse = renames, refuse
}

// disarm lets all further requests through, and nothing runs before them.
func (f *faults) disarm() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.armed = false
}

// pause lets all requests of a function through, and does not count them.
func (f *faults) pause(fn func()) {
	set := func(isArmed bool) (was bool) {
		f.mu.Lock()
		defer f.mu.Unlock()
		was, f.armed = f.armed, isArmed
		return was
	}
	defer set(set(false))
	fn()
}

// ask returns the fate of a request.
func (f *faults) ask(name string) fate {
	f.mu.Lock()
	if !f.armed {
		f.mu.Unlock()
		return fine
	}
	f.names = append(f.names, name)
	n, before := len(f.names), f.before
	is := f.fates[n]
	if f.isClosed {
		_ = testaccess.Unshut(f.closed)
		f.isClosed = false
	}
	rename := 0
	if isRename(name) {
		rename = len(slices.DeleteFunc(slices.Clone(f.names), func(name string) bool { return !isRename(name) }))
		is = max(is, f.renames[rename])
		if slices.Contains(f.refuse, rename) {
			f.isClosed = testaccess.Shut(f.closed) == nil
		}
	}
	if f.isChange != nil && f.isChange(name) {
		f.passed++
		is = max(is, f.changes[f.passed])
	}
	if is == tardy {
		f.tardy.Add(1)
		f.late = n
	}
	beforeRename := f.beforeRename
	f.mu.Unlock()
	if before != nil {
		before(n)
	}
	if rename > 0 && beforeRename != nil {
		beforeRename(rename)
	}
	return is
}

// renamed returns the number of renames so far.
func (f *faults) renamed() int {
	return len(slices.DeleteFunc(f.requests(), func(name string) bool { return !isRename(name) }))
}

// release lets the tardy requests happen, and waits for their end.
func (f *faults) release() {
	f.mu.Lock()
	select {
	case <-f.open:
	default:
		close(f.open)
	}
	f.mu.Unlock()
	f.tardy.Wait()
}

func (f *faults) lateOne() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.late
}

func (f *faults) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.names)
}

// isRename reports whether a request gives something another name.
func isRename(request string) bool {
	switch request {
	case "RENAME", "MOVE", "RNTO", "SETINFO":
		return true
	}
	return false
}

// fatesOf returns what can happen to a request. If it changes nothing, a lost answer is all.
func fatesOf(request string) []fate {
	if isRename(request) || request == "FSETSTAT" || request == "CREATE" {
		return []fate{lost, mute, tardy}
	}
	return []fate{lost}
}

// faultyServers are real servers with a faulty line in front, and small ones for WebDAV and FTP.
var faultyServers = map[string]func(t testing.TB, f *faults) *target{
	"openssh": func(t testing.TB, f *faults) *target { return faultySFTP(t, f, false) },
	// The same, but it replaces what has the new name, as some other servers do.
	"sftp": func(t testing.TB, f *faults) *target { return faultySFTP(t, f, true) },
	"webdav": func(t testing.TB, f *faults) *target {
		return webDAV(t, func(root string, w http.ResponseWriter, r *http.Request) bool {
			is := f.ask(r.Method)
			switch is {
			case fine:
				name := filepath.Join(root, filepath.FromSlash(r.URL.Path))
				if _, err := os.Stat(name); f.closesDead && err != nil {
					if _, err := os.Lstat(name); err == nil {
						w.WriteHeader(http.StatusForbidden)
						return true
					}
				}
				return false
			case mute:
				serve(root, r)
			case tardy:
				later := r.Clone(t.Context())
				content, _ := io.ReadAll(r.Body)
				later.Body = io.NopCloser(bytes.NewReader(content))
				go func() {
					defer f.tardy.Done()
					<-f.open
					handler := &webdav.Handler{FileSystem: webdav.Dir(root), LockSystem: webdav.NewMemLS()}
					handler.ServeHTTP(httptest.NewRecorder(), later)
				}()
			}
			panic(http.ErrAbortHandler)
		})
	},
	"ftp": func(t testing.TB, f *faults) *target {
		return ftpServer(t, ftpConfig{faults: f})
	},
	"smb": func(t testing.TB, f *faults) *target {
		return smbShare(t, "data", &cutter{faults: f})
	},
}

func faultySFTP(t testing.TB, f *faults, replaces bool) *target {
	names := map[byte]string{
		3: "OPEN", 4: "CLOSE", 5: "READ", 6: "WRITE", 7: "LSTAT", 8: "FSTAT", 9: "SETSTAT", 10: "FSETSTAT", 11: "OPENDIR", 12: "READDIR",
		13: "REMOVE", 14: "MKDIR", 15: "RMDIR", 16: "REALPATH", 17: "STAT", 18: "RENAME", 19: "READLINK", 20: "SYMLINK", 200: "EXTENDED",
	}
	return trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), Replaces: replaces, OnRequest: func(packet []byte) testssh.Fate {
		switch f.ask(names[packet[4]]) {
		case lost:
			return testssh.Fate{Lost: true}
		case mute:
			return testssh.Fate{Mute: true}
		case tardy:
			return testssh.Fate{Late: f.open, Done: f.tardy.Done}
		}
		return testssh.Fate{}
	}})
}

// serveSMB stands between a client and its server.
func (f *faults) serveSMB(client net.Conn, address string) {
	defer func() { _ = client.Close() }()
	server, err := net.Dial("tcp", address)
	if err != nil {
		return
	}
	names := map[uint16]string{
		5: "CREATE", 6: "CLOSE", 8: "READ", 9: "WRITE", 11: "IOCTL", 14: "QUERYDIR", 16: "QUERYINFO", 17: "SETINFO",
	}
	var mu sync.Mutex
	isMute, answered := false, make(chan struct{})
	go func() {
		defer func() { _ = client.Close() }()
		defer close(answered) // also if the server ends the connection without an answer
		for {
			packet, err := readSMB(server)
			if err != nil {
				return
			}
			mu.Lock()
			stop := isMute
			mu.Unlock()
			if stop {
				return
			}
			if _, err := client.Write(packet); err != nil {
				return
			}
		}
	}()
	for {
		packet, err := readSMB(client)
		if err != nil {
			_ = server.Close()
			return
		}
		is := fine
		if name := names[binary.LittleEndian.Uint16(packet[4+12:])]; name != "" { // not the sign-in
			is = f.ask(name)
		}
		switch is {
		case lost:
			_ = server.Close()
			return
		case mute:
			mu.Lock()
			isMute = true
			mu.Unlock()
		case tardy:
			go func() {
				defer f.tardy.Done()
				defer func() { _ = server.Close() }()
				mu.Lock()
				isMute = true
				mu.Unlock()
				<-f.open
				if _, err := server.Write(packet); err == nil {
					<-answered
				}
			}()
			return
		}
		if _, err := server.Write(packet); err != nil {
			return
		}
		if is == mute {
			<-answered
			_ = server.Close()
			return
		}
	}
}

// requestsOf returns the requests of a replacement without a fault.
func requestsOf(t testing.TB, make func(t testing.TB, f *faults) *target) []string {
	t.Helper()
	f := &faults{}
	s := newScene(t, make(t, f))
	f.arm(t, nil)
	kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
	s.wantReplaced(t, kept, err)
	return f.requests()
}

// eachFault runs a test for every request of a replacement on every kind of server, some at a time.
func eachFault(t *testing.T, test func(t *testing.T, make func(t testing.TB, f *faults) *target, at int, requests []string)) {
	for name, make := range faultyServers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requests := requestsOf(t, make)
			for at := range requests {
				if requests[at] == "EPSV" {
					continue // it comes before each LIST, and needs one more port of this computer each time
				}
				t.Run(fmt.Sprintf("%d %s", at+1, requests[at]), func(t *testing.T) {
					t.Parallel()
					test(t, make, at+1, requests)
				})
			}
		})
	}
}

// Whatever becomes of one request, in the end both files are where they belong, each exactly once, also if the
// engine stops after it.
func TestReplaceWithAFault(t *testing.T) {
	eachFault(t, func(t *testing.T, make func(t testing.TB, f *faults) *target, at int, requests []string) {
		for _, is := range fatesOf(requests[at-1]) {
			f := &faults{}
			s := newScene(t, make(t, f))
			f.arm(t, map[int]fate{at: is})
			if at%2 == 0 {
				_, _ = s.files.Replace(t.Context(), s.u, s.r, s.old)
				s.restart()
			}
			kept, err := s.replace(t, f)
			f.release()
			s.wantReplaced(t, kept, err)
			if n := len(s.files.items); n != 0 {
				t.Errorf("%d uploads are remembered", n)
			}
			if t.Failed() {
				t.Fatalf("fate %d; %q", is, f.requests())
			}
		}
	})
}

// The answer to the second rename is missing, and meanwhile the new file is damaged. As long as the rename can
// still happen, the old file must not get its name back: most servers would replace it.
func TestReplaceTakesNothingBackTooSoon(t *testing.T) {
	for name, make := range faultyServers {
		for _, happens := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, happens %v", name, happens), func(t *testing.T) {
				t.Parallel()
				requests, last := requestsOf(t, make), 0
				for n, request := range requests {
					if isRename(request) {
						last = n + 1
					}
				}
				f := &faults{}
				s := newScene(t, make(t, f))
				f.before = func(n int) {
					if n == last {
						s.files.items[s.u.Item].proven = time.Time{} // so that the next look reads it
						s.write(s.temp(), damaged)
					}
				}
				is := tardy
				if !happens {
					is = lost
				}
				f.arm(t, map[int]fate{last: is})
				for range 3 {
					if kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old); isAnswer(err) || kept != (queue.Kept{}) {
						t.Fatalf("%+v, %v; %q", kept, err, f.requests())
					}
					s.wantFiles(t, map[string]string{s.temp(): damaged, s.place(): theOld})
				}
				if happens {
					f.release()
					s.wait()
					kept, err := s.replace(t, nil)
					if wantCode(t, err, wire.CodeChanged); kept.Old == nil {
						t.Error("it does not say where the old file is")
					}
					s.wantFiles(t, map[string]string{"a.txt": damaged, s.place(): theOld})
					return
				}
				s.wait()
				if kept, err := s.replace(t, nil); !errors.Is(err, queue.ErrDamaged) || kept.Old != nil {
					t.Errorf("%+v, %v", kept, err)
				}
				s.wantFiles(t, map[string]string{s.temp(): damaged, "a.txt": theOld})
			})
		}
	}
}

// The same for the first rename: the old file is still at its name, but nobody can be sure that it stays there.
func TestReplaceSaysNothingTooSoon(t *testing.T) {
	for name, make := range faultyServers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requests := requestsOf(t, make)
			f := &faults{}
			s := newScene(t, make(t, f))
			f.arm(t, map[int]fate{slices.IndexFunc(requests, isRename) + 1: tardy})
			for _, ask := range []bool{false, true, false, true} {
				s.old.Ask = ask
				if kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old); isAnswer(err) || kept != (queue.Kept{}) {
					t.Fatalf("ask %v: %+v, %v; %q", ask, kept, err, f.requests())
				}
				s.wantFiles(t, map[string]string{s.temp(): theNew, "a.txt": theOld})
				s.later(39 * time.Second)
			}
			f.release()
			// It has begun, so somebody who only asks finishes it.
			kept, err := s.replace(t, nil)
			s.wantReplaced(t, kept, err)
		})
	}
}

// How long what has to wait for a rename without an answer.
func TestLate(t *testing.T) {
	good := places{tempGood, nameFree, placeOld}
	untouched := places{tempGood, nameOld, placeEmpty}
	both := places{tempGone, nameNew, placeOld}
	smb, ftp, dav := habits{isAtOnce: true}, habits{isAtOnce: true, replaces: true}, habits{}
	const never, always, short, long = 0, 1000 * time.Hour, 30 * time.Second, 2 * time.Minute
	for name, test := range map[string]struct {
		late   late
		todo   action
		p      places
		server habits
		want   time.Duration // after which it goes on
	}{
		"nothing is late":                      {late{}, putAway, untouched, ftp, never},
		"old file again":                       {late{what: putAway}, putAway, untouched, smb, long},
		"old file again on FTP":                {late{what: putAway}, putAway, untouched, ftp, long},
		"old file again on WebDAV":             {late{what: putAway}, putAway, untouched, dav, long},
		"old file again after an answer":       {late{what: putAway, hasArrived: true}, putAway, untouched, dav, short},
		"old file again after a gateway":       {late{what: putAway, isSlow: true}, putAway, untouched, dav, goesOnFor},
		"it has not moved":                     {late{what: putAway}, sayNotMoved, untouched, smb, long},
		"it has not moved on FTP":              {late{what: putAway}, sayNotMoved, untouched, ftp, long},
		"it has not moved on WebDAV":           {late{what: putAway}, sayNotMoved, untouched, dav, goesOnFor},
		"it has not moved after an answer":     {late{what: putAway, hasArrived: true}, sayNotMoved, untouched, dav, goesOnFor},
		"new file again":                       {late{what: putNew}, putNew, good, smb, never},
		"new file again on FTP":                {late{what: putNew}, putNew, good, ftp, never},
		"new file again on WebDAV":             {late{what: putNew}, putNew, good, dav, never},
		"new file again after a gateway":       {late{what: putNew, isSlow: true}, putNew, good, dav, goesOnFor},
		"old file back":                        {late{what: putNew}, takeBack, places{tempBad, nameFree, placeOld}, smb, long},
		"old file back on FTP":                 {late{what: putNew}, takeBack, places{tempBad, nameFree, placeOld}, ftp, long},
		"old file back on WebDAV":              {late{what: putNew}, takeBack, places{tempBad, nameFree, placeOld}, dav, long},
		"somebody has the name":                {late{what: putNew}, sayExists, places{tempGood, nameOther, placeOld}, ftp, never},
		"somebody or we have the name":         {late{what: putNew}, sayExists, places{tempGood, nameOther, placeOld}, dav, goesOnFor},
		"new file after the old one went back": {late{what: takeBack}, putNew, good, smb, never},
		"the same on FTP":                      {late{what: takeBack}, putNew, good, ftp, long}, // the new one could replace it
		"the same on WebDAV":                   {late{what: takeBack}, putNew, good, dav, long},
		"and it is done":                       {late{what: takeBack}, finish, both, smb, never},
		"and it is done on FTP":                {late{what: takeBack}, finish, both, ftp, long}, // the old one can still replace it
		"it is done":                           {late{what: putAway}, finish, places{tempGone, nameNew, placeEmpty}, ftp, never},
		"the new one has its name":             {late{what: putNew}, finish, both, ftp, never},
		"it has both names":                    {late{what: putNew}, finish, places{tempGood, nameNew, placeOld}, ftp, long},
		"it has both names on WebDAV":          {late{what: putNew}, finish, places{tempGood, nameNew, placeOld}, dav, never},
		"to read harms nobody":                 {late{what: takeBack}, read, places{tempUnread, nameOld, placeEmpty}, ftp, never},
	} {
		if test.late.stops(test.todo, test.p, test.server) != (test.want > never) {
			t.Errorf("%s: the server has not answered yet", name)
		}
		for _, ago := range []time.Duration{0, short - time.Second, short, long - time.Second, long, goesOnFor - time.Second, goesOnFor, always} {
			test.late.since = time.Now().Add(-ago)
			if got := test.late.stops(test.todo, test.p, test.server); got != (ago < test.want) {
				t.Errorf("%s, %v later: it waits: %v", name, ago, got)
			}
		}
	}
	for _, test := range []struct {
		what         action
		p            places
		atOnce, want bool
	}{
		{putAway, untouched, true, false},
		{putAway, good, true, true},
		{putAway, good, false, true},
		{putAway, places{tempGood, nameOther, placeOld}, true, true},
		{putAway, places{tempGood, nameOther, placeOld}, false, false}, // it may still copy
		{putAway, places{tempGood, nameOld, placeOld}, true, false},    // it has both names for a moment
		{putNew, good, true, false},
		{putNew, places{tempGone, nameOther, placeOld}, false, true},
		{takeBack, good, true, false},
		{takeBack, untouched, true, true},
	} {
		if got := (late{what: test.what}).isDone(test.p, test.atOnce); got != test.want {
			t.Errorf("%+v: %v", test, got)
		}
	}
}

// Nobody waits for a server that is silent. The renames go on, and the next call waits for their end, or comes after it.
func TestReplaceOutlivesItsCall(t *testing.T) {
	t.Parallel()
	for _, isOver := range []bool{false, true} {
		t.Run(fmt.Sprintf("asked again after the end %t", isOver), func(t *testing.T) {
			t.Parallel()
			testReplaceOutlivesItsCall(t, isOver)
		})
	}
}

func testReplaceOutlivesItsCall(t *testing.T, isOver bool) {
	release, begun := make(chan struct{}), make(chan struct{}, 10)
	var renames atomic.Int32
	to, server := sftpServer(t, testssh.Config{OnCommand: func(method, _, _ string, do func() error) error {
		if method == "Rename" {
			renames.Add(1)
			begun <- struct{}{}
			<-release
		}
		return do()
	}})
	t.Cleanup(sync.OnceFunc(func() { // or the server never ends
		select {
		case <-release:
		default:
			close(release)
		}
	}))
	server.WriteFile("/a", theOld)
	files, source := New(runtime), localDisk(t)
	source.write("a", theNew)
	folder, err := files.TrashFolder(t.Context(), to.at(""), "op1")
	if err != nil {
		t.Fatal(err)
	}
	u := newUpload(t, files, source.at("a"), to.at("a"))
	u.Replaces = true
	r, err := files.Upload(t.Context(), u, ignore)
	if err != nil {
		t.Fatal(err)
	}
	old := queue.Old{Place: folder + "/a"}
	ctx, cancel := context.WithCancel(t.Context())
	go func() { <-begun; cancel() }()
	if kept, err := files.Replace(ctx, u, r, old); isAnswer(err) || kept != (queue.Kept{}) {
		t.Errorf("%+v, %v", kept, err)
	}
	for _, ask := range []bool{true, false} {
		old.Ask = ask
		var kept queue.Kept
		err := shortly(t, isStillAtIt, func(ctx context.Context) (err error) {
			kept, err = files.Replace(ctx, u, r, old)
			return err
		})
		if !isStillAtIt(err) || kept != (queue.Kept{}) {
			t.Errorf("ask %v: %+v, %v", ask, kept, err)
		}
	}
	close(release)
	for isOver && files.isBusy(u.Item) {
		time.Sleep(time.Millisecond)
	}
	kept, err := files.Replace(t.Context(), u, r, old)
	if err != nil || kept.Old == nil {
		t.Errorf("%+v, %v", kept, err)
	}
	if n := renames.Load(); n != 2 {
		t.Errorf("the server was asked for %d renames", n)
	}
	to.wantFile(t, "a", theNew)
	to.wantFile(t, old.Place, theOld)
}

// The first rename takes so long that the proof of the new file is too old when the answer comes, and the server has damaged
// that file meanwhile. It does not get the name.
func TestReplaceProvesAgainAfterASlowRename(t *testing.T) {
	for name, make := range faultyServers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			first := slices.IndexFunc(requestsOf(t, make), isRename) + 1
			f := &faults{}
			s := newScene(t, make(t, f))
			f.before = func(n int) {
				if n == first {
					s.files.items[s.u.Item].proven = wallClock().Add(-time.Hour)
					s.write(s.temp(), damaged)
				}
			}
			f.arm(t, nil)
			if kept, err := s.replace(t, f); !errors.Is(err, queue.ErrDamaged) || kept.Old != nil {
				t.Errorf("%+v, %v", kept, err)
			}
			s.wantFiles(t, map[string]string{s.temp(): damaged, "a.txt": theOld})
		})
	}
}
