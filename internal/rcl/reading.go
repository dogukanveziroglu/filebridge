package rcl

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/textproto"
	"path"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	ftplib "github.com/jlaffaye/ftp"
	"github.com/rclone/rclone/backend/ftp"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/backend/union/upstream"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/fspath"
	"github.com/rclone/rclone/lib/readers"
	"github.com/rclone/rclone/lib/rest"
)

// EntryOf describes an object that the backend has just found or opened. Unlike a listing, it also has the time of a file
// whose backend needs a question of its own for that, because the object has asked it already. And it has the beginning of 1970, also for a time
// that says nothing, which lists take for "unknown": if the file has had another time before, this one says that it is another file.
func (b *Backend) EntryOf(ctx context.Context, o fs.Object, path string) wire.Entry {
	start := time.Now()
	entry := newEntry(ctx, b.Fs, o, path[strings.LastIndex(path, "/")+1:], start)
	if entry.MTime == nil && b.Fs.Features().SlowModTime {
		entry.MTime = modTime(ctx, b.Fs, o, start)
	}
	if entry.MTime == nil {
		if t := o.ModTime(ctx); !t.IsZero() && !SaysTime(t) {
			entry.MTime = new(time.Unix(0, 0).UTC())
		}
	}
	return entry
}

// rightPart refuses the answer of a web server if it is another part of a file than somebody has asked for. rclone looks at that only
// for webdav and onedrive. A server may also send the whole file at any time, for example because two servers have one address. Only
// for a part from the start that is no error: whoever reads it sees whether it ends where it should.
//
// A length alone cannot say where a part begins. If the status and Content-Range disagree, read from the start instead.
type rightPart struct{ next http.RoundTripper }

func (p rightPart) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := p.next.RoundTrip(req)
	asked := req.Header.Get("Range")
	if err != nil || asked == "" {
		return resp, err
	}
	isPart := resp.StatusCode == http.StatusPartialContent
	saysWhich := resp.Header.Get("Content-Range") != ""
	switch {
	case !isPart && resp.StatusCode != http.StatusOK:
		return resp, nil
	case isPart != saysWhich:
		err = fs.ErrorRangeIgnored
	case !isPart && strings.HasPrefix(asked, "bytes=0-"):
		return resp, nil
	default:
		err = rest.CheckContentRange(resp, []fs.OpenOption{&fs.HTTPOption{Key: "Range", Value: asked}}, -1)
	}
	if err == nil {
		return resp, nil
	}
	_ = resp.Body.Close()
	if errors.Is(err, fs.ErrorRangeIgnored) {
		return nil, final{err}
	}
	return nil, final{wire.Errorf(wire.CodeRemoteError, "the server has sent another part of the file than the one that it was asked for: %w", err)}
}

// IsSingle reports whether the number of connections is limited, of the backend or of one that it is built on. Then whoever reads a file
// may do nothing else meanwhile: a second connection can be missing for as long as a transfer needs it, and rclone waits for one without
// an end.
func (b *Backend) IsSingle() bool { return b.Any(isLimited) }

// FTPFile is a file on an FTP server that describes one file alone, or that has commands for its size and its time, as vsftpd. For the
// second kind, rclone reads the list of the whole folder before it opens a file. Here everything about the file goes over one
// connection, which belongs to the caller until Done, and which is cut like that of an SFTPFile. So only one thing can be done at a time.
type FTPFile struct {
	ctx      context.Context // of the call, for the limits
	conn     *ftplib.ServerConn
	giveBack func(err error)
	path     string // as listings write it
	remote   string // as the server knows it
	hasFacts bool
	content  *ftplib.Response
}

// OpenOnFTP returns a file, and what the server says about it. For all other backends and servers, and if the server does not say how
// large the file is, the error is errors.ErrUnsupported.
func (b *Backend) OpenOnFTP(ctx context.Context, path string) (*FTPFile, wire.Entry, error) {
	f, ok := b.Fs.(*ftp.Fs)
	if !ok || !f.Features().SlowModTime && !hasExactTimes(f) {
		return nil, wire.Entry{}, errors.ErrUnsupported
	}
	path, err := b.Path(path)
	if err != nil {
		return nil, wire.Entry{}, err
	}
	conn, err := getFTPConnection(f, ctx)
	if err != nil {
		return nil, wire.Entry{}, err
	}
	file := &FTPFile{ctx: ctx, conn: conn, giveBack: lendFTP(ctx, f, conn), path: path, remote: b.FTPPath(path), hasFacts: hasExactTimes(f)}
	entry, err := file.Describe()
	switch {
	case errors.Is(err, errors.ErrUnsupported):
		file.giveBack(nil)
		return nil, wire.Entry{}, err
	case err != nil:
		file.giveBack(err)
		if isAnswerOfFTP(err) {
			err = errors.ErrUnsupported
		}
		return nil, wire.Entry{}, err
	}
	return file, entry, nil
}

// Describe asks the server for the size and the time of the file. The error is errors.ErrUnsupported if it is something else than a file.
//
// These two commands go to what a link leads to, as the one for the content does. The facts about a name are those of the link itself, and
// Pure-FTPd can also mix them: the size of the file, and the time of the link. So they are only for a server without one of the commands.
func (f *FTPFile) Describe() (wire.Entry, error) {
	entry := withRawPath(wire.Entry{Name: f.path[strings.LastIndex(f.path, "/")+1:], Path: f.path, Kind: wire.File})
	size, err := f.conn.FileSize(f.remote)
	hasSize := err == nil
	if hasSize {
		entry.Size = &size
		entry.MTime, err = timeOnFTP(f.conn, f.remote)
	}
	if !f.hasFacts {
		if entry.MTime != nil {
			listed := entry.MTime.Truncate(time.Minute)
			entry.Listed = &listed
		}
		return entry, err
	} else if err == nil && entry.MTime != nil || err != nil && !isAnswerOfFTP(err) {
		return entry, err
	}
	is, err := f.conn.GetEntry(f.remote)
	switch {
	case err != nil:
		return wire.Entry{}, err
	case is.Type != ftplib.EntryTypeFile:
		return wire.Entry{}, errors.ErrUnsupported
	case hasSize && size != int64(is.Size):
		return entry, nil // a link
	}
	size = int64(is.Size)
	if entry.Size = &size; !is.Time.IsZero() {
		at := is.Time.UTC()
		entry.MTime = &at
	}
	return entry, nil
}

// isAnswerOfFTP reports whether an error is an answer without what a command has asked for, and not the end of the connection.
func isAnswerOfFTP(err error) bool {
	return !hasEnded(err) && (errors.As(err, new(*textproto.Error)) || errors.As(err, new(*strconv.NumError)))
}

// Open begins to read the file at a position. The caller has to close it before anything else.
func (f *FTPFile) Open(from int64) (io.ReadCloser, error) {
	content, err := f.conn.RetrFrom(f.remote, uint64(from))
	if err != nil {
		return nil, err
	}
	f.content = content
	return Comes(f.ctx, ftpContent{f}), nil
}

type ftpContent struct{ *FTPFile }

func (c ftpContent) Read(p []byte) (int, error) { return c.content.Read(p) }

// Close waits for the answer of the server that it sends nothing more. If that was before the end of the file, the answer is a refusal.
func (c ftpContent) Close() error {
	err := c.content.Close()
	var said *textproto.Error
	if !errors.As(err, &said) {
		return err
	}
	// The next answer can be a second one about the content, and then the one to this command is still to come.
	if err = c.conn.NoOp(); errors.As(err, &said) && isAboutContent(said.Code) {
		_, _, err = (&FTPConnection{conn: c.conn}).control().ReadResponse(ftplib.StatusCommandOK)
	}
	if errors.As(err, &said) && said.Code != closing {
		// Nobody knows to which command this belongs. After an error with a code, rclone would keep the connection if one more answer comes.
		return wire.Errorf(wire.CodeRemoteError, "the server has given an answer that does not fit after a part of a file: %v", said)
	}
	return err
}

// isAboutContent reports whether a server says something with a code only about what it sends or gets over a second connection.
func isAboutContent(code int) bool {
	return slices.Contains([]int{225, 226, 425, 426, 451}, code) || code/10 == 55
}

// Done gives the connection back. err is what has ended the reading, or nil.
func (f *FTPFile) Done(err error) { f.giveBack(err) }

// Below puts other objects in the place of those from which a lens reads a file, which can be behind several lenses. If the file is none
// of a lens, it changes nothing.
func Below(o fs.Object, other func(o fs.Object) fs.Object) (isLens bool) {
	return below(o, other, false)
}

// below is Below. With isCopy, o is a copy of a file that has to stay as it is, so nothing changes that both have in common.
func below(o fs.Object, other func(o fs.Object) fs.Object, isCopy bool) (isLens bool) {
	value := reflect.ValueOf(o)
	if _, isPaced := o.(*pacedObject); isPaced || value.Kind() != reflect.Pointer || value.Elem().Kind() != reflect.Struct {
		return false
	}
	replaced := func(o fs.Object) fs.Object {
		if o == nil {
			return o
		}
		is := o
		if isCopy {
			is = copyOf(o)
		}
		if below(is, other, isCopy) {
			return is
		}
		return other(o)
	}
	for i := range value.Elem().NumField() {
		field := value.Elem().Field(i)
		at := field.Addr().UnsafePointer()
		switch {
		case field.Type() == reflect.TypeFor[fs.Object]():
			object := (*fs.Object)(at)
			*object, isLens = replaced(*object), true
		case field.Type() == reflect.TypeFor[[]fs.Object]():
			objects := (*[]fs.Object)(at)
			if isCopy {
				*objects = slices.Clone(*objects)
			}
			for i, object := range *objects {
				(*objects)[i] = replaced(object)
			}
			isLens = true
		case field.Type() == reflect.TypeFor[*upstream.Object]():
			object := (**upstream.Object)(at)
			if isCopy && *object != nil {
				*object = new(**object)
			}
			isLens = below(*object, other, isCopy) || isLens
		}
	}
	return isLens
}

// OpenAlone is Open of an object for whoever reads slowly. For a file on an SFTP or FTP server, the connection belongs to the reader until
// Close, and is cut soon after the end of ctx, see lend.
func OpenAlone(ctx context.Context, o fs.Object, options ...fs.OpenOption) (io.ReadCloser, error) {
	from, limit := int64(0), int64(-1)
	for _, option := range options {
		switch option := option.(type) {
		case *fs.SeekOption:
			from = option.Offset
		case *fs.RangeOption:
			from, limit = option.Decode(o.Size())
		}
	}
	var in io.ReadCloser
	var err error
	switch is := o.(type) {
	case *sftp.Object:
		in, err = openSFTPObject(ctx, is, from, limit)
	case *ftp.Object:
		in, err = openFTPObject(ctx, is, from)
	default:
		if isLens(o) { // what it reads from is another one, see underLens in internal/rcl/transfer, and counts by itself
			return o.Open(ctx, options...)
		}
		return Paced(o).Open(ctx, options...)
	}
	if err != nil {
		return nil, fmt.Errorf("open: %w", err)
	}
	return readers.NewLimitedReadCloser(in, limit), nil
}

// alone is a reader with a connection of its own.
type alone struct {
	io.Reader
	close func() error
}

func (a alone) Close() error { return a.close() }

// openSFTPObject opens a file from a position on, to read so many bytes of it, or all if limit is negative.
func openSFTPObject(ctx context.Context, o *sftp.Object, from, limit int64) (io.ReadCloser, error) {
	file, err := openOnSFTP(ctx, o.Fs().(*sftp.Fs), o.Remote())
	if err != nil {
		return nil, err
	}
	if limit >= 0 && from+limit < o.Size() {
		// WriteTo would also ask for what comes after that, and Close wait until it is here: up to 16 MiB with the option chunk_size.
		part := bufio.NewReaderSize(io.NewSectionReader(file, from, limit), int(min(limit, 256<<10)))
		return alone{part, sync.OnceValue(func() error {
			err := file.Close()
			file.giveBack(err)
			return err
		})}, nil
	}
	file.size = o.Size()
	if _, err := file.Seek(from, io.SeekStart); err != nil {
		file.Done(err)
		return nil, err
	}
	// As rclone does it: only WriteTo asks for many parts at once.
	out, in := io.Pipe()
	hasEnded := make(chan struct{})
	go func() {
		_, err := file.WriteTo(in)
		_ = in.CloseWithError(err)
		close(hasEnded)
	}()
	return alone{out, sync.OnceValue(func() error {
		_ = out.Close()
		err := file.Close()
		<-hasEnded
		file.giveBack(err)
		return err
	})}, nil
}

func openFTPObject(ctx context.Context, o *ftp.Object, from int64) (io.ReadCloser, error) {
	f := o.Fs().(*ftp.Fs)
	conn, err := getFTPConnection(f, ctx)
	if err != nil {
		return nil, err
	}
	file := &FTPFile{ctx: ctx, conn: conn, giveBack: lendFTP(ctx, f, conn), remote: encodingOf(reflect.ValueOf(f)).FromStandardPath(path.Join(f.Root(), o.Remote()))}
	in, err := file.Open(from)
	if err != nil {
		file.Done(err)
		return nil, pasvError(f, err)
	}
	return alone{in, sync.OnceValue(func() error {
		err := in.Close()
		file.Done(err)
		return err
	})}, nil
}

// BuiltOn returns a connection as it is stored, and the places at other connections that have the files of a place in it. There
// are none if the connection has the files itself. It asks nobody.
//
// isWhole says that the path is one of the connection as rclone knows it, and does not begin at the root that the user has chosen.
// So it is with those that this function returns.
func (r *Runtime) BuiltOn(at wire.Location, isWhole bool) (c store.Connection, places []wire.Location, err error) {
	if at.Connection == wire.LocalID {
		return store.Connection{ID: wire.LocalID, Type: "local"}, nil, nil
	}
	if c, err = r.store.Connection(at.Connection); err != nil {
		return c, nil, err
	}
	in := at.Path
	if !isWhole {
		in = path.Join(c.Root, in)
	}
	for _, ref := range c.BuildsOn {
		below, isIn := in, true
		if c.Type == "combine" && in != "" {
			below, isIn = strings.CutPrefix(in+"/", ref.Name+"/")
		}
		if isIn {
			base, _ := r.store.Connection(ref.Connection) // whoever asks for it next gets the error
			places = append(places, wire.Location{Connection: ref.Connection, Path: path.Join(base.Root, ref.Path, below)})
		}
	}
	if len(c.BuildsOn) > 0 {
		return c, places, nil
	}
	add := func(remote, below string) {
		parsed, parseErr := fspath.Parse(remote)
		if parseErr != nil {
			err = parseErr
			return
		}
		place := wire.Location{Connection: parsed.Name, Path: path.Join(parsed.Path, below)}
		if place.Connection == "" {
			place.Connection = wire.LocalID
		}
		places = append(places, place)
	}
	switch c.Type {
	case "alias", "archive", "cache", "chunker", "compress", "crypt", "hasher":
		add(c.Options["remote"], in)
	case "union":
		for _, upstream := range spaced(c.Options["upstreams"]) {
			for _, mode := range []string{":ro", ":nc", ":writeback"} {
				upstream = strings.TrimSuffix(upstream, mode)
			}
			add(upstream, in)
		}
	case "combine":
		var all []string
		for _, upstream := range spaced(c.Options["upstreams"]) {
			dir, remote, _ := strings.Cut(upstream, "=")
			if below, found := strings.CutPrefix(in+"/", dir+"/"); found {
				add(remote, strings.TrimSuffix(below, "/"))
				return c, places, err
			}
			all = append(all, remote)
		}
		for _, remote := range all { // the folder with all parts, or a name that a lens has changed
			add(remote, "")
		}
	}
	return c, places, err
}

// spaced splits an option with several values as rclone does.
func spaced(value string) []string {
	var list fs.SpaceSepList
	if list.Set(value) != nil {
		return nil
	}
	return list
}
