package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/chacha20poly1305"

	"github.com/dogukanveziroglu/filebridge/internal/vault"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	fileName = "connections.sealed"
	backup   = ".bak"
)

// cleanUpLimit is for deleting a key that was made for nothing.
const cleanUpLimit = 5 * time.Second

// patience is how long a call waits for the vault. It is short, because a person may have to
// type a password first, and the caller has to be able to say so. Tests change it.
var patience = 3 * time.Second

// moment is how long Open waits. An open vault answers in that time, and if a window asks for
// a password, the engine can soon tell the user why. Tests change it.
var moment = 500 * time.Millisecond

// KeyFileWarning is shown for as long as the key of a store is in a file.
func KeyFileWarning(path string) string {
	return fmt.Sprintf("The key of the store is in the file %s, which is not encrypted. Whoever can read this file and the engine's folder can read all passwords.", path)
}

// errWaiting is the answer while the vault has not given the key yet.
var errWaiting = wire.Errorf(wire.CodeStoreLocked,
	"the system has not given out the key of the store yet. If a window asks for the password of your keyring or keychain, enter it and try again")

// Config says where a sealed store is and who keeps its key.
type Config struct {
	// Dir is the engine's config folder. Only the engine that holds its lock may use it.
	Dir string
	// KeyFiles has keys in plain files. The name of such a key is the full path of its file.
	KeyFiles vault.Source
	// Vault is the vault of the operating system. If there is no store yet, one is created
	// with its key in there.
	Vault vault.Source
	// WithoutSecrets returns the options that the backup copy may keep of a deleted
	// connection. Without it, the copy keeps none.
	WithoutSecrets func(Connection) map[string]string
	// InitCommand is the command that creates a store with a key file, for texts to the user.
	InitCommand string
}

// Sealed is the Store in an encrypted file. It can be opened at any time: as long as it is
// not Ready, every use looks at the file and asks for the key again. A file that cannot be
// opened is never changed.
type Sealed struct {
	cfg     Config
	path    string
	running context.Context // ends with Close
	stop    context.CancelFunc
	ready   chan struct{} // closed when the store is open; then it stays open

	// saving is held while the file is written, which can take long on a slow disk.
	saving sync.Mutex
	closed bool // guarded by saving; from then on, the file belongs to the next engine
	// failed has the checksums of the versions that could not be saved since the last success.
	// One of them can be in the file all the same. It is guarded by saving.
	failed [][sha256.Size]byte

	mu      sync.Mutex // guards the rest; never held while a file is written or a key is read
	attempt *attempt   // nil if none is running
	opened
}

// opened is the result of an attempt.
type opened struct {
	problem *wire.Error // why the store cannot be used; nil when it is ready
	keyFile string      // the path of the key file, if the store has one
	content *Memory     // replaced by every change, never changed itself
	box     box
	file    []byte // what we have read or written last
}

// attempt opens the store. It can take as long as a person needs to unlock the vault.
type attempt struct {
	done    chan struct{}
	patient context.Context // calls wait for the attempt until it ends
}

// wait returns whether the attempt has ended before ctx.
func (a *attempt) wait(ctx context.Context) bool {
	select {
	case <-a.done:
	case <-ctx.Done():
	}
	select { // again, because with both of them the first one takes any
	case <-a.done:
		return true
	default:
		return false
	}
}

// Open opens the store in cfg.Dir. State and Warnings tell the result. If that takes more
// than a moment, or when ctx ends, Open returns and the attempt goes on.
func Open(ctx context.Context, cfg Config) *Sealed {
	s := &Sealed{cfg: cfg, path: filepath.Join(cfg.Dir, fileName), ready: make(chan struct{})}
	s.running, s.stop = context.WithCancel(context.Background())
	s.problem = errWaiting
	s.mu.Lock()
	a := s.try()
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, moment)
	defer cancel()
	a.wait(ctx)
	return s
}

// Create makes an empty store whose key is at source under the given name. A key that exists
// there is used, otherwise a new one is made. It fails if there is a store already.
func Create(ctx context.Context, dir string, source vault.Source, name string) error {
	return (&Sealed{path: filepath.Join(dir, fileName)}).create(ctx, source, name)
}

// State implements Store.
func (s *Sealed) State() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.problem == nil {
		return Ready
	}
	switch s.problem.Code {
	case wire.CodeStoreUninitialised:
		return Uninitialised
	case wire.CodeStoreLocked:
		return Locked
	case wire.CodeStoreWrongKey:
		return WrongKey
	default:
		return Damaged
	}
}

// Opened returns a channel that is closed as soon as the store is Ready, which it then stays.
// Waiting for it asks nobody for the key.
func (s *Sealed) Opened() <-chan struct{} { return s.ready }

// lookAgain is how often Watch looks. Tests change it.
var lookAgain = 5 * time.Second

// Watch opens the store when its key can be read without a question to the user, such as after he has unlocked his keyring for another program, or
// has mounted the disk with the key file. Otherwise nobody would notice that before the next use. It returns when the store is open, or when ctx ends.
func (s *Sealed) Watch(ctx context.Context) {
	wasOpen := false // a vault that was open and has not given out the key has asked somebody who refused, and is not asked again
	for {
		s.mu.Lock()
		a := s.attempt
		s.mu.Unlock()
		if a != nil && a.wait(ctx) {
			wasOpen = s.isKeyThere(ctx)
		}
		select {
		case <-s.ready:
			return
		case <-ctx.Done():
			return
		case <-time.After(lookAgain):
		}
		isOpen := s.isKeyThere(ctx)
		if isOpen && !wasOpen {
			_, _ = s.use() // the state says how it went
		}
		wasOpen = isOpen
	}
}

// isKeyThere reports whether a try to open the store would ask nobody. It is false for a store that has its key and cannot be used all the same.
func (s *Sealed) isKeyThere(ctx context.Context) bool {
	if state := s.State(); state != Locked && state != Uninitialised {
		return false
	}
	slots := []slot{{}} // without a store, one is made with its key in the vault
	if s.cfg.Vault != nil {
		slots[0].Source = s.cfg.Vault.Kind()
	}
	file, err := read(s.path)
	if err == nil {
		var f sealedFile
		if f, err = parse(file); err == nil {
			slots = f.Slots
		}
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false
	}
	for _, slot := range slots {
		if s.cfg.KeyFiles != nil && slot.Source == s.cfg.KeyFiles.Kind() {
			if _, err := os.Stat(slot.Name); err == nil {
				return true
			}
		}
		looker, canLook := s.cfg.Vault.(vault.Looker)
		if canLook && slot.Source == s.cfg.Vault.Kind() && looker.IsOpen(ctx) {
			return true
		}
	}
	return false
}

// Warnings returns what the user has to know about the store, for GET /v1/engine.
func (s *Sealed) Warnings() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var warnings []string
	if s.keyFile != "" {
		warnings = append(warnings, KeyFileWarning(s.keyFile))
	}
	if s.problem != nil {
		warnings = append(warnings, "Connections cannot be used: "+s.problem.Message)
	}
	return warnings
}

// KeyFile returns the full path of the file with the key of the store. It is empty if the key is
// somewhere else, or if nobody could read the store yet.
func (s *Sealed) KeyFile() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.keyFile
}

// Connections implements Store.
func (s *Sealed) Connections() ([]Connection, error) {
	content, err := s.use()
	if err != nil {
		return nil, err
	}
	return content.Connections()
}

// Connection implements Store.
func (s *Sealed) Connection(id string) (Connection, error) {
	if id == wire.LocalID || strings.ContainsAny(id, `/\`) {
		// The user's own disk must not have to wait for the vault. It is built in and never
		// stored, but rclone looks for its options here, and also asks whether the path of a
		// folder is the name of a connection.
		return Connection{}, notFound(id)
	}
	content, err := s.use()
	if err != nil {
		return Connection{}, err
	}
	return content.Connection(id)
}

// TrustedKey implements Store.
func (s *Sealed) TrustedKey(address string) (key TrustedKey, found bool, err error) {
	content, err := s.use()
	if err != nil {
		return TrustedKey{}, false, err
	}
	return content.TrustedKey(address)
}

// Add implements Store.
func (s *Sealed) Add(c Connection) error {
	return s.change(func(m *Memory) error { return m.Add(c) }, (*Memory).clone)
}

// AddAll implements Store.
func (s *Sealed) AddAll(connections []Connection, keys []TrustedKey) error {
	return s.change(func(m *Memory) error { return m.AddAll(connections, keys) }, (*Memory).clone)
}

// Trust implements Store.
func (s *Sealed) Trust(key TrustedKey) error {
	return s.change(func(m *Memory) error { return m.Trust(key) }, (*Memory).clone)
}

// Delete implements Store. The copy keeps the connection without its secrets and its note, so that a
// mistake can be undone by entering them again.
func (s *Sealed) Delete(id string) error {
	return s.change(func(m *Memory) error { return m.Delete(id) }, func(old *Memory) *Memory { return s.without(old, id) })
}

// without returns a copy of old in which one connection has no secrets and no note. People write secrets into notes too. A settled password
// stays, see Store.Delete.
func (s *Sealed) without(old *Memory, id string) *Memory {
	stripped := old.clone()
	c := stripped.connections[id]
	c.Vault = Vault{} // whoever has these files can try passphrases
	if c.Note = ""; !c.Settled {
		c.Options = s.withoutSecrets(c)
	}
	stripped.connections[id] = copyConnection(c)
	return stripped
}

func (s *Sealed) withoutSecrets(c Connection) map[string]string {
	if s.cfg.WithoutSecrets == nil {
		return nil
	}
	return s.cfg.WithoutSecrets(copyConnection(c))
}

// Edit implements Store.
func (s *Sealed) Edit(id string, keys []TrustedKey, change func(*Connection) error) error {
	loses := false
	return s.change(func(m *Memory) error {
		old, err := m.Connection(id)
		if err != nil {
			return err
		}
		if err := m.Edit(id, keys, change); err != nil {
			return err
		}
		now, err := m.Connection(id)
		loses = s.loses(old, now)
		return err
	}, func(old *Memory) *Memory {
		if loses {
			return s.without(old, id)
		}
		return old.clone()
	})
}

// loses reports whether a change has taken something away that must not stay in the backup copy: a secret, or the text of a note. For a
// secret with a new value the copy keeps the old one, so that a mistake can be undone.
func (s *Sealed) loses(old, now Connection) bool {
	if old.Note != "" && now.Note != old.Note {
		return true
	}
	harmless, isHarmless := s.withoutSecrets(old), s.withoutSecrets(now)
	for name, value := range old.Options {
		// An address can also be there without its password.
		if value != "" && isHarmless[name] == now.Options[name] && harmless[name] != value {
			return true
		}
	}
	return false
}

// Settle implements Store. Like SetOption, it is no change by the user.
func (s *Sealed) Settle(c Connection) error {
	now, err := s.Connection(c.ID)
	if err == nil && now.Settled && maps.Equal(now.Options, c.Options) {
		return nil // or every engine would write the file once more
	}
	return s.change(func(m *Memory) error { return m.Settle(c) }, nil)
}

// KeepVault implements Store.
func (s *Sealed) KeepVault(id string, change func(*Vault)) error {
	return s.change(func(m *Memory) error { return m.KeepVault(id, change) }, nil)
}

// SetOption implements Store. It is no change by the user, so it leaves the copy alone: a
// token that is renewed every hour would soon push out the useful version.
func (s *Sealed) SetOption(id, name, value string) error {
	return s.change(func(m *Memory) error { return m.SetOption(id, name, value) }, nil)
}

// DeleteOption implements Store.
func (s *Sealed) DeleteOption(id, name string) error {
	return s.change(func(m *Memory) error { return m.DeleteOption(id, name) }, nil)
}

// Close implements Store. Nothing is written after it.
func (s *Sealed) Close() error {
	s.stop()
	s.saving.Lock()
	s.closed = true
	s.saving.Unlock()

	// An attempt that is still running stops waiting now, and deletes a key that it has made
	// for nothing.
	s.mu.Lock()
	a := s.attempt
	s.mu.Unlock()
	if a != nil {
		ctx, cancel := context.WithTimeout(context.Background(), cleanUpLimit)
		defer cancel()
		a.wait(ctx)
	}
	return nil
}

// change saves a changed version of the content, and only then uses it. If copyOf is set,
// what it makes of the old version goes into the backup copy first.
func (s *Sealed) change(apply func(*Memory) error, copyOf func(old *Memory) *Memory) error {
	if _, err := s.use(); err != nil {
		return err
	}
	s.saving.Lock()
	defer s.saving.Unlock()
	if s.closed {
		return wire.Errorf(wire.CodeEngineStopping, "the engine is stopping")
	}
	s.mu.Lock()
	now := s.opened // it stays as it is, because only the holder of saving replaces it
	s.mu.Unlock()

	next := now.content.clone()
	if err := apply(next); err != nil {
		return err
	}
	var old *Memory
	if copyOf != nil {
		old = copyOf(now.content)
	}
	file, err := s.save(now, next, old)
	if err != nil {
		return wire.Errorf(wire.CodeStoreSaveFailed, "the change could not be saved: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.content, s.file = next, file
	return nil
}

// save writes the backup copy, if there is one to write, and then the file. After an error,
// the file is as it was, or the error says that this is not certain.
func (s *Sealed) save(now opened, next, old *Memory) ([]byte, error) {
	if err := s.checkOurs(now); err != nil {
		return nil, err
	}
	replace := func(tmp, path string) error {
		// Again, because writing can take long.
		if err := s.checkOurs(now); err != nil {
			return err
		}
		return os.Rename(tmp, path)
	}
	file, err := now.box.seal(next)
	if err != nil {
		return nil, err
	}
	if old != nil {
		saved, err := now.box.seal(old)
		if err == nil {
			err = put(s.path+backup, saved, os.Rename)
		}
		if err != nil {
			return nil, err
		}
	}
	if err := put(s.path, file, replace); err != nil {
		// If only the sync of the folder has failed, the new file is there already. The
		// caller will hear that the change does not exist, so take it back.
		s.failed = append(s.failed, sha256.Sum256(file))
		if there, unreadable := read(s.path); unreadable != nil || bytes.Equal(there, file) {
			if back := put(s.path, now.file, replace); back != nil {
				err = fmt.Errorf("%w. Going back to the old version has failed too, so the change may be there after a restart: %w", err, back)
			}
		}
		return nil, err
	}
	s.failed = nil
	return file, nil
}

// checkOurs returns an error if another program has changed the file. The caller holds saving.
func (s *Sealed) checkOurs(now opened) error {
	file, err := read(s.path)
	switch {
	case errors.Is(err, fs.ErrNotExist): // we still have everything that was in it
		return nil
	case err != nil:
		return err
	case bytes.Equal(file, now.file) || slices.Contains(s.failed, sha256.Sum256(file)):
		return nil
	}
	return fmt.Errorf("another program has changed %s; restart the engine to use the changed file", s.path)
}

// use returns the content. If the store is not ready, it tries to open it once more.
func (s *Sealed) use() (*Memory, error) {
	s.mu.Lock()
	if s.problem == nil {
		defer s.mu.Unlock()
		return s.content, nil
	}
	a := s.attempt
	if a == nil {
		a = s.try()
	}
	s.mu.Unlock()

	if !a.wait(a.patient) {
		return nil, errWaiting
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.problem != nil {
		return nil, s.problem
	}
	return s.content, nil
}

// try starts an attempt. The caller holds mu.
func (s *Sealed) try() *attempt {
	a := &attempt{done: make(chan struct{})}
	patient, impatient := context.WithTimeout(s.running, patience)
	a.patient = patient
	s.attempt = a
	go func() {
		defer impatient()
		// Without a time limit: a second question behind one that nobody has answered can
		// block GNOME Keyring for all programs once the user refuses the first.
		result := s.open(s.running)
		s.mu.Lock()
		defer s.mu.Unlock()
		s.attempt, s.opened = nil, result
		close(a.done)
		if result.problem == nil {
			close(s.ready)
		}
	}()
	return a
}

// open reads the file and creates it before if there is none.
func (s *Sealed) open(ctx context.Context) opened {
	file, err := read(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		if problem := s.createInVault(ctx); problem != nil {
			return opened{problem: problem}
		}
		file, err = read(s.path)
	}
	if err != nil {
		return opened{problem: wire.Errorf(wire.CodeStoreDamaged, "the store cannot be read, and it was not changed: %w", err)}
	}
	f, err := parse(file)
	if err != nil {
		return opened{problem: s.damaged(err)}
	}

	result := opened{file: file}
	for _, slot := range f.Slots {
		if s.cfg.KeyFiles != nil && slot.Source == s.cfg.KeyFiles.Kind() {
			result.keyFile = slot.Name
		}
	}
	for _, slot := range f.Slots {
		var dataKey []byte
		if dataKey, result.problem = s.unlock(ctx, slot); result.problem != nil {
			continue // the next one may work
		}
		if result.content, err = f.open(dataKey); err != nil {
			result.problem = s.damaged(err)
		}
		result.box = box{dataKey: dataKey, slots: f.Slots}
		break
	}
	return result
}

// unlock gets the key of a slot from its source and opens the slot.
func (s *Sealed) unlock(ctx context.Context, slot slot) ([]byte, *wire.Error) {
	source, place := s.cfg.Vault, vaultName(slot.Source)
	inFile := s.cfg.KeyFiles != nil && slot.Source == s.cfg.KeyFiles.Kind()
	if inFile {
		source, place = s.cfg.KeyFiles, "the file "+slot.Name
	}
	if source == nil || source.Kind() != slot.Source {
		return nil, wire.Errorf(wire.CodeStoreLocked, "the key of the store is in %s, which this computer does not have", place)
	}
	protected, isProtected := source.(protectedFiles)
	if isProtected {
		place = "the file " + protected.Path(slot.Name)
	}
	key, err := source.Get(ctx, slot.Name)
	switch {
	case err == nil:
	case isProtected:
		return nil, s.unopened(err, place)
	case errors.Is(err, vault.ErrNotFound) && inFile:
		return nil, wire.Errorf(wire.CodeStoreLocked, "the key file %s does not exist. Put it back and try again. %s", slot.Name, s.lostKeyHint())
	case errors.Is(err, vault.ErrNotFound):
		return nil, wire.Errorf(wire.CodeStoreLocked, "the key of the store is missing: %s has no entry of filebridge with the name %s. Put it back and try again. %s", place, slot.Name, s.lostKeyHint())
	case errors.Is(err, vault.ErrLocked):
		return nil, wire.Errorf(wire.CodeStoreLocked, "the key of the store is in %s, which is locked or has refused access. Unlock it and try again", place)
	case errors.Is(err, vault.ErrUnavailable):
		return nil, wire.Errorf(wire.CodeStoreLocked, "the key of the store is in %s, which does not answer. That is so as long as nobody has signed in to the desktop. Sign in, or start it: filebridge asks again by itself, and at once if somebody needs a connection", place)
	default:
		return nil, wire.Errorf(wire.CodeStoreLocked, "cannot get the key of the store: %w", err)
	}
	dataKey, err := slot.open(key)
	switch err {
	case nil:
		return dataKey, nil
	case errWrongKey:
		return nil, wire.Errorf(wire.CodeStoreWrongKey, "the key in %s does not fit the store %s. Put the right key back and try again; the store was not changed", place, s.path)
	default:
		return nil, s.damaged(err)
	}
}

// protectedFiles is the vault of Windows, which has the key in a file that only Windows can open.
type protectedFiles interface{ Path(name string) string }

// thisSignIn says why Windows has no keys for somebody whose name it knows.
const thisSignIn = "That is so for a program that was started without your Windows password, for example over SSH with a key, or by a task that runs without your password. Start the engine where you have signed in with your password, and try again"

// unopened explains why the vault of Windows does not give out a key. place is the file that has it.
func (s *Sealed) unopened(err error, place string) *wire.Error {
	switch {
	case errors.Is(err, vault.ErrNotFound):
		return wire.Errorf(wire.CodeStoreLocked, "the key of the store is missing: %s does not exist. Put it back and try again. %s", place, s.lostKeyHint())
	case errors.Is(err, vault.ErrLocked):
		return wire.Errorf(wire.CodeStoreLocked, "Windows does not open the key of the store in %s now. %s", place, thisSignIn)
	case errors.Is(err, vault.ErrLost):
		return wire.Errorf(wire.CodeStoreLocked, "Windows does not open the key of the store in %s for you any more. That is so after an administrator has reset your Windows password, "+
			"and for a file from another computer or of another user. The store was not changed. If your password was reset, give it back its old value, sign in with that and start the engine there; after that you can change it yourself. %s", place, s.lostKeyHint())
	default:
		return wire.Errorf(wire.CodeStoreLocked, "cannot get the key of the store: %w. If you have a copy of that file, put it back and try again. %s", err, s.lostKeyHint())
	}
}

// lostKeyHint is for a key that is gone, which happens when a keyring was reset.
func (s *Sealed) lostKeyHint() string {
	files := s.path
	if _, err := os.Lstat(s.path + backup); err == nil {
		files += " and " + s.path + backup
	}
	return fmt.Sprintf("If the key is lost, nobody can open the saved connections any more. To begin again without them, stop the engine and move %s to another folder", files)
}

// vaultName is what people call the vault with this kind.
func vaultName(kind string) string {
	switch kind {
	case "secret-service":
		return "the keyring of the desktop (Secret Service)"
	case "keychain":
		return "the macOS keychain"
	case "windows":
		return "a file that only Windows can open"
	default:
		return fmt.Sprintf("the vault %q", kind)
	}
}

// damaged explains why a file cannot be used. An older version is only offered: taking it is
// a decision for the user.
func (s *Sealed) damaged(err error) *wire.Error {
	if errors.Is(err, errNewer) {
		return wire.Errorf(wire.CodeStoreDamaged, "the store %s cannot be used: %w. Use that version again; the store was not changed", s.path, err)
	}
	hint := ""
	if _, err := os.Stat(s.path + backup); err == nil {
		hint = ". " + s.restoreHint()
	}
	return wire.Errorf(wire.CodeStoreDamaged, "the store %s is damaged: %w. It was not changed%s", s.path, err, hint)
}

// restoreHint tells the user to copy and not to rename, so that nothing is lost if the older
// version does not help either.
func (s *Sealed) restoreHint() string {
	return fmt.Sprintf("To go back to the version before the last change, copy %s to %s", s.path+backup, s.path)
}

// createInVault creates a store with its key in the vault of the operating system, if that
// works. This is the first start on a desktop.
func (s *Sealed) createInVault(ctx context.Context) *wire.Error {
	err := error(vault.ErrUnavailable)
	if s.cfg.Vault != nil {
		// A new name every time: the vault can still have the key of a store that was moved
		// away, and that key is needed if the store comes back.
		err = s.create(ctx, s.cfg.Vault, strings.ToLower(rand.Text()))
	}
	if err == nil {
		return nil
	}
	if e, ok := errors.AsType[*wire.Error](err); ok {
		return e
	}
	const none = "there is no store for connections yet"
	hint := "To keep the key in a file instead, stop the engine and run: " + s.cfg.InitCommand
	_, isProtected := s.cfg.Vault.(protectedFiles)
	switch {
	case errors.Is(err, vault.ErrLocked) && isProtected:
		return wire.Errorf(wire.CodeStoreLocked, none+", because Windows does not encrypt its key now. %s. %s", thisSignIn, hint)
	case errors.Is(err, vault.ErrLocked):
		return wire.Errorf(wire.CodeStoreLocked, none+", because %s, which will keep its key, is locked or has refused access. Unlock it and try again. %s", vaultName(s.cfg.Vault.Kind()), hint)
	case errors.Is(err, vault.ErrUnavailable):
		return wire.Errorf(wire.CodeStoreUninitialised, none+", because this system has no vault for its key, such as GNOME Keyring or KWallet. %s", hint)
	default:
		return wire.Errorf(wire.CodeStoreUninitialised, none+", and it could not be created: %w. %s", err, hint)
	}
}

// checkFree returns an error unless a new store would replace nothing.
func (s *Sealed) checkFree() error {
	if _, err := os.Lstat(s.path); err == nil {
		return fmt.Errorf("there is a store already, and it was not changed: %s", s.path)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if _, err := os.Lstat(s.path + backup); err == nil {
		// The first change of a new store would replace the copy.
		return wire.Errorf(wire.CodeStoreDamaged, "the store %s is missing, but its backup copy is there. %s. To begin with an empty store, move the backup copy away", s.path, s.restoreHint())
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// create writes an empty store.
func (s *Sealed) create(ctx context.Context, source vault.Source, name string) (err error) {
	if err := s.checkFree(); err != nil {
		return err
	}
	key, made, err := keyFrom(ctx, source, name)
	defer func() {
		if _, there := os.Lstat(s.path); err != nil && made && errors.Is(there, fs.ErrNotExist) {
			// Nothing depends on this key.
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanUpLimit)
			defer cancel()
			_ = source.Delete(ctx, name)
		}
	}()
	if err != nil {
		return err
	}
	b, err := newBox(source.Kind(), name, key)
	if err != nil {
		return err
	}
	file, err := b.seal(NewMemory())
	if err != nil {
		return err
	}

	s.saving.Lock()
	defer s.saving.Unlock()
	if s.closed {
		return wire.Errorf(wire.CodeEngineStopping, "the engine is stopping")
	}
	err = put(s.path, file, func(tmp, path string) error {
		// Again, because the user may have needed minutes to unlock the vault and may have put
		// a store here meanwhile.
		if err := s.checkFree(); err != nil {
			return err
		}
		return placeNew(tmp, path)
	})
	if err != nil {
		if there, _ := os.ReadFile(s.path); bytes.Equal(there, file) {
			err = errors.Join(err, os.Remove(s.path)) // see save
		}
		return err
	}
	return nil
}

// keyFrom returns the key with this name. If there is none, it makes one.
func keyFrom(ctx context.Context, source vault.Source, name string) (key []byte, made bool, err error) {
	key, err = source.Get(ctx, name)
	if err == nil && len(key) != chacha20poly1305.KeySize {
		err = fmt.Errorf("the key has %d bytes instead of %d", len(key), chacha20poly1305.KeySize)
	}
	if !errors.Is(err, vault.ErrNotFound) {
		return key, false, err
	}
	key = random(chacha20poly1305.KeySize)
	if err := source.Put(ctx, name, key); err != nil {
		return nil, false, err
	}
	// Whatever is sealed with a key that was not kept would be lost.
	kept, err := source.Get(ctx, name)
	if err == nil && !bytes.Equal(kept, key) {
		err = errors.New("the key that was just stored comes back changed")
	}
	return key, true, err
}
