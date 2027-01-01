package rcl

import (
	"bufio"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/accounting"
	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/fs/fserrors"
)

func davMember(href, status string) string {
	return `<response><href>` + href + `</href><propstat><status>HTTP/1.1 ` + status +
		`</status><prop><getcontentlength>4</getcontentlength></prop></propstat></response>`
}

// davRefusal is an entry with a status instead of properties, which is also correct.
func davRefusal(href, status string) string {
	return `<response><href>` + href + `</href><status>HTTP/1.1 ` + status + `</status></response>`
}

const davFolder = `<response><href>/dav/%s</href><propstat><status>HTTP/1.1 200 OK</status>` +
	`<prop><resourcetype><collection/></resourcetype></prop></propstat></response>`

func TestWebDAVLeavesNothingOut(t *testing.T) {
	r, s := testRuntime(t, nil)
	folders := map[string]string{
		"all/":     davMember("/dav/all/a.txt", "200 OK") + davMember("/dav/all/b.txt", "200 OK"),
		"some/":    davMember("/dav/some/a.txt", "200 OK") + davMember("/dav/some/b.txt", "403 Forbidden") + davMember("/dav/some/c.txt", "500 Oh no"),
		"none/":    davMember("/dav/none/a.txt", "403 Forbidden"),
		"broken/":  davMember("/dav/broken/a.txt", "500 Oh no"),
		"outside/": davMember("/dav/outside/a.txt", "200 OK") + davMember("/elsewhere/b.txt", "200 OK"),
		"empty/":   "",
		"refused/": davMember("/dav/refused/a.txt", "200 OK") + davRefusal("/dav/refused/secret/", "403 Forbidden") + davMember("/dav/refused/z.txt", "200 OK"),
		"short/":   davMember("/dav/short/a.txt", "200 OK") + davMember("/dav/short/z.txt", "200 OK") + davRefusal("/dav/short/", "507 Insufficient Storage"),
		"closed/":  davRefusal("/dav/closed/", "403 Forbidden"),
		"both/":    strings.Replace(davMember("/dav/both/a.txt", "200 OK"), "<propstat>", "<status>HTTP/1.1 200 OK</status><propstat>", 1),
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if path, ok := strings.CutPrefix(r.URL.Path, "/moved/"); ok {
			http.Redirect(w, r, "/dav/"+path, http.StatusTemporaryRedirect)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/dav/")
		members, ok := folders[name]
		if !ok && name != "" || r.Header.Get("Depth") != "1" {
			http.NotFound(w, r)
			return
		}
		if name == "" {
			members = davMember("/dav/secret/", "403 Forbidden") + davMember("/dav/a.txt", "200 OK")
		}
		w.WriteHeader(http.StatusMultiStatus)
		fmt.Fprintf(w, `<multistatus xmlns="DAV:">`+davFolder+`%s</multistatus>`, name, members)
	}))
	defer server.Close()
	s.add("c_dav", "webdav", map[string]string{"url": server.URL + "/dav", "vendor": "other"})
	s.add("c_moved", "webdav", map[string]string{"url": server.URL + "/moved", "vendor": "other"})
	list := func(id, path string) (wire.Listing, error) { return r.List(t.Context(), id, path) }

	if l, err := list("c_dav", "all"); err != nil || !l.Complete || l.Lost != "" || len(l.Entries) != 2 {
		t.Errorf("all: %+v, %v", l, err)
	}
	if l, err := list("c_dav", "empty"); err != nil || !l.Complete || len(l.Entries) != 0 {
		t.Errorf("empty: %+v, %v", l, err)
	}
	for _, path := range []string{"some", "outside", ""} {
		l, err := list("c_dav", path)
		if err != nil || l.Complete || l.Lost == "" || len(l.Warnings) != 1 || !slices.Equal(names(l), []string{"a.txt"}) {
			t.Errorf("%q: %+v, %v", path, l, err)
		}
	}
	for _, path := range []string{"refused", "short"} {
		l, err := list("c_dav", path)
		if err != nil || l.Complete || l.Lost == "" || len(l.Warnings) != 1 || !slices.Equal(names(l), []string{"a.txt", "z.txt"}) {
			t.Errorf("%q: %+v, %v", path, l, err)
		}
	}
	if l, err := list("c_dav", "both"); err != nil || !l.Complete || len(l.Entries) != 1 {
		t.Errorf("a status that is no error, and properties: %+v, %v", l, err)
	}
	_, err := list("c_dav", "refused/secret") // not a file
	wantCode(t, err, wire.CodeRemoteError)
	for _, path := range []string{"none", "closed"} {
		_, err := list("c_dav", path)
		wantCode(t, err, wire.CodeRemoteDenied)
	}
	_, err = list("c_dav", "broken")
	wantCode(t, err, wire.CodeRemoteError)
	// The server says 404, but its list of the folder above has an entry that rclone drops.
	_, err = list("c_dav", "secret")
	wantCode(t, err, wire.CodeRemoteError)
	// All addresses are outside of the folder that rclone has asked for.
	_, err = list("c_moved", "all")
	wantCode(t, err, wire.CodeRemoteError)
}

// pages are answers that are no list of files: what a web server, a login page or a broken
// server says. The first is correct XML, the second is not.
var pages = map[string]string{
	"tidy page":   `<!DOCTYPE html><html><head><meta charset="utf-8"/><title>Console</title></head><body><div id="root"></div></body></html>`,
	"sloppy page": `<!doctype html><html><head><meta charset="utf-8"><title>Sign in</title></head><body><form><input name=user><br></form></body></html>`,
	"error":       `<?xml version="1.0"?><d:error xmlns:d="DAV:"><d:message>no</d:message></d:error>`,
	"empty":       ``,
	"no members":  `<d:multistatus xmlns:d="DAV:"/>`,
}

// A wrong address or a sign-in that has expired must not look like an empty folder.
func TestWebPageIsNoList(t *testing.T) {
	r, s := testRuntime(t, nil)
	var page string
	var redirect bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if redirect && r.URL.Path != "/login" {
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, page)
	}))
	defer server.Close()
	s.add("c_dav", "webdav", map[string]string{"url": server.URL, "vendor": "other"})
	s.add("c_s3", "s3", map[string]string{
		"provider": "Minio", "endpoint": server.URL, "access_key_id": "key-id-1", "secret_access_key": "key-secret-1",
	})
	for name, text := range pages {
		for _, redirect = range []bool{false, true} {
			page = text
			for _, id := range []string{"c_dav", "c_s3"} {
				if id == "c_dav" && text == "" {
					continue // an error to rclone itself, which repeats the question for seconds
				}
				for _, path := range []string{"", "folder", "folder/sub"} {
					l, err := r.List(t.Context(), id, path)
					if err == nil {
						t.Errorf("%s, redirect %t, %s, path %q: %+v", name, redirect, id, path, l)
						continue
					}
					wantCode(t, err, wire.CodeRemoteError)
				}
			}
		}
	}
}

// A small answer can unpack to gigabytes, and a transfer that waits would ask for it again after each start of the engine.
func TestListWithoutAnEnd(t *testing.T) {
	before := maxList
	maxList = 1 << 20
	t.Cleanup(func() { maxList = before })
	r, s := testRuntime(t, nil)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		var body io.Writer = w
		if r.Method == "PROPFIND" { // the library for S3 does not unpack anything
			w.Header().Set("Content-Encoding", "gzip")
			body = gzip.NewWriter(w)
		}
		for blanks := make([]byte, 1<<20); r.Context().Err() == nil; {
			if _, err := body.Write(blanks); err != nil {
				return
			}
		}
	}))
	defer server.Close()
	s.add("c_dav", "webdav", map[string]string{"url": server.URL, "vendor": "other"})
	s.add("c_s3", "s3", map[string]string{
		"provider": "Minio", "endpoint": server.URL, "access_key_id": "key-id-1", "secret_access_key": "key-secret-1",
	})
	for _, id := range []string{"c_dav", "c_s3"} {
		requests.Store(0)
		_, err := r.List(t.Context(), id, "folder")
		if e := wantCode(t, err, wire.CodeRemoteError); !strings.Contains(e.Message, "more than 1.05 MB") {
			t.Errorf("%s: %v", id, err)
		}
		if n := requests.Load(); n > 2 { // one of them can be about the folder itself
			t.Errorf("%s: asked %d times", id, n)
		}
	}
}

// Some servers ignore the request to encode names. rclone then drops what it cannot decode,
// and changes names with a plus or a percent sign.
// If the address already contains the bucket, the question for the buckets gets the files of
// that bucket, and rclone finds no bucket in it.
func TestS3AnswersTheOtherQuestion(t *testing.T) {
	r, s := testRuntime(t, nil)
	files := `<ListBucketResult><EncodingType>url</EncodingType><Contents><Key>a.jpg</Key><Size>1</Size></Contents></ListBucketResult>`
	buckets := `<ListAllMyBucketsResult><Buckets><Bucket><Name>photos</Name></Bucket></Buckets></ListAllMyBucketsResult>`
	for id, answer := range map[string]string{"c_files": files, "c_buckets": buckets} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, answer)
		}))
		defer server.Close()
		s.add(id, "s3", map[string]string{
			"provider": "Minio", "endpoint": server.URL + "/photos", "access_key_id": "key-id-1", "secret_access_key": "key-secret-1",
		})
	}
	for id, path := range map[string]string{"c_files": "", "c_buckets": "photos"} {
		l, err := r.List(t.Context(), id, path)
		if err == nil {
			t.Errorf("%s: %+v", id, l)
			continue
		}
		wantCode(t, err, wire.CodeRemoteError)
	}
	for id, path := range map[string]string{"c_files": "photos", "c_buckets": ""} {
		if l, err := r.List(t.Context(), id, path); err != nil || len(l.Entries) != 1 || !l.Complete {
			t.Errorf("the right answer for %s: %+v, %v", id, l, err)
		}
	}
}

func TestS3LeavesNothingOut(t *testing.T) {
	r, s := testRuntime(t, nil)
	contents := map[string]string{
		"good":  `<EncodingType>url</EncodingType><Contents><Key>a%2Bb.txt</Key><Size>1</Size></Contents><CommonPrefixes><Prefix>sub%2F</Prefix></CommonPrefixes>`,
		"some":  `<Contents><Key>a.txt</Key><Size>1</Size></Contents><Contents><Key>100%.txt</Key><Size>1</Size></Contents>`,
		"none":  `<CommonPrefixes><Prefix>100%/</Prefix></CommonPrefixes>`,
		"plain": `<Contents><Key>a.txt</Key><Size>1</Size></Contents>`,
		"other": `<Contents><Key>a+b.txt</Key><Size>1</Size></Contents><CommonPrefixes><Prefix>c+d/</Prefix></CommonPrefixes>`,
		"empty": ``,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		if key != "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fmt.Fprint(w, `<ListBucketResult><IsTruncated>false</IsTruncated>`+contents[bucket]+`</ListBucketResult>`)
	}))
	defer server.Close()
	s.add("c_s3", "s3", map[string]string{
		"provider": "Minio", "endpoint": server.URL, "access_key_id": "key-id-1", "secret_access_key": "key-secret-1",
	})
	list := func(bucket string) (wire.Listing, error) { return r.List(t.Context(), "c_s3", bucket) }
	if l, err := list("good"); err != nil || !l.Complete || l.Lost != "" || !slices.Equal(names(l), []string{"a+b.txt", "sub"}) {
		t.Errorf("good: %+v, %v", l, err)
	}
	if l, err := list("empty"); err != nil || !l.Complete || len(l.Entries) != 0 {
		t.Errorf("empty: %+v, %v", l, err)
	}
	if l, err := list("plain"); err != nil || !l.Complete || len(l.Entries) != 1 {
		t.Errorf("names that mean the same in both forms: %+v, %v", l, err)
	}
	if l, err := list("other"); err != nil || l.Complete || l.Lost == "" || !strings.Contains(l.Warnings[0], "2 names") {
		t.Errorf("other: %+v, %v", l, err)
	}
	if l, err := list("some"); err != nil || l.Complete || l.Lost == "" || len(l.Warnings) != 1 || !slices.Equal(names(l), []string{"a.txt"}) {
		t.Errorf("some: %+v, %v", l, err)
	}
	_, err := list("none")
	wantCode(t, err, wire.CodeRemoteError)
}

// ftpServer sends an empty list for a folder that it cannot open, and only the text of the
// answer says that something went wrong.
func ftpServer(t *testing.T, folders map[string]string) net.Listener {
	control := listen(t)
	go func() {
		for {
			c, err := control.Accept()
			if err != nil {
				return
			}
			go serveFTPLists(c, func(list net.Conn, folder string) { _, _ = io.WriteString(list, folders[folder]) })
		}
	}()
	return control
}

// serveFTPLists serves one connection to an FTP server that has only lists.
func serveFTPLists(c net.Conn, send func(list net.Conn, folder string)) {
	defer func() { _ = c.Close() }()
	data, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return
	}
	defer testssh.CloseForGood(data)
	folder := "/"
	say := func(format string, args ...any) { fmt.Fprintf(c, format+"\r\n", args...) }
	say("220 ready")
	for lines := bufio.NewScanner(c); lines.Scan(); {
		command, argument, _ := strings.Cut(lines.Text(), " ")
		switch command {
		case "USER":
			say("331 password")
		case "PASS":
			say("230 logged in")
		case "TYPE", "OPTS", "NOOP":
			say("200 ok")
		case "CWD":
			folder = argument
			say("250 ok")
		case "PWD":
			say("257 \"%s\" is where you are", strings.ReplaceAll(folder, `"`, `""`))
		case "EPSV":
			say("229 (|||%d|)", data.Addr().(*net.TCPAddr).Port)
		case "LIST":
			list, err := data.Accept()
			if err != nil {
				return
			}
			say("150 here it comes")
			if argument == "" || argument == "." {
				argument = folder
			}
			send(list, argument)
			_ = list.Close()
			say("226 Transfer done (but failed to open directory).")
		default:
			say("502 unknown")
		}
	}
}

func TestFTPListsProveNothing(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := ftpServer(t, map[string]string{
		"/": "drwx------    2 0        0            4096 Dec 01  2020 secret\r\n" +
			"-rw-r--r--    1 0        0             209 Dec 01  2020 ok.txt\r\n" +
			"-rw-r--r--    1 0        0             209 Dec 01  209 strange-date.txt\r\n",
	})
	host, port, _ := net.SplitHostPort(server.Addr().String())
	s.add("c_ftp", "ftp", map[string]string{"host": host, "port": port, "user": "u", "pass": obscure.MustObscure("ftp-pass-1")})
	l, err := r.List(t.Context(), "c_ftp", "")
	if err != nil || l.Complete || l.Lost != "" || len(l.Warnings) != 1 || !slices.Equal(names(l), []string{"ok.txt", "secret"}) {
		t.Errorf("root: %+v, %v", l, err)
	}
	if l, err := r.List(t.Context(), "c_ftp", "secret"); err != nil || l.Complete || l.Lost != "" || len(l.Entries) != 0 {
		t.Errorf("a folder that the server cannot open: %+v, %v", l, err)
	}
	_, err = r.List(t.Context(), "c_ftp", "strange-date.txt")
	wantCode(t, err, wire.CodeRemoteError)
	_, err = r.List(t.Context(), "c_ftp", "ok.txt")
	wantCode(t, err, wire.CodeNotAFolder)
}

func TestOptionsThatHideEntries(t *testing.T) {
	r, s := testRuntime(t, nil)
	root := t.TempDir()
	write(t, root, "file.txt")
	server := trustedServer(t, s, "c_ssh", testssh.Config{Dir: root})
	ssh, _ := s.Connection("c_ssh")
	for _, test := range []struct {
		typ, name string
		options   map[string]string
	}{{"local", "one_file_system", nil}, {"sftp", "skip_links", ssh.Options}} {
		for value, complete := range map[string]bool{"true": false, "1": false, "false": true} {
			options := map[string]string{test.name: value}
			maps.Copy(options, test.options)
			c := store.Connection{ID: "c_hiding", Type: test.typ, Options: options}
			if test.typ == "local" {
				c.Root = root
			}
			_ = s.Add(c)
			r.Invalidate(c.ID)
			l, err := r.List(t.Context(), c.ID, "")
			if err != nil || l.Complete != complete || l.Lost != "" || len(l.Entries) != 1 {
				t.Errorf("%s with %s=%s: %+v, %v", test.typ, test.name, value, l, err)
			}
		}
	}
	server.Close()
	// The reason is found through a wrapper too.
	s.add("c_top", "alias", map[string]string{"remote": ":local,one_file_system=true:" + root})
	if l, err := r.List(t.Context(), "c_top", ""); err != nil || l.Complete {
		t.Errorf("below an alias: %+v, %v", l, err)
	}
	for provider, names := range hidingOptions {
		ri, err := fs.Find(provider)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range names {
			if ri.Options.Get(name) == nil {
				t.Errorf("%s has no option %s", provider, name)
			}
		}
	}
}

// recordingFs is a backend that, like local, records an error and returns no entries.
func recordingFs(whileListing func()) *fakeFs {
	f := &fakeFs{}
	f.features.ListP = func(ctx context.Context, _ string, _ fs.ListRCallback) error {
		whileListing()
		_ = accounting.Stats(ctx).Error(os.ErrPermission)
		return nil
	}
	return f
}

// rclone keeps a limited number of statistics groups and drops the oldest, even one that
// is in use.
func TestRecordedErrorsSurviveOtherCalls(t *testing.T) {
	r, _ := testRuntime(t, nil)
	useStats := func(ctx context.Context) { accounting.Stats(ctx).GetErrors() }
	for name, others := range map[string]func(){
		"many calls at once": func() {
			var ready, done sync.WaitGroup
			leave := make(chan struct{})
			for range 1500 {
				ready.Add(1)
				done.Go(func() {
					_ = r.Do(t.Context(), func(ctx context.Context) error {
						useStats(ctx)
						ready.Done()
						<-leave
						return nil
					})
				})
			}
			ready.Wait()
			close(leave)
			done.Wait()
		},
		"many calls one after the other": func() {
			for range 1500 {
				_ = r.Do(t.Context(), func(ctx context.Context) error { useStats(ctx); return nil })
			}
		},
	} {
		err := r.Do(t.Context(), func(ctx context.Context) error {
			l, err := listFolder(ctx, recordingFs(others), "")
			if err == nil {
				t.Errorf("%s: an unreadable folder became %+v", name, l)
			}
			return err
		})
		wantCode(t, err, wire.CodeRemoteDenied)
	}
}

func TestFinishedCallsLeaveNoStatistics(t *testing.T) {
	r, _ := testRuntime(t, nil)
	var group string
	var stats *accounting.StatsInfo
	err := r.Do(t.Context(), func(ctx context.Context) error {
		group, _ = accounting.StatsGroupFromContext(ctx)
		stats = accounting.Stats(ctx)
		return runNestedJob(ctx, func(ctx context.Context) error { // must not end the group
			return accounting.Stats(ctx).Error(errors.New("recorded"))
		})
	})
	if err == nil || group == "" || stats.GetErrors() != 0 {
		t.Fatalf("group %q, error %v, %d errors", group, err, stats.GetErrors())
	}
	if accounting.StatsGroup(t.Context(), group) == stats {
		t.Error("the statistics of a finished call are still there")
	}
}

func TestInternetArchiveCannotListItems(t *testing.T) {
	r, s := testRuntime(t, nil)
	s.add("c_ia", "internetarchive", map[string]string{"front_endpoint": "http://" + closedPort(t)})
	_, err := r.List(t.Context(), "c_ia", "")
	if e := wantCode(t, err, wire.CodeRemoteError); !strings.Contains(e.Message, "cannot list its items") {
		t.Error(e)
	}
	_, err = r.List(t.Context(), "c_ia", "item") // this one does ask
	wantCode(t, err, wire.CodeRemoteUnreachable)
}

func TestPathOnDisk(t *testing.T) {
	r, s := testRuntime(t, nil)
	root := t.TempDir()
	write(t, root, "file")
	// With this encoding, a colon is another character on the disk.
	s.add("c_top", "alias", map[string]string{"remote": `:local,encoding="Slash,Colon":` + filepath.ToSlash(root)})
	err := r.use(t.Context(), "c_top", func(ctx context.Context, f fs.Fs) error {
		if err := os.Symlink("nowhere", filepath.Join(root, "a：b")); err != nil {
			t.Skip(err)
		}
		if err := hiddenByLocal(f, "a:b"); err == nil {
			t.Error("the link was not found")
		}
		if err := hiddenByLocal(f, "a:c"); err != nil {
			t.Error(err)
		}
		if runtime.GOOS == "windows" { // which says that nothing is below a file
			return nil
		}
		err := hiddenByLocal(f, "file/below") // the system says neither yes nor no
		if e := wantCode(t, err, wire.CodeRemoteError); !strings.Contains(e.Message, "cannot tell") {
			t.Error(e)
		}
		return nil
	})
	if err != nil {
		t.Error(err)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestKeepTarget(t *testing.T) {
	answer := func(status int, err error) http.RoundTripper {
		return keepTarget{roundTrip(func(r *http.Request) (*http.Response, error) {
			if got := r.Header.Get("Overwrite"); got != "" && got != "F" {
				t.Errorf("the server gets %q", got)
			}
			if err != nil {
				return nil, err
			}
			return &http.Response{StatusCode: status, Status: http.StatusText(status), Body: http.NoBody}, nil
		})}
	}
	send := func(method, overwrite string, to http.RoundTripper) (*DAVMove, error) {
		ctx, watched := WatchMove(t.Context())
		r, err := http.NewRequestWithContext(ctx, method, "http://127.0.0.1/a", nil)
		if err != nil {
			t.Fatal(err)
		}
		if overwrite != "" {
			r.Header.Set("Overwrite", overwrite)
		}
		_, err = to.RoundTrip(r)
		return watched, err
	}
	for status, known := range map[int]int{
		201: 201, 204: 204, 307: 307, 403: 403, 404: 404, 412: 412, 501: 501, 301: 301, 302: 302, 303: 303,
		207: 0, 423: 0, 425: 0, 429: 0, 500: 0, 502: 0, 503: 0, 504: 0, 507: 0, 509: 0,
	} {
		watched, err := send("MOVE", "T", answer(status, nil))
		got, isSent := watched.Answer()
		if got != known || !isSent {
			t.Errorf("%d: the answer is %d, %t", status, got, isSent)
		}
		isError := known == 0 || status >= 301 && status <= 303 // the rest is up to rclone
		if (err != nil) != isError || isError && (fserrors.ShouldRetry(err) || httpStatus(err) != status) {
			t.Errorf("%d: %v", status, err)
		}
		// These are not ours: a copy, and the last step of an upload in parts.
		for _, other := range [][2]string{{"COPY", "T"}, {"MOVE", ""}} {
			if _, err := send(other[0], other[1], answer(status, nil)); err != nil {
				t.Errorf("%q, %d: %v", other, status, err)
			}
		}
	}
	reset := &net.OpError{Op: "read", Err: syscall.ECONNRESET}
	watched, err := send("MOVE", "T", answer(0, reset))
	if got, isSent := watched.Answer(); got != 0 || !isSent || fserrors.ShouldRetry(err) || !errors.Is(err, syscall.ECONNRESET) {
		t.Errorf("a lost answer: %d, %t, %v", got, isSent, err)
	}
	refused := &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}
	watched, err = send("MOVE", "T", answer(0, refused))
	if _, isSent := watched.Answer(); isSent || err != refused {
		t.Errorf("no connection: %t, %v", isSent, err)
	}
}
