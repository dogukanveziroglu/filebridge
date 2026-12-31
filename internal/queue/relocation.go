package queue

import (
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Phase is how far a relocation has come.
type Phase string

// The phases.
const (
	// PhaseCopy makes copies and proves them. Every original stays.
	PhaseCopy Phase = "copy"
	// PhaseRemove takes away what is at the old place and was just seen at the new one. Nobody goes back from here. A
	// relocation with WayVersions begins with it, because each object has only one step.
	PhaseRemove Phase = "remove"
	// PhaseUndo takes the copies away again: each one that has Object.Copy and whose original was just seen, and in the trash
	// each one that Save has.
	PhaseUndo Phase = "undo"
)

// Relocation is one thing that gets another place in an object store.
type Relocation struct {
	ID         string // unique for ever, like that of a Move; for a deletion, also that of the entry in the trash
	Connection string
	Way        wire.Way
	// From and To are its places. With WayVersions nothing moves: To is empty for a deletion, and From for the way back.
	From, To string
	// Kind says which one is meant if a file and a folder have the same name. Empty and both there: Refused, with changed.
	Kind  wire.EntryKind
	Size  *int64 // of a file, as somebody has seen it; another one is a Refused error, with changed
	Phase Phase
	// Begun says that Relocating.Counted was called, and so that nobody else had the new name then.
	Begun bool
}

// Relocating is how Relocate writes down what it does, one call at a time and none after its end. If one of the functions
// returns an error, Relocate sends nothing more and ends with that.
type Relocating struct {
	// Stop is closed when somebody pauses or cancels, and nil if that does not count any more. Then Relocate sends nothing more,
	// saves the answers to what is on its way, and ends with context.Canceled. So no copy appears after PhaseUndo has looked.
	Stop <-chan struct{}
	// Counted is called when everything was read, and nothing was sent that changes the thing. Then the next call has Begun.
	// The error can also say that the relocation has to wait until others have ended, because their lists are in memory.
	// For a deletion with WayVersions it is also the Seal: an error if somebody has paused or cancelled the transfer.
	Counted func(c Counted) error
	// Known returns a part of what Save has written, from 0 on, and nil after the last one. For the way back with WayVersions,
	// that is what the deletion has written, and as long as nothing has Begun, the error can say the same as that of Counted. In PhaseRemove it can be nothing: then every twin is proven anew.
	Known func(part int) ([]Object, error)
	// Save writes down up to 1,000 objects as one part, or writes it once more. A deletion with WayVersions has saved all of
	// them before Counted. A copy is saved before it is sent, and again with Copy within a second after its answer; what was
	// not sent after all, or was refused because somebody else has the name, is taken out again. As long as nothing has Begun,
	// the queue forgets all parts of a copy or of a deletion before each call. It never forgets or changes those of an entry
	// in the trash, so the way back with WayVersions does not call Save.
	Save func(part int, list []Object) error
	// Seal is called when all copies are there and proven. nil means that the database has PhaseRemove, that what is in a
	// trash inside of the thing has its new place there, and that nobody has paused or cancelled the transfer before.
	Seal func() error
	// Moved says how far it is, and that the server answers. Done also has what earlier calls have done. If objects go one by
	// one, it comes after some of them and not only after a thousand, or the user believes that nothing happens.
	// ObjectsCounting comes for each 1,000 objects: if there is no room for more, Stop is closed.
	Moved func(p wire.ObjectProgress)
	// Warn gets a sentence for the user about what is not as he expects it, for example what is still at the old place.
	Warn func(text string)
	// Beside returns the name of a file that comes back with WayVersions beside something newer: "a (2).txt" for "a.txt" and 2. All names are
	// those at the server, and fits says whether one is short enough there. folder is how a folder with the new name would be written, if that
	// is another way, because then nothing may have that one either. An empty file means that the old name gets the number as it is, and so does
	// no Beside at all. Only an encrypted folder has one, because no password opens a name that somebody has added a number to.
	// Unlike the others, it writes nothing down, and is called for several files at once.
	Beside func(name string, number int, fits func(name string) bool) (file, folder string, err error)
	// FolderOf returns how a folder is written that the user sees with the same name as a file. Both names are those at the server. It is empty
	// if that is the same one, and so it is for every file if there is no FolderOf. Like Beside, it is only for an encrypted folder.
	FolderOf func(name string) string
}

// Counted is what a relocation is about.
type Counted struct {
	Kind           wire.EntryKind
	Objects, Bytes int64
	// Earlier are the versions right below those that a deletion hides, down to the next marker, and EarlierBytes their size.
	Earlier, EarlierBytes int64
}

// Object is what has to be known of one object.
type Object struct {
	Name string `json:"n"` // what comes in its key after that of the chosen thing, byte by byte; "" for a file, and in a copy also for the marker of a folder
	Size int64  `json:"s"`
	// Plain is the size that the user knows, for a file in an encrypted folder that is the chosen thing itself.
	Plain *int64 `json:"z,omitempty"`
	ETag  string `json:"e"` // of the original
	// Unsized says that nobody knows the size, because the service does not say it. For a deletion with WayVersions only.
	Unsized bool `json:"u,omitempty"`
	// Copy is the ETag from the answer to a copy, and empty if it was perhaps sent. Parts is the id of one that is made in
	// parts and has not ended. For a deletion with WayVersions it is "open" from right before a request to hide the object until
	// somebody knows what has become of it.
	Copy  string `json:"c,omitempty"`
	Parts string `json:"p,omitempty"`
	// Version is the id of the version that a deletion hides, or of the copy, if it has one, and empty for the marker of a
	// folder of which nothing is left. Marker is that of the marker above it, or empty as long as nobody has seen it: then
	// it is the one right above.
	Version string `json:"v,omitempty"`
	Marker  string `json:"m,omitempty"`
	// Beside says that a deletion with WayVersions was only about a file, and that a folder had the same name, for the user or at the server.
	// So the file can have that again.
	Beside bool `json:"f,omitempty"`
}
