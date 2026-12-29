//go:build unix

package acceptance

import (
	"crypto/ed25519"
	"encoding/pem"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"golang.org/x/crypto/ssh"
)

// From the settings of rclone and SSH to a list of the server, with the commands that a user types. The file of rclone is
// where only the shell of the user knows it.
func TestTakeOverFromRcloneAndSSH(t *testing.T) {
	t.Parallel()
	const passphrase = "open sesame"
	settings := t.TempDir()
	marker := filepath.Join(settings, "started")
	write := func(name, content string) string {
		t.Helper()
		path := filepath.Join(settings, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(content), 0o600)); err != nil {
			t.Fatal(err)
		}
		return path
	}
	conf := filepath.Join(settings, "shell", "rclone.conf")
	e := start(t, "HOME="+settings, "RCLONE_CONFIG="+conf)
	e.secrets = append(e.secrets, passphrase)

	_, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKeyWithPassphrase(private, "", []byte(passphrase))
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	host := testssh.NewKey(t, ssh.KeyAlgoED25519)
	server := testssh.Start(t, testssh.Config{HostKeys: []ssh.Signer{host}, AuthorizedKey: signer.PublicKey()})
	server.Mkdir("/folder")
	server.WriteFile("/folder/a.txt", "content")
	address, port, _ := net.SplitHostPort(server.Addr())
	write(".ssh/id", string(pem.EncodeToMemory(block)))
	write(".ssh/known_hosts", "["+address+"]:"+port+" "+string(ssh.MarshalAuthorizedKey(host.PublicKey())))
	write(".ssh/config", strings.Join([]string{
		"Match exec \"touch " + marker + "\"", "  Port 1",
		"Host nas", "  HostName " + address, "  Port " + port, "  User " + testssh.User, "  IdentityFile ~/.ssh/id",
		"Host hop", "  HostName " + address, "  ProxyCommand touch " + marker, "",
	}, "\n"))
	write("shell/rclone.conf", strings.Join([]string{
		"[box]", "type = sftp", "host = " + address, "port = " + port, "user = " + testssh.User, "pass = " + testssh.Password,
		"[start]", "type = sftp", "host = " + address, "ssh = touch " + marker, "",
	}, "\n"))

	ids := map[string]string{} // by the names of the connections
	step := func(input, want string, wantCode int, saved string, args ...string) {
		t.Helper()
		out, errOut, code := e.run(input, args...)
		if code != wantCode || !strings.Contains(out+errOut, want) {
			t.Fatalf("%s: exit code %d, want %d and %q\n%s%s", strings.Join(args, " "), code, wantCode, want, out, errOut)
		}
		var all []wire.Connection
		if err := e.do(http.MethodGet, "/v1/connections", nil, &all); err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, c := range all {
			if c.ID != wire.LocalID {
				names, ids[c.Label] = append(names, c.Label), c.ID
			}
		}
		if got := strings.Join(names, " "); got != saved {
			t.Fatalf("%s: there are %q, want %q", strings.Join(args, " "), got, saved)
		}
	}
	step("", filepath.Join(settings, ".ssh", "config"), 0, "", "import")
	step("", conf, 0, "", "import", "rclone", "--preview")
	step("", ssh.FingerprintSHA256(host.PublicKey()), 0, "", "import", "ssh", "--preview")
	step(passphrase+"\n", "nas needs the passphrase of its key. ", 1, "", "import", "ssh", "--only", "nas")
	step("wrong\n", "does not open the key", 1, "", "import", "ssh", "--only", "nas", "--secret", "nas:key_file_pass")
	step(passphrase+"\n", "nas", 0, "nas", "import", "ssh", "--only", "nas", "--secret", "nas:key_file_pass")
	step("", "a.txt", 0, "nas", "ls", ids["nas"]+":folder") // without a question about the key of the server
	step(testssh.Password+"\n", "box", 0, "box nas", "import", "rclone", "--only", "box", "--secret", "box:pass")
	step("", "", 0, "box nas", "import", "ssh", "--only", "nas")

	e.process.Process.Signal(syscall.SIGKILL)
	<-e.done
	e.launch()
	step("", "a.txt", 0, "box nas", "ls", ids["box"]+":folder")
	if _, err := os.Stat(marker); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a command in the settings was run: %v", err)
	}
}

// SugarSync has whole addresses among its options, and one of them has the name of an option for a user. The key of the
// connection goes there, so nobody can change it to another server.
func TestChangeCannotLeadAway(t *testing.T) {
	t.Parallel()
	e := start(t)
	conf := filepath.Join(t.TempDir(), "rclone.conf")
	if err := os.WriteFile(conf, []byte("[sugar]\ntype = sugarsync\nrefresh_token = https://api.sugarsync.com/app-authorization/x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, errOut, code := e.run("", "import", "rclone", conf, "--all"); code != 0 {
		t.Fatalf("the import ends with %d: %s%s", code, out, errOut)
	}
	path := ""
	for _, c := range e.connections() {
		if c.Type == "sugarsync" {
			path = "/v1/connections/" + c.ID
		}
	}
	for _, name := range []string{"user", "root_id", "deleted_id"} {
		err := e.do(http.MethodPatch, path, wire.ConnectionChange{Options: map[string]string{name: "https://evil.example/user/1"}}, nil)
		wantCode(t, err, wire.CodeOptionInvalid)
	}
	err := e.do(http.MethodPatch, path, wire.ConnectionChange{Options: map[string]string{"user": "https://api.sugarsync.com/user/1"}}, nil)
	wantCode(t, err, wire.CodeSetupRequired) // which is the way for everything else
}
