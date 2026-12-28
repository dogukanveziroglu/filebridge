package connection

import (
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// signInLater is the code of the note that an import has too: a connection has come without its sign-in.
const signInLater = "sign_in_later"

// Copy makes a second connection like one that is there. Its secrets go along inside of the engine, and no server is asked. Transfers, the
// trash and volumes belong to the first one only.
func (s *Service) Copy(id string, n wire.NewCopy) (wire.ConnectionCopy, error) {
	none := wire.ConnectionCopy{}
	if s.isLocal(id) {
		return none, wire.Errorf(wire.CodeBadRequest, "the built-in connection cannot be duplicated")
	}
	label, err := cleanLabel(n.Label)
	if err != nil {
		return none, err
	}
	s.saving.Lock()
	defer s.saving.Unlock()
	c, err := s.store.Connection(id)
	if err != nil {
		return none, err
	}
	if n.Root != nil && *n.Root != c.Root {
		if err := checkRoot(c.Type, *n.Root); err != nil {
			return none, err
		}
		c.Root, c.Start = *n.Root, "" // the start folder is one below the old root
	}
	copied := wire.ConnectionCopy{Notes: []wire.ImportNote{}}
	if signIn, _ := policy.SignInOf(c.Type); policy.OneHolder(c.Type) && c.Options[signIn.Option] != "" {
		delete(c.Options, signIn.Option)
		if !policy.SignsInOtherwise(c.Options) {
			copied.Notes = append(copied.Notes, wire.ImportNote{Code: signInLater, Field: signIn.Option,
				Message: "The sign-in stays with the first connection, because only one can use it. Sign in to the new one."})
		}
	}
	c.ID, c.Label, c.CreatedAt = newID(), label, time.Now().UTC()
	if err := s.checkWay(c); err != nil {
		return none, err
	}
	if err := s.store.Add(c); err != nil {
		return none, err
	}
	copied.Connection = s.view(c)
	return copied, nil
}
