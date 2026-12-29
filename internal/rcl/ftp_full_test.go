package rcl

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/config/obscure"
)

// An FTP server that takes no more connections says so without TLS, also if it wants TLS from the first byte. The user has to learn it,
// and a transfer waits for it. In the second case nobody can read the whole answer, so the reason is only a guess.
func TestFTPServerIsFull(t *testing.T) {
	r, s := testRuntime(t, nil)
	for _, server := range []struct{ option, says string }{
		{"explicit_tls", "too many connections"}, {"tls", "with the code 421; perhaps it takes no more connections"},
	} {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { testssh.CloseForGood(listener) })
		var encrypted atomic.Bool
		go func() {
			for {
				c, err := listener.Accept()
				if err != nil {
					return
				}
				go func() {
					defer func() { _ = c.Close() }()
					fmt.Fprint(c, "421 There are too many connections from your internet address.\r\n")
					if first, err := bufio.NewReader(c).ReadByte(); err == nil && first == 0x16 { // the first byte of TLS
						encrypted.Store(true)
					}
				}()
			}
		}()
		host, port, _ := net.SplitHostPort(listener.Addr().String())
		id := s.add("c_"+server.option, "ftp", map[string]string{
			"host": host, "port": port, "user": "u", "pass": obscure.MustObscure("ftp-pass-1"), server.option: "true",
		})
		_, err = r.List(t.Context(), id, "")
		if e := wantCode(t, err, wire.CodeRemoteUnreachable); !strings.Contains(e.Message, server.says) || !errors.As(err, new(wire.AboutServer)) {
			t.Errorf("%s: the message is %q, and the cause %#v", server.option, e.Message, errors.Unwrap(e))
		}
		if server.option == "explicit_tls" && encrypted.Load() {
			t.Error("TLS has begun before the server has agreed to it")
		}
	}
}
