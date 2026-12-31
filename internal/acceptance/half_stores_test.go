//go:build unix

package acceptance

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// The parts that a store has got are not sent again, and none of them stays there after a copy that was given up, also if the engine was killed.
func TestGoesOnAtRealStores(t *testing.T) {
	if testing.Short() {
		t.Skip("it waits until a half is written down")
	}
	t.Parallel()
	atEachStore(t, func(t *testing.T, e *engine, b *realBucket) {
		here := t.TempDir()
		disk := e.add("local", here, nil)
		b.options["upload_cutoff"] = "5Mi"
		store := e.add("s3", s3test.Bucket, b.options)
		sum := writeFilm(t, filepath.Join(here, "film.mkv"))
		var parts, isCut atomic.Int64
		b.at(func(r *http.Request) {
			if isCut.Load() > 0 {
				panic(http.ErrAbortHandler)
			}
			if r.Method == http.MethodPut {
				parts.Add(max(r.ContentLength, 5<<20))
			}
		})
		e.goesOn(wire.Location{Connection: disk, Path: "film.mkv"}, wire.Location{Connection: store}, syscall.SIGKILL,
			func() { isCut.Store(1) }, func() { isCut.Store(0) }, parts.Load)
		o, err := b.client.GetObject(t.Context(), &s3.GetObjectInput{Bucket: aws.String(s3test.Bucket), Key: aws.String("film.mkv")})
		if err != nil {
			t.Fatal(err)
		}
		if got := hashOf(t, o.Body, nil); got != sum {
			t.Error("the copy has other bytes")
		}

		left := func(key string) int { // MinIO wants all of it
			all, err := b.client.ListMultipartUploads(t.Context(), &s3.ListMultipartUploadsInput{Bucket: aws.String(s3test.Bucket), Prefix: &key})
			if err != nil {
				t.Fatal(err)
			}
			return len(all.Uploads)
		}
		if n := left("film.mkv"); n != 0 {
			t.Errorf("after the copy, the store has %d uploads that have not ended", n)
		}
		if err := os.Rename(filepath.Join(here, "film.mkv"), filepath.Join(here, "film 2.mkv")); err != nil {
			t.Fatal(err)
		}
		var tr wire.Transfer
		n := wire.NewTransfer{Sources: wire.Sources(wire.Location{Connection: disk, Path: "film 2.mkv"}), Target: &wire.Location{Connection: store}, SpeedLimit: 2 * filmSpeed}
		if err := e.do(http.MethodPost, "/v1/transfers", n, &tr); err != nil {
			t.Fatal(err)
		}
		e.await(tr.ID, "on its way", func(tr wire.Transfer) bool { return tr.Bytes.Done > 2*filmSpeed })
		e.stop(syscall.SIGKILL)
		if n := left("film 2.mkv"); n != 1 {
			t.Errorf("after a kill, the store has %d uploads that have not ended", n)
		}
		e.launch()
		e.transfer(http.MethodPost, tr.ID, "/cancel")
		for deadline := time.Now().Add(time.Minute); left("film 2.mkv") > 0; time.Sleep(100 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the parts of a cancelled copy stay in the store")
			}
		}
	})
}

func atEachStore(t *testing.T, test func(t *testing.T, e *engine, b *realBucket)) {
	for name, o := range objectServers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := exec.LookPath(o.program); err != nil {
				t.Skip(err)
			}
			test(t, start(t), o.start(t, s3test.Never, false))
		})
	}
}
