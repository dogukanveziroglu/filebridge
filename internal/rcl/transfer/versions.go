package transfer

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// This file lists the old versions of a file that a service has kept, and saves one to this computer. See docs/design/services.md, "Old
// versions".

// mostVersions is how many a list has.
const mostVersions = 1000

// rulesWithin is how long a list waits for the rules of the bucket, which are only a note in it.
const rulesWithin = 5 * time.Second

var (
	// ErrNoList is about a service of which filebridge cannot say what it has kept.
	ErrNoList = wire.Errorf(wire.CodeNotSupported, "so far, filebridge can only ask S3 and Nextcloud for old versions")
	errSaved  = wire.Errorf(wire.CodeChanged, "somebody has saved the file since you have looked; look at the list again")
)

// Versions lists what the service has of a file, also of a deleted one. If the service has no such list, Refused says why. The error is
// path_not_found if it has nothing of that name.
func (t *Files) Versions(ctx context.Context, at wire.Location) (wire.FileVersions, error) {
	var found wire.FileVersions
	err := t.useSoon(ctx, at.Connection, func(ctx context.Context, b *rcl.Backend) error {
		s, key, err := t.versionedBucket(ctx, b, at.Path)
		if errors.Is(err, errors.ErrUnsupported) {
			var all []rcl.DAVVersion
			all, found, err = versionsOnDAV(ctx, b, at.Path)
			for _, v := range all {
				found.Versions = append(found.Versions, wire.FileVersion{ID: v.ID, Size: v.Size, Time: v.Time, Current: v.IsCurrent})
			}
		} else if err == nil {
			found, err = s.fileVersions(ctx, key, at.Path)
		}
		if wire.CodeOf(err) == wire.CodeNotSupported {
			found, err = wire.FileVersions{Complete: true, Refused: t.payloadOf(err)}, nil
		}
		return err
	})
	if err != nil {
		return wire.FileVersions{}, err // fn may still be running
	}
	return found, nil
}

func versionsOnDAV(ctx context.Context, b *rcl.Backend, path string) (all []rcl.DAVVersion, found wire.FileVersions, err error) {
	all, isKept, err := b.DAVVersions(ctx, path)
	if errors.Is(err, errors.ErrUnsupported) {
		err = ErrNoList
	}
	found = wire.FileVersions{Complete: len(all) <= mostVersions, Kept: wire.VersionsNotKept}
	if isKept {
		found.Kept = wire.VersionsKept
	}
	return all[:min(len(all), mostVersions)], found, err
}

// versionedBucket returns the bucket and the key of a file. The error is errors.ErrUnsupported for everything that is not S3.
func (t *Files) versionedBucket(ctx context.Context, b *rcl.Backend, path string) (*bucket, string, error) {
	server, err := b.S3()
	if err != nil {
		return nil, "", err
	}
	if server.InTheWay != "" {
		return nil, "", wire.Errorf(wire.CodeNotSupported, "%s has the option %s on, and with that filebridge cannot show old versions; use a connection without it", t.runtime.Named(server.Connection), server.InTheWay)
	}
	if _, key := server.Key(path); key == "" {
		return nil, "", wire.Errorf(wire.CodeBadRequest, "%q is a bucket, and only files have old versions", path).WithField("path")
	}
	return t.bucketOf(ctx, b, path)
}

// withoutID begins the id of what was written while the bucket kept no versions. In the bucket, all of that has the same id, so the ETag
// says which content is meant.
const withoutID = noVersion + "-"

func (s *bucket) fileVersions(ctx context.Context, key, path string) (wire.FileVersions, error) {
	found := wire.FileVersions{Complete: true}
	v, askErr := s.askVersioning(ctx)
	if isNoAnswer(askErr) {
		return found, askErr
	} else if askErr == nil { // otherwise the key may not ask, or the service does not know the question
		found.Kept = v.kept(key)
	}
	all, isAll, err := s.versionsOf(ctx, key)
	switch {
	case isForbidden(err) && askErr == nil && v.Status == "":
		return found, nil // the bucket has never kept any
	case isForbidden(err):
		return found, wire.Errorf(wire.CodeRemoteDenied, "this key may not list old versions (s3:ListBucketVersions); give it that right: %w", err)
	case isUnknown(err):
		return found, wire.Errorf(wire.CodeNotSupported, "this service has no list of old versions")
	case err != nil:
		return found, err
	case len(all) == 0:
		return found, wire.Errorf(wire.CodePathNotFound, "there is no file %q, and no old version of one", path)
	}
	found.Complete = isAll
	if v.Status != "" { // the list is there, and does not wait for long for a server that says nothing about its rules
		soon, cancel := context.WithTimeout(ctx, rulesWithin)
		if days, err := s.daysOfOld(soon, key, all[0].isMarker()); err == nil {
			found.Days = days
		}
		cancel()
	}
	for _, e := range all {
		one := wire.FileVersion{ID: e.VersionId, Current: e.IsLatest, Deleted: e.isMarker(), Time: e.time()}
		if !one.Deleted {
			one.Size = e.Size // or nil if the service does not say it
			if e.VersionId == "" || e.VersionId == noVersion {
				one.ID = withoutID + strings.Trim(e.ETag, `"`)
			}
		}
		found.Versions = append(found.Versions, one)
	}
	return found, nil
}

// kept is what fileVersions says about a name. For hides, one that a prefix with * or ? may exclude counts as excluded. For people, that is
// not known.
func (v versioning) kept(key string) string {
	switch {
	case v.hides(key):
		return wire.VersionsKept
	case v.Status == string(types.BucketVersioningStatusEnabled) && !slices.ContainsFunc(v.ExcludedPrefixes, func(excluded struct{ Prefix string }) bool {
		return !strings.ContainsAny(excluded.Prefix, "*?") && strings.HasPrefix(key, excluded.Prefix)
	}):
		return ""
	}
	return wire.VersionsNotKept
}

func (e versionEntry) time() *time.Time {
	at, err := time.Parse(time.RFC3339, e.LastModified)
	if err != nil {
		return nil
	}
	return new(at.UTC())
}

// versionsOf returns the versions and markers of one key, the newest first, and whether these are all of them. In the lists, the key comes
// before all others that begin with it.
func (s *bucket) versionsOf(ctx context.Context, key string) (all []versionEntry, isAll bool, err error) {
	in := &s3.ListObjectVersionsInput{Bucket: &s.name, Prefix: &key, EncodingType: types.EncodingTypeUrl, MaxKeys: aws.Int32(manyKeys), RequestPayer: s.s3.Payer}
	for !isAll && len(all) <= mostVersions { // one more says that these are not all
		answer := &recorder{}
		out, err := send(ctx, answersWithin, s.s3.Client.ListObjectVersions, in, answer.use)
		if err != nil {
			return nil, false, err
		}
		var page struct {
			XMLName xml.Name
			Entries []versionEntry `xml:",any"`
		}
		if err := xml.Unmarshal(answer.body, &page); err != nil {
			return nil, false, wire.Errorf(wire.CodeRemoteError, "nobody can read the list of versions: %w", err)
		}
		if page.XMLName.Local != "ListVersionsResult" { // the service has not understood the question, and lists its files
			return nil, false, wire.Errorf(wire.CodeNotSupported, "this service has no list of old versions")
		}
		isAll = !aws.ToBool(out.IsTruncated)
		for _, e := range page.Entries {
			if !e.isMarker() && e.XMLName.Local != "Version" {
				continue
			}
			if e.Key, err = nameIn(e.Key, string(out.EncodingType), key); err != nil {
				return nil, false, err
			}
			if e.Key == key {
				all = append(all, e)
			} else {
				isAll = true
			}
		}
		next, id := aws.ToString(out.NextKeyMarker), aws.ToString(out.NextVersionIdMarker)
		if next, err = nameIn(next, string(out.EncodingType), ""); err != nil {
			return nil, false, err
		}
		if next == "" || next == aws.ToString(in.KeyMarker) && id == aws.ToString(in.VersionIdMarker) {
			break // it does not say how to go on
		}
		in.KeyMarker, in.VersionIdMarker = &next, optional(id)
	}
	if len(all) > mostVersions {
		all, isAll = all[:mostVersions], false
	}
	ordered, isKnown := inOrder(all, key)
	if !isKnown {
		ordered = all
		slices.SortStableFunc(ordered, func(a, b versionEntry) int { return strings.Compare(b.LastModified, a.LastModified) })
	}
	if len(ordered) > 1 && ordered[len(ordered)-1].IsLatest {
		slices.Reverse(ordered)
	}
	return ordered, isAll, nil
}

// oldFile is the content of a version, as the server sends it.
type oldFile struct {
	io.Reader
	size *int64 // nil if the server does not say it
	time *time.Time
	// end is called once, after the last byte or with the error that has ended the reading. It says if something was wrong with what has
	// come.
	end func(err error) error
}

// openVersion begins to read a version. With first, it asks for no more than so many bytes from the beginning.
func (s *bucket) openVersion(ctx context.Context, key, id string, first int64) (*oldFile, error) {
	in := &s3.GetObjectInput{Bucket: &s.name, Key: &key, VersionId: &id, RequestPayer: s.s3.Payer}
	if first > 0 {
		in.Range = aws.String(fmt.Sprintf("bytes=0-%d", first-1))
	}
	tag, isWithoutID := strings.CutPrefix(id, withoutID)
	if isWithoutID {
		in.VersionId, in.IfMatch = aws.String(noVersion), aws.String(`"`+tag+`"`)
	}
	out, err := s.s3.Client.GetObject(ctx, in, once)
	// A service without versions need not know that word, and a key can have the right to read files and none to read versions. Then only
	// the content of now can be read, so if this is another one, the first answer says why not.
	if isWithoutID && (outcomeOf(err) == isMissing || isUnknown(err) || isForbidden(err)) {
		in.VersionId = nil
		if now, nowErr := s.s3.Client.GetObject(ctx, in, once); nowErr == nil || !isForbidden(err) {
			out, err = now, nowErr
		}
	}
	err = rcl.Said(err)
	switch {
	case err == nil:
	case first > 0 && statusOf(err) == http.StatusRequestedRangeNotSatisfiable: // it is empty, so it has no first byte
		return s.openVersion(ctx, key, id, 0)
	case serviceCode(err) == "InvalidObjectState":
		return nil, wire.Errorf(wire.CodeNotSupported, "this version is in an archive, and nobody can read it there; restore it on the page of the service first: %w", err)
	case statusOf(err) == http.StatusMethodNotAllowed:
		return nil, wire.Errorf(wire.CodeBadRequest, "the file was deleted then, so there is nothing to save; choose another version").WithField("version")
	case outcomeOf(err) == isUnmet:
		return nil, errSaved
	case outcomeOf(err) == isMissing, serviceCode(err) == "InvalidArgument", serviceCode(err) == "InvalidVersionId": // the last two are about what is no id at all
		return nil, rcl.ErrVersionGone
	case isForbidden(err):
		return nil, wire.Errorf(wire.CodeRemoteDenied, "this key may not read old versions (s3:GetObjectVersion); give it that right: %w", err)
	default:
		return nil, err
	}
	// A server that does not look at the version sends the content of now.
	if isWithoutID && !isTag(aws.ToString(out.ETag), tag) || !isWithoutID && aws.ToString(out.VersionId) != id {
		_ = out.Body.Close()
		return nil, wire.Errorf(wire.CodeRemoteError, "the service has not said that it sends this version, so nothing was saved")
	}
	size := out.ContentLength
	if part := aws.ToString(out.ContentRange); part != "" { // "bytes 0-262143/9437184", and * if the service does not say it
		size = nil
		if _, whole, _ := strings.Cut(part, "/"); whole != "" {
			if n, err := strconv.ParseInt(whole, 10, 64); err == nil {
				size = &n
			}
		}
	}
	return &oldFile{Reader: rcl.Comes(ctx, out.Body), size: size, time: out.LastModified, end: func(error) error { return out.Body.Close() }}, nil
}

func openOnDAV(ctx context.Context, b *rcl.Backend, path, id string, first int64, waits func(isWaiting bool)) (*oldFile, error) {
	all, _, err := versionsOnDAV(ctx, b, path)
	if err != nil {
		return nil, err
	}
	n := slices.IndexFunc(all, func(v rcl.DAVVersion) bool { return v.ID == id })
	if n < 0 {
		return nil, rcl.ErrVersionGone
	}
	waits(true)
	body, err := b.OpenDAVVersion(ctx, all[n], first)
	if err != nil {
		return nil, err
	}
	return &oldFile{Reader: body, size: all[n].Size, time: all[n].Time, end: func(error) error { return body.Close() }}, nil
}

// openInTrash opens a file that filebridge has replaced, at its place in the trash.
func openInTrash(ctx context.Context, b *rcl.Backend, v Saving) (*oldFile, error) {
	path, was := v.Place, v.Was
	f, err := findFile(ctx, b, path)
	switch {
	case err == nil:
	case wire.CodeOf(err) != wire.CodePathNotFound:
		return nil, err
	case v.IsUnclear:
		return nil, wire.Errorf(wire.CodePathNotFound, "nobody knows yet where this version is: it is not at %q, and the server has not said how a move of it or of a folder around it has ended; try that move again, and then look at the list again", path)
	default:
		return nil, wire.Errorf(wire.CodePathNotFound, "this version is not in the trash of filebridge any more; it was at %q", path)
	}
	then := was.Time
	if b.HasRoughTimes() {
		then = nil
	}
	if isOther(was.Size, then, f.now) { // somebody can have had it open, and have written into it since
		err = wire.Errorf(wire.CodeChanged, "what is in the trash is not this version any more; look at it there, at %q", path)
	} else {
		f.in, err = f.whole(ctx)
	}
	if err != nil {
		f.close(err)
		return nil, err
	}
	return &oldFile{Reader: f.in, size: f.now.Size, time: was.Time, end: func(err error) error {
		if err == nil {
			if err = f.stop(); err == nil || f.ftp == nil {
				err = f.isStillThere(ctx) // it can have got other content meanwhile
			}
		}
		f.close(err)
		return err
	}}, nil
}

// Saving is a version that goes to this computer.
type Saving struct {
	At      wire.Location
	Version string // its id in the list
	// Place is where the version is in the trash, if filebridge itself has replaced it, and Was is what the list says about it. IsUnclear
	// says that it can also be somewhere else.
	Place     string
	Was       wire.FileVersion
	IsUnclear bool
	// Folder is one of the built-in connection. If Name is empty, the file gets the name of At, with the time of the version.
	Folder, Name string
}

// SaveVersion puts a version into a folder of this computer, and returns its place there. It replaces nothing. Until the last byte the
// file has a temporary name, which only this version has, so the next try finds what a crash has left. Two for the same version wait for
// each other.
func (t *Files) SaveVersion(ctx context.Context, v Saving) (string, error) {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	saved := ""
	sum := sha256.Sum256([]byte(v.At.Connection + "\x00" + v.At.Path + "\x00" + v.Version))
	from, err := t.runtime.OnDrive(v.At)
	if err != nil {
		return "", err
	}
	trash, err := t.runtime.OnDrive(wire.Location{Connection: v.At.Connection, Path: v.Place}) // on the same drive, or there is none
	if err != nil {
		return "", err
	}
	to, err := t.runtime.OnDrive(wire.Location{Connection: wire.LocalID, Path: v.Folder})
	if err == nil && to.IsList() {
		err = wire.Errorf(wire.CodeBadRequest, "only drives can be there; choose a folder on one of them").WithField("folder")
	}
	if err != nil {
		return "", err
	}
	v.At, v.Place, v.Folder = from.Location, trash.Path, to.Path
	err = t.runtime.Use(ctx, []string{v.At.Connection, to.Connection}, func(ctx context.Context, b []*rcl.Backend) error {
		id := strings.ToLower(base32.StdEncoding.EncodeToString(sum[:]))[:26]
		goesOn := rcl.Pause(ctx)
		_, leave, err := t.take(ctx, "version "+id)
		goesOn()
		if err != nil {
			return err
		}
		defer leave()
		disk := b[1]
		if err := disk.CheckFolder(ctx, v.Folder); err != nil {
			return err
		}
		temp := below(v.Folder, ".fb-"+id+".partial")
		name, err := disk.OnDisk(temp)
		if err != nil {
			return err
		}
		silent := time.AfterFunc(t.quietFor, func() { stop(errNothing) })
		defer silent.Stop()
		waits := func(isWaiting bool) {
			if silent.Stop(); isWaiting {
				silent.Reset(t.quietFor)
			}
		}
		old, err := t.openOld(ctx, b[0], v, 0, waits)
		if err == nil {
			err = save(ctx, old, name, waits)
		}
		if err == nil {
			if err = disk.Flush(temp); err != nil {
				err = notSaved(err)
			}
		}
		if err == nil {
			err = context.Cause(ctx) // nobody waits for it any more
		}
		if err == nil {
			saved, err = t.nameVersion(ctx, disk, v, temp, old.time)
		}
		if err != nil {
			_ = removeHalf(name) // also one that a crash has left. If that does not work, the next try does it
			return err
		}
		return flushFolder(disk, v.Folder)
	})
	if open := (*rcl.OpenError)(nil); errors.As(err, &open) {
		return "", open.Err
	} else if err != nil {
		return "", to.Error(err, from, trash) // fn may still be running
	}
	return to.Back(saved), nil
}

// openOld begins to read a version. first is as in openVersion, and counts only for what the service has kept.
func (t *Files) openOld(ctx context.Context, b *rcl.Backend, v Saving, first int64, waits func(isWaiting bool)) (*oldFile, error) {
	if v.Place != "" {
		return openInTrash(ctx, b, v)
	}
	s, key, err := t.versionedBucket(ctx, b, v.At.Path)
	if errors.Is(err, errors.ErrUnsupported) {
		return openOnDAV(ctx, b, v.At.Path, v.Version, first, waits)
	} else if err != nil {
		return nil, err
	}
	return s.openVersion(ctx, key, v.Version, first)
}

// save writes a version into a new file. waits is called when the server has to answer, and when it has, because the disk may take its
// time.
func save(ctx context.Context, old *oldFile, name string, waits func(isWaiting bool)) (err error) {
	waits(false)
	isOpen := true
	defer func() {
		if isOpen {
			_ = old.end(err)
		}
	}()
	// What a crash has left goes first, and a link that somebody has put there is not followed.
	if err := removeHalf(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return notSaved(err)
	}
	file, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return notSaved(err)
	}
	defer file.Close()
	var size int64
	for part := make([]byte, 256<<10); ; {
		waits(true)
		n, err := old.Read(part)
		waits(false)
		if n > 0 {
			rcl.Progress(ctx)
		}
		if _, err := file.Write(part[:n]); err != nil {
			return notSaved(err)
		}
		if size += int64(n); errors.Is(err, io.EOF) {
			break
		} else if errors.Is(err, io.ErrUnexpectedEOF) {
			return wire.Errorf(wire.CodeRemoteUnreachable, "the connection has ended before the whole version was here, so nothing was saved; try again: %w", err)
		} else if err != nil {
			return fmt.Errorf("the version did not get here as a whole, so nothing was saved: %w", err)
		}
	}
	isOpen = false
	waits(true)
	if err := old.end(nil); err != nil {
		return err
	}
	waits(false)
	if old.size != nil && size != *old.size {
		return wire.Errorf(wire.CodeRemoteError, "the server has sent %d bytes, and this version has %d; try again", size, *old.size)
	}
	// As long as it is open: Windows can deny that to whoever opens it again, see rcl.Backend.Flush.
	if err := errors.Join(syncFile(file), file.Close()); err != nil {
		return notSaved(err)
	}
	if old.time != nil {
		_ = os.Chtimes(name, time.Time{}, *old.time) // not every disk can keep it
	}
	return nil
}

// syncFile is changed by tests.
var syncFile = rcl.Sync

// removeHalf takes a temporary file of SaveVersion away. Nobody else gives such names, and the caller has the turn for this one.
func removeHalf(name string) error { return os.Remove(name) }

// notSaved is about the folder on this computer. The temporary name says nothing to anybody.
func notSaved(err error) error {
	if at := (*os.PathError)(nil); errors.As(err, &at) {
		err = at.Err
	} else if at := (*os.LinkError)(nil); errors.As(err, &at) {
		err = at.Err
	}
	return wire.Errorf(wire.CodeCannotWrite, "the version cannot be written to this computer: %w; choose another folder", err).WithField("folder")
}

// nameVersion gives a file that is complete its name, or the first free one with a number.
func (t *Files) nameVersion(ctx context.Context, disk *rcl.Backend, v Saving, temp string, at *time.Time) (string, error) {
	name, mark := v.Name, ""
	if name == "" {
		if name = v.At.Path[strings.LastIndex(v.At.Path, "/")+1:]; at != nil {
			mark = " (" + at.Local().Format("2006-01-02 15.04.05") + ")"
		}
	}
	for number := 1; ; number++ {
		to, err := disk.Path(below(v.Folder, savedAs(name, mark, number)))
		if err == nil {
			err = mayBeNew(disk, to)
		}
		if err != nil {
			return "", wire.AboutField(err, "name")
		}
		if err = disk.RenameOnDisk(temp, to); err == nil {
			return to, nil
		} else if !errors.Is(err, os.ErrExist) {
			return "", notSaved(err)
		} else if ctx.Err() != nil {
			return "", context.Cause(ctx)
		}
	}
}

// savedAs returns "report (2026-12-01 10.30.15) (2).txt" for the number 2, and none for the number 1. It takes so much off the name that
// a disk can have it.
func savedAs(name, mark string, number int) string {
	const longest = 255
	ext := path.Ext(name)
	if ext == name || strings.Contains(ext, " ") || len(ext) > longest/2 { // of a hidden file, or half a sentence
		ext = ""
	}
	stem := strings.TrimSuffix(name, ext)
	if number > 1 {
		mark += fmt.Sprintf(" (%d)", number)
	}
	for stem != "" && len(rcl.PathToDisk(stem+mark+ext)) > longest {
		_, last := utf8.DecodeLastRuneInString(stem)
		stem = stem[:len(stem)-last]
	}
	return stem + mark + ext
}
