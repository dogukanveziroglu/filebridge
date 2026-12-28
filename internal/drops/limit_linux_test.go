package drops

import (
	"strings"
	"syscall"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A write ends in the middle, as on a full disk. The file is not whole until the same piece has worked, also if it was before.
func TestWriteThatFails(t *testing.T) {
	w := newWorld(t)
	id := w.begin(2)
	// The limit is for the whole program, and it writes a log of its files for "go test". So it is far above the size of that.
	begin := strings.Repeat("x", 1<<20)
	piece := func(from int, content string) error {
		return w.Write(t.Context(), id, piece(1, "a", int64(from), int64(len(begin)+9)), []byte(content))
	}
	after := func(from int, content string) error { return piece(len(begin)+from, content) }
	limited := func(try func() error) error {
		var before syscall.Rlimit
		w.must(syscall.Getrlimit(syscall.RLIMIT_FSIZE, &before))
		w.must(syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: uint64(len(begin) + 4), Max: before.Max}))
		defer func() { w.must(syscall.Setrlimit(syscall.RLIMIT_FSIZE, &before)) }()
		return try()
	}
	w.must(piece(0, begin+"abc"))
	want(t, "a new piece", limited(func() error { return after(3, "def") }), wire.CodeCannotWrite)
	want(t, "the one behind it", after(6, "ghi"), wire.CodeChanged)
	w.must(after(3, "def"))
	w.must(after(6, "ghi"))
	want(t, "a late piece", limited(func() error { return after(3, "def") }), wire.CodeCannotWrite)
	_, err := w.Send(t.Context(), id, 1)
	want(t, "the file has another time now", err, wire.CodeChanged)
	w.must(after(3, "def"))
	w.must(after(6, "ghi"))
	w.has("in the end", id, map[string]string{"a": begin + "abcdefghi"})
	_, err = w.Send(t.Context(), id, 1)
	w.must(err)
}
