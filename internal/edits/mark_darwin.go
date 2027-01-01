package edits

import (
	"fmt"
	"time"

	"golang.org/x/sys/unix"
)

// marksAsForeign gives a copy the mark that browsers give to what they have loaded, so that macOS warns before it opens it. A disk without such marks takes
// none.
func marksAsForeign(file string) {
	mark := fmt.Sprintf("0081;%08x;filebridge;", time.Now().Unix()) // what the system sets for a download that nobody has opened yet
	_ = unix.Setxattr(file, "com.apple.quarantine", []byte(mark), 0)
}
