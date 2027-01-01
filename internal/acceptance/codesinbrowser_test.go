//go:build unix

package acceptance

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Somebody signs in with a one-time code in the screens. The steps are in ui/e2e/code.spec.ts.
func TestCodeInBrowser(t *testing.T) {
	s := startScreens(t)
	codes, remote := &testssh.Codes{}, t.TempDir()
	if err := os.WriteFile(filepath.Join(remote, "there.txt"), []byte("there"), 0o600); err != nil {
		t.Fatal(err)
	}
	gate := testssh.Start(t, testssh.Config{Dir: remote, Interview: codes.Interview, MaxSessions: 10, Forward: testssh.Anywhere})
	inner := testssh.Start(t, testssh.Config{Dir: t.TempDir()})
	made, err := s.create(wire.NewConnection{Label: "Gate", Type: "sftp", Options: gate.Options()})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.list(made.ID, "")
	if err := s.trust(wantChallenge(t, err), wire.DecisionAccept); err != nil {
		t.Fatal(err)
	}
	options := inner.Options()
	options["jump"] = made.ID
	behind, err := s.create(wire.NewConnection{Label: "Inner", Type: "sftp", Options: options})
	if err != nil {
		t.Fatal(err)
	}
	// The key of the inner server can be seen only through the first one.
	_, err = s.list(behind.ID, "")
	wantCode(t, err, wire.CodeCodeRequired)
	s.signInWithCode(made.ID, codes)
	_, err = s.list(behind.ID, "")
	if err := s.trust(wantChallenge(t, err), wire.DecisionAccept); err != nil {
		t.Fatal(err)
	}
	gate.DropConnections()
	before := gate.SignIns()
	s.browse("code", map[string]func() any{
		"server": func() any { return map[string]string{"label": "Gate", "behind": "Inner"} },
		"code": func() any {
			code := codes.New()
			s.secrets = append(s.secrets, code)
			return code
		},
		"drop":     func() any { gate.DropConnections(); return nil },
		"sign-ins": func() any { _, wrong := codes.Seen(); return []int{gate.SignIns() - before, wrong} },
	})
}
