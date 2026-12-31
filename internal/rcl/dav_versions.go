package rcl

import (
	"cmp"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/webdav"
	davapi "github.com/rclone/rclone/backend/webdav/api"
	"github.com/rclone/rclone/lib/rest"
)

// This file has the old versions of a file on a Nextcloud. See docs/design/services.md, "Old versions".

// DAVVersion is a content that a file on a Nextcloud has or had.
type DAVVersion struct {
	ID        string // for an old one, how Nextcloud calls it; otherwise the ETag
	Size      *int64
	Time      *time.Time
	IsCurrent bool

	root, path string // where the server has it
}

// davFiles is in the address of a Nextcloud in front of the user name, and only with that name there is a list of versions.
const davFiles = "/remote.php/dav/files/"

// MayBeNextcloud reports whether a WebDAV server can be a Nextcloud, or an ownCloud, by the address of its connection.
func MayBeNextcloud(address string) bool { return strings.Contains(address+"/", "/remote.php/") }

// DAVVersions returns what a file on a Nextcloud has in it, and then its old versions, the newest first. isKept is false if the server
// does not keep any. The error is errors.ErrUnsupported for everything that is no Nextcloud.
func (b *Backend) DAVVersions(ctx context.Context, path string) (all []DAVVersion, isKept bool, err error) {
	f, ok := b.Fs.(*webdav.Fs)
	if !ok {
		return nil, false, errors.ErrUnsupported
	}
	_, address := davClient(f)
	server, below, isUsual := strings.Cut(address, davFiles)
	user, _, _ := strings.Cut(below, "/")
	if !isUsual || user == "" {
		if MayBeNextcloud(address) {
			return nil, false, wire.Errorf(wire.CodeNotSupported, "Nextcloud shows old versions only at an address with %sUSER in it, and this connection has another one; make a connection with the address that Nextcloud shows in the settings of its files", davFiles)
		}
		return nil, false, errors.ErrUnsupported
	}
	if path, err = b.Path(path); err != nil {
		return nil, false, err
	}
	found, err := b.describeOnDAV(ctx, "0", "", path)
	if httpStatus(err) == http.StatusNotFound {
		return nil, false, wire.Errorf(wire.CodePathNotFound, "there is no file %q", path)
	}
	if err != nil {
		return nil, false, err
	}
	if len(found) != 1 || found[0].Mount == nil || found[0].File == "" { // an ownCloud has another address for that
		return nil, false, errors.ErrUnsupported
	}
	now := found[0]
	if now.Folder != nil {
		return nil, false, wire.Errorf(wire.CodeBadRequest, "%q is a folder, and only files have old versions", path).WithField("path")
	}
	current := DAVVersion{ID: strings.Trim(now.ETag, `"`), Size: now.Size, Time: now.time(), IsCurrent: true, path: path}
	root := server + "/remote.php/dav/versions/" + user
	folder := "/versions/" + url.PathEscape(now.File)
	found, err = b.describeOnDAV(ctx, "1", root, folder)
	if httpStatus(err) == http.StatusNotFound {
		if _, err := b.describeOnDAV(ctx, "0", root, "/versions"); httpStatus(err) == http.StatusNotFound {
			return []DAVVersion{current}, false, nil // that part of Nextcloud is switched off
		} else if err != nil {
			return nil, false, err
		}
		return nil, false, wire.Errorf(wire.CodeChanged, "somebody has just replaced or deleted %q; try again", path)
	}
	if err != nil {
		return nil, false, err
	}
	for _, v := range found {
		id, err := url.PathUnescape(v.Href[strings.LastIndex(v.Href, "/")+1:])
		if v.Folder != nil || strings.HasSuffix(v.Href, folder) || err != nil || id == "" {
			continue
		}
		old := DAVVersion{ID: id, Size: v.Size, Time: v.time(), root: root, path: folder + "/" + url.PathEscape(id)}
		// Newer servers have the content of now in this list too. With another size, it is what the file had before in the same second.
		if isSameTime(old.Time, current.Time) && old.Size != nil && current.Size != nil && *old.Size == *current.Size {
			continue
		}
		all = append(all, old)
	}
	slices.SortStableFunc(all, func(a, b DAVVersion) int { return compareTimes(b.Time, a.Time) })
	return append([]DAVVersion{current}, all...), true, nil
}

func isSameTime(a, b *time.Time) bool { return a != nil && b != nil && a.Equal(*b) }

// compareTimes puts an unknown time before all others.
func compareTimes(a, b *time.Time) int {
	switch {
	case a != nil && b != nil:
		return a.Compare(*b)
	case a != nil:
		return 1
	case b != nil:
		return -1
	}
	return 0
}

// OpenDAVVersion begins to read a version from the list of DAVVersions. The caller compares the size. With first, it asks for no more than so many
// bytes from the beginning. A server that does not know how to send a part sends all of it.
func (b *Backend) OpenDAVVersion(ctx context.Context, v DAVVersion, first int64) (io.ReadCloser, error) {
	// Packed, it would have another ETag and no size.
	headers, size := map[string]string{"Accept-Encoding": "identity"}, v.Size
	if first > 0 && size != nil && *size > first {
		headers["Range"] = fmt.Sprintf("bytes=0-%d", first-1)
	}
	resp, err := b.sendDAV(ctx, &rest.Opts{Method: http.MethodGet, RootURL: v.root, Path: v.path, ExtraHeaders: headers})
	if httpStatus(err) == http.StatusNotFound {
		return nil, ErrVersionGone
	}
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusPartialContent {
		size = &first
	}
	tag := strings.Trim(cmp.Or(resp.Header.Get("OC-ETag"), resp.Header.Get("ETag")), `"`)
	if v.IsCurrent && tag != "" && tag != v.ID || size != nil && resp.ContentLength >= 0 && resp.ContentLength != *size {
		_ = resp.Body.Close()
		return nil, wire.Errorf(wire.CodeChanged, "the server has sent something else than this version; look at the list again")
	}
	return Comes(ctx, resp.Body), nil
}

// ErrVersionGone is about a version that was in a list.
var ErrVersionGone = wire.Errorf(wire.CodePathNotFound, "the service does not have this version any more; look at the list again")

// davProps is what a Nextcloud says about a file, a folder or a version.
type davProps struct {
	Href     string
	File     string       `xml:"http://owncloud.org/ns fileid"`
	Mount    *string      `xml:"http://nextcloud.org/ns mount-type"` // only a Nextcloud knows this one, and only for a file or a folder
	Folder   *struct{}    `xml:"DAV: resourcetype>collection"`
	Size     *int64       `xml:"DAV: getcontentlength"`
	Modified *davapi.Time `xml:"DAV: getlastmodified"`
	ETag     string       `xml:"DAV: getetag"`
}

// time is nil if the server does not say it.
func (p davProps) time() *time.Time {
	if t := (*time.Time)(p.Modified); t != nil && SaysTime(*t) {
		return t
	}
	return nil
}

// describeOnDAV asks for the properties of something, and with the depth 1 also of what is in it.
func (b *Backend) describeOnDAV(ctx context.Context, depth, root, path string) (all []davProps, err error) {
	const question = `<?xml version="1.0"?><d:propfind xmlns:d="DAV:"><d:prop><fileid xmlns="http://owncloud.org/ns"/>` +
		`<mount-type xmlns="http://nextcloud.org/ns"/><d:resourcetype/><d:getcontentlength/><d:getlastmodified/><d:getetag/></d:prop></d:propfind>`
	_, body, err := b.callDAV(ctx, &rest.Opts{Method: "PROPFIND", RootURL: root, Path: path, Body: strings.NewReader(question), ExtraHeaders: map[string]string{"Depth": depth}})
	if err != nil {
		return nil, err
	}
	var answer struct {
		XMLName xml.Name `xml:"DAV: multistatus"` // and not the page of a proxy, which would say that there is nothing
		All     []struct {
			Href   string `xml:"DAV: href"`
			Status string `xml:"DAV: status"` // in place of all properties
			Props  []struct {
				Status string   `xml:"DAV: status"`
				Prop   davProps `xml:"DAV: prop"`
			} `xml:"DAV: propstat"`
		} `xml:"DAV: response"`
	}
	if err := xml.Unmarshal(body, &answer); err != nil {
		return nil, wire.Errorf(wire.CodeRemoteError, "nobody can read what the server says about this file: %w", err)
	}
	for _, one := range answer.All {
		href, known, isGone := strings.TrimRight(one.Href, "/"), len(all), strings.Contains(one.Status, " 404 ")
		for _, props := range one.Props {
			if strings.Contains(props.Status, " 200 ") {
				props.Prop.Href = href
				all = append(all, props.Prop)
			}
			isGone = isGone || strings.Contains(props.Status, " 404 ")
		}
		if len(all) == known && !isGone { // the server says nothing about it, and without it a list would look whole
			all = append(all, davProps{Href: href})
		}
	}
	return all, nil
}
