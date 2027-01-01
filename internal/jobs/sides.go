package jobs

import (
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Named returns how sentences call the two sides of a job, see "Words" in the design: by the last name of the folder and by the connection. If both would
// have one name, by the whole paths. label returns the name of a connection.
func Named(label func(connection string) string, a, b wire.Location) (nameA, nameB string) {
	short := func(at wire.Location) string {
		name := at.Path[strings.LastIndexByte(at.Path, '/')+1:]
		switch {
		case at.Connection == wire.LocalID && name == "":
			return names.OnThisComputer("")
		case at.Connection == wire.LocalID:
			return name
		case name == "":
			return "all of " + label(at.Connection)
		}
		return name + " (" + label(at.Connection) + ")"
	}
	if nameA, nameB = short(a), short(b); nameA != nameB {
		return nameA, nameB
	}
	long := func(at wire.Location) string {
		if at.Connection == wire.LocalID {
			return names.OnThisComputer(at.Path)
		}
		return label(at.Connection) + ":" + at.Path
	}
	if nameA, nameB = long(a), long(b); nameA != nameB {
		return nameA, nameB
	}
	return a.Connection + ":" + a.Path, b.Connection + ":" + b.Path // two connections with one name
}

func (s *Service) named(a, b wire.Location) (nameA, nameB string) { return Named(s.Files.Label, a, b) }

// name is named for one side of a job.
func (s *Service) name(j job, side compare.Side) string {
	a, b := s.named(j.a, j.b)
	if side == compare.B {
		return b
	}
	return a
}
