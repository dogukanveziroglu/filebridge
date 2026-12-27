package transfer

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// MinIO answers nothing about a name while an upload to it runs, not even to the engine that looks at it before it sends the end
// of the file. The upload has to come to its end all the same, and only the first ones may have to find that out. One that has
// failed says nothing about the server, and a single question that gets lost does not either.
func TestUploadWhereItsNameIsLocked(t *testing.T) {
	t.Parallel()
	var isLosing, isLocking, isFull atomic.Bool
	var lost atomic.Int32 // so many questions about a name that nobody has get no answer
	var mu sync.Mutex
	type name struct {
		looks        int
		begun, ended chan struct{} // of the upload
	}
	names := map[string]*name{} // by the path
	of := func(path string) *name {
		if names[path] == nil {
			names[path] = &name{begun: make(chan struct{}), ended: make(chan struct{})}
		}
		return names[path]
	}
	bucket := s3Bucket(t, nil, func(_ string, next http.Handler, w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n := of(r.URL.Path)
		if r.Method == http.MethodHead {
			n.looks++
		}
		looks := n.looks
		mu.Unlock()
		before := 1 // so many looks come before the upload
		if strings.HasSuffix(r.URL.Path, "/combined") {
			before = 2
		}
		switch {
		case r.Method == http.MethodPut && r.Header.Get("If-None-Match") != "":
			close(n.begun)
			defer close(n.ended)
			if isFull.Load() {
				http.Error(w, "full", http.StatusInsufficientStorage)
				return
			}
		case strings.HasSuffix(r.URL.Path, ".partial"):
			if lost.Add(-1) >= 0 {
				<-r.Context().Done()
				return
			}
		case r.Method == http.MethodHead && looks == before+1 && isLosing.Load():
			<-r.Context().Done()
			return
		case r.Method == http.MethodHead && looks > before && isLocking.Load():
			for _, event := range []chan struct{}{n.begun, n.ended} {
				select {
				case <-event:
				case <-r.Context().Done():
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
	source, files := localDisk(t), New(runtime)
	upload := func(name string, to wire.Location) (string, error) {
		t.Helper()
		content := name + text(200_000) // the server hears of it before the end is sent
		source.write(name, content)
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		_, err := files.Upload(ctx, newUpload(t, files, source.at(name), to), ignore)
		return content, err
	}
	looks := func(name string, isRefused bool) int {
		t.Helper()
		content, err := upload(name, bucket.at(name))
		if (err != nil) != isRefused {
			t.Fatalf("%s: got %v (%s)", name, err, wire.CodeOf(err))
		}
		if !isRefused {
			bucket.wantFile(t, name, content)
		}
		mu.Lock()
		defer mu.Unlock()
		for path, n := range names {
			if strings.HasSuffix(path, "/"+name) {
				return n.looks
			}
		}
		t.Fatalf("%s: nobody has looked", name)
		return 0
	}
	all := looks("free", false)
	isLosing.Store(true)
	if n := looks("lost", false); n != all+1 {
		t.Errorf("after a question that was lost, the engine looks %d times, want %d", n, all+1)
	}
	isLosing.Store(false)
	if n := looks("after-that", false); n != all {
		t.Errorf("after an upload with a lost question, the engine looks %d times, want %d", n, all)
	}
	isLocking.Store(true)
	isFull.Store(true)
	_ = looks("refused", true)
	isFull.Store(false)
	// What other members of a connection do with their names does not matter.
	c, err := connections.Connection(bucket.id)
	if err != nil {
		t.Fatal(err)
	}
	chunks := connect(t, "chunker", "", map[string]string{"remote": memory(t).id + ":chunks", "chunk_size": "1Mi"})
	both := connect(t, "combine", "", map[string]string{"upstreams": "bucket=" + bucket.id + ":" + c.Root + " chunks=" + chunks + ":"})
	content, err := upload("combined", wire.Location{Connection: both, Path: "bucket/combined"})
	if err != nil {
		t.Fatal(err)
	}
	bucket.wantFile(t, "combined", content)
	lost.Store(1)
	// The answer that comes at the end can be too late for the engine, if the computer is busy.
	n := all + 1
	for i := 0; n == all+1 && i < 20; i++ {
		if n = looks(fmt.Sprint("locked-", i), false); i == 0 && n != all+1 {
			t.Errorf("after an upload that was refused, the engine looks %d times, want %d", n, all+1)
		}
	}
	if next := looks("last", false); n != all-1 || next != n {
		t.Errorf("the engine looks %d times and then %d times, want %d", n, next, all-1)
	}
}

// A server that is only slow may not know the condition for the name. So the upload waits for the look, and a file that somebody has
// stored meanwhile stays. chunker gives the file its name with a copy, for which there is no condition at all, so there it does not
// matter how fast the other answers are.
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
						time.Sleep(4 * answersWhileItUploads)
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
