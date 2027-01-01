package wire

import "time"

// Ticket answers POST /v1/ui/tickets and GET /v1/ui/tickets/{id}. It signs a browser in to
// the web screens, once and for a few seconds. A program opens the page at
// "/#ticket=<ticket>", or shows the ticket to the user as the code that the page asks for.
// The web screens themselves cannot make one.
type Ticket struct {
	// ID is no secret. It only serves to ask whether the ticket has been used.
	ID        string    `json:"id"`
	Ticket    string    `json:"ticket,omitempty"` // only in the answer to POST
	ExpiresAt time.Time `json:"expires_at"`
	Used      bool      `json:"used"`
}

// NewTicket is the body of POST /v1/ui/tickets. It can be left out.
type NewTicket struct {
	// Desktop says on which desktop the person sits who opens the screens: the variables of the environment with which programs find it, such as
	// WAYLAND_DISPLAY. Only in front of one can the screens open files in programs. Names that are not known are left out.
	Desktop map[string]string `json:"desktop,omitempty"`
}

// NewSession is the body of POST /v1/ui/session, the only route besides hello that needs no
// token. A ticket that is wrong, too old or used is "unauthorized". Using one twice also ends
// the session it has opened, so a page takes the ticket out of its address first and sends
// it only once.
type NewSession struct {
	Ticket string `json:"ticket"`
}

// Session answers POST /v1/ui/session. The token works like the one in the runtime file, until
// the session ends. Client and ProofKey are for GET /v1/hello: before the page sends its token
// again after a break, it asks whether the program at the address still is this engine.
type Session struct {
	Client   string `json:"client"`
	Token    string `json:"token"`
	ProofKey string `json:"proof_key"`
}
