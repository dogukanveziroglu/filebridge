//go:build !windows

package speed

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// rulesOf is what /etc/localtime has for a zone without summer time (RFC 9636): how many entries of each kind there are, and the only one.
func rulesOf(name string, hours int32) []byte {
	rules := append([]byte("TZif"), make([]byte, 16)...)
	for _, count := range []uint32{0, 0, 0, 0, 1, uint32(len(name)) + 1} {
		rules = binary.BigEndian.AppendUint32(rules, count)
	}
	rules = append(binary.BigEndian.AppendUint32(rules, uint32(hours*3600)), 0, 0)
	return append(rules, name+"\x00"...)
}

// A computer comes into another time zone while the engine runs. The hours go by the clock on the wall there.
func TestOtherTimeZone(t *testing.T) {
	was, isSet := os.LookupEnv("TZ")
	if err := os.Unsetenv("TZ"); err != nil {
		t.Fatal(err)
	}
	if isSet {
		defer os.Setenv("TZ", was)
	}
	file := filepath.Join(t.TempDir(), "localtime")
	noon := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	for _, zone := range []struct {
		name  string
		hours int32
		clock string
		want  int64
	}{
		{"JST", 9, "21:00", 2 * mega},
		{"HST", -10, "02:00", 0},
	} {
		if err := os.WriteFile(file, rulesOf(zone.name, zone.hours), 0o600); err != nil {
			t.Fatal(err)
		}
		now := inZoneOf(file, noon)
		if got := now.Format("15:04"); got != zone.clock || !now.Equal(noon) {
			t.Errorf("the clock shows %s, want %s", got, zone.clock)
		}
		if got := At(daily, now); got != (wire.SpeedNow{Up: zone.want}) {
			t.Errorf("at %s the limits are %+v", zone.clock, got)
		}
	}
	if got := inZoneOf(file+" that is not there", noon); got != noon {
		t.Errorf("without a zone it is %v", got)
	}
}
