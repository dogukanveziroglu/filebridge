package wire

import (
	"errors"
	"fmt"
	"net/http"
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
	CodeOptionInvalid      Code = "option_invalid"
	CodeOptionDenied       Code = "option_denied"
	CodeSetupRequired      Code = "setup_required"
	CodeStoreLocked        Code = "store_locked"
	CodeStoreWrongKey      Code = "store_wrong_key"
	CodeStoreDamaged       Code = "store_damaged"
	CodeStoreSaveFailed    Code = "store_save_failed"
	CodeInternal           Code = "internal"
	CodeRemoteAuthFailed   Code = "remote_auth_failed"
	CodeRemoteDenied       Code = "remote_denied"
	CodeRemoteError        Code = "remote_error"
	CodeRemoteUnreachable  Code = "remote_unreachable"
	CodeEngineStopping     Code = "engine_stopping"
	CodeRemoteTimeout      Code = "remote_timeout"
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
	case CodeTrustRequired, CodeNotAFolder, CodeStoreUninitialised:
		return http.StatusConflict
	case CodeOptionInvalid, CodeOptionDenied, CodeSetupRequired:
		return http.StatusUnprocessableEntity
	case CodeStoreLocked, CodeStoreWrongKey:
		return http.StatusLocked
	case CodeRemoteAuthFailed, CodeRemoteDenied, CodeRemoteError:
		return http.StatusBadGateway
	case CodeRemoteUnreachable, CodeEngineStopping:
		return http.StatusServiceUnavailable
	case CodeRemoteTimeout:
		return http.StatusGatewayTimeout
	default:
		return http.StatusInternalServerError
	}
}

// Retryable reports whether the same request can succeed later without a change
// by the user.
func (c Code) Retryable() bool {
	switch c {
	case CodeRemoteUnreachable, CodeRemoteTimeout, CodeEngineStopping:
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
}

// Errorf builds an Error. A %w verb in format sets the cause.
func Errorf(code Code, format string, args ...any) *Error {
	err := fmt.Errorf(format, args...)
	return &Error{Code: code, Message: err.Error(), cause: errors.Unwrap(err)}
}

// WithField names the option or parameter the error is about.
func (e *Error) WithField(name string) *Error {
	e.Details = &Details{Field: name}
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

// ErrorBody is the JSON body of every error answer.
type ErrorBody struct {
	Error ErrorPayload `json:"error"`
}

// ErrorPayload is the inside of ErrorBody.
type ErrorPayload struct {
	Code      Code     `json:"code"`
	Message   string   `json:"message"`
	Retryable bool     `json:"retryable"`
	Details   *Details `json:"details,omitempty"`
}
