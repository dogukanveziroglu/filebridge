package rcl

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// connectionsTo counts the connections to a port of this computer that are open.
func connectionsTo(t *testing.T, address string) (n int) {
	t.Helper()
	_, port, _ := net.SplitHostPort(address)
	number, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}
	table, err := os.ReadFile("/proc/net/tcp")
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(table)) {
		const isOpen = "01"
		if fields := strings.Fields(line); len(fields) > 3 && strings.HasSuffix(fields[1], fmt.Sprintf(":%04X", number)) && fields[3] == isOpen {
			n++
		}
	}
	return n
}

// The channels in one connection with the server of OpenSSH, which allows three sessions here. It has no PAM in tests, so it cannot ask, and
// the engine is told that it does. Everything has to go over the connection that is there already.
func TestOneConnectionToOpenSSH(t *testing.T) {
	r, s := testRuntime(t, nil)
	folder := t.TempDir()
	server := startSSHD(t, s, "c_one", "sftp", "", nil, "MaxSessions 3", "ForceCommand internal-sftp -d "+folder)
	contents := map[string][]byte{}
	random := rand.NewChaCha8([32]byte{})
	for n := range 8 {
		name, content := fmt.Sprintf("file-%d", n), make([]byte, 3<<20+n)
		random.Read(content)
		contents[name] = content
		if err := os.WriteFile(filepath.Join(folder, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if now := beginSignIn(t, r, "c_one"); now.State != wire.SignInDone {
		t.Fatalf("%+v, %+v", now, now.Error)
	}
	r.asking.Store("c_one", true)
	var work sync.WaitGroup
	for name, content := range contents {
		work.Go(func() {
			for range 2 {
				if got, err := readAll(r, "c_one", name, nil); err != nil || !bytes.Equal([]byte(got), content) {
					t.Errorf("%s: %d bytes, want %d, %v", name, len(got), len(content), err)
				}
				if names, err := listNames(t, r, "c_one"); err != nil || len(strings.Fields(names)) != len(contents) {
					t.Errorf("the folder has %q, %v", names, err)
				}
			}
		})
	}
	work.Wait()
	if n := connectionsTo(t, server.address); n != 1 {
		t.Errorf("%d connections to the server, want 1", n)
	}
}
