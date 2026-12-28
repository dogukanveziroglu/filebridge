package sshconfig

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
)

const home = "/home/me"

// here is a computer with some key files and no other files.
func here(files ...string) Config {
	return Config{Home: home, User: "me", HostName: "here.example", Exists: func(path string) bool { return slices.Contains(files, filepath.ToSlash(path)) }}
}

func TestConnections(t *testing.T) {
	const key = home + "/.ssh/id_ed25519"
	unknown := []string{"left_out key_file", "no_key key_file"}
	tests := []struct {
		name  string
		text  string
		files []string
		want  map[string]string
		notes []string // code and field, with a ! if it blocks
	}{
		{"everything", "Host nas\nHostName NAS.example\nUser you\nPort 2222\nIdentityFile ~/.ssh/k\n", []string{home + "/.ssh/k"},
			map[string]string{"host": "nas.example", "user": "you", "port": "2222", "key_file": home + "/.ssh/k"}, nil},
		{"nothing", "Host nas\n", []string{key}, map[string]string{"host": "nas", "user": "me", "key_file": key}, nil},
		{"the usual port", "Host nas\nPort 022\n", []string{key}, map[string]string{"host": "nas", "user": "me", "key_file": key}, nil},
		{"no port", "Host nas\nPort http\n", []string{key}, map[string]string{"host": "nas", "user": "me", "key_file": key}, []string{"!bad_value port"}},
		{"an address", "Host nas\nHostName 2001:DB8::1%%eth0\n", []string{key}, map[string]string{"host": "2001:DB8::1%eth0", "user": "me", "key_file": key}, nil},
		{"an address that nobody knows", "Host nas\nHostName %x\n", []string{key}, map[string]string{"user": "me", "key_file": key}, []string{"!bad_value host"}},
		{"an address that is too long", "Host nas\nHostName " + strings.Repeat("a", maxName+1) + "\n", []string{key}, map[string]string{"user": "me", "key_file": key}, []string{"!bad_value host"}},
		{"no port at all", "Host nas\nPort 0\n", []string{key}, map[string]string{"host": "nas", "user": "me", "key_file": key}, []string{"!bad_value port"}},
		{"tokens", "Host nas\nHostName %h.example\nUser %u-%n\nPort 5\nIdentityFile %d/%h/%n/%p/%r/%u/%L/%l/%k/%%\n", []string{home + "/nas.example/nas/5/me-nas/me/here/here.example/nas/%"},
			map[string]string{"host": "nas.example", "user": "me-nas", "port": "5", "key_file": home + "/nas.example/nas/5/me-nas/me/here/here.example/nas/%"}, nil},
		{"a user whose name gets too long", "Host nas\nUser %n" + strings.Repeat("a", maxPath-2) + "\n", []string{key}, map[string]string{"host": "nas", "key_file": key}, []string{"!bad_value user"}},
		{"a user who names himself", "Host nas\nUser %r\n", []string{key}, map[string]string{"host": "nas", "key_file": key}, []string{"!bad_value user"}},
		{"a path from the home folder", "Host nas\nIdentityFile keys/a\n", []string{home + "/keys/a"},
			map[string]string{"host": "nas", "user": "me", "key_file": home + "/keys/a"}, nil},
		{"a path with a variable", "Host nas\nIdentityFile ${KEYS}/a\n", []string{"/a", home + "/${KEYS}/a"}, map[string]string{"host": "nas", "user": "me"}, unknown},
		{"a path that rclone would change", "Host nas\nIdentityFile /k/$a\n", []string{"/k/$a"}, map[string]string{"host": "nas", "user": "me"}, unknown},
		{"the home of somebody else", "Host nas\nIdentityFile ~you/a\n", []string{home + "you/a"}, map[string]string{"host": "nas", "user": "me"}, unknown},
		{"a token that nobody knows", "Host nas\nIdentityFile /k/%C\nIdentityFile /k/%\n", []string{"/k/", "/k/%", "/k/%C"}, map[string]string{"host": "nas", "user": "me"}, unknown},
		{"a path that is too long", "Host nas\nIdentityFile /" + strings.Repeat("%h", maxPath/2-1) + "\n", []string{"/" + strings.Repeat("nas", maxPath/2-1)},
			map[string]string{"host": "nas", "user": "me"}, unknown},
		{"many keys", "Host nas\nIdentityFile /3\nIdentityFile /1\nIdentityFile2 /2\nIdentityFile /3\n", []string{"/2", "/3"},
			map[string]string{"host": "nas", "user": "me", "key_file": "/3 /2"}, nil},
		{"many usual keys", "Host nas\n", []string{key, home + "/.ssh/id_rsa"},
			map[string]string{"host": "nas", "user": "me", "key_file": home + "/.ssh/id_rsa " + key}, nil},
		{"a key in the agent", "Host nas\nIdentityFile /1\n", []string{"/1.pub"},
			map[string]string{"host": "nas", "user": "me", "key_file": "/1"}, nil},
		{"no key file", "Host nas\nIdentityFile /1\nIdentityFile none\n", nil, map[string]string{"host": "nas", "user": "me"}, []string{"no_key key_file"}},
		{"no key at all", "Host nas\nIdentityFile none\n", []string{key}, map[string]string{"host": "nas", "user": "me"}, []string{"no_key key_file"}},
		{"a password", "Host nas\nPubkeyAuthentication no\n", []string{key}, map[string]string{"host": "nas", "user": "me"}, []string{"no_key key_file"}},
		{"no key, in other words", "Host nas\nPubkeyAuthentication False\n", []string{key}, map[string]string{"host": "nas", "user": "me"}, []string{"no_key key_file"}},
		{"no key, in the old words", "Host nas\nDSAAuthentication no\n", []string{key}, map[string]string{"host": "nas", "user": "me"}, []string{"no_key key_file"}},
		{"only other methods", "Host nas\nPreferredAuthentications keyboard-interactive,password\n", []string{key}, map[string]string{"host": "nas", "user": "me"}, []string{"no_key key_file"}},
		{"other methods too", "Host nas\nPreferredAuthentications password,publickey\n", []string{key}, map[string]string{"host": "nas", "user": "me", "key_file": key}, nil},
		{"certificates", "Host nas\nCertificateFile ~/c.pub\nCertificateFile none\nCertificateFile ~you/d\nCertificateFile /d\n", []string{key},
			map[string]string{"host": "nas", "user": "me", "key_file": key, "pubkey_file": home + "/c.pub /d"}, []string{"left_out pubkey_file"}},
		{"Kerberos", "Host nas\nGSSAPIAuthentication yes\n", nil, map[string]string{"host": "nas", "user": "me"}, []string{"no_key key_file", "left_out GSSAPIAuthentication"}},
		{"Kerberos beside a key", "Host nas\nGSSAPIAuthentication yes\n", []string{key}, map[string]string{"host": "nas", "user": "me", "key_file": key}, nil},
		{"through another server", "Host nas\nProxyJump a\n", []string{key}, map[string]string{"host": "nas", "user": "me", "key_file": key, "through": "a"}, nil},
		{"through a program", "Host nas\nProxyCommand nc a\n", []string{key}, map[string]string{"host": "nas", "user": "me", "key_file": key}, []string{"!jump ProxyCommand"}},
		{"through nothing", "Host nas\nProxyJump none # a\nHost *\nProxyJump a\n", []string{key}, map[string]string{"host": "nas", "user": "me", "key_file": key}, nil},
		{"through a program after nothing", "Host nas\nProxyJump none\nProxyCommand nc a\n", []string{key}, map[string]string{"host": "nas", "user": "me", "key_file": key}, []string{"!jump ProxyCommand"}},
		{"nothing before another server", "Host nas\nProxyCommand none\nProxyJump a\n", []string{key}, map[string]string{"host": "nas", "user": "me", "key_file": key}, nil},
		{"an agent of its own", "Host nas\nIdentityAgent ~/agent\n", []string{key}, map[string]string{"host": "nas", "user": "me", "key_file": key}, []string{"left_out IdentityAgent"}},
		{"the usual agent", "Host nas\nIdentityAgent ${SSH_AUTH_SOCK}\n", []string{key}, map[string]string{"host": "nas", "user": "me", "key_file": key}, nil},
		{"old methods", "Host nas\nCiphers +aes128-cbc\nHostKeyAlgorithms +ssh-rsa\nStrictHostKeyChecking no\n", []string{key}, map[string]string{"host": "nas", "user": "me", "key_file": key},
			[]string{"left_out Ciphers", "left_out HostKeyAlgorithms", "left_out StrictHostKeyChecking"}},
		{"an old name of a method", "Host nas\nPubkeyAcceptedKeyTypes +ssh-rsa\n", []string{key}, map[string]string{"host": "nas", "user": "me", "key_file": key}, []string{"left_out PubkeyAcceptedAlgorithms"}},
		{"another way", "Host nas\nBindAddress 192.0.2.1\nBindInterface wg0\nRevokedHostKeys /r\nKnownHostsCommand /bin/keys %H\n", []string{key}, map[string]string{"host": "nas", "user": "me", "key_file": key},
			[]string{"left_out BindAddress", "left_out BindInterface", "left_out RevokedHostKeys", "left_out KnownHostsCommand"}},
		{"no other way", "Host nas\nRevokedHostKeys none\nKnownHostsCommand none\n", []string{key}, map[string]string{"host": "nas", "user": "me", "key_file": key}, nil},
		{"words that ssh has or passes over", "IgnoreUnknown nobody*,!nobodyelse\nNobodyKnows a b\nHost nas\nUseKeychain yes\nAddKeysToAgent yes\nCipher blowfish\nUseRoaming no\n", []string{key},
			map[string]string{"host": "nas", "user": "me", "key_file": key}, nil},
		{"a short name", "Host nas\nCanonicalizeHostname yes\nCanonicalDomains example\n", []string{key}, map[string]string{"host": "nas", "user": "me", "key_file": key}, []string{"not_decided host"}},
		{"a short name that stays", "Host nas\nCanonicalizeHostname yes\n", []string{key}, map[string]string{"host": "nas", "user": "me", "key_file": key}, nil},
		{"a condition for ssh", "Match originalhost nas exec \"true\"\nProxyJump a\n", []string{key}, map[string]string{"host": "nas", "user": "me", "key_file": key}, []string{"not_decided "}},
		{"a condition about the agent", "Host nas\nMatch exec \"true\"\nIdentitiesOnly yes\nMatch exec \"false\"\nIdentityAgent none\n", []string{key},
			map[string]string{"host": "nas", "user": "me", "key_file": key}, []string{"not_decided "}},
		{"one that changes nothing", "Host nas\nUser you\nMatch exec \"true\"\nUser me\nForwardAgent yes\nCiphers a\n", []string{key}, map[string]string{"host": "nas", "user": "you", "key_file": key}, nil},
		{"one that is for another name", "Match exec \"true\" originalhost web\nUser you\nHost nas\n", []string{key}, map[string]string{"host": "nas", "user": "me", "key_file": key}, nil},
		{"the second pass", "Match final host nas.example\nUser you\nHost nas.example\nPort 5\nHost nas\nHostName nas.example\nPort 6\n", []string{key},
			map[string]string{"host": "nas.example", "user": "you", "port": "6", "key_file": key}, nil},
		{"the second pass for the full name", "CanonicalizeHostname yes\nMatch canonical\nProxyJump a\nHost nas.example\nPort 5\nHost nas\nHostName nas.example\n", []string{key},
			map[string]string{"host": "nas.example", "user": "me", "port": "5", "key_file": key}, []string{"!jump ProxyJump"}},
		{"a full name that does not fit", "CanonicalizeHostname yes\nCanonicalDomains example\nMatch canonical !host *.example\nProxyJump a\nUser you\nHost nas\n", []string{key},
			map[string]string{"host": "nas", "user": "me", "key_file": key}, []string{"not_decided ", "not_decided host"}},
		{"one that does not fit a Host", "CanonicalizeHostname yes\nCanonicalDomains example\nHost nas\nHostName web\nHost web !*.example\nProxyJump a\n", []string{key},
			map[string]string{"host": "web", "user": "me", "key_file": key}, []string{"not_decided ", "not_decided host"}},
		{"one that can fit", "CanonicalizeHostname yes\nCanonicalDomains other Example\nHost *.example\nProxyJump a\nHost nas\n", []string{key},
			map[string]string{"host": "nas", "user": "me", "key_file": key}, []string{"not_decided ", "not_decided host"}},
		{"one that changes nothing", "CanonicalizeHostname yes\nCanonicalDomains example\nHost nas\nIdentityFile " + key + "\nHost web\nPort 5\nMatch canonical host nas*\nPort 6\n", []string{key},
			map[string]string{"host": "nas", "user": "me", "port": "6", "key_file": key}, []string{"not_decided host"}},
		{"another name for the server", "CanonicalizeHostname yes\nCanonicalizePermittedCNAMEs *:*\nMatch canonical host nas\nProxyJump a\n", []string{key},
			map[string]string{"host": "nas", "user": "me", "key_file": key}, []string{"not_decided ", "not_decided host"}},
		{"no second pass", "CanonicalizeHostname no\nMatch canonical\nProxyJump a\nHost nas\n", []string{key}, map[string]string{"host": "nas", "user": "me", "key_file": key}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			all, warnings, err := Read([]byte(tt.text), here(tt.files...))
			if err != nil || len(warnings) > 0 {
				t.Fatalf("error %v, warnings %q", err, warnings)
			}
			i := slices.IndexFunc(all, func(c found.Connection) bool { return c.Key == "nas" })
			if i < 0 {
				t.Fatalf("nas is not in %v", all)
			}
			c := all[i]
			if len(c.KeyFiles) > 0 {
				c.Options["key_file"] = strings.Join(c.KeyFiles, " ")
			}
			if len(c.Certificates) > 0 {
				c.Options["pubkey_file"] = strings.Join(c.Certificates, " ")
			}
			if c.Through != "" {
				c.Options["through"] = c.Through
			}
			for name, value := range c.Options {
				c.Options[name] = filepath.ToSlash(value)
			}
			if c.Type != "sftp" || c.Name != "nas" || !maps.Equal(c.Options, tt.want) {
				t.Errorf("%s %q with %v, want %v", c.Type, c.Name, c.Options, tt.want)
			}
			if got := codes(c); !slices.Equal(got, tt.notes) {
				t.Errorf("notes %q, want %q", got, tt.notes)
			}
			for _, n := range c.Notes {
				if strings.Contains(n.Message, "%!") || n.Message == "" {
					t.Errorf("a message that nobody can read: %q", n.Message)
				}
			}
		})
	}
}

func codes(c found.Connection) (all []string) {
	for _, n := range c.Notes {
		code := n.Code + " " + n.Field
		if n.Blocks {
			code = "!" + code
		}
		all = append(all, code)
	}
	return all
}

func TestSample(t *testing.T) {
	data, err := os.ReadFile("testdata/config")
	if err != nil {
		t.Fatal(err)
	}
	c := here()
	c.Exists = nil
	var asked []string
	c.Include = func(pattern string) (map[string][]byte, []string, error) {
		pattern = filepath.ToSlash(pattern)
		asked = append(asked, pattern)
		if !strings.HasSuffix(pattern, "conf.d/*.conf") {
			return nil, nil, nil
		}
		part, err := os.ReadFile("testdata/conf.d/a.conf")
		return map[string][]byte{"a.conf": part}, []string{"a.conf"}, err
	}
	all, warnings, err := Read(data, c)
	if err != nil || len(warnings) > 0 {
		t.Fatalf("error %v, warnings %q", err, warnings)
	}
	if want := []string{home + "/.ssh/conf.d/*.conf", home + "/.ssh/missing/*.conf"}; !slices.Equal(asked, want) {
		t.Errorf("asked for %q, want %q", asked, want)
	}
	var names []string
	for _, c := range all {
		names = append(names, c.Key)
		switch c.Key {
		case "inc":
			if c.Options["user"] != "me" || c.Options["port"] != "1717" {
				t.Errorf("the included file does not count: %v", c.Options)
			}
		case "weak":
			if c.KnownAs != "realname" {
				t.Errorf("known as %q", c.KnownAs)
			}
		}
	}
	want := []string{"inc", "nas", "nas.example", "hop1", "me@hop2:2200 via hop1", "jump", "cmd", "cert", "krb", "exec1", "web1", "env", "weak", "none", "V6"}
	if !slices.Equal(names, want) {
		t.Errorf("names %q, want %q", names, want)
	}
}

// ssh refuses the whole file because of one such line. The rest of it is still of use, and the line is named.
func TestLinesThatSSHRefuses(t *testing.T) {
	tests := []struct{ line, warning string }{
		{"HostName", "Line 2 has no value, so it was left out."},
		{"  HotsName a", "Line 2 begins with a word that ssh does not know, so it was left out."},
		{"\tIgnoreUnknown", "Line 2 has no value, so it was left out."},
		{"Hsot web", "Line 2 begins with a word that ssh does not know. It was left out, and so was what follows up to the next Host or Match."},
		{`HostName ""`, "Line 2 has no value, so it was left out."},
		{"HostName # a", "Line 2 has no value, so it was left out."},
		{"HostName a b", "Line 2 has more than one value, so it was left out."},
		{`HostName "a`, "Line 2 has a quote that does not end, so it was left out."},
		{"HostName a\xff", "Line 2 has characters that nobody can read, so it was left out."},
		{"HostName a\x1b[2J", "Line 2 has characters that nobody can read, so it was left out."},
		{"HostName " + strings.Repeat("a", maxPath+1), "Line 2 has a value that is too long, so it was left out."},
		{"[web]", "Line 2 begins with a word that ssh does not know. It was left out, and so was what follows up to the next Host or Match."},
		{"Match", "Line 2 has no value, so it was left out."},
		{"Match host", "Line 2 has a condition that ssh does not know, so it was left out."},
		{"Match name a", "Line 2 has a condition that ssh does not know, so it was left out."},
		{"Host a\x1b[2J", "Line 2 has a name with which nobody can call ssh. The name was left out."},
		{"Host " + strings.Repeat("a", maxName+1), "Line 2 has a name with which nobody can call ssh. The name was left out."},
		{"Host me@a -b ssh://c", "Line 2 has a name with which nobody can call ssh. The name was left out."},
		{"Include a", "Line 2 includes other files, which are not here. Their settings are missing."},
	}
	for _, tt := range tests {
		all, warnings, err := Read([]byte("Host nas\n"+tt.line+"\nUser you\n"), here())
		if err != nil || len(warnings) == 0 || warnings[0] != tt.warning {
			t.Errorf("%.20q: error %v, warnings %q, want %q", tt.line, err, warnings, tt.warning)
			continue
		}
		// What comes after a Host or Match line with a mistake does not belong to the block before it.
		want := "you"
		if strings.HasPrefix(tt.line, "Host ") || strings.HasPrefix(tt.line, "Match") || strings.HasPrefix(tt.line, "Hsot") || tt.line == "[web]" {
			want = "me"
		}
		if len(all) != 1 || all[0].Options["host"] != "nas" || all[0].Options["user"] != want {
			t.Errorf("%.20q: %v, want the host nas with the user %s", tt.line, all, want)
		}
	}
}

func TestIncludeThatCannotBeRead(t *testing.T) {
	c := here()
	c.Include = func(string) (map[string][]byte, []string, error) { return nil, nil, errors.New("secret") }
	_, warnings, err := Read([]byte("Host nas\nInclude a\nInclude ${B}\nInclude %h\n"), c)
	if err != nil || len(warnings) != 3 || strings.Contains(fmt.Sprint(warnings), "secret") {
		t.Errorf("error %v, warnings %q", err, warnings)
	}
	// One bad file costs only itself.
	c.Include = func(string) (map[string][]byte, []string, error) {
		return map[string][]byte{"/d/a": []byte("Host a\nPort 5\n"), "/d/b": {0}, "/d/c": []byte("[c]\nhost = c\n"), "/d/e": []byte("Host e\n")},
			[]string{"/d/a", "/d/b", "/d/c", "/d/e"}, fmt.Errorf("%w", BadFiles{{"/d/open", "everybody can change /d/open"}, {"/d/\x1b[2J", "cannot read /d/\x1b[2J"}})
	}
	all, warnings, err := Read([]byte("Host nas\nInclude a\nUser you\n"), c)
	want := []string{
		"Line 2 includes open, whose settings are missing: everybody can change /d/open",
		"Line 2 includes a file with a name that nobody can read, whose settings are missing: filebridge cannot read it, or others can change it",
		"Line 2 includes b, which is not a configuration of ssh. Its settings are missing.",
		"Line 2 includes c, which is not a configuration of ssh. Its settings are missing.",
	}
	if err != nil || !slices.Equal(warnings, want) {
		t.Errorf("error %v, warnings %q, want %q", err, warnings, want)
	}
	if len(all) != 3 || all[0].Options["user"] != "you" || all[1].Key != "a" || all[2].Key != "e" {
		t.Errorf("got %+v", all)
	}
}

// Some editors write this mark, and ssh refuses the file because of it.
func TestByteOrderMark(t *testing.T) {
	all, warnings, err := Read([]byte("\ufeffHost nas\nUser a\nHost web\nHostName web.example\n"), here())
	if err != nil || len(warnings) > 0 || len(all) != 2 || all[0].Key != "nas" || all[1].Options["host"] != "web.example" || all[1].Options["user"] != "me" {
		t.Errorf("%+v, %q, %v", all, warnings, err)
	}
}

// The settings for all users come after those of the user, and name no servers of his.
func TestSettingsForAllUsers(t *testing.T) {
	c := here()
	c.System = "/etc/ssh"
	files := map[string]string{
		"/etc/ssh/ssh_config":  "Include more\nUser all\nGSSAPIAuthentication yes\nCiphers a\nHost other\nMatch final all\nMACs b\n",
		"/etc/ssh/more":        "Host nas\nPort 5\nUser more\nProxyJump gate\n",
		home + "/.ssh/more":    "Host web\nPort 6\n",
		home + "/.ssh/ignored": "",
	}
	c.Include = func(pattern string) (map[string][]byte, []string, error) {
		pattern = filepath.ToSlash(pattern)
		if text, ok := files[pattern]; ok {
			return map[string][]byte{pattern: []byte(text)}, []string{pattern}, nil
		}
		return nil, nil, nil
	}
	read := func(text string) (options []map[string]string, notes [][]string, warnings []string) {
		t.Helper()
		all, warnings, err := Read([]byte(text), c)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range all {
			options, notes = append(options, c.Options), append(notes, codes(c))
		}
		return options, notes, warnings
	}
	options, notes, warnings := read("Host nas\nPort 7\nHost web\nInclude more\n")
	if len(options) != 3 || len(warnings) > 0 || options[0]["host"] != "gate" {
		t.Fatalf("got %v, %q", options, warnings)
	}
	options, notes = options[1:], notes[1:]
	if want := map[string]string{"host": "nas", "user": "more", "port": "7"}; !maps.Equal(options[0], want) || !slices.Equal(notes[0], []string{"no_key key_file"}) {
		t.Errorf("nas: %v, %q, want %v", options[0], notes[0], want)
	}
	if want := map[string]string{"host": "web", "user": "all", "port": "6"}; !maps.Equal(options[1], want) || !slices.Equal(notes[1], []string{"no_key key_file"}) {
		t.Errorf("web: %v, %q, want %v", options[1], notes[1], want)
	}
	for _, bad := range []string{"\x00", "User you\nInclude ssh_config\n"} {
		files["/etc/ssh/ssh_config"] = bad
		if options, _, warnings := read("Host nas\n"); options[0]["user"] != "me" || len(warnings) != 1 || !strings.Contains(warnings[0], "for all users") {
			t.Errorf("a file that cannot be read: %v, %q", options, warnings)
		}
	}
	files["/etc/ssh/ssh_config"] = "Include" + strings.Repeat(" none", MaxFiles) + "\nUser all\n"
	if options, _, warnings := read("Host nas\nInclude" + strings.Repeat(" none", MaxFiles) + "\n"); options[0]["user"] != "all" || len(warnings) != 0 {
		t.Errorf("many patterns in both: %v, %q", options, warnings)
	}
	delete(files, "/etc/ssh/ssh_config")
	if options, _, warnings := read("Host nas\n"); options[0]["user"] != "me" || len(warnings) != 0 {
		t.Errorf("no file: %v, %q", options, warnings)
	}
}

func TestKeysThatAreNotInAFile(t *testing.T) {
	for text, want := range map[string]struct{ asksAgent, ownList bool }{
		"":                                      {true, false},
		"IdentitiesOnly yes":                    {false, false},
		"IdentitiesOnly false":                  {true, false},
		"IdentityAgent none":                    {false, false},
		"IdentityAgent /a":                      {true, false},
		"PubkeyAuthentication no":               {false, false},
		"UserKnownHostsFile /dev/null":          {true, true},
		"UserKnownHostsFile none":               {true, true},
		"UserKnownHostsFile ~/.ssh/known_hosts": {true, false},
		"UserKnownHostsFile \"%d/.ssh/known_hosts\" # comment":                                              {true, false},
		"UserKnownHostsFile ~/.ssh/known_hosts /x":                                                          {true, true},
		"UserKnownHostsFile ~/.ssh/known_hosts2":                                                            {true, true},
		"UserKnownHostsFile ~/.ssh/known_hosts ~/.ssh/known_hosts2":                                         {true, false},
		"UserKnownHostsFile ~/.ssh/known_hosts ~/.ssh/known_hosts2 /x":                                      {true, true},
		"GlobalKnownHostsFile /etc/ssh/ssh_known_hosts /etc/ssh/ssh_known_hosts2":                           {true, false},
		"GlobalKnownHostsFile none":                                                                         {true, true},
		"GlobalKnownHostsFile /x":                                                                           {true, true},
		"GlobalKnownHostsFile /etc/ssh/ssh_known_hosts":                                                     {true, false},
		"GlobalKnownHostsFile /etc/ssh/ssh_known_hosts /x":                                                  {true, true},
		"KnownHostsCommand /x":                                                                              {true, true},
		"KnownHostsCommand none":                                                                            {true, false},
		"RevokedHostKeys /x":                                                                                {true, true},
		"CanonicalizeHostname always\nCanonicalDomains a":                                                   {true, true},
		"CanonicalizeHostname yes\nCanonicalizePermittedCNAMEs *:*":                                         {true, true},
		"CanonicalizeHostname yes\nCanonicalizePermittedCNAMEs none":                                        {true, false},
		"CanonicalizeHostname yes\nCanonicalDomains none":                                                   {true, false},
		"CanonicalizeHostname yes\nCanonicalDomains a\nHostName 192.0.2.1":                                  {true, false},
		"CanonicalizeHostname yes\nCanonicalDomains a\nHostName 2001:db8::1":                                {true, false},
		"CanonicalizeHostname yes\nCanonicalDomains a\nHostName a.b":                                        {true, true},
		"CanonicalizeHostname yes\nCanonicalDomains a\nHostName a.b.c":                                      {true, false},
		"CanonicalizeHostname yes\nCanonicalDomains a\nHostName a.b.c\nCanonicalizeMaxDots 2":               {true, true},
		"CanonicalizeHostname no\nCanonicalDomains a":                                                       {true, false},
		"CanonicalDomains a\nMatch final\nCanonicalizeHostname yes":                                         {true, false},
		"Match exec a\nCanonicalizeHostname yes":                                                            {true, true},
		"CanonicalizeHostname yes\nMatch exec a\nCanonicalDomains a":                                        {true, true},
		"CanonicalizeHostname yes\nMatch exec a\nCanonicalizePermittedCNAMEs *:*":                           {true, true},
		"CanonicalizeHostname yes\nCanonicalDomains a\nHostName a.b.c\nMatch exec a\nCanonicalizeMaxDots 2": {true, true},
		"Match exec a\nGlobalKnownHostsFile /x":                                                             {true, true},
		"Match exec a\nKnownHostsCommand /x":                                                                {true, true},
		"Match exec a\nForwardAgent yes":                                                                    {true, false},
	} {
		c := here(home + "/.ssh/id_rsa")
		c.System = "/etc/ssh"
		all, warnings, err := Read([]byte("Host nas\n"+text+"\n"), c)
		if err != nil || len(warnings) > 0 || len(all) != 1 || all[0].AsksAgent != want.asksAgent || all[0].OwnList != want.ownList {
			t.Errorf("%s: %+v, %q, %v, want %+v", text, all, warnings, err, want)
			continue
		}
		if open := slices.Contains(codes(all[0]), "not_decided "); open != (want.ownList && strings.Contains(text, "Match exec")) {
			t.Errorf("%s: a condition is open: %v", text, open)
		}
	}
}

// Whoever names only the first of the two usual lists leaves the second one out. filebridge reads both.
func TestSecondListThatIsLeftOut(t *testing.T) {
	for text, second := range map[string]string{
		"UserKnownHostsFile ~/.ssh/known_hosts":         home + "/.ssh/known_hosts2",
		"GlobalKnownHostsFile /etc/ssh/ssh_known_hosts": "/etc/ssh/ssh_known_hosts2",
	} {
		for text, want := range map[string]bool{"": false, text: true, text + " " + second: false} {
			c := here(second)
			c.System = "/etc/ssh"
			all, _, err := Read([]byte("Host nas\n"+text+"\n"), c)
			if err != nil || len(all) != 1 || all[0].OwnList != want {
				t.Errorf("%q beside %s: %+v, %v, want %v", text, second, all, err, want)
			}
		}
	}
}

// Without the folder for all users, nobody reads the list of server keys in it either.
func TestOtherListForAllUsers(t *testing.T) {
	all, _, err := Read([]byte("Host nas\nGlobalKnownHostsFile none\n"), here())
	if err != nil || len(all) != 1 || all[0].OwnList {
		t.Errorf("%+v, %v", all, err)
	}
}

// A condition in a file counts only if the one around it does.
func TestConditionsInAnIncludedFile(t *testing.T) {
	c := here()
	c.Include = func(string) (map[string][]byte, []string, error) {
		return map[string][]byte{"a": []byte("Match all\nPort 5\nMatch host web\nPort 6\n"), "b": []byte("Port 7\n")}, []string{"a", "b"}, nil
	}
	for text, want := range map[string]string{
		"Host nas\nInclude a\n":                      "5",
		"Host nas\nHost web\nInclude a\n":            "",
		"Host nas\nMatch exec \"true\"\nInclude a\n": "",
	} {
		all, _, err := Read([]byte(text), c)
		if err != nil || all[0].Key != "nas" || all[0].Options["port"] != want {
			t.Errorf("%q: %v, %v, want port %q", text, all, err, want)
			continue
		}
		if open := slices.Contains(codes(all[0]), "not_decided "); open != strings.Contains(text, "exec") {
			t.Errorf("%q: a condition is open: %v", text, open)
		}
	}
}

func TestSomethingElse(t *testing.T) {
	for _, text := range []string{"\n[nas]\ntype = sftp\nhost = nas.example\n", "# mine\n[a b]\n"} {
		if _, _, err := Read([]byte(text), here()); !errors.Is(err, ErrRclone) || !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v, want that it looks like one of rclone", text, err)
		}
	}
	for _, text := range []string{"\n{\n}\n", "Port 22\nname: nas\n"} {
		var line LineError
		if _, _, err := Read([]byte(text), here()); !errors.Is(err, ErrInvalid) || !errors.As(err, &line) || line.Line != 2 {
			t.Errorf("%q: %v, want line 2", text, err)
		}
	}
	if _, _, err := Read([]byte("Host a\x00"), here()); !errors.Is(err, ErrInvalid) {
		t.Errorf("a file with a zero: %v", err)
	}
	// The number of the line would be one of another file.
	c := here()
	c.Include = func(string) (map[string][]byte, []string, error) {
		return map[string][]byte{"a": []byte("Hsot a\n")}, []string{"a"}, nil
	}
	if all, warnings, err := Read([]byte("Include a\n"), c); err != nil || len(all) != 0 || len(warnings) != 1 || !strings.HasPrefix(warnings[0], "Line 1 of a ") {
		t.Errorf("a mistake in another file: %v, %q, %v", all, warnings, err)
	}
	if r, err := read([]byte("Host a\n"+strings.Repeat("x y\n", 100)), here()); err != nil || len(r.lines) != 2 {
		t.Errorf("many mistakes take a lot of memory: %v", err)
	}
	if all, _, err := Read(nil, here()); err != nil || len(all) != 0 {
		t.Errorf("an empty file: %v, %v", all, err)
	}
}

// Small files that would take a long time or all the memory. Each has to end soon, with an error or with less than is in it.
func TestLimits(t *testing.T) {
	names := func(n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, "Host n%d\n", i)
		}
		return b.String()
	}
	fill := func(text, unit string) []byte {
		return []byte(text + strings.Repeat(unit, (MaxSize-len(text))/len(unit)))
	}
	loop := func(text string) func(string) (map[string][]byte, []string, error) {
		return func(string) (map[string][]byte, []string, error) {
			return map[string][]byte{"a": []byte(text)}, []string{"a"}, nil
		}
	}
	nothing := func(string) (map[string][]byte, []string, error) { return nil, nil, nil }
	tests := []struct {
		name    string
		data    []byte
		include func(string) (map[string][]byte, []string, error)
		want    error
	}{
		{"a large file", make([]byte, MaxSize+1), nil, ErrTooLarge},
		{"a file in itself", []byte("Host a\nInclude a\n"), loop("Include a\n"), ErrCircle},
		{"many files", []byte("Host a\nInclude a\n"), func(string) (map[string][]byte, []string, error) {
			return nil, make([]string, MaxFiles), nil
		}, ErrTooLarge},
		{"many patterns", []byte("Host a\nInclude" + strings.Repeat(" a", MaxFiles+1) + "\n"), nothing, ErrTooLarge},
		{"many large files", []byte("Host a\nInclude a a a a a a a a a\n"), loop(string(fill("", "# nothing\n"))), ErrTooLarge},
		{"many lines", []byte("Host a\nInclude a a a a\n"), loop(string(fill("", "Port 1\n"))), ErrTooLarge},
		{"many stars", fill(names(maxConnections)+"Host ", "*"), nil, ErrTooLarge},
		{"many conditions", fill(names(maxConnections), "Match host a\n"), nil, ErrTooLarge},
		{"many conditions for ssh", fill(names(maxConnections), "Match exec a\nPort 1\n"), nil, ErrTooLarge},
		{"many servers in other files", []byte("Host a\nInclude a\n"), loop(names(3 * maxConnections)), nil},
		{"long names of keys", []byte(names(maxConnections) + "Host *\n" + strings.Repeat("IdentityFile "+strings.Repeat("%h", 2000)+"\n", 40)), nil, nil},
		{"many addresses", fill(names(maxConnections)+"Host *\n", "HostName a\n"), nil, ErrTooLarge},
		{"many servers with many domains", []byte("CanonicalizeHostname yes\nCanonicalDomains" + strings.Repeat(" example", maxDomains) + "\n" + names(maxConnections)), nil, nil},
		{"many patterns for unknown words", []byte("IgnoreUnknown " + strings.Repeat("a,", 200_000) + "a\n" + strings.Repeat("x\n", 1100)), nil, ErrTooLarge},
		{"many patterns for no word", []byte("Host a\nInclude a a\n"), loop("IgnoreUnknown " + strings.Repeat(",", 300_000) + "\nPort 1\n"), ErrTooLarge},
		{"many mistakes", fill("Host a\n", "x\n"), nil, nil},
		{"many servers", []byte(names(3 * maxConnections)), nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := here()
			c.Include = tt.include
			start := time.Now()
			all, warnings, err := Read(tt.data, c)
			t.Logf("%d connections, %d warnings, %v, after %v", len(all), len(warnings), err, time.Since(start))
			if !errors.Is(err, tt.want) || err != nil && !errors.Is(err, ErrInvalid) {
				t.Errorf("error %v, want %v", err, tt.want)
			}
			if len(all) > maxConnections || len(warnings) > maxWarnings+1 {
				t.Errorf("%d connections and %d warnings", len(all), len(warnings))
			}
		})
	}
}

// Such a line can stand there for a thousand servers, so none of them may look at each value in it.
func TestManyValues(t *testing.T) {
	for _, text := range []string{"UserKnownHostsFile", "CanonicalizeHostname yes\nCanonicalDomains"} {
		r, err := read([]byte("Host nas\n"+text+strings.Repeat(" a", 10_000)+"\n"), here())
		if err != nil {
			t.Fatal(err)
		}
		if n := testing.AllocsPerRun(5, func() { r.connection(hop{name: "nas"}, "nas", "sftp", "") }); n > 1000 {
			t.Errorf("%s: a server takes %v pieces of memory", text, n)
		}
	}
}

func FuzzRead(f *testing.F) {
	sample, err := os.ReadFile("testdata/config")
	if err != nil {
		f.Fatal(err)
	}
	f.Add(sample, []byte("Host b\nUser u\n"))
	f.Add([]byte("Host a\nInclude x\nMatch final all\nHostName %h%%"), []byte("Match exec secret\nInclude y"))
	f.Add([]byte("Match host a !user b\nIdentityFile ~/%d/%r\\ \"x\" #"), []byte{0})
	f.Fuzz(func(t *testing.T, data, part []byte) {
		c := here("/k")
		c.Include = func(string) (map[string][]byte, []string, error) {
			return map[string][]byte{"part": part}, []string{"part"}, nil
		}
		all, _, err := Read(data, c)
		if err != nil {
			// An error is one of ours, and so it cannot have anything of the file in it.
			if text := err.Error(); text != ErrInvalid.Error() && text != ErrRclone.Error() && text != ErrTooLarge.Error() && text != ErrCircle.Error() {
				t.Errorf("an error with a text of its own: %q", text)
			}
			return
		}
		keys := map[string]bool{}
		for _, c := range all {
			if keys[c.Key] || c.Key == "" {
				t.Errorf("the key %q is there twice or empty", c.Key)
			}
			keys[c.Key] = true
			for name, value := range c.Options {
				if value == "" || len(value) > maxPath+len(home)+1 {
					t.Errorf("%s has %d bytes", name, len(value))
				}
			}
		}
	})
}
