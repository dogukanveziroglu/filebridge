package acceptance

import (
	"maps"
	"net/http"
	"path"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The address of a connection has everything that somebody else needs to see the same files, but for the password. Here he is the same
// engine, and the servers are real.
func TestAddressesOfGuardedServers(t *testing.T) {
	atEveryGuardedServer(t, func(t *testing.T, s guardedServer) {
		p, _, _ := s.connect(t)
		const name = "İş, 100%25 @home; &+#1/a.txt"
		put(t, p.root, map[string]string{name: "the same file"})
		var first wire.Connection
		change := wire.ConnectionChange{Start: new(p.at(path.Dir(name)).Path)}
		if err := p.do(http.MethodPatch, "/v1/connections/"+p.connection, change, &first); err != nil {
			t.Fatal(err)
		}
		if s.options["tls"] != "" { // at another port than 990, no address says that
			if first.Address != "" {
				t.Errorf("the address is %s", first.Address)
			}
			return
		}
		var found wire.Address
		if err := p.do(http.MethodPost, "/v1/addresses", wire.TypedAddress{Address: first.Address}, &found); err != nil {
			t.Fatalf("%q: %v", first.Address, err)
		}
		if len(found.Matches) != 1 || found.Matches[0] != (wire.Match{Connection: p.connection, Path: first.Start}) {
			t.Errorf("%s leads to %+v", first.Address, found.Matches)
		}
		n := wire.NewConnection{Label: found.Label, Type: found.Types[0], Root: found.Root, Start: found.Start, Options: maps.Clone(found.Options)}
		n.Options["pass"] = realPassword
		second, err := p.create(n)
		if err != nil {
			t.Fatal(err)
		}
		list, err := p.list(second.ID, second.Start)
		if err != nil {
			t.Fatalf("%s: %v", first.Address, err)
		}
		if len(list.Entries) != 1 || list.Entries[0].Name != path.Base(name) {
			t.Errorf("%s shows %+v", first.Address, list.Entries)
		}
		if strings.Contains(first.Address, realPassword) {
			t.Errorf("the address is %s", first.Address)
		}
	})
}
