package acceptance

import (
	"os/user"
	"path/filepath"
	"regexp"
	"testing"
)

// ProxyJump in the configuration of SSH: whoever takes the server gets the one on the way too.
func TestImportOfAServerBehindABastion(t *testing.T) {
	t.Parallel()
	e := start(t)
	remote := t.TempDir()
	write(t, filepath.Join(remote, "a.txt"), []byte("content"))
	inner := startSSH(t, "ForceCommand internal-sftp -d "+remote+"\n")
	gate := startSSH(t, bastion(inner.address()))
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	block := func(name string, s *sshServer, more string) string {
		return "Host " + name + "\n  HostName 127.0.0.1\n  Port " + s.port + "\n  User " + me.Username + "\n  IdentityFile " + s.key + "\n" + more
	}
	config := filepath.Join(t.TempDir(), "config")
	write(t, config, []byte(block("gate", gate, "")+block("inner", inner, "  ProxyJump gate\n")+block("other", inner, "")))
	imported := e.wantRun(0, "import", "ssh", config, "--only", "inner")
	wantTexts(t, "the import", imported, "through: gate\n", "Imported 2 connections:\n")

	list := e.wantRun(0, "connections")
	toInner := regexp.MustCompile(`(?m)^(c_\w+) +sftp +gate +inner$`).FindStringSubmatch(list)
	if toInner == nil {
		t.Fatalf("the server is not reached through the bastion:\n%s", list)
	}
	wantTexts(t, "the import", imported, "Test one with: filebridge connections check "+toInner[1]+"\n") // the bastion has no files
	wantTexts(t, "question 1", e.trustNext(toInner[1]), "The server "+gate.address()+" is not known yet.\n")
	wantTexts(t, "question 2", e.trustNext(toInner[1]), "The server "+inner.address()+" via "+gate.address()+" is not known yet.\n")
	wantTexts(t, "ls", e.wantRun(0, "ls", toInner[1]+":"), "  a.txt\n")
	wantTexts(t, "once more", e.wantRun(0, "import", "ssh", config, "--only", "inner"), "Nothing was imported.\n")
}
