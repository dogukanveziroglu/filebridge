package transfer

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/config/obscure"
)

func pathsOf(list wire.Listing) []string {
	paths := []string{}
	for _, e := range list.Entries {
		paths = append(paths, string(e.Kind)+" "+e.Path)
	}
	return paths
}

// The list of a large folder comes in parts, and every name is there once.
func TestLargeFolder(t *testing.T) {
	t.Parallel()
	const count = 2345
	for name, place := range map[string]func(t testing.TB) *target{
		"OpenSSH": func(t testing.TB) *target { return openSSH(t, nil) }, "smb": func(t testing.TB) *target { return smbShare(t, "data", nil) },
		"ftp": func(t testing.TB) *target { return ftpServer(t, ftpConfig{}) }, "ftp with facts": func(t testing.TB) *target { return ftpServer(t, ftpConfig{facts: "proftpd"}) },
		"vsftpd": func(t testing.TB) *target { return realFTP(t, "vsftpd", "") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			at, want := place(t), []string{}
			for i := range count {
				file := filepath.Join(at.root, "large", fmt.Sprintf("%05d", i))
				kind, err := "file", error(nil)
				if i%1000 == 7 {
					kind, err = "folder", os.MkdirAll(file, 0o700)
				} else {
					at.write(fmt.Sprintf("large/%05d", i), "x")
				}
				if err != nil {
					t.Fatal(err)
				}
				want = append(want, fmt.Sprintf("%s large/%05d", kind, i))
			}
			c, err := connections.Connection(at.id)
			if err != nil {
				t.Fatal(err)
			}
			lens := connect(t, "crypt", "", map[string]string{
				"remote": at.id + ":" + c.Root, "password": obscure.MustObscure("crypt-pass-1"), "filename_encryption": "off", "suffix": "none", "directory_name_encryption": "false",
			})
			files := New(runtime)
			for _, at := range []wire.Location{at.at("large"), {Connection: lens, Path: "large"}} {
				list, err := files.List(t.Context(), at)
				if err != nil {
					t.Fatal(err)
				}
				if at.Connection == lens {
					// The files are too short for this lens, which leaves them out, but it shows every folder.
					want = slices.DeleteFunc(slices.Clone(want), func(line string) bool { return line[:4] == "file" })
					list.Entries = slices.DeleteFunc(list.Entries, func(e wire.Entry) bool { return e.Kind == wire.File })
				}
				if got := pathsOf(list); !slices.Equal(got, want) {
					t.Errorf("got %d names, want %d", len(got), len(want))
				}
			}
		})
	}
}

// If the account may not look into a folder, some FTP servers say nothing about that: the list is empty, or vsftpd shows the folder itself.
// A program that mirrors it would delete its copies.
func TestFolderThatNobodyMayReadOverFTP(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"vsftpd", "proftpd", "pure-ftpd"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			at, files := realFTP(t, kind, ""), New(runtime)
			at.write("photos/a", "A")
			at.write("photos/sub/b", "B")
			at.write("deep/photos/photos/c", "C")
			folder(t, at.root, "empty")
			lens := connect(t, "alias", "", map[string]string{"remote": at.id + ":"})
			for _, mode := range []os.FileMode{0, 0o111, 0o444} {
				if err := os.Chmod(filepath.Join(at.root, "photos"), mode); err != nil {
					t.Fatal(err)
				}
				for _, connection := range []string{at.id, lens} {
					list, err := files.List(t.Context(), wire.Location{Connection: connection, Path: "photos"})
					if code := wire.CodeOf(err); err == nil || code != wire.CodeRemoteDenied && code != wire.CodeRemoteError {
						t.Errorf("with the mode %v: got %q, %v", mode, pathsOf(list), err)
					}
				}
			}
			if err := os.Chmod(filepath.Join(at.root, "photos"), 0o700); err != nil {
				t.Fatal(err)
			}
			for path, want := range map[string][]string{
				"photos": {"file photos/a", "folder photos/sub"}, "empty": {}, "deep/photos": {"folder deep/photos/photos"},
				"deep/photos/photos": {"file deep/photos/photos/c"}, "": {"folder deep", "folder empty", "folder photos"},
			} {
				for range 2 {
					if list, err := files.List(t.Context(), at.at(path)); err != nil || !slices.Equal(pathsOf(list), want) {
						t.Errorf("%q: got %q, %v; want %q", path, pathsOf(list), err, want)
					}
				}
			}
			for path, want := range map[string]wire.Code{"photos/a": wire.CodeNotAFolder, "nothing": wire.CodeRemoteError} {
				_, err := files.List(t.Context(), at.at(path))
				if code := wire.CodeOf(err); code != want && code != wire.CodePathNotFound {
					t.Errorf("%q: got error %v", path, err)
				}
			}
		})
	}
}

// A server that cannot go into a folder at all says nothing about this one with that.
func TestEmptyFolderAtASimpleFTPServer(t *testing.T) {
	t.Parallel()
	for name, answers := range map[string]map[string]string{
		"without CWD": {"CWD": "502 unknown"}, "busy": {"CWD": "450 later"}, "without PWD": {"PWD": "502 unknown"}, "that does not say where it is": {"PWD": "257 here"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			at := ftpServer(t, ftpConfig{before: func(command, _ string) string { return answers[command] }})
			folder(t, at.root, "empty")
			folder(t, at.root, "photos/photos")
			files := New(runtime)
			for path, want := range map[string][]string{"empty": {}, "photos": {"folder photos/photos"}} {
				if list, err := files.List(t.Context(), at.at(path)); err != nil || !slices.Equal(pathsOf(list), want) {
					t.Errorf("%q: got %q, %v", path, pathsOf(list), err)
				}
			}
			source := localDisk(t)
			source.write("a", "A")
			copyTo(t, files, source.at("a"), at.at("empty/a"))
			at.wantFile(t, "empty/a", "A")
		})
	}
}
