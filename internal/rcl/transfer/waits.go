package transfer

import "time"

// How long a request without an answer can still happen after the server has answered something else, see late. No server
// says how long that really takes. internal/acceptance builds the program with shorter times, because its servers are on
// this computer.
const (
	// onItsWayFor is longer than the longest pause between two tries of this computer to send the request.
	onItsWayFor = 2 * time.Minute
	// arrivedFor is for a request that the server certainly has.
	arrivedFor = 30 * time.Second
)
