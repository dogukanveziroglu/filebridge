// Package api serves the local HTTP API. See docs/design/engine.md, section 7.
package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Backend is the engine as the API sees it.
type Backend interface {
	Engine() wire.Engine
	// Stop asks the engine to end and returns at once.
	Stop()
	Providers() []wire.ProviderSummary
	Provider(typ string) (wire.Provider, error)

	List() ([]wire.Connection, error)
	Get(id string) (wire.Connection, error)
	Create(ctx context.Context, n wire.NewConnection) (wire.Connection, error)
	Delete(id string) error
	Check(ctx context.Context, id string) (wire.Check, error)
	Files(ctx context.Context, id, path string) (wire.Listing, error)
	Trust(ctx context.Context, challengeID, decision string) error
}

// Credentials belong to one client.
type Credentials struct {
	Client    string
	TokenHash [32]byte // SHA-256 of the token
	ProofKey  []byte
}

// Config is what the handler needs. All fields are required.
type Config struct {
	Backend     Backend
	Credentials []Credentials
	// Address is the real listening address, such as 127.0.0.1:41733.
	Address  string
	Logger   *slog.Logger
	Redactor *redact.Redactor
	// Screens answers every path outside of /v1.
	Screens http.Handler
}

// WriteLimit is the time a client has to take an answer, or the next part of a long one.
// Without a limit, one that never reads would hold its connection for ever.
const WriteLimit = 30 * time.Second

// New returns the handler with all checks and routes. To make it refuse work while
// the engine stops, end the base context of the server with a wire.Error as cause.
func New(cfg Config) http.Handler {
	s := &server{Config: cfg, mux: http.NewServeMux(), sessions: newSessions()}
	s.routes()
	return s
}

// Proof computes the answer to a hello question. The client uses it too.
func Proof(proofKey []byte, nonce, address string) string {
	mac := hmac.New(sha256.New, proofKey)
	io.WriteString(mac, "filebridge-hello-v1\n"+nonce+"\n"+address)
	return hex.EncodeToString(mac.Sum(nil))
}
