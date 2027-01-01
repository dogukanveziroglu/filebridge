package transfer

import (
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// text returns n bytes that are different each time.
func text(n int) string {
	const letters = "abcdefghijklmnopqrstuvwxyz012345"
	b := make([]byte, n)
	for i := range b {
		b[i] = letters[rand.IntN(len(letters))]
	}
	return string(b)
}

// Every kind of target, with the way in which it has to be uploaded and proven.
func TestCopy(t *testing.T) {
	t.Parallel()
	source := localDisk(t)
	var downloads atomic.Int64
	plainSFTP, _ := sftpServer(t, testssh.Config{})
	sums, _ := sftpServer(t, testssh.Config{HasSums: true, OnRead: func(string, int64) error {
		downloads.Add(1)
		return nil
	}})
	s3 := s3Bucket(t, map[string]string{"upload_cutoff": "5Mi", "chunk_size": "5Mi"}, func(_ string, next http.Handler, w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && !r.URL.Query().Has("prefix") {
			downloads.Add(1)
		}
		if r.Header.Get("X-Amz-Meta-Md5chksum") != "" {
			t.Error("rclone stores the hash of the source, and would later take it for one of the server")
		}
		if r.Method != http.MethodHead {
			next.ServeHTTP(w, r)
			return
		}
		answer := httptest.NewRecorder()
		next.ServeHTTP(answer, r)
		maps.Copy(w.Header(), answer.Header())
		if size, _ := strconv.Atoi(answer.Header().Get("Content-Length")); size >= 5<<20 {
			w.Header().Set("ETag", `"0123456789abcdef0123456789abcdef-3"`) // as from Amazon, for an upload in parts
		}
		w.WriteHeader(answer.Code)
	})
	dav, mem, disk := webDAV(t, nil), memory(t), localDisk(t)
	const big = 11 << 20 // three parts for S3
	for _, test := range []struct {
		name     string
		target   *target
		direct   bool
		size     int
		verified string
		times    bool // the target keeps modification times
	}{
		{"local", disk, false, 3000, "readback", true},
		{"local, empty", disk, false, 0, "readback", true},
		{"local, large", disk, false, big, "readback", true},
		{"sftp without sums", plainSFTP, false, 3000, "readback", false},
		{"sftp without sums, large", plainSFTP, false, big, "readback", false},
		{"sftp with sums", sums, false, 3000, "hash:md5", false},
		{"sftp with sums, empty", sums, false, 0, "hash:md5", false},
		{"webdav", dav, false, 3000, "readback", false},
		{"webdav, empty", dav, false, 0, "readback", false},
		{"webdav, large", dav, false, big, "readback", false},
		{"memory", mem, true, 3000, "readback", true},
		{"memory, empty", mem, true, 0, "readback", true},
		{"s3", s3, true, 3000, "hash:md5", true},
		{"s3, empty", s3, true, 0, "hash:md5", true},
		{"s3, in parts", s3, true, big, "readback", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			files := New(runtime)
			name, content := fmt.Sprintf("Süß %d.txt", number.Add(1)), text(test.size)
			source.write(name, content)
			changed := time.Date(2020, 3, 4, 5, 6, 7, 0, time.UTC)
			if err := os.Chtimes(filepath.Join(source.root, name), changed, changed); err != nil {
				t.Fatal(err)
			}
			u := newUpload(t, files, source.at(name), test.target.at(name))
			before := downloads.Load()
			var steps []queue.Progress
			r, err := files.Upload(t.Context(), u, func(p queue.Progress) { steps = append(steps, p) })
			if err != nil {
				t.Fatal(err)
			}
			if r.Verified != test.verified || r.Committed != test.direct || r.Size != int64(test.size) || len(r.SHA256) != 64 {
				t.Errorf("receipt %+v", r)
			}
			if n := downloads.Load() - before; strings.HasPrefix(test.verified, "hash") && n != 0 {
				t.Errorf("%d downloads, although the server has a hash", n)
			}
			first, last := steps[0], steps[len(steps)-1]
			if first != (queue.Progress{State: wire.ItemCopying}) || last != (queue.Progress{State: wire.ItemVerifying, Bytes: int64(test.size)}) {
				t.Errorf("progress from %+v to %+v", first, last)
			}
			if !test.direct {
				test.target.wantNone(t, name)
				test.target.wantFile(t, partial(u), content)
			}
			for i := range 2 {
				if err := files.Commit(t.Context(), u, r); err != nil {
					t.Fatalf("Commit: %v", err)
				}
				if n := downloads.Load() - before; i == 0 && strings.HasPrefix(test.verified, "hash") && n != 0 {
					t.Errorf("%d downloads right after the proof", n)
				}
			}
			test.target.wantFile(t, name, content)
			test.target.wantNone(t, partial(u))
			if e, err := files.Stat(t.Context(), test.target.at(name)); err != nil || *e.Size != int64(test.size) ||
				test.times && e.MTime != nil && !e.MTime.Equal(changed) {
				t.Errorf("entry %+v, %v", e, err)
			}
			// A second copy under the same name.
			u = newUpload(t, files, source.at(name), test.target.at(name))
			source.write(name, "other")
			u.Seen, _ = files.Stat(t.Context(), source.at(name))
			_, err = files.Upload(t.Context(), u, ignore)
			wantExists(t, err)
			test.target.wantFile(t, name, content)
			test.target.wantNone(t, partial(u))
			if len(files.items) != 0 {
				t.Errorf("%d uploads are remembered", len(files.items))
			}
		})
	}
}

// Every kind of source, also those without a size.
func TestSources(t *testing.T) {
	t.Parallel()
	disk := localDisk(t)
	sftp, _ := sftpServer(t, testssh.Config{HasSums: true})
	content := text(300_000)
	stream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<a href="file">file</a><a href="empty">empty</a>`)
			return
		}
		if w.(http.Flusher).Flush(); r.Method != http.MethodHead && r.URL.Path == "/file" { // no length
			_, _ = io.WriteString(w, content)
		}
	}))
	t.Cleanup(stream.Close)
	web := connect(t, "http", "", map[string]string{"url": stream.URL})
	// Many servers and proxies take no file without its length. rclone knows which ones do, and keeps such a file here first for all others.
	dav := webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool {
		isStream := r.Method == http.MethodPut && r.ContentLength < 0
		if isStream {
			w.WriteHeader(http.StatusLengthRequired)
		}
		return isStream
	})
	targets := map[string]*target{"local": disk, "sftp": sftp, "webdav": dav, "memory": memory(t), "s3": s3Bucket(t, nil, nil)}
	for name, from := range targets {
		from.write("from "+name, content)
	}
	files := New(runtime)
	for name, to := range targets {
		for source, from := range targets {
			t.Run(source+" to "+name, func(t *testing.T) {
				path := "copy from " + source
				if r := copyTo(t, files, from.at("from "+source), to.at(path)); r.Size != int64(len(content)) {
					t.Errorf("receipt %+v", r)
				}
				to.wantFile(t, path, content)
				from.wantFile(t, "from "+source, content)
			})
		}
		t.Run("stream to "+name, func(t *testing.T) {
			for source, content := range map[string]string{"file": content, "empty": ""} {
				u := queue.Upload{Item: fmt.Sprintf("i%d", number.Add(1)), Source: wire.Location{Connection: web, Path: source}, Target: to.at("stream " + source)}
				r, err := files.Upload(t.Context(), u, ignore)
				if err != nil {
					t.Fatal(err)
				}
				if r.Size != int64(len(content)) || r.Verified == "" {
					t.Errorf("receipt %+v", r)
				}
				if err := files.Commit(t.Context(), u, r); err != nil {
					t.Fatal(err)
				}
				to.wantFile(t, "stream "+source, content)
			}
		})
	}
}
