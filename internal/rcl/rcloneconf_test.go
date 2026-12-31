package rcl

import (
	"bytes"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
	"github.com/dogukanveziroglu/filebridge/internal/imports/rcloneconf"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config"
	"github.com/rclone/rclone/fs/config/configfile"
	"github.com/rclone/rclone/fs/fspath"
)

// rcloneReads returns a function that reads a file as rclone does.
func rcloneReads(t *testing.T) func(text []byte) (*configfile.Storage, error) {
	before := config.GetConfigPath()
	file := filepath.Join(t.TempDir(), "rclone.conf")
	if err := config.SetConfigPath(file); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := config.SetConfigPath(before); err != nil {
			t.Error(err)
		}
	})
	return func(text []byte) (*configfile.Storage, error) {
		if err := os.WriteFile(file, text, 0o600); err != nil {
			t.Fatal(err)
		}
		s := &configfile.Storage{}
		return s, s.Load()
	}
}

// compareWithRclone returns the number of values that are the same.
func compareWithRclone(t *testing.T, text string, theirs *configfile.Storage, ours []found.Connection) (same int) {
	t.Helper()
	all := map[string]found.Connection{}
	for _, c := range ours {
		all[c.Key] = c
	}
	names := theirs.GetSectionList()
	for _, name := range names {
		c, ok := all[name]
		kind, _ := theirs.GetValue(name, "type")
		if !ok && name == "DEFAULT" && kind == "" {
			continue // values for the others
		}
		if !ok || c.Type != kind {
			t.Errorf("[%s] is there: %v, with the type %q, want %q\n%q", name, ok, c.Type, kind, text)
			continue
		}
		if bad := slices.ContainsFunc(c.Notes, func(n found.Note) bool { return n.Code == found.BadName }); bad != (fspath.CheckConfigName(name) != nil) {
			t.Errorf("[%s] has a bad name: %v, and rclone says something else", name, bad)
		}
		isBlocked := slices.ContainsFunc(c.Notes, func(n found.Note) bool { return n.Code == found.BuiltOn && n.Blocks })
		builtOn := isBlocked || len(c.BuiltOn) > 0
		var keys []string
		for _, other := range names { // some values come from other sections
			keys = append(keys, theirs.GetKeyList(other)...)
		}
		slices.Sort(keys)
		for _, key := range slices.Compact(keys) {
			value, _ := theirs.GetValue(name, key)
			switch {
			case key == "type" || strings.TrimSpace(key) == "":
			case builtOn && (key == "remote" || key == "upstreams"): // left out, see TestReaderFindsWhereAConnectionLeads
			case c.Options[key] != value:
				t.Errorf("[%s] %s: %q, want %q as rclone\n%q", name, key, c.Options[key], value, text)
			default:
				same++
			}
		}
	}
	return same
}

func TestReaderOfRcloneSettings(t *testing.T) {
	read := rcloneReads(t)
	r := rand.New(rand.NewPCG(3, 4))
	pick := func(s ...string) string { return s[r.IntN(len(s))] }
	// A value has only keys in it that come later here. Otherwise rclone would end the process: see samples of
	// internal/imports/rcloneconf.
	keys := []string{"type", "host", "a", "b", `"q=k"`, "`x`", "k y", "-", "", `"""t"""`, `""`}
	later := [][]string{{"host", "hosts", "a", "b", "x"}, {"a", "b", "x"}, {"b", "x"}, {"x"}, {"x"}}
	var both, refused, same int
	for range 20000 {
		var b strings.Builder
		b.WriteString(pick("", "", "\ufeff"))
		for range 1 + r.IntN(12) {
			b.WriteString(pick("", " ", "\t"))
			switch r.IntN(4) {
			case 0:
				b.WriteString("[" + pick("n", "n.x", "n.x.y", " n ", "DEFAULT", "ü", "n]", "", ".n", "-n", "m") + "]")
			case 1:
				b.WriteString(pick("# c", "; c", "", "# c", "; c", "", "garbage", "[n", "= v"))
			default:
				i := r.IntN(len(keys))
				value := pick("v", "", "a = b", `"""v"""`, "`v`", `"v"`, "v ; c", `""""`, " x ", "%(z)", "%(z)s", "`v", `"""a`, "`", "`v` w", "a\tb")
				if i < len(later) && r.IntN(2) == 0 {
					value = pick("", "-") + "%(" + pick(later[i]...) + ")s" + pick("", "%(x)s", "s")
				}
				b.WriteString(keys[i] + pick("=", " = ", ":", " : ") + value)
			}
			b.WriteString(pick("\n", "\r\n", "\n\n"))
		}
		text := b.String()
		theirs, loadErr := read([]byte(text))
		ours, _, err := rcloneconf.Read([]byte(text), "")
		if (err != nil) != (loadErr != nil) {
			t.Fatalf("the reader says %v, rclone %v\n%q", err, loadErr, text)
		}
		if err != nil {
			refused++
			continue
		}
		both++
		same += compareWithRclone(t, text, theirs, ours)
		if t.Failed() {
			return
		}
	}
	t.Logf("%d files read, %d refused, %d values the same", both, refused, same)
	if both < 1000 || refused < 1000 || same < 1000 {
		t.Error("these files show nothing")
	}
}

func TestReaderOfRcloneSettingsWithSamples(t *testing.T) {
	read := rcloneReads(t)
	sample, err := os.ReadFile("../imports/rcloneconf/testdata/rclone.conf")
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{
		string(sample),
		"[e]\ntype=t\nx=%(b)s\nb=%(c)s\nc=%(b)s\n", // a circle in which nothing grows
		"a=<%(b)s>\nb=\n[e]\ntype=t\nx=%(a)s%(b)s\nb=1\n[e.f]\nb=2\ny=%(b)s\n",
		"[e]\ntype=t\nx=%( )s|%(s)s|%()s|%(%(b)s)s\nb=1\n",
	} {
		theirs, err := read([]byte(text))
		if err != nil {
			t.Fatal(err)
		}
		ours, _, err := rcloneconf.Read([]byte(text), "")
		if err != nil {
			t.Fatal(err)
		}
		if compareWithRclone(t, text, theirs, ours) == 0 {
			t.Errorf("nothing to compare in %q", text)
		}
	}
}

func TestReaderOfEncryptedRcloneSettings(t *testing.T) {
	if config.IsEncrypted() {
		t.Fatal("another test has left a password")
	}
	t.Cleanup(config.ClearConfigPassword)
	const plain = "[a]\ntype = local\n"
	for _, password := range []string{"open", " op en  ", "ｏpen e\u0301"} {
		if err := config.SetConfigPassword(password); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := config.Encrypt(strings.NewReader(plain), &out); err != nil {
			t.Fatal(err)
		}
		if !rcloneconf.IsEncrypted(out.Bytes()) {
			t.Errorf("%q: not seen as encrypted", password)
		}
		if all, _, err := rcloneconf.Read(out.Bytes(), password); err != nil || len(all) != 1 || all[0].Type != "local" {
			t.Errorf("%q: %v, %v", password, all, err)
		}
	}
}

func TestReaderFindsWhereAConnectionLeads(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	pick := func(s ...string) string { return s[r.IntN(len(s))] }
	leads, plain := 0, 0
	for range 5000 {
		var target strings.Builder
		for range 1 + r.IntN(4) {
			target.WriteString(pick("nas", "g d", ":", ":", ",", "/", "a=b", `"x:y"`, "'x,y'", ".", "~", `\`, ":sftp", " "))
		}
		provider, key, value := "alias", "remote", strings.TrimSpace(target.String())
		targets := []string{value}
		if r.IntN(2) == 0 {
			provider, key = "union", "upstreams"
			var list fs.SpaceSepList
			if value == "" || list.Set(value) != nil {
				continue
			}
			targets = list
		}
		var want []string
		var folders []found.Folder
		readable, isPlain := true, true
		for _, one := range targets {
			parsed, err := fspath.Parse(one)
			readable = readable && err == nil
			// Those that say how to sign in, or lead to where rclone runs, cannot come.
			isPlain = isPlain && len(parsed.Config) == 0 && !strings.HasPrefix(parsed.Name, ":") && (parsed.Name != "" || filepath.IsAbs(parsed.Path))
			folders = append(folders, found.Folder{Key: parsed.Name, Path: parsed.Path})
			if parsed.Name != "" && parsed.Name[0] != ':' && !slices.Contains(want, parsed.Name) {
				want = append(want, parsed.Name)
			}
		}
		if !readable {
			continue // rclone cannot use it, and it is blocked anyway
		}
		all, _, err := rcloneconf.Read([]byte("[a]\ntype = "+provider+"\n"+key+" = "+value+"\n[nas]\ntype = memory\n"), "")
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(all[0].LeadsTo, want) {
			t.Errorf("%s %q leads to %q, want %q as rclone", provider, value, all[0].LeadsTo, want)
		}
		isMissing := slices.ContainsFunc(want, func(name string) bool { return name != "nas" })
		if isPlain = isPlain && !isMissing; !isPlain {
			folders = nil
		}
		if _, ok := all[0].Options[key]; ok || !slices.Equal(all[0].BuiltOn, folders) {
			t.Errorf("%s %q is built on %q, want %q as rclone", provider, value, all[0].BuiltOn, folders)
		}
		if isBlocked := slices.ContainsFunc(all[0].Notes, func(n found.Note) bool { return n.Code == found.BuiltOn && n.Blocks }); isBlocked == isPlain {
			t.Errorf("%s %q is blocked: %t", provider, value, isBlocked)
		}
		if leads += len(want); isPlain {
			plain++
		}
	}
	if leads < 100 || plain < 100 {
		t.Errorf("only %d of these lead anywhere, and %d could come", leads, plain)
	}
}
