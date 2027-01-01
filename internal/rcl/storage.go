package rcl

import (
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/signin"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config"
	"github.com/rclone/rclone/fs/config/configmap"
)

// storage is rclone's configuration file, backed by our store. A section is a stored
// connection, or a draft that exists only in memory. rclone changes options by itself,
// for example when it refreshes a token.
type storage struct {
	store  store.Store
	learn  func(typ, name, value string)
	resave time.Duration
	// written returns the option in which rclone reads on what a connection is built, see lens.Table.Written.
	written func(c store.Connection) (option, value string, err error)

	saving sync.Mutex // one Save at a time

	mu     sync.Mutex // guards the rest; never held during a call of the store
	drafts map[string]map[string]string
	// unsaved holds changes the store has not accepted yet. They are used from here
	// until then, because the old token may no longer work.
	unsaved map[option]*change
	saved   int               // counts the changes that the store has accepted
	edits   map[string]*edits // by section
	failed  error             // of the last Save
	retry   *time.Timer
	closed  bool
}

// option names one value in the configuration.
type option struct{ section, key string }

// edits is what the user has changed in one connection.
type edits struct {
	// writing is held for reading while an open backend of the connection reads or writes an option, and alone while the user changes some.
	// Each connection has its own: a save can take long on a slow disk, and nobody else must have to wait for it.
	writing sync.RWMutex

	// How many there were, and after how many of them it can have another sign-in. storage.mu guards both.
	count, signIns int
}

// change is a new value, or a deletion.
type change struct {
	value   string
	deleted bool
}

var _ config.Storage = (*storage)(nil)

func newStorage(s store.Store, learn func(typ, name, value string), resave time.Duration) *storage {
	return &storage{
		store:   s,
		learn:   learn,
		resave:  resave,
		drafts:  make(map[string]map[string]string),
		unsaved: make(map[option]*change),
		edits:   make(map[string]*edits),
	}
}

func (s *storage) editsOf(section string) *edits {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.edits[section]
	if e == nil {
		e = &edits{}
		s.edits[section] = e
	}
	return e
}

// addDraft makes an empty draft and returns its section name.
func (s *storage) addDraft() string {
	section := "d_" + strings.ToLower(rand.Text())
	s.mu.Lock()
	defer s.mu.Unlock()
	s.drafts[section] = make(map[string]string)
	return section
}

// takeDraft removes a draft and returns its content. Later writes to it are dropped.
func (s *storage) takeDraft(section string) map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	draft := s.drafts[section]
	delete(s.drafts, section)
	return draft
}

// GetSectionList implements config.Storage.
func (s *storage) GetSectionList() []string {
	connections, _ := s.store.Connections()
	s.mu.Lock()
	defer s.mu.Unlock()
	sections := slices.Collect(maps.Keys(s.drafts))
	for _, c := range connections {
		sections = append(sections, c.ID)
	}
	return sections
}

// HasSection implements config.Storage. If the store cannot be read at the moment, the
// answer is yes, because rclone would drop a renewed token otherwise. Only not_found means
// that the connection is gone.
func (s *storage) HasSection(section string) bool {
	if s.isDraft(section) {
		return true
	}
	_, err := s.store.Connection(section)
	return err == nil || wire.CodeOf(err) != wire.CodeNotFound
}

func (s *storage) isDraft(section string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.drafts[section]
	return ok
}

// DeleteSection implements config.Storage. It only empties drafts: connections are
// deleted by the user, never by rclone.
func (s *storage) DeleteSection(section string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.drafts[section])
}

// GetKeyList implements config.Storage.
func (s *storage) GetKeyList(section string) []string {
	return slices.Collect(maps.Keys(s.section(section)))
}

// GetValue implements config.Storage.
func (s *storage) GetValue(section, key string) (string, bool) {
	value, found := s.section(section)[key]
	return value, found
}

// section returns a copy of a section with the changes that are not saved yet.
func (s *storage) section(section string) map[string]string {
	s.mu.Lock()
	draft, isDraft := s.drafts[section]
	draft = maps.Clone(draft)
	saved := s.saved
	s.mu.Unlock()
	if isDraft {
		return draft
	}
	c, err := s.store.Connection(section)
	if err != nil {
		return nil
	}
	values := maps.Clone(c.Options)
	if values == nil {
		values = make(map[string]string)
	}
	if len(c.BuildsOn) > 0 {
		if option, value, err := s.written(c); err == nil { // else rclone says that it is missing
			values[option] = value
		}
	}
	s.mu.Lock()
	if s.saved != saved {
		// A change has moved to the store after we had looked there.
		s.mu.Unlock()
		return s.section(section)
	}
	s.addUnsaved(section, values)
	s.mu.Unlock()
	values["type"] = c.Type
	return values
}

// addUnsaved makes the changes of a section that the store has not accepted yet. The caller holds mu.
func (s *storage) addUnsaved(section string, values map[string]string) {
	for o, change := range s.unsaved {
		switch {
		case o.section != section:
		case change.deleted:
			delete(values, o.key)
		default:
			values[o.key] = change.value
		}
	}
}

// SetValue implements config.Storage. A write to an unknown section comes too late,
// after a delete, and is dropped.
func (s *storage) SetValue(section, key, value string) {
	s.change(section, key, &change{value: value})
}

// DeleteKey implements config.Storage.
func (s *storage) DeleteKey(section, key string) bool {
	if _, found := s.GetValue(section, key); !found {
		return false
	}
	s.change(section, key, &change{deleted: true})
	return true
}

func (s *storage) change(section, key string, c *change) {
	if !s.HasSection(section) {
		return
	}
	if typ, _ := s.GetValue(section, "type"); !c.deleted && key != "type" {
		s.learn(typ, key, c.value)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	draft, isDraft := s.drafts[section]
	switch {
	case !isDraft:
		s.unsaved[option{section, key}] = c
	case c.deleted:
		delete(draft, key)
	default:
		draft[key] = c.value
	}
}

// Load implements config.Storage. An error here would end the process.
func (s *storage) Load() error { return nil }

// Save implements config.Storage. It hides an error from rclone, which would only log
// it, and tries again later.
func (s *storage) Save() error {
	s.saving.Lock()
	defer s.saving.Unlock()
	s.mu.Lock()
	unsaved := maps.Clone(s.unsaved)
	s.mu.Unlock()

	var failed error
	for o, c := range unsaved {
		var err error
		if c.deleted {
			err = s.store.DeleteOption(o.section, o.key)
		} else {
			err = s.store.SetOption(o.section, o.key, c.value)
		}
		if err != nil && wire.CodeOf(err) != wire.CodeNotFound {
			failed = err
			continue
		}
		s.mu.Lock()
		if s.unsaved[o] == c { // else rclone has changed it again meanwhile
			delete(s.unsaved, o)
			s.saved++
		}
		s.mu.Unlock()
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.failed = failed
	if s.retry != nil {
		s.retry.Stop()
		s.retry = nil
	}
	if failed != nil && !s.closed {
		s.retry = time.AfterFunc(s.resave, func() { _ = s.Save() })
	}
	return nil
}

// edit saves what the user has entered, together with what rclone has written but the store has not accepted yet: it can be a renewed
// sign-in, and then the one in the store works no longer. A backend that is open already can still renew the sign-in before a new one, and
// would write it over that. So it cannot write any more from now on, see access. After an error, everything is as before.
func (s *storage) edit(section string, keys []store.TrustedKey, how func(*store.Connection) error) error {
	e := s.editsOf(section)
	e.writing.Lock()
	defer e.writing.Unlock()
	s.saving.Lock()
	defer s.saving.Unlock()
	goesOn := false
	err := s.store.Edit(section, keys, func(c *store.Connection) error {
		s.mu.Lock()
		s.addUnsaved(section, c.Options)
		s.mu.Unlock()
		before := session(*c)
		err := how(c)
		goesOn = len(before) > 0 && maps.Equal(before, session(*c)) // without one, an old backend could still bring that of another user
		return err
	})
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e.count++
	if !goesOn {
		e.signIns++
	}
	s.saved++
	maps.DeleteFunc(s.unsaved, func(o option, _ *change) bool { return o.section == section })
	if len(s.unsaved) == 0 {
		s.failed = nil
	}
	return nil
}

// isOfSession reports whether an option is a part of a sign-in that rclone renews by itself.
func isOfSession(provider, key string) bool {
	return key == config.ConfigToken || policy.WrittenBack(provider, key) == policy.Passing
}

func session(c store.Connection) map[string]string {
	parts := maps.Clone(c.Options)
	maps.DeleteFunc(parts, func(key, _ string) bool { return !isOfSession(c.Type, key) })
	return parts
}

// access is the way of one open backend to the options of its connection.
type access struct {
	storage  *storage
	section  string
	provider string
	edits    *edits
	count    int               // edits.count when the backend was opened
	signIns  int               // edits.signIns then
	options  map[string]string // what it was opened with, but for the token

	mu         sync.Mutex
	token      string // the last one that the backend has read or written
	firstToken string // the checked first read for Google Cloud Storage at a custom endpoint
}

// newAccess returns the access of a backend that is about to be opened with some options. rclone adds a suffix in braces to the name of a
// remote with changed options, but it saves them under the plain name.
func (s *storage) newAccess(remote string, options fs.Options, from configmap.Getter) *access {
	section, _, _ := strings.Cut(remote, "{")
	a := &access{storage: s, section: section, edits: s.editsOf(section), options: make(map[string]string, len(options))}
	a.edits.writing.RLock()
	defer a.edits.writing.RUnlock()
	for _, option := range options {
		if value, found := from.Get(option.Name); found && option.Name != config.ConfigToken {
			a.options[option.Name] = value
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	a.count, a.signIns = a.edits.count, a.edits.signIns
	return a
}

// hasChanged is true once the user has changed the connection.
func (a *access) hasChanged() bool {
	a.storage.mu.Lock()
	defer a.storage.mu.Unlock()
	return a.edits.count != a.count
}

// errEdited is the cause of an error for nobody, see Runtime.open.
var errEdited = errors.New("the connection was changed while it was opened")

// fits is an error if the user has changed the connection since newAccess, so that what was read from it later can be about another server.
func (a *access) fits() error {
	a.edits.writing.RLock() // or the change could be in the store already, and not be counted yet
	defer a.edits.writing.RUnlock()
	if a.hasChanged() {
		return wire.Errorf(wire.CodeRemoteTimeout, "%w", errEdited)
	}
	return nil
}

// isOver is true once the user has changed the connection. A sign-in that rclone renews by itself is an exception, unless there is another
// one: at many services, the one that a backend knows ends when another backend renews it, and nobody could sign in with what is saved.
func (a *access) isOver(key string) bool {
	if !isOfSession(a.provider, key) {
		return a.hasChanged()
	}
	a.storage.mu.Lock()
	defer a.storage.mu.Unlock()
	return a.edits.signIns != a.signIns
}

// get reads an option. After a change by the user, a backend that is just being opened gets what the connection had before: all of it belongs
// together, and with only the new password it would send that to the old server. It does not get a new token at all. It could renew
// it, and with many services that ends the one in the store.
func (a *access) get(key string, from configmap.Getter) (string, bool) {
	if a.provider == "google cloud storage" && key == config.ConfigToken {
		a.mu.Lock()
		first := a.firstToken
		if first != "" {
			a.token, a.firstToken = first, ""
		}
		a.mu.Unlock()
		if first != "" {
			return first, true
		}
	}
	a.edits.writing.RLock() // or the change could come between the two steps
	defer a.edits.writing.RUnlock()
	if a.isOver(key) {
		value, found := a.options[key]
		return value, found
	}
	value, found := from.Get(key)
	if key == config.ConfigToken {
		a.saw(value)
	}
	return value, found
}

// set writes an option, unless its time is over.
func (a *access) set(key, value string, to configmap.Setter) {
	a.edits.writing.RLock()
	defer a.edits.writing.RUnlock()
	if len(value) > signin.MaxToken+4<<10 { // with everything around it
		return
	}
	// Also if nobody saves it, because the user has changed the connection or has deleted it: until its last call has ended, the
	// backend works with it, and the service can repeat it in an error.
	a.storage.learn(a.provider, key, value)
	if a.isOver(key) {
		return
	}
	if key == config.ConfigToken {
		a.saw(value)
	}
	to.Set(key, value)
}

func (a *access) saw(token string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.token = token
}

func (a *access) hasToken() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.token != ""
}

// isBehind is true if the connection has another sign-in than the one that the backend knows. At many services a refresh
// token works only once. If two backends of a connection use the same one, the service refuses the second.
func (a *access) isBehind() bool {
	if a.hasChanged() {
		return true
	}
	a.mu.Lock()
	known := a.token
	a.mu.Unlock()
	current, _ := a.storage.GetValue(a.section, config.ConfigToken)
	return known != "" && current != "" && current != known
}

// Serialize implements config.Storage. Nothing in the engine may dump all secrets.
func (s *storage) Serialize() (string, error) {
	return "", errors.New("the configuration cannot be exported")
}

// warnings says whether a change could not be saved.
func (s *storage) warnings() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed == nil {
		return nil
	}
	return []string{fmt.Sprintf("A renewed sign-in could not be saved and would be lost when the engine stops: %v", s.failed)}
}

// close saves one last time and ends the retries.
func (s *storage) close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	_ = s.Save()
}
