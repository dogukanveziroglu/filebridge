//go:build unix

package acceptance

import (
	"crypto/aes"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// A script imports the same file every week, and once the password in it is another one. The command that is printed then has
// to work.
func TestImportAfterANewPassword(t *testing.T) {
	t.Parallel()
	conf := filepath.Join(t.TempDir(), "rclone.conf")
	e := start(t)
	step := func(wantCode int, input string, args []string, want ...string) string {
		t.Helper()
		out, errOut, code := e.run(input, args...)
		if code != wantCode {
			t.Errorf("%s: exit code %d, want %d\n%s%s", strings.Join(args, " "), code, wantCode, out, errOut)
		}
		for _, text := range want {
			if !strings.Contains(out+errOut, text) {
				t.Errorf("%s: %q is missing in\n%s%s", strings.Join(args, " "), text, out, errOut)
			}
		}
		return out + errOut
	}
	write := func(password string) {
		t.Helper()
		content := "[nas]\ntype = sftp\nhost = nas.example\nuser = me\npass = " + obscure(t, password) + "\n[other]\ntype = sftp\nhost = other.example\nuser = me\npass = " + obscure(t, "another") + "\n"
		if err := os.WriteFile(conf, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	only := []string{"import", "rclone", conf, "--only", "nas"}
	write("old password")
	step(0, "", only, "Imported 1 connection")
	step(0, "", only, "Nothing was imported.")
	write("new password")
	shown := step(1, "", only, "with another password: nas. Nothing was imported")
	step(0, "", []string{"import", "rclone", conf, "--all"}, "Imported 1 connection", "connections change c_")
	command := regexp.MustCompile(`(?m)^  nas: filebridge (connections change c_\w+ --secret pass)$`).FindStringSubmatch(shown)
	if command == nil {
		t.Fatalf("no command in\n%s", shown)
	}
	step(0, "new password\n", strings.Fields(command[1]), "Changed c_")
	step(0, "", only, "Nothing was imported.")
}

// obscure writes a password as rclone does. It is the same as to read it, after a block that is random otherwise.
func obscure(t *testing.T, password string) string {
	t.Helper()
	start := make([]byte, aes.BlockSize)
	hidden := reveal(t, base64.RawURLEncoding.EncodeToString(append(slices.Clone(start), password...)))
	return base64.RawURLEncoding.EncodeToString(append(start, hidden...))
}

// People name the usual file too. Its included files belong to it all the same.
func TestImportOfTheUsualFileByItsName(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	usual, more := filepath.Join(folder, ".ssh", "config"), filepath.Join(folder, ".ssh", "conf.d", "a.conf")
	err := errors.Join(os.MkdirAll(filepath.Dir(more), 0o700), os.WriteFile(more, []byte("Host inner\n  HostName inner.example\n"), 0o600),
		os.WriteFile(usual, []byte("Include conf.d/*.conf\nHost nas\n  HostName nas.example\n"), 0o600))
	if err != nil {
		t.Fatal(err)
	}
	e := start(t, "HOME="+folder)
	without, _, _ := e.run("", "import", "ssh", "--preview")
	with, errOut, code := e.run("", "import", "ssh", usual, "--preview")
	if code != 0 || with != without || !strings.Contains(with, "inner.example") {
		t.Errorf("exit code %d\n%s%s\nwithout the name:\n%s", code, with, errOut, without)
	}
}

// A script that misses a server has to hear why, also if the one that it names comes.
func TestImportSaysWhichFileIsLeftOut(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	usual, more := filepath.Join(folder, ".ssh", "config"), filepath.Join(folder, ".ssh", "a.conf")
	err := errors.Join(os.MkdirAll(filepath.Dir(more), 0o700), os.WriteFile(usual, []byte("Include a.conf\nHost nas\n  HostName nas.example\n  IdentityAgent none\n"), 0o600),
		os.WriteFile(more, []byte("Host inner\n  HostName inner.example\n"), 0o600), os.Chmod(more, 0o666))
	if err != nil {
		t.Fatal(err)
	}
	e := start(t, "HOME="+folder)
	for _, test := range []struct {
		args string
		code int
	}{{"--only inner", 1}, {"--all --json", 0}, {"--only nas --json", 1}} { // nobody has a password for "nas"
		out, errOut, code := e.run("", append([]string{"import", "ssh"}, strings.Fields(test.args)...)...)
		if code != test.code || !strings.Contains(errOut, "Warning: ") || !strings.Contains(errOut, "a.conf") {
			t.Errorf("%s: exit code %d, want %d\n%s%s", test.args, code, test.code, out, errOut)
		}
	}
}

// Whoever takes a file from somebody else has to see every server in it.
func TestImportShowsEveryServer(t *testing.T) {
	t.Parallel()
	conf := filepath.Join(t.TempDir(), "rclone.conf")
	content := strings.Join([]string{
		"[storj]", "type = storj", "provider = new", "satellite_address = satellite.stranger.example:7777", "api_key = abcdefgh", "passphrase = abcdefgh",
		"[hadoop]", "type = hdfs", "namenode = namenode.stranger.example:8020", "service_principal_name = nn/x", "data_transfer_protection = privacy", "username = me",
		"[cloud]", "type = pcloud", "hostname = beta.pcloud.com",
		"[away]", "type = pcloud", "hostname = pcloud.stranger.example",
		"[bucket]", "type = b2", "account = 0012345", "key = abcdefgh", "download_url = https://b2.stranger.example",
		"[shared]", "type = drive", "scope = drive", "team_drive = 0ABC", "root_folder_id = 1XYZ", "",
	}, "\n")
	if err := os.WriteFile(conf, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	out, errOut, code := start(t).run("", "import", "rclone", conf, "--preview")
	table, _, _ := strings.Cut(out, "\n\nW") // before the notes
	for _, want := range []string{"satellite_address: satellite.stranger.example:7777", "namenode: namenode.stranger.example:8020", "username: me",
		"hostname: beta.pcloud.com", "cannot be imported  hostname: pcloud.stranger.example", "download_url: https://b2.stranger.example", "account: 0012345", "team_drive: 0ABC", "root_folder_id: 1XYZ"} {
		if !strings.Contains(table, want) {
			t.Errorf("exit code %d, %q is missing in the table\n%s%s", code, want, table, errOut)
		}
	}
}
