package transfer

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
)

// These answers to a DELETE look like a success to rclone, but the temporary file is still there.
func TestDiscardWhenNothingWasDeleted(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusMultiStatus, http.StatusFound, http.StatusTemporaryRedirect} {
		var works atomic.Bool
		to := webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool {
			if r.Method != http.MethodDelete || works.Load() {
				return false
			}
			w.Header().Set("Location", "/")
			w.WriteHeader(status)
			return true
		})
		files := New(runtime)
		u := queue.Upload{Item: "i1", Target: to.at("a")}
		if err := files.Mark(t.Context(), u); err != nil {
			t.Fatal(err)
		}
		if err := files.Discard(t.Context(), u); err == nil {
			t.Errorf("%d: the file is said to be gone", status)
		}
		to.wantFile(t, partial(u), markText)
		works.Store(true)
		if err := files.Discard(t.Context(), u); err != nil {
			t.Error(err)
		}
		to.wantNone(t, partial(u))
	}
}
