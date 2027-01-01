//go:build unix

package engine

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Many look into files at the same time, most of them leave before their answer, and the server allows only one connection.
func TestContentsOfTheEngine(t *testing.T) {
	folder := t.TempDir()
	large := strings.Repeat("0123456789", 500_000)
	for name, content := range map[string]string{"a.txt": "text", "large.txt": large, "empty": ""} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Mkfifo(filepath.Join(folder, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	server := testssh.Start(t, testssh.Config{Dir: folder})
	options := server.Options()
	connections := store.NewMemory()
	core, err := startCore(rcl.Config{ConfigDir: t.TempDir(), CacheDir: t.TempDir(), Store: connections, Redactor: redact.New(), Logger: slog.New(slog.DiscardHandler)},
		"", t.TempDir(), "", func() []string { return nil })
	if err != nil {
		t.Fatal(err)
	}
	hidden, err := core.(*realCore).runtime.Obscure("sftp", map[string]string{"pass": options["pass"]})
	if err != nil {
		t.Fatal(err)
	}
	options["connections"], options["pass"] = "1", hidden["pass"]
	for id, c := range map[string]store.Connection{"c_ssh": {Type: "sftp", Options: options}, "c_disk": {Type: "local", Root: folder}} {
		c.ID, c.Label = id, id
		if err := connections.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		if err := core.Close(); err != nil {
			t.Error(err)
		}
	})
	c := core.Contents()
	look := func(ctx context.Context, id, path string, seen wire.Seen) (shown wire.Preview, content string, err error) {
		err = c.Preview(ctx, wire.Location{Connection: id, Path: path}, seen, "", func(p wire.Preview, sent []byte) { shown, content = p, string(sent) })
		return shown, content, err
	}
	_, _, err = look(t.Context(), "c_ssh", "a.txt", wire.Seen{})
	if e, _ := errors.AsType[*wire.Error](err); e == nil || e.Code != wire.CodeTrustRequired {
		t.Fatalf("a server that nobody has approved: %v", err)
	} else if err := core.Trust(t.Context(), e.Details.Challenge.ID, wire.DecisionAccept); err != nil {
		t.Fatal(err)
	}

	var all sync.WaitGroup
	for i := range 20 {
		for _, id := range []string{"c_ssh", "c_disk"} {
			all.Go(func() {
				ctx, leave := context.WithCancel(t.Context())
				defer leave()
				isGone := i%4 != 0
				if isGone {
					time.AfterFunc(time.Duration(i)*time.Millisecond, leave)
				}
				shown, content, err := look(ctx, id, "large.txt", wire.Seen{Size: new(int64(len(large)))})
				if err != nil && !isGone || err == nil && (shown.Whole || !strings.HasPrefix(large, content) || len(content) != 256<<10) {
					t.Errorf("%s: %d bytes, %v", id, len(content), err)
				}
			})
		}
	}
	all.Go(func() {
		if sum, err := c.Checksum(t.Context(), wire.Location{Connection: "c_ssh", Path: "large.txt"}, wire.Seen{}); err != nil || sum.SHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(large))) {
			t.Errorf("the checksum: %+v, %v", sum, err)
		}
	})
	all.Wait()

	for _, id := range []string{"c_ssh", "c_disk"} {
		at := func(path string) wire.Location { return wire.Location{Connection: id, Path: path} }
		part, content, err := c.Content(t.Context(), at("large.txt"), wire.Seen{}, 4_999_995, 5_100_000)
		if err != nil || string(content) != "56789" || part.Size != 5_000_000 || part.To != 5_000_000 {
			t.Errorf("%s: the end of a file: %+v, %q, %v", id, part, content, err)
		}
		for name, part := range map[string][2]int64{"beyond the end": {5_000_001, 5_000_002}, "before the beginning": {-1, 1}, "too much": {0, mostContent + 1}, "backwards": {2, 1}} {
			if _, _, err := c.Content(t.Context(), at("large.txt"), wire.Seen{}, part[0], part[1]); wire.CodeOf(err) != wire.CodeBadRequest {
				t.Errorf("%s: %s: %v", id, name, err)
			}
		}
		// Whoever opens a pipe waits until somebody writes into it. A list never shows one as a file, but this can be one by now. At a server, that is
		// like every other answer that does not come.
		pipes := []wire.Seen{{}, {Size: new(int64(0))}, {Size: new(int64(5))}}
		if id == "c_ssh" {
			pipes = pipes[:1]
		}
		for _, seen := range pipes {
			ctx, leave := context.WithTimeout(t.Context(), 10*time.Second)
			if _, content, err := look(ctx, id, "pipe", seen); err == nil || content != "" || ctx.Err() != nil {
				t.Errorf("%s: a pipe: %q, %v", id, content, err)
			}
			leave()
		}
		for _, path := range []string{"", "a.txt/", "../a.txt", "nothing"} {
			if _, _, err := look(t.Context(), id, path, wire.Seen{}); err == nil {
				t.Errorf("%s: %q has a preview", id, path)
			}
		}
		if i, err := c.Info(t.Context(), at(""), ""); err != nil || i.Kind != wire.Folder || i.Name != id {
			t.Errorf("%s itself: %+v, %v", id, i, err)
		}
	}
}
