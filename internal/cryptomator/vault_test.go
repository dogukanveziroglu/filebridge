package cryptomator

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"testing"

	"golang.org/x/text/unicode/norm"
)

// TestConfigOfTheDescription reads the example of the description. Its key is not public, so only the two parts in front are known.
func TestConfigOfTheDescription(t *testing.T) {
	const example = "eyJraWQiOiJtYXN0ZXJrZXlmaWxlOm1hc3RlcmtleS5jcnlwdG9tYXRvciIsInR5cCI6IkpXVCIsImFsZyI6IkhTMjU2In0." +
		"eyJmb3JtYXQiOjgsInNob3J0ZW5pbmdUaHJlc2hvbGQiOjIyMCwianRpIjoiY2U5NzZmN2EtN2I5Mi00Y2MwLWI0YzEtYzc0YTZhYTE3Y2Y1IiwiY2lwaGVyQ29tYm8iOiJTSVZfQ1RSTUFDIn0." +
		"IJlu4dHb3fqB2fAk9lf8G8zyEXc7OLB-5m9aNxOEXIQ"
	said, err := readConfig([]byte(example))
	if err != nil {
		t.Fatal(err)
	}
	if want := (configHead{"masterkeyfile:masterkey.cryptomator", "JWT", "HS256"}); said.head != want {
		t.Errorf("the head is %+v, want %+v", said.head, want)
	}
	if want := (Info{8, SIVCTRMAC, 220, "ce976f7a-7b92-4cc0-b4c1-c74a6aa17cf5"}); said.info() != want {
		t.Errorf("the rest is %+v, want %+v", said.info(), want)
	}
	if err := said.usable(); err != nil {
		t.Error(err)
	}
	if again, err := readConfig([]byte(example + "\r\n")); err != nil || again.signed != said.signed {
		t.Errorf("with a line break at its end: %v", err)
	}
	// What this package writes looks the same, letter by letter, up to the signature.
	k, err := newKeys(random(keySize), random(keySize))
	if err != nil {
		t.Fatal(err)
	}
	written, err := writeConfig(said.config, k)
	if err != nil || !strings.HasPrefix(string(written), said.signed+".") {
		t.Errorf("it writes %s, %v", written, err)
	}
}

// TestSignature signs the example of RFC 7515, appendix A.1, which has a key of 64 bytes as a vault has.
func TestSignature(t *testing.T) {
	key, err := base64.RawURLEncoding.DecodeString("AyM1SysPpbyDfgZld3umj1qzKObwVMkoqQ-EstJQLr_T-1qS0gZH75aKtMN3Yj0iPS4hcgUuTwjAzZr1Z9CAow")
	if err != nil {
		t.Fatal(err)
	}
	k, err := newKeys(key[:keySize], key[keySize:])
	if err != nil {
		t.Fatal(err)
	}
	mac, err := base64.RawURLEncoding.DecodeString("dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk")
	if err != nil {
		t.Fatal(err)
	}
	said := token{head: configHead{Sign: "HS256"}, mac: mac,
		signed: "eyJ0eXAiOiJKV1QiLA0KICJhbGciOiJIUzI1NiJ9.eyJpc3MiOiJqb2UiLA0KICJleHAiOjEzMDA4MTkzODAsDQogImh0dHA6Ly9leGFtcGxlLmNvbS9pc19yb290Ijp0cnVlfQ"}
	if !said.isSignedWith(k) {
		t.Errorf("the signature is %x", said.sign(k))
	}
}

// signed is a vault in memory with other contents of its two files. nil for a file: it is missing.
func signed(t *testing.T, head configHead, c config, key map[string]any) server {
	t.Helper()
	k, err := newKeys(bytes.Repeat([]byte{1}, keySize), bytes.Repeat([]byte{2}, keySize))
	if err != nil {
		t.Fatal(err)
	}
	s := server{}
	if s[ConfigFile], err = (token{head: head, config: c}).writeAny(k); err != nil {
		t.Fatal(err)
	}
	content, err := k.writeWith("secret", noVersion, nil, 2, 1) // the usual cost is 35 ms each time
	if err != nil {
		t.Fatal(err)
	}
	all := map[string]any{}
	if err := json.Unmarshal(content, &all); err != nil {
		t.Fatal(err)
	}
	maps.Copy(all, key)
	if s[KeyFile], err = json.Marshal(all); err != nil {
		t.Fatal(err)
	}
	return s
}

// writeAny also writes a file that claims a signature which nobody knows.
func (t token) writeAny(k *keys) ([]byte, error) {
	if signatures[t.head.Sign] != nil {
		return t.write(k)
	}
	head, _ := json.Marshal(t.head)
	body, _ := json.Marshal(t.config)
	return []byte(base64.RawURLEncoding.EncodeToString(head) + "." + base64.RawURLEncoding.EncodeToString(body) + "."), nil
}

var (
	usualHead   = configHead{keyInPlace, "JWT", "HS256"}
	usualConfig = config{Format: 8, Longest: 220, Cipher: SIVGCM, ID: "one"}
)

// TestWhyNot has every reason for which a vault cannot be used, and what is said about it before the passphrase and after it.
func TestWhyNot(t *testing.T) {
	version := func(n int) map[string]any { return map[string]any{"version": n} }
	for _, one := range []struct {
		name       string
		head       configHead
		config     config
		key        map[string]any
		change     func(s server)
		passphrase string
		look, open error // nil: it can be used
		says       string
	}{
		{name: "all is well", head: usualHead, config: usualConfig},
		{name: "HS384", head: configHead{keyInPlace, "JWT", "HS384"}, config: usualConfig},
		{name: "HS512", head: configHead{keyInPlace, "JWT", "HS512"}, config: usualConfig},
		{name: "wrong passphrase", head: usualHead, config: usualConfig, passphrase: "Secret", open: ErrPassphrase, says: "not the passphrase"},
		{name: "no signature", head: configHead{keyInPlace, "JWT", "none"}, config: usualConfig, look: ErrFormat, says: `signed with "none"`},
		{name: "another signature", head: configHead{keyInPlace, "JWT", "RS256"}, config: usualConfig, look: ErrFormat, says: `"RS256"`},
		{name: "a newer format", head: usualHead, config: config{9, 220, "", SIVGCM}, look: ErrFormat, says: "format 9"},
		{name: "a cipher of the future", head: usualHead, config: config{8, 220, "", "SIV_XYZ"}, look: ErrFormat, says: `"SIV_XYZ"`},
		{name: "a hub", head: configHead{"hub+https://hub.example.com/api/vaults/bb36d67c", "JWT", "HS256"}, config: usualConfig, look: ErrKeyElsewhere, says: "Hub"},
		{name: "a key somewhere else", head: configHead{"masterkeyfile:../../other.cryptomator", "JWT", "HS256"}, config: usualConfig, look: ErrKeyElsewhere, says: "other.cryptomator"},
		{name: "names of 0 letters", head: usualHead, config: config{8, 0, "", SIVGCM}, look: ErrFormat, says: "0 characters"},
		{name: "a cipher with a very long name", head: usualHead, config: config{8, 220, "", strings.Repeat("x", 5000)}, look: ErrFormat, says: `xxx"…`},
		{name: "nothing there", head: usualHead, config: usualConfig, change: func(s server) { clear(s) }, look: ErrNoVault},
		{name: "no key", head: usualHead, config: usualConfig, change: func(s server) { delete(s, KeyFile) }, look: ErrKeyElsewhere, says: "is missing"},
		{name: "no config", head: usualHead, config: usualConfig, change: func(s server) { delete(s, ConfigFile) }, look: ErrDamaged, says: ConfigFile + " is missing"},
		{name: "format 6", head: usualHead, config: usualConfig, key: version(6), change: func(s server) { delete(s, ConfigFile) }, look: ErrFormat, says: "format 6"},
		// Whoever takes ConfigFile away and says that this is an old vault does not get far: the version was written with the key.
		{name: "made older", head: usualHead, config: usualConfig, key: version(7), change: func(s server) { delete(s, ConfigFile) }, open: ErrDamaged, says: "version"},
		{name: "too much memory", head: usualHead, config: usualConfig, key: map[string]any{"scryptCostParam": 1 << 40}, look: ErrDamaged, says: "memory"},
		{name: "a cost that overflows", head: usualHead, config: usualConfig, key: map[string]any{"scryptCostParam": 1 << 62, "scryptBlockSize": 1 << 40}, look: ErrDamaged, says: "memory"},
		// The cost and the size of a block are small together, but scrypt takes 640 MiB for it.
		{name: "large blocks", head: usualHead, config: usualConfig, key: map[string]any{"scryptCostParam": 2, "scryptBlockSize": 1 << 20}, look: ErrDamaged, says: "memory"},
		{name: "a cost of 1000", head: usualHead, config: usualConfig, key: map[string]any{"scryptCostParam": 1000}, look: ErrDamaged, says: "scrypt"},
		{name: "no salt", head: usualHead, config: usualConfig, key: map[string]any{"scryptSalt": ""}, look: ErrDamaged, says: "salt"},
		{name: "short keys", head: usualHead, config: usualConfig, key: map[string]any{"primaryMasterKey": []byte("short")}, look: ErrDamaged, says: "length"},
		{name: "half of a key file", head: usualHead, config: usualConfig, change: func(s server) { s[KeyFile] = s[KeyFile][:100] }, look: ErrDamaged, says: KeyFile},
		{name: "an empty config", head: usualHead, config: usualConfig, change: func(s server) { s[ConfigFile] = []byte{} }, look: ErrDamaged, says: ConfigFile},
		{name: "the key of another vault", head: usualHead, config: usualConfig, change: func(s server) {
			other, err := newKeys(random(keySize), random(keySize))
			if err != nil {
				t.Fatal(err)
			}
			if s[KeyFile], err = other.writeWith("secret", noVersion, nil, 2, 1); err != nil {
				t.Fatal(err)
			}
		}, open: ErrOtherKey, says: "another vault"},
	} {
		t.Run(one.name, func(t *testing.T) {
			s := signed(t, one.head, one.config, one.key)
			if one.change != nil {
				one.change(s)
			}
			_, err := Look(t.Context(), s)
			if !errors.Is(err, one.look) || one.look == nil && err != nil {
				t.Errorf("before the passphrase: %v, want %v", err, one.look)
			}
			if one.passphrase == "" {
				one.passphrase = "secret"
			}
			want := cmpErr(one.look, one.open)
			v, err := Open(t.Context(), s, one.passphrase)
			if !errors.Is(err, want) || want == nil && err != nil || (v == nil) != (err != nil) {
				t.Errorf("with the passphrase: %v, want %v", err, want)
			}
			if err != nil && (!strings.Contains(err.Error(), one.says) || strings.Contains(err.Error(), one.passphrase) || len(err.Error()) > 300) {
				t.Errorf("it says %q", err)
			}
		})
	}
}

func cmpErr(first, second error) error {
	if first != nil {
		return first
	}
	return second
}

// TestFormat7 has no public example, so it is only what the description says: no ConfigFile, the version in KeyFile, and the older cipher.
func TestFormat7(t *testing.T) {
	v, s := newVaultAt(t, SIVCTRMAC)
	want := everything()
	if err := want.write(v, s, v.Root()); err != nil {
		t.Fatal(err)
	}
	var err error
	if s[KeyFile], err = v.keys.write("secret", 7, nil); err != nil {
		t.Fatal(err)
	}
	if info, err := Look(t.Context(), s); err != nil || info != (Info{7, SIVCTRMAC, 220, ""}) {
		t.Errorf("it says %+v, %v", info, err)
	}
	if v, err = Open(t.Context(), s, "secret"); err != nil {
		t.Fatal(err)
	}
	got, bad := readTree(v, s, v.Root())
	if diff := want.diff(got); diff != "" || len(bad) > 0 {
		t.Errorf("%s\n%v", diff, bad)
	}
	// Its version stays with a new passphrase, or the vault could not be opened any more.
	if err := ChangePassphrase(t.Context(), s, "secret", "another"); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(t.Context(), s, "another"); err != nil {
		t.Error(err)
	}
}

// TestEachByteOfTheKeyFiles changes each byte of both files once. The vault must not open then, unless the change means nothing in JSON.
func TestEachByteOfTheKeyFiles(t *testing.T) {
	s := signed(t, usualHead, usualConfig, nil)
	k, err := newKeys(bytes.Repeat([]byte{1}, keySize), bytes.Repeat([]byte{2}, keySize))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(t.Context(), s, "secret"); err != nil {
		t.Fatal(err)
	}
	said := map[string]int{}
	for _, name := range []string{KeyFile, ConfigFile} {
		for i := range s[name] {
			for bit := range 8 {
				changed := s.clone()
				changed[name] = bytes.Clone(s[name])
				changed[name][i] ^= 1 << bit
				v, err := Open(t.Context(), changed, "secret")
				if err == nil {
					// It opened, so it has to be the same vault: a letter of a word in another case is the same word in Go's JSON.
					if v.keys.raw != k.raw || v.Info() != (Info{8, SIVGCM, 220, "one"}) {
						t.Errorf("%s with bit %d of byte %d changed is another vault: %+v", name, bit, i, v.Info())
					}
					if name == ConfigFile {
						t.Errorf("%s opens with bit %d of byte %d changed", name, bit, i)
					}
					said["opens"]++
					continue
				}
				known := false
				for _, reason := range []error{ErrPassphrase, ErrOtherKey, ErrDamaged, ErrFormat, ErrKeyElsewhere} {
					if errors.Is(err, reason) {
						said[reason.Error()]++
						known = true
						break
					}
				}
				if !known {
					t.Errorf("%s with bit %d of byte %d changed: %v", name, bit, i, err)
				}
			}
		}
	}
	for reason, n := range said {
		t.Logf("%5d times: %s", n, reason)
	}
}

func TestChangePassphrase(t *testing.T) {
	s := server{}
	v, err := Create(t.Context(), s, NewVault{Passphrase: "first"})
	if err != nil {
		t.Fatal(err)
	}
	if err := put(v, s, v.Root(), "a file", File, []byte("content")); err != nil {
		t.Fatal(err)
	}
	// A field that this package does not know stays.
	all := map[string]any{}
	if err := json.Unmarshal(s[KeyFile], &all); err != nil {
		t.Fatal(err)
	}
	all["ofTheFuture"] = "stays"
	if s[KeyFile], err = json.Marshal(all); err != nil {
		t.Fatal(err)
	}
	before := s.clone()
	if err := ChangePassphrase(t.Context(), s, "wrong", "second"); !errors.Is(err, ErrPassphrase) {
		t.Errorf("with a wrong one: %v", err)
	}
	if err := ChangePassphrase(t.Context(), s, "first", ""); err == nil {
		t.Error("an empty one was taken")
	}
	if !maps.EqualFunc(s, before, bytes.Equal) {
		t.Error("something was written all the same")
	}
	if err := ChangePassphrase(t.Context(), s, "first", "se\u0308cond"); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(t.Context(), s, "first"); !errors.Is(err, ErrPassphrase) {
		t.Errorf("the old one still says %v", err)
	}
	again, err := Open(t.Context(), s, "s\u00ebcond")
	if err != nil {
		t.Fatal(err)
	}
	if got, bad := readTree(again, s, again.Root()); got["a file"].content != "content" || len(bad) > 0 {
		t.Errorf("%v, %v", got, bad)
	}
	if !strings.Contains(string(s[KeyFile]), `"ofTheFuture":"stays"`) {
		t.Errorf("what it does not know is gone: %s", s[KeyFile])
	}
	backup := BackupName(KeyFile, before[KeyFile])
	if !bytes.Equal(s[backup], before[KeyFile]) {
		t.Errorf("there is no copy %s of the old file", backup)
	}
	// Everything else is as it was.
	delete(s, backup)
	s[KeyFile] = before[KeyFile]
	if !maps.EqualFunc(s, before, bytes.Equal) {
		t.Error("another file was changed")
	}
	// Somebody else has changed it since it was read.
	if err := ChangePassphrase(t.Context(), late{s}, "first", "third"); err == nil {
		t.Error("the change of somebody else was replaced")
	}
}

// TestPassphraseStaysAsHardToTry has a KeyFile for which scrypt takes more than usual, and one for which it takes less.
func TestPassphraseStaysAsHardToTry(t *testing.T) {
	for _, was := range []keyFile{{Cost: 4 * usualCost, Block: usualBlock}, {Cost: usualCost, Block: 2 * usualBlock}, {Cost: 2, Block: 1}} {
		s := server{}
		v, err := Create(t.Context(), s, NewVault{Passphrase: "first"})
		if err != nil {
			t.Fatal(err)
		}
		if s[KeyFile], err = v.keys.writeWith("first", noVersion, nil, was.Cost, was.Block); err != nil {
			t.Fatal(err)
		}
		if err := ChangePassphrase(t.Context(), s, "first", "second"); err != nil {
			t.Fatal(err)
		}
		is, err := readKeyFile(s[KeyFile])
		if err != nil {
			t.Fatal(err)
		}
		if is.Cost*is.Block != max(was.Cost*was.Block, usualCost*usualBlock) {
			t.Errorf("scrypt had the cost %d with blocks of %d, and has %d with %d after a new passphrase", was.Cost, was.Block, is.Cost, is.Block)
		}
	}
}

// late is a server on which somebody changes KeyFile right after it was read.
type late struct{ server }

func (l late) Read(ctx context.Context, path string, most int64) ([]byte, error) {
	content, err := l.server.Read(ctx, path, most)
	if path == KeyFile {
		l.server[path] = append(bytes.Clone(content), '\n')
	}
	return content, err
}

// broken is a server on which each change after the first few fails.
type broken struct {
	server
	left *int
}

func (b broken) change() error {
	if *b.left--; *b.left < 0 {
		return errors.New("the line is cut")
	}
	return nil
}

func (b broken) Create(ctx context.Context, path string, content []byte) error {
	if err := b.change(); err != nil {
		return err
	}
	return b.server.Create(ctx, path, content)
}

func (b broken) Replace(ctx context.Context, path string, was, content []byte) error {
	if err := b.change(); err != nil {
		return err
	}
	return b.server.Replace(ctx, path, was, content)
}

func (b broken) MakeFolder(ctx context.Context, path string) error {
	if err := b.change(); err != nil {
		return err
	}
	return b.server.MakeFolder(ctx, path)
}

// TestBreaksOff ends a new vault and a new passphrase at every point. There is a whole vault then or none, and one of the two passphrases opens.
func TestBreaksOff(t *testing.T) {
	steps := 0
	for ; ; steps++ {
		left := steps
		s := server{}
		_, err := Create(t.Context(), broken{s, &left}, NewVault{Passphrase: "secret", Welcome: true})
		_, there := s[ConfigFile]
		if err == nil {
			if !there {
				t.Fatal("it says that all is well, and there is no vault")
			}
			break
		}
		if there {
			t.Errorf("after %d steps there is a vault, and %v", steps, err)
		}
	}
	if steps < 5 {
		t.Errorf("a new vault has %d steps", steps)
	}
	s := server{}
	if _, err := Create(t.Context(), s, NewVault{Passphrase: "first"}); err != nil {
		t.Fatal(err)
	}
	for steps := range 3 {
		left, s := steps, s.clone()
		err := ChangePassphrase(t.Context(), broken{s, &left}, "first", "second")
		if (err == nil) != (steps == 2) {
			t.Errorf("after %d steps: %v", steps, err)
		}
		opens := map[bool]string{true: "second", false: "first"}[err == nil]
		if _, err := Open(t.Context(), s, opens); err != nil {
			t.Errorf("after %d steps: %v", steps, err)
		}
		if err == nil {
			continue
		}
		// The next try finds the copy that the first one has made. Another file with that name stays, and then nothing is changed.
		backup := BackupName(KeyFile, s[KeyFile])
		other := s.clone()
		other[backup] = []byte("somebody else's")
		if err := ChangePassphrase(t.Context(), other, "first", "second"); !errors.Is(err, fs.ErrExist) || !bytes.Equal(other[KeyFile], s[KeyFile]) {
			t.Errorf("with another file in the place of the copy: %v", err)
		}
		if err := ChangePassphrase(t.Context(), s, "first", "second"); err != nil {
			t.Errorf("once more after %d steps: %v", steps, err)
		}
	}
}

// deaf is a server that makes each change, and whose answer to one of them never comes.
type deaf struct {
	server
	left *int
}

func (d deaf) lost(err error) error {
	if *d.left--; *d.left == 0 && err == nil {
		return errors.New("the line is cut")
	}
	return err
}

func (d deaf) Create(ctx context.Context, path string, content []byte) error {
	return d.lost(d.server.Create(ctx, path, content))
}
func (d deaf) Replace(ctx context.Context, path string, was, content []byte) error {
	return d.lost(d.server.Replace(ctx, path, was, content))
}
func (d deaf) MakeFolder(ctx context.Context, path string) error {
	return d.lost(d.server.MakeFolder(ctx, path))
}

// TestLostAnswers loses the answer to each change once. Whoever hears of an error has to be able to go on with what there was before, and with a new
// passphrase that would be the old one, which does not open the vault any more.
func TestLostAnswers(t *testing.T) {
	for lost := 1; lost <= 6; lost++ {
		left, s := lost, server{}
		_, err := Create(t.Context(), deaf{s, &left}, NewVault{Passphrase: "secret", Welcome: true})
		if _, there := s[ConfigFile]; there != (err == nil) {
			t.Errorf("a new vault without the answer to change %d is there: %t, %v", lost, there, err)
		}
	}
	for lost := 1; lost <= 3; lost++ {
		s := server{}
		if _, err := Create(t.Context(), s, NewVault{Passphrase: "first"}); err != nil {
			t.Fatal(err)
		}
		left := lost
		err := ChangePassphrase(t.Context(), deaf{s, &left}, "first", "second")
		opens := map[bool]string{true: "second", false: "first"}[err == nil]
		if _, no := Open(t.Context(), s, opens); no != nil {
			t.Errorf("a new passphrase without the answer to change %d says %v, and then %q does not open the vault: %v", lost, err, opens, no)
		}
	}
}

// TestFormsOfThePassphrase opens a vault with each form of its passphrase in Unicode. cryptomator-cli takes it as it is typed: a vault that was
// made there with the decomposed one opens with no other in that program.
func TestFormsOfThePassphrase(t *testing.T) {
	composed, decomposed := norm.NFC.String(theirPassphrase), norm.NFD.String(theirPassphrase)
	k, err := newKeys(random(keySize), random(keySize))
	if err != nil {
		t.Fatal(err)
	}
	for _, made := range []string{composed, decomposed} {
		file := keyFile{Version: noVersion, Salt: random(8), Cost: 2, Block: 1}
		with, err := wrappingKey(made, file.Salt, 2, 1)
		if err != nil {
			t.Fatal(err)
		}
		file.Content, _ = wrap(with, k.content())
		file.MAC, _ = wrap(with, k.mac())
		for _, typed := range []string{composed, decomposed} {
			opened, err := file.open(typed)
			// Nobody can know that the one who types the usual form has made the vault with the other one.
			if fits := made == composed || typed == made; fits != (err == nil) || fits && opened.raw != k.raw || !fits && !errors.Is(err, ErrPassphrase) {
				t.Errorf("made with %+q, typed %+q: %v", made, typed, err)
			}
		}
	}
	// What this package writes opens with both.
	content, err := k.writeWith(decomposed, noVersion, nil, 2, 1)
	if err != nil {
		t.Fatal(err)
	}
	file, err := readKeyFile(content)
	if err != nil {
		t.Fatal(err)
	}
	for _, typed := range []string{composed, decomposed} {
		if _, err := file.open(typed); err != nil {
			t.Errorf("written with one form and typed %+q: %v", typed, err)
		}
	}
}

// TestLock looks at everything that was made with the keys, before and after they are gone.
func TestLock(t *testing.T) {
	both(t, func(t *testing.T, cipher string) {
		v, s := newVaultAt(t, cipher)
		if err := put(v, s, v.Root(), "file", File, bytes.Repeat([]byte("x"), 3*partSize)); err != nil {
			t.Fatal(err)
		}
		root := v.Root()
		place, err := root.Path()
		if err != nil {
			t.Fatal(err)
		}
		n, err := root.Name("file")
		if err != nil {
			t.Fatal(err)
		}
		stored := s[place+"/"+n.Stored]
		c, err := v.Content(stored, int64(len(stored)))
		if err != nil {
			t.Fatal(err)
		}
		opened := c.Reader(bytes.NewReader(stored[c.Begin(0):]), 0)
		seal, err := v.NewSeal()
		if err != nil {
			t.Fatal(err)
		}
		sealed := seal.Reader(strings.NewReader("text"))
		if _, err := io.ReadFull(opened, make([]byte, 10)); err != nil {
			t.Fatal(err)
		}
		raw := v.keys.raw[:]
		v.Lock()
		v.Lock()
		if !bytes.Equal(raw, make([]byte, len(raw))) {
			t.Error("the master keys are still in memory")
		}
		check := func(what string, err error) {
			t.Helper()
			if !errors.Is(err, ErrLocked) {
				t.Errorf("%s: %v", what, err)
			}
		}
		_, err = root.Path()
		check("the place", err)
		_, err = root.Name("file")
		check("a name", err)
		_, err = root.Open(n.Stored, nil)
		check("an opened name", err)
		_, err = v.NewSeal()
		check("a new file", err)
		_, err = v.SealLike(stored)
		check("one like it", err)
		_, err = v.Content(stored, int64(len(stored)))
		check("a file", err)
		_, err = io.ReadAll(opened)
		check("the rest of a file", err)
		_, err = io.ReadAll(sealed)
		check("the rest of a new file", err)
	})
}

// TestSecretsStayInside prints everything that has a key, and every error that the package has given in the other tests has no passphrase.
func TestSecretsStayInside(t *testing.T) {
	both(t, func(t *testing.T, cipher string) {
		v, _ := newVaultAt(t, cipher)
		seal, err := v.NewSeal()
		if err != nil {
			t.Fatal(err)
		}
		small, err := v.SealSmall([]byte("x"))
		if err != nil {
			t.Fatal(err)
		}
		c, err := v.Content(small, int64(len(small)))
		if err != nil {
			t.Fatal(err)
		}
		secrets := [][]byte{v.keys.content(), v.keys.mac(), seal.c.numbers, c.c.numbers}
		for _, one := range []any{v, v.Root(), seal, *seal, c, *c, seal.Reader(nil), c.Reader(nil, 0), []any{v, seal}, struct{ V *Vault }{v}} {
			for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%d", "%x"} {
				text := fmt.Sprintf(verb, one)
				for _, secret := range secrets {
					for _, form := range []string{fmt.Sprintf("%x", secret[:8]), strings.Trim(fmt.Sprint(secret[:8]), "[]"), string(secret[:8]), strings.Trim(fmt.Sprintf("%#v", secret[:4]), "[]byte{}")} {
						if strings.Contains(text, form) {
							t.Fatalf("%s of %T has a key in it", verb, one)
						}
					}
				}
			}
		}
	})
}

func TestCreate(t *testing.T) {
	s := server{}
	v, err := Create(t.Context(), s, NewVault{Passphrase: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	place, err := v.Root().Path()
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for at := place; at != "."; at = path.Dir(at) {
		want = append(want, at)
	}
	want = append(want, ConfigFile, KeyFile, place+"/"+BackupFile)
	slices.Sort(want)
	var got []string
	for name := range s {
		got = append(got, name)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("a new vault has %q, want %q", got, want)
	}
	if v.Info().Format != 8 || v.Info().Cipher != SIVGCM || v.Info().ID == "" {
		t.Errorf("it says %+v", v.Info())
	}
	if _, err := Create(t.Context(), s, NewVault{Passphrase: "secret"}); !errors.Is(err, fs.ErrExist) {
		t.Errorf("a second one in its place: %v", err)
	}
	if _, err := Create(t.Context(), server{}, NewVault{}); err == nil {
		t.Error("one without a passphrase was made")
	}
	// With names that fit where only 143 characters do.
	s = server{}
	if v, err = Create(t.Context(), s, NewVault{Passphrase: "secret", Longest: 143}); err != nil {
		t.Fatal(err)
	}
	if v, err = Open(t.Context(), s, "secret"); err != nil || v.Info().Longest != 143 {
		t.Fatal(err)
	}
	for size := 1; size < 255; size++ {
		if n, err := v.Root().Name(strings.Repeat("x", size)); err != nil || len(n.Stored) > 143 {
			t.Errorf("a name of %d bytes has %d characters, %v", size, len(n.Stored), err)
		}
	}
	for _, longest := range []int{-1, 1, 31, 221} {
		if _, err := Create(t.Context(), server{}, NewVault{Passphrase: "secret", Longest: longest}); err == nil {
			t.Errorf("one with names of %d characters was made", longest)
		}
	}
}

// TestMark tells one vault from another, whatever happens to its two files.
func TestMark(t *testing.T) {
	mark := func(s server, passphrase string) string {
		t.Helper()
		v, err := Open(t.Context(), s, passphrase)
		if err != nil {
			t.Fatal(err)
		}
		m, err := v.Mark()
		if err != nil || len(m) != 32 {
			t.Errorf("%q, %v", m, err)
		}
		return m
	}
	s := server{}
	v, err := Create(t.Context(), s, NewVault{Passphrase: "first"})
	if err != nil {
		t.Fatal(err)
	}
	was := mark(s, "first")
	if err := ChangePassphrase(t.Context(), s, "first", "second"); err != nil {
		t.Fatal(err)
	}
	if s[ConfigFile], err = writeConfig(usualConfig, v.keys); err != nil {
		t.Fatal(err)
	}
	if is := mark(s, "second"); is != was {
		t.Errorf("%s is %s with another passphrase and another id", was, is)
	}
	other := server{}
	if _, err := Create(t.Context(), other, NewVault{Passphrase: "first"}); err != nil {
		t.Fatal(err)
	}
	if is := mark(other, "first"); is == was {
		t.Error("two vaults have one mark")
	}
}
