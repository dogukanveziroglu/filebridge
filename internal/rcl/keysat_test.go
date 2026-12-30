package rcl

import (
	"io"
	"maps"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"

	"golang.org/x/crypto/ssh"
)

// atAnotherAddress lets a server be reached at another port too, and returns that.
func atAnotherAddress(t *testing.T, server *testssh.Server) (port string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			in, err := l.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", server.Addr())
			if err != nil {
				in.Close()
				return
			}
			for _, pair := range [][2]net.Conn{{in, out}, {out, in}} {
				go func() {
					defer pair[0].Close()
					defer pair[1].Close()
					_, _ = io.Copy(pair[0], pair[1])
				}()
			}
		}
	}()
	_, port, _ = net.SplitHostPort(l.Addr().String())
	return port
}

func withPort(c store.Connection, port string) map[string]string {
	options := maps.Clone(c.Options)
	options["port"] = port
	return options
}

// An SSH server that leads to three others has a new address. It proves with its key that it is the same one, before anybody signs in
// there. After the save nobody is asked about any of the four.
func TestServerWithANewAddress(t *testing.T) {
	r, s := testRuntime(t, nil)
	outer := gate(t, s, "c_gate", testssh.Config{})
	one := behindWith(t, s, "c_one", "c_gate", testssh.Config{Forward: testssh.Anywhere}, outer)
	two := behind(t, s, "c_two", "c_gate", outer)
	three := behind(t, s, "c_three", "c_one", outer, one)
	trustedServer(t, s, "c_alone", testssh.Config{})
	port := atAnotherAddress(t, outer)
	c, err := s.Connection("c_gate")
	if err != nil {
		t.Fatal(err)
	}
	keys := r.KeysAt(t.Context(), c, withPort(c, port))
	outside := "127.0.0.1:" + port
	want := []string{outside, one.Addr() + " via " + outside, three.Addr() + " via " + one.Addr() + " via " + outside, two.Addr() + " via " + outside}
	got := make([]string, len(keys))
	for i, key := range keys {
		got[i] = key.Address
	}
	if !slices.Equal(got, want) || outer.LoginAttempts() != 0 {
		t.Fatalf("the keys are for %q, want %q; %d sign-ins", got, want, outer.LoginAttempts())
	}
	if _, found, _ := s.TrustedKey(outside); found {
		t.Error("something was saved")
	}
	if err := r.Edit("c_gate", keys, withOptions(map[string]string{"port": port})); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"c_three", "c_two", "c_one"} {
		wantFile(t, r, id)
	}

	// One of those behind it has a new address too.
	if c, err = s.Connection("c_one"); err != nil {
		t.Fatal(err)
	}
	keys = r.KeysAt(t.Context(), c, withPort(c, atAnotherAddress(t, one)))
	if len(keys) != 2 || !strings.HasSuffix(keys[0].Address, " via "+outside) || !strings.HasSuffix(keys[1].Address, " via "+keys[0].Address) {
		t.Errorf("the keys are %+v", keys)
	}
}

// Without the same key there is no proof, and nobody has tried to sign in.
func TestAnotherServerAtANewAddress(t *testing.T) {
	r, s := testRuntime(t, func(l *limits) { l.probe = 500 * time.Millisecond })
	trustedServer(t, s, "c_1", testssh.Config{})
	unknown := testssh.Start(t, testssh.Config{})
	s.addSFTP("c_unknown", unknown)
	other := testssh.Start(t, testssh.Config{HostKeys: []ssh.Signer{testssh.NewKey(t, ssh.KeyAlgoED25519)}})
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	for what, test := range map[string]struct{ id, address string }{
		"another key":                    {"c_1", other.Addr()},
		"no answer":                      {"c_1", silent.Addr().String()},
		"nobody there":                   {"c_1", testssh.Port(t)},
		"nobody has trusted the old one": {"c_unknown", "127.0.0.1:" + atAnotherAddress(t, unknown)},
	} {
		c, err := s.Connection(test.id)
		if err != nil {
			t.Fatal(err)
		}
		_, port, _ := net.SplitHostPort(test.address)
		if keys := r.KeysAt(t.Context(), c, withPort(c, port)); len(keys) != 0 {
			t.Errorf("%s: the keys are %+v", what, keys)
		}
	}
	if n := other.LoginAttempts() + unknown.LoginAttempts(); n != 0 {
		t.Errorf("%d sign-ins", n)
	}
}
