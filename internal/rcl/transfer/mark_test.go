package transfer

import (
	"context"
	"errors"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
)

// The queue looks for the marker under the name that it has chosen, and Discard deletes it.
func TestMark(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	server, _ := sftpServer(t, testssh.Config{})
	const name = "fb-marker.partial"
	for kind, to := range map[string]*target{
		"local": localDisk(t), "sftp": server, "webdav": webDAV(t, nil), "ftp": ftpServer(t, ftpConfig{hidesDots: true}),
	} {
		if err := files.MakeFolder(t.Context(), to.at("dir")); err != nil {
			t.Fatal(err)
		}
		to.write("dir/file", "content")
		u := queue.Upload{Item: "marker", Target: to.at("dir/" + name)}
		for range 2 { // the first answer can have been lost
			if err := files.Mark(t.Context(), u); err != nil {
				t.Fatalf("%s: %v", kind, err)
			}
			to.wantFile(t, "dir/"+name, markText)
		}
		if e, err := files.Stat(t.Context(), u.Target); err != nil || e.Path != u.Target.Path {
			t.Errorf("%s: %+v, %v", kind, e, err)
		}
		for range 2 {
			if err := files.Discard(t.Context(), u); err != nil {
				t.Errorf("%s: %v", kind, err)
			}
			to.wantNone(t, "dir/"+name)
		}
		to.wantFile(t, "dir/file", "content")

		// It must not make the target folder on the disk below, nor write after everybody has gone.
		if err := files.Mark(t.Context(), queue.Upload{Item: "marker", Target: to.at("gone/" + name)}); err == nil {
			t.Errorf("%s: there is no such folder", kind)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := files.Mark(ctx, u); err == nil {
			t.Errorf("%s: it was too late", kind)
		}
		to.wantNone(t, "gone", "dir/"+name)
	}
	for kind, to := range map[string]*target{"memory": memory(t), "s3": s3Bucket(t, nil, nil)} {
		if err := files.Mark(t.Context(), queue.Upload{Item: "marker", Target: to.at("dir/" + name)}); !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("%s: %v", kind, err)
		}
	}
	if len(files.items) != 0 {
		t.Errorf("%d uploads are remembered", len(files.items))
	}
}
