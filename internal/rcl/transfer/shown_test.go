package transfer

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// everyTarget are all kinds of servers of the tests. A real one can be missing on this computer.
func everyTarget() map[string]func(t *testing.T) *target {
	return map[string]func(t *testing.T) *target{
		"local":     func(t *testing.T) *target { return localDisk(t) },
		"sftp":      func(t *testing.T) *target { to, _ := sftpServer(t, testssh.Config{}); return to },
		"openssh":   func(t *testing.T) *target { return openSSH(t, nil) },
		"samba":     func(t *testing.T) *target { return smbShare(t, "data", nil) },
		"webdav":    func(t *testing.T) *target { return webDAV(t, nil) },
		"apache":    func(t *testing.T) *target { return realApache(t).target },
		"ftp":       func(t *testing.T) *target { return ftpServer(t, ftpConfig{hasMinutes: true}) },
		"ftp sizes": func(t *testing.T) *target { return ftpServer(t, ftpConfig{hasSizes: true, hasMinutes: true}) },
		"ftp facts": func(t *testing.T) *target { return ftpServer(t, ftpConfig{facts: "proftpd"}) },
		"vsftpd":    func(t *testing.T) *target { return realFTP(t, "vsftpd", "") },
		"proftpd":   func(t *testing.T) *target { return realFTP(t, "proftpd", "") },
		"pure-ftpd": func(t *testing.T) *target { return realFTP(t, "pure-ftpd", "") },
		"memory":    func(t *testing.T) *target { return memory(t) },
		"s3":        func(t *testing.T) *target { to, _ := objectStore(t, nil); return to },
		"s3 in parts": func(t *testing.T) *target {
			to, _ := objectStore(t, map[string]string{"upload_cutoff": "5M", "chunk_size": "5M"})
			return to
		},
		"rclone's s3": func(t *testing.T) *target { return s3Bucket(t, nil, nil) },
	}
}

// inList returns what the list of a folder says about one name in it.
func inList(t testing.TB, files *Files, at wire.Location) wire.Entry {
	t.Helper()
	listing, err := files.List(t.Context(), wire.Location{Connection: at.Connection, Path: folderOf(at.Path)})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range listing.Entries {
		if e.Path == at.Path {
			return e
		}
	}
	t.Fatalf("%s is not in the list", at.Path)
	return wire.Entry{}
}

// printOf is what a comparison keeps of a file.
func printOf(e wire.Entry) string {
	size, at := "?", "?"
	if e.Size != nil {
		size = fmt.Sprint(*e.Size)
	}
	if e.MTime != nil {
		at = e.MTime.Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("%s %q %s %s %q", e.Kind, e.Path, size, at, e.Stamp)
}

// A run compares a file with what the receipt of its copy has said. If the next list says something else, each file would be copied again and
// again. With and without encryption, and also after somebody has given the file another name.
func TestReceiptShowsWhatListsShow(t *testing.T) {
	t.Parallel()
	for name, make := range everyTarget() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			to, files, disk := make(t), New(runtime), localDisk(t)
			isStore := strings.Contains(name, "s3")
			content := text(3 << 10)
			if name == "s3 in parts" {
				content = text(11 << 20)
			}
			disk.write("a", content)
			at := time.Date(2021, 3, 4, 5, 6, 7, 123456789, time.UTC)
			if err := os.Chtimes(disk.root+"/a", at, at); err != nil {
				t.Fatal(err)
			}
			if err := files.MakeFolder(t.Context(), to.at("docs")); err != nil {
				t.Fatal(err)
			}
			for _, seals := range []password{0, 1} {
				path := fmt.Sprintf("docs/copy ğ %d.bin", seals)
				u := newUpload(t, files, disk.at("a"), to.at(path))
				if seals != 0 {
					u.Turn = turn(0, seals)
				}
				r, err := files.Upload(t.Context(), u, ignore)
				if err == nil {
					err = files.Commit(t.Context(), u, r)
				}
				if err != nil {
					t.Fatal(err)
				}
				if r.Shown == nil {
					t.Fatal("the receipt says nothing")
				}
				shown, listed := r.Shown.Entry(), inList(t, files, to.at(path))
				if printOf(shown) != printOf(listed) {
					t.Errorf("the receipt has %s, and the list %s", printOf(shown), printOf(listed))
				}
				if hasStamp := listed.Stamp != ""; hasStamp != isStore {
					t.Errorf("the stamp is %q", listed.Stamp)
				}
				if name == "s3 in parts" && !strings.HasSuffix(listed.Stamp, "-3") {
					t.Errorf("the stamp of a file in parts is %q", listed.Stamp)
				}
				if isStore || name == "memory" {
					continue // it has no rename
				}
				if err := files.Move(t.Context(), newMove(to, path, path+" moved", wire.File)); err != nil {
					t.Fatal(err)
				}
				moved := inList(t, files, to.at(path+" moved"))
				if moved.Path = path; printOf(moved) != printOf(listed) {
					t.Errorf("after a rename the list has %s, and before %s", printOf(moved), printOf(listed))
				}
			}
		})
	}
}

// The stamps come with the list, and a file that has got another content of the same size has another one.
func TestStampsNeedNoRequest(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	for _, options := range []map[string]string{nil, {"list_version": "1"}, {"list_url_encode": "false"}, {"force_path_style": "false"}} {
		to, server := objectStore(t, options)
		for i := range 1500 { // more than one page
			server.Put(fmt.Sprintf("docs/%04d", i), "one")
		}
		server.Put("docs/a b+c%20ğ", "two")
		if options["force_path_style"] != "" {
			continue // nobody finds bucket.127.0.0.1 here
		}
		server.Requests() // which forgets them
		listing, err := files.List(t.Context(), to.at("docs"))
		if err != nil || len(listing.Entries) != 1501 {
			t.Fatalf("%v: %d entries, %v", options, len(listing.Entries), err)
		}
		stamps := map[string]int{}
		for _, e := range listing.Entries {
			stamps[e.Stamp]++
			if e.Hash != "" || e.Stamp == "" {
				t.Fatalf("%v: %q has the stamp %q and the hash %q", options, e.Path, e.Stamp, e.Hash)
			}
		}
		if len(stamps) != 2 {
			t.Errorf("%v: %d stamps for two contents", options, len(stamps))
		}
		if asked := server.Requests(); len(asked) != 1 || asked["ListObjectsV2"]+asked["ListObjects"] != 2 {
			t.Errorf("%v: the requests are %v, want one list of two pages", options, asked)
		}
		server.Put("docs/0001", "eno")
		if now := inList(t, files, to.at("docs/0001")); now.Stamp == inList(t, files, to.at("docs/0000")).Stamp {
			t.Errorf("%v: another content has the same stamp", options)
		}
	}
}

// A folder of the bucket can be the root of a connection, and all buckets together too.
func TestStampsBelowARoot(t *testing.T) {
	t.Parallel()
	files, disk := New(runtime), localDisk(t)
	disk.write("a", "content")
	_, server := objectStore(t, nil)
	server.Put("2026/may/b", "content")
	for root, folder := range map[string]string{s3test.Bucket + "/2026": "may/", s3test.Bucket: "2026/may/", "": s3test.Bucket + "/2026/may/"} {
		at := func(name string) wire.Location {
			return wire.Location{Connection: connect(t, "s3", root, server.Options()), Path: folder + name}
		}
		b := inList(t, files, at("b"))
		detail, err := files.Detail(t.Context(), at("b"))
		if err != nil || b.Stamp == "" || detail.Stamp != b.Stamp {
			t.Errorf("%q: the list has %+v, and alone it is %+v, %v", root, b, detail, err)
		}
		r := copyTo(t, files, disk.at("a"), at("a"))
		if r.Shown == nil || r.Shown.Stamp != b.Stamp { // the same content
			t.Errorf("%q: the receipt has %+v", root, r.Shown)
		}
		server.Delete("2026/may/a")
	}
}

// Two versions of one name can be in a list then, so nobody can say which stamp is that of the file, and one question does not find an old one.
func TestFactsWithVersionsInTheLists(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	for _, option := range []string{"versions", "version_deleted"} {
		to, _ := objectStore(t, map[string]string{option: "true"})
		facts, err := files.Facts(t.Context(), to.at("docs"))
		if err != nil || facts.Sees != "size" || facts.Proves || facts.Deletes || facts.Replaces || facts.OneByOne {
			t.Errorf("%s: %+v, %v", option, facts, err)
		}
		if _, err := files.Detail(t.Context(), to.at("docs/a")); !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("%s: %v", option, err)
		}
	}
}
