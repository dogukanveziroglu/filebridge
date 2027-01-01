//go:build unix

package volume

import (
	"strings"
	"testing"
)

func TestCaseAcrossDisks(t *testing.T) {
	sensitive := func(folder string) bool {
		return strings.EqualFold(folder, "/Volumes/CaseDisk")
	}
	for _, tt := range []struct {
		a, b string
		want bool
	}{
		{"/Volumes/CaseDisk/A", "/Volumes/casedisk/a", true},
		{"/Volumes/CaseDisk/A", "/volumes/casedisk/A", false},
		{"/Volumes/CaseDisk/A", "/Volumes/CaseDisk/a", true},
		{"/Volumes/CaseDisk/A", "/Volumes/CaseDisk/A", false},
	} {
		if differentCaseOnDisk(tt.a, tt.b, sensitive) != tt.want || differentCaseOnDisk(tt.b, tt.a, sensitive) != tt.want {
			t.Errorf("differentCaseOnDisk(%q, %q) should be %v in either order", tt.a, tt.b, tt.want)
		}
	}
}
