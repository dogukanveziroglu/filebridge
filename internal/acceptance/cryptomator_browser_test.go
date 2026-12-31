//go:build unix

package acceptance

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator/testvault"
)

// The screens find a vault of Cryptomator at a server, open it, copy out of it and lock it; ui/e2e/vault.spec.ts.
func TestVaultInBrowser(t *testing.T) {
	home := t.TempDir()
	s := startScreens(t, "HOME="+home)
	s.secrets = append(s.secrets, testvault.TheirPassphrase)
	server, folder, _ := serverWithTheirVault(t)
	nas, before := s.addTrusted(server), atServer(t, folder)
	s.browse("vault", map[string]func() any{
		"places": func() any {
			return map[string]string{"home": strings.TrimPrefix(home, "/"), "server": nas, "passphrase": testvault.TheirPassphrase}
		},
	})
	if got, err := os.ReadFile(filepath.Join(home, "one byte")); err != nil || string(got) != "x" {
		t.Errorf("the copy is %q, %v", got, err)
	}
	if after := atServer(t, folder); !maps.Equal(before, after) {
		t.Error("something at the server has changed")
	}
}
