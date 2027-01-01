package lens

import (
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/crypt"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/lib/encoder"
)

const (
	tempName = "fb-abcdefghijklmnopqrstuvwxyz.partial"
	trashed  = ".filebridge-trash/2026-12-28_140322_k3v9qx2m7abc"
)

// settings returns the options of an encrypted folder.
func settings(password string, others ...string) map[string]string {
	hidden, _ := passwords.LoadOrStore(password, obscure.MustObscure(password))
	options := map[string]string{"password": hidden.(string)}
	for i := 0; i < len(others); i += 2 {
		options[others[i]] = others[i+1]
	}
	return options
}

// passwords are always hidden in the same way, and keys has what was made of them, because that takes a second with the race detector.
var passwords, keys, ciphers sync.Map

// allSettings are the ways in which names can be written.
var allSettings = map[string][]string{
	"standard":         nil,
	"base64":           {"filename_encoding", "base64"},
	"long":             {"filename_encoding", "base32768"},
	"readable folders": {"directory_name_encryption", "false"},
	"obfuscated":       {"filename_encryption", "obfuscate"},
	"obfuscated files": {"filename_encryption", "obfuscate", "directory_name_encryption", "false"},
	"readable":         {"filename_encryption", "off"},
	"other ending":     {"filename_encryption", "off", "suffix", ".enc"},
	"no ending":        {"filename_encryption", "off", "suffix", "none"},
	"second password":  {"password2", settings("salt")["password"]},
}

// rcloneOf returns what rclone itself makes of the options.
func rcloneOf(t *testing.T, options map[string]string) *crypt.Cipher {
	t.Helper()
	if known, ok := ciphers.Load(fmt.Sprint(options)); ok {
		return known.(*crypt.Cipher)
	}
	all := maps.Clone(cryptDefaults)
	maps.Copy(all, options)
	cipher, err := crypt.NewCipher(configmap.Simple(all))
	if err != nil {
		t.Fatal(err)
	}
	ciphers.Store(fmt.Sprint(options), cipher)
	return cipher
}

func newKey(t *testing.T, options map[string]string) *Key {
	t.Helper()
	if known, ok := keys.Load(fmt.Sprint(options)); ok {
		return known.(*Key)
	}
	made, err := NewKey(options)
	if err != nil {
		t.Fatal(err)
	}
	keys.Store(fmt.Sprint(options), made)
	return made
}

// withVault adds encrypted folders to those of newTable: one, others that lead into it, and one in another one.
func withVault(t *testing.T, options map[string]string) (*Table, *store.Memory) {
	t.Helper()
	s := store.NewMemory()
	for _, c := range []store.Connection{
		{ID: "nas", Type: "sftp"},
		{ID: "vault", Label: "Vault", Type: "crypt", Options: options, BuildsOn: on("nas:backup/vault")},
		{ID: "whole", Type: "crypt", Options: options, BuildsOn: on("nas:")},
		{ID: "docs", Type: "alias", BuildsOn: on("vault:docs")},
		{ID: "both", Type: "combine", BuildsOn: on("v=vault:docs", "n=nas:backup")},
		{ID: "inner", Type: "crypt", Options: settings("inner"), BuildsOn: on("docs:deep")},
		{ID: "again", Type: "crypt", Options: options, BuildsOn: on("nas:backup/vault")},
	} {
		if err := s.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	table := New(s, func(store.Connection) {})
	table.keys["vault"], table.keys["whole"], table.keys["again"], table.keys["inner"] = newKey(t, options), newKey(t, options), newKey(t, options), newKey(t, settings("inner"))
	for id, k := range table.keys { // as KeyOf does it, without the time that it needs
		of := *k
		of.of, table.keys[id] = id, &of
	}
	return table, s
}

// randomName returns a name of 1 to 40 letters of one of several alphabets, which can also end like a version of rclone.
func randomName(r *rand.Rand) string {
	alphabets := [][]rune{[]rune("abcXYZ019 ._-!()'\"“”"), []rune("ğüşıöçĞÜŞİÖÇ é"), []rune("日本語ファイル名"), []rune("привет Мир"), []rune("😀🎉a"), []rune("e\u0301o\u0308.")}
	letters := alphabets[r.IntN(len(alphabets))]
	for {
		var name strings.Builder
		for range 1 + r.IntN(40) {
			name.WriteRune(letters[r.IntN(len(letters))])
		}
		if r.IntN(5) == 0 {
			name.WriteString("-v2026-01-02-030405-678.txt")
		}
		if r.IntN(20) == 0 {
			name.WriteByte(0xff)
		}
		if CheckPath(name.String()) == nil {
			return name.String()
		}
	}
}

// Every name is written as rclone does it, and comes back as it was, through every way that leads into the folder.
func TestEncryptedNames(t *testing.T) {
	seed := rand.Uint64()
	t.Logf("the seed is %d", seed)
	r := rand.New(rand.NewPCG(seed, 0))
	for what, others := range allSettings {
		options := settings("a password", others...)
		table, _ := withVault(t, options)
		rclone, inner := rcloneOf(t, options), rcloneOf(t, settings("inner"))
		for range 15 {
			parts := make([]string, 1+r.IntN(4))
			for i := range parts {
				parts[i] = randomName(r)
			}
			path := strings.Join(parts, "/")
			for _, kind := range []wire.EntryKind{wire.File, wire.Folder} {
				write := func(c *crypt.Cipher, path string) string {
					if kind == wire.File {
						return c.EncryptFileName(path)
					}
					return c.EncryptDirName(path)
				}
				inDocs := "backup/vault/" + rclone.EncryptDirName("docs") + "/"
				written := strings.TrimPrefix(write(rclone, "docs/"+path), rclone.EncryptDirName("docs")+"/")
				for from, want := range map[string]string{
					"vault:":  "backup/vault/" + write(rclone, path),
					"whole:":  write(rclone, path),
					"docs:":   inDocs + written,
					"both:v/": inDocs + written,
					"inner:":  "backup/vault/" + write(rclone, "docs/deep/"+write(inner, path)),
				} {
					p := table.must(t, from+path, kind)
					if p.Location != (wire.Location{Connection: "nas", Path: want}) || !p.IsSealed() || deep(p.Path)-deep(p.Base) != len(parts) {
						t.Fatalf("%s, %s%q: got %q in %q, want %q", what, from, path, p.Path, p.Base, want)
					}
					forms, err := table.Forms(t.Context(), at(from+path))
					if isSame := func(f Place) bool { return f.Location == p.Location }; err != nil || !slices.ContainsFunc(forms, isSame) || !slices.Equal(table.Covers(at(from+path), kind), []wire.Location{p.Location}) {
						t.Fatalf("%s, %s%q: it has %d forms, %v, and covers %s", what, from, path, len(forms), err, text(table.Covers(at(from+path), kind)...))
					}
					if seen := table.SeenAt(p.Location, kind); !slices.Contains(seen, at(from+path)) {
						t.Fatalf("%s, %q is not seen at %s%q, but at %s", what, want, from, path, text(seen...))
					}
					if seen := table.SeenAt(at(from+path), ""); !slices.Contains(seen, p.Location) {
						t.Fatalf("%s, %s%q is not seen at %q, but at %s", what, from, path, want, text(seen...))
					}
					// Once as the thing itself, and once in the list of its folder.
					above := table.must(t, strings.TrimSuffix((from + path)[:len(from+path)-len(parts[len(parts)-1])], "/"), wire.Folder)
					for _, p := range []Place{p, above} {
						e := p.Entry(WithPath(wire.Entry{Name: lastOf(want), Kind: kind}, want))
						if e.Name != lastOf(path) || e.Path != at(from+path).Path || e.Kind != kind {
							t.Fatalf("%s, %s%q comes back as %+v", what, from, path, e)
						}
					}
				}
			}
		}
	}
}

// These forms never change, because the database has the plain names, and files are at the places that belong to them. If a new version of
// rclone writes a name in another way, it must not come in.
func TestNamesStay(t *testing.T) {
	names := []string{"letter.txt", "Bütçe 2026.xlsx", "写真", "x-v2026-01-02-030405-678.txt"}
	for what, want := range map[string]string{
		"standard":        "tlsudkr75iljj3aqtkle70am2k|pgmsv0bf10l3b533088j4378eq72gqg56par9guhg8uestm2g30g|mnigl25qskmuhk5j8pa2s9vl8c|3m7p6cah2pem7s0p09c08hm2c4-v2026-01-02-030405-678|v4e7fnb4dtugfh4j7sddgabj0r4mf5amn6042qo7b4n5ridmhtm0",
		"base64":          "7Xnm02csqzmNWu0q44FWFQ|zC3PgW8IKjWUYwIRMgzodo4oagU2VbTD0YI87nbCgME|teUKiLrlLejQs0ZULif1Qw|HY-TMVEWXWPwGQJYBEbCYQ-v2026-01-02-030405-678|-Rx33WRvfQfEkz8a2ClzBslnlVa5gEFrB1kuXcm2j2w",
		"long":            "\u9d1c\ua054\u9345\u7113\u72ca\u9214\u7c27\u1136\u28ff|\u8c76\u9a40\u5441\u1423\u5303\u2aa8\u48a4\u2ca8\u61a7\u281a\u6706\u8bbb\u4c5e\u6c68\ua07c\u9d22\u66c0\u029f|\u8152\u6902\u3d9c\u793e\u6ce5\u7379\u4ebc\u4e55\u483f|\u3507\u8b2c\u5082\u8c36\u45c0\u8a69\u5668\u6d22\u575f-v2026-01-02-030405-678|\ua32e\u4437\u52ed\u9e30\u6484\u735c\u5c10\u4fd3\u14e4\u8045\u5137\u3e44\u2958\u43a4\u831b\u7016\u6e16\u025f",
		"obfuscated":      "30.slAAly.AEA|229.H\u00acz\u00f7k 0804.DryD|184.\u510f\u7795|6.F-v2026-01-02-030405-678.BFB|187.L-J4248-23-24-252627-890.HLH",
		"readable":        "letter.txt.bin|Bütçe 2026.xlsx.bin|写真.bin|x-v2026-01-02-030405-678.txt.bin|x-v2026-01-02-030405-678.txt",
		"second password": "oh3ltmo6b4qunrd2jsl4d4bepg|7e4e2n85h85usnp4t24r7kmsk1nuq4ekl2n38gjv5enruhbesj60|lfvf6okau5fjfrl8or3gglk5nc|doe02q9fq5te22nenqvvu3ua1k-v2026-01-02-030405-678|3vvjsionpjsm6bdm3f901o56pbrkg9enhjq608pcril3l71s1080",
	} {
		k := newKey(t, settings("a password", allSettings[what]...))
		var got []string
		for _, name := range names {
			got = append(got, k.written(name, wire.File))
		}
		got = append(got, k.written(names[3], wire.Folder))
		if text := strings.Join(got, "|"); text != want {
			t.Errorf("%q: %+q,", what, text)
		}
	}
}

// What belongs to the engine has the same names at every server, so the trash of an encrypted folder is the one of the server.
func TestOwnNames(t *testing.T) {
	for what, others := range allSettings {
		table, _ := withVault(t, settings("a password", others...))
		k := newKey(t, settings("a password", others...))
		for path, want := range map[string]string{
			"a/" + trashed:          k.name("", "a", wire.Folder) + "/" + trashed,
			trashed + "/b":          trashed + "/" + k.name("", "b", wire.Folder),
			"filebridge-trash":      "filebridge-trash",
			".Filebridge-Trash/x_1": ".Filebridge-Trash/x_1",
			// This one is for a trash into which only its owner can write, and it has the deleted things directly in it.
			".filebridge-trash-2026-12-28_140322_abc/b": ".filebridge-trash-2026-12-28_140322_abc/" + k.name("", "b", wire.Folder),
			"filebridge-trash-of-mine/b/c":              "filebridge-trash-of-mine/" + k.name("", "b", wire.Folder) + "/" + k.name("", "c", wire.Folder),
			tempName:                                    tempName,
			"a/." + tempName:                            k.name("", "a", wire.Folder) + "/." + tempName,
		} {
			p := table.must(t, "vault:"+path, wire.Folder)
			if p.Path != "backup/vault/"+want {
				t.Errorf("%s: the folder %q is at %q", what, path, p.Path)
			}
			if e := p.Entry(wire.Entry{Path: p.Path, Name: lastOf(p.Path), Kind: wire.Folder}); e.Path != path || e.Kind != wire.Folder {
				t.Errorf("%s: %q comes back as %+v", what, path, e)
			}
		}
		if p := table.must(t, "vault:"+tempName, wire.File); p.Path != "backup/vault/"+tempName {
			t.Errorf("%s: the unfinished copy is at %q", what, p.Path)
		}
		// A file with the name of a trash belongs to the user.
		if p := table.must(t, "vault:.filebridge-trash", wire.File); p.Path == "backup/vault/.filebridge-trash" && what != "no ending" {
			t.Errorf("%s: the file is at %q", what, p.Path)
		}
	}
}

// What is not written with the key is shown as it is, and what nobody can use is left out.
func TestForeign(t *testing.T) {
	options := settings("a password")
	table, _ := withVault(t, options)
	ours, others := rcloneOf(t, options), rcloneOf(t, settings("another one"))
	var wrong string // one of another password that does not open here, as nearly all
	for i := 0; wrong == ""; i++ {
		if name := others.EncryptFileName(fmt.Sprint(i)); func() bool { _, err := ours.DecryptFileName(name); return err != nil }() {
			wrong = name
		}
	}
	size, odd, tag := int64(100), int64(33), int64(48)
	p := table.must(t, "vault:docs", wire.Folder)
	in := func(name string, kind wire.EntryKind, size *int64) wire.Entry {
		return WithPath(wire.Entry{Name: name, Kind: kind, Size: size, Mode: 0o600}, p.Path+"/"+name)
	}
	legacy := ours.EncryptDirName("old") + "-v2026-01-02-030405-678"
	below := wire.Listing{Complete: true, Dead: []string{ours.EncryptFileName("dead"), "socket"}, Entries: []wire.Entry{
		in(ours.EncryptFileName("z.txt"), wire.File, &size),
		in(ours.EncryptFileName("damaged"), wire.File, &odd),
		in(ours.EncryptFileName("cut"), wire.File, &tag),
		in(ours.EncryptDirName("a"), wire.Folder, nil),
		in(ours.EncryptFileName("link"), wire.Link, nil),
		in(".DS_Store", wire.File, &size),
		in(wrong, wire.File, &size),
		in("plain", wire.Folder, nil),
		in("pipe", wire.Special, nil),
		in(tempName, wire.File, &size),
		in(legacy, wire.Folder, nil),
		in(strings.ToUpper(ours.EncryptFileName("z.txt")), wire.File, &size),
		in(".filebridge-trash", wire.Folder, nil),
	}}
	got := p.List(below)
	var texts []string
	for _, e := range got.Entries {
		text := string(e.Kind) + " " + e.Path
		if e.Size != nil {
			text += fmt.Sprint(" ", *e.Size)
		}
		texts = append(texts, text)
		if e.Path != "docs/"+e.Name || e.Mode != 0o600 {
			t.Errorf("got %+v", e)
		}
	}
	want := []string{
		"foreign docs/.DS_Store 100", "folder docs/.filebridge-trash", "folder docs/a", "file docs/cut", "file docs/damaged", "link docs/link", "file docs/z.txt 52",
		"foreign docs/" + tempName + " 100", "foreign docs/pipe", "foreign docs/plain", "foreign docs/" + legacy, "foreign docs/" + wrong + " 100",
		"foreign docs/" + strings.ToUpper(ours.EncryptFileName("z.txt")) + " 100",
	}
	slices.Sort(texts)
	slices.Sort(want)
	if !slices.Equal(texts, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(texts, "\n"), strings.Join(want, "\n"))
	}
	if !slices.IsSortedFunc(got.Entries, func(a, b wire.Entry) int { return strings.Compare(a.Name, b.Name) }) {
		t.Errorf("the list has no order: %v", texts)
	}
	if !got.Complete || !slices.Equal(got.Dead, []string{"dead", "socket"}) || got.Lost != "" || below.Dead[0] == "dead" {
		t.Errorf("got %+v", got)
	}
	for _, name := range []string{"..", ".", "a\x00b", "．．"} {
		l := p.List(wire.Listing{Complete: true, Dead: []string{}, Entries: []wire.Entry{in(ours.EncryptFileName(name), wire.File, &size), in(ours.EncryptFileName("a"), wire.File, &size)}})
		if len(l.Entries) != 1 || l.Complete || l.Lost == "" || len(l.Warnings) != 1 || l.Dead != nil {
			t.Errorf("with %q the list is %+v", name, l)
		}
	}
	// Of the thing itself, everybody knows the name.
	temporary := table.must(t, "vault:docs/"+tempName, wire.File)
	if e := temporary.Entry(wire.Entry{Name: tempName, Path: temporary.Path, Kind: wire.File, Size: &size}); e.Kind != wire.File || *e.Size != 52 || e.Path != "docs/"+tempName {
		t.Errorf("got %+v", e)
	}
	// If the name can be read, a thing has the name that the server shows, as without a lens.
	table, _ = withVault(t, settings("a password", "filename_encryption", "off"))
	one := table.must(t, "vault:Docs/LETTER", wire.File)
	if e := one.Entry(wire.Entry{Name: "letter.bin", Path: "backup/vault/Docs/letter.bin", Kind: wire.File}); e.Name != "letter" || e.Path != "Docs/letter" {
		t.Errorf("got %+v", e)
	}
}

func TestTwoForms(t *testing.T) {
	for what, want := range map[string][3]string{ // the forms of a usual name, of one with a version, and of a trash
		"standard":         {"1", "2", "2"},
		"readable folders": {"2", "2", "2"},
		"obfuscated":       {"1", "2", "2"},
		"readable":         {"2", "2", "2"},
		"no ending":        {"1", "1", "1"},
	} {
		table, _ := withVault(t, settings("a password", allSettings[what]...))
		for i, name := range []string{"report", "report-v2026-01-02-030405-678", ".filebridge-trash"} {
			for _, from := range []string{"vault:a/", "both:v/", "docs:"} {
				forms, err := table.Forms(t.Context(), at(from+name))
				if err != nil || fmt.Sprint(len(forms)) != want[i] {
					t.Errorf("%s: %s%s has %d forms, %v; want %s", what, from, name, len(forms), err, want[i])
				}
				covers := table.Covers(at(from+name), "")
				if len(covers) != len(forms) {
					t.Errorf("%s: %s%s covers %s", what, from, name, text(covers...))
				}
			}
		}
		for from, plain := range map[string]string{"vault:": "", "docs:": "docs", "both:v": "docs"} { // the folder of a reference is no file
			forms, err := table.Forms(t.Context(), at(from))
			if want := below("backup/vault", table.keys["vault"].WrittenFolder(plain)); err != nil || len(forms) != 1 || forms[0].Path != want {
				t.Errorf("%s: %s has %+v, %v", what, from, forms, err)
			}
		}
	}
	table, _ := withVault(t, settings("a password"))
	for _, path := range []string{"../x", "a/．．/x", "/a", "a\x00"} {
		if _, err := table.Below(t.Context(), at("vault:"+path), wire.File); wire.CodeOf(err) != wire.CodeBadRequest {
			t.Errorf("%q: got %v", path, err)
		}
	}
}

func TestMeetWithKeys(t *testing.T) {
	table, s := withVault(t, settings("a password"))
	docs := table.must(t, "docs:", wire.Folder).Path
	for _, test := range []struct{ thing, folder, one, other string }{
		{"vault:a", "vault:b", "vault:a", "vault:b"},
		{"docs:a", "vault:b", "vault:docs/a", "vault:b"},
		{"both:v/a", "docs:", "both:v/a", "both:v"},
		{"nas:a", "vault:", "", ""}, // a plain file never gets into an encrypted folder by a rename
		{"vault:a", "nas:", "", ""},
		{"vault:a", "both:n", "", ""},
		{"inner:a", "vault:", "", ""},
		{"vault:a", "again:", "", ""}, // the same password, but nobody has compared it
	} {
		one, other, ok := table.Meet(at(test.thing), at(test.folder))
		if test.thing == "both:v/a" && ok {
			from, to := table.must(t, text(one), wire.File), table.must(t, text(other), wire.Folder)
			if !strings.HasPrefix(from.Path, docs+"/") || to.Path != docs || !from.IsWith(to) {
				t.Errorf("%s and %s meet at %s", test.thing, test.folder, text(one, other))
			}
			continue
		}
		if ok != (test.one != "") || ok && (one != at(test.one) || other != at(test.other)) {
			t.Errorf("%s and %s: got %s, %v", test.thing, test.folder, text(one, other), ok)
		}
	}
	for _, places := range [][2]string{{"vault:a", "docs:a"}, {"vault:a", "both:v/a"}} {
		if !table.must(t, places[0], wire.File).IsWith(table.must(t, places[1], wire.File)) {
			t.Errorf("%s has not the keys of %s", places[0], places[1])
		}
	}
	for _, places := range [][2]string{{"vault:a", "nas:a"}, {"vault:a", "inner:a"}, {"vault:a", "again:a"}} {
		if table.must(t, places[0], wire.File).IsWith(table.must(t, places[1], wire.File)) {
			t.Errorf("%s has the keys of %s", places[0], places[1])
		}
	}
	// The key is made anew after every change of the connection, also of its name, and that can come in the middle of a move.
	before := table.must(t, "inner:a", wire.File)
	table.Forget("vault")
	if !before.IsWith(table.must(t, "inner:b", wire.File)) {
		t.Error("the same passwords count as two")
	}
	if err := s.Edit("vault", nil, func(c *store.Connection) error { c.Options = settings("another one"); return nil }); err != nil {
		t.Fatal(err)
	}
	if before.IsWith(table.must(t, "inner:a", wire.File)) {
		t.Error("two passwords count as one")
	}
	if past, err := table.Past(at("nas:backup/vault/a"), wire.File, time.Time{}); err != nil || past == "" {
		t.Errorf("past %q, %v", past, err)
	}
	if past, err := table.Past(at("vault:docs/deep/a"), wire.File, time.Time{}); err != nil || past != "inner" {
		t.Errorf("past %q, %v", past, err)
	}
}

// The longest name is the one that a disk takes, whatever it is made of.
func TestLongest(t *testing.T) {
	for what, want := range map[string]int{"standard": 143, "base64": 175, "long": 143, "readable": 251, "no ending": 255, "obfuscated": 251, "readable folders": 143} {
		table, _ := withVault(t, settings("a password", allSettings[what]...))
		isHidden, longest := table.must(t, "vault:", wire.Folder).Names()
		if longest != want || isHidden != slices.Contains([]string{"standard", "base64", "long", "obfuscated"}, what) {
			t.Errorf("%s: %d, %v; want %d", what, longest, isHidden, want)
		}
		if at := table.must(t, "vault:"+strings.Repeat("a", longest), wire.File); len(lastOf(at.Path)) > 255 {
			t.Errorf("%s: a name of %d letters has %d", what, longest, len(lastOf(at.Path)))
		}
		if at := table.must(t, "vault:"+strings.Repeat("a", longest+1), wire.File); len(lastOf(at.Path)) <= 255 && what != "long" {
			t.Errorf("%s: a name of %d letters has only %d", what, longest+1, len(lastOf(at.Path)))
		}
	}
	table, _ := withVault(t, settings("a password"))
	if _, longest := table.must(t, "inner:", wire.Folder).Names(); longest != 79 {
		t.Errorf("in a folder in another one, it is %d", longest)
	}
	if isHidden, longest := table.must(t, "nas:", wire.Folder).Names(); isHidden || longest != 0 {
		t.Errorf("without a key, it is %d, %v", longest, isHidden)
	}
}

func TestKeys(t *testing.T) {
	_, s := withVault(t, settings("a password"))
	learned := 0
	table := New(s, func(c store.Connection) {
		if learned++; c.Options["password"] == "" {
			t.Errorf("learned %+v", c)
		}
	})
	key := func() *Key { return table.must(t, "vault:a", wire.File).keys[0] }
	first := key()
	if key() != first || learned != 1 {
		t.Errorf("another key, or learned %d times", learned)
	}
	if err := s.Edit("vault", nil, func(c *store.Connection) error { c.Options = settings("another one"); return nil }); err != nil {
		t.Fatal(err)
	}
	second := key() // also before anybody has called Forget
	if second == first || learned != 2 {
		t.Errorf("the same key, or learned %d times", learned)
	}
	table.Forget("vault")
	if key() == second {
		t.Error("the key was not forgotten")
	}
	for what, options := range map[string]map[string]string{
		"no password": {}, "an empty one": settings(""), "a damaged one": {"password": "?"},
		"other names": settings("a", "filename_encryption", "strong"), "an encoding": settings("a", "filename_encoding", "base1"), "no switch": settings("a", "directory_name_encryption", "x"),
	} {
		if _, err := NewKey(options); wire.CodeOf(err) != wire.CodeOptionInvalid || err == nil {
			t.Errorf("%s: got %v", what, err)
		}
	}
}

func TestTextsWithKeys(t *testing.T) {
	table, s := withVault(t, settings("a password"))
	if err := s.Add(store.Connection{ID: "side", Type: "alias", BuildsOn: on("both:")}); err != nil {
		t.Fatal(err)
	}
	k := newKey(t, settings("a password"))
	in := func(path string) string { return k.written(path, wire.File) }
	for _, test := range []struct{ place, text, want string }{
		{"vault:docs/a b", `"backup/vault/` + in("docs/a b") + `" does not exist`, `"docs/a b" does not exist`},
		{"vault:docs", `cannot read backup/vault/` + in("docs/a b/c d.txt") + `: denied`, `cannot read docs/a b/c d.txt: denied`},
		{"vault:docs", `cannot read backup/vault/` + in("docs") + `: denied`, `cannot read docs: denied`},
		{"vault:", `“backup/vault/` + in("docs/x") + `” and “backup/vault/` + in("y") + `”`, `“docs/x” and “y”`},
		{"vault:", `"backup/vault/.DS_Store" is left out`, `".DS_Store" is left out`},
		{"vault:", `"backup/vault" does not exist`, `"backup/vault" does not exist`},
		{"vault:docs", `backup/vault/` + in("docs") + `/.filebridge-trash/2026-12-28_140322_abc/` + in(`say "no"`), `docs/.filebridge-trash/2026-12-28_140322_abc/say "no"`},
		{"vault:docs", fmt.Sprintf("%q", "backup/vault/"+in(`say "no"/x`)), `"say \"no\"/x"`},
		{"vault:docs", `their paths, such as "` + in("twin") + `", lead to one`, `their paths, such as "twin", lead to one`},
		{"vault:docs", `"denied" and "0123456789abcdef0123456789"`, `"denied" and "0123456789abcdef0123456789"`},
		{"whole:docs/x", `cannot open ` + in("docs/x") + `, or ` + in("docs/y") + `.`, `cannot open docs/x, or docs/y.`},
		{"docs:x", `"backup/vault/` + in("docs/x") + `"`, `"x"`},
		{"docs:x", `"backup/vault/` + in("docs/z/y") + `"`, `"z/y"`},
		{"both:v/x", `"backup/vault/` + in("docs/z/y") + `" and "backup/vault/` + in("docs") + `"`, `"v/z/y" and "v"`},
		// The folder of a reference is gone, or one above it.
		{"docs:x", `"backup/vault/` + in("docs") + `" does not exist`, `"backup/vault/docs" does not exist`},
		{"inner:x", `"backup/vault/` + in("docs") + `" does not exist`, `"backup/vault/docs" does not exist`},
		{"inner:x", `cannot read backup/vault/` + in("docs/deep") + `: denied`, `cannot read backup/vault/docs/deep: denied`},
		{"side:v/x", `"backup/vault/` + in("docs") + `" and "backup/vault"`, `"v" and "backup/vault"`},
	} {
		if got := table.must(t, test.place, wire.File).Text(test.text); got != test.want {
			t.Errorf("%s: got\n%s\nwant\n%s", test.place, got, test.want)
		}
	}
	// A second place of the call can know a path that somebody has asked for.
	twins := fmt.Sprintf("%q and %q", "backup/vault/"+in("docs/z"), "backup/vault/"+in("docs/deep"))
	if got := textOf(twins, table.must(t, "inner:x", wire.File), table.must(t, "vault:y", wire.File)); got != `"docs/z" and "docs/deep"` {
		t.Errorf("with a second place: got %s", got)
	}
	if got := textOf(twins, table.must(t, "docs:x", wire.File), table.must(t, "inner:x", wire.File)); got != `"z" and "deep"` {
		t.Errorf("with a second reference: got %s", got)
	}
	// The errors of a disk have the whole path.
	for _, c := range []store.Connection{
		{ID: "here", Type: "crypt", Options: settings("a password"), BuildsOn: on(`local:home/a"b/vault`)},
		{ID: "disk", Type: "local", Root: "/"},
		{ID: "on disk", Type: "crypt", Options: settings("a password"), BuildsOn: on(`disk:home/a"b/vault`)},
		{ID: "mine", Type: "local", Root: `/home/a"b`},
		{ID: "on mine", Type: "crypt", Options: settings("a password"), BuildsOn: on("mine:vault")},
		{ID: "all of it", Type: "local", Root: `/home/a"b/vault`},
		{ID: "on all", Type: "crypt", Options: settings("a password"), BuildsOn: on("all of it:")},
	} {
		if err := table.store.Add(c); err != nil {
			t.Fatal(err)
		}
		table.keys[c.ID] = new(*k)
	}
	for text, want := range map[string]string{
		fmt.Sprintf("%q does not exist", `/home/a"b/vault/`+in("taxes/2025")):              `"taxes/2025" does not exist`,
		`mkdir /home/a"b/vault/` + in("taxes/2026/x") + `: permission denied`:              `mkdir taxes/2026/x: permission denied`,
		fmt.Sprintf("%q is a file, and %q too", `/home/a"b/vault/`+in("taxes"), "/home/a"): `"taxes" is a file, and "/home/a" too`,
		fmt.Sprintf("%q does not exist", `/home/a"b/vault`):                                fmt.Sprintf("%q does not exist", `/home/a"b/vault`),
	} {
		for _, connection := range []string{"here", "on disk", "on mine", "on all"} {
			if got := table.must(t, connection+":taxes", wire.Folder).Text(text); got != want {
				t.Errorf("on this computer, %s: got\n%s\nwant\n%s", connection, got, want)
			}
		}
	}
	if err := table.store.Add(store.Connection{ID: "taxes", Type: "alias", BuildsOn: on("on mine:taxes/2026")}); err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]string{
		fmt.Sprintf("%q does not exist", `/home/a"b/vault/`+in("taxes")):           `"vault/taxes" does not exist`,
		`open /home/a"b/vault/` + in("taxes/2026") + `: no such file or directory`: `open vault/taxes/2026: no such file or directory`,
	} {
		if got := table.must(t, "taxes:x", wire.Folder).Text(text); got != want {
			t.Errorf("the folder of a reference on this computer: got\n%s\nwant\n%s", got, want)
		}
	}
	for connection, path := range map[string]string{"here": `home/a"b/vault/`, "on disk": `home/a"b/vault/`, "on mine": "vault/", "on all": ""} { // those of the engine have what is in the connection
		if got := table.must(t, connection+":taxes", wire.Folder).Text(fmt.Sprintf("%q is a file", path+in("taxes"))); got != `"taxes" is a file` {
			t.Errorf("in the connection, %s: got %s", connection, got)
		}
	}
	table, _ = withVault(t, settings("a password", "filename_encryption", "off"))
	for _, test := range []struct{ place, text, want string }{
		{"vault:docs/report", `"backup/vault/docs/report.bin" does not exist`, `"docs/report" does not exist`},
		{"vault:docs", `cannot read backup/vault/docs/My report.bin: denied`, `cannot read docs/My report: denied`},
		{"vault:docs", `cannot read backup/vault/docs: denied`, `cannot read docs: denied`},
		{"vault:docs", `"backup/vault/docs/a\"b.bin"`, `"docs/a\"b"`},
	} {
		if got := table.must(t, test.place, wire.File).Text(test.text); got != test.want {
			t.Errorf("readable, %s: got\n%s\nwant\n%s", test.place, got, test.want)
		}
	}
}

// With another password, hardly any name opens to a text, and what is no encrypted name does not look like one.
func TestNamesAsProof(t *testing.T) {
	for _, what := range []string{"standard", "base64", "long", "readable folders", "second password"} {
		k, wrong := newKey(t, settings("a password", allSettings[what]...)), newKey(t, settings("another one", allSettings[what]...))
		for i := range 2000 {
			name := k.name("", fmt.Sprint("holiday ", i, ".jpg"), wire.File)
			if plain, ok := k.Opens("", name, wire.File); !ok || !k.Proves(plain) || !LooksWritten(name) {
				t.Fatalf("%s: %q opens to %q, %v", what, name, plain, ok)
			}
			if plain, ok := wrong.Opens("", name, wire.File); ok && wrong.Proves(plain) {
				t.Errorf("%s: %q opens to %q with another password", what, name, plain)
			}
		}
	}
	for _, what := range []string{"obfuscated", "readable"} {
		if newKey(t, settings("a password", allSettings[what]...)).Proves("letter.txt") {
			t.Errorf("%s: a name is a proof", what)
		}
	}
	for _, name := range []string{
		"", "letter.txt", ".DS_Store", "photos", "IMG_20260102_030405.jpg", "写真", "d41d8cd98f00b204e9800998ecf8427e", strings.Repeat("0123456789abcdef", 4),
		"01hzx3v8k2m4n6p8q0r2s4t6w8", "550e8400-e29b-41d4-a716-446655440000", "Conference-Photos-2026", "Rechnungen_2025_Steuer", "VacationPhotos20260714",
	} {
		if LooksWritten(name) {
			t.Errorf("%q looks encrypted", name)
		}
	}
}

func TestWith(t *testing.T) {
	first := newKey(t, settings("a password"))
	for _, others := range allSettings {
		if len(others) == 2 && others[0] == "password2" {
			continue
		}
		options := settings("a password", others...)
		k, err := first.With(options)
		if err != nil {
			t.Fatal(err)
		}
		want := newKey(t, options)
		if k.content != want.content || k.written("a/b.txt", wire.File) != want.written("a/b.txt", wire.File) {
			t.Errorf("with %q, the key is another one", others)
		}
	}
	for option, want := range map[string]bool{"suffix=.bin": false, "suffix=.enc": true, "suffix=": false, "no_data_encryption=true": true, "no_data_encryption=false": false, "password=x": false, "strict_names=true": false} {
		name, value, _ := strings.Cut(option, "=")
		if Matters(name, value) != want {
			t.Errorf("%s: %v", option, !want)
		}
	}
}

// Servers say about a long name only that there is something wrong, and about a path that nobody has asked for.
func TestTooLong(t *testing.T) {
	table, _ := withVault(t, settings("a password"))
	const unseen = "cannot tell whether it exists"
	for _, test := range []struct {
		place, says, want string
	}{
		{"vault:" + strings.Repeat("a", 144), unseen, "Up to 143 letters fit"},
		{"vault:" + strings.Repeat("a", 143), unseen, ""},
		{"vault:" + strings.Repeat("a", 144), "response error: The object name is invalid.", "Up to 143 letters fit"},
		{"vault:" + strings.Repeat("a", 143), "response error: The object name is invalid.", ""},
		{"vault:" + strings.Repeat("a", 144), "sftp: \"Bad message\" (SSH_FX_BAD_MESSAGE)", "encrypted it has 256 bytes, and this server takes fewer. Up to 143 letters fit"},
		{"vault:" + strings.Repeat("a", 100), "550 File name too long", "encrypted it has 180 bytes, and this server takes fewer. Give it a shorter name."},
		{"inner:" + strings.Repeat("a", 80), "the path is too long", "Up to 79 letters fit"},
		{"vault:short", "sftp: \"Bad message\" (SSH_FX_BAD_MESSAGE)", ""},
		{"vault:" + strings.Repeat("a", 144), "permission denied", ""},
		{"nas:" + strings.Repeat("a", 256), "the name is too long", ""},
	} {
		p := table.must(t, test.place, wire.File)
		was := wire.Errorf(wire.CodeRemoteError, "%s", test.says)
		if test.says == unseen {
			was = wire.Errorf(wire.CodeRemoteError, "%w", wire.Unseen(unseen))
		}
		got := p.Error(fmt.Errorf("around: %w", was))
		if isLong := errors.Is(got, syscall.ENAMETOOLONG); isLong != (test.want != "") {
			t.Errorf("%.20s: programs hear that the name is too long: %t", test.place, isLong)
		}
		if test.want == "" {
			if wire.CodeOf(got) != wire.CodeRemoteError {
				t.Errorf("%.20s: got %v", test.place, got)
			}
			continue
		}
		e, _ := errors.AsType[*wire.Error](got)
		if e == nil || e.Code != wire.CodeBadRequest || !strings.Contains(e.Message, test.want) || strings.Contains(e.Message, test.says) || !errors.Is(got, was) {
			t.Errorf("%.20s: got %v", test.place, got)
		}
	}

	// A copy comes out of the folder, and the target has refused the name for another reason.
	from, to := table.must(t, "vault:"+strings.Repeat("a", 100), wire.File), table.must(t, "nas:"+strings.Repeat("a", 100), wire.File)
	from.IsThere = true
	if was := wire.Errorf(wire.CodeRemoteError, "sftp: \"Bad message\" (SSH_FX_BAD_MESSAGE)"); to.Error(was, from) != error(was) {
		t.Errorf("a copy out of the folder: %v", to.Error(was, from))
	}

	// Names can have the words in them for which this looks, also as a part of each other. In an error of a disk, those of its root come before them.
	long := strings.Repeat("a", 143)
	for _, encryption := range []string{"standard", "off"} {
		table, memory := withVault(t, settings("a password", "filename_encryption", encryption))
		table.RootOf = func(c store.Connection) (string, error) { return c.Root, nil }
		if err := errors.Join(memory.Add(store.Connection{ID: "disk", Type: "local", Root: "/mnt/That was too long"}),
			memory.Add(store.Connection{ID: "here", Type: "crypt", Options: settings("a password", "filename_encryption", encryption), BuildsOn: on("disk:vault")})); err != nil {
			t.Fatal(err)
		}
		for _, place := range []string{
			"vault:That was too long " + long, "vault:is too long/Bad message/“The meeting that was TOO LONG” " + long, "vault:docs/" + long,
			"vault:Meeting that was too long/Meeting that was too long " + long, "vault:That was/That was too long " + long,
			"vault:too long/" + long, "vault:File name too long/" + long, "vault:Bad message/" + long, "here:docs/" + long, "here:too long/That was too long " + long,
		} {
			p := table.must(t, place, wire.File)
			if _, damaged := p.Plain(33); damaged == nil || p.Error(damaged) != damaged {
				t.Errorf("%s: %.40s: a damaged file: %v", encryption, place, p.Error(damaged))
			}
			whole, folder := p.disk+p.Path, p.disk+above(p.Path)
			for _, says := range []string{fmt.Sprintf("the server refused to read %q", p.Path), fmt.Sprintf("the server refused to read %q", folder), "open " + whole + ": permission denied",
				"550 " + lastOf(p.Path) + ": Permission denied"} {
				if got := p.Error(wire.Errorf(wire.CodeRemoteDenied, "%s", says)); wire.CodeOf(got) != wire.CodeRemoteDenied {
					t.Errorf("%s: %.40s: %s: %v", encryption, place, says, got)
				}
			}
			for _, says := range []string{"550 File name too long", "open: File name too long", "sftp: \"Bad message\" (SSH_FX_BAD_MESSAGE)", fmt.Sprintf("cannot write %q: File name too long", p.Path),
				"open " + whole + ": file name too long"} {
				if got := p.Error(wire.Errorf(wire.CodeRemoteError, "%s", says)); wire.CodeOf(got) != wire.CodeBadRequest || !errors.Is(got, syscall.ENAMETOOLONG) {
					t.Errorf("%s: %.40s: %s: %v", encryption, place, says, got)
				}
			}
		}
	}

	// An FTP server that shows nothing at a name says nothing if a disk can have it, such as one that counts characters. With readable names
	// only that of a file gets an ending. Nobody can say of a name which of both it is for, so it has to fit for a file too, unless somebody
	// makes a folder.
	for _, test := range []struct {
		name, option, value string
		want, wantOfFolder  wire.Code
	}{
		{strings.Repeat("a", 200), "filename_encoding", "base32768", wire.CodeRemoteError, wire.CodeRemoteError},
		{strings.Repeat("a", 253), "filename_encryption", "off", wire.CodeBadRequest, wire.CodeRemoteError},
	} {
		table, _ := withVault(t, settings("a password", test.option, test.value))
		forms, err := table.Forms(t.Context(), at("vault:"+test.name))
		if err != nil || len(lastOf(forms[0].Path)) <= 255 {
			t.Fatalf("%s: %+v, %v", test.value, forms, err)
		}
		says := wire.Errorf(wire.CodeRemoteError, "%w", wire.Unseen(unseen))
		if got := forms[0].Error(says, forms...); wire.CodeOf(got) != test.want {
			t.Errorf("%s: got %v", test.value, got)
		}
		folder := forms[len(forms)-1]
		if got := folder.Error(says, folder); wire.CodeOf(got) != test.wantOfFolder {
			t.Errorf("%s, a folder: got %v", test.value, got)
		}
	}
}

// Of the two places that a name can have, one can have something of another name, or of somebody else.
func TestFindWithReadableNames(t *testing.T) {
	table, _ := withVault(t, settings("a password", "filename_encryption", "off"))
	server := map[string]wire.EntryKind{
		"report.bin": wire.File, "photos": wire.Folder, "plain.txt": wire.File, "both.bin": wire.File, "both": wire.Folder, "old.bin": wire.Folder,
		"link.bin": wire.Link, "way": wire.Link, tempName: wire.File, ".filebridge-trash": wire.Folder, "Ürün.bin": wire.File, "photos/in.bin": wire.File,
	}
	look := func(p Place) (wire.Entry, error) {
		path := strings.TrimPrefix(p.Path, "backup/vault/")
		for _, name := range []string{path, strings.Replace(path, "ürün", "Ürün", 1)} { // it takes some names for the same
			if kind, isThere := server[name]; isThere {
				return WithPath(wire.Entry{Name: lastOf(name), Kind: kind}, "backup/vault/"+name), nil
			}
		}
		return wire.Entry{}, wire.Errorf(wire.CodePathNotFound, "missing")
	}
	for path, want := range map[string]string{
		"report": "file report", "report.bin": "", "photos": "folder photos", "plain.txt": "", "both": "changed", "both.bin": "", "old.bin": "folder old.bin", "old": "",
		"link": "link link", "link.bin": "", "way": "link way", tempName: "file " + tempName, ".filebridge-trash": "folder .filebridge-trash", "ürün": "file Ürün",
		"photos/in": "file photos/in", "photos/in.bin": "",
	} {
		forms, err := table.Forms(t.Context(), at("vault:"+path))
		if err != nil {
			t.Fatal(err)
		}
		_, e, err := Find(forms, look)
		got := string(e.Kind) + " " + e.Path
		if err != nil {
			got = map[wire.Code]string{wire.CodePathNotFound: "", wire.CodeChanged: "changed"}[wire.CodeOf(err)]
		}
		if got != want {
			t.Errorf("%q: got %q, %v; want %q", path, got, err, want)
		}
	}
}

// ␀ is a letter of base32768, and an obfuscated name can have a ／ in it. A list puts a quote sign in front of both, as in front of every such sign
// in a name. The files are ours all the same.
func TestNamesWithSignsOfRclone(t *testing.T) {
	for what, test := range map[string]struct{ sign, name string }{"long": {"␀", "IMG_%05d.jpg"}, "obfuscated": {"／", "報告（%d）！"}} {
		table, _ := withVault(t, settings("a password", allSettings[what]...))
		found := map[wire.EntryKind]int{}
		for i := range 40_000 { // for the first kind, only one name in thousands has it
			name := fmt.Sprintf(test.name, i)
			for _, kind := range []wire.EntryKind{wire.File, wire.Folder} {
				if found[kind] == 5 {
					continue
				}
				p, err := table.Below(t.Context(), at("vault:x/"+name), kind)
				if err != nil || !strings.Contains(p.Path, test.sign) {
					continue
				}
				found[kind]++
				for _, shown := range []string{p.Path, strings.ReplaceAll(p.Path, test.sign, "‛"+test.sign)} {
					if e := p.Entry(WithPath(wire.Entry{Kind: kind}, shown)); e.Path != "x/"+name || e.Kind != kind {
						t.Errorf("%s: the %s %q is shown as %q, and that comes back as %+v", what, kind, name, shown, e)
					}
				}
			}
		}
		if len(found) != 2 {
			t.Errorf("%s: only %v names had such a sign", what, found)
		}
	}
}

// Obfuscating turns letters and digits, so what is no version in a name can become one. rclone takes that apart, and shows another name.
func TestNamesThatBecomeAVersion(t *testing.T) {
	names := []string{"Ex-o2082-10-22-194917-037.jpg", "Sx-g2050-01-04-042322-343.jpg", "Bk-g2051-09-08-070748-752.jpg"} // with this password
	for what, others := range allSettings {
		table, _ := withVault(t, settings("a password", others...))
		for _, name := range names {
			_, err := table.Below(t.Context(), at("vault:"+name), wire.File)
			if isLost := strings.HasPrefix(what, "obfuscated"); isLost != (err != nil && wire.CodeOf(err) == wire.CodeBadRequest) {
				t.Errorf("%s, the file %q: %v", what, name, err)
			}
			p := table.must(t, "vault:"+name, wire.Folder)
			if e := p.Entry(WithPath(wire.Entry{Kind: wire.Folder}, p.Path)); e.Path != name || e.Kind != wire.Folder {
				t.Errorf("%s: the folder %q comes back as %+v", what, name, e)
			}
		}
	}
}

// An obfuscated name can also get a quote sign of rclone, in front of a letter that has a meaning then. Nobody would find such a folder again, as
// nobody would find such a file.
func TestFoldersThatNobodyWouldFind(t *testing.T) {
	table, _ := withVault(t, settings("a password", allSettings["obfuscated"]...))
	key, refused := table.keys["vault"], 0
	for i := range 5000 {
		name := fmt.Sprintf("Mom’s %sbirthday %d", strings.Repeat("a", i%256), i) // the letters decide which signs it gets
		stored := key.cipher.EncryptDirName(name)
		for _, path := range []string{name, name + "/x"} {
			_, err := table.Below(t.Context(), at("vault:"+path), wire.Folder)
			isLost := encoder.Standard.Encode(encoder.Standard.Decode(stored)) != stored
			if isLost != (wire.CodeOf(err) == wire.CodeBadRequest && err != nil) {
				t.Errorf("%q is written as %q: %v", path, stored, err)
			}
			if isLost {
				refused++
			}
		}
	}
	if refused == 0 {
		t.Error("there was no such name")
	}
}

// Something in a folder of an encrypted one has a path from the root on.
func TestEntryDeeperInAFolder(t *testing.T) {
	table, _ := withVault(t, settings("a password"))
	for from, want := range map[string]string{"vault:": "docs/x/y", "vault:docs": "docs/x/y", "docs:": "x/y", "both:v": "v/x/y"} {
		if e := table.must(t, from, wire.Folder).Entry(wire.Entry{Path: table.must(t, "vault:docs/x/y", wire.File).Path, Kind: wire.File}); e.Path != want || e.Kind != wire.File {
			t.Errorf("%s: got %+v", from, e)
		}
	}
}

// What rclone cannot write, or would show with another name, is refused before anybody asks for it.
func TestNamesThatNobodyCanWrite(t *testing.T) {
	const older = "-v2026-01-02-030405-678"
	for what, others := range allSettings {
		table, _ := withVault(t, settings("a password", others...))
		for _, from := range []string{"vault:", "docs:", "inner:", "both:v/"} {
			for _, name := range []string{strings.Repeat("a", longestName+1), "x/" + strings.Repeat("ş", longestName), strings.Repeat("a", longestName+1) + "/x"} {
				for _, kind := range []wire.EntryKind{wire.File, wire.Folder} {
					if _, err := table.Below(t.Context(), at(from+name), kind); wire.CodeOf(err) != wire.CodeBadRequest || err == nil || len(err.Error()) > 300 {
						t.Errorf("%s, %s: got %v", what, from, err)
					}
				}
				if got := table.Covers(at(from+name), ""); len(got) != 1 || got[0] != at(from+name) {
					t.Errorf("%s, %s: covers %d places", what, from, len(got))
				}
			}
			if from != "inner:" { // there it is longer after the first time
				table.must(t, from+strings.Repeat("a", longestName), wire.File)
			}
			for _, name := range []string{"a" + older + ".txt", older + ".txt", older, "." + older, ".a" + older, "a" + older + older} {
				p, err := table.Below(t.Context(), at(from+name), wire.File)
				if err == nil {
					if e := p.Entry(WithPath(wire.Entry{Name: lastOf(p.Path), Kind: wire.File}, p.Path)); e.Path != at(from+name).Path {
						t.Errorf("%s, %s%s comes back as %q", what, from, name, e.Path)
					}
				} else if wire.CodeOf(err) != wire.CodeBadRequest || name[0] == 'a' {
					t.Errorf("%s, %s%s: got %v", what, from, name, err)
				}
				forms, formsErr := table.Forms(t.Context(), at(from+name))
				if formsErr != nil || err != nil && len(forms) != 1 {
					t.Errorf("%s, %s%s has %d forms, %v", what, from, name, len(forms), formsErr)
				}
			}
		}
	}
	// The server shows a name as rclone writes it for each disk.
	refused := 0
	for what, others := range allSettings {
		table, _ := withVault(t, settings("a password", others...))
		for _, name := range []string{"‛．", "‛．‛．", "‛‛．", "．a", "a‛‛b", "‛␀"} {
			p, err := table.Below(t.Context(), at("vault:x/"+name), wire.File)
			if wire.CodeOf(err) == wire.CodeBadRequest && strings.HasPrefix(name, "‛．") {
				refused++
				continue
			}
			above, _ := strings.CutSuffix(p.Path, lastOf(p.Path))
			if e := p.Entry(WithPath(wire.Entry{Kind: wire.File}, above+encoder.Standard.Encode(encoder.Standard.Decode(lastOf(p.Path))))); err != nil || e.Path != "x/"+name {
				t.Errorf("%s: %s comes back as %q, %v", what, name, e.Path, err)
			}
			if _, err := table.Below(t.Context(), at("vault:"+name), wire.Folder); err != nil {
				t.Errorf("%s: a folder %s: %v", what, name, err)
			}
		}
	}
	if refused == 0 {
		t.Error("each of these names comes back, so nothing has to be refused")
	}
	table, _ := withVault(t, settings("a password"))
	if _, err := table.Below(t.Context(), at("vault:"+older+".txt"), wire.File); err == nil || !strings.Contains(err.Error(), "with another one") {
		t.Errorf("got %v", err)
	}
}

// With readable names, a file has another name on the disk than people see. That one says nothing to them, also if it is the short name of
// something else there.
func TestShortNameInAReadableFolder(t *testing.T) {
	table, _ := withVault(t, settings("a password", "filename_encryption", "off", "directory_name_encryption", "false"))
	short := func(name, long string) error {
		return wire.Errorf(wire.CodeBadRequest, "%w", names.ShortName{Name: name, Long: long})
	}
	file, folder := table.must(t, "vault:docs/LONGNA~1", wire.File), table.must(t, "vault:docs/LONGNA~1", wire.Folder)
	for what, test := range map[string]struct {
		err  error
		want string
	}{
		"a file":                {file.Error(short("LONGNA~1.bin", "long name of a file.bin")), `"LONGNA~1" is the short name that Windows has given to "long name of a file", so`},
		"a file and its source": {table.must(t, "nas:x", wire.File).Error(short("LONGNA~1.bin", "long name.bin"), file), `"LONGNA~1" is the short name that Windows has given to "long name", so`},
		"a folder":              {folder.Error(short("LONGNA~1", "long name.bin")), `"LONGNA~1" is the short name that Windows has given to "long name", so`},
		"of somebody else":      {file.Error(short("LONGNA~1.bin", "long name.binary")), `"LONGNA~1" is the short name that Windows has given to "long name.binary", so`},
	} {
		if !strings.Contains(test.err.Error(), test.want) || !IsShort(test.err) || wire.CodeOf(test.err) != wire.CodeBadRequest {
			t.Errorf("%s: got %v, want %s", what, test.err, test.want)
		}
	}
}
