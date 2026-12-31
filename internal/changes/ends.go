package changes

import (
	"math"
	"slices"
	"time"
)

// This file is about the times that a disk can keep.

// IsKeptAs reports whether a file can have got this time because a program has set another one: some disks have only every second second.
func IsKeptAs(set, kept time.Time) bool {
	return set.Sub(kept).Abs() < 2*time.Second || IsEnd(set, kept)
}

// IsExactly reports whether a server shows just the time that was set, as far as it can: SMB counts in steps of 100 nanoseconds, and others in seconds.
func IsExactly(set, kept time.Time) bool {
	return kept.Equal(set) || kept.Equal(set.Truncate(100*time.Nanosecond)) || kept.Equal(set.Truncate(time.Second))
}

// firsts and lasts are the ends of what disks can keep: NTFS, 32 bits with and without a sign, and ext4. Those of FAT are in the time of its place.
var firsts, lasts = []int64{-11_644_473_600, math.MinInt32, 0}, []int64{math.MaxInt32, math.MaxUint32, 15_032_385_535}

const firstOfFAT, lastOfFAT = 315_532_800, 4_354_819_198

// IsEnd reports whether a time is the first or the last one that a disk can keep, and a program has set one before or after that. Nobody who saves a file gives
// it just this time.
func IsEnd(set, kept time.Time) bool {
	is := func(end int64, within time.Duration) bool { return kept.Sub(time.Unix(end, 0)).Abs() <= within }
	near := func(end int64) bool { return is(end, 2*time.Second) }
	inAnyPlace := func(end int64) bool {
		return is(end, 14*time.Hour+2*time.Second) && kept.Unix()%(15*60) == (end%(15*60))
	}
	return set.Before(kept) && (slices.ContainsFunc(firsts, near) || inAnyPlace(firstOfFAT)) ||
		set.After(kept) && (slices.ContainsFunc(lasts, near) || inAnyPlace(lastOfFAT))
}
