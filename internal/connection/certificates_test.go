package connection

import (
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testtls"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Everybody can see which certificates the user has accepted for a connection, and a second connection like it has none of them: a yes is for one.
func TestAcceptedCertificatesOfAConnection(t *testing.T) {
	s, f := serviceWith(t, "test", options{"host": "a.example", "user": "me", "pass": "obscured:old"})
	shown := testtls.Certificate(t, nil, nil)
	accepted := store.Certificate{Address: "a.example:443", Content: shown.Certificate[0], AcceptedAt: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)}
	if err := f.Store.Edit("c_1", nil, func(c *store.Connection) error { c.Certificates = []store.Certificate{accepted}; return nil }); err != nil {
		t.Fatal(err)
	}
	c, err := s.Get("c_1")
	if err != nil || len(c.Certificates) != 1 {
		t.Fatalf("%+v, %v", c, err)
	}
	if got := c.Certificates[0]; got.Fingerprint != testtls.Fingerprint(shown) || got.Address != "a.example:443" || !got.AcceptedAt.Equal(accepted.AcceptedAt) || !got.SelfSigned ||
		got.SignedBy != "the NAS of somebody" || len(got.Names) != 2 || got.Why != nil || got.Question != nil {
		t.Errorf("%+v", got)
	}
	made, err := s.Copy(t.Context(), "c_1", wire.NewCopy{Label: "again"})
	if err != nil || len(made.Connection.Certificates) != 0 || len(saved(t, f, made.Connection.ID).Certificates) != 0 {
		t.Errorf("the copy: %+v, %v", made.Connection.Certificates, err)
	}
	if first := saved(t, f, "c_1"); len(first.Certificates) != 1 {
		t.Errorf("the first one: %+v", first.Certificates)
	}
	if err := s.Distrust(wire.LocalID); wire.CodeOf(err) != wire.CodeNotFound {
		t.Error(err)
	}
}
