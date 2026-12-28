// Package connection creates, checks and deletes connections. It joins the store,
// the policy and rclone. See docs/design/engine.md, section 5.
package connection

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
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
	// NewSetup begins to ask the questions of the provider of a new connection.
	NewSetup(ctx context.Context, c store.Connection) (Setup, error)
	// SetupAgain begins a new sign-in of a connection from the store. typed has the new values that somebody has entered.
	SetupAgain(ctx context.Context, c store.Connection, typed map[string]string) (Setup, error)
	List(ctx context.Context, id, path string) (wire.Listing, error)
	// Invalidate closes what is open of a connection, and of all that lead through it, and forgets a refused sign-in.
	Invalidate(id string)
	// Edit saves a change, see store.Store, and does the same.
	Edit(id string, change func(*store.Connection) error) error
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
	// Changed lets transfers go on that wait for the user to sign in again.
	Changed(connection string)
}

// Service implements the connection routes of the API.
type Service struct {
	// MayOpen, if set, refuses the path of a key file, see rcl.Config.
	MayOpen func(path string) error
	// LastUsed, if set, says when somebody has used a connection for the last time, or nil.
	LastUsed func(id string) *time.Time

	store   store.Store
	runtime Runtime
	catalog Catalog
	queue   Queue
	// hasLocal says whether the built-in connection exists. On Windows it does not
	// yet, because there is no single root folder.
	hasLocal bool
	readKey  func(path string) ([]byte, error) // of an SSH key; tests replace it
	drafts   drafts
	// saving is held while a connection is added, changed or deleted, so that none is saved whose way is just being deleted.
	saving sync.Mutex
}

// New returns a Service.
func New(s store.Store, r Runtime, c Catalog, q Queue) *Service {
	service := &Service{
		store: s, runtime: r, catalog: c, queue: q, hasLocal: runtime.GOOS != "windows",
		drafts: drafts{limits: defaultDraftLimits, byID: make(map[string]*draft)},
	}
	service.readKey = service.readKeyFile
	return service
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
	c, err := s.checked(n)
	if err != nil {
		return wire.Connection{}, err
	}
	c.ID, c.CreatedAt = newID(), time.Now().UTC()
	if c.Options, err = s.runtime.Prepare(ctx, c); err != nil {
		return wire.Connection{}, err
	}
	if err := s.add(c); err != nil {
		return wire.Connection{}, err
	}
	return s.view(c), nil
}

// add saves a new connection. Preparing it can have taken minutes, so its way has to be there still.
func (s *Service) add(c store.Connection) error {
	s.saving.Lock()
	defer s.saving.Unlock()
	if err := s.checkWay(c); err != nil {
		return err
	}
	return s.store.Add(c)
}

// checked returns a new connection without an id, once everything that nobody has to be asked for is right.
func (s *Service) checked(n wire.NewConnection) (store.Connection, error) {
	label, err := cleanLabel(n.Label)
	if err != nil {
		return store.Connection{}, err
	}
	if err := checkRoot(n.Type, n.Root); err != nil {
		return store.Connection{}, err
	}
	note, err := CleanNote(n.Options[store.NoteOption])
	if e, ok := errors.AsType[*wire.Error](err); ok {
		return store.Connection{}, e.WithField(store.NoteOption)
	}
	n.Options = maps.Clone(n.Options)
	delete(n.Options, store.NoteOption)
	if err := s.catalog.Validate(n.Type, n.Options); err != nil {
		return store.Connection{}, err
	}
	// Preparing can use up a one-time code, so find out first whether the result can
	// be stored.
	if _, err := s.store.Connections(); err != nil {
		return store.Connection{}, err
	}
	c := store.Connection{Label: label, Type: n.Type, Root: n.Root, Options: n.Options, Details: store.Details{Note: note}}
	return c, s.checkWay(c)
}

// checkRoot refuses a root that no connection of the type can have.
func checkRoot(typ, root string) error {
	if strings.ContainsRune(root, 0) {
		return wire.Errorf(wire.CodeBadRequest, "the root path contains a NUL character").WithField("root")
	}
	if root != "" && typ == onlyAWay {
		return wire.Errorf(wire.CodeBadRequest, "this connection has no folders, because it only leads to other servers; leave the root out").WithField("root")
	}
	return nil
}

// Update changes what a person has chosen for a connection, see details.go, and gives it new values for the user name and for
// secrets, such as a password that was changed at the server. All other options say where the connection leads: with another address,
// the saved password would go to another server.
func (s *Service) Update(ctx context.Context, id string, change wire.ConnectionChange) (wire.Connection, error) {
	if s.isLocal(id) {
		return wire.Connection{}, wire.Errorf(wire.CodeBadRequest, "the built-in connection cannot be changed")
	}
	if len(change.Options) == 0 {
		change.Options = nil
		if reflect.ValueOf(change).IsZero() {
			return wire.Connection{}, wire.Errorf(wire.CodeBadRequest, "there is nothing to change").WithField("options")
		}
	}
	c, err := s.store.Connection(id)
	if err != nil {
		return wire.Connection{}, err
	}
	if err := s.tidy(c.Type, &change); err != nil {
		return wire.Connection{}, err
	}
	var options map[string]string
	if change.Options != nil {
		if options, err = s.prepared(ctx, c, change.Options); err != nil {
			return wire.Connection{}, err
		}
	}
	if err := s.edit(id, change, options); err != nil {
		return wire.Connection{}, err
	}
	if change.Options != nil {
		s.signsInAnew(id)
	}
	return s.Get(id)
}

// setOptions returns a change that gives a connection new values for options.
func setOptions(values map[string]string) func(*store.Connection) error {
	return func(c *store.Connection) error {
		maps.Copy(c.Options, values)
		return nil
	}
}

// prepared returns new values for options of a saved connection in the form of the store.
func (s *Service) prepared(ctx context.Context, c store.Connection, values map[string]string) (map[string]string, error) {
	whole, err := s.changed(ctx, c, values, false)
	if err != nil {
		return nil, err
	}
	losesPassphrase := c.Options[keyPassphrase] != "" && whole[keyPassphrase] == ""
	if err := s.checkWay(c); err != nil {
		return nil, err
	}
	// The saved passwords are obscured already, and Prepare would do it once more.
	classes := s.classes(c.Type)
	maps.DeleteFunc(whole, func(name, _ string) bool { return classes[name] == policy.Secret && values[name] == "" })
	prepared, err := s.runtime.Prepare(ctx, store.Connection{ID: c.ID, Type: c.Type, Root: c.Root, Options: whole})
	if wire.CodeOf(err) == wire.CodeSetupRequired {
		return nil, wire.Errorf(wire.CodeSetupRequired,
			"%s asks something before it takes a new value, so this needs a new sign-in with the same values: POST /v1/drafts with the connection and these options", c.Type)
	}
	if err != nil {
		return nil, err
	}
	// Only what is new, because rclone can have renewed something else meanwhile.
	maps.DeleteFunc(prepared, func(name, value string) bool { return c.Options[name] == value })
	if losesPassphrase {
		prepared[keyPassphrase] = ""
	}
	return prepared, nil
}

// changed returns the options of a saved connection with new values. They must not lead it somewhere else, because transfers
// and the trash belong to it. A client id belongs to the sign-in, so it can only be new together with that.
func (s *Service) changed(ctx context.Context, c store.Connection, values map[string]string, signsIn bool) (map[string]string, error) {
	classes := s.classes(c.Type)
	for name, value := range values {
		if class, ok := classes[name]; !ok {
			return nil, wire.Errorf(wire.CodeOptionInvalid, "%s has no option %s", c.Type, name).WithField(name)
		} else if class != policy.Secret && !saysWho(c.Type, name) && !(signsIn && name == "client_id") {
			return nil, wire.Errorf(wire.CodeOptionDenied, "%s", cannotChange(c.Type, name)).WithField(name)
		} else if value == "" && name != keyPassphrase {
			return nil, wire.Errorf(wire.CodeOptionInvalid, "the new value of %s is empty", name).WithField(name)
		}
	}
	// Backends also save values that are in no form. Validate would not know them.
	whole := maps.Clone(c.Options)
	maps.DeleteFunc(whole, func(name, _ string) bool { return classes[name] == "" })
	maps.Copy(whole, values)
	if err := s.catalog.Validate(c.Type, whole); err != nil {
		return nil, err
	}
	if key := values["key_pem"]; key != "" && isOpen(PEM(key)) {
		delete(whole, keyPassphrase) // it belongs to the old key, and rclone uses none for a key that needs none
	} else if _, typed := values[keyPassphrase]; typed {
		if err := s.takesPassphrase(ctx, whole, c.Options[keyPassphrase] != ""); err != nil {
			return nil, err
		}
	}
	return whole, nil
}

// cannotChange says why an option of a saved connection stays as it is, and what helps.
func cannotChange(typ, name string) string {
	if name == store.NoteOption {
		return "the description is the note of the connection; change the note instead"
	}
	if signIn, _ := policy.SignInOf(typ); signIn.Browser && name == "client_id" {
		return "another client_id needs a new sign-in with it: POST /v1/drafts with the connection and these options"
	}
	return fmt.Sprintf("only the user name and secrets can be changed; for another %s, add a new connection", name)
}

// keyPassphrase is the option with the passphrase of an SSH key.
const keyPassphrase = "key_file_pass"

// takesPassphrase makes sure that a new passphrase opens the SSH key of a connection, and that it is used. If the key comes from
// the SSH agent, rclone does not read the key file, so that has to end. It must not end for a connection that has no other key,
// because nobody can turn it on again.
//
// rclone refuses a passphrase for a key that needs none. If somebody has taken it off the key, whatever they enter here takes
// the saved one away. hasOne says that there is one.
func (s *Service) takesPassphrase(ctx context.Context, options map[string]string, hasOne bool) error {
	refused := func(why string) error {
		return wire.Errorf(wire.CodeOptionInvalid, "%s; if the SSH agent has the key, give the passphrase to the agent with ssh-add, or add a new connection with the key file", why).
			WithField(keyPassphrase)
	}
	file, inOptions := options["key_file"], options["key_pem"] != ""
	if file == "" && !inOptions {
		return refused("this connection names no key file that the passphrase could open")
	}
	key, err := s.keyInTime(ctx, options)
	if wire.CodeOf(err) == wire.CodeRemoteTimeout {
		return err
	} else if err != nil {
		return refused(err.Error())
	}
	if isPublicHalf(key) {
		return refused("this connection names only the public half of its key, " + file)
	}
	switch open := isOpen(key); {
	case open && hasOne:
		delete(options, keyPassphrase)
	case open:
		return wire.Errorf(wire.CodeOptionInvalid, "the key of this connection needs no passphrase; to use it without one, add a new connection with the key file").
			WithField(keyPassphrase)
	case options[keyPassphrase] == "":
		return wire.Errorf(wire.CodeOptionInvalid, "the new value of %s is empty, but the key of this connection has a passphrase", keyPassphrase).WithField(keyPassphrase)
	default:
		if _, err := OpenKey(key, options[keyPassphrase]); err != nil {
			return err
		}
	}
	if agent, _ := strconv.ParseBool(options["key_use_agent"]); agent && !inOptions { // rclone reads key_pem with the agent too
		options["key_use_agent"] = "false"
	}
	return nil
}

// keyInTime is PrivateKey for a call. The file can lie on a disk that does not answer.
func (s *Service) keyInTime(ctx context.Context, options map[string]string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, keyLimit)
	defer cancel()
	var key []byte
	var err error
	done := make(chan struct{})
	go func() {
		defer close(done)
		key, err = PrivateKey(options, s.readKey)
	}()
	select {
	case <-done:
		return key, err
	case <-ctx.Done():
		return nil, wire.Errorf(wire.CodeRemoteTimeout, "the disk with the key file %s does not answer, so nothing was changed", options["key_file"]).WithField(keyPassphrase)
	}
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

// Delete removes a connection. The built-in one cannot be deleted, and neither can one through which others
// lead, or that an unfinished transfer uses. Without the connection, nobody could delete a half-copied file
// at the server any more, or put back what is in the trash there, so only force leaves them behind.
func (s *Service) Delete(id string, force bool) error {
	if s.isLocal(id) {
		return wire.Errorf(wire.CodeBadRequest, "the built-in connection cannot be deleted")
	}
	// A transfer can also name a connection that is gone. That is not_found, not in_use.
	if _, err := s.store.Connection(id); err != nil {
		return err
	}
	if err := s.remove(id, force); err != nil {
		return err
	}
	s.runtime.Invalidate(id)
	// Not before, because a connection that cannot be deleted keeps its trash.
	if err := s.queue.ForgetTrash(context.Background(), id); err != nil {
		return errors.Join(wire.Errorf(wire.CodeInternal, "the connection is deleted, but the list of the trash still names what was deleted there"), err)
	}
	return nil
}

// remove deletes a connection from the store, if nothing needs it.
func (s *Service) remove(id string, force bool) error {
	s.saving.Lock()
	defer s.saving.Unlock()
	if err := s.leadsNowhere(id); err != nil {
		return err
	}
	if err := s.unused(id, force); err != nil {
		return err
	}
	return s.store.Delete(id)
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
		c, err := s.store.Connection(id)
		if err == nil {
			err = HasFiles(c.Label, c.Type)
		}
		if err != nil {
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
		Groups:  []string{},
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
		options[name] = maskValue(classes[name], name, value)
	}
	v := wire.Connection{
		ID:         c.ID,
		Label:      c.Label,
		Type:       c.Type,
		Root:       c.Root,
		Options:    options,
		Note:       c.Note,
		Groups:     append([]string{}, c.Groups...),
		Start:      c.Start,
		DownloadTo: c.DownloadTo,
		Counts:     c.Type == "s3", // not for a wrapper over it, where filebridge cannot delete anything
		CreatedAt:  &c.CreatedAt,
	}
	if s.LastUsed != nil {
		v.UsedAt = s.LastUsed(c.ID)
	}
	return v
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
func maskValue(class policy.Class, name, value string) wire.OptionValue {
	switch class {
	case policy.Plain, policy.File, policy.Through:
		return wire.OptionValue{Value: value}
	case policy.URL:
		if policy.CheckLogin(name, value) != nil {
			return wire.OptionValue{Set: true} // nobody can tell its password from the rest, as in an import that cannot come
		}
		clean, password := policy.SplitURL(value)
		return wire.OptionValue{Value: clean, Set: password != ""}
	default:
		return wire.OptionValue{Set: value != ""}
	}
}

// cleanLabel removes surrounding spaces and checks the rest. Labels do not have to
// be unique, because the id identifies a connection.
func cleanLabel(label string) (string, error) {
	if strings.TrimSpace(label) == "" {
		return "", wire.Errorf(wire.CodeBadRequest, "a connection needs a label").WithField("label")
	}
	return cleanName("the label", "label", label, maxLabel)
}

// cleanName is cleanLabel for a name of up to so many characters. An error says what it is, and in which field.
func cleanName(what, field, name string, most int) (string, error) {
	name = strings.TrimSpace(name)
	problem := ""
	switch {
	case name == "":
		problem = "is empty"
	case utf8.RuneCountInString(name) > most:
		problem = fmt.Sprintf("is too long; it can have %d characters", most)
	case strings.ContainsFunc(name, unicode.IsControl):
		problem = "contains a control character"
	case strings.ContainsRune(name, utf8.RuneError):
		problem = "is not valid text"
	default:
		return name, nil
	}
	return "", wire.Errorf(wire.CodeBadRequest, "%s %s", what, problem).WithField(field)
}

// newID returns "c_" and 12 random base32 characters. rclone uses the id as the name
// of the remote.
func newID() string { return "c_" + strings.ToLower(rand.Text()[:12]) }
