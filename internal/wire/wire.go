// Package wire holds the JSON types and error codes of the local API.
//
// It is shared by the server, the client and the packages behind them, and it
// imports nothing from rclone. See docs/design/engine.md, section 7.
package wire

import "time"

// APIVersion is the version in the /v1 path prefix.
const APIVersion = 1

// LocalID is the id of the built-in connection to the user's own disk.
const LocalID = "local"

// Hello answers GET /v1/hello.
type Hello struct {
	Product string `json:"product"`
	API     int    `json:"api"`
	Proof   string `json:"proof"`
}

// RuntimeFile is engine.json: how a local client finds and trusts the engine.
type RuntimeFile struct {
	API           int       `json:"api"`
	URL           string    `json:"url"`
	Client        string    `json:"client"`
	Token         string    `json:"token"`
	ProofKey      string    `json:"proof_key"`
	PID           int       `json:"pid"`
	EngineVersion string    `json:"engine_version"`
	StartedAt     time.Time `json:"started_at"`
	Config        string    `json:"config"` // the folder with the connections
}

// Engine answers GET /v1/engine.
type Engine struct {
	API           int       `json:"api"`
	EngineVersion string    `json:"engine_version"`
	RcloneVersion string    `json:"rclone_version"`
	PID           int       `json:"pid"`
	StartedAt     time.Time `json:"started_at"`
	Store         string    `json:"store"`
	Warnings      []string  `json:"warnings"`
	// Volumes says whether this computer can show connections as folders.
	Volumes VolumeSupport `json:"volumes"`
}

// ProviderSummary is one row of GET /v1/providers.
type ProviderSummary struct {
	Type  string `json:"type"`
	Title string `json:"title"`
}

// Provider answers GET /v1/providers/{type}: the form for one provider.
type Provider struct {
	Type   string  `json:"type"`
	Title  string  `json:"title"`
	Fields []Field `json:"fields"`
	// BuildsOn says on how many folders of other connections one of this type is built. It is missing if the type has a server of its own.
	BuildsOn *Bases `json:"builds_on,omitempty"`
}

// Bases say on how many folders of other connections one can be built.
type Bases struct {
	Least int  `json:"least"`
	Most  int  `json:"most"`  // 0 for no limit
	Named bool `json:"named"` // each of them needs a Reference.Name
}

// Reference is a folder of another connection, on which one is built.
type Reference struct {
	Connection string `json:"connection"`
	Path       string `json:"path"`           // "" for all of it
	Name       string `json:"name,omitempty"` // the name of the folder in a combine
}

// Kind is the kind of input a form field needs.
type Kind string

// The field kinds. An option type that is not known becomes KindText.
const (
	KindText          Kind = "text"
	KindPassword      Kind = "password"
	KindBool          Kind = "bool"
	KindInt           Kind = "int"
	KindFloat         Kind = "float"
	KindSize          Kind = "size"
	KindDuration      Kind = "duration"
	KindTime          Kind = "time"
	KindTristate      Kind = "tristate"
	KindList          Kind = "list"
	KindChoice        Kind = "choice"
	KindMultiChoice   Kind = "multi_choice"
	KindEncoding      Kind = "encoding"
	KindConnectionRef Kind = "connection_ref"
)

// Field is one option of a provider. Names can repeat with different Provider
// filters, so fields are a list and never a map.
type Field struct {
	Name        string   `json:"name"`
	Kind        Kind     `json:"kind"`
	Help        string   `json:"help"`
	Default     string   `json:"default"`
	Required    bool     `json:"required"`
	Advanced    bool     `json:"advanced"`
	Class       string   `json:"class"`
	Provider    string   `json:"provider,omitempty"`
	Choices     []Choice `json:"choices,omitempty"`
	OnlyChoices bool     `json:"only_choices"`
	// Accepts are the types of connections that a KindConnectionRef takes, if it does not take all.
	Accepts []string `json:"accepts,omitempty"`
}

// Choice is a suggested or allowed value of a field.
type Choice struct {
	Value    string `json:"value"`
	Help     string `json:"help"`
	Provider string `json:"provider,omitempty"`
}

// NewConnection is the body of POST /v1/connections.
type NewConnection struct {
	Label   string            `json:"label"`
	Type    string            `json:"type"`
	Root    string            `json:"root"`
	Start   string            `json:"start,omitzero"` // the folder that is shown first, see Connection
	Options map[string]string `json:"options"`
	// MakePublic says that everybody may read what is uploaded, if the options say so.
	MakePublic bool `json:"make_public,omitzero"`
	// BuildsOn are the folders on which the connection is built. It can never have others.
	BuildsOn []Reference `json:"builds_on,omitzero"`
	// MakePassword asks for a password that nobody can guess, for crypt; not together with one in Options.
	MakePassword bool `json:"make_password,omitzero"`
	// Remember is false if the passphrase of a vault of Cryptomator shall not be saved. Then somebody has to type it after each start of the engine.
	Remember *bool `json:"remember,omitzero"`
	// NewVault explicitly creates a Cryptomator vault in a verified empty folder. Opening an existing vault never creates one.
	NewVault bool `json:"new_vault,omitzero"`
}

// Vault says how a connection is that shows a vault of Cryptomator.
type Vault struct {
	Locked     bool `json:"locked"`           // nothing can be read before somebody types the passphrase, see Unlock
	Remembered bool `json:"remembered"`       // the passphrase is saved
	Pending    bool `json:"pending,omitzero"` // creation was interrupted. Only FinishNew can continue it.
}

// Unlock is the body of POST /v1/connections/{id}/unlock. The answer is the connection.
type Unlock struct {
	Password  string `json:"password"`
	Remember  bool   `json:"remember"`            // save the passphrase, or take the saved one away
	FinishNew bool   `json:"finish_new,omitzero"` // finish a pending creation after checking the passphrase and the files already present
}

// Lock is the body of POST /v1/connections/{id}/lock. The volumes of the vault are unmounted first. in_use: a transfer or a program is at work there.
type Lock struct {
	Anyway bool `json:"anyway,omitzero"`
}

// Created answers POST /v1/connections. Only here, and in the answer to POST /v1/connections/{id}/recovery, does a password leave the
// engine.
type Created struct {
	Connection
	Recovery *Recovery `json:"recovery,omitempty"` // of an encrypted folder
}

// Recovery is what somebody needs to read the files of an encrypted folder without filebridge.
type Recovery struct {
	Password    string `json:"password"`
	Password2   string `json:"password2,omitempty"`
	Sheet       string `json:"sheet"`                  // a text file with both, and with everything else that rclone has to know
	VaultBackup []byte `json:"vault_backup,omitempty"` // ZIP with the password-protected key file and, for version 8, the configuration
}

// ConnectionChange is the body of PATCH /v1/connections/{id}. What is missing stays as it is. If two windows change the same field, the
// last one wins, but see Where.
type ConnectionChange struct {
	Label *string `json:"label,omitzero"`
	Note  *string `json:"note,omitzero"`
	// Groups are all groups of the connection. An empty list takes it out of all of them.
	Groups     *[]string `json:"groups,omitzero"`
	Start      *string   `json:"start,omitzero"`
	DownloadTo *string   `json:"download_to,omitzero"`
	Root       *string   `json:"root,omitzero"`
	// Options are only those that are new. An empty value takes one away.
	Options map[string]string `json:"options,omitzero"`
	// Where is Connection.Where as the client has shown it. A secret needs it, so that a password which was typed for one server never
	// goes to another one.
	Where string `json:"where,omitzero"`
	// SameFiles says that the same files are at the new place. Without it, nobody can lead a connection somewhere else as long as
	// something depends on it, such as a transfer.
	SameFiles bool `json:"same_files,omitzero"`
	// MakePublic is as in NewConnection.
	MakePublic bool `json:"make_public,omitzero"`
}

// NewCopy is the body of POST /v1/connections/{id}/copies: how the copy differs from the connection. Nothing depends on a copy, so
// SameFiles says nothing there.
type NewCopy struct {
	ConnectionChange
	Label string `json:"label"`
}

// ConnectionCopy is the answer to NewCopy.
type ConnectionCopy struct {
	Connection Connection   `json:"connection"`
	Notes      []ImportNote `json:"notes"` // what the copy does not have, and why
}

// Connection is a stored connection as clients see it. It never holds a secret.
type Connection struct {
	ID      string                 `json:"id"`
	Label   string                 `json:"label"`
	Type    string                 `json:"type"`
	Root    string                 `json:"root"`
	Options map[string]OptionValue `json:"options"`
	// Note is a text of up to 10,000 characters that the user has written. It can have several lines, and people write secrets into it.
	Note string `json:"note"`
	// Groups are up to 10 names of up to 50 characters. A group exists as long as a connection has it, and all of them spell it in the
	// same way.
	Groups []string `json:"groups"`
	// Start is the folder that a client shows first, as a path relative to the root. It can be gone, and the root is no less open.
	Start string `json:"start"`
	// DownloadTo is a folder of this computer into which downloads go: a slash, and its path in the built-in connection. It can be gone.
	DownloadTo string `json:"download_to"`
	// Where changes whenever the connection leads to another server or another user, see ConnectionChange. It is another one after each
	// start of the engine.
	Where   string `json:"where"`
	BuiltIn bool   `json:"built_in"`
	// Counts is true for an object store: before a client moves or deletes something there, it asks for the Size.
	Counts bool `json:"counts"`
	// Can is what else is possible there, as far as its kind and its options say so: CanLinks. What is not in it, no client offers.
	Can []string `json:"can"`
	// Address is that of the folder in Start, for somebody else or another program. It has no password. It is "" if no address can say
	// where the connection leads, for example because that is over another server.
	Address string `json:"address"`
	// Home is the folder that a client shows first, as a path relative to the root. Only the
	// built-in connection has one.
	Home      string     `json:"home,omitempty"`
	CreatedAt *time.Time `json:"created_at"`
	// BuildsOn are the folders of other connections on which this one is built. UsedBy are the ids of all connections that need this one,
	// directly or through others: they are built on it, or their servers are reached through it. Servers are the ids of the connections that
	// have its files: itself, or what is below.
	BuildsOn []Reference `json:"builds_on"`
	UsedBy   []string    `json:"used_by"`
	Servers  []string    `json:"servers"`
	// UsedAt is when somebody has opened a folder of the connection, made a transfer with it or mounted it for the last time, or null.
	// It can be a minute old, and it gets lost with the list of transfers.
	UsedAt *time.Time `json:"used_at"`
	// Contact is what its server has said to the last use. For a connection that is built on others, the contacts of its Servers say that.
	Contact Contact `json:"contact"`
	// Certificates are those of its server that this computer does not trust and the user has accepted, for this connection alone.
	Certificates []Certificate `json:"certificates"`
	// Vault is only there for a connection that shows a vault of Cryptomator.
	Vault *Vault `json:"vault,omitempty"`
	// AsksPerson is true if its SSH server has wanted something from a person at the last sign-in, such as a one-time code. Then nothing happens
	// there until somebody signs in, see ServerSignIn.
	AsksPerson bool `json:"asks_person"`
}

// EventContact comes when a server begins to answer or stops doing so, and once a minute while it goes on answering. Its data is a Contact.
const EventContact = "contact"

// Contact says how it was when the engine has used the server of a connection for the last time, whatever that was for: a list, a transfer, or
// a program in a mounted folder. All of it is null as long as nothing was asked since the engine has started, or since the connection was changed.
type Contact struct {
	Connection string `json:"connection"`
	// AnsweredAt is when the server has answered for the last time. It can be a minute old.
	AnsweredAt *time.Time `json:"answered_at"`
	// FailedAt and Failure are about the last use if that has not come through: the server is away, wants another sign-in, or its key is new.
	// They are null as soon as it answers again.
	FailedAt *time.Time    `json:"failed_at"`
	Failure  *ErrorPayload `json:"failure"`
}

// OptionValue is a stored option. For a secret only Set is filled in. For an
// address that contained a password, Value is the address without it and Set is
// true.
type OptionValue struct {
	Value string `json:"value,omitempty"`
	Set   bool   `json:"set,omitempty"`
}

// EntryKind tells files and folders apart.
type EntryKind string

// The entry kinds. The last three are there, but can neither be read nor copied. Only the local
// disk shows links and what is special.
const (
	File    EntryKind = "file"
	Folder  EntryKind = "folder"
	Link    EntryKind = "link"    // a symbolic link that is not followed
	Special EntryKind = "special" // a pipe, a socket or a device
	// Foreign is for what is in an encrypted folder and not encrypted with its password. Name is the one at the server, and no path leads to
	// it. One of our own can have the same path, so clients tell entries apart by path and kind.
	Foreign EntryKind = "foreign"
)

// Entry is one name in a listing. Size and MTime are nil when unknown.
type Entry struct {
	Name    string     `json:"name"`
	Path    string     `json:"path"`
	PathB64 string     `json:"path_b64,omitempty"`
	Kind    EntryKind  `json:"kind"`
	Size    *int64     `json:"size"`
	MTime   *time.Time `json:"mtime"`
	// Volume is the name of a volume for a drive of this computer that shows it, in the list of the drives. For all other things it is empty.
	Volume string `json:"volume,omitempty"`
	// Why says for people what is the matter with something foreign, as in "is damaged: its folder is missing". It is empty for all other things, and
	// for what is not encrypted with the password of its folder.
	Why string `json:"why,omitempty"`
	// Listed is the time that a list has of a file if its server says MTime only when it is asked for this file alone: when a store has
	// got the object, or the minute of the last change in the list of an FTP server, in the time of that server. Volumes show it, or
	// programs would see a file without a time. Only the engine itself needs that.
	Listed *time.Time `json:"-"`
	// Mode has the nine bits that say who can use a file or a folder, as on Unix. The lists of the disk of this computer and of SFTP servers
	// have it, and so has what an open says there. It is 0 if nobody has said it, and that of the owner alone if nobody may use it. Only the
	// engine itself needs that.
	Mode uint32 `json:"-"`
	// Stamp changes whenever the content of a file does, and Hash is "<type>:<hash>" of its content. Both are "" unless a list has them without
	// a further request. Only a comparison of two folders needs them, see docs/design/sync.md.
	Stamp string `json:"-"`
	Hash  string `json:"-"`
}

// Listing is one folder. Only a listing with Complete set may prove that
// something was deleted, or drive a sync.
type Listing struct {
	Entries  []Entry  `json:"entries"`
	Complete bool     `json:"complete"`
	Warnings []string `json:"warnings"`
	Next     *string  `json:"next"`
	// Lost says why something that could be shown is missing, or "". Then a program that mirrors the folder would delete too much. A
	// list that nobody can prove, or in which only links that lead nowhere are missing, has none. Only the engine itself needs that.
	Lost string `json:"-"`
	// Unseen is true if Lost is about something that no entry names, such as a file whose name no path can have. Whoever deletes the folder
	// deletes that too. It is false if only links that lead nowhere are missing. Only the engine itself needs that.
	Unseen bool `json:"-"`
	// Dead are the names of links that lead nowhere and of special files, which Entries leaves out. It is only set if
	// nothing else can be missing. Only the engine itself needs that.
	Dead []string `json:"-"`
	// FollowsLinks is true if a folder in it can be a link, and the server does not tell, see names.LeadsBack. Object stores and most
	// services have no links. Only the engine itself needs that.
	FollowsLinks bool `json:"-"`
	// NoLoops says that no folder in it leads back to one above it, whatever they have in common, because each has a number of its own that was
	// compared, as in a vault of Cryptomator. Only the engine itself needs that.
	NoLoops bool `json:"-"`
}

// Check answers POST /v1/connections/{id}/check.
type Check struct {
	Complete bool     `json:"complete"`
	Warnings []string `json:"warnings"`
	// Trash is how things are deleted there, or "" if nobody knows.
	Trash Way `json:"trash"`
	// Days is how long a bucket keeps what is deleted, with WayVersions: 0 if there is no end, and null if nobody may
	// read its rules. With WayCopy, it is after how many days its rules delete what is in the trash, and null if there is no
	// such rule or nobody knows. In the second case a warning says so.
	Days *int `json:"days"`
	// Conditions is false if the server ignores one of the conditions that keep it from replacing files. It is null as long
	// as this engine has not moved or deleted anything there, because a check changes nothing at the server.
	Conditions *bool `json:"conditions"`
	// Encryption is what a new look at an encrypted folder has found, and "" for all other connections.
	Encryption LookState `json:"encryption"`
}

// Challenge asks the user to approve an SSH server key, or a certificate that this computer does not trust.
type Challenge struct {
	ID             string    `json:"id"`
	Address        string    `json:"address"`
	KeyType        string    `json:"key_type"`
	Fingerprint    string    `json:"fingerprint"`
	OldFingerprint string    `json:"old_fingerprint,omitempty"`
	ExpiresAt      time.Time `json:"expires_at"`
	// Via are the servers on the way to this one, from the outside in. The user has approved their keys, and the engine has
	// signed in to them.
	Via []Hop `json:"via,omitempty"`
	// Certificate is there if the question is about one. Then KeyType is "", the fingerprints are those of certificates, and the words are
	// the ones of its Question.
	Certificate *Certificate `json:"certificate,omitempty"`
}

// Certificate is what a server with TLS shows to say who it is.
type Certificate struct {
	Address     string    `json:"address"`              // host:port of the server
	Fingerprint string    `json:"fingerprint"`          // SHA-256, as other programs show it
	Names       []string  `json:"names"`                // the first of the addresses for which it is
	MoreNames   int       `json:"more_names,omitempty"` // how many more there are
	SignedBy    string    `json:"signed_by"`            // as the certificate says, and anybody can write any name there
	SelfSigned  bool      `json:"self_signed"`
	ValidFrom   time.Time `json:"valid_from"`
	ValidUntil  time.Time `json:"valid_until"`
	// AcceptedAt is when the user has accepted it, for one of Connection.Certificates.
	AcceptedAt *time.Time `json:"accepted_at,omitempty"`
	// Why has sentences that say why this computer does not trust it, and Question the words in which every client asks about it.
	Why      []string             `json:"why,omitempty"`
	Question *CertificateQuestion `json:"question,omitempty"`
}

// CertificateQuestion is for people who do not know what a certificate is.
type CertificateQuestion struct {
	Title  string   `json:"title"`
	Text   []string `json:"text"`   // what has happened, before Certificate.Why and what else is in the certificate
	Advice []string `json:"advice"` // how to compare, and what a yes means
	Yes    string   `json:"yes"`
	// Word is what somebody has to type for a yes, because the server was trusted before and somebody else can answer now. Then only
	// DecisionReplace is a yes. Without it, a button is enough.
	Word string `json:"word,omitempty"`
}

// NeedsReplace reports whether only DecisionReplace answers the question: the server has shown another key or another certificate before.
func (c Challenge) NeedsReplace() bool {
	return c.OldFingerprint != "" || c.Certificate != nil && c.Certificate.Question != nil && c.Certificate.Question.Word != ""
}

// Hop is a server on the way to another one.
type Hop struct {
	Connection string `json:"connection"`
	Label      string `json:"label"`
	Address    string `json:"address"`
}

// The decisions a client can send for a challenge.
const (
	DecisionAccept  = "accept"
	DecisionReplace = "replace"
)

// TrustDecision is the body of POST /v1/trust/{challenge}.
type TrustDecision struct {
	Decision string `json:"decision"`
}
