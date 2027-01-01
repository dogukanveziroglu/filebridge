package rcl

import (
	"context"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"

	"github.com/dogukanveziroglu/filebridge/internal/pace"

	"github.com/rclone/rclone/backend/smb"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/fserrors"
)

// This file makes content keep the limits for the speed, see docs/design/engine.md, "A limit for the speed". Every call on a backend has a
// flow in its context (Runtime.do). What it counts is content: a list, a sign-in, a look at a file and all other questions never wait.
//
// What comes is counted where it is read, below every lens, because a lens does not give what it reads: compress unpacks it. What is sent is
// counted in the body of each request, if a backend uses HTTP. Many collect a part of a file before they send it, 5 MiB for S3 and 96 for B2.
// Counted while they collect, it would go out as fast as the line can, with a pause before each part. Every other backend sends what it has
// just read, so there that counts.

// Pacer has the limits for everything that goes over a network. It has none until somebody sets them.
func (r *Runtime) Pacer() *pace.Pacer { return r.pacer }

// withFlow gives a call its flow. Its content waits as pace.With has said it.
func (r *Runtime) withFlow(ctx context.Context) context.Context {
	if pace.In(ctx) != nil {
		return ctx // a part of another call
	}
	who, _ := pace.WhoIn(ctx)
	return pace.WithFlow(ctx, r.pacer.Flow(who))
}

// takeTurn waits until n bytes may go. That is no silence of the server, so no time limit of the call counts it. Each turn is soon over, so a
// server that says nothing in between is still noticed.
func takeTurn(ctx context.Context, way pace.Way, n int) error {
	err := pace.In(ctx).Take(ctx, way, n, func() (done func()) { return Pause(ctx) })
	if err != nil {
		// The call has ended. rclone would take that for a broken connection, and ask for the file once more. Over FTP it does not even close the
		// connection for that (shouldRetry in backend/ftp/ftp.go), so each pause would take one from the server.
		return fserrors.NoLowLevelRetryError(err)
	}
	return nil
}

// paced is content that keeps the limits.
type paced struct {
	io.ReadCloser
	ctx context.Context
	way pace.Way
	// asks says that each Read is a request, see pace.Flow.Request.
	asks bool
}

// Read gives small parts, so that others come in between, and gives each one only when it has had its turn. So what a server sends waits in the
// connection, and that is what slows a server down.
//
// Only the limit for this way counts for how much that is. A limit for the other one must not make requests small: with 10 kB/s for what goes out,
// a file came from an SMB server in requests of 2,500 bytes.
func (p *paced) Read(b []byte) (int, error) {
	flow := pace.In(p.ctx)
	most := flow.Piece(p.way)
	if p.asks {
		most = flow.Request(p.way)
	}
	n, err := p.ReadCloser.Read(b[:min(len(b), most)])
	if n > 0 {
		if err := takeTurn(p.ctx, p.way, n); err != nil {
			return 0, err
		}
	}
	return n, err
}

// pieceIn is how much somebody should ask for at once, whichever way it goes: what is sent can also come from a server.
func pieceIn(ctx context.Context) int {
	flow := pace.In(ctx)
	return min(flow.Piece(pace.Up), flow.Piece(pace.Down))
}

// InPieces makes a backend send what is there. rclone puts something between the backend and the file that fills all of a buffer before it gives
// anything away, and that of a backend can have megabytes. With a limit, the server would hear nothing for minutes.
func InPieces(ctx context.Context, in io.Reader) io.Reader {
	return inPieces{in, func() int { return pieceIn(ctx) }}
}

// InRequests is InPieces for a backend that sends each part as a request of its own and waits for the answer. comes says that the content is from a
// server. Then the limit for what comes counts as well, or it would take long until a large part is there.
func InRequests(ctx context.Context, in io.Reader, comes bool) io.Reader {
	flow := pace.In(ctx)
	return inPieces{in, func() int {
		if comes {
			return min(flow.Request(pace.Up), flow.Request(pace.Down))
		}
		return flow.Request(pace.Up)
	}}
}

type inPieces struct {
	io.Reader
	most func() int
}

func (p inPieces) Read(b []byte) (int, error) { return p.Reader.Read(b[:min(len(b), p.most())]) }

// Comes makes content that a server sends keep the limits.
func Comes(ctx context.Context, in io.ReadCloser) io.ReadCloser {
	return &paced{ReadCloser: in, ctx: ctx, way: pace.Down}
}

// pacedObject is a file at a server whose content keeps the limits.
type pacedObject struct{ fs.Object }

func (o *pacedObject) Open(ctx context.Context, options ...fs.OpenOption) (io.ReadCloser, error) {
	in, err := o.Object.Open(ctx, options...)
	if err != nil {
		return nil, err
	}
	_, isSMB := o.Object.Fs().(*smb.Fs)
	return &paced{ReadCloser: in, ctx: ctx, way: pace.Down, asks: isSMB}, nil
}

func (o *pacedObject) UnWrap() fs.Object { return o.Object }

// MimeType implements fs.MimeTyper.
func (o *pacedObject) MimeType(ctx context.Context) string { return fs.MimeType(ctx, o.Object) }

// Metadata implements fs.Metadataer.
func (o *pacedObject) Metadata(ctx context.Context) (fs.Metadata, error) {
	return fs.GetMetadata(ctx, o.Object)
}

// Paced returns a file whose content keeps the limits. For a lens, that is a copy of the file which reads from another one. The file itself stays as
// it is, because somebody can still have to rename it, and a backend does that only for its own objects.
func Paced(o fs.Object) fs.Object {
	one := func(o fs.Object) fs.Object {
		if _, isPaced := o.(*pacedObject); isPaced || o.Fs().Features().IsLocal {
			return o
		}
		return &pacedObject{o}
	}
	if !isLens(o) {
		return one(o)
	}
	lens := copyOf(o)
	below(lens, one, true)
	return lens
}

// copyOf returns another object with the same content.
func copyOf(o fs.Object) fs.Object {
	is := reflect.ValueOf(o)
	if is.Kind() != reflect.Pointer || is.Elem().Kind() != reflect.Struct {
		return o
	}
	other := reflect.New(is.Type().Elem())
	other.Elem().Set(is.Elem())
	return other.Interface().(fs.Object)
}

func isLens(o fs.Object) bool { return Below(o, func(o fs.Object) fs.Object { return o }) }

// sending is how the backends of an opening send content.
type sending struct {
	// goesOut says that something of it is not on this computer.
	goesOut atomic.Bool
	bytes   atomic.Int64 // in the requests that pacedRequests has seen
	// isHidden says that the content of an upload is not in them, or that there are none.
	isHidden atomic.Bool
	// knowsContent says that the service gets nothing of a file whose content it has already, see takesHashes.
	knowsContent atomic.Bool
	// hidesCall says that its requests do not say for which upload they are, see withoutCall.
	hidesCall atomic.Bool
}

// Upload is what somebody has to know who sends a file, see Sending.
type Upload struct {
	ctx context.Context
	// Leaves is nil, or it makes what the backend reads from the file keep the limit.
	Leaves func(content io.ReadCloser) io.ReadCloser
	of     *sending // nil if nobody can say how much has gone
	before int64
}

// Sending prepares an upload. It has to use the context that this returns.
//
// isLast says that the content has to go as soon as its end was read. An object store that knows no condition for a name is asked for it right
// before that. If the last part of a file waited for its turn after that, somebody else could get the name meanwhile, and lose the file.
func (b *Backend) Sending(ctx context.Context, isLast bool) (context.Context, *Upload) {
	s := &b.opening.sending
	switch {
	case !s.goesOut.Load():
		return ctx, &Upload{}
	case isLast, s.isHidden.Load():
		return context.WithValue(ctx, countedKey{}, true), &Upload{Leaves: func(content io.ReadCloser) io.ReadCloser {
			return &paced{ReadCloser: content, ctx: ctx, way: pace.Up}
		}}
	case anyProvider([]*opening{b.opening}, func(provider string) bool { return provider == "compress" }): // which sends less than it gets
		return ctx, &Upload{}
	}
	u := &Upload{ctx: ctx, of: s, before: s.bytes.Load()}
	if who, _ := pace.WhoIn(ctx); s.hidesCall.Load() && who.Own != nil { // the requests keep only the limit for everything
		own := pace.WithFlow(ctx, who.Own.Flow(pace.Who{IsAwaited: who.IsAwaited}))
		u.Leaves = func(content io.ReadCloser) io.ReadCloser { return &paced{ReadCloser: content, ctx: own, way: pace.Up} }
	}
	return ctx, u
}

// Sent returns how much of so many bytes that a backend has read is on its way. The rest is still in its memory. With other uploads over the same
// connection at the same time, it can say too much.
func (u *Upload) Sent(read int64) int64 {
	if u.of == nil {
		return read
	}
	return min(read, u.of.bytes.Load()-u.before)
}

// Done is called when an upload of a size was good. If a backend sends content in another way than we know, that shows here. Then the time for it
// comes afterwards, and from the next file on it counts while it is read. Other uploads at the same time can only hide that for a while.
//
// A small file proves nothing: kDrive gets one with the type of the file, so a "package.json" looks like a question.
func (u *Upload) Done(size int64) error {
	missing := size - u.Sent(size)
	if size <= 0 || missing <= size/2 || u.of.knowsContent.Load() {
		return nil
	}
	if size > mostAsked {
		u.of.isHidden.Store(true)
	}
	return takeTurn(u.ctx, pace.Up, int(missing))
}

// countedKey marks the context of an upload that is counted already while it is read.
type countedKey struct{}

// pacedRequests makes the body of each request keep the limits.
type pacedRequests struct {
	next http.RoundTripper
	r    *Runtime
	sent *atomic.Int64
}

// mostAsked is how long a question can be. A service that takes content in a form of JSON gets larger ones.
const mostAsked = 64 << 10

// isQuestion reports whether a request has no content of a file. Whoever asks something never waits behind what others send.
func isQuestion(req *http.Request) bool {
	switch kind, _, _ := strings.Cut(req.Header.Get("Content-Type"), ";"); {
	case req.Method == http.MethodPut, req.ContentLength < 0, req.ContentLength > mostAsked:
		return false
	case req.Method != http.MethodPost && req.Method != http.MethodPatch:
		return true
	default:
		return strings.HasSuffix(kind, "json") || strings.HasSuffix(kind, "xml") || kind == "application/x-www-form-urlencoded"
	}
}

func (p *pacedRequests) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	if req.Body == nil || req.Body == http.NoBody || ctx.Value(countedKey{}) != nil || isQuestion(req) {
		return p.next.RoundTrip(req)
	}
	if pace.In(ctx) == nil { // see withoutCall
		ctx = p.r.withFlow(ctx)
	}
	with := req.WithContext(req.Context())
	with.Body = p.paces(ctx, req.Body, req.ContentLength)
	if again := req.GetBody; again != nil { // for a connection that was closed right before
		with.GetBody = func() (io.ReadCloser, error) {
			body, err := again()
			if err != nil {
				return nil, err
			}
			return p.paces(ctx, body, req.ContentLength), nil
		}
	}
	return p.next.RoundTrip(with)
}

// paces ends with the body: a server can answer before it has got all of it, and then nobody needs the rest.
func (p *pacedRequests) paces(ctx context.Context, body io.ReadCloser, length int64) io.ReadCloser {
	ctx, stop := context.WithCancel(ctx)
	return &pacedBody{ReadCloser: body, ctx: ctx, stop: stop, left: length, isKnown: length > 0, sent: p.sent}
}

// pacedBody is what a request sends. Unlike paced, it waits before it reads: the end of a new object is only read after a last look at its name (see
// source.last in internal/rcl/transfer), and then it has to go at once.
type pacedBody struct {
	io.ReadCloser
	ctx     context.Context
	stop    func()
	left    int64
	isKnown bool // left says how much is still to come
	sent    *atomic.Int64
}

func (b *pacedBody) Read(p []byte) (int, error) {
	p = p[:min(len(p), pieceIn(b.ctx))]
	turn := len(p)
	if b.isKnown {
		turn = int(min(int64(turn), max(b.left, 0)))
	}
	if turn > mostAtOnce { // without a limit a piece has no end, and a limit can come while somebody reads
		turn = mostAtOnce
		p = p[:turn]
	}
	if err := takeTurn(b.ctx, pace.Up, turn); err != nil {
		return 0, err
	}
	n, err := b.ReadCloser.Read(p)
	if n < turn {
		pace.In(b.ctx).GiveBack(pace.Up, turn-n)
	}
	b.left -= int64(n)
	b.sent.Add(int64(n))
	return n, err
}

const mostAtOnce = 256 << 10

func (b *pacedBody) Close() error {
	b.stop()
	return b.ReadCloser.Close()
}

// joiners are the backends that have their files at others. Each of those passes through the guard by itself.
var joiners = map[string]bool{"alias": true, "archive": true, "cache": true, "chunker": true, "combine": true, "compress": true, "crypt": true, "hasher": true, "union": true}

// takesHashes are the services among uploadClients that are asked with the hash of a file first, and get nothing of it if they have the content
// already. Nothing is hidden then. A copy of 4 GB would stand still for hours at its end otherwise, and what comes after it would go out as fast as the
// line can: Jottacloud gets nothing before the whole file was read.
var takesHashes = map[string]bool{"jottacloud": true, "mailru": true}

// withoutCall are the services among uploadClients whose library takes no context. What goes there keeps the limit of its transfer while the file is
// read, and that for everything in the requests.
var withoutCall = map[string]bool{"koofr": true}

// uploadClients are the HTTP clients with which a backend sends files, by the names of the fields that lead to them. Only these fields are read:
// much else in a backend is shared with other goroutines, such as its options, which lead to the store of all connections.
//
// This happens at the end of the opening, before anybody else has the backend. rclone sets these fields when it makes the backend, and what it
// starts in the background until then does not use them yet: NewRenew asks for something only while an upload runs or after 45 minutes, and a
// batcher only when it has a file. TestClientsOfANewBackend looks into the source of rclone for that.
//
// What a backend that is not here sends counts while it reads the file, and so it is if rclone uses other clients one day, see Upload.Done. These
// are not here:
//   - SFTP, FTP, SMB, HDFS and Storj, which do not use HTTP;
//   - http and doi, which only read;
//   - the object stores other than S3, see Sending;
//   - those that make a client for each upload: pikpak, shade;
//   - those whose library has the client, and nobody knows what it does with it: azurefiles, cloudinary, filen, filescom, iclouddrive,
//     imagekit, internxt, mega, protondrive.
var uploadClients = map[string][][]string{
	"box":           {{"srv", "c"}},
	"dosya":         {{"rest", "c"}},
	"drime":         {{"srv", "c"}},
	"drive":         {{"client"}, {"svc", "client"}, {"v2Svc", "client"}},
	"dropbox":       {{"srv", "Client"}},
	"fichier":       {{"rest", "c"}},
	"filefabric":    {{"srv", "c"}},
	"filelu":        {{"srv", "c"}, {"client"}},
	"gofile":        {{"srv", "c"}},
	"google photos": {{"srv", "c"}, {"unAuth", "c"}},
	"hidrive":       {{"srv", "c"}},
	"huaweidrive":   {{"srv", "c"}},
	"jottacloud":    {{"jfsSrv", "c"}, {"apiSrv", "c"}},
	"kdrive":        {{"srv", "c"}},
	"koofr":         {{"client", "HTTPClient", "Client"}},
	"linkbox":       {{"srv", "c"}},
	"mailru":        {{"srv", "c"}, {"cli"}},
	"netstorage":    {{"srv", "c"}},
	"onedrive":      {{"srv", "c"}, {"unAuth", "c"}},
	"opendrive":     {{"srv", "c"}},
	"pcloud":        {{"srv", "c"}},
	"pixeldrain":    {{"srv", "c"}},
	"premiumizeme":  {{"srv", "c"}},
	"putio":         {{"client", "client"}, {"httpClient"}, {"oAuthClient"}},
	"quatrix":       {{"srv", "c"}},
	"s3":            {{"srv"}},
	"seafile":       {{"srv", "c"}},
	"sharefile":     {{"srv", "c"}},
	"sia":           {{"srv", "c"}},
	"sugarsync":     {{"srv", "c"}},
	"ulozto":        {{"rest", "c"}, {"cdn", "c"}},
	"webdav":        {{"srv", "c"}},
	"yandex":        {{"srv", "c"}},
	"zoho":          {{"srv", "c"}, {"uploadsrv", "c"}},
}

// paceRequests puts pacedRequests below a backend that was just opened.
func (r *Runtime) paceRequests(o *opening, provider string, f fs.Fs) {
	if f == nil || joiners[provider] || f.Features().IsLocal {
		return
	}
	o.sending.goesOut.Store(true)
	if takesHashes[provider] {
		o.sending.knowsContent.Store(true)
	}
	if withoutCall[provider] {
		o.sending.hidesCall.Store(true)
	}
	isSeen := false
	for _, fields := range uploadClients[provider] {
		client := httpClient(f, fields...)
		if client == nil {
			continue // some backends have the second one only with an option
		}
		isSeen = true
		if _, isOurs := client.Transport.(*pacedRequests); isOurs { // several fields lead to one client
			continue
		}
		next := client.Transport
		if next == nil {
			next = http.DefaultTransport
		}
		client.Transport = &pacedRequests{next: next, r: r, sent: &o.sending.bytes}
	}
	if !isSeen {
		o.sending.isHidden.Store(true)
	}
}
