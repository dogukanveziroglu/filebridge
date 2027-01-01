package rcl

import (
	"bytes"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"unsafe"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	pkgsftp "github.com/pkg/sftp"
	"github.com/rclone/rclone/backend/chunker"
	"github.com/rclone/rclone/backend/ftp"
	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/backend/smb"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/obscure"
)

// See TestConnectionsOfSMB. The lists themselves are tested with servers.
func TestListsOfRclone(t *testing.T) {
	for in, names := range map[reflect.Type]map[string]reflect.Type{
		reflect.TypeFor[sftp.Object]():    {"fs": reflect.TypeFor[*sftp.Fs](), "remote": reflect.TypeFor[string](), "mode": reflect.TypeFor[os.FileMode]()},
		reflect.TypeFor[local.Object]():   {"mode": reflect.TypeFor[os.FileMode](), "path": reflect.TypeFor[string]()}, // see modeOf and mayRead
		reflect.TypeFor[chunker.Object](): {"main": reflect.TypeFor[fs.Object](), "chunks": reflect.TypeFor[[]fs.Object](), "unsure": reflect.TypeFor[bool](), "isFull": reflect.TypeFor[bool]()},
		reflect.TypeFor[chunker.Fs]():     {"nameRegexp": reflect.TypeFor[*regexp.Regexp](), "useMeta": reflect.TypeFor[bool](), "opt": reflect.TypeFor[chunker.Options]()},
		reflect.TypeFor[ftp.Object]():     {"fs": reflect.TypeFor[*ftp.Fs](), "remote": reflect.TypeFor[string](), "info": reflect.TypeFor[*ftp.FileInfo]()},
		reflect.TypeFor[ftp.FileInfo]():   {"precise": reflect.TypeFor[bool]()},
		reflect.TypeFor[ftp.Fs]():         {"fLstTime": reflect.TypeFor[bool](), "fGetTime": reflect.TypeFor[bool]()}, // see grainOf
		reflect.TypeFor[pkgsftp.File]():   {"offset": reflect.TypeFor[int64]()},                                       // see withoutGaps
	} {
		for name, want := range names {
			if field, _ := in.FieldByName(name); field.Type != want {
				t.Errorf("%s of %v is %v", name, in, field.Type)
			}
		}
	}
	for in, names := range map[reflect.Type]int{reflect.TypeFor[sftp.Object](): 12, reflect.TypeFor[ftp.Object](): 3, reflect.TypeFor[ftp.FileInfo](): 5} {
		if in.NumField() != names { // a new one can need a value
			t.Errorf("%v has %d fields", in, in.NumField())
		}
	}
	// The library calls these with the address of the client, see parts.go.
	client := reflect.TypeFor[pkgsftp.Client]()
	inner := client.Field(0)
	if inner.Name != "clientConn" || inner.Offset != 0 || inner.Type.Field(0).Name != "conn" || inner.Type.Field(0).Offset != 0 {
		t.Fatalf("a client begins with %v, and that with %v", inner, inner.Type.Field(0))
	}
	inflight, _ := inner.Type.FieldByName("inflight")
	answer := inflight.Type.Elem().Elem()
	if ours := reflect.TypeFor[sftpAnswer](); answer.NumField() != 3 || answer.Size() != ours.Size() || answer.Field(0).Type.Kind() != reflect.Uint8 ||
		answer.Field(1).Type != ours.Field(1).Type || answer.Field(1).Offset != unsafe.Offsetof(sftpAnswer{}.data) || answer.Field(2).Type != ours.Field(2).Type {
		t.Errorf("an answer is %v", answer)
	}
	for _, f := range []fs.Fs{&smb.Fs{}, &sftp.Fs{}, &ftp.Fs{}} {
		if features, _ := reflect.TypeOf(f).Elem().FieldByName("features"); features.Type != reflect.TypeFor[*fs.Features]() {
			t.Errorf("the features of %T are %v, so nobody can add to them", f, features.Type)
		}
	}
}

// Any program that goes through a folder can come to a list that never ends. It ends with an error while the server still sends, also
// behind a lens, and a list that is only large does not.
func TestNamesWithoutAnEnd(t *testing.T) {
	before := maxNames
	maxNames = 1000
	t.Cleanup(func() { maxNames = before })
	r, s := testRuntime(t, nil)
	many := make([]string, 30_000)
	for i := range many {
		many[i] = fmt.Sprintf("name %d", i)
	}
	var sent atomic.Int64
	root := t.TempDir()
	trustedServer(t, s, "c_sftp", testssh.Config{Dir: root, Links: testssh.Honest, AlsoLists: many, OnNames: func(_ string, offset int64) { sent.Store(offset) }})
	line := []byte("-rw-r--r--    1 0        0             209 Dec 01  2020 some name or other\r\n")
	endless := listen(t)
	go func() {
		for {
			c, err := endless.Accept()
			if err != nil {
				return
			}
			go serveFTPLists(c, func(data net.Conn, _ string) {
				for block := bytes.Repeat(line, 100); ; sent.Add(100) {
					if _, err := data.Write(block); err != nil {
						return
					}
				}
			})
		}
	}()
	host, port, _ := net.SplitHostPort(endless.Addr().String())
	s.add("c_ftp", "ftp", map[string]string{"host": host, "port": port, "user": "u", "pass": obscure.MustObscure("ftp-pass-1")})
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		for i := 0; i < 5000 && r.Method == http.MethodGet; i++ {
			fmt.Fprintf(w, "<a href=\"f%d\">f</a>\n", i)
		}
	}))
	defer page.Close()
	s.add("c_http", "http", map[string]string{"url": page.URL, "no_head": "true"})
	for id, folder := range map[string]string{"c_sftp": strings.TrimPrefix(filepath.ToSlash(root), "/"), "c_ftp": "", "c_http": ""} {
		lens := s.add(id+"_lens", "crypt", map[string]string{
			"remote": id + ":", "directory_name_encryption": "false", "password": obscure.MustObscure("crypt-pass-1"), "filename_encryption": "off", "suffix": "none",
		})
		for _, id := range []string{id, lens} {
			sent.Store(0)
			_, err := r.List(t.Context(), id, folder)
			if err == nil || wire.CodeOf(err) != wire.CodeRemoteError {
				t.Errorf("%s: got error %v", id, err)
			}
			if n := sent.Load(); id == "c_sftp" && n > 2000 {
				t.Errorf("%s: the server has sent %d names", id, n)
			}
		}
	}
	maxNames = len(many)
	if l, err := r.List(t.Context(), "c_sftp", strings.TrimPrefix(filepath.ToSlash(root), "/")); err != nil || len(l.Entries) != len(many) {
		t.Errorf("a large folder: got %d names of %d, %v", len(l.Entries), sent.Load(), err)
	}
}

// If the connection breaks off between two parts, nobody gets the first ones as a whole list, and the next try has no name twice.
func TestListThatBreaksOff(t *testing.T) {
	r, s := testRuntime(t, nil)
	many := make([]string, 1000)
	for i := range many {
		many[i] = fmt.Sprintf("name %04d", i)
	}
	root := t.TempDir()
	var server *testssh.Server
	var left atomic.Int32 // breaks to come
	server = trustedServer(t, s, "c_sftp", testssh.Config{Dir: root, Links: testssh.Honest, AlsoLists: many, OnNames: func(_ string, offset int64) {
		if offset >= 300 && left.Add(-1) >= 0 {
			server.DropConnections()
		}
	}})
	lens := s.add("c_lens", "crypt", map[string]string{
		"remote": "c_sftp:", "directory_name_encryption": "false", "password": obscure.MustObscure("crypt-pass-1"), "filename_encryption": "off", "suffix": "none",
	})
	for _, id := range []string{"c_sftp", lens} {
		left.Store(1000)
		if l, err := r.List(t.Context(), id, strings.TrimPrefix(filepath.ToSlash(root), "/")); err == nil || len(l.Entries) > 0 {
			t.Errorf("%s: got %d names, %v", id, len(l.Entries), err)
		}
		left.Store(1)
		l, err := r.List(t.Context(), id, strings.TrimPrefix(filepath.ToSlash(root), "/"))
		if err != nil { // it need not try again by itself
			l, err = r.List(t.Context(), id, strings.TrimPrefix(filepath.ToSlash(root), "/"))
		}
		if err != nil || !l.Complete || !slices.Equal(names(l), many) {
			t.Errorf("%s: got %d names, complete: %v, %v", id, len(l.Entries), l.Complete, err)
		}
	}
}

// A mode of 0 that the server has said is not the same as one that it has left out.
func TestModeOfAnObject(t *testing.T) {
	for mode, want := range map[uint32]uint32{0: 0, 0o100000: 0o600, 0o100640: 0o640} {
		if got := modeOf(newSFTPObject(nil, "a", infoOfSFTP(&pkgsftp.FileStat{Mode: mode}, "a"))); got != want {
			t.Errorf("for the mode %o the list has %o, want %o", mode, got, want)
		}
	}
}
