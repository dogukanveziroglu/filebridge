package transfer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// described is one line for each version, without the time.
func described(all []wire.FileVersion) (lines []string) {
	for _, v := range all {
		line := v.ID
		if v.Size != nil {
			line += fmt.Sprint(" ", *v.Size)
		}
		for _, word := range []struct {
			text string
			isSo bool
		}{{" current", v.Current}, {" deleted", v.Deleted}, {" without a time", v.Time == nil}} {
			if word.isSo {
				line += word.text
			}
		}
		lines = append(lines, line)
	}
	return lines
}

func wantListed(t *testing.T, what string, got wire.FileVersions, err error, want ...string) {
	t.Helper()
	if lines := described(got.Versions); err != nil || !slices.Equal(lines, want) {
		t.Errorf("%s: got %q, %v, want %q", what, lines, err, want)
	}
}

// notForFiles are rules about what is in a folder, and about a file that was deleted.
const notForFiles = `<Rule><Status>Enabled</Status><Prefix></Prefix><DelMarkerExpiration><Days>2</Days></DelMarkerExpiration></Rule>` +
	`<Rule><Status>Enabled</Status><Prefix>a.txt/</Prefix><NoncurrentVersionExpiration><NoncurrentDays>1</NoncurrentDays></NoncurrentVersionExpiration></Rule>` +
	`<Rule><Status>Enabled</Status><Prefix>gone.txt/</Prefix><NoncurrentVersionExpiration><NoncurrentDays>1</NoncurrentDays></NoncurrentVersionExpiration></Rule>`

const everyDay = `<Rule><Status>Enabled</Status><Filter><Prefix>docs/</Prefix></Filter><NoncurrentVersionExpiration><NoncurrentDays>30</NoncurrentDays></NoncurrentVersionExpiration></Rule>`

func TestVersionsInS3(t *testing.T) {
	t.Parallel()
	const name = "docs/Ağrı Dağı+1%41.txt"
	for _, page := range []int{0, 1, 2} {
		g, server := objectStore(t, nil)
		server.Set(func(w *s3test.Switches) { w.Page, w.Rules = page, everyDay })
		server.Put(name, "from before")
		server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
		server.Put(name, "one")
		server.Put(name+".old", "another file")
		server.Put(name+"/below", "and one more")
		server.Delete(name)
		server.Put(name, "three")
		got, err := New(runtime).Versions(t.Context(), g.at(name))
		tag := strings.Trim(server.Versions()[name][3].ETag, `"`)
		wantListed(t, fmt.Sprint("pages of ", page), got, err, "v000006 5 current", "v000005 deleted", "v000002 3", "null-"+tag+" 11")
		if !got.Complete || got.Kept != wire.VersionsKept || got.Days == nil || *got.Days != 30 || got.Refused != nil || !got.Versions[0].Time.Equal(server.Versions()[name][0].Time) {
			t.Errorf("got %+v", got)
		}
	}

	files := New(runtime)
	for what, test := range map[string]struct {
		switches func(w *s3test.Switches)
		options  map[string]string
		path     string
		want     []string
		kept     string
		days     int
		refused  string
		code     wire.Code
	}{
		"nothing is kept":       {path: "b.txt", want: []string{"null 2 current"}, kept: "no"},
		"it has stopped":        {switches: func(w *s3test.Switches) { w.Versions = s3test.Suspended }, path: "a.txt", want: []string{"v000002 2 current", "v000001 1"}, kept: "no"},
		"an exception of MinIO": {switches: func(w *s3test.Switches) { w.Versions, w.ExcludedPrefixes = s3test.Enabled, []string{"a"} }, path: "a.txt", want: []string{"v000002 2 current", "v000001 1"}, kept: "no"},
		"two exceptions":        {switches: func(w *s3test.Switches) { w.Versions, w.ExcludedPrefixes = s3test.Enabled, []string{"*/_magic", "a"} }, path: "a.txt", want: []string{"v000002 2 current", "v000001 1"}, kept: "no"},
		"perhaps an exception": {switches: func(w *s3test.Switches) {
			w.Versions, w.ExcludedPrefixes = s3test.Enabled, []string{"b", "jobs/*/_temporary/", "?/_magic"}
		}, path: "a.txt", want: []string{"v000002 2 current", "v000001 1"}},
		"no exception": {switches: func(w *s3test.Switches) {
			w.Versions, w.ExcludedPrefixes = s3test.Enabled, []string{"b", "jobs/*/_temporary/"}
		}, path: "a.txt", want: []string{"v000002 2 current", "v000001 1"}, kept: "yes"},
		"rules for something else":   {switches: func(w *s3test.Switches) { w.Versions, w.Rules = s3test.Enabled, notForFiles }, path: "a.txt", want: []string{"v000002 2 current", "v000001 1"}, kept: "yes"},
		"a rule after a deletion":    {switches: func(w *s3test.Switches) { w.Versions, w.Rules = s3test.Enabled, notForFiles }, path: "gone.txt", want: []string{"v000004 current deleted", "v000003 4"}, kept: "yes", days: 2},
		"the oldest first":           {switches: func(w *s3test.Switches) { w.Versions, w.OldestFirst = s3test.Enabled, true }, path: "a.txt", want: []string{"v000002 2 current", "v000001 1"}, kept: "yes"},
		"it may not say so":          {switches: func(w *s3test.Switches) { w.Denies = []string{"s3:GetBucketVersioning"} }, path: "a.txt", want: []string{"v000002 2 current", "v000001 1"}},
		"it may not list":            {switches: func(w *s3test.Switches) { w.Versions, w.Denies = s3test.Enabled, []string{"s3:ListBucketVersions"} }, path: "a.txt", code: wire.CodeRemoteDenied},
		"nothing to list":            {switches: func(w *s3test.Switches) { w.Denies = []string{"s3:ListBucketVersions"} }, path: "b.txt", kept: "no"},
		"no such file":               {switches: func(w *s3test.Switches) { w.Versions = s3test.Enabled }, path: "a", code: wire.CodePathNotFound},
		"a folder":                   {path: "d", code: wire.CodePathNotFound},
		"a server without that list": {switches: func(w *s3test.Switches) { w.NoVersions = true }, path: "a.txt", refused: "no list of old versions"},
		"a key of our own":           {options: map[string]string{"sse_customer_algorithm": "AES256"}, path: "a.txt", refused: "sse_customer_key"},
	} {
		g, server := objectStore(t, test.options)
		server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
		server.Put("a.txt", "1")
		server.Put("a.txt", "22")
		server.Put("gone.txt", "gone")
		server.Delete("gone.txt")
		server.Set(func(w *s3test.Switches) { w.Versions = s3test.Never })
		tag := strings.Trim(server.Put("b.txt", "22").ETag, `"`)
		server.Put("d/c.txt", "c")
		if test.switches != nil {
			server.Set(test.switches)
		}
		got, err := files.Versions(t.Context(), g.at(test.path))
		if test.code != "" || test.refused != "" {
			if (err == nil) != (test.code == "") || err != nil && wire.CodeOf(err) != test.code || test.refused != "" && (got.Refused == nil || !strings.Contains(got.Refused.Message, test.refused)) {
				t.Errorf("%s: got %+v, %+v, %v", what, got, got.Refused, err)
			}
			continue
		}
		for i, line := range test.want {
			test.want[i] = strings.Replace(line, "null", "null-"+tag, 1)
		}
		wantListed(t, what, got, err, test.want...)
		if got.Kept != test.kept {
			t.Errorf("%s: it is kept: %q, want %q", what, got.Kept, test.kept)
		}
		if got.Days != nil && *got.Days != test.days || got.Days == nil && test.days > 0 {
			t.Errorf("%s: got %+v, want %d days", what, got, test.days)
		}
	}
}

func TestManyVersionsInS3(t *testing.T) {
	t.Parallel()
	g, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	for i := range mostVersions {
		server.Put("log", fmt.Sprint(i))
	}
	server.Put("log2", "")
	for _, isAll := range []bool{true, false} {
		for _, page := range []int{300, 0} { // 0 is as many as a list has
			server.Set(func(w *s3test.Switches) { w.Page = page })
			got, err := New(runtime).Versions(t.Context(), g.at("log"))
			if err != nil || len(got.Versions) != mostVersions || got.Complete != isAll || !got.Versions[0].Current {
				t.Errorf("pages of %d: got %d versions, complete: %v, %v", page, len(got.Versions), got.Complete, err)
			}
		}
		server.Put("log", "one more")
	}
}

// The rules of a bucket are only a note in the list, so a service that says nothing about them does not keep it back.
func TestVersionsWithoutTheRules(t *testing.T) {
	t.Parallel()
	g, f := storeWithFront(t, nil)
	f.server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	f.server.Put("a.txt", "1")
	f.answering(func(_ http.ResponseWriter, r *http.Request) bool {
		isAsked := r.URL.Query().Has("lifecycle")
		if isAsked {
			<-t.Context().Done()
		}
		return isAsked
	})
	ctx, stop := context.WithTimeout(t.Context(), answersWithin-5*time.Second)
	defer stop()
	got, err := New(runtime).Versions(ctx, g.at("a.txt"))
	wantListed(t, "without the rules", got, err, "v000001 1 current")
	if got.Days != nil {
		t.Errorf("got %+v", got)
	}
}

// inBuiltIn is a full path of this computer as the built-in connection has it, and fullPath is the opposite.
func inBuiltIn(full string) string { return strings.TrimPrefix(filepath.ToSlash(full), "/") }

func fullPath(path string) string { return names.OnThisComputer(path) }

// here is what is in a folder of this computer.
func here(t *testing.T, folder string) map[string]string {
	t.Helper()
	all := map[string]string{}
	entries, err := os.ReadDir(folder)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		content, err := os.ReadFile(filepath.Join(folder, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		all[e.Name()] = string(content)
	}
	return all
}

func wantHere(t *testing.T, what, folder string, want map[string]string) {
	t.Helper()
	if got := here(t, folder); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("%s: this computer has %q, want %q", what, got, want)
	}
}

func timed(name string, at time.Time) string {
	return fmt.Sprintf(name, at.Local().Format("2006-01-02 15.04.05"))
}

// Every version has the bytes and the time that it had, also those of a file that is gone.
func TestSaveVersionsOfS3(t *testing.T) {
	t.Parallel()
	g, server := objectStore(t, nil)
	files, folder := New(runtime), filepath.ToSlash(t.TempDir())
	const name = "docs/ışık.tar.gz"
	server.Put(name, "null")
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	large := strings.Repeat("0123456789abcdef", 100_000)
	server.Put(name, large)
	server.Put(name, "")
	server.Delete(name)
	want := map[string]string{}
	found, err := files.Versions(t.Context(), g.at(name))
	if err != nil || len(found.Versions) != 4 {
		t.Fatalf("got %+v, %v", found, err)
	}
	for i, v := range found.Versions {
		saving := Saving{At: g.at(name), Version: v.ID, Folder: inBuiltIn(folder)}
		file, err := files.SaveVersion(t.Context(), saving)
		if v.Deleted {
			if wire.CodeOf(err) != wire.CodeBadRequest || !strings.Contains(err.Error(), "deleted then") {
				t.Errorf("a deletion: got %q, %v", file, err)
			}
			continue
		}
		title := timed("ışık.tar (%s).gz", *v.Time)
		want[title] = server.Versions()[name][i].Content
		if err != nil || fullPath(file) != folder+"/"+title {
			t.Fatalf("%s: got %q, %v", v.ID, file, err)
		}
		if info, err := os.Stat(fullPath(file)); err != nil || !info.ModTime().Equal(*v.Time) {
			t.Errorf("%s: %v, %v", v.ID, info, err)
		}
	}
	wantHere(t, "all versions", folder, want)

	// Nothing is replaced, and a name that was chosen gets a number in the same way.
	folder = filepath.ToSlash(t.TempDir())
	for _, name := range []string{"old", "x.txt"} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte("mine"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for title, name := range map[string]string{"old (2)": "old", "x (2).txt": "x.txt", "new.txt": "new.txt"} {
		if file, err := files.SaveVersion(t.Context(), Saving{At: g.at("docs/ışık.tar.gz"), Version: found.Versions[1].ID, Folder: inBuiltIn(folder), Name: name}); err != nil || filepath.Base(file) != title {
			t.Errorf("%s: got %q, %v", name, file, err)
		}
	}
	wantHere(t, "chosen names", folder, map[string]string{"old": "mine", "x.txt": "mine", "old (2)": "", "x (2).txt": "", "new.txt": ""})
}

func TestSavedAs(t *testing.T) {
	long := strings.Repeat("ş", 300)
	for _, test := range []struct {
		name, mark string
		number     int
		want       string
	}{
		{"report.txt", " (t)", 1, "report (t).txt"}, {"report.txt", " (t)", 12, "report (t) (12).txt"}, {"report.txt", "", 1, "report.txt"},
		{".profile", " (t)", 1, ".profile (t)"}, {"Dr. Smith", " (t)", 2, "Dr. Smith (t) (2)"},
		{long + ".txt", " (t)", 3, strings.Repeat("ş", 121) + " (t) (3).txt"}, {long, "", 1, strings.Repeat("ş", 127)}, {"a." + long, " (t)", 1, "a." + strings.Repeat("ş", 124) + " (t)"},
	} {
		if got := savedAs(test.name, test.mark, test.number); got != test.want || len(got) > 255 {
			t.Errorf("%q %q %d: got %q (%d bytes), want %q", test.name, test.mark, test.number, got, len(got), test.want)
		}
	}
}

// Windows can deny it to open a new file once more, and then nobody could bring it to the disk any more. So that comes while it is open.
func TestSavedVersionIsOnTheDisk(t *testing.T) { // not beside others, because it changes how files get there
	g, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	server.Put("a.txt", "one")
	files, folder := New(runtime), filepath.ToSlash(t.TempDir())
	found, err := files.Versions(t.Context(), g.at("a.txt"))
	if err != nil || len(found.Versions) != 1 {
		t.Fatalf("got %+v, %v", found, err)
	}
	was := syncFile
	defer func() { syncFile = was }()
	broken, synced := errors.New("the disk is broken"), 0
	for _, want := range []error{broken, nil} {
		syncFile = func(file *os.File) error {
			if synced++; want != nil {
				return want
			}
			if info, err := file.Stat(); err != nil || info.Size() != 3 {
				t.Errorf("not all of it was written: %v, %v", info, err)
			}
			return was(file)
		}
		_, err := files.SaveVersion(t.Context(), Saving{At: g.at("a.txt"), Version: found.Versions[0].ID, Folder: inBuiltIn(folder), Name: "a.txt"})
		if !errors.Is(err, want) || want != nil && wire.CodeOf(err) != wire.CodeCannotWrite {
			t.Errorf("got %v, want %v", err, want)
		}
		if want != nil {
			wantHere(t, "after a failure of the disk", folder, map[string]string{})
		}
	}
	if synced != 2 {
		t.Errorf("a file was brought to the disk %d times, want 2", synced)
	}
	wantHere(t, "then", folder, map[string]string{"a.txt": "one"})
}

func TestVersionsThatCannotBeSaved(t *testing.T) {
	t.Parallel()
	g, f := storeWithFront(t, nil)
	files, folder := New(runtime), filepath.ToSlash(t.TempDir())
	first := f.server.Put("a.txt", "from before")
	f.server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	f.server.Put("a.txt", "one")
	f.server.Put("cold", "ice")
	f.server.Change("cold", func(v *s3test.Version) { v.Header = http.Header{"X-Amz-Storage-Class": {"GLACIER"}} })
	f.server.Put("a.txt", "two")
	null := "null-" + strings.Trim(first.ETag, `"`)
	save := func(path, version string) error {
		_, err := files.SaveVersion(t.Context(), Saving{At: g.at(path), Version: version, Folder: inBuiltIn(folder)})
		return err
	}
	for what, test := range map[string]struct {
		path, version string
		denies        []string
		instead       func(w http.ResponseWriter, r *http.Request) bool
		code          wire.Code
		text          string
	}{
		"a version of nobody": {path: "a.txt", version: "v999999", code: wire.CodePathNotFound, text: "look at the list again"},
		"one of another file": {path: "a.txt", version: "v000003", code: wire.CodePathNotFound},
		"in an archive":       {path: "cold", version: "v000003", code: wire.CodeNotSupported, text: "archive"},
		"the key may not":     {path: "a.txt", version: "v000002", denies: []string{"s3:GetObjectVersion"}, code: wire.CodeRemoteDenied, text: "s3:GetObjectVersion"},
		"it was written anew": {path: "a.txt", version: "null-0123", code: wire.CodeChanged, text: "look at the list again"},
		"it sends the one of now": {path: "a.txt", version: "v000002", code: wire.CodeRemoteError, text: "nothing was saved", instead: func(w http.ResponseWriter, _ *http.Request) bool {
			w.Header().Set("ETag", `"x"`)
			_, _ = w.Write([]byte("two"))
			return true
		}},
		"it does not look at the ETag": {path: "a.txt", version: null, code: wire.CodeRemoteError, text: "nothing was saved", instead: func(w http.ResponseWriter, _ *http.Request) bool {
			w.Header().Set("ETag", `"x"`)
			_, _ = w.Write([]byte("two"))
			return true
		}},
		"it ends in the middle": {path: "a.txt", version: "v000002", code: wire.CodeRemoteUnreachable, text: "nothing was saved", instead: func(w http.ResponseWriter, _ *http.Request) bool {
			w.Header().Set("X-Amz-Version-Id", "v000002")
			w.Header().Set("Content-Length", "3")
			_, _ = w.Write([]byte("on"))
			_ = http.NewResponseController(w).Flush()
			panic(http.ErrAbortHandler)
		}},
		"what is no id": {path: "a.txt", version: "x", code: wire.CodePathNotFound, instead: func(w http.ResponseWriter, _ *http.Request) bool {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, "<Error><Code>InvalidArgument</Code><Message>Invalid version id specified</Message></Error>")
			return true
		}},
		"a key that this connection does not have": {path: "a.txt", version: "v000002", code: wire.CodeRemoteError, text: "correct parameters", instead: func(w http.ResponseWriter, _ *http.Request) bool {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, "<Error><Code>InvalidRequest</Code><Message>The correct parameters must be provided</Message></Error>")
			return true
		}},
		"it is busy": {path: "a.txt", version: "v000002", code: wire.CodeRemoteUnreachable, instead: func(w http.ResponseWriter, _ *http.Request) bool {
			w.WriteHeader(http.StatusServiceUnavailable)
			return true
		}},
	} {
		f.server.Set(func(w *s3test.Switches) { w.Denies = test.denies })
		f.answering(func(w http.ResponseWriter, r *http.Request) bool {
			return test.instead != nil && r.Method == http.MethodGet && r.URL.Path == "/bucket/"+test.path && test.instead(w, r)
		})
		if err := save(test.path, test.version); wire.CodeOf(err) != test.code || !strings.Contains(err.Error(), test.text) {
			t.Errorf("%s: got %v (%s), want %s", what, err, wire.CodeOf(err), test.code)
		}
		wantHere(t, what, folder, map[string]string{})
	}
	f.answering(nil)
	f.server.Set(func(w *s3test.Switches) { w.Denies = nil })
	if err := save("a.txt", null); err != nil || len(here(t, folder)) != 1 {
		t.Errorf("the one from before the versions: %v", err)
	}
	// A key that may only read files gets the content of now in the same way, and nothing else.
	f.server.Set(func(w *s3test.Switches) { w.Denies = []string{"s3:GetObjectVersion"} })
	if err := save("a.txt", null); wire.CodeOf(err) != wire.CodeRemoteDenied || !strings.Contains(err.Error(), "s3:GetObjectVersion") {
		t.Errorf("an old one, and the key may not: %v", err)
	}
	f.server.Set(func(w *s3test.Switches) { w.Versions = s3test.Never })
	now := "null-" + strings.Trim(f.server.Put("b.txt", "now").ETag, `"`)
	if _, err := files.SaveVersion(t.Context(), Saving{At: g.at("b.txt"), Version: now, Folder: inBuiltIn(folder), Name: "b"}); err != nil || here(t, folder)["b"] != "now" {
		t.Errorf("a file without versions, and the key may not: %v", err)
	}

	if err := errors.Join(os.WriteFile(filepath.Join(folder, "file"), nil, 0o600), os.Mkdir(filepath.Join(folder, "closed"), 0o500), os.Mkdir(filepath.Join(folder, "drop"), 0o300)); err != nil {
		t.Fatal(err)
	}
	f.server.Set(func(w *s3test.Switches) { w.Denies, w.Versions = nil, s3test.Enabled })
	// Who may write into a folder need not be allowed to list it.
	file, err := files.SaveVersion(t.Context(), Saving{At: g.at("a.txt"), Version: "v000002", Folder: inBuiltIn(folder) + "/drop", Name: "a"})
	if err := os.Chmod(filepath.Join(folder, "drop"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err != nil || fullPath(file) != folder+"/drop/a" {
		t.Errorf("a folder that nobody may list: got %q, %v", file, err)
	}
	wantHere(t, "a folder that nobody may list", folder+"/drop", map[string]string{"a": "one"})
	for name, code := range map[string]wire.Code{"gone": wire.CodePathNotFound, "file": wire.CodeNotAFolder, "closed": wire.CodeCannotWrite} {
		if name == "closed" && os.WriteFile(filepath.Join(folder, name, "x"), nil, 0o600) == nil {
			continue // whoever runs the tests may write everywhere
		}
		if _, err := files.SaveVersion(t.Context(), Saving{At: g.at("a.txt"), Version: "v000002", Folder: inBuiltIn(folder) + "/" + name}); wire.CodeOf(err) != code {
			t.Errorf("into %q: got %v", name, err)
		}
	}
}

// What goes wrong on this computer leads to another folder, and does not name the temporary file.
func TestNotSaved(t *testing.T) {
	for _, err := range []error{
		&os.PathError{Op: "write", Path: "/x/.fb-1.partial", Err: syscall.ENOSPC}, &os.LinkError{Op: "rename", Old: "/x/.fb-1.partial", New: "/x/a", Err: syscall.ENOSPC},
	} {
		got, ok := errors.AsType[*wire.Error](notSaved(err))
		if want := "the version cannot be written to this computer: no space left on device; choose another folder"; !ok || got.Code != wire.CodeCannotWrite || got.Details == nil || got.Details.Field != "folder" || got.Message != want {
			t.Errorf("got %+v, want %q", got, want)
		}
	}
}

// An error of the content is no error of the connection, and it is the same each time.
func TestSaveWhatIsDamaged(t *testing.T) {
	t.Parallel()
	const place = ".filebridge-trash/2026-12-23_140322_k3v9/a.txt"
	disk := localDisk(t)
	lens := throughRclone(t, plainCrypt(t, disk))
	lens.write(place, strings.Repeat("0123456789abcdef", 16<<10))
	content, _ := disk.read(place)
	damaged := []byte(content)
	damaged[len(damaged)/2] ^= 1
	disk.write(place, string(damaged))
	folder := filepath.ToSlash(t.TempDir())
	_, err := New(runtime).SaveVersion(t.Context(), Saving{At: lens.at("a.txt"), Version: "e1", Place: place, Folder: inBuiltIn(folder)})
	if wire.CodeOf(err) != wire.CodeRemoteError || !strings.Contains(err.Error(), "nothing was saved: failed to authenticate") {
		t.Errorf("got %v", err)
	}
	wantHere(t, "damaged", folder, map[string]string{})
}

// halfOf makes the server send the first half of a version of a.txt, and then nothing. It returns when that is on this computer, under
// the name that it returns, and end waits for the end of the call.
func halfOf(ctx context.Context, t *testing.T, f *front, files *Files, v Saving, content string) (temp string, end func() error) {
	t.Helper()
	f.answering(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.URL.Path != "/bucket/a.txt" {
			return false
		}
		w.Header().Set("X-Amz-Version-Id", v.Version)
		w.Header().Set("Content-Length", fmt.Sprint(len(content)))
		_, _ = w.Write([]byte(content[:len(content)/2]))
		_ = http.NewResponseController(w).Flush()
		<-t.Context().Done()
		return true
	})
	done := make(chan error, 1)
	go func() { _, err := files.SaveVersion(ctx, v); done <- err }()
	eventually(t, "the half", func() bool {
		names, _ := filepath.Glob(fullPath(v.Folder) + "/.fb-*.partial")
		if len(names) != 1 {
			return len(done) > 0
		}
		temp = names[0]
		info, err := os.Stat(temp)
		return err == nil && info.Size() > 0 || len(done) > 0
	})
	return temp, func() error { return <-done }
}

// Whoever ends a call in which nothing comes any more, no half stays, and the next try gets all of it.
func TestSavingThatStandsStill(t *testing.T) {
	t.Parallel()
	g, f := storeWithFront(t, nil)
	f.server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	content := strings.Repeat("0123456789", 100_000)
	f.server.Put("a.txt", content)
	f.server.Put("a.txt", "")
	for what, quiet := range map[string]time.Duration{"the user stops": time.Hour, "nothing comes any more": time.Second} {
		files, folder := New(runtime), filepath.ToSlash(t.TempDir())
		files.quietFor = quiet
		saving := Saving{At: g.at("a.txt"), Version: "v000001", Folder: inBuiltIn(folder), Name: "a"}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		_, end := halfOf(ctx, t, f, files, saving, content)
		if quiet == time.Hour {
			stop()
		}
		if err := end(); wire.CodeOf(err) != wire.CodeRemoteTimeout {
			t.Errorf("%s: got %v", what, err)
		}
		eventually(t, what+": the half is gone", func() bool { entries, err := os.ReadDir(folder); return err == nil && len(entries) == 0 })
		f.answering(nil)
		if _, err := New(runtime).SaveVersion(t.Context(), saving); err != nil { // which can take longer than a second to begin
			t.Errorf("%s: the next try: %v", what, err)
		}
		wantHere(t, what, folder, map[string]string{"a": content})
	}
}

// Two for the same version have one temporary name. What a crash has left there goes, and a link is not followed.
func TestSaveOneVersionTwice(t *testing.T) {
	t.Parallel()
	g, f := storeWithFront(t, nil)
	f.server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	f.server.Put("a.txt", "one")
	f.server.Put("a.txt", "two")
	files, folder := New(runtime), filepath.ToSlash(t.TempDir())
	saving := Saving{At: g.at("a.txt"), Version: "v000001", Folder: inBuiltIn(folder), Name: "a"}
	ctx, stop := context.WithCancel(t.Context())
	temp, end := halfOf(ctx, t, f, files, saving, "one")
	stop()
	_ = end()

	var running, most atomic.Int32
	f.answering(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && r.URL.Path == "/bucket/a.txt" {
			most.Store(max(most.Load(), running.Add(1)))
			defer running.Add(-1)
			time.Sleep(20 * time.Millisecond) // for the others to come
		}
		return false
	})
	var wait sync.WaitGroup
	for range 4 {
		wait.Go(func() {
			if _, err := files.SaveVersion(t.Context(), saving); err != nil {
				t.Error(err)
			}
		})
	}
	wait.Wait()
	wantHere(t, "four at once", folder, map[string]string{"a": "one", "a (2)": "one", "a (3)": "one", "a (4)": "one"})
	if most.Load() != 1 {
		t.Errorf("%d were at work at the same time", most.Load())
	}
	precious := filepath.Join(t.TempDir(), "precious")
	for what, leave := range map[string]func() error{
		"a half": func() error { return os.WriteFile(temp, []byte("on and much more"), 0o400) },
		"a link": func() error {
			return errors.Join(os.WriteFile(precious, []byte("precious"), 0o600), os.Symlink(precious, temp))
		},
	} {
		if err := leave(); err != nil {
			t.Fatal(err)
		}
		saving.Name = what
		file, err := New(runtime).SaveVersion(t.Context(), saving)
		if content, readErr := os.ReadFile(fullPath(file)); err != nil || readErr != nil || string(content) != "one" {
			t.Errorf("%s: got %q, %v, %v", what, content, err, readErr)
		}
		if _, err := os.Lstat(temp); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s is still there: %v", what, err)
		}
	}
	if content, err := os.ReadFile(precious); err != nil || string(content) != "precious" {
		t.Errorf("behind the link: %q, %v", content, err)
	}
	// The version is gone, so no later try brings anything that could take the place of the half.
	if err := os.WriteFile(temp, []byte("on"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.answering(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && r.URL.Path == "/bucket/a.txt" {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, "<Error><Code>NoSuchVersion</Code></Error>")
			return true
		}
		return false
	})
	if _, err := New(runtime).SaveVersion(t.Context(), saving); wire.CodeOf(err) != wire.CodePathNotFound {
		t.Errorf("a version that is gone: %v", err)
	}
	if _, err := os.Lstat(temp); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the half of a version that is gone is still there: %v", err)
	}
}

// What filebridge has replaced is read from the trash, on every kind of server.
func TestSaveFromTheTrash(t *testing.T) {
	t.Parallel()
	const above, place = "/docs/.filebridge-trash/2026-12-23_140322_k3v9", "docs/.filebridge-trash/2026-12-23_140322_k3v9/a.txt"
	ssh, server := sftpServer(t, testssh.Config{})
	for i := range above {
		if i > 0 && above[i] == '/' {
			server.Mkdir(above[:i])
		}
	}
	server.Mkdir(above)
	for kind, g := range map[string]*target{"this computer": localDisk(t), "SFTP": ssh, "WebDAV": webDAV(t, nil), "FTP": ftpServer(t, ftpConfig{})} {
		g.write(place, "old")
		files, folder := New(runtime), filepath.ToSlash(t.TempDir())
		seen, err := files.Look(t.Context(), g.at(place))
		if err != nil || seen.MTime == nil {
			t.Fatalf("%s: %+v, %v", kind, seen, err)
		}
		was := wire.FileVersion{Size: seen.Size, Time: seen.MTime}
		saving := Saving{At: g.at("docs/a.txt"), Version: "e1", Place: place, Was: was, Folder: inBuiltIn(folder)}
		if file, err := files.SaveVersion(t.Context(), saving); err != nil || filepath.Base(file) != timed("a (%s).txt", *was.Time) {
			t.Errorf("%s: got %q, %v", kind, file, err)
		}
		wantHere(t, kind, folder, map[string]string{timed("a (%s).txt", *was.Time): "old"})
		g.write(place, "something else")
		if _, err := files.SaveVersion(t.Context(), saving); wire.CodeOf(err) != wire.CodeChanged {
			t.Errorf("%s: another content: %v", kind, err)
		}
		saving.Place += ".gone"
		for isUnclear, text := range map[bool]string{false: "not in the trash of filebridge any more", true: "nobody knows yet where this version is"} {
			saving.IsUnclear = isUnclear
			if _, err := files.SaveVersion(t.Context(), saving); (wire.CodeOf(err) != wire.CodePathNotFound || !strings.Contains(err.Error(), text)) && !(kind == "FTP" && err != nil) { // no list of such a server proves that
				t.Errorf("%s, %t: nothing there: %v", kind, isUnclear, err)
			}
		}
		if n := len(here(t, folder)); n != 1 {
			t.Errorf("%s: there are %d files", kind, n)
		}
	}
}

// A program that has a file open goes on writing into it after filebridge has replaced it. What it has written is no old version, also if
// the file is as large as before.
func TestSaveWhatAProgramHasChanged(t *testing.T) {
	everyServer(t, func(t *testing.T, to *target) {
		s := newScene(t, to)
		kept, err := s.replace(t, nil)
		if s.wantReplaced(t, kept, err); t.Failed() {
			return
		}
		folder := filepath.ToSlash(t.TempDir())
		saving := Saving{At: s.u.Target, Version: "e1", Place: s.old.Place, Was: wire.FileVersion{Size: kept.Old.Size, Time: kept.Old.MTime}, Folder: inBuiltIn(folder), Name: "a"}
		if _, err := s.files.SaveVersion(t.Context(), saving); err != nil {
			t.Errorf("nobody has changed it: %v", err)
		}
		if strings.HasSuffix(t.Name(), "/ftp") { // it only has lists for people, and after half a year these say less about the time
			saving.Was.Time, saving.Name = new(kept.Old.MTime.Add(7*time.Hour)), "b"
			if _, err := s.files.SaveVersion(t.Context(), saving); err != nil {
				t.Errorf("the list has lost the hour: %v", err)
			}
			wantHere(t, "both", folder, map[string]string{"a": theOld, "b": theOld})
			return
		}
		s.write(s.place(), strings.Repeat("x", len(theOld)))
		if _, err := s.files.SaveVersion(t.Context(), saving); wire.CodeOf(err) != wire.CodeChanged {
			t.Errorf("another content of the same size: %v", err)
		}
		wantHere(t, "only the old version", folder, map[string]string{"a": theOld})
	})
}

// An FTP server can say when a file was changed and not how large it is. The time counts there too.
func TestSaveWithoutASizeOnFTP(t *testing.T) {
	refuses := func(command, _ string) string {
		if command == "SIZE" {
			return "550 Permission denied."
		}
		return ""
	}
	for name, make := range map[string]func(t testing.TB) *target{
		"ftp":         func(t testing.TB) *target { return ftpServer(t, ftpConfig{hasSizes: true, before: refuses}) },
		"real vsftpd": func(t testing.TB) *target { return realFTP(t, "vsftpd", "cmds_denied=SIZE") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newScene(t, make(t))
			kept, err := s.replace(t, nil)
			if s.wantReplaced(t, kept, err); t.Failed() {
				return
			}
			folder := filepath.ToSlash(t.TempDir())
			saving := Saving{At: s.u.Target, Version: "e1", Place: s.old.Place, Was: wire.FileVersion{Size: kept.Old.Size, Time: kept.Old.MTime}, Folder: inBuiltIn(folder), Name: "a"}
			if _, err := s.files.SaveVersion(t.Context(), saving); err != nil {
				t.Errorf("nobody has changed it: %v", err)
			}
			s.write(s.place(), strings.Repeat("x", len(theOld)))
			if _, err := s.files.SaveVersion(t.Context(), saving); wire.CodeOf(err) != wire.CodeChanged {
				t.Errorf("another content of the same size: %v", err)
			}
			wantHere(t, "only the old version", folder, map[string]string{"a": theOld})
		})
	}
}

// A disk of this computer that has to start first is no silence of the server.
func TestSavingOnASlowDisk(t *testing.T) {
	t.Parallel()
	name := filepath.Join(t.TempDir(), "half")
	if err := os.WriteFile(name, []byte("of before"), 0o600); err != nil {
		t.Fatal(err)
	}
	var said []string
	waits := func(isWaiting bool) {
		content, _ := os.ReadFile(name)
		said = append(said, fmt.Sprintf("%t %s", isWaiting, content))
	}
	old := &oldFile{Reader: strings.NewReader("new"), end: func(err error) error { return err }}
	if err := save(t.Context(), old, name, waits); err != nil || len(said) < 2 || said[0] != "false of before" || said[1] != "true " {
		t.Errorf("got %q, %v", said, err)
	}
}

// cloud answers about versions as we expect it of a Nextcloud 31. Nobody has compared it with one, or with its sources.
type cloud struct {
	*httptest.Server
	mu      sync.Mutex
	content map[string]string // by the address below /remote.php/dav, without the prefix
	time    map[string]time.Time
	isOff   bool              // the part for versions
	isOther bool              // an ownCloud, or something else
	refuses map[string]string // the status of all that it says about these addresses
	asks    []string
	instead func(w http.ResponseWriter, r *http.Request) bool
}

func startCloud(t *testing.T) *cloud {
	c := &cloud{content: map[string]string{}, time: map[string]time.Time{}}
	c.Server = httptest.NewServer(c)
	t.Cleanup(c.Close)
	return c
}

func (c *cloud) put(path, content string, at int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.content[path], c.time[path] = content, time.Unix(at, 0).UTC()
}

func (c *cloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/cloud/remote.php/dav/")
	c.asks = append(c.asks, r.Method+" "+path)
	if c.instead != nil && c.instead(w, r) {
		return
	}
	content, isFile := c.content[path]
	isVersions := strings.HasPrefix(path, "versions/")
	etag := fmt.Sprintf(`"%x"`, content)
	switch {
	case isVersions && c.isOff:
		w.WriteHeader(http.StatusNotFound)
	case r.Method == http.MethodGet && isFile:
		w.Header().Set("ETag", etag)
		http.ServeContent(w, r, "", c.time[path], strings.NewReader(content))
	case r.Method == "PROPFIND" && (isFile || path == "versions/anna b/versions" || path == "versions/anna b/versions/7" || path == "files/anna b/docs"):
		w.WriteHeader(http.StatusMultiStatus)
		fmt.Fprint(w, `<d:multistatus xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns" xmlns:nc="http://nextcloud.org/ns">`)
		one := func(path string) {
			if status := c.refuses[path]; status != "" {
				fmt.Fprintf(w, `<d:response><d:href>%s</d:href><d:propstat><d:prop><d:resourcetype/><d:getcontentlength/><d:getlastmodified/></d:prop><d:status>HTTP/1.1 %s</d:status></d:propstat></d:response>`,
					(&url.URL{Path: "/cloud/remote.php/dav/" + path}).EscapedPath(), status)
				return
			}
			content, isFile := c.content[path]
			own, missing := `<oc:fileid>7</oc:fileid><nc:mount-type></nc:mount-type>`, ""
			if isVersions || c.isOther {
				own, missing = "", `<oc:fileid/><nc:mount-type/>`
			}
			kind := `<d:resourcetype><d:collection/></d:resourcetype>`
			if isFile {
				kind = fmt.Sprintf(`<d:resourcetype/><d:getcontentlength>%d</d:getcontentlength><d:getetag>"%x"</d:getetag>`, len(content), content)
			}
			fmt.Fprintf(w, `<d:response><d:href>%s</d:href><d:propstat><d:prop>%s%s<d:getlastmodified>%s</d:getlastmodified></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat><d:propstat><d:prop>%s</d:prop><d:status>HTTP/1.1 404 Not Found</d:status></d:propstat></d:response>`,
				(&url.URL{Path: "/cloud/remote.php/dav/" + path}).EscapedPath(), own, kind, c.time[path].Format(http.TimeFormat), missing)
		}
		one(path)
		if r.Header.Get("Depth") == "1" {
			for name := range c.content {
				if strings.HasPrefix(name, path+"/") {
					one(name)
				}
			}
		}
		fmt.Fprint(w, `</d:multistatus>`)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (c *cloud) connect(t *testing.T, address, vendor string) *target {
	return &target{id: connect(t, "webdav", "docs", map[string]string{"url": c.URL + address, "vendor": vendor})}
}

func TestVersionsOfNextcloud(t *testing.T) {
	t.Parallel()
	c := startCloud(t)
	g := c.connect(t, "/cloud/remote.php/dav/files/anna%20b/", "nextcloud")
	const file, versions = "files/anna b/docs/ışık.txt", "versions/anna b/versions/7/"
	c.put(file, "now", 1_700_000_300)
	c.put(versions+"1700000300", "now", 1_700_000_300) // from version 26 on
	c.put(versions+"1700000100", "one", 1_700_000_100)
	c.put(versions+"1700000200", "", 1_700_000_200)
	files, folder := New(runtime), filepath.ToSlash(t.TempDir())
	at := g.at("ışık.txt")
	got, err := files.Versions(t.Context(), at)
	wantListed(t, "Nextcloud", got, err, "6e6f77 3 current", "1700000200 0", "1700000100 3")
	if !got.Complete || got.Kept != wire.VersionsKept || got.Days != nil || got.Refused != nil {
		t.Errorf("got %+v", got)
	}
	want := map[string]string{}
	for i, content := range []string{"now", "", "one"} {
		v := got.Versions[i]
		want[timed("ışık (%s).txt", *v.Time)] = content
		if _, err := files.SaveVersion(t.Context(), Saving{At: at, Version: v.ID, Folder: inBuiltIn(folder)}); err != nil {
			t.Errorf("%s: %v", v.ID, err)
		}
	}
	wantHere(t, "all versions", folder, want)

	// The first of two contents of the same second is an old version, and not the one of now.
	c.put(versions+"1700000300", "older", 1_700_000_300)
	got, err = files.Versions(t.Context(), at)
	wantListed(t, "two of one second", got, err, "6e6f77 3 current", "1700000300 5", "1700000200 0", "1700000100 3")

	// Nobody may believe that the list is whole without one about which the server refuses to say anything. One that has gone since is none.
	c.refuses = map[string]string{versions + "1700000100": "403 Forbidden", versions + "1700000200": "404 Not Found"}
	got, err = files.Versions(t.Context(), at)
	wantListed(t, "one that is refused", got, err, "6e6f77 3 current", "1700000300 5", "1700000100 without a time")
	c.refuses = nil

	// The start of 1970 is no time, and two unknown times are not the same one.
	c.put("files/anna b/docs/b.txt", "now", 0)
	c.put(versions+"1700000300", "one", 0)
	got, err = files.Versions(t.Context(), g.at("b.txt"))
	wantListed(t, "without times", got, err, "6e6f77 3 current without a time", "1700000200 0", "1700000100 3", "1700000300 3 without a time")
	if file, err := files.SaveVersion(t.Context(), Saving{At: g.at("b.txt"), Version: "1700000300", Folder: inBuiltIn(t.TempDir())}); err != nil || filepath.Base(file) != "b.txt" {
		t.Errorf("without a time: got %q, %v", file, err)
	}

	for what, test := range map[string]struct {
		version string
		before  func()
		code    wire.Code
	}{
		"the rules have deleted it": {"1600000000", nil, wire.CodePathNotFound},
		"an address":                {"../../../files/anna b/docs/ışık.txt", nil, wire.CodePathNotFound},
		"saved since then":          {"6e6f77", func() { c.put(file, "new", 1_700_000_400) }, wire.CodePathNotFound},
		"the page of a proxy": {"1700000100", func() {
			c.instead = func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method == http.MethodGet {
					fmt.Fprint(w, "<html>Sign in</html>")
				}
				return r.Method == http.MethodGet
			}
		}, wire.CodeChanged},
	} {
		if test.before != nil {
			test.before()
		}
		if _, err := files.SaveVersion(t.Context(), Saving{At: at, Version: test.version, Folder: inBuiltIn(folder)}); wire.CodeOf(err) != test.code {
			t.Errorf("%s: got %v, want %s", what, err, test.code)
		}
		c.mu.Lock()
		c.instead = nil
		c.mu.Unlock()
	}
	wantHere(t, "after refusals", folder, want)

	c.isOff = true
	got, err = files.Versions(t.Context(), at)
	wantListed(t, "without that part", got, err, "6e6577 3 current")
	if got.Kept != wire.VersionsNotKept {
		t.Errorf("got %+v", got)
	}
	if _, err := files.Versions(t.Context(), g.at("gone.txt")); wire.CodeOf(err) != wire.CodePathNotFound {
		t.Errorf("a file that is not there: %v", err)
	}
	if _, err := files.Versions(t.Context(), c.connect(t, "/cloud/remote.php/dav/files/anna%20b/", "nextcloud").at("../docs")); err == nil {
		t.Error("a path that leads out has versions")
	}
	c.isOther = true
	for address, text := range map[string]string{"/cloud/remote.php/dav/files/anna%20b/": "only ask S3 and Nextcloud", "/cloud/remote.php/webdav/": "/remote.php/dav/files/USER", "/dav/": "only ask S3 and Nextcloud"} {
		if got, err := files.Versions(t.Context(), c.connect(t, address, "other").at("ışık.txt")); err != nil || got.Refused == nil || !strings.Contains(got.Refused.Message, text) {
			t.Errorf("%s: got %+v, %v", address, got, err)
		}
	}
}
