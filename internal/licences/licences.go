// Package licences has the terms of the software of others that is in this program. scripts/release.sh writes them down for each
// system, from what is linked there, before it builds the program for it. See docs/release.md.
package licences

import (
	"compress/gzip"
	"embed"
	"fmt"
	"io"
	"io/fs"
	"strings"
)

// Built is the file in the folder "built" with all texts for one system.
const Built = "licences.txt.gz"

//go:embed all:built
var built embed.FS

//go:embed reviewed.txt
var reviewed string

// missing is for a program that somebody has built for himself.
const missing = `This program was not built as a release, so it does not have the texts of the licences of others. They are in the files of each
release. This is the list of what can be in it, for all systems, with the names of the licences:

`

// Text returns the terms of everything of others in this program. isWhole is false if they are only named.
func Text() (text string, isWhole bool, err error) {
	return read(built)
}

func read(files fs.FS) (string, bool, error) {
	f, err := files.Open("built/" + Built)
	if err != nil {
		return missing + names(reviewed), false, nil
	}
	defer f.Close()
	unpacked, err := gzip.NewReader(f)
	if err != nil {
		return "", false, err
	}
	text, err := io.ReadAll(unpacked)
	return string(text), true, err
}

// names is the reviewed list without its comments and its last column, which is for the test.
func names(list string) string {
	var out strings.Builder
	for line := range strings.Lines(list) {
		if fields := strings.Fields(line); len(fields) == 3 && !strings.HasPrefix(line, "#") {
			fmt.Fprintf(&out, "  %s: %s\n", fields[0], strings.ReplaceAll(fields[1], ",", ", "))
		}
	}
	return out.String()
}
