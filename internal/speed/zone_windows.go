package speed

import (
	"time"

	"golang.org/x/sys/windows"
)

// localTime is the time in the zone that this computer has at the moment. Go reads that only once, and then an engine that runs for weeks would go by
// the clock of the place where it has started.
func localTime() time.Time {
	now := time.Now()
	var is windows.Timezoneinformation
	half, err := windows.GetTimeZoneInformation(&is)
	if err != nil {
		return now
	}
	behind := is.Bias // in minutes
	switch half {
	case windows.TIME_ZONE_ID_STANDARD:
		behind += is.StandardBias
	case windows.TIME_ZONE_ID_DAYLIGHT:
		behind += is.DaylightBias
	}
	offset := -int(behind) * 60
	if _, known := now.Zone(); known == offset {
		return now // Go also knows when summer time ends
	}
	return now.In(time.FixedZone("Local", offset))
}
