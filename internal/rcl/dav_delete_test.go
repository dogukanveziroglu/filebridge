package rcl

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/obscure"
)

// The address, the login and the headers are those that rclone itself would send.
func TestDeleteOnDAVLikeRclone(t *testing.T) {
	r, s := testRuntime(t, nil)
	type request struct{ address, login, own string }
	var mu sync.Mutex
	var got []request
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PROPFIND" {
			if strings.HasSuffix(r.URL.Path, "/ö") { // otherwise the root of the connection would be a file
				http.NotFound(w, r)
				return
			}
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = io.WriteString(w, `<multistatus xmlns="DAV:">`+davMember("/file", "200 OK")+`</multistatus>`)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		got = append(got, request{r.RequestURI, r.Header.Get("Authorization"), r.Header.Get("X-Own")})
		if skips := r.Header.Get("X-NC-Skip-Trashbin") == "true"; r.Method != http.MethodDelete || skips != (len(got) == 2) {
			t.Errorf("%d is %s, and skips the trash: %v", len(got), r.Method, skips)
		}
	}))
	defer server.Close()
	const path = `docs/ü & 100% ?#"; ～`
	for i, encoding := range []string{"", "None", "Slash,Question,Hash,Percent,LtGt,BackSlash"} {
		id := fmt.Sprintf("c_dav%d", i)
		options := map[string]string{
			"url": server.URL + "/dav/files", "vendor": "other", "user": "u", "pass": obscure.MustObscure("dav-pass-1"), "headers": "X-Own,yes",
		}
		if encoding != "" {
			options["encoding"] = encoding
		}
		if err := s.Add(store.Connection{ID: id, Label: id, Type: "webdav", Root: "some root/ö", Options: options}); err != nil {
			t.Fatal(err)
		}
		got = nil
		err := r.UseSoon(t.Context(), id, func(ctx context.Context, b *Backend) error {
			o, err := b.Fs.NewObject(ctx, path)
			if err == nil {
				err = o.Remove(ctx)
			}
			if err != nil {
				return err
			}
			_, err = b.DeleteOnDAV(ctx, path)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || got[0] != got[1] || got[0].login == "" || got[0].own == "" {
			t.Errorf("encoding %q: rclone sends the first, and we the second: %q", encoding, got)
		}
	}
}

func TestDeleteOnDAVStatus(t *testing.T) {
	r, s := testRuntime(t, nil)
	var status atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			t.Errorf("%s follows a redirect", r.Method)
		}
		if status.Load() == 0 {
			panic(http.ErrAbortHandler)
		}
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(int(status.Load()))
	}))
	s.add("c_dav", "webdav", map[string]string{"url": server.URL, "vendor": "other"})
	send := func() (got int, err error) {
		useErr := r.UseSoon(t.Context(), "c_dav", func(ctx context.Context, b *Backend) error {
			got, err = b.DeleteOnDAV(ctx, "a")
			return nil
		})
		if useErr != nil {
			t.Fatal(useErr)
		}
		return got, err
	}
	for _, want := range []int{200, 201, 204, 207, 301, 302, 307, 403, 404, 409, 423, 500, 502, 503, 504, 524, 0} {
		status.Store(int32(want))
		got, err := send()
		if want/100 == 2 && want != 207 {
			if got != http.StatusOK || err != nil {
				t.Errorf("%d: %d, %v", want, got, err)
			}
			continue
		}
		if got != want || err == nil || WasNotSent(err) {
			t.Errorf("%d: %d, %v", want, got, err)
		}
		// A gateway that gives up says nothing about the file.
		if isTemporary := want == 502 || want == 504 || want == 524; isTemporary && wire.CodeOf(err) != wire.CodeRemoteTimeout {
			t.Errorf("%d: %v", want, err)
		}
	}
	server.Close()
	if got, err := send(); got != 0 || !WasNotSent(err) {
		t.Errorf("no server: %d, %v", got, err)
	}
	s.add("c_local", "local", nil)
	err := r.UseSoon(t.Context(), "c_local", func(ctx context.Context, b *Backend) error {
		_, err := b.DeleteOnDAV(ctx, "a")
		return err
	})
	if err == nil {
		t.Error("the local disk is no WebDAV server")
	}
}

func TestDAVServer(t *testing.T) {
	r, s := testRuntime(t, nil)
	const apache = "<http://apache.org/dav/propset/fs/1>"
	nextcloud := []string{"1, 3, extended-mkcol, access-control, nextcloud-checksum-update"}
	version := func(number string) string {
		return `{"installed":true,"maintenance":false,"version":"` + number + `","versionstring":"x","productname":"Our cloud"}`
	}
	for name, test := range map[string]struct {
		marks      []string
		status     int    // of OPTIONS
		says       string // status.php
		saysStatus int    // the same
		address    string // or that of a Nextcloud
		want       DAVServer
		code       wire.Code // cannot_erase if there is no server
	}{
		"apache":                      {marks: []string{"1,2", apache}, want: ApacheDAV},
		"apache behind a proxy":       {marks: []string{"1,2, " + apache}, want: ApacheDAV},
		"only subversion":             {marks: []string{"1,2", "<http://subversion.tigris.org/xmlns/dav/svn/depth>"}},
		"nextcloud 34":                {marks: nextcloud, says: version("34.0.0.12"), want: NextcloudDAV},
		"nextcloud 31.0.0":            {marks: nextcloud, says: version("31.0.0.18"), want: NextcloudDAV},
		"nextcloud 30.0.6":            {marks: nextcloud, says: version("30.0.6.2"), want: NextcloudDAV},
		"nextcloud 30.0.5":            {marks: nextcloud, says: version("30.0.5.1")},
		"nextcloud 29.0.12":           {marks: nextcloud, says: version("29.0.12.1"), want: NextcloudDAV},
		"nextcloud 29.0.11":           {marks: nextcloud, says: version("29.0.11.1")},
		"nextcloud 28":                {marks: nextcloud, says: version("28.0.14.1")},
		"nextcloud without a version": {marks: nextcloud, says: version("")},
		"nextcloud with a word":       {marks: nextcloud, says: version("32.x")},
		"nextcloud behind a login":    {marks: nextcloud, says: "<html>Sign in</html>"},
		"nextcloud that hides it":     {marks: nextcloud, saysStatus: 404},
		"nextcloud elsewhere":         {marks: nextcloud, says: version("34.0.0.12"), address: "/files"},
		"nextcloud without time":      {marks: nextcloud, saysStatus: 503, code: wire.CodeRemoteUnreachable},
		"nextcloud behind a gateway":  {marks: nextcloud, saysStatus: 502, code: wire.CodeRemoteTimeout},
		"go":                          {marks: []string{"1, 2"}},
		"nothing":                     {},
		"no OPTIONS":                  {marks: []string{apache}, status: 405},
		"another place":               {marks: []string{apache}, status: 307},
		"no login":                    {status: 401, code: wire.CodeRemoteAuthFailed},
		"no time":                     {status: 503, code: wire.CodeRemoteUnreachable},
		"no idea":                     {status: 500, code: wire.CodeRemoteError},
	} {
		t.Run(name, func(t *testing.T) {
			address := cmp.Or(test.address, "/cloud/remote.php/dav/files/me")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				status := test.status
				switch r.Method + " " + r.URL.Path {
				case "OPTIONS " + address + "/trash/":
					w.Header()["Dav"] = test.marks
				case "GET /cloud/status.php":
					status = test.saysStatus
				default:
					t.Errorf("%s %s was sent", r.Method, r.URL.Path)
				}
				if status != 0 {
					w.Header().Set("Location", "/elsewhere")
					w.WriteHeader(status)
				}
				if r.Method == "GET" {
					_, _ = io.WriteString(w, test.says)
				}
			}))
			defer server.Close()
			id := s.add("c_"+strings.ReplaceAll(name, " ", "_"), "webdav", map[string]string{"url": server.URL + address, "vendor": "other"})
			var got DAVServer
			err := r.UseSoon(t.Context(), id, func(ctx context.Context, b *Backend) (err error) {
				got, err = b.DAVServer(ctx, "trash")
				return err
			})
			if got != test.want || (err == nil) != (test.want != 0) || err != nil && wire.CodeOf(err) != cmp.Or(test.code, wire.CodeCannotErase) {
				t.Errorf("%d, %v", got, err)
			}
		})
	}
}

// What the marks of a server say is not true for everything that it shows.
func TestCheckDAVFile(t *testing.T) {
	r, s := testRuntime(t, nil)
	const (
		isFile   = `<x:executable xmlns:x="http://apache.org/dav/props/">F</x:executable>`
		isOwn    = `<n:mount-type xmlns:n="http://nextcloud.org/ns"/>`
		isShared = `<n:mount-type xmlns:n="http://nextcloud.org/ns">shared</n:mount-type>`
	)
	prop := func(prop, status string) string {
		return `<D:propstat><D:prop>` + prop + `</D:prop><D:status>HTTP/1.1 ` + status + `</D:status></D:propstat>`
	}
	for name, test := range map[string]struct {
		server DAVServer
		props  string
		status int
		code   wire.Code
		kind   wire.EntryKind // or a file
	}{
		"apache": {server: ApacheDAV, props: prop(isFile, "200 OK") + prop(isOwn, "404 Not Found")},
		// The module for the disk is loaded, but another one has the folder, such as that of Subversion or iRODS.
		"another module of apache": {server: ApacheDAV, props: prop(isFile+isOwn, "404 Not Found"), code: wire.CodeCannotErase},
		"another executable":       {server: ApacheDAV, props: prop(`<executable xmlns="urn:x">F</executable>`, "200 OK"), code: wire.CodeCannotErase},
		"nextcloud":                {server: NextcloudDAV, props: prop(isFile, "404 Not Found") + prop(isOwn, "200 OK")},
		"nextcloud, shared":        {server: NextcloudDAV, props: prop(isShared, "200 OK"), code: wire.CodeCannotErase},
		"nextcloud, silent":        {server: NextcloudDAV, props: prop(isFile+isOwn, "404 Not Found"), code: wire.CodeCannotErase},
		// Every client can store this property on a Nextcloud.
		"nextcloud like an apache": {server: NextcloudDAV, props: prop(isFile, "200 OK"), code: wire.CodeCannotErase},
		"nextcloud, folder":        {server: NextcloudDAV, props: prop(isOwn+`<D:resourcetype><D:collection/></D:resourcetype>`, "200 OK"), kind: wire.Folder},
		"nothing":                  {server: ApacheDAV, status: 404, code: wire.CodePathNotFound},
		"forbidden":                {server: ApacheDAV, status: 403, code: wire.CodeRemoteDenied},
		"redirect":                 {server: ApacheDAV, status: 307, code: wire.CodeRemoteError},
		"gateway":                  {server: ApacheDAV, status: 504, code: wire.CodeRemoteTimeout},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				question, _ := io.ReadAll(r.Body)
				if r.Method != "PROPFIND" || r.URL.Path != "/a b" || r.Header.Get("Depth") != "0" ||
					!strings.Contains(string(question), `<executable xmlns="http://apache.org/dav/props/"/><mount-type xmlns="http://nextcloud.org/ns"/><d:resourcetype/><d:getcontentlength/><d:getlastmodified/>`) {
					t.Errorf("%s %s, Depth %s: %s", r.Method, r.URL.Path, r.Header.Get("Depth"), question)
				}
				w.Header().Set("Location", "/elsewhere")
				w.WriteHeader(cmp.Or(test.status, http.StatusMultiStatus))
				const others = `<D:resourcetype/><D:getcontentlength>5</D:getcontentlength><D:getlastmodified>Sun, 06 Nov 1994 08:49:37 GMT</D:getlastmodified>`
				props := test.props + prop(others, "200 OK") + prop(`<D:getcontentlength>6</D:getcontentlength>`, "404 Not Found")
				_, _ = io.WriteString(w, `<D:multistatus xmlns:D="DAV:"><D:response><D:href>/a%20b</D:href>`+props+`</D:response></D:multistatus>`)
			}))
			defer server.Close()
			id := s.add("c_"+strings.NewReplacer(" ", "_", ",", "").Replace(name), "webdav", map[string]string{"url": server.URL, "vendor": "other"})
			var found wire.Entry
			err := r.UseSoon(t.Context(), id, func(ctx context.Context, b *Backend) (err error) {
				found, err = b.CheckDAVFile(ctx, test.server, "a b")
				return err
			})
			if (err == nil) != (test.code == "") || err != nil && wire.CodeOf(err) != test.code {
				t.Error(err)
			}
			if err == nil && (found.Kind != cmp.Or(test.kind, wire.File) || *found.Size != 5 || !found.MTime.Equal(time.Date(1994, 11, 6, 8, 49, 37, 0, time.UTC))) {
				t.Errorf("found %+v", found)
			}
		})
	}
}

func TestEntriesIn(t *testing.T) {
	r, s := testRuntime(t, nil)
	root := t.TempDir()
	write(t, root, "a")
	if err := os.Mkdir(filepath.Join(root, "folder"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.Add(store.Connection{ID: "c_disk", Label: "c_disk", Type: "local", Root: root}); err != nil {
		t.Fatal(err)
	}
	err := r.UseSoon(t.Context(), "c_disk", func(ctx context.Context, b *Backend) error {
		entries, err := b.EntriesIn(ctx, "")
		if err != nil || len(entries) != 2 || entries["a"].Kind != wire.File || entries["folder"].Kind != wire.Folder {
			t.Errorf("%+v, %v", entries, err)
		}
		_, err = b.EntriesIn(ctx, "none")
		return err
	})
	if wire.CodeOf(err) != wire.CodePathNotFound || errors.Is(err, fs.ErrorDirNotFound) {
		t.Error(err)
	}
}

// If the server does not describe everything, the error has its reason.
func TestEntriesInWithAGap(t *testing.T) {
	r, s := testRuntime(t, nil)
	for i, others := range []string{"", davMember("/dav/a", "200 OK")} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = io.WriteString(w, `<multistatus xmlns="DAV:">`+fmt.Sprintf(davFolder, "")+others+davRefusal("/dav/b", "403 Forbidden")+`</multistatus>`)
		}))
		id := s.add(fmt.Sprintf("c_gap%d", i), "webdav", map[string]string{"url": server.URL + "/dav", "vendor": "other"})
		err := r.UseSoon(t.Context(), id, func(ctx context.Context, b *Backend) error {
			_, err := b.EntriesIn(ctx, "")
			return err
		})
		if err == nil || !strings.Contains(err.Error(), "403 Forbidden") {
			t.Errorf("%d others: %v", i, err)
		}
		server.Close()
	}
}

// The numbers in the versions are no texts.
func TestCanSkipTrash(t *testing.T) {
	for _, version := range []string{"29.0.12", "29.0.16.1", "29.1.0", "30.0.6", "30.0.17.2", "30.1.0", "31.0.0", "100.0.0"} {
		if !canSkipTrash(version) {
			t.Errorf("%s can", version)
		}
	}
	for _, version := range []string{"", "9.1.0", "28.0.14", "29.0.0", "29.0.9", "30.0.5", "30", "x", "31.x", "-31.0.0"} {
		if canSkipTrash(version) {
			t.Errorf("%s cannot", version)
		}
	}
}
