package autostart

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Every file that filebridge makes for the system has a line about itself in a comment. It shows whether somebody has changed the file, and which
// program is in it.

const sign = "filebridge: "

// about is that line.
type about struct {
	Program string `json:"program"`
	Sum     string `json:"sum"` // of the rest of the file, and the program
}

func sumOf(program, rest string) string {
	sum := sha256.Sum256([]byte(program + "\n" + rest))
	return hex.EncodeToString(sum[:])
}

// signed puts the line into a text, in the place of the only %SIGN% in it.
func signed(program, text string) string {
	before, after, _ := strings.Cut(text, "%SIGN%")
	line, _ := json.Marshal(about{program, sumOf(program, before+after)})            // two texts are never an error
	return before + sign + strings.ReplaceAll(string(line), "--", `-\u002d`) + after // a comment of XML cannot have two of them
}

// programOf returns the program in a text that filebridge has made. isSigned is true if it has the line, and isWhole if nothing was changed since.
func programOf(text string) (program string, isSigned, isWhole bool) {
	before, rest, found := strings.Cut(text, sign+"{")
	if !found {
		return "", false, false
	}
	var a about
	d := json.NewDecoder(strings.NewReader("{" + rest))
	if d.Decode(&a) != nil {
		return "", true, false
	}
	after := ("{" + rest)[d.InputOffset():]
	return a.Program, true, a.Sum == sumOf(a.Program, before+after)
}

// maxFile is more than any of these files has.
const maxFile = 1 << 20

// readOurs returns what is in a file and the program in it, or "" if it is missing. The error is a NotOursError if filebridge has not made it as it is.
func readOurs(path string) (text, program string, err error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", "", nil
	} else if err != nil {
		return "", "", err
	}
	if !info.Mode().IsRegular() { // such as a link to the settings that somebody keeps elsewhere, or to /dev/null, with which systemd never starts it
		return "", "", &NotOursError{Place: path}
	}
	f, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxFile))
	if err != nil {
		return "", "", err
	}
	program, isSigned, isWhole := programOf(string(data))
	if !isWhole {
		return "", "", &NotOursError{Place: path, IsChanged: isSigned}
	}
	return string(data), program, nil
}

// writeOurs writes a file that is missing or that filebridge has made.
func writeOurs(path, text string) error {
	if old, _, err := readOurs(path); err != nil || old == text {
		return err
	}
	folder := filepath.Dir(path)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return err
	}
	// The system takes only names with the right end for its own.
	f, err := os.CreateTemp(folder, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	_, err = io.Copy(f, bytes.NewReader([]byte(text)))
	err = errors.Join(err, f.Chmod(0o644), f.Sync(), f.Close()) // systemd warns about files that others cannot read
	if err == nil {
		_, _, err = readOurs(path) // again, because somebody can have been faster
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

// removeOurs deletes a file that filebridge has made. It is no error if it is missing.
func removeOurs(path string) error {
	text, _, err := readOurs(path)
	if err != nil || text == "" {
		return err
	}
	return os.Remove(path)
}
