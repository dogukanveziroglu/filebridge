package transfer

import (
	"fmt"
	"slices"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
)

// Whoever waits for a list or for the content of a large file hears how far it is.
func TestNewsOfListsAndContents(t *testing.T) {
	t.Parallel()
	const names, size = 250, 5 << 20
	for name, make := range everyTarget() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			to, files := make(t), New(runtime)
			if err := files.MakeFolder(t.Context(), to.at("many")); err != nil {
				t.Fatal(err)
			}
			for i := range names {
				to.write(fmt.Sprintf("many/%d", i), "x")
			}
			content := text(size)
			to.write("large", content)
			var heard []int64
			ctx := queue.WithNews(t.Context(), func(soFar int64) { heard = append(heard, soFar) })
			is := func(what string, last int64) {
				t.Helper()
				if len(heard) == 0 || !slices.IsSorted(heard) || heard[len(heard)-1] != last {
					t.Errorf("%s: heard %v, want up to %d", what, heard, last)
				}
				heard = nil
			}
			listing, err := files.List(ctx, to.at("many"))
			if err != nil || len(listing.Entries) != names {
				t.Fatalf("%d entries, %v", len(listing.Entries), err)
			}
			is("a list", names)
			sum, err := files.SHA256(ctx, to.at("large"), inList(t, files, to.at("large")))
			if err != nil || sum != sumOf(content) {
				t.Errorf("the hash is %s, %v", sum, err)
			}
			is("a content", size)
		})
	}
}
