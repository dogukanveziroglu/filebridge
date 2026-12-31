package rcl

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"net/http"
	"path"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/webdav"
	davapi "github.com/rclone/rclone/backend/webdav/api"
	"github.com/rclone/rclone/lib/encoder"
	"github.com/rclone/rclone/lib/rest"
)

// This file has what deleting for good needs of a WebDAV server. See docs/design/engine.md, section 8, and
// transfer/erase_dav.go.

// DAVServer is a kind of WebDAV server of which is known what it does when it shall delete a file: it takes away
// the link if the file is one, and never what that leads to. That is so on a disk of its own. If the disk is a
// share that the system of the server has mounted, it can be otherwise, and nobody sees that from here: Samba
// shows a link as what it leads to, also to the server.
type DAVServer int

const (
	// ApacheDAV is mod_dav_fs. It does not list links, so what it lists is none.
	ApacheDAV DAVServer = iota + 1
	// NextcloudDAV is a Nextcloud that can delete something without keeping it in its own trash.
	NextcloudDAV
)

// DAVServer finds out what kind of server has a folder. The error is cannot_erase if it is none of those above. It
// asks each time: behind the same address there can be another server tomorrow.
func (b *Backend) DAVServer(ctx context.Context, folder string) (DAVServer, error) {
	header, _, err := b.callDAV(ctx, &rest.Opts{Method: http.MethodOptions, Path: folder + "/"})
	if err != nil && !isRefusedByDAV(err) {
		return 0, err
	}
	marks := strings.Join(header.Values("DAV"), ",")
	switch {
	case strings.Contains(marks, "<http://apache.org/dav/propset/fs/1>"):
		return ApacheDAV, nil
	case strings.Contains(marks, "nextcloud-checksum-update"):
		version, err := b.nextcloudVersion(ctx)
		if err != nil {
			return 0, err
		}
		if !canSkipTrash(version) {
			return 0, wire.Errorf(wire.CodeCannotErase, "only a Nextcloud from 29.0.12, 30.0.6 or 31 on can delete for good; all others would put these things into their own trash. This one says that its version is %q. Delete them on the server itself, in %q", version, folder)
		}
		return NextcloudDAV, nil
	}
	return 0, wire.Errorf(wire.CodeCannotErase, "over WebDAV, filebridge deletes for good only on Apache and Nextcloud, because another server can delete what a symbolic link leads to. Delete these things on the server itself, in %q", folder)
}

// isRefusedByDAV reports whether the server would answer the same question in the same way next time.
func isRefusedByDAV(err error) bool {
	status := httpStatus(err)
	return status/100 == 3 || status/100 == 4 && status != http.StatusUnauthorized && status != http.StatusTooManyRequests
}

// nextcloudVersion returns the version of the Nextcloud behind the connection, or "" if it does not say it.
func (b *Backend) nextcloudVersion(ctx context.Context) (string, error) {
	f, ok := b.Fs.(*webdav.Fs)
	if !ok {
		return "", errors.ErrUnsupported
	}
	_, address := davClient(f)
	base, _, isUsual := strings.Cut(address, "/remote.php/")
	if !isUsual {
		return "", nil
	}
	_, body, err := b.callDAV(ctx, &rest.Opts{Method: http.MethodGet, RootURL: base, Path: "/status.php"})
	if err != nil && !isRefusedByDAV(err) {
		return "", err
	}
	var status struct{ Version string }
	_ = json.Unmarshal(body, &status) // a page of a proxy says nothing
	return status.Version, nil
}

// canSkipTrash reports whether a Nextcloud knows the header with which DeleteOnDAV asks it not to use its own
// trash (apps/files_trashbin/lib/Storage.php). An older one says nothing about it, and keeps the things.
func canSkipTrash(version string) bool {
	var n [3]int
	for i, part := range strings.SplitN(version, ".", 4) {
		if i == len(n) {
			break
		}
		var err error
		if n[i], err = strconv.Atoi(part); err != nil {
			return false
		}
	}
	return n[0] > 30 || n[0] == 30 && (n[1] > 0 || n[2] >= 6) || n[0] == 29 && (n[1] > 0 || n[2] >= 12)
}

// CheckDAVFile returns an entry only if the server says that it has a file on a disk of its own. What DAVServer has
// found out is not enough for that: an Apache can also pass a folder on to Subversion, and a Nextcloud to a server with
// SMB, or to somebody who shares the file. The entry has the kind, the size and the time that the file has at this
// moment. The error is path_not_found if the server says that there is nothing, and cannot_erase if it does not say
// whose the file is.
func (b *Backend) CheckDAVFile(ctx context.Context, server DAVServer, path string) (wire.Entry, error) {
	// Only mod_dav_fs has the first property, and only for a file (dav_fs_insert_prop in repos.c).
	const question = `<?xml version="1.0"?><d:propfind xmlns:d="DAV:"><d:prop>` +
		`<executable xmlns="http://apache.org/dav/props/"/><mount-type xmlns="http://nextcloud.org/ns"/>` +
		`<d:resourcetype/><d:getcontentlength/><d:getlastmodified/></d:prop></d:propfind>`
	var answer struct {
		Props []struct {
			Status string `xml:"status"`
			Prop   struct {
				Executable *string      `xml:"http://apache.org/dav/props/ executable"`
				Mount      *string      `xml:"http://nextcloud.org/ns mount-type"`
				Folder     *struct{}    `xml:"DAV: resourcetype>collection"`
				Size       *int64       `xml:"DAV: getcontentlength"`
				Modified   *davapi.Time `xml:"DAV: getlastmodified"`
			} `xml:"prop"`
		} `xml:"response>propstat"`
	}
	_, body, err := b.callDAV(ctx, &rest.Opts{
		Method: "PROPFIND", Path: path, Body: strings.NewReader(question), ExtraHeaders: map[string]string{"Depth": "0"},
	})
	if httpStatus(err) == http.StatusNotFound {
		return wire.Entry{}, wire.Errorf(wire.CodePathNotFound, "%q does not exist", path)
	}
	if err != nil {
		return wire.Entry{}, err
	}
	if err := xml.Unmarshal(body, &answer); err != nil {
		return wire.Entry{}, wire.Errorf(wire.CodeRemoteError, "the server did not answer what it knows about %q: %w", path, err)
	}
	found, isOwn := wire.Entry{Kind: wire.File}, false
	for _, props := range answer.Props {
		if !strings.Contains(props.Status, " 200 ") {
			continue
		}
		prop := props.Prop
		isOwn = isOwn || server == ApacheDAV && prop.Executable != nil ||
			server == NextcloudDAV && prop.Mount != nil && strings.TrimSpace(*prop.Mount) == ""
		if prop.Folder != nil {
			found.Kind = wire.Folder
		}
		if prop.Size != nil {
			found.Size = prop.Size
		}
		if t := (*time.Time)(prop.Modified); t != nil && t.Unix() != 0 { // as in modTime
			found.MTime = t
		}
	}
	if !isOwn {
		return wire.Entry{}, wire.Errorf(wire.CodeCannotErase, "the server does not say that it has %q on its own disk. If it passes everything on to another server, that one can delete what a symbolic link leads to. Delete it on the server itself, and take it off the list", path)
	}
	return found, nil
}

// DeleteOnDAV sends one DELETE for a file, once, and follows no redirect. Without a slash at the end of its address,
// Apache and nginx refuse to delete a folder. Without an answer the status is 0. Every status but 200 to 206 is also
// an error.
func (b *Backend) DeleteOnDAV(ctx context.Context, path string) (status int, err error) {
	_, _, err = b.callDAV(ctx, &rest.Opts{
		Method: http.MethodDelete, Path: path, ExtraHeaders: map[string]string{"X-NC-Skip-Trashbin": "true"},
	})
	if err != nil {
		return httpStatus(err), err
	}
	return http.StatusOK, nil
}

// callDAV sends one request with the login and the headers of the connection. The path is one of the connection,
// unless the request has a root of its own.
func (b *Backend) callDAV(ctx context.Context, opts *rest.Opts) (header http.Header, body []byte, err error) {
	resp, err := b.sendDAV(ctx, opts)
	if err != nil {
		return nil, nil, err
	}
	if body, err = rest.ReadBody(resp); err == nil {
		progress(ctx)
	}
	return resp.Header, body, err
}

// sendDAV is callDAV for an answer that the caller reads and closes.
func (b *Backend) sendDAV(ctx context.Context, opts *rest.Opts) (*http.Response, error) {
	f, ok := b.Fs.(*webdav.Fs)
	if !ok {
		return nil, errors.ErrUnsupported
	}
	client, _ := davClient(f)
	if client == nil {
		return nil, wire.Errorf(wire.CodeInternal, "the webdav backend of this rclone version hides its client")
	}
	if opts.NoRedirect = true; opts.RootURL == "" {
		opts.Path = pathInDAV(f, opts.Path)
	}
	resp, err := client.Call(ctx, opts)
	var refused *davapi.Error
	if errors.As(err, &refused) {
		err = refused // without the address, which deleteOnce makes Go put around it
		// The last ones are those of Cloudflare.
		if s := refused.StatusCode; s == http.StatusBadGateway || s == http.StatusGatewayTimeout || s >= 520 {
			err = wire.Errorf(wire.CodeRemoteTimeout, "a gateway has got no answer from the server: %w", refused)
		}
	}
	if err == nil || refused != nil {
		progress(ctx)
	}
	return resp, err
}

// davClient returns the client of a webdav backend and the address that its paths begin at, which ends with
// a slash. See httpClient.
func davClient(f *webdav.Fs) (client *rest.Client, address string) {
	backend := reflect.ValueOf(f).Elem()
	value, url := backend.FieldByName("srv"), backend.FieldByName("endpointURL")
	if value.Kind() != reflect.Pointer || value.Type() != reflect.TypeFor[*rest.Client]() || url.Kind() != reflect.String {
		return nil, ""
	}
	return (*rest.Client)(value.UnsafePointer()), url.String()
}

// pathInDAV writes a path as the backend does it (backend/webdav/webdav.go:476), and keeps a slash at the end.
func pathInDAV(f *webdav.Fs, name string) string {
	full := path.Join(f.Root(), name)
	if encoding := encodingOf(reflect.ValueOf(f)); encoding != encoder.EncodeZero {
		full = encoding.FromStandardPath(full)
	}
	if strings.HasSuffix(name, "/") {
		full += "/"
	}
	return rest.URLPathEscapeAll(full)
}

// EntriesIn is NamesIn with everything that the listing says about each entry. One that the listing leaves out has
// only a name. It is an error if there can be others.
func (b *Backend) EntriesIn(ctx context.Context, dir string) (map[string]wire.Entry, error) {
	ctx = b.opening.mark(ctx)
	dir, err := ownPath(b.Fs, dir)
	if err != nil {
		return nil, err
	}
	listing, err := contentsOf(ctx, b.Fs, dir)
	if err != nil && !listing.hasOnlyLeftOut() {
		return nil, err
	}
	if !listing.allNames {
		return nil, wire.Errorf(wire.CodeRemoteError, "the list of %q is not complete, so nobody can tell what is there: %s", dir, strings.Join(listing.Warnings, "; "))
	}
	entries := make(map[string]wire.Entry, len(listing.Entries))
	for _, entry := range listing.Entries {
		entries[entry.Name] = entry
	}
	for _, names := range [][]string{listing.dead, listing.twins} {
		for _, name := range names {
			entries[name] = wire.Entry{Name: name}
		}
	}
	return entries, nil
}
