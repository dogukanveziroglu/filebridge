package store

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

// An older engine would lose the certificates that the user has accepted, so it must not open such a file. Without any, it can.
func TestCertificatesInTheStore(t *testing.T) {
	s := newStore(t)
	begins := func(version int) {
		t.Helper()
		if line, _, _ := strings.Cut(string(load(t, s.path())), "\n"); !strings.HasPrefix(line, fmt.Sprintf(`{"format":"filebridge-store","version":%d,`, version)) {
			t.Errorf("want version %d, got %s", version, line)
		}
	}
	vault := Connection{ID: "c_2", Label: "vault", Type: "crypt", Options: map[string]string{"password": "x"}, Settled: true}
	must(t, s.Add(Connection{ID: "c_1", Label: "NAS", Type: "webdav", Options: map[string]string{"url": "https://nas"}}))
	must(t, s.Add(vault))
	begins(4)
	accepted := []Certificate{{Address: "nas:443", Content: []byte{1, 2, 3}, AcceptedAt: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)}}
	must(t, s.Edit("c_1", nil, func(c *Connection) error { c.Certificates = accepted; return nil }))
	begins(5)
	s.reopen()
	c, err := s.Connection("c_1")
	if err != nil || !reflect.DeepEqual(c.Certificates, accepted) {
		t.Fatalf("%+v, %v", c, err)
	}
	c.Certificates[0].Address = "elsewhere:443"
	must(t, s.SetOption("c_1", "bearer_token", "renewed"))
	if c, _ := s.Connection("c_1"); c.Certificates[0].Address != "nas:443" {
		t.Error("whoever reads a connection can change what is accepted")
	}
	must(t, s.Edit("c_1", nil, func(c *Connection) error { c.Certificates = nil; return nil }))
	begins(4)
	must(t, s.Delete("c_2"))
	begins(1)
}
