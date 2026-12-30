package way

import (
	"context"
	"errors"
	"io/fs"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"

	"github.com/rclone/rclone/fs/config/obscure"
	"golang.org/x/crypto/ssh"
)

// A key file on a disk that does not answer ends the try and not the engine, and the next try works when the disk is back.
func TestDiskThatDoesNotAnswer(t *testing.T) {
	back := make(chan struct{})
	usual := readFile
	readFile = func(path string) ([]byte, error) {
		<-back
		return usual(path)
	}
	defer func() { readFile = usual }()
	ws := newWays(t, func(l *Limits) { l.SignIn = 2 * time.Second })
	server, over := start(t, "gate", nil, testssh.Config{})
	over.Options["key_file"] = "/gone"
	w := get(t, ws, over)
	if err := w.Open(t.Context()); !errors.Is(err, errDisk) {
		t.Errorf("the error is %v", err)
	}
	if server.Connections() != 0 {
		t.Error("the server was asked before the file was read")
	}
	ws.limits.SignIn = DefaultLimits.SignIn // for a slow computer
	close(back)
	if err := w.Open(t.Context()); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the next error is %v", err)
	}
}

// Close does not wait for something that nobody can end.
func TestCloseHasALimit(t *testing.T) {
	ws := newWays(t, nil)
	_, over := start(t, "gate", nil, testssh.Config{})
	asked, never := make(chan struct{}), make(chan struct{})
	over.Key = func(context.Context) (ssh.PublicKey, []string, error) {
		close(asked)
		<-never
		return nil, nil, errClosed
	}
	w := get(t, ws, over)
	go func() { _ = w.Open(context.Background()) }()
	<-asked
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := ws.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Close says %v", err)
	}
	close(never)
}

// The refusal of one try counts for a while, also if the last one has ended otherwise and that is the error. If nobody knows
// whether the last one would have worked, the next call hears that, and not of a refusal.
func TestRefusalBeforeAnotherReason(t *testing.T) {
	for name, reason := range map[string]error{
		"another-try":    errors.New("another reason"),
		"the-way-before": &Error{Kind: Unreachable, About: "outer", Err: errSilent},
	} {
		t.Run(name, func(t *testing.T) {
			ws := newWays(t, nil)
			server, over := start(t, "gate", nil, testssh.Config{})
			over.SignIn = func(try func(map[string]string) error) error {
				_ = try(map[string]string{"pass": obscure.MustObscure("wrong")})
				return reason
			}
			w := get(t, ws, over)
			if err := w.Open(t.Context()); !errors.Is(err, reason) {
				t.Errorf("the first error is %v", err)
			}
			var e *Error
			switch err := w.Open(t.Context()); {
			case !errors.As(err, &e):
				t.Errorf("the next error is %v", err)
			case name == "the-way-before" && !errors.Is(err, reason), name != "the-way-before" && (!e.Refused || e.About != "gate"):
				t.Errorf("the next error is %v", err)
			}
			if n := server.WrongPasswords(); n != 1 {
				t.Errorf("the server has heard the wrong password %d times", n)
			}
		})
	}
}
