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
	"a760734bf39bb46c40b19a7177368a6298093cde11f1bd77df33391f95c12914",
	"7263e7cb6aba54e204c9efa9a620ba713ab592f794ebb041a950b1cf24c39715",
	"b768f4504db21a1465b0082a7e7f4de4c5a5ffd43e493edd1b221c1e8f149abb",
	"89d4622e2d46c977d342f3c1a7c76b1adf7e881f585e3a9c51e779cf11c4368b",
	"28157c6ab1a7b10b5d57d749acdd01a82c18e646956e66f7af088effd09b918a",
	"14d4bd49a47742755b5459d518b67a81c954b29a590dc792f8449d89ddb4a4bf",
	"d08b972574a0dd68d47d08ecb72a14f78fb5f403c8eb53355c8f06e2ec3a819a",
	"668abdb6fc5158d8503e37cf32c961f50bed30368aec7fc87a780079ea4bef20",
	"4ccf4f693b0fc169ac064b0c20e42f77351f70fc694060cda99cc476b962c186",
	"f2a80d75ae02e36af0745d42d24fdac9ceb0a5b4cbe41d59db85aa8f1c09906f",
	"9c7ce5c0bf04253aaddb227c756dcd9c17053a1b6cd37ac09de08c9657252c59",
	"9f48ab87101aff70910964839036f49037b15af2e43bba7cf1052de1a2caaad0",
	"f5895a03108070a1344644e46b736e55b75c1ea457e7abd239f76d4305d01d4f",
	"508c64ca82ccecdbe2fe61310bf5c912b5e08e8619d41b2b6e344f47029f90c7",
	"3be4eb77e601da34bf4627a519f9a0a1ec5f00e6521a03e49c0b309599f297a6",
	"c477953f106300faf8a743da4a0c88c7b5022185d2608187ea088af7490dbe68",
	"86ad0b877a8b6f00b528e83ad540e555a96e375516580495a25852f0cd261e49",
	"29fdf8d6f2a9e6cad5eeaa26f9448c1d7f63983f2b34c6a76e5ab8d488606d9b",
	"ee60bbadb3e33b500645781a28550e0a93039825392f6b1a2633cb0967c104dc",
	"bea8d6010e0615d500c465fa33f68cc15f769667e53375e14e0d1f318715731b",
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
