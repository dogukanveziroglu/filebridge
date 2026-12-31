package wire

import "time"

// The settings of other programs from which connections can be taken over.
const (
	ImportRclone     = "rclone"     // rclone.conf
	ImportSSH        = "ssh"        // ~/.ssh/config
	ImportFileZilla  = "filezilla"  // sitemanager.xml
	ImportCyberduck  = "cyberduck"  // the bookmarks of Cyberduck and Mountain Duck, each in a file of its own
	ImportWinSCP     = "winscp"     // WinSCP.ini
	ImportFilebridge = "filebridge" // what POST /v1/exports gives
)

// ImportSource is one entry of GET /v1/imports/sources.
type ImportSource struct {
	Source string `json:"source"`
	Path   string `json:"path"` // where it is, or where it usually would be
	Found  bool   `json:"found"`
	// Encrypted is true if it needs a password to be read, or if the passwords in it do.
	Encrypted bool `json:"encrypted"`
}

// NewImport is the body of POST /v1/imports. No route takes a path: a client that may use the API could look into every file
// with it.
type NewImport struct {
	// Source can be empty for a file that a client sends: the engine sees from which program it is.
	Source string `json:"source"`
	// Data is the content of a file in base64, for one that is somewhere else. Without it, the engine reads the file at its
	// usual place. "" is a file without anything in it, or the user would take their own settings for those of the other file.
	Data *string `json:"data,omitzero"`
	// Files take the place of Data for several bookmarks of Cyberduck.
	Files    []ImportFile `json:"files,omitzero"`
	Password string       `json:"password,omitzero"`
	// WithoutPassword goes on without the master password with which FileZilla has locked the passwords in its file. They are missing then.
	WithoutPassword bool `json:"without_password,omitzero"`
}

// ImportFile is one of several files.
type ImportFile struct {
	Name string `json:"name"` // for messages
	Data string `json:"data"` // in base64
}

// Import shows what can be taken over. Nothing is saved before the user has chosen. It lives in memory for some minutes,
// and its secrets never leave the engine.
type Import struct {
	ID        string    `json:"id"`
	Source    string    `json:"source"`
	Path      string    `json:"path"` // "" if a client has sent the content
	ExpiresAt time.Time `json:"expires_at"`
	// Agent is true if the engine can use the SSH agent of the user. Without an entry for SSH, it does not look for one.
	Agent    bool          `json:"agent"`
	Warnings []string      `json:"warnings"` // about the file as a whole
	Entries  []ImportEntry `json:"entries"`
}

// ImportState says what can be done with an entry.
type ImportState string

const (
	ImportReady   ImportState = "ready"
	ImportNeeds   ImportState = "needs"   // the fields in Needs are missing
	ImportKnown   ImportState = "known"   // SameAs has the id of a connection that leads to the same place
	ImportBlocked ImportState = "blocked" // it cannot be taken over, and Notes say why
)

// ImportEntry is one connection in the settings of another program.
type ImportEntry struct {
	Key     string                 `json:"key"` // unique in the file
	Label   string                 `json:"label"`
	Type    string                 `json:"type"` // "" if filebridge does not know it
	Root    string                 `json:"root"`
	Options map[string]OptionValue `json:"options"`
	Note    string                 `json:"note"` // what the user has written about it in the other program
	Groups  []string               `json:"groups"`
	Start   string                 `json:"start"` // the folder that is shown first, see Connection
	// DownloadTo is as in Connection. Only a file at its usual place can bring one.
	DownloadTo string      `json:"download_to"`
	State      ImportState `json:"state"`
	// Suggested is true if a client chooses the entry until the user says something else.
	Suggested bool     `json:"suggested"`
	Needs     []string `json:"needs"` // names of options
	SameAs    string   `json:"same_as"`
	// LeadsTo are the keys of the other entries that come along with this one: a server on the way, and those that have the folders on
	// which it is built. One is missing if a saved connection stands in for it. For an entry that is blocked, they are the names in the file.
	LeadsTo []string `json:"leads_to"`
	// Way stands for the servers over which it is reached and the user at each, or is "". It is the same if a saved connection leads
	// there. With it, a client that reads a file again finds out whether a password would go to another place.
	Way string `json:"way"`
	// ServerKey is the key by which SSH knows the server already.
	ServerKey *ImportKey `json:"server_key"`
	// BuildsOn are the folders on which it is built, in their order.
	BuildsOn []ImportFolder `json:"builds_on"`
	Notes    []ImportNote   `json:"notes"`
}

// ImportFolder is a folder on which an entry is built.
type ImportFolder struct {
	Entry string `json:"entry"` // the key of the entry that has it, or "" for this computer
	Path  string `json:"path"`
	Name  string `json:"name"` // under which a combine shows it
}

// ImportKey is a server key from a list of known servers.
type ImportKey struct {
	Address     string `json:"address"`
	KeyType     string `json:"key_type"`
	Fingerprint string `json:"fingerprint"`
}

// ImportNote says what was left out or is different, and why. Clients have words of their own for the codes that they know.
type ImportNote struct {
	Code    string `json:"code"`
	Field   string `json:"field"` // the option that it is about, or ""
	Message string `json:"message"`
}

// ImportChoice is the body of POST /v1/imports/{id}/connections. All of them are saved, or none.
type ImportChoice struct {
	Entries []ChosenEntry `json:"entries"`
}

// ChosenEntry is one that the user wants to have.
type ChosenEntry struct {
	Key     string            `json:"key"`
	Label   string            `json:"label,omitzero"`   // "" for the one in the preview
	Secrets map[string]string `json:"secrets,omitzero"` // what was missing, by the names of the options
	// UseAgent takes the key from the SSH agent, in place of a passphrase.
	UseAgent bool `json:"use_agent,omitzero"`
	// Trust takes over the server key of the preview.
	Trust bool `json:"trust,omitzero"`
}

// Imported is the answer to ImportChoice.
type Imported struct {
	Connections []Connection `json:"connections"`
}
