package connection

import (
	"context"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// signInLater is the code of the note that an import has too: a connection has come without its sign-in.
const signInLater = "sign_in_later"

// Copy makes a second connection like one that is there, with the same rules for what is new as in Update. Its secrets go along inside of
// the engine. Transfers, the trash and volumes belong to the first one only.
func (s *Service) Copy(ctx context.Context, id string, n wire.NewCopy) (wire.ConnectionCopy, error) {
	none := wire.ConnectionCopy{}
	if isLocal(id) {
		return none, wire.Errorf(wire.CodeBadRequest, "the built-in connection cannot be duplicated")
	}
	change := n.ConnectionChange
	change.Label = &n.Label
	c, err := s.store.Connection(id)
	if err != nil {
		return none, err
	}
	if err := s.tidy(c.Type, &change); err != nil {
		return none, err
	}
	if c.Type == encrypted && len(change.Options) > 0 {
		return none, wire.Errorf(wire.CodeOptionDenied, "a copy of an encrypted folder has the same files, and so the same password and settings").WithField("options")
	}
	r, whole, err := s.check(ctx, c, change)
	if err == nil {
		err = s.prepare(ctx, &r, whole)
	}
	if err != nil {
		return none, err
	}
	s.saving.Lock()
	defer s.saving.Unlock()
	if c, err = s.store.Connection(id); err == nil {
		err = s.stillFits(c, r)
	}
	if err == nil && len(c.Vault.Pending) != 0 {
		return none, wire.Errorf(wire.CodeInUse, "finish creating the vault before duplicating its connection")
	}
	if err == nil {
		err = s.spell("", &change)
	}
	if err != nil {
		return none, err
	}
	if r.root != nil {
		c.Start = "" // it is one below the old root
	}
	apply(&c, change, r)
	copied := wire.ConnectionCopy{Notes: []wire.ImportNote{}}
	if signIn, _ := policy.SignInOf(c.Type); policy.OneHolder(c.Type) && c.Options[signIn.Option] != "" {
		delete(c.Options, signIn.Option)
		if !policy.SignsInOtherwise(c.Options) {
			copied.Notes = append(copied.Notes, wire.ImportNote{Code: signInLater, Field: signIn.Option,
				Message: "The sign-in stays with the first connection, because only one can use it. Sign in to the new one."})
		}
	}
	c.ID, c.CreatedAt, c.Certificates = newID(), time.Now().UTC(), nil // an accepted certificate is for one connection
	c.Vault.Unmounted = nil                                            // they show the first one
	if err := s.checkWay(c); err != nil {
		return none, err
	}
	if err := s.checkBases(c); err != nil {
		return none, err
	}
	if len(r.keys) == 0 {
		err = s.store.Add(c)
	} else if err = s.store.AddAll([]store.Connection{c}, r.keys[:1]); err == nil { // no server is behind the copy
		s.runtime.KeysAdded([]string{r.keys[0].Address})
	}
	if err != nil {
		return none, err
	}
	copied.Connection = s.withUsers(s.view(c))
	return copied, nil
}
