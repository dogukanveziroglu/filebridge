package engine

import (
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These are calls of the queue at one place, for tests that only ask whether they get through.

var (
	receipt = queue.Receipt{}
	noNews  = queue.Erasing{Gone: func(int64) {}, Ended: func(string, bool, error) {}, Link: func(string, string) error { return nil }}
)

func queueUpload(target wire.Location) queue.Upload {
	return queue.Upload{Item: "item", Source: target, Target: target, Seen: wire.Entry{Kind: wire.File, Size: new(int64(1))}}
}

func oldAt(place string) queue.Old { return queue.Old{Place: place} }

func moveOf(from, to wire.Location, again, ask bool) queue.Move {
	return queue.Move{Item: "item", Connection: from.Connection, From: from.Path, To: to.Path, Kind: wire.File, Again: again, Ask: ask}
}

func eraseIn(folder wire.Location, ask bool) queue.Erase {
	return queue.Erase{Folder: folder, Operation: "x", Things: []queue.Erased{{ID: "i", Name: "a", Kind: wire.File}}, Ask: ask}
}
