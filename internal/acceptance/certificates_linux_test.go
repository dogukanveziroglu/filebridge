package acceptance

import (
	"crypto/tls"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testtls"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// showOther ends a real server and starts it again with another certificate.
func showOther(t *testing.T, r *realProcess, folder string, shown *tls.Certificate) {
	t.Helper()
	public, private := testtls.Files(t, shown)
	r.stop()
	write(t, filepath.Join(folder, "certificate"), public)
	write(t, filepath.Join(folder, "key"), private)
	if !r.start() {
		t.Fatal("the server does not start again")
	}
}

// The servers that people have at home sign their certificate themselves. Files go there and come back after one yes, and after a second one
// when the server has a new certificate. Both FTP servers refuse a list or a file that does not go on with the session of the commands.
func TestOwnCertificatesOfRealServers(t *testing.T) {
	atEveryServerWithTLS(t, func(t *testing.T, s guardedServer) {
		e := start(t)
		e.accepts, e.secrets = true, append(e.secrets, realPassword)
		c := &cable{conns: map[net.Conn]bool{}}
		p, r := s.startBehind(e, c)
		source := onThisComputer(e, t.TempDir())
		put(t, source.root, map[string]string{"docs/a.txt": "one", "docs/Çalışma/b.txt": "two", "docs/large": strings.Repeat("0123456789abcdef", 100_000)})
		p.complete(p.copy("", p.at(""), source.at("docs")))
		compareTrees(t, "the server", contents(t, p.root), contents(t, source.root))

		conf := r.args[slices.IndexFunc(r.args, func(arg string) bool { return filepath.Base(arg) == "conf" })]
		other := testtls.Certificate(t, nil, nil)
		c.setCut(true) // ProFTPD has a process for each connection, and those go on
		showOther(t, r, filepath.Dir(conf), other)
		c.setCut(false)
		put(t, source.root, map[string]string{"more/c.txt": "three"})
		id := p.copy("", p.at(""), source.at("more"))
		challenge := p.await(id, "asking about the certificate", asksAboutCertificate).Reason.Details.Challenge
		if challenge.Fingerprint != testtls.Fingerprint(other) || challenge.OldFingerprint == "" {
			t.Errorf("the question: %+v", challenge)
		}
		if _, err := os.Stat(p.disk("more")); err == nil {
			t.Error("the server has got something before the yes")
		}
		if err := e.trust(challenge, wire.DecisionReplace); err != nil {
			t.Fatal(err)
		}
		p.complete(id)
		back := onThisComputer(e, t.TempDir())
		p.finished(p.copy("", back.at(""), p.at("docs/a.txt"), p.at("more/c.txt")))
		compareTrees(t, "this computer", contents(t, back.root), map[string]string{"a.txt": "one", "c.txt": "three"})
	})
}

// MinIO is the object store that people run at home.
func TestOwnCertificateOfMinIO(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("minio"); err != nil {
		t.Skip(err)
	}
	shown := testtls.Certificate(t, nil, nil)
	public, private := testtls.Files(t, shown)
	const id, secret = "certificate-tester", "certificate-secret-1"
	own, data := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(data, "bucket"), 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(own, "public.crt"), public)
	write(t, filepath.Join(own, "private.key"), private)
	port := 5000 + rand.IntN(9900)
	r := &realProcess{t: t, program: "minio", port: strconv.Itoa(port), out: &output{},
		args: []string{"server", "--quiet", "--certs-dir", own, "--address", ownAddress + strconv.Itoa(port), "--console-address", ownAddress + strconv.Itoa(port+1), data},
		env:  []string{"MINIO_ROOT_USER=" + id, "MINIO_ROOT_PASSWORD=" + secret, "MINIO_BROWSER=off", "MINIO_UPDATE=off", "MINIO_CI_CD=1", "HOME=" + own, "TMPDIR=" + own}}
	t.Cleanup(r.stop)
	if !r.start() {
		t.Fatalf("minio has ended: %v", r.out)
	}
	e := start(t)
	e.secrets = append(e.secrets, secret)
	connection := e.add("s3", "", map[string]string{"provider": "Minio", "endpoint": "https://" + ownAddress + r.port, "access_key_id": id, "secret_access_key": secret, "region": "us-east-1"})
	_, err := e.list(connection, "")
	e.yes(err, shown)
	source := onThisComputer(e, t.TempDir())
	put(t, source.root, map[string]string{"docs/a.txt": "one", "docs/large": strings.Repeat("0123456789abcdef", 500_000)})
	e.complete(e.copy("", wire.Location{Connection: connection, Path: "bucket"}, source.at("docs")))
	back := onThisComputer(e, t.TempDir())
	e.complete(e.copy("", back.at(""), wire.Location{Connection: connection, Path: "bucket/docs"}))
	compareTrees(t, "this computer", contents(t, back.root), contents(t, source.root))
	if err := e.do(http.MethodDelete, fmt.Sprintf("/v1/connections/%s/certificates", connection), nil, nil); err != nil {
		t.Fatal(err)
	}
	_, err = e.list(connection, "bucket")
	wantChallenge(t, err)
}
