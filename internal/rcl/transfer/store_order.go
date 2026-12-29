package transfer

import (
	"encoding/xml"
	"maps"
	"slices"
	"strings"
	"time"
)

// versionEntry is what a list of versions says about one of them, or about a marker.
type versionEntry struct {
	XMLName                                          xml.Name
	Key, VersionId, ETag, StorageClass, LastModified string
	IsLatest                                         bool
	Size                                             *int64
}

func (e versionEntry) isMarker() bool { return e.XMLName.Local == "DeleteMarker" }

// inOrder returns the versions and markers of a page, those of each key together and the newest first. Almost every service
// sends them like that. Versity sends all markers of a page and then all versions, both with the newest first, and only
// their ids say what was between what. last is the key with which the next page goes on. The answer is false if nobody can
// tell the order.
func inOrder(page []versionEntry, last string) ([]versionEntry, bool) {
	first := slices.IndexFunc(page, func(e versionEntry) bool { return !e.isMarker() })
	hasOtherIDs := func(e versionEntry) bool { return e.VersionId != noVersion && !isULID(e.VersionId) }
	if first <= 0 || slices.ContainsFunc(page[first:], versionEntry.isMarker) || slices.ContainsFunc(page, hasOtherIDs) {
		return page, true
	}
	type both struct{ markers, versions []versionEntry }
	keys := map[string]both{}
	for _, e := range page {
		all := keys[e.Key]
		if e.isMarker() {
			all.markers = append(all.markers, e)
		} else {
			all.versions = append(all.versions, e)
		}
		keys[e.Key] = all
	}
	names := slices.Sorted(maps.Keys(keys))
	if n := slices.Index(names, last); n >= 0 {
		names = append(slices.Delete(names, n, n+1), last)
	}
	mixed := make([]versionEntry, 0, len(page))
	for _, name := range names {
		markers, versions := keys[name].markers, keys[name].versions
		for len(markers) > 0 && len(versions) > 0 {
			isMarkerNewer, isKnown := isNewer(markers[0], versions[0])
			switch {
			case !isKnown:
				return nil, false
			case isMarkerNewer:
				mixed, markers = append(mixed, markers[0]), markers[1:]
			default:
				mixed, versions = append(mixed, versions[0]), versions[1:]
			}
		}
		mixed = append(append(mixed, markers...), versions...)
	}
	return mixed, true
}

// isNewer compares two entries of one key. What is from a time without versions has no id that says when that was, and
// lists only name the second.
func isNewer(a, b versionEntry) (isNewer, isKnown bool) {
	switch {
	case a.IsLatest != b.IsLatest:
		return a.IsLatest, true
	case isULID(a.VersionId) && isULID(b.VersionId):
		return a.VersionId > b.VersionId, a.VersionId != b.VersionId
	}
	one, err := time.Parse(time.RFC3339, a.LastModified)
	other, err2 := time.Parse(time.RFC3339, b.LastModified)
	return one.After(other), err == nil && err2 == nil && !one.Equal(other)
}

// isULID reports whether an id is one that begins with the time in which it was made, so that the newest one is the last
// one in the alphabet.
func isULID(id string) bool {
	return len(id) == 26 && id[0] <= '7' && strings.Trim(id, "0123456789ABCDEFGHJKMNPQRSTVWXYZ") == ""
}
