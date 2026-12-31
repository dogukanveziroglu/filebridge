package connection

import (
	"fmt"
	"strings"

	"golang.org/x/text/unicode/norm"

	"github.com/dogukanveziroglu/filebridge/internal/address"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Names turns a path as it is on a server, or on this computer, into one of the engine, and back. typ is the provider.
type Names interface {
	FromServer(typ, path string) string
	ToServer(typ, path string) string
}

// sameNames is for tests without rclone.
type sameNames struct{}

func (sameNames) FromServer(_, path string) string { return path }
func (sameNames) ToServer(_, path string) string   { return path }

// Address says what somebody means with an address: the saved connections that have the place, and what a new one would need. No server is
// asked and nothing is saved, because an address can come from a stranger. No error repeats it, because a password can be in it.
func (s *Service) Address(typed wire.TypedAddress) (wire.Address, error) {
	found := wire.Address{Matches: []wire.Match{}, OtherRoot: []string{}, Types: []string{}, Options: map[string]string{}, LeftOut: []string{}, Notes: []wire.ImportNote{}}
	text := strings.TrimSpace(typed.Address)
	if path, ok := names.InBuiltIn(text, true); ok && s.HasDrives && !strings.HasPrefix(text, "/") {
		place, err := address.Read("/" + path) // as in a command, C:/x is a folder also if a connection has the name C
		if err != nil {
			return wire.Address{}, err
		}
		return s.here(found, place)
	}
	if place, err := address.Read(text); err == nil && address.HasScheme(text) && place.Connection == wire.LocalID {
		return s.here(found, place) // no saved connection can be meant, so this works while the store is locked
	}
	saved, err := s.store.Connections()
	if err != nil {
		return wire.Address{}, err
	}
	if !address.HasScheme(text) { // a name can look like a server, and it was there before
		if found.Matches, err = s.named(text, saved); err != nil {
			return wire.Address{}, err
		}
	}
	isNamed := len(found.Matches) > 0
	place, err := address.Read(text)
	if isNamed && err == nil && place.Connection == "" && strings.Contains(text, ":") {
		// A connection gets the name of its server, so nas.example:2222 is that port if one leads there, and not a folder.
		if matches, others := s.fitting(place, saved, typed.Highest); len(matches)+len(others) > 0 {
			isNamed = false
		}
	}
	switch {
	case isNamed && (err != nil || place.Connection != ""):
		return found, nil
	case err != nil:
		return wire.Address{}, err
	case place.Connection == wire.LocalID:
		return s.here(found, place)
	case place.Connection != "":
		return wire.Address{}, wire.Errorf(wire.CodeNotFound, "no connection has this name; for a server, write its kind in front of it, such as sftp:// or https://").WithField("address")
	}

	if !isNamed {
		found.Matches, found.OtherRoot = s.fitting(place, saved, typed.Highest)
	}
	if len(found.Matches)+len(found.OtherRoot) == 0 { // or nobody could save the new connection
		if err := policy.CheckTransport(place.Types[0], place.Options); err != nil {
			return wire.Address{}, err
		}
	}
	found.Types, found.Options, found.Root = place.Types, place.Options, place.Root
	found.Start = s.Names.FromServer(place.Types[0], place.Path)
	found.Label = freeLabel(place.Name(), saved)
	found.LeftOut, found.Notes = append(found.LeftOut, place.LeftOut...), append(found.Notes, place.Notes...)
	return found, nil
}

// FromServer returns a path as the engine writes it, for one as the server has its names.
func (s *Service) FromServer(typ, path string) string { return s.Names.FromServer(typ, path) }

// here adds a place on this computer to what was found.
func (s *Service) here(found wire.Address, place address.Place) (wire.Address, error) {
	path := place.Path
	if place.FromHome {
		home, ok := s.homeFolder()
		if !ok { // without it, the path would begin in the root folder, or at the list of the drives
			return wire.Address{}, wire.Errorf(wire.CodeNotFound, "nobody knows the home folder of this user, or it is on no disk of this computer, so ~ leads nowhere here; write the whole path of the folder").WithField("address")
		}
		path = strings.TrimSuffix(home+"/"+path, "/")
	}
	found.Matches = append(found.Matches, wire.Match{Connection: wire.LocalID, Path: s.Names.FromServer("local", path)})
	found.LeftOut = append(found.LeftOut, place.LeftOut...)
	return found, nil
}

// hidesPassword reports whether a folder behind the name of a connection can be a password and a server, as in anna:a/b@nas.example.
func hidesPassword(folder string) bool { return strings.LastIndex(folder, "@") > 0 }

// named returns the places that are written as the name or the id of a connection, and perhaps a colon and a path. Several connections can
// have a name, and a name can have a colon in it.
func (s *Service) named(text string, saved []store.Connection) ([]wire.Match, error) {
	matches, isUnclear := []wire.Match{}, false
	if path, ok := behind(text, wire.LocalID); ok {
		matches, isUnclear = append(matches, wire.Match{Connection: wire.LocalID, Path: path}), hidesPassword(path)
	}
	var onlyAWay error
	for _, c := range saved {
		path, ok := behind(text, c.ID)
		if !ok {
			path, ok = behind(text, c.Label)
			isUnclear = isUnclear || ok && hidesPassword(path)
		}
		if !ok {
			continue
		}
		if err := HasFiles(c.Label, c.Type); err != nil {
			onlyAWay = err
			continue
		}
		matches = append(matches, wire.Match{Connection: c.ID, Path: path})
	}
	switch {
	case isUnclear: // or the password would be on the screen, and go to the server of this connection
		return nil, wire.Errorf(wire.CodeOptionInvalid, "this can be a connection and a folder, or a user and a password; open the connection and go to the folder there, or write the kind of the server in front of it, such as sftp://").WithField("address")
	case len(matches) > 0:
		return matches, nil
	}
	return matches, onlyAWay
}

// behind returns the path behind a name and a colon. ok is false if the text does not begin with the name.
func behind(text, name string) (path string, ok bool) {
	parts := strings.SplitN(text, ":", strings.Count(name, ":")+2)
	last := min(strings.Count(name, ":")+1, len(parts))
	return strings.Trim(strings.Join(parts[last:], ""), "/"), sameLabel(strings.Join(parts[:last], ":"), name)
}

func sameLabel(one, other string) bool { return norm.NFC.String(one) == norm.NFC.String(other) }

// fitting returns the connections that have a place. Of those that sign in as the same user, only the ones with the deepest root count, or
// with the highest one. If there are none, otherRoot has the ids of those to the same server.
func (s *Service) fitting(place address.Place, saved []store.Connection, highest bool) (matches []wire.Match, otherRoot []string) {
	matches, otherRoot = []wire.Match{}, []string{}
	users := map[string]string{} // that sign in if a connection names nobody
	for _, typ := range place.Types {
		if form, err := s.catalog.Provider(typ); err == nil {
			for _, f := range form.Fields {
				if f.Name == "user" {
					users[typ] = f.Default
				}
			}
		}
	}
	fits, wanted := make([]address.Fit, len(saved)), map[string]int{}
	for i, c := range saved {
		if c.Options != nil && c.Options["user"] == "" && users[c.Type] != "" {
			c.Options["user"] = users[c.Type]
		}
		fits[i] = place.Fit(c.Type, c.Root, c.Options)
		if fits[i].Inside {
			if depth, ok := wanted[fits[i].Account]; !ok || (fits[i].Depth > depth) != highest {
				wanted[fits[i].Account] = fits[i].Depth
			}
		} else if fits[i].Server {
			otherRoot = append(otherRoot, c.ID)
		}
	}
	for i, c := range saved {
		if fits[i].Inside && fits[i].Depth == wanted[fits[i].Account] {
			matches = append(matches, wire.Match{Connection: c.ID, Path: s.Names.FromServer(c.Type, fits[i].Path)})
		}
	}
	if len(matches) > 0 {
		otherRoot = []string{}
	}
	return matches, otherRoot
}

// freeLabel returns a name with a number behind it if another connection has it.
func freeLabel(name string, saved []store.Connection) string {
	const room = len(" 10000")
	if len(name) > maxLabel-room {
		name = name[:maxLabel-room] // it is ASCII
	}
	taken := make(map[string]bool, len(saved))
	for _, c := range saved {
		taken[c.Label] = true
	}
	label := name
	for n := 2; taken[label]; n++ {
		label = fmt.Sprint(name, " ", n)
	}
	return label
}

// addressOf returns the address of the folder where a connection starts, or "" if no address can say that.
func (s *Service) addressOf(c store.Connection) string {
	text, ok := address.Write(c.Type, c.Root, s.Names.ToServer(c.Type, c.Start), c.Options)
	if !ok {
		return ""
	}
	return text
}
