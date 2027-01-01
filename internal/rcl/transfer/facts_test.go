package transfer

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// What the facts say of a server has to be what it does.
func TestFacts(t *testing.T) {
	t.Parallel()
	for name, make := range everyTarget() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			to, files, disk := make(t), New(runtime), localDisk(t)
			ctx := t.Context()
			facts, err := files.Facts(ctx, to.at("docs"))
			if err != nil {
				t.Fatal(err)
			}
			if err := files.MakeFolder(ctx, to.at("docs")); err != nil {
				t.Fatal(err)
			}
			if again, err := files.Facts(ctx, to.at("docs")); err != nil || again != facts {
				t.Errorf("they were %+v, and are %+v, %v", facts, again, err)
			}

			// A copy, with the time of the original where it has one.
			disk.write("a", "one")
			at := time.Date(2021, 3, 4, 5, 6, 8, 0, time.UTC)
			if err := os.Chtimes(disk.root+"/a", at, at); err != nil {
				t.Fatal(err)
			}
			u := newUpload(t, files, disk.at("a"), to.at("docs/a"))
			r, err := files.Upload(ctx, u, ignore)
			if err == nil {
				err = files.Commit(ctx, u, r)
			}
			if isWritten := err == nil; isWritten != facts.Writes {
				t.Fatalf("writes is %v: %v", facts.Writes, err)
			}
			before := inList(t, files, to.at("docs/a"))
			if facts.OneByOne {
				if before, err = files.Detail(ctx, to.at("docs/a")); err != nil {
					t.Fatal(err)
				}
			}
			switch hasTime := before.MTime != nil && before.MTime.Equal(at); {
			case hasTime != facts.KeepsTimes && name != "ftp sizes" && name != "vsftpd": // which say it only for one file, and nobody can ask for one
				t.Errorf("keeps_times is %v, and the copy is from %v", facts.KeepsTimes, before.MTime)
			case facts.OneByOne && before.Hash == "" && name != "s3 in parts":
				t.Errorf("there is no hash: %+v", before)
			}

			// Another content of the same size, a while later.
			listed := inList(t, files, to.at("docs/a"))
			to.write("docs/a", "two")
			if to.root != "" {
				later := time.Now().Add(-time.Hour)
				if err := os.Chtimes(to.root+"/docs/a", later, later); err != nil {
					t.Fatal(err)
				}
			}
			now, seen := inList(t, files, to.at("docs/a")), "size"
			switch {
			case now.Stamp != listed.Stamp:
				seen = "stamp"
			case now.MTime != nil && listed.MTime != nil && !now.MTime.Equal(*listed.MTime):
				seen = "time"
			}
			if seen != facts.Sees && name != "memory" {
				t.Errorf("a change is seen by the %s, and the facts say %s", seen, facts.Sees)
			}

			// What takes the place of a file, and what can go.
			replaces := queue.Upload{Item: u.Item + "r", Source: disk.at("a"), Target: to.at("docs/a"), Seen: u.Seen, Replaces: true}
			_, err = files.Upload(ctx, replaces, ignore)
			_, isStore := files.Store(ctx, to.at("docs/a")) // where the old one goes first
			if can := err == nil || isStore == nil; can != facts.Replaces {
				t.Errorf("replaces is %v: %v, %v", facts.Replaces, err, isStore)
			}
			for path, kind := range map[string]wire.EntryKind{"docs/a": wire.File, "docs": wire.Folder} {
				if err := files.CanMove(ctx, to.at(path), kind); (err == nil || isStore == nil) != facts.Deletes {
					t.Errorf("deletes is %v: %v, %v", facts.Deletes, err, isStore)
				}
			}

			listing, err := files.List(ctx, to.at("docs"))
			_, detailErr := files.Detail(ctx, to.at("docs/none"))
			if err != nil || (listing.Complete && wire.CodeOf(detailErr) == wire.CodePathNotFound) != facts.Proves {
				t.Errorf("proves is %v, the list is complete: %v, %v, and the answer about one name: %v", facts.Proves, listing.Complete, err, detailErr)
			}
			if err := files.MakeFolder(ctx, to.at("docs/empty")); err != nil {
				t.Fatal(err)
			}
			if listing, err = files.List(ctx, to.at("docs")); err != nil {
				t.Fatal(err)
			}
			hasFolder := false
			for _, e := range listing.Entries {
				hasFolder = hasFolder || e.Name == "empty" && e.Kind == wire.Folder
			}
			if hasFolder != facts.Folders && !strings.Contains(name, "rclone") && name != "memory" {
				t.Errorf("folders is %v", facts.Folders)
			}
			// Names does not ask the server, so it does not know that an SFTP server is a Mac.
			_, isOnMac := to.read("DOCS/a")
			if names, err := files.Names(ctx, to.at("docs")); err != nil || names.IgnoreCase != facts.IgnoreCase && !(isOnMac && facts.IgnoreCase) {
				t.Errorf("ignore_case is %v, and Names says %v, %v", facts.IgnoreCase, names.IgnoreCase, err)
			}
		})
	}
}

// Some options and places change what a connection can do.
func TestFactsOfSomeConnections(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	facts := func(id, path string) queue.Facts {
		t.Helper()
		f, err := files.Facts(t.Context(), wire.Location{Connection: id, Path: path})
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	sftp, server := sftpServer(t, testssh.Config{})
	options := server.Options()
	stored, err := connections.Connection(sftp.id)
	if err != nil {
		t.Fatal(err)
	}
	options["pass"], options["set_modtime"], options["skip_links"] = stored.Options["pass"], "false", "true"
	if f := facts(connect(t, "sftp", "/", options), ""); f.KeepsTimes || f.Proves || !f.Writes || !f.Deletes || f.Sees != "time" {
		t.Errorf("without times and links: %+v", f)
	}
	web := webServer(t, false, map[string]string{"/a": "x"})
	if f := facts(connect(t, "http", "", map[string]string{"url": web.URL}), ""); f.Writes || f.Replaces || f.Deletes || f.Erases || f.Proves {
		t.Errorf("a web server: %+v", f)
	}
	store, _ := objectStore(t, nil)
	all, err := connections.Connection(store.id)
	if err != nil {
		t.Fatal(err)
	}
	buckets := connect(t, "s3", "", all.Options)
	if f := facts(buckets, ""); f.Writes || f.Replaces || f.Deletes || f.Erases {
		t.Errorf("all buckets of a service: %+v", f)
	}
	if f := facts(buckets, "bucket"); !f.Writes || !f.Replaces || !f.Deletes || !f.Erases || !f.Proves || f.Folders || f.Sees != "stamp" {
		t.Errorf("one of them: %+v", f)
	}
	_, err = files.Facts(t.Context(), wire.Location{Connection: sftp.id, Path: "a/../b"})
	wantCode(t, err, wire.CodeBadRequest)
}
