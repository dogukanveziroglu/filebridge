package transfer

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"golang.org/x/sys/unix"
)

// Another program, such as Samba, has a lease on the new file, and gives it back when it is asked. The upload waits for that.
func TestUploadWhileAnotherProgramHasALease(t *testing.T) {
	t.Parallel()
	to, files, source := localDisk(t), New(runtime), localDisk(t)
	source.write("a", theNew)
	u := newUpload(t, files, source.at("a"), to.at("b"))
	isBack := make(chan struct{})
	var once bool
	if _, err := files.Upload(t.Context(), u, func(p queue.Progress) {
		if p.State != wire.ItemVerifying || once {
			return
		}
		once = true
		f, err := os.OpenFile(filepath.Join(to.root, partial(u)), os.O_RDWR, 0)
		if err != nil {
			t.Error(err)
			return
		}
		// The system refuses it as long as anybody else has the file open, and a program that another test starts has all open files of
		// this one for a moment.
		for start := time.Now(); ; time.Sleep(time.Millisecond) {
			_, err := unix.FcntlInt(f.Fd(), unix.F_SETLEASE, unix.F_WRLCK)
			if err == nil {
				break
			}
			if !errors.Is(err, unix.EAGAIN) || time.Since(start) > 20*time.Second {
				t.Errorf("no lease: %v", err)
				break
			}
		}
		go func() {
			defer close(isBack)
			defer func() { _ = f.Close() }()
			for {
				if kind, err := unix.FcntlInt(f.Fd(), unix.F_GETLEASE, 0); err != nil || kind != unix.F_WRLCK {
					time.Sleep(50 * time.Millisecond)
					return
				}
				time.Sleep(time.Millisecond)
			}
		}()
	}); err != nil {
		t.Error(err)
	}
	if !once {
		t.Fatal("nobody took a lease")
	}
	<-isBack
}
