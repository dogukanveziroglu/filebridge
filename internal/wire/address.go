package wire

// TypedAddress is the body of POST /v1/addresses: what somebody has typed, pasted or dropped. A password can be in it.
type TypedAddress struct {
	Address string `json:"address"`
	// Highest asks for the connection that begins highest on the server, and not for the one that begins closest to the place. Commands
	// want that one: the place is a folder in it and not its root, whatever other connections there are.
	Highest bool `json:"highest,omitzero"`
}

// Address says what somebody means with an address. No server was asked for it, and nothing in it is secret.
type Address struct {
	// Matches are the saved connections that have the place. If there are several, a client asks which one is meant.
	Matches []Match `json:"matches"`
	// OtherRoot are the ids of connections to the same server with the same user, if the place is in the root of none of them.
	OtherRoot []string `json:"other_root"`
	// Types are the providers that a new connection could have, the most likely first. The rest is for that connection too. Without a
	// type, the address is only the name of a saved connection, or a place on this computer.
	Types   []string          `json:"types"`
	Label   string            `json:"label"`
	Root    string            `json:"root"`
	Start   string            `json:"start"`
	Options map[string]string `json:"options"`
	// LeftOut are secrets that the address has: "password" or "access_key_id". A form asks for them.
	LeftOut []string     `json:"left_out"`
	Notes   []ImportNote `json:"notes"`
}

// Match is a place in a saved connection.
type Match struct {
	Connection string `json:"connection"`
	Path       string `json:"path"`
}
