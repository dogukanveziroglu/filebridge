package transfer

import (
	"context"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
)

// However a stream ends, no server keeps the file open for it.
func TestNoFileStaysOpen(t *testing.T) {
	t.Parallel()
	for name, place := range map[string]func(t testing.TB) *target{
		// The one of OpenSSH does not let anybody see its files.
		"sftp":   func(t testing.TB) *target { return trusted(t, testssh.Config{Dir: t.TempDir()}) },
		"webdav": func(t testing.TB) *target { return webDAV(t, nil) },
		"smb":    func(t testing.TB) *target { return smbShare(t, "data", nil) },
		"vsftpd": func(t testing.TB) *target { return realFTP(t, "vsftpd", "") }, "pure-ftpd": func(t testing.TB) *target { return realFTP(t, "pure-ftpd", "") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const size = 200 << 20 // more than what is on its way
			at, files := place(t), New(runtime)
			at.write("film", "")
			if err := os.Truncate(filepath.Join(at.root, "film"), size); err != nil {
				t.Fatal(err)
			}
			root, err := filepath.EvalSymlinks(at.root)
			if err != nil {
				t.Fatal(err)
			}
			// All these servers run here, with the rights of this user.
			open := func() (n int) {
				names, _ := filepath.Glob("/proc/[0-9]*/fd/*")
				for _, name := range names {
					if to, err := os.Readlink(name); err == nil && to == filepath.Join(root, "film") {
						n++
					}
				}
				return n
			}
			seen := look(t, files, at.at("film"))
			var line sync.WaitGroup
			for i := range 100 {
				line.Go(func() {
					ctx := t.Context()
					if i%5 == 0 {
						soon, cancel := context.WithTimeout(ctx, rand.N(200*time.Millisecond))
						defer cancel()
						ctx = soon
					}
					s, _, err := files.Open(ctx, at.at("film"), seen, rand.Int64N(size))
					if err != nil {
						return
					}
					switch i % 5 {
					case 1:
						_, _ = io.CopyN(io.Discard, s, 2*volume.MostStored)
					case 2:
						_, _ = io.ReadFull(s, make([]byte, volume.FirstPart+rand.IntN(volume.MostStored)))
						s.Rest()
					case 3:
						go func() { _, _ = readAll(s) }()
						time.Sleep(rand.N(20 * time.Millisecond))
					}
					_ = s.Close()
				})
				if i%10 == 9 {
					line.Wait()
				}
			}
			line.Wait()
			s := openAt(t, files, at.at("film"), seen, 0)
			if _, err := io.ReadFull(s, make([]byte, volume.FirstPart+1)); err != nil {
				t.Fatal(err)
			}
			if n := open(); n == 0 {
				t.Fatal("this test does not see the open files")
			}
			awaits(t, "the last stream rests", s.Rests())
			eventually(t, "no file is open", func() bool { return open() == 0 })
			if _, err := readAll(s); err != volume.ErrRests {
				t.Errorf("got error %v, want ErrRests", err)
			}
		})
	}
}
