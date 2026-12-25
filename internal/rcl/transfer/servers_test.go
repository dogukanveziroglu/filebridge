package transfer

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"

	"github.com/cloudsoda/go-smb2"
	"github.com/rclone/rclone/fs/config/obscure"
	"golang.org/x/crypto/ssh"
)

// openSSH is the real SFTP server of OpenSSH on a folder of this computer.
func openSSH(t testing.TB, onRename func() bool) *target {
	t.Helper()
	return openSSHOn(t, t.TempDir(), onRename)
}

func openSSHOn(t testing.TB, root string, onRename func() bool) *target {
	t.Helper()
	key := testssh.NewKey(t, ssh.KeyAlgoED25519)
	server := testssh.Start(t, testssh.Config{
		Dir: root, Program: testssh.OpenSSH(t), OnRename: onRename, HostKeys: []ssh.Signer{key},
	})
	if err := connections.Trust(store.TrustedKey{
		Address: server.Addr(), Type: key.PublicKey().Type(),
		Key: base64.StdEncoding.EncodeToString(key.PublicKey().Marshal()),
	}); err != nil {
		t.Fatal(err)
	}
	options := server.Options()
	options["pass"] = obscure.MustObscure(options["pass"])
	return onDisk(t, connect(t, "sftp", root, options), root)
}

// smbd is one Samba server for all tests, with the shares data, veto and clean. The second one refuses
// names that start with a dot. The third one hides some names, and deletes a folder together with what
// it hides in it.
var smbd struct {
	sync.Mutex
	command *exec.Cmd
	stop    io.Closer // its input: it ends when that does, also if the tests have crashed
	address string
	shares  string // the folder with the shares
	err     error
}

func startSMB(t testing.TB) (address, shares string) {
	t.Helper()
	p := &smbd
	p.Lock()
	defer p.Unlock()
	if p.command == nil && p.err == nil {
		p.err = func() error {
			program, err := exec.LookPath("smbd")
			if err != nil {
				return err
			}
			me, err := user.Current()
			if err != nil {
				return err
			}
			base := filepath.Join(scratch, "smb")
			p.shares = filepath.Join(base, "shares")
			for _, folder := range []string{"run", "shares/data", "shares/clean", "shares/veto"} {
				if err := os.MkdirAll(filepath.Join(base, folder), 0o700); err != nil {
					return err
				}
			}
			run := filepath.Join(base, "run")
			settings := "[global]\nserver role = standalone server\nmap to guest = Bad User\nguest account = " + me.Username +
				"\ninterfaces = 127.0.0.1/8\nbind interfaces only = yes" +
				"\nrpc start on demand helpers = no" + // they would go on for a while after the tests
				"\ndisable netbios = yes\ndisable spoolss = yes\nload printers = no\nlog level = 0\nlog file = " + run + "/log\n"
			for _, name := range []string{"private dir", "lock directory", "state directory", "cache directory", "pid directory"} {
				settings += name + " = " + run + "\n"
			}
			settings += "ncalrpc dir = " + run + "/n\n"
			for share, more := range map[string]string{
				"data": "", "veto": "veto files = /.*/\n", "clean": "veto files = /._*/.DS_Store/\ndelete veto files = yes\n",
			} {
				settings += "[" + share + "]\npath = " + filepath.Join(p.shares, share) + "\nguest ok = yes\nread only = no\n" + more
			}
			file := filepath.Join(base, "smb.conf")
			if err := os.WriteFile(file, []byte(settings), 0o600); err != nil {
				return err
			}
			for range 10 {
				// It cannot choose a free port itself. The servers of the other tests have higher ones.
				port := strconv.Itoa(20000 + rand.IntN(10000))
				p.address = net.JoinHostPort("127.0.0.1", port)
				p.command = exec.Command(program, "--foreground", "--configfile="+file, "--log-basename="+run, "--option=smb ports="+port)
				if p.stop, err = p.command.StdinPipe(); err == nil {
					err = p.command.Start()
				}
				if err != nil {
					p.command = nil
					return err
				}
				for start := time.Now(); time.Since(start) < 20*time.Second; time.Sleep(20 * time.Millisecond) {
					var session *smb2.Session
					if session, err = smbSession(p.address); err == nil {
						return session.Logoff()
					}
					if errors.As(err, new(*smb2.TransportError)) {
						break // somebody else has the port
					}
				}
				_ = p.stop.Close()
				_ = p.command.Wait()
			}
			p.command = nil
			return fmt.Errorf("it has not started: %w", err)
		}()
	}
	if p.err != nil {
		t.Skipf("there is no SMB server: %v", p.err)
	}
	return p.address, p.shares
}

func stopSMB() {
	if p := &smbd; p.command != nil {
		_ = p.stop.Close()
		_ = p.command.Wait()
	}
}

// smbShare is a new folder in a share. through is nil, or stands between the client and the server.
func smbShare(t testing.TB, share string, through *cutter) *target {
	t.Helper()
	address, _ := startSMB(t)
	if through != nil {
		address = through.listen(t, address)
	}
	return smbShareAt(t, share, address, nil)
}

// smbShareAt is smbShare with the address of something that stands before the server, and with options for
// the connection.
func smbShareAt(t testing.TB, share, address string, more map[string]string) *target {
	t.Helper()
	_, shares := startSMB(t)
	folder := fmt.Sprintf("t%d", number.Add(1))
	root := filepath.Join(shares, share, folder)
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	options := smbOptions(address)
	maps.Copy(options, more)
	return onDisk(t, connect(t, "smb", share+"/"+folder, options), root)
}

// smbSession signs in to an SMB server past rclone.
func smbSession(address string) (*smb2.Session, error) {
	c, err := net.Dial("tcp", address)
	if err != nil {
		return nil, err
	}
	dialer := &smb2.Dialer{Initiator: &smb2.NTLMInitiator{User: "nobody-here", Password: "smb-pass-1"}}
	session, err := dialer.DialConn(context.Background(), c, address)
	if err != nil {
		_ = c.Close()
	}
	return session, err
}

func smbOptions(address string) map[string]string {
	host, port, _ := net.SplitHostPort(address)
	return map[string]string{"host": host, "port": port, "user": "nobody-here", "pass": obscure.MustObscure("smb-pass-1")}
}

// cutter stands between an SMB client and its server, and can lose the answer to a rename.
type cutter struct {
	// lose is asked for each rename. If it returns true, the rename reaches the server, and the
	// connection ends as soon as isDone.
	lose   func() bool
	isDone func() bool
	lost   atomic.Int32
	// cut is asked for each request that opens something. If it returns true, the connection ends before
	// the server sees it.
	cut func(packet []byte) bool
	// lies makes something else of a rename, to which the server says yes without doing anything.
	lies bool
}

func (c *cutter) listen(t testing.TB, server string) string {
	listener := httptest.NewUnstartedServer(nil).Listener
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go c.serve(client, server)
		}
	}()
	return listener.Addr().String()
}

func (c *cutter) serve(client net.Conn, address string) {
	defer func() { _ = client.Close() }()
	server, err := net.Dial("tcp", address)
	if err != nil {
		return
	}
	defer func() { _ = server.Close() }()
	var silent atomic.Bool
	go func() {
		defer func() { _ = client.Close() }()
		for part := make([]byte, 64<<10); ; {
			n, err := server.Read(part)
			if err != nil {
				return
			}
			if silent.Load() {
				continue
			}
			if _, err := client.Write(part[:n]); err != nil {
				return
			}
		}
	}()
	for {
		// Four bytes for the length, then the header, with the command at its byte 12.
		packet := make([]byte, 4)
		if _, err := io.ReadFull(client, packet); err != nil {
			return
		}
		packet = append(packet, make([]byte, binary.BigEndian.Uint32(packet))...)
		if _, err := io.ReadFull(client, packet[4:]); err != nil {
			return
		}
		const create, setInfo, renameInfo, deleteInfo = 0x05, 0x11, 10, 13
		command := binary.LittleEndian.Uint16(packet[4+12:])
		if command == create && c.cut != nil && c.cut(packet) {
			return
		}
		isRename := command == setInfo && packet[4+64+3] == renameInfo
		if isRename && c.lies {
			// A request to delete the file, or not to, if its only byte is 0.
			packet[4+64+3] = deleteInfo
			binary.LittleEndian.PutUint32(packet[4+64+4:], 1)
			packet[4+64+32] = 0
		}
		if isRename && c.lose != nil && c.lose() {
			silent.Store(true)
			c.lost.Add(1)
		}
		if _, err := server.Write(packet); err != nil {
			return
		}
		if silent.Load() {
			for deadline := time.Now().Add(10 * time.Second); !c.isDone() && time.Now().Before(deadline); {
				time.Sleep(time.Millisecond)
			}
			return
		}
	}
}

// tree returns everything below a folder of the disk: the content of a file, "" for a folder, whose
// path ends with /, and for a link an arrow and where it leads to.
func tree(t testing.TB, root string) map[string]string {
	t.Helper()
	all := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || path == root {
			return err
		}
		name := filepath.ToSlash(strings.TrimPrefix(path, root+string(filepath.Separator)))
		switch {
		case entry.IsDir():
			all[name+"/"] = ""
		case entry.Type()&os.ModeSymlink != 0:
			to, err := os.Readlink(path)
			all[name] = "-> " + to
			return err
		default:
			content, err := os.ReadFile(path)
			all[name] = string(content)
			return err
		}
		return nil
	})
	if err != nil {
		t.Error(err)
	}
	return all
}
