package wire

import "time"

// SignInState says how far a sign-in to an SSH server is.
type SignInState string

// The states.
const (
	SignInWorking SignInState = "working"  // the server is asked, or checks an answer; it can wait for a yes on a phone
	SignInAsks    SignInState = "question" // Questions are set
	SignInDone    SignInState = "done"
	SignInFailed  SignInState = "failed" // Error is set
)

// ServerSignIn is a sign-in to an SSH server that wants something which only a person has, such as a one-time code. It answers POST
// /v1/connections/{id}/sign-in and the routes of /v1/sign-ins. All texts but that of the error are the words of the server.
type ServerSignIn struct {
	ID         string      `json:"id"`
	Connection string      `json:"connection"` // for which somebody has begun it
	State      SignInState `json:"state"`
	// Server is the one that is asked at the moment. It can be one on the way to that of the connection.
	Server *Hop `json:"server"`
	// Step is the number of the question. An answer names it, so it cannot get to another one.
	Step int64 `json:"step"`
	// Title and Text come before the questions, and can be empty. Said is what the server has said last without a question.
	Title     string           `json:"title"`
	Text      string           `json:"text"`
	Questions []SignInQuestion `json:"questions"`
	Said      string           `json:"said"`
	// ExpiresAt is when filebridge ends the sign-in without an answer. The server can do that earlier.
	ExpiresAt *time.Time    `json:"expires_at"`
	Error     *ErrorPayload `json:"error"`
}

// SignInQuestion is one field of a question.
type SignInQuestion struct {
	Text string `json:"text"`
	// Echo is true if others may see what somebody types.
	Echo bool `json:"echo"`
}

// SignInAnswer is the body of POST /v1/sign-ins/{id}/answer.
type SignInAnswer struct {
	Step int64 `json:"step"`
	// Answers are one for each of the questions. One can be empty, which means a yes on the phone at some servers.
	Answers []string `json:"answers"`
}
