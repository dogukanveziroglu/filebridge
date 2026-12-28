package queue

import (
	"fmt"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// MostObjects is how many objects a relocation can have, because their lists are in memory. All of them together have no more
// room than that, see room.go.
const MostObjects = 500_000

// Store is how an object store keeps what is deleted. See docs/design/objects.md for everything about them.
type Store struct {
	Way wire.Way // WayVersions or WayCopy
	// Days is after how many days the rules of the bucket delete what is in the trash, hidden or as a copy: 0 if there is no
	// such rule, and nil if nobody may read them. Another rule can also delete it earlier, for example by its tags.
	Days *int
}

// Grouped writes a number so that people can read it if it is large.
func Grouped(n int64) string {
	if n < 1000 {
		return fmt.Sprint(n)
	}
	return Grouped(n/1000) + fmt.Sprintf(",%03d", n%1000)
}
