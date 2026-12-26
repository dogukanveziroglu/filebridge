package queue_test

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
)

// startFTP serves a folder the way vsftpd does: it has no command that describes one file, the list
// of a missing folder is empty, and names that start with a dot are not shown. After the first rename
// of something with "lost" in its name, the connection breaks before the answer.
func startFTP(t *testing.T, root string) (address string) {
	control, err := net.Listen("tcp", "127.0.0.1:0") // httptest would take ::1 without a word if no port is free
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testssh.CloseForGood(control) })
	hasLost := &atomic.Bool{}
	go func() {
		for {
			c, err := control.Accept()
			if err != nil {
				return
			}
			go serveFTP(c, root, hasLost)
		}
	}()
	return control.Addr().String()
}

func serveFTP(c net.Conn, root string, hasLost *atomic.Bool) {
	defer func() { _ = c.Close() }()
	data, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintf(c, "421 %v\r\n", err)
		return
	}
	defer func() { _ = data.Close() }()
	onDisk := func(name string) string { return filepath.Join(root, filepath.FromSlash(name)) }
	say := func(format string, args ...any) { fmt.Fprintf(c, format+"\r\n", args...) }
	result := func(done string, err error) {
		if err != nil {
			say("550 failed")
		} else {
			say("%s", done)
		}
	}
	transfer := func(fn func(net.Conn) error) {
		say("150 here it comes")
		conn, err := data.Accept()
		if err == nil {
			err = errors.Join(fn(conn), conn.Close())
		}
		if err != nil {
			say("451 failed")
		} else {
			say("226 done")
		}
	}
	from := ""
	say("220 ready")
	for lines := bufio.NewScanner(c); lines.Scan(); {
		command, name, _ := strings.Cut(lines.Text(), " ")
		switch command {
		case "USER":
			say("331 password")
		case "PASS":
			say("230 logged in")
		case "TYPE", "OPTS", "NOOP":
			say("200 ok")
		case "PWD":
			say("257 \"/\"")
		case "MKD":
			result("257 done", os.Mkdir(onDisk(name), 0o700))
		case "DELE":
			result("250 done", os.Remove(onDisk(name)))
		case "RNFR":
			from = onDisk(name)
			say("350 and to?")
		case "RNTO":
			err := os.Rename(from, onDisk(name))
			if err == nil && strings.Contains(name, "lost") && hasLost.CompareAndSwap(false, true) {
				return
			}
			result("250 done", err)
		case "EPSV":
			// A connection from a command that was refused may still wait at the old port.
			_ = data.Close()
			next, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				say("421 %v", err)
				return
			}
			data = next
			say("229 (|||%d|)", data.Addr().(*net.TCPAddr).Port)
		case "LIST":
			entries, _ := os.ReadDir(onDisk(name))
			transfer(func(conn net.Conn) error {
				for _, entry := range entries {
					info, err := entry.Info()
					if err != nil || strings.HasPrefix(info.Name(), ".") {
						continue
					}
					kind := "-"
					if info.IsDir() {
						kind = "d"
					}
					fmt.Fprintf(conn, "%srw-r--r--    1 0        0        %d %s %s\r\n", kind, info.Size(), info.ModTime().UTC().Format("Jan 02  2006"), info.Name())
				}
				return nil
			})
		case "STOR":
			transfer(func(conn net.Conn) error {
				f, err := os.Create(onDisk(name))
				if err != nil {
					return err
				}
				_, err = io.Copy(f, conn)
				return errors.Join(err, f.Close())
			})
		case "RETR":
			f, err := os.Open(onDisk(name))
			if err != nil {
				say("550 failed")
				break
			}
			transfer(func(conn net.Conn) error {
				_, err := io.Copy(conn, f)
				return errors.Join(err, f.Close())
			})
		case "QUIT":
			say("221 bye")
			return
		default:
			say("502 unknown")
		}
	}
}
