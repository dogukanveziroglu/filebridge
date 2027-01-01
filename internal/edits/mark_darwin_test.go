package edits

import (
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// macOS warns before it opens a file with this mark.
func TestMarkOfAForeignFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a.docx")
	writes(t, file, "text")
	marksAsForeign(file)
	mark := make([]byte, 200)
	n, err := unix.Getxattr(file, "com.apple.quarantine", mark)
	if err != nil || !strings.HasPrefix(string(mark[:n]), "0081;") {
		t.Errorf("the mark is %q, %v", mark[:max(n, 0)], err)
	}
}
