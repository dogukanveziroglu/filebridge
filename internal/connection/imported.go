package connection

import (
	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has what internal/imports needs, so that the connections of an import look like all others.

// MaxLabel is the length of the longest label, in characters.
const MaxLabel = maxLabel

// CleanLabel removes the spaces around a label and checks the rest.
func CleanLabel(label string) (string, error) { return cleanLabel(label) }

// NewID returns an id for a connection.
func NewID() string { return newID() }

// Classes returns the class of every option of a provider. It is empty for one that does not exist.
func (s *Service) Classes(typ string) map[string]policy.Class { return s.classes(typ) }

// Show returns options of a provider as clients may see them.
func (s *Service) Show(typ string, options map[string]string) map[string]wire.OptionValue {
	return s.view(store.Connection{Type: typ, Options: options}).Options
}

// AddAll saves connections whose options are in the form of the store already, and the server keys that
// the user trusts with them. All of them are there afterwards, or none. One can lead through another one of them.
func (s *Service) AddAll(all []store.Connection, keys []store.TrustedKey) ([]wire.Connection, error) {
	s.saving.Lock()
	defer s.saving.Unlock()
	for _, c := range all {
		if err := s.checkWay(c, all...); err != nil {
			return nil, err
		}
	}
	if err := s.store.AddAll(all, keys); err != nil {
		return nil, err
	}
	views := make([]wire.Connection, 0, len(all))
	for _, c := range all {
		views = append(views, s.view(c))
	}
	return views, nil
}
