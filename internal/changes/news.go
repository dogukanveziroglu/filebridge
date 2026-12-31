package changes

import (
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is what the core of the volumes and the queue tell each other. The one does not import the other.

// Thing is what a program wants to delete or to rename.
type Thing struct {
	At wire.Location
	// Seen is what the program knows of it at the server. It is nil if nothing is there but the change.
	Seen   *wire.Entry
	Change int64 // the number of the change at this place, or 0
	// Sent is the version of ours that the change has begun with as far as the program knows, or 0. If the change has another one by now, the
	// server has got that meanwhile.
	Sent int64
	// Over is only for a rename: the file that has the new name. It goes to the trash with its change. Seen is nil if only a change is there.
	Over *Thing
	// Leaves can be nil. The queue calls it in the transaction from which on Steps.Busy refuses everything at the place and below it, until the
	// step is over. What has begun there before goes along.
	Leaves func()
}

// Between is what a name counts as while a rename over a file is not over: for a moment, the server has nothing there.
type Between struct {
	Was *wire.Entry // nil if it is seen through another connection, and nobody knows it
	// Ended is when the rename has ended. Until everybody has been told of that, it still counts for whoever does not know it.
	Ended time.Time
}

// News is what a step of the queue has changed. The same can be told twice, and long after the next steps at the same place.
type News struct {
	Changes []int64                      // read these again; one that is not there any more was sent or is gone
	Files   []int64                      // of the spool, that nobody needs any more
	Gone    []wire.Location              // the server has nothing there any more, and nothing below
	Came    map[wire.Location]wire.Entry // the server has this there now; a folder has everything in it
	// Touched are places where a step of people has put something else, or from which it has taken something. A server says only the size and the
	// time of a file, so it can look like the one before.
	Touched []wire.Location
	IsBack  bool // of Touched: it has come out of the trash, so it is the file that was there before, and what programs have seen of it is right
	IsNew   bool // of Touched: nothing was there, so what programs have seen matters only if somebody else has taken that away
	// Stayed are places at which nothing has changed in the end, but for a moment the server had nothing there, and a list can say so.
	Stayed []wire.Location
	Timed  []Timed   // files to which a program has given another time
	When   time.Time // for Gone, Came, Touched, Stayed and Timed: after the step, and before anybody could know of it
}
