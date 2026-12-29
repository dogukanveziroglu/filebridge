package main

import (
	"fmt"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// behind returns a server that is reached through another one, or directly if through is "".
func behind(id, label, typ, through string) wire.Connection {
	c := wire.Connection{ID: id, Label: label, Type: typ, Options: options("host", label+".example")}
	if through != "" {
		c.Options[jumpOption] = wire.OptionValue{Value: through}
	}
	return c
}

// startBehind starts an engine with a server that is reached through two others.
func startBehind(t *testing.T) *fakeEngine {
	t.Helper()
	f := startFake(t)
	f.types = []string{onlyAWay}
	f.listed = []wire.Connection{
		behind("c_inner", "inner", "sftp", "c_gate2"), behind("c_gate", "gate\x1b[2J", onlyAWay, ""), behind("c_gate2", "gate2", "sftp", "c_gate"),
	}
	return f
}

func TestListOfServersBehindOthers(t *testing.T) {
	f := startBehind(t)
	f.listed = append(f.listed, behind("c_lost", "lost", "sftp", "c_gone"))
	want := "ID       TYPE  ROOT  THROUGH      LABEL\n" +
		"c_inner  sftp        gate2        inner\n" +
		"c_gate   ssh         -            gate\\x1b[2J\n" +
		"c_gate2  sftp        gate\\x1b[2J  gate2\n" +
		"c_lost   sftp        c_gone       lost\n"
	if r := f.run(t, "", "connections"); r.out != want {
		t.Errorf("got\n%s\nwant\n%s", r.out, want)
	}
}

// Somebody who follows the order that is named never gets the same refusal again.
func TestRemoveAServerOnTheWay(t *testing.T) {
	f := startBehind(t)
	needed := func(ids ...string) error {
		return &wire.Error{Code: wire.CodeInUse, Message: "it is needed", Details: &wire.Details{Connections: ids}}
	}
	rm := "filebridge --home " + f.home + " connections rm "
	for _, args := range [][]string{{"c_gate"}, {"--force", "c_gate"}} {
		f.noDelete = needed("c_gate2", "c_inner")
		r := f.run(t, "", append([]string{"connections", "rm"}, args...)...)
		if r.code != exitError {
			t.Errorf("%+v", r)
		}
		contains(t, "rm", r.errOut, "it is needed (in_use)\n", "Remove them first, in this order:\n  inner: "+rm+"c_inner\n  gate2: "+rm+"c_gate2\n", "!--force")
	}
	f.noDelete = needed("c_new")
	contains(t, "one", f.run(t, "", "connections", "rm", "c_gate").errOut, "Remove it first:\n  c_new: "+rm+"c_new\n")
}

func TestAddAServerOnTheWay(t *testing.T) {
	f := startFake(t)
	f.types = []string{onlyAWay}
	r := f.run(t, "", "connections", "add", "ssh", "--label", "gate", "-o", "host=gate.example")
	contains(t, "ssh", r.out, "Added c_new (NAS).", "connections add sftp --label NAME -o host=SERVER -o jump=c_new\n")
	r = f.run(t, "", "connections", "add", "sftp", "--label", "inner", "-o", "host=inner.example", "-o", "jump=c_new")
	if r.code != exitOK || f.created.Options["jump"] != "c_new" {
		t.Errorf("%+v, created %+v", r, f.created)
	}
	contains(t, "sftp", r.out, "Added c_new (NAS).", "!jump=")

	// A script can have an empty variable there.
	f.created = nil
	r = f.run(t, "secret\n", "connections", "add", "sftp", "--label", "inner", "-o", "host=inner.example", "-o", "jump=", "--secret", "pass")
	if r.code != exitUsage || f.created != nil {
		t.Errorf("without a value: %+v, created %+v", r, f.created)
	}
	contains(t, "without a value", r.errOut, "jump needs the ID of a connection; leave the option out to connect directly\n")

	f.fields = []wire.Field{{Name: jumpOption, Kind: wire.KindConnectionRef, Class: "through", Accepts: []string{"sftp", "ssh"}}}
	contains(t, "form", f.run(t, "", "providers", "sftp").out, "jump (connection_ref, through, of type sftp or ssh)\n")
}

// The engine asks for the key of each server on the way, one after the other.
func threeQuestions(f *fakeEngine) {
	gate := wire.Hop{Connection: "c_gate", Label: "gate", Address: "gate.example:22"}
	question := func(id, address string, via ...wire.Hop) *wire.Challenge {
		return &wire.Challenge{ID: id, Address: address, KeyType: "ssh-ed25519", Fingerprint: "SHA256:" + id, Via: via}
	}
	f.challenge = question("ch1", "gate.example:22")
	f.challenges = []*wire.Challenge{
		question("ch2", "gate2.example:22 via gate.example:22", gate),
		question("ch3", "inner.example:22 via gate2.example:22 via gate.example:22", gate, wire.Hop{Connection: "c_gate2", Label: "gate2", Address: "gate2.example:22"}),
	}
	f.between = map[string]string{"ch1": "c_gate", "ch2": "c_gate2"}
}

func TestTrustServersOnTheWay(t *testing.T) {
	f := startBehind(t)
	threeQuestions(f)
	const own, wanted = "Compare this fingerprint with one you got from the owner of the server.\n", "through which the server that you want is reached"
	for i, texts := range [][]string{
		{"The server gate.example:22 is not known yet.\nIt is \"gate\\x1b[2J\", " + wanted, own, "!came through"},
		{"The server gate2.example:22 via gate.example:22 is not known yet.\nIt is \"gate2\", " + wanted, "This key came through \"gate\".", "not with what \"gate\" says", "!" + own},
		{"The server inner.example:22 via gate2.example:22 via gate.example:22 is not known yet.\n  ssh", "This key came through \"gate2\".", "!" + wanted, "!" + own},
	} {
		if i > 0 {
			f.run(t, "", "trust", f.challenge.ID)
		}
		id := fmt.Sprint("ch", i+1)
		contains(t, id, f.run(t, "", "connections", "check", "c_inner").errOut, append(texts, "SHA256:"+id, "trust "+id+"\n")...)
	}
	f.challenge.OldFingerprint = oldKey
	contains(t, "changed", f.run(t, "", "ls", "c_inner").errOut, "HAS CHANGED", oldKey, "The new key came through \"gate2\", which could have sent one of its own.\nAsk the owner of the server", "--replace\n")
}

// What is refused is the sign-in at a server that the user has not named.
func TestErrorsOnTheWay(t *testing.T) {
	f := startBehind(t)
	about := func(code wire.Code, id string) *wire.Error {
		return &wire.Error{Code: code, Message: "something is wrong with it", Details: &wire.Details{Connection: id}}
	}
	home := "filebridge --home " + f.home
	password, test := "To enter a new password or key for \"gate2\", use: "+home+" connections change c_gate2 --secret pass\n", "To test \"gate2\" alone, use: "+home+" connections check c_gate2\n"
	for code, texts := range map[wire.Code][]string{
		wire.CodeRemoteAuthFailed:  {password, "!c_inner", "!To test"},
		wire.CodeRemoteUnreachable: {test, "!c_inner", "!--secret"},
		wire.CodeRemoteTimeout:     {test, "!c_inner", "!--secret"},
		wire.CodeRemoteDenied:      {"!To "},
	} {
		f.noList = about(code, "c_gate2")
		contains(t, string(code), f.run(t, "", "connections", "check", "c_inner").errOut, append(texts, "something is wrong with it ("+string(code)+")\n")...)
	}
	// A password would only be a wrong answer to the question of the server.
	asks := about(wire.CodeRemoteAuthFailed, "c_gate2")
	asks.Details.Asked = "Verification code:"
	f.noList = asks
	contains(t, "a code", f.run(t, "", "connections", "check", "c_inner").errOut, "something is wrong with it", "!To enter", "!--secret")
	f.noList = about(wire.CodeRemoteUnreachable, "")
	contains(t, "directly", f.run(t, "", "ls", "c_inner").errOut, "!To test")
	f.noList = about(wire.CodeRemoteAuthFailed, "")
	contains(t, "directly", f.run(t, "", "ls", "c_inner").errOut, "To enter a new password or key, use: "+home+" connections change c_inner ")

	// Of two servers, only the engine knows which one it is about.
	waiting := waitingFor(wire.CodeRemoteAuthFailed, nil)
	waiting.Sources, waiting.Target, waiting.Reason.Details.Connection = []wire.Location{{Connection: "c_inner"}}, &wire.Location{Connection: "c_other"}, "c_gate2"
	f.queue.set(waiting)
	for _, args := range [][]string{{"transfers", "t_1"}, {"cp", "c_inner:a", "c_other:"}} {
		contains(t, args[0], f.run(t, "", args...).errOut, password)
	}
}

// Not every error about a way is about a wrong ID, so the engine says what helps.
func TestAWayThatCannotBe(t *testing.T) {
	f := startBehind(t)
	f.noChange = wire.Errorf(wire.CodeOptionDenied, "it cannot be changed").WithField(jumpOption)
	contains(t, "another way", f.run(t, "", "connections", "change", "c_inner", "-o", "jump=c_gate").errOut,
		"filebridge: it cannot be changed (option_denied)\n", "This is about the option: jump\n", "!ID")
}
