//go:build unix

package edits

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Only the other program has the file open. It can still write to it after the check.
func TestWriterInAnotherProgram(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a.txt")
	writes(t, file, "first")
	writes(t, file+".other", "first")
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	c := exec.CommandContext(t.Context(), "/bin/cat")
	c.Stdout = f
	in, err := c.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Error(err)
	}
	if !hasWriterNow(file) || hasWriterNow(file+".other") {
		t.Error("only a.txt is open for writing")
	}
	_, err = io.WriteString(in, " second")
	if err := errors.Join(err, in.Close(), c.Wait()); err != nil {
		t.Fatal(err)
	}
	if text, err := os.ReadFile(file); err != nil || string(text) != "first second" || hasWriterNow(file) {
		t.Errorf("the program has closed the file with %q, %v", text, err)
	}
}
