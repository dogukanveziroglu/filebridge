// Package foundtest checks what the readers of the settings of other programs give, for their tests with random files.
package foundtest

import (
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
)

// Check fails if somebody could not choose one of the connections, if a text could do something to a terminal, or if a message has a
// password in it.
func Check(t *testing.T, all []found.Connection) {
	t.Helper()
	keys := map[string]bool{}
	for _, c := range all {
		if c.Key == "" || keys[c.Key] || !found.Readable(c.Key) {
			t.Fatalf("the key %q is empty, there twice or not readable", c.Key)
		}
		keys[c.Key] = true
		if c.Start != "" && (strings.HasPrefix(c.Start, "/") || strings.HasSuffix(c.Start, "/") || strings.Contains("/"+c.Start+"/", "/../")) {
			t.Fatalf("%q cannot begin in %q", c.Key, c.Start)
		}
		for name, value := range c.Typed {
			if value == "" || !utf8.ValidString(value) || strings.ContainsFunc(value, unicode.IsControl) {
				t.Fatalf("%q: nobody can have typed %s", c.Key, name)
			}
		}
		blocked := false
		for _, n := range append(c.Notes, c.Lacks...) {
			blocked = blocked || n.Blocks
			if n.Message == "" || !found.Readable(n.Message) {
				t.Fatalf("%q: the message %q", c.Key, n.Message)
			}
			for name, value := range c.Typed {
				// A short one can be a part of a word.
				if len(value) > 12 && strings.Contains(n.Message, value) && !isElsewhere(c, value) {
					t.Fatalf("%q: a message has %s in it: %q", c.Key, name, n.Message)
				}
			}
		}
		if c.Type == "" && !blocked {
			t.Fatalf("%q has no type, and nothing says why", c.Key)
		}
	}
}

// isElsewhere reports whether a text is no secret, because it is also in a part that everybody may see.
func isElsewhere(c found.Connection, value string) bool {
	shown := []string{c.Name, c.Start, c.Note, c.DownloadTo, c.Root}
	for _, option := range c.Options {
		shown = append(shown, option)
	}
	return strings.Contains(strings.Join(append(shown, c.Folder...), "\n"), value)
}
