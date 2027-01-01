package cryptomator

import (
	"strings"
	"testing"
)

const theirPassphrase = "correct horse b\u00e4ttery" // NFC, and typed as NFD below

// everything is one thing of each kind that is difficult. The sizes are those around the edges of a part.
func everything() tree {
	long := func(size int) string { return strings.Repeat("long name ", 30)[:size-4] + ".txt" }
	text := func(size int) string {
		b := make([]byte, size)
		for i := range b {
			b[i] = byte(i * 7 / 5 >> (i % 3))
		}
		return string(b)
	}
	tr := tree{
		"empty":                 {File, ""},
		"one byte":              {File, "x"},
		"a part without a byte": {File, text(partSize - 1)},
		"a part":                {File, text(partSize)},
		"a part and a byte":     {File, text(partSize + 1)},
		"two parts":             {File, text(2 * partSize)},
		"large.bin":             {File, text(3<<20 + 17)},
		"\u00fcmlaut composed":  {File, "NFC"},
		"\u015fi\u011f\u0131\u4f60\u597d\U0001f600": {File, "letters"},
		"with \\ : * ? \" < > |":                    {File, "what Windows does not take"},
		".hidden":                                   {File, "."},
		"-begins like an option":                    {File, "-"},
		long(146):                                   {File, "the longest one that is not shortened"},
		long(147):                                   {File, "the first one that is"},
		long(250):                                   {File, text(partSize + 5)},
		"link":                                      {Link, "a part"},
		"link up":                                   {Link, "../somewhere/\u00fc"},
		long(200) + " link":                         {Link, "empty"},
		"empty folder":                              {Directory, ""},
		long(210) + " folder":                       {Directory, ""},
		long(210) + " folder/" + long(180) + " folder":      {Directory, ""},
		long(210) + " folder/" + long(180) + " folder/file": {File, "deep"},
	}
	at := "deep"
	for range 12 {
		tr[at] = thing{kind: Directory}
		tr[at+"/file"] = thing{File, at}
		at += "/deeper"
	}
	return tr
}

// TestTree writes one thing of each kind and reads it again, also after the vault was opened anew.
func TestTree(t *testing.T) {
	both(t, func(t *testing.T, cipher string) {
		s := server{}
		k, err := newKeys(random(keySize), random(keySize))
		if err != nil {
			t.Fatal(err)
		}
		c := config{Format: 8, Longest: usualLongest, Cipher: cipher, ID: newID()}
		v, err := newVault(token{config: c}.info(), k)
		if err != nil {
			t.Fatal(err)
		}
		if err := v.create(t.Context(), s, NewVault{Passphrase: "secret", Welcome: true}, c); err != nil {
			t.Fatal(err)
		}
		want := everything()
		if err := want.write(v, s, v.Root()); err != nil {
			t.Fatal(err)
		}
		want[WelcomeName] = thing{File, WelcomeText}
		v.Lock()
		if v, err = Open(t.Context(), s, "secret"); err != nil {
			t.Fatal(err)
		}
		got, bad := readTree(v, s, v.Root())
		if diff := want.diff(got); diff != "" || len(bad) > 0 {
			t.Errorf("%s\n%v", diff, bad)
		}
		if i := v.Info(); i != (Info{8, cipher, usualLongest, c.ID}) {
			t.Errorf("it says %+v", i)
		}
	})
}
