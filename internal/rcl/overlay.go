package rcl

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	own "github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/chunker"
	"github.com/rclone/rclone/backend/combine"
	"github.com/rclone/rclone/backend/compress"
	"github.com/rclone/rclone/backend/crypt"
	"github.com/rclone/rclone/backend/hasher"
	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/backend/union"
	"github.com/rclone/rclone/backend/union/upstream"
	"github.com/rclone/rclone/backend/webdav"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/hash"
)

// This file is about union, chunker and compress, which keep one file in several places. rclone opens them, with everything below them, and
// filebridge only reads through them. See docs/design/lenses.md, "`union`, `chunker`, `compress` as a source".

// builtByRclone returns the connection of a backend that rclone opens, if the engine knows on what it is built. rclone adds a suffix in
// braces to the name of a remote with changed options.
func (r *Runtime) builtByRclone(remote string) (store.Connection, bool) {
	id, _, _ := strings.Cut(remote, "{")
	c, err := r.store.Connection(id)
	return c, err == nil && len(c.BuildsOn) > 0
}

// tryBelow lists each folder on which rclone would open a connection of the engine, one after the other. rclone opens all of them at once,
// so it would send a refused password several times, and with a wrong one of an encrypted folder it finds nothing and does not say why.
// For everything that rclone does not open below another one, it does nothing.
func (r *Runtime) tryBelow(id string) error {
	c, err := r.store.Connection(id)
	if err != nil || !policy.IsReadOnly(c.Type) { // the built-in connections are in no store
		return nil
	}
	return r.tryBases(c, map[string]bool{})
}

func (r *Runtime) tryBases(c store.Connection, seen map[string]bool) error {
	for _, at := range c.BuildsOn {
		base, err := r.store.Connection(at.Connection)
		if err != nil || seen[at.Connection+":"+at.Path] {
			continue // rclone says that it is gone, and the disk of this computer needs no sign-in
		}
		seen[at.Connection+":"+at.Path] = true
		if len(base.BuildsOn) > 0 {
			if err := r.tryBases(base, seen); err != nil { // first, because without what is below it, nobody can say anything about it
				return err
			}
		}
		if err := r.withVault(base.ID, r.tryVault); err != nil {
			return err
		}
		if policy.IsReadOnly(base.Type) {
			continue // it was tried, and this would open it once more
		}
		if err := r.signsIn(at); err != nil {
			e, _ := err.(*wire.Error)
			switch code := wire.CodeOf(err); {
			case code != wire.CodeWrongPassword && !isAboutConnection(code): // such as a folder that is missing in one part
			case e != nil && (e.Details == nil || e.Details.Connection == ""):
				with, details := *e, wire.Details{}
				if e.Details != nil {
					details = *e.Details
				}
				details.Connection = at.Connection
				with.Details = &details
				return &with
			default:
				return err
			}
		}
	}
	return nil
}

var errHasBegun = errors.New("the list has begun")

// signsIn returns the error of the server of a folder. The beginning of its list shows whether the server lets us in. Whoever waits for the
// opening sees no progress meanwhile, so it must not take as long as the whole list of a large folder.
func (r *Runtime) signsIn(at wire.Reference) error {
	place, err := r.lenses.Below(r.running, wire.Location{Connection: at.Connection, Path: at.Path}, wire.Folder)
	if err != nil || place.Parts != nil {
		return err
	}
	err = r.use(r.running, place.Connection, func(ctx context.Context, f fs.Fs) error {
		folder, err := ownPath(f, place.Path)
		if err != nil {
			return err
		}
		return begins(ctx, f, folder)
	})
	if err != nil {
		return place.Error(err)
	}
	return nil
}

// begins returns the error with which the list of a folder begins.
func begins(ctx context.Context, f fs.Fs, folder string) error {
	err := eachPart(ctx, f, folder, func(fs.DirEntries) error { return errHasBegun })
	if errors.Is(err, errHasBegun) {
		return nil
	}
	return err
}

// tryVault returns an error if the password of an encrypted folder does not open what is there, or not with its settings.
func (r *Runtime) tryVault(c store.Connection) error {
	if c.Settled || !canTry(c) {
		return nil
	}
	// A look can take longer than an opening may. Then the next one goes on with what this one has found out.
	state, err := r.stateOf(r.running, c, 0, func(l *looked) bool {
		return l.state == wire.LookFits || time.Since(l.at) < max(r.limits.looked, l.took)
	})
	switch {
	case err != nil:
		return r.belowOf(r.running, c, err)
	case state == wire.LookWrong:
		return r.wrongPassword(c, wire.Location{})
	case state == wire.LookOther:
		return aboutVault(c, wire.Location{}, wire.CodeWrongPassword, "The password of “%s” is right, but the files were written with other settings. Remove the connection, and open the folder once more.", c.Label)
	}
	return nil
}

func isAboutConnection(code wire.Code) bool {
	return slices.Contains([]wire.Code{wire.CodeTrustRequired, wire.CodeCodeRequired, wire.CodeRemoteAuthFailed, wire.CodeRemoteUnreachable, wire.CodeRemoteTimeout, wire.CodeEngineStopping}, code)
}

// withHidden adds to a list what the backend does not say. A union answers as long as one of its parts does, and rclone's crypt leaves out
// what is not encrypted with its password. So this asks what is below them once more. For everything that the engine can also write to, it
// changes nothing.
func withHidden(ctx context.Context, top fs.Fs, dir string, listing contents) contents {
	r := active.Load()
	if r == nil || !slices.ContainsFunc(marked(ctx), func(o *opening) bool { _, isRead := r.builtByRclone(o.id); return isRead }) {
		return listing
	}
	isAlive := map[string]bool{} // the names of what can be opened in one of the parts
	_, isUnion := top.(*union.Fs)
	add := func(below contents) {
		for _, e := range below.Entries {
			isAlive[e.Name] = true
			if e.Kind == wire.Foreign || isUnion && (e.Kind == wire.Link || e.Kind == wire.Special) {
				listing.Entries = append(listing.Entries, e)
			}
		}
		if !below.Complete {
			listing.Complete = false
			for _, warning := range below.Warnings {
				if !slices.Contains(listing.Warnings, warning) {
					listing.Warnings = append(listing.Warnings, warning)
				}
			}
			if listing.Lost == "" {
				listing.Lost = below.Lost
			}
		}
		listing.dead = append(listing.dead, below.dead...)
		listing.allNames = listing.allNames && below.allNames
	}
	lose := func(format string, args ...any) {
		listing.Complete, listing.allNames = false, false
		text := fmt.Sprintf(format, args...)
		if listing.Warnings = append(listing.Warnings, text); listing.Lost == "" {
			listing.Lost = text
		}
	}
	const unread = "one of the folders on which this connection is built cannot be read, and what is only there is missing: %v"
	read := func(f fs.Fs, dir string) (below contents, ok bool) {
		below, err := contentsOf(ctx, f, dir)
		if err == nil || below.hasOnlyLeftOut() {
			return below, true
		}
		if !isUnion || wire.CodeOf(err) != wire.CodePathNotFound { // not every part needs to have the folder
			lose(unread, err)
		}
		return contents{}, false
	}
	// all is what is below, with the names that it has here. What the backend rightly leaves out has no kind.
	var all []contents
	switch f := top.(type) {
	case *union.Fs:
		for _, part := range partsOf(f) {
			if below, ok := read(part, dir); ok {
				all = append(all, below)
			}
		}
	case *combine.Fs:
		name, rest, _ := strings.Cut(path.Join(f.Root(), dir), "/")
		if part := partOf(f, name); part != nil {
			below, ok := read(part, rest)
			if !ok {
				break
			}
			for i, e := range below.Entries {
				below.Entries[i] = lens.WithPath(e, path.Join(dir, e.Name))
			}
			all = append(all, below)
		}
	case *chunker.Fs, *compress.Fs, *hasher.Fs:
		below, ok := read(f.Features().UnWrap(), dir)
		if !ok {
			break
		}
		for i, e := range below.Entries {
			if name := nameAbove(f, e.Name); e.Kind == wire.File && name != e.Name {
				below.Entries[i] = wire.Entry{Name: name}
				if name != "" {
					below.Entries[i].Kind = wire.File
				}
			}
		}
		all = append(all, below)
	case *crypt.Fs:
		c, isKnown := r.builtByRclone(f.Name())
		if !isKnown {
			break
		}
		key, err := r.lenses.KeyOf(c)
		if err != nil {
			lose(unread, err)
			break
		}
		below, ok := read(f.UnWrap(), key.WrittenFolder(dir))
		if !ok {
			break
		}
		for i, name := range below.dead {
			below.dead[i], _ = key.Opens(path.Base(dir), name, wire.Link)
		}
		for i, e := range below.Entries {
			if shown, isOurs := key.Opens(path.Base(dir), e.Name, e.Kind); isOurs {
				below.Entries[i] = wire.Entry{Name: shown}
				if !own.IsTrash(e.Name) { // which is of no use here
					below.Entries[i].Kind = e.Kind
				}
				continue
			}
			below.Entries[i] = lens.WithPath(e, path.Join(dir, e.Name))
			below.Entries[i].Kind = wire.Foreign
		}
		all = append(all, below)
	}
	// rclone says nothing if a part has failed for it, and not a moment later for us. For that, it gets another try.
	lost := leftOut(top, listing, all)
	if lost != "" {
		if again, err := readFolder(ctx, top, dir); err == nil {
			listing.Entries, listing.twins, again.Entries = again.Entries, again.twins, nil
			add(again)
			lost = leftOut(top, listing, all)
		}
	}
	if lost != "" {
		lose("%s", lost)
	}
	for _, below := range all {
		add(below)
	}
	listing.Entries = slices.DeleteFunc(listing.Entries, func(e wire.Entry) bool { // rclone takes a link that leads nowhere for a file
		return e.Kind == wire.File && !isAlive[e.Name] && slices.Contains(listing.dead, e.Name)
	})
	slices.SortStableFunc(listing.Entries, func(a, b wire.Entry) int { return strings.Compare(a.Name, b.Name) })
	return listing
}

// leftOut says for the user what is below a backend and not in its list, or "" if that is nothing.
func leftOut(top fs.Fs, listing contents, all []contents) string {
	type thing struct {
		name string
		kind wire.EntryKind
	}
	same := func(name string, kind wire.EntryKind) thing {
		if top.Features().CaseInsensitive { // then a union shows one of two names
			name = strings.ToLower(name)
		}
		return thing{name, kind}
	}
	const any = wire.EntryKind("")
	shown := map[thing]bool{}
	for _, name := range listing.twins {
		shown[same(name, wire.File)], shown[same(name, wire.Folder)] = true, true
	}
	for _, e := range listing.Entries {
		shown[same(e.Name, e.Kind)], shown[same(e.Name, any)] = true, true
	}
	_, isChunker := top.(*chunker.Fs)
	_, isCompress := top.(*compress.Fs)
	for _, below := range all {
		for _, e := range below.Entries {
			switch {
			case e.Kind != wire.File && e.Kind != wire.Folder || shown[same(e.Name, e.Kind)]:
			case shown[same(e.Name, any)]:
				return fmt.Sprintf("there is a file and a folder with the name %q in what this connection is built on, and only one of the two is shown", e.Name)
			case isChunker:
				return fmt.Sprintf("%q is not shown, because some of its parts are missing", e.Name)
			case isCompress:
				return fmt.Sprintf("%q is not shown, because rclone has not found its content", e.Name)
			default:
				return fmt.Sprintf("%q is there, but could not be read", e.Name)
			}
		}
	}
	return ""
}

// nameAbove returns the name that a file has through a chunker, a compress or a hasher, or "" if the backend does not show it. For what
// belongs to a file, that is the name of the file, unless the backend itself leaves it alone.
func nameAbove(f fs.Fs, name string) string {
	switch f := f.(type) {
	case *chunker.Fs: // see parseChunkName in backend/chunker/chunker.go
		value := reflect.ValueOf(f).Elem()
		found := (*regexp.Regexp)(value.FieldByName("nameRegexp").UnsafePointer()).FindStringSubmatch(name)
		if found == nil {
			break
		}
		number, err := strconv.Atoi(found[2])
		switch {
		case found[2] != "" && (err != nil || int64(number) < value.FieldByName("opt").FieldByName("StartFrom").Int()):
			// a file of its own
		case value.FieldByName("useMeta").Bool(), found[2] == "", found[4] != "", found[5] != "": // or one of an upload that has not ended
			return ""
		default: // without notes, nothing else says that there is a file
			return found[1]
		}
	case *compress.Fs:
		for _, ending := range []string{".bin", ".json"} { // of the content, and of the note
			if name, is := strings.CutSuffix(name, ending); is {
				return name
			}
		}
		if found := compressed.FindStringSubmatch(name); found != nil {
			return found[1]
		}
		return ""
	}
	return name
}

// compressed is the name of a file that rclone has compressed, with its size. See processFileName in backend/compress/compress.go.
var compressed = regexp.MustCompile(`^(.+?)\.[A-Za-z0-9-_]{11}\.(gz|zst)$`)

// mayRead asks Runtime.MayRead for the files of this computer from which rclone reads a file that it has found below another connection.
func mayRead(o fs.Object) error {
	var files []string
	Below(o, func(o fs.Object) fs.Object {
		if file, ok := o.(*local.Object); ok {
			files = append(files, reflect.ValueOf(file).Elem().FieldByName("path").String())
		}
		return o
	})
	if r := active.Load(); len(files) > 0 && r != nil && r.MayRead != nil {
		return r.MayRead(files)
	}
	return nil
}

// version is what a list says about a file for which nothing was missing, and when that was.
type version struct {
	entry wire.Entry
	at    time.Time
}

// isWhole returns an error if a file that rclone has found below other connections can be the wrong one, see partsAreThere.
func (b *Backend) isWhole(ctx context.Context, path string, o fs.Object, e wire.Entry) error {
	r := active.Load()
	if _, isBuilt := o.(fs.ObjectUnWrapper); !isBuilt || r == nil {
		return nil
	}
	b.mu.Lock()
	last := b.whole[path]
	b.mu.Unlock()
	// A program that jumps in a file finds it for each place, and there the same version is as good as a moment ago.
	isEqual := func(a, b *time.Time) bool { return a != nil && b != nil && a.Equal(*b) }
	if time.Since(last.at) < r.limits.looked && last.entry.Size != nil && e.Size != nil && *last.entry.Size == *e.Size &&
		(isEqual(last.entry.MTime, e.MTime) || isEqual(last.entry.Listed, e.Listed)) {
		return nil
	}
	v := version{e, time.Now()}
	if err := partsAreThere(ctx, b.Fs, path, o, map[fs.Fs]bool{}); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.whole == nil || len(b.whole) >= 1000 { // more than anybody reads at the same time
		b.whole = map[string]version{}
	}
	b.whole[path] = v
	return nil
}

// partsAreThere returns an error if a file comes from a part of a union, and the folder of a part before that is gone. Such a part, for
// example a disk that is not mounted, only says that it does not have the file, so rclone takes the version of the next part. A server that is
// off has an error for every question, and rclone does not hide that one. o is the file in f, or nil if this part does not have it. seen has
// the folders that are there.
func partsAreThere(ctx context.Context, f fs.Fs, name string, o fs.Object, seen map[fs.Fs]bool) error {
	switch f := f.(type) {
	case *union.Fs:
		var from *upstream.Fs // stays nil if it can be in several parts
		var inner fs.Object
		if found, ok := o.(*union.Object); ok {
			from, inner = found.UnWrapUpstream().UpstreamFs(), found.UnWrapUpstream().Object
		}
		policy := reflect.ValueOf(f).Elem().FieldByName("opt").FieldByName("SearchPolicy").String()
		for _, part := range upstreamsOf(f) {
			if part != from {
				if err := partsAreThere(ctx, part.Fs, name, nil, seen); err != nil {
					return err
				}
				continue
			}
			if err := partsAreThere(ctx, part.Fs, name, inner, seen); err != nil {
				return err
			}
			if policy == "ff" || policy == "epff" { // the first one that has it
				break
			}
		}
	case *combine.Fs:
		first, rest, _ := strings.Cut(path.Join(f.Root(), name), "/")
		if part := partOf(f, first); part != nil {
			return partsAreThere(ctx, part, rest, unwrap(o), seen)
		}
	case *crypt.Fs:
		inner, name := unwrap(o), ""
		if inner != nil {
			name = inner.Remote()
		}
		return partsAreThere(ctx, f.UnWrap(), name, inner, seen)
	case *hasher.Fs, *compress.Fs:
		return partsAreThere(ctx, f.Features().UnWrap(), name, unwrap(o), seen)
	case *chunker.Fs:
		var note fs.Object
		var parts []fs.Object
		file, isHere := o.(*chunker.Object)
		if isHere {
			note, parts = PartsOf(file)
		}
		if note == nil { // then nobody can say whether a folder that is gone has another part
			return partsAreThere(ctx, f.UnWrap(), name, nil, seen)
		}
		for _, o := range append(parts, note) { // which can come from all over a union
			if err := partsAreThere(ctx, f.UnWrap(), o.Remote(), o, seen); err != nil {
				return err
			}
		}
		if len(parts) == 0 && note.Size() <= 255 { // as large as rclone makes a note
			// If all parts of a file are gone, rclone takes the note for the file. With this, it looks at it.
			value := reflect.ValueOf(file).Elem()
			*(*bool)(value.FieldByName("unsure").Addr().UnsafePointer()) = true
			if _, err := file.Hash(ctx, hash.None); !value.FieldByName("isFull").Bool() {
				return fmt.Errorf("the parts of this file are missing, or nobody can read what rclone has noted about them: %w", err)
			}
		}
	default:
		if o != nil || seen[f] {
			return nil
		}
		var err error
		switch f := f.(type) {
		case *local.Fs:
			_, err = os.Stat(pathOnDisk(f, ""))
		case *sftp.Fs, *webdav.Fs: // one request, see Backend.Has
			_, err = newObject(ctx, f, "")
		default:
			err = begins(ctx, f, "")
		}
		if isNotFound(err) {
			return wire.Errorf(wire.CodeRemoteError, "one of the folders on which this connection is built is not there, and it can have another version of this file")
		}
		seen[f] = true
	}
	return nil
}

// PartsOf returns the parts of a file in a chunker, and what rclone has noted about them. A file that is not in parts has none, and is itself
// in the place of the note. In a chunker without notes there is only the first, also for such a file.
func PartsOf(o *chunker.Object) (note fs.Object, parts []fs.Object) {
	value := reflect.ValueOf(o).Elem()
	note = *(*fs.Object)(value.FieldByName("main").Addr().UnsafePointer())
	return note, slices.Clone(*(*[]fs.Object)(value.FieldByName("chunks").Addr().UnsafePointer()))
}

func unwrap(o fs.Object) fs.Object {
	if wrapped, ok := o.(fs.ObjectUnWrapper); ok {
		return wrapped.UnWrap()
	}
	return o
}

// partsOf returns the folders of a union or a combine, and nothing for every other backend. rclone keeps them in private fields.
func partsOf(top fs.Fs) (parts []fs.Fs) {
	switch f := top.(type) {
	case *union.Fs:
		for _, part := range upstreamsOf(f) {
			parts = append(parts, part.Fs)
		}
	case *combine.Fs:
		all := reflect.ValueOf(f).Elem().FieldByName("upstreams")
		for _, name := range all.MapKeys() {
			parts = append(parts, partOf(f, name.String()))
		}
	}
	return parts
}

func upstreamsOf(f *union.Fs) []*upstream.Fs {
	return *(*[]*upstream.Fs)(reflect.ValueOf(f).Elem().FieldByName("upstreams").Addr().UnsafePointer())
}

// partOf returns the backend of one folder of a combine, or nil.
func partOf(f *combine.Fs, name string) fs.Fs {
	parts := reflect.ValueOf(f).Elem().FieldByName("upstreams")
	for _, key := range parts.MapKeys() {
		if key.String() == name {
			return *(*fs.Fs)(parts.MapIndex(key).Elem().FieldByName("f").Addr().UnsafePointer())
		}
	}
	return nil
}
