package connection

import (
	"slices"
	"time"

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

// CheckBases says whether AddAll would refuse a connection because of the folders on which it is built. together are others that are not saved
// yet either.
func (s *Service) CheckBases(c store.Connection, together []store.Connection) error {
	return s.checkBases(c, together...)
}

// CheckWay says whether AddAll would refuse a connection because of the servers over which it is reached. together are as for CheckBases.
func (s *Service) CheckWay(c store.Connection, together []store.Connection) error {
	return s.checkWay(c, together...)
}

// AddAll saves connections whose options are in the form of the store already, and the server keys that
// the user trusts with them. All of them are there afterwards, or none. One can need another one of them. The time in all becomes the one at
// which they are saved, as in add.
func (s *Service) AddAll(all []store.Connection, keys []store.TrustedKey) ([]wire.Connection, error) {
	var folders []wire.Reference
	for _, c := range all {
		folders = append(folders, c.BuildsOn...)
	}
	check := func() error {
		for _, c := range all {
			if err := s.checkWay(c, all...); err != nil {
				return err
			}
			if err := s.checkBases(c, all...); err != nil {
				return err
			}
		}
		return nil
	}
	if err := check(); err != nil { // before Below goes through folders that nobody can count
		return nil, err
	}
	err := s.saveOn(s.Below(folders, all), false, func() error {
		s.saving.Lock()
		defer s.saving.Unlock()
		if err := check(); err != nil {
			return err
		}
		saved, err := s.store.Connections()
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		for i := range all {
			all[i].CreatedAt = now
			if len(all[i].Groups) > 0 { // a new one is spelled as the first of them has it
				all[i].Groups = asSpelled(all[i].Groups, "", slices.Concat(saved, all[:i]))
			}
		}
		return s.store.AddAll(all, keys)
	})
	if err != nil {
		return nil, err
	}
	views := make([]wire.Connection, 0, len(all))
	for _, c := range all {
		views = append(views, s.withUsers(s.view(c)))
	}
	return views, nil
}
