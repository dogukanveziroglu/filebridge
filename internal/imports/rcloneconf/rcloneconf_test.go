package rcloneconf

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/imports/found"

	"golang.org/x/crypto/nacl/secretbox"
	"golang.org/x/crypto/ssh"
)

func sample(t testing.TB) []byte {
	data, err := os.ReadFile("testdata/rclone.conf")
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestSample(t *testing.T) {
	all, warnings, err := Read(sample(t), "")
	if err != nil || len(warnings) > 0 {
		t.Fatalf("error %v, warnings %q", err, warnings)
	}
	nas := map[string]string{"host": "nas.example", "user": "me", "pass": "hidden-pass-of-nas", "known_hosts_file": "~/.ssh/known_hosts",
		"shell_type": "unix", "md5sum_command": "md5sum", "port": "2222"}
	work := maps.Clone(nas)
	work["host"] = "work.example"
	delete(work, "shell_type") // empty is not set, and the other entry does not count then
	hidden := map[string]string{"password": "hidden-one"}
	want := []struct {
		key, kind string
		options   map[string]string
		leads     []string
		notes     []string // code and field, with a ! if it blocks
		on        []found.Folder
	}{
		{"nas", "sftp", nas, nil, nil, nil},
		{"nas.work", "sftp", work, nil, []string{"inherited "}, nil},
		{"gdrive", "drive", map[string]string{"scope": "drive",
			"token": `{"access_token":"ACCESS","token_type":"Bearer","refresh_token":"REFRESH","expiry":"2026-01-01T00:00:00Z"}`}, nil, nil, nil},
		{"secret", "crypt", map[string]string{"password": "hidden-one", "password2": "hidden-two"}, []string{"nas"}, nil, []found.Folder{{Key: "nas", Path: "enc"}}},
		{"inline", "crypt", hidden, nil, []string{"!built_on remote"}, nil},
		{"withopt", "alias", nil, []string{"nas"}, []string{"!built_on remote"}, nil},
		{"localalias", "alias", nil, nil, []string{"!built_on remote"}, nil},
		{"both", "union", nil, []string{"nas", "gdrive"}, nil, []found.Folder{{Key: "nas", Path: "a"}, {Key: "gdrive", Path: "b c"}, {Path: "/local"}, {Key: "nas", Path: "b"}}},
		{"comb", "combine", nil, []string{"nas", "gdrive"}, nil, []found.Folder{{Key: "nas", Path: "x", Name: "one"}, {Key: "gdrive", Path: "y z", Name: "two"}}},
		{"loop1", "alias", nil, []string{"loop2"}, nil, []found.Folder{{Key: "loop2"}}},
		{"loop2", "alias", nil, []string{"loop1"}, nil, []found.Folder{{Key: "loop1", Path: "x"}}},
		{"gone", "crypt", nil, []string{"missing"}, []string{"!built_on remote"}, nil},
		{"broken", "union", nil, nil, []string{"!built_on upstreams"}, nil},
		{"tardi", "tardigrade", map[string]string{"access_grant": "hidden-grant"}, nil, nil, nil},
		{"üñï çode +@", "local", nil, nil, nil, nil},
		{"bad/name", "local", nil, nil, []string{"bad_name "}, nil},
		{"-dash", "local", nil, nil, []string{"bad_name "}, nil},
		{"notype", "", map[string]string{"host": "nothing"}, nil, []string{"!unknown_type type"}, nil},
		{"quoted", "sftp", map[string]string{"host": "quoted.example", "a key": "b", "user": `"me"`, "description": "a : b = c ; no comment # either"}, nil, nil, nil},
		{"lists", "local", map[string]string{"#1": "first", "#2": "second"}, nil, nil, nil},
	}
	if len(all) != len(want) {
		t.Errorf("%d connections, want %d", len(all), len(want))
	}
	for i, c := range all[:min(len(all), len(want))] {
		w := want[i]
		if w.key == "both" && runtime.GOOS == "windows" { // where /local is on the current drive, whichever that is
			w.on, w.notes = nil, []string{"!built_on upstreams"}
		}
		if c.Key != w.key || c.Name != w.key || c.Type != w.kind || !maps.Equal(c.Options, w.options) || !slices.Equal(c.LeadsTo, w.leads) || !slices.Equal(c.BuiltOn, w.on) {
			t.Errorf("%+v\nwant %+v", c, w)
		}
		if got := codes(c); !slices.Equal(got, w.notes) {
			t.Errorf("%s: notes %q, want %q", c.Key, got, w.notes)
		}
		for _, n := range c.Notes {
			if strings.Contains(n.Message, "hidden") || strings.Contains(n.Message, "touch") {
				t.Errorf("%s: a note repeats the file: %s", c.Key, n.Message)
			}
		}
	}
}

// What rclone may write in the folder of a union stands behind it. Only the last one does, and only behind the colon of a server.
func TestFoldersOfAUnion(t *testing.T) {
	here := map[bool]string{true: "C:"}[runtime.GOOS == "windows"] // in front of a whole path of this computer
	for text, want := range map[string]found.Folder{
		"nas:a:ro":        {Key: "nas", Path: "a"},
		"nas:a:nc":        {Key: "nas", Path: "a"},
		"nas:a:writeback": {Key: "nas", Path: "a"},
		"nas:a:ro:ro":     {Key: "nas", Path: "a:ro"},
		"nas:ro":          {Key: "nas", Path: "ro"},
		"nas::ro":         {Key: "nas"},
		here + "/a:ro":    {Path: here + "/a"},
		here + "/a:b":     {Path: here + "/a:b"},
	} {
		all, _, err := Read([]byte("[nas]\ntype = memory\n[u]\ntype = union\nupstreams = "+text+"\n"), "")
		if err != nil || len(all) != 2 || !slices.Equal(all[1].BuiltOn, []found.Folder{want}) {
			t.Errorf("%s: %+v, %v", text, all, err)
		}
		// All others have it in their names.
		all, _, err = Read([]byte("[nas]\ntype = memory\n[a]\ntype = alias\nremote = "+text+"\n"), "")
		if path := strings.TrimPrefix(text, "nas:"); err != nil || len(all) != 2 || !slices.Equal(all[1].BuiltOn, []found.Folder{{Key: want.Key, Path: path}}) {
			t.Errorf("%s in an alias: %+v, %v", text, all, err)
		}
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

func TestValuesInValues(t *testing.T) {
	tests := []struct {
		name, text string
		want       string // of the option x of the entry e
		notes      []string
	}{
		{"from the same entry", "[e]\ntype=t\nx=%(b)s-%(b)s\nb=1", "1-1", nil},
		{"from before the first entry", "b=1\n[e]\ntype=t\nx=%(b)s\nb=2", "1", nil},
		{"there is none", "[e]\ntype=t\nx=a%(b)s", "a", nil},
		{"one after the other", "a=%(b)s\nb=%(c)s\nc=1\n[e]\ntype=t\nx=%(a)s", "1", nil},
		{"the first ones do not see the entry", "a=<%(b)s>\n[e]\ntype=t\nx=%(a)s\nb=1", "<>", nil},
		{"rclone cuts off an s", "[e]\ntype=t\nx=%(hosts)s\nhost=1", "1", nil},
		{"the entry of the value counts", "[p]\nx=%(b)s\nb=1\n[p.e]\ntype=t\nb=2\n[e]\ntype=t\nx=%(y)s\ny=3", "3", nil},
		{"rclone would crash", "a=%(a)s%(a)s\n[e]\ntype=t\nx=%(a)s", "", []string{"!bad_value x"}},
		{"rclone would crash, in a circle", "a=%(b)s\nb=%(a)s\n[e]\ntype=t\nx=%(b)s", "", []string{"!bad_value x"}},
		{"rclone would take all the memory", "[e]\ntype=t\nx=%(b)s\nb=%(c)s%(c)s\nc=%(b)s%(b)s", "", []string{"!bad_value x", "!bad_value b", "!bad_value c"}},
		{"a circle that stays small", "[e]\ntype=t\nx=%(b)s\nb=%(c)s\nc=%(b)s", "%(b)s", nil},
		{"a list in every entry", "[p]\n- = 1\n- = 2\n[e]\ntype=t\n- = 3\nx=%(#1)s", "3", nil},
		{"characters that nobody can read", "[e]\ntype=t\nx=\xff", "", []string{"!bad_value x"}},
	}
	for _, tt := range tests {
		all, _, err := Read([]byte(tt.text), "")
		if err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		i := slices.IndexFunc(all, func(c found.Connection) bool { return c.Key == "e" })
		if got := all[i].Options["x"]; got != tt.want || !slices.Equal(codes(all[i]), tt.notes) {
			t.Errorf("%s: %.80q with %q, want %q with %q", tt.name, got, codes(all[i]), tt.want, tt.notes)
		}
	}
}

func TestNamesWithDots(t *testing.T) {
	all, _, err := Read([]byte("x = 0\ntype = d\n[a]\ntype = t\nx = 1\ny = 1\n[a.b.c]\nz = 3\n[a.b]\ny = 2\n[.e]\n[m.b]\ntype = m\n[m.b.c]\n"), "")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string]string{
		"DEFAULT": {"x": "0"}, "a": {"x": "1", "y": "1"}, "a.b": {"x": "1", "y": "2"}, "a.b.c": {"x": "1", "y": "2", "z": "3"},
		".e":  {"x": "0"}, // rclone looks for a name before the dot
		"m.b": nil, "m.b.c": nil,
	}
	heirs := map[string]bool{"a.b": true, "a.b.c": true, ".e": true, "m.b.c": true}
	for _, c := range all {
		if !maps.Equal(c.Options, want[c.Key]) || c.Type == "" {
			t.Errorf("%s: %s with %v, want %v", c.Key, c.Type, c.Options, want[c.Key])
		}
		if said := slices.Contains(codes(c), "inherited "); said != heirs[c.Key] {
			t.Errorf("%s: a note says that it has something from another entry: %v", c.Key, said)
		}
	}
	if len(all) != len(want) {
		t.Errorf("%d connections, want %d", len(all), len(want))
	}
}

func TestInvalid(t *testing.T) {
	tests := []struct {
		text string
		line int
	}{
		{"[a]\r\ntype = sftp\nTOPSECRETLINE\n", 3},
		{"[a]\n = TOPSECRET", 2},
		{"# a\n\n[]\nTOPSECRET = a", 4},
		{"[a]\nb = `TOPSECRET", 2},
		{"[a]\n\"\"\"TOPSECRET = b\"", 2},
		{"\xff\xfe[\x00a\x00]\x00TOPSECRET", 1},
	}
	for _, tt := range tests {
		_, _, err := Read([]byte(tt.text), "")
		var line LineError
		if !errors.Is(err, ErrInvalid) || !errors.As(err, &line) || line.Line != tt.line {
			t.Errorf("%q: %#v, want line %d", tt.text, err, tt.line)
		} else if strings.Contains(fmt.Sprintf("%v %+v", err, err), "TOPSECRET") {
			t.Errorf("the error repeats the line: %v", err)
		}
	}
	for _, name := range []string{"\xff", "\x1b[2J", strings.Repeat("a", maxName+1)} {
		all, warnings, err := Read([]byte("[a]\ntype = local\n["+name+"]\ntype = local\n"), "")
		if err != nil || len(all) != 1 || len(warnings) != 1 || !strings.HasPrefix(warnings[0], "Line 3:") {
			t.Errorf("the name %.20q: %v, %q, %v", name, all, warnings, err)
		}
	}
	for _, text := range []string{"", "\n", "a = b\n", "\ufeff# nothing"} {
		if all, _, err := Read([]byte(text), ""); err != nil || len(all) != 0 {
			t.Errorf("%q: %v, %v", text, all, err)
		}
	}
	if all, _, err := Read([]byte("\ufeff[a]\r\ntype = local\r\n"), ""); err != nil || len(all) != 1 || all[0].Type != "local" {
		t.Errorf("a file from Windows: %v, %v", all, err)
	}
}

// encrypt does what rclone does. A test in internal/rcl reads what rclone itself has encrypted.
func encrypt(plain []byte, password string) []byte {
	key, nonce := sha256.Sum256([]byte("["+password+"][rclone-config]")), [24]byte{1, 2, 3}
	box := base64.StdEncoding.EncodeToString(secretbox.Seal(nonce[:], plain, &nonce, &key))
	return []byte("# a comment\n\n; another\nRCLONE_ENCRYPT_V0:\n" + box[:40] + "\n" + box[40:] + "\n")
}

func TestEncrypted(t *testing.T) {
	plain := []byte("[a]\ntype = local\n")
	tests := []struct {
		name       string
		key, typed string // from what rclone makes the key, and what the user types
		want       error
	}{
		{"right", "open", "open", nil},
		{"wrong", "open", "shut", ErrPassword},
		{"none", "open", "", ErrPassword},
		{"only spaces", "open", "  ", ErrPassword},
		{"spaces that count", " op en ", " op en ", nil},
		{"spaces that older versions cut off", "open", " open\n", nil},
		{"spaces that are missing", " open ", "open", ErrPassword},
		{"other characters that look the same", "open é", "ｏpen e\u0301", nil},
	}
	for _, tt := range tests {
		data := encrypt(plain, tt.key)
		if !IsEncrypted(data) {
			t.Errorf("%s: not seen as encrypted", tt.name)
		}
		all, _, err := Read(data, tt.typed)
		if !errors.Is(err, tt.want) || err == nil && len(all) != 1 {
			t.Errorf("%s: %v, %v, want %v", tt.name, all, err, tt.want)
		}
	}
	good := encrypt(plain, "open")
	if _, _, err := Read([]byte("RCLONE_ENCRYPT_V1:\nxxx\n"), "open"); !errors.Is(err, ErrNewer) || !errors.Is(err, ErrInvalid) {
		t.Errorf("a newer form: %v", err)
	}
	for name, data := range map[string][]byte{
		"cut off":   good[:80],
		"no base64": []byte("RCLONE_ENCRYPT_V0:\n!!!\n"),
		"nothing":   []byte("RCLONE_ENCRYPT_V0:"),
	} {
		if _, _, err := Read(data, "open"); !errors.Is(err, ErrInvalid) || errors.Is(err, ErrPassword) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if IsEncrypted([]byte("RCLONE_ENCRYPT_V1:\n")) {
		t.Error("a newer form is seen as one that a password can open")
	}
	if IsEncrypted(plain) || IsEncrypted(nil) || IsEncrypted([]byte("[a]\nRCLONE_ENCRYPT_V0:\n")) {
		t.Error("a plain file is seen as encrypted")
	}
}

func TestHostKey(t *testing.T) {
	line := func(key any, err error) string {
		if err != nil {
			t.Fatal(err)
		}
		public, err := ssh.NewPublicKey(key)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(public)))
	}
	edPublic, _, err := ed25519.GenerateKey(nil)
	first := line(edPublic, err)
	edPublic, _, err = ed25519.GenerateKey(nil)
	other := line(edPublic, err)
	ecPrivate, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	second := line(ecPrivate.Public(), err)
	for list, want := range map[string]string{
		"": "", first: first, second + ", " + first: first, first + "," + first: first, first + "," + other: "", second + "," + first + "," + other: "", "ssh-ed25519 AAAA": "", "secret," + second: second, `"`: "",
	} {
		all, _, err := Read([]byte("[a]\ntype = sftp\nhost_keys = "+list), "")
		if err != nil || all[0].HostKey != want {
			t.Errorf("%q: %q, %v, want %q", list, all[0].HostKey, err, want)
		}
	}
}

// Small files that would take a long time or all the memory of rclone. Each has to end soon, with an error or with less than
// is in it.
func TestLimits(t *testing.T) {
	fill := func(text, unit string) []byte {
		return []byte(text + strings.Repeat(unit, (MaxSize-len(text))/len(unit)))
	}
	names := func(before string, n int) []byte {
		b := bytes.NewBufferString(before)
		for i := range n {
			fmt.Fprintf(b, "[a.%d]\n", i)
		}
		return b.Bytes()
	}
	options := func(n int, value string) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, "k%d = %s\n", i, value)
		}
		return b.String()
	}
	var chain string
	for i := range maxDepth + 2 {
		chain += fmt.Sprintf("k%d = %%(k%d)s\n", i, i+1)
	}
	tests := []struct {
		name  string
		data  []byte
		all   int
		notes bool // some values are too large
		want  error
	}{
		{"a large file", make([]byte, MaxSize+1), 0, false, ErrTooLarge},
		{"many comments", fill("[a]\ntype = local\n", "#\n"), 1, false, nil},
		{"many entries", names("", 3*maxConnections), maxConnections, false, nil},
		{"many names that nobody can read", []byte("[a]\ntype = local\n" + strings.ReplaceAll(string(names("", 5000)), "[", "[\x01")), 1, false, nil},
		{"many heirs", names("[a]\n"+options(1000, "v"), maxConnections-1), 0, false, ErrTooLarge},
		{"many heirs of a large value", names("[a]\nx = "+strings.Repeat("v", 1<<19)+"\n", maxConnections-1), 0, false, ErrTooLarge},
		{"a value that doubles", []byte("[a]\ntype = local\nb = %(c)s%(c)s\nc = %(b)s%(b)s\n"), 1, true, nil},
		{"a value for all", []byte("x = " + strings.Repeat("v", 200<<10) + "\n[a]\ntype = local\n" + options(20000, "%(x)s")), 0, false, ErrTooLarge},
		{"a long chain", []byte("[a]\ntype = local\nx = %(k0)s\n" + options(300, "%(x)s")), 1, false, nil},
		{"a long chain before the first entry", []byte(chain + "[a]\ntype = local\nx = %(k0)s\n"), 1, true, nil},
		{"a circle in a large value", []byte("[a]\ntype = local\nc = %(c)s\nx = " + strings.Repeat("v", 200<<10) + "%(c)s\n"), 1, true, nil},
		{"many brackets", fill("[a]\ntype = local\nx = ", "%("), 1, false, nil},
		{"many references", fill("a = bbbbbbbb\n[a]\ntype = local\nx = ", "%(a)s"), 1, true, nil},
		// On a computer with 32 bits, the new size of x would be a small number again.
		{"many references to a large value", []byte("a = " + strings.Repeat("v", 1<<17+5) + "\n[a]\ntype = local\nx = " + strings.Repeat("%(a)s", 1<<15)), 1, true, nil},
		{"many different references", []byte("[a]\ntype = union\nupstreams = " + strings.Repeat("%(b)s%(c)s", 20000)), 1, false, nil},
		{"many targets", fill("[a]\ntype = union\nupstreams =", " a:b"), 1, false, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			start := time.Now()
			all, warnings, err := Read(tt.data, "")
			t.Logf("%d connections, %d warnings, %v, after %v", len(all), len(warnings), err, time.Since(start))
			if cut := len(all) == maxConnections; cut != (len(warnings) == 1 && strings.Contains(warnings[0], "more than 1000")) {
				t.Errorf("%d connections, and the warnings are %.200q", len(all), warnings)
			}
			if len(warnings) > maxWarnings+1 {
				t.Errorf("%d warnings", len(warnings))
			}
			if !errors.Is(err, tt.want) || len(all) != tt.all {
				t.Fatalf("%d connections and %v, want %d and %v", len(all), err, tt.all, tt.want)
			}
			if tt.all > 0 && slices.Contains(codes(all[0]), "!bad_value x") != tt.notes && slices.Contains(codes(all[0]), "!bad_value b") != tt.notes {
				t.Errorf("notes %.200q, want one about a value: %v", codes(all[0]), tt.notes)
			}
		})
	}
}

func FuzzRead(f *testing.F) {
	f.Add(sample(f), "")
	f.Add([]byte("a = %(b)s\nb = %(a)s\n[x]\ny = %(a)s%(z)s\nz = `%(y)s`\n[x.y]\n- = a"), "")
	f.Add(encrypt([]byte("[a]\ntype = local\n"), "open"), "open")
	f.Fuzz(func(t *testing.T, data []byte, password string) {
		all, _, err := Read(data, password)
		if err != nil {
			// An error is one of ours, and so it cannot have anything of the file in it.
			if text := err.Error(); text != ErrInvalid.Error() && text != ErrTooLarge.Error() && text != ErrNewer.Error() && text != ErrPassword.Error() {
				t.Errorf("an error with a text of its own: %q", text)
			}
			return
		}
		size, keys := 0, map[string]bool{}
		for _, c := range all {
			if keys[c.Key] || c.Key == "" {
				t.Errorf("the key %q is there twice or empty", c.Key)
			}
			keys[c.Key] = true
			for name, value := range c.Options {
				size += len(name) + len(value)
				if value == "" || len(value) > max(maxValue, len(data)) {
					t.Errorf("%s has %d bytes", name, len(value))
				}
			}
		}
		if size > maxOptions {
			t.Errorf("%d bytes of options", size)
		}
	})
}
