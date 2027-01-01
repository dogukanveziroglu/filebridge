package wire

import "time"

// What only some services can do. See docs/design/services.md.

// CanLinks is the word in Connection.Can for links with which others can open a file.
const CanLinks = "links"

// CanVaultWrite lets a client offer changes through this unlocked vault.
// The raw files on the connection below it remain protected.
const CanVaultWrite = "vault_write"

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

// The words in FileVersions.Kept.
const (
	VersionsKept    = "yes"
	VersionsNotKept = "no"
)

// FileVersions answers GET /v1/connections/{id}/versions?path=. It has what the service has kept of a file, and what filebridge itself
// has replaced.
type FileVersions struct {
	Versions []FileVersion `json:"versions"` // the one of now first, and then the newest first; at most 1,000
	Complete bool          `json:"complete"` // false: there are older ones
	Kept     string        `json:"kept"`     // whether the service keeps the old versions of this file, or "" if nobody knows
	Days     *int          `json:"days"`     // after how many the service deletes one by its rules; 0 for never, null if nobody knows
	Refused  *ErrorPayload `json:"refused"`  // why the list has only what filebridge itself has replaced, or null
}

// FileVersion is a content that a file has or had.
type FileVersion struct {
	ID      string     `json:"id"`
	Trash   string     `json:"trash"` // the id in the trash of what filebridge has replaced, and empty for what the service has
	Size    *int64     `json:"size"`
	Time    *time.Time `json:"time"`
	Current bool       `json:"current"`
	Deleted bool       `json:"deleted"` // the file was deleted then, so there is no content
}

// SaveVersion is the body of POST /v1/connections/{id}/versions/save.
type SaveVersion struct {
	Path    string `json:"path"`
	Version string `json:"version"` // see FileVersion.ID
	// Folder is one of this computer, written like Connection.DownloadTo. If it is empty, that one is meant, or else the folder for
	// downloads of this computer.
	Folder string `json:"folder,omitzero"`
	Name   string `json:"name,omitzero"` // if it is empty, the name of the file with the time of the version
}

// SavedVersion says where a version is, written like SaveVersion.Folder. A name in use gets a number.
type SavedVersion struct {
	File string `json:"file"`
}
