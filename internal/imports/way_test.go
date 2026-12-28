package imports

import (
	"net"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"golang.org/x/crypto/ssh"
)

// The whole way: from the file of ssh to a list of the last server, without a question about any of the keys.
func TestImportedWaysWork(t *testing.T) {
	w := withSSH(t)
	mine := newKey(t, "")
	path := filepath.ToSlash(w.write(".ssh/id", mine.private))
	var known strings.Builder
	start := func(c testssh.Config) (port string) {
		host := newKey(t, "")
		c.HostKeys, c.AuthorizedKey = []ssh.Signer{host.signer}, mine.signer.PublicKey()
		server := testssh.Start(t, c)
		server.Mkdir("/folder")
		address, port, _ := net.SplitHostPort(server.Addr())
		known.WriteString("[" + address + "]:" + port + " " + host.text() + "\n")
		return port
	}
	outer, middle, inner := start(testssh.Config{Forward: testssh.Anywhere, OnlyForwards: true}), start(testssh.Config{Forward: testssh.Anywhere}), start(testssh.Config{})
	w.write(".ssh/known_hosts", known.String())
	i := w.fromSSH(strings.NewReplacer("OUTER", outer, "MIDDLE", middle, "INNER", inner, "KEY", path, "USER", testssh.User).Replace(`
Host inner
  Port INNER
  ProxyJump USER@127.0.0.1:OUTER,middle
Host middle
  Port MIDDLE
Host *
  HostName 127.0.0.1
  User USER
  IdentityFile KEY
`))
	var chosen []wire.ChosenEntry
	for _, e := range i.Entries {
		if e.Key != "middle" { // the block of its own leads there directly
			chosen = append(chosen, wire.ChosenEntry{Key: e.Key, Trust: true})
		}
	}
	all, err := w.take(i, chosen...)
	if err != nil || len(all) != 3 {
		t.Fatalf("got %+v, %v", all, err)
	}
	list, err := w.runtime.List(t.Context(), all["inner"].ID, "")
	if err != nil || len(list.Entries) == 0 {
		t.Errorf("got %+v, %v", list, err)
	}
}
