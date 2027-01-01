package imports

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/connection"
	"github.com/dogukanveziroglu/filebridge/internal/imports/rcloneconf"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/catalog"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// quiet is a queue in which nothing happens.
type quiet struct{ connection.Queue }

func (quiet) Takes(context.Context, []wire.Location, bool) (string, wire.Location, error) {
	return "", wire.Location{}, nil
}

// asked is a runtime whose servers say where folders are.
type asked struct {
	*rcl.Runtime
	where map[string]string // the folders as the server writes them; "" is the one in which a connection begins
	err   error
	calls int
}

func (a *asked) Begins(_ context.Context, _, absolute string) (begin, written string, err error) {
	if a.calls++; a.err != nil {
		return "", "", a.err
	}
	if written = a.where[absolute]; written == "" {
		written = absolute
	}
	return a.where[""], written, nil
}

// drive is in front of a whole path of this computer.
var drive = map[bool]string{true: "C:"}[runtime.GOOS == "windows"]

// inBuiltIn is such a path as the built-in connection has it.
func inBuiltIn(path string) string { return strings.TrimPrefix(drive+path, "/") }

// withRclone reads the settings with the real reader. PASS in them is a password.
func withRclone(t *testing.T) (*world, *asked) {
	t.Helper()
	w := newWorld(t)
	server := &asked{Runtime: w.runtime, where: map[string]string{"": "/home/me"}}
	w.Service.rclone, w.Runtime = rcloneconf.Read, server
	w.Connections = connection.New(w.store, withoutDrafts{w.runtime}, catalog.Catalog{}, quiet{})
	return w, server
}

func (w *world) conf(text string) string {
	if runtime.GOOS == "windows" { // where a whole path begins with a drive
		text = regexp.MustCompile(`([ =]|disk:)/srv/`).ReplaceAllString(text, "${1}"+drive+"/srv/")
	}
	return strings.ReplaceAll(text, "PASS", w.hidden("open sesame"))
}

func (w *world) fromRclone(text string) wire.Import {
	w.t.Helper()
	w.write(".config/rclone/rclone.conf", w.conf(text))
	i, err := w.NewImport(w.t.Context(), wire.NewImport{Source: wire.ImportRclone})
	if err != nil {
		w.t.Fatal(err)
	}
	return i
}

func suggestedIn(i wire.Import) (all []wire.ChosenEntry) {
	for _, e := range i.Entries {
		if e.Suggested {
			all = append(all, wire.ChosenEntry{Key: e.Key})
		}
	}
	return all
}

const nasServer = "[nas]\ntype = sftp\nhost = nas.example\nuser = me\npass = PASS\n"

// Everything that is built on something else, in an order in which nothing is there yet that is needed.
const everything = `
[beside]
type = combine
upstreams = "first=inner:" second=both:deeper here=/srv/photos
[inner]
type = crypt
remote = vault:in/here
password = PASS
[vault]
type = crypt
remote = photos:vault/
password = PASS
password2 = PASS
filename_encryption = off
[photos]
type = alias
remote = nas:data//photos/
[both]
type = union
upstreams = nas:a:ro parts:b:nc disk:/srv/./c
[parts]
type = chunker
remote = small:
[small]
type = compress
remote = sums:small
[sums]
type = hasher
remote = store:bucket
[near]
type = alias
remote = beside:here/./film
[disk]
type = local
[store]
type = s3
provider = AWS
access_key_id = me
secret_access_key = key-of-the-store
` + nasServer

func TestEverythingOnEachOther(t *testing.T) {
	w, _ := withRclone(t)
	i := w.fromRclone(everything)
	all, err := w.take(i, suggestedIn(i)...)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 12 {
		t.Errorf("%d connections, want 12", len(all))
	}
	on := func(folders ...string) (all string) { return fmt.Sprintf("%q", folders) }
	for label, want := range map[string]string{
		"beside": on("first=inner:", "second=both:deeper", "here=local:"+inBuiltIn("/srv/photos")),
		"inner":  on("=vault:in/here"),
		"vault":  on("=photos:vault"),
		"photos": on("=nas:data/photos"),
		"both":   on("=nas:a", "=parts:b", "=local:"+inBuiltIn("/srv/c")),
		"parts":  on("=small:"),
		"small":  on("=sums:small"),
		"sums":   on("=store:bucket"),
		"near":   on("=beside:here/film"),
	} {
		var got []string
		for _, r := range all[label].BuildsOn {
			below := r.Connection
			for _, c := range all {
				if c.ID == r.Connection {
					below = c.Label
				}
			}
			got = append(got, r.Name+"="+below+":"+r.Path)
		}
		if c := all[label]; fmt.Sprintf("%q", got) != want || c.Settled || c.Root != "" || c.Options["remote"]+c.Options["upstreams"] != "" {
			t.Errorf("%s is built on %q, want %s; %+v", label, got, want, c)
		}
	}
	// A second import finds all of them, wherever they stand in the file.
	again := w.fromRclone(everything)
	for _, e := range again.Entries {
		if e.State != wire.ImportKnown || all[e.Label].ID != e.SameAs || e.Suggested {
			t.Errorf("%s is %s and like %q; %+v", e.Key, e.State, e.SameAs, e.Notes)
		}
	}
	// So does one in which others have another name between them, because the files are the same.
	short := w.fromRclone(nasServer + "[vault]\ntype = crypt\nremote = nas:data/photos/vault\npassword = PASS\npassword2 = PASS\nfilename_encryption = off\n[near]\ntype = alias\nremote = /srv/photos/film\n")
	wantState(t, "the same folder in a shorter way", entryNamed(t, short, "vault"), wire.ImportKnown)
	wantState(t, "a part of a combine, by its own place", entryNamed(t, short, "near"), wire.ImportKnown)
	if text := w.log.String(); strings.Contains(text, "open sesame") {
		t.Error("the log has a password")
	}
}

// Whoever takes one also takes those on which it is built, and nothing else.
func TestTakeOverWithWhatIsBelow(t *testing.T) {
	w, _ := withRclone(t)
	i := w.fromRclone(everything)
	if e := entryNamed(t, i, "vault"); !slices.Equal(e.LeadsTo, []string{"photos"}) || !reflect.DeepEqual(e.BuildsOn, []wire.ImportFolder{{Entry: "photos", Path: "vault"}}) {
		t.Errorf("vault leads to %q, on %+v", e.LeadsTo, e.BuildsOn)
	}
	all, err := w.take(i, wire.ChosenEntry{Key: "vault"})
	if err != nil || len(all) != 3 || all["vault"].BuildsOn[0].Connection != all["photos"].ID || all["photos"].BuildsOn[0].Connection != all["nas"].ID {
		t.Fatalf("got %+v, %v", all, err)
	}
	// The next one takes what is there. Also one with other settings, because the files are the same.
	i = w.fromRclone(strings.Replace(everything, "user = me", "user = me\nidle_timeout = 5m", 1))
	if e := entryNamed(t, i, "nas"); e.State != wire.ImportReady || e.Suggested {
		t.Errorf("nas is %s, and suggested: %t", e.State, e.Suggested)
	}
	more, err := w.take(i, wire.ChosenEntry{Key: "both"})
	if err != nil || len(more) != 8 || more["both"].BuildsOn[0].Connection != all["nas"].ID {
		t.Errorf("got %+v, %v", more, err)
	}
	// Whoever takes the server once more all the same keeps the folder where it was.
	i = w.fromRclone(nasServer + "[another]\ntype = alias\nremote = nas:x\n")
	more, err = w.take(i, wire.ChosenEntry{Key: "nas"}, wire.ChosenEntry{Key: "another"})
	if err != nil || more["another"].BuildsOn[0].Connection != more["nas (2)"].ID {
		t.Errorf("got %+v, %v", more, err)
	}
	if _, err := w.take(i, wire.ChosenEntry{Key: "nas"}); wire.CodeOf(err) != wire.CodeNotFound {
		t.Errorf("a preview that is over: %v", err)
	}
	// If the saved one has gone since then, the one of the file comes along again.
	i = w.fromRclone(nasServer + "[third]\ntype = alias\nremote = nas:y\n")
	for _, c := range w.stored() {
		if err := w.store.Delete(c.ID); err != nil {
			t.Fatal(err)
		}
	}
	if more, err = w.take(i, wire.ChosenEntry{Key: "third"}); err != nil || len(more) != 2 || more["third"].BuildsOn[0].Connection != more["nas"].ID {
		t.Errorf("got %+v, %v", more, err)
	}
}

// forgetful is a store from which a connection is deleted right before the import is saved.
type forgetful struct {
	store.Store
	asked int
}

func (f *forgetful) Connections() ([]store.Connection, error) {
	if f.asked++; f.asked == 2 {
		return nil, nil
	}
	return f.Store.Connections()
}

func TestWhatIsBelowIsDeletedMeanwhile(t *testing.T) {
	w, _ := withRclone(t)
	i := w.fromRclone(nasServer)
	if _, err := w.take(i, wire.ChosenEntry{Key: "nas"}); err != nil {
		t.Fatal(err)
	}
	i = w.fromRclone(nasServer + "[photos]\ntype = alias\nremote = nas:photos\n")
	w.Store = &forgetful{Store: w.store}
	if _, err := w.take(i, wire.ChosenEntry{Key: "photos"}); wire.CodeOf(err) != wire.CodeChanged || !strings.Contains(err.Error(), "“photos” needs was deleted") {
		t.Errorf("got %v", err)
	}
}

// An absolute path is one in the folder in which the connection below begins, and that can be another one by the time that the user has decided.
func TestWhatIsBelowMovesMeanwhile(t *testing.T) {
	w, _ := withRclone(t)
	text := nasServer + "[mine]\ntype = alias\nremote = nas:photos\n"
	all, err := w.take(w.fromRclone(text), wire.ChosenEntry{Key: "mine"})
	if err != nil {
		t.Fatal(err)
	}
	text += "[vault]\ntype = crypt\nremote = nas:/home/me/vault\npassword = PASS\n[film]\ntype = alias\nremote = mine:film\n"
	i := w.fromRclone(text)
	leads := func(to string) {
		if err := w.store.Edit(all["nas"].ID, nil, func(c *store.Connection) error { c.Root = to; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	leads("/other")
	for _, key := range []string{"vault", "film"} { // also through one in between
		if _, err := w.take(i, wire.ChosenEntry{Key: key}); wire.CodeOf(err) != wire.CodeChanged || !strings.Contains(err.Error(), "“nas”, on which “"+key+"” is built, leads to another place") {
			t.Errorf("%s: %v", key, err)
		}
	}
	leads("")
	if all, err = w.take(i, wire.ChosenEntry{Key: "vault"}); err != nil || all["vault"].BuildsOn[0] != (wire.Reference{Connection: all["nas"].ID, Path: "vault"}) {
		t.Errorf("got %+v, %v", all["vault"], err)
	}
}

// The built-in connection writes names as they are on the disk, and a local entry can have rclone write them in another way.
func TestDiskWithAnEncoding(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the disk has rules of its own there")
	}
	w, _ := withRclone(t)
	for _, tt := range [][3]string{{"", "/srv/a／b:c", "srv/a／b:c"}, {"encoding = None\n", "/srv/a／b", "srv/a/b"}, {"encoding = Slash,Colon\n", "/srv/./a／b:c", "srv/a‛／b：c"}} {
		i := w.fromRclone("[x]\ntype = alias\nremote = y:" + tt[1] + "\n[y]\ntype = local\n" + tt[0])
		if e := entryNamed(t, i, "x"); len(e.BuildsOn) != 1 || e.BuildsOn[0].Path != tt[2] {
			t.Errorf("with %q, %s is %+v with %+v", tt[0], tt[1], e.BuildsOn, e.Notes)
		}
	}
}

var oneLetter = regexp.MustCompile(`\b([xyz])([:\]])`)

func TestWhatCannotBeBuiltOn(t *testing.T) {
	w, _ := withRclone(t)
	for name, tt := range map[string]struct{ text, note string }{
		"in a circle":                {"[x]\ntype = alias\nremote = y:a\n[y]\ntype = alias\nremote = x:b\n", "which cannot be taken over"},
		"on itself":                  {"[x]\ntype = alias\nremote = x:a\n", "leads back"},
		"missing":                    {"[x]\ntype = alias\nremote = y:a\n", "not in the file"},
		"on what cannot come":        {"[x]\ntype = alias\nremote = y:a\n[y]\ntype = mystery\n", "which cannot be taken over"},
		"no folder":                  {"[x]\ntype = union\n", "does not say on which folder"},
		"a cache":                    {"[x]\ntype = cache\nremote = nas:a\n", "does not know"},
		"where rclone runs":          {"[x]\ntype = alias\nremote = photos\n", "where rclone runs"},
		"where rclone runs, by name": {"[x]\ntype = alias\nremote = y:photos\n[y]\ntype = local\n", "where rclone runs"},
		"with a dot":                 {"[x]\ntype = crypt\nremote = nas:./a\npassword = PASS\n", "a folder with that name"},
		"with dots":                  {"[x]\ntype = combine\nupstreams = a=nas:a/b/../c\n", "a folder with that name"},
		"with a dot at the end":      {"[x]\ntype = alias\nremote = y:a/.\n[y]\ntype = ftp\nhost = ftp.example\nexplicit_tls = true\n", "a folder with that name"},
		"with dots behind a slash":   {"[x]\ntype = alias\nremote = y:/../a\n[y]\ntype = webdav\nurl = https://dav.example/\n", "leads out of the folder"},
		"with a dot, encrypted":      {"[x]\ntype = alias\nremote = y:a/.\n[y]\ntype = crypt\nremote = nas:v\npassword = PASS\n", "a folder with that name"},
		"above the server":           {"[x]\ntype = alias\nremote = nas:a/../../b\n", "leads out of the folder"},
		"in a trash":                 {"[x]\ntype = alias\nremote = nas:.filebridge-trash/a\n", "in a trash"},
		"a name without letters":     {"[x]\ntype = combine\nupstreams = =nas:a\n", "each folder needs a name"},
		"two names that are alike":   {"[x]\ntype = combine\nupstreams = a=nas:a A=nas:b\n", "two of the folders"},
		"encrypted buckets":          {"[x]\ntype = crypt\nremote = y:\npassword = PASS\n[y]\ntype = s3\nprovider = AWS\n", "Choose a bucket"},
		"encrypted buckets, behind an alias": {"[x]\ntype = crypt\nremote = z:\npassword = PASS\n[z]\ntype = alias\nremote = y:\n[y]\ntype = s3\nprovider = AWS\n",
			"Choose a bucket"},
		"encrypted parts":              {"[x]\ntype = crypt\nremote = y:\npassword = PASS\n[y]\ntype = combine\nupstreams = a=nas:a\n", "Choose one of the folders"},
		"a folder without a name":      {"[x]\ntype = alias\nremote = y:bucket/a//b\n[y]\ntype = s3\nprovider = AWS\n", "without a name"},
		"a slash behind an alias":      {"[x]\ntype = alias\nremote = y:/a\n[y]\ntype = alias\nremote = nas:\n", "begins with a slash"},
		"a slash at a web server":      {"[x]\ntype = alias\nremote = y:/a\n[y]\ntype = http\nurl = https://web.example/files/\n", "begins with a slash"},
		"a slash at a server":          {"[x]\ntype = alias\nremote = nas:/srv/a\n", "Import “nas” first"},
		"an empty password":            {"[x]\ntype = crypt\nremote = nas:a\npassword = EMPTY\n", "is empty"},
		"an empty second password":     {"[x]\ntype = crypt\nremote = nas:a\npassword = PASS\npassword2 = EMPTY\n", "is empty"},
		"a server that stands there":   {"[x]\ntype = alias\nremote = :sftp,host=nas.example:a\n", "no entry of its own"},
		"a server with other settings": {"[x]\ntype = alias\nremote = nas,user=you:a\n", "different settings"},
	} {
		text := oneLetter.ReplaceAllString(tt.text, "the-$1$2") // which would be a drive on Windows
		i := w.fromRclone(strings.ReplaceAll(text, "EMPTY", "AAAAAAAAAAAAAAAAAAAAAA") + nasServer)
		e := entryNamed(t, i, "the-x")
		if e.State != wire.ImportBlocked || !slices.ContainsFunc(e.Notes, func(n wire.ImportNote) bool { return strings.Contains(n.Message, tt.note) }) || len(e.BuildsOn) > 0 {
			t.Errorf("%s: %s with %+v, want %q", name, e.State, e.Notes, tt.note)
		}
		// Nothing else is lost because of it.
		if e.Suggested || !entryNamed(t, i, "nas").Suggested {
			t.Errorf("%s: %+v is suggested", name, suggestedIn(i))
		}
	}
	i := w.fromRclone("[x]\ntype = alias\nremote = gone:\n" + nasServer)
	if _, err := w.take(i, wire.ChosenEntry{Key: "x"}); wire.CodeOf(err) != wire.CodeOptionDenied {
		t.Error(err)
	}
	if all, err := w.take(i, suggestedIn(i)...); err != nil || len(all) != 1 {
		t.Errorf("got %+v, %v", all, err)
	}
}

// Over these, rclone takes the dots out of a path before it asks for anything, so there is only one folder.
func TestDotsThatAreNoNames(t *testing.T) {
	w, server := withRclone(t)
	for typ, address := range map[string]string{"ftp": "host = ftp.example\nexplicit_tls = true", "smb": "host = smb.example", "webdav": "url = https://dav.example/"} {
		i := w.fromRclone("[x]\ntype = alias\nremote = nas:./a/x/../b\n[nas]\ntype = " + typ + "\n" + address + "\n")
		if e := entryNamed(t, i, "x"); e.State == wire.ImportBlocked || len(e.BuildsOn) != 1 || e.BuildsOn[0].Path != "a/b" {
			t.Errorf("%s: %s on %+v with %+v", typ, e.State, e.BuildsOn, e.Notes)
		}
	}
	const absolute = "[x]\ntype = alias\nremote = nas:/data/link/../mine\n[nas]\ntype = ftp\nhost = ftp.example\nexplicit_tls = true\n"
	if _, err := w.take(w.fromRclone(absolute), wire.ChosenEntry{Key: "nas"}); err != nil {
		t.Fatal(err)
	}
	server.where["/data/mine"] = "/home/me/data"
	if e := entryNamed(t, w.fromRclone(absolute), "x"); e.State != wire.ImportReady || e.BuildsOn[0].Path != "data" {
		t.Errorf("from the top: %s on %+v with %+v", e.State, e.BuildsOn, e.Notes)
	}
}

// Two entries for one encrypted folder are the same only with the same two passwords. With another one, everything that is built on the
// second would be noise in the first.
func TestEncryptedFolderWithAnotherPassword(t *testing.T) {
	w, _ := withRclone(t)
	vault := nasServer + "[vault]\ntype = crypt\nremote = nas:vault\npassword = PASS\npassword2 = PASS\n[in]\ntype = alias\nremote = vault:in\n"
	i := w.fromRclone(vault)
	before, err := w.take(i, suggestedIn(i)...)
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"without the second one": strings.Replace(vault, "password2 = PASS\n", "", 1),
		"another first one":      strings.Replace(vault, "password = PASS", "password = "+w.hidden("something else"), 1),
		"another second one":     strings.Replace(vault, "password2 = PASS", "password2 = "+w.hidden("something else"), 1),
	} {
		i := w.fromRclone(text)
		e, in := entryNamed(t, i, "vault"), entryNamed(t, i, "in")
		if e.State != wire.ImportReady || e.Label != "vault (2)" || !slices.Equal(codes(e), []string{"looks_like "}) || in.State != wire.ImportReady {
			t.Errorf("%s: %s as %q with %+v, and in it %s", name, e.State, e.Label, e.Notes, in.State)
		}
	}
	// Other settings for the names lead to other files.
	i = w.fromRclone(vault + "[readable]\ntype = crypt\nremote = nas:vault\npassword = PASS\npassword2 = PASS\nfilename_encryption = off\n")
	if e := entryNamed(t, i, "readable"); e.State != wire.ImportReady || !slices.Equal(codes(e), []string{"looks_like "}) {
		t.Errorf("other names: %s with %+v", e.State, e.Notes)
	}
	i = w.fromRclone(strings.Replace(vault, "password2 = PASS\n", "", 1))
	after, err := w.take(i, wire.ChosenEntry{Key: "in"})
	if err != nil || len(after) != len(before)+2 || after["in (2)"].BuildsOn[0].Connection != after["vault (2)"].ID || after["vault (2)"].BuildsOn[0].Connection != before["nas"].ID {
		t.Errorf("got %+v, %v", after, err)
	}
}

// With other settings, the same folder shows other files. What the file builds on it must not come to be built on the saved one.
func TestSameFolderWithOtherSettings(t *testing.T) {
	w, _ := withRclone(t)
	for typ, test := range map[string]struct{ first, second, same string }{
		"crypt":                 {"password = PASS", "password = PASS\nfilename_encryption = off", "password = PASS\nsuffix = none"},
		"crypt, plain contents": {"password = PASS", "password = PASS\nno_data_encryption = true", "password = PASS\nno_data_encryption = false"},
		"chunker":               {"name_format = *.part.#", "start_from = 0", "name_format = *.part.#\nstart_from = 1"},
		"chunker, no sizes":     {"meta_format = simplejson", "meta_format = none", ""},
		"chunker, transactions": {"transactions = rename", "transactions = norename", ""},
		"compress":              {"mode = gzip", "mode = zstd", "mode = gzip"},
	} {
		w.store.Memory = store.NewMemory()
		file := func(settings string) string {
			kind, _, _ := strings.Cut(typ, ",")
			return nasServer + "[vault]\ntype = " + kind + "\nremote = nas:vault\n" + settings + "\n[in]\ntype = alias\nremote = vault:in\n"
		}
		before, err := w.take(w.fromRclone(file(test.first)), wire.ChosenEntry{Key: "vault"})
		if err != nil {
			t.Fatal(typ, err)
		}
		i := w.fromRclone(file(test.second))
		if e := entryNamed(t, i, "vault"); !slices.Contains(codes(e), "looks_like ") || slices.Contains(codes(e), "name_taken ") {
			t.Errorf("%s: %+v", typ, e.Notes)
		}
		if e := entryNamed(t, i, "in"); !slices.Equal(e.LeadsTo, []string{"vault"}) {
			t.Errorf("%s: it leads to %q", typ, e.LeadsTo)
		}
		after, err := w.take(i, wire.ChosenEntry{Key: "in"})
		if err != nil || len(after) != len(before)+2 || after["in"].BuildsOn[0].Connection != after["vault (2)"].ID || after["vault (2)"].BuildsOn[0].Connection != before["nas"].ID {
			t.Errorf("%s: got %+v, %v", typ, after, err)
		}
		for _, settings := range []string{test.first, test.same} {
			if e := entryNamed(t, w.fromRclone(file(settings)), "vault"); e.State != wire.ImportKnown || e.SameAs != before["vault"].ID {
				t.Errorf("%s: with %q, it is %s as %q", typ, settings, e.State, e.SameAs)
			}
		}
	}
}

// One new line in the file changes nothing about where the files are, so a script that imports every week saves nothing twice.
func TestImportEveryWeek(t *testing.T) {
	w, _ := withRclone(t)
	for name, test := range map[string]struct{ typ, before, after string }{
		"another file counts":     {"union\nupstreams = nas:vault nas:other", "", "search_policy = newest"},
		"other letters":           {"crypt\nremote = nas:vault\npassword = PASS\nfilename_encryption = off", "suffix = none", "suffix = None"},
		"an ending without a dot": {"crypt\nremote = nas:vault\npassword = PASS\nfilename_encryption = off", "", "suffix = bin"},
	} {
		w.store.Memory = store.NewMemory()
		file := func(line string) string {
			return nasServer + "[mid]\ntype = " + test.typ + "\n" + line + "\n[on]\ntype = alias\nremote = mid:x\n[vault]\ntype = crypt\nremote = on:y\npassword = PASS\n"
		}
		i := w.fromRclone(file(test.before))
		if all, err := w.take(i, suggestedIn(i)...); err != nil || len(all) != 4 {
			t.Errorf("%s: got %d connections, %v", name, len(all), err)
		}
		if again := suggestedIn(w.fromRclone(file(test.after))); len(again) > 0 {
			t.Errorf("%s: a week later it would save %+v too", name, again)
		}
	}
}

// With readable names, nobody asks how they would be encrypted.
func TestSettingsThatChangeNothing(t *testing.T) {
	w, _ := withRclone(t)
	for name, test := range map[string]struct {
		saved, read string
		same        bool
	}{
		"folders":            {"filename_encryption = off", "filename_encryption = off\ndirectory_name_encryption = false", true},
		"letters":            {"filename_encryption = off", "filename_encryption = off\nfilename_encoding = base64", true},
		"endings":            {"filename_encryption = off", "filename_encryption = off\nsuffix = none", false},
		"no ending":          {"filename_encryption = off\nsuffix = none", "filename_encryption = off\nsuffix = None", true},
		"the usual ending":   {"filename_encryption = off", "filename_encryption = off\nsuffix = bin", true},
		"disguised":          {"filename_encryption = obfuscate", "filename_encryption = obfuscate\nfilename_encoding = base64\nsuffix = none", true},
		"disguised, folders": {"filename_encryption = obfuscate", "filename_encryption = obfuscate\ndirectory_name_encryption = false", false},
		"encrypted, folders": {"", "directory_name_encryption = false", false},
		"encrypted, letters": {"filename_encryption = standard", "filename_encoding = base64", false},
	} {
		w.store.Memory = store.NewMemory()
		file := func(settings string) string {
			return nasServer + "[vault]\ntype = crypt\nremote = nas:vault\npassword = PASS\n" + settings + "\n"
		}
		if _, err := w.take(w.fromRclone(file(test.saved)), wire.ChosenEntry{Key: "vault"}); err != nil {
			t.Fatal(name, err)
		}
		e := entryNamed(t, w.fromRclone(file(test.read)), "vault")
		if isSame := e.State == wire.ImportKnown; isSame != test.same || isSame == slices.Contains(codes(e), "looks_like ") {
			t.Errorf("%s: %s, %+v", name, e.State, e.Notes)
		}
	}
}

func TestWhatToKnowAboutLenses(t *testing.T) {
	w, _ := withRclone(t)
	const text = `
[names]
type = crypt
remote = nas:a
password = PASS
no_data_encryption = true
filename_encryption = Obfuscate
pass_bad_blocks = true
[content]
type = crypt
remote = nas:e
password = PASS
no_data_encryption = true
[sums]
type = hasher
remote = nas:b
[both]
type = union
upstreams = nas:a nas:b
[here]
type = alias
remote = /srv/photos
[without]
type = crypt
remote = nas:c
[typed]
type = crypt
remote = nas:d
password = open sesame
` + nasServer
	i := w.fromRclone(text)
	for key, want := range map[string][]string{
		"names": {"left_out pass_bad_blocks", "only_names no_data_encryption", "weak_names filename_encryption"}, "sums": {"no_checksums "}, "both": {"source_only "}, "here": nil,
		"without": {"missing password"}, "typed": {"password_as_text password"},
	} {
		if e := entryNamed(t, i, key); !slices.Equal(codes(e), want) {
			t.Errorf("%s: %q, want %q", key, codes(e), want)
		}
	}
	for key, want := range map[string]string{"names": "Nothing is encrypted there.", "content": "Only the names are encrypted there."} {
		e := entryNamed(t, i, key)
		if n := slices.IndexFunc(e.Notes, func(n wire.ImportNote) bool { return n.Code == "only_names" }); n < 0 || !strings.HasPrefix(e.Notes[n].Message, want) {
			t.Errorf("%s: %+v, want %q", key, e.Notes, want)
		}
	}
	wantState(t, "without a password", entryNamed(t, i, "without"), wire.ImportNeeds, "password")
	all, err := w.take(i, wire.ChosenEntry{Key: "names"}, wire.ChosenEntry{Key: "without", Secrets: map[string]string{"password": "sesame open"}})
	if err != nil || all["names"].Options["no_data_encryption"] != "true" || all["names"].Options["filename_encryption"] != "obfuscate" || all["names"].Options["pass_bad_blocks"] != "" {
		t.Fatalf("got %+v, %v", all, err)
	}
	if r, err := w.runtime.Recovery(all["without"]); err != nil || r.Password != "sesame open" {
		t.Errorf("the password that was typed: %v", err)
	}
	// A file from somewhere else can lead anywhere on this computer, and its writer knows the passwords.
	data := base64.StdEncoding.EncodeToString([]byte(w.conf(text)))
	i, err = w.NewImport(t.Context(), wire.NewImport{Source: wire.ImportRclone, Data: &data})
	if err != nil {
		t.Fatal(err)
	}
	if e := entryNamed(t, i, "here"); !slices.Equal(codes(e), []string{"this_computer "}) || !strings.Contains(e.Notes[0].Message, "/srv/photos") {
		t.Errorf("a folder of this computer: %+v", e.Notes)
	}
	wantNote(t, "the password of an encrypted folder", entryNamed(t, i, "names"), "known_password ")
	if e := entryNamed(t, i, "without"); slices.Contains(codes(e), "known_password ") {
		t.Errorf("nobody knows a password that is not in the file: %+v", e.Notes)
	}
}

// A folder of the engine, or one that shows a volume, is refused before anything is saved, and again right before that.
func TestNothingIsBuiltOnWhatBelongsToTheEngine(t *testing.T) {
	w, _ := withRclone(t)
	refused := wire.Errorf(wire.CodeOptionInvalid, "this folder belongs to filebridge")
	own := inBuiltIn("/srv/engine")
	w.MayBuildOn = func(_ context.Context, at wire.Reference) (wire.Reference, error) {
		if at.Connection == wire.LocalID && at.Path == own {
			return at, refused
		}
		at.Path = strings.Replace(at.Path, "srv/link", "srv/d", 1)
		return at, nil
	}
	const text = "[a]\ntype = alias\nremote = /srv/engine\n[b]\ntype = combine\nupstreams = x=/srv/engine y=/srv/b\n[c]\ntype = alias\nremote = /srv/c\n[d]\ntype = alias\nremote = /srv/link\n"
	i := w.fromRclone(text)
	for key, want := range map[string]wire.ImportState{"a": wire.ImportBlocked, "b": wire.ImportBlocked, "c": wire.ImportReady} {
		if e := entryNamed(t, i, key); e.State != want {
			t.Errorf("%s: %s, %+v", key, e.State, e.Notes)
		}
	}
	own = inBuiltIn("/srv/c")
	if all, err := w.take(i, wire.ChosenEntry{Key: "c"}); !errors.Is(err, refused) || len(all) != 0 {
		t.Errorf("got %+v, %v", all, err)
	}
	if all, err := w.take(i, wire.ChosenEntry{Key: "d"}); err != nil || len(all) != 1 || all["d"].BuildsOn[0].Path != inBuiltIn("/srv/d") { // without the link
		t.Errorf("got %+v, %v", all, err)
	}
}

// It is refused too if the connection that shows it comes with the same import.
func TestNothingIsBuiltOnTheEngineThroughWhatIsNew(t *testing.T) {
	w, _ := withRclone(t)
	refused := wire.Errorf(wire.CodeOptionInvalid, "this folder belongs to filebridge")
	own := inBuiltIn("/srv/me/engine")
	w.MayBuildOn = func(_ context.Context, at wire.Reference) (wire.Reference, error) {
		if at.Connection != wire.LocalID {
			return at, fmt.Errorf("nobody knows %q yet", at.Connection)
		}
		if at.Path == own || strings.HasPrefix(at.Path, own+"/") {
			return at, refused
		}
		return at, nil
	}
	i := w.fromRclone(`
[me]
type = alias
remote = /srv/me
[own]
type = alias
remote = me:engine
[both]
type = combine
upstreams = a=me: b=/srv/b
[in]
type = crypt
remote = both:a/engine/vault
password = PASS
[many]
type = union
upstreams = both:a both:b
[one]
type = alias
remote = many:engine
[vault]
type = crypt
remote = me:vault
password = PASS
[behind]
type = alias
remote = vault:engine
[beside]
type = alias
remote = both:a/docs
`)
	for _, e := range i.Entries {
		want := wire.ImportReady
		if slices.Contains([]string{"own", "in", "one"}, e.Key) {
			want = wire.ImportBlocked
		}
		if e.State != want {
			t.Errorf("%s: %s, %+v", e.Key, e.State, e.Notes)
		}
	}
	own = inBuiltIn("/srv/me/docs")
	if all, err := w.take(i, wire.ChosenEntry{Key: "beside"}); !errors.Is(err, refused) || len(all) != 0 {
		t.Errorf("got %+v, %v", all, err)
	}
	own = ""
	if all, err := w.take(i, wire.ChosenEntry{Key: "beside"}, wire.ChosenEntry{Key: "behind"}); err != nil || len(all) != 5 {
		t.Errorf("got %+v, %v", all, err)
	}
}

// Only the server knows whether an absolute path is in the folder in which the connection begins. If it is, there must not be a second one.
func TestPathsFromTheTop(t *testing.T) {
	w, server := withRclone(t)
	const text = nasServer + `
[below]
type = crypt
remote = nas:/home/me/vault
password = PASS
[itself]
type = alias
remote = nas:/home/me/
[link]
type = alias
remote = nas:/data/mine
[beside]
type = crypt
remote = nas:/srv/vault
password = PASS
[near]
type = alias
remote = nas:/home/meadow
[top]
type = alias
remote = nas:/
`
	server.where["/data/mine"] = "/home/me/data"
	i := w.fromRclone(text)
	if e := entryNamed(t, i, "below"); e.State != wire.ImportBlocked || server.calls != 0 || !slices.Equal(e.LeadsTo, []string{"nas"}) {
		t.Fatalf("before the server is there: %s after %d questions, and leads to %q", e.State, server.calls, e.LeadsTo)
	}
	before, err := w.take(i, wire.ChosenEntry{Key: "nas"})
	if err != nil {
		t.Fatal(err)
	}
	i = w.fromRclone(text)
	if len(i.Entries) != 8 {
		t.Errorf("%d entries, want one more than in the file", len(i.Entries))
	}
	all, err := w.take(i, suggestedIn(i)...)
	if err != nil {
		t.Fatal(err)
	}
	second := all["nas (/)"]
	if second.Root != "/" || second.Type != "sftp" || second.Options["pass"] == "" {
		t.Fatalf("the second connection is %+v", second)
	}
	for label, want := range map[string]wire.Reference{
		"below": {Connection: before["nas"].ID, Path: "vault"}, "itself": {Connection: before["nas"].ID}, "link": {Connection: before["nas"].ID, Path: "data"},
		"beside": {Connection: second.ID, Path: "srv/vault"}, "near": {Connection: second.ID, Path: "home/meadow"}, "top": {Connection: second.ID},
	} {
		if got := all[label].BuildsOn; !slices.Equal(got, []wire.Reference{want}) {
			t.Errorf("%s is built on %+v, want %+v", label, got, want)
		}
	}
	for _, e := range w.fromRclone(text).Entries {
		wantState(t, e.Key, e, wire.ImportKnown)
	}
	// A server that does not answer is asked once, and nothing comes that could be wrong.
	server.err, server.calls = wire.Errorf(wire.CodeRemoteUnreachable, "nobody answers"), 0
	i = w.fromRclone(text)
	for _, key := range []string{"below", "beside", "top"} {
		if e := entryNamed(t, i, key); e.State != wire.ImportBlocked || !strings.Contains(e.Notes[0].Message, "nobody answers") {
			t.Errorf("%s: %s, %+v", key, e.State, e.Notes)
		}
	}
	if server.calls != 1 {
		t.Errorf("the server was asked %d times", server.calls)
	}
	// But one folder that is not there says nothing about the others.
	server.err, server.calls = wire.Errorf(wire.CodePathNotFound, "it is not there"), 0
	if w.fromRclone(text); server.calls != 6 {
		t.Errorf("the server was asked about %d folders", server.calls)
	}
}

// An import can have thousands of entries, and the ways below them must not be walked again for each.
func TestLongChain(t *testing.T) {
	w, _ := withRclone(t)
	text := nasServer
	for n := range 12 {
		below := "nas:deep"
		if n > 0 {
			below = fmt.Sprintf("a%d:x", n-1)
		}
		text += fmt.Sprintf("[a%d]\ntype = alias\nremote = %s\n", n, below)
	}
	i := w.fromRclone(text)
	wantState(t, "ten", entryNamed(t, i, "a9"), wire.ImportReady)
	e := entryNamed(t, i, "a10")
	if e.State != wire.ImportBlocked || !strings.Contains(e.Notes[0].Message, "more than 10") {
		t.Errorf("eleven: %s, %+v", e.State, e.Notes)
	}
	if e := entryNamed(t, i, "a11"); e.State != wire.ImportBlocked {
		t.Errorf("twelve: %s", e.State)
	}
	if all, err := w.take(i, wire.ChosenEntry{Key: "a9"}); err != nil || len(all) != 11 {
		t.Errorf("%d connections, %v", len(all), err)
	}
}
