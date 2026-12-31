//go:build unix

package acceptance

import (
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/testtls"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests ask about certificates that this computer does not trust, with the whole program. The rules for a single connection are tried in
// internal/rcl/certificates_test.go.

// davBehindTLS starts a WebDAV server for a folder that shows a certificate, and returns the options for it.
func davBehindTLS(t *testing.T, root string, shown *tls.Certificate) (*testtls.Front, map[string]string) {
	server := startDavServer(t, root)
	f := testtls.NewFront(t, shown, strings.TrimPrefix(server.URL, "http://"))
	return f, map[string]string{"url": "https://" + f.Address(), "vendor": "other", "user": "me", "pass": realCertificatePassword}
}

const realCertificatePassword = "certificate-pass-1"

// yes answers the question about a certificate, which has to be this one.
func (e *engine) yes(err error, shown *tls.Certificate) {
	e.t.Helper()
	c := wantChallenge(e.t, err)
	if c.Certificate == nil || c.Fingerprint != testtls.Fingerprint(shown) {
		e.t.Fatalf("the question is about %+v", c)
	}
	decision := wire.DecisionAccept
	if c.OldFingerprint != "" {
		decision = wire.DecisionReplace
	}
	if err := e.trust(c, decision); err != nil {
		e.t.Fatal(err)
	}
}

func asksAboutCertificate(t wire.Transfer) bool {
	return isWaiting(t) && t.Reason.Code == wire.CodeTrustRequired && t.Reason.Details != nil && t.Reason.Details.Challenge != nil && t.Reason.Details.Challenge.Certificate != nil
}

// The server gets a new certificate in the middle of a file, or somebody comes in between. Nothing is lost and nothing has failed: the transfer
// waits, also in the next engine, and goes on after the yes.
func TestCertificateChangesDuringACopy(t *testing.T) {
	t.Parallel()
	first, second := testtls.Certificate(t, nil, nil), testtls.Certificate(t, nil, nil)
	for name, begin := range map[string]func(t *testing.T) (f *testtls.Front, typ, root string, options map[string]string, tree func() map[string]string){
		"WebDAV": func(t *testing.T) (*testtls.Front, string, string, map[string]string, func() map[string]string) {
			root := t.TempDir()
			f, options := davBehindTLS(t, root, first)
			return f, "webdav", "", options, func() map[string]string {
				files := readFiles(t, root)
				delete(files, "files/")
				return files
			}
		},
		"S3": func(t *testing.T) (*testtls.Front, string, string, map[string]string, func() map[string]string) {
			server := s3test.Start(t)
			f := testtls.NewFront(t, first, strings.TrimPrefix(server.URL, "http://"))
			options := server.Options()
			options["endpoint"], options["secret_access_key"] = "https://"+f.Address(), realCertificatePassword
			return f, "s3", s3test.Bucket, options, func() map[string]string {
				files := server.Objects()
				for name := range files {
					if strings.HasSuffix(name, "/") {
						delete(files, name)
					}
				}
				return files
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := start(t)
			e.secrets = append(e.secrets, realCertificatePassword)
			f, typ, root, options, tree := begin(t)
			source, want := folder(t, 30)
			delete(want, "files/")
			from, to := e.add("local", source, nil), e.add(typ, root, options)
			_, err := e.list(to, "")
			if got := f.Received(); got != "" {
				t.Fatalf("before the yes, the server has got %q", got)
			}
			e.yes(err, first)

			f.After(2_000_000, func() {
				f.Show(second)
				f.Received()
			})
			id := e.copy("", wire.Location{Connection: to}, wire.Location{Connection: from})
			got := e.await(id, "asking about the certificate", asksAboutCertificate)
			challenge := got.Reason.Details.Challenge
			if challenge.OldFingerprint != testtls.Fingerprint(first) || challenge.Fingerprint != testtls.Fingerprint(second) {
				t.Errorf("the question: %+v", challenge)
			}
			wantChallenge(t, e.trust(challenge, wire.DecisionAccept))
			if code := e.stop(syscall.SIGTERM); code != 0 {
				t.Fatalf("the engine ended with code %d", code)
			}
			e.launch()
			got = e.await(id, "asking again in the next engine", asksAboutCertificate)
			time.Sleep(time.Second)
			if got := f.Received(); got != "" {
				t.Fatalf("whoever shows the other certificate has got %d bytes: %.300q", len(got), got)
			}
			if err := e.trust(got.Reason.Details.Challenge, wire.DecisionReplace); err != nil {
				t.Fatal(err)
			}
			e.complete(id) // by itself
			e.noAttempts(id)
			compareTrees(t, "the server", tree(), want)

			e.stop(syscall.SIGTERM)
			e.launch()
			if _, err := e.list(to, ""); err != nil {
				t.Errorf("in the next engine: %v", err)
			}
			var c wire.Connection
			if err := e.do(http.MethodGet, "/v1/connections/"+to, nil, &c); err != nil || len(c.Certificates) != 1 || c.Certificates[0].Fingerprint != testtls.Fingerprint(second) || c.Certificates[0].AcceptedAt == nil {
				t.Errorf("the connection has %+v, %v", c.Certificates, err)
			}
			if err := e.do(http.MethodDelete, "/v1/connections/"+to+"/certificates", nil, nil); err != nil {
				t.Fatal(err)
			}
			_, err = e.list(to, "")
			if c := wantChallenge(t, err); c.OldFingerprint != "" {
				t.Errorf("after it was taken back: %+v", c)
			}
		})
	}
}

// The commands ask as the screens do, and a search waits for the answer as it does for one about a key.
func TestCertificateWithCommands(t *testing.T) {
	t.Parallel()
	e := start(t)
	e.secrets = append(e.secrets, realCertificatePassword)
	root, shown := t.TempDir(), testtls.Certificate(t, nil, nil)
	put(t, root, map[string]string{"docs/letter.txt": "text"})
	f, options := davBehindTLS(t, root, shown)
	id := e.add("webdav", "", options)
	for _, args := range [][]string{{"connections", "check", id}, {"ls", id + ":"}, {"find", id + ":", "letter"}, {"cp", id + ":docs/letter.txt", t.TempDir()}} {
		_, errOut, code := e.run("", args...)
		if code == 0 {
			t.Errorf("%v: code %d", args, code)
		}
		wantTexts(t, strings.Join(args, " "), errOut, "Is this your server "+f.Address()+"?", "The server has signed it itself", "SHA-256:   "+testtls.Fingerprint(shown), "trust ")
	}
	if got := f.Received(); got != "" {
		t.Fatalf("the server has got %q", got)
	}
	_, err := e.list(id, "")
	if _, errOut, code := e.run("", "trust", wantChallenge(t, err).ID); code != 0 {
		t.Fatal(errOut)
	}
	if out, errOut, code := e.run("", "find", id+":", "letter"); code != 0 || !strings.Contains(out, "docs/letter.txt") {
		t.Errorf("find: %s%s", out, errOut)
	}
	out, _, _ := e.run("", "connections", "certificates", id)
	wantTexts(t, "certificates", out, f.Address()+", accepted on ", "SHA-256:   "+testtls.Fingerprint(shown))
	if _, errOut, code := e.run("", "connections", "certificates", id, "--forget"); code != 0 {
		t.Error(errOut)
	}
	_, err = e.list(id, "")
	wantChallenge(t, err)
}

// What is built on a connection asks for that connection, and has its yes. The rules for what rclone opens below another one are tried in
// internal/rcl.
func TestCertificateBelowOtherConnections(t *testing.T) {
	t.Parallel()
	e := start(t)
	e.secrets = append(e.secrets, realCertificatePassword)
	root, shown := t.TempDir(), testtls.Certificate(t, nil, nil)
	put(t, root, map[string]string{"docs/a.txt": "one", "vault/": ""})
	f, options := davBehindTLS(t, root, shown)
	base := e.add("webdav", "", options)
	other, err := e.create(wire.NewConnection{Label: "the same server", Type: "webdav", Options: options})
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.list(base, "")
	e.yes(err, shown) // or nobody could say whether the folder for the encrypted one is empty
	on := func(folder, name string) []wire.Reference {
		return []wire.Reference{{Connection: base, Path: folder, Name: name}}
	}
	built := map[string]string{}
	for typ, n := range map[string]wire.NewConnection{
		"alias": {BuildsOn: on("docs", "")}, "combine": {BuildsOn: on("docs", "Docs")}, "union": {BuildsOn: append(on("docs", ""), on("vault", "")...)}, "hasher": {BuildsOn: on("docs", "")},
		"crypt": {BuildsOn: on("vault", ""), Options: map[string]string{"password": "one for the files"}},
	} {
		n.Type, n.Label = typ, typ
		c, err := e.create(n)
		if err != nil {
			t.Fatalf("%s: %v", typ, err)
		}
		built[typ] = c.ID
	}
	if err := e.do(http.MethodDelete, "/v1/connections/"+base+"/certificates", nil, nil); err != nil {
		t.Fatal(err)
	}
	f.Cut()
	f.Received()
	place := func(typ string) string {
		if typ == "combine" {
			return "Docs"
		}
		return ""
	}
	for typ, id := range built {
		_, err := e.list(id, place(typ))
		if c := wantChallenge(t, err); c.Fingerprint != testtls.Fingerprint(shown) || wantCode(t, err, wire.CodeTrustRequired).Details.Connection != base {
			t.Errorf("%s: %+v", typ, wantCode(t, err, wire.CodeTrustRequired).Details)
		}
	}
	if got := f.Received(); got != "" {
		t.Fatalf("the server has got %q", got)
	}
	_, err = e.list(built["alias"], "") // the answer to it counts for all of them
	e.yes(err, shown)
	for typ, id := range built {
		if _, err := e.list(id, place(typ)); err != nil {
			t.Errorf("%s after the yes: %v", typ, err)
		}
	}
	f.Received()
	_, err = e.list(other.ID, "")
	if wantChallenge(t, err); f.Received() != "" {
		t.Error("another connection to the same server has the yes too")
	}
}

// Programs wait for the answer too. What they have saved before the question goes to the server after the yes.
func TestVolumeAsksAboutACertificate(t *testing.T) {
	t.Parallel()
	e, _ := startAtHome(t)
	e.secrets = append(e.secrets, realCertificatePassword)
	root, first, second := t.TempDir(), testtls.Certificate(t, nil, nil), testtls.Certificate(t, nil, nil)
	put(t, root, map[string]string{"a.txt": "one", "b.txt": "two"})
	f, options := davBehindTLS(t, root, first)
	id := e.add("webdav", "", options)
	_, err := e.list(id, "")
	e.yes(err, first)
	args := []string{"--write"}
	if isMac {
		args = nil
	}
	v := e.mounted(id, args...)
	if got := sh(t, v, `cat "$M/a.txt"`); got != "one" {
		t.Fatalf("before: %s", got)
	}
	if !isMac {
		sh(t, v, `echo three >"$M/a.txt"`) // the engine sends it two seconds later
	}
	f.Show(second)
	f.Received()
	if got := sh(t, v, `cat "$M/b.txt"`); got == "two" {
		t.Error("the volume has read over a connection with the other certificate")
	}
	v = e.until(v, wire.VolumeWaiting)
	if v.Reason.Code != wire.CodeTrustRequired || v.Reason.Details.Challenge.Fingerprint != testtls.Fingerprint(second) {
		t.Fatalf("it waits for %+v", v.Reason)
	}
	time.Sleep(3 * time.Second)
	if got := f.Received(); got != "" || readFile(t, filepath.Join(root, "a.txt")) != "one" {
		t.Errorf("whoever shows the other certificate has got %q", got)
	}
	if err := e.trust(v.Reason.Details.Challenge, wire.DecisionReplace); err != nil {
		t.Fatal(err)
	}
	e.until(v, wire.VolumeOn)
	if got := sh(t, v, `cat "$M/b.txt"`); got != "two" {
		t.Errorf("after the yes: %s", got)
	}
	for deadline := time.Now().Add(30 * time.Second); !isMac; time.Sleep(20 * time.Millisecond) {
		if content, _ := os.ReadFile(filepath.Join(root, "a.txt")); string(content) == "three\n" { // for a moment it is not there
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("what the program has saved never comes to the server")
		}
	}
}

// Over a proxy of this computer, the engine cannot tell to whom a connection leads. So there is no question, and the error says what helps.
func TestNoCertificateOverAProxyOfTheSystem(t *testing.T) {
	t.Parallel()
	shown := testtls.Certificate(t, nil, nil)
	f, options := davBehindTLS(t, t.TempDir(), shown)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != "nas.example:443" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		to, err := net.Dial("tcp", f.Address())
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		client, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			_ = to.Close()
			return
		}
		_, _ = io.WriteString(client, "HTTP/1.1 200 OK\r\n\r\n") // and not before, or the server can have taken the first byte of what follows
		pipe(client, to)
	}))
	t.Cleanup(proxy.Close)
	e := start(t, "HTTPS_PROXY="+proxy.URL)
	e.secrets = append(e.secrets, realCertificatePassword)
	options["url"] = "https://nas.example"
	_, err := e.list(e.add("webdav", "", options), "")
	refused := wantCode(t, err, wire.CodeRemoteUnreachable)
	wantTexts(t, "the error", refused.Message, "nas.example:443", "goes over the proxy "+strings.TrimPrefix(proxy.URL, "http://"), "NO_PROXY")
	if got := f.Received(); got != "" || refused.Details != nil {
		t.Errorf("the server has got %q, and the details are %+v", got, refused.Details)
	}
}

// pipe joins two connections until one of them ends.
func pipe(one, other net.Conn) {
	join := func(to, from net.Conn) {
		_, _ = io.Copy(to, from)
		_ = to.Close()
	}
	go join(one, other)
	go join(other, one)
}
