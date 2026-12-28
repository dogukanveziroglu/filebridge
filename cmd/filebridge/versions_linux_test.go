package main

import (
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The first request to a server can be the one about an old version.
func TestVersionsAskAboutAKey(t *testing.T) {
	for want, args := range map[string][]string{
		"i_1      -     -     Replaced by filebridge": {"versions", "c_1:a"},
		`/in/a\x0ab.txt`: {"versions", "save", "c_1:a", "i_1"},
	} {
		f := startFake(t)
		f.challenge = &wire.Challenge{ID: "ch", Address: "nas.example:22", KeyType: "ssh-ed25519", Fingerprint: newKey}
		f.services.versions = wire.FileVersions{Complete: true, Versions: []wire.FileVersion{{ID: "i_1", Trash: "i_1"}}}
		f.services.noVersion = &wire.Error{Code: wire.CodeTrustRequired, Message: "the key is new", Details: &wire.Details{Challenge: f.challenge}}
		r := f.at(t, "yes\n", args...)
		if r.code != exitOK || f.decision != wire.DecisionAccept || len(f.services.asked) != 2 {
			t.Errorf("%q: got %+v, the decision %q, asked %q", args, r, f.decision, f.services.asked)
		}
		contains(t, "the question", r.errOut, "nas.example:22", newKey, `type "yes"`)
		contains(t, "the result", r.out, want)
	}
}
