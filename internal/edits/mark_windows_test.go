package edits

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Office opens a file with this mark protected.
func TestMarkOfAForeignFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a.docx")
	writes(t, file, "text")
	marksAsForeign(file)
	if mark, err := os.ReadFile(file + ":Zone.Identifier"); err != nil || !strings.Contains(string(mark), "ZoneId=3") {
		t.Errorf("the mark is %q, %v", mark, err)
	}
	if text, err := os.ReadFile(file); err != nil || string(text) != "text" {
		t.Errorf("the file has %q, %v", text, err)
	}
}

// A program can give another file its name while somebody reads the copy.
func TestReadHoldsUpNobody(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a.txt")
	writes(t, file, "first")
	writes(t, file+".new", "second")
	f, err := openToRead(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := os.Rename(file+".new", file); err != nil {
		t.Errorf("the save of a program has failed: %v", err)
	}
}
