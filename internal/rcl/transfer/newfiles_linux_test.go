package transfer

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"

	"github.com/rclone/rclone/fs/object"
)

// OpenSSH refuses a name that is taken, and does not say why. If that file moves away before the look that follows, the server seems to know no word for a new
// file. Then a name that is given more than once must not be opened without the word: the file gets another one.
func TestPlannedFileRequiresExclusiveOpen(t *testing.T) {
	const id = "abcdefghijklmnopqrstuvwxyz"
	const name = "fb-" + id + ".partial"
	const open = 3 // SSH_FXP_OPEN
	dir := t.TempDir()
	path := filepath.Join(dir, name)
	var opens atomic.Int32
	var isThere atomic.Bool
	to := trusted(t, testssh.Config{Dir: dir, Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
		if packet[4] == open && bytes.Contains(packet, []byte(name)) && opens.Add(1) == 1 {
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Error(err)
			}
			isThere.Store(true)
		}
		return testssh.Fate{}
	}, OnAnswer: func(request byte, packet []byte) []byte {
		if request == open && isThere.CompareAndSwap(true, false) {
			if err := os.Rename(path, path+".moved"); err != nil {
				t.Error(err)
			}
		}
		return packet
	}})
	_, err := New(runtime).NewFile(queue.WithNewFileItem(t.Context(), id), to.at("planned"), []byte("expected"))
	if err != nil || opens.Load() != 1 {
		t.Fatalf("opened the temporary file %d times, got %v", opens.Load(), err)
	}
	wantTree(t, to.root, map[string]string{name + ".moved": "", "planned": "expected"})
}

// While the temporary file is open another program can move it and reuse its name.
// A failed read must leave the replacement alone, even if the caller knows the name.
func TestPlannedFileAfterWriteFailure(t *testing.T) {
	for _, server := range []string{"local", "sftp", "smb"} {
		t.Run(server, func(t *testing.T) {
			var to *target
			switch server {
			case "local":
				to = localDisk(t)
			case "sftp":
				to = openSSH(t, nil)
			case "smb":
				to = smbShare(t, "data", nil)
			}
			const id = "abcdefghijklmnopqrstuvwxyz"
			const other = "belongs to another program"
			name := partial(queue.Upload{Item: id, Target: to.at("planned")})
			path := filepath.Join(to.root, name)
			var replaced atomic.Bool
			in := readerFunc(func([]byte) (int, error) {
				if err := os.Rename(path, path+".moved"); err != nil {
					return 0, err
				}
				if err := os.WriteFile(path, []byte(other), 0o600); err != nil {
					return 0, err
				}
				replaced.Store(true)
				return 0, io.ErrUnexpectedEOF
			})
			ctx := queue.WithNewFileItem(t.Context(), id)
			err := runtime.UseSoon(ctx, to.id, func(ctx context.Context, b *rcl.Backend) error {
				src := newSource(ctx, object.NewMemoryObject(name, time.Now(), []byte("expected")), b, id)
				_, err := newFiles(ctx, b, "", 0, &item{}, src).Put(ctx, in, src)
				return err
			})
			if err == nil || !replaced.Load() {
				t.Fatalf("replacement happened %t, upload error %v", replaced.Load(), err)
			}
			to.wantFile(t, name, other)
		})
	}
}

// Some servers have no word for a new file, and refuse the one that is meant for it. A fixed name is not safe there. So the file gets a fresh one, as every
// new file did before, and nothing is left when that has worked or failed.
func TestPlannedFileAtSimpleServers(t *testing.T) {
	const id = "abcdefghijklmnopqrstuvwxyz"
	planned := queue.WithNewFileItem(t.Context(), id)
	t.Run("sftp", func(t *testing.T) {
		const open, create, exclusive = 3, 0x08, 0x20
		dir := t.TempDir()
		var refuses atomic.Bool
		to := trusted(t, testssh.Config{Dir: dir, Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
			if packet[4] != open {
				return testssh.Fate{}
			}
			if flags := packet[9+4+int(packet[12])+3]; flags&create != 0 && flags&exclusive != 0 {
				refuses.Store(true)
				copy(packet[bytes.LastIndex(packet, []byte("fb-")):], "no-") // the program makes that one, and nobody hears of it
			}
			return testssh.Fate{}
		}, OnAnswer: func(request byte, packet []byte) []byte {
			if request != open || !refuses.CompareAndSwap(true, false) {
				return packet
			}
			others, _ := filepath.Glob(filepath.Join(dir, "no-*"))
			for _, other := range others {
				_ = os.Remove(other)
			}
			return slices.Concat([]byte{0, 0, 0, 17, 101}, packet[5:9], []byte{0, 0, 0, 4, 0, 0, 0, 0, 0, 0, 0, 0}) // a status: it has failed
		}})
		if _, err := New(runtime).NewFile(planned, to.at("planned"), []byte("expected")); err != nil {
			t.Error(err)
		}
		wantTree(t, to.root, map[string]string{"planned": "expected"})
	})
	for _, status := range []int{http.StatusBadRequest, http.StatusPreconditionFailed, http.StatusNotImplemented} {
		t.Run(fmt.Sprintf("webdav %d", status), func(t *testing.T) {
			to := webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool {
				if r.Method != http.MethodPut || r.Header.Get("If-None-Match") == "" {
					return false
				}
				w.WriteHeader(status)
				return true
			})
			if _, err := New(runtime).NewFile(planned, to.at("planned"), []byte("expected")); err != nil {
				t.Error(err)
			}
			wantTree(t, to.root, map[string]string{"planned": "expected"})
		})
	}
}
