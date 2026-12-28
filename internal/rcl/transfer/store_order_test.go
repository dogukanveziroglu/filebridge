package transfer

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
)

// A server that sends all markers first, and then all versions. What it says has to have the same meaning as elsewhere, also if a
// page ends between two versions of a file, and if some are from the time before the bucket kept them.
func TestVersionsBehindAllMarkers(t *testing.T) {
	g, server := objectStore(t, nil)
	server.Put("d/z", "from before")
	server.Set(func(w *s3test.Switches) { w.Versions, w.MarkersFirst = s3test.Enabled, true })
	for _, key := range []string{"d/a", "d/a b", "d/a/b", "d/z"} {
		for i := range 4 {
			server.Put(key, fmt.Sprint(i))
			if i%2 == 0 {
				server.Delete(key)
				server.Delete(key)
			}
		}
	}
	server.Delete("d/a/b")
	server.Put("d/only", "a version")
	want := server.Versions()
	withBucket(t, New(runtime), g.id, func(ctx context.Context, s *bucket) {
		for _, page := range []int{1, 2, 3, 5, 0} {
			server.Set(func(w *s3test.Switches) { w.Page = page })
			seen := 0
			if err := s.versions(ctx, "d/", func(got []stored) error {
				seen++
				if !slices.EqualFunc(got, want[got[0].key], func(a stored, b s3test.Version) bool { return a.version == b.ID && a.isMarker == b.IsMarker }) {
					t.Errorf("pages of %d: %q has %+v, want %+v", page, got[0].key, got, want[got[0].key])
				}
				return nil
			}); err != nil || seen != len(want) {
				t.Errorf("pages of %d: %d names, %v", page, seen, err)
			}
		}
	})
}

func TestInOrder(t *testing.T) {
	const first, second, third = "01HF7YAT000000000000000001", "01HF7YAT000000000000000002", "01HF7YAT000000000000000003"
	const early, late = "2023-11-14T22:13:20Z", "2023-11-14T22:13:21Z"
	entry := func(kind, id, time string, isLatest bool) versionEntry {
		return versionEntry{XMLName: xml.Name{Local: kind}, Key: "a", VersionId: id, LastModified: time, IsLatest: isLatest}
	}
	marker := func(id, time string, isLatest bool) versionEntry { return entry("DeleteMarker", id, time, isLatest) }
	version := func(id, time string, isLatest bool) versionEntry { return entry("Version", id, time, isLatest) }
	for _, test := range []struct {
		name string
		page []versionEntry
		want string // the ids, or nothing if nobody can tell
	}{
		{"the marker is between them", []versionEntry{marker(second, early, false), version(third, early, true), version(first, early, false)}, third + second + first},
		{"the marker is on top", []versionEntry{marker(third, early, true), version(second, early, false)}, third + second},
		{"an old version from before", []versionEntry{marker(second, late, true), version("null", late, false)}, second + "null"},
		{"the same between two others", []versionEntry{marker(second, late, false), version(third, late, true), version("null", early, false)}, third + second + "null"},
		{"in the same second", []versionEntry{marker(second, late, false), version(third, late, true), version("null", late, false)}, ""},
		{"without a time", []versionEntry{marker(second, "", false), version(third, "", true), version("null", "", false)}, ""},
		// Other ids say nothing, and other servers send everything in order.
		{"with other ids", []versionEntry{marker("b", late, true), marker("c", early, false), version("a", late, false)}, "bca"},
		{"already mixed", []versionEntry{version(first, early, true), marker(third, early, false)}, first + third},
	} {
		got, isKnown := inOrder(slices.Clone(test.page), "")
		ids := ""
		for _, e := range got {
			ids += e.VersionId
		}
		if ids != test.want || isKnown != (test.want != "") {
			t.Errorf("%s: got %s, %t, want %s", test.name, ids, isKnown, test.want)
		}
	}
	// The next page goes on with the last key, whatever the alphabet says.
	page := []versionEntry{marker(second, early, true), version(first, early, false), version(third, early, true)}
	page[2].Key = "b"
	if got, isKnown := inOrder(page, "a"); !isKnown || got[0].Key != "b" || got[2].VersionId != first {
		t.Errorf("the last key is a: got %+v, %t", got, isKnown)
	}
}

// While SeaweedFS is at work on a name, its list says for a moment that none of the versions is the latest one. That must not end
// anything, and nobody may take the bucket for one without markers because of it.
func TestVersionsWithoutALatestOneForAMoment(t *testing.T) {
	g, f := storeWithFront(t, nil)
	f.server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	for _, key := range []string{"d/a", "d/b", "d/c"} {
		f.server.Put(key, "1")
		f.server.Put(key, "2")
	}
	for _, withMarker := range []bool{false, true} {
		if withMarker {
			f.server.Delete("d/b")
		}
		asked := 0
		f.answering(func(w http.ResponseWriter, r *http.Request) bool {
			if !r.URL.Query().Has("versions") {
				return false
			}
			answer := httptest.NewRecorder()
			f.server.ServeHTTP(answer, r)
			body := answer.Body.String()
			if asked++; asked < 3 {
				b := strings.Index(body, "<Key>d%2Fb</Key>")
				if b < 0 {
					t.Errorf("the name is not on the page: %s", body)
				}
				body = body[:b] + strings.Replace(body[b:], "<IsLatest>true</IsLatest>", "<IsLatest>false</IsLatest>", 1)
			}
			_, _ = io.WriteString(w, body)
			return true
		})
		withBucket(t, New(runtime), g.id, func(ctx context.Context, s *bucket) {
			var names []string
			err := s.versions(ctx, "d/", func(all []stored) error {
				names = append(names, all[0].key)
				if all[0].version != f.server.Versions()[all[0].key][0].ID {
					t.Errorf("on top of %q is %+v", all[0].key, all[0])
				}
				return nil
			})
			if err != nil || !slices.Equal(names, []string{"d/a", "d/b", "d/c"}) || asked != 3 || s.shared().get(&s.shared().noMarkers) {
				t.Errorf("with a marker %t: got %q, %v, after %d lists", withMarker, names, err, asked)
			}
		})
	}
}

// A list that comes late must not cost somebody the content of a file whose name looks like that of a folder.
func TestNewFolderOverAFileThatNoListShows(t *testing.T) {
	g, f := storeWithFront(t, nil)
	f.server.Put("late/", "this is content")
	f.answering(func(w http.ResponseWriter, r *http.Request) bool {
		if !r.URL.Query().Has("list-type") {
			return false
		}
		_, _ = io.WriteString(w, `<ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>`)
		return true
	})
	withBucket(t, New(runtime), g.id, func(ctx context.Context, s *bucket) {
		if err := s.putFolder(ctx, "late/"); !errors.Is(err, queue.ErrExists) {
			t.Errorf("got %v, want ErrExists", err)
		}
	})
	wantObjects(t, f.server, map[string]string{"late/": "this is content"})
}
