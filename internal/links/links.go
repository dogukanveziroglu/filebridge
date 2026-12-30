// Package links has the list of the links that filebridge has made, and the rules for making one. What a service can do comes from
// internal/rcl/share; this package does not import rclone. See docs/design/services.md.
package links

import (
	"context"
	"crypto/rand"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Servers is what the list needs from the services. The errors are wire.Errors.
type Servers interface {
	// Offer looks at a file and says what a link to it can be. path_not_found: there is no file with that name.
	Offer(ctx context.Context, at wire.Location, kind wire.EntryKind) (wire.LinkOffer, error)
	// Make returns what the service has made of a wish, which can be less safe. After an error nobody has the address, and it is in no
	// text.
	Make(ctx context.Context, at wire.Location, n wire.NewLink) (wire.SharedLink, error)
}

// Service is the list.
type Service struct {
	db      *state.DB
	servers Servers
	saving  sync.Locker
}

// alive is about the links that people can have. Where nobody can take a link back, one that is unclear has been given to nobody. Its
// parameter is the time of now.
const alive = "unclear = 0 AND (ends IS NULL OR ends > ?)"

// Open opens the list. While somebody else holds saving, a connection is led to another place, and no link begins. What an engine that was
// killed had not given to anybody yet leaves the list, and so does what has ended.
func Open(db *state.DB, servers Servers, saving sync.Locker) (*Service, error) {
	s := &Service{db, servers, saving}
	return s, s.write("DELETE FROM links WHERE NOT ("+alive+")", time.Now().UnixMilli())
}

// At says what a link to something can be, and which ones there are.
func (s *Service) At(ctx context.Context, at wire.Location, kind wire.EntryKind) (wire.LinksAt, error) {
	offer, err := s.servers.Offer(ctx, at, kind)
	if err != nil {
		return wire.LinksAt{}, err
	}
	all, err := s.List(ctx, &at.Connection, &at.Path)
	if err != nil {
		return wire.LinksAt{}, err
	}
	found := wire.LinksAt{Offer: offer, Links: []wire.SharedLink{}}
	for _, l := range all {
		if l.Path == at.Path {
			found.Links = append(found.Links, wire.SharedLink{ID: l.ID, Path: l.Path, Opens: wire.OpensAnyone, Ends: l.Ends})
		}
	}
	return found, nil
}

// Late is by how much the end of a wish can be over what is possible: the clock of a browser on another computer can be a bit wrong, and
// a key that was good for an hour a moment ago is not any more. The link then ends as late as it can.
const Late = 10 * time.Minute

// Make makes a link. The row is in the table before the service is asked, and says what has happened before anybody gets the address. So
// there is never a link that is not in the list.
func (s *Service) Make(ctx context.Context, at wire.Location, n wire.NewLink) (wire.SharedLink, error) {
	offer, err := s.servers.Offer(ctx, at, n.Kind)
	if err != nil {
		return wire.SharedLink{}, err
	}
	if err := check(offer, &n, time.Now()); err != nil {
		return wire.SharedLink{}, err
	}
	id := "l_" + strings.ToLower(rand.Text()[:12])
	s.saving.Lock() // whoever has counted the links before this has saved the new place when the service is asked
	err = s.write("INSERT INTO links (id, connection, account, path, kind, follows, removable, ends, created_at) VALUES (?, ?, '', ?, ?, 0, 0, ?, ?)",
		id, at.Connection, at.Path, wire.File, n.Ends.UnixMilli(), time.Now().UnixMilli())
	s.saving.Unlock()
	if err != nil {
		return wire.SharedLink{}, err
	}
	made, err := s.servers.Make(ctx, at, n)
	switch {
	case err != nil:
	case ctx.Err() != nil:
		err = context.Cause(ctx) // nobody would get it
	case made.Ends == nil || made.Ends.After(*n.Ends):
		err = wire.Errorf(wire.CodeNotSupported, "the link would work for longer than you want, so nobody gets it; nothing is shared")
	case !made.Ends.After(time.Now()): // and no list would have it
		err = wire.Errorf(wire.CodeBadRequest, "the service has answered only after the end of the link, so nobody gets it; choose a later time").WithField("ends")
	default:
		err = s.db.WriteTogether(func(tx *sql.Tx) error {
			done, err := tx.Exec("UPDATE links SET unclear = 0, ends = ? WHERE id = ?", made.Ends.UnixMilli(), id)
			if err != nil {
				return err
			}
			if n, err := done.RowsAffected(); err != nil || n > 0 {
				return err
			}
			return wire.Errorf(wire.CodeNotFound, "somebody has removed the connection meanwhile, so nobody gets the link; nothing is shared") // see Forget
		})
	}
	if err != nil {
		_ = s.Drop(id) // otherwise the next start does it, and no list has it until then
		return wire.SharedLink{}, err
	}
	made.ID, made.Path, made.Opens = id, at.Path, n.Opens
	return made, nil
}

// check refuses what a service cannot do. An end that is only a bit too late becomes the last one that is possible.
func check(offer wire.LinkOffer, n *wire.NewLink, now time.Time) error {
	switch longest := time.Duration(offer.Longest) * time.Second; {
	case offer.Refused != nil:
		return offer.Refused.AsError()
	case !slices.Contains(offer.Opens, n.Opens):
		return wire.Errorf(wire.CodeBadRequest, "say who can open the link; here that can be: %s", strings.Join(offer.Opens, ", ")).WithField("opens")
	case n.Ends == nil: // so far there is no service without an end
		return wire.Errorf(wire.CodeNotSupported, "a link of this connection has to have an end; say until when it shall work").WithField("ends")
	case !n.Ends.After(now):
		return wire.Errorf(wire.CodeBadRequest, "the link would have ended already; choose a later time").WithField("ends")
	case longest > 0 && n.Ends.After(now.Add(longest+Late)):
		return TooLong(longest)
	case longest > 0 && n.Ends.After(now.Add(longest)):
		n.Ends = new(now.Add(longest))
	}
	return nil
}

// TooLong is the error for a link that shall work for longer than it can.
func TooLong(longest time.Duration) error {
	most := "a minute or two"
	for _, unit := range []struct {
		length time.Duration
		name   string
	}{{24 * time.Hour, "days"}, {time.Hour, "hours"}, {time.Minute, "minutes"}} {
		if longest >= 2*unit.length {
			most = fmt.Sprintf("%d %s", longest/unit.length, unit.name)
			break
		}
	}
	return wire.Errorf(wire.CodeNotSupported, "a link of this connection can work for at most %s; choose an earlier end", most).WithField("ends")
}

// Count returns how many links of a connection still work, with those that are just being made: their address can lead to its old place.
func (s *Service) Count(ctx context.Context, connection string) (n int, err error) {
	err = s.db.Read(ctx, func(tx *sql.Tx) error {
		return tx.QueryRow("SELECT count(*) FROM links WHERE connection = ? AND (ends IS NULL OR ends > ?)", connection, time.Now().UnixMilli()).Scan(&n)
	})
	return n, err
}

// List returns the links that still work, the newest first. nil stands for all connections. With a path, it is about that thing: the links
// to it, to what is in it, and to the folders that it is in.
func (s *Service) List(ctx context.Context, connection, path *string) (all []wire.MadeLink, err error) {
	where, args := alive, []any{time.Now().UnixMilli()}
	if connection != nil {
		where, args = where+" AND connection = ?", append(args, *connection)
	}
	err = s.db.Read(ctx, func(tx *sql.Tx) error {
		all = []wire.MadeLink{}
		rows, err := tx.Query("SELECT id, connection, path, kind, ends, removable, created_at FROM links WHERE "+where+" ORDER BY n DESC", args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var l wire.MadeLink
			var ends *int64
			var created int64
			if err := rows.Scan(&l.ID, &l.Connection, &l.Path, &l.Kind, &ends, &l.Removable, &created); err != nil {
				return err
			}
			if path != nil && l.Path != *path && !isIn(l.Path, *path) && !isIn(*path, l.Path) {
				continue
			}
			if l.CreatedAt = time.UnixMilli(created).UTC(); ends != nil {
				l.Ends = new(time.UnixMilli(*ends).UTC())
			}
			all = append(all, l)
		}
		return rows.Err()
	})
	return all, err
}

// isIn reports whether a path is below a folder, which can have a slash at its end. Everything is below the root.
func isIn(path, folder string) bool {
	return folder == "" || strings.HasPrefix(path, strings.TrimSuffix(folder, "/")+"/")
}

// Forget takes the links of a connection off the list. They go on working. One that is just being made ends with an error, and nobody
// gets it.
func (s *Service) Forget(connection string) error {
	return s.write("DELETE FROM links WHERE connection = ?", connection)
}

// Drop takes one link off the list that nobody has got.
func (s *Service) Drop(id string) error { return s.write("DELETE FROM links WHERE id = ?", id) }

// write does not end with a request: what somebody can have got has to be in the list, also if nobody waits any more.
func (s *Service) write(statement string, args ...any) error {
	return s.db.WriteTogether(func(tx *sql.Tx) error {
		_, err := tx.Exec(statement, args...)
		return err
	})
}
