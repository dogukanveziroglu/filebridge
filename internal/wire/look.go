package wire

// NewLook is the body of POST /v1/encryption/look: a folder that is perhaps encrypted, and the password for it.
type NewLook struct {
	Connection string `json:"connection"`
	Path       string `json:"path"`
	Password   string `json:"password,omitzero"` // without it, the answer says only whether the folder is encrypted
	Password2  string `json:"password2,omitzero"`
	// Options are the settings with which the files were written. Without them, they are found out.
	Options map[string]string `json:"options,omitzero"`
}

// Look is what the engine has found. It has changed nothing.
type Look struct {
	State   LookState         `json:"state"`
	Options map[string]string `json:"options"` // with fits, the settings that are not the default
	Names   []LookName        `json:"names"`   // up to five that have opened
	Entries int64             `json:"entries"` // in the folder itself, without what does not count
	Foreign int64             `json:"foreign"` // how many of them do not open
	First   string            `json:"first"`   // the first of those, or ""
	Unsure  []string          `json:"unsure"`  // the settings that the folder does not tell
	// Ours says that a trash with something in it, or an unfinished copy, is there. So it is no place for a new encrypted folder.
	Ours bool `json:"ours"`
	// Format is that of a vault of Cryptomator: 7 or 8. It is 0 for everything else.
	Format int `json:"format,omitzero"`
	// Inside is a folder in which names open, as a path of the connection, if none in the folder itself does. So that one is the encrypted
	// one, and somebody has chosen one above it. Otherwise it is "".
	Inside string `json:"inside,omitempty"`
	// Password and Password2 are those that fit, if they are not in the form in which somebody has typed them: older versions of rclone have
	// changed that. These have to be saved. Only the engine itself needs that.
	Password  string `json:"-"`
	Password2 string `json:"-"`
}

// LookName is a name in an encrypted folder.
type LookName struct {
	Written string `json:"written"` // as it is at the server
	Shown   string `json:"shown"`
}

// LookState says what a look at a folder has found. See docs/design/lenses.md, "The look for a wrong password".
type LookState string

// The states.
const (
	LookMissing   LookState = "missing"        // there is no folder
	LookEmpty     LookState = "empty"          // there are no files in it
	LookPlain     LookState = "plain"          // there are files, and nothing looks encrypted
	LookEncrypted LookState = "encrypted"      // it is encrypted, and nobody has given a password
	LookFits      LookState = "fits"           // the password opens something there
	LookWrong     LookState = "wrong_password" // it opens nothing
	LookOther     LookState = "other_settings" // it is right, but the files were written with other settings
	LookUnknown   LookState = "unknown"        // nothing was found so far on which it could be tried
	LookVault     LookState = "vault"          // it is a vault of Cryptomator, and nobody has tried a passphrase
)
