package queue

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A connection can be built on a folder of another one, see Places and docs/design/lenses.md. So two places with different names can be the
// same thing, and a step for one connection can need others. This file has what the rest of the queue asks about that.

// needs are the connections of a step or of a call.
type needs struct {
	connections []string // all on the way to its places, each once
	servers     []string // those at the ends of the ways, whose servers have the places
}

func (s *Service) needsOf(places ...wire.Location) (n needs) {
	for _, at := range places {
		n = n.and(s.places.Depends(at))
	}
	return n
}

// and returns the needs with those of one more way. A step without a target has no name for that: an empty one is the gate of the database.
func (n needs) and(way []string) needs {
	if way[0] == "" {
		return n
	}
	for _, c := range way {
		n.connections = appendNew(slices.Clip(n.connections), c)
	}
	n.servers = appendNew(slices.Clip(n.servers), way[len(way)-1])
	return n
}

// wayTo returns the same text for all places to which the same connections lead. They are at one server and have the same keys, so the names
// there follow the same rules.
func (s *Service) wayTo(at wire.Location) string { return strings.Join(s.places.Depends(at), wayEnd) }

// wayEnd is in no id.
const wayEnd = "\n"

// serversIn returns the connections whose servers have something of a folder. For the root of a combine, that is one for each part.
func (s *Service) serversIn(folder wire.Location) []string {
	all := s.needsOf(folder).servers
	for _, at := range s.places.Covers(folder, wire.Folder) {
		all = appendNew(all, at.Connection)
	}
	return all
}

// atServer returns the place of a folder in the trash at its server, where two connections can lead to it.
func (s *Service) atServer(folder wire.Location) wire.Location {
	return s.places.Covers(folder, wire.Folder)[0]
}

// serverOf is for the column server of an item, see internal/state: the way to its source behind the first connection, which has a column of
// its own. For what a program has saved, it is the way to the target: the source of all of that is the spool.
func (s *Service) serverOf(at wire.Location) string {
	return strings.Join(s.places.Depends(at)[1:], wayEnd)
}

// covering says where things are at the servers. Nearly all connections are built on no other one, and there a place is only itself. That
// is found out once for each connection, because a request is compared with thousands of places. It is for one request and not longer.
type covering struct {
	places  Places
	isPlain map[string]bool // by connection
	// known has what Places has said. To encrypt a name takes time, and thousands of things have the same folders in the trash.
	known map[thingAt][]wire.Location
}

// thingAt is a place with the kind of what is there.
type thingAt struct {
	wire.Location
	kind wire.EntryKind
}

func (s *Service) covering() *covering { return newCovering(s.places) }

func newCovering(places Places) *covering {
	if places == nil {
		return nil
	}
	return &covering{places: places, isPlain: map[string]bool{}, known: map[thingAt][]wire.Location{}}
}

// of returns Places.Covers, or only the place itself without any Places.
func (c *covering) of(at wire.Location, kind wire.EntryKind) []wire.Location {
	if c == nil {
		return []wire.Location{at}
	}
	isPlain, isKnown := c.isPlain[at.Connection]
	if !isKnown {
		root := wire.Location{Connection: at.Connection}
		all := c.places.Covers(root, wire.Folder)
		isPlain = len(all) == 1 && all[0] == root
		c.isPlain[at.Connection] = isPlain
	}
	if isPlain {
		return []wire.Location{at}
	}
	all, isKnown := c.known[thingAt{at, kind}]
	if !isKnown {
		all = c.places.Covers(at, kind)
		c.known[thingAt{at, kind}] = all
	}
	return all
}

// holds reports whether something can be a folder or in it, at one of the places that each of the two has.
func (c *covering) holds(folder, at wire.Location, kind wire.EntryKind, ignoreCase bool) bool {
	return c.isWithin(at, kind, folder, wire.Folder, ignoreCase)
}

// isWithin reports whether something can be another thing or in it.
func (c *covering) isWithin(at wire.Location, kind wire.EntryKind, thing wire.Location, thingKind wire.EntryKind, ignoreCase bool) bool {
	around := c.of(thing, thingKind)
	return slices.ContainsFunc(c.of(at, kind), func(one wire.Location) bool {
		return slices.ContainsFunc(around, func(other wire.Location) bool {
			return one.Connection == other.Connection && within(one.Path, other.Path, ignoreCase)
		})
	})
}

// isReserved reports whether an upload or a move is on its way to a place, or an erase works in it. except is the row of whoever asks, or 0.
func (s *Service) isReserved(tx *sql.Tx, at wire.Location, ignoreCase bool, except int64) (bool, error) {
	first, err := s.onItsWayTo(tx, at, ignoreCase, except)
	return first.n != 0, err
}

// onItsWayTo returns the first one that isReserved finds. Its number is 0 if there is none. Two connections can lead to one place, and no name
// at the server says so before the first one is done.
func (s *Service) onItsWayTo(tx *sql.Tx, at wire.Location, ignoreCase bool, except int64) (first upload, err error) {
	find := func(which string, args ...any) ([]upload, error) {
		return list(tx, func(row scanner) (u upload, err error) {
			return u, row.Scan(&u.n, &u.item, &u.Target.Connection, &u.Target.Path)
		}, "SELECT n, item, target_connection, target_path FROM uploads WHERE n <> ?"+which, append([]any{except}, args...)...)
	}
	same, err := find(" AND target_connection = ? AND target_key = ? LIMIT 1", at.Connection, key(at.Path, ignoreCase))
	if err != nil || len(same) > 0 {
		return append(same, upload{})[0], err
	}
	of := s.covering()
	own := of.of(at, "")
	others, err := find("")
	for _, other := range others {
		if other.Target.Connection == at.Connection && of.isPlain[at.Connection] {
			continue // the database has compared these
		}
		if slices.ContainsFunc(of.of(other.Target, ""), func(one wire.Location) bool {
			return slices.ContainsFunc(own, func(mine wire.Location) bool {
				return one.Connection == mine.Connection && key(one.Path, ignoreCase) == key(mine.Path, ignoreCase)
			})
		}) {
			return other, err
		}
	}
	return upload{}, err
}

func scanLocation(row scanner) (at wire.Location, err error) {
	return at, row.Scan(&at.Connection, &at.Path)
}

// hasOthersIn reports whether the trash has something in the folder of an operation that was deleted through another connection, or through
// another part of a combine. All that is in there belongs to one transfer.
func (s *Service) hasOthersIn(tx *sql.Tx, folder wire.Location, transfer int64) (bool, error) {
	others, err := list(tx, scanLocation, "SELECT connection, place FROM trash INDEXED BY trash_by_transfer WHERE transfer = ? AND NOT ("+isInside+")", append([]any{transfer}, inside(folder)...)...)
	of := s.covering()
	return slices.ContainsFunc(others, func(at wire.Location) bool { return of.holds(folder, at, "", true) }), err
}

// goAway returns the things that a request takes away as a whole, with their kinds as in items, unless nothing can be in them.
func (q *request) goAway() (all []item) {
	for i, it := range q.items {
		if q.originals != nil {
			it.kind = q.originals[i].kind // the item of the copy has none yet
		}
		if (it.how != byCopy || q.takesAway()) && !holdsNothing(it.kind) {
			all = append(all, it)
		}
	}
	return all
}

// refuseHeld returns in_use if something that goes away holds things that were deleted through another connection, or through another part of
// a combine. They would go along, and the list would not notice. An erase would even delete what nobody has seen counted. If nobody knows
// whether something was moved, both of its places count.
//
// The same is so for a move out of the trash that takes such a thing, or a part of it. If nobody hears how the move has ended, the other
// connection does not know that, and whoever empties its trash would delete for good what nobody has found.
func (q *request) refuseHeld(tx *sql.Tx) error {
	var going, parts places
	servers, isLent := map[string]bool{}, map[string]bool{} // isLent: something goes away from there through another connection
	add := func(all *places, it item) {
		for _, at := range q.of.of(it.source, kindOf(it.kind)) {
			all.addAs(at, it.source)
			servers[at.Connection] = true
			isLent[at.Connection] = isLent[at.Connection] || at.Connection != it.source.Connection
		}
	}
	for _, it := range q.goAway() {
		add(&going, it)
	}
	for _, it := range q.items {
		if it.how == byMove && it.trash == 0 && isInTrash(it.source.Path) {
			add(&parts, it)
		}
	}
	if len(servers) == 0 {
		return nil
	}
	holders, err := list(tx, scanText, "SELECT DISTINCT connection FROM trash UNION SELECT DISTINCT connection FROM doubts")
	if err != nil {
		return err
	}
	holder, held := wire.Location{}, []string(nil)
	for _, connection := range holders {
		root := wire.Location{Connection: connection}
		at := q.of.of(root, wire.Folder)
		isAlone := at[0] == root && !isLent[connection] // so the paths tell everything
		if isAlone || !slices.ContainsFunc(at, func(at wire.Location) bool { return servers[at.Connection] }) {
			continue
		}
		// What a bucket only hides is in no trash, and stays there when the folder around it goes.
		some, err := list(tx, scanLocation, "SELECT connection, place FROM trash WHERE connection = ?1 AND way <> 'versions' UNION ALL SELECT connection, source FROM doubts WHERE connection = ?1 UNION ALL SELECT connection, target FROM doubts WHERE connection = ?1", connection)
		if err != nil {
			return err
		}
		for _, at := range some {
			for _, place := range q.of.of(at, "") {
				p := placeOf(place)
				if part := cmp.Or(parts.at[p], parts.around[p]); part.Path != "" && isInTrash(at.Path) && !(part.Connection == connection && within(part.Path, at.Path, true)) {
					_, name := split(part.Path)
					refused := wire.Errorf(wire.CodeInUse, "“%s” was deleted through %s, perhaps with a folder around it. Put that back there, or copy this out of the trash.", name, q.of.labels([]string{connection}))
					refused.Details = &wire.Details{Connections: []string{connection}}
					return refused
				}
				thing, isHeld := going.holder(place)
				if !isHeld || held != nil && thing != holder || thing.Connection == connection && within(at.Path, thing.Path, true) {
					continue // or it goes along, see moveTrash
				}
				holder, held = thing, appendNew(held, connection)
			}
		}
	}
	if held == nil {
		return nil
	}
	_, name := split(holder.Path)
	refused := wire.Errorf(wire.CodeInUse, "“%s” holds things that were deleted through %s. Put them back or delete them for good there first.", name, q.of.labels(held))
	refused.Details = &wire.Details{Connections: held}
	return refused
}

func scanText(row scanner) (text string, err error) { return text, row.Scan(&text) }

// labels are the names of connections for a text.
func (c *covering) labels(ids []string) string { return labels(c.places, ids) }

func labels(places Places, ids []string) string {
	names := make([]string, len(ids))
	for i, id := range ids {
		names[i] = "“" + places.Label(id) + "”"
	}
	if last := len(names) - 1; last > 0 {
		return strings.Join(names[:last], ", ") + " and " + names[last]
	}
	return names[0]
}

// mayGo is refuseBuiltOn for a request that only the database knows. The transaction that makes it finds the same once more.
func (s *Service) mayGo(ctx context.Context, find func(tx *sql.Tx) (request, error)) error {
	var q request
	err := s.db.Read(ctx, func(tx *sql.Tx) (err error) {
		q, err = find(tx)
		return err
	})
	if err != nil {
		return err
	}
	return s.refuseBuiltOn(q)
}

// refuseBuiltOn returns in_use if another connection is built on something that a request takes away, or on something in it. It reads the
// store, which can take seconds, so it comes before the transaction. As long as the store cannot be read, nobody knows, and that is the
// error. Files go all the same: nothing is built on one. What comes back from the trash needs no question, because nothing is built on that.
func (s *Service) refuseBuiltOn(q request) error {
	things := q.goAway()
	if len(things) == 0 || q.operation == wire.OperationRestore {
		return nil
	}
	places := make([]wire.Location, len(things))
	for i, it := range things {
		places[i] = it.source
	}
	needed, err := s.places.BuiltOn(places...)
	if err != nil && q.operation == wire.OperationErase && !slices.ContainsFunc(places, s.files.IsLocal) {
		return nil // the transfer waits for the store, and nothing is built on what is in a trash
	}
	if err != nil || len(needed) == 0 {
		return err
	}
	in := "this folder"
	if len(q.items) > 1 {
		for _, at := range places {
			if some, err := s.places.BuiltOn(at); err == nil && len(some) > 0 {
				_, name := split(at.Path)
				in, needed = "“"+name+"”", some
				break
			}
		}
	}
	is, that := "is", "that connection"
	if len(needed) > 1 {
		is, that = "are", "these connections"
	}
	refused := wire.Errorf(wire.CodeInUse, "%s %s in %s. Remove %s first, or choose what is beside it.", labels(s.places, needed), is, in, that)
	refused.Details = &wire.Details{Connections: needed}
	return refused
}

// staysReadable returns an error if a step would bring a thing into an encrypted folder as it is, and nobody has said that this is right. A
// request is refused for its target, but only the steps see what is deeper in folders that are joined. And the folder can have become an
// encrypted one after the request. What comes back from the trash goes where it was, so only what has happened since then counts.
func (s *Service) staysReadable(t transfer, at wire.Location, kind string, deletedAt time.Time) error {
	if t.unencrypted {
		return nil
	}
	return s.places.Exposes(at, kindOf(kind), deletedAt)
}

// staysReadableIn is staysReadable for a thing that gets its place in one step and brings all that is in it along: an encrypted folder can be
// anywhere in that place, also one that has no file yet. hidden is what a bucket with versions shows again, and nil for everything else.
func (s *Service) staysReadableIn(at wire.Location, kind string, deletedAt time.Time, hidden func(part int) ([]Object, error)) error {
	if holdsNothing(kind) {
		return nil
	}
	encrypted, err := s.places.Holds(at, deletedAt)
	if err != nil {
		return err
	}
	for _, id := range encrypted {
		comes := true
		if hidden != nil {
			if comes, err = s.covering().showsIn(at, wire.Location{Connection: id}, hidden); err != nil {
				return err
			}
		}
		if !comes {
			continue
		}
		refused := wire.Errorf(wire.CodeBadRequest, "“%s” is an encrypted folder in this one by now, and everybody could read there what comes back. Remove that connection first, and move the files away from there before you open it again.", s.places.Label(id))
		if deletedAt.IsZero() {
			_, name := split(at.Path)
			refused = wire.Errorf(wire.CodeBadRequest, "“%s” is an encrypted folder in “%s”, and everybody could read there what this folder has in it. Choose another name or another place.", s.places.Label(id), name)
		}
		refused.Details = &wire.Details{Connection: id}
		return refused
	}
	return nil
}

// showsIn reports whether a deletion in a bucket with versions has hidden a file of a thing that is in a folder, perhaps deep in that thing.
// hidden returns what the deletion has written down, see Relocating.Known.
func (c *covering) showsIn(thing, folder wire.Location, hidden func(part int) ([]Object, error)) (bool, error) {
	things, folders := c.of(thing, wire.Folder), c.of(folder, wire.Folder)
	for part := 0; ; part++ {
		list, err := hidden(part)
		if err != nil || list == nil {
			return false, err
		}
		for _, o := range list {
			isFile := !strings.HasSuffix(o.Name, "/") // and not the marker of a folder
			if isFile && slices.ContainsFunc(things, func(thing wire.Location) bool {
				return slices.ContainsFunc(folders, func(folder wire.Location) bool {
					return thing.Connection == folder.Connection && within(thing.Path+o.Name, folder.Path, true)
				})
			}) {
				return true, nil
			}
		}
	}
}

// isSame reports whether two places can be the same one.
func (c *covering) isSame(one, other wire.Location, kind wire.EntryKind, ignoreCase bool) bool {
	return c.isWithin(one, kind, other, kind, ignoreCase) && c.isWithin(other, kind, one, kind, ignoreCase)
}

// needsOfAll returns the connections of needsOf for some places, together with those of everything in them: a copy of a whole combine needs
// the server of each part.
func (s *Service) needsOfAll(places []wire.Location) (all []string) {
	known := map[wire.Location]bool{{}: true} // there may be no target
	for _, at := range places {
		if known[at] {
			continue
		}
		known[at] = true
		for _, c := range s.needsOf(at).connections {
			all = appendNew(all, c)
		}
		for _, c := range s.serversIn(at) {
			all = appendNew(all, c)
		}
	}
	return all
}

// neededBy returns the connections that a transfer needs for what comes next, and for what the user has named.
func (s *Service) neededBy(tx *sql.Tx, t transfer) ([]string, error) {
	places, err := t.sources(tx)
	if err != nil {
		return nil, err
	}
	begun, err := list(tx, scanLocation, "SELECT target_connection, target_path FROM uploads WHERE transfer = ?1 UNION SELECT source_connection, source_path FROM uploads WHERE transfer = ?1", t.n)
	if err != nil {
		return nil, err
	}
	all := s.needsOfAll(slices.Concat([]wire.Location{t.target}, places, begun))
	for _, c := range t.connections {
		all = appendNew(all, c)
	}
	if next, err := s.findNext(tx, t, 0); err == nil { // otherwise the scheduler says what is wrong
		for _, st := range next.steps {
			for _, c := range st.connections {
				all = appendNew(all, c)
			}
		}
	}
	return all, nil
}

// isApart reports whether a move has to copy, because one rename cannot bring its things to the target: they get to another server, or are
// written with another key there. It is an error if that is so for only some of them.
func (s *Service) isApart(n wire.NewTransfer) (bool, error) {
	if n.Operation != wire.OperationMove || n.Target == nil {
		return false, nil
	}
	apart := 0
	for _, source := range n.Sources {
		if _, _, isTogether := s.places.Meet(source.Location, *n.Target); !isTogether && (source.Path != "" || source.Connection != n.Target.Connection) {
			apart++
		}
	}
	if apart > 0 && apart < len(n.Sources) {
		if slices.ContainsFunc(n.Sources, func(source wire.Source) bool { return source.Connection != n.Sources[0].Connection }) {
			return false, errManyConnections
		}
		return false, wire.Errorf(wire.CodeBadRequest, "some of these things are at the server of the target already, and the others are not; use one transfer for each").WithField("sources")
	}
	return apart > 0, nil
}

// together returns the sources and the target of a move in the first connection to which all of them lead, see Places.Meet.
func (s *Service) together(sources []wire.Source, target wire.Location) ([]wire.Source, wire.Location) {
	for isDeeper := true; isDeeper; { // a source that comes later can lead to the target only from further below
		isDeeper = false
		for _, source := range sources {
			if _, other, ok := s.places.Meet(source.Location, target); ok && other != target {
				target, isDeeper = other, true
			}
		}
	}
	sources = slices.Clone(sources)
	for i := range sources {
		if one, _, ok := s.places.Meet(sources[i].Location, target); ok {
			sources[i].Location = one
		}
	}
	return sources, target
}

// refuseTwice returns an error if two sources of a move or a delete are the same or in each other, and were chosen through two connections or
// two parts of a combine. The inner one would go along with the other one, and its entry in the trash would not.
func (s *Service) refuseTwice(of *covering, sources []wire.Source) error {
	type chosen struct {
		way string // to it: a connection, and in a combine also the part
		all places
	}
	var groups []*chosen
	for _, source := range sources {
		way := s.partOf(source.Location)
		var own *chosen
		for _, g := range groups {
			if g.way == way {
				own = g // here the paths tell everything
				continue
			}
			for _, at := range of.of(source.Location, source.Kind) {
				other, isTwice := g.all.meet(at)
				if !isTwice {
					continue
				}
				inner, outer := source.Location, other
				if of.isWithin(other, "", source.Location, "", true) && !of.isWithin(source.Location, "", other, "", true) {
					inner, outer = outer, inner
				}
				_, name := split(inner.Path)
				_, around := split(outer.Path)
				if of.isSame(inner, outer, "", true) {
					return wire.Errorf(wire.CodeBadRequest, "“%s” was also chosen through “%s”. Choose only one of them.", name, s.places.Label(outer.Connection)).WithField("sources")
				}
				return wire.Errorf(wire.CodeBadRequest, "“%s” is also in “%s”, which was chosen through “%s”. Choose only one of them.",
					name, around, s.places.Label(outer.Connection)).WithField("sources")
			}
		}
		if own == nil {
			own = &chosen{way: way}
			groups = append(groups, own)
		}
		for _, at := range of.of(source.Location, source.Kind) {
			own.all.addAs(at, source.Location)
		}
	}
	return nil
}

// partOf returns the connection of a place, and in a combine also the names that say which part it is: from there on, the way does not change.
func (s *Service) partOf(at wire.Location) string {
	way := s.places.Depends(at)
	part := wire.Location{Connection: at.Connection}
	for rest := at.Path; rest != "" && !slices.Equal(s.places.Depends(part), way); {
		var name string
		name, rest, _ = strings.Cut(rest, "/")
		part.Path = join(part.Path, name)
	}
	return part.Connection + ":" + part.Path
}
