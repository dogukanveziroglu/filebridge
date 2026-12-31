package transfer

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// everyDetail are the servers that can be asked for one name. lists counts how often somebody asks for the names in a folder.
func everyDetail(lists *atomic.Int64) map[string]func(t *testing.T) *target {
	return map[string]func(t *testing.T) *target{
		"local": func(t *testing.T) *target { return localDisk(t) },
		"openssh": func(t *testing.T) *target {
			const opendir = 11
			return trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
				if packet[4] == opendir {
					lists.Add(1)
				}
				return testssh.Fate{}
			}})
		},
		"samba": func(t *testing.T) *target {
			const queryDirectory = 14
			address, _ := startSMB(t)
			x := &smbProxy{request: func(p smbPacket) bool {
				if p.command() == queryDirectory {
					lists.Add(1)
				}
				return true
			}}
			return smbShareAt(t, "data", x.listen(t, address), nil)
		},
		"webdav": func(t *testing.T) *target {
			return webDAV(t, func(_ string, _ http.ResponseWriter, r *http.Request) bool {
				if r.Method == "PROPFIND" && r.Header.Get("Depth") != "0" {
					lists.Add(1)
				}
				return false
			})
		},
		"s3": func(t *testing.T) *target {
			to, server := objectStore(t, nil)
			server.Fail(func(r s3test.Request) s3test.Fault {
				if q := r.HTTP.URL.Query(); q.Has("prefix") && q.Get("max-keys") != "1" {
					lists.Add(1)
				}
				return s3test.None
			})
			return to
		},
	}
}

// Detail says of a file what the list says, and of a name without anything that nothing has it, but it never asks for a list.
func TestDetail(t *testing.T) {
	t.Parallel()
	for name := range everyDetail(nil) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var lists atomic.Int64
			to, files := everyDetail(&lists)[name](t), New(runtime)
			to.write("docs/a ğ+b.txt", "content")
			to.write("docs/sub/x", "x")
			listed := map[string]wire.Entry{}
			for _, path := range []string{"docs/a ğ+b.txt", "docs/sub"} {
				listed[path] = inList(t, files, to.at(path))
			}
			if _, err := files.Facts(t.Context(), to.at("docs")); err != nil {
				t.Fatal(err)
			}
			if _, err := files.Detail(t.Context(), to.at("docs/none")); wire.CodeOf(err) != wire.CodePathNotFound { // S3 finds out once where the bucket is
				t.Fatalf("a name that nothing has: %v", err)
			}
			lists.Store(0)
			for path, want := range listed {
				got, err := files.Detail(t.Context(), to.at(path))
				if name == "s3" {
					got.MTime = nil
				}
				if want.Kind == wire.Folder {
					got.MTime, want.MTime = nil, nil // not every server says it for one alone, and nobody compares it
				}
				if err != nil || printOf(got) != printOf(want) || got.Name != want.Name {
					t.Errorf("%s: %s, %v, and the list has %s", path, printOf(got), err, printOf(want))
				}
			}
			for _, path := range []string{"docs/none", "none", "none/none", "docs/a ğ+b.txt/x", "docs/a", "docs/sub/x/y/z"} {
				if e, err := files.Detail(t.Context(), to.at(path)); wire.CodeOf(err) != wire.CodePathNotFound {
					t.Errorf("%s: %+v, %v", path, e, err)
				}
			}
			if n := lists.Load(); n != 0 {
				t.Errorf("somebody has asked for %d lists", n)
			}
			_, err := files.Detail(t.Context(), to.at(""))
			wantCode(t, err, wire.CodeBadRequest)
		})
	}
}

// Where one name cannot be asked for, the answer is that, and never that nothing has it.
func TestDetailThatNobodyKnows(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	for name, to := range map[string]*target{"ftp": ftpServer(t, ftpConfig{}), "ftp facts": ftpServer(t, ftpConfig{facts: "proftpd"}), "memory": memory(t), "service": service(t, nil)} {
		if _, err := files.Detail(t.Context(), to.at("none")); !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("%s: %v", name, err)
		}
		if facts, err := files.Facts(t.Context(), to.at("")); err != nil || facts.Proves || facts.OneByOne {
			t.Errorf("%s: the facts are %+v, %v", name, facts, err)
		}
	}
}

// A gateway whose server is away says 404 to everything, and other answers without a file say nothing about one either. If a file counted as gone
// because of that, its copy would be deleted.
func TestDetailFromAGateway(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	var answers atomic.Value // func(w http.ResponseWriter, r *http.Request) bool
	answers.Store(func(http.ResponseWriter, *http.Request) bool { return false })
	to := webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool {
		return answers.Load().(func(http.ResponseWriter, *http.Request) bool)(w, r)
	})
	to.write("docs/a", "content")
	if _, err := files.Detail(t.Context(), to.at("docs/a")); err != nil {
		t.Fatal(err)
	}
	var asked atomic.Int64
	aboutFile := func(r *http.Request) bool { return strings.HasSuffix(r.URL.Path, "/a") } // everything around it is there
	multi := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusMultiStatus)
		fmt.Fprint(w, body)
	}
	for name, answer := range map[string]func(w http.ResponseWriter, r *http.Request) bool{
		"404 to everything": func(w http.ResponseWriter, _ *http.Request) bool { w.WriteHeader(http.StatusNotFound); return true },
		"404 until the server is back": func(w http.ResponseWriter, _ *http.Request) bool {
			if asked.Add(1) > 1 {
				return false
			}
			w.WriteHeader(http.StatusNotFound)
			return true
		},
		"an answer without anything": func(w http.ResponseWriter, r *http.Request) bool {
			if !aboutFile(r) {
				return false
			}
			multi(w, `<D:multistatus xmlns:D="DAV:"></D:multistatus>`)
			return true
		},
		"one that nobody may see": func(w http.ResponseWriter, r *http.Request) bool {
			if !aboutFile(r) {
				return false
			}
			multi(w, `<D:multistatus xmlns:D="DAV:"><D:response><D:href>`+r.URL.Path+`</D:href><D:propstat><D:prop/><D:status>HTTP/1.1 403 Forbidden</D:status></D:propstat></D:response></D:multistatus>`)
			return true
		},
		"another address": func(w http.ResponseWriter, r *http.Request) bool {
			if !aboutFile(r) {
				return false
			}
			w.Header().Set("Location", "/login")
			w.WriteHeader(http.StatusFound)
			return true
		},
	} {
		answers.Store(answer)
		e, err := files.Detail(t.Context(), to.at("docs/a"))
		if wire.CodeOf(err) == wire.CodePathNotFound || err == nil && e.Kind != wire.File || err == nil && name != "404 until the server is back" {
			t.Errorf("%s: %+v, %v", name, e, err)
		}
	}

	bucket, server := objectStore(t, nil)
	server.Put("docs/a", "content")
	if _, err := files.Detail(t.Context(), bucket.at("docs/a")); err != nil {
		t.Fatal(err)
	}
	server.Fail(func(s3test.Request) s3test.Fault { return s3test.Denied })
	if _, err := files.Detail(t.Context(), bucket.at("docs/b")); wire.CodeOf(err) != wire.CodeRemoteDenied {
		t.Errorf("without the right to look: %v", err)
	}
	// Somebody has deleted the whole bucket.
	gone := s3Bucket(t, nil, nil)
	gone.write("docs/a", "content")
	if _, err := files.Detail(t.Context(), gone.at("docs/a")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(gone.root); err != nil {
		t.Fatal(err)
	}
	if e, err := files.Detail(t.Context(), gone.at("docs/a")); err == nil || wire.CodeOf(err) == wire.CodePathNotFound {
		t.Errorf("without its bucket: %+v, %v", e, err)
	}
	// The one in front of a store does the same, and the library makes an empty list of an empty answer.
	for name, of := range map[string]string{"a": "HEAD", "b": ""} {
		away := s3Bucket(t, nil, func(_ string, next http.Handler, w http.ResponseWriter, r *http.Request) {
			if isAway, _ := os.Stat(filepath.Join(scratch, "away-"+name)); isAway != nil && (of == "" || r.Method == of) {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			next.ServeHTTP(w, r)
		})
		away.write("docs/a", "content")
		if _, err := files.Detail(t.Context(), away.at("docs/a")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(scratch, "away-"+name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if e, err := files.Detail(t.Context(), away.at("docs/a")); err == nil || wire.CodeOf(err) == wire.CodePathNotFound {
			t.Errorf("a store behind a gateway, %q: %+v, %v", of, e, err)
		}
	}
}

// Samba can hide from a list what the account cannot read. The question for the name finds it.
func TestDetailFindsWhatSambaHides(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("no file is closed for root")
	}
	base := t.TempDir()
	s, err := runSMB(base, "", map[string]string{"data": "hide unreadable = yes"})
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(s.close)
	files := New(runtime)
	id := connect(t, "smb", "data", smbOptions(s.address))
	to := onDisk(t, id, filepath.Join(s.shares, "data"))
	to.write("docs/open", "x")
	to.write("docs/closed", "x")
	to.write("docs/folder/x", "x")
	for _, name := range []string{"closed", "folder"} {
		path := filepath.Join(to.root, "docs", name)
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(path, 0o700) })
	}
	listing, err := files.List(t.Context(), to.at("docs"))
	if err != nil || len(listing.Entries) != 1 || !listing.Complete {
		t.Fatalf("the list has %+v, complete %v, %v", listing.Entries, listing.Complete, err) // or there is nothing to find
	}
	for _, name := range []string{"closed", "folder"} {
		if e, err := files.Detail(t.Context(), to.at("docs/"+name)); wire.CodeOf(err) == wire.CodePathNotFound {
			t.Errorf("%s: %+v, %v", name, e, err)
		}
	}
	_, err = files.Detail(t.Context(), to.at("docs/none"))
	wantCode(t, err, wire.CodePathNotFound)
}

// A link that leads nowhere is there, also where a list leaves it out.
func TestDetailOfLinks(t *testing.T) {
	t.Parallel()
	for name, make := range map[string]func(t *testing.T) *target{
		"local":   func(t *testing.T) *target { return localDisk(t) },
		"openssh": func(t *testing.T) *target { return openSSH(t, nil) },
		"samba":   func(t *testing.T) *target { return smbShare(t, "data", nil) },
	} {
		t.Run(name, func(t *testing.T) {
			to := make(t)
			to.write("docs/x", "x")
			link(t, to.root, "docs/dead", "nowhere")
			if e, err := New(runtime).Detail(t.Context(), to.at("docs/dead")); wire.CodeOf(err) == wire.CodePathNotFound {
				t.Errorf("%+v, %v", e, err)
			}
		})
	}
}

// An object store has the time of the original beside the object, and none for what other programs have put there. The hash only counts if
// nobody has encrypted the object with another key.
func TestDetailOfAnObject(t *testing.T) {
	t.Parallel()
	at := time.Date(2021, 3, 4, 5, 6, 7, 123456789, time.UTC)
	const sum = "9a0364b9e99bb480dd25e1f0284c8555" // of "content"
	quoted := aws.String(`"` + sum + `"`)
	for name, test := range map[string]struct {
		out     s3.HeadObjectOutput
		hasSums bool
		at      *time.Time
		stamp   string
		hash    string
	}{
		"a copy":                 {s3.HeadObjectOutput{ETag: quoted, Metadata: map[string]string{"Mtime": "1614834367.123456789"}}, true, &at, "etag:" + sum, "md5:" + sum},
		"without a time":         {s3.HeadObjectOutput{ETag: quoted, LastModified: &at}, true, nil, "etag:" + sum, "md5:" + sum},
		"with a wrong time":      {s3.HeadObjectOutput{ETag: quoted, Metadata: map[string]string{"mtime": "yesterday"}}, true, nil, "etag:" + sum, "md5:" + sum},
		"of the year 10000":      {s3.HeadObjectOutput{ETag: quoted, Metadata: map[string]string{"mtime": "253402300800"}}, true, nil, "etag:" + sum, "md5:" + sum}, // which no JSON can have
		"in parts":               {s3.HeadObjectOutput{ETag: aws.String(`"` + sum + `-3"`)}, true, nil, "etag:" + sum + "-3", ""},
		"with the usual key":     {s3.HeadObjectOutput{ETag: quoted, ServerSideEncryption: types.ServerSideEncryptionAes256}, true, nil, "etag:" + sum, "md5:" + sum},
		"with a key of its own":  {s3.HeadObjectOutput{ETag: quoted, ServerSideEncryption: types.ServerSideEncryptionAwsKms}, true, nil, "etag:" + sum, ""},
		"with that of a client":  {s3.HeadObjectOutput{ETag: quoted, SSECustomerAlgorithm: aws.String("AES256")}, true, nil, "etag:" + sum, ""},
		"compressed":             {s3.HeadObjectOutput{ETag: quoted, ContentEncoding: aws.String("aws-chunked,gzip")}, true, nil, "etag:" + sum, ""},
		"a service without sums": {s3.HeadObjectOutput{ETag: quoted}, false, nil, "etag:" + sum, ""},
		"without an ETag":        {s3.HeadObjectOutput{}, true, nil, "", ""},
	} {
		e := entryOf(&test.out, "a", test.hasSums)
		isRight := e.MTime == nil && test.at == nil || e.MTime != nil && test.at != nil && e.MTime.Equal(*test.at)
		if !isRight || e.Stamp != test.stamp || e.Hash != test.hash {
			t.Errorf("%s: %+v", name, e)
		}
	}
	for text, want := range map[string]time.Time{
		"0": time.Unix(0, 0), "12.5": time.Unix(12, 5e8), "-1.25": time.Unix(-2, 75e7), "12.": time.Unix(12, 0), "7.1234567891": time.Unix(7, 123456789), "-0.5": time.Unix(-1, 5e8),
	} {
		if got := timeIn(text); got == nil || !got.Equal(want) {
			t.Errorf("%s: %v, want %v", text, got, want)
		}
	}
	for _, text := range []string{"", ".5", "1.x", "1.2.3", "1.-5", "1e9"} {
		if got := timeIn(text); got != nil {
			t.Errorf("%q: %v", text, got)
		}
	}
}
