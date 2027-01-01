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
	"slices"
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
	Create(ctx context.Context, n wire.NewConnection) (wire.Created, error)
	// Look finds out whether a folder is encrypted, and whether a password opens it. It changes nothing.
	Look(ctx context.Context, n wire.NewLook) (wire.Look, error)
	// Recovery returns the passwords of an encrypted folder. A web session must never get them, and the API sees to that.
	Recovery(id string) (wire.Recovery, error)
	Update(ctx context.Context, id string, c wire.ConnectionChange) (wire.Connection, error)
	// Unlock opens a vault of Cryptomator, and what waits for it goes on. Lock is the opposite, and forgets its keys.
	Unlock(ctx context.Context, id string, with wire.Unlock) (wire.Connection, error)
	Lock(ctx context.Context, id string, anyway bool) (wire.Connection, error)
	// Copy makes a second connection like this one, with its secrets.
	Copy(ctx context.Context, id string, n wire.NewCopy) (wire.ConnectionCopy, error)
	// Address says what somebody means with an address, and asks no server.
	Address(typed wire.TypedAddress) (wire.Address, error)
	// Export gives connections away as a file without passwords. The client writes it.
	Export(n wire.NewExport) (wire.Export, error)
	// Delete refuses while a transfer needs the connection. With force it does not care about
	// an unfinished copy that would stay there.
	Delete(id string, force bool) error
	Check(ctx context.Context, id string) (wire.Check, error)
	Files(ctx context.Context, id, path string) (wire.Listing, error)
	// Size says what a deletion or a move of something would mean, before anybody asks for that. kind is empty if nobody
	// knows, and operation is wire.OperationDelete or wire.OperationMove.
	Size(ctx context.Context, id, path string, kind wire.EntryKind, operation wire.Operation) (wire.Size, error)
	// NewFolder makes a folder and returns it as a listing shows it.
	NewFolder(ctx context.Context, id string, n wire.NewFolder) (wire.Entry, error)
	// NewFile is NewFolder for an empty file.
	NewFile(ctx context.Context, id string, n wire.NewFile) (wire.Entry, error)
	Trust(ctx context.Context, challengeID, decision string) error
	// Distrust forgets the certificates that the user has accepted for a connection. The next use of it asks again.
	Distrust(id string) error

	Drafts
	Imports
	SignIns
}

// Drafts are connections whose providers ask questions before they can be saved. Each call returns the draft as it is
// afterwards. The errors are not_found if it is over, and changed if the step is.
type Drafts interface {
	CreateDraft(ctx context.Context, n wire.NewDraft) (wire.Draft, error)
	Draft(id string) (wire.Draft, error)
	AnswerDraft(ctx context.Context, id string, a wire.DraftAnswer) (wire.Draft, error)
	PasteAddress(ctx context.Context, id string, a wire.DraftAddress) (wire.Draft, error)
	RetryDraft(ctx context.Context, id string, a wire.DraftStep) (wire.Draft, error)
	DeleteDraft(id string) error
}

// Imports take connections over from the settings of other programs. A preview that is over gives not_found.
type Imports interface {
	ImportSources(ctx context.Context) ([]wire.ImportSource, error)
	NewImport(ctx context.Context, n wire.NewImport) (wire.Import, error)
	Import(id string) (wire.Import, error)
	// TakeOver saves the chosen entries, all or none, and ends the preview.
	TakeOver(ctx context.Context, id string, c wire.ImportChoice) (wire.Imported, error)
	DeleteImport(id string) error
}

// Transfers is the queue as the API sees it. Its errors are wire.Errors, not_found for an
// unknown id. Pause, Resume, Cancel and Retry return the transfer as it is afterwards, and
// it is no error if there was nothing to do.
type Transfers interface {
	Create(ctx context.Context, n wire.NewTransfer) (wire.Transfer, error)
	// List returns the newest first.
	List(ctx context.Context) ([]wire.Transfer, error)
	Get(ctx context.Context, id string) (wire.Transfer, error)
	// Parts returns those that a run has made and not taken back yet, the newest first. Nobody can do anything with them but look.
	Parts(ctx context.Context, run string) ([]wire.Transfer, error)
	// Items returns one page. An empty state means all, an empty cursor the first page.
	Items(ctx context.Context, id string, state wire.ItemState, cursor string) (wire.TransferItems, error)
	// Chosen returns one page of what the user has chosen, also folders.
	Chosen(ctx context.Context, id, cursor string) (wire.TransferItems, error)
	Pause(ctx context.Context, id string) (wire.Transfer, error)
	Resume(ctx context.Context, id string) (wire.Transfer, error)
	Cancel(ctx context.Context, id string) (wire.Transfer, error)
	Retry(ctx context.Context, id string) (wire.Transfer, error)
	// SetSpeed gives a copy a limit of its own, or takes it away with 0.
	SetSpeed(ctx context.Context, id string, limit int64) (wire.Transfer, error)
	Remove(ctx context.Context, id string) error
	// Clear removes the transfers that have finished without a failure or a warning, and
	// returns their number.
	Clear(ctx context.Context) (int, error)
	// Subscribe calls changed after a transfer has changed, but at most four times a second
	// for each one, and removed after one was removed. The calls come one after the other,
	// and end when the queue is closed.
	Subscribe(changed func(wire.Transfer), removed func(id string))

	// Restore makes a transfer that brings back what another one has put into the trash. It refuses that for
	// a copy, whose new files would stay.
	Restore(ctx context.Context, id string) (wire.Transfer, error)
	// Trash returns one page of what is in the trash and matches.
	Trash(ctx context.Context, which wire.TrashFilter, cursor string) (wire.Trash, error)
	// RestoreTrash makes a transfer that brings back these entries of the trash.
	RestoreTrash(ctx context.Context, ids []string) (wire.Transfer, error)
	// EraseTrash makes a transfer that deletes entries of the trash for good.
	EraseTrash(ctx context.Context, e wire.EraseTrash) (wire.Transfer, error)
	// ForgetEntries takes entries off the list of the trash, and touches no file.
	ForgetEntries(ctx context.Context, f wire.ForgetTrash) (wire.ForgottenTrash, error)
}

// Speeds are the limits for the speed of everything together. The errors are wire.Errors.
type Speeds interface {
	Speed() wire.Speed
	SetSpeed(ctx context.Context, limits wire.SpeedLimits) (wire.Speed, error)
	// SpeedOff turns the limits off, for some time or until SpeedOn.
	SpeedOff(ctx context.Context, off wire.SpeedOff) (wire.Speed, error)
	SpeedOn(ctx context.Context) (wire.Speed, error)
	// Subscribe calls changed after each change, also after one that comes with the time of the day.
	Subscribe(changed func(wire.Speed))
}

// Pauses is the pause for everything. The errors are wire.Errors.
type Pauses interface {
	Paused() wire.Pause
	PauseAll(ctx context.Context, n wire.NewPause) (wire.Pause, error)
	// ResumeAll ends it, and is no error if there is none.
	ResumeAll(ctx context.Context) (wire.Pause, error)
	// SubscribePause calls changed after each change, also when it has ended by itself. It must not wait for anything.
	SubscribePause(changed func(wire.Pause))
}

// Contacts knows which servers answer.
type Contacts interface {
	// Subscribe calls changed when one begins or stops to do so, and now and then while it goes on. It must not wait for anything.
	Subscribe(changed func(wire.Contact))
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
	Transfers   Transfers
	Volumes     Volumes
	Changes     Changes
	Services    Services
	Walks       Walks
	Drops       Drops
	Contents    Contents
	AtSignIn    AtSignIn
	Speeds      Speeds
	Pauses      Pauses
	Notices     Notices
	Contacts    Contacts
	Shown       Shown
	Jobs        Jobs
	Edits       Edits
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
	s := &server{Config: cfg, mux: http.NewServeMux(), sessions: newSessions(), events: newEvents()}
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if !isScreen(r) || r.ContentLength != 0 {
			s.fail(w, r, errNoRoute)
			return
		}
		s.Screens.ServeHTTP(patient{w}, r)
	})
	for _, rt := range s.allRoutes() {
		s.add(rt)
	}
	parts := map[string]bool{}                         // their ids, because nothing says of one that is gone what it was. The calls come one after the other
	all, _ := cfg.Transfers.List(context.Background()) // those of the last engine, of which there need not be any news before they go
	for _, t := range all {
		if isPart(t) {
			parts[t.ID] = true
		}
	}
	cfg.Transfers.Subscribe(
		func(t wire.Transfer) {
			if isPart(t) {
				parts[t.ID] = true
				return
			}
			s.events.add(t.ID, wire.EventTransfer, s.transfer(t))
		},
		func(id string) {
			if parts[id] {
				delete(parts, id)
				return
			}
			s.events.add(id, wire.EventRemoved, wire.RemovedTransfer{ID: id})
		})
	cfg.Speeds.Subscribe(func(is wire.Speed) { s.events.add(wire.EventSpeed, wire.EventSpeed, is) })
	cfg.Notices.SubscribeNotices(func(is wire.Notices) { s.events.add(wire.EventNotices, wire.EventNotices, is) })
	cfg.Pauses.SubscribePause(func(is wire.Pause) { s.events.add(wire.EventPause, wire.EventPause, is) })
	cfg.Changes.SubscribeRoom(func(is wire.UnsentRoom) { s.events.add(wire.EventRoom, wire.EventRoom, is) })
	cfg.Contacts.Subscribe(func(c wire.Contact) {
		c.Failure = s.reason(c.Failure)
		s.events.add("contact "+c.Connection, wire.EventContact, c)
	})
	cfg.Volumes.Subscribe(
		func(v wire.Volume) { s.events.add(v.ID, wire.EventVolume, s.volume(v)) },
		func(id string) { s.events.add(id, wire.EventVolumeRemoved, wire.RemovedVolume{ID: id}) })
	cfg.Changes.Subscribe(
		func(c wire.Change) { s.events.add(c.ID, wire.EventChange, s.change(c)) },
		func(id string) { s.events.add(id, wire.EventChangeRemoved, wire.RemovedChange{ID: id}) })
	cfg.Jobs.Subscribe(
		func(j wire.Job) { s.events.add(j.ID, wire.EventJob, s.job(j)) },
		func(id string) { s.events.add(id, wire.EventJobRemoved, wire.RemovedJob{ID: id}) },
		func(r wire.Run) { s.events.add(r.ID, wire.EventRun, s.run(r)) })
	cfg.Edits.Subscribe(
		func(e wire.Edit) { s.events.add(e.ID, wire.EventEdit, s.edit(e)) },
		func(id string) { s.events.add(id, wire.EventEditRemoved, wire.RemovedEdit{ID: id}) })
	return s
}

func (s *server) allRoutes() []route {
	return slices.Concat(s.routes(), s.volumeRoutes(), s.changeRoutes(), s.serviceRoutes(), s.signInRoutes(), s.walkRoutes(), s.dropRoutes(), s.contentRoutes(),
		s.atSignInRoutes(), s.speedRoutes(), s.pauseRoutes(), s.noticeRoutes(), s.shownRoutes(), s.jobRoutes(), s.editRoutes())
}

// Proof computes the answer to a hello question. The client uses it too.
func Proof(proofKey []byte, nonce, address string) string {
	mac := hmac.New(sha256.New, proofKey)
	io.WriteString(mac, "filebridge-hello-v1\n"+nonce+"\n"+address)
	return hex.EncodeToString(mac.Sum(nil))
}
