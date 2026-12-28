package rcl

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config"
	"github.com/rclone/rclone/fs/config/obscure"
	"golang.org/x/crypto/ssh"
)

func TestAdopt(t *testing.T) {
	r, _ := testRuntime(t, nil)
	redactor := redact.New()
	hidden := obscure.MustObscure("password-in-the-file")
	options := map[string]string{
		"host": "nas.example", "pass": hidden, "key_file_pass": "typed-by-hand", "an_old_option": "ordinary-word", "disable_hashcheck": "1",
	}
	if got := r.Adopt("sftp", options, redactor); !slices.Equal(got, []string{"key_file_pass"}) {
		t.Errorf("unreadable: %v", got)
	}
	if options["pass"] != hidden || options["disable_hashcheck"] != "true" || len(options) != 5 {
		t.Errorf("the options have changed: %v", options)
	}
	for _, secret := range []string{hidden, "password-in-the-file", "typed-by-hand"} {
		if got := redactor.String("x " + secret); strings.Contains(got, secret) {
			t.Errorf("the redactor does not know %q", secret)
		}
		if got := r.redactor.String(secret); got != secret {
			t.Errorf("the redactor of the engine knows %q, which nobody has taken over", secret)
		}
	}
	// A small file can have large values, and with each pair of them in base64 it would fill the memory.
	if login := basicAuth("nas.example", "password-in-the-file"); redactor.String(login) != login {
		t.Error("the redactor knows the pairs that HTTP would send")
	}
	// It would disappear from every log.
	if got := redactor.String("an ordinary-word"); got != "an ordinary-word" {
		t.Errorf("the redactor hides a value of an unknown option: %q", got)
	}
	if got := r.Adopt("no such provider", options, redactor); got != nil {
		t.Errorf("unknown provider: %v", got)
	}
}

func TestObscureWhatWasTyped(t *testing.T) {
	r, _ := testRuntime(t, nil)
	looksObscured := obscure.MustObscure("x")
	got, err := r.Obscure("sftp", map[string]string{"pass": looksObscured, "key_pem": "key"})
	if err != nil {
		t.Fatal(err)
	}
	if plain, err := obscure.Reveal(got["pass"]); err != nil || plain != looksObscured {
		t.Errorf("the password is %q, %v", plain, err)
	}
	if got["key_pem"] != "key" {
		t.Errorf("a secret that is no password was changed: %q", got["key_pem"])
	}
	if text := r.redactor.String(got["pass"] + " " + looksObscured); strings.Contains(text, looksObscured) || strings.Contains(text, got["pass"]) {
		t.Errorf("the redactor leaves %q", text)
	}
	_, err = r.Obscure("sftp", map[string]string{"pass": "two\nlines"})
	if e := wantCode(t, err, wire.CodeOptionInvalid); e.Details.Field != "pass" {
		t.Errorf("details %+v", e.Details)
	}
}

func TestOtherSecrets(t *testing.T) {
	r, _ := testRuntime(t, nil)
	pass := func(plain string) map[string]string { return map[string]string{"pass": obscure.MustObscure(plain)} }
	token := func(access, refresh string) map[string]string {
		return map[string]string{"token": `{"access_token":"` + access + `","refresh_token":"` + refresh + `"}`}
	}
	for name, tt := range map[string]struct {
		typ        string
		one, other map[string]string
		want       string
	}{
		"obscured twice":       {"sftp", pass("a"), pass("a"), ""},
		"another password":     {"sftp", pass("a"), pass("b"), "pass"},
		"one lacks it":         {"sftp", nil, pass("b"), ""},
		"no secret":            {"sftp", map[string]string{"host": "a"}, map[string]string{"host": "b"}, ""},
		"a renewed token":      {"drive", token("old", "R"), token("new", "R"), ""},
		"another account":      {"drive", token("a", "R1"), token("b", "R2"), "token"},
		"another key":          {"s3", map[string]string{"secret_access_key": "a"}, map[string]string{"secret_access_key": "b"}, "secret_access_key"},
		"an unknown provider":  {"?", map[string]string{"a": "b"}, map[string]string{"a": "c"}, ""},
		"a new session":        {"shade", map[string]string{"api_key": "a", "token": "old"}, map[string]string{"api_key": "a", "token": "new"}, ""},
		"tokens without a key": {"drive", map[string]string{"token": "{}"}, map[string]string{"token": "{ }"}, "token"},
	} {
		if got := strings.Join(r.OtherSecrets(tt.typ, tt.one, tt.other), ","); got != tt.want {
			t.Errorf("%s: got %q", name, got)
		}
	}
}

// The usual addresses for a sign-in are those of rclone. For Jottacloud, it writes one into each connection.
func TestUsualSignInIsTheOneOfRclone(t *testing.T) {
	source, err := os.ReadFile(filepath.Join(sourceOfRclone(t), "backend", "jottacloud", "jottacloud.go"))
	if err != nil {
		t.Fatal(err)
	}
	found := regexp.MustCompile(`(?m)^\s*defaultTokenURL\s*=\s*"([^"]+)"`).FindSubmatch(source)
	if found == nil || string(found[1]) != policy.JottacloudSignIn {
		t.Errorf("rclone has %q, the policy has %q", found, policy.JottacloudSignIn)
	}
	source, err = os.ReadFile(filepath.Join(sourceOfRclone(t), "backend", "onedrive", "onedrive.go"))
	if err != nil {
		t.Fatal(err)
	}
	var servers []string
	for _, m := range regexp.MustCompile(`"https://(login\.[a-z.]+)"`).FindAllSubmatch(source, -1) {
		servers = append(servers, string(m[1]))
	}
	if !slices.Equal(servers, policy.MicrosoftSignIn) {
		t.Errorf("rclone has %q, the policy has %q", servers, policy.MicrosoftSignIn)
	}
}

// A key that comes with an import ends the open question about the server. If the server has shown another one, a yes to the
// old question must not put it in the place of the right one: the question did not say that the key would change.
func TestKeysAddedEndTheQuestion(t *testing.T) {
	r, s := testRuntime(t, nil)
	shown, right := testssh.NewKey(t, ssh.KeyAlgoED25519), testssh.NewKey(t, ssh.KeyAlgoED25519)
	for id, told := range map[string]bool{"c_told": true, "c_not_yet": false} {
		server := testssh.Start(t, testssh.Config{HostKeys: []ssh.Signer{shown}})
		s.addSFTP(id, server)
		old := wantChallenge(t, openOnly(r, id))
		s.trust(server, right)
		if told {
			r.KeysAdded([]string{server.Addr(), "nobody.example:22"})
			if now := wantChallenge(t, openOnly(r, id)); now.ID == old.ID || now.OldFingerprint != ssh.FingerprintSHA256(right.PublicKey()) {
				t.Errorf("%s: the question does not say that the key has changed: %+v", id, now)
			}
		}
		for _, replace := range []bool{false, true} {
			if err := r.Answer(t.Context(), old.ID, replace); wire.CodeOf(err) != wire.CodeNotFound {
				t.Errorf("%s: an answer to the old question: %v", id, err)
			}
		}
		if known, _, _ := s.TrustedKey(server.Addr()); known.Key != encodeKey(right.PublicKey()) {
			t.Errorf("%s: the key of the import was replaced", id)
		}
		if n := server.LoginAttempts(); n != 0 {
			t.Errorf("%s: %d logins at a server with another key", id, n)
		}
		s.trust(server, shown)
		r.KeysAdded([]string{server.Addr()})
		if _, err := r.List(t.Context(), id, ""); err != nil {
			t.Errorf("%s: with the key that it shows: %v", id, err)
		}
	}
}

// What rclone writes into the options by itself says nothing about the place. This looks for all of that in its source, so
// that a new version cannot bring more in silence.
func TestWrittenBackIsWhatRcloneWrites(t *testing.T) {
	// These are what the user has said when setting it up, or has asked for later.
	answers := []string{
		"drive chunk_size", "drive client_id", "drive client_secret", "drive root_folder_id", "drive service_account_file",
		"drive team_drive", "google photos client_id", "google photos client_secret", "iclouddrive trust_token", "internxt 2fa_code",
		"jottacloud auth_code", "jottacloud client_secret", "jottacloud password", "jottacloud username", "s3 endpoint", "seafile auth_token", "seafile pass",
		"sftp host_keys", // the guard sets it
		"storj access_grant", "storj satellite_address", "sugarsync refresh_token", "sugarsync username",
	}
	written := map[string]bool{}
	for _, ri := range fs.Registry {
		folder := filepath.Join(sourceOfRclone(t), "backend", strings.ReplaceAll(ri.Name, " ", ""))
		if slices.Contains([]string{"local", "internetarchive", "cache"}, ri.Name) {
			continue // m is something else there, and nothing that is built on another connection can be imported
		}
		for _, name := range optionsThatAreSet(t, folder) {
			written[ri.Name+" "+name] = true
			if got := policy.WrittenBack(ri.Name, name) != policy.ByUser; got == slices.Contains(answers, ri.Name+" "+name) {
				t.Errorf("rclone writes %s of %s: is it by itself? %v in the table", name, ri.Name, got)
			}
		}
	}
	if len(written) < 40 {
		t.Errorf("only %d found; look at how rclone writes options", len(written))
	}
	for _, one := range answers {
		if !written[one] {
			t.Errorf("rclone does not write %s any more", one)
		}
	}
}

func sourceOfRclone(t *testing.T) string {
	t.Helper()
	list := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/rclone/rclone")
	list.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off")
	folder, err := list.Output()
	if err != nil {
		t.Skipf("the source of rclone is not here: %v", err)
	}
	return strings.TrimSpace(string(folder))
}

// optionsThatAreSet returns the names in all calls of m.Set in a folder with source, whether m is a variable or a field.
func optionsThatAreSet(t *testing.T, folder string) (names []string) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(folder, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	constants := map[string]string{"ConfigClientID": config.ConfigClientID, "ConfigClientSecret": config.ConfigClientSecret}
	var calls []ast.Expr
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.ValueSpec:
				for i, name := range n.Names {
					if i < len(n.Values) {
						if value, ok := n.Values[i].(*ast.BasicLit); ok && value.Kind == token.STRING {
							constants[name.Name], _ = strconv.Unquote(value.Value)
						}
					}
				}
			case *ast.CallExpr:
				if set, ok := n.Fun.(*ast.SelectorExpr); ok && set.Sel.Name == "Set" && len(n.Args) == 2 && lastName(set.X) == "m" && lastName(n.Args[0]) != "ctx" {
					calls = append(calls, n.Args[0])
				}
			}
			return true
		})
	}
	for _, name := range calls {
		if literal, ok := name.(*ast.BasicLit); ok {
			text, _ := strconv.Unquote(literal.Value)
			names = append(names, text)
		} else if text := constants[lastName(name)]; text != "" {
			names = append(names, text)
		} else if filepath.Base(folder) != "sftp" { // there it is one of the checksum commands, see policy.RunsOnServer
			t.Errorf("%s: nobody knows which option this sets: %#v", folder, name)
		}
	}
	return names
}

// lastName returns c for a.b.c.
func lastName(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return e.Sel.Name
	}
	return ""
}

func TestServerAddress(t *testing.T) {
	r, _ := testRuntime(t, nil)
	for want, options := range map[string]map[string]string{
		"nas.example:22":                        {"host": "NAS.example"},
		"[2001:db8::1]:2222":                    {"host": "2001:db8::1", "port": "2222"},
		"nas.example:22 via proxy.example:1080": {"host": "nas.example", "socks_proxy": "me:secret@proxy.example:1080"},
	} {
		if got, err := r.ServerAddress(options); err != nil || got != want {
			t.Errorf("got %q, %v, want %q", got, err, want)
		}
	}
	_, err := r.ServerAddress(nil)
	wantCode(t, err, wire.CodeOptionInvalid)
}

// The commands that rclone finds by itself are kept in an import. This compares the list with the
// source of rclone.
func TestUsualCommandsAreThoseOfRclone(t *testing.T) {
	source, err := os.ReadFile(filepath.Join(sourceOfRclone(t), "backend", "sftp", "sftp.go"))
	if err != nil {
		t.Fatal(err)
	}
	commands := regexp.MustCompile(`(?m)^\t+\{"([^"]+)", "[^"]+"\},$`).FindAllSubmatch(source, -1)
	if len(commands) < 10 {
		t.Fatalf("only %d commands found; look at hashCommands in the source", len(commands))
	}
	for _, c := range commands {
		if got := policy.ImportOption(policy.Plain, "sftp", "md5sum_command", string(c[1])); got != policy.Keep {
			t.Errorf("rclone writes %q, and an import does not keep it", c[1])
		}
	}
	// The only one that is put together.
	const powerShell = `"&{param($Path);Get-FileHash -Algorithm %v -LiteralPath $Path -ErrorAction Stop|Select-Object -First 1 -ExpandProperty Hash|ForEach-Object{\"$($_.ToLower())  ${Path}\"}}", hashType)`
	if !strings.Contains(string(source), powerShell) {
		t.Error("the command for PowerShell has changed")
	}
}
