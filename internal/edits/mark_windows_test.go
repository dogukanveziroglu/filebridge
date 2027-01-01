package edits

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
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

// MoveFileEx can refuse to replace an open destination. Once the reader has finished, the same save must work.
func TestReplaceAfterRead(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a.txt")
	writes(t, file, "first")
	writes(t, file+".new", "second")
	f, err := openToRead(file)
	if err != nil {
		t.Fatal(err)
	}
	err = os.Rename(file+".new", file)
	if closeErr := f.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		if got, readErr := os.ReadFile(file); readErr != nil || string(got) != "first" {
			t.Fatalf("the refusal changed the original: %q, %v", got, readErr)
		}
		err = os.Rename(file+".new", file)
	}
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != "second" {
		t.Errorf("the save left %q, %v", got, err)
	}
}
