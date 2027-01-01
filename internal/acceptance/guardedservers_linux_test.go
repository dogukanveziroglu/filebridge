package acceptance

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"io/fs"
	"maps"
	"math/big"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/md4"

	"github.com/dogukanveziroglu/filebridge/internal/testtls"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests use real servers in the way in which people should set them up: they ask for a password, and they encrypt or
// sign. The engine reaches them over a cable, so that a test can see what goes over it, and cut it.

// guardedServer is a real server with a guard.
type guardedServer struct {
	realServer
	// hidden says that nobody on the way can read a file or its name, and signed that nobody can change them there.
	hidden, signed bool
	without        string // what an FTP server says if a list or a file does not go on with the TLS session
}

// ports is how many an FTP server here has for the lists and the files.
const ports = 40

// sambaUser returns the line for a user of Samba with realPassword, in the way in which Windows keeps it.
func sambaUser(name, id string) string {
	h := md4.New()
	for _, b := range []byte(realPassword) { // only letters and digits
		h.Write([]byte{b, 0})
	}
	return fmt.Sprintf("%s:%s:%s:%X:[U          ]:LCT-65000000:\n", name, id, strings.Repeat("X", 32), h.Sum(nil))
}

// apacheUser is the same for Apache.
func apacheUser() string {
	sum := sha1.Sum([]byte(realPassword))
	return "nobody-here:{SHA}" + base64.StdEncoding.EncodeToString(sum[:]) + "\n"
}

func guardedSamba(more string) realServer {
	return realServer{program: "smbd", typ: "smb", path: "data", options: map[string]string{"user": currentUser().Username},
		command: func(root, own, port string, write func(name, content string) string) []string {
			me := currentUser()
			users := write("users", sambaUser(me.Username, me.Uid))
			return smbServer("passdb backend = smbpasswd:"+users+"\nmap to guest = Never\nrestrict anonymous = 2\n"+more, "guest ok = no\n")(root, own, port, write)
		}}
}

func guardedApache(scheme, more string) realServer {
	return realServer{program: "apache2", typ: "webdav", needs: "../lib/apache2/modules/mod_ssl.so", options: map[string]string{"url": scheme + "://ADDRESS", "vendor": "other"},
		command: func(root, own, port string, write func(name, content string) string) []string {
			modules := modulesOf("apache2", "../lib/apache2/modules")
			makeCertificate(write)
			return []string{"-X", "-f", write("conf", strings.NewReplacer("PORT", port, "OWN", own, "MODULES", modules, "ROOT", root,
				"USERS", write("users", apacheUser())).Replace(apacheConfig+more))}
		}}
}

const apacheConfig = `
ServerName localhost
ServerRoot "OWN"
Listen 127.0.0.1:PORT
PidFile "OWN/pid"
Mutex file:OWN
ErrorLog "OWN/log"
LoadModule mpm_event_module "MODULES/mod_mpm_event.so"
LoadModule authn_core_module "MODULES/mod_authn_core.so"
LoadModule authn_file_module "MODULES/mod_authn_file.so"
LoadModule authz_core_module "MODULES/mod_authz_core.so"
LoadModule authz_user_module "MODULES/mod_authz_user.so"
LoadModule auth_basic_module "MODULES/mod_auth_basic.so"
LoadModule dav_module "MODULES/mod_dav.so"
LoadModule dav_fs_module "MODULES/mod_dav_fs.so"
LoadModule ssl_module "MODULES/mod_ssl.so"
DavLockDB "OWN/locks"
DocumentRoot "ROOT"
<Directory "ROOT">
	Dav On
	AuthType Basic
	AuthName files
	AuthUserFile "USERS"
	Require valid-user
</Directory>
`

const apacheTLS = "SSLEngine on\nSSLCertificateFile \"OWN/certificate\"\nSSLCertificateKeyFile \"OWN/key\"\nSSLSessionCache none\n"

// guardedFTP is an FTP server with TLS. Both programs refuse a list or a file whose connection does not go on with the TLS session of
// the one for the commands. They do that by themselves, because otherwise somebody else could take the file.
func guardedFTP(program, encryption string, more ...string) guardedServer {
	s := guardedServer{hidden: true}
	server, settings := proftpd, append(proftpdTLS, more...)
	if s.needs, s.without = "../lib/proftpd/mod_tls.so", "Unable to build data connection"; program == "vsftpd" {
		server, settings = vsftpd, append(vsftpdTLS, more...)
		s.needs, s.without = "", "session reuse required"
	}
	s.program, s.typ, s.ports, s.options = program, "ftp", ports, map[string]string{encryption: "true"}
	if program == "vsftpd" {
		s.options["user"] = "anonymous"
	}
	s.command = func(root, own, port string, write func(name, content string) string) []string {
		makeCertificate(write)
		first, _ := strconv.Atoi(port)
		fill := strings.NewReplacer("OWN", own, "FIRST", strconv.Itoa(first+1), "LAST", strconv.Itoa(first+ports))
		return server(fill.Replace(strings.Join(settings, "\n"))+"\n")(root, own, port, write)
	}
	return s
}

var (
	vsftpdTLS = []string{
		"ssl_enable=YES", "allow_anon_ssl=YES", "force_anon_data_ssl=YES", "force_anon_logins_ssl=YES", "require_ssl_reuse=YES",
		"rsa_cert_file=OWN/certificate", "rsa_private_key_file=OWN/key", "pasv_min_port=FIRST", "pasv_max_port=LAST",
	}
	proftpdTLS = []string{
		"LoadModule mod_tls.c", "TLSEngine on", "TLSRequired on", "TLSECCertificateFile OWN/certificate", "TLSECCertificateKeyFile OWN/key",
		"TLSLog OWN/tls", "PassivePorts FIRST LAST",
	}
)

var guardedServers = map[string]guardedServer{
	"Samba, signed":         {realServer: guardedSamba("server signing = mandatory\n"), signed: true},
	"Samba, encrypted":      {realServer: guardedSamba("server smb encrypt = required\n"), hidden: true},
	"Apache":                {realServer: guardedApache("http", "")},
	"Apache over HTTPS":     {realServer: guardedApache("https", apacheTLS), hidden: true},
	"vsftpd, explicit TLS":  guardedFTP("vsftpd", "explicit_tls"),
	"vsftpd, implicit TLS":  guardedFTP("vsftpd", "tls", "implicit_ssl=YES"),
	"ProFTPD, explicit TLS": guardedFTP("proftpd", "explicit_tls"),
	"ProFTPD, implicit TLS": guardedFTP("proftpd", "tls", "TLSOptions UseImplicitSSL"),
}

// spy reads what goes over a cable to the server.
type spy struct {
	mu               sync.Mutex
	texts            []string
	found            []string            // those of the texts that it could read
	signed, unsigned int                 // requests of SMB
	last             map[net.Conn][]byte // the end of what came on each way: the network cuts where it wants to, also in a word
}

// spy looks for texts from now on.
func (c *cable) spy(texts ...string) *spy {
	s := &spy{texts: texts, last: map[net.Conn][]byte{}}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seen = s.look
	return s
}

func (s *spy) look(way net.Conn, sent []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	known := len(s.last[way])
	all := append(s.last[way], sent...)
	s.last[way] = bytes.Clone(all[max(0, len(all)-1000):]) // more than a text or a header
	for _, text := range s.texts {
		wide := strings.Join(strings.Split(text, ""), "\x00") // as Windows writes it
		if !slices.Contains(s.found, text) && (bytes.Contains(all, []byte(text)) || bytes.Contains(all, []byte(wide))) {
			s.found = append(s.found, text)
		}
	}
	// Only the requests to open something count. They come after the sign-in.
	const size, command, create, flags, isSigned = 64, 12, 5, 16, 8
	begin := []byte("\xfeSMB@\x00")
	for at := bytes.Index(all, begin); at >= 0 && at+size <= len(all); {
		header := all[at : at+size]
		if isNew := at+size > known; isNew && header[command] == create && header[command+1] == 0 {
			if header[flags]&isSigned != 0 {
				s.signed++
			} else {
				s.unsigned++
			}
		}
		next := bytes.Index(all[at+len(begin):], begin)
		if next < 0 {
			break
		}
		at += len(begin) + next
	}
}

func (s *spy) result() (found []string, signed, unsigned int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.found, s.signed, s.unsigned
}

// certificate is the one of all servers here, for their own address and for the other end of the cable. They have made it
// themselves, as those at home do.
var certificate = sync.OnceValues(func() (certificate, key []byte) {
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "a server at home"},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP(behindCable)},
		NotBefore:   time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	public, err := x509.CreateCertificate(rand.Reader, template, template, &private.PublicKey, private)
	if err != nil {
		panic(err)
	}
	secret, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		panic(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: public}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: secret})
})

func makeCertificate(write func(name, content string) string) {
	public, private := certificate()
	write("certificate", string(public))
	write("key", string(private))
}

// startTrusting starts an engine on a computer that trusts the certificate. People give it to their system, and Go programs find
// it there. These variables are the same for a single program.
func startTrusting(t *testing.T) *engine {
	t.Helper()
	folder := t.TempDir()
	public, _ := certificate()
	write(t, filepath.Join(folder, "certificate.crt"), public)
	e := start(t, "SSL_CERT_DIR="+folder)
	e.secrets = append(e.secrets, realPassword)
	return e
}

// connect starts the server and connects an engine to it.
func (s guardedServer) connect(t *testing.T) (*place, *realProcess, *cable) {
	t.Helper()
	c := &cable{conns: map[net.Conn]bool{}}
	p, r := s.startBehind(startTrusting(t), c)
	t.Cleanup(func() { c.setCut(true) })
	return p, r, c
}

func atEveryGuardedServer(t *testing.T, test func(t *testing.T, s guardedServer)) {
	t.Parallel()
	for name, s := range guardedServers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test(t, s)
		})
	}
}

// showsCertificate reports whether a server uses TLS.
func (s guardedServer) showsCertificate() bool { return s.hidden && s.typ != "smb" }

// atEveryServerWithTLS leaves the others out without a word: the CI wants no part of a test with real servers to be skipped.
func atEveryServerWithTLS(t *testing.T, test func(t *testing.T, s guardedServer)) {
	t.Parallel()
	count := 0
	for name, s := range guardedServers {
		if !s.showsCertificate() {
			continue
		}
		count++
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test(t, s)
		})
	}
	if count == 0 {
		t.Error("none of the servers shows a certificate")
	}
}

// contents reads all files below a folder of the disk. The path of a folder ends with /.
func contents(t *testing.T, root string) map[string]string {
	t.Helper()
	all := map[string]string{}
	for name := range readTree(t, root) {
		if all[name] = ""; !strings.HasSuffix(name, "/") {
			all[name] = readFile(t, filepath.Join(root, name))
		}
	}
	return all
}

// Files go to the server and come back, get another name, go to the trash, come back from there, and are deleted for good. Everything
// is compared with the disk of the server.
func TestRoundTripOnGuardedServers(t *testing.T) {
	atEveryGuardedServer(t, func(t *testing.T, s guardedServer) {
		p, _, c := s.connect(t)
		const text, name = "nobody on the way may read this", "a-letter-to-somebody.txt"
		spy := c.spy(text, name, realPassword)
		source := onThisComputer(p.engine, t.TempDir())
		put(t, source.root, map[string]string{
			"docs/" + name: text, "docs/empty": "", "docs/none/": "", "docs/Çalışma, İğdır/ş 100%25 #&+.txt": "a name",
			"docs/large": strings.Repeat("0123456789abcdef", 200_000), "alone.txt": "a file",
		})
		put(t, p.root, map[string]string{"there/": ""})
		for i := range 20 {
			put(t, source.root, map[string]string{fmt.Sprintf("docs/many/%d", i): fmt.Sprintf("small %d", i)})
		}
		p.complete(p.copy("", p.at("there"), source.at("docs"), source.at("alone.txt")))
		want := map[string]string{"there/": ""}
		for name, content := range contents(t, source.root) {
			want["there/"+name] = content
		}
		compareTrees(t, "the server", contents(t, p.root), want)

		listing, err := p.list(p.connection, "there/docs")
		if err != nil {
			t.Fatal(err)
		}
		listing.Complete = listing.Complete || s.typ == "ftp"
		wantNames(t, listing, name, "empty", "none", "Çalışma, İğdır", "large", "many")

		back := onThisComputer(p.engine, t.TempDir())
		id := p.copy("", back.at(""), p.at("there/docs"), p.at("there/alone.txt"))
		if s.typ != "ftp" {
			p.complete(id)
		} else {
			// No FTP server says whether its list of a folder is complete, so nobody is told that such a folder has been copied.
			p.finished(id)
			for _, item := range p.items(id, "") {
				isFolder := item.Kind != nil && *item.Kind == wire.Folder
				if (item.State != wire.ItemDone) != isFolder {
					t.Errorf("%q is %s: %+v", item.Source.Path, item.State, item.Error)
				} else if isFolder && !strings.Contains(item.Error.Message, "list") {
					t.Errorf("%q: %+v", item.Source.Path, item.Error)
				}
			}
		}
		compareTrees(t, "this computer", contents(t, back.root), contents(t, source.root))

		before := inventory(t, p.root)
		renames := []rename{{"there/docs", "there/papers"}, {"there/alone.txt", "there/together, ğ.txt"}}
		for i, source := range p.sources(renames[0].from, renames[1].from) {
			p.whole(p.rename(source, path.Base(renames[i].to)), 1)
		}
		before = p.want(before.after(t, nil, renames...))
		deleted := p.remove(p.sources(renames[0].to, renames[1].to)...)
		p.whole(deleted, 2)
		var gone []rename
		for _, r := range renames {
			if entries := p.inTrash(r.to); len(entries) == 1 {
				gone = append(gone, rename{r.to, entries[0].Place})
			} else {
				t.Fatalf("%q is in the trash: %+v", r.to, entries)
			}
		}
		folder := folderOf(gone[0].to)
		p.want(before.after(t, slices.DeleteFunc([]string{folderOf(folder), folder}, func(made string) bool { return made == "there" }), gone...))
		p.whole(p.restore(deleted), 2)
		s.endOfTrash(p, "there")
		p.want(before.after(t, nil, append(gone, p.everythingBack(gone)...)...).withoutTrash())
		p.wantTrash(nil)

		// And now for good. Nobody can say over WebDAV that a folder holds only what was seen in it, so that one stays.
		p.onlyOurs()
		chosen := []string{renames[1].to}
		if s.typ != "webdav" {
			chosen = append(chosen, renames[0].to)
		}
		want = contents(t, p.root)
		maps.DeleteFunc(want, func(name, _ string) bool {
			return slices.ContainsFunc(chosen, func(gone string) bool { return name == gone || strings.HasPrefix(name, gone+"/") })
		})
		deleted = p.remove(p.sources(chosen...)...)
		p.whole(deleted, len(chosen))
		if out, errOut, code := p.run("", "trash", "empty", p.connection, "--yes"); code != 0 {
			t.Errorf("deleting it for good: code %d, %s%s", code, out, errOut)
		}
		p.wantTrash(nil)
		s.endOfTrash(p, "there")
		compareTrees(t, "the server", contents(t, p.root), want)

		found, signed, unsigned := spy.result()
		if !s.hidden && !slices.Contains(found, text) {
			t.Error("the test does not see what goes to the server")
		} else if s.hidden && len(found) != 0 || s.typ == "smb" && slices.Contains(found, realPassword) {
			t.Errorf("everybody on the way can read %q", found)
		}
		if s.signed && (signed == 0 || unsigned != 0) {
			t.Errorf("%d requests are signed, and %d are not", signed, unsigned)
		}
	})
}

// endOfTrash is for a folder whose trash is empty again. On an FTP server the engine deletes its folders, right after the end of the
// transfer. On others they can stay.
func (s guardedServer) endOfTrash(p *place, folder string) {
	p.t.Helper()
	if s.typ != "ftp" {
		p.tidyTrash(folder)
		return
	}
	at := p.disk(path.Join(folder, "filebridge-trash")) // no dot, because some FTP servers hide such names
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Lstat(at); os.IsNotExist(err) {
			return
		} else if time.Now().After(deadline) {
			p.t.Fatalf("the trash of %q is still there: %v", folder, err)
		}
	}
}

// uploadInTheMiddle begins to copy a large file and a small one to the server, and returns when it has a part of the large one. The
// rest waits for goOn. The source is another server, because that can wait.
func (p *place) uploadInTheMiddle() (id string, want map[string]string, goOn func()) {
	p.t.Helper()
	const size = 12 << 20
	server, h := hookedServer(p.t)
	large := strings.Repeat("0123456789abcdef", size/16)
	server.Mkdir("/box")
	server.WriteFile("/box/large", large)
	server.WriteFile("/box/small", "small")
	gate, goOn := gate(p.t)
	h.set(func() {
		h.read = func(path string, offset int64) error {
			if offset >= size/2 {
				<-gate
			}
			return nil
		}
	})
	id = p.copy("", p.at(""), wire.Location{Connection: p.addTrusted(server), Path: "box"})
	for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(5 * time.Millisecond) {
		there := int64(0)
		_ = filepath.WalkDir(p.root, func(at string, d fs.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				if info, err := d.Info(); err == nil {
					there += info.Size()
				}
			}
			return nil
		})
		if there >= size/8 && there < size {
			break
		}
		if time.Now().After(deadline) {
			p.t.Fatalf("the upload is never in the middle: %s", summary(p.transfer(http.MethodGet, id, "")))
		}
	}
	return id, map[string]string{"box/": "", "box/large": large, "box/small": "small"}, goOn
}

// kill ends the server and all processes that serve its clients, as when the computer goes off.
func (r *realProcess) kill() {
	served := processesOf(r.command.Process.Pid)
	_ = r.command.Process.Kill()
	<-r.ended
	for _, pid := range served {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

// An upload ends in the middle. No half file ever has the name of the whole one, the transfer waits, and goes on by itself as soon as
// the server is there again.
func TestUploadsBreakOffOnGuardedServers(t *testing.T) {
	atEveryGuardedServer(t, func(t *testing.T, s guardedServer) {
		for name, breaks := range map[string]func(r *realProcess, c *cable) (repair func()){
			"the connection is cut": func(_ *realProcess, c *cable) func() {
				c.setCut(true)
				return func() { c.setCut(false) }
			},
			"the server is killed": func(r *realProcess, _ *cable) func() {
				r.kill()
				return func() {
					if !r.start() {
						r.t.Fatal("the server does not start again")
					}
				}
			},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				p, r, c := s.connect(t)
				id, want, goOn := p.uploadInTheMiddle()
				repair := breaks(r, c)
				goOn()
				got := p.await(id, "waiting", isWaiting)
				if r := got.Reason; r == nil || r.Code != wire.CodeRemoteUnreachable && r.Code != wire.CodeRemoteTimeout || !r.Retryable {
					t.Errorf("the reason is %+v", r)
				}
				if _, err := os.Lstat(p.disk("box/large")); !os.IsNotExist(err) {
					t.Errorf("half of the file has its name: %v", err)
				}
				repair()
				p.complete(id)
				p.noAttempts(id)
				there := contents(t, p.root)
				maps.DeleteFunc(there, func(name, _ string) bool { // Apache itself leaves this behind if it is killed
					return s.typ == "webdav" && strings.HasPrefix(path.Base(name), ".davfs.tmp")
				})
				compareTrees(t, "the server", there, want)
			})
		}
	})
}

// Windows and many a NAS lock an account after ten wrong passwords, and rclone tries each connection over SMB three times.
func TestWrongPasswordGoesToSambaOnce(t *testing.T) {
	t.Parallel()
	e := startTrusting(t)
	p, r := guardedSamba("log level = 0 auth_audit:3\n").startBehind(e, nil)
	const logsIn = "--log-basename="
	logs := strings.TrimPrefix(r.args[slices.IndexFunc(r.args, func(arg string) bool { return strings.HasPrefix(arg, logsIn) })], logsIn)
	id := e.add("smb", "data", map[string]string{"host": "127.0.0.1", "port": r.port, "user": currentUser().Username, "pass": "hunter2"})
	const lists = 3
	for range lists {
		if _, err := p.list(id, ""); wire.CodeOf(err) != wire.CodeRemoteAuthFailed {
			t.Fatalf("a list with a wrong password: %v", err)
		}
	}
	refused := func() (n int) {
		all, _ := filepath.Glob(filepath.Join(logs, "log*"))
		for _, name := range all {
			n += strings.Count(readFile(t, name), "[NT_STATUS_WRONG_PASSWORD]")
		}
		return n
	}
	for end := time.Now().Add(10 * time.Second); refused() < lists && time.Now().Before(end); {
		time.Sleep(50 * time.Millisecond) // it writes them down a moment later
	}
	time.Sleep(300 * time.Millisecond)
	if n := refused(); n != lists {
		t.Errorf("after %d lists, the server has refused %d passwords", lists, n)
	}
}

// The other tests here are only worth something if the servers refuse a wrong password, and the FTP servers a list that has a TLS
// session of its own. And an engine sends no password to a server whose certificate it does not trust, but asks about that.
func TestGuardsOfRealServers(t *testing.T) {
	atEveryGuardedServer(t, func(t *testing.T, s guardedServer) {
		p, _, c := s.connect(t)
		var options map[string]string
		for _, c := range p.connections() {
			if c.ID == p.connection {
				options = map[string]string{"pass": realPassword}
				for name, option := range c.Options {
					if name != "pass" {
						options[name] = option.Value
					}
				}
			}
		}
		with := func(name, value string) error {
			options := maps.Clone(options)
			options[name] = value
			_, err := p.list(p.add(s.typ, s.path, options), "")
			return err
		}
		wantCode(t, with("pass", "wrong-pass-1"), wire.CodeRemoteAuthFailed)
		if s.typ == "ftp" {
			if err := with("tls_cache_size", "0"); err == nil || !strings.Contains(err.Error(), s.without) {
				t.Errorf("a list on a connection with a TLS session of its own: %v", err)
			}
		}
		if s.showsCertificate() {
			strangerAsks(t, s, options, p.root, c)
		}
	})
}

// strangerAsks lets an engine that trusts nobody meet a real server with TLS. It asks about the certificate of the server, for the connection and
// for an encrypted folder that is built on it, and until somebody says yes, nothing but the beginning of TLS goes over the cable, also
// nothing in secret. With a yes, the same requests go through.
func strangerAsks(t *testing.T, s guardedServer, options map[string]string, root string, c *cable) {
	t.Helper()
	public, private := certificate()
	own, err := tls.X509KeyPair(public, private)
	if err != nil {
		t.Fatal(err)
	}
	c.setCut(true) // the other engine has connections of its own
	c.setCut(false)
	way := c.withTLS()
	stranger := start(t)
	stranger.secrets = append(stranger.secrets, realPassword)
	base := stranger.add(s.typ, s.path, options)
	asks := func(what string, err error, connection string) *wire.Challenge {
		t.Helper()
		q := wantChallenge(t, err)
		if q.Certificate == nil || q.Fingerprint != testtls.Fingerprint(&own) || q.OldFingerprint != "" || !slices.ContainsFunc(q.Certificate.Why, func(why string) bool { return strings.Contains(why, "signed it itself") }) {
			t.Errorf("%s: the question is about %+v, %+v", what, q, q.Certificate)
		}
		if about := wantCode(t, err, wire.CodeTrustRequired).Details.Connection; about != connection {
			t.Errorf("%s: the question is for the connection %q and not %q", what, about, connection)
		}
		if clear, secret := way.result(); clear != "" || secret != 0 {
			t.Errorf("%s: before the yes, %d bytes went to the server in secret, and in plain %q", what, secret, clear)
		}
		return q
	}
	_, err = stranger.list(base, "")
	q := asks("the connection", err, "")
	vault := wire.NewConnection{Label: "encrypted", Type: "crypt", Options: map[string]string{"password": "one for the files"}, BuildsOn: []wire.Reference{{Connection: base, Path: "vault"}}}
	_, err = stranger.create(vault)
	asks("a new encrypted folder", err, "") // which names the connection itself
	if err := stranger.trust(q, wire.DecisionAccept); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "vault"), 0o777); err != nil {
		t.Fatal(err)
	}
	made, err := stranger.create(vault)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stranger.list(made.ID, ""); err != nil {
		t.Errorf("the encrypted folder after the yes: %v", err)
	}
	if _, secret := way.result(); secret == 0 {
		t.Error("this test does not see what goes to the server in secret")
	}
	c.setCut(true) // first, because the connections of the old yes say good-bye
	if err := stranger.do(http.MethodDelete, "/v1/connections/"+base+"/certificates", nil, nil); err != nil {
		t.Fatal(err)
	}
	c.setCut(false)
	way = c.withTLS()
	_, err = stranger.list(made.ID, "")
	asks("the encrypted folder without the yes", err, base)
}

// withTLS reads what clients say to servers with TLS, from now on.
type withTLS struct {
	mu   sync.Mutex
	sent map[net.Conn][]byte
}

func (c *cable) withTLS() *withTLS {
	w := &withTLS{sent: map[net.Conn][]byte{}}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seen = func(way net.Conn, sent []byte) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.sent[way] = append(w.sent[way], sent...)
	}
	return w
}

// result returns what was sent in plain, without the command of FTP with which TLS begins, and how many bytes were sent in secret: a password, a
// command, or the end of the handshake, which comes before all of them. A client that refuses the certificate sends no more than an alert, and with
// TLS 1.3 that is secret too.
func (w *withTLS) result() (clear string, secret int) {
	const head, first, last, content, alert = 5, 20, 23, 23, 19
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, sent := range w.sent {
		sent = bytes.TrimPrefix(sent, []byte("AUTH TLS\r\n"))
		for len(sent) >= head {
			size := int(sent[3])<<8 | int(sent[4])
			if sent[0] < first || sent[0] > last || sent[1] != 3 {
				return string(sent[:min(len(sent), 200)]), secret
			}
			if sent[0] == content && size > alert {
				secret += size
			}
			sent = sent[min(len(sent), head+size):]
		}
	}
	return "", secret
}

// A server was off for a moment while nobody needed it. Who looks into a folder then does not hear of the connections that ended with
// it, one for each file that was copied at the same time.
func TestListAfterARestartOfTheServer(t *testing.T) {
	atEveryGuardedServer(t, func(t *testing.T, s guardedServer) {
		p, r, _ := s.connect(t)
		source := onThisComputer(p.engine, t.TempDir())
		put(t, source.root, map[string]string{"box/a": "a", "box/b": "b", "box/c": "c", "box/d": "d", "box/e": "e", "box/f": "f"})
		p.complete(p.copy("", p.at(""), source.at("box")))
		r.kill()
		if !r.start() {
			t.Fatal("the server does not start again")
		}
		for range 3 {
			listing, err := p.list(p.connection, "box")
			if err != nil {
				t.Error(err)
				continue
			}
			listing.Complete = listing.Complete || s.typ == "ftp"
			wantNames(t, listing, "a", "b", "c", "d", "e", "f")
		}
	})
}

// Many servers let one computer have only a few connections at a time. The files that find none wait for those that have one, and
// nobody has to do anything.
func TestServersWithFewConnections(t *testing.T) {
	t.Parallel()
	for name, s := range map[string]guardedServer{
		"vsftpd, explicit TLS":  guardedFTP("vsftpd", "explicit_tls", "max_per_ip=2"),
		"vsftpd, implicit TLS":  guardedFTP("vsftpd", "tls", "implicit_ssl=YES", "max_per_ip=2"),
		"ProFTPD, explicit TLS": guardedFTP("proftpd", "explicit_tls", "MaxClientsPerHost 2"),
		"ProFTPD, implicit TLS": guardedFTP("proftpd", "tls", "TLSOptions UseImplicitSSL", "MaxClientsPerHost 2"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, _, _ := s.connect(t)
			server, h := hookedServer(t)
			server.Mkdir("/box")
			want := map[string]string{"box/": ""}
			for i := range 8 {
				name := fmt.Sprintf("box/%d", i)
				want[name] = strings.Repeat(name, 20_000)
				server.WriteFile("/"+name, want[name])
			}
			gate, goOn := gate(t)
			h.set(func() { h.read = func(string, int64) error { <-gate; return nil } })
			id := p.copy("", p.at(""), wire.Location{Connection: p.addTrusted(server), Path: "box"})
			p.await(id, "without a connection", func(wire.Transfer) bool {
				return slices.ContainsFunc(p.items(id, ""), func(i wire.TransferItem) bool { return i.Error != nil })
			})
			goOn()
			for _, item := range p.items(id, "") {
				if item.Error != nil && item.Error.Code != wire.CodeRemoteUnreachable {
					t.Fatalf("%s is %s: %+v", item.Source.Path, item.State, item.Error) // the transfer would wait for the user
				}
			}
			if tr := p.finished(id); tr.Files.Done != tr.Files.Total {
				t.Errorf("%s: %s", summary(tr), inJSON(p.items(id, wire.ItemFailed)))
			}
			compareTrees(t, "the server", contents(t, p.root), want)
		})
	}
}

// processesOf returns the processes that one has started, and those that they have started.
func processesOf(pid int) (all []int) {
	list, _ := os.ReadFile(fmt.Sprintf("/proc/%[1]d/task/%[1]d/children", pid))
	for _, field := range strings.Fields(string(list)) {
		if child, err := strconv.Atoi(field); err == nil {
			all = append(append(all, child), processesOf(child)...)
		}
	}
	return all
}
