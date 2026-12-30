package transfer

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	system "runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/config/obscure"
)

// keeper is a server in front of the one of rclone. As MinIO does, it can keep everybody from the name of an upload with a condition.
type keeper struct {
	*target
	mu    sync.Mutex
	names map[string]*keptName
	manners
}

type keptName struct {
	looks, lists         int
	hasCondition         bool          // an upload to it had one
	begun, ended, listed chan struct{} // the upload, and the first question for a list of only this name
	begin, end           func()
}

// manners is what a keeper does with uploads, and with those who look at the name of one as long as it runs.
type manners struct {
	before    int  // so many looks at a name come before its upload
	locks     bool // they wait until the upload has ended
	isSlow    bool // they wait until somebody has asked for a list, and some time more
	loses     bool // the first one gets no answer at all
	isFull    bool
	lostLists int    // so many questions for a list get no answer
	lists     int    // the status of all lists, or 0
	other     string // somebody else stores this when an upload begins, and the server replaces it in spite of the condition
}

func newKeeper(t testing.TB, m manners) *keeper {
	k := &keeper{names: map[string]*keptName{}, manners: m}
	k.target = s3Bucket(t, nil, k.serve)
	return k
}

// of returns what is known about a name. The caller holds mu.
func (k *keeper) of(name string) *keptName {
	if k.names[name] == nil {
		n := &keptName{begun: make(chan struct{}), ended: make(chan struct{}), listed: make(chan struct{})}
		n.begin, n.end = sync.OnceFunc(func() { close(n.begun) }), sync.OnceFunc(func() { close(n.ended) })
		k.names[name] = n
	}
	return k.names[name]
}

func (k *keeper) set(m manners) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.manners = m
}

// asked returns how often somebody has looked at a name, and asked for a list of only this one.
func (k *keeper) asked(name string) (looks, lists int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	n := k.of(name)
	return n.looks, n.lists
}

func (k *keeper) serve(root string, next http.Handler, w http.ResponseWriter, r *http.Request) {
	_, name, _ := strings.Cut(r.URL.Path[1:], "/")
	isList := r.URL.Query().Get("max-keys") == "1"
	if isList {
		name = r.URL.Query().Get("prefix")
	}
	k.mu.Lock()
	n, m, looks := k.of(name), k.manners, 0 // since the upload has begun
	switch {
	case isList:
		if n.lists++; n.lists == 1 {
			close(n.listed)
		}
		k.lostLists--
	case r.Method == http.MethodHead:
		n.looks++
		looks = n.looks - m.before
	case r.Method == http.MethodPut:
		n.hasCondition = n.hasCondition || r.Header.Get("If-None-Match") != ""
	}
	k.mu.Unlock()
	await := func(events ...<-chan struct{}) {
		events = append(events, nil, nil)
		select {
		case <-events[0]:
		case <-events[1]:
		case <-r.Context().Done():
		}
	}
	if isList || looks > 0 {
		await(n.begun) // they can overtake the upload
		select {
		case <-n.ended:
			next.ServeHTTP(w, r)
			return
		default:
		}
	}
	switch {
	case isList && m.lostLists > 0, looks == 1 && m.loses:
		await()
		return
	case isList && m.lists != 0:
		w.WriteHeader(m.lists)
		return
	case looks > 0 && m.isSlow:
		await(n.listed, n.ended)
		time.Sleep(100 * time.Millisecond)
	case looks > 0 && m.locks:
		await(n.ended)
		time.Sleep(200 * time.Millisecond) // MinIO only looks now and then
	case r.Method == http.MethodPut && r.Header.Get("If-None-Match") != "":
		defer n.end()
		if m.isFull {
			n.begin()
			http.Error(w, "full", http.StatusInsufficientStorage)
			return
		}
		file := filepath.Join(root, filepath.FromSlash(name))
		if m.other != "" {
			_ = os.MkdirAll(filepath.Dir(file), 0o700)
			_ = os.WriteFile(file, []byte(m.other), 0o600) // the test looks for it
		}
		n.begin()
		if m.other != "" {
			// The one behind this server knows the condition. Without the other file, it replaces it all the same.
			content, err := io.ReadAll(r.Body)
			if err != nil {
				return
			}
			_ = os.Remove(file)
			r.Body = io.NopCloser(bytes.NewReader(content))
		}
	case r.Method == http.MethodPut: // this keeps nobody from the name
		n.begin()
		n.end()
	}
	next.ServeHTTP(w, r)
}

// upload uploads a file with a name of its own through a connection that leads to the bucket.
func (k *keeper) upload(t *testing.T, files *Files, source *target, connection, name string) (content string, err error) {
	t.Helper()
	content = name + text(200_000) // the server hears of it before the end is sent
	source.write(name, content)
	from := source.at(name)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if c, connectErr := connections.Connection(connection); connectErr != nil {
		t.Fatal(connectErr)
	} else if c.Type == "combine" {
		name = "bucket/" + name
	}
	_, err = files.Upload(ctx, newUpload(t, files, from, wire.Location{Connection: connection, Path: name}), ignore)
	return content, err
}

// MinIO answers nothing about a name while an upload to it runs, not even to the engine that looks at it before it sends the end
// of the file. The upload has to come to its end all the same, and only the first ones may have to find that out. One that has
// failed says nothing about the server, and a single question that gets lost does not either.
func TestUploadWhereItsNameIsLocked(t *testing.T) {
	t.Parallel()
	source, files := localDisk(t), New(runtime)
	k := newKeeper(t, manners{before: 1})
	// uploaded returns how often the engine has asked in each way.
	uploaded := func(name string, isRefused bool) (looks, lists int) {
		t.Helper()
		content, err := k.upload(t, files, source, k.id, name)
		if (err != nil) != isRefused {
			t.Fatalf("%s: got %v (%s)", name, err, wire.CodeOf(err))
		}
		if !isRefused {
			k.wantFile(t, name, content)
		}
		return k.asked(name)
	}
	// A computer that is busy can need another question for a list.
	want := func(what string, looks, lists, wantLooks, leastLists int) {
		t.Helper()
		if looks != wantLooks || lists < leastLists {
			t.Errorf("%s, the engine looks %d times and asks for %d lists, want %d and %d", what, looks, lists, wantLooks, leastLists)
		}
	}
	all, _ := uploaded("free", false)
	k.set(manners{before: 1, other: "other"})
	_, _ = uploaded("theirs", true)
	k.set(manners{before: 1, loses: true})
	looks, lists := uploaded("lost", false)
	want("after a name that somebody has taken", looks, lists, all, 1)
	k.set(manners{before: 1})
	looks, lists = uploaded("after-that", false)
	want("after a question that was lost", looks, lists, all, 0)
	k.set(manners{before: 1, locks: true, isFull: true})
	_, _ = uploaded("refused", true)
	k.set(manners{before: 1, locks: true, lostLists: 1})
	looks, lists = uploaded("locked", false)
	want("after an upload that was refused", looks, lists, all, 2)
	k.set(manners{before: 1, locks: true})
	// The answer that comes at the end can be too late for the next upload.
	for i := 0; looks == all && i < 20; i++ {
		looks, lists = uploaded(fmt.Sprint("locked-", i), false)
	}
	want("on a server that locks names", looks, lists, all-1, 1)
	k.set(manners{before: 1, locks: true, other: "other"})
	if _, err := k.upload(t, files, source, k.id, "taken"); err != queue.ErrExists {
		t.Errorf("a name that somebody has taken: got %v", err)
	}
	k.wantFile(t, "taken", "other")
}

// Nobody can see whether a server looks at the condition of an upload. So before it sends the end of a file, the engine has to hear that
// nobody else has the name, whatever the server does with the question.
func TestUploadKeepsWhatSomebodyElseHasStored(t *testing.T) {
	t.Parallel()
	for name, m := range map[string]manners{
		"slow for one name":         {isSlow: true},
		"slow, lists refused":       {isSlow: true, lists: http.StatusForbidden},
		"slow, no lists":            {isSlow: true, lists: http.StatusOK},
		"slow, lists even slower":   {isSlow: true, lostLists: 10},
		"locks names":               {locks: true},
		"locks names, a list lost":  {locks: true, lostLists: 1},
		"locks names, no lists":     {locks: true, lists: http.StatusForbidden},
		"quick, ignores conditions": {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m.before, m.other = 1, "other"
			source, files, k := localDisk(t), New(runtime), newKeeper(t, m)
			if _, err := k.upload(t, files, source, k.id, "a"); err != queue.ErrExists {
				t.Errorf("got %v", err)
			}
			k.wantFile(t, "a", "other")
		})
	}
}

// If the server keeps the name from everybody and gives no list, nobody can tell whether the name is free. MinIO does that for a key that
// may only list folders. So the engine sends the file again without the condition, and the next ones only so.
func TestUploadWhereNothingShowsALockedName(t *testing.T) {
	t.Parallel()
	source, files, k := localDisk(t), New(runtime), newKeeper(t, manners{before: 1, locks: true, lists: http.StatusForbidden})
	for i, name := range []string{"first", "second", "third"} {
		content, err := k.upload(t, files, source, k.id, name)
		if err != nil {
			t.Fatalf("%s: got %v (%s)", name, err, wire.CodeOf(err))
		}
		k.wantFile(t, name, content)
		k.mu.Lock()
		if has := k.of(name).hasCondition; has != (i == 0) {
			t.Errorf("%s was sent with the condition: %t", name, has)
		}
		k.mu.Unlock()
	}
	k.write("theirs", "other")
	if _, err := k.upload(t, files, source, k.id, "theirs"); err != queue.ErrExists {
		t.Errorf("a name that somebody has: got %v", err)
	}
	k.wantFile(t, "theirs", "other")
}

// lateStore is an object store where somebody else stores "a", or what crypt makes of it, right after the engine has looked at it so many
// times. It replaces every file: the condition of an upload is ignored, or not known. answer is for the looks after that, and can be nil.
func lateStore(t *testing.T, options map[string]string, looks int, knowsConditions bool, answer func(n int) (status int)) *target {
	t.Helper()
	var mu sync.Mutex
	n, stored := 0, make(chan struct{})
	return s3Bucket(t, options, func(root string, next http.Handler, w http.ResponseWriter, r *http.Request) {
		_, name, _ := strings.Cut(r.URL.Path[1:], "/")
		file := filepath.Join(root, filepath.FromSlash(name))
		gives := r.Method == http.MethodPut && !r.URL.Query().Has("partNumber") || r.Method == http.MethodPost && r.URL.Query().Has("uploadId")
		switch {
		case name == "":
		case r.Method == http.MethodHead:
			mu.Lock()
			n++
			i := n
			mu.Unlock()
			if i > looks && answer != nil {
				if status := answer(i - looks); status != 0 {
					w.WriteHeader(status)
					return
				}
			}
			next.ServeHTTP(w, r)
			if i == looks {
				if err := os.WriteFile(file, []byte("other"), 0o600); err != nil {
					t.Error(err)
				}
				close(stored)
			}
			return
		case gives && !knowsConditions && r.Header.Get("If-None-Match") != "":
			http.Error(w, "", http.StatusNotImplemented)
			return
		case gives:
			content, err := io.ReadAll(r.Body)
			if err != nil {
				return
			}
			// The one behind this server knows the condition. Without the other file, it replaces it all the same.
			if err := os.Remove(file); err != nil && !os.IsNotExist(err) {
				t.Error(err)
			}
			r.Body = io.NopCloser(bytes.NewReader(content))
		case r.URL.Query().Has("partNumber"):
			mu.Lock()
			isLate := n >= looks
			mu.Unlock()
			if isLate {
				select {
				case <-stored:
				case <-r.Context().Done():
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// Between the last look and the request that gives the name to an upload in parts, the parts are sent, and that can take long. So the
// engine looks once more right before that request, also if the server does not know the condition. What it does not hear, it asks again.
func TestUploadInPartsLooksAgainAtItsEnd(t *testing.T) {
	t.Parallel()
	parts := map[string]string{"upload_cutoff": "5Mi", "chunk_size": "5Mi", "upload_concurrency": "4"}
	busy := func(n int) int {
		if n == 1 {
			return http.StatusServiceUnavailable
		}
		return 0
	}
	for name, test := range map[string]struct {
		looks  int
		knows  bool
		answer func(n int) int
	}{
		"condition ignored":               {2, true, nil},
		"condition ignored, busy":         {2, true, busy},
		"condition not known":             {2, false, nil},
		"condition not known, sent again": {4, false, nil}, // the first look, and two each time that the parts are sent
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			source, files := localDisk(t), New(runtime)
			source.write("a", text(11<<20))
			to := lateStore(t, parts, test.looks, test.knows, test.answer)
			if _, err := files.Upload(t.Context(), newUpload(t, files, source.at("a"), to.at("a")), ignore); err != queue.ErrExists {
				t.Errorf("got %v", err)
			}
			to.wantFile(t, "a", "other")
		})
	}
}

// Nobody reads on in an empty file, and encrypted, it is whole after its beginning. The last look has to come all the same.
func TestUploadOfAnEmptyFileLooksOnceMore(t *testing.T) {
	t.Parallel()
	for name, isCrypt := range map[string]bool{"plain": false, "crypt": true} {
		for _, isTaken := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, taken %t", name, isTaken), func(t *testing.T) {
				t.Parallel()
				source, files := localDisk(t), New(runtime)
				source.write("a", "")
				looks := 1
				if !isTaken {
					looks = -1
				}
				bucket := lateStore(t, nil, looks, true, nil)
				to, stored := wire.Location{Connection: bucket.id, Path: "a"}, "a"
				if isCrypt {
					c, err := connections.Connection(bucket.id)
					if err != nil {
						t.Fatal(err)
					}
					to.Connection = connect(t, "crypt", "", map[string]string{
						"remote": bucket.id + ":" + c.Root, "password": obscure.MustObscure("crypt-pass-1"), "filename_encryption": "off",
					})
					stored = "a.bin"
				}
				_, err := files.Upload(t.Context(), newUpload(t, files, source.at("a"), to), ignore)
				if isTaken {
					if err != queue.ErrExists {
						t.Errorf("got %v", err)
					}
					bucket.wantFile(t, stored, "other")
				} else if err != nil {
					t.Errorf("got %v", err)
				} else if !isCrypt {
					bucket.wantFile(t, stored, "")
				}
			})
		}
	}
}

// Only the server can say that a name is free. rclone also says so if the server does not allow the question, and below a union after
// every error.
func TestUploadNeedsAnAnswerAboutItsName(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		isUnion bool
		status  int
	}{
		"question not allowed": {false, http.StatusMethodNotAllowed},
		"union, refused":       {true, http.StatusForbidden},
		"union, broken":        {true, http.StatusBadGateway},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			source, files := localDisk(t), New(runtime)
			source.write("a", text(200_000))
			looks := 1
			if test.isUnion {
				looks = 2
			}
			bucket := lateStore(t, nil, looks, true, func(int) int { return test.status })
			to := bucket.at("a")
			if test.isUnion {
				c, err := connections.Connection(bucket.id)
				if err != nil {
					t.Fatal(err)
				}
				to.Connection = connect(t, "union", "", map[string]string{"upstreams": bucket.id + ":" + c.Root + " " + memory(t).id + ":"})
			}
			_, err := files.Upload(t.Context(), newUpload(t, files, source.at("a"), to), ignore)
			if want := fmt.Sprintf("the server says %q", http.StatusText(test.status)); err == nil || !strings.HasSuffix(err.Error(), want) {
				t.Errorf("got %v", err)
			}
			bucket.wantFile(t, "a", "other")
		})
	}
}

// The name that the engine knows is not always the one that the server knows, and a list writes some in another way.
func TestUploadFindsTheRightNameInAList(t *testing.T) {
	t.Parallel()
	odd := "\u00fc a+b%41&c=\"d\"<e>?#;.txt"
	if system.GOOS == "windows" { // where no name can have all of them
		odd = "\u00fc a+b%41&c='d'(e)!#;.txt"
	}
	password := map[string]string{"password": obscure.MustObscure("crypt-pass-1")}
	for name, test := range map[string]struct {
		typ     string
		options map[string]string
		before  int
		name    string
	}{
		"a name and a longer one": {before: 1, name: "a"},
		"below a folder":          {before: 1, name: "folder/b/a"},
		"an odd name":             {before: 1, name: odd},
		"alias":                   {typ: "alias", before: 1, name: "a"},
		"crypt":                   {typ: "crypt", options: password, before: 1, name: odd},
		"union":                   {typ: "union", before: 2, name: "a"},
		"combine":                 {typ: "combine", before: 2, name: "a"},
	} {
		for _, other := range []string{"", "other"} {
			t.Run(fmt.Sprintf("%s, taken %t", name, other != ""), func(t *testing.T) {
				t.Parallel()
				source, files, k := localDisk(t), New(runtime), newKeeper(t, manners{before: test.before, locks: true, other: other})
				k.write("a.txt", "longer")
				k.write("folder/b/a.txt", "longer")
				id := k.id
				if test.typ != "" {
					c, err := connections.Connection(k.id)
					if err != nil {
						t.Fatal(err)
					}
					options := map[string]string{"remote": k.id + ":" + c.Root}
					switch test.typ {
					case "union":
						options = map[string]string{"upstreams": k.id + ":" + c.Root + " " + memory(t).id + ":"}
					case "combine":
						options = map[string]string{"upstreams": "bucket=" + k.id + ":" + c.Root + " others=" + memory(t).id + ":"}
					}
					maps.Copy(options, test.options)
					id = connect(t, test.typ, "", options)
				}
				content, err := k.upload(t, files, source, id, test.name)
				if other == "" {
					if err != nil {
						t.Fatalf("got %v (%s)", err, wire.CodeOf(err))
					}
				} else if content = other; err != queue.ErrExists {
					t.Errorf("got %v", err)
				}
				stored := test.name
				k.mu.Lock()
				for name, n := range k.names {
					if n.hasCondition {
						stored = name
					}
				}
				k.mu.Unlock()
				if _, lists := k.asked(stored); lists == 0 {
					t.Error("the engine has not asked for a list")
				}
				if test.typ != "crypt" || other != "" {
					k.wantFile(t, stored, content)
				}
			})
		}
	}
}

// While a file is sent in parts, no upload with the condition is on its way to its name, and with chunker there is none at all: it gives
// the file its name with a copy. So nothing can keep the name from the engine, and the upload just waits for the look, however fast the
// other answers are. A file that somebody has stored meanwhile stays.
func TestUploadWaitsForASlowLook(t *testing.T) {
	t.Parallel()
	source, files := localDisk(t), New(runtime)
	source.write("a", text(11<<20))
	for name, test := range map[string]struct {
		wrapper   map[string]string
		isAllSlow bool
	}{
		"slow server":       {nil, true},
		"chunker, one slow": {map[string]string{"chunk_size": "1Mi"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var isUploading atomic.Bool
			var once sync.Once
			answered := make(chan struct{})
			options := map[string]string{"upload_cutoff": "5Mi", "chunk_size": "5Mi", "upload_concurrency": "1"}
			bucket := s3Bucket(t, options, func(root string, next http.Handler, w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Query().Get("max-keys") == "1":
					t.Error("nothing keeps the name, and the engine asks for a list")
				case r.Method == http.MethodPost && r.URL.Query().Has("uploadId"):
					// The one behind this server knows the condition. Without the other file, it replaces it all the same.
					if err := os.Remove(filepath.Join(root, "a")); err != nil && !os.IsNotExist(err) {
						t.Error(err)
					}
				case r.Method == http.MethodPut && r.ContentLength > 1000:
					isUploading.Store(true)
				case r.Method != http.MethodHead || !isUploading.Load():
				case strings.HasSuffix(r.URL.Path, "/a"):
					isFirst := false
					once.Do(func() {
						isFirst = true
						if err := os.WriteFile(filepath.Join(root, "a"), []byte("other"), 0o600); err != nil {
							t.Error(err)
						}
						time.Sleep(4 * time.Second)
					})
					if next.ServeHTTP(w, r); isFirst {
						close(answered)
					}
					return
				case test.isAllSlow:
					select {
					case <-answered:
					case <-r.Context().Done():
						return
					}
				}
				next.ServeHTTP(w, r)
			})
			to := bucket.id
			if test.wrapper != nil {
				c, err := connections.Connection(bucket.id)
				if err != nil {
					t.Fatal(err)
				}
				wrapper := map[string]string{"remote": bucket.id + ":" + c.Root}
				maps.Copy(wrapper, test.wrapper)
				to = connect(t, "chunker", "", wrapper)
			}
			u := newUpload(t, files, source.at("a"), wire.Location{Connection: to, Path: "a"})
			if _, err := files.Upload(t.Context(), u, ignore); err != queue.ErrExists {
				t.Errorf("got %v", err)
			}
			if err := files.Discard(t.Context(), u); err != nil {
				t.Error(err)
			}
			bucket.wantFile(t, "a", "other")
		})
	}
}
