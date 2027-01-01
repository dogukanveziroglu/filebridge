//go:build unix

package acceptance

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"golang.org/x/crypto/ssh"
)

// From the files of FileZilla, Cyberduck and WinSCP to a list of the server, and from there to another computer, with the commands that a
// user types. The passwords come from the first and the third file, from the user for the second one, and once more from the user on the
// other computer.
func TestTakeOverFromProgramsForFileTransfers(t *testing.T) {
	t.Parallel()
	settings := t.TempDir()
	write := func(name, content string) string {
		t.Helper()
		path := filepath.Join(settings, filepath.FromSlash(name))
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(content), 0o600)); err != nil {
			t.Fatal(err)
		}
		return path
	}
	host := testssh.NewKey(t, ssh.KeyAlgoED25519)
	server := testssh.Start(t, testssh.Config{HostKeys: []ssh.Signer{host}})
	server.Mkdir("/srv")
	server.Mkdir("/srv/www")
	server.WriteFile("/srv/www/index.html", "content")
	address, port, _ := net.SplitHostPort(server.Addr())
	known := "[" + address + "]:" + port + " " + string(ssh.MarshalAuthorizedKey(host.PublicKey()))
	write(".ssh/known_hosts", known)
	encoded := base64.StdEncoding.EncodeToString([]byte(testssh.Password))
	write(".config/filezilla/sitemanager.xml", fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<FileZilla3 version="3.68.1" platform="*nix"><Servers><Folder expanded="1">Clients
	<Server><Host>%s</Host><Port>%s</Port><Protocol>1</Protocol><Type>0</Type><User>%s</User><Pass encoding="base64">%s</Pass><Logontype>1</Logontype><Name>Shop</Name><RemoteDir>1 0 3 srv 3 www</RemoteDir></Server>
</Folder></Servers></FileZilla3>`, address, port, testssh.User, encoded))
	bookmark := write("from a mac/Shop.duck", fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict><key>Protocol</key><string>sftp</string><key>Nickname</key><string>From a Mac</string><key>Hostname</key><string>localhost</string>
<key>Port</key><string>%s</string><key>Username</key><string>%s</string><key>Path</key><string>/srv</string></dict></plist>`, port, testssh.User))
	ini := write("WinSCP.ini", fmt.Sprintf("[Sessions\\Work/Shop%%20two]\nHostName=%s\nPortNumber=%s\nUserName=%s\nPasswordPlain=%s\nRemoteDirectory=/srv/www\n", address, port, testssh.User, testssh.Password))

	e := start(t, "HOME="+settings, "XDG_CONFIG_HOME=")
	command := func(e *engine, input string, wantCode int, args ...string) string {
		t.Helper()
		out, errOut, code := e.run(input, args...)
		if code != wantCode {
			t.Fatalf("%s: exit code %d, want %d\n%s%s", strings.Join(args, " "), code, wantCode, out, errOut)
		}
		return out + errOut
	}
	saved := func(e *engine) map[string]wire.Connection {
		t.Helper()
		var all []wire.Connection
		if err := e.do(http.MethodGet, "/v1/connections", nil, &all); err != nil {
			t.Fatal(err)
		}
		byLabel := map[string]wire.Connection{}
		for _, c := range all {
			if !c.BuiltIn {
				byLabel[c.Label] = c
			}
		}
		return byLabel
	}
	if out := command(e, "", 0, "import"); !regexp.MustCompile(`sitemanager\.xml +there`).MatchString(out) { // the column is as wide as its longest path
		t.Errorf("filebridge does not find FileZilla:\n%s", out)
	}
	command(e, "", 0, "import", "filezilla", "--all")
	command(e, testssh.Password+"\n", 0, "import", filepath.Dir(bookmark), "--only", "From a Mac", "--secret", "From a Mac:pass")
	command(e, "", 0, "import", ini, "--only", "Work/Shop two")
	all := saved(e)
	if len(all) != 2 { // the third one is the first one once more
		t.Fatalf("there are %+v", all)
	}
	shop := all["Shop"]
	if shop.Root != "/" || shop.Start != "srv/www" || len(shop.Groups) != 1 || shop.Groups[0] != "Clients" {
		t.Errorf("got %+v", shop)
	}
	if out := command(e, "", 0, "ls", "Shop:"+shop.Start); !strings.Contains(out, "index.html") {
		t.Errorf("the list has %q", out)
	}

	file := filepath.Join(settings, "servers.json")
	if out := command(e, "", 0, "export", "--all", "-f", file); !strings.Contains(out, "2 connections are in ") {
		t.Errorf("got %q", out)
	}
	text, err := os.ReadFile(file)
	if err != nil || strings.Contains(string(text), testssh.Password) || strings.Contains(string(text), encoded) || !json.Valid(text) {
		t.Fatalf("%v, or a password is in the file:\n%s", err, text)
	}
	settings = t.TempDir()
	write(".ssh/known_hosts", known)
	other := start(t, "HOME="+settings, "XDG_CONFIG_HOME=")
	if out := command(other, "", 1, "import", file, "--only", "Shop"); !strings.Contains(out, "Shop needs the password") {
		t.Errorf("got %q", out)
	}
	command(other, testssh.Password+"\n", 0, "import", file, "--only", "Shop", "--secret", "Shop:pass")
	if out := command(other, "", 0, "ls", "Shop:"+saved(other)["Shop"].Start); !strings.Contains(out, "index.html") {
		t.Errorf("on the other computer, the list has %q", out)
	}
}
