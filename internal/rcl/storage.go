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

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/config"
)

// storage is rclone's configuration file, backed by our store. A section is a stored
// connection, or a draft that exists only in memory. rclone changes options by itself,
// for example when it refreshes a token.
type storage struct {
	store  store.Store
	learn  func(typ, name, value string)
	resave time.Duration

	saving sync.Mutex // one Save at a time

	mu     sync.Mutex // guards the rest; never held during a call of the store
	drafts map[string]map[string]string
	// unsaved holds changes the store has not accepted yet. They are used from here
	// until then, because the old token may no longer work.
	unsaved map[option]*change
	saved   int   // counts the changes that the store has accepted
	failed  error // of the last Save
	retry   *time.Timer
	closed  bool
}

// option names one value in the configuration.
type option struct{ section, key string }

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
	}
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
	s.mu.Lock()
	if s.saved != saved {
		// A change has moved to the store after we had looked there.
		s.mu.Unlock()
		return s.section(section)
	}
	for o, change := range s.unsaved {
		switch {
		case o.section != section:
		case change.deleted:
			delete(values, o.key)
		default:
			values[o.key] = change.value
		}
	}
	s.mu.Unlock()
	values["type"] = c.Type
	return values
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
