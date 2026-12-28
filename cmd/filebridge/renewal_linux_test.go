package main

import (
	"cmp"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/dogukanveziroglu/filebridge/internal/testcloud"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// follow runs the commands that a text names, as somebody who copies them, and returns their results.
func (f *fakeEngine) follow(t *testing.T, input, command string, more ...string) result {
	t.Helper()
	args, ok := strings.CutPrefix(command, "filebridge --home "+f.home+" ")
	if !ok {
		t.Fatalf("no command: %q", command)
	}
	return f.run(t, input, append(strings.Fields(args), more...)...)
}

const oldSugarSync = "https://api.sugarsync.com/app-authorization/old"

// passwordServices are the sign-ins of the services that have no page for it. Each takes the password "right-one" and the code
// 222222, and no sign-in from before.
func passwordServices(cloud *testcloud.Cloud) {
	reply := func(w http.ResponseWriter, status int, body string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
	token := func() string {
		payload := base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, `{"exp":%d}`, time.Now().Add(time.Hour).Unix()))
		return base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256"}`)) + "." + payload + ".eA"
	}
	handle := func(answer func(w http.ResponseWriter, path, body string), hosts ...string) {
		for _, host := range hosts {
			cloud.Handle(host, func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				answer(w, r.URL.Path, string(body))
			})
		}
	}
	handle(func(w http.ResponseWriter, path, body string) {
		switch {
		case path == "/app-authorization" && strings.Contains(body, "<password>right-one</password>"):
			w.Header().Set("Location", "https://api.sugarsync.com/app-authorization/new")
			w.WriteHeader(http.StatusCreated)
		case path == "/authorization" && !strings.Contains(body, oldSugarSync):
			w.Header().Set("Location", "https://api.sugarsync.com/authorization/new")
			fmt.Fprintf(w, `<authorization><expiration>%s</expiration><user>https://api.sugarsync.com/user/new</user></authorization>`, time.Now().Add(time.Hour).Format(time.RFC3339))
		case path == "/user":
			fmt.Fprint(w, `<user><syncfolders>https://api.sugarsync.com/user/new/folders/contents</syncfolders><deleted>https://api.sugarsync.com/user/new/deleted</deleted></user>`)
		case strings.HasSuffix(path, "/contents"):
			fmt.Fprint(w, `<collectionContents start="0" hasMore="false" end="0"></collectionContents>`)
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}, "api.sugarsync.com")
	number := base64.StdEncoding.EncodeToString([]byte("12345678"))
	handle(func(w http.ResponseWriter, path, body string) {
		switch strings.TrimPrefix(path, "/appleauth/auth") {
		case "/signin/init":
			reply(w, http.StatusOK, `{"iteration":1000,"salt":"`+number+`","protocol":"s2k","b":"`+number+`","c":"c"}`)
		case "/signin/complete": // it wants a code
			reply(w, http.StatusConflict, `{}`)
		case "":
			reply(w, http.StatusOK, `{"authenticationType":"hsa2"}`)
		case "/verify/trusteddevice/securitycode":
			reply(w, map[bool]int{true: http.StatusOK, false: http.StatusBadRequest}[strings.Contains(body, "222222")], `{}`)
		case "/2sv/trust":
			w.Header().Set("X-Apple-TwoSV-Trust-Token", "trust")
			reply(w, http.StatusOK, `{}`)
		case "/authorize/signin", "/federate", "/verify/trusteddevice":
			reply(w, http.StatusOK, `{}`)
		case "/setup/ws/1/accountLogin":
			reply(w, http.StatusOK, `{"webservices":{}}`)
		default:
			reply(w, http.StatusMisdirectedRequest, `{}`)
		}
	}, "idmsa.apple.com", "setup.icloud.com")
	handle(func(w http.ResponseWriter, path, body string) {
		if strings.HasPrefix(path, "/v1/shield/captcha/init") {
			reply(w, http.StatusOK, `{"captcha_token":"c","expires_in":300}`)
		} else if strings.Contains(body, "right-one") {
			reply(w, http.StatusOK, `{"token_type":"Bearer","access_token":"a","refresh_token":"r","expires_in":7200}`)
		} else {
			reply(w, http.StatusBadRequest, `{"error":"invalid_account_or_password","error_code":4022,"error_description":"Invalid username or password"}`)
		}
	}, "user.mypikpak.com")
	// The words that belong to the account can be read only with the password, which is "new" here.
	const words = "53616c7465645f5f72077d5c76f3ccbd06f7abd3a117cb68f8ed6aaace75ba45c445ebbbb1b17dce473ec9eabc99d715d4e911e4f8682c23777dd89eb13bde484ef4ff9369ad6a3a390783dbbeeb9a270f82726b2aaa18da4243ab38c32fe3b935391b49c1eb4b2c87627460e88f7e6f"
	const salt = "53616c7465645f5f165f5f3d63596ebca45f5f6bda110f04e5e0ee4b24644b6801f5b31c31889b485779ba20f556af80a09052f03f50086e82131f61d27d632a"
	handle(func(w http.ResponseWriter, path, body string) {
		switch {
		case strings.HasSuffix(path, "/login"):
			reply(w, http.StatusOK, `{"hasKeys":true,"sKey":"`+salt+`","tfa":true}`)
		case strings.HasSuffix(path, "/access") && strings.Contains(body, "222222"):
			reply(w, http.StatusOK, `{"user":{"mnemonic":"`+words+`"},"newToken":"`+token()+`"}`)
		default:
			reply(w, http.StatusUnauthorized, `{}`)
		}
	}, "gateway.internxt.com")
}

// Each command that is named for a sign-in without a page has to work when somebody copies it.
func TestRenewals(t *testing.T) {
	cloud, f := startCloudEngine(t)
	passwordServices(cloud)
	seafile := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if body, _ := io.ReadAll(r.Body); !strings.Contains(string(body), "right-one") || r.Header.Get("X-SEAFILE-OTP") != "222222" {
			http.Error(w, `{}`, http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, `{"token":"0123456789012345678901234567890123456789"}`)
	}))
	defer seafile.Close()
	const (
		code   = "config_2fa=222222"
		hidden = "2VFluzsT9TszH_uUvFSCD3YTYLv_vRRsRg" // "right-one" as rclone writes it, which only internal/rcl can do
		short  = "7ggw7D3hTNWb4juMN1JariRXwQ"         // "new"
	)
	for _, test := range []struct {
		typ      string
		settings []string
		refused  bool // the engine knows how this service says that a sign-in has ended
		signIn   []string
		typed    string   // for the sign-in
		change   []string // nil if there is no password
		password string   // "right-one" if it is not set
	}{
		{typ: "sugarsync", settings: []string{"refresh_token = " + oldSugarSync}, refused: true, signIn: []string{"--answer", "config_username=me@example.org", "--secret", "config_password"}, typed: "right-one\n"},
		{typ: "iclouddrive", settings: []string{"apple_id = me", "password = " + hidden, "trust_token = old", "cookies = a=b;"}, refused: true, signIn: []string{"--answer", code}, change: []string{"--answer", code}},
		{typ: "pikpak", settings: []string{"user = me", "pass = " + hidden}, signIn: []string{}, change: []string{}},
		{typ: "internxt", settings: []string{"email = me", "pass = " + short, "mnemonic = " + hidden, `token = {"access_token":"a","expiry":"2020-01-01T00:00:00Z"}`},
			signIn: []string{"--answer", code}, change: []string{"--answer", code}, password: "new"},
		{typ: "seafile", settings: []string{"url = " + seafile.URL, "user = me", "2fa = true", "auth_token = old"}, signIn: []string{"--answer", code, "--secret", "config_password"}, typed: "right-one\n"},
	} {
		t.Run(test.typ, func(t *testing.T) {
			conf := filepath.Join(t.TempDir(), "rclone.conf")
			if err := os.WriteFile(conf, []byte("["+test.typ+"]\ntype = "+test.typ+"\n"+strings.Join(test.settings, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if r := f.run(t, "", "import", "rclone", conf, "--all"); !strings.Contains(r.out, "Imported 1") {
				t.Fatalf("%+v", r)
			}
			var all []wire.Connection
			if err := json.Unmarshal([]byte(f.run(t, "", "connections", "--json").out), &all); err != nil {
				t.Fatal(err)
			}
			at := slices.IndexFunc(all, func(c wire.Connection) bool { return c.Type == test.typ })
			a := &app{home: f.home}
			c, form, err := a.connection(t.Context(), all[at].ID)
			if err != nil {
				t.Fatal(err)
			}
			commands := a.renewalOf(c, form)
			if test.refused {
				shown := f.run(t, "", "connections", "check", c.ID).errOut
				contains(t, "check", shown, "To sign in, use: "+commands.signIn+"\n", "(remote_auth_failed)")
				if test.change != nil {
					contains(t, "check", shown, "To enter a new password or key, use: "+commands.password+"\n")
				}
			}
			r := f.follow(t, test.typed, commands.signIn, test.signIn...)
			want := "Signed in again: "
			if test.typ == "pikpak" { // it comes without a token
				want = "Signed in: "
			}
			if r.code != exitOK || !strings.HasPrefix(r.out, want) {
				t.Errorf("%s: %+v", commands.signIn, r)
			}
			if (commands.password != "") != (test.change != nil) {
				t.Fatalf("the command for a new password is %q", commands.password)
			}
			if test.change != nil {
				if r := f.follow(t, cmp.Or(test.password, "right-one")+"\n", commands.password, test.change...); r.code != exitOK {
					t.Errorf("%s: %+v", commands.password, r)
				}
			}
			if test.typ == "sugarsync" { // the only one whose files are here too
				if r := f.run(t, "", "connections", "check", c.ID); r.code != exitOK {
					t.Errorf("after the sign-in: %+v", r)
				}
			}
		})
	}
}

// Google has switched a client ID off. A new sign-in with another one repairs the same connection.
func TestRenewalOfAClientID(t *testing.T) {
	cloud, f := startCloudEngine(t)
	conf := filepath.Join(t.TempDir(), "rclone.conf")
	if err := os.WriteFile(conf, []byte("[drive]\ntype = drive\nscope = drive\ntoken = "+cloud.Token(false, true)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.run(t, "", "import", "rclone", conf, "--all")
	id := f.connections(t)[0]
	cloud.Change(func(b *testcloud.Behaviour) { b.Refuse = "deleted_client" })
	contains(t, "check", f.run(t, "", "connections", "check", id).errOut, "connections sign-in "+id, "(remote_auth_failed)")
	cloud.Change(func(b *testcloud.Behaviour) { b.Refuse = "" })

	var shown strings.Builder
	(&app{home: f.home, about: id, errOut: &shown}).explain(t.Context(), wire.Errorf(wire.CodeRemoteAuthFailed, "x").WithField("client_id"))
	command := regexp.MustCompile(`(?m)^To sign in with another client ID, use: (.*)$`).FindStringSubmatch(shown.String())
	if command == nil {
		t.Fatal(shown.String())
	}
	user, program := openTerminal(t)
	args := strings.Fields(strings.TrimPrefix(strings.Replace(command[1], "client_id=ID", "client_id=my-id", 1), "filebridge --home "+f.home+" "))
	j := f.background(t, program, args...)
	j.find(t, "(client_secret: )$")
	waitForNoEcho(t, program)
	typeIn(t, user, "my-client-secret\n")
	last, err := cloud.VisitElsewhere(j.find(t, signInPattern))
	if err != nil {
		t.Fatal(err)
	}
	typeIn(t, user, last+"\n")
	if code := j.wait(t); code != exitOK {
		t.Fatalf("code %d, %s", code, j.errOut.String())
	}
	if r := f.run(t, "", "connections", "check", id); r.code != exitOK {
		t.Errorf("after the sign-in: %+v", r)
	}
}

// importText imports what stands in a file of rclone.
func (f *fakeEngine) importText(t *testing.T, content string, args ...string) result {
	t.Helper()
	conf := filepath.Join(t.TempDir(), "rclone.conf")
	if err := os.WriteFile(conf, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return f.run(t, "", append([]string{"import", "rclone", conf}, args...)...)
}

// A connection that signs in as a program and not as a person has a client secret for a password.
func TestRenewalOfAProgram(t *testing.T) {
	cloud, f := startCloudEngine(t)
	var isRefused atomic.Bool
	answer := func(w http.ResponseWriter, status int, body string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
	cloud.Handle("login.microsoftonline.com", func(w http.ResponseWriter, _ *http.Request) {
		if isRefused.Load() {
			answer(w, http.StatusBadRequest, `{"error":"invalid_grant","error_description":"there is no such program"}`)
			return
		}
		answer(w, http.StatusOK, `{"access_token":"program","token_type":"Bearer","expires_in":3600}`)
	})
	cloud.Handle("graph.microsoft.com", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/children") {
			answer(w, http.StatusOK, `{"value":[]}`)
			return
		}
		answer(w, http.StatusOK, `{"id":"d1","name":"root","driveType":"business","folder":{"childCount":0},"parentReference":{"driveId":"d1","id":"r1","driveType":"business"}}`)
	})
	content := func(secret string) string {
		return "[work]\ntype = onedrive\nclient_id = my-app\nclient_secret = " + secret + "\ntenant = acme\nclient_credentials = true\ndrive_id = d1\ndrive_type = business\n"
	}
	f.importText(t, content("old"), "--all")
	id := f.connections(t)[0]
	isRefused.Store(true)
	refused := f.run(t, "", "connections", "check", id)
	isRefused.Store(false)
	again := f.importText(t, content("new"), "--only", "work") // the file has another secret by now
	for what, text := range map[string]string{`(?m)^To enter a new password or key, use: (.*)$`: refused.errOut, `(?m)^  work: (filebridge .*)$`: again.errOut} {
		command := regexp.MustCompile(what).FindStringSubmatch(text)
		if command == nil {
			t.Fatalf("no command: %s", text)
		}
		if r := f.follow(t, "new\n", command[1]); r.code != exitOK {
			t.Errorf("%s: %+v", command[1], r)
		}
	}
}

// A secret belongs to a client ID, and this connection has that of rclone. The advice must not name a way that cannot work.
func TestSecretWithoutItsClientID(t *testing.T) {
	cloud, f := startCloudEngine(t)
	f.importText(t, "[drive]\ntype = drive\nscope = drive\ntoken = "+cloud.Token(false, true)+"\n", "--all")
	id := f.connections(t)[0]
	cloud.Change(func(b *testcloud.Behaviour) { b.Refuse = "deleted_client" })
	contains(t, "check", f.run(t, "", "connections", "check", id).errOut, "-o client_id=ID", "!leave out -o client_id=ID")
	r := f.run(t, "my-secret\n", "connections", "sign-in", id, "--secret", "client_secret")
	if r.code != exitUsage {
		t.Errorf("%+v", r)
	}
	contains(t, "sign-in", r.errOut, "no client ID of its own", "-o client_id=ID")
}

// Azure has a client ID too, but no page to sign in. So another one counts at once.
func TestClientIDOfAzure(t *testing.T) {
	_, f := startCloudEngine(t)
	f.run(t, "old-secret\n", "connections", "add", "azureblob", "--label", "Azure", "-o", "account=acme", "-o", "tenant=t", "-o", "client_id=old", "--secret", "client_secret")
	id := f.connections(t)[0]
	r := f.run(t, "new-secret\n", "connections", "change", id, "-o", "client_id=new", "--secret", "client_secret")
	if r.code != exitOK || f.connections(t)[0] != id {
		t.Errorf("%+v", r)
	}
	contains(t, "errors", r.errOut, "!sign-in")
}

func TestCheckNamesTheCommandForAClientID(t *testing.T) {
	cloud, f := startCloudEngine(t)
	conf := filepath.Join(t.TempDir(), "rclone.conf")
	if err := os.WriteFile(conf, []byte("[drive]\ntype = drive\nscope = drive\ntoken = "+cloud.Token(false, true)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.run(t, "", "import", "rclone", conf, "--all")
	id := f.connections(t)[0]
	cloud.Change(func(b *testcloud.Behaviour) { b.Refuse = "deleted_client" })
	contains(t, "check", f.run(t, "", "connections", "check", id).errOut, "connections sign-in "+id+" -o client_id=ID --secret client_secret\n", "("+string(wire.CodeRemoteAuthFailed)+")")
}

// A key file that has a passphrase now, and a connection that does not know it.
func TestCheckNamesTheCommandForAPassphrase(t *testing.T) {
	_, f := startCloudEngine(t)
	key := filepath.Join(t.TempDir(), "id")
	_, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKeyWithPassphrase(private, "", []byte("open sesame"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	server := testssh.Start(t, testssh.Config{HostKeys: []ssh.Signer{testssh.NewKey(t, ssh.KeyAlgoED25519)}, AuthorizedKey: signer.PublicKey()})
	address, port, _ := net.SplitHostPort(server.Addr())
	f.run(t, "", "connections", "add", "sftp", "--label", "nas", "-o", "host="+address, "-o", "port="+port, "-o", "user="+testssh.User, "-o", "key_file="+key)
	id := f.connections(t)[0]
	for _, step := range []struct{ input, pattern string }{
		{"", `(?m)trust the server with: (.*)$`}, {"open sesame\n", `(?m)^To enter the passphrase of its key file, use: (.*)$`},
	} {
		r := f.run(t, "", "connections", "check", id)
		command := regexp.MustCompile(step.pattern).FindStringSubmatch(r.errOut)
		if command == nil {
			t.Fatalf("%+v", r)
		}
		if r := f.follow(t, step.input, command[1]); r.code != exitOK {
			t.Errorf("%+v", r)
		}
	}
	if r := f.run(t, "", "connections", "check", id); r.code != exitOK {
		t.Errorf("%+v", r)
	}

	// Somebody takes the passphrase off again. What the text says for that has to work too.
	if r := f.run(t, "open sesame\n", "connections", "change", id, "--secret", keyPassphrase); r.code != exitOK { // so that the key is read anew
		t.Errorf("%+v", r)
	}
	if block, err = ssh.MarshalPrivateKey(private, ""); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	r := f.run(t, "", "connections", "check", id)
	command := regexp.MustCompile(`(?m)^To enter a new password or key, use: (.*)$`).FindStringSubmatch(r.errOut)
	if command == nil || !strings.Contains(r.errOut, "leave key_file_pass empty") {
		t.Fatalf("%+v", r)
	}
	if r := f.follow(t, "", command[1]); r.code == exitOK {
		t.Errorf("without a line on standard input: %+v", r)
	}
	if r := f.follow(t, "\n", command[1]); r.code != exitOK {
		t.Errorf("%+v", r)
	}
	if r := f.run(t, "", "connections", "check", id); r.code != exitOK {
		t.Errorf("%+v", r)
	}
}
