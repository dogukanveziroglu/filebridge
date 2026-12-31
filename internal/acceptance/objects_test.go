//go:build unix

package acceptance

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests are about object stores, see docs/design/objects.md. They believe nothing that the engine says about files:
// they look into the bucket. What goes wrong there is in objectfaults_test.go.

// bucket is a server of its own with one bucket, and the connection through which the engine gets there.
type bucket struct {
	*place
	inside lookInside
	server *s3test.Server // the same, or nil if it is a real one
	// hasLarge says that some of the files are so large that they are copied in parts, and files how many there are.
	hasLarge bool
	files    int
}

// lookInside is a bucket as its server shows it to others than the engine.
type lookInside interface {
	// Put writes an object.
	Put(key, content string) s3test.Version
	// Objects returns what can be seen, and Versions also what is hidden, the newest first.
	Objects() map[string]string
	Versions() map[string][]s3test.Version
	// Unfinished returns the keys of copies in parts that have not ended.
	Unfinished() []string
}

const s3Secret = "s3-pass-4711"

func inBucket(e *engine, set func(*s3test.Switches)) *bucket {
	e.t.Helper()
	return kindOfBucket{set: set}.on(e)
}

// on starts a server of this kind for an engine.
func (kind kindOfBucket) on(e *engine) *bucket {
	e.t.Helper()
	var inside lookInside
	var server *s3test.Server
	var options map[string]string
	if kind.real != "" {
		b := objectServers[kind.real].start(e.t, kind.versioning, kind.hasLocks)
		inside, options = b, b.options
	} else {
		server = s3test.Start(e.t)
		if kind.set != nil {
			server.Set(kind.set)
		}
		inside, options = server, server.Options()
		options["secret_access_key"] = s3Secret
	}
	maps.Copy(options, kind.options)
	e.secrets = append(e.secrets, options["secret_access_key"])
	// The folder is an empty one: what the helpers of the other tests find on the disk is not about a bucket.
	p := &place{engine: e, root: e.t.TempDir(), connection: e.add("s3", s3test.Bucket, options), remote: true}
	return &bucket{place: p, inside: inside, server: server, hasLarge: kind.options != nil}
}

// put writes objects, as another program would. Each content says where it was first, so no two are the same.
func (b *bucket) put(keys ...string) {
	for _, key := range keys {
		content := "this is " + key
		if strings.HasSuffix(key, "/") {
			content = ""
		} else if b.files++; b.hasLarge && b.files%5 == 1 {
			content += strings.Repeat(" ", 5<<20)
		}
		b.inside.Put(key, content)
	}
}

// objects is everything that can be seen in the bucket.
func (b *bucket) objects() tree { return b.inside.Objects() }

// versions is all that the bucket has, also what is hidden. The numbers of the versions tell whether something is the same
// or a copy of it.
func (b *bucket) versions() tree {
	all := tree{}
	for key, versions := range b.inside.Versions() {
		for i, v := range versions {
			what := "marker"
			if !v.IsMarker {
				what = "version " + v.Content
			}
			all[fmt.Sprintf("%s, number %d from the top", key, i+1)] = v.ID + " " + what
		}
	}
	return all
}

func (b *bucket) wantObjects(want tree) {
	b.t.Helper()
	compareTrees(b.t, "the bucket", b.objects(), want)
	b.nothingOfOurs()
}

func (b *bucket) wantVersions(want tree) {
	b.t.Helper()
	compareTrees(b.t, "the versions in the bucket", b.versions(), want)
	b.nothingOfOurs()
}

// nothingOfOurs checks that no object of the try-out is left, no part of a copy, and nothing in a trash that the list of
// the trash does not have.
func (b *bucket) nothingOfOurs() {
	b.t.Helper()
	inTrash := b.trash()
	for key, versions := range b.inside.Versions() {
		if name := path.Base(key); strings.HasPrefix(name, "fb-") {
			b.t.Errorf("an object of ours is left: %q with %d versions", key, len(versions))
		}
		if strings.Contains(key, ".filebridge-trash/") && !versions[0].IsMarker && !slices.ContainsFunc(inTrash, func(entry wire.TrashEntry) bool {
			_, ok := isAtOrIn(key, entry.Place)
			return ok
		}) {
			b.t.Errorf("%q is in the trash, and the list of the trash does not say so", key)
		}
	}
	if left := b.inside.Unfinished(); len(left) > 0 {
		b.t.Errorf("copies in parts have not ended: %q", left)
	}
}

// sizeOf returns the number and the size of the objects of a thing.
func (all tree) sizeOf(thing string) (objects, bytes int64) {
	for key, content := range all {
		if _, ok := isAtOrIn(key, thing); ok {
			objects, bytes = objects+1, bytes+int64(len(content))
		}
	}
	return objects, bytes
}

// served waits for the end of a transfer that has to do everything it was asked for in the bucket, and returns its items by
// the paths of their sources. The warnings have to begin with those that are given.
func (b *bucket) served(id string, before tree, warnings ...string) map[string]wire.TransferItem {
	b.t.Helper()
	t, items := b.finished(id), b.items(id, "")
	things := int64(len(items))
	if t.Files != (wire.FileCounts{Total: things, Done: things}) || t.Bytes != (wire.ByteCounts{}) || t.Reason != nil || t.Objects != nil || !t.Scanned || t.FinishedAt == nil {
		b.t.Errorf("not all of %d things are done: %s; %+v, %+v", things, summary(t), t.Bytes, t.Objects)
	}
	if !slices.EqualFunc(slices.Sorted(slices.Values(t.Warnings)), slices.Sorted(slices.Values(warnings)), strings.HasPrefix) {
		b.t.Errorf("the warnings are %q, want %q", t.Warnings, warnings)
	}
	bySource := map[string]wire.TransferItem{}
	for _, item := range items {
		at := item.Source.Path
		bySource[at] = item
		if item.State != wire.ItemDone || item.Verified != "server" || item.Error != nil || item.Attempts != 0 {
			b.t.Errorf("%q: %+v, %+v", at, item, item.Error)
		}
		if _, bytes := before.sizeOf(at); before != nil && (item.Size == nil || *item.Size != bytes) {
			b.t.Errorf("%q has the size %v, want %d", at, item.Size, bytes)
		}
	}
	return bySource
}

// sizeOf asks the engine what a deletion or a move would take.
func (b *bucket) sizeOf(at string, operation wire.Operation) (size wire.Size) {
	b.t.Helper()
	query := url.Values{"path": {at}, "for": {string(operation)}}
	if err := b.do(http.MethodGet, "/v1/connections/"+b.connection+"/size?"+query.Encode(), nil, &size); err != nil {
		b.t.Fatal(err)
	}
	return size
}

func (b *bucket) check() (c wire.Check) {
	b.t.Helper()
	if err := b.do(http.MethodPost, "/v1/connections/"+b.connection+"/check", nil, &c); err != nil {
		b.t.Fatal(err)
	}
	return c
}

func (b *bucket) newFolder(at string) error {
	return b.do(http.MethodPost, "/v1/connections/"+b.connection+"/folders", wire.NewFolder{Path: at}, nil)
}

func (b *bucket) newFile(at string) error {
	return b.do(http.MethodPost, "/v1/connections/"+b.connection+"/files", wire.NewFile{Path: at}, nil)
}

// kindOfBucket is how a server behaves, and what is different because of that.
type kindOfBucket struct {
	name string
	set  func(*s3test.Switches)
	way  wire.Way
	days int // see wire.Check
	// ignores says that the server ignores conditions, and hadVersions that older versions can stay behind a deletion.
	ignores, hadVersions bool
	options              map[string]string // more of the connection
	// real is the name of a real server, and versioning what its bucket says about versions. noNames are parts of names that
	// it does not take, or makes others of.
	real       string
	versioning s3test.Versioning
	hasLocks   bool // of a real server
	noNames    []string
	// noFolderVersions says that the bucket keeps no versions of the markers of folders.
	noFolderVersions bool
	// noTwice says that the server can lose a version if two requests at the same time delete the marker above it. An engine that
	// was killed and the next one can send such requests.
	noTwice bool
}

// afterDays is a rule of a bucket that deletes old versions.
func afterDays(days int) string {
	return fmt.Sprintf("<Rule><ID>old</ID><Status>Enabled</Status><Filter><Prefix></Prefix></Filter><NoncurrentVersionExpiration><NoncurrentDays>%d</NoncurrentDays></NoncurrentVersionExpiration></Rule>", days)
}

var kindsOfBuckets = []kindOfBucket{
	{name: "without versions", way: wire.WayCopy},
	{name: "with versions", way: wire.WayVersions, set: func(s *s3test.Switches) { s.Versions, s.Page = s3test.Enabled, 7 }},
	{name: "with a rule that ends old versions", way: wire.WayVersions, days: 30, set: func(s *s3test.Switches) { s.Versions, s.Rules = s3test.Enabled, afterDays(30) }},
	{name: "with versions that are suspended", way: wire.WayCopy, hadVersions: true, set: func(s *s3test.Switches) { s.Versions = s3test.Suspended }},
	{name: "with versions but not for all names", way: wire.WayCopy, hadVersions: true, set: func(s *s3test.Switches) { s.Versions, s.ExcludedPrefixes = s3test.Enabled, []string{"tmp/"} }},
	{name: "as in MinIO", way: wire.WayVersions, noFolderVersions: true, set: func(s *s3test.Switches) { s.Versions, s.NoFolderVersions = s3test.Enabled, true }},
	{name: "without conditions", way: wire.WayCopy, ignores: true, set: func(s *s3test.Switches) {
		s.IgnoresNew, s.IgnoresSource, s.IgnoresDeleted, s.Page = true, true, true, 3
	}},
	{name: "with versions and without conditions", way: wire.WayVersions, ignores: true, set: func(s *s3test.Switches) {
		s.Versions, s.IgnoresNew, s.IgnoresSource, s.IgnoresDeleted = s3test.Enabled, true, true, true
	}},
	{name: "on an old server", way: wire.WayCopy, set: func(s *s3test.Switches) {
		s.RefusesMany, s.NoEncoding, s.NoChecksums, s.RandomETags = true, true, true, true
	}},
	// Only very large files are copied in parts. No service takes smaller parts than those of this option.
	{name: "with copies in parts", way: wire.WayCopy, options: map[string]string{"copy_cutoff": "5Mi"}},
	// What was found out at real servers, see TestObjectStoreOnRealServers.
	{name: "as at Versity", way: wire.WayVersions, set: func(s *s3test.Switches) { s.Versions, s.MarkersFirst, s.Page = s3test.Enabled, true, 7 }},
	{name: "as at SeaweedFS", way: wire.WayVersions, noFolderVersions: true, set: func(s *s3test.Switches) {
		s.Versions, s.NoFolderVersions, s.RealFolders = s3test.Enabled, true, true
	}},
	{name: "as at Garage", way: wire.WayCopy, ignores: true, set: func(s *s3test.Switches) { s.IgnoresNew, s.IgnoresDeleted, s.AnyVersion = true, true, true }},
	{name: "with versions that are suspended and have no name", way: wire.WayCopy, hadVersions: true, set: func(s *s3test.Switches) { s.Versions, s.NoNullID = s3test.Suspended, true }},
}

// Each thing that a user can do with files in a bucket, one after the other. All numbers have to be those of the bucket.
func TestObjectStore(t *testing.T) {
	t.Parallel()
	for _, kind := range kindsOfBuckets {
		t.Run(kind.name, func(t *testing.T) { t.Parallel(); doEverythingInABucket(t, kind) })
	}
}

func doEverythingInABucket(t *testing.T, kind kindOfBucket) {
	b := kind.on(start(t))
	for _, key := range []string{"photos/", "photos/a.jpg", "photos/a (2).jpg", "photos/2025/", "photos/2025/b+%41 é.jpg", "photos/2025//c", "photos/e\u0301", "photos/é",
		"photos/line\nbreak", "photos2/a.jpg", "docs/one.txt", "docs/two.txt", "docs/two.txt.old", "archive/old.txt"} {
		if !slices.ContainsFunc(kind.noNames, func(part string) bool { return strings.Contains(key, part) }) {
			b.put(key)
		}
	}
	for i := range 40 {
		b.put(fmt.Sprintf("photos/2026/%02d.jpg", i))
	}
	keeps := kind.way == wire.WayVersions || kind.name == "with versions but not for all names"
	ignores, older := []string(nil), []string(nil)
	if kind.ignores {
		ignores = []string{"This server does not protect files that somebody writes meanwhile."}
	}
	if kind.hadVersions {
		older = []string{"This bucket has kept versions before"}
	}

	c := b.check()
	if c.Trash != kind.way || kind.way == wire.WayVersions && (c.Days == nil || *c.Days != kind.days) || c.Conditions != nil || !c.Complete || len(c.Warnings) != 0 {
		t.Errorf("the check says %+v, days %v", c, c.Days)
	}

	// A new name.
	now := b.objects()
	objects, bytes := now.sizeOf("photos")
	size := b.sizeOf("photos", wire.OperationMove)
	if size.Way != wire.WayCopy || size.Objects != objects || size.Bytes != bytes || !size.Complete || size.Refused != nil {
		t.Errorf("%d objects with %d bytes are said to be %+v", objects, bytes, size)
	}
	if b.server != nil {
		b.server.Requests()
	}
	item := b.served(b.rename(b.sources("photos")[0], "pictures"), now, ignores...)["photos"]
	if item.Target == nil || item.Target.Path != "pictures" || item.Trashed != nil {
		t.Errorf("photos is said to be at %+v, %+v", item.Target, item.Trashed)
	}
	now = now.after(t, nil, rename{"photos", "pictures"})
	b.wantObjects(now)
	if b.server != nil {
		sent, inParts := int64(0), 0
		for name, n := range b.server.Requests() {
			sent += int64(n)
			if name == "CompleteMultipartUpload" {
				inParts = n
			}
		}
		if (inParts > 0) != (kind.options != nil) {
			t.Errorf("%d files were copied in parts", inParts)
		}
		if sent < size.Requests/2 || !kind.ignores && kind.name != "on an old server" && kind.name != "with versions" && sent > size.Requests*5/4+40 {
			t.Errorf("the engine has sent %d requests, and said that it would be about %d", sent, size.Requests)
		}
		t.Logf("%d requests for %d objects, announced were %d", sent, objects, size.Requests)
	}

	// Since the first change, it is known whether each file needs a look before each step.
	if again := b.sizeOf("pictures", wire.OperationMove); kind.ignores && again.Requests < 4*objects {
		t.Errorf("without conditions, %d objects are said to take %d requests", objects, again.Requests)
	}

	// Another folder of the bucket, for a folder and a file at once.
	items := b.served(b.move("archive", b.sources("pictures", "docs/one.txt")...), now, slices.Repeat(ignores, 2)...)
	for from, to := range map[string]string{"pictures": "archive/pictures", "docs/one.txt": "archive/one.txt"} {
		if at := items[from].Target; at == nil || at.Path != to {
			t.Errorf("%s is said to be at %+v", from, at)
		}
	}
	now = now.after(t, nil, rename{"pictures", "archive/pictures"}, rename{"docs/one.txt", "archive/one.txt"})
	b.wantObjects(now)

	// Into the trash and back.
	if c := b.check(); c.Conditions == nil || *c.Conditions == kind.ignores {
		t.Errorf("after the first copies, the check says %+v", c.Conditions)
	}
	before := b.versions()
	remove := func() (id string, entries map[string]wire.TrashEntry) {
		t.Helper()
		warnings := append(slices.Repeat(ignores, 2), slices.Repeat(older, 2)...)
		if kind.way == wire.WayVersions {
			warnings = nil
		}
		id = b.remove(b.sources("archive/pictures", "docs/two.txt")...)
		items := b.served(id, now, warnings...)
		places := map[string]string{}
		var renames []rename
		for _, at := range []string{"archive/pictures", "docs/two.txt"} {
			places[at] = at
			if kind.way == wire.WayCopy {
				places[at] = b.placeInTrash(id, items[at], false)
				renames = append(renames, rename{at, places[at]})
			} else if trashed := items[at].Trashed; trashed == nil || trashed.Path != at {
				t.Errorf("%s is said to be at %+v", at, trashed)
			}
		}
		after := now.after(t, nil, renames...)
		if kind.way == wire.WayVersions {
			after = now.without(t, "docs/two.txt")
			maps.DeleteFunc(after, func(key, _ string) bool { _, ok := isAtOrIn(key, "archive/pictures"); return ok })
		}
		b.wantObjects(after)
		entries = b.wantTrash(places)
		for at, entry := range entries {
			objects, bytes := now.sizeOf(at)
			if entry.Way != kind.way || entry.Objects == nil || *entry.Objects != objects || entry.Size == nil || *entry.Size != bytes || entry.UntilUnknown || entry.Transfer != id {
				t.Errorf("an entry with %d objects and %d bytes is %s", objects, bytes, inJSON(entry))
			}
			if days := kind.days; (entry.Until != nil) != (days > 0) || days > 0 && entry.Until.Sub(entry.DeletedAt.AddDate(0, 0, days)).Abs() > time.Hour {
				t.Errorf("%s is kept until %v", at, entry.Until)
			}
		}
		if got := b.transfer(http.MethodGet, id, ""); got.InTrash != 2 {
			t.Errorf("%d things are in the trash", got.InTrash)
		}
		return id, entries
	}
	id, entries := remove()
	var fromTrash []string
	if kind.way == wire.WayCopy {
		fromTrash = slices.Repeat(ignores, 2)
	}
	came := b.served(b.restore(id), nil, fromTrash...)
	for at, entry := range entries {
		if item, ok := came[entry.Place]; !ok || item.Target == nil || item.Target.Path != at {
			t.Errorf("%s is not said to have come from %s: %s", at, entry.Place, inJSON(came))
		}
	}
	b.wantObjects(now)
	b.wantTrash(nil)
	if kind.way == wire.WayVersions && !kind.noFolderVersions { // which has made its folders anew
		b.wantVersions(before) // the same versions, and not copies of them
	}

	// Gone for good: first one thing, then all the rest.
	_, entries = remove()
	objects, bytes = now.sizeOf("archive/pictures")
	_, more := now.sizeOf("docs/two.txt")
	if totals := b.totals(); totals.Things != 2 || totals.Bytes != bytes+more || totals.Unsized != 0 || totals.Left != 0 || totals.Earlier != (wire.Versions{}) {
		t.Errorf("the totals of %d objects and %d bytes are %+v", objects+1, bytes+more, totals)
	}
	b.gone(b.erase(entries["docs/two.txt"]), entries["docs/two.txt"])
	now = now.without(t, "docs/two.txt")
	b.wantTrash(map[string]string{"archive/pictures": entries["archive/pictures"].Place})
	b.gone(b.empty(), entries["archive/pictures"])
	maps.DeleteFunc(now, func(key, _ string) bool { _, ok := isAtOrIn(key, "archive/pictures"); return ok })
	b.wantObjects(now)
	b.wantTrash(nil)
	for key, versions := range b.inside.Versions() {
		_, isGone := isAtOrIn(key, "archive/pictures")
		if isGone = isGone || key == "docs/two.txt"; isGone && !kind.hadVersions || strings.Contains(key, ".filebridge-trash") {
			t.Errorf("%q still has %d versions: %+v", key, len(versions), versions[0])
		}
		if !isGone && !keeps && !kind.hadVersions && len(versions) != 1 {
			t.Errorf("%q has %d versions", key, len(versions))
		}
	}

	// New folders are there without a file, and take no name that something has. Neither do new files.
	if err := errors.Join(b.newFolder("docs/new"), b.newFile("docs/İki satır.txt"), b.newFile("nowhere/yet")); err != nil {
		t.Error(err)
	}
	now["docs/new/"], now["docs/İki satır.txt"], now["nowhere/yet"] = "", "", ""
	for _, taken := range []string{"docs/new", "archive", "archive/one.txt", "nowhere/yet"} {
		wantCode(t, b.newFolder(taken), wire.CodeExists)
		wantCode(t, b.newFile(taken), wire.CodeExists)
	}
	wantCode(t, b.newFile("archive/one.txt/new"), wire.CodeNotAFolder)
	b.wantObjects(now)
	b.served(b.rename(b.sources("docs/new")[0], "newer"), now, ignores...)
	b.wantObjects(now.after(t, nil, rename{"docs/new", "docs/newer"}))
}

// placeInTrash returns where a deleted thing is now. Its folder has to have the name of the design. After a failure, the thing
// itself can have another one there.
func (b *bucket) placeInTrash(id string, item wire.TransferItem, canHaveOther bool) string {
	b.t.Helper()
	at := item.Source.Path
	if item.Trashed == nil {
		b.t.Fatalf("%s is not said to be in the trash: %+v", at, item)
	}
	place := item.Trashed.Path
	operation := path.Dir(place)
	parts := operationFolder.FindStringSubmatch(path.Base(operation))
	if parts == nil || !strings.HasSuffix(id, parts[2]) || path.Dir(operation) != path.Join(folderOf(at), ".filebridge-trash") || path.Base(place) != path.Base(at) && !canHaveOther {
		b.t.Fatalf("%s is said to be at %s", at, place)
	}
	return place
}

// wantSaid runs a command that has to end with a code, and to say these things. It returns the output.
func (b *bucket) wantSaid(code int, args []string, texts ...string) string {
	b.t.Helper()
	out, errOut, got := b.run("", args...)
	if got != code {
		b.t.Errorf("%q: code %d, want %d\n%s%s", args, got, code, out, errOut)
	}
	wantTexts(b.t, strings.Join(args, " "), out+errOut, texts...)
	return out
}

// The same with the commands, as somebody uses them who reads what they say.
func TestObjectStoreWithCommands(t *testing.T) {
	t.Parallel()
	for _, kind := range kindsOfBuckets[:4] {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			b := kind.on(start(t))
			b.put("photos/a.jpg", "photos/b.jpg", "photos/2025/c.jpg", "docs/one.txt", "docs/two.txt", "archive/old.txt")
			at := func(path string) string { return b.connection + ":" + path }
			now := b.objects()
			isHidden := kind.way == wire.WayVersions

			how := []string{"This service cannot rename. It copies every file that is moved or deleted, and then the original goes."}
			if isHidden {
				how = []string{"The bucket hides deleted things and keeps them"}
				if kind.days > 0 {
					how = []string{fmt.Sprintf("keeps them for %d days, as its rules say", kind.days)}
				}
			}
			b.wantSaid(0, []string{"connections", "check", b.connection}, how...)
			b.wantSaid(0, []string{"rename", at("photos"), "pictures"}, `Renamed to "pictures"`)
			now = now.after(t, nil, rename{"photos", "pictures"})
			b.wantObjects(now)
			b.wantSaid(1, []string{"rename", at("docs/one.txt"), "two.txt"}, "two.txt")
			b.wantObjects(now)
			b.wantSaid(0, []string{"mv", at("pictures"), at("docs/one.txt"), at("archive")}, "Moved to "+at("archive")+": 2")
			now = now.after(t, nil, rename{"pictures", "archive/pictures"}, rename{"docs/one.txt", "archive/one.txt"})
			b.wantObjects(now)

			said := []string{"Moved to the trash: 2", "The bucket keeps what was deleted, and only hides it."}
			if !isHidden {
				said = []string{"Moved to the trash: 2", at("archive/.filebridge-trash/"), at("docs/.filebridge-trash/")}
			}
			b.wantSaid(0, []string{"rm", at("archive/pictures"), at("docs/two.txt")}, said...)
			entries := b.inTrash("archive/pictures", "docs/two.txt")
			folder, file := entries[0], entries[1]
			isAt := []string{folder.ID, file.ID, at("archive/pictures/"), at("docs/two.txt"), at(folder.Place), at(file.Place)}
			if isHidden {
				isAt = []string{folder.ID, file.ID, at("archive/pictures/"), at("docs/two.txt"), "kept by the bucket"}
				if kind.days > 0 {
					isAt[4] = "kept by the bucket until " + folder.DeletedAt.AddDate(0, 0, kind.days).Local().Format("2 January 2006")
				}
			}
			b.wantSaid(0, []string{"trash", b.connection}, isAt...)
			b.wantSaid(0, []string{"trash", "restore", file.ID, folder.ID}, "Put back: 2")
			b.wantObjects(now)

			b.wantSaid(0, []string{"rm", at("archive/pictures"), at("docs/two.txt")})
			entries = b.inTrash("archive/pictures", "docs/two.txt")
			b.wantSaid(2, []string{"trash", "delete", entries[1].ID}, "add --yes")
			b.wantSaid(0, []string{"trash", "delete", "--yes", entries[1].ID}, "Deleted for good: 1")
			_, bytes := now.sizeOf("archive/pictures")
			b.wantSaid(0, []string{"trash", "empty", "--yes", b.connection}, "This deletes 1 thing", fmt.Sprintf("The files have %d B.", bytes), "Deleted for good: 1")
			for key := range now {
				if _, ok := isAtOrIn(key, "archive/pictures"); ok || key == "docs/two.txt" {
					delete(now, key)
				}
			}
			b.wantObjects(now)
			b.wantTrash(nil)

			b.wantSaid(0, []string{"mkdir", at("docs/new")})
			now["docs/new/"] = ""
			b.wantObjects(now)
			b.wantSaid(1, []string{"mkdir", at("docs/new")}, "\"new\"")
			b.wantSaid(1, []string{"rm", at("docs/nothing")}, "docs/nothing")
			b.wantSaid(1, []string{"rm", at("")})
			b.wantObjects(now)
		})
	}
}

// A copy goes in both directions, and so does a move from another connection. What is in the bucket cannot go to another
// connection yet, and nothing happens to it.
func TestObjectStoreAndAnotherConnection(t *testing.T) {
	t.Parallel()
	for _, kind := range kindsOfBuckets[:2] {
		t.Run(kind.name, func(t *testing.T) { t.Parallel(); goInAndOutOfABucket(t, kind) })
	}
}

func goInAndOutOfABucket(t *testing.T, kind kindOfBucket) {
	b := kind.on(start(t))
	here := onThisComputer(b.engine, t.TempDir())
	one := "one"
	if kind.real != "" { // which also takes a file in parts, if the connection says so
		one = strings.Repeat("one of many ", 1<<20)
	}
	put(t, here.root, map[string]string{"photos/a.jpg": "a", "photos/2025/b.jpg": "b", "one.txt": one, "back/": ""})
	b.put("archive/old.txt")
	now := b.objects()

	id := b.begin(wire.NewTransfer{Operation: wire.OperationMove, Sources: here.sources("photos", "one.txt"), Target: b.to("archive")})
	if got := b.finished(id); got.Files.Failed != 0 || got.Originals == nil || got.Originals.Done != 2 || got.Bytes.Done != int64(len("ab"+one)) {
		t.Errorf("a move into the bucket: %s, %+v", summary(got), got.Originals)
	}
	maps.Copy(now, tree{"archive/photos/a.jpg": "a", "archive/photos/2025/b.jpg": "b", "archive/one.txt": one})
	b.wantObjects(now)
	if entries := here.trash(); len(entries) != 2 {
		t.Errorf("in the trash of this computer are %+v", entries)
	}

	before := b.versions()
	out, err := b.ask(wire.NewTransfer{Operation: wire.OperationMove, Sources: b.sources("archive/photos"), Target: here.to("back")})
	if err == nil {
		if reason := b.leftAlone(out.ID); reason.Code != wire.CodeCannotMove && reason.Code != wire.CodeCannotErase {
			t.Errorf("a move out of the bucket has failed with %+v", reason)
		}
	} else if wire.CodeOf(err) != wire.CodeCannotMove {
		t.Errorf("a move out of the bucket was refused with %v", err)
	}
	b.wantVersions(before)
	b.complete(b.copy("", *here.to("back"), b.at("archive/photos"), b.at("archive/one.txt")))
	if got := readFile(t, here.disk("back/photos/2025/b.jpg")); got != "b" {
		t.Errorf("the copy has %q", got)
	}
	if readFile(t, here.disk("back/one.txt")) != one {
		t.Error("the copy of one.txt is another one")
	}
	b.wantVersions(before)
}

// What a key may not do, what the service has archived and what no program can name for certain is refused before anything
// has happened, with a reason that says what to do.
func TestObjectStoreRefuses(t *testing.T) {
	t.Parallel()
	enabled := func(more func(*s3test.Switches)) func(*s3test.Switches) {
		return func(s *s3test.Switches) { s.Versions = s3test.Enabled; more(s) }
	}
	without := func(right string) func(*s3test.Switches) {
		return func(s *s3test.Switches) { s.Denies = []string{right} }
	}
	archive := func(b *bucket) {
		b.server.Change("home/photos/b.jpg", func(v *s3test.Version) { v.Header = http.Header{"X-Amz-Storage-Class": {"GLACIER"}} })
	}
	for _, test := range []struct {
		name      string
		set       func(*s3test.Switches)
		change    func(b *bucket)
		operation wire.Operation
		code      wire.Code
		text      string
	}{
		{"a move without the right to delete", without("s3:DeleteObject"), nil, wire.OperationMove, wire.CodeRemoteDenied, "s3:DeleteObject"},
		{"a deletion without the right to delete", without("s3:DeleteObject"), nil, wire.OperationDelete, wire.CodeRemoteDenied, "s3:DeleteObject"},
		{"a deletion with versions without the right to delete", enabled(without("s3:DeleteObject")), nil, wire.OperationDelete, wire.CodeRemoteDenied, "s3:DeleteObject"},
		{"a deletion that nobody could undo", enabled(without("s3:DeleteObjectVersion")), nil, wire.OperationDelete, wire.CodeRemoteDenied, "s3:DeleteObjectVersion"},
		{"a deletion without seeing versions", enabled(without("s3:ListBucketVersions")), nil, wire.OperationDelete, wire.CodeRemoteDenied, "s3:ListBucketVersions"},
		{"a move without the right to write", without("s3:PutObject"), nil, wire.OperationMove, wire.CodeRemoteDenied, "s3:PutObject"},
		{"a move without the right to read", without("s3:GetObject"), nil, wire.OperationMove, wire.CodeRemoteDenied, "s3:GetObject"},
		{"a move of something in an archive", nil, archive, wire.OperationMove, wire.CodeCannotMove, "is archived (GLACIER)"},
		{"a deletion of something in an archive", nil, archive, wire.OperationDelete, wire.CodeCannotMove, "is archived (GLACIER)"},
		{"a name that some programs read as another folder", nil, func(b *bucket) { b.put("home/photos/../x") }, wire.OperationMove, wire.CodeCannotMove, "some programs read as another folder"},
		{"a file and a folder with one name", nil, func(b *bucket) { b.put("home/photos") }, wire.OperationDelete, wire.CodeChanged, "a file and a folder"},
		{"a list without a second page", func(s *s3test.Switches) { s.Page, s.NoNextPage = 3, true }, nil, wire.OperationMove, wire.CodeCannotMove, "cannot list more than 1,000 files"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			b := inBucket(start(t), test.set)
			b.put("home/photos/a.jpg", "home/photos/b.jpg", "home/photos/c.jpg", "home/photos/d.jpg", "home/photos/e.jpg", "home/other.txt", "there/x")
			if test.change != nil {
				test.change(b)
			}
			before := b.versions()
			var id string
			if test.operation == wire.OperationMove {
				id = b.move("there", b.sources("home/photos")...)
			} else {
				id = b.remove(b.sources("home/photos")...)
			}
			if reason := b.leftAlone(id); reason.Code != test.code || !strings.Contains(reason.Message, test.text) {
				t.Errorf("the reason is %s: %s", reason.Code, reason.Message)
			}
			left := b.versions()
			maps.DeleteFunc(left, func(key, content string) bool { // nobody may delete what the try-out has written
				return strings.HasPrefix(path.Base(key), "fb-") && test.code == wire.CodeRemoteDenied
			})
			compareTrees(t, "the versions in the bucket", left, before)
			b.wantTrash(nil)
			b.settled()
		})
	}
}

// The service refuses to delete some of the originals when all copies are there. The rest goes, the reason says where
// everything is, and another try finishes as soon as the key may delete them.
func TestObjectStoreKeepsSomeOriginals(t *testing.T) {
	t.Parallel()
	for _, kind := range kindsOfBuckets[:2] {
		for _, operation := range jobs[:2] {
			t.Run(fmt.Sprintf("%s %s", operation, kind.name), func(t *testing.T) {
				t.Parallel()
				b := kind.on(start(t))
				b.fillFor(30)
				b.server.Set(func(s *s3test.Switches) { s.Protected = []string{"home/photos/1/"} })
				j := b.prepareJob(kind, operation)
				j.begin()
				got := j.finished(j.id)
				failed := j.items(j.id, wire.ItemFailed)
				if got.Files.Done != 1 || len(failed) != 1 || failed[0].Error.Code != wire.CodeRemoteDenied || !strings.Contains(failed[0].Error.Message, "10 files") {
					t.Fatalf("%s, %+v", summary(got), failed)
				}
				now := b.objects()
				for key, content := range j.before {
					if strings.HasPrefix(key, "home/photos/") && (now[key] == content) != strings.HasPrefix(key, "home/photos/1/") && content != "" {
						t.Errorf("%q is at its old place: %t", key, now[key] == content)
					}
				}
				b.server.Set(func(s *s3test.Switches) { s.Protected = nil })
				j.transfer(http.MethodPost, j.id, "/retry")
				j.check()
			})
		}
	}
}

// A lock of the bucket keeps versions from being deleted for good. They stay in the trash and can be put back, and what has
// no lock goes. A deletion hides both.
func TestLockedFilesInABucket(t *testing.T) {
	t.Parallel()
	until := time.Now().AddDate(0, 0, 40)
	b := inBucket(start(t), func(s *s3test.Switches) { s.Versions, s.LockedUntil = s3test.Enabled, until })
	b.put("docs/contract.pdf", "docs/folder/a", "docs/folder/b")
	b.server.Set(func(s *s3test.Switches) { s.LockedUntil = time.Time{} })
	b.put("docs/folder/free", "docs/free.txt")
	before, versions := b.objects(), b.versions()
	things := []string{"docs/contract.pdf", "docs/folder", "docs/free.txt"}
	b.served(b.remove(b.sources(things...)...), before)
	entries := b.inTrash(things...)
	id := b.erase(entries...)
	if got := b.finished(id); got.Files != (wire.FileCounts{Total: 3, Done: 1, Failed: 2}) {
		t.Errorf("deleting for good: %s", summary(got))
	}
	for _, item := range b.items(id, wire.ItemFailed) {
		if e := item.Error; e.Code != wire.CodeCannotErase || !strings.Contains(e.Message, until.Local().Format("2 January 2006")) && !strings.Contains(e.Message, until.UTC().Format("2 January 2006")) {
			t.Errorf("%s: the reason does not say until when: %s: %s", item.Source.Path, e.Code, e.Message)
		}
	}
	b.wantTrash(map[string]string{things[0]: things[0], things[1]: things[1]})
	for key, versions := range b.server.Versions() {
		if isGone := key == "docs/folder/free" || key == "docs/free.txt"; isGone || len(versions) != 2 || !versions[0].IsMarker {
			t.Errorf("%q has %d versions", key, len(versions))
		}
	}
	back, err := b.restoreEntries(entries[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	b.served(back.ID, nil)
	b.wantObjects(tree{things[0]: before[things[0]]})
	if at := things[0] + ", number 1 from the top"; b.versions()[at] != versions[at] {
		t.Errorf("another version has come back: %q", b.versions()[at])
	}
}

// If nobody may read the rules of the bucket, or whether it keeps versions, the user hears that.
func TestObjectStoreWithoutKnowing(t *testing.T) {
	t.Parallel()
	t.Run("the rules", func(t *testing.T) {
		t.Parallel()
		b := inBucket(start(t), func(s *s3test.Switches) {
			s.Versions, s.Denies = s3test.Enabled, []string{"s3:GetLifecycleConfiguration"}
		})
		b.put("docs/a.txt")
		if c := b.check(); c.Trash != wire.WayVersions || c.Days != nil {
			t.Errorf("the check says %+v", c)
		}
		b.wantSaid(0, []string{"connections", "check", b.connection}, "s3:GetLifecycleConfiguration")
		before := b.objects()
		b.served(b.remove(b.sources("docs/a.txt")...), before)
		if entry := b.inTrash("docs/a.txt")[0]; entry.Until != nil || !entry.UntilUnknown {
			t.Errorf("the entry is %+v", entry)
		}
		b.wantSaid(0, []string{"trash"}, "its rules may delete it", "s3:GetLifecycleConfiguration")
	})
	t.Run("the versions", func(t *testing.T) {
		t.Parallel()
		b := inBucket(start(t), func(s *s3test.Switches) {
			s.Versions, s.Denies = s3test.Enabled, []string{"s3:GetBucketVersioning"}
		})
		b.put("docs/a.txt")
		before := b.objects()
		id := b.remove(b.sources("docs/a.txt")...)
		// But the service names a version of what the try-out writes.
		item := b.served(id, before, "This bucket has kept versions before")["docs/a.txt"]
		b.wantObjects(before.after(t, nil, rename{"docs/a.txt", b.placeInTrash(id, item, false)}))
		b.served(b.restore(id), nil)
		b.wantObjects(before)
	})
	t.Run("the versions, for a new name", func(t *testing.T) {
		t.Parallel()
		b := inBucket(start(t), func(s *s3test.Switches) {
			s.Versions, s.Denies = s3test.Enabled, []string{"s3:GetBucketVersioning", "s3:ListBucketVersions", "s3:DeleteObjectVersion"}
		})
		b.put("docs/a.txt")
		before := b.objects()
		b.served(b.rename(b.sources("docs/a.txt")[0], "b.txt"), before)
		// The bucket also keeps what the try-out has written and hidden, because this key can delete no version.
		compareTrees(t, "the bucket", b.objects(), before.after(t, nil, rename{"docs/a.txt", "docs/b.txt"}))
	})
}

// peakMemory returns the most memory that the engine has had so far, in bytes, or 0 if this system does not say it.
func (e *engine) peakMemory() (bytes int64) {
	e.t.Helper()
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", e.process.Process.Pid))
	if err != nil {
		return 0
	}
	for line := range strings.Lines(string(status)) {
		if _, err := fmt.Sscanf(line, "VmHWM: %d kB", &bytes); err == nil {
			return bytes << 10
		}
	}
	return 0
}

// A folder with 20,000 files takes one request for each of them and a few for all together, or only a few if the bucket
// keeps versions. The time limit only shows a wait that belongs to no request, because some computers of the CI need six
// minutes for what others do in two. The numbers are in the log of the test.
func TestManyFilesInAnObjectStore(t *testing.T) {
	t.Parallel()
	const slowest = 15 * time.Minute
	files := 20_000
	if os.Getenv(lensVariable) != "" {
		files = 5_000 // the steps are the same
	}
	for _, kind := range kindsOfBuckets[:2] {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			set := func(s *s3test.Switches) {
				s.Versions = map[wire.Way]s3test.Versioning{wire.WayVersions: s3test.Enabled}[kind.way]
			}
			b := inBucket(start(t), set)
			for i := range files {
				b.put(fmt.Sprintf("photos/%02d/%05d.jpg", i%70, i))
			}
			b.put("there/x")
			now := b.objects()
			objects, bytes := now.sizeOf("photos")
			// The engine counts for ten seconds. On a slow computer, that is not enough for all of them, and then it says so.
			if size := b.sizeOf("photos", wire.OperationMove); size.Complete && (size.Objects != objects || size.Bytes != bytes) ||
				size.Objects == 0 || size.Objects > objects || size.Bytes > bytes {
				t.Errorf("%d objects with %d bytes are said to be %+v", objects, bytes, size)
			}
			t.Logf("before, the engine has needed %d MB", b.peakMemory()>>20)
			// The requests for the lists and the rest are few for each thousand, and those of the try-out come once.
			isWrong := false // the progress; one time is enough
			do := func(what string, most int, begin func() string) (id string) {
				t.Helper()
				b.server.Requests()
				began := time.Now()
				id = begin()
				phases := map[wire.ObjectPhase]bool{}
				got := b.await(id, "finished", func(t wire.Transfer) bool {
					if p := t.Objects; p != nil {
						phases[p.Phase] = true
						if !isWrong && (p.Done > p.Total || p.BytesDone > p.BytesTotal || p.Phase == wire.ObjectsCopying && p.Total != objects) {
							isWrong = true
							b.t.Errorf("%s: the progress is %+v", what, *p)
						}
					}
					return t.State == wire.TransferFinished
				})
				took, sent := time.Since(began), 0
				all := b.server.Requests()
				for _, n := range all {
					sent += n
				}
				t.Logf("%s took %v, %d requests and at most %d MB: %v, %v", what, took.Round(time.Millisecond), sent, b.peakMemory()>>20, all, slices.Sorted(maps.Keys(phases)))
				if got.Files.Done != 1 || took > slowest || sent > most {
					t.Errorf("%s: %s after %v and %d requests, at most %v and %d are expected", what, summary(got), took, sent, slowest, most)
				}
				return id
			}
			copied, hidden := files+files/1000*8+50, files/1000*12+50
			do("a new name", copied, func() string { return b.rename(b.sources("photos")[0], "pictures") })
			now = now.after(t, nil, rename{"photos", "pictures"})
			b.wantObjects(now)
			if kind.way == wire.WayCopy {
				hidden = copied
			}
			id := do("a deletion", hidden, func() string { return b.remove(b.sources("pictures")...) })
			if entry := b.inTrash("pictures")[0]; *entry.Objects != objects || *entry.Size != bytes {
				t.Errorf("the entry says %s", inJSON(entry))
			}
			do("the way back", hidden, func() string { return b.restore(id) })
			b.wantObjects(now)
			do("a deletion", hidden, func() string { return b.remove(b.sources("pictures")...) })
			entries := b.inTrash("pictures")
			do("deleting for good", files/1000*12+50, func() string { return b.erase(entries...) })
			b.wantObjects(tree{"there/x": "this is there/x"})
			// The lists are in memory, about 140 bytes for each object and more while they are read.
			if most := int64(600 << 20); b.peakMemory() > most {
				t.Errorf("the engine has needed %d MB", b.peakMemory()>>20)
			}
		})
	}
}

// rcloneProgram returns the path of rclone. It is built once for all tests, mostly from what the program has in the cache already.
func rcloneProgram(t *testing.T) string {
	t.Helper()
	built, err := buildRclone()
	if err != nil {
		t.Fatalf("cannot build rclone: %v", err)
	}
	return built
}

var buildRclone = sync.OnceValues(func() (string, error) {
	environment := append(os.Environ(), "CGO_ENABLED=0")
	list := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/rclone/rclone")
	list.Env = environment
	source, err := list.Output()
	if err != nil {
		return "", err
	}
	rclone := filepath.Join(filepath.Dir(program), "rclone")
	build := exec.Command("go", "build", "-buildvcs=false", "-o", rclone, ".")
	build.Dir, build.Env = strings.TrimSpace(string(source)), environment
	if out, err := build.CombinedOutput(); err != nil {
		return "", fmt.Errorf("%w\n%s", err, out)
	}
	return rclone, nil
})

// startRclone starts the S3 server of rclone for a folder in which each folder is a bucket. It has other people's rules about
// conditions, ETags and lists than the server of our own tests. Its package cannot be imported, because it needs modules
// that filebridge does not have.
func startRclone(t *testing.T, root string) (options map[string]string) {
	t.Helper()
	const id = "rclone-id-1"
	serve := exec.Command(rcloneProgram(t), "serve", "s3", "--addr", "127.0.0.1:0", "--auth-key", id+","+s3Secret, "--vfs-cache-mode", "off", root)
	serve.Env = []string{"HOME=" + t.TempDir(), "RCLONE_CONFIG=" + os.DevNull}
	testssh.InheritNothing(serve)
	testssh.EndWithTests(serve)
	said := &output{}
	serve.Stdout, serve.Stderr = said, said
	if err := serve.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = serve.Process.Kill()
		_ = serve.Wait()
	})
	address := ""
	for deadline := time.Now().Add(time.Minute); address == ""; time.Sleep(20 * time.Millisecond) {
		address = regexp.MustCompile(`http://127\.0\.0\.1:\d+`).FindString(said.String())
		if time.Now().After(deadline) {
			t.Fatalf("the server of rclone does not start: %s", said)
		}
	}
	return map[string]string{"provider": "Rclone", "endpoint": address, "access_key_id": id, "secret_access_key": s3Secret}
}

// A second opinion: a server that nobody has written for these tests. Its files are on the disk, so a look there says what
// it has.
func TestObjectStoreOfRclone(t *testing.T) {
	t.Parallel()
	e := start(t)
	e.secrets = append(e.secrets, s3Secret)
	buckets, source := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(buckets, "bucket"), 0o700); err != nil {
		t.Fatal(err)
	}
	put(t, source, map[string]string{"photos/a b+c%.jpg": "a", "photos/2025/é.jpg": "b", "photos/2025/ü/c.jpg": "c", "docs/one.txt": "one", "docs/two.txt": "two"})
	p := &place{engine: e, root: filepath.Join(buckets, "bucket"), remote: true}
	p.connection = e.add("s3", "bucket", startRclone(t, buckets))
	from := onThisComputer(e, source)
	e.complete(e.copy("", p.at(""), from.at("photos"), from.at("docs")))

	files := func() tree { // a folder on the disk is nothing that an object store has
		all := tree(readFiles(t, p.root))
		maps.DeleteFunc(all, func(at, _ string) bool { return strings.HasSuffix(at, "/") })
		return all
	}
	want := func(want tree) {
		t.Helper()
		compareTrees(t, "the server of rclone", files(), want)
	}
	done := func(id string, things int) (items []wire.TransferItem) {
		t.Helper()
		if got := e.finished(id); got.Files != (wire.FileCounts{Total: int64(things), Done: int64(things)}) {
			t.Fatalf("not all is done: %s, %+v", summary(got), e.items(id, wire.ItemFailed))
		}
		return e.items(id, "")
	}
	now := files()
	if len(now) != 5 {
		t.Fatalf("the server has %q", now)
	}
	done(p.rename(p.sources("photos")[0], "pictures"), 1)
	now = now.after(t, nil, rename{"photos", "pictures"})
	want(now)
	done(p.move("docs", p.sources("pictures")...), 1)
	now = now.after(t, nil, rename{"pictures", "docs/pictures"})
	want(now)
	id := p.remove(p.sources("docs/pictures", "docs/one.txt")...)
	var renames []rename
	for _, item := range done(id, 2) {
		renames = append(renames, rename{item.Source.Path, item.Trashed.Path})
	}
	want(now.after(t, nil, renames...))
	done(p.restore(id), 2)
	want(now)
	done(p.remove(p.sources("docs/pictures", "docs/one.txt")...), 2)
	done(p.erase(p.trash()...), 2)
	want(tree{"docs/two.txt": now["docs/two.txt"]})
	p.wantTrash(nil)
	if err := e.do(http.MethodPost, "/v1/connections/"+p.connection+"/folders", wire.NewFolder{Path: "new"}, nil); err != nil {
		t.Error(err)
	}
	if l, err := e.list(p.connection, ""); err != nil {
		t.Error(err)
	} else {
		wantNames(t, l, "docs", "new")
	}
}

// Older versions of a file are behind it. The trash says how many go with it, an erase takes exactly those, and what was
// deleted at another time stays. A rule of the bucket can also end what is in the trash.
func TestOlderVersionsInABucket(t *testing.T) {
	t.Parallel()
	b := inBucket(start(t), func(s *s3test.Switches) { s.Versions, s.Rules = s3test.Enabled, afterDays(30) })
	b.server.Put("docs/a.txt", "from the time before the first deletion")
	b.server.Delete("docs/a.txt") // by another program
	for _, content := range []string{"first", "second", "third"} {
		b.server.Put("docs/a.txt", content)
	}
	b.server.Put("docs/folder/b", "old b")
	b.put("docs/folder/b", "docs/folder/c", "docs/folder/d")
	remove := func(paths ...string) []wire.TrashEntry {
		t.Helper()
		before := b.objects()
		b.served(b.remove(b.sources(paths...)...), before)
		return b.inTrash(paths...)
	}

	entries := remove("docs/a.txt", "docs/folder")
	if got, want := entries[0].Earlier, (wire.Versions{Count: 2, Bytes: int64(len("first" + "second"))}); got != want {
		t.Errorf("the file has %+v, want %+v", got, want)
	}
	if got, want := entries[1].Earlier, (wire.Versions{Count: 1, Bytes: int64(len("old b"))}); got != want {
		t.Errorf("the folder has %+v, want %+v", got, want)
	}
	if got := b.totals().Earlier; got.Count != 3 {
		t.Errorf("the totals have %+v", got)
	}
	b.wantSaid(0, []string{"trash", "empty", "--yes", b.connection}, "With them go 3 earlier versions", "Deleted for good: 2")
	if left := b.server.Versions(); len(left) != 1 || len(left["docs/a.txt"]) != 2 || left["docs/a.txt"][1].Content != "from the time before the first deletion" {
		t.Errorf("left are %+v", left)
	}

	// The rule takes one file of a folder, and then all of another one.
	b.put("docs/some/a", "docs/some/b", "docs/all/a", "docs/all/b")
	entries = remove("docs/some", "docs/all")
	for key, versions := range b.server.Versions() {
		if key == "docs/some/a" || strings.HasPrefix(key, "docs/all/") {
			for _, v := range versions {
				b.server.DeleteVersion(key, v.ID)
			}
		}
	}
	back, err := b.restoreEntries(entries[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := b.finished(back.ID); got.Files.Done != 1 || len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], "docs/some/a") && !strings.Contains(got.Warnings[0], "some/a") {
		t.Errorf("a part has come back: %s", summary(got))
	}
	b.wantObjects(tree{"docs/some/b": "this is docs/some/b"})
	back, err = b.restoreEntries(entries[1].ID)
	if err != nil {
		t.Fatal(err)
	}
	if reason := b.leftAlone(back.ID); reason.Code != wire.CodePathNotFound {
		t.Errorf("nothing is left, and the reason is %+v", reason)
	}
	b.wantSaid(0, []string{"trash", b.connection}, "not there any more")
	b.wantSaid(0, []string{"trash", "delete", "--yes", entries[1].ID}, "Deleted for good: 1")
	b.wantTrash(nil)

	// Another program has brought something back. So nothing of it goes, and the user reads how to get rid of the entry.
	entry := remove("docs/some")[0]
	b.server.DeleteVersion("docs/some/b", b.server.Versions()["docs/some/b"][0].ID)
	b.wantSaid(1, []string{"trash", "delete", "--yes", entry.ID}, b.connection+":docs/some: ", "take them off the list with: filebridge trash forget "+entry.ID)
	b.wantSaid(0, []string{"trash", "forget", entry.ID})
	b.wantTrash(nil)
	b.wantObjects(tree{"docs/some/b": "this is docs/some/b"})
	b.settled()
}

// Somebody switches the versions off after a deletion, or on. What is in the trash comes back all the same.
func TestVersionsAreSwitchedMeanwhile(t *testing.T) {
	t.Parallel()
	for _, change := range [][2]s3test.Versioning{{s3test.Enabled, s3test.Suspended}, {s3test.Suspended, s3test.Enabled}, {s3test.Never, s3test.Enabled}} {
		for _, isErased := range []bool{false, true} {
			t.Run(fmt.Sprintf("from %q to %q, erased %t", change[0], change[1], isErased), func(t *testing.T) {
				t.Parallel()
				b := inBucket(start(t), func(s *s3test.Switches) { s.Versions = change[0] })
				b.put("docs/folder/a", "docs/folder/b", "docs/one.txt", "docs/other.txt")
				before := b.objects()
				things := []string{"docs/folder", "docs/one.txt"}
				id := b.remove(b.sources(things...)...)
				if got := b.finished(id); got.Files.Done != 2 {
					t.Fatalf("a deletion: %s", summary(got))
				}
				b.server.Set(func(s *s3test.Switches) { s.Versions = change[1] })
				if isErased {
					entries := b.inTrash(things...)
					b.gone(b.erase(entries...), entries...)
					b.wantObjects(tree{"docs/other.txt": before["docs/other.txt"]})
				} else {
					if got := b.finished(b.restore(id)); got.Files.Done != 2 {
						t.Errorf("the way back: %s", summary(got))
					}
					b.wantObjects(before)
				}
				b.wantTrash(nil)
				b.settled()
			})
		}
	}
}
