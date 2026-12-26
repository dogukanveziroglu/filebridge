// Package connection creates, checks and deletes connections. It joins the store,
// the policy and rclone. See docs/design/engine.md, section 5.
package connection

import (
	"context"
	"crypto/rand"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// maxLabel is in characters. A label is shown in lists and becomes the name of a
// volume later, so it has to stay short.
const maxLabel = 100

// Runtime is the part of rcl.Runtime this package uses.
type Runtime interface {
	Prepare(ctx context.Context, draft store.Connection) (map[string]string, error)
	List(ctx context.Context, id, path string) (wire.Listing, error)
	Invalidate(id string)
	Answer(ctx context.Context, challengeID string, replace bool) error
}

// Catalog is the part of catalog.Catalog this package uses.
type Catalog interface {
	Provider(typ string) (wire.Provider, error)
	Validate(typ string, options map[string]string) error
}

// Queue is what this package needs to know about the transfers.
type Queue interface {
	// List returns all transfers.
	List(ctx context.Context) ([]wire.Transfer, error)
	// Unfinished says what the queue still has to do at the connection, as a text for the user, or ""
	// if that is nothing. The transfer can have been cancelled or removed.
	Unfinished(ctx context.Context, connection string) (what string, err error)
	// InTrash returns how many things are in the trash of the connection. Without the connection,
	// nobody can put them back.
	InTrash(ctx context.Context, connection string) (int, error)
	// ForgetTrash removes them from the list of the trash, and touches no file.
	ForgetTrash(ctx context.Context, connection string) error
}

// Service implements the connection routes of the API.
type Service struct {
	store   store.Store
	runtime Runtime
	catalog Catalog
	queue   Queue
	// hasLocal says whether the built-in connection exists. On Windows it does not
	// yet, because there is no single root folder.
	hasLocal bool
}

// New returns a Service.
func New(s store.Store, r Runtime, c Catalog, q Queue) *Service {
	return &Service{store: s, runtime: r, catalog: c, queue: q, hasLocal: runtime.GOOS != "windows"}
}

// List returns the built-in connection first, then the stored ones.
func (s *Service) List() ([]wire.Connection, error) {
	stored, err := s.store.Connections()
	if err != nil {
		return nil, err
	}
	list := make([]wire.Connection, 0, len(stored)+1)
	if s.hasLocal {
		list = append(list, local())
	}
	for _, c := range stored {
		list = append(list, s.view(c))
	}
	return list, nil
}

// Get returns one connection.
func (s *Service) Get(id string) (wire.Connection, error) {
	if s.isLocal(id) {
		return local(), nil
	}
	c, err := s.store.Connection(id)
	if err != nil {
		return wire.Connection{}, err
	}
	return s.view(c), nil
}

// Create validates, prepares and stores a connection. It does not test the
// connection, but a few providers sign in while they are being prepared.
func (s *Service) Create(ctx context.Context, n wire.NewConnection) (wire.Connection, error) {
	label, err := cleanLabel(n.Label)
	if err != nil {
		return wire.Connection{}, err
	}
	if strings.ContainsRune(n.Root, 0) {
		return wire.Connection{}, wire.Errorf(wire.CodeBadRequest, "the root path contains a NUL character").WithField("root")
	}
	if err := s.catalog.Validate(n.Type, n.Options); err != nil {
		return wire.Connection{}, err
	}
	// Preparing can use up a one-time code, so find out first whether the result can
	// be stored.
	if _, err := s.store.Connections(); err != nil {
		return wire.Connection{}, err
	}
	c := store.Connection{
		ID:        newID(),
		Label:     label,
		Type:      n.Type,
		Root:      n.Root,
		Options:   n.Options,
		CreatedAt: time.Now().UTC(),
	}
	if c.Options, err = s.runtime.Prepare(ctx, c); err != nil {
		return wire.Connection{}, err
	}
	if err := s.store.Add(c); err != nil {
		return wire.Connection{}, err
	}
	return s.view(c), nil
}

// Update gives a connection new values for the user name and for secrets, such as a password that
// was changed at the server. All other options say where the connection leads: with another address,
// the saved password would go to another server.
func (s *Service) Update(ctx context.Context, id string, change wire.ConnectionChange) (wire.Connection, error) {
	if s.isLocal(id) {
		return wire.Connection{}, wire.Errorf(wire.CodeBadRequest, "the built-in connection has no sign-in")
	}
	if len(change.Options) == 0 {
		return wire.Connection{}, wire.Errorf(wire.CodeBadRequest, "there is nothing to change").WithField("options")
	}
	c, err := s.store.Connection(id)
	if err != nil {
		return wire.Connection{}, err
	}
	classes := s.classes(c.Type)
	for name, value := range change.Options {
		if class, ok := classes[name]; !ok {
			return wire.Connection{}, wire.Errorf(wire.CodeOptionInvalid, "%s has no option %s", c.Type, name).WithField(name)
		} else if class != policy.Secret && !saysWho(c.Type, name) {
			return wire.Connection{}, wire.Errorf(wire.CodeOptionDenied, "only the user name and secrets can be changed; for another %s, add a new connection", name).WithField(name)
		} else if value == "" {
			return wire.Connection{}, wire.Errorf(wire.CodeOptionInvalid, "the new value of %s is empty", name).WithField(name)
		}
	}
	// Backends also save values that are in no form. Validate would not know them.
	whole := maps.Clone(c.Options)
	maps.DeleteFunc(whole, func(name, _ string) bool { return classes[name] == "" })
	maps.Copy(whole, change.Options)
	if err := s.catalog.Validate(c.Type, whole); err != nil {
		return wire.Connection{}, err
	}
	// The saved passwords are obscured already, and Prepare would do it once more.
	maps.DeleteFunc(whole, func(name, _ string) bool { return classes[name] == policy.Secret && change.Options[name] == "" })
	prepared, err := s.runtime.Prepare(ctx, store.Connection{ID: c.ID, Type: c.Type, Root: c.Root, Options: whole})
	if err != nil {
		return wire.Connection{}, err
	}
	// Only what is new, because rclone can have renewed something else meanwhile.
	maps.DeleteFunc(prepared, func(name, value string) bool { return c.Options[name] == value })
	if err := s.store.SetOptions(id, prepared); err != nil {
		return wire.Connection{}, err
	}
	s.runtime.Invalidate(id)
	return s.Get(id)
}

// saysWho reports whether an option names the one who signs in, and no server. ui/ has the same rule.
func saysWho(typ, name string) bool {
	switch name {
	case "user", "username", "email":
		return true
	case "account":
		return typ == "b2" // the id of the key; for Azure, the server is named after it
	}
	return false
}

// Delete removes a connection. The built-in one cannot be deleted, and neither can one that
// an unfinished transfer uses. Without the connection, nobody could delete a half-copied file
// at the server any more, or put back what is in the trash there, so only force leaves them behind.
func (s *Service) Delete(id string, force bool) error {
	if s.isLocal(id) {
		return wire.Errorf(wire.CodeBadRequest, "the built-in connection cannot be deleted")
	}
	// A transfer can also name a connection that is gone. That is not_found, not in_use.
	if _, err := s.store.Connection(id); err != nil {
		return err
	}
	if err := s.unused(id, force); err != nil {
		return err
	}
	if err := s.store.Delete(id); err != nil {
		return err
	}
	s.runtime.Invalidate(id)
	// Not before, because a connection that cannot be deleted keeps its trash.
	if err := s.queue.ForgetTrash(context.Background(), id); err != nil {
		return errors.Join(wire.Errorf(wire.CodeInternal, "the connection is deleted, but the list of the trash still names what was deleted there"), err)
	}
	return nil
}

// unused returns in_use if a transfer still needs the connection, or, without force, if something
// would stay behind there.
func (s *Service) unused(id string, force bool) error {
	ctx := context.Background() // reads only the engine's own database
	all, err := s.queue.List(ctx)
	if err != nil {
		return err
	}
	for _, t := range all {
		if t.State == wire.TransferFinished || t.State == wire.TransferCancelled {
			continue
		}
		uses := func(at wire.Location) bool { return at.Connection == id }
		if t.Target != nil && uses(*t.Target) || slices.ContainsFunc(t.Sources, uses) {
			err := wire.Errorf(wire.CodeInUse, "the transfer %s uses this connection; cancel it or wait for its end", t.ID)
			err.Details = &wire.Details{Transfer: t.ID}
			return err
		}
	}
	if force {
		return nil
	}
	what, err := s.queue.Unfinished(ctx, id)
	if err != nil {
		return err
	}
	if what != "" {
		return wire.Errorf(wire.CodeInUse, "%s", what)
	}
	inTrash, err := s.queue.InTrash(ctx, id)
	if err != nil || inTrash == 0 {
		return err
	}
	return wire.Errorf(wire.CodeInUse, "things that are in the trash of this connection: %d; without it, filebridge can neither put them back nor delete them for good", inTrash)
}

// Check opens the connection and lists its root.
func (s *Service) Check(ctx context.Context, id string) (wire.Check, error) {
	listing, err := s.Files(ctx, id, "")
	if err != nil {
		return wire.Check{}, err
	}
	return wire.Check{Complete: listing.Complete, Warnings: listing.Warnings}, nil
}

// Files lists one folder. The runtime checks the path, because the rules depend on
// the backend.
func (s *Service) Files(ctx context.Context, id, path string) (wire.Listing, error) {
	// Only ids of existing connections may reach rclone.
	if !s.isLocal(id) {
		if _, err := s.store.Connection(id); err != nil {
			return wire.Listing{}, err
		}
	}
	return s.runtime.List(ctx, id, path)
}

// Trust answers a challenge with wire.DecisionAccept or wire.DecisionReplace.
func (s *Service) Trust(ctx context.Context, challengeID, decision string) error {
	switch decision {
	case wire.DecisionAccept, wire.DecisionReplace:
		return s.runtime.Answer(ctx, challengeID, decision == wire.DecisionReplace)
	default:
		return wire.Errorf(wire.CodeBadRequest, "the decision must be %q or %q",
			wire.DecisionAccept, wire.DecisionReplace).WithField("decision")
	}
}

func (s *Service) isLocal(id string) bool { return s.hasLocal && id == wire.LocalID }

// local is the built-in connection to the user's own disk. It is not in the store. Its root is
// not the home folder of the user, because other disks and shared folders are outside of it.
func local() wire.Connection {
	return wire.Connection{
		ID:      wire.LocalID,
		Label:   "This computer",
		Type:    "local",
		Root:    "/",
		Options: map[string]wire.OptionValue{},
		BuiltIn: true,
		Home:    homeFolder(),
	}
}

// homeFolder returns the home folder of the user, relative to the root of the built-in
// connection. It is empty if the system does not say where that is.
func homeFolder() string {
	folder, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(folder) {
		return ""
	}
	return strings.TrimPrefix(filepath.Clean(folder), "/")
}

// view is c as clients may see it.
func (s *Service) view(c store.Connection) wire.Connection {
	classes := s.classes(c.Type)
	options := make(map[string]wire.OptionValue, len(c.Options))
	for name, value := range c.Options {
		options[name] = maskValue(classes[name], value)
	}
	return wire.Connection{
		ID:        c.ID,
		Label:     c.Label,
		Type:      c.Type,
		Root:      c.Root,
		Options:   options,
		CreatedAt: &c.CreatedAt,
	}
}

// classes returns the class of every option of a provider. It is empty for a
// provider that is gone, so that its connections can still be listed and deleted.
func (s *Service) classes(typ string) map[string]policy.Class {
	provider, err := s.catalog.Provider(typ)
	if err != nil {
		return nil
	}
	classes := make(map[string]policy.Class, len(provider.Fields))
	for _, f := range provider.Fields {
		class := policy.Class(f.Class)
		// A name can appear several times. If the classes differ, hide the value.
		if other, ok := classes[f.Name]; ok && other != class {
			class = policy.Secret
		}
		classes[f.Name] = class
	}
	return classes
}

// maskValue shows only values of classes that are known to be harmless. Backends
// also store values that no form mentions, such as session keys.
func maskValue(class policy.Class, value string) wire.OptionValue {
	switch class {
	case policy.Plain, policy.File:
		return wire.OptionValue{Value: value}
	case policy.URL:
		clean, password := policy.SplitURL(value)
		return wire.OptionValue{Value: clean, Set: password != ""}
	default:
		return wire.OptionValue{Set: value != ""}
	}
}

// cleanLabel removes surrounding spaces and checks the rest. Labels do not have to
// be unique, because the id identifies a connection.
func cleanLabel(label string) (string, error) {
	label = strings.TrimSpace(label)
	problem := ""
	switch {
	case label == "":
		problem = "a connection needs a label"
	case utf8.RuneCountInString(label) > maxLabel:
		problem = "the label is too long"
	case strings.ContainsFunc(label, unicode.IsControl):
		problem = "the label contains a control character"
	case strings.ContainsRune(label, utf8.RuneError):
		problem = "the label is not valid text"
	default:
		return label, nil
	}
	return "", wire.Errorf(wire.CodeBadRequest, "%s", problem).WithField("label")
}

// newID returns "c_" and 12 random base32 characters. rclone uses the id as the name
// of the remote.
func newID() string { return "c_" + strings.ToLower(rand.Text()[:12]) }
