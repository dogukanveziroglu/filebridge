// Package client talks to a running engine. It does not import rclone.
package client

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/api"
	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// helloLimit is the time a program at the engine's address has to prove itself.
const helloLimit = 5 * time.Second

// ErrTooLarge means that a request was not sent, because the engine would refuse it. It is what the engine would answer, so nobody thinks that
// only the answer is missing.
var ErrTooLarge = wire.Errorf(wire.CodeBadRequest, "the request is larger than the engine allows")

// OtherVersionError is the version of the API that the running engine has, if this program has another one.
type OtherVersionError int

func (e OtherVersionError) Error() string {
	return fmt.Sprintf("the running engine speaks version %d of the API, this program speaks version %d; use the program that belongs to the engine", int(e), wire.APIVersion)
}

// Client is a verified connection to an engine. Its methods return the wire.Error
// the engine sent.
type Client struct {
	client   string // the client id
	token    string
	proofKey []byte
	address  string // host:port
	http     *http.Client
}

// Connect reads the runtime file, checks the API version and the identity proof, and
// only then uses the token. It returns home.ErrNoEngine when no engine is running,
// also when the runtime file was left over from a crash.
func Connect(ctx context.Context, dirs home.Dirs) (*Client, error) {
	f, err := dirs.ReadRuntime()
	if err != nil {
		return nil, err
	}
	if f.API != wire.APIVersion {
		return nil, OtherVersionError(f.API)
	}
	c := &Client{client: f.Client, token: f.Token, address: strings.TrimPrefix(f.URL, "http://")}
	if ap, err := netip.ParseAddrPort(c.address); err != nil || !ap.Addr().IsLoopback() {
		return nil, fmt.Errorf("the runtime file names %q, which is not an address on this computer", f.URL)
	}
	// Anybody could compute a proof made with an empty key.
	if c.proofKey, err = hex.DecodeString(f.ProofKey); err != nil || len(c.proofKey) != 32 {
		return nil, errors.New("the runtime file holds no valid proof key")
	}
	c.http = &http.Client{
		// The transport uses no proxy, and every connection it opens has passed the
		// identity check. A token can therefore not reach a program that took over the
		// port between two requests.
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return c.dial(ctx) },
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	conn, err := c.dial(ctx)
	if err != nil {
		return nil, err
	}
	conn.Close()
	return c, nil
}

// Find is Connect for an engine that can also have been started outside of this session, or in one while this program is outside, see
// home.Dirs.Elsewhere. It also returns the folders with those of the engine that it has found.
func Find(ctx context.Context, dirs home.Dirs) (*Client, home.Dirs, error) {
	c, err := Connect(ctx, dirs)
	if errors.Is(err, home.ErrNoEngine) {
		for _, other := range dirs.Elsewhere() {
			// One that does not answer in time or speaks another version is no reason to say that none is running.
			if found, foundErr := Connect(ctx, other); !errors.Is(foundErr, home.ErrNoEngine) {
				return found, other, foundErr
			}
		}
	}
	return c, dirs, err
}

// dial opens a connection and asks the program at the other end to prove, on this same
// connection, that it is the engine.
func (c *Client) dial(ctx context.Context) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, helloLimit)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", c.address)
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("cannot reach %s: %w", c.address, ctx.Err())
		}
		// Nothing listens there, so the runtime file is left over from a crash.
		return nil, fmt.Errorf("%w: %w", home.ErrNoEngine, err)
	}
	stop := context.AfterFunc(ctx, func() { conn.SetDeadline(time.Unix(1, 0)) })
	err = c.hello(conn)
	if !stop() {
		err = fmt.Errorf("the program at %s does not answer: %w", c.address, ctx.Err())
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

func (c *Client) hello(conn net.Conn) error {
	random := make([]byte, 32)
	rand.Read(random)
	nonce := hex.EncodeToString(random)
	query := url.Values{"client": {c.client}, "nonce": {nonce}}
	req, err := http.NewRequest(http.MethodGet, "http://"+c.address+"/v1/hello?"+query.Encode(), nil)
	if err != nil {
		return err
	}
	// Whatever goes wrong from here on, this is not our engine.
	stranger := fmt.Errorf("%w: another program answers at %s", home.ErrNoEngine, c.address)
	if err := req.Write(conn); err != nil {
		return stranger
	}
	// It can send whatever it likes, so the headers need a limit as well.
	r := bufio.NewReader(io.LimitReader(conn, 1<<16))
	resp, err := http.ReadResponse(r, req)
	if err != nil {
		return stranger
	}
	var answer wire.Hello
	body, err := io.ReadAll(resp.Body)
	if err != nil || json.Unmarshal(body, &answer) != nil {
		return stranger
	}
	if !hmac.Equal([]byte(answer.Proof), []byte(api.Proof(c.proofKey, nonce, c.address))) {
		return stranger
	}
	// The connection is handed on without this reader, so it has to be empty.
	if resp.Close || r.Buffered() > 0 {
		return wire.Errorf(wire.CodeEngineStopping, "the engine is stopping")
	}
	return nil
}

// Raw sends a request and returns the body of a successful answer unchanged.
func (c *Client) Raw(ctx context.Context, method, path string, body any) ([]byte, error) {
	var payload io.Reader
	if body != nil {
		// Unlike the older encoder, this one refuses text that is not valid UTF-8
		// instead of changing it.
		data, err := jsonv2.Marshal(body)
		if err != nil {
			return nil, wire.Errorf(wire.CodeBadRequest, "cannot send this as JSON: %w", err) // so nobody thinks that only the answer is missing
		}
		if len(data) > api.MaxBody(path) {
			return nil, ErrTooLarge
		}
		payload = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://"+c.address+path, payload)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("the engine's answer is incomplete: %w", err)
	}
	if resp.StatusCode/100 == 2 {
		return data, nil
	}
	var e wire.ErrorBody
	if json.Unmarshal(data, &e) != nil || e.Error.Code == "" {
		return nil, fmt.Errorf("unexpected answer from the engine: %s", resp.Status)
	}
	return nil, &wire.Error{Code: e.Error.Code, Message: e.Error.Message, Details: e.Error.Details}
}

func (c *Client) do(req *http.Request) (*http.Response, error) {
	resp, err := c.http.Do(req)
	// url.Error would only add the address in front.
	if e, ok := errors.AsType[*url.Error](err); ok {
		err = e.Err
	}
	return resp, err
}

// Event is one of the stream of GET /v1/events. Its Data is JSON, and empty for wire.EventResync.
type Event struct {
	Name string
	Data []byte
}

// maxEvent is more than any event has.
const maxEvent = 16 << 20

// Events calls each for every event from now on, one after the other, and before all of them began once, when the stream is there: who asks for
// anything after that misses nothing. It returns when the stream has ended, which always is an error, or with the error of began or each.
func (c *Client) Events(ctx context.Context, began func() error, each func(Event) error) error {
	ctx, cancel := context.WithCancel(ctx) // whoever returns before the end leaves nothing open
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+c.address+"/v1/events", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	// The engine says something every 15 seconds. If it does not, it stands still, and that can be so before it has said anything.
	silent := time.AfterFunc(silentFor, cancel)
	defer silent.Stop()
	resp, err := c.do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected answer from the engine: %s", resp.Status)
	}
	if err := began(); err != nil {
		return err
	}
	lines := bufio.NewScanner(resp.Body)
	lines.Buffer(nil, maxEvent)
	var e Event
	for lines.Scan() {
		silent.Reset(silentFor)
		field, value, _ := strings.Cut(lines.Text(), ": ")
		switch field {
		case "event":
			e.Name = value
		case "data":
			e.Data = []byte(value) // the engine writes no line break into it
		case "": // the end of an event, or a comment
			if e.Name != "" {
				if err := each(e); err != nil {
					return err
				}
			}
			e = Event{}
		}
	}
	return cmp.Or(lines.Err(), io.ErrUnexpectedEOF)
}

// silentFor is how long the stream of events may say nothing.
var silentFor = 50 * time.Second

// Screens returns the address of the web screens, which holds no secret. It fails if the
// engine has none. That depends on how the engine was built, not on this program.
func (c *Client) Screens(ctx context.Context) (string, error) {
	address := "http://" + c.address + "/"
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, address, nil)
	if err != nil {
		return "", err
	}
	resp, err := c.do(req)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the running engine was built without the web screens; this page says how to add them: %s", address)
	}
	return address, nil
}
