package connection

import (
	"fmt"
	"slices"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has the rules for connections that lead through others: a server can only be reached from another one, which is a
// connection of its own.

// onlyAWay is the type of a server that leads to others and has no files for us, such as a bastion.
const onlyAWay = "ssh"

// jumpOption names the connection that comes before this one. ui/ and internal/rcl have the same name.
const jumpOption = "jump"

// proxyOptions are the other ways to a server. Whoever needs one to get to a server in between sets it there.
var proxyOptions = []string{"socks_proxy", "http_proxy"}

// maxOnTheWay is how many servers can be on the way to one, as many as internal/imports/sshconfig takes over.
const maxOnTheWay = 10

// maxNamed is how many connections a text names.
const maxNamed = 3

// checkWay makes sure that each server on the way to a connection is there. The others are those that are saved, and those that
// will be saved together with this one.
func (s *Service) checkWay(c store.Connection, together ...store.Connection) error {
	refused := func(format string, args ...any) error {
		return wire.Errorf(wire.CodeOptionInvalid, format, args...).WithField(jumpOption)
	}
	passed := map[string]bool{c.ID: true}
	for at := c; at.Jump() != ""; {
		for _, proxy := range proxyOptions {
			if at.Options[proxy] != "" {
				return refused("a server is reached through another connection or through a proxy, and not both; leave out %s, or set it at the other connection", proxy)
			}
		}
		next, err := s.onTheWay(at.Jump(), together)
		switch {
		case wire.CodeOf(err) == wire.CodeNotFound:
			return refused("no connection has the id %q, so nothing can be reached through it; choose the ID of an SSH server from the list of connections", at.Jump())
		case err != nil:
			return err
		case !slices.Contains(s.leading(at.Type), next.Type):
			return refused("nothing can be reached through %q, because it is no SSH server; choose a connection of the type %s", next.Label, strings.Join(s.leading(at.Type), " or "))
		case passed[next.ID]:
			return refused("the way through %q leads back to itself", next.Label)
		case len(passed) > maxOnTheWay:
			return refused("there are more than %d servers on the way, which is more than filebridge follows; choose a connection with a shorter way", maxOnTheWay)
		}
		passed[next.ID] = true
		at = next
	}
	return nil
}

// onTheWay returns a connection through which another one leads.
func (s *Service) onTheWay(id string, together []store.Connection) (store.Connection, error) {
	if s.isLocal(id) {
		return store.Connection{ID: wire.LocalID, Label: lens.LocalLabel, Type: "local"}, nil
	}
	if i := slices.IndexFunc(together, func(c store.Connection) bool { return c.ID == id }); i >= 0 {
		return together[i], nil
	}
	return s.store.Connection(id)
}

// leading returns the types of connections through which one of the given type can lead.
func (s *Service) leading(typ string) []string {
	provider, err := s.catalog.Provider(typ)
	if err != nil {
		return nil
	}
	for _, f := range provider.Fields {
		if f.Name == jumpOption {
			return f.Accepts
		}
	}
	return nil
}

// Dependents returns the ids of all connections that need this one, also through others in between: their servers are reached through it, or
// they are built on it. The user sees them in the same order in the list.
func (s *Service) Dependents(id string) ([]string, error) {
	behind, err := s.behind(id)
	return idsOf(behind), err
}

func idsOf(all []store.Connection) []string {
	ids := make([]string, len(all))
	for i, c := range all {
		ids[i] = c.ID
	}
	return ids
}

// Before returns the ids of all connections through which this one leads, that of the nearest server first.
func (s *Service) Before(id string) (ids []string, err error) {
	if s.isLocal(id) {
		return nil, nil // it is there also while nobody can open the store, and so is what is behind
	}
	all, err := s.store.Connections()
	for at := id; ; {
		i := slices.IndexFunc(all, func(c store.Connection) bool { return c.ID == at })
		if i < 0 {
			return ids, err
		}
		if at = all[i].Jump(); at == "" || at == id || slices.Contains(ids, at) {
			return ids, err
		}
		ids = append(ids, at)
	}
}

func (s *Service) behind(id string) ([]store.Connection, error) {
	if s.isLocal(id) {
		return nil, nil // as in Before
	}
	all, err := s.store.Connections()
	if err != nil {
		return nil, err
	}
	return needing(id, all), nil
}

// needing returns those of all connections that need one.
func needing(id string, all []store.Connection) (behind []store.Connection) {
	reached := map[string]bool{id: true}
	for found := true; found; {
		found = false
		for _, c := range all {
			if !reached[c.ID] && slices.ContainsFunc(c.Needs(), func(id string) bool { return reached[id] }) {
				reached[c.ID], found = true, true
			}
		}
	}
	for _, c := range all {
		if c.ID != id && reached[c.ID] {
			behind = append(behind, c)
		}
	}
	return behind
}

// leadsNowhere returns in_use if others need a connection. Without it, nobody could reach their servers or find their files.
func (s *Service) leadsNowhere(id string) error {
	behind, err := s.behind(id)
	if err != nil || len(behind) == 0 {
		return err
	}
	var names []string
	for _, c := range behind[:min(len(behind), maxNamed)] {
		names = append(names, "“"+c.Label+"”")
	}
	text := strings.Join(names, ", ")
	if more := len(behind) - len(names); more > 0 {
		text = fmt.Sprintf("%s and %d more", text, more)
	}
	inUse := wire.Errorf(wire.CodeInUse, "other connections need this one: %s; delete them first", text)
	inUse.Details = &wire.Details{Connections: idsOf(behind)}
	return inUse
}

// HasFiles returns bad_request for a connection that only leads to others.
func HasFiles(label, typ string) error {
	if typ != onlyAWay {
		return nil
	}
	return wire.Errorf(wire.CodeBadRequest, "%q only leads to other servers, and filebridge can use no files there", label)
}

// signsInAnew lets all transfers go on that wait for a connection, once it has a new sign-in: also those of the connections that
// need it.
func (s *Service) signsInAnew(id string) {
	behind, _ := s.Dependents(id) // cannot fail, because the store has just saved the new sign-in
	s.queue.Changed(id, behind...)
}
