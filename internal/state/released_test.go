package state

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

// released has the hashes of the migrations that people can have in their databases. A line is never
// changed. A new migration gets a new line.
var released = []string{
	"9408ec56d15bd651eb850d611a67fe42c00a9a616fc01103fdd3a7e17d250aec",
	"381450cc361c65141660c20294ad42d9e6072dafa0190167edfee2d479b576be",
	"6f779ae301c1a4e7ac6b8225e69a2a72d785237c547dfe53e37393c696231c6b",
}

// At every start, the text of the tables is compared with that of a new database, and SQLite keeps the
// comments in it. So if only a comment of an old migration is changed, the database of everybody counts
// as damaged, and the lists of transfers and of the trash begin anew.
func TestReleasedMigrationsStay(t *testing.T) {
	if len(released) != len(migrations) {
		t.Fatalf("%d migrations have a hash here, and there are %d", len(released), len(migrations))
	}
	for i, migration := range migrations {
		sum := sha256.Sum256([]byte(migration))
		if got := hex.EncodeToString(sum[:]); got != released[i] {
			t.Errorf("migration %d has the hash %s. If it is in the branch main already, it must stay as it is, also its comments: write a new one", i+1, got)
		}
	}
}
