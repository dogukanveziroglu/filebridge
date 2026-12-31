package wire

import "time"

// Pause says whether everything is paused: no transfer and no run of a job goes on, and what programs have saved waits on this computer. What
// somebody looks at, and what programs read in mounted folders, does not wait. It is what GET /v1/pause returns, and the data of the event "pause".
type Pause struct {
	Paused bool `json:"paused"`
	// Since is when that has begun, and Until when it ends by itself. Both are null if nothing is paused, and Until also if somebody has to end it.
	Since *time.Time `json:"since"`
	Until *time.Time `json:"until"`
}

// NewPause is the body of POST /v1/pause. Without any of the two, somebody has to end the pause.
type NewPause struct {
	// Seconds is how long it lasts.
	Seconds int64 `json:"seconds,omitempty"`
	// Until is a time such as "08:00": it lasts until the clock of this computer shows that the next time.
	Until string `json:"until,omitempty"`
}

// UnsentRoom is how much of the room for files that programs have saved and that were not sent yet is used, in bytes. If it is full, programs cannot
// save in mounted folders any more. It is what GET /v1/changes/room returns, and the data of the event "room".
type UnsentRoom struct {
	Used int64 `json:"used"`
	Most int64 `json:"most"` // less than the engine would take if the disk has no more
	// IsLow is true from four fifths on, until less than seven tenths are used.
	IsLow bool `json:"is_low"`
}

// The server-sent events for these two.
const (
	EventPause = "pause"
	EventRoom  = "room"
)
