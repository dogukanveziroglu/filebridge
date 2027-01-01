package rcl

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	ourNames "github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/units"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/azureblob"
	httpbackend "github.com/rclone/rclone/backend/http"
	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/qingstor"
	"github.com/rclone/rclone/backend/s3"
	"github.com/rclone/rclone/backend/webdav"
	davapi "github.com/rclone/rclone/backend/webdav/api"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/accounting"
	"github.com/rclone/rclone/fs/fserrors"
	"github.com/rclone/rclone/lib/encoder"
	"github.com/rclone/rclone/lib/rest"
)

// This file finds entries that a backend leaves out of a listing without an error. The
// rules are in docs/design/engine.md, section 7.

// gap returns why no listing of a backend can prove that something is missing, or "".
func gap(provider string, options map[string]string) string {
	switch provider {
	case "http":
		// rclone asks the server about each file in an index page and leaves out those it
		// gets no answer for, all of them if the server refuses such requests. Only a
		// debug message says so (backend/http/http.go:673).
		return "a list made from a web page can be missing files that the server would not describe"
	case "ftp":
		// The FTP library skips every line that it cannot read. And some servers send an
		// empty list and a success code for a folder they cannot open.
		return "a list from an FTP server can be missing entries, and an unreadable folder can look empty"
	}
	for _, name := range hidingOptions[provider] {
		if on, _ := strconv.ParseBool(options[name]); on {
			return "entries can be missing, because the option " + name + " is on"
		}
	}
	return ""
}

// hidingOptions are switches that make a backend leave out entries without any sign.
var hidingOptions = map[string][]string{
	"drive":   {"skip_gdocs", "skip_shortcuts", "skip_dangling_shortcuts"},
	"dropbox": {"skip_shared_folders", "skip_unowned_folders", "skip_exports"},
	"local":   {"one_file_system"},
	"quatrix": {"skip_project_folders"},
	"sftp":    {"skip_links"},
	"webdav":  {"owncloud_exclude_shares", "owncloud_exclude_mounts"},
}

// emptyRoot returns why an empty list of the folder above all buckets proves nothing, or "".
// These two backends, like s3, make an empty list of any web page. But their requests cannot
// be watched.
func emptyRoot(f fs.Fs) string {
	switch f.(type) {
	case *azureblob.Fs, *qingstor.Fs:
		if f.Root() == "" {
			return "an empty list of buckets can also mean that the address is wrong"
		}
	}
	return ""
}

// leftOutByLocal returns what the local backend leaves out of a listing with no more than a
// line in the log: symbolic links, and special files such as pipes. With some of its options
// it shows the links that it can follow, or all of them as files with a name of their own.
func leftOutByLocal(f *local.Fs, dir string, shown []wire.Entry) ([]wire.Entry, error) {
	folder := pathOnDisk(f, dir)
	names, err := os.ReadDir(folder)
	if err != nil {
		return nil, err
	}
	_, encoding := onDisk(f)
	var hidden []wire.Entry
	for _, e := range names {
		kind := wire.Special
		switch mode := e.Type(); {
		case mode.IsRegular(), mode.IsDir():
			continue
		case isLinkOnDisk(filepath.Join(folder, e.Name()), mode):
			kind = wire.Link
		}
		name := encoding.ToStandardName(e.Name())
		hidden = append(hidden, withRawPath(wire.Entry{Name: name, Path: path.Join(dir, name), Kind: kind}))
	}
	if hidden == nil {
		return nil, nil
	}
	known := make(map[string]bool, len(shown))
	for _, e := range shown {
		known[strings.TrimSuffix(e.Name, fs.LinkSuffix)] = true
	}
	return slices.DeleteFunc(hidden, func(e wire.Entry) bool { return known[e.Name] }), nil
}

// hiddenByLocal returns an error if path is on the local disk although the local backend
// does not find it. It says "not found" for a link whose target cannot be opened, for example
// because the disk is not mounted.
func hiddenByLocal(f fs.Fs, path string) error {
	disk, ok := f.(*local.Fs)
	if !ok {
		return nil
	}
	name := pathOnDisk(disk, path)
	_, err := os.Lstat(name)
	if isMissing(err) || isTooLong(err) { // too long to exist
		return nil
	}
	if err != nil {
		return mapError(fmt.Errorf("cannot tell whether %q exists: %w", path, err))
	}
	if _, err = os.Stat(name); errors.Is(err, os.ErrPermission) {
		return mapError(err) // why the target of a link cannot be opened
	}
	return wire.Errorf(wire.CodeRemoteError, "%q is there but cannot be opened", path)
}

// watchLists puts a check below a backend that sees the lists of the server before the
// backend does. It counts what the backend will leave out as an error of the call, and
// refuses an answer that is no list. It also installs rightPart, and for WebDAV keepTarget, deleteOnce, tellDigest, keepFolder and waitForFolder.
func watchLists(provider string, f fs.Fs) error {
	var client *http.Client
	var watcher listWatcher
	switch provider {
	case "webdav":
		client = httpClient(f.(*webdav.Fs), "srv", "c")
		watcher = listWatcher{isList: isPropfind, check: checkMembers, isWhole: true}
		if client != nil {
			client.Transport = tellDigest{deleteOnce{keepTarget{keepFolder{waitForFolder{rightPart{client.Transport}}}}}}
		}
	case "http":
		if client = httpClient(f.(*httpbackend.Fs), "httpClient"); client != nil {
			// The page about a folder, and no other address, ends with a slash.
			isPage := func(req *http.Request) bool {
				return req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/")
			}
			client.Transport = listWatcher{next: rightPart{client.Transport}, isList: isPage, check: onlyLinks, isWhole: true}
			return nil
		}
	case "s3":
		client = httpClient(f.(*s3.Fs), "srv")
		if client != nil {
			client.Transport = &keptParts{next: &keptNames{next: tellTag{rightPart{shortAnswers{client.Transport}}}, store: f.(*s3.Fs), names: map[string]int{}}, store: f.(*s3.Fs)}
		}
		watcher = listWatcher{isList: isListOfKeys, check: checkKeys}
		if f.Root() == "" {
			// Only below a bucket does rclone look for the right region itself. Above, it
			// ends the listing without an error (backend/s3/s3.go:2542).
			watcher.moved = errOtherRegion
		}
	default:
		return nil
	}
	if client == nil {
		return wire.Errorf(wire.CodeInternal, "the %s backend of this rclone version hides the answers of the server", provider)
	}
	watcher.next = client.Transport
	client.Transport = watcher
	return nil
}

// hasAnswered asks the server of a web page once more. rclone takes the root for a file if it gets no answer about it, also if that is because of
// the certificate, and says why only in its log (backend/http/http.go:264). What waits would hear then that something is wrong with its path.
func hasAnswered(ctx context.Context, f fs.Fs) error {
	if isOn(f, "NoHead") {
		return nil // rclone has not asked either
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, f.String(), nil) // its folder, because any answer will do
	if err != nil {
		return err
	}
	client := *httpClient(f, "httpClient")
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err == nil {
		_ = resp.Body.Close()
	}
	return err
}

var (
	errNoList      = final{wire.Errorf(wire.CodeRemoteError, "the server did not answer with a list of files; the address may be wrong, or a sign-in page may be in the way")}
	errOtherList   = final{wire.Errorf(wire.CodeRemoteError, "the server mixed up the list of buckets and the list of files; the address of the connection must not contain the name of a bucket")}
	errOtherRegion = wire.Errorf(wire.CodeRemoteError, "the bucket is in another region; set the region of the connection, or use the bucket as its root")
)

// final marks an error that the S3 library must not take for a broken connection. It would
// ask again and again for seconds.
type final struct{ error }

func (final) RetryableError() bool { return false }
func (e final) Unwrap() error      { return e.error }

// keepTarget makes a WebDAV server refuse to rename or copy to a name that is taken. rclone
// asks it to replace what is there, even a whole folder (backend/webdav/webdav.go:1264).
// Without the header the server would do the same, but rclone only leaves it out when it puts
// the parts of its own upload together.
//
// It also sees to it that rclone sends a MOVE only once. rclone would repeat it after a lost answer
// and after many statuses (backend/webdav/webdav.go:286). If the first one has worked, the second one
// says that the name is taken, and a server that replaces things in spite of the header would delete
// what the first one has moved, and then find nothing to move.
type keepTarget struct{ next http.RoundTripper }

func (k keepTarget) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Context().Value(newNameKey{}) != nil && ourNames.IsTemporary(path.Base(req.URL.Path)) {
		switch req.Method {
		case http.MethodPut:
			req = req.Clone(req.Context())
			req.Header.Set("If-None-Match", "*")
		case http.MethodDelete:
			// rclone tries to remove the target after a failed PUT, even when another program owns the name.
			if req.Body != nil {
				_ = req.Body.Close()
			}
			return nil, fserrors.NoLowLevelRetryError(errors.New("the unfinished upload may belong to another program"))
		}
	}
	if req.Header.Get("Overwrite") != "T" {
		return k.next.RoundTrip(req)
	}
	req = req.Clone(req.Context())
	req.Header.Set("Overwrite", "F")
	resp, err := k.next.RoundTrip(req)
	if req.Method != "MOVE" {
		return resp, err
	}
	if WasNotSent(err) {
		return nil, err
	}
	watched, _ := req.Context().Value(moveKey{}).(*DAVMove)
	if err != nil {
		watched.note(0)
		return nil, fserrors.NoLowLevelRetryError(err)
	}
	watched.note(resp.StatusCode)
	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther:
		// Go would ask the other address with GET, and rclone would take the answer to that for a
		// success. So it does with a 207.
	default:
		if !isUnclear(resp.StatusCode) {
			return resp, nil
		}
	}
	_ = resp.Body.Close()
	return nil, fserrors.NoLowLevelRetryError(&davapi.Error{Status: resp.Status, StatusCode: resp.StatusCode})
}

// waitForFolder asks a WebDAV server for a folder again if it has said that the name is locked. rclone makes the folder of each new name once
// more before a MOVE (backend/webdav/webdav.go:1075), and when two steps do that at the same moment, some servers refuse the second one. With
// this status nothing has happened, so it is safe. rclone tries it again too, but with the few tries that filebridge gives it, only for 70 ms.
type waitForFolder struct{ next http.RoundTripper }

// lockedPause is how long the first pause is. After the third one, somebody has locked the folder for longer.
var lockedPause = 100 * time.Millisecond

func (w waitForFolder) RoundTrip(req *http.Request) (*http.Response, error) {
	for n := 0; ; n++ {
		resp, err := w.next.RoundTrip(req)
		if err != nil || req.Method != "MKCOL" || resp.StatusCode != http.StatusLocked || n == 3 {
			return resp, err
		}
		select {
		case <-time.After(lockedPause << n):
			_ = resp.Body.Close()
		case <-req.Context().Done():
			return resp, nil
		}
	}
}

// isUnclear reports whether nobody knows what a WebDAV server has done if it answers a MOVE with this
// status. 207 means that it could not do all of it. A server or a gateway can also give up waiting
// while the work goes on.
func isUnclear(status int) bool {
	switch status {
	case http.StatusMultiStatus, http.StatusLocked, http.StatusTooEarly, http.StatusTooManyRequests:
		return true
	case http.StatusNotImplemented:
		return false // it does not know the request at all
	}
	return status >= 500 || status == 0
}

// DAVMove is what has become of the MOVE that one call of a WebDAV backend has sent.
type DAVMove struct {
	mu     sync.Mutex
	sent   bool
	status int
}

type moveKey struct{}

// WatchMove returns a context for one rename. The error that rclone makes of it does not say whether it
// comes from the rename, or from a question before or after it.
func WatchMove(ctx context.Context) (context.Context, *DAVMove) {
	m := &DAVMove{}
	return context.WithValue(ctx, moveKey{}, m), m
}

func (m *DAVMove) note(status int) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent, m.status = true, status
}

// Answer returns the status of the answer, and whether the MOVE was sent at all. The status is 0 if
// nobody knows what the server has done.
func (m *DAVMove) Answer() (status int, sent bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if isUnclear(m.status) {
		return 0, m.sent
	}
	return m.status, m.sent
}

type listWatcher struct {
	next http.RoundTripper
	// isList reports whether a request asks for a list.
	isList func(req *http.Request) bool
	// check looks at a successful answer. It returns the part that the backend may see, an
	// error about entries that will be missing, and an error if there is no list at all. An
	// answer that the backend itself will refuse passes.
	check func(req *http.Request, body []byte) (usable []byte, lost, err error)
	// moved is the error for an answer with status 301 and no new address. It is nil if the
	// backend deals with that.
	moved error
	// isWhole says that all of a folder is in one answer, so to understand it can take a while. A store sends pages. If each of them were a sign of
	// life, one that has nothing in any page and says each time that there is one more would be asked for ever.
	isWhole bool
}

// maxList is how long a list can be, unpacked. All of it is in memory, and Go unpacks an answer of a few MiB to gigabytes, so
// a bad server could end the engine. A name with everything about it takes less than a KiB. Tests use less.
var maxList int64 = 512 << 20

func (w listWatcher) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := w.next.RoundTrip(req)
	noteStatus(req, resp)
	// The backend compares the answer with its own request, and Go asks another address, and
	// often with another method, after a redirect.
	for req.Response != nil {
		req = req.Response.Request
	}
	if err != nil || !w.isList(req) {
		return resp, err
	}
	stats := accounting.Stats(req.Context())
	if w.moved != nil && resp.StatusCode == http.StatusMovedPermanently && resp.Header.Get("Location") == "" {
		_ = stats.Error(w.moved) // returns it again
	}
	if resp.StatusCode/100 != 2 {
		return resp, nil
	}
	body, err := io.ReadAll(io.LimitReader(&members{Reader: resp.Body, ctx: req.Context()}, maxList+1))
	if closeErr := resp.Body.Close(); err == nil {
		err = closeErr
	}
	if err == nil && int64(len(body)) > maxList {
		err = final{wire.Errorf(wire.CodeRemoteError, "this folder has too many entries for one list: the server has sent more than %s about them", units.Size(maxList))}
	}
	if err != nil {
		return nil, err
	}
	body, lost, err := w.check(req, body)
	if err != nil {
		return nil, err
	}
	if lost != nil {
		_ = stats.Error(lost)
	}
	var content io.Reader = bytes.NewReader(body)
	if w.isWhole {
		content = &working{Reader: content, ctx: req.Context()}
	}
	resp.Body, resp.ContentLength = io.NopCloser(content), int64(len(body))
	return resp, nil
}

func isPropfind(req *http.Request) bool { return req.Method == "PROPFIND" }

// checkMembers is about WebDAV. rclone makes an empty list of any page, and leaves out what
// the server gives an error status and what does not seem to be in the folder
// (backend/webdav/webdav.go:928, :946). It does not see an error status that a server gives
// a whole entry instead of its properties, and would show an empty file, so these entries
// are cut out.
func checkMembers(req *http.Request, body []byte) (usable []byte, lost, err error) {
	aboutOne := req.Header.Get("Depth") == "0" // a question about one file
	folder := strings.TrimSuffix(req.URL.Path, "/")
	in := &entries{body: body}
	decoder := xml.NewDecoder(in)
	decoder.Strict, decoder.Entity = false, xml.HTMLEntity // like rclone
	root, members, missing, copied := "", 0, 0, int64(0)
	for {
		begin := decoder.InputOffset()
		token, err := decoder.Token()
		if err != nil {
			return body, nil, in.err
		}
		if _, ok := token.(xml.EndElement); ok {
			break // of the root, because everything in it is read as a whole
		}
		element, ok := token.(xml.StartElement)
		if !ok {
			continue
		}
		if root == "" {
			if root = element.Name.Local; root != "multistatus" {
				return nil, nil, errNoList
			}
			continue
		}
		if err := in.next(); err != nil {
			return nil, nil, err
		}
		if element.Name.Local != "response" {
			if decoder.Skip() != nil {
				return body, nil, in.err
			}
			continue
		}
		var member struct {
			davapi.Response
			Status []string `xml:"DAV: status"`
		}
		if decoder.DecodeElement(&member, &element) != nil {
			return body, nil, in.err
		}
		if members++; members%1000 == 0 {
			progress(req.Context())
		}
		whole := davapi.Prop{Status: member.Status}
		address, problem := rest.URLJoin(req.URL, member.Href)
		switch {
		case !whole.StatusOK():
			problem = &davapi.Error{Status: whole.Status[0], StatusCode: whole.Code()}
			usable = append(usable, body[copied:begin]...)
			copied = decoder.InputOffset()
		case problem != nil:
		case !member.Props.StatusOK():
			problem = &davapi.Error{Status: member.Props.Status[0], StatusCode: member.Props.Code()}
		default:
			if below, ok := strings.CutPrefix(address.Path, folder); !ok || below != "" && below[0] != '/' {
				problem = errors.New("an address outside of the folder")
			}
		}
		if problem != nil {
			missing++
			lost = problem
		}
	}
	usable = append(usable, body[copied:]...)
	switch {
	case aboutOne:
		return usable, nil, nil // rclone takes no answer for "not found"
	case members == 0:
		return nil, nil, errNoList // at least the folder itself has to be in it
	case missing > 0:
		lost = fmt.Errorf("the server did not describe %d entries, the last one because of: %w", missing, lost)
	}
	return usable, lost, nil
}

func isListOfKeys(req *http.Request) bool {
	query := req.URL.Query()
	return req.Method == http.MethodGet && (query.Has("prefix") || query.Get("x-id") == "ListBuckets")
}

// checkKeys is about S3. The library makes an empty list of any page in correct XML and of an
// empty answer. rclone leaves out names that it cannot decode, because the server has ignored
// how they should be encoded, and names outside of the folder (backend/s3/s3.go:2560, :2592).
func checkKeys(req *http.Request, body []byte) (usable []byte, lost, err error) {
	if len(body) > smallPage {
		if err := fit(body); err != nil {
			return nil, nil, err
		}
	}
	query := req.URL.Query()
	var answer struct {
		XMLName           xml.Name
		EncodingType      string
		Contents, Version []struct{ Key, ETag string }
		CommonPrefixes    []struct{ Prefix string }
	}
	err = xml.Unmarshal(body, &answer)
	if err != nil && err != io.EOF {
		return body, nil, nil
	}
	// The names are ListBucketResult, ListVersionsResult and ListAllMyBucketsResult, and some
	// servers have their own.
	if root := answer.XMLName.Local; !strings.HasPrefix(root, "List") || !strings.HasSuffix(root, "Result") {
		return nil, nil, errNoList
	} else if query.Get("x-id") == "ListBuckets" != strings.Contains(root, "AllMy") {
		return nil, nil, errOtherList
	}
	var names []string
	for _, object := range append(answer.Contents, answer.Version...) {
		names = append(names, object.Key)
	}
	for _, folder := range answer.CommonPrefixes {
		names = append(names, folder.Prefix)
	}
	missing, last := 0, ""
	for i, name := range names {
		plain, ok := name, true
		if query.Get("encoding-type") == "url" {
			var err error
			plain, err = url.QueryUnescape(name)
			// If the server does not say that it has encoded the names, nobody knows whether
			// a percent or a plus sign stands for itself.
			ok = err == nil && (plain == name || strings.EqualFold(answer.EncodingType, "url"))
		}
		if !ok || !strings.HasPrefix(plain, query.Get("prefix")) {
			missing++
			last = name
		} else if i < len(answer.Contents) {
			tagsOf(req.Context()).list(plain, answer.Contents[i].ETag)
		}
	}
	if missing > 0 {
		lost = fmt.Errorf("the server sent %d names that cannot be used, the last one is %q", missing, last)
	}
	return body, lost, nil
}

// rclone hides the values that httpClient, isOn, onDisk, encodingOf and openClient read. Its version is pinned, and
// tests fail when the names change.

// httpClient returns the client in a private field of a backend, or in a field of that
// field and so on. It returns nil if there is none.
func httpClient(backend any, fields ...string) *http.Client {
	value := reflect.ValueOf(backend)
	for _, name := range fields {
		for value.Kind() == reflect.Pointer || value.Kind() == reflect.Interface {
			value = value.Elem()
		}
		if value.Kind() != reflect.Struct {
			return nil // one of them is nil, or something else by now
		}
		value = value.FieldByName(name)
	}
	if !value.IsValid() || value.Type() != reflect.TypeFor[*http.Client]() {
		return nil
	}
	return (*http.Client)(value.UnsafePointer())
}

// pathOnDisk returns the path that the local backend uses for a path in a connection.
func pathOnDisk(f *local.Fs, path string) string {
	root, encoding := onDisk(f)
	return filepath.Join(root, filepath.FromSlash(encoding.FromStandardPath(path)))
}

// isOn returns a switch of a backend, by the name of its field in rclone.
func isOn(f fs.Fs, option string) bool {
	return reflect.ValueOf(f).Elem().FieldByName("opt").FieldByName(option).Bool()
}

// onDisk returns the root of a local backend, and how it changes names.
func onDisk(f *local.Fs) (root string, encoding encoder.MultiEncoder) {
	value := reflect.ValueOf(f)
	return value.Elem().FieldByName("root").String(), encodingOf(value)
}
