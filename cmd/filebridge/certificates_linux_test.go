package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// aboutCertificate is a question of the engine. old is empty if the user has accepted none before.
func aboutCertificate(id, old string) *wire.Challenge {
	return &wire.Challenge{ID: id, Address: "nas.example:5006", Fingerprint: "AA:BB", OldFingerprint: old, Certificate: &wire.Certificate{
		Address: "nas.example:5006", Fingerprint: "AA:BB", Names: []string{"nas\x1b[2J.local", "192.0.2.7"}, SignedBy: "my NAS", SelfSigned: true,
		ValidFrom: time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC), ValidUntil: time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC), Why: []string{"It is for another address.", "It has signed itself."},
		Question: &wire.CertificateQuestion{Title: "Is this your server?", Text: []string{"Nothing was sent."}, Advice: []string{"Compare it."}, Yes: "Trust it"},
	}}
}

// The commands ask with the words of the engine, which the screens have too. Only a word that somebody types is a yes, and Enter is none.
func TestCertificateAtTheTerminal(t *testing.T) {
	f := startFake(t)
	for _, step := range []struct {
		old, typed, decision, word string
	}{
		{"", "\n", "", `type "yes"`}, {"", "y\n", "", `type "yes"`}, {"", "\x04", "", `type "yes"`}, {"", "yes\n", wire.DecisionAccept, `type "yes"`},
		{"CC:DD", "\n", "", `type "replace"`}, {"CC:DD", "yes\n", "", `type "replace"`}, {"CC:DD", "replace\n", wire.DecisionReplace, `type "replace"`},
	} {
		f.challenge, f.decision = aboutCertificate("ch1", step.old), ""
		r := f.typed(t, step.typed, "ls", "c_1")
		if (r.code == exitOK) != (step.decision != "") || f.decision != step.decision {
			t.Errorf("%q: %+v, decision %q", step.typed, r, f.decision)
		}
		contains(t, "screen", r.errOut, "Is this your server?\nNothing was sent.\n\nWhy this computer does not trust it:\n  - It is for another address.\n  - It has signed itself.\n",
			"For:       nas\\x1b[2J.local, 192.0.2.7\n", "Signed by: “my NAS” (the server itself)\n", "SHA-256:   AA:BB\n", "Compare it.\n", "To trust this certificate from now on, "+step.word)
		if step.decision == "" {
			contains(t, "without a yes", r.errOut, "the certificate is not trusted, so nothing was sent there")
		}
		if step.old != "" {
			contains(t, "the old one", r.errOut, "SHA-256 of the one before: CC:DD\n")
		}
	}
}

// If the server was trusted before, the engine wants the word, and the commands ask for it.
func TestCertificateThatWasTrustedBefore(t *testing.T) {
	f := startFake(t)
	for typed, decision := range map[string]string{"\n": "", "yes\n": "", "replace\n": wire.DecisionReplace} {
		f.challenge, f.decision = aboutCertificate("ch1", ""), ""
		f.challenge.Certificate.Question.Word, f.challenge.Certificate.MoreNames = "replace", 3
		r := f.typed(t, typed, "ls", "c_1")
		if (r.code == exitOK) != (decision != "") || f.decision != decision {
			t.Errorf("%q: %+v, decision %q", typed, r, f.decision)
		}
		contains(t, "screen", r.errOut, `To trust this certificate from now on, type "replace"`, "192.0.2.7 and 3 more\n", "!the one before")
	}
	f.challenge = aboutCertificate("ch1", "")
	f.challenge.Certificate.Question.Word = "replace"
	contains(t, "errors", f.run(t, "", "ls", "c_1").errOut, "trust ch1 --replace\n")
}

func TestCertificateInScripts(t *testing.T) {
	f := startFake(t)
	f.challenge = aboutCertificate("ch1", "CC:DD")
	contains(t, "errors", f.run(t, "replace\n", "ls", "c_1").errOut, "Compare it.", "If it is the right one, trust it with: ", "trust ch1 --replace\n")
	if f.decision != "" {
		t.Errorf("decision %q", f.decision)
	}
	contains(t, "answer", f.run(t, "", "ls", "c_1", "--json").out, `"certificate":{"address":"nas.example:5006"`)
}

func TestAcceptedCertificates(t *testing.T) {
	f := startFake(t)
	accepted := *aboutCertificate("", "").Certificate
	accepted.Why, accepted.Question, accepted.AcceptedAt = nil, nil, new(time.Date(2026, 3, 4, 12, 0, 0, 0, time.UTC))
	f.listed = []wire.Connection{{ID: "c_1", Label: "NAS", Type: "webdav", Certificates: []wire.Certificate{accepted}}, {ID: "c_2", Label: "other", Type: "webdav"}}
	contains(t, "list", f.run(t, "", "connections").out, "CERTIFICATE", "accepted by you")
	r := f.run(t, "", "connections", "certificates", "NAS")
	contains(t, "one", r.out, "nas.example:5006, accepted on 2026-03-04", "SHA-256:   AA:BB\n")
	contains(t, "none", f.run(t, "", "connections", "certificates", "other").errOut, "You have accepted no certificate for this connection.")
	if r := f.run(t, "", "connections", "certificates", "NAS", "--forget"); r.code != exitOK || !strings.Contains(r.out, "Forgotten. The next use") {
		t.Errorf("%+v", r)
	}
	other := accepted
	other.Address = "files.example:443"
	f.listed[0].Certificates = []wire.Certificate{accepted, other}
	contains(t, "two", f.run(t, "", "connections", "certificates", "NAS", "--forget").out, "Forgotten, for all 2 addresses: nas.example:5006 and files.example:443. The next use")
	if slices.ContainsFunc(f.listed, func(c wire.Connection) bool { return len(c.Certificates) > 0 }) {
		t.Error("it is still accepted")
	}
	contains(t, "list", f.run(t, "", "connections").out, "!CERTIFICATE")
	if r := f.run(t, "", "connections", "certificates", "NAS", "--forget"); r.code == exitOK {
		t.Errorf("%+v", r)
	}
}
