package rcl

import (
	"context"
	"errors"
	"io"
	"net"
	"net/textproto"
	"reflect"
	"sync"

	"github.com/cloudsoda/go-smb2"
	"github.com/rclone/rclone/backend/ftp"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/backend/smb"
	"github.com/rclone/rclone/fs"
)

// askAgain asks a question that changes nothing, and asks it again if it has met a connection that had ended before. rclone keeps those
// to FTP, SFTP and SMB servers for a minute. If such a server was restarted meanwhile, or ends what nobody uses, only the next question on
// each of them finds that out, and then rclone throws that one away. Without this, a user would see an error for each. rclone looks by
// itself whether an SSH connection has ended, but it gets to know that a moment after whoever was using the connection. And if only the
// program that serves the files has ended, the SSH connection is still there.
//
// Questions that are asked at the same time share these connections. One that finds none opens its own, and what comes of that is the
// answer. If the server is off or full, asking on would only keep the user waiting, and hide the reason behind the time limit. If
// another question takes the last connection right after this one has looked, this one asks once more than it should. And whoever has used a
// connection until now, such as a stream that has just ended, can still put it back meanwhile. So how many there were at the beginning says
// nothing about the end: it comes after maxDead. One can also come back right after this one has found none, and then the question gets that,
// and the next one when it asks again. So it goes on up to maxLate times.
func askAgain(ctx context.Context, o *opening, ask func() error) error {
	late := 0
	for dead := 0; ; dead++ {
		opensOne := inPool(o) == 0
		err := ask()
		if err == nil || ctx.Err() != nil || dead == maxDead || !hasEnded(err) || opensOne && (late >= mostLate(err) || !o.any(hasPool)) {
			return err
		}
		if opensOne {
			late++
		}
	}
}

// maxLate is how many connections in a row can come back to the pool right after a question has found none there. Streams end by themselves
// side by side, and there are seldom more of them. A server that ends each new connection without a word is asked that much more often.
const maxLate = 3

// mostLate returns how many questions in a row may have met such a connection, if this is their last error. None: there was not even a
// connection, the server says that it takes no more of them, or it says nothing at all, and whoever asks has waited for that already.
func mostLate(err error) int {
	var said *textproto.Error
	if isUnconnected(err) || hasNoTime(err) || errors.As(err, &said) && fullTexts.MatchString(said.Msg) {
		return 0
	}
	if lost := (*smb2.TransportError)(nil); errors.As(err, &lost) { // it does not unwrap what it has
		err = lost.Err
	}
	if silent := net.Error(nil); errors.As(err, &silent) && silent.Timeout() {
		return 0
	}
	return maxLate
}

// AskAgain is askAgain for the callers of Use.
func (b *Backend) AskAgain(ctx context.Context, ask func() error) error {
	return askAgain(ctx, b.opening, ask)
}

// hasEnded reports whether an FTP, SFTP or SMB server has ended a connection. FTP servers can say so before they do it.
func hasEnded(err error) bool {
	var said *textproto.Error
	return isUnreachable(err) || errors.Is(err, io.EOF) || errors.As(err, &said) && said.Code == closing
}

// inPool returns how many connections to FTP, SFTP and SMB servers an open connection has that nobody uses at the moment. A wrapper such as
// crypt has those of what is below it. An SSH connection of which rclone knows that it has ended does not count: the next question opens
// another one in its place.
func inPool(o *opening) (n int) {
	o.any(func(f fs.Fs) bool {
		n += inPoolOf(f)
		return false
	})
	return n
}

// hasPool reports whether rclone keeps the connections of a backend, and not the library for HTTP.
func hasPool(f fs.Fs) bool {
	switch f.(type) {
	case *ftp.Fs, *sftp.Fs, *smb.Fs:
		return true
	}
	return false
}

func inPoolOf(f fs.Fs) (n int) {
	if !hasPool(f) {
		return 0
	}
	value := reflect.ValueOf(f).Elem()
	mu := (*sync.Mutex)(value.FieldByName("poolMu").Addr().UnsafePointer())
	mu.Lock()
	defer mu.Unlock()
	pool := value.FieldByName("pool")
	if _, ok := f.(*sftp.Fs); !ok {
		return pool.Len()
	}
	for i := range pool.Len() {
		if pool.Index(i).Elem().FieldByName("err").Len() == 0 { // the channel in which rclone finds the end
			n++
		}
	}
	return n
}
