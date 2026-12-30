package transfer

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests are about a request that changes something and gets no answer, because the connection is lost, and that the server does at any
// moment of the calls that follow.

// changesSomething are the requests of all kinds of servers that do.
var changesSomething = map[string]bool{
	"OPEN": true, "REMOVE": true, "RMDIR": true, "MKDIR": true, "SYMLINK": true, "RENAME": true, "SETSTAT": true, "FSETSTAT": true, // SFTP
	"DELE": true, "RMD": true, "MKD": true, "RNTO": true, "SITE": true, "STOR": true, // FTP
	"DELETE": true, "MKCOL": true, "MOVE": true, "PUT": true, // WebDAV
}

// eachLate counts the requests that change something in a test without a fault. Then it runs the test for each of these and some n, with an
// engine that goes on and with one that starts again: the request gets no answer, and right before the n-th one after it, the server does it.
// The first n is another one for each request, and every more than that is the next. The test returns what is wrong at its end. If first is not
// 0, that change never gets to the server, and only those of the calls after it are late.
func eachLate(t *testing.T, make func(t testing.TB, f *faults) *target, first, every int, test func(to *target, f *faults, isAgain bool) (wrong string)) {
	t.Helper()
	const most = 60 // more than there are in two calls
	begin := func() (*target, *faults) {
		f := &faults{isChange: func(name string) bool { return changesSomething[name] }}
		return make(t, f), f
	}
	to, f := begin()
	f.arm(t, nil)
	if wrong := test(to, f, false); wrong != "" || f.passed == 0 {
		t.Fatalf("without a fault: %s; %q", wrong, f.requests())
	}
	changes := f.passed
	if first > 0 {
		changes /= 2 // those of the next call, and not of the one after it
	}
	// Most of the time goes by with waiting for a new connection.
	sideBySide(2*changes, 16, func(i int) {
		change, isAgain := first+i/2+1, i%2 == 1
		to, f := begin()
		for after := i%every + 1; after <= most && !t.Failed(); after += every {
			var hasHappened atomic.Bool
			f.changes = map[int]fate{first: lost, change: tardy}
			f.before = func(n int) {
				if late := f.lateOne(); late > 0 && n == late+after && hasHappened.CompareAndSwap(false, true) {
					f.release()
				}
			}
			f.arm(t, nil)
			wrong := test(to, f, isAgain)
			isOver := !hasHappened.Load()
			f.release()
			f.disarm()
			if wrong != "" {
				t.Errorf("change %d, started again %t, it has happened before request %d after it: %s; %q",
					change, isAgain, after, wrong, f.requests()[max(0, f.lateOne()-1):])
			}
			if isOver {
				return
			}
		}
	})
}

// lateErase is an Erase of a file and a folder on a kind of server.
type lateErase struct {
	make func(t testing.TB, f *faults) *target
	// folder is that of the operation, without the folder with the trash. If it is empty, that is davTrash, and only files can go.
	folder string
	// isAlone says that nothing else is in there.
	isAlone bool
	first   int // see eachLate
	every   int
}

// run calls Erase as the queue does until each thing has ended, and says what is wrong then.
func (l lateErase) run(t testing.TB, to *target, f *faults, isAgain bool) string {
	files := New(runtime)
	e := queue.Erase{Folder: to.at(davTrash), Operation: davOperation}
	var want map[string]string
	f.pause(func() {
		if l.folder == "" {
			to.write(davTrash+"/file", "F")
			to.write(davTrash+"/thing", "T")
		} else {
			docs := fmt.Sprintf("docs%d", number.Add(1))
			e.Folder.Path, e.Operation = docs+"/"+l.folder, nameOf(l.folder)
			to.write(docs+"/precious/x", "precious")
			to.write(e.Folder.Path+"/file", "F")
			to.write(e.Folder.Path+"/thing/a", "A")
			to.write(e.Folder.Path+"/thing/sub/b", "B")
			link(t, to.root, e.Folder.Path+"/thing/sub/link", "../../../../precious")
		}
		if !l.isAlone {
			to.write(e.Folder.Path+"/other", "O")
		}
		want = tree(t, to.root)
		maps.DeleteFunc(want, func(path, _ string) bool {
			inside, isIn := strings.CutPrefix(path, e.Folder.Path+"/")
			name, _, _ := strings.Cut(inside, "/")
			return isIn && (name == "file" || name == "thing")
		})
		if l.isAlone { // and then Tidy takes the rest
			delete(want, e.Folder.Path+"/")
			delete(want, folderOf(e.Folder.Path)+"/")
		}
		for _, name := range []string{"file", "thing"} {
			entry, err := files.Look(t.Context(), to.at(e.Folder.Path+"/"+name))
			if err != nil {
				t.Error(err)
			}
			e.Things = append(e.Things, queue.Erased{ID: "e" + name, Name: name, Kind: entry.Kind, Size: entry.Size, MTime: entry.MTime})
		}
	})
	var said []string
	for len(e.Things) > 0 {
		n := &news{}
		err := files.Erase(t.Context(), e, n.erasing(t))
		said = append(said, fmt.Sprintf("asks %t: %v, %v", e.Ask, err, n.ended))
		isAtWork := isStillAtIt(err)
		if len(said) > 12 || err != nil && !isAtWork && !wire.CodeOf(err).Retryable() {
			return fmt.Sprintf("it does not come to its end: %q", said)
		}
		for name, end := range n.ended {
			switch {
			case end != nil && end == err: // it has not begun with this one
				continue
			case end != nil:
				return fmt.Sprintf("%q is still there: %q", name, said)
			case to.isThere(e.Folder.Path + "/" + name):
				return fmt.Sprintf("%q is there, and not gone: %q", name, said)
			}
			e.Things = slices.DeleteFunc(e.Things, func(t queue.Erased) bool { return t.Name == name })
		}
		if isAtWork {
			f.release()
			files.waited()
		}
		if e.Ask = e.Ask && err != nil; isAgain && len(said) == 1 {
			files, e.Ask = New(runtime), true
		}
	}
	f.release()
	f.pause(func() { files.Tidy(t.Context(), e.Folder) })
	got := tree(t, to.root)
	// A request to make the folder in which the engine empties others can come when nobody works there any more. Nothing is ever in it, and
	// Tidy leaves it.
	left := e.Folder.Path + "/fb-ething.partial/"
	if _, isThere := got[left]; isThere && f.requests()[f.lateOne()-1] == "MKDIR" {
		delete(got, left)
		maps.Copy(want, map[string]string{e.Folder.Path + "/": "", folderOf(e.Folder.Path) + "/": ""})
	}
	if !maps.Equal(got, want) {
		return fmt.Sprintf("on the disk: %q, want %q; %q", got, want, said)
	}
	return ""
}

// waited lets so much time pass that no request can still be at work.
func (t *Files) waited() {
	t.mu.Lock()
	defer t.mu.Unlock()
	for connection := range t.heard {
		t.heard[connection] = time.Now().Add(-goesOnFor)
	}
	for _, i := range t.items {
		for name := range i.lost {
			i.lost[name] = time.Now().Add(-goesOnFor)
		}
	}
}

// Whenever the server does it, exactly what was chosen goes, nobody hears that something stays, and the work comes to its end. A change of
// how something is deleted has to pass this with every as 1, see eachLate, which takes minutes.
func TestEraseWhileALateRequestHappens(t *testing.T) {
	onFTP := func(kind string) func(t testing.TB, f *faults) *target {
		return func(t testing.TB, f *faults) *target {
			config := ftpKinds[kind]
			config.faults = f
			return ftpServer(t, config)
		}
	}
	onWebDAV := func(serve func(s *davServer, w http.ResponseWriter, r *http.Request)) func(t testing.TB, f *faults) *target {
		return func(t testing.TB, f *faults) *target {
			s := newDAVServer(t, serve)
			s.hook = func(_ http.ResponseWriter, r *http.Request, do http.HandlerFunc) bool {
				if f.ask(r.Method) == fine {
					return false
				}
				later := r.Clone(t.Context())
				later.Body = http.NoBody
				go func() {
					defer f.tardy.Done()
					<-f.open
					do(nowhereToWrite{}, later)
				}()
				panic(http.ErrAbortHandler)
			}
			return s.target
		}
	}
	trash, visible := queue.TrashName+"/"+operation, queue.VisibleTrashName+"/"+operation
	for name, l := range map[string]lateErase{
		"openssh":        {faultyServers["openssh"], trash, false, 0, 6},
		"openssh, alone": {faultyServers["openssh"], trash, true, 0, 12},
		"vsftpd":         {onFTP("vsftpd"), visible, false, 0, 12},
		"proftpd":        {onFTP("proftpd"), visible, false, 0, 12},
		// Before that, a call was lost right after it has made the folder in which it empties others.
		"vsftpd, once more":  {onFTP("vsftpd"), visible, false, 13, 5},
		"proftpd, once more": {onFTP("proftpd"), visible, false, 19, 5},
		"apache":             {onWebDAV(serveApache), "", false, 0, 1},
		"nextcloud":          {onWebDAV(serveNextcloud), "", false, 0, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eachLate(t, l.make, l.first, l.every, func(to *target, f *faults, isAgain bool) string { return l.run(t, to, f, isAgain) })
		})
	}
}
