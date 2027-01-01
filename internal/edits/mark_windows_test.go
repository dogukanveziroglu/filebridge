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

// Many programs that only show a file keep everybody from deleting it. The engine itself does not.
func TestIsHeld(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a.pdf")
	writes(t, file, "text")
	if isHeld(file) || isHeld(file+" gone") {
		t.Error("nobody has it open")
	}
	ours, err := openToRead(file)
	if err != nil {
		t.Fatal(err)
	}
	if isHeld(file) {
		t.Error("it is open in a way that lets everybody delete it")
	}
	ours.Close()
	name, err := windows.UTF16PtrFromString(file)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !isHeld(file) || hasWriterNow(file) {
		t.Error("a program reads it, and nobody can delete it")
	}
	if err := windows.CloseHandle(h); err != nil {
		t.Fatal(err)
	}
	if isHeld(file) {
		t.Error("the program has closed it")
	}
}
