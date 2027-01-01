package api

import (
	"context"
	"encoding/hex"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/speed"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// routes is the API without the volumes and the services, see volumeRoutes and serviceRoutes. Every other path outside of /v1 is one of the web screens.
func (s *server) routes() []route {
	const ok = http.StatusOK
	return []route{
		{pattern: "GET " + helloPath, status: ok, handle: s.hello, query: []string{"client", "nonce"}, always: true},
		{pattern: "GET /v1/engine", status: ok, handle: s.engine},
		{pattern: "POST /v1/engine/stop", status: http.StatusAccepted, handle: s.stop},
		{pattern: "GET /v1/providers", status: ok, handle: s.providers},
		{pattern: "GET /v1/providers/{type}", status: ok, handle: s.provider},
		{pattern: "GET /v1/connections", status: ok, handle: s.connections},
		{pattern: "POST /v1/connections", status: http.StatusCreated, handle: s.create, body: true},
		{pattern: "GET /v1/connections/{id}", status: ok, handle: s.connection},
		{pattern: "PATCH /v1/connections/{id}", status: ok, handle: s.update, body: true},
		{pattern: "POST /v1/connections/{id}/copies", status: http.StatusCreated, handle: s.copyConnection, body: true},
		{pattern: "POST /v1/addresses", status: ok, handle: s.address, body: true},
		{pattern: "POST /v1/exports", status: ok, handle: s.export, body: true},
		{pattern: "DELETE /v1/connections/{id}", status: http.StatusNoContent, handle: s.delete, query: []string{"force"}},
		{pattern: "DELETE /v1/connections/{id}/certificates", status: http.StatusNoContent, handle: s.distrust},
		{pattern: "POST /v1/connections/{id}/check", status: ok, handle: s.checkConnection},
		{pattern: "POST /v1/connections/{id}/recovery", status: ok, handle: s.recovery},
		{pattern: "POST /v1/connections/{id}/unlock", status: ok, handle: s.unlock, body: true},
		{pattern: "POST /v1/connections/{id}/lock", status: ok, handle: s.lock, body: true},
		{pattern: "POST /v1/encryption/look", status: ok, handle: s.look, body: true},
		{pattern: "GET /v1/connections/{id}/files", status: ok, handle: s.files, query: []string{"path", "cursor"}},
		{pattern: "GET /v1/connections/{id}/size", status: ok, handle: s.size, query: []string{"path", "kind", "for"}},
		{pattern: "POST /v1/connections/{id}/folders", status: http.StatusCreated, handle: s.newFolder, body: true},
		{pattern: "POST /v1/connections/{id}/files", status: http.StatusCreated, handle: s.newFile, body: true},
		{pattern: "POST /v1/trust/{challenge}", status: http.StatusNoContent, handle: s.trust, body: true},
		{pattern: "POST /v1/drafts", status: http.StatusCreated, handle: s.newDraft, body: true},
		{pattern: "GET /v1/drafts/{id}", status: ok, handle: s.draft},
		{pattern: "POST /v1/drafts/{id}/answer", status: ok, handle: s.answerDraft, body: true},
		{pattern: "POST /v1/drafts/{id}/address", status: ok, handle: s.pasteAddress, body: true},
		{pattern: "POST /v1/drafts/{id}/retry", status: ok, handle: s.retryDraft, body: true},
		{pattern: "DELETE /v1/drafts/{id}", status: http.StatusNoContent, handle: s.deleteDraft},
		{pattern: "GET /v1/imports/sources", status: ok, handle: s.importSources},
		{pattern: "POST " + importsPath, status: http.StatusCreated, handle: s.newImport, body: true},
		{pattern: "GET /v1/imports/{id}", status: ok, handle: s.importPreview},
		{pattern: "POST /v1/imports/{id}/connections", status: http.StatusCreated, handle: s.takeOver, body: true},
		{pattern: "DELETE /v1/imports/{id}", status: http.StatusNoContent, handle: s.deleteImport},
		{pattern: "POST /v1/ui/tickets", status: http.StatusCreated, handle: s.newTicket, body: true},
		{pattern: "GET /v1/ui/tickets/{id}", status: ok, handle: s.ticket},
		{pattern: "POST " + sessionPath, status: http.StatusCreated, handle: s.newSession, body: true},
		{pattern: "GET /v1/transfers", status: ok, handle: s.transfers, query: []string{"run"}},
		{pattern: "POST /v1/transfers", status: http.StatusCreated, handle: s.createTransfer, body: true},
		{pattern: "POST /v1/transfers/clear", status: ok, handle: s.clearTransfers},
		{pattern: "GET /v1/transfers/{id}", status: ok, handle: s.oneTransfer(s.Transfers.Get)},
		{pattern: "DELETE /v1/transfers/{id}", status: http.StatusNoContent, handle: s.removeTransfer},
		{pattern: "GET /v1/transfers/{id}/items", status: ok, handle: s.transferItems, query: []string{"state", "chosen", "cursor"}},
		{pattern: "POST /v1/transfers/{id}/pause", status: ok, handle: s.oneTransfer(s.Transfers.Pause)},
		{pattern: "POST /v1/transfers/{id}/resume", status: ok, handle: s.oneTransfer(s.Transfers.Resume)},
		{pattern: "POST /v1/transfers/{id}/cancel", status: ok, handle: s.oneTransfer(s.Transfers.Cancel)},
		{pattern: "POST /v1/transfers/{id}/retry", status: ok, handle: s.oneTransfer(s.Transfers.Retry)},
		{pattern: "POST /v1/transfers/{id}/restore", status: http.StatusCreated, handle: s.oneTransfer(s.Transfers.Restore)},
		{pattern: "GET /v1/trash", status: ok, handle: s.trash, query: []string{"connection", "before", "replaced", "transfer", "run", "cursor"}},
		{pattern: "POST /v1/trash/restore", status: http.StatusCreated, handle: s.restoreTrash, body: true},
		{pattern: "POST /v1/trash/erase", status: http.StatusCreated, handle: s.eraseTrash, body: true},
		{pattern: "POST /v1/trash/forget", status: ok, handle: s.forgetTrash, body: true},
		{pattern: "GET /v1/events", stream: s.stream},
	}
}

// hello proves the engine's identity. It also answers while the engine stops, so that
// a client learns the reason from its next request.
func (s *server) hello(r *http.Request) (any, error) {
	q := r.URL.Query()
	nonce := q.Get("nonce")
	if raw, err := hex.DecodeString(nonce); err != nil || len(raw) != 32 {
		return nil, wire.Errorf(wire.CodeBadRequest, "the nonce must be 32 bytes in hex").WithField("nonce")
	}
	for _, c := range s.Credentials {
		if c.Client == q.Get("client") {
			return wire.Hello{
				Product: "filebridge",
				API:     wire.APIVersion,
				Proof:   Proof(c.ProofKey, nonce, s.Address),
			}, nil
		}
	}
	if key, ok := s.sessions.proofKey(q.Get("client")); ok {
		// Behind an SSH port forwarding, the page knows only the address that it has used. The
		// real one would add nothing: no other engine knows the session.
		return wire.Hello{Product: "filebridge", API: wire.APIVersion, Proof: Proof(key, nonce, r.Host)}, nil
	}
	return nil, wire.Errorf(wire.CodeNotFound, "unknown client")
}

func (s *server) engine(*http.Request) (any, error) {
	e := s.Backend.Engine()
	e.Warnings = s.redacted(slices.Concat(e.Warnings, s.sessions.allWarnings()))
	e.Volumes.Problem = s.reason(e.Volumes.Problem)
	return e, nil
}

func (s *server) stop(*http.Request) (any, error) {
	s.Backend.Stop()
	return nil, nil
}

func (s *server) providers(*http.Request) (any, error) {
	return list(s.Backend.Providers()), nil
}

func (s *server) provider(r *http.Request) (any, error) {
	return s.Backend.Provider(r.PathValue("type"))
}

func (s *server) connections(*http.Request) (any, error) {
	all, err := s.Backend.List()
	for i := range all {
		all[i].Contact.Failure = s.reason(all[i].Contact.Failure)
	}
	return list(all), err
}

func (s *server) connection(r *http.Request) (any, error) {
	c, err := s.Backend.Get(r.PathValue("id"))
	c.Contact.Failure = s.reason(c.Contact.Failure)
	return c, err
}

func (s *server) create(r *http.Request) (any, error) {
	var n wire.NewConnection
	if err := decode(r, &n); err != nil {
		return nil, err
	}
	return s.Backend.Create(r.Context(), n)
}

func (s *server) update(r *http.Request) (any, error) {
	var c wire.ConnectionChange
	if err := decodeWithoutNull(r, &c); err != nil {
		return nil, err
	}
	return s.Backend.Update(r.Context(), r.PathValue("id"), c)
}

func (s *server) copyConnection(r *http.Request) (any, error) {
	var n wire.NewCopy
	if err := decodeWithoutNull(r, &n); err != nil {
		return nil, err
	}
	return s.Backend.Copy(r.Context(), r.PathValue("id"), n)
}

func (s *server) address(r *http.Request) (any, error) {
	var typed wire.TypedAddress
	if err := decodeWithoutNull(r, &typed); err != nil {
		return nil, err
	}
	return s.Backend.Address(typed)
}

func (s *server) export(r *http.Request) (any, error) {
	var n wire.NewExport
	if err := decode(r, &n); err != nil {
		return nil, err
	}
	return s.Backend.Export(n)
}

func (s *server) delete(r *http.Request) (any, error) {
	force := r.URL.Query().Get("force")
	if force != "" && force != "true" {
		return nil, wire.Errorf(wire.CodeBadRequest, "force must be true or left out").WithField("force")
	}
	return nil, s.Backend.Delete(r.PathValue("id"), force != "")
}

func (s *server) checkConnection(r *http.Request) (any, error) {
	c, err := s.Backend.Check(r.Context(), r.PathValue("id"))
	c.Warnings = s.redacted(c.Warnings)
	return c, err
}

// recovery is for programs only. A web session gets the password of a folder once, when it makes it. If it could ask for all of them later,
// whoever has got hold of a page would have the keys of every encrypted folder.
func (s *server) recovery(r *http.Request) (any, error) {
	if hash, _ := bearer(r); !s.isClient(hash) {
		return nil, wire.Errorf(wire.CodeBadRequest, "the web screens cannot show a password again; use: filebridge connections recovery ID")
	}
	return s.Backend.Recovery(r.PathValue("id"))
}

func (s *server) unlock(r *http.Request) (any, error) {
	var n wire.Unlock
	if err := decode(r, &n); err != nil {
		return nil, err
	}
	return s.Backend.Unlock(r.Context(), r.PathValue("id"), n)
}

func (s *server) lock(r *http.Request) (any, error) {
	var n wire.Lock
	if err := decode(r, &n); err != nil {
		return nil, err
	}
	return s.Backend.Lock(r.Context(), r.PathValue("id"), n.Anyway)
}

func (s *server) look(r *http.Request) (any, error) {
	var n wire.NewLook
	if err := decode(r, &n); err != nil {
		return nil, err
	}
	found, err := s.Backend.Look(r.Context(), n)
	found.Names, found.Unsure = list(found.Names), list(found.Unsure)
	if found.Options == nil {
		found.Options = map[string]string{}
	}
	return found, err
}

func (s *server) files(r *http.Request) (any, error) {
	q := r.URL.Query()
	// The whole folder is always sent at once, so no cursor has ever been handed out.
	if q.Get("cursor") != "" {
		return nil, wire.Errorf(wire.CodeBadRequest, "unknown cursor").WithField("cursor")
	}
	l, err := s.Backend.Files(r.Context(), r.PathValue("id"), q.Get("path"))
	l.Entries = list(l.Entries)
	l.Warnings = s.redacted(l.Warnings)
	return l, err
}

func (s *server) size(r *http.Request) (any, error) {
	q := r.URL.Query()
	kind, operation := wire.EntryKind(q.Get("kind")), wire.Operation(q.Get("for"))
	if err := checkKind(kind); err != nil {
		return nil, err
	}
	if operation != wire.OperationDelete && operation != wire.OperationMove {
		return nil, wire.Errorf(wire.CodeBadRequest, "for must be delete or move").WithField("for")
	}
	size, err := s.Backend.Size(r.Context(), r.PathValue("id"), q.Get("path"), kind, operation)
	size.Refused = s.reason(size.Refused)
	return size, err
}

func (s *server) newFolder(r *http.Request) (any, error) {
	var n wire.NewFolder
	if err := decode(r, &n); err != nil {
		return nil, err
	}
	return s.Backend.NewFolder(r.Context(), r.PathValue("id"), n)
}

func (s *server) newFile(r *http.Request) (any, error) {
	var n wire.NewFile
	if err := decode(r, &n); err != nil {
		return nil, err
	}
	return s.Backend.NewFile(r.Context(), r.PathValue("id"), n)
}

func (s *server) trust(r *http.Request) (any, error) {
	var d wire.TrustDecision
	if err := decode(r, &d); err != nil {
		return nil, err
	}
	return nil, s.Backend.Trust(r.Context(), r.PathValue("challenge"), d.Decision)
}

func (s *server) distrust(r *http.Request) (any, error) {
	return nil, s.Backend.Distrust(r.PathValue("id"))
}

func (s *server) transfers(r *http.Request) (any, error) {
	if q := r.URL.Query(); q.Has("run") {
		return s.parts(r.Context(), q.Get("run"))
	}
	all, err := s.Transfers.List(r.Context())
	views := make([]wire.Transfer, 0, len(all))
	for _, t := range all {
		if !isPart(t) {
			views = append(views, s.transfer(t))
		}
	}
	return views, err
}

// parts are the transfers of a run that it has not taken back yet. An unknown run is an error: an empty list would say that its work is done.
func (s *server) parts(ctx context.Context, run string) (any, error) {
	if run == "" {
		return nil, wire.Errorf(wire.CodeBadRequest, "the id of the run is empty; leave it out for the transfers that somebody has made").WithField("run")
	}
	if _, err := s.Jobs.Run(ctx, run); err != nil {
		return nil, err
	}
	all, err := s.Transfers.Parts(ctx, run)
	views := make([]wire.Transfer, len(all))
	for i, t := range all {
		views[i] = s.transfer(t)
	}
	return views, err
}

// isPart reports whether a transfer is a part of a run, or fetches the copy of an edit. Those say how far it is, and a list of transfers would be full of
// them.
func isPart(t wire.Transfer) bool {
	return strings.HasPrefix(t.Origin, wire.RunOrigin) || strings.HasPrefix(t.Origin, wire.EditOrigin)
}

func (s *server) createTransfer(r *http.Request) (any, error) {
	var n wire.NewTransfer
	if err := decode(r, &n); err != nil {
		return nil, err
	}
	if err := speed.CheckLimit(n.SpeedLimit, wire.LeastUp, "speed_limit"); err != nil {
		return nil, err
	}
	t, err := s.Transfers.Create(r.Context(), n)
	return s.transfer(t), err
}

// oneTransfer makes the handler for a call that needs only an id and returns the transfer.
func (s *server) oneTransfer(call func(ctx context.Context, id string) (wire.Transfer, error)) func(*http.Request) (any, error) {
	return func(r *http.Request) (any, error) {
		t, err := call(r.Context(), r.PathValue("id"))
		return s.transfer(t), err
	}
}

func (s *server) removeTransfer(r *http.Request) (any, error) {
	return nil, s.Transfers.Remove(r.Context(), r.PathValue("id"))
}

func (s *server) clearTransfers(r *http.Request) (any, error) {
	removed, err := s.Transfers.Clear(r.Context())
	return wire.ClearedTransfers{Removed: removed}, err
}

func (s *server) transferItems(r *http.Request) (any, error) {
	q := r.URL.Query()
	list := func() (wire.TransferItems, error) {
		return s.Transfers.Items(r.Context(), r.PathValue("id"), wire.ItemState(q.Get("state")), q.Get("cursor"))
	}
	if q.Has("chosen") {
		if q.Get("chosen") != "true" || q.Has("state") {
			return nil, wire.Errorf(wire.CodeBadRequest, "chosen must be true, and without a state; leave it out for the files").WithField("chosen")
		}
		list = func() (wire.TransferItems, error) {
			return s.Transfers.Chosen(r.Context(), r.PathValue("id"), q.Get("cursor"))
		}
	}
	page, err := list()
	items := make([]wire.TransferItem, len(page.Items))
	for i, item := range page.Items {
		item.Error = s.reason(item.Error)
		items[i] = item
	}
	page.Items = items
	return page, err
}

func (s *server) trash(r *http.Request) (any, error) {
	q := r.URL.Query()
	var which wire.TrashFilter
	if q.Has("connection") {
		which.Connection = new(q.Get("connection"))
	}
	if q.Has("before") {
		before, err := time.Parse(time.RFC3339, q.Get("before"))
		if err != nil {
			return nil, wire.Errorf(wire.CodeBadRequest, "before must be a time such as 2026-12-23T10:00:00Z").WithField("before")
		}
		which.Before = &before
	}
	if q.Has("replaced") {
		// Another word could mean each of the two, and an erase takes what the list has shown.
		replaced := q.Get("replaced")
		if replaced != "true" && replaced != "false" {
			return nil, wire.Errorf(wire.CodeBadRequest, "replaced must be true for old versions or false for what was deleted; leave it out for both").WithField("replaced")
		}
		which.Replaced = new(replaced == "true")
	}
	if q.Has("transfer") {
		which.Transfer = new(q.Get("transfer"))
	}
	if q.Has("run") {
		which.Run = new(q.Get("run"))
	}
	if err := checkFilter(which); err != nil {
		return nil, err
	}
	page, err := s.Transfers.Trash(r.Context(), which, q.Get("cursor"))
	page.Entries = s.entries(page.Entries)
	return page, err
}

// entries returns entries of the trash without what a client must not see.
func (s *server) entries(all []wire.TrashEntry) []wire.TrashEntry {
	entries := make([]wire.TrashEntry, len(all))
	for i, e := range all {
		e.Problem = s.reason(e.Problem)
		entries[i] = e
	}
	return entries
}

// checkFilter refuses empty ids. The one of a transfer or a run can be unknown, because its things stay in the trash when it is
// removed from the list.
func checkFilter(which wire.TrashFilter) error {
	if which.Transfer != nil && *which.Transfer == "" {
		return wire.Errorf(wire.CodeBadRequest, "the id of the transfer is empty; leave it out for what all transfers have put into the trash").WithField("transfer")
	}
	if which.Run != nil && *which.Run == "" {
		return wire.Errorf(wire.CodeBadRequest, "the id of the run is empty; leave it out for what all runs have put into the trash").WithField("run")
	}
	return checkID(which.Connection)
}

// checkID refuses an empty id of a connection. A variable that a script has not set must not stand for all
// connections.
func checkID(id *string) error {
	if id != nil && *id == "" {
		return wire.Errorf(wire.CodeBadRequest, "the id of the connection is empty; leave it out for all connections").WithField("connection")
	}
	return nil
}

func (s *server) restoreTrash(r *http.Request) (any, error) {
	var chosen wire.RestoreTrash
	if err := decode(r, &chosen); err != nil {
		return nil, err
	}
	if len(chosen.IDs) == 0 {
		return nil, errNoEntry
	}
	t, err := s.Transfers.RestoreTrash(r.Context(), chosen.IDs)
	return s.transfer(t), err
}

var errNoEntry = wire.Errorf(wire.CodeBadRequest, "name at least one entry of the trash").WithField("ids")

// eraseTrash takes nothing for granted, because nobody can bring back what goes by mistake.
func (s *server) eraseTrash(r *http.Request) (any, error) {
	var chosen wire.EraseTrash
	if err := decodeWithoutNull(r, &chosen); err != nil {
		return nil, err
	}
	switch all := chosen.All; {
	case (chosen.IDs == nil) == (all == nil):
		return nil, wire.Errorf(wire.CodeBadRequest, "send either ids or all")
	case all == nil && len(chosen.IDs) == 0:
		return nil, errNoEntry
	case all != nil && all.Seen == "":
		return nil, wire.Errorf(wire.CodeBadRequest, "seen is missing; it comes with the totals of the trash that the user has seen").WithField("seen")
	case all != nil:
		if err := checkFilter(all.TrashFilter); err != nil {
			return nil, err
		}
	}
	t, err := s.Transfers.EraseTrash(r.Context(), chosen)
	return s.transfer(t), err
}

func (s *server) forgetTrash(r *http.Request) (any, error) {
	var chosen wire.ForgetTrash
	if err := decodeWithoutNull(r, &chosen); err != nil {
		return nil, err
	}
	switch {
	case (chosen.IDs == nil) == !chosen.Missing:
		return nil, wire.Errorf(wire.CodeBadRequest, "send either ids or missing")
	case !chosen.Missing && len(chosen.IDs) == 0:
		return nil, errNoEntry
	case !chosen.Missing && chosen.Connection != nil:
		return nil, wire.Errorf(wire.CodeBadRequest, "a connection goes only with missing").WithField("connection")
	}
	if err := checkID(chosen.Connection); err != nil {
		return nil, err
	}
	forgotten, err := s.Transfers.ForgetEntries(r.Context(), chosen)
	forgotten.Entries = s.entries(forgotten.Entries)
	return forgotten, err
}

// transfer is t as clients may see it.
func (s *server) transfer(t wire.Transfer) wire.Transfer {
	t.Sources, t.Folders = list(t.Sources), list(t.Folders)
	t.Warnings, t.Notes = s.redacted(t.Warnings), s.redacted(t.Notes)
	t.Reason = s.reason(t.Reason)
	return t
}

// reason filters an error that is part of an answer.
func (s *server) reason(e *wire.ErrorPayload) *wire.ErrorPayload {
	if e == nil {
		return nil
	}
	clean := *e
	clean.Message, clean.Details = s.clean(e.Message), e.Details.Cleaned(s.clean)
	return &clean
}

// list turns nil into an empty list, which JSON would otherwise send as null.
func list[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}
