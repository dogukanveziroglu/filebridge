package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/desktop"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// ticketLife is short, because a ticket is on the user's screen or in a file.
const ticketLife = 15 * time.Second

// sessionIdle is how long a session lives without a request. An open page always has one
// running or sends one soon. Closing its tab does not end the session, and some browsers
// then leave the token on the disk.
const sessionIdle = time.Hour

// sessions knows which browsers are signed in to the web screens. It keeps everything in
// memory and nothing on disk, so every session ends with the engine. Tickets are never
// forgotten, so that a second use is noticed however late it comes; only a program that has
// the token of the engine can make more of them.
type sessions struct {
	mu       sync.Mutex
	tickets  map[[32]byte]*ticket  // by the SHA-256 of the ticket
	open     map[[32]byte]*session // by the SHA-256 of the token
	warnings []string
}

type ticket struct {
	expires time.Time
	used    time.Time // zero: not yet
	token   [32]byte  // the key of the session it has opened
	desktop desktop.Session
	twice   bool
}

// session ends with its context, or when nobody has used it for too long.
type session struct {
	context.Context
	end      context.CancelCauseFunc
	proofKey []byte
	desktop  desktop.Session // of the one who has made the ticket; nil if that one sits in front of none
	running  int             // requests
	used     time.Time       // when the last request began or ended
}

func newSessions() *sessions {
	return &sessions{tickets: map[[32]byte]*ticket{}, open: map[[32]byte]*session{}}
}

// find returns the session of a token. The key is a hash that the caller cannot choose, so
// the time of the search tells nothing about other tokens.
func (s *sessions) find(token [32]byte) (*session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	found, ok := s.open[token]
	if !ok {
		return nil, false
	}
	if found.running == 0 && time.Since(found.used) >= sessionIdle {
		delete(s.open, token)
		return nil, false
	}
	found.used = time.Now()
	return found, true
}

// count adds to the number of running requests of a session.
func (s *sessions) count(one *session, n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	one.running += n
	one.used = time.Now()
}

// proofKey returns the key with which the engine proves itself to a session, by the id that
// start has given it.
func (s *sessions) proofKey(client string) ([]byte, bool) {
	id, err := hex.DecodeString(client)
	if err != nil || len(id) != sha256.Size {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if one := s.open[[32]byte(id)]; one != nil {
		return one.proofKey, true
	}
	return nil, false
}

// start exchanges a ticket for a new session.
func (s *sessions) start(secret string) (wire.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tickets[sha256.Sum256([]byte(secret))]
	switch {
	case t == nil:
		return wire.Session{}, wire.Errorf(wire.CodeUnauthorized, "this is not a valid sign-in code")
	case !t.used.IsZero():
		s.usedTwice(t)
		return wire.Session{}, wire.Errorf(wire.CodeUnauthorized, "this sign-in code was used before, so the web screens that it opened are signed out; get a new one with: filebridge ui")
	case !time.Now().Before(t.expires):
		return wire.Session{}, wire.Errorf(wire.CodeUnauthorized, "this sign-in code is too old; get a new one with: filebridge ui")
	}
	token := "fbs_" + rand.Text() + rand.Text()
	proofKey := make([]byte, 32)
	rand.Read(proofKey)
	t.used, t.token = time.Now(), sha256.Sum256([]byte(token))
	ctx, end := context.WithCancelCause(context.Background())
	s.open[t.token] = &session{Context: ctx, end: end, proofKey: proofKey, desktop: t.desktop, used: t.used}
	// The id is a hash of the token and no secret.
	return wire.Session{Client: hex.EncodeToString(t.token[:]), Token: token, ProofKey: hex.EncodeToString(proofKey)}, nil
}

// usedTwice ends the session of a ticket, because nobody knows which of the two was the
// user, and leaves a warning, one for each ticket.
func (s *sessions) usedTwice(t *ticket) {
	if t.twice {
		return
	}
	t.twice = true
	if opened := s.open[t.token]; opened != nil { // nil: it has ended by itself
		opened.end(wire.Errorf(wire.CodeUnauthorized, "this session has ended, because its sign-in code was used twice"))
		delete(s.open, t.token)
	}
	s.warnings = append(s.warnings, fmt.Sprintf("The code that signed a browser in to the web screens at %s was used a second time, so that browser is signed out. "+
		"If you did not do this yourself, somebody else has seen the code.", t.used.Format(time.DateTime)))
}

func (s *sessions) allWarnings() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.warnings)
}

// newTicket is for programs only. If a stolen session could make tickets, usedTwice would
// not end the sessions that came from them.
func (s *server) newTicket(r *http.Request) (any, error) {
	if hash, _ := bearer(r); !s.isClient(hash) {
		return nil, wire.Errorf(wire.CodeBadRequest, "the web screens cannot sign in another browser; use: filebridge ui")
	}
	var n wire.NewTicket
	if r.ContentLength != 0 {
		if err := decode(r, &n); err != nil {
			return nil, err
		}
	}
	secret, expires := rand.Text(), time.Now().UTC().Add(ticketLife)
	s.Redactor.Add(secret)
	key := sha256.Sum256([]byte(secret))
	s.sessions.mu.Lock()
	defer s.sessions.mu.Unlock()
	s.sessions.tickets[key] = &ticket{expires: expires, desktop: desktop.Only(n.Desktop)}
	return wire.Ticket{ID: hex.EncodeToString(key[:]), Ticket: secret, ExpiresAt: expires}, nil
}

// desktopOf returns the desktop in front of which a person sits who uses the web screens, or nil. A program opens files itself, on its own desktop.
func (s *server) desktopOf(r *http.Request) desktop.Session {
	hash, ok := bearer(r)
	if !ok || s.isClient(hash) {
		return nil
	}
	s.sessions.mu.Lock()
	defer s.sessions.mu.Unlock()
	if one := s.sessions.open[hash]; one != nil {
		return one.desktop
	}
	return nil
}

func (s *server) ticket(r *http.Request) (any, error) {
	id := r.PathValue("id")
	s.sessions.mu.Lock()
	defer s.sessions.mu.Unlock()
	if raw, err := hex.DecodeString(id); err == nil && len(raw) == sha256.Size {
		if t := s.sessions.tickets[[32]byte(raw)]; t != nil {
			return wire.Ticket{ID: id, ExpiresAt: t.expires, Used: !t.used.IsZero()}, nil
		}
	}
	return nil, wire.Errorf(wire.CodeNotFound, "no such ticket")
}

func (s *server) newSession(r *http.Request) (any, error) {
	var n wire.NewSession
	if err := decode(r, &n); err != nil {
		return nil, err
	}
	session, err := s.sessions.start(n.Ticket)
	if err != nil {
		return nil, err
	}
	s.Redactor.Add(session.Token, session.ProofKey)
	return session, nil
}
