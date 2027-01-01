// Package queue copies files between connections, gives them other places in their own, puts them
// into the trash and back, and deletes for good what is there. Its database is the only truth about
// what has been asked, what is done and what comes next. See docs/design/engine.md, section 8.
package queue

import (
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

type newFileKey struct{}

// WithNewFileItem gives the temporary file of one NewFile a name that the next try for it finds again: that of an upload with this id. What is there gets its
// name if it has exactly the content of the call. Anything else there stays as it is, and the file gets a fresh temporary name, as without an id. So
// it does where a server cannot refuse a name that is taken. The id must be for this one place, and nobody else may have it.
func WithNewFileItem(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, newFileKey{}, id)
}

// NewFileItem returns that id, or "".
func NewFileItem(ctx context.Context) string {
	id, _ := ctx.Value(newFileKey{}).(string)
	return id
}

// Files is what the queue needs from the backends. internal/rcl/transfer implements it.
// Every method can be called again after it was interrupted at any point. Errors are
// wire.Errors; the queue decides from the code whether to wait, to try again or to give up.
//
// A place can be in a connection that is built on another one. Then internal/engine is in front of it, and all that comes from here is what
// the user knows: names, sizes and the content of files as they are without the encryption. Only what belongs to a copy itself says how the
// server has it, see Receipt. An error is a ConnectionError with the connection whose server has the place, or with the encrypted folder for
// wrong_password. If the user has not named that one, the details have it too.
type Files interface {
	// Stat describes one path. It returns path_not_found only when that is certain.
	Stat(ctx context.Context, at wire.Location) (wire.Entry, error)
	// List returns one folder, with the rules of Runtime.List. See also WithNews.
	List(ctx context.Context, at wire.Location) (wire.Listing, error)
	// Folder returns nil only if a path is certainly a folder, and path_not_found only if there
	// is certainly none. It does not have to read the folder. mount is where the disk is mounted
	// that has the path, also if the folder is missing. It tells a disk from the empty folder
	// below its mount point, and is empty where nobody can do that, as on a server.
	Folder(ctx context.Context, at wire.Location) (mount string, err error)
	// HasFolder reports whether a folder is there in an object store: a marker, or anything below the name. Folder says yes
	// to every free name there, because a copy can go to it. The error is errors.ErrUnsupported for everything else. A bucket
	// itself is one.
	HasFolder(ctx context.Context, at wire.Location) (bool, error)
	// Has asks for one file or folder, with one request and without reading a folder. It is
	// false only if the server says that there is no such item. The error is
	// errors.ErrUnsupported, tested with errors.Is, if the backend has no such request: FTP,
	// object stores and all wrappers, for example. That never changes for a connection.
	Has(ctx context.Context, at wire.Location) (bool, error)
	// MakeFolder makes a folder and the folders above it. It is no error if it exists.
	MakeFolder(ctx context.Context, at wire.Location) error
	// NewFile makes an empty file and replaces nothing: ErrExists. The folder has to be there, and the name must not be in its
	// list, also not in another case if the target ignores that, or as a folder: behind a wrapper, nobody asks for one with the
	// name. After a Refused error nothing has happened, and after every other one the file can be there.
	//
	// content is nil, except from the layer for encrypted folders: there, a file without content has a head. A file with content gets
	// its name only when it is whole, or nobody could open it.
	NewFile(ctx context.Context, at wire.Location, content []byte) (wire.Entry, error)
	// Mark writes a small file under the temporary name of an upload, so that Has can tell later
	// whether the folder is still the same. It makes no folder. Discard deletes the file. The error
	// is errors.ErrUnsupported if the target has no temporary names. After a Refused error, this call has written nothing.
	Mark(ctx context.Context, u Upload) error
	// Names says how the target compares names. Only two parts of a combine can have different rules in one connection: whatever is in one
	// of them has those of its root.
	Names(ctx context.Context, at wire.Location) (Names, error)
	// IsLocal reports whether a place is on a disk of this computer: in the built-in connection, in one that the user has
	// made for a folder, or in one that is built on such a one. It asks nobody, so the answer is there also if a disk is gone or a
	// server is offline.
	IsLocal(at wire.Location) bool

	// Upload copies a file and verifies it. Afterwards the data is either under the
	// temporary name of the upload or, if the target shows no half-written files, already
	// under its final name; Receipt.Committed says which. It never replaces a file, and
	// returns ErrExists if the final name is taken, and for one that Replaces also if a server that
	// ignores case has the name in two spellings. Discard comes after every other error, except for a
	// Refused one: then nothing was sent. The error is a ConnectionError if it is certain which of the
	// two connections it is about. If the upload has a Half, what that says stays after every error, and the queue decides whether the
	// next call goes on with it.
	Upload(ctx context.Context, u Upload, progress func(Progress)) (Receipt, error)
	// Commit gives an upload its final name. It returns ErrExists if the name is taken, and
	// nil if an interrupted Commit had already done it. After ErrExists it can be called
	// again for the same upload with another name in the same folder. ErrDamaged means that the
	// temporary file is not what Upload has proven any more, or gone. ErrAtWork means that the server
	// may still be at work on an earlier call, and that what has the name can be the first part of the copy.
	// The code changed means that the copy perhaps had its name, and that what has the name is not what Upload
	// has proven: the server has damaged it, or somebody has changed it. Nothing was done with that. An Unproven
	// error means that the copy perhaps has its name, but that nobody could look at it or read it there.
	Commit(ctx context.Context, u Upload, r Receipt) error
	// Replace is Commit for a name that a file has. That file goes to its place in the trash first,
	// with one rename, and right after that the upload gets the name. Nothing is ever overwritten or
	// deleted, except for a file that another program makes between the two renames on a server that cannot be
	// asked to keep it, see section 11 of docs/design/engine.md. Before the first rename, the temporary file is
	// still what Upload has proven, the folder of the place is there, and the new file has the permissions of the
	// old one, where the target has any and they can be set.
	//
	// It can be called again after it was interrupted at any point, and finds out by looking how far it
	// has come. If the second rename is certainly refused, or the temporary file is no good, it takes the
	// old file back by itself, but never after an answer that nobody knows: a late rename could then
	// overwrite the old file. Kept.Old is what is at the place when the call has ended; that counts with
	// nil and with the errors that are named here:
	//
	//   - ErrExists: something has the name again although the old file is at its place already. The
	//     next call needs another place.
	//   - changed: what has the name is not Seen, or no file. With Kept.Old it means that the upload has
	//     had its name, and that somebody has changed it or the server has damaged it since; nothing was done
	//     with that.
	//   - ErrDamaged: the temporary file is gone, or not what was proven. The old file has its name.
	//   - path_not_found: the folder of the place is missing, and the old file was not touched.
	//   - ErrNotMoved, only with Ask: the old file is still at its name.
	//   - ErrCannotMove, or a Refused error: the server has refused. The old file has its name.
	//
	// After ErrAtWork and every other error nobody knows: the old file can also be at the place without being
	// seen. If neither the temporary file nor the folder of the place is there, this can be another disk, and
	// that is such an error, whatever has the name.
	//
	// Where a link can be hidden, a call with Ask finishes what may have begun if the name is free, although
	// nothing is at the place. Kept.Unseen says so then, and Kept.Warning where to look. As long as nothing has the name,
	// the upload is needed: the next call gives it the name.
	//
	// ErrAtWork can last for two minutes after the server has answered again, because until then a rename without an
	// answer can still happen, and over WebDAV for five with Ask. The new file can have its name by then, but on some servers
	// the way back of the old one could still take that away.
	Replace(ctx context.Context, u Upload, r Receipt, old Old) (Kept, error)
	// TimeStep says how exactly the target keeps the time of a file: a copy of a file has the same time,
	// except for less than this. It is 0 if the target shows other times, such as that of the upload.
	// marker is one that Mark has written; its time tells.
	TimeStep(ctx context.Context, marker Upload) (time.Duration, error)
	// Discard deletes what an interrupted upload has left: the temporary name of exactly
	// this upload, or the final name if the upload went there directly and never finished.
	// It must not delete anything else, whatever has happened to the names meanwhile. A
	// complete file under the final name that may be from this upload stays if that cannot
	// be proven; the next Upload recognises it by its content.
	Discard(ctx context.Context, u Upload) error

	// SHA256 reads a file and returns the hash of its content, which is the plain one, see Receipt.Content. The error is changed if it is
	// another one than seen, or if it changes meanwhile, and Unreadable if it is damaged. It says how far it is, see WithNews.
	SHA256(ctx context.Context, at wire.Location, seen wire.Entry) (string, error)

	// Facts says what somebody can rely on who compares a folder with another one. It asks as little as it can, and changes nothing. IgnoreCase is what this
	// folder does; Names only knows what is so for all of the connection.
	Facts(ctx context.Context, at wire.Location) (Facts, error)
	// Disks returns the disks of this computer on which files of a folder are, that of the folder itself first, also if the folder is missing. It
	// reads the table of the mounts, and asks no disk. It is nil for a server, and for a folder of which nobody can say it.
	Disks(ctx context.Context, at wire.Location) ([]Disk, error)
	// Detail asks for this one name, never with a list of its folder, and returns everything that the answer says, also Entry.Stamp and
	// Entry.Hash, and the time that a copy keeps. path_not_found is a proof. The error is errors.ErrUnsupported, tested with errors.Is, if the
	// service cannot be asked like that, as over FTP.
	Detail(ctx context.Context, at wire.Location) (wire.Entry, error)

	// Look describes one thing without reading the folder that it is in, where the server can say
	// it in another way. A symbolic link of the local disk is a link. Most servers show what a
	// link leads to instead. The error is path_not_found only if there is certainly nothing.
	Look(ctx context.Context, at wire.Location) (wire.Entry, error)
	// IsLink reports whether something is a symbolic link, also if the server shows it as what it leads to. child is the
	// name of something in it, or empty: some servers tell only by that. It is false where a server does not say what is
	// a link, as over WebDAV. If one says only that it cannot tell, that is an error, and so is path_not_found if one of
	// the two is not there.
	IsLink(ctx context.Context, at wire.Location, child string) (bool, error)
	// SetMode changes who can use a file or a folder, and returns the bits that it has then. If the server refuses, that is only
	// an error if somebody can read it who should not: remote_denied. The other ones are path_not_found, and
	// errors.ErrUnsupported if the server knows no permissions, or says yes and changes nothing.
	SetMode(ctx context.Context, at wire.Location, mode changes.Mode) (now fs.FileMode, err error)
	// SetsTimes returns errors.ErrUnsupported if SetTime cannot work at a place. As soon as the connection is made, that costs no request.
	SetsTimes(ctx context.Context, at wire.Location) error
	// SetTime gives a file another time, and returns how the server has shown it before that and shows it now: that time can be less exact. If it
	// has the time already, that is no error. The other ones are changed if the file is not the one that somebody has seen, path_not_found, and
	// errors.ErrUnsupported if the server cannot set or keep this time.
	SetTime(ctx context.Context, at wire.Location, seen wire.Entry, to time.Time) (before, now wire.Entry, err error)
	// Move gives one thing another place in its connection, with one request, and never through the
	// engine. It replaces nothing, makes no folder, and does not follow a symbolic link. nil means
	// that the thing is at its new place and not at the old one any more. The other answers:
	//
	//   - ErrExists: something has the new name. path_not_found: there is nothing at the old place,
	//     or the folder of the new one is missing. ErrCannotMove: the server cannot do it, because the
	//     places are on two disks, for example. After these, nothing has happened.
	//   - A Refused error: nothing has happened either, and the error says why.
	//   - ErrPartly: the thing is at both places, at each of them perhaps only in part.
	//   - ErrNotShown, only with Again: the server shows it at neither place. It can be at its new one,
	//     as a link that leads nowhere from there, or the disk with both is not mounted, or somebody has
	//     taken it away.
	//   - ErrAtWork: the server has not answered an earlier call yet that this one has to wait for, or it
	//     may go on with that without an answer. It can need minutes for a large folder, and before that
	//     nobody can look. If the connection was lost, or the engine has started since, the rename can also
	//     still be on its way. So the same is not sent again for two minutes after the server has answered
	//     again, and nobody says ErrNotMoved before that, unless a look finds the thing at its new place.
	//   - Every other error: nobody knows. The server may still do it, or have done it. The next call
	//     needs Again.
	Move(ctx context.Context, m Move) error
	// CanMove returns the error with which Move certainly could not take a thing to the trash beside it: ErrCannotMove, or
	// in_use if a disk is mounted in it. It changes nothing. nil proves nothing, and every other error says that nobody
	// has found out. A move to another connection asks before it copies anything.
	CanMove(ctx context.Context, at wire.Location, kind wire.EntryKind) error
	// TrashFolder makes the folder for what one operation takes out of a folder, and returns its
	// path. It is <folder>/.filebridge-trash/<operation>, or another one if the server refuses that;
	// IsTrash knows them all. It is no error if it exists. The error is path_not_found if the folder
	// itself is missing, which can be on a disk that is not mounted, and ErrAtWork as for Move.
	TrashFolder(ctx context.Context, folder wire.Location, operation string) (path string, err error)
	// Tidy removes a folder that TrashFolder has made, if nothing is in it any more. Whether that
	// has worked is not important.
	Tidy(ctx context.Context, at wire.Location)

	// Erase deletes things for good that are side by side in one folder that TrashFolder has made. A
	// folder goes with everything in it. Nobody can undo that, so in every doubt a thing stays:
	//
	//   - Nothing on the way from the trash to a thing may be a symbolic link. A link in the place of a
	//     thing or inside of it is deleted itself, never what it leads to. If a server does not say
	//     what is a link, and nobody can find out, the folder stays.
	//   - If a disk is mounted in a folder, all of it stays, with in_use. Where a server does not say so
	//     before, only the folder with the disk stays, and the rest goes.
	//   - What is not the thing of the list, by its kind, or the size and the time of a file, stays,
	//     with changed. A link on a server can have been listed as what it leads to.
	//
	// Erase calls on.Ended for each thing that it is done with. After a call that has ended early it can
	// be called again, and goes on with what is left. Meanwhile the rest of a folder can be scattered over
	// names of the engine in the same place, made from the ID, so nobody can put it back any more. The
	// order of the things is not fixed. The errors:
	//
	//   - path_not_found: the folder itself is not there; perhaps its disk is not mounted. changed: it
	//     is not the one of the operation, or a link leads to it. cannot_erase: this connection cannot
	//     do it. After these, nothing has happened.
	//   - ErrAtWork: an earlier request there has not ended yet.
	//   - Every other error: things without an end can be gone, or a part of them.
	//
	// If ctx ends, Erase sends nothing more, but a server can go on with what it was asked for, also
	// after a restart of the engine. So after every call that has not come to its end, somebody has to
	// call again, at least with Ask, before anything else is done in the folder. An engine that finds a call of
	// the one before it begins with Ask, until the error is not ErrAtWork: a call without it says that no other
	// engine has asked for something there that can still be at work.
	Erase(ctx context.Context, e Erase, on Erasing) error

	// Store says how an object store keeps what is deleted at a path. It changes nothing, and asks the service each
	// time, because the owner of a bucket can change that. The error is errors.ErrUnsupported, tested with errors.Is, for
	// everything that has no Relocate: folders, wrappers and the stores that filebridge cannot change yet. That costs no
	// request. For a bucket itself, and if an option of the connection is in the way, the error is a Refused one.
	Store(ctx context.Context, at wire.Location) (Store, error)
	// Relocate gives a file, or everything below the name of a folder, another place in an object store: another name, the
	// trash, or back from there. That can take hours. After it has ended at any point, it can be called again with the same
	// ID, and finds out by looking how far it has come. Calls for one ID come one after the other. It never replaces an
	// object, and one goes from its old place only if its twin was just seen at the new one. nil means that everything
	// has got there, or in PhaseUndo that our copies are gone, except for what Relocating.Warn has named. The errors:
	//
	//   - path_not_found, only if nothing has Begun: there is nothing at the old place, or for the way back with
	//     WayVersions, the bucket has deleted all of it for good.
	//   - ErrExists: something has the new name. Nothing was copied.
	//   - A Refused error: nothing has happened, or nothing of that is left, and the error says why. If something has Begun,
	//     what is written down has to say the same, or the queue does not believe it: no part of a copy, and for a deletion
	//     with WayVersions neither a version nor a marker, except for the marker of a folder.
	//   - ErrAtWork: a deletion without an answer can still arrive, as for Move. That lasts for two minutes after the server
	//     has answered again. The first call of an engine for an ID that has Begun starts with it, but not in PhaseCopy. On
	//     the way back with WayVersions it can also come at the end, if a deletion was given up that can still arrive.
	//   - The errors of Relocating, as they are.
	//   - changed, in PhaseRemove: something is at the old place, but nothing at the new one any more. Or on the way back from
	//     the trash, somebody has added or changed something there meanwhile. So the entry has to stay.
	//   - Every other error: a part can be done. In PhaseCopy all originals are where they were, and a call
	//     with PhaseUndo takes the copies away. In PhaseRemove, everything is at the new place, and some of it at the old one
	//     too. remote_denied there and in PhaseUndo: only what the service refuses is left, and the text names it.
	//
	// If ctx ends, the engine ends, and Relocate waits for nothing. See Relocating.Stop for everything else.
	Relocate(ctx context.Context, r Relocation, on Relocating) error
}

// Places says how the places of different connections belong together. The queue has it beside Files, and internal/engine implements both.
// Depends, Covers and Meet ask nobody, so they can be called in a transaction and with a lock. As long as the store of the connections is
// not open, or if a connection is gone, they know only the place itself.
type Places interface {
	// Depends returns the connections that a step at a place needs: those on the way, beginning with the one of the place, and at the end
	// the one whose server has it. A server that is only on the way to that one is not among them.
	Depends(at wire.Location) []string
	// Covers returns where something is at the servers, together with all that is in it. That can be too much, and never too little: two places
	// if its name can be written in two ways, one for each part of a combine or a union, and the folder around a file that is stored in
	// parts. If only one form of a name leads somewhere, that is it. kind can be empty. They are only for comparing: no call of Files gets one.
	// Whoever compares them has to ignore the case of names, because nobody has asked the server.
	Covers(at wire.Location, kind wire.EntryKind) []wire.Location
	// SeenAt returns all places at which people or programs can see something, through whichever connection: first the one that it gets, and then
	// the others, in no order. In an encrypted folder that has the name which its connection shows, and at its server the one that the server has. If
	// the thing is around the folder on which a connection is built, all of that connection is one of them. Like Covers, it asks nobody, and can
	// return too much. It leaves out only a file that is stored in parts, which nobody can write to there.
	SeenAt(at wire.Location, kind wire.EntryKind) []wire.Location
	// Meet gets a thing and the folder where it shall go, and returns the same two in the first connection from which on both ways are the
	// same, if one rename can bring it there: then they have the same server and the same keys, and there was no key before. Files takes these
	// places like all others. It is false for the root of a connection and for a part of a combine.
	Meet(thing, folder wire.Location) (one, other wire.Location, ok bool)
	// BuiltOn returns the ids of the connections whose folder is one of these places or in one, also through others in between. It reads the
	// store, which can take seconds, so nobody may call it in a transaction or with a lock. If the store cannot be read, nobody knows, and
	// that is the error. If there is no store yet, there are none.
	BuiltOn(places ...wire.Location) ([]string, error)
	// Paths returns for each of some things the other paths of those that are on this computer: in the built-in connection, with the links on
	// the way and without. A thing can be a link itself, and goes as one, so that one is not followed. It asks the disks, and waits for some
	// seconds if one does not answer, so nobody may call it in a transaction. They are only for comparing, like those of Covers.
	Paths(things ...wire.Location) map[wire.Location][]wire.Location
	// Exposes returns bad_request if something at a place would be in an encrypted folder as it is, so that everybody can read it who can read
	// that folder. Only those folders count that were made encrypted ones after a time. Like BuiltOn, it reads the store. As long as nobody can
	// do that, nobody notices it.
	Exposes(at wire.Location, kind wire.EntryKind, since time.Time) error
	// Holds returns the encrypted folders that are in another one at its server, in the way of Exposes. It does not matter whether something
	// is there: in a bucket, and after a deletion, an encrypted folder can be only a name.
	Holds(folder wire.Location, since time.Time) (connections []string, err error)
	// Label returns the name of a connection for a text, or its id if nobody knows it. It asks nobody.
	Label(connection string) string
}

// OnePlace takes each connection for a server of its own. It is for tests, and for whoever has no connection that is built on another one.
type OnePlace struct{}

// Depends implements Places.
func (OnePlace) Depends(at wire.Location) []string { return []string{at.Connection} }

// Covers implements Places.
func (OnePlace) Covers(at wire.Location, _ wire.EntryKind) []wire.Location {
	return []wire.Location{at}
}

// SeenAt implements Places.
func (OnePlace) SeenAt(at wire.Location, _ wire.EntryKind) []wire.Location {
	return []wire.Location{at}
}

// Meet implements Places.
func (OnePlace) Meet(thing, folder wire.Location) (one, other wire.Location, ok bool) {
	return thing, folder, thing.Connection == folder.Connection && thing.Path != ""
}

// BuiltOn implements Places.
func (OnePlace) BuiltOn(...wire.Location) ([]string, error) { return nil, nil }

// Paths implements Places.
func (OnePlace) Paths(...wire.Location) map[wire.Location][]wire.Location { return nil }

// Exposes implements Places.
func (OnePlace) Exposes(wire.Location, wire.EntryKind, time.Time) error { return nil }

// Holds implements Places.
func (OnePlace) Holds(wire.Location, time.Time) ([]string, error) { return nil, nil }

// Label implements Places.
func (OnePlace) Label(connection string) string { return connection }

// Erase says what to delete for good.
type Erase struct {
	// Folder is the one in the trash that belongs to one operation, and Operation the name of that,
	// as TrashFolder has got it. The two have to fit together.
	Folder    wire.Location
	Operation string
	Things    []Erased
	// Whole says that the list of the trash has nothing else in the folder. Some servers can delete
	// a folder only together with everything beside it. But something can be there that no list has: the
	// user has taken it off, or another program has put it there. So whoever deletes the whole folder
	// has to list it before, and if anything is there that is not one of the things, all of them stay, with
	// cannot_erase.
	Whole bool
	// Ask only finds out how the last call has ended, and deletes nothing but empty folders that this one
	// has made for its work. The error is ErrAtWork as long as the server can still be at it, and nil
	// afterwards. Any other error, except for a lost connection or a refused login, says that no request is
	// known to be at work.
	// Ended is called for each thing that is gone, and not for those that are still there, unless it is certain
	// that nothing of one is gone: then the error is a Whole. Without things, it is only about the server.
	Ask bool
}

// Erased is one thing in the trash as the list has it.
type Erased struct {
	ID    string // of its entry, unique for ever
	Name  string
	Kind  wire.EntryKind // "" if nobody knows
	Size  *int64         // of a file, if somebody knows
	MTime *time.Time     // the same
	// Holds are the folders inside of it in which other entries of the trash are, as paths from it, such as
	// "a/.filebridge-trash/<operation>". These entries go with it, except for what is behind a link, see
	// Erasing.
	Holds []string
	// CanBeHidden says that a call has ended with cannot_erase for it, or for something in it or around it, because nobody may see
	// what the server keeps of it. So if nothing is there to see, that does not prove yet that it is gone.
	CanBeHidden bool
	// Hidden is only set for WayVersions. Then nothing is in the folder of the operation: what is right below these markers
	// goes, down to the next marker, and then the markers. Ended can say partly for a file too, if its own version is gone.
	Hidden *Hidden
}

// Hidden is what markers hide in a bucket that keeps versions.
type Hidden struct {
	Path  string
	Known func(part int) ([]Object, error) // see Relocating
}

// Erasing gets the news of an Erase, one call at a time.
type Erasing struct {
	// Gone is called now and then with the number of files and folders that are gone since the call
	// has begun. That is also the sign that the server still answers.
	Gone func(things int64)
	// Ended is called once for a thing. err is nil only if, after the last request, a look has found
	// nothing at its place, and a look after that has found the folder still there: without its disk,
	// everything seems to be gone. Otherwise err says why the thing is there. partly says that a part of
	// it can be gone.
	//
	// If the call WasInterrupted, Ended is also called with that error for each thing that this call has
	// certainly not touched, and will not touch any more. What an earlier one has begun with is another matter.
	// And if the server has only hidden a thing, or a part of it, that gets cannot_erase and partly then too,
	// because no later call could find it out.
	Ended func(name string, partly bool, err error)
	// Link is called for each symbolic link on the way to one of the Holds of a thing, before anything of
	// the thing is deleted or gets another name. path is that of the link from the thing, and "" if the
	// thing itself is one. The link goes, but what is behind it is in the trash of the folder that it leads
	// to, and stays, and so do the entries of that. After an error nothing is done with the thing, and Erase
	// ends with that error.
	Link func(name, path string) error
}

// WasInterrupted reports whether the error of an Erase says nothing about its things: ctx has ended, nobody can
// reach the server or sign in there, a password is wrong, the store of the connections is not open, or an earlier
// call is still at work.
func WasInterrupted(ctx context.Context, err error) bool {
	return ctx.Err() != nil || saysNothing(err) || errors.Is(err, ErrAtWork)
}

// Whole is an error with which Ended says that nothing of a thing is gone for certain, also by no earlier call, and that it can be put back. Without it, a thing
// with which an earlier call has begun never can.
type Whole struct{ Err error }

func (w Whole) Error() string { return w.Err.Error() }
func (w Whole) Unwrap() error { return w.Err }

// Move is one thing that gets another place in its connection.
type Move struct {
	// Item is unique for ever, like that of an Upload. The next call for the same one waits until
	// the last one has really ended, also if nobody has waited for that any more.
	Item       string
	Connection string
	From, To   string
	Kind       wire.EntryKind // as Look has said
	// Again says that a call for this item has begun before and that nobody knows how it has ended.
	// Move looks at both places before it sends anything.
	Again bool
	// Ask, with Again, only finds out how it has ended. If the thing is still at its old place, the
	// error is ErrNotMoved.
	Ask bool
}

// The answers of Move, see there.
var (
	ErrCannotMove = errors.New("the server cannot give it that place")
	ErrNotMoved   = errors.New("it is still at its old place")
	ErrPartly     = errors.New("the server has moved only a part of it")
	ErrNotShown   = errors.New("the server shows it neither at its old place nor at its new one")
	ErrAtWork     = errors.New("the server has not answered the last request yet")
)

// Refused marks an error of Move after which nothing has happened for certain. If it is lasting, the
// next try gets the same answer, unless the user does something about it. If it is unsent, the server
// was not even asked for the change, and what went wrong before that can be bad luck.
type Refused struct {
	Err     error
	Lasting bool
	Unsent  bool
}

func (r *Refused) Error() string { return r.Err.Error() }
func (r *Refused) Unwrap() error { return r.Err }

// AfterAChange is the cause of an error that comes again until somebody changes something, such as the rights of the
// account, and not after that. So another try is offered, whatever the code says.
type AfterAChange struct{ Err error }

func (a AfterAChange) Error() string { return a.Err.Error() }
func (a AfterAChange) Unwrap() error { return a.Err }

// The names of the folders in which deleted things are, beside their old places, see internal/names.
const (
	TrashName        = names.Trash
	VisibleTrashName = names.VisibleTrash
)

// IsTrash reports whether a folder has the name of a trash.
func IsTrash(name string) bool { return names.IsTrash(name) }

// ErrExists means that the final name is taken by something else.
var ErrExists = errors.New("the name exists already")

// ConnectionError says which connection an error is about: one that Depends has for one of the places. Without it, the queue has to ask
// both connections of an upload, and that would send a wrong password once more.
type ConnectionError struct {
	Connection string
	Err        error
}

func (e *ConnectionError) Error() string { return e.Err.Error() }
func (e *ConnectionError) Unwrap() error { return e.Err }

// ErrDamaged means that the file has to be copied again, because a verified copy was damaged or
// deleted before it got its final name.
var ErrDamaged = errors.New("the copy was damaged after it was verified")

// Unproven is the cause of an error of Commit or Replace if the copy can have its final name, but nobody could look at it or read it
// there.
type Unproven struct{ Err error }

func (u Unproven) Error() string { return u.Err.Error() }
func (u Unproven) Unwrap() error { return u.Err }

// Unreadable is the cause of an error of SHA256 for a file in an encrypted folder that does not open, although the password is right. So it
// certainly does not have the content that somebody looks for.
type Unreadable struct{ Err error }

func (u Unreadable) Error() string { return u.Err.Error() }
func (u Unreadable) Unwrap() error { return u.Err }

// Upload is one attempt to copy one file.
type Upload struct {
	// Item is unique for ever, and new for every attempt. The temporary name is fb-<Item>.partial,
	// with a dot in front if the final name has one.
	Item   string
	Source wire.Location
	Target wire.Location
	// Seen is what the listing said about the source. If the source looks different when
	// the copy starts or ends, the upload fails and nothing is committed.
	Seen wire.Entry
	// Replaces says that a file may have the final name. Upload leaves it alone and does not mind. A
	// folder or a link there is still ErrExists, except for a link that the server shows as a file, as WebDAV servers and
	// Samba with "wide links" or before 4.20 do: there the link itself is replaced. If the target gets files directly under
	// their final names, or cannot rename them, or if an SMB server does not say which file it would rename, the error is
	// ErrCannotMove, and nothing was sent. Only Upload needs it: Replace is always about such a file.
	Replaces bool
	// Mode is who may use the file, as far as a program in a volume has said that, or nil. Whom it shuts out never gets to read
	// anything of it, also not under its temporary name. If that cannot be, nothing is sent, and the error is remote_denied. It
	// means nothing where the target knows no permissions, or says yes to a change and does nothing. The queue has it from the change, so every call needs it anew.
	Mode *changes.Mode
	// Half is what an earlier Upload with this Item has left, as its Progress has said it. If it is nil, nobody keeps that: the call says nothing about
	// it and leaves nothing. If it is empty, there is nothing yet. With GoesOn, the call goes on there, or returns BeginsAnew. Discard needs it too.
	Half *Half
	// Renames is only for Replace: no copy gets the name, but Source itself, a file of the same connection. A program in a volume wants that. Nobody has
	// read it, so Seen proves it, and not the Receipt. It keeps its permissions, and it is never deleted, unless the server has
	// left it at both names, with the same content. ErrDamaged says then that something else or nothing is at its old place, and the old file has its
	// name. With Kept.Old, changed says that it is not at its old place any more. Again is that of a Move.
	Renames, Again bool
	// Turn is only set by the layer for encrypted folders, right before a call. Then Source and Target are the places at the servers, and all
	// sizes and Receipt.SHA256 are those of what is stored there.
	Turn *Turn
}

// Turn changes the bytes on their way from a source to a target. The backend of the target must not hear anything about the file that it
// does not get itself: no hash, no type and no range of it.
type Turn struct {
	// Open turns what the source has stored into the plain content. nil: it is stored as it is.
	Open func(stored io.Reader) (io.Reader, error)
	// Within is Open from a position of the plain content on: it says where to begin to read what is stored, and opens that. begin are the first OpenHead
	// bytes of the file. An error means that it does not begin like an encrypted one.
	Within   func(begin []byte, from int64) (start int64, open func(stored io.Reader) (io.Reader, error), err error)
	OpenHead int64
	// NewSeal returns a function that seals for the target, always with the same random number. So everything that is read for one attempt
	// goes through one, also if a backend opens the source twice, and each attempt gets a new one. nil: the target gets the plain content.
	//
	// begin is nil for a new number. Otherwise it is the beginning of a file that the target has, of Head bytes, and the number is that of
	// this file. Then what comes out may only be compared with it, and never be sent, unless all of it is what was sent with this number
	// before, see Half.Reach. The error is ErrExists if the file does not begin like an encrypted one.
	NewSeal func(begin []byte) (func(plain io.Reader) io.Reader, error)
	Head    int64
	// Size returns the size at the target of a file that has this size at the source, both as they are stored. The error is remote_error
	// for a size that no encrypted file has: the source is damaged.
	Size func(stored int64) (int64, error)
}

// Old is the file whose name an upload gets.
type Old struct {
	// Place is where it goes: a name in a folder that TrashFolder has made, which nothing else has
	// ever had.
	Place string
	// Seen has the size and the time of the only file that may be replaced, but no size if nobody knows it, as that of a damaged file in
	// an encrypted folder. If it is nil, that is any file that has the name.
	Seen *wire.Entry
	// Ask only finishes what has begun.
	Ask bool
	// InEntry is only set by the steps of a vault of Cryptomator: a file with a long name has a folder of its own there, and Place is in one.
	InEntry bool
}

// Kept says what has become of a file whose name an upload got.
type Kept struct {
	Old *wire.Entry // at its place in the trash; nil if nothing is there, or see Unseen
	// Unseen says that the old file has gone to its place and that the server shows nothing there: it is a link that leads
	// nowhere from there, or the server hides it. Old is nil then. The row of the trash has to stay.
	Unseen bool
	// Warning is a sentence for the user, or "": the new file could not get the permissions of the old
	// one, for example.
	Warning string
}

// Progress is how far an upload has come. The first ItemCopying says the source has answered, even when the target already
// has the file. ItemVerifying reports only on the target. The upload still checks the source again at the end.
type Progress struct {
	State wire.ItemState // ItemCopying or ItemVerifying
	Bytes int64          // of the file, while copying
	// Read is how much of the file was read, if that is more: some services get a large part of it at once. It says that the copy is alive.
	Read int64
	// From is how much of Bytes nobody had to send, because an earlier try has. It can grow while the call looks for that.
	From int64
	// Half is not nil if the target has more for certain now, and empty if nothing there is of any use. The call waits until that is written down.
	// If it cannot be written, the context of the call ends before that.
	Half *Half
}

// Receipt proves an upload.
type Receipt struct {
	Verified  string `json:"verified"` // as in wire.TransferItem
	Committed bool   `json:"committed"`
	Size      int64  `json:"size"` // as the user sees it
	// SHA256 is the hash of what the server has stored. Commit needs it after an interruption, to tell
	// whether the file with the final name is the one that was uploaded.
	SHA256 string `json:"sha256"`
	// Plain is the hash of the content before it was encrypted, for an Upload with Turn.NewSeal, and otherwise empty.
	Plain string `json:"plain,omitempty"`
	// MTime is the time that the server has shown for the copy under its temporary name, as in packTime. Only the queue sets it, for
	// what a program has written in a volume.
	MTime string `json:"mtime,omitempty"`
	// Shown is what the target shows of the copy, as the user sees it, with the time and the stamp that its lists will have as far as anybody
	// knows. It is nil if nobody has looked. Only a part of a run needs it.
	Shown *compare.Saved `json:"shown,omitempty"`
}

// Content returns the hash that Files.SHA256 has for the file.
func (r Receipt) Content() string { return cmp.Or(r.Plain, r.SHA256) }

// Names are the rules for names at a target.
type Names struct {
	// Longest is how many bytes a name can have, or 0 for longestName. Only an encrypted folder says that, because names are longer there
	// than what the user sees.
	Longest    int
	IgnoreCase bool
	// CaseUnknown is true if IgnoreCase is only a guess, because nobody can ask the server, as over FTP.
	// Then two names that differ only in case can be one file or two.
	CaseUnknown bool
	// VirtualFolders is true for object stores, where MakeFolder may do nothing.
	VirtualFolders bool
	// HidesLinks is true if the server may not show a symbolic link that leads nowhere, and says that
	// there is nothing.
	HidesLinks bool
	// ListsLinks is true if a list shows a symbolic link as one, and not as what it leads to.
	ListsLinks bool
	// Slash is how names at the target write the character ／, or "" if a name stays as it is.
	// In a path, a ／ alone can also stand for a slash in a name, which only some services
	// allow, and with a quote sign, as ‛／, it is always the character itself. One backend
	// writes "AC／DC" in the first way and the next one in the second, and without this the
	// copy would get another name, with a quote sign in it.
	Slash string
	// ShortNames is true on a disk of Windows, where something can also be found under a short name that no list shows, such as LONGNA~1.
	// Look and MakeFolder say bad_request for one.
	ShortNames bool
}
