package transfer

import (
	"bufio"
	"crypto/ed25519"
	secret "crypto/rand"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/config/obscure"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/crypto/ssh"
)

// everyFTP runs a test with the server of the tests in each of the kinds that give a proof about folders, and
// with the real ones that are installed.
func everyFTP(t *testing.T, test func(t *testing.T, to *target, kind string)) {
	for kind, config := range ftpKinds {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			test(t, ftpServer(t, config), kind)
		})
		t.Run("real "+kind, func(t *testing.T) {
			t.Parallel()
			test(t, realFTP(t, kind, ""), kind)
		})
	}
}

// newPassword returns a password for one server, and the form in which that keeps it. Some of these servers show everything that the user of
// the tests can see to whoever knows it.
func newPassword(t testing.TB) (password, kept string) {
	t.Helper()
	password = secret.Text()
	hashed, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	return password, string(hashed)
}

// proSFTP starts a real ProFTPD on a folder that speaks SFTP, with its default settings and some more.
func proSFTP(t testing.TB, settings ...string) *target {
	t.Helper()
	program, err := exec.LookPath("proftpd")
	if err != nil {
		t.Skip(err)
	}
	modules := filepath.Join(filepath.Dir(program), "../lib/proftpd")
	if _, err := os.Stat(filepath.Join(modules, "mod_sftp.so")); err != nil {
		t.Skip(err)
	}
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	group, err := user.LookupGroupId(me.Gid)
	if err != nil {
		t.Fatal(err)
	}
	root, own := t.TempDir(), t.TempDir()
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(private, "")
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	address := testssh.Port(t)
	_, port, _ := net.SplitHostPort(address)
	password, kept := newPassword(t)
	for name, content := range map[string]string{
		"key": string(pem.EncodeToMemory(block)), "users": fmt.Sprintf("u:%s:%s:%s::%s:/bin/sh\n", kept, me.Uid, me.Gid, root),
		"conf": strings.Join(append([]string{
			"ModulePath " + modules, "LoadModule mod_ls.c", "LoadModule mod_xfer.c", "LoadModule mod_sftp.c",
			"ServerType standalone", "DefaultAddress 127.0.0.1", "SocketBindTight on", "Port " + port, "UseIPv6 off", "AllowOverwrite on",
			"User " + me.Username, "Group " + group.Name, "AuthOrder mod_auth_file.c", "AuthUserFile " + own + "/users", "RequireValidShell off",
			"WtmpLog off", "TransferLog none", "SystemLog " + own + "/log", "ScoreboardFile " + own + "/board", "PidFile " + own + "/pid",
			"SFTPEngine on", "SFTPLog " + own + "/log", "SFTPHostKey " + own + "/key", "SFTPAuthMethods password",
		}, append(settings, "")...), "\n"),
	} {
		if err := os.WriteFile(filepath.Join(own, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	command := exec.Command(program, "-n", "-q", "-c", filepath.Join(own, "conf"))
	testssh.EndWithTests(command)
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = command.Process.Kill()
		_ = command.Wait()
		if log, err := os.ReadFile(filepath.Join(own, "log")); err == nil && t.Failed() {
			t.Logf("%s", log[max(0, len(log)-4000):])
		}
	})
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if c, err := net.Dial("tcp", address); err == nil {
			_ = c.Close()
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("proftpd has not started: %v", err)
		}
	}
	if err := connections.Trust(store.TrustedKey{
		Address: address, Type: key.Type(), Key: base64.StdEncoding.EncodeToString(key.Marshal()),
	}); err != nil {
		t.Fatal(err)
	}
	return onDisk(t, connect(t, "sftp", root, map[string]string{"host": "127.0.0.1", "port": port, "user": "u", "pass": obscure.MustObscure(password)}), root)
}

// realFTP starts a real FTP server on a folder, with its default settings and one more. All of them run
// without the rights of root here, which not every build allows.
func realFTP(t testing.TB, kind, setting string) *target {
	t.Helper()
	program, err := exec.LookPath(kind)
	if err != nil {
		t.Skip(err)
	}
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	group, err := user.LookupGroupId(me.Gid)
	if err != nil {
		t.Fatal(err)
	}
	root, own := t.TempDir(), t.TempDir()
	file := func(name, content string) string {
		name = filepath.Join(own, name)
		if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return name
	}
	password, kept := newPassword(t)
	account, users := "u", ""
	if kind != "vsftpd" {
		users = file("users", fmt.Sprintf("u:%s:%s:%s::%s/./:/bin/sh\n", kept, me.Uid, me.Gid, root))
	}
	var said []byte
	var refused error
	for range 5 {
		port := strconv.Itoa(20000 + rand.IntN(10000)) // none of them can choose a free one itself
		var command *exec.Cmd
		switch kind {
		case "vsftpd":
			account = "anonymous" // others need root
			command = exec.Command(program, file("conf", strings.Join([]string{
				"listen=YES", "listen_address=127.0.0.1", "listen_port=" + port, "background=NO", "run_as_launching_user=YES",
				"anonymous_enable=YES", "secure_email_list_enable=YES", "email_password_file=" + file("passwords", password+"\n"), "anon_root=" + root, "write_enable=YES", "anon_upload_enable=YES",
				"anon_mkdir_write_enable=YES", "anon_other_write_enable=YES", "anon_world_readable_only=NO", "anon_umask=077",
				"seccomp_sandbox=NO", "secure_chroot_dir=" + own, "ftp_username=" + me.Username, "nopriv_user=" + me.Username, setting, "",
			}, "\n")))
		case "proftpd":
			users = file("users", fmt.Sprintf("u:%s:%s:%s::%s:/bin/sh\n", kept, me.Uid, me.Gid, root))
			command = exec.Command(program, "-n", "-q", "-c", file("conf", strings.Join([]string{
				// The packages of Debian and Ubuntu have these two in files of their own.
				"<IfModule mod_dso.c>", "ModulePath " + filepath.Join(filepath.Dir(program), "../lib/proftpd"),
				"LoadModule mod_ls.c", "LoadModule mod_xfer.c", "</IfModule>",
				"ServerType standalone", "DefaultAddress 127.0.0.1", "SocketBindTight on", "Port " + port, "UseIPv6 off",
				"User " + me.Username, "Group " + group.Name, "AuthOrder mod_auth_file.c", "AuthUserFile " + users, "RequireValidShell off",
				"WtmpLog off", "TransferLog none", "SystemLog " + own + "/log", "ScoreboardFile " + own + "/board", "PidFile " + own + "/pid", setting, "",
			}, "\n")))
		case "pure-ftpd":
			users = file("users", fmt.Sprintf("u:%s:%s:%s::%s/./::::::::::::\n", kept, me.Uid, me.Gid, root))
			database := filepath.Join(own, "users.pdb")
			if out, err := exec.Command("pure-pw", "mkdb", database, "-f", users).CombinedOutput(); err != nil {
				t.Skipf("pure-pw: %v, %s", err, out)
			}
			command = exec.Command(program, append([]string{"-S", "127.0.0.1," + port, "-l", "puredb:" + database, "-H", "-g", own + "/pid"}, strings.Fields(setting)...)...)
		}
		output := filepath.Join(own, "output")
		out, err := os.Create(output)
		if err != nil {
			t.Fatal(err)
		}
		command.Stdout, command.Stderr = out, out
		testssh.EndWithTests(command)
		if err := command.Start(); err != nil {
			t.Fatal(err)
		}
		ended := make(chan struct{})
		go func() { _ = command.Wait(); close(ended) }()
		t.Cleanup(func() {
			_ = command.Process.Kill()
			<-ended
			_ = out.Close()
		})
		id := connect(t, "ftp", "", map[string]string{"host": "127.0.0.1", "port": port, "user": account, "pass": obscure.MustObscure(password)})
		for hasEnded := false; !hasEnded; {
			if greets("127.0.0.1:" + port) {
				to := onDisk(t, id, root)
				isOwn, err := servesFolder(t, to)
				if isOwn && err == nil {
					return to
				}
				refused = err // the server of another test does not take this password
				break
			}
			select {
			case <-ended: // perhaps somebody else has the port
				hasEnded = true
			case <-time.After(20 * time.Millisecond):
			}
		}
		said, _ = os.ReadFile(output)
	}
	t.Skipf("%s has not started, or does not work without root: %v, %s", kind, refused, said)
	return nil
}

// greets reports whether an FTP server answers. Another program can have the port, and wait for a request.
func greets(address string) bool {
	c, err := net.Dial("tcp", address)
	if err != nil {
		return false
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(time.Second))
	line, err := bufio.NewReader(c).ReadString('\n')
	if err == nil {
		_, _ = c.Write([]byte("QUIT\r\n"))
		_, _ = io.Copy(io.Discard, c)
	}
	return strings.HasPrefix(line, "220")
}

// servesFolder finds out whether the server of a connection has the folder of this test. The server of another test
// can have the same port, and then this one would delete things there.
func servesFolder(t testing.TB, to *target) (bool, error) {
	t.Helper()
	mark := "mark-" + text(20)
	to.write(mark, "")
	listing, err := New(runtime).List(t.Context(), to.at(""))
	if err := os.Remove(filepath.Join(to.root, mark)); err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(listing.Entries, func(e wire.Entry) bool { return e.Name == mark }), err
}

func TestServesFolder(t *testing.T) {
	t.Parallel()
	own, other := ftpServer(t, ftpConfig{}), ftpServer(t, ftpConfig{})
	for want, to := range map[bool]*target{true: own, false: onDisk(t, other.id, own.root)} {
		if got, err := servesFolder(t, to); got != want || err != nil {
			t.Errorf("got %v, %v, want %v", got, err, want)
		}
	}
	wantTree(t, own.root, map[string]string{})
}
