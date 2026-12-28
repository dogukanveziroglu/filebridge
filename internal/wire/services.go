package wire

import "time"

// What only some services can do. See docs/design/services.md.

// CanLinks is the word in Connection.Can for links with which others can open a file.
const CanLinks = "links"

// OpensAnyone is for a link that everybody can open who has its address, without signing in.
const OpensAnyone = "anyone"

// LinksAt answers GET /v1/connections/{id}/links?path=&kind=, before somebody makes a link to something.
type LinksAt struct {
	Offer LinkOffer    `json:"offer"`
	Links []SharedLink `json:"links"` // those to exactly this that still work
	Known bool         `json:"known"` // false: the service has no list, and Links has only what filebridge has made
}

// LinkOffer is what a link to something can be.
type LinkOffer struct {
	Refused *ErrorPayload `json:"refused"` // why there can be none, or null
	Opens   []string      `json:"opens"`   // for whom it can be: OpensAnyone
	Longest int64         `json:"longest"` // how long it can work, in seconds; 0 for no limit
	MustEnd bool          `json:"must_end"`
	// KeyEnds says that the key of the connection comes to an end at a time that nobody knows, and every link with it.
	KeyEnds   bool `json:"key_ends"`
	Removable bool `json:"removable"` // it can be taken back before its end
	Pays      bool `json:"pays"`      // each download can cost the owner money
}

// NewLink is the body of POST /v1/connections/{id}/links.
type NewLink struct {
	Path  string     `json:"path"`
	Kind  EntryKind  `json:"kind"`  // empty if nobody knows
	Opens string     `json:"opens"` // has no default, so nobody shares anything by leaving it out
	Ends  *time.Time `json:"ends"`  // null for a link without an end
}

// SharedLink is a link with which others can open something.
type SharedLink struct {
	ID       string     `json:"id"`
	Address  string     `json:"address"` // empty where nobody can show it again
	Path     string     `json:"path"`
	Opens    string     `json:"opens"`
	Ends     *time.Time `json:"ends"`
	Warnings []string   `json:"warnings"`
}

// MadeLink is a row of GET /v1/links: a link that filebridge has made and that still works. Nobody asks the service for that list, and
// no address is in it.
type MadeLink struct {
	ID         string     `json:"id"` // "l_" and 12 characters, like that of a connection
	Connection string     `json:"connection"`
	Path       string     `json:"path"`
	Kind       EntryKind  `json:"kind"`
	Ends       *time.Time `json:"ends"`
	Removable  bool       `json:"removable"`
	CreatedAt  time.Time  `json:"created_at"`
}
