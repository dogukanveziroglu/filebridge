//go:build unix

package acceptance

import (
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testtls"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Somebody looks at the certificate of a server at home in the screens, and at the next one. The steps are in ui/e2e/certificates.spec.ts.
func TestCertificatesInBrowser(t *testing.T) {
	s := startScreens(t)
	s.secrets = append(s.secrets, realCertificatePassword)
	root, first, second := t.TempDir(), testtls.Certificate(t, nil, nil), testtls.Certificate(t, nil, nil)
	put(t, root, map[string]string{"a.txt": "one"})
	f, options := davBehindTLS(t, root, first)
	if _, err := s.create(wire.NewConnection{Label: "NAS", Type: "webdav", Options: options}); err != nil {
		t.Fatal(err)
	}
	s.browse("certificates", map[string]func() any{
		"server": func() any {
			return map[string]string{"label": "NAS", "address": f.Address(), "first": testtls.Fingerprint(first), "second": testtls.Fingerprint(second)}
		},
		"swap":     func() any { f.Show(second); return nil },
		"received": func() any { return len(f.Received()) },
	})
}
