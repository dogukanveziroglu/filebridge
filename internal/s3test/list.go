package s3test

import (
	"encoding/hex"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

func when(v Version) string { return v.Time.Format(time.RFC3339) }

// restoredUntil is when a restored object goes back to the archive.
var restoredUntil = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)

// page returns how many entries fit on a page, and functions that write a name, and that for the next page, as the request wants
// it. With encoding-type=url a list can have names that XML cannot.
func (s *Server) page(q url.Values) (most int, name, nextName func(string) string, encoding string) {
	most = 1000
	if n, err := strconv.Atoi(q.Get("max-keys")); err == nil {
		most = min(most, n)
	}
	if s.switches.Page > 0 {
		most = min(most, s.switches.Page)
	}
	if q.Get("encoding-type") == "url" && !s.switches.NoEncoding {
		name, nextName, encoding = url.QueryEscape, url.QueryEscape, "<EncodingType>url</EncodingType>"
	} else {
		name, nextName = escaped, escaped
	}
	if s.switches.RawNext {
		nextName = escaped
	}
	return most, name, nextName, encoding
}

// list answers both forms of a list of what can be seen.
func (s *Server) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	most, name, nextName, encoding := s.page(q)
	isV2 := q.Get("list-type") == "2" && !s.switches.OnlyFirst
	prefix, delimiter, after := q.Get("prefix"), q.Get("delimiter"), q.Get("marker")
	if isV2 {
		after = q.Get("start-after")
		if token := q.Get("continuation-token"); token != "" { // nobody else has to understand it
			last, err := hex.DecodeString(token)
			if err != nil {
				refuse(w, http.StatusBadRequest, "InvalidArgument")
				return
			}
			after = string(last)
		}
	}
	var b strings.Builder
	n, last, isCut := 0, after, false
	for _, key := range slices.Sorted(maps.Keys(s.keys)) {
		v := s.visible(key)
		if v == nil || !strings.HasPrefix(key, prefix) {
			continue
		}
		entry, isGroup := key, false
		if delimiter != "" {
			if head, _, found := strings.Cut(key[len(prefix):], delimiter); found {
				entry, isGroup = prefix+head+delimiter, true
			}
		}
		if last != "" && entry <= last { // on a page before this one, or in the last group
			continue
		}
		if isCut = n == most; isCut {
			break
		}
		n, last = n+1, entry
		if isGroup {
			fmt.Fprintf(&b, "<CommonPrefixes><Prefix>%s</Prefix></CommonPrefixes>", name(entry))
			continue
		}
		fmt.Fprintf(&b, "<Contents><Key>%s</Key>%s</Contents>", name(key), s.about(key, *v, r))
	}
	next := ""
	switch {
	case s.switches.NoNextPage:
	case isCut && isV2:
		next = "<NextContinuationToken>" + hex.EncodeToString([]byte(last)) + "</NextContinuationToken>"
	case isCut && (delimiter != "" || s.switches.RawNext): // otherwise the last key is the next marker
		next = "<NextMarker>" + nextName(last) + "</NextMarker>"
	}
	answer(w, "<ListBucketResult><Name>%s</Name><Prefix>%s</Prefix>%s<KeyCount>%d</KeyCount><IsTruncated>%v</IsTruncated>%s%s</ListBucketResult>",
		Bucket, name(prefix), encoding, n, isCut, next, b.String())
}

// about is what a list says of a version besides its name. Whether it is restored is only there for those who ask.
func (s *Server) about(key string, v Version, r *http.Request) string {
	etag := v.ETag
	if s.switches.NoETags || s.switches.NoListETags {
		etag = ""
	}
	class := "STANDARD"
	if own := v.Header.Get("X-Amz-Storage-Class"); own != "" {
		class = own
	}
	restored := ""
	if v.Restored && r.Header.Get("X-Amz-Optional-Object-Attributes") == "RestoreStatus" {
		restored = "<RestoreStatus><IsRestoreInProgress>false</IsRestoreInProgress><RestoreExpiryDate>" + restoredUntil.Format(time.RFC3339) + "</RestoreExpiryDate></RestoreStatus>"
	}
	size := fmt.Sprintf("<Size>%d</Size>", len(v.Content))
	if slices.ContainsFunc(s.switches.Unsized, func(prefix string) bool { return strings.HasPrefix(key, prefix) }) {
		size = ""
	}
	return fmt.Sprintf("<LastModified>%s</LastModified><ETag>%s</ETag>%s<StorageClass>%s</StorageClass>%s", when(v), escaped(etag), size, escaped(class), restored)
}

// listVersions lists all versions and markers. In the answer they are mixed, and only their order says what is on top of
// what.
func (s *Server) listVersions(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("delimiter") != "" {
		refuse(w, http.StatusNotImplemented, "NotImplemented")
		return
	}
	most, name, nextName, encoding := s.page(q)
	prefix, after, afterID := q.Get("prefix"), q.Get("key-marker"), q.Get("version-id-marker")
	var b, markers strings.Builder
	n, isCut, key, id := 0, false, "", ""
	for _, k := range slices.Sorted(maps.Keys(s.keys)) {
		if !strings.HasPrefix(k, prefix) || k < after || k == after && afterID == "" {
			continue
		}
		all, latest := s.keys[k], s.keys[k][0].ID
		if s.switches.OldestFirst {
			all = slices.Clone(all)
			slices.Reverse(all)
		}
		first := 0
		if k == after {
			if first = slices.IndexFunc(all, func(v Version) bool { return v.ID == afterID }) + 1; first == 0 {
				first = len(all) // it is gone since the last page, and nobody knows where it was
			}
		}
		for _, v := range all[first:] {
			if v.isSilent {
				continue
			}
			if isCut = n == most; isCut {
				break
			}
			n, key, id = n+1, k, v.ID
			head := fmt.Sprintf("<Key>%s</Key><VersionId>%s</VersionId><IsLatest>%v</IsLatest>", name(k), v.ID, v.ID == latest)
			if v.IsMarker {
				to := &b
				if s.switches.MarkersFirst {
					to = &markers
				}
				fmt.Fprintf(to, "<DeleteMarker>%s<LastModified>%s</LastModified></DeleteMarker>", head, when(v))
			} else {
				fmt.Fprintf(&b, "<Version>%s%s</Version>", head, s.about(k, v, r))
			}
		}
		if isCut {
			break
		}
	}
	next := ""
	if isCut && !s.switches.NoNextPage {
		next = fmt.Sprintf("<NextKeyMarker>%s</NextKeyMarker><NextVersionIdMarker>%s</NextVersionIdMarker>", nextName(key), id)
	}
	answer(w, "<ListVersionsResult><Name>%s</Name><Prefix>%s</Prefix>%s<IsTruncated>%v</IsTruncated>%s%s</ListVersionsResult>",
		Bucket, name(prefix), encoding, isCut, next, markers.String()+b.String())
}
