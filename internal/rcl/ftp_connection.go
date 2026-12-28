package rcl

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"path"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "unsafe" // for go:linkname

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	ftplib "github.com/jlaffaye/ftp"
	"github.com/rclone/rclone/backend/ftp"
	"github.com/rclone/rclone/fs"
)

// FTPConnection is a connection to an FTP server that one caller has for itself. rclone has opened it, so
// it has the encryption, the proxy and the sign-in of the backend. The caller can send commands for which
// rclone and its library have no function, and sees every answer.
type FTPConnection struct {
	ctx  context.Context
	conn *ftplib.ServerConn
	end  func()
	lost error // the first error after which the next answer can be that to an older command
}

// FTPAnswer is the answer of a server to one command.
type FTPAnswer struct {
	Code int
	Text string
}

// IsDone reports whether the server has done what the command says.
func (a FTPAnswer) IsDone() bool { return a.Code/100 == 2 }

// CodeOr is the code of a refusal. The answers that begin with a 4 say that the same command can work later:
// a server is busy, or it has no port left for a list. All others are lasting.
func (a FTPAnswer) CodeOr(lasting wire.Code) wire.Code {
	if a.Code/100 == 4 {
		return wire.CodeRemoteUnreachable
	}
	return lasting
}

func (a FTPAnswer) String() string { return fmt.Sprintf("%d %s", a.Code, a.Text) }

// FTPRefused is the error of List if the server has refused to send one.
type FTPRefused struct{ FTPAnswer }

func (r *FTPRefused) Error() string { return r.String() }

// The ways to ask an FTP server for the list of a folder. Only FTPFacts is made for programs, and can have
// a path: in one after the other, some servers take a part for an option or a pattern.
const (
	FTPFacts = "MLSD"
	FTPAll   = "LIST -a" // with the names that start with a dot
)

// TakeFTP takes a connection away from rclone. The caller has to call Close. remote is any path of the
// backend: if there is no connection, a question about it makes rclone open one. If the number of
// connections is limited, others can have to wait until this one is closed. The error is
// errors.ErrUnsupported if the backend is not an FTP server.
func (b *Backend) TakeFTP(ctx context.Context, remote string) (*FTPConnection, error) {
	f, ok := b.Fs.(*ftp.Fs)
	if !ok {
		return nil, errors.ErrUnsupported
	}
	var lost error
	for asked := 0; ; {
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		conn, end, err := takeFromPool(ctx, f)
		if err != nil {
			return nil, err
		}
		if conn != nil {
			c := &FTPConnection{ctx: ctx, conn: conn, end: end}
			if _, lost = c.Send("NOOP"); lost == nil {
				return c, nil
			}
			c.Close() // the server had closed it, perhaps with all the others that are in the pool
			continue
		}
		if asked++; asked > 10 {
			break
		}
		if _, err := f.NewObject(ctx, remote); err != nil && !errors.Is(err, fs.ErrorObjectNotFound) {
			return nil, err
		}
		progress(ctx) // the server has just answered
	}
	if lost != nil {
		return nil, lost
	}
	return nil, wire.Errorf(wire.CodeRemoteUnreachable, "all connections to the server are in use")
}

// takeFromPool returns one of the connections that rclone keeps open, or nil. end has to be called when it
// is closed.
func takeFromPool(ctx context.Context, f *ftp.Fs) (conn *ftplib.ServerConn, end func(), err error) {
	value := reflect.ValueOf(f).Elem()
	end = func() {}
	if value.FieldByName("opt").FieldByName("Concurrency").Int() > 0 {
		// rclone would wait here without looking at ctx.
		tokens := *(*chan struct{})(value.FieldByName("tokens").Elem().FieldByName("tokens").Addr().UnsafePointer())
		select {
		case <-tokens:
			end = func() { tokens <- struct{}{} }
		case <-ctx.Done():
			return nil, nil, context.Cause(ctx)
		}
	}
	mu := (*sync.Mutex)(value.FieldByName("poolMu").Addr().UnsafePointer())
	mu.Lock()
	defer mu.Unlock()
	pool := (*[]*ftplib.ServerConn)(value.FieldByName("pool").Addr().UnsafePointer())
	last := len(*pool) - 1
	if last < 0 {
		end()
		return nil, nil, nil
	}
	conn, *pool = (*pool)[last], (*pool)[:last]
	return conn, end, nil
}

// Close ends the connection. It does not go back to rclone, whose paths begin at the folder of the sign-in:
// the current folder can be another one by now.
func (c *FTPConnection) Close() {
	_ = c.conn.Quit()
	c.end()
}

// Send sends commands, all at once, and returns an answer for each. The server carries them out one after the
// other, also if one of them was refused. If ctx has ended, nothing is sent. Otherwise Send waits for all
// the answers, whatever happens to ctx, so that afterwards the server is not at work any more. A server that
// says nothing at all lets it wait for minutes, until rclone gives up the connection.
func (c *FTPConnection) Send(commands ...string) ([]FTPAnswer, error) {
	if c.ctx.Err() != nil {
		return nil, context.Cause(c.ctx)
	}
	if c.lost != nil {
		return nil, c.lost
	}
	for _, command := range commands {
		if !CanSendFTP(command) {
			return nil, wire.Errorf(wire.CodeRemoteError, "a name has a character that cannot be sent to an FTP server")
		}
	}
	control := c.control()
	if _, err := control.W.WriteString(strings.Join(commands, "\r\n") + "\r\n"); err != nil {
		return nil, c.loses(err)
	}
	if err := control.W.Flush(); err != nil {
		return nil, c.loses(err)
	}
	answers := make([]FTPAnswer, 0, len(commands))
	for range commands {
		code, text, err := control.ReadResponse(0)
		if err != nil && !errors.As(err, new(*textproto.Error)) {
			return nil, c.loses(err)
		}
		if code == closing {
			return nil, c.loses(&textproto.Error{Code: code, Msg: text})
		}
		progress(c.ctx)
		answers = append(answers, FTPAnswer{code, text})
	}
	return answers, nil
}

// IsLost reports whether nothing can be sent any more. An answer that begins with a 4 is no reason for that.
func (c *FTPConnection) IsLost() bool { return c.lost != nil }

// loses ends the use of the connection.
func (c *FTPConnection) loses(err error) error {
	c.lost = whyLost(err)
	return c.lost
}

// CanSendFTP reports whether a name can be a part of a command. A line break would begin another command, and
// the byte 0xff, which is a letter in some old character sets, one of Telnet.
func CanSendFTP(name string) bool {
	return !strings.ContainsAny(name, "\r\n\x00") && strings.IndexByte(name, 0xff) < 0
}

// closing is the code with which a server says that it ends the connection.
const closing = 421

// whyLost gives the end of a connection the code of one. Other errors stay as they are.
func whyLost(err error) error {
	var said *textproto.Error
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &said) && said.Code == closing {
		return wire.Errorf(wire.CodeRemoteUnreachable, "the server has closed the connection: %w", err)
	}
	return err
}

// HasFacts reports whether the server knows FTPFacts, and whether the user has switched it off with the option
// disable_mlsd.
func (c *FTPConnection) HasFacts() (has, isOff bool) {
	features := reflect.ValueOf(c.conn).Elem().FieldByName("features")
	isKnown := features.MapIndex(reflect.ValueOf("MLST")).IsValid()
	return *c.hasMLSD(), isKnown && !*c.hasMLSD()
}

// HasTimes reports whether the server has a command for the time of a file, MDTM.
func (c *FTPConnection) HasTimes() bool { return c.conn.IsGetTimeSupported() }

// Time reads the answer to MDTM. It is nil if there is no time in it.
func (a FTPAnswer) Time() *time.Time {
	at, err := time.Parse("20060102150405", strings.TrimSpace(a.Text))
	if !a.IsDone() || err != nil {
		return nil
	}
	return &at
}

// List returns the list of a folder line by line, as the server has written it. The library leaves out the
// lines that it does not understand, and does not tell everything about the others. An empty path means the
// current folder. If the server refuses, the error is a *FTPRefused.
func (c *FTPConnection) List(way, path string) ([]string, error) {
	if c.ctx.Err() != nil {
		return nil, context.Cause(c.ctx)
	}
	if c.lost != nil {
		return nil, c.lost
	}
	// The library copies everything to the first of these, and the other two choose the command.
	options := reflect.ValueOf(c.conn).Elem().FieldByName("options").Elem()
	output := (*io.Writer)(options.FieldByName("debugOutput").Addr().UnsafePointer())
	withDots, hasMLSD := (*bool)(options.FieldByName("forceListHidden").Addr().UnsafePointer()), c.hasMLSD()
	oldOutput, oldDots, oldMLSD := *output, *withDots, *hasMLSD
	defer func() { *output, *withDots, *hasMLSD = oldOutput, oldDots, oldMLSD }()
	raw := &received{ctx: c.ctx}
	*output, *withDots, *hasMLSD = raw, way == FTPAll, way == FTPFacts

	_, err := c.conn.List(path)
	if said := (*textproto.Error)(nil); errors.As(err, &said) && said.Code != closing {
		return nil, &FTPRefused{FTPAnswer{said.Code, said.Msg}}
	}
	if err != nil {
		return nil, c.loses(err)
	}
	progress(c.ctx)
	return strings.FieldsFunc(raw.String(), func(r rune) bool { return r == '\r' || r == '\n' }), nil
}

// received keeps what a server sends. Every part of it is progress.
type received struct {
	bytes.Buffer
	ctx context.Context
}

func (r *received) Write(part []byte) (int, error) {
	progress(r.ctx)
	if int64(r.Len()+len(part)) > maxList {
		return 0, errEndless
	}
	return r.Buffer.Write(part)
}

// control returns the connection for the commands.
func (c *FTPConnection) control() *textproto.Conn {
	return (*textproto.Conn)(reflect.ValueOf(c.conn).Elem().FieldByName("conn").UnsafePointer())
}

func (c *FTPConnection) hasMLSD() *bool {
	return (*bool)(reflect.ValueOf(c.conn).Elem().FieldByName("mlstSupported").Addr().UnsafePointer())
}

// FTPPath returns a path of an FTP backend as rclone sends it.
func (b *Backend) FTPPath(remote string) string {
	return encodingOf(reflect.ValueOf(b.Fs)).FromStandardPath(path.Join(b.Fs.Root(), remote))
}

// FromFTPPath returns a path from a list of the server as rclone shows it.
func (b *Backend) FromFTPPath(path string) string {
	return encodingOf(reflect.ValueOf(b.Fs)).ToStandardPath(path)
}

// TimeOnFTP asks an FTP server for the time of one file. Some, such as vsftpd, have a command for that and leave the time
// out of their lists, or are not exact there, and then neither List nor Look has it. It is nil if the server does not say
// it, and for all other backends.
func (b *Backend) TimeOnFTP(ctx context.Context, name string) (*time.Time, error) {
	f, ok := b.Fs.(*ftp.Fs)
	if !ok || !f.Features().SlowModTime {
		return nil, nil
	}
	name, err := b.Path(name)
	if err != nil {
		return nil, err
	}
	conn, err := getFTPConnection(f, ctx)
	if err != nil {
		return nil, err
	}
	giveBack := lendFTP(ctx, f, conn)
	at, err := timeOnFTP(conn, b.FTPPath(name))
	giveBack(err)
	return at, err
}

func timeOnFTP(conn *ftplib.ServerConn, path string) (*time.Time, error) {
	if !conn.IsGetTimeSupported() { // the server has started again since rclone has asked what it can do
		return nil, nil
	}
	at, err := conn.GetTime(path)
	var refused *textproto.Error
	switch {
	case errors.As(err, &refused) && refused.Code >= 500, errors.As(err, new(*time.ParseError)):
		return nil, nil
	case err != nil:
		return nil, err
	}
	at = at.UTC()
	return &at, nil
}

// hasExactTimes reports whether an FTP server describes one file alone, and the same in its lists.
func hasExactTimes(f *ftp.Fs) bool { return reflect.ValueOf(f).Elem().FieldByName("fLstTime").Bool() }

// HasRoughTimes reports whether the times of files come from an FTP server that has only lists for people. After half a year, the hour is
// missing in these.
func (b *Backend) HasRoughTimes() bool {
	return b.Any(func(f fs.Fs) bool {
		server, ok := f.(*ftp.Fs)
		return ok && !f.Features().SlowModTime && !hasExactTimes(server)
	})
}

// KindOnFTP returns what has a name on an FTP server, or "" if it shows nothing with this name. rclone takes a link for a file
// or for what it leads to. Here it is a link if the list of its folder says so, as those of vsftpd and ProFTPD do.
func (b *Backend) KindOnFTP(ctx context.Context, name string) (wire.EntryKind, error) {
	f, ok := b.Fs.(*ftp.Fs)
	if !ok {
		return "", errors.ErrUnsupported
	}
	name, err := b.Path(name)
	if err != nil {
		return "", err
	}
	conn, err := getFTPConnection(f, ctx)
	if err != nil {
		return "", err
	}
	giveBack := lendFTP(ctx, f, conn)
	kind, err := (&FTPConnection{ctx: ctx, conn: conn}).kindOf(b.FTPPath(name))
	giveBack(err)
	if err != nil || kind != "" {
		return kind, err
	}
	// The server has no facts, or says no. rclone knows how each of them says that there is nothing.
	entry, err := findOnFTP(f, ctx, path.Join(f.Root(), name))
	if err != nil && !errors.Is(err, fs.ErrorObjectNotFound) { // which it says if the folder is missing
		return "", err
	}
	progress(ctx)
	switch {
	case entry == nil:
		return "", nil
	case entry.Type == ftplib.EntryTypeFolder:
		return wire.Folder, nil
	case entry.Type == ftplib.EntryTypeLink:
		return wire.Link, nil
	}
	return wire.File, nil
}

// SureKindOnFTP is KindOnFTP without any list, so it does not take longer in a large folder. It returns "" if the server does not say
// enough about a single name, and for all other backends.
func (b *Backend) SureKindOnFTP(ctx context.Context, name string) (wire.EntryKind, error) {
	f, ok := b.Fs.(*ftp.Fs)
	if !ok {
		return "", nil
	}
	name, err := b.Path(name)
	if err != nil {
		return "", err
	}
	conn, err := getFTPConnection(f, ctx)
	if err != nil {
		return "", err
	}
	giveBack := lendFTP(ctx, f, conn)
	kind, isSure, err := (&FTPConnection{ctx: ctx, conn: conn}).factsOf(b.FTPPath(name))
	giveBack(err)
	if err != nil || !isSure {
		return "", err
	}
	progress(ctx)
	return kind, nil
}

// kindOf asks for the facts about a path, without the list of its folder if they are enough. It returns "" if the server has none.
func (c *FTPConnection) kindOf(path string) (wire.EntryKind, error) {
	kind, isSure, err := c.factsOf(path)
	if err != nil || kind == "" || isSure {
		return kind, err
	}
	i := strings.LastIndex(path, "/")
	folder := path[:max(i, 0)]
	if i == 0 {
		folder = "/"
	}
	lines, err := c.List(FTPFacts, folder)
	if err != nil {
		return "", err // so nobody can say whether it is a link
	}
	for _, line := range lines {
		if facts, name := CutFTPFacts(line); name == path[i+1:] && IsFTPLink(facts) {
			kind = wire.Link
		}
	}
	return kind, nil
}

// factsOf asks for the facts about a path. The kind is "" if the server has none, and a file that can also be a link is not sure.
func (c *FTPConnection) factsOf(path string) (kind wire.EntryKind, isSure bool, err error) {
	if hasFacts, _ := c.HasFacts(); !hasFacts {
		return "", false, nil
	}
	answers, err := c.Send("MLST " + path)
	if err != nil || !answers[0].IsDone() {
		return "", false, err
	}
	for line := range strings.Lines(answers[0].Text) {
		facts, _ := CutFTPFacts(strings.TrimSpace(line))
		switch is := strings.ToLower(facts["type"]); {
		case is == "":
			continue
		case is == "dir", is == "cdir", is == "pdir":
			return wire.Folder, true, nil
		case IsFTPLink(facts):
			return wire.Link, true, nil
		}
		// ProFTPD says "file" here for a link too, and only the list says "link". But the mode is that of the link, and
		// every system lets its owner start one.
		if mode, err := strconv.ParseUint(facts["unix.mode"], 8, 32); err == nil && mode&0o100 == 0 {
			return wire.File, true, nil
		}
		kind = wire.File
	}
	return kind, false, nil
}

// IsFTPLink reports whether the facts are those of a link. There are two ways to write that.
func IsFTPLink(facts map[string]string) bool {
	kind := strings.ToLower(facts["type"])
	return strings.HasPrefix(kind, "os.unix=slink") || strings.HasPrefix(kind, "os.unix=symlink")
}

// CutFTPFacts reads a line of a list for programs, such as "type=file;size=5; name". There are no facts if it
// is none.
func CutFTPFacts(line string) (facts map[string]string, name string) {
	before, name, _ := strings.Cut(line, "; ")
	facts = map[string]string{}
	for fact := range strings.SplitSeq(strings.TrimSuffix(before, ";"), ";") {
		key, value, isFact := strings.Cut(fact, "=")
		if !isFact || strings.Contains(key, " ") {
			return nil, ""
		}
		facts[strings.ToLower(key)] = value
	}
	return facts, name
}

// lendFTP is lend for a connection to an FTP server.
func lendFTP(ctx context.Context, f *ftp.Fs, conn *ftplib.ServerConn) (giveBack func(err error)) {
	value := reflect.ValueOf(conn).Elem()
	control := *(*net.Conn)(value.FieldByName("netConn").Addr().UnsafePointer())
	dial := (*func(network, address string) (net.Conn, error))(value.FieldByName("options").Elem().FieldByName("dialFunc").Addr().UnsafePointer())
	original := *dial
	var mu sync.Mutex
	var content net.Conn
	isBack, isCut := false, false
	// A list or a file comes over a second connection, which would stay open when the first one is cut.
	*dial = func(network, address string) (net.Conn, error) {
		opened, err := original(network, address)
		mu.Lock()
		defer mu.Unlock()
		if content = opened; isCut && opened != nil {
			_ = opened.Close()
		}
		return opened, err
	}
	cut := func() {
		mu.Lock()
		defer mu.Unlock()
		if isBack {
			return
		}
		isCut = true
		_ = control.Close()
		if content != nil {
			_ = content.Close()
		}
	}
	unhook := context.AfterFunc(ctx, func() { time.AfterFunc(endsWithin, cut) })
	return func(err error) {
		if errors.As(err, new(*textproto.Error)) {
			// rclone would ask this as well, but when nobody can cut the connection any more.
			late := time.AfterFunc(endsWithin, cut)
			if err = conn.NoOp(); err != nil {
				err = net.ErrClosed // without a code, for which rclone would ask once more
			}
			late.Stop()
		}
		unhook()
		mu.Lock()
		isBack = true
		if isCut && err == nil {
			err = net.ErrClosed // or rclone would keep it
		}
		mu.Unlock()
		*dial = original
		putFTPConnection(f, &conn, err)
	}
}

// These methods of rclone take a connection out of its pool and give it back, and find a name, as in backend/ftp/ftp.go.
//
//go:linkname getFTPConnection github.com/rclone/rclone/backend/ftp.(*Fs).getFtpConnection
func getFTPConnection(f *ftp.Fs, ctx context.Context) (*ftplib.ServerConn, error)

//go:linkname putFTPConnection github.com/rclone/rclone/backend/ftp.(*Fs).putFtpConnection
func putFTPConnection(f *ftp.Fs, c **ftplib.ServerConn, err error)

//go:linkname findOnFTP github.com/rclone/rclone/backend/ftp.(*Fs).findItem
func findOnFTP(f *ftp.Fs, ctx context.Context, path string) (*ftplib.Entry, error)
