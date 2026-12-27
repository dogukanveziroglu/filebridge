package transfer

import (
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// MinIO answers nothing about a name while an upload to it runs, not even to the engine that looks at it before it sends the end
// of the file. The upload has to come to its end all the same, and only one of them may have to find that out. One that has failed
// says nothing about the server.
func TestUploadWhereItsNameIsLocked(t *testing.T) {
	var isLocking, isFull atomic.Bool
	var looked atomic.Int32
	var mu sync.Mutex
	uploads := map[string]chan struct{}{} // by the path; each closes when its upload has ended
	bucket := s3Bucket(t, nil, func(_ string, next http.Handler, w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut && r.Header.Get("If-None-Match") != "":
			ended := make(chan struct{})
			mu.Lock()
			uploads[r.URL.Path] = ended
			mu.Unlock()
			defer func() {
				mu.Lock()
				defer mu.Unlock()
				delete(uploads, r.URL.Path)
				close(ended)
			}()
			if isFull.Load() {
				http.Error(w, "full", http.StatusInsufficientStorage)
				return
			}
		case r.Method == http.MethodHead:
			looked.Add(1)
			time.Sleep(50 * time.Millisecond) // mostly the upload is there before the look then
			mu.Lock()
			ended := uploads[r.URL.Path]
			mu.Unlock()
			if isLocking.Load() && ended != nil {
				select {
				case <-ended:
				case <-r.Context().Done():
					return
				case <-time.After(10 * time.Second):
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
	source, files := localDisk(t), New(runtime)
	looks := func(name string, isRefused bool) int32 {
		t.Helper()
		source.write(name, "this is "+name)
		looked.Store(0)
		_, err := files.Upload(t.Context(), newUpload(t, files, source.at(name), bucket.at(name)), ignore)
		if (err != nil) != isRefused {
			t.Fatalf("%s: got %v (%s)", name, err, wire.CodeOf(err))
		}
		if !isRefused {
			bucket.wantFile(t, name, "this is "+name)
		}
		return looked.Load()
	}
	all := looks("without a lock", false)
	isLocking.Store(true)
	isFull.Store(true)
	_ = looks("refused", true)
	isFull.Store(false)
	if n := looks("first", false); n != all {
		t.Errorf("after one that was refused, the engine looks %d times, want %d", n, all)
	}
	// If the look is faster than the upload itself, it gets its answer, and that one says nothing either.
	n := all
	for i := 0; n == all && i < 20; i++ {
		n = looks(fmt.Sprint("later ", i), false)
	}
	if next := looks("last", false); n != all-1 || next != n {
		t.Errorf("the engine looks %d times and then %d times, want %d", n, next, all-1)
	}
}
