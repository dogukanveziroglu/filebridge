//go:build unix

package engine

import (
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A file in a folder that shows a server comes from the server, and not through the system. Its details have the path of this computer.
func TestContentsInAShownFolder(t *testing.T) {
	n := newShownNAS(t)
	c, at := n.Contents(), n.here("filebridge/NAS/a.txt")
	content := ""
	err := c.Preview(t.Context(), at, wire.Seen{Size: new(int64(len("from the server")))}, "", func(_ wire.Preview, sent []byte) { content = string(sent) })
	if err != nil || content != "from the server" {
		t.Errorf("the preview is %q, %v", content, err)
	}
	if _, part, err := c.Content(t.Context(), at, wire.Seen{}, 5, 8); err != nil || string(part) != "the" {
		t.Errorf("the content is %q, %v", part, err)
	}
	if i, err := c.Info(t.Context(), at, ""); err != nil || i.Name != "a.txt" || i.Path != at.Path || i.Size == nil || *i.Size != 15 {
		t.Errorf("the details are %+v, %v", i, err)
	}
	all, err := n.Volumes().List(t.Context())
	if err != nil || len(all) != 1 {
		t.Fatalf("got %+v, %v", all, err)
	}
	if _, err := n.Volumes().Unmount(t.Context(), all[0].ID, true); err != nil {
		t.Fatal(err)
	}
	for _, seen := range []wire.Seen{{}, {Size: new(int64(15))}} {
		if err := c.Preview(t.Context(), at, seen, "", func(wire.Preview, []byte) { t.Error("there is something to see") }); err == nil {
			t.Error("a folder that shows nothing has a file")
		}
	}
}
