package wire

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// Code is a stable error code. Clients act on the code only, never on the text.
type Code string

// The error codes. See docs/design/engine.md, section 7.
const (
	CodeBadRequest         Code = "bad_request"
	CodeUnauthorized       Code = "unauthorized"
	CodeBadOrigin          Code = "bad_origin"
	CodeBadHost            Code = "bad_host"
	CodeNotFound           Code = "not_found"
	CodePathNotFound       Code = "path_not_found"
	CodeTrustRequired      Code = "trust_required"
	CodeNotAFolder         Code = "not_a_folder"
	CodeStoreUninitialised Code = "store_uninitialised"
	CodeInUse              Code = "in_use"
	CodeExists             Code = "exists"
	CodeChanged            Code = "changed"
	CodeNotCopied          Code = "not_copied" // so the original has stayed
	CodeCannotMove         Code = "cannot_move"
	CodeCannotErase        Code = "cannot_erase"
	CodeOptionInvalid      Code = "option_invalid"
	CodeOptionDenied       Code = "option_denied"
	CodeSetupRequired      Code = "setup_required"
	CodeSecretsRequired    Code = "secrets_required" // another server would get them
	CodeStoreLocked        Code = "store_locked"
	CodeStoreWrongKey      Code = "store_wrong_key"
	CodeStoreDamaged       Code = "store_damaged"
	CodeStoreSaveFailed    Code = "store_save_failed"
	CodeInternal           Code = "internal"
	CodeRemoteAuthFailed   Code = "remote_auth_failed"
	CodeCodeRequired       Code = "code_required" // the server wants something at the sign-in that only a person has
	CodeRemoteDenied       Code = "remote_denied"
	CodeWrongPassword      Code = "wrong_password" // of an encrypted folder; no server has said it
	CodeLocked             Code = "locked"         // a vault whose passphrase somebody has to type
	CodeWrongVault         Code = "wrong_vault"    // another vault is in the place of the one for which a connection was made, or none
	CodeRemoteError        Code = "remote_error"
	CodeRemoteUnreachable  Code = "remote_unreachable"
	CodeEngineStopping     Code = "engine_stopping"
	CodeRemoteTimeout      Code = "remote_timeout"
	CodePasswordRequired   Code = "password_required" // for a file that is encrypted
	CodeFileInvalid        Code = "file_invalid"
	CodeCannotWrite        Code = "cannot_write"
	CodeMountUnavailable   Code = "mount_unavailable" // this computer cannot show servers as folders
	CodeNotSupported       Code = "not_supported"     // this service or connection can never do it
	CodeNoRoom             Code = "no_room"           // on a disk of this computer
	CodeCannotOpen         Code = "cannot_open"       // a file that is a program, or for which this computer has none
	CodeNeedsAnswer        Code = "needs_answer"      // a brake of a run, see StartRun
	CodePaused             Code = "paused"            // everything is, see Pause; it goes on by itself after that
)

// Status returns the HTTP status that belongs to the code.
func (c Code) Status() int {
	switch c {
	case CodeBadRequest:
		return http.StatusBadRequest
	case CodeUnauthorized:
		return http.StatusUnauthorized
	case CodeBadOrigin:
		return http.StatusForbidden
	case CodeBadHost:
		return http.StatusMisdirectedRequest
	case CodeNotFound, CodePathNotFound:
		return http.StatusNotFound
	case CodeTrustRequired, CodeCodeRequired, CodeNotAFolder, CodeStoreUninitialised, CodeInUse, CodeExists, CodeChanged, CodeNotCopied, CodeNeedsAnswer:
		return http.StatusConflict
	case CodeOptionInvalid, CodeOptionDenied, CodeSetupRequired, CodeSecretsRequired, CodeCannotMove, CodeCannotErase, CodePasswordRequired, CodeFileInvalid,
		CodeCannotWrite, CodeCannotOpen, CodeNotSupported, CodeWrongPassword, CodeLocked, CodeWrongVault:
		return http.StatusUnprocessableEntity
	case CodeStoreLocked, CodeStoreWrongKey:
		return http.StatusLocked
	case CodeRemoteAuthFailed, CodeRemoteDenied, CodeRemoteError:
		return http.StatusBadGateway
	case CodeRemoteUnreachable, CodeEngineStopping, CodeMountUnavailable, CodePaused:
		return http.StatusServiceUnavailable
	case CodeRemoteTimeout:
		return http.StatusGatewayTimeout
	case CodeNoRoom:
		return http.StatusInsufficientStorage
	default:
		return http.StatusInternalServerError
	}
}

// Retryable reports whether the same request can succeed later without a change
// by the user.
func (c Code) Retryable() bool {
	switch c {
	case CodeRemoteUnreachable, CodeRemoteTimeout, CodeEngineStopping, CodePaused:
		return true
	default:
		return false
	}
}

// Error is the error type of the whole engine. Packages return it, wrapped or
// not, whenever the caller can do something with the code. Its cause is never
// sent to a client.
type Error struct {
	Code    Code
	Message string
	Details *Details
	cause   error
}

// Details carries the data some codes need.
type Details struct {
	Field     string     `json:"field,omitempty"`
	Challenge *Challenge `json:"challenge,omitempty"`
	// Transfer is the id of the transfer that is in the way, for in_use.
	Transfer string `json:"transfer,omitempty"`
	// Connection is the id of the one that the error is about, if it is not the one that somebody has asked for: a server on the
	// way there, or what is below a connection that is built on another one. Connections are those that need this one, for in_use.
	Connection  string   `json:"connection,omitempty"`
	Connections []string `json:"connections,omitempty"`
	// Asked is the last question of the server that is not about the password, for code_required, and for remote_auth_failed if somebody has
	// answered it. It has the words of the server, and is missing if nobody has seen one since the engine was started.
	Asked string `json:"asked,omitempty"`
	// SignIn is the id of the connection to whose server a person has to sign in, for code_required.
	SignIn string `json:"sign_in,omitempty"`
	// Entry is the key of the one that an import cannot take over, and Line the number of the line that nobody can read.
	Entry string `json:"entry,omitempty"`
	Line  int    `json:"line,omitempty"`
	// Source is set for password_required if only the passwords in the file are locked, and not the file: an import of this source also goes
	// on with NewImport.WithoutPassword.
	Source string `json:"source,omitempty"`
	// Missing are the parts of this computer that a mount needs, for mount_unavailable: "fuse3" or "/dev/fuse", and on a Mac "/sbin/mount_nfs".
	Missing []string `json:"missing,omitempty"`
	// Programs are those that use a folder, and Volumes the ids of the volumes that are in the way, for in_use.
	Programs []Program `json:"programs,omitempty"`
	Volumes  []string  `json:"volumes,omitempty"`
	// Changes are the ids of files that were not sent yet and are in the way, for in_use.
	Changes []string `json:"changes,omitempty"`
	// Edits are the ids of files that are open in programs and are in the way, for in_use.
	Edits []string `json:"edits,omitempty"`
	// Fields are the names of the secrets that somebody has to enter again, for secrets_required.
	Fields []string `json:"fields,omitempty"`
	// Uses, Volumes and Connections say what depends on a connection that is to lead somewhere else, for in_use. SameFiles is true if
	// the change works once ConnectionChange has it too. Of one that is to be deleted, Uses only has the files that a page is still handing
	// over, as Transfers.
	Uses      *Uses `json:"uses,omitempty"`
	SameFiles bool  `json:"same_files,omitempty"`
	// MakePublic is true if an option is denied only because ConnectionChange does not have it.
	MakePublic bool `json:"make_public,omitempty"`
	// Brakes are those that nobody has answered, for needs_answer.
	Brakes []Brake `json:"brakes,omitempty"`
	// Run is the id of the run that is in the way, and Jobs are those of the jobs that have a side in a connection, for in_use.
	Run  string   `json:"run,omitempty"`
	Jobs []string `json:"jobs,omitempty"`
}

// Uses are the numbers of things that name places in a connection.
type Uses struct {
	Transfers  int `json:"transfers"`  // that have not ended or can be tried again
	Unfinished int `json:"unfinished"` // copies and moves that no transfer in the list goes on with
	InTrash    int `json:"in_trash"`
	Unsent     int `json:"unsent"`         // files that programs have saved in volumes, and that the server does not have yet
	Links      int `json:"links"`          // that still work
	Edits      int `json:"edits,omitzero"` // files that are open in programs without a mounted folder
	Jobs       int `json:"jobs,omitzero"`  // that have a side there, also comparisons that nobody has saved
}

// Errorf builds an Error. A %w verb in format sets the cause.
func Errorf(code Code, format string, args ...any) *Error {
	err := fmt.Errorf(format, args...)
	return &Error{Code: code, Message: err.Error(), cause: errors.Unwrap(err)}
}

// Cleaned returns the details with clean for what a server has said in them. It does not change d, because errors can be shared.
func (d *Details) Cleaned(clean func(text string) string) *Details {
	if d == nil || d.Asked == "" {
		return d
	}
	cleaned := *d
	cleaned.Asked = clean(d.Asked)
	return &cleaned
}

// AboutServer is the cause of an error that says nothing about the file or folder: nobody could even reach the server, or it takes no more
// connections or requests at the moment.
type AboutServer struct{ Err error }

func (e AboutServer) Error() string { return e.Err.Error() }
func (e AboutServer) Unwrap() error { return e.Err }

// Unseen is the cause of an error about one name: the server has just answered and does not show it, but it can be there all the same. An
// FTP server never says more.
type Unseen string

func (u Unseen) Error() string { return string(u) }

// WithField names the option or parameter the error is about.
func (e *Error) WithField(name string) *Error {
	e.Details = &Details{Field: name}
	return e
}

// WithMessage returns a copy with another text, for whoever knows the names in it better. Its code, its details and its cause stay.
func (e *Error) WithMessage(text string) *Error {
	with := *e
	with.Message = text
	return &with
}

// AboutField names what an error is about, if it is one of these and does not say so itself. It returns a copy, because errors can be
// shared.
func AboutField(err error, name string) error {
	if e, ok := errors.AsType[*Error](err); ok && e.Details == nil {
		with := *e
		return with.WithField(name)
	}
	return err
}

// WithEntry names the entry of an import that the error is about. A field stays. It returns a copy,
// because errors can be shared.
func (e *Error) WithEntry(key string) *Error {
	with, details := *e, Details{}
	if e.Details != nil {
		details = *e.Details
	}
	details.Entry = key
	with.Details = &details
	return &with
}

// WithLine names the line of a file that nobody can read.
func (e *Error) WithLine(number int) *Error {
	e.Details = &Details{Line: number}
	return e
}

// Error implements error.
func (e *Error) Error() string { return string(e.Code) + ": " + e.Message }

// Unwrap returns the cause.
func (e *Error) Unwrap() error { return e.cause }

// CodeOf returns the code of the first Error in the chain, or CodeInternal.
func CodeOf(err error) Code {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return CodeInternal
}

// longest is the length of the longest text about an error, in bytes. It has room for several
// long names.
const longest = 2000

// Shorten takes the middle out of a text that nobody would read to its end. A server can answer
// with anything instead of an error, such as a whole web page. The beginning often says what was
// tried, and the end why it failed. Secrets have to be removed before, because half of one would
// not be found any more.
func Shorten(text string) string {
	if len(text) <= longest {
		return text
	}
	const gap, end = " [...] ", longest / 4
	begin := longest - end - len(gap)
	// A character that is cut in two is left out.
	return strings.ToValidUTF8(text[:begin], "") + gap + strings.ToValidUTF8(text[len(text)-end:], "")
}

// ErrorBody is the JSON body of every error answer.
type ErrorBody struct {
	Error ErrorPayload `json:"error"`
}

// ErrorPayload is the inside of ErrorBody.
type ErrorPayload struct {
	Code    Code   `json:"code"`
	Message string `json:"message"`
	// Retryable is also true if another try helps as soon as the user has changed something. The message says what.
	Retryable bool     `json:"retryable"`
	Details   *Details `json:"details,omitempty"`
}

// AsError is the error that a client has got, or that somebody has kept, for whoever has to hear it now.
func (p *ErrorPayload) AsError() *Error {
	return &Error{Code: p.Code, Message: p.Message, Details: p.Details}
}
