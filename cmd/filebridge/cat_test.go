package main

import (
	"encoding/binary"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A terminal gets a text with every sign written out that could control it, whatever pieces it comes in.
func TestTextForATerminal(t *testing.T) {
	const text, shown = "Işık 🎉\r\n\tred \x1b[31m, \u202egpj.exe\x07\nend", "Işık 🎉\n\tred \\x1b[31m, \\u202egpj.exe\\x07\nend\n"
	wide := binary.LittleEndian.AppendUint16(nil, 0xfeff)
	for _, u := range utf16.Encode([]rune(text)) {
		wide = binary.LittleEndian.AppendUint16(wide, u)
	}
	for name, content := range map[string]string{"UTF-8": text, "UTF-8 with a mark": "\ufeff" + text, "UTF-16": string(wide)} {
		for size := 1; size <= len(content); size++ {
			var out strings.Builder
			w := &textWriter{to: &out}
			for rest := content; rest != ""; rest = rest[min(size, len(rest)):] {
				if _, err := w.Write([]byte(rest[:min(size, len(rest))])); err != nil {
					t.Fatalf("%s in pieces of %d: %v", name, size, err)
				}
			}
			if err := w.close(); err != nil || out.String() != shown {
				t.Fatalf("%s in pieces of %d: %q, %v", name, size, out.String(), err)
			}
		}
	}
	for name, content := range map[string]string{"a program": "\x7fELF\x00\x01", "Latin-1": "I\xfe\xfdk", "half a letter": "a\xc5"} {
		var out strings.Builder
		w := &textWriter{to: &out}
		_, err := w.Write([]byte(content))
		if err == nil {
			err = w.close()
		}
		if err != errNoText || strings.ContainsAny(out.String(), "\x7f\x00\xfe") {
			t.Errorf("%s: %q, %v", name, out.String(), err)
		}
	}
	var out strings.Builder
	if err := (&textWriter{to: &out}).close(); err != nil || out.String() != "" {
		t.Errorf("an empty file: %q, %v", out.String(), err)
	}
}

func TestInfoLines(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	lines := func(i wire.Info) string {
		var all []string
		for _, line := range infoLines(i) {
			all = append(all, line[0]+": "+line[1])
		}
		return strings.Join(all, "\n")
	}
	got := lines(wire.Info{Entry: wire.Entry{Name: "a", Kind: wire.File, Size: new(int64(2048)), MTime: &at}, Shown: "/srv/a", Owner: "1000", Mode: "rw-------", Hashes: map[string]string{"MD5": "x"}, More: map[string]string{"tier": "COLD", "sha-256": "y"}})
	want := "Name: a\nPlace: /srv/a\nKind: File\nSize: 2.05 kB (2,048 bytes)\nChanged: 2026-12-01 10:00:00\nPermissions: rw-------\nOwner: 1000\nMD5: x\nService says: sha-256: y\nService says: tier: COLD\nNot known: created"
	if got != want {
		t.Errorf("got %s\nwant %s", got, want)
	}
	if got := lines(wire.Info{Entry: wire.Entry{Name: "a", Kind: wire.File}, Encrypted: true}); !strings.HasSuffix(got, "Encrypted: yes, the server has it only in an encrypted form\nNot known: size, changed, created, permissions, owner") {
		t.Errorf("a file of which nobody knows anything: %s", got)
	}
}
