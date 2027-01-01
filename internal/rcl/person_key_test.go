//go:build unix

package rcl

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/obscure"
	"golang.org/x/crypto/ssh"
)

// The tests of person_test.go for connections with a key.

// A second step can come after a key or after the password, with the password once more or without it, and it can be all that there is. Each time
// the server gets the password only as a password, and nothing else before somebody is there.
func TestWaysToACode(t *testing.T) {
	for name, test := range map[string]struct {
		after           string
		noPassword      bool // at the server, before the code
		withKey, noPass bool // of the connection
		wrong           int  // passwords by the usual way
		questions       []string
	}{
		"after the key":                      {after: "publickey", noPassword: true, withKey: true, noPass: true, questions: []string{"Verification code:"}},
		"after the key and the password":     {after: "publickey", withKey: true, questions: []string{"Verification code:"}},
		"after the password":                 {after: "password", noPassword: true, questions: []string{"Verification code:"}},
		"nothing else":                       {noPassword: true, questions: []string{"Verification code:"}},
		"nothing else, and a key is useless": {noPassword: true, withKey: true, noPass: true, questions: []string{"Verification code:"}},
	} {
		r, s := testRuntime(t, nil)
		codes, key := &testssh.Codes{NoPassword: test.noPassword}, newUserKey(t)
		config := testssh.Config{Interview: codes.Interview, After: test.after}
		if test.withKey && test.after != "" {
			config.AuthorizedKey = key.signer.PublicKey()
		}
		server := trustedServer(t, s, "c_code", config)
		server.WriteFile("/hello.txt", "hello")
		c, _ := s.Connection("c_code")
		if test.withKey {
			c.Options["key_file"] = key.file(t, "")
		}
		if test.noPass {
			delete(c.Options, "pass")
		}
		_ = s.Add(c)
		wantAsks(t, r, "c_code")
		wantAsks(t, r, "c_code")
		if answers, _ := codes.Seen(); len(answers) > 0 || server.WrongPasswords() > 0 || server.Connections() != 1 {
			t.Errorf("%s: before anybody was there, the server got %q as codes and %d wrong passwords over %d connections", name, answers, server.WrongPasswords(), server.Connections())
		}
		now := beginSignIn(t, r, "c_code")
		var questions []string
		for _, q := range now.Questions {
			questions = append(questions, q.Text)
		}
		if !slices.Equal(questions, test.questions) {
			t.Fatalf("%s: the questions are %q, %+v", name, questions, now)
		}
		if now = answerWith(t, r, now, codes.New()); now.State != wire.SignInDone {
			t.Fatalf("%s: %+v, %+v", name, now, now.Error)
		}
		wantFile(t, r, "c_code")
		if answers, wrong := codes.Seen(); len(answers) != 1 || wrong > 0 || server.WrongPasswords() > 0 || server.SignIns() != 1 {
			t.Errorf("%s: the server got the codes %q, %d wrong passwords, and %d sign-ins", name, answers, server.WrongPasswords(), server.SignIns())
		}
		_ = r.Close(t.Context())
	}
}

// A certificate that has run out must not cost a code: the key alone comes before anybody is asked, and then the question comes once.
func TestCodeAfterARefusedCertificate(t *testing.T) {
	r, s := testRuntime(t, nil)
	key, codes := newUserKey(t), &testssh.Codes{NoPassword: true}
	server := trustedServer(t, s, "c_code", testssh.Config{AuthorizedKey: key.signer.PublicKey(), Interview: codes.Interview, After: "publickey"})
	server.WriteFile("/hello.txt", "hello")
	c, _ := s.Connection("c_code")
	delete(c.Options, "pass")
	c.Options["key_file"] = key.file(t, "")
	cert, _ := key.certificate(t, testssh.User)
	c.Options["pubkey"] = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(cert)))
	_ = s.Add(c)
	wantAsks(t, r, "c_code")
	r.refusedCertificates.Clear() // as after a start of the engine
	signInWithCode(t, r, "c_code", codes)
	wantFile(t, r, "c_code")
	if answers, _ := codes.Seen(); len(answers) != 1 || server.SignIns() != 1 || server.RefusedKeys() != 2 {
		t.Errorf("the server got %d codes and %d refused certificates, and %d sign-ins", len(answers), server.RefusedKeys(), server.SignIns())
	}
}

// The same at a server where the key alone is enough and a code is another way in. Nobody is asked there.
func TestKeyComesBeforeACode(t *testing.T) {
	r, s := testRuntime(t, nil)
	key, codes := newUserKey(t), &testssh.Codes{NoPassword: true}
	server := trustedServer(t, s, "c_key", testssh.Config{AuthorizedKey: key.signer.PublicKey(), Interview: codes.Interview})
	c, _ := s.Connection("c_key")
	delete(c.Options, "pass")
	c.Options["key_file"] = key.file(t, "")
	cert, _ := key.certificate(t, testssh.User)
	c.Options["pubkey"] = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(cert)))
	_ = s.Add(c)
	if now := beginSignIn(t, r, "c_key"); now.State != wire.SignInDone {
		t.Fatalf("%+v, %+v", now, now.Error)
	}
	// The client can hear success before NewServerConn returns and the test server counts it. Listing the files would open another connection.
	eventually(t, "the server to record the sign-in", func() bool { return server.SignIns() > 0 })
	if answers, _ := codes.Seen(); len(answers) != 0 || server.SignIns() != 1 {
		t.Errorf("%d code answers and %d sign-ins, want none and one", len(answers), server.SignIns())
	}
}

// A server without a question for a person sees the same sign-in as from rclone itself: as many connections, and the same methods as often.
func TestSameSignInAsRclone(t *testing.T) {
	key := newUserKey(t)
	for name, test := range map[string]struct {
		config  testssh.Config
		options map[string]string
	}{
		"password":                   {testssh.Config{}, map[string]string{"pass": testssh.Password}},
		"wrong password":             {testssh.Config{}, map[string]string{"pass": "wrong"}},
		"password as a question":     {testssh.Config{Asks: "Password: "}, map[string]string{"pass": testssh.Password}},
		"wrong one as an answer":     {testssh.Config{Asks: "Password: "}, map[string]string{"pass": "wrong"}},
		"key":                        {testssh.Config{AuthorizedKey: key.signer.PublicKey()}, map[string]string{"key_file": key.file(t, "")}},
		"unknown key":                {testssh.Config{}, map[string]string{"key_file": key.file(t, "")}},
		"unknown key, and password":  {testssh.Config{}, map[string]string{"key_file": key.file(t, ""), "pass": testssh.Password}},
		"key, and password after it": {testssh.Config{AuthorizedKey: key.signer.PublicKey(), AsksMore: "Password: "}, map[string]string{"key_file": key.file(t, ""), "pass": testssh.Password}},
	} {
		type seen struct {
			works                                   bool
			code                                    wire.Code
			connections, logins, wrong, refusedKeys int
		}
		var got [2]seen
		for i := range got {
			r, s := testRuntime(t, nil)
			server := trustedServer(t, s, "c_one", test.config)
			options := server.Options()
			delete(options, "pass")
			maps.Copy(options, test.options)
			if options["pass"] != "" {
				options["pass"] = obscure.MustObscure(options["pass"])
			}
			var err error
			if i == 0 {
				s.add("c_one", "sftp", options)
				err = openOnly(r, "c_one")
			} else {
				key, _, _ := s.TrustedKey(server.Addr())
				options["host_keys"] = key.Type + " " + key.Key
				err = r.Do(t.Context(), func(ctx context.Context) error {
					known, err := fs.Find("sftp")
					if err != nil {
						return err
					}
					f, err := sftp.NewFs(ctx, "direct", "", fs.ConfigMap(known.Prefix, known.Options, "direct", configmap.Simple(options)))
					if err == nil {
						err = f.Features().Shutdown(ctx)
					}
					return err
				})
			}
			got[i] = seen{err == nil, "", server.Connections(), server.LoginAttempts(), server.WrongPasswords(), server.RefusedKeys()}
			if err != nil {
				got[i].code = wire.CodeOf(err)
			}
			_ = r.Close(t.Context())
		}
		if got[0] != got[1] {
			t.Errorf("%s: %+v, and rclone %+v", name, got[0], got[1])
		}
	}
}
