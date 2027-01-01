package transfer

import (
	"testing"
)

// The numbers are those of winerror.h.
func TestWindowsVerdict(t *testing.T) {
	for number, want := range map[uintptr]verdict{
		17: impossible,                // ERROR_NOT_SAME_DEVICE
		32: busy, 33: busy, 170: busy, // open in another program
		19: refused, 112: refused, 123: refused, 206: refused,
		21: unclear, 53: unclear, 55: unclear, 59: unclear, 64: unclear, 121: unclear, 1117: unclear, // the disk or its server has failed
		0: unclear, 9999: unclear,
	} {
		if got := windowsVerdict(number); got != want {
			t.Errorf("%d: got %v, want %v", number, got, want)
		}
	}
}
