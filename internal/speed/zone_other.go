//go:build !windows

package speed

import (
	"os"
	"time"
)

// localTime is the time in the zone that this computer has at the moment. Go reads that only once, and then an engine that runs for weeks would go by
// the clock of the place where it has started.
func localTime() time.Time { return inZoneOf("/etc/localtime", time.Now()) }

func inZoneOf(file string, now time.Time) time.Time {
	if _, isSet := os.LookupEnv("TZ"); isSet { // somebody has chosen a zone for this program
		return now
	}
	rules, err := os.ReadFile(file)
	if err != nil {
		return now
	}
	zone, err := time.LoadLocationFromTZData("Local", rules)
	if err != nil {
		return now
	}
	return now.In(zone)
}
