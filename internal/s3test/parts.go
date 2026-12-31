package s3test

import (
	"cmp"
	"crypto/md5"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// upload is an object that is made in parts and has not ended.
type upload struct {
	key    string
	header http.Header
	tags   string
	parts  map[int]string
}

// parts answers the requests about an object in parts.
func (s *Server) parts(w http.ResponseWriter, r *http.Request, name, key, body string) {
	q := r.URL.Query()
	if name == "CreateMultipartUpload" {
		if !hasClass(w, r) {
			return
		}
		s.made++
		id := fmt.Sprintf("u%06d", s.made)
		s.uploads[id] = &upload{key: key, header: kept(r.Header), tags: r.Header.Get("X-Amz-Tagging"), parts: map[int]string{}}
		answer(w, "<InitiateMultipartUploadResult><Bucket>%s</Bucket><Key>%s</Key><UploadId>%s</UploadId></InitiateMultipartUploadResult>", Bucket, escaped(key), id)
		return
	}
	id := q.Get("uploadId")
	u := s.uploads[id]
	if u == nil || u.key != key {
		refuse(w, http.StatusNotFound, "NoSuchUpload")
		return
	}
	number, err := strconv.Atoi(q.Get("partNumber"))
	if strings.HasPrefix(name, "UploadPart") && (err != nil || number < 1 || number > cmp.Or(s.switches.MostParts, 10_000)) {
		refuse(w, http.StatusBadRequest, "InvalidArgument")
		return
	}
	switch name {
	case "UploadPart":
		if strings.HasPrefix(r.Header.Get("X-Amz-Content-Sha256"), "STREAMING-") {
			refuse(w, http.StatusNotImplemented, "NotImplemented")
			return
		}
		u.parts[number] = body
		w.Header().Set("Etag", etagOf(body))
	case "UploadPartCopy":
		if s.switches.RefusesPartSource && r.Header.Get("X-Amz-Copy-Source-If-Match") != "" {
			refuse(w, http.StatusNotImplemented, "NotImplemented")
			return
		}
		from := s.source(w, r)
		if from == nil {
			return
		}
		part, isThere := cut(from.Content, r.Header.Get("X-Amz-Copy-Source-Range"))
		if !isThere {
			refuse(w, http.StatusBadRequest, "InvalidArgument")
			return
		}
		u.parts[number] = part
		answer(w, "<CopyPartResult><LastModified>%s</LastModified><ETag>%s</ETag></CopyPartResult>", when(*from), escaped(etagOf(part)))
	case "ListParts":
		if s.switches.RefusesListOfParts {
			refuse(w, http.StatusForbidden, "AccessDenied")
			return
		}
		after, _ := strconv.Atoi(q.Get("part-number-marker"))
		var list strings.Builder
		numbers := slices.Sorted(maps.Keys(u.parts))
		numbers = slices.DeleteFunc(numbers, func(n int) bool { return n <= after })
		page := numbers[:min(len(numbers), cmp.Or(s.switches.Page, 1000))]
		for _, n := range page {
			after = n
			fmt.Fprintf(&list, "<Part><PartNumber>%d</PartNumber><ETag>%s</ETag><Size>%d</Size></Part>", n, escaped(etagOf(u.parts[n])), len(u.parts[n]))
		}
		answer(w, "<ListPartsResult><Bucket>%s</Bucket><Key>%s</Key><UploadId>%s</UploadId><NextPartNumberMarker>%d</NextPartNumberMarker><IsTruncated>%t</IsTruncated>%s</ListPartsResult>",
			Bucket, escaped(key), id, after, len(page) < len(numbers), list.String())
	case "AbortMultipartUpload":
		delete(s.uploads, id)
		w.WriteHeader(http.StatusNoContent)
	case "CompleteMultipartUpload":
		s.complete(w, r, id, u, body)
	}
}

// cut returns a part of a content, for a header such as "bytes=0-9".
func cut(content, of string) (part string, isThere bool) {
	if of == "" {
		return content, true
	}
	var from, to int
	if n, err := fmt.Sscanf(of, "bytes=%d-%d", &from, &to); n != 2 || err != nil || from < 0 || from > to || to >= len(content) {
		return "", false
	}
	return content[from : to+1], true
}

func (s *Server) complete(w http.ResponseWriter, r *http.Request, id string, u *upload, body string) {
	var wanted struct {
		Part []struct {
			PartNumber int
			ETag       string
		}
	}
	if err := xml.Unmarshal([]byte(body), &wanted); err != nil || len(wanted.Part) == 0 {
		refuse(w, http.StatusBadRequest, "MalformedXML")
		return
	}
	var content strings.Builder
	sums, last := md5.New(), 0
	for i, p := range wanted.Part {
		part, isThere := u.parts[p.PartNumber]
		if !isThere || !isTag(&Version{ETag: etagOf(part)}, p.ETag) {
			refuse(w, http.StatusBadRequest, "InvalidPart")
			return
		}
		if p.PartNumber <= last {
			refuse(w, http.StatusBadRequest, "InvalidPartOrder")
			return
		}
		if i < len(wanted.Part)-1 && len(part) < s.switches.SmallestPart {
			refuse(w, http.StatusBadRequest, "EntityTooSmall")
			return
		}
		last = p.PartNumber
		content.WriteString(part)
		sum := md5.Sum([]byte(part))
		sums.Write(sum[:])
	}
	if s.switches.RefusesNewInParts && r.Header.Get("If-None-Match") != "" {
		refuse(w, http.StatusNotImplemented, "NotImplemented")
		return
	}
	if !s.switches.IgnoresNewInParts && s.isTaken(w, r, u.key) {
		return
	}
	delete(s.uploads, id)
	v := s.add(u.key, Version{Content: content.String(), Header: u.header, Tags: u.tags,
		ETag: fmt.Sprintf(`"%s-%d"`, hex.EncodeToString(sums.Sum(nil)), len(wanted.Part))})
	s.tellVersion(w, v)
	answer(w, "<CompleteMultipartUploadResult><Bucket>%s</Bucket><Key>%s</Key><ETag>%s</ETag></CompleteMultipartUploadResult>", Bucket, escaped(u.key), escaped(s.etag(v)))
}
