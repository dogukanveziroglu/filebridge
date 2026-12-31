package rcl

import (
	"bytes"
	"context"
	"io"
	"sync"
)

// This file is about how far a long list is. As long as more names come, a list has no time limit, however long all of it takes.

type newsKey struct{}

// news says how many names a list has brought so far. A folder can be read a second time during one call, and nobody wants to hear of fewer
// names then.
type news struct {
	mu   sync.Mutex
	most int64
	said func(names int64)
}

// WithNews returns a context for List. said is called whenever more names have come, one call at a time, with how many there are. That can be
// less than have come, but never more, and the last call can be before the end of the list.
func WithNews(ctx context.Context, said func(names int64)) context.Context {
	return context.WithValue(ctx, newsKey{}, &news{said: said})
}

// more says that a list has brought this many names so far.
func more(ctx context.Context, names int64) {
	n, _ := ctx.Value(newsKey{}).(*news)
	if n == nil || ctx.Err() != nil { // nobody waits for the call any more, and the server has just answered after all
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if names > n.most {
		n.most = names
		n.said(names)
	}
}

// perThousand is a context for the list of a folder on this computer. rclone reads the names and then looks at each file, and says nothing
// before it has all of them, which takes many minutes for a large folder on a slow disk. But before each 1,024 names, it asks the context
// whether it should go on (backend/local/local.go:740). That is also the only place where somebody can stop a folder that never ends, as a program
// that shows one or a broken network drive can have it.
type perThousand struct {
	context.Context
	asked int64
}

func (c *perThousand) Err() error {
	if c.asked++; c.asked > 1 { // so the disk has answered for the last ones
		names := (c.asked-2)*1024 + 1
		if names > int64(maxNames) {
			return errEndless
		}
		progress(c.Context)
		more(c.Context, names)
	}
	return c.Context.Err()
}

// members counts what is in the answer of a WebDAV server while it comes: all of a folder is in one, and the backend reads it only when it has
// ended.
type members struct {
	io.Reader
	ctx   context.Context
	names int64
	tail  []byte // the end of what has come so far, in which the beginning of a word can be
}

// endOfMember is the end of the element for one member of a folder. The name of its namespace is in front of that.
var endOfMember = []byte("response>")

func (m *members) Read(p []byte) (int, error) {
	n, err := m.Reader.Read(p)
	text, found := append(m.tail, p[:n]...), int64(0)
	for {
		at := bytes.Index(text, endOfMember)
		if at < 0 {
			break
		}
		if begin := bytes.LastIndexByte(text[:at], '<'); begin >= 0 && begin+1 < len(text) && text[begin+1] == '/' {
			found++
		}
		text = text[at+len(endOfMember):]
	}
	const longest = 64 // of such a word with its namespace
	m.tail = append([]byte(nil), text[max(0, len(text)-longest):]...)
	if found > 0 {
		m.names += found
		progress(m.ctx)
		more(m.ctx, m.names-1) // one of them is the folder itself
	}
	return n, err
}

// working is an answer that has come already. To understand the list of a million files takes a while, and the server is not silent meanwhile.
type working struct {
	io.Reader
	ctx context.Context
}

func (w *working) Read(p []byte) (int, error) {
	progress(w.ctx)
	return w.Reader.Read(p)
}
