package acceptance

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
)

// A folder of a drive is compared with one of a server, in both directions, with paths as people write them on Windows. The tests of the other systems have
// all the rest, see jobs_test.go: here are the names, the paths, and files that a program keeps for itself.
func TestDriveComparedWithAServer(t *testing.T) {
	needDrives(t)
	e := start(t)
	server := testssh.Start(t, testssh.Config{})
	for _, folder := range []string{"/backup", "/backup/old", "/site"} {
		server.Mkdir(folder)
	}
	server.WriteFile("/backup/old/only here.txt", "only here")
	id := e.add(server.Options())
	source := filepath.Join(t.TempDir(), "Original")
	write := func(folder, name, content string) {
		t.Helper()
		full := filepath.Join(folder, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range map[string]string{"Größe.txt": "with an accent", "sub/deep/a.txt": "a", "sub/b.txt": "b"} {
		write(source, name, content)
	}
	run := func(code int, args []string, texts ...string) {
		t.Helper()
		said, got := e.run(args...)
		if got != code {
			t.Errorf("%q ended with code %d, want %d: %s", args, got, code, said)
		}
		wantTexts(t, strings.Join(args, " "), said, texts...)
	}
	// want looks at the server without the trash there.
	want := func(when string, files map[string]string) {
		t.Helper()
		got := server.Tree("/backup")
		for name := range got {
			if strings.Contains(name, "filebridge-trash") || strings.HasSuffix(name, "/") {
				delete(got, name)
			}
		}
		if len(got) != len(files) {
			t.Errorf("%s the server has %q, want %q", when, got, files)
		}
		for name, content := range files {
			if got[name] != content {
				t.Errorf("%s the server has %q as %q, want %q", when, got[name], name, content)
			}
		}
	}

	run(4, []string{"compare", source, id + ":backup", "--delete-extra", "--only-look"}, "3 new files: copy them to backup (server)", "delete it there")
	// Another case, and slashes: it is the same folder.
	other := filepath.ToSlash(strings.ToLower(source[:1]) + strings.ToUpper(source[1:]))
	run(1, []string{"compare", source, other}, "are the same folder, or one is inside of the other")
	run(1, []string{"compare", source, source + `\sub`}, "are the same folder, or one is inside of the other")

	run(0, []string{"jobs", "add", "Backup", source, id + ":backup", "--delete-extra"}, "The job “Backup” is there.")
	run(4, []string{"run", "Backup", "--yes"}, "3 new files", "it stays") // nobody has said that the last one may go
	want("after the first run", map[string]string{"Größe.txt": "with an accent", "sub/deep/a.txt": "a", "sub/b.txt": "b", "old/only here.txt": "only here"})

	// A program has a file for itself alone, as many of them do on Windows. It has failed in this run, and the next one copies it.
	write(source, "sub/b.txt", "a longer version")
	write(source, "new.txt", "new")
	if err := os.Remove(filepath.Join(source, "sub", "deep", "a.txt")); err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(filepath.Join(source, "sub", "b.txt"))
	if err != nil {
		t.Fatal(err)
	}
	held, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	run(1, []string{"run", "Backup", "--yes"}, "b.txt")
	if err := windows.CloseHandle(held); err != nil {
		t.Fatal(err)
	}
	want("while a program has a file for itself,", map[string]string{"Größe.txt": "with an accent", "sub/b.txt": "b", "new.txt": "new", "old/only here.txt": "only here"})
	run(4, []string{"run", "Backup", "--yes"}, "1 changed file")
	want("afterwards", map[string]string{"Größe.txt": "with an accent", "sub/b.txt": "a longer version", "new.txt": "new", "old/only here.txt": "only here"})

	// The other way round: no disk of Windows can have a file with the name of a device.
	server.WriteFile("/site/aux.txt", "a device")
	server.WriteFile("/site/what?.txt", "a question mark")
	server.WriteFile("/site/ok.txt", "ok")
	target := filepath.Join(t.TempDir(), "Copy")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	run(0, []string{"jobs", "add", "Site", id + ":site", target, "--delete-extra"}, "Site")
	run(4, []string{"run", "Site", "--yes"}, "aux.txt", "2 new files")
	for name, content := range map[string]string{"ok.txt": "ok", "what？.txt": "a question mark"} {
		if got, err := os.ReadFile(filepath.Join(target, name)); err != nil || string(got) != content {
			t.Errorf("%s has %q, %v", name, got, err)
		}
	}
	run(4, []string{"run", "Site", "--yes"}, "2 files are the same", "aux.txt")
}
