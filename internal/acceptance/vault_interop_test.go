//go:build linux

package acceptance

import (
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator/testcli"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// TestVaultWithCryptomatorCLI passes a new vault from the engine to cryptomator-cli and back. Each opens it after the other has closed it.
func TestVaultWithCryptomatorCLI(t *testing.T) {
	testcli.Path(t)
	e := start(t)
	e.secrets = append(e.secrets, vaultPassword)
	root := t.TempDir()
	c, err := e.create(wire.NewConnection{
		Type: "cryptomator", Label: "Letters", NewVault: true, Remember: new(true),
		Options:  map[string]string{"password": vaultPassword},
		BuildsOn: []wire.Reference{{Connection: wire.LocalID, Path: strings.TrimPrefix(root, "/")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if c.Vault == nil || c.Vault.Locked || c.Vault.Pending || !c.Vault.Remembered {
		t.Fatalf("the new vault is not ready: %+v", c.Vault)
	}
	v := &place{engine: e, connection: c.ID, root: root}
	from := e.here()
	short, long := "docs/letter.txt", "docs/"+strings.Repeat("ş", 85)+".bin"
	want := map[string]string{"docs/": "", short: "first letter", long: "first attachment"}
	put(t, from.root, want)
	e.complete(e.copy("", v.at(""), from.at("docs")))
	compareTrees(t, "first versions", filesInVault(t, root), want)

	want[short], want[long] = "second letter", strings.Repeat("\x00\xffabc", 20001)
	put(t, from.root, want)
	replaced := e.complete(e.copy(wire.Replace, v.at("docs"), from.at(short), from.at(long)))
	if replaced.Files.Replaced != 2 {
		t.Fatalf("expected two replacements: %s", summary(replaced))
	}
	compareTrees(t, "replaced by filebridge", filesInVault(t, root), want)
	at := "/v1/connections/" + c.ID
	if err := e.do(http.MethodPost, at+"/lock", wire.Lock{}, nil); err != nil {
		t.Fatal(err)
	}
	testcli.WithVault(t, root, vaultPassword, func(mount string) {
		compareTrees(t, "read by cryptomator-cli", readFiles(t, mount), want)
		changed := map[string]string{
			short: "reply", long: "a shorter attachment",
			"docs/answer/" + strings.Repeat("a", 180): strings.Repeat("their bytes\x00", 6000),
		}
		writeFiles(t, mount, changed)
		want["docs/answer/"] = ""
		maps.Copy(want, changed)
	})

	compareTrees(t, "written by cryptomator-cli", filesInVault(t, root), want)
	if err := e.do(http.MethodPost, at+"/unlock", wire.Unlock{Password: vaultPassword, Remember: true}, nil); err != nil {
		t.Fatal(err)
	}
	out := e.here()
	e.complete(e.copy("", out.at(""), v.at("docs")))
	compareTrees(t, "read by filebridge", readFiles(t, out.root), want)
}
