package transfer

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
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
	return trusted(t, testssh.Config{Dir: root, Program: testssh.OpenSSH(t), OnRename: onRename})
}

// trusted is a server for the files in a folder, whose key is known.
func trusted(t testing.TB, config testssh.Config) *target {
	t.Helper()
	key := testssh.NewKey(t, ssh.KeyAlgoED25519)
	config.HostKeys = []ssh.Signer{key}
	server := testssh.Start(t, config)
	if err := connections.Trust(store.TrustedKey{
		Address: server.Addr(), Type: key.PublicKey().Type(),
		Key: base64.StdEncoding.EncodeToString(key.PublicKey().Marshal()),
	}); err != nil {
		t.Fatal(err)
	}
	options := server.Options()
	options["pass"] = obscure.MustObscure(options["pass"])
	return onDisk(t, connect(t, "sftp", config.Dir, options), config.Dir)
}

// openSSHBehind is the same server behind another one.
func openSSHBehind(t testing.TB) *target {
	t.Helper()
	to := openSSH(t, nil)
	putBehind(t, to.id)
	return to
}

// putBehind makes the way to an SFTP server lead over another server, which it returns.
func putBehind(t testing.TB, id string) *testssh.Server {
	t.Helper()
	key := testssh.NewKey(t, ssh.KeyAlgoED25519)
	gate := testssh.Start(t, testssh.Config{Forward: testssh.Anywhere, OnlyForwards: true, HostKeys: []ssh.Signer{key}})
	options := gate.Options()
	options["pass"] = obscure.MustObscure(options["pass"])
	c, err := connections.Connection(id)
	if err != nil {
		t.Fatal(err)
	}
	address := net.JoinHostPort(c.Options["host"], c.Options["port"])
	trusted, _, err := connections.TrustedKey(address)
	trusted.Address = address + " via " + gate.Addr()
	if err := errors.Join(err, connections.Trust(trusted), connections.Trust(store.TrustedKey{
		Address: gate.Addr(), Type: key.PublicKey().Type(),
		Key: base64.StdEncoding.EncodeToString(key.PublicKey().Marshal()),
	}), connections.SetOption(id, "jump", connect(t, "ssh", "", options))); err != nil {
		t.Fatal(err)
	}
	return gate
}

// smbd is one Samba server for all tests, with the shares data, veto and clean. The second one refuses
// names that start with a dot. The third one hides some names, and deletes a folder together with what
// it hides in it.
var smbd struct {
	sync.Mutex
	*smbServer
	err error
}

func startSMB(t testing.TB) (address, shares string) {
	t.Helper()
	p := &smbd
	p.Lock()
	defer p.Unlock()
	if p.smbServer == nil && p.err == nil {
		p.smbServer, p.err = runSMB(filepath.Join(scratch, "smb"), "", map[string]string{
			"data": "", "veto": "veto files = /.*/", "clean": "veto files = /._*/.DS_Store/\ndelete veto files = yes",
		})
	}
	if p.err != nil {
		t.Skipf("there is no SMB server: %v", p.err)
	}
	return p.address, p.shares
}

func stopSMB() {
	if smbd.smbServer != nil {
		smbd.close()
	}
}

// smbServer is Samba in a process of its own.
type smbServer struct {
	command *exec.Cmd
	stop    io.Closer // its input: it ends when that does, also if the tests have crashed
	address string
	shares  string // the folder with the shares
}

func (s *smbServer) close() {
	_ = s.stop.Close()
	_ = s.command.Wait()
}

// smbPorts has every port that listenSMB has returned, so that no two servers of one process get the same.
var smbPorts sync.Map

// listenSMB opens a port below those that the system gives to the servers of the other tests. They are not in a
// row, because another process can have taken many of its own in a row.
func listenSMB() (listener net.Listener, err error) {
	for range 100 {
		port := strconv.Itoa(20000 + rand.IntN(10000))
		if _, isTaken := smbPorts.LoadOrStore(port, true); isTaken {
			continue
		}
		if listener, err = net.Listen("tcp", net.JoinHostPort("127.0.0.1", port)); err == nil {
			return listener, nil
		}
	}
	return nil, cmp.Or(err, errors.New("no port is left"))
}

// runSMB starts Samba with its files in a folder. global is more text for its settings, and shares has that
// for each share. before is a command that starts the server.
func runSMB(base, global string, shares map[string]string, before ...string) (*smbServer, error) {
	program, err := exec.LookPath("smbd")
	if err != nil {
		return nil, err
	}
	me, err := user.Current()
	if err != nil {
		return nil, err
	}
	run := filepath.Join(base, "run")
	settings := "[global]\nserver role = standalone server\nmap to guest = Bad User\nguest account = " + me.Username +
		"\ninterfaces = 127.0.0.1/8\nbind interfaces only = yes" +
		"\nrpc start on demand helpers = no" + // they would go on for a while after the tests
		"\ndisable netbios = yes\ndisable spoolss = yes\nload printers = no\nlog level = 0\nlog file = " + run + "/log\n"
	for _, name := range []string{"private dir", "lock directory", "state directory", "cache directory", "pid directory"} {
		settings += name + " = " + run + "\n"
	}
	settings += "ncalrpc dir = " + run + "/n\n" + global + "\n"
	s := &smbServer{shares: filepath.Join(base, "shares")}
	folders := []string{run}
	for share, more := range shares {
		path := filepath.Join(s.shares, share)
		folders = append(folders, path)
		settings += "[" + share + "]\npath = " + path + "\nguest ok = yes\nread only = no\n" + more + "\n"
	}
	for _, folder := range folders {
		if err := os.MkdirAll(folder, 0o700); err != nil {
			return nil, err
		}
	}
	file := filepath.Join(base, "smb.conf")
	if err := os.WriteFile(file, []byte(settings), 0o600); err != nil {
		return nil, err
	}
	var last error
	for range 10 {
		// It cannot choose a free port itself. Two of them can also share a port without an error, and then each
		// gets some of the connections.
		listener, err := listenSMB()
		if err != nil {
			return nil, err
		}
		s.address = listener.Addr().String()
		_, port, _ := net.SplitHostPort(s.address)
		_ = listener.Close()
		words := append(slices.Clone(before), program, "--foreground", "--configfile="+file, "--log-basename="+run, "--option=smb ports="+port)
		s.command = exec.Command(words[0], words[1:]...)
		if s.stop, err = s.command.StdinPipe(); err == nil {
			err = s.command.Start()
		}
		if err != nil {
			return nil, err
		}
		for start := time.Now(); time.Since(start) < 20*time.Second; time.Sleep(20 * time.Millisecond) {
			var session *smb2.Session
			if session, last = smbSession(s.address); last == nil {
				return s, session.Logoff()
			}
			if errors.As(last, new(*smb2.TransportError)) {
				break // somebody else has the port
			}
		}
		s.close()
	}
	return nil, fmt.Errorf("it has not started: %w", last)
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
	// faults decides what becomes of each request, in place of the others.
	faults *faults
}

func (c *cutter) listen(t testing.TB, server string) string {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testssh.CloseForGood(listener) })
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
	if c.faults != nil {
		c.faults.serveSMB(client, address)
		return
	}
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
			all[name] = "-> " + filepath.ToSlash(to)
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
