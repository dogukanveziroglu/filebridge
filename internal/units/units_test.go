package units

import (
	"math"
	"testing"
)

// The same sizes are in ui/src/lib/format.test.ts, so that the commands and the screens never show two numbers for one file.
func TestSize(t *testing.T) {
	for size, want := range map[int64]string{
		0: "0 B", 999: "999 B", 1000: "1.00 kB", 1024: "1.02 kB", 9994: "9.99 kB", 9995: "10.0 kB", 99_949: "99.9 kB", 99_950: "100 kB",
		999_499: "999 kB", 999_500: "1.00 MB", 81_300_000: "81.3 MB", 1536 << 20: "1.61 GB", 10_000_000_000: "10.0 GB", math.MaxInt64: "9.22 EB",
	} {
		if got := Size(size); got != want {
			t.Errorf("%d: got %q, want %q", size, got, want)
		}
	}
}
