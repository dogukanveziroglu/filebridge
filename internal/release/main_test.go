//go:build unix

package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Two folders with the same files give the same archive, whatever else is different about them.
func TestSameBytes(t *testing.T) {
	at := time.Date(2026, 5, 4, 3, 2, 1, 0, time.UTC)
	for _, kind := range []string{".tar.gz", ".zip"} {
		var archives [2][]byte
		for i := range archives {
			folder := filepath.Join(t.TempDir(), "thing-1.0.0")
			names := []string{"bin/program", "about.txt"}
			for n := range names {
				path := filepath.Join(folder, filepath.FromSlash(names[(n+i)%2]))
				mode := os.FileMode(0o600 | i*0o044)
				if strings.HasPrefix(names[(n+i)%2], "bin/") {
					mode = 0o700 | os.FileMode(i)*0o055
				}
				if err := os.MkdirAll(filepath.Dir(path), 0o700|os.FileMode(i)*0o055); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("what is in "+names[(n+i)%2]), mode); err != nil {
					t.Fatal(err)
				}
			}
			out := filepath.Join(t.TempDir(), "out"+kind)
			if err := pack(out, folder, at); err != nil {
				t.Fatal(err)
			}
			archives[i], _ = os.ReadFile(out)
		}
		if !bytes.Equal(archives[0], archives[1]) {
			t.Errorf("%s: the same files gave two archives", kind)
		}
		var got []string
		if kind == ".zip" {
			r, err := zip.NewReader(bytes.NewReader(archives[0]), int64(len(archives[0])))
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range r.File {
				got = append(got, f.Name)
				if !f.Modified.Equal(at) {
					t.Errorf("%s: %s has the time %s", kind, f.Name, f.Modified)
				}
			}
		} else {
			unpacked, err := gzip.NewReader(bytes.NewReader(archives[0]))
			if err != nil {
				t.Fatal(err)
			}
			for r := tar.NewReader(unpacked); ; {
				h, err := r.Next()
				if err == io.EOF {
					break
				} else if err != nil {
					t.Fatal(err)
				}
				got = append(got, h.Name)
				if want := map[string]int64{"thing-1.0.0/bin/program": 0o755, "thing-1.0.0/about.txt": 0o644}[h.Name]; want != 0 && h.Mode != want || h.Uid != 0 || h.Uname != "" || !h.ModTime.Equal(at) {
					t.Errorf("%s: %+v", kind, h)
				}
			}
		}
		if want := "thing-1.0.0/ thing-1.0.0/about.txt thing-1.0.0/bin/ thing-1.0.0/bin/program"; strings.Join(got, " ") != want {
			t.Errorf("%s: got %q, want %q", kind, got, want)
		}
	}
}

func TestSqueeze(t *testing.T) {
	name, text := filepath.Join(t.TempDir(), "page.1"), strings.Repeat("a page of the manual\n", 1000)
	if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := squeeze(name); err != nil {
		t.Fatal(err)
	}
	packed, err := os.Open(name + ".gz")
	if err != nil {
		t.Fatal(err)
	}
	defer packed.Close()
	r, err := gzip.NewReader(packed)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(r); string(got) != text || err != nil || r.Name != "" || !r.ModTime.IsZero() {
		t.Errorf("%d bytes came back, %v, %+v", len(got), err, r.Header)
	}
	if _, err := os.Stat(name); !os.IsNotExist(err) {
		t.Errorf("the file itself is still there: %v", err)
	}
}

func TestOurLicence(t *testing.T) {
	name, text := filepath.Join(t.TempDir(), "licence"), filepath.Join(t.TempDir(), "LICENSE")
	for _, test := range []struct{ name, text, want, problem string }{
		{"none\n", "", "filebridge itself has no licence yet.", ""},
		{"MIT\n", "", "", "there is no file"},
		{"none\n", "the terms", "", "has to have the name of the licence"},
		{"\n", "the terms", "", "has to have the name of the licence"},
		{"MIT\n", "the terms\n", "filebridge itself has the licence MIT:\n\nthe terms\n", ""},
	} {
		if err := os.WriteFile(name, []byte(test.name), 0o600); err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(text)
		if test.text != "" {
			if err := os.WriteFile(text, []byte(test.text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		got, err := ourLicence(name, text)
		if !strings.HasPrefix(got, test.want) || (err == nil) != (test.problem == "") || err != nil && !strings.Contains(err.Error(), test.problem) {
			t.Errorf("%q and %q: %q, %v", test.name, test.text, got, err)
		}
	}
}
