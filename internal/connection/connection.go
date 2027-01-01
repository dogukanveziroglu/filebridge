// Package connection creates, checks and deletes connections. It joins the store,
// the policy and rclone. See docs/design/engine.md, section 5.
package connection

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/certificate"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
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
	// Edit saves a change and trusts the keys, see store.Store, and does the same.
	Edit(id string, keys []store.TrustedKey, change func(*store.Connection) error) error
	// KeysAt reads the key of an SSH connection's server at the address in options, without a sign-in there. If it is the one that the user
	// trusts at the address in c, it returns that key for the new address, and then those of the servers behind it. Otherwise, and without
	// an answer, there are none.
	KeysAt(ctx context.Context, c store.Connection, options map[string]string) []store.TrustedKey
	// KeysAdded ends open questions about servers whose keys were saved in another way.
	KeysAdded(addresses []string)
	Answer(ctx context.Context, challengeID string, replace bool) error
	// TakeBack forgets the certificates that the user has accepted for a connection. not_found: there are none.
	TakeBack(id string) error
	// Lenses says where the things of connections are that are built on others. It asks no server.
	Lenses() *lens.Table
	// TryPassword looks whether a password opens what is in a folder. It changes nothing there.
	TryPassword(ctx context.Context, n wire.NewLook) (wire.Look, error)
	// Encryption looks once more at the folder of a saved connection with its own password. It is "" for all that are not encrypted.
	Encryption(ctx context.Context, id string) (wire.LookState, error)
	// Recovery returns the passwords of an encrypted folder and the sheet for rclone. The connection need not be saved. bad_request: rclone
	// cannot write down the name of its folder. It asks no server.
	Recovery(c store.Connection) (wire.Recovery, error)
	// Obscure returns typed options in the form of the store. It asks no server.
	Obscure(typ string, typed map[string]string) (map[string]string, error)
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
	// Uses says what names a place in the connection.
	Uses(ctx context.Context, connection string) (wire.Uses, error)
	// Changed lets transfers go on that wait for the user to sign in again. behind are those that need the connection: what is built on it,
	// and the servers that are reached through it. They come together with it, so that nobody sends a wrong password for each of them.
	Changed(connection string, behind ...string)
	// Takes returns the id of a transfer that has not ended and takes one of some folders away, or something around it, or "", and which
	// folder that is. With orFills, it is also one that writes there or in it. So nobody builds a connection on a folder that is about to go. Its places are compared as those of
	// all connections that lead to the same server. The error is in_use if something is in the way that has no transfer to name, such as a
	// file that a program has saved and that was not sent yet.
	Takes(ctx context.Context, folders []wire.Location, orFills bool) (transfer string, folder wire.Location, err error)
}

// Service implements the connection routes of the API.
type Service struct {
	// MayOpen, if set, refuses the path of a key file, see rcl.Config.
	MayOpen func(path string) error
	// LastUsed, if set, says when somebody has used a connection for the last time, or nil.
	LastUsed func(id string) *time.Time
	// LastContact, if set, says what the server of a connection has said to the last use.
	LastContact func(id string) wire.Contact
	// Alone, if set, calls save while no transfer and no volume can begin to use a connection, with the ids of the volumes that show it.
	Alone func(id string, save func(volumes []string) error) error
	// Compared, if set, returns the ids of the jobs that have a side in a connection, also of comparisons that nobody has saved, and that of a
	// run that has not ended, or "". It is asked before a connection leads somewhere else: the memory of a job is about the files that were there.
	Compared func(ctx context.Context, id string) (jobs []string, run string, err error)
	// Names writes paths as rclone does. Without it, they stay as they are.
	Names Names
	// Vaults, if set, opens vaults of Cryptomator.
	Vaults Vaults
	// CanWriteVault reports whether the storage behind a vault supports changes.
	CanWriteVault func(id string) bool
	// VaultNameLimit checks the storage of a new vault and returns its encrypted name limit.
	VaultNameLimit func(ctx context.Context, folder wire.Location) (int, error)
	// HasDrives says that the built-in connection begins with a list of drives, as on Windows, and not with one root folder.
	HasDrives bool

	store   store.Store
	runtime Runtime
	catalog Catalog
	queue   Queue
	readKey func(path string) ([]byte, error) // of an SSH key; tests replace it
	drafts  drafts
	key     [32]byte // see where
	// saving is held while a connection is added, changed or deleted, so that none is saved whose way is just being deleted.
	saving sync.Mutex
	making map[string]bool // creations in progress, guarded by saving
}

// New returns a Service.
func New(s store.Store, r Runtime, c Catalog, q Queue) *Service {
	service := &Service{
		Names: sameNames{}, store: s, runtime: r, catalog: c, queue: q, HasDrives: names.HasDrives,
		drafts: drafts{limits: defaultDraftLimits, byID: make(map[string]*draft)},
	}
	service.readKey = service.readKeyFile
	rand.Read(service.key[:])
	return service
}

// List returns the built-in connection first, then the stored ones.
func (s *Service) List() ([]wire.Connection, error) {
	stored, err := s.store.Connections()
	if err != nil {
		return nil, err
	}
	list := make([]wire.Connection, 0, len(stored)+1)
	list = append(list, s.local())
	for _, c := range stored {
		list = append(list, s.view(c))
	}
	for i := range list {
		list[i].UsedBy = idsOf(needing(list[i].ID, stored))
	}
	return list, nil
}

// Get returns one connection.
func (s *Service) Get(id string) (wire.Connection, error) {
	if isLocal(id) {
		return s.withUsers(s.local()), nil
	}
	c, err := s.store.Connection(id)
	if err != nil {
		return wire.Connection{}, err
	}
	return s.withUsers(s.view(c)), nil
}

// withUsers adds the connections that need one. The disk of this computer must not wait for the store, and what needs it is not known then.
func (s *Service) withUsers(v wire.Connection) wire.Connection {
	if s.store.State() == store.Ready {
		if all, err := s.store.Connections(); err == nil {
			v.UsedBy = idsOf(needing(v.ID, all))
		}
	}
	return v
}

// Create validates, prepares and stores a connection. It does not test the
// connection, but a few providers sign in while they are being prepared.
func (s *Service) Create(ctx context.Context, n wire.NewConnection) (wire.Created, error) {
	if n.NewVault && n.Type != policy.Vault {
		return wire.Created{}, wire.Errorf(wire.CodeBadRequest, "new_vault is only for a vault of Cryptomator").WithField("new_vault")
	}
	if n.MakePassword {
		if n.Type != encrypted || n.Options[passwordOption] != "" || n.Options[secondOption] != "" {
			return wire.Created{}, wire.Errorf(wire.CodeBadRequest, "make_password is only for an encrypted folder, and not together with a password").WithField("make_password")
		}
		n.Options = passwords{first: makePassword()}.into(n.Options)
	}
	c, err := s.checked(n)
	if err != nil {
		return wire.Created{}, err
	}
	c.ID, c.CreatedAt = newID(), time.Now().UTC()
	switch {
	case c.Type == encrypted:
		return s.createEncrypted(ctx, c, n.MakePassword)
	case c.Type == policy.Vault:
		if n.NewVault {
			return s.newVault(ctx, c, n.Remember == nil || *n.Remember)
		}
		return s.createVault(ctx, c, n.Remember == nil || *n.Remember)
	case policy.Bases(c.Type) != nil: // without a password or a sign-in, so its options are saved as they were typed
	default:
		c.Options, err = s.runtime.Prepare(ctx, c)
	}
	if err == nil {
		err = s.add(&c, false, "")
	}
	if err != nil {
		return wire.Created{}, err
	}
	return wire.Created{Connection: s.withUsers(s.view(c))}, nil
}

// add saves a new connection and notes the time in it. Preparing it can have taken minutes, so its way has to be there still, and what was
// deleted there meanwhile was not encrypted, see lens.Table.Past. isNew is for an encrypted folder that has to be empty. lookedAt is the
// checksum of where the folder was in which a password was tried, or "": what is on the way there can lead to another server by now.
func (s *Service) add(c *store.Connection, isNew bool, lookedAt string) error {
	if isNew { // see saveOn
		if err := s.isFree(c.BuildsOn[0]); err != nil {
			return err
		}
	}
	return s.saveOn(c.BuildsOn, isNew, func() error {
		s.saving.Lock()
		defer s.saving.Unlock()
		if err := s.checkWay(*c); err != nil {
			return err
		}
		if err := s.checkBases(*c); err != nil {
			return err
		}
		if lookedAt != "" && lookedAt != s.where(store.Connection{Type: c.Type, BuildsOn: c.BuildsOn}) {
			return wire.Errorf(wire.CodeChanged, "The connection of “%s” leads to another server or user now. Look at the folder again.", s.nameOf(c.BuildsOn[0])).WithField("builds_on")
		}
		if isNew {
			if err := s.isFree(c.BuildsOn[0]); err != nil {
				return err
			}
		}
		c.CreatedAt = time.Now().UTC()
		return s.store.Add(*c)
	})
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
	for _, name := range slices.Sorted(maps.Keys(n.Options)) {
		if err := mayBePublic(n.Type, name, n.Options[name], n.MakePublic); err != nil {
			return store.Connection{}, err
		}
	}
	if err := s.tidy(n.Type, &wire.ConnectionChange{Start: &n.Start}); err != nil {
		return store.Connection{}, err
	}
	if err := s.catalog.Validate(n.Type, n.Options); err != nil {
		return store.Connection{}, err
	}
	// Preparing can use up a one-time code, so find out first whether the result can
	// be stored.
	if _, err := s.store.Connections(); err != nil {
		return store.Connection{}, err
	}
	c := store.Connection{Label: label, Type: n.Type, Root: n.Root, Options: n.Options, Details: store.Details{Note: note, Start: n.Start}, BuildsOn: n.BuildsOn}
	if err := s.checkBases(c); err != nil {
		return store.Connection{}, err
	}
	return c, s.checkWay(c)
}

// checkRoot refuses a root that no connection of the type can have.
func checkRoot(typ, root string) error {
	if strings.ContainsRune(root, 0) {
		return wire.Errorf(wire.CodeBadRequest, "the root path contains a NUL character").WithField("root")
	}
	if root != "" && policy.Bases(typ) != nil {
		return wire.Errorf(wire.CodeOptionInvalid, "this connection begins at the folder on which it is built; leave the root out").WithField("root")
	}
	if root != "" && typ == onlyAWay {
		return wire.Errorf(wire.CodeBadRequest, "this connection has no folders, because it only leads to other servers; leave the root out").WithField("root")
	}
	return nil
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
		return wire.Errorf(wire.CodeOptionInvalid, "%s; if the SSH agent has the key, give the passphrase to the agent with ssh-add, or enter the key file too", why).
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
		return wire.Errorf(wire.CodeOptionInvalid, "the key of this connection needs no passphrase, so leave it out").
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

// saysWho reports whether an option names the one who signs in, and no server. ui/ has the same rule for those that are no secrets.
func saysWho(typ, name string) bool {
	switch name {
	case "user", "username", "email", "apple_id":
		return true
	case "account":
		return typ == "b2" // the id of the key; for Azure, the server is named after it
	case "permanent_token":
		return typ == "filefabric" // nothing else says whose session it is
	case "api_key":
		return typ == "shade" // the same
	}
	return false
}

// User returns the names with which somebody signs in with a connection, as clients may see them, or "" if none of its options says that. Another one can
// have other files at the same paths.
func (s *Service) User(c store.Connection) string {
	classes, defaults := s.classes(c.Type), s.defaults(c.Type)
	var all []string
	for _, name := range slices.Sorted(maps.Keys(classes)) {
		class, value := classes[name], cmp.Or(c.Options[name], defaults[name])
		switch {
		case class == policy.URL:
			value = policy.UserIn(value)
		case saysWho(c.Type, name) && policy.WrittenBack(c.Type, name) == policy.ByUser: // the others come with the first sign-in
			value = maskValue(class, name, value).Value
		default:
			continue
		}
		if value != "" {
			all = append(all, value)
		}
	}
	return strings.Join(all, ", ")
}

// Delete removes a connection. The built-in one cannot be deleted, and neither can one through which others
// lead, or that an unfinished transfer uses. Without the connection, nobody could delete a half-copied file
// at the server any more, or put back what is in the trash there, so only force leaves them behind.
func (s *Service) Delete(id string, force bool) error {
	if isLocal(id) {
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
	if s.making[id] {
		return wire.Errorf(wire.CodeInUse, "wait until filebridge has finished creating this vault")
	}
	if !force {
		c, err := s.store.Connection(id)
		if err != nil {
			return err
		}
		if len(c.Vault.Pending) != 0 {
			problem := wire.Errorf(wire.CodeInUse, "creation of this vault is unfinished. Removing the connection leaves the files in place and loses the ability to finish creating it")
			problem.Details = &wire.Details{Connection: id}
			return problem
		}
	}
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
	state, err := s.runtime.Encryption(ctx, id)
	if err != nil {
		return wire.Check{}, err
	}
	return wire.Check{Complete: listing.Complete, Warnings: listing.Warnings, Encryption: state}, nil
}

// Files lists one folder. The runtime checks the path, because the rules depend on
// the backend.
func (s *Service) Files(ctx context.Context, id, path string) (wire.Listing, error) {
	// Only ids of existing connections may reach rclone.
	if !isLocal(id) {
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

// Distrust forgets the certificates that the user has accepted for a connection. What is on its way ends as it began.
func (s *Service) Distrust(id string) error {
	if isLocal(id) {
		return wire.Errorf(wire.CodeNotFound, "nobody has accepted a certificate for this computer")
	}
	return s.runtime.TakeBack(id)
}

func isLocal(id string) bool { return id == wire.LocalID }

// local is the built-in connection to the user's own disk. It is not in the store. Its root is
// not the home folder of the user, because other disks and shared folders are outside of it. With
// drives it has none, and a path as people write it is one of the connection.
func (s *Service) local() wire.Connection {
	root := "/"
	if s.HasDrives {
		root = ""
	}
	home, _ := s.homeFolder()
	return wire.Connection{
		ID:       wire.LocalID,
		Label:    lens.LocalLabel,
		Type:     "local",
		Root:     root,
		Options:  map[string]wire.OptionValue{},
		Groups:   []string{},
		BuiltIn:  true,
		Can:      []string{},
		Home:     home,
		BuildsOn: []wire.Reference{},
		UsedBy:   []string{},
		Servers:  []string{wire.LocalID},

		Certificates: []wire.Certificate{},
	}
}

// homeFolder returns the home folder of the user, relative to the root of the built-in
// connection. ok is false if the system does not say where that is, or if it is on no disk of this
// computer, as in some offices with Windows.
func (s *Service) homeFolder() (home string, ok bool) {
	folder, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(folder) {
		return "", false
	}
	return names.InBuiltIn(filepath.Clean(folder), s.HasDrives)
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
		Where:      s.whereWith(c, classes),
		Can:        can(c),
		Address:    s.addressOf(c),
		CreatedAt:  &c.CreatedAt,
		BuildsOn:   append([]wire.Reference{}, c.BuildsOn...),
		UsedBy:     []string{}, // see withUsers
		Servers:    []string{},

		Certificates: []wire.Certificate{},
	}
	delete(options, store.AsksOption) // which is no option for people
	v.AsksPerson = c.Options[store.AsksOption] != ""
	for _, accepted := range c.Certificates {
		v.Certificates = append(v.Certificates, certificate.DescribeStored(accepted.Content, accepted.Address, accepted.AcceptedAt))
	}
	for _, server := range s.serversOf(c, "", 0) {
		v.Servers = append(v.Servers, server.ID)
		v.Counts = v.Counts || server.Type == "s3" // through a union nothing can be deleted, and that has its files itself
	}
	if v.Counts && s.isInVault(c, 0) { // where nothing can be deleted either, and a folder is one like on a disk
		v.Counts = false
	}
	if c.Type == policy.Vault {
		v.Vault = &wire.Vault{Locked: s.Vaults != nil && s.Vaults.IsLocked(c), Remembered: c.Options[passwordOption] != "", Pending: len(c.Vault.Pending) != 0}
		if !v.Vault.Locked && s.CanWriteVault != nil && s.CanWriteVault(c.ID) {
			v.Can = append(v.Can, wire.CanVaultWrite)
		}
	}
	if s.LastUsed != nil {
		v.UsedAt = s.LastUsed(c.ID)
	}
	if s.LastContact != nil {
		v.Contact = s.LastContact(c.ID)
	}
	return v
}

// can implements wire.Connection.Can. Through a wrapper such as an encrypted folder, a link would lead to a file that nobody can read. And
// without a key, nobody can sign one.
func can(c store.Connection) []string {
	if c.Type == "s3" && c.Options["access_key_id"] != "" {
		return []string{wire.CanLinks}
	}
	return []string{}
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

// defaults returns the values that count for options that nobody has set, but for those that depend on another option.
func (s *Service) defaults(typ string) map[string]string {
	provider, err := s.catalog.Provider(typ)
	if err != nil {
		return nil
	}
	defaults := make(map[string]string, len(provider.Fields))
	for _, f := range provider.Fields {
		if other, ok := defaults[f.Name]; ok && other != f.Default {
			f.Default = ""
		}
		defaults[f.Name] = f.Default
	}
	return defaults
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
