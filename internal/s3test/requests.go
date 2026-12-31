package s3test

import (
	"cmp"
	"crypto/md5"
	"encoding/base64"
	"encoding/binary"
	"encoding/xml"
	"fmt"
	"hash/crc64"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"time"
)

// operation returns the name of a request, or "" for one that the server does not know.
func operation(r *http.Request, key string) string {
	q := r.URL.Query()
	isCopy := r.Header.Get("X-Amz-Copy-Source") != ""
	// What a request is about, if that is neither the bucket nor an object as a whole.
	about := ""
	for name := range q {
		if slices.Contains([]string{"versioning", "versions", "location", "lifecycle", "uploads", "uploadId", "delete", "tagging", "retention"}, name) {
			about = name
		} else if q.Get(name) == "" && !slices.Contains([]string{"prefix", "delimiter", "marker", "start-after", "key-marker", "version-id-marker"}, name) {
			return "" // such as ?acl
		}
	}
	if key == "" {
		switch r.Method + " " + about {
		case "HEAD ":
			return "HeadBucket"
		case "PUT ":
			return "CreateBucket"
		case "GET ":
			if q.Get("list-type") == "2" {
				return "ListObjectsV2"
			}
			return "ListObjects"
		case "GET versions":
			return "ListObjectVersions"
		case "GET versioning":
			return "GetBucketVersioning"
		case "GET lifecycle":
			return "GetBucketLifecycleConfiguration"
		case "GET location":
			return "GetBucketLocation"
		case "POST delete":
			return "DeleteObjects"
		}
		return ""
	}
	switch r.Method + " " + about {
	case "HEAD ":
		return "HeadObject"
	case "GET ":
		return "GetObject"
	case "PUT ":
		if isCopy {
			return "CopyObject"
		}
		return "PutObject"
	case "DELETE ":
		return "DeleteObject"
	case "GET tagging":
		return "GetObjectTagging"
	case "PUT tagging":
		return "PutObjectTagging"
	case "GET retention":
		return "GetObjectRetention"
	case "POST uploads":
		return "CreateMultipartUpload"
	case "GET uploadId":
		return "ListParts"
	case "PUT uploadId":
		if isCopy {
			return "UploadPartCopy"
		}
		return "UploadPart"
	case "POST uploadId":
		return "CompleteMultipartUpload"
	case "DELETE uploadId":
		return "AbortMultipartUpload"
	}
	return ""
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	name := operation(r, key)
	s.mu.Lock()
	s.number++
	s.requests[name]++
	request, fail := Request{Operation: name, Key: key, Number: s.number, HTTP: r}, s.fail
	s.mu.Unlock()
	fault := None
	if fail != nil {
		fault = fail(request) // without the lock, so that it can change something
	}
	if fault == OneBusy && name != "DeleteObjects" {
		fault = Busy
	}
	switch fault {
	case Busy:
		refuse(w, http.StatusServiceUnavailable, "SlowDown")
		return
	case Denied:
		refuse(w, http.StatusForbidden, "AccessDenied")
		return
	case Broken:
		refuse(w, http.StatusInternalServerError, "InternalError")
		return
	case Conflict:
		refuse(w, http.StatusConflict, "ConditionalRequestConflict")
		return
	case Hollow:
		refuse(w, http.StatusOK, "InternalError")
		return
	case Hangs:
		_, _ = io.Copy(io.Discard, r.Body) // or the server does not see that the client goes
		select {
		case <-r.Context().Done():
		case <-s.ended:
		}
		panic(http.ErrAbortHandler)
	}
	out := httptest.NewRecorder()
	switch {
	case name == "":
		refuse(out, http.StatusNotImplemented, "NotImplemented")
	case bucket != Bucket:
		refuse(out, http.StatusNotFound, "NoSuchBucket")
	default:
		unlock, ok := s.lock(r, name, key)
		if !ok {
			return
		}
		defer unlock()
		// The body can come slowly, and nobody else should wait for it.
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return
		}
		s.mu.Lock()
		do := func() {
			s.oneBusy = fault == OneBusy // and not that of a later request, if this one is Late
			s.do(out, r, name, key, string(body))
		}
		if fault == Late {
			s.late = append(s.late, do)
		} else {
			do()
		}
		s.mu.Unlock()
	}
	if fault == Lost || fault == Late {
		panic(http.ErrAbortHandler) // closes the connection
	}
	if fault == DoneBusy {
		refuse(w, http.StatusServiceUnavailable, "SlowDown")
		return
	}
	// Without the lock: a client can rest in the middle of a file, and the others would wait for it.
	maps.Copy(w.Header(), out.Header())
	w.WriteHeader(out.Code)
	_, _ = w.Write(out.Body.Bytes())
}

// lock lets a request wait for the end of an upload with the same key, or others for the end of this one, see LocksUploads. It
// is false if the client has gone.
func (s *Server) lock(r *http.Request, name, key string) (unlock func(), ok bool) {
	for {
		s.mu.Lock()
		upload := s.locked[key]
		if upload == nil {
			defer s.mu.Unlock()
			if name != "PutObject" || r.Header.Get("If-None-Match") != "*" || !s.switches.LocksUploads {
				return func() {}, true
			}
			done := make(chan struct{})
			s.locked[key] = done
			return func() {
				s.mu.Lock()
				defer s.mu.Unlock()
				delete(s.locked, key)
				close(done)
			}, true
		}
		s.mu.Unlock()
		select {
		case <-upload:
		case <-r.Context().Done():
			return nil, false
		case <-s.ended:
			return nil, false
		}
	}
}

// rights are those that a request needs. A deletion of many is not here, because each of its keys has an answer.
func rights(r *http.Request, name string) []string {
	ofVersion := func(right, id string) string {
		if id != "" {
			right += "Version"
		}
		return "s3:" + right
	}
	id := r.URL.Query().Get("versionId")
	switch name {
	case "ListObjects", "ListObjectsV2", "HeadBucket":
		return []string{"s3:ListBucket"}
	case "ListObjectVersions":
		return []string{"s3:ListBucketVersions"}
	case "GetBucketLifecycleConfiguration":
		return []string{"s3:GetLifecycleConfiguration"}
	case "GetBucketVersioning", "GetBucketLocation", "CreateBucket", "AbortMultipartUpload", "GetObjectRetention":
		return []string{"s3:" + name}
	case "HeadObject", "GetObject":
		return []string{ofVersion("GetObject", id)}
	case "GetObjectTagging", "PutObjectTagging":
		if id != "" {
			name = strings.Replace(name, "Object", "ObjectVersion", 1)
		}
		return []string{"s3:" + name}
	case "DeleteObject":
		return []string{ofVersion("DeleteObject", id)}
	case "CopyObject", "UploadPartCopy":
		_, from, _ := strings.Cut(r.Header.Get("X-Amz-Copy-Source"), "?versionId=")
		return []string{"s3:PutObject", ofVersion("GetObject", from)}
	case "PutObject", "CreateMultipartUpload", "UploadPart", "CompleteMultipartUpload":
		return []string{"s3:PutObject"}
	}
	return nil
}

func (s *Server) denies(rights ...string) bool {
	return slices.ContainsFunc(rights, func(right string) bool { return slices.Contains(s.switches.Denies, right) })
}

// longestKey is that of a key, in bytes.
const longestKey = 1024

// do answers a request.
func (s *Server) do(w http.ResponseWriter, r *http.Request, name, key, body string) {
	if len(key) > longestKey {
		refuse(w, http.StatusBadRequest, "KeyTooLongError")
		return
	}
	if s.denies(rights(r, name)...) {
		refuse(w, http.StatusForbidden, "AccessDenied")
		return
	}
	if s.switches.IsFull && slices.Contains([]string{"PutObject", "CopyObject", "CreateMultipartUpload", "UploadPart", "UploadPartCopy"}, name) {
		refuse(w, http.StatusInsufficientStorage, "XMinioStorageFull")
		return
	}
	q := r.URL.Query()
	switch name {
	case "HeadBucket", "CreateBucket":
	case "GetBucketLocation":
		answer(w, "<LocationConstraint></LocationConstraint>")
	case "GetBucketLifecycleConfiguration":
		if s.switches.Rules == "" {
			refuse(w, http.StatusNotFound, "NoSuchLifecycleConfiguration")
			return
		}
		answer(w, "<LifecycleConfiguration>%s</LifecycleConfiguration>", s.switches.Rules)
	case "GetBucketVersioning":
		status := ""
		if s.switches.Versions != Never {
			status = "<Status>" + string(s.switches.Versions) + "</Status>"
		}
		for _, prefix := range s.switches.ExcludedPrefixes {
			status += "<ExcludedPrefixes><Prefix>" + escaped(prefix) + "</Prefix></ExcludedPrefixes>"
		}
		if s.switches.ExcludeFolders {
			status += "<ExcludeFolders>true</ExcludeFolders>"
		}
		answer(w, "<VersioningConfiguration>%s</VersioningConfiguration>", status)
	case "ListObjects", "ListObjectsV2":
		s.list(w, r)
	case "ListObjectVersions":
		if s.switches.NoVersions {
			s.list(w, r)
			return
		}
		s.listVersions(w, r)
	case "HeadObject", "GetObject":
		s.read(w, r, key)
	case "PutObject":
		s.put(w, r, key, body)
	case "CopyObject":
		s.copy(w, r, key)
	case "DeleteObject":
		s.delete(w, r, key)
	case "DeleteObjects":
		s.deleteMany(w, r, body)
	case "GetObjectTagging", "PutObjectTagging":
		s.tag(w, r, key, body)
	case "GetObjectRetention":
		switch v := s.find(key, q.Get("versionId")); {
		case v == nil:
			refuse(w, http.StatusNotFound, "NoSuchKey")
		case v.LockedUntil.IsZero():
			refuse(w, http.StatusNotFound, "NoSuchObjectLockConfiguration")
		default:
			answer(w, "<Retention><Mode>COMPLIANCE</Mode><RetainUntilDate>%s</RetainUntilDate></Retention>", v.LockedUntil.UTC().Format(time.RFC3339))
		}
	default:
		s.parts(w, r, name, key, body)
	}
}

func answer(w http.ResponseWriter, format string, args ...any) {
	w.Header().Set("Content-Type", "application/xml")
	_, _ = fmt.Fprintf(w, xml.Header+format, args...)
}

func refuse(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, "%s<Error><Code>%s</Code><Message>the server of the test says %[2]s</Message></Error>", xml.Header, code)
}

// escaped returns a text for the inside of an element.
func escaped(text string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(text))
	return b.String()
}

// kept returns the headers of a request that are kept with an object.
func kept(from http.Header) http.Header {
	header := http.Header{}
	for name, values := range from {
		switch name {
		case "Cache-Control", "Content-Disposition", "Content-Encoding", "Content-Language", "Content-Type", "Expires", "X-Amz-Storage-Class":
			header[name] = slices.Clone(values)
		default:
			if strings.HasPrefix(name, "X-Amz-Meta-") {
				header[name] = slices.Clone(values)
			}
		}
	}
	if header.Get("X-Amz-Storage-Class") == "STANDARD" {
		header.Del("X-Amz-Storage-Class")
	}
	return header
}

// classes are those that a request can name. MinIO shows the names of its own tiers in lists, and refuses them here.
var classes = []string{"", "STANDARD", "REDUCED_REDUNDANCY", "STANDARD_IA", "ONEZONE_IA", "INTELLIGENT_TIERING", "GLACIER", "DEEP_ARCHIVE", "GLACIER_IR"}

// hasClass answers a request for a new object with a class that the server does not know.
func hasClass(w http.ResponseWriter, r *http.Request) bool {
	if slices.Contains(classes, r.Header.Get("X-Amz-Storage-Class")) {
		return true
	}
	refuse(w, http.StatusBadRequest, "InvalidStorageClass")
	return false
}

// isTaken answers a request for a new object if something has its name and the request does not allow that.
func (s *Server) isTaken(w http.ResponseWriter, r *http.Request, key string) bool {
	isThere := s.visible(key) != nil
	if s.switches.RealFolders && strings.HasSuffix(key, "/") {
		for other := range s.keys {
			isThere = isThere || strings.HasPrefix(other, key) && s.visible(other) != nil
		}
	}
	if r.Header.Get("If-None-Match") != "*" || s.switches.IgnoresNew || !isThere {
		return false
	}
	refuse(w, http.StatusPreconditionFailed, "PreconditionFailed")
	return true
}

func (s *Server) put(w http.ResponseWriter, r *http.Request, key, body string) {
	if strings.HasPrefix(r.Header.Get("X-Amz-Content-Sha256"), "STREAMING-") {
		refuse(w, http.StatusNotImplemented, "NotImplemented") // the body has more in it than the content
		return
	}
	if !hasClass(w, r) || s.isTaken(w, r, key) {
		return
	}
	v := s.add(key, Version{Content: body, Header: kept(r.Header), Tags: r.Header.Get("X-Amz-Tagging")})
	w.Header().Set("Etag", s.etag(v))
	s.tellVersion(w, v)
}

// etag is what the server says about the ETag of a version.
func (s *Server) etag(v Version) string {
	if s.switches.NoETags {
		return ""
	}
	return v.ETag
}

// tellVersion names a new version, if the bucket has any.
func (s *Server) tellVersion(w http.ResponseWriter, v Version) {
	switch {
	case s.switches.AnyVersion:
		w.Header().Set("X-Amz-Version-Id", fmt.Sprintf("any%06d", s.made))
	case s.switches.Versions != Never && !(s.switches.NoNullID && v.ID == "null"):
		w.Header().Set("X-Amz-Version-Id", v.ID)
	}
}

// source returns the original of a copy, or nil if the request was answered.
func (s *Server) source(w http.ResponseWriter, r *http.Request) *Version {
	path, id, _ := strings.Cut(r.Header.Get("X-Amz-Copy-Source"), "?versionId=")
	path, err := url.PathUnescape(strings.TrimPrefix(path, "/"))
	bucket, key, _ := strings.Cut(path, "/")
	from := s.find(key, id)
	compared := from
	if s.switches.ComparesTop {
		compared = s.visible(key)
	}
	switch wanted := r.Header.Get("X-Amz-Copy-Source-If-Match"); {
	case err != nil:
		refuse(w, http.StatusBadRequest, "InvalidArgument")
	case bucket != Bucket:
		refuse(w, http.StatusNotFound, "NoSuchBucket")
	case from == nil || from.IsMarker, s.switches.RealFolders && strings.HasSuffix(key, "/"):
		refuse(w, http.StatusNotFound, "NoSuchKey")
	case wanted != "" && !s.switches.IgnoresSource && !isTag(compared, wanted):
		refuse(w, http.StatusPreconditionFailed, "PreconditionFailed")
	case from.isArchived():
		refuse(w, http.StatusForbidden, "InvalidObjectState")
	default:
		return from
	}
	return nil
}

func (s *Server) copy(w http.ResponseWriter, r *http.Request, key string) {
	from := s.source(w, r)
	if from == nil || !hasClass(w, r) || s.isTaken(w, r, key) {
		return
	}
	v := Version{Content: from.Content, Header: from.Header.Clone(), Tags: from.Tags}
	own := kept(r.Header)
	if r.Header.Get("X-Amz-Metadata-Directive") == "REPLACE" {
		v.Header = own
	} else if v.Header == nil {
		v.Header = http.Header{}
	}
	// Unlike all others, the class does not come along.
	v.Header.Del("X-Amz-Storage-Class")
	if class := own.Get("X-Amz-Storage-Class"); class != "" {
		v.Header.Set("X-Amz-Storage-Class", class)
	}
	if r.Header.Get("X-Amz-Tagging-Directive") == "REPLACE" {
		v.Tags = r.Header.Get("X-Amz-Tagging")
	}
	v = s.add(key, v)
	s.tellVersion(w, v)
	answer(w, "<CopyObjectResult><LastModified>%s</LastModified><ETag>%s</ETag></CopyObjectResult>", when(v), escaped(s.etag(v)))
}

// nvme is the CRC-64/NVME, the checksum that S3 has of every object.
var nvme = crc64.MakeTable(0x9a6c_9329_ac4b_c9b5)

func (s *Server) read(w http.ResponseWriter, r *http.Request, key string) {
	id := r.URL.Query().Get("versionId")
	v := s.find(key, id)
	if v == nil && len(s.keys[key]) > 0 && id == "" {
		w.Header().Set("X-Amz-Delete-Marker", "true")
	}
	switch {
	case v == nil && id != "":
		refuse(w, http.StatusNotFound, "NoSuchVersion")
		return
	case v == nil:
		refuse(w, http.StatusNotFound, "NoSuchKey")
		return
	case v.IsMarker:
		w.Header().Set("X-Amz-Delete-Marker", "true")
		refuse(w, http.StatusMethodNotAllowed, "MethodNotAllowed")
		return
	}
	if v.Restored {
		w.Header().Set("X-Amz-Restore", `ongoing-request="false", expiry-date="`+restoredUntil.Format(http.TimeFormat)+`"`)
	}
	if v.IsAsleep {
		w.Header().Set("X-Amz-Archive-Status", "ARCHIVE_ACCESS")
	}
	if v.isArchived() && r.Method == http.MethodGet {
		refuse(w, http.StatusForbidden, "InvalidObjectState")
		return
	}
	w.Header().Set("Content-Type", "binary/octet-stream")
	for name, values := range v.Header {
		w.Header()[name] = values
	}
	w.Header().Set("Etag", s.etag(*v))
	s.tellVersion(w, *v)
	if !s.switches.NoChecksums && r.Header.Get("X-Amz-Checksum-Mode") == "ENABLED" && r.Header.Get("Range") == "" {
		sum := binary.BigEndian.AppendUint64(nil, crc64.Checksum([]byte(v.Content), nvme))
		w.Header().Set("X-Amz-Checksum-Crc64nvme", base64.StdEncoding.EncodeToString(sum))
		w.Header().Set("X-Amz-Checksum-Type", "FULL_OBJECT")
	}
	http.ServeContent(w, r, "", v.Time, strings.NewReader(v.Content)) // also a part of it
}

// stays returns why something may not be deleted, or "". If nothing has the name, a condition gets the answer of Versity,
// SeaweedFS and RustFS.
func (s *Server) stays(key, id, etag string) string {
	if s.switches.AnyVersion {
		id = ""
	}
	v, right := s.find(key, id), "s3:DeleteObject"
	if id != "" {
		right += "Version"
	}
	isLocked := id != "" && v != nil && time.Now().Before(v.LockedUntil)
	isProtected := slices.ContainsFunc(s.switches.Protected, func(prefix string) bool { return strings.HasPrefix(key, prefix) })
	switch {
	case s.denies(right), isLocked, isProtected:
		return "AccessDenied"
	case etag == "", s.switches.IgnoresDeleted, isTag(v, etag), etag == "*" && v != nil:
		return ""
	case v == nil:
		return "NoSuchKey"
	}
	return "PreconditionFailed"
}

func (s *Server) delete(w http.ResponseWriter, r *http.Request, key string) {
	id, etag := r.URL.Query().Get("versionId"), r.Header.Get("If-Match")
	if etag != "" && s.switches.RefusesDeleted {
		refuse(w, http.StatusNotImplemented, "NotImplemented")
		return
	}
	if s.switches.IgnoresDeletedAlone {
		etag = ""
	}
	switch why := s.stays(key, id, etag); why {
	case "":
	case "AccessDenied":
		refuse(w, http.StatusForbidden, why)
		return
	case "NoSuchKey":
		refuse(w, http.StatusNotFound, why)
		return
	default:
		refuse(w, http.StatusPreconditionFailed, why)
		return
	}
	gone, isMarker := s.remove(key, id)
	if gone != "" {
		w.Header().Set("X-Amz-Version-Id", gone)
	}
	if isMarker {
		w.Header().Set("X-Amz-Delete-Marker", "true")
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteMany(w http.ResponseWriter, r *http.Request, body string) {
	if s.switches.RefusesMany {
		refuse(w, http.StatusNotImplemented, "NotImplemented")
		return
	}
	sum := md5.Sum([]byte(body))
	switch has := r.Header.Get("Content-Md5"); {
	case has == "" && s.switches.WantsMD5:
		refuse(w, http.StatusBadRequest, "MissingContentMD5")
		return
	case has != "" && has != base64.StdEncoding.EncodeToString(sum[:]):
		refuse(w, http.StatusBadRequest, "BadDigest")
		return
	}
	var wanted struct {
		Object []struct{ Key, VersionId, ETag string }
		Quiet  bool
	}
	if err := xml.Unmarshal([]byte(body), &wanted); err != nil || len(wanted.Object) == 0 || len(wanted.Object) > cmp.Or(s.switches.MostDeleted, 1000) {
		refuse(w, http.StatusBadRequest, "MalformedXML")
		return
	}
	var b strings.Builder
	element := func(name, value string) {
		if value != "" {
			fmt.Fprintf(&b, "<%s>%s</%[1]s>", name, escaped(value))
		}
	}
	for i, o := range wanted.Object {
		why := s.stays(o.Key, o.VersionId, o.ETag)
		if i == 0 && s.oneBusy {
			why = "SlowDown"
		}
		if why != "" {
			b.WriteString("<Error>")
			element("Key", o.Key)
			element("VersionId", o.VersionId)
			element("Code", why)
			b.WriteString("</Error>")
			continue
		}
		id, isMarker := s.remove(o.Key, o.VersionId)
		if wanted.Quiet {
			continue
		}
		b.WriteString("<Deleted>")
		element("Key", o.Key)
		element("VersionId", o.VersionId)
		if isMarker { // a new one, or the one that was named
			element("DeleteMarker", "true")
			element("DeleteMarkerVersionId", id)
		}
		b.WriteString("</Deleted>")
	}
	answer(w, "<DeleteResult>%s</DeleteResult>", b.String())
}

func (s *Server) tag(w http.ResponseWriter, r *http.Request, key, body string) {
	v := s.find(key, r.URL.Query().Get("versionId"))
	if v == nil || v.IsMarker {
		refuse(w, http.StatusNotFound, "NoSuchKey")
		return
	}
	type tag struct{ Key, Value string }
	type tagging struct {
		XMLName xml.Name `xml:"Tagging"`
		Tags    []tag    `xml:"TagSet>Tag"`
	}
	if r.Method == http.MethodPut {
		var wanted struct {
			Tags []tag `xml:"TagSet>Tag"`
		}
		if err := xml.Unmarshal([]byte(body), &wanted); err != nil {
			refuse(w, http.StatusBadRequest, "MalformedXML")
			return
		}
		tags := url.Values{}
		for _, t := range wanted.Tags {
			tags.Set(t.Key, t.Value)
		}
		v.Tags = tags.Encode()
		return
	}
	tags, _ := url.ParseQuery(v.Tags)
	all := tagging{Tags: []tag{}}
	for name := range tags {
		all.Tags = append(all.Tags, tag{name, tags.Get(name)})
	}
	slices.SortFunc(all.Tags, func(a, b tag) int { return strings.Compare(a.Key, b.Key) })
	text, _ := xml.Marshal(all)
	answer(w, "%s", text)
}
