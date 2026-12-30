package fusefront

import (
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A program saves a file that is there when the kernel looks, and has gone when it opens it, because another program has just given it another name or
// deleted it. On every disk, a new file is there then.
func TestOpenMakesWhatHasJustGone(t *testing.T) {
	w := newWritable("x")
	s := mountView(t, w)
	release := w.hold("open x")
	w.fail("open x")(wire.Errorf(wire.CodePathNotFound, "x"))
	go func() {
		<-w.waiting
		w.mu.Lock()
		delete(w.files, "x")
		w.mu.Unlock()
		w.fail("open x")(nil)
		release()
	}()
	s.want(`(echo new >$M/x) 2>&1; cat $M/x`, "new")
	s.want(`cat $M/gone 2>&1 | grep -o "No such file.*"`, "No such file or directory")
}
