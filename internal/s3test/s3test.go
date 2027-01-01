// Package s3test is a small S3 server for tests. It has one bucket in memory and listens on 127.0.0.1 only. Unlike the
// S3 server of rclone it keeps versions, and knows markers and all conditions of a copy and of a deletion. With Switches
// it behaves like other servers, and with Fail, requests fail or lose their answer.
//
// It knows what filebridge sends: lists in both forms and of versions, objects with their headers, metadata, class and
// tags, copies, also in parts, and deletions, also of many at once. What it does not know, it refuses with 501, so that no
// test believes something that nobody has built. It asks for no key and checks no signature.
//
// The rules are those in the documents of AWS. Where these say nothing, a comment does.
package s3test

import (
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Bucket is the name of the only bucket.
const Bucket = "bucket"

// Versioning is what the owner of the bucket has said about versions.
type Versioning string

// The answers of GetBucketVersioning.
const (
	Never     Versioning = "" // a deletion is for good
	Enabled   Versioning = "Enabled"
	Suspended Versioning = "Suspended" // what is new gets the id "null", and replaces what has that already
)

// Switches say how the server behaves. The zero value is a bucket without versions on a server that keeps all rules.
type Switches struct {
	Versions Versioning
	// Page is how many entries a page of a list has at most, and 0 means 1,000.
	Page int
	// The server does not look at these conditions, and does what it was asked for.
	IgnoresNew     bool // that nothing has the name yet, for an upload and for a copy
	IgnoresSource  bool // which ETag the original of a copy has
	ComparesTop    bool // the same is about what can be seen, also if the request names a version
	IgnoresDeleted bool // which ETag has what is to be deleted
	// IgnoresNewInParts is IgnoresNew only for the end of an object in parts, and IgnoresDeletedAlone is IgnoresDeleted only for
	// a DeleteObject.
	IgnoresNewInParts, IgnoresDeletedAlone bool
	// RandomETags gives every object an ETag that says nothing about its content, as with keys of KMS.
	RandomETags bool
	NoChecksums bool // the server does not say a checksum of any object
	NoETags     bool // it names no ETag, neither in a list nor for a new object
	NoListETags bool // the same only in lists, as of files that have not come through the server

	// These are for a bucket with Enabled, and are like MinIO: what has such a key has no versions, and its deletion is for
	// good and leaves no marker. The first two are in the answer of GetBucketVersioning, and the last one is not.
	ExcludedPrefixes []string
	ExcludeFolders   bool // keys with a slash at the end
	NoFolderVersions bool // the same
	// NoMarkers is like Google: a deletion makes the version on top an old one, and no marker says so. With SilentMarkers it
	// sets one, and only a list of the versions names it.
	NoMarkers, SilentMarkers bool
	// NoNullID leaves the id "null" out of the answers to an upload and to a copy. MinIO, Versity, SeaweedFS and RustFS do that.
	NoNullID bool
	// MarkersFirst is like Versity: a page of the versions has all markers and then all versions, each kind with the newest
	// first. Everything has happened in the same second, and only the ids say what came first.
	MarkersFirst bool
	// LocksUploads is like MinIO: from the beginning of an upload under the condition that nothing has the name, until its end,
	// nobody gets an answer about that name.
	LocksUploads bool
	// AnyVersion is like Garage: without versions, the answers to an upload and to a copy name one all the same, and a
	// deletion does not look at the version that it is about.
	AnyVersion bool
	// RealFolders is like SeaweedFS: a folder is there as soon as something is in it. So nobody can make its marker under the
	// condition that nothing has the name, and a list still has no marker then. And a marker cannot be copied: 404.
	RealFolders bool
	// Rules is what is inside of the answer about the lifecycle rules of the bucket. Without them it has none.
	Rules string

	// Requests that the server does not know, or not in this form.
	RefusesPartSource bool // a condition for the original of a part that is copied: 501
	RefusesNewInParts bool // the condition that nothing has the name, at the end of an object in parts: 501
	// RefusesListOfParts: the key may not ask which parts an upload has: 403.
	RefusesListOfParts bool
	RefusesDeleted     bool // a condition for a DeleteObject: 501
	RefusesMany        bool // DeleteObjects: 501
	MostDeleted        int  // DeleteObjects with more keys: 400; 0 means 1,000
	WantsMD5           bool // DeleteObjects without Content-MD5: 400
	IsFull             bool // everything that writes something new: 507
	MostParts          int  // parts with a higher number: 400; 0 means 10,000
	SmallestPart       int  // the end of an object with a smaller part that is not the last one: 400, as everywhere from 5 MiB on
	// What is wrong with its lists.
	NoNextPage  bool // a page that is not the last one does not say how to go on
	OnlyFirst   bool // the second form is answered like the first one
	NoEncoding  bool // names are never encoded, and the answer does not say that they are
	RawNext     bool // like Ceph up to version 18: the name for the next page is in each list with names, and never encoded
	OldestFirst bool // the versions of a key come in the wrong order
	NoVersions  bool // a list of versions is answered with one of what can be seen, as if nobody had asked for versions
	// Unsized are the beginnings of keys for which no list says how large something is.
	Unsized []string

	// Denies are the rights that the key does not have, by their names in the documents, such as "s3:DeleteObject".
	Denies []string
	// Protected are the beginnings of keys that nobody may delete, because of a rule of the bucket.
	Protected []string
	// LockedUntil is for every new object, as with a retention of the bucket. See Version.
	LockedUntil time.Time
}

// Version is one version of an object, or a marker.
type Version struct {
	ID       string // "null" for what is from a time without versions
	IsMarker bool
	isSilent bool // nobody hears of this marker, see NoMarkers
	Content  string
	ETag     string // with its quotes
	Time     time.Time
	// Header has the headers that are kept with an object: its type, its metadata, and its class unless that is STANDARD.
	Header http.Header
	Tags   string // as in a query
	// LockedUntil is until when nobody may delete this version for good. A marker can hide it.
	LockedUntil time.Time
	// An object of the class GLACIER or DEEP_ARCHIVE cannot be read or copied unless it is Restored. IsAsleep says the same
	// about one of another class that is in an archive tier, which no list shows.
	Restored, IsAsleep bool
}

func (v *Version) isArchived() bool {
	class := v.Header.Get("X-Amz-Storage-Class")
	return v.IsAsleep || !v.Restored && (class == "GLACIER" || class == "DEEP_ARCHIVE")
}

// Request is one that the server has got.
type Request struct {
	// Operation is its name in the documents, such as CopyObject.
	Operation string
	// Key is empty for a request about the bucket.
	Key string
	// Number counts all requests from 1 on.
	Number int
	HTTP   *http.Request
}

// Fault is what goes wrong with a request.
type Fault int

// The faults.
const (
	None     Fault = iota
	Busy           // it gets 503, and nothing has happened
	DoneBusy       // it gets 503, and it is done all the same, as behind a gateway that has given up
	Lost           // it is done, and the connection ends without an answer; Go itself can send a GET again then
	Denied         // it gets 403, and nothing has happened
	Broken         // it gets 500, and nothing has happened
	Conflict       // it gets 409, and nothing has happened
	Hollow         // it gets 200 with an error inside, and nothing has happened; services do that with long copies
	Late           // the connection ends without an answer, and it is done when somebody calls Deliver
	Hangs          // nothing happens until the client gives up
	OneBusy        // a DeleteObjects gets 200, and SlowDown for its first key, which stays; everything else is Busy then
)

// Server is a running server. All methods can be called at any time, also from the function of Fail.
type Server struct {
	URL string

	mu       sync.Mutex
	switches Switches
	fail     func(Request) Fault
	isAtOnce bool                 // see FailAtOnce
	keys     map[string][]Version // the newest first
	uploads  map[string]*upload   // copies in parts that have not ended, by their id
	made     int                  // how many versions and uploads there were
	number   int                  // of the last request
	requests map[string]int
	late     []func()                 // needs the lock
	locked   map[string]chan struct{} // the keys of uploads, see LocksUploads; closed at the end
	ended    chan struct{}
	oneBusy  bool // the request that runs has this fault

	asking sync.Mutex // held while the function of Fail runs
}

// Start starts a server that ends with the test.
func Start(t testing.TB) *Server {
	t.Helper()
	s := &Server{keys: map[string][]Version{}, uploads: map[string]*upload{}, requests: map[string]int{}, locked: map[string]chan struct{}{}, ended: make(chan struct{})}
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(s.ended) }) // before that, for what still hangs
	s.URL = server.URL
	return s
}

// Options are those of a connection of the type s3. Its root can be Bucket.
func (s *Server) Options() map[string]string {
	return map[string]string{"provider": "Minio", "endpoint": s.URL, "access_key_id": "tester", "secret_access_key": "tester"}
}

// Set changes how the server behaves.
func (s *Server) Set(change func(*Switches)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(&s.switches)
}

// Fail asks a function what goes wrong with each request before anything is done. It can also change what is in the bucket.
// Requests that come at once are asked about one after the other, so what the function counts needs no lock. nil ends that.
func (s *Server) Fail(with func(Request) Fault) { s.fails(with, false) }

// FailAtOnce is Fail for a function that waits: for another request, for the body of its own, which can come only after another one, or to be a slow
// server. It is asked about all requests at once.
func (s *Server) FailAtOnce(with func(Request) Fault) { s.fails(with, true) }

func (s *Server) fails(with func(Request) Fault, isAtOnce bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail, s.isAtOnce = with, isAtOnce
}

// faultOf asks the function of Fail, without the lock of the server, so that it can change something there.
func (s *Server) faultOf(r Request) Fault {
	s.mu.Lock()
	fail, isAtOnce := s.fail, s.isAtOnce
	s.mu.Unlock()
	if fail != nil && !isAtOnce {
		s.asking.Lock()
		defer s.asking.Unlock()
		s.mu.Lock()
		fail = s.fail // the request before can have ended it
		s.mu.Unlock()
	}
	if fail == nil {
		return None
	}
	return fail(r)
}

// Put writes an object, as another program would, and returns its new version.
func (s *Server) Put(key, content string) Version {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.add(key, Version{Content: content})
}

// Delete deletes an object, as another program would. Where the bucket keeps versions, that sets a marker.
func (s *Server) Delete(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.remove(key, "")
}

// DeleteVersion deletes one version or marker for good, as another program or a rule of the bucket would.
func (s *Server) DeleteVersion(key, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.remove(key, id)
}

// Change changes the version or the marker on top of a key, which has to be there.
func (s *Server) Change(key string, change func(*Version)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(&s.keys[key][0])
}

// Deliver does what the requests with the fault Late have asked for, one after the other, and returns how many it were.
func (s *Server) Deliver() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	late := s.late
	s.late = nil
	for _, do := range late {
		do()
	}
	return len(late)
}

// Objects returns the content of everything that can be seen, by its key.
func (s *Server) Objects() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	all := map[string]string{}
	for key := range s.keys {
		if v := s.visible(key); v != nil {
			all[key] = v.Content
		}
	}
	return all
}

// Versions returns all versions and markers of every key, the newest first.
func (s *Server) Versions() map[string][]Version {
	s.mu.Lock()
	defer s.mu.Unlock()
	all := maps.Clone(s.keys)
	for key, versions := range all {
		all[key] = slices.Clone(versions)
	}
	return all
}

// Requests returns how many there were since the last call, by their names.
func (s *Server) Requests() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	last := s.requests
	s.requests = map[string]int{}
	return last
}

// Unfinished returns the keys of all copies in parts that have not ended.
func (s *Server) Unfinished() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	keys := []string{}
	for _, u := range s.uploads {
		keys = append(keys, u.key)
	}
	slices.Sort(keys)
	return keys
}

// EndUploads ends all copies in parts, as a rule of the bucket does after some days.
func (s *Server) EndUploads() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.uploads)
}

// The rest is called with the lock held.

// visible returns the version that a request without an id gets, or nil.
func (s *Server) visible(key string) *Version {
	if all := s.keys[key]; len(all) > 0 && !all[0].IsMarker {
		return &all[0]
	}
	return nil
}

// find returns one version or marker, or nil. Without an id it is what can be seen.
func (s *Server) find(key, id string) *Version {
	if id == "" {
		return s.visible(key)
	}
	if n := s.place(key, id); n >= 0 {
		return &s.keys[key][n]
	}
	return nil
}

func (s *Server) place(key, id string) int {
	return slices.IndexFunc(s.keys[key], func(v Version) bool { return v.ID == id })
}

// add puts a version or a marker on top of the others. The ETag is that of the content if there is none yet.
func (s *Server) add(key string, v Version) Version {
	s.made++
	v.ID, v.Time = fmt.Sprintf("v%06d", s.made), time.Unix(int64(1_700_000_000+s.made), 0).UTC()
	if s.switches.MarkersFirst {
		v.ID, v.Time = fmt.Sprintf("%010s%016d", "01HF7YAT00", s.made), time.Unix(1_700_000_000, 0).UTC() // a ULID of that second
	}
	if !s.keepsVersions(key) {
		v.ID = "null"
	}
	if v.LockedUntil.IsZero() && !v.IsMarker {
		v.LockedUntil = s.switches.LockedUntil
	}
	switch {
	case v.IsMarker:
	case s.switches.RandomETags:
		v.ETag = etagOf(fmt.Sprint("random ", s.made))
	case v.ETag == "":
		v.ETag = etagOf(v.Content)
	}
	older := slices.DeleteFunc(slices.Clone(s.keys[key]), func(old Version) bool { return old.ID == v.ID })
	s.keys[key] = append([]Version{v}, older...)
	return v
}

// keepsVersions reports whether what is new at a key gets an id of its own.
func (s *Server) keepsVersions(key string) bool {
	w, isFolder := &s.switches, strings.HasSuffix(key, "/")
	return w.Versions == Enabled && !(isFolder && (w.ExcludeFolders || w.NoFolderVersions)) &&
		!slices.ContainsFunc(w.ExcludedPrefixes, func(prefix string) bool { return strings.HasPrefix(key, prefix) })
}

func etagOf(content string) string {
	sum := md5.Sum([]byte(content))
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

// remove deletes one version or marker for good, or without an id what can be seen. It returns the id of what has gone or
// of the new marker, and whether that is a marker.
func (s *Server) remove(key, id string) (string, bool) {
	if s.switches.AnyVersion {
		id = ""
	}
	if id == "" && (s.switches.Versions == Suspended || s.keepsVersions(key)) {
		if s.switches.NoMarkers && s.visible(key) == nil {
			return "", false
		}
		marker := s.add(key, Version{IsMarker: true, isSilent: s.switches.NoMarkers})
		if marker.isSilent || s.switches.SilentMarkers {
			return "", false
		}
		return marker.ID, true
	}
	n, isMarker := 0, false
	if id != "" {
		n = s.place(key, id)
	}
	if n >= 0 && n < len(s.keys[key]) {
		isMarker = s.keys[key][n].IsMarker
		s.keys[key] = slices.Delete(slices.Clone(s.keys[key]), n, n+1)
	}
	if len(s.keys[key]) == 0 {
		delete(s.keys, key)
	}
	return id, isMarker
}

// isTag reports whether an ETag is the one that a condition names. Both can be without quotes.
func isTag(v *Version, wanted string) bool {
	return v != nil && strings.Trim(v.ETag, `"`) == strings.Trim(wanted, `"`)
}
