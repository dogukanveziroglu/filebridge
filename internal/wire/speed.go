package wire

import "time"

// SpeedLimits are the limits for the speed of everything together, as the user has set them. They count bytes per second, and 0 is none.
// Up is what leaves this computer for a server, and Down what comes from one.
type SpeedLimits struct {
	Up   int64 `json:"up"`
	Down int64 `json:"down"`
	// Times are other limits for some hours. The first one that fits counts in place of the two above.
	Times []SpeedTime `json:"times"`
}

// SpeedTime are the limits for a part of a day, by the clock of this computer.
type SpeedTime struct {
	// Days are some of "mon", "tue", "wed", "thu", "fri", "sat" and "sun". None is every day.
	Days []string `json:"days"`
	// From and To are times such as "08:00", and To can be "24:00". If To is not later than From, it is on the next day, and Days say when
	// it begins.
	From string `json:"from"`
	To   string `json:"to"`
	Up   int64  `json:"up"`
	Down int64  `json:"down"`
}

// Speed is what GET /v1/speed returns, and the data of the event "speed".
type Speed struct {
	SpeedLimits
	// Off says that no limit holds although there are some, and Until when that ends. It is null if nobody has said when.
	Off   bool       `json:"off"`
	Until *time.Time `json:"until"`
	// Now are the limits at this moment, and Changes when there will be other ones, or null.
	Now     SpeedNow   `json:"now"`
	Changes *time.Time `json:"changes"`
}

// SpeedNow are the limits of one moment.
type SpeedNow struct {
	Up   int64 `json:"up"`
	Down int64 `json:"down"`
}

// SpeedOff is the body of POST /v1/speed/off. Seconds is for how long, and 0 until somebody turns the limits on again.
type SpeedOff struct {
	Seconds int64 `json:"seconds"`
}

// TransferSpeed is the body of PUT /v1/transfers/{id}/speed, for each of the two ways. 0 is none.
type TransferSpeed struct {
	Limit int64 `json:"limit"`
}

// The lowest limits. Below LeastDown, programs in volumes would wait for a part of a file until their system takes that for an error.
const (
	LeastUp   = 10_000
	LeastDown = 50_000
)

// EventSpeed is the server-sent event for other limits. Its data is a Speed.
const EventSpeed = "speed"
