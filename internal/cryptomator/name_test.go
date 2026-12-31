package cryptomator

import (
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"math/rand/v2"
	"strings"
	"testing"

	"golang.org/x/text/unicode/norm"
)

// TestNames looks at the form of names: their endings, their length, and from where on they are short.
func TestNames(t *testing.T) {
	v, _ := newVaultAt(t, SIVGCM)
	root := v.Root()
	for size := 1; size <= 400; size++ {
		plain := strings.Repeat("n", size)
		n, err := root.Name(plain)
		if err != nil {
			t.Fatal(err)
		}
		if isShort := size > v.Info().LongestPlain(); n.IsShort() != isShort {
			t.Fatalf("a name of %d bytes is short: %v. LongestPlain is %d", size, n.IsShort(), v.Info().LongestPlain())
		}
		sealed := n.Stored
		if n.IsShort() {
			sum := sha1.Sum([]byte(n.Long))
			if want := base64.URLEncoding.EncodeToString(sum[:]) + ".c9s"; n.Stored != want || n.Content() != want+"/contents.c9r" {
				t.Errorf("the short name is %s with its content in %s", n.Stored, n.Content())
			}
			sealed = n.Long
		} else if n.Content() != n.Stored {
			t.Errorf("the content is in %s", n.Content())
		}
		if len(sealed)%4 != 0 || !strings.HasSuffix(sealed, ".c9r") || n.IsShort() != (len(sealed) > 220) {
			t.Errorf("%d bytes are %s", size, sealed)
		}
		if o, err := root.Open(n.Stored, []byte(n.Long)); err != nil || o != (Opened{Name: plain}) {
			t.Errorf("%d bytes come back as %+v, %v", size, o, err)
		}
	}
	if v.Info().LongestPlain() != 146 { // the number of the apps
		t.Errorf("up to %d bytes are not shortened", v.Info().LongestPlain())
	}
}

func TestNamesThatCannotBe(t *testing.T) {
	v, _ := newVaultAt(t, SIVGCM)
	for _, plain := range []string{"", ".", "..", "a/b", "/", "a\x00", "\xff", strings.Repeat("x", mostName)} {
		if n, err := v.Root().Name(plain); !errors.Is(err, ErrName) {
			t.Errorf("%.20q is %+v, %v", plain, n, err)
		}
	}
	// A server cannot write them either, but somebody with the keys can.
	for _, plain := range []string{"", ".", "..", "a/b", "a\x00", "\xff", "u\u0308"} {
		stored := url.EncodeToString(v.keys.names.seal([]byte(plain), nil)) + sealedEnd
		if o, err := v.Root().Open(stored, nil); !errors.Is(err, ErrName) {
			t.Errorf("%q opens as %+v, %v", plain, o, err)
		}
	}
}

// TestFormsOfUnicode has one name in both of its forms. Systems and keyboards differ in which one they give.
func TestFormsOfUnicode(t *testing.T) {
	v, _ := newVaultAt(t, SIVGCM)
	for _, plain := range []string{"\u00fcml\u00e4ut", "\uac00\ub098", "\u1e69"} {
		one, err1 := v.Root().Name(norm.NFC.String(plain))
		two, err2 := v.Root().Name(norm.NFD.String(plain))
		if one != two || err1 != nil || err2 != nil {
			t.Errorf("%q has two names, %v, %v", plain, err1, err2)
		}
		if o, err := v.Root().Open(two.Stored, nil); err != nil || o.Name != norm.NFC.String(plain) {
			t.Errorf("%q comes back as %q, %v", plain, o.Name, err)
		}
	}
}

// TestNamesOfOthers has names that are not from Cryptomator, or not only.
func TestNamesOfOthers(t *testing.T) {
	v, _ := newVaultAt(t, SIVGCM)
	root, folder := v.Root(), v.NewFolder()
	stem := func(plain string) string {
		n, err := root.Name(plain)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSuffix(strings.TrimSuffix(n.Stored, sealedEnd), shortEnd)
	}
	// Names of 1 to 40 letters end with no, one or two "=".
	for size := 1; size <= 40; size++ {
		plain := strings.Repeat("r", size)
		for _, added := range [][2]string{{"", " (Created by Alice)"}, {"", " (1)"}, {"", "-DESKTOP"}, {"", "_conf"}, {"", "."}, {"", "=="}, {"Copy of ", ""}, {"Copy of ", " (2)"},
			{"", ".sync-conflict-20260101-123456-ABCDEFG"}, {"", " (Kopie des Benutzers \u00fc\u015f)"}} {
			stored := added[0] + stem(plain) + added[1] + ".c9r"
			if o, err := root.Open(stored, nil); err != nil || o != (Opened{plain, added[0] + added[1]}) {
				t.Errorf("%s opens as %+v, %v", stored, o, err)
			}
		}
	}
	long := strings.Repeat("long ", 50)
	n, err := root.Name(long)
	if err != nil {
		t.Fatal(err)
	}
	if o, err := root.Open(stem(long)+" (1).c9s", []byte(n.Long)); err != nil || o != (Opened{long, " (1)"}) {
		t.Errorf("a short one opens as %+v, %v", o, err)
	}
	m, err := root.Name(long + "2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.Open(n.Stored, []byte(m.Long)); !errors.Is(err, ErrDamaged) {
		t.Errorf("with the long name of another one: %v", err)
	}
	if _, err := root.Open(n.Stored, nil); !errors.Is(err, ErrDamaged) {
		t.Errorf("without its long name: %v", err)
	}
	shortened := short // the function, which has another meaning below
	short, err := root.Name("short")
	if err != nil {
		t.Fatal(err)
	}
	for what, one := range map[string][2]string{
		"a readable name":                  {"notes.txt"},
		"an unfinished copy of filebridge": {"fb-01J8Z4K7Q2W9X3Y5V6T8R0PNMA.partial"},
		"the id of the folder":             {BackupFile},
		"a word":                           {"c29tZSB0ZXh0IHRoYXQgaXMgbm8gbmFtZQ==.c9r"},
		"only an ending":                   {".c9r"},
		"another ending":                   {short.Stored + " (1)"},
		"a name of another folder":         {func() string { n, _ := folder.Name("x"); return n.Stored }()},
		"a short name that was not needed": {shortened(short.Stored), short.Stored},
		"no short name although it was":    {n.Long},
		"nothing":                          {""},
		"a very long one":                  {strings.Repeat("A", 1<<20) + ".c9r"},
	} {
		if o, err := root.Open(one[0], []byte(one[1])); !errors.Is(err, ErrName) {
			t.Errorf("%s opens as %+v, %v", what, o, err)
		}
	}
}

func TestFolders(t *testing.T) {
	v, _ := newVaultAt(t, SIVGCM)
	seen := map[string]bool{}
	for _, f := range []Folder{v.Root(), v.NewFolder(), v.NewFolder()} {
		place, err := f.Path()
		if err != nil || len(place) != 2+2+1+30 || seen[place] || strings.Trim(place[2:], "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567/") != "" {
			t.Errorf("its place is %q, %v", place, err)
		}
		seen[place] = true
		if f.ID() == "" {
			continue
		}
		again, err := v.Folder([]byte(f.ID()))
		if err != nil || again != f {
			t.Errorf("%q comes back as %q, %v", f.ID(), again.ID(), err)
		}
	}
	for _, id := range []string{"", "a b", "a\n", "\u00fc", "\x00", strings.Repeat("a", 1001)} {
		if f, err := v.Folder([]byte(id)); !errors.Is(err, ErrDamaged) {
			t.Errorf("%.20q is the folder %q, %v", id, f.ID(), err)
		} else {
			// Whoever goes on with it all the same gets an error each time.
			_, noPath := f.Path()
			_, noBackup := f.Backup()
			_, noName := f.Name("x")
			_, noThing := f.Open("x.c9r", nil)
			for _, err := range []error{noPath, noBackup, noName, noThing} {
				if !errors.Is(err, ErrLocked) {
					t.Errorf("a folder without a vault: %v", err)
				}
			}
		}
	}
	for want, names := range map[Kind][]string{
		File: {NameFile, ContentFile}, Directory: {DirFile, "stranger.txt"}, Link: {LinkFile}, 0: {NameFile}, -1: {}, -2: {DirFile, LinkFile}, -3: {"DIR.C9R"},
	} {
		if kind, err := KindOf(names); kind != max(want, 0) || (err == nil) != (want > 0) || err != nil && !errors.Is(err, ErrDamaged) {
			t.Errorf("%q is %d, %v", names, kind, err)
		}
	}
}

// TestRandomTrees makes trees of random things, looks at them, and changes one byte of something at the server. Whatever that does, no wrong
// content comes, and nothing else of the tree is lost.
func TestRandomTrees(t *testing.T) {
	both(t, func(t *testing.T, cipher string) {
		for seed := range uint64(40) {
			random := rand.New(rand.NewPCG(seed, 5))
			v, s := newVaultAt(t, cipher)
			want := randomTree(random)
			if err := want.write(v, s, v.Root()); err != nil {
				t.Fatal(err)
			}
			got, bad := readTree(v, s, v.Root())
			if diff := want.diff(got); diff != "" || len(bad) > 0 {
				t.Fatalf("seed %d:\n%s\n%v", seed, diff, bad)
			}
			for path, content := range s {
				if len(content) == 0 || strings.HasSuffix(path, "/"+NameFile) && random.IntN(3) > 0 {
					continue
				}
				i := random.IntN(len(content))
				changed := s.clone()
				changed[path] = append([]byte{}, content...)
				changed[path][i] ^= 1 << random.IntN(8)
				got, bad := readTree(v, changed, v.Root())
				if len(bad) == 0 {
					t.Fatalf("seed %d: nobody notices that byte %d of %s was changed", seed, i, path)
				}
				for name, one := range got {
					if want[name] != one {
						t.Fatalf("seed %d: with byte %d of %s changed, %q is another thing", seed, i, path, name)
					}
				}
				// One entry is missing, and if it is a folder, what is in it.
				if missing := len(want) - len(got); missing > 1 && !strings.HasSuffix(path, "/"+DirFile) && !strings.HasSuffix(path, "/"+NameFile) {
					t.Fatalf("seed %d: with byte %d of %s changed, %d things are missing", seed, i, path, missing)
				}
			}
		}
	})
}

func randomTree(random *rand.Rand) tree {
	letters := []rune("ab .-_=()'\"\\:*?<>|\u00fc\u0131\u015f\u4f60\U0001f600\t\n")
	tr, folders := tree{}, []string{""}
	for range 3 + random.IntN(12) {
		name := make([]rune, 1+random.IntN(12))
		if random.IntN(5) == 0 {
			name = make([]rune, 60+random.IntN(90))
		}
		for i := range name {
			name[i] = letters[random.IntN(len(letters))]
		}
		plain := norm.NFC.String(string(name))
		if isName(plain) != nil {
			continue
		}
		path := folders[random.IntN(len(folders))] + plain
		if _, is := tr[path]; is {
			continue
		}
		switch random.IntN(5) {
		case 0, 1:
			tr[path] = thing{kind: Directory}
			folders = append(folders, path+"/")
		case 2:
			tr[path] = thing{Link, "../" + plain}
		default:
			tr[path] = thing{File, string(noise(random.Uint64(), []int{0, 1, 100, partSize, partSize + 1}[random.IntN(5)]))}
		}
	}
	return tr
}

// FuzzName gives the package any names from a server.
func FuzzName(f *testing.F) {
	v := sameVault(f, SIVGCM)
	root := v.Root()
	for _, plain := range []string{"a", "\u00fc", strings.Repeat("long", 60)} {
		n, err := root.Name(plain)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(n.Stored, []byte(n.Long))
		f.Add("Copy of "+strings.Replace(n.Stored, ".", " (1).", 1), []byte(n.Long))
	}
	f.Add("========================.c9r", []byte(nil))
	f.Add(".c9s", []byte(".c9r"))
	f.Fuzz(func(t *testing.T, stored string, long []byte) {
		o, err := root.Open(stored, long)
		if err != nil {
			if !errors.Is(err, ErrName) && !errors.Is(err, ErrDamaged) || o != (Opened{}) {
				t.Fatalf("%+v, %v", o, err)
			}
			return
		}
		n, err := root.Name(o.Name)
		if err != nil {
			t.Fatal(err)
		}
		if o.Added == "" && (n.Stored != stored || IsShort(stored) && n.Long != string(long)) {
			t.Fatalf("%q opens as %q, and that is %q", stored, o.Name, n.Stored)
		}
	})
}

// FuzzPlainName goes the other way: any name that a person can give comes back as it was, or is refused.
func FuzzPlainName(f *testing.F) {
	v := sameVault(f, SIVGCM)
	for _, plain := range []string{"a", "u\u0308", "..", "a/b", strings.Repeat("\u4f60", 80)} {
		f.Add(plain)
	}
	f.Fuzz(func(t *testing.T, plain string) {
		n, err := v.Root().Name(plain)
		if err != nil {
			if !errors.Is(err, ErrName) {
				t.Fatal(err)
			}
			return
		}
		if o, err := v.Root().Open(n.Stored, []byte(n.Long)); err != nil || o != (Opened{Name: norm.NFC.String(plain)}) {
			t.Fatalf("%q comes back as %+v, %v", plain, o, err)
		}
	})
}

// FuzzFolder gives the package any id of a folder.
func FuzzFolder(f *testing.F) {
	v := sameVault(f, SIVGCM)
	f.Add([]byte(newID()))
	f.Add([]byte("\xff"))
	f.Fuzz(func(t *testing.T, id []byte) {
		one, err := v.Folder(id)
		if err != nil {
			if !errors.Is(err, ErrDamaged) {
				t.Fatal(err)
			}
			return
		}
		if place, err := one.Path(); err != nil || len(place) != 35 || one.ID() != string(id) {
			t.Fatalf("%q, %v", place, err)
		}
	})
}

// FuzzKeyFiles gives the package any two key files, with a cost that takes no time.
func FuzzKeyFiles(f *testing.F) {
	k, err := newKeys(bytes.Repeat([]byte{1}, keySize), bytes.Repeat([]byte{2}, keySize))
	if err != nil {
		f.Fatal(err)
	}
	key, err := k.write("secret", noVersion, nil)
	if err != nil {
		f.Fatal(err)
	}
	said, err := writeConfig(usualConfig, k)
	if err != nil {
		f.Fatal(err)
	}
	f.Add(key, said, true)
	f.Add(key, []byte("a.b.c"), true)
	f.Add([]byte(`{"version":7}`), []byte{}, false)
	f.Fuzz(func(t *testing.T, key, said []byte, isThere bool) {
		s := server{KeyFile: append([]byte{}, key...)}
		if isThere {
			s[ConfigFile] = append([]byte{}, said...)
		}
		_, err := Look(t.Context(), s)
		if file, bad := readKeyFile(key); bad == nil && file.Cost*file.Block <= 1<<12 && err == nil {
			_, err = Open(t.Context(), s, "secret")
		}
		if err == nil {
			return
		}
		for _, reason := range []error{ErrPassphrase, ErrOtherKey, ErrDamaged, ErrFormat, ErrKeyElsewhere, ErrNoVault} {
			if errors.Is(err, reason) {
				return
			}
		}
		if !strings.Contains(err.Error(), "too long") {
			t.Fatal(err)
		}
	})
}
