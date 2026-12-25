//go:build unix

package acceptance

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// killsVariable makes the tests that kill the engine at random moments do it more often than ten
// times.
const killsVariable = "FILEBRIDGE_ACCEPTANCE_KILLS"

func kills() int {
	if n, err := strconv.Atoi(os.Getenv(killsVariable)); err == nil {
		return n
	}
	return 10
}

// Whenever the engine is killed, the next one finishes the copy: every file has arrived once
// and as it is, and nothing else is there.
func TestKilledDuringACopy(t *testing.T) {
	t.Parallel()
	source := t.TempDir()
	want := makeTree(t, source, 300, 20<<20)
	for i := range kills() {
		way := []string{"from the disk to a server", "from a server to the disk", "between two servers"}[i%3]
		t.Run(fmt.Sprintf("%s %d", way, i), func(t *testing.T) {
			t.Parallel()
			seed := rand.Uint64()
			t.Logf("seed %d", seed)
			random := rand.New(rand.NewPCG(seed, 0))
			e := start(t)
			target := t.TempDir()
			var from, to string
			if i%3 == 0 {
				from = e.add("local", source, nil)
			} else {
				from = e.addTrusted(testssh.Start(t, testssh.Config{Dir: source}))
			}
			if i%3 == 1 {
				to = e.add("local", target, nil)
			} else {
				to = e.addTrusted(testssh.Start(t, testssh.Config{Dir: target}))
			}
			// If the copy was faster than the kill, it proves nothing, and there is another one.
			for try := 0; ; try++ {
				folder := fmt.Sprintf("try %d", try)
				if err := os.Mkdir(filepath.Join(target, folder), 0o700); err != nil {
					t.Fatal(err)
				}
				id := e.copy("", wire.Location{Connection: to, Path: folder}, wire.Location{Connection: from})
				part := random.Float64()
				e.await(id, "so far", func(tr wire.Transfer) bool {
					// The share that is done, by files and bytes. Reading the folders comes before both.
					return tr.State != wire.TransferActive || part < 0.1 ||
						(float64(tr.Files.Done)/float64(len(want))+float64(tr.Bytes.Done)/float64(max(tr.Bytes.Total, 1)))/2 >= part
				})
				time.Sleep(time.Duration(random.IntN(30)) * time.Millisecond)
				before := e.transfer(http.MethodGet, id, "")
				e.stop(syscall.SIGKILL)
				if before.State != wire.TransferActive && before.State != wire.TransferFinished {
					t.Errorf("before the kill: %+v", before)
				}
				e.launch()
				if before.State == wire.TransferFinished && try < 20 {
					continue
				}
				t.Logf("killed after %d files and %d of %d bytes", before.Files.Done, before.Bytes.Done, before.Bytes.Total)
				after := e.finished(id)
				if after.Files.Done != after.Files.Total || len(after.Warnings) != 0 {
					t.Errorf("after the kill: %+v", after)
				}
				wantTree(t, filepath.Join(target, folder), want)
				return
			}
		})
	}
}
