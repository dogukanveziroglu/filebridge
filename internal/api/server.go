package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	helloPath   = "/v1/hello"
	sessionPath = "/v1/ui/session"
	importsPath = "/v1/imports"
	bodyLimit   = 5 * time.Second // for receiving a body
)

const (
	maxBody = 1 << 20
	// MaxImport is the size of the largest file that a client can send for an import, in bytes. The engine reads no larger
	// one by itself either.
	MaxImport = 1 << 20
	// MaxImports is the size of all files of one import together. Only the bookmarks of Cyberduck are several.
	MaxImports = 4 << 20
	importRest = 256 << 10 // for the password, the names of 1,000 files, and what is around them
)

// MaxBody returns the size of the largest body that a request with this path can have, in bytes.
func MaxBody(path string) int {
	switch {
	case path == importsPath:
		return base64.StdEncoding.EncodedLen(MaxImports) + importRest
	case isPiece(path):
		return MaxPiece
	}
	return maxBody
}

type server struct {
	Config
	mux      *http.ServeMux
	sessions *sessions
	events   *events
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if r.ContentLength != 0 {
		// Also for a request that is refused: Go waits for the body before it sends the
		// answer. Not a time limit of the http.Server, which would end long listings.
		// Only the ResponseRecorder of tests has no deadline.
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(bodyLimit))
	}
	login, err := s.check(r)
	if err == nil {
		err = readBody(w, r)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if login != nil {
		// A long request keeps the session alive, but also ends when the session does.
		s.sessions.count(login, 1)
		defer s.sessions.count(login, -1)
		ctx, cancel := context.WithCancelCause(r.Context())
		defer cancel(nil)
		defer context.AfterFunc(login, func() { cancel(context.Cause(login)) })()
		r = r.WithContext(ctx)
	}
	s.mux.ServeHTTP(w, r)
}

// isScreen reports whether a request is for the files of the web screens, which hold no
// secrets, and not for the API.
func isScreen(r *http.Request) bool {
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
		r.URL.Path != "/v1" && !strings.HasPrefix(r.URL.Path, "/v1/")
}

// readBody replaces the body of a request with one that is in memory, and ends the time
// limit for it. The length of the body is known afterwards.
func readBody(w http.ResponseWriter, r *http.Request) error {
	if r.ContentLength == 0 {
		return nil
	}
	largest := MaxBody(r.URL.Path)
	if isPiece(r.URL.Path) { // only here, after the check of the token
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(pieceLimit))
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, int64(largest)))
	if errors.As(err, new(*http.MaxBytesError)) {
		return wire.Errorf(wire.CodeBadRequest, "the request body is larger than %d bytes", largest)
	}
	if err != nil {
		return wire.Errorf(wire.CodeBadRequest, "cannot read the request body: %w", err)
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	return nil
}

// check runs the checks that every request has to pass, in the order of
// docs/design/engine.md, section 7. It returns the web session that the request belongs to,
// and nil for other clients.
func (s *server) check(r *http.Request) (login *session, err error) {
	if name, _, _ := strings.Cut(r.Host, ":"); name != "127.0.0.1" && !strings.EqualFold(name, "localhost") {
		return nil, wire.Errorf(wire.CodeBadHost, "the Host header must name 127.0.0.1 or localhost")
	}
	// The browser comes to the web screens from a file or a link, which counts as another
	// page. It only gets files that are the same for everybody.
	if !isScreen(r) {
		if err := checkOrigin(r); err != nil {
			return nil, err
		}
		if r.URL.Path != helloPath && r.URL.Path != sessionPath {
			var ok bool
			if login, ok = s.authorised(r); !ok {
				return nil, wire.Errorf(wire.CodeUnauthorized, "a valid token is required in the Authorization header")
			}
		}
	}
	if r.ContentLength != 0 {
		want := "application/json"
		if isPiece(r.URL.Path) {
			want = "application/octet-stream"
		}
		if media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || media != want {
			return nil, wire.Errorf(wire.CodeBadRequest, "the request body must be %s", want)
		}
	}
	// The router would answer such a path with a redirect.
	if r.URL.Path != path.Clean(r.URL.Path) {
		return nil, errNoRoute
	}
	return login, nil
}

func checkOrigin(r *http.Request) error {
	for _, origin := range r.Header.Values("Origin") {
		if origin != "http://"+r.Host {
			return wire.Errorf(wire.CodeBadOrigin, "requests from other web pages are refused")
		}
	}
	for _, site := range r.Header.Values("Sec-Fetch-Site") {
		if site != "same-origin" && site != "none" {
			return wire.Errorf(wire.CodeBadOrigin, "requests from other web pages are refused")
		}
	}
	return nil
}

// authorised returns the session that check returns.
func (s *server) authorised(r *http.Request) (login *session, ok bool) {
	hash, ok := bearer(r)
	if !ok {
		return nil, false
	}
	if s.isClient(hash) {
		return nil, true
	}
	return s.sessions.find(hash)
}

// bearer returns the SHA-256 of the token that a request carries.
func bearer(r *http.Request) (hash [32]byte, ok bool) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return sha256.Sum256([]byte(token)), ok
}

// isClient reports whether a token belongs to a program, and not to a web session.
func (s *server) isClient(hash [32]byte) bool {
	found := 0
	for _, c := range s.Credentials {
		found |= subtle.ConstantTimeCompare(hash[:], c.TokenHash[:])
	}
	return found == 1
}

// errNoRoute is not a not_found error, because clients read that one as "the connection
// is gone".
var errNoRoute = wire.Errorf(wire.CodeBadRequest, "the engine has no such route")

// route is one kind of request. A nil answer sends the status alone.
type route struct {
	pattern string
	status  int
	handle  func(r *http.Request) (any, error)
	query   []string // the parameters it knows
	body    bool     // whether it reads one
	// always is for a route that answers while the engine stops.
	always bool
	// stream takes the place of handle and status for an answer without an end.
	stream http.HandlerFunc
}

// add registers a route. There is no time limit here: the backend has one, which starts
// again whenever a server sends something.
func (s *server) add(rt route) {
	s.mux.HandleFunc(rt.pattern, func(w http.ResponseWriter, r *http.Request) {
		if err := cutShort(r.Context()); err != nil && !rt.always {
			s.fail(w, r, err)
			return
		}
		// Whatever is ignored could be a mistake that changes the meaning, such as a
		// delete with "dry_run=true".
		if err := checkQuery(r, rt.query); err != nil {
			s.fail(w, r, err)
			return
		}
		if r.ContentLength != 0 && !rt.body {
			s.fail(w, r, wire.Errorf(wire.CodeBadRequest, "this request takes no body"))
			return
		}
		if rt.stream != nil {
			rt.stream(w, r)
			return
		}
		answer, err := rt.handle(r)
		if err != nil {
			if cause := cutShort(r.Context()); cause != nil && !rt.always {
				err = cause
			}
			s.fail(w, r, err)
			return
		}
		s.reply(w, r, rt.status, answer)
	})
}

// cutShort returns the wire.Error with which a stopping engine, or the end of a web session,
// ended ctx. It returns nil while ctx lives and when the client went away.
func cutShort(ctx context.Context) error {
	if e, ok := errors.AsType[*wire.Error](context.Cause(ctx)); ok {
		return e
	}
	return nil
}

func (s *server) reply(w http.ResponseWriter, r *http.Request, status int, answer any) {
	s.Logger.Debug("request", "method", r.Method, "route", r.Pattern, "status", status)
	// The time limit starts here and not with the request, because a listing may take long.
	extend(w)
	if answer == nil {
		w.WriteHeader(status)
		return
	}
	// This encoder replaces invalid UTF-8 instead of failing. Entries with such names
	// also carry the raw bytes.
	body, err := json.Marshal(answer)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	patient{w}.Write(body)
}

func extend(w http.ResponseWriter) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(WriteLimit))
}

// patient writes in parts and starts the time limit again for each, so that a large folder
// or file can also reach a slow reader.
type patient struct{ http.ResponseWriter }

func (p patient) Write(body []byte) (int, error) {
	written := 0
	for part := range slices.Chunk(body, 64<<10) {
		extend(p.ResponseWriter)
		n, err := p.ResponseWriter.Write(part)
		written += n
		if err != nil {
			return written, err
		}
	}
	return written, nil
}

// fail sends an error. The text of errors that are not a wire.Error goes to the log
// only, because nobody has written it for clients.
func (s *server) fail(w http.ResponseWriter, r *http.Request, err error) {
	e, ok := errors.AsType[*wire.Error](err)
	if !ok {
		level := slog.LevelError
		if r.Context().Err() != nil { // the client has left, as somebody does who goes through a list of files, and nothing is wrong
			level = slog.LevelDebug
		}
		s.Logger.Log(context.WithoutCancel(r.Context()), level, "internal error", "method", r.Method, "route", r.Pattern, "error", err)
		e = wire.Errorf(wire.CodeInternal, "internal error; the engine's log has the details")
	}
	// The path and the query stay out of the log: a client may have put a token there.
	s.Logger.Debug("request failed", "method", r.Method, "route", r.Pattern, "code", e.Code, "error", err)
	if e.Code == wire.CodeUnauthorized {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}
	s.reply(w, r, e.Code.Status(), wire.ErrorBody{Error: wire.ErrorPayload{
		Code:      e.Code,
		Message:   s.clean(e.Message),
		Retryable: e.Code.Retryable(),
		Details:   e.Details.Cleaned(s.clean),
	}})
}

// clean makes a text fit for an answer. It can repeat what a server has said.
func (s *server) clean(text string) string { return wire.Shorten(s.Redactor.String(text)) }

// redacted filters warnings, which can repeat the text of a server. It never returns
// nil, so clients always get a list.
func (s *server) redacted(warnings []string) []string {
	out := make([]string, len(warnings))
	for i, w := range warnings {
		out[i] = s.clean(w)
	}
	return out
}

// decode reads a JSON body. It refuses unknown and repeated fields and text that is
// not valid UTF-8, because a password changed on the way would only fail much later.
func decode(r *http.Request, into any) error {
	if err := jsonv2.UnmarshalRead(r.Body, into, jsonv2.RejectUnknownMembers(true)); err != nil {
		return wire.Errorf(wire.CodeBadRequest, "the request body is not valid: %w", err)
	}
	return nil
}

// decodeWithoutNull is decode for a request that means more without a field. A script sends null for a
// variable that it has not set, and must not get everything because of that.
func decodeWithoutNull(r *http.Request, into any) error {
	var body bytes.Buffer
	for tokens := jsontext.NewDecoder(io.TeeReader(r.Body, &body)); ; {
		token, err := tokens.ReadToken()
		if err != nil { // also at the end; decode says what is wrong
			break
		}
		depth := tokens.StackDepth()
		if token.Kind() != jsontext.KindNull || depth == 0 {
			continue
		}
		field := tokens.StackPointer()
		if around, _ := tokens.StackIndex(depth); around == jsontext.KindBeginArray {
			field = field.Parent()
		}
		return wire.Errorf(wire.CodeBadRequest, "%q must not be null; leave out what you do not mean", field.LastToken()).WithField(field.LastToken())
	}
	r.Body = io.NopCloser(io.MultiReader(&body, r.Body))
	return decode(r, into)
}

// checkQuery refuses damaged, unknown and repeated parameters. If they were ignored, a
// request for one folder could become a listing of another.
func checkQuery(r *http.Request, known []string) error {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return wire.Errorf(wire.CodeBadRequest, "the query is not valid")
	}
	for name, values := range q {
		if !slices.Contains(known, name) || len(values) != 1 {
			return wire.Errorf(wire.CodeBadRequest, "unknown or repeated query parameter").WithField(name)
		}
	}
	return nil
}
