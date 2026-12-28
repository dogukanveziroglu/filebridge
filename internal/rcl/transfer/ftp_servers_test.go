package transfer

import (
	"bufio"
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

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/config/obscure"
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
	const password = "$1$filebrid$ZeHPZNk7PiMYU47zguhMF0" // ftp-pass-1
	account, users := "u", ""
	if kind != "vsftpd" {
		users = file("users", fmt.Sprintf("u:%s:%s:%s::%s/./:/bin/sh\n", password, me.Uid, me.Gid, root))
	}
	var said []byte
	for range 5 {
		port := strconv.Itoa(20000 + rand.IntN(10000)) // none of them can choose a free one itself
		var command *exec.Cmd
		switch kind {
		case "vsftpd":
			account = "anonymous" // others need root
			command = exec.Command(program, file("conf", strings.Join([]string{
				"listen=YES", "listen_address=127.0.0.1", "listen_port=" + port, "background=NO", "run_as_launching_user=YES",
				"anonymous_enable=YES", "no_anon_password=YES", "anon_root=" + root, "write_enable=YES", "anon_upload_enable=YES",
				"anon_mkdir_write_enable=YES", "anon_other_write_enable=YES", "anon_world_readable_only=NO", "anon_umask=077",
				"seccomp_sandbox=NO", "secure_chroot_dir=" + own, "ftp_username=" + me.Username, "nopriv_user=" + me.Username, setting, "",
			}, "\n")))
		case "proftpd":
			users = file("users", fmt.Sprintf("u:%s:%s:%s::%s:/bin/sh\n", password, me.Uid, me.Gid, root))
			command = exec.Command(program, "-n", "-q", "-c", file("conf", strings.Join([]string{
				// The packages of Debian and Ubuntu have these two in files of their own.
				"<IfModule mod_dso.c>", "ModulePath " + filepath.Join(filepath.Dir(program), "../lib/proftpd"),
				"LoadModule mod_ls.c", "LoadModule mod_xfer.c", "</IfModule>",
				"ServerType standalone", "DefaultAddress 127.0.0.1", "SocketBindTight on", "Port " + port, "UseIPv6 off",
				"User " + me.Username, "Group " + group.Name, "AuthOrder mod_auth_file.c", "AuthUserFile " + users, "RequireValidShell off",
				"WtmpLog off", "TransferLog none", "SystemLog " + own + "/log", "ScoreboardFile " + own + "/board", "PidFile " + own + "/pid", setting, "",
			}, "\n")))
		case "pure-ftpd":
			users = file("users", fmt.Sprintf("u:%s:%s:%s::%s/./::::::::::::\n", password, me.Uid, me.Gid, root))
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
		id := connect(t, "ftp", "", map[string]string{"host": "127.0.0.1", "port": port, "user": account, "pass": obscure.MustObscure("ftp-pass-1")})
		for hasEnded := false; !hasEnded; {
			if greets("127.0.0.1:" + port) {
				to := onDisk(t, id, root)
				isOwn, err := servesFolder(t, to)
				if err != nil {
					t.Skipf("%s does not work without root: %v", kind, err)
				}
				if isOwn {
					return to
				}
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
	t.Skipf("%s has not started: %s", kind, said)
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
