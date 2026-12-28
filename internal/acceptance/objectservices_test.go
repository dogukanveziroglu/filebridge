//go:build unix

package acceptance

import (
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A service that keeps old versions but sets no markers. The first deletion finds that out, and then it goes by copy without
// anybody having to ask again.
func TestObjectStoreWithoutMarkers(t *testing.T) {
	t.Parallel()
	b := inBucket(start(t), func(s *s3test.Switches) { s.Versions, s.NoMarkers = s3test.Enabled, true })
	b.put("docs/a.txt", "docs/folder/b", "docs/other.txt")
	before := b.objects()
	id := b.remove(b.sources("docs/a.txt", "docs/folder")...)
	if got := b.finished(id); got.Files.Done != 2 {
		t.Fatalf("the deletion: %s", summary(got))
	}
	if c := b.check(); c.Trash != wire.WayCopy {
		t.Errorf("the check says %+v", c)
	}
	// Where the try-out was, the old versions of its files stay too, but nothing that anybody can see.
	want := before.after(t, nil)
	for _, entry := range b.inTrash("docs/a.txt", "docs/folder") {
		want = want.after(t, nil, rename{entry.Path, entry.Place})
		if !strings.Contains(entry.Place, ".filebridge-trash/") {
			t.Errorf("the entry is %+v", entry)
		}
	}
	compareTrees(t, "the bucket", b.objects(), want)
	if got := b.finished(b.restore(id)); got.Files.Done != 2 {
		t.Fatalf("the way back: %s", summary(got))
	}
	compareTrees(t, "the bucket", b.objects(), before)
	b.wantTrash(nil)
	entries := b.finished(b.remove(b.sources("docs/a.txt")...))
	if entries.Files.Done != 1 {
		t.Fatalf("the second deletion: %s", summary(entries))
	}
	trash := b.inTrash("docs/a.txt")
	b.gone(b.erase(trash...), trash...)
	compareTrees(t, "the bucket", b.objects(), before.without(t, "docs/a.txt"))
}
