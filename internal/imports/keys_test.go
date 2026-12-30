package imports

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
	"github.com/dogukanveziroglu/filebridge/internal/imports/rcloneconf"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// hasOwnAgent says that a test can have an SSH agent of its own. On Windows there is one place for all, and the agent of the user can be there.
const hasOwnAgent = runtime.GOOS != "windows"

func skipWithoutAgent(t *testing.T) {
	t.Helper()
	if !hasOwnAgent {
		t.Skip("the SSH agent of Windows has one place, which no test may take")
	}
}

// startAgent starts an SSH agent with some keys, where the engine finds it. It counts how often somebody asks.
func (w *world) startAgent(keys ...key) (asked *atomic.Int32) {
	w.t.Helper()
	skipWithoutAgent(w.t)
	keyring := agent.NewKeyring()
	for _, k := range keys {
		if err := keyring.Add(agent.AddedKey{PrivateKey: k.raw}); err != nil {
			w.t.Fatal(err)
		}
	}
	socket := testssh.Socket(w.t)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { _ = listener.Close() })
	asked = new(atomic.Int32)
	go func() {
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			asked.Add(1)
			go func() {
				_ = agent.ServeAgent(keyring, c)
				_ = c.Close()
			}()
		}
	}()
	w.env["SSH_AUTH_SOCK"] = socket
	return asked
}

// An agent can take ten seconds for an answer, or have none.
func TestAgentIsAskedOnce(t *testing.T) {
	w := newWorld(t)
	asked := w.startAgent(newKey(t, ""))
	if i := w.preview(wire.ImportRclone, one("local", nil)); i.Agent || asked.Load() != 0 {
		t.Errorf("without a server for SSH: %d questions, %+v", asked.Load(), i)
	}
	if i := w.preview(wire.ImportRclone, one("sftp", nas)); !i.Agent || asked.Load() != 1 || i.Entries[0].State != wire.ImportReady {
		t.Errorf("with one: %d questions, %+v", asked.Load(), i)
	}
}

// certificate makes one for the public half of a key.
func certificate(t *testing.T, k key, from, until time.Time) string {
	t.Helper()
	c := &ssh.Certificate{Key: k.signer.PublicKey(), CertType: ssh.UserCert, KeyId: "me", ValidPrincipals: []string{"me"},
		ValidAfter: uint64(from.Unix()), ValidBefore: uint64(until.Unix())}
	if err := c.SignCert(rand.Reader, newKey(t, "").signer); err != nil {
		t.Fatal(err)
	}
	return string(ssh.MarshalAuthorizedKey(c))
}

func TestChoiceOfAKey(t *testing.T) {
	w := newWorld(t)
	path := func(name string) string { return filepath.Join(w.computer.home, ".ssh", name) }
	plain, other, locked, inAgent, notThere := newKey(t, ""), newKey(t, ""), newKey(t, "open sesame"), newKey(t, ""), newKey(t, "")
	w.write(".ssh/plain", plain.private)
	w.write(".ssh/other", other.private)
	w.write(".ssh/locked", locked.private)
	w.write(".ssh/broken", "TOPSECRETCONTENT")
	w.write(".ssh/agent.pub", inAgent.public)
	w.write(".ssh/public", inAgent.public)
	w.write(".ssh/nowhere.pub", notThere.public)
	for _, tt := range []struct {
		name  string
		agent []key // nil if there is none
		asks  bool
		keys  []string
		want  string // the key file, and + if the agent has the other half
		state wire.ImportState
		needs []string
		notes []string
	}{
		{"one", nil, true, []string{"plain"}, "plain", wire.ImportReady, nil, nil},
		{"the first of two", nil, true, []string{"other", "plain"}, "other", wire.ImportReady, nil, []string{"one_key key_file"}},
		{"the first that can be used", nil, true, []string{"broken", "nowhere", "plain"}, "plain", wire.ImportReady, nil, []string{"bad_key key_file", "agent key_file"}},
		{"one without a passphrase goes first", nil, true, []string{"locked", "plain"}, "plain", wire.ImportReady, nil, []string{"one_key key_file"}},
		{"one that needs its passphrase", nil, true, []string{"broken", "locked"}, "locked", wire.ImportNeeds, []string{"key_file_pass"}, []string{"bad_key key_file", "missing key_file_pass"}},
		{"none", nil, true, []string{"broken", "nowhere"}, "", wire.ImportNeeds, []string{"pass"}, []string{"bad_key key_file", "agent key_file", "missing pass"}},
		{"one in the agent", []key{inAgent}, true, []string{"nowhere", "agent"}, "agent+", wire.ImportReady, nil, []string{"agent key_file", "agent key_use_agent"}},
		{"one in the agent, by its public half", []key{inAgent}, true, []string{"public"}, "public+", wire.ImportReady, nil, []string{"agent key_use_agent"}},
		{"one that the agent does not have", []key{inAgent}, true, []string{"nowhere"}, "", wire.ImportNeeds, []string{"pass"}, []string{"agent key_file", "missing pass"}},
		{"the same one in the agent", []key{plain}, true, []string{"plain"}, "plain", wire.ImportReady, nil, nil},
		{"more in the agent", []key{plain, inAgent}, true, []string{"plain"}, "plain", wire.ImportReady, nil, []string{"agent key_file"}},
		{"more in the agent, which is not asked", []key{plain, inAgent}, false, []string{"plain"}, "plain", wire.ImportReady, nil, nil},
		{"an empty agent", []key{}, true, []string{"plain"}, "plain", wire.ImportReady, nil, nil},
	} {
		if tt.agent != nil && !hasOwnAgent {
			continue
		}
		w.env = map[string]string{}
		if tt.agent != nil {
			w.startAgent(tt.agent...)
		}
		c := one("sftp", nas)
		c.AsksAgent = tt.asks
		for _, name := range tt.keys {
			c.KeyFiles = append(c.KeyFiles, path(name))
		}
		e := w.entry(wire.ImportSSH, c)
		wantState(t, tt.name, e, tt.state, tt.needs...)
		if got := codes(e); !slices.Equal(got, tt.notes) {
			t.Errorf("%s: notes %q, want %q", tt.name, got, tt.notes)
		}
		got := ""
		if at := e.Options["key_file"].Value; at != "" {
			got = filepath.Base(at)
		}
		if e.Options["key_use_agent"].Value == "true" {
			got += "+"
		}
		if got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
		if strings.Contains(fmt.Sprint(e), "TOPSECRET") {
			t.Errorf("%s: a part of the file is in %+v", tt.name, e)
		}
	}
}

// What a person reads must be possible.
func TestTextsAboutTheAgent(t *testing.T) {
	w := newWorld(t)
	text := func(source string, options ...map[string]string) string {
		t.Helper()
		return fmt.Sprint(w.entry(source, one("sftp", nas, options...)).Notes)
	}
	on := map[string]string{"key_use_agent": "true"}
	if got := text(wire.ImportSSH); strings.Contains(got, "agent") {
		t.Errorf("without an agent: %s", got)
	}
	w.startAgent()
	if got := text(wire.ImportSSH); !strings.Contains(got, "or use the SSH agent") {
		t.Errorf("with an agent: %s", got)
	}
	if got := text(wire.ImportRclone, on); !strings.Contains(got, "has none") {
		t.Errorf("with an empty agent: %s", got)
	}
	k := newKey(t, "")
	w.write(".ssh/id.pub", k.public)
	id := map[string]string{"key_file": "~/.ssh/id"}
	if got := text(wire.ImportRclone, on, id); !strings.Contains(got, "At the moment it does not") {
		t.Errorf("without the key: %s", got)
	}
	w.startAgent(k)
	for _, options := range [][]map[string]string{{on}, {on, id}} {
		if got := text(wire.ImportRclone, options...); !strings.Contains(got, "has to have") || strings.Contains(got, "At the moment") {
			t.Errorf("with the key: %s", got)
		}
	}
}

func TestCertificates(t *testing.T) {
	w := newWorld(t)
	now := time.Now()
	from, until := now.Add(-time.Hour), now.Add(24*time.Hour)
	own, locked, company := newKey(t, ""), newKey(t, "open sesame"), newKey(t, "")
	home := w.computer.home
	file := func(name string) string { return filepath.Join(home, filepath.FromSlash(name)) }
	w.write("own", own.private)
	w.write("beside", own.private)
	w.write("beside-cert.pub", certificate(t, own, from, until))
	w.write("late", own.private)
	w.write("late-cert.pub", certificate(t, own, from, now.Add(-time.Minute)))
	w.write("locked", locked.private)
	w.write("locked-cert.pub", certificate(t, locked, from, until))
	w.write("elsewhere", certificate(t, locked, from, until))
	w.write("public.pub", own.public)
	w.write("named", certificate(t, own, from, until))
	w.write("company", certificate(t, company, from, until))
	w.write("early", certificate(t, own, until, until.Add(time.Hour)))
	w.write("nonsense", "TOPSECRETCONTENT")
	for _, tt := range []struct {
		key   string
		named []string
		want  string
		left  int // notes about certificates that do not come
	}{
		{"own", nil, "", 0},
		{"beside", nil, "beside-cert.pub", 0},
		{"beside", []string{"company", "named"}, "named", 1},
		{"beside", []string{"beside-cert.pub"}, "beside-cert.pub", 0},
		{"own", []string{"company"}, "", 1},
		{"own", []string{"gone", "nonsense", "own", "early"}, "", 4},
		{"late", nil, "", 1},
		{"late", []string{"late-cert.pub"}, "", 1},
		{"locked", []string{"named"}, "locked-cert.pub", 1},
		{"locked", []string{"elsewhere"}, "elsewhere", 0},
		{"public", []string{"named"}, "", 1},
	} {
		w.startAgent(own)
		c := one("sftp", nas)
		c.KeyFiles = []string{file(tt.key)}
		for _, name := range tt.named {
			c.Certificates = append(c.Certificates, file(name))
		}
		e := w.entry(wire.ImportSSH, c)
		if got := strings.TrimPrefix(e.Options["pubkey_file"].Value, home+string(filepath.Separator)); got != tt.want {
			t.Errorf("%s with %q: %q, want %q; %+v", tt.key, tt.named, got, tt.want, e.Notes)
		}
		left := 0
		for _, n := range e.Notes {
			if n.Code == found.LeftOut && n.Field == "pubkey_file" {
				left++
			}
		}
		if left != tt.left || strings.Contains(fmt.Sprint(e), "TOPSECRET") {
			t.Errorf("%s with %q: %+v, want %d that are left out", tt.key, tt.named, e.Notes, tt.left)
		}
	}
	// With the agent, rclone would show the bare key only.
	c := one("sftp", nas)
	c.KeyFiles = []string{file("locked")}
	i := w.preview(wire.ImportSSH, c)
	wantNote(t, "locked", i.Entries[0], "agent pubkey_file")
	_, err := w.TakeOver(t.Context(), i.ID, wire.ImportChoice{Entries: []wire.ChosenEntry{{Key: "one", UseAgent: true}}})
	wantError(t, err, wire.CodeOptionInvalid, wire.Details{Field: "use_agent", Entry: "one"})
	if _, err := w.TakeOver(t.Context(), i.ID, wire.ImportChoice{Entries: []wire.ChosenEntry{{Key: "one", Secrets: map[string]string{"key_file_pass": "open sesame"}}}}); err != nil {
		t.Error(err)
	}
}

// The old form of a key says nothing about its public half as long as it is locked, so only the passphrase shows whether a
// certificate belongs to it.
func TestCertificateOfAKeyInTheOldForm(t *testing.T) {
	w := newWorld(t)
	raw, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalECPrivateKey(raw)
	if err != nil {
		t.Fatal(err)
	}
	block, err := x509.EncryptPEMBlock(rand.Reader, "EC PRIVATE KEY", der, []byte("open sesame"), x509.PEMCipherAES256)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(raw)
	if err != nil {
		t.Fatal(err)
	}
	from, until := time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour)
	file := func(name string) string { return filepath.Join(w.computer.home, name) }
	own, other := certificate(t, key{signer: signer}, from, until), certificate(t, newKey(t, ""), from, until)
	for _, name := range []string{"id", "beside", "wrong", "known"} {
		w.write(name, string(pem.EncodeToMemory(block)))
	}
	w.write("own", own)
	w.write("other", other)
	w.write("beside-cert.pub", own)
	w.write("wrong-cert.pub", other)
	w.write("known.pub", string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
	for _, tt := range []struct {
		key, named   string
		shown, saved string
		notes        []string
		says         string
	}{
		{"id", "own", "own", "own", []string{"not_decided pubkey_file"}, "Only the passphrase shows"},
		{"id", "other", "other", "", []string{"not_decided pubkey_file"}, "Only the passphrase shows"},
		{"beside", "", "beside-cert.pub", "beside-cert.pub", []string{"not_decided pubkey_file"}, "Only the passphrase shows"},
		{"wrong", "", "wrong-cert.pub", "", []string{"not_decided pubkey_file"}, "Only the passphrase shows"},
		{"id", "other own", "other", "", []string{"not_decided pubkey_file", "left_out pubkey_file"}, file("id") + ".pub and import this server again"},
		{"known", "other own", "own", "own", []string{"left_out pubkey_file"}, "it is for another key"},
	} {
		c := one("sftp", nas)
		c.KeyFiles = []string{file(tt.key)}
		for _, name := range strings.Fields(tt.named) {
			c.Certificates = append(c.Certificates, file(name))
		}
		i := w.preview(wire.ImportSSH, c)
		e := i.Entries[0]
		wantState(t, tt.key+" "+tt.named, e, wire.ImportNeeds, "key_file_pass")
		if got := codes(e); !slices.Equal(got, append(tt.notes, "missing key_file_pass")) || !strings.Contains(fmt.Sprint(e.Notes), tt.says) {
			t.Errorf("%s with %q: notes %+v", tt.key, tt.named, e.Notes)
		}
		choice := wire.ImportChoice{Entries: []wire.ChosenEntry{{Key: "one", Secrets: map[string]string{"key_file_pass": "open seasme"}}}}
		_, err := w.TakeOver(t.Context(), i.ID, choice)
		wantError(t, err, wire.CodeOptionInvalid, wire.Details{Field: "key_file_pass", Entry: "one"})
		choice.Entries[0].Secrets["key_file_pass"] = "open sesame"
		made, err := w.TakeOver(t.Context(), i.ID, choice)
		if err != nil {
			t.Fatal(err)
		}
		path := func(name string) string {
			if name == "" {
				return ""
			}
			return file(name)
		}
		saved := made.Connections[0]
		if shown := e.Options["pubkey_file"].Value; shown != path(tt.shown) || saved.Options["pubkey_file"].Value != path(tt.saved) {
			t.Errorf("%s with %q: shown %q, saved %q", tt.key, tt.named, shown, saved.Options["pubkey_file"].Value)
		}
		if err := w.store.Delete(saved.ID); err != nil {
			t.Fatal(err)
		}
	}
}

// Without a key file that can be used, there is no use for a certificate. The user has to hear that too.
func TestCertificateWithoutAKey(t *testing.T) {
	w := newWorld(t)
	k := newKey(t, "")
	path := w.write("named", certificate(t, k, time.Now().Add(-time.Hour), time.Now().Add(time.Hour)))
	for name, files := range map[string][]string{"no key file": nil, "one that cannot be read": {w.write("broken", "x")}} {
		c := one("sftp", nas)
		c.KeyFiles, c.Certificates = files, []string{path}
		e := w.entry(wire.ImportSSH, c)
		wantState(t, name, e, wire.ImportNeeds, "pass")
		wantNote(t, name, e, "left_out pubkey_file")
		if !strings.Contains(fmt.Sprint(e.Notes), path) || e.Options["pubkey_file"].Value != "" {
			t.Errorf("%s: %+v", name, e)
		}
	}
}

// The file can go away between the preview and the choice. Then no passphrase helps.
func TestKeyFileThatIsGone(t *testing.T) {
	w := newWorld(t)
	c := one("sftp", nas)
	c.KeyFiles = []string{w.write("id", lockedKey(t).private)}
	i := w.preview(wire.ImportSSH, c)
	if err := os.Remove(c.KeyFiles[0]); err != nil {
		t.Fatal(err)
	}
	_, err := w.TakeOver(t.Context(), i.ID, wire.ImportChoice{Entries: []wire.ChosenEntry{{Key: "one", Secrets: map[string]string{"key_file_pass": "open sesame"}}}})
	wantError(t, err, wire.CodeOptionInvalid, wire.Details{Field: "key_file_pass", Entry: "one"})
	if !strings.Contains(err.Error(), "is not there") {
		t.Error(err)
	}
}

func TestKeyInAnOption(t *testing.T) {
	w := newWorld(t)
	k := newKey(t, "")
	line := func(text string) map[string]string {
		return map[string]string{"key_pem": strings.ReplaceAll(text, "\n", `\n`)}
	}
	wantState(t, "a key", w.entry(wire.ImportRclone, one("sftp", nas, line(k.private))), wire.ImportReady)
	for _, text := range []string{"nonsense", k.public} {
		e := w.entry(wire.ImportRclone, one("sftp", nas, line(text)))
		wantState(t, text, e, wire.ImportBlocked)
		wantNote(t, text, e, "bad_key key_pem")
	}
}

// Nobody is asked for a passphrase that does not help.
func TestKeysThatNoPassphraseOpens(t *testing.T) {
	onSecurityKey := ssh.Marshal(struct {
		Kind        string
		Key         []byte
		Application string
	}{ssh.KeyAlgoSKED25519, make([]byte, 32), "ssh:"})
	for name, block := range map[string]pem.Block{
		"in the form PKCS8": {Type: "ENCRYPTED PRIVATE KEY", Bytes: []byte("x")},
		"on a security key": {Type: "OPENSSH PRIVATE KEY", Bytes: append([]byte("openssh-key-v1\x00"), ssh.Marshal(struct {
			Cipher, KDF, Options string
			Keys                 uint32
			Public, Private      []byte
		}{"aes256-ctr", "bcrypt", "", 1, onSecurityKey, []byte("x")})...)},
	} {
		if got := whatKey(pem.EncodeToMemory(&block)); got != keyUnreadable {
			t.Errorf("%s: %d", name, got)
		}
	}
	if got := whatKey([]byte(newKey(t, "open sesame").private)); got != keyLocked {
		t.Errorf("a usual one: %d", got)
	}
}

// ssh looks for the keys of these servers somewhere else, so the usual list can have the key of an older one.
func TestOwnListOfServers(t *testing.T) {
	w := withSSH(t)
	w.write(".ssh/known_hosts", "192.0.2.1 "+newKey(t, "").text()+"\n")
	i := w.fromSSH("Host usual\n  HostName 192.0.2.1\nHost own\n  HostName 192.0.2.1\n  UserKnownHostsFile /dev/null\n")
	if usual, own := i.Entries[0].ServerKey, i.Entries[1].ServerKey; usual == nil || own != nil {
		t.Errorf("usual %+v, own %+v", usual, own)
	}
}

// rclone accepts both of them, for example while a server gets a new key.
func TestTwoPinnedKeys(t *testing.T) {
	w := newWorld(t)
	w.Service.rclone = rcloneconf.Read
	w.write(".config/rclone/rclone.conf", "[nas]\ntype = sftp\nhost = nas.example\nuser = me\npass = "+w.hidden("x")+
		"\nhost_keys = "+newKey(t, "").text()+","+newKey(t, "").text()+"\n")
	i, err := w.NewImport(t.Context(), wire.NewImport{Source: wire.ImportRclone})
	if err != nil || i.Entries[0].ServerKey != nil {
		t.Fatalf("got %+v, %v", i, err)
	}
	wantNote(t, "two keys", i.Entries[0], "left_out host_keys")
}

// Each question about a server is a lot of work if the list is long, so there is a limit.
func TestLongListOfServers(t *testing.T) {
	w := newWorld(t)
	k := newKey(t, "")
	w.write(".ssh/known_hosts", "a.example "+k.text()+"\n"+hashedHost("b.example")+" "+k.text()+"\n"+hashedHost("c.example")+" "+k.text())
	s, warnings := w.computer.knownServers(nil)
	if len(warnings) > 0 || s.cost != 1+2*slowCost {
		t.Fatalf("a question costs %d, %q", s.cost, warnings)
	}
	s.left = 2 * s.cost
	for _, host := range []string{"a.example", "b.example", "a.example", "b.example"} {
		if s.key(host, "22").key == nil {
			t.Errorf("no key of %s", host)
		}
	}
	if warnings := s.addWarning(nil); len(warnings) > 0 {
		t.Errorf("got %q", warnings)
	}
	if s.key("c.example", "22").key != nil || len(s.addWarning(nil)) != 1 {
		t.Error("there is no limit, or nobody hears about it")
	}
	if s.key("a.example", "22").key == nil {
		t.Error("a key that was found before is gone")
	}
	defer func(most int) { maxQuestions = most }(maxQuestions)
	maxQuestions = s.cost
	other := one("sftp", map[string]string{"host": "a.example"})
	other.Key = "other"
	if i := w.preview(wire.ImportSSH, one("sftp", nas), other); len(i.Warnings) != 1 {
		t.Errorf("the preview says %q", i.Warnings)
	}
	if i := w.preview(wire.ImportRclone, one("local", nil)); len(i.Warnings) != 0 {
		t.Errorf("without a server: %q", i.Warnings)
	}
}

// Some companies hand out a list with the keys of all their servers: three of each, and three names on each line.
func TestListOfACompany(t *testing.T) {
	w := newWorld(t)
	k := newKey(t, "").text()
	var list strings.Builder
	for n := range 100 {
		fmt.Fprintf(&list, "s%d,s%d.example,192.0.2.%d %s\n", n, n, n, k)
	}
	w.write("etc/ssh_known_hosts", list.String())
	s, _ := w.computer.knownServers(nil)
	if servers, entries := 10_000, 1000; s.cost*servers/100*3*entries > maxQuestions {
		t.Errorf("a question costs %d for 100 lines, which is too much for %d entries", s.cost, entries)
	}
}

// ssh-keygen is the judge of the names in a list.
func TestNamesInAListSameAsSSH(t *testing.T) {
	program, err := exec.LookPath("ssh-keygen")
	if err != nil || runtime.GOOS == "windows" {
		t.Skip("there is no ssh-keygen here, or its paths are others")
	}
	w := newWorld(t)
	keys := map[string]string{} // the names of the lines
	var list strings.Builder
	for _, names := range []string{
		"a.example", "A.Example", "a.example,b.example", "*.example", "*.example,!a.example", "!a.example,*.example", "!a.example", "?.example", "a.*", "*a*e*e", "*",
		"[a.example]:22", "a.example:2222", "[a.example]:2222", "[*.example]:2222", "[a.example]:*", "[ab].example", "[!b].example", `\a.example`, "192.0.2.?", "::1", "[::1]:2222", ",a.example,",
		hashedHost("a.example"), hashedHost("[a.example]:2222"), "|1|a.example", "|2|x|y",
		"b.example," + hashedHost("a.example"), hashedHost("b.example") + ",a.example", hashedHost("a.example") + "," + hashedHost("b.example"),
		"*.example,!" + hashedHost("a.example"), "!" + hashedHost("a.example"), hashedHost("a.example") + ",",
	} {
		k := newKey(t, "").text()
		keys[k] = names
		list.WriteString(names + " " + k + "\n")
	}
	path := w.write(".ssh/known_hosts", list.String())
	s, warnings := w.computer.knownServers(nil)
	if len(warnings) > 0 || len(s.lines) != len(keys) {
		t.Fatalf("%d lines, %q", len(s.lines), warnings)
	}
	for _, server := range []string{"a.example", "b.example", "c.example", "[a.example]:2222", "[a.example]:2223", "192.0.2.1", "::1", "[::1]:2222", "other"} {
		var got, want []string
		for _, line := range s.lines {
			if line.isFor(server) {
				got = append(got, keys[strings.TrimSpace(string(ssh.MarshalAuthorizedKey(line.key)))])
			}
		}
		out, _ := exec.Command(program, "-F", server, "-f", path).Output() // it fails if there is none
		for line := range strings.Lines(string(out)) {
			if _, k, ok := strings.Cut(strings.TrimSpace(line), " "); ok && keys[k] != "" {
				want = append(want, keys[k])
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q as ssh", server, got, want)
		}
	}
}

// Whoever can put another file in the place of a list must not do it between the look at its owner and the look at its keys.
func TestListOfServersIsReadOnce(t *testing.T) {
	w := newWorld(t)
	k := newKey(t, "")
	list := w.write(".ssh/known_hosts", "nas.example "+k.text()+"\n")
	other := "nas.example " + newKey(t, "").text() + "\n"
	defer func(usual func(string, int64) ([]byte, fs.FileInfo, error)) { readFile = usual }(readFile)
	usual := readFile
	readFile = func(path string, most int64) ([]byte, fs.FileInfo, error) {
		data, info, err := usual(path, most)
		if path == list {
			w.write(".ssh/known_hosts", other)
		}
		return data, info, err
	}
	if key := w.entry(wire.ImportRclone, one("sftp", nas)).ServerKey; key == nil || key.Fingerprint != fingerprintOf(k) {
		t.Errorf("got %+v, want %s", key, fingerprintOf(k))
	}
}

// Whoever has another list than the usual one, or one of keys that are refused, does not accept every key that the usual list has.
// Offered here, a wrong one would look like an attack later, or the server of an attacker like the right one.
func TestKeyThatTheOtherProgramRefuses(t *testing.T) {
	w := withSSH(t)
	w.Service.rclone = rcloneconf.Read
	usual, right := newKey(t, ""), newKey(t, "")
	w.write(".ssh/known_hosts", "nas.example "+usual.text()+"\n")
	w.write("own_hosts", "nas.example "+right.text()+"\n")
	w.write("revoked", usual.text()+"\n")
	list := func(keys ...key) string {
		var all []string
		for _, k := range keys {
			all = append(all, k.text())
		}
		return "host_keys = " + strings.Join(all, ",")
	}
	for _, tt := range []struct {
		source, text string
		want         string // the fingerprint, or "" for no offer
	}{
		{wire.ImportRclone, "", fingerprintOf(usual)},
		{wire.ImportRclone, "known_hosts_file = ~/own_hosts", ""},
		{wire.ImportRclone, "known_hosts_file = ~/own_hosts\n" + list(usual), ""},
		{wire.ImportRclone, "known_hosts_file = ~/.ssh/known_hosts", fingerprintOf(usual)},
		{wire.ImportRclone, "known_hosts_file = $HOME/.ssh/./known_hosts", fingerprintOf(usual)},
		{wire.ImportRclone, "known_hosts_file = ~/.ssh/known_hosts\n" + list(right), fingerprintOf(usual)},
		{wire.ImportRclone, "known_hosts_file = none", fingerprintOf(usual)}, // it accepts every key
		{wire.ImportRclone, list(usual), fingerprintOf(usual)},
		{wire.ImportRclone, list(right), ""},
		{wire.ImportRclone, list(right, newKey(t, "")), ""},
		{wire.ImportSSH, "", fingerprintOf(usual)},
		{wire.ImportSSH, "UserKnownHostsFile ~/own_hosts", ""},
		{wire.ImportSSH, "UserKnownHostsFile ~/.ssh/known_hosts ~/own_hosts", ""},
		{wire.ImportSSH, "UserKnownHostsFile ~/.ssh/known_hosts", fingerprintOf(usual)},
		{wire.ImportSSH, "GlobalKnownHostsFile none", ""},
		{wire.ImportSSH, "KnownHostsCommand /bin/true", ""},
		{wire.ImportSSH, "CanonicalizeHostname yes", fingerprintOf(usual)}, // without a domain, there is no other name
		{wire.ImportSSH, "CanonicalizeHostname yes\nCanonicalDomains example", ""},
		{wire.ImportSSH, "RevokedHostKeys ~/revoked", ""},
		{wire.ImportSSH, "RevokedHostKeys none", fingerprintOf(usual)},
		{wire.ImportSSH, "Match exec \"true\"\nRevokedHostKeys ~/revoked", ""},
		{wire.ImportSSH, "Match exec \"true\"\nUserKnownHostsFile ~/own_hosts", ""},
		{wire.ImportSSH, "Match exec \"true\"\nHostKeyAlias other.example", ""},
		{wire.ImportSSH, "HostKeyAlias nas.example\nMatch exec \"true\"\nHostKeyAlias other.example", fingerprintOf(usual)}, // the first one counts
	} {
		w.env["HOME"] = w.computer.home
		w.write(".config/rclone/rclone.conf", "[nas]\ntype = sftp\nhost = nas.example\npass = "+w.hidden("a")+"\n"+tt.text+"\n")
		w.write(".ssh/config", "Host nas\nHostName nas.example\n"+tt.text+"\n")
		i, err := w.NewImport(t.Context(), wire.NewImport{Source: tt.source})
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		if key := i.Entries[0].ServerKey; key != nil {
			got = key.Fingerprint
		}
		if got != tt.want {
			t.Errorf("%s with %q: offers %q, want %q", tt.source, tt.text, got, tt.want)
		}
	}
	w.write("etc/ssh_config", "RevokedHostKeys "+filepath.Join(w.computer.home, "revoked")+"\n")
	if i := w.fromSSH("Host nas\nHostName nas.example\n"); i.Entries[0].ServerKey != nil {
		t.Error("the offer is a key that is refused for all users of the computer")
	}
}

// The agent can stand in for a passphrase only if the connection works with what the agent has. Otherwise the user hears it before.
func TestAgentForAPassphrase(t *testing.T) {
	w := newWorld(t)
	old, used, elsewhere := newKey(t, "open sesame"), lockedKey(t), newKey(t, "")
	path := func(name string) string { return filepath.Join(w.computer.home, ".ssh", name) }
	for name, k := range map[string]key{"old": old, "used": used} {
		w.write(".ssh/"+name, k.private)
		w.write(".ssh/"+name+".pub", k.public)
	}
	w.write(".ssh/bare", used.private)
	w.write(".ssh/mixed", used.private)
	w.write(".ssh/mixed.pub", old.public)
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	block, err := x509.EncryptPEMBlock(rand.Reader, "EC PRIVATE KEY", der, []byte("open sesame"), x509.PEMCipherAES256)
	if err != nil {
		t.Fatal(err)
	}
	w.write(".ssh/unnamed", string(pem.EncodeToMemory(block)))
	files := func(names ...string) (c found.Connection) {
		c = one("sftp", nas)
		for _, name := range names {
			c.KeyFiles = append(c.KeyFiles, path(name))
		}
		return c
	}
	asks := func(c found.Connection) found.Connection { c.AsksAgent = true; return c }
	pem := one("sftp", nas, map[string]string{"key_pem": strings.ReplaceAll(old.private, "\n", `\n`)})
	for _, tt := range []struct {
		name  string
		c     found.Connection
		agent []key
		shown string // the key file of the preview
		says  string // about the agent and the passphrase
		saved string // the key file that is saved
		err   string // why the agent cannot help
	}{
		{"the agent has the second key", asks(files("old", "used")), []key{used}, "used", "", "used", ""},
		{"only that one", files("old", "used"), []key{used}, "used", "", "used", ""},
		{"both", files("old", "used"), []key{used, old}, "old", "", "old", ""},
		{"without the public half", files("bare"), []key{used}, "bare", "", "", ""},
		{"beside the public half of another key", files("mixed"), []key{used}, "mixed", "", "", ""},
		{"another key, which ssh would try", asks(files("old", "used")), []key{elsewhere}, "old", "tries every key that it has, as ssh does", "", ""},
		{"another key, which ssh would not try", files("old"), []key{elsewhere}, "old", "cannot stand in", "", "does not have the key"},
		{"no key at all", asks(files("old")), []key{}, "old", "has no key at the moment", "", "has no key at the moment"},
		{"a key that says nothing about itself", files("unnamed"), []key{elsewhere}, "unnamed", "Nobody can tell", "", ""},
		{"a key in the options", pem, []key{old}, "", "", "", ""},
		{"another one than that", pem, []key{used}, "", "does not have this key", "", "does not have the key"},
	} {
		w.store.Memory = store.NewMemory()
		w.startAgent(tt.agent...)
		i := w.preview(wire.ImportSSH, tt.c)
		e := i.Entries[0]
		wantState(t, tt.name, e, wire.ImportNeeds, "key_file_pass")
		var says []string
		for _, n := range e.Notes {
			if n.Code == "agent" {
				says = append(says, n.Message)
			}
		}
		if want := map[bool]int{true: 1}[tt.says != ""]; tt.shown != "" && e.Options["key_file"].Value != path(tt.shown) || len(says) != want || !strings.Contains(strings.Join(says, ""), tt.says) {
			t.Errorf("%s: shown %+v, says %q", tt.name, e.Options["key_file"], says)
		}
		_, err := w.TakeOver(t.Context(), i.ID, wire.ImportChoice{Entries: []wire.ChosenEntry{{Key: "one", UseAgent: true}}})
		if tt.err != "" {
			wantError(t, err, wire.CodeOptionInvalid, wire.Details{Field: "use_agent", Entry: "one"})
			if !strings.Contains(err.Error(), tt.err) || len(w.stored()) > 0 {
				t.Errorf("%s: %v, saved %+v", tt.name, err, w.stored())
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		want := map[string]string{"host": nas["host"], "user": nas["user"], "key_use_agent": "true"}
		if tt.saved != "" {
			want["key_file"] = path(tt.saved)
		}
		if got := w.stored()[0].Options; !maps.Equal(got, want) {
			t.Errorf("%s: saved %v, want %v", tt.name, got, want)
		}
		// Whatever the agent has the next time, it is the same connection.
		for _, keys := range [][]key{{used}, {old}, {}} {
			w.startAgent(keys...)
			wantState(t, tt.name+", the next time", w.entry(wire.ImportSSH, tt.c), wire.ImportKnown, "key_file_pass")
		}
	}

	// Between the preview and the choice, the agent can end or lose its key.
	w.store.Memory = store.NewMemory()
	w.startAgent(used)
	i := w.preview(wire.ImportSSH, files("used"))
	choice := wire.ImportChoice{Entries: []wire.ChosenEntry{{Key: "one", UseAgent: true}}}
	for _, change := range []func(){func() { w.startAgent(elsewhere) }, func() { w.startAgent() }, func() { w.env["SSH_AUTH_SOCK"] = path("gone") }} {
		change()
		_, err := w.TakeOver(t.Context(), i.ID, choice)
		wantError(t, err, wire.CodeOptionInvalid, wire.Details{Field: "use_agent", Entry: "one"})
	}
	w.startAgent(used)
	if _, err := w.TakeOver(t.Context(), i.ID, choice); err != nil {
		t.Errorf("after the agent is back: %v", err)
	}
}
