package wire

import "time"

// DraftState says what a draft waits for.
type DraftState string

const (
	DraftWorking  DraftState = "working"  // the provider is asked; look again in a second
	DraftQuestion DraftState = "question" // Question is set
	DraftSignIn   DraftState = "sign_in"  // SignIn is set; the engine waits for the browser
	DraftFailed   DraftState = "failed"   // Error is set, and nothing was saved
	DraftDone     DraftState = "done"     // Connection has the id
)

// NewDraft is the body of POST /v1/drafts. It is a connection that is about to be made, as in NewConnection, or has the id
// of a connection that signs in again.
type NewDraft struct {
	Label string `json:"label,omitzero"`
	Type  string `json:"type,omitzero"`
	Root  string `json:"root,omitzero"`
	Start string `json:"start,omitzero"`
	// Options of a connection that signs in again are only those that are new, as in ConnectionChange. They are saved together with the
	// sign-in.
	Options    map[string]string `json:"options,omitzero"`
	Connection string            `json:"connection,omitzero"`
	// Where, SameFiles and MakePublic are as in ConnectionChange. The first two are only for a connection that signs in again.
	Where      string `json:"where,omitzero"`
	SameFiles  bool   `json:"same_files,omitzero"`
	MakePublic bool   `json:"make_public,omitzero"`
}

// Draft is a connection on its way: many providers need a sign-in in the browser or ask questions, one after the other.
// Nothing is saved before it is done. A draft lives in memory only, and ends some time after the last answer.
type Draft struct {
	ID    string     `json:"id"`
	State DraftState `json:"state"`
	// Step goes up with every question and every sign-in. An answer names the step that it is for.
	Step  int    `json:"step"`
	Type  string `json:"type"`
	Label string `json:"label"`
	// Connection is the one that signs in again, or the new one when the draft is done.
	Connection *string   `json:"connection"`
	Question   *Question `json:"question"`
	SignIn     *SignIn   `json:"sign_in"`
	// Note is what the provider has said about the last answer, or "".
	Note  string        `json:"note"`
	Error *ErrorPayload `json:"error"`
	// ExpiresAt is when the draft fails if nobody answers.
	ExpiresAt time.Time `json:"expires_at"`
}

// QuestionKind says how a client asks.
type QuestionKind string

const (
	QuestionText   QuestionKind = "text"
	QuestionChoice QuestionKind = "choice"
	QuestionYesNo  QuestionKind = "yes_no" // the answer is "true" or "false"
)

// Question is one question of a provider.
type Question struct {
	// Name is how rclone calls it. Clients have words of their own for those that they know, and show Title and Help for
	// all others.
	Name     string       `json:"name"`
	Kind     QuestionKind `json:"kind"`
	Title    string       `json:"title"`
	Help     string       `json:"help"`
	Default  string       `json:"default"`
	Required bool         `json:"required"`
	Secret   bool         `json:"secret"` // the client hides what is typed
	// OnlyChoices is true if no other answer than one of Choices is taken.
	OnlyChoices bool     `json:"only_choices"`
	Choices     []Choice `json:"choices"`
}

// SignIn is a sign-in in the browser.
type SignIn struct {
	// URL is the page of the service. A client opens it in a way that no other user of the computer can read, because it has
	// the state of the sign-in in it.
	URL  string `json:"url"`
	Host string `json:"host"` // of URL, for people
	// ReturnsTo is how the last address begins. If the browser is on another computer, it cannot open that address, and the
	// user gives it to the client.
	ReturnsTo string `json:"returns_to"`
	// OwnServers get the sign-in, or what it gives, because the options of the connection name them. The user has to know them.
	// It is empty if everything goes to the servers of the provider.
	OwnServers []string `json:"own_servers"`
}

// DraftAnswer is the body of POST /v1/drafts/{id}/answer.
type DraftAnswer struct {
	Step   int    `json:"step"`
	Answer string `json:"answer"`
}

// DraftAddress is the body of POST /v1/drafts/{id}/address: the address at which the browser has ended.
type DraftAddress struct {
	Step    int    `json:"step"`
	Address string `json:"address"`
}

// DraftStep is the body of POST /v1/drafts/{id}/retry: the last question again, or a new address for the sign-in.
type DraftStep struct {
	Step int `json:"step"`
}
