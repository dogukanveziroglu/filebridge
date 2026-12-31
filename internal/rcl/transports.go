package rcl

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
	_ "unsafe" // for go:linkname

	"github.com/rclone/rclone/fs/fshttp"
)

// FTP, Swift, Azure and Proton Drive take one transport that rclone keeps for the whole process, with its TLS setup and its open connections. This
// file gives each connection one of its own.

// sharesTransport are the providers whose backends take the transport of fshttp.NewTransport. TestWhoSharesTheTransport compares them with
// the source of rclone.
var sharesTransport = []string{"azureblob", "azurefiles", "ftp", "protondrive", "swift"}

// sharedTransport is what fshttp.NewTransport has made and gives everybody.
//
//go:linkname sharedTransport github.com/rclone/rclone/fs/fshttp.transport
var sharedTransport *fshttp.Transport

// taking is held while a backend takes the shared transport.
var taking sync.Mutex

// withOwnTransport runs open, which opens a backend of sharesTransport, so that fshttp.NewTransport makes a new transport for it.
// Nobody else ever gets the same one.
//
// An opening can take minutes, and the others must not wait for its server. So this one gives the turn away as soon as the backend has its
// transport: when it asks the context for something for the first time after that, which every backend does before it connects.
func withOwnTransport(ctx context.Context, open func(ctx context.Context) error) error {
	taking.Lock()
	fshttp.ResetTransport()
	turn := &turn{Context: ctx, before: sharedTransport}
	defer turn.look(true)
	return open(turn)
}

// turn is the context of a backend that takes the shared transport.
type turn struct {
	context.Context
	before *fshttp.Transport
	isOver atomic.Bool
}

func (t *turn) look(isEnd bool) {
	// Only the goroutine that opens the backend comes here before its turn is over, and that has made the transport.
	if t.isOver.Load() || sharedTransport == t.before && !isEnd || !t.isOver.CompareAndSwap(false, true) {
		return
	}
	// Whoever comes without a turn gets a strict one that no connection has.
	fshttp.ResetTransport()
	fshttp.NewTransport(context.Background())
	taking.Unlock()
}

func (t *turn) Value(key any) any {
	t.look(false)
	return t.Context.Value(key)
}

func (t *turn) Done() <-chan struct{} {
	t.look(false)
	return t.Context.Done()
}

func (t *turn) Err() error {
	t.look(false)
	return t.Context.Err()
}

func (t *turn) Deadline() (time.Time, bool) {
	t.look(false)
	return t.Context.Deadline()
}
