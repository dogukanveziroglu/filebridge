package changes

import "io/fs"

// Mode is who may use the file of a change at the server, with the nine bits of Unix. Where the server knows no permissions, it means
// nothing.
type Mode struct {
	Bits fs.FileMode `json:"bits"`
	From ModeFrom    `json:"from"`
}

// ModeFrom says where a Mode comes from, and so what it means.
type ModeFrom string

const (
	// ModeSet is for bits that a program has set, as with chmod. The file gets exactly these.
	ModeSet ModeFrom = "set"
	// ModeMade is for those with which a program has made the file. Whoever could not read it with them gets nothing, and all others get what
	// they have with every new file there. That goes by the settings of the server and not by those of this computer, which nobody has made for it.
	ModeMade ModeFrom = "made"
	// ModeBase is for those of the file at the server that a program has changed. A version that takes its place has its permissions
	// anyway. But the file can be gone by then, or the version has to go to another name: then it must not be open to more people.
	ModeBase ModeFrom = "base"
)

const (
	read     = 0o4
	start    = 0o1
	ofGroup  = 3
	ofOthers = 0
)

// NewMode returns nil if nobody knows the bits, or if they mean nothing beside those that every new file gets: everybody can read it, and
// nobody can start it.
func NewMode(bits fs.FileMode, from ModeFrom) *Mode {
	bits = bits.Perm()
	switch {
	case from == ModeSet:
		bits |= 0o400 // or nobody could prove the copy
	case bits == 0, bits&0o044 == 0o044 && bits&0o111 == 0:
		return nil
	}
	return &Mode{bits, from}
}

// elsewhere is for a file that a program gives another place. What the server had at the old one says nothing about the file that it replaces there,
// and that can be open to more people, or belong to another group.
func (m *Mode) elsewhere() *Mode {
	if m == nil || m.From != ModeBase {
		return m
	}
	both := m.Bits >> ofGroup & m.Bits & 0o7
	return madeWith(m.Bits&0o700 | both<<ofGroup | both)
}

// madeWith is NewMode for bits that were worked out. If they let nobody in, they shut everybody out, and do not say that nobody knows them.
func madeWith(bits fs.FileMode) *Mode { return NewMode(bits|0o400, ModeMade) }

// Shuts reports whether somebody may not read the file. Then it must not be open to him for a moment.
func (m *Mode) Shuts() bool { return m != nil && m.Bits&0o044 != 0o044 }

// Most is what all others than the owner may do with the file while it arrives.
func (m *Mode) Most() fs.FileMode {
	if !m.Shuts() {
		return fs.ModePerm
	}
	return m.Of(fs.ModePerm, true)
}

// IsWhole reports whether it says everything about a new file, whatever others get there.
func (m *Mode) IsWhole() bool { return m.From == ModeSet || m.Of(fs.ModePerm, true)&0o077 == 0 }

// Of returns the bits for the file, if it had some others without this. isNew says that it takes the place of no other one.
func (m *Mode) Of(usual fs.FileMode, isNew bool) fs.FileMode {
	switch {
	case m == nil, m.From == ModeBase && !isNew:
		return usual
	case m.From == ModeSet:
		return m.Bits
	}
	group, others := m.Bits>>ofGroup&0o7, m.Bits>>ofOthers&0o7
	if m.From == ModeBase { // the new file can belong to another group
		group &= others
		others = group
	}
	bits := usual &^ 0o077
	if m.Bits&0o100 != 0 {
		bits |= 0o100
	}
	for by, may := range map[int]fs.FileMode{ofGroup: group, ofOthers: others} {
		gets := usual >> by & 0o7
		if may&read == 0 {
			gets = 0
		} else if may&start != 0 && gets&read != 0 {
			gets |= start
		}
		bits |= gets << by
	}
	return bits
}
