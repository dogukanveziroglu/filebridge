package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// rclone copies files to the server of s3test and lists its folders, also where the bucket keeps versions.
func TestCopyToTheServerOfTheTests(t *testing.T) {
	files, from := New(runtime), localDisk(t)
	from.write("a", "content")
	to, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.Versions, w.Page = s3test.Enabled, 1 })
	for _, path := range []string{"d/a b+c%", "d/e/x", "z"} {
		copyTo(t, files, from.at("a"), to.at(path))
		to.wantFile(t, path, "content")
	}
	got := ""
	listing, err := files.List(t.Context(), to.at("d"))
	for _, e := range listing.Entries {
		got += e.Name + " " + string(e.Kind) + ", "
	}
	if want := "a b+c% file, e folder, "; err != nil || !listing.Complete || got != want {
		t.Errorf("got %s complete: %v, %v, want %s", got, listing.Complete, err, want)
	}
	if n := len(server.Unfinished()); n != 0 {
		t.Errorf("%d uploads have not ended", n)
	}
}

// about returns whether a request is about something that has no key, such as "versioning".
func about(r *http.Request, name string) bool { return r.URL.Query().Has(name) }

func TestStore(t *testing.T) {
	const (
		enabled = "<VersioningConfiguration><Status>Enabled</Status></VersioningConfiguration>"
		rules   = `<LifecycleConfiguration>
			<Rule><Status>Enabled</Status><Filter><Prefix>d/</Prefix></Filter><NoncurrentVersionExpiration><NoncurrentDays>30</NoncurrentDays></NoncurrentVersionExpiration></Rule>
			<Rule><Status>Enabled</Status><Filter><And><Prefix>d/e/f</Prefix></And></Filter><NoncurrentVersionExpiration><NoncurrentDays>7</NoncurrentDays></NoncurrentVersionExpiration></Rule>
			<Rule><Status>Enabled</Status><Prefix>m/</Prefix><DelMarkerExpiration><Days>5</Days></DelMarkerExpiration></Rule>
			<Rule><Status>Enabled</Status><Filter><Prefix>d/</Prefix></Filter><Expiration><Days>90</Days></Expiration></Rule>
			<Rule><Status>Enabled</Status><Filter><Prefix>d/e</Prefix></Filter><Expiration><Days>3</Days></Expiration></Rule>
			<Rule><Status>Enabled</Status><Filter><Prefix>x/.filebridge-trash/</Prefix></Filter><Expiration><Days>2</Days></Expiration></Rule>
			<Rule><Status>Enabled</Status><Filter><Prefix>y/</Prefix></Filter><Expiration><Date>2020-01-01T00:00:00.000Z</Date></Expiration></Rule>
			<Rule><Status>Enabled</Status><Filter><Prefix>y/</Prefix></Filter><Expiration><Date>2031-01-01T00:00:00.000Z</Date></Expiration></Rule>
			<Rule><Status>Enabled</Status><Filter><Prefix>y/b/</Prefix></Filter><Expiration><Days>4</Days></Expiration></Rule>
			<Rule><Status>Disabled</Status><Prefix></Prefix><NoncurrentVersionExpiration><NoncurrentDays>1</NoncurrentDays></NoncurrentVersionExpiration></Rule>
			</LifecycleConfiguration>`
	)
	for _, test := range []struct {
		name, path string
		// These are what the service says: a status and a code, or a text.
		versioning, rules any
		way               wire.Way
		days              string // "" for nobody knows, and with a date if there is one
	}{
		{"no versions", "d/a", "<VersioningConfiguration/>", rules, wire.WayCopy, "90"},
		{"no versions, and a rule only for the old place", "d/e", "<VersioningConfiguration/>", rules, wire.WayCopy, "90"},
		{"no versions, and a rule only for the trash", "x/a", "<VersioningConfiguration/>", rules, wire.WayCopy, "2"},
		{"no versions, and rules from some day on", "y/a", "<VersioningConfiguration/>", rules, wire.WayCopy, "0 2020-01-01"},
		{"no versions, and both kinds of rules", "y/b/a", "<VersioningConfiguration/>", rules, wire.WayCopy, "4 2020-01-01"},
		{"versions, and rules from some day on", "y/a", enabled, rules, wire.WayVersions, "0"},
		{"no versions, and no rule there", "a", "<VersioningConfiguration/>", rules, wire.WayCopy, "0"},
		{"no versions and no rules", "d/a", "<VersioningConfiguration/>", 404, wire.WayCopy, "0"},
		{"a server that does not know rules", "d/a", "<VersioningConfiguration/>", 501, wire.WayCopy, "0"},
		{"no versions and no right to read the rules", "d/a", "<VersioningConfiguration/>", 403, wire.WayCopy, ""},
		{"no versions, and nobody waits for the rules", "d/a", "<VersioningConfiguration/>", 500, wire.WayCopy, ""},
		{"no versions, and the page of a proxy for the rules", "d/a", "<VersioningConfiguration/>", "<html><body>sign in</body></html>", wire.WayCopy, ""},
		{"suspended", "d/a", "<VersioningConfiguration><Status>Suspended</Status></VersioningConfiguration>", rules, wire.WayCopy, "90"},
		{"with exceptions", "d/a", "<VersioningConfiguration><Status>Enabled</Status><ExcludedPrefixes><Prefix>tmp/</Prefix></ExcludedPrefixes></VersioningConfiguration>", rules, wire.WayCopy, "90"},
		{"without folders", "d/a", "<VersioningConfiguration><Status>Enabled</Status><ExcludeFolders>true</ExcludeFolders></VersioningConfiguration>", rules, wire.WayCopy, "90"},
		{"no right to ask", "d/a", 403, rules, wire.WayCopy, "90"},
		{"unknown there", "d/a", 501, rules, wire.WayCopy, "90"},
		{"no rules", "d/a", enabled, 404, wire.WayVersions, "0"},
		{"no right to read the rules", "d/a", enabled, 403, wire.WayVersions, ""},
		{"a rule", "d/a", enabled, rules, wire.WayVersions, "30"},
		{"a rule for a folder in it", "d/e", enabled, rules, wire.WayVersions, "7"},
		{"a rule for another folder", "de", enabled, rules, wire.WayVersions, "0"},
		{"a rule of MinIO", "m/x", enabled, rules, wire.WayVersions, "5"},
	} {
		t.Run(test.name, func(t *testing.T) {
			g, f := storeWithFront(t, nil)
			questions := 0
			f.answering(func(w http.ResponseWriter, r *http.Request) bool {
				answer := test.versioning
				if about(r, "lifecycle") {
					questions++
					answer = test.rules
				} else if !about(r, "versioning") {
					return false
				}
				if status, isError := answer.(int); isError {
					say(w, status, map[int]string{403: "AccessDenied", 404: "NoSuchLifecycleConfiguration", 500: "InternalError", 501: "NotImplemented"}[status])
				} else {
					w.Header().Set("Content-Type", "application/xml")
					_, _ = io.WriteString(w, answer.(string))
				}
				return true
			})
			files := New(runtime)
			for range 2 {
				got, err := files.Store(t.Context(), g.at(test.path))
				days := ""
				if got.Days != nil {
					days = fmt.Sprint(*got.Days)
				}
				if !got.Date.IsZero() {
					days += got.Date.Format(" 2006-01-02")
				}
				if err != nil || got.Way != test.way || days != test.days {
					t.Errorf("got %s, %q days, %v, want %s, %q days", got.Way, days, err, test.way, test.days)
				}
			}
			want := 1
			if test.days == "" && test.rules != 403 { // an error is no answer, so the next one can get a better one
				want = 2
			}
			if questions != want {
				t.Errorf("the service was asked %d times for its rules, want %d", questions, want)
			}
			if n := f.server.Requests(); n["PutObject"]+n["CopyObject"]+n["DeleteObjects"] > 0 {
				t.Errorf("the question has changed something: %v", n)
			}
		})
	}
	t.Run("a server without time", func(t *testing.T) {
		g, f := storeWithFront(t, nil)
		f.set(func(r *http.Request) mishap {
			if about(r, "versioning") {
				return answersBusy
			}
			return noMishap
		})
		_, err := New(runtime).Store(t.Context(), g.at("a"))
		wantCode(t, err, wire.CodeRemoteUnreachable)
	})
	// Otherwise a proxy could make copies of a bucket that keeps versions.
	t.Run("the page of a proxy", func(t *testing.T) {
		g, f := storeWithFront(t, nil)
		f.answering(func(w http.ResponseWriter, r *http.Request) bool {
			if about(r, "versioning") {
				_, _ = io.WriteString(w, "<html><body><Status>Enabled</Status></body></html>")
			}
			return about(r, "versioning")
		})
		_, err := New(runtime).Store(t.Context(), g.at("a"))
		wantCode(t, err, wire.CodeRemoteError)
	})
}

// What nobody can move or delete there is refused without a request.
func TestStoreRefuses(t *testing.T) {
	for name, value := range map[string]string{"versions": "true", "version_at": "2026-01-01", "version_deleted": "true", "directory_bucket": "true", "sse_customer_key": "x"} {
		g, server := objectStore(t, map[string]string{name: value})
		server.Requests()
		_, err := New(runtime).Store(t.Context(), g.at("a"))
		wantCode(t, err, wire.CodeCannotMove)
		if n := server.Requests(); !errors.As(err, new(*queue.Refused)) || !strings.Contains(err.Error(), name) || len(n) > 0 {
			t.Errorf("%s: got %v, after the requests %v", name, err, n)
		}
	}
	g, server := objectStore(t, nil)
	_, err := New(runtime).Store(t.Context(), g.at(""))
	if !errors.As(err, new(*queue.Refused)) {
		t.Errorf("the bucket itself: got %v", err)
	}
	whole := connect(t, "s3", "", server.Options())
	if _, err = New(runtime).Store(t.Context(), wire.Location{Connection: whole, Path: s3test.Bucket}); !errors.As(err, new(*queue.Refused)) {
		t.Errorf("a bucket by its name: got %v", err)
	}
	server.Requests()
	if store, err := New(runtime).Store(t.Context(), wire.Location{Connection: whole, Path: s3test.Bucket + "/a"}); err != nil || store.Way != wire.WayCopy {
		t.Errorf("a file in a bucket: got %v, %v", store, err)
	}
	if n := server.Requests(); n["ListObjectsV2"] != 1 {
		t.Errorf("got the requests %v, want one list for the region of the bucket", n)
	}
	other := connect(t, "crypt", g.id+":", map[string]string{"password": "x"})
	if _, err := New(runtime).Store(t.Context(), wire.Location{Connection: other, Path: "a"}); err == nil {
		t.Error("a wrapper has a store")
	}
}

func TestNewFolderInAStore(t *testing.T) {
	g, f := storeWithFront(t, nil)
	files := New(runtime)
	if err := files.NewFolder(t.Context(), g.at("a/new")); err != nil {
		t.Fatal(err)
	}
	made := f.server.Versions()["a/new/"]
	if len(made) != 1 || made[0].Content != "" || made[0].Header.Get("Content-Type") != "application/x-directory" {
		t.Errorf("got %+v", made)
	}
	f.server.Put("file", "")
	f.server.Put("folder/x", "")
	for _, path := range []string{"a/new", "a", "file", "folder"} {
		wantExists(t, files.NewFolder(t.Context(), g.at(path)))
	}
	// Somebody makes the same one in the last moment, and a server does not know the condition.
	f.set(func(r *http.Request) mishap {
		if r.Method == http.MethodPut {
			f.server.Put("late/", "of somebody else")
		}
		return noMishap
	})
	wantExists(t, files.NewFolder(t.Context(), g.at("late")))
	f.set(nil)
	f.answering(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("If-None-Match") != "" {
			say(w, http.StatusNotImplemented, "NotImplemented")
			return true
		}
		return false
	})
	if err := files.NewFolder(t.Context(), g.at("simple")); err != nil {
		t.Error(err)
	}
	for _, path := range []string{strings.Repeat("n", 1024), "b/\x01"} {
		wantCode(t, files.NewFolder(t.Context(), g.at(path)), wire.CodeBadRequest)
		wantCode(t, files.CanBeFolder(t.Context(), g.at(path)), wire.CodeBadRequest)
	}
	for _, path := range []string{strings.Repeat("n", 1023), "file"} { // whether a name is taken is another question
		if err := files.CanBeFolder(t.Context(), g.at(path)); err != nil {
			t.Error(err)
		}
	}
	if _, isThere := f.server.Objects()["simple/"]; !isThere {
		t.Error("simple does not exist")
	}
}

// A server does not keep the condition that nothing has the name: it refuses it, or the try-out has found that it does not look at
// it. Somebody makes an object with the name of the folder after the last look, or no list shows the one that is there. It stays.
func TestNewFolderWithoutTheCondition(t *testing.T) {
	for name, c := range map[string]struct{ isKnown, isLate bool }{"refused": {}, "refused, and the list is late": {isLate: true}, "known": {isKnown: true, isLate: true}} {
		t.Run(name, func(t *testing.T) {
			g, f := storeWithFront(t, nil)
			f.server.Set(func(w *s3test.Switches) { w.IgnoresNew = c.isKnown })
			if c.isKnown {
				f.server.Put("new/", "of somebody else")
			}
			f.answering(func(w http.ResponseWriter, r *http.Request) bool {
				if r.Header.Get("If-None-Match") != "" && !c.isKnown {
					f.server.Put("new/", "of somebody else")
					say(w, http.StatusNotImplemented, "NotImplemented")
					return true
				}
				isList := c.isLate && r.URL.Query().Has("list-type")
				if isList {
					_, _ = io.WriteString(w, `<ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>`)
				}
				return isList
			})
			files := New(runtime)
			withBucket(t, files, g.id, func(_ context.Context, s *bucket) { s.shared().ignores = c.isKnown })
			wantExists(t, files.NewFolder(t.Context(), g.at("new")))
			wantObjects(t, f.server, map[string]string{"new/": "of somebody else"})
		})
	}
}

// A key that may write and list, but not read, gets no answer about one name. It can make a folder all the same, also if the
// server refuses the condition. Only if the service says that something has the name, and no list shows it, nobody knows what it is.
func TestNewFolderWithoutTheRightToRead(t *testing.T) {
	for _, isKnown := range []bool{false, true} { // that the server does not keep conditions
		g, f := storeWithFront(t, nil)
		f.server.Set(func(w *s3test.Switches) { w.Denies = []string{"s3:GetObject"} })
		f.answering(func(w http.ResponseWriter, r *http.Request) bool {
			isRefused := r.Header.Get("If-None-Match") != ""
			if isRefused {
				say(w, http.StatusNotImplemented, "NotImplemented")
			}
			return isRefused
		})
		files := New(runtime)
		withBucket(t, files, g.id, func(_ context.Context, s *bucket) { s.shared().ignores = isKnown })
		if err := files.NewFolder(t.Context(), g.at("new")); err != nil {
			t.Error(err)
		}
		wantExists(t, files.NewFolder(t.Context(), g.at("new")))
		f.answering(nil)

		lists := listsLate(f.server, 30, false)
		f.set(func(r *http.Request) mishap {
			if r.Method == http.MethodPut {
				f.server.Put("late/", "of somebody else")
			}
			return noMishap
		})
		f.answering(lists.answer)
		err := files.NewFolder(t.Context(), g.at("late"))
		if wantCode(t, err, wire.CodeRemoteDenied); !strings.Contains(fmt.Sprint(err), `something has the name "late/" already, and this key may not look at it (s3:GetObject)`) {
			t.Errorf("got %v", err)
		}
		wantObjects(t, f.server, map[string]string{"new/": "", "late/": "of somebody else"})
	}
}

// Somebody makes an object with the name of the folder in the last moment. No list shows it yet, and the answer about it does not
// say how large it is.
func TestNewFolderWhereSomethingOfUnknownSizeIs(t *testing.T) {
	g, f := storeWithFront(t, nil)
	lists, heads := listsLate(f.server, 30, false), withoutLength(f.server)
	f.set(func(r *http.Request) mishap {
		if r.Method == http.MethodPut && f.server.Objects()["new/"] == "" {
			f.server.Put("new/", "of somebody else")
		}
		return noMishap
	})
	f.answering(func(w http.ResponseWriter, r *http.Request) bool { return heads(w, r) || lists.answer(w, r) })
	wantExists(t, New(runtime).NewFolder(t.Context(), g.at("new")))
	wantObjects(t, f.server, map[string]string{"new/": "of somebody else"})
}

// The same, and just before the answer about it the sign-in ends. That answer has no text, so only a list says it.
func TestNewFolderWhileTheSignInEnds(t *testing.T) {
	g, f := storeWithFront(t, nil)
	lists, isOver := listsLate(f.server, 30, false), false
	f.set(func(r *http.Request) mishap {
		if r.Method == http.MethodPut {
			f.server.Put("new/", "of somebody else")
		}
		return noMishap
	})
	f.answering(func(w http.ResponseWriter, r *http.Request) bool {
		if isOver = isOver || r.Method == http.MethodHead && f.server.Objects()["new/"] != ""; isOver {
			say(w, http.StatusBadRequest, "ExpiredToken")
		}
		return isOver || lists.answer(w, r)
	})
	if err := New(runtime).NewFolder(t.Context(), g.at("new")); !isOver || wire.CodeOf(err) != wire.CodeRemoteAuthFailed {
		t.Errorf("got %v (%s)", err, wire.CodeOf(err))
	}
}

// A folder with many files is one after one key.
func TestFolderInAStore(t *testing.T) {
	g, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.Page = 1 })
	for i := range 20 {
		server.Put(fmt.Sprint("d/", i), "")
	}
	files := New(runtime)
	if _, err := files.Folder(t.Context(), g.at("d")); err != nil {
		t.Fatal(err)
	}
	server.Requests()
	if _, err := files.Folder(t.Context(), g.at("d")); err != nil {
		t.Fatal(err)
	}
	if n := server.Requests(); n["ListObjectsV2"] != 1 || len(n) != 1 {
		t.Errorf("got the requests %v, want one list", n)
	}
	// A copy to a folder that is not there makes it.
	if _, err := files.Folder(t.Context(), g.at("nothing")); err != nil {
		t.Error(err)
	}
	_, err := files.Folder(t.Context(), g.at("d/1"))
	wantCode(t, err, wire.CodeNotAFolder)
}

// A server says for ever that there is more, or takes long for each page.
func TestSizeAlwaysEnds(t *testing.T) {
	old := countsFor
	defer func() { countsFor = old }()
	countsFor = 300 * time.Millisecond
	g, f := storeWithFront(t, nil)
	f.server.Put("d/a", "content")
	for _, entries := range []string{"", "<Contents><Key>d/%d</Key><ETag>x</ETag><Size>1</Size></Contents>"} {
		n := 0
		f.answering(func(w http.ResponseWriter, r *http.Request) bool {
			if !about(r, "prefix") || r.URL.Query().Get("prefix") == "fb-nothing/" {
				return false
			}
			f.mu.Lock()
			n++
			page := n
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/xml")
			text := entries
			if text != "" {
				text = fmt.Sprintf(text, page)
			}
			_, _ = fmt.Fprintf(w, "<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>%d</NextContinuationToken>%s</ListBucketResult>", page, text)
			return true
		})
		for _, kind := range []wire.EntryKind{wire.Folder, ""} { // the second one has to look for the kind too
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			size, err := New(runtime).Size(ctx, g.at("d"), kind, wire.OperationMove)
			for entries != "" && wire.CodeOf(err) == wire.CodeRemoteTimeout && countsFor < 5*time.Second { // slow computers need more for the first page
				countsFor *= 4
				size, err = New(runtime).Size(ctx, g.at("d"), kind, wire.OperationMove)
			}
			if cancel(); entries == "" { // nobody knows anything of it, and "at least 0 files" would look like an empty folder
				wantCode(t, err, wire.CodeRemoteTimeout)
			} else if err != nil || size.Complete || size.Objects == 0 || size.Way != wire.WayCopy {
				t.Errorf("kind %q: got %+v, %v", kind, size, err)
			}
		}
	}
	// The question how things are deleted has no answer.
	hangs := make(chan struct{})
	defer close(hangs)
	f.answering(func(_ http.ResponseWriter, r *http.Request) bool {
		if about(r, "versioning") {
			<-hangs
		}
		return about(r, "versioning")
	})
	_, err := New(runtime).Size(t.Context(), g.at("d"), wire.Folder, wire.OperationDelete)
	wantCode(t, err, wire.CodeRemoteTimeout)
}
