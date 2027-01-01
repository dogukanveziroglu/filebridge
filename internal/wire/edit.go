package wire

import "time"

// EditOrigin comes before the id of an edit in Transfer.Origin. Such a transfer fetches its copy, and no list shows it.
const EditOrigin = "edit:"

// EditsID stands in Change.Volume and VolumeWork.ID for all that was saved in files which are open in a program without a mounted folder.
const EditsID = "edits"

// NewEdit is the body of POST /v1/edits.
type NewEdit struct {
	Connection string `json:"connection"`
	Path       string `json:"path"`
	ReadOnly   bool   `json:"read_only,omitempty"` // the copy is only to read, and no save goes to the server
	// Start opens the copy in the usual program of this computer as soon as it is here.
	Start bool `json:"start,omitempty"`
}

// Edit is one file of a server that is open in a program: its copy on this computer, and what has become of each save. See docs/design/browser.md,
// section 3.
type Edit struct {
	ID         string        `json:"id"` // "" for a file of this computer, which is opened where it is
	Connection string        `json:"connection"`
	Path       string        `json:"path"`
	File       string        `json:"file"` // the copy, as a path of this computer. "" until it is here
	ReadOnly   bool          `json:"read_only"`
	State      EditState     `json:"state"`
	Bytes      ByteCounts    `json:"bytes"`    // of fetching
	SavedAt    *time.Time    `json:"saved_at"` // the last save that was seen
	SentAt     *time.Time    `json:"sent_at"`  // the last one that is at the server
	Question   EditQuestion  `json:"question"`
	Choices    []EditChoice  `json:"choices"` // the answers that the question can have
	Mine       *Entry        `json:"mine"`    // the copy, for a question about two versions
	Theirs     *Entry        `json:"theirs"`  // what the server has instead. The answer "mine" sends it back as seen. null: nobody knows, or nothing is there
	Reason     *ErrorPayload `json:"reason"`  // what it waits for, why it asks, or why no program was started
	// IsEncrypted says that the server has the file only in an encrypted form, and that the copy here can be read.
	IsEncrypted bool      `json:"is_encrypted"`
	CreatedAt   time.Time `json:"created_at"`
}

// EditState is how far an edit is.
type EditState string

// The states of an edit.
const (
	EditFetching EditState = "fetching"
	EditOpen     EditState = "open"    // the server has everything that was saved
	EditSaved    EditState = "saved"   // something was saved and is sent in a moment
	EditSending  EditState = "sending" // and just now
	EditWaiting  EditState = "waiting" // Reason says for what; it goes on by itself
	EditAsks     EditState = "asks"    // see Question. Nothing is sent before the answer
)

// IsUnsent reports whether the last save is not at the server. Without a copy, nobody can have saved anything yet.
func (e Edit) IsUnsent() bool {
	switch e.State {
	case EditSaved, EditSending, EditWaiting:
		return e.File != ""
	case EditAsks:
		return e.Question != QuestionMissing && e.File != ""
	}
	return false
}

// EditQuestion is what a person has to decide.
type EditQuestion string

// The questions of an edit.
const (
	QuestionChanged  EditQuestion = "changed"   // the server has another version than the one that was opened
	QuestionGone     EditQuestion = "gone"      // the server has nothing there any more
	QuestionEmpty    EditQuestion = "empty"     // the copy is empty since the last save
	QuestionMissing  EditQuestion = "missing"   // the copy is gone
	QuestionRefused  EditQuestion = "refused"   // the server has refused the save, or the copy could not be fetched
	QuestionReadOnly EditQuestion = "read_only" // a copy that is only to read was changed
)

// EditChoice is an answer.
type EditChoice string

// The answers to a question. To keep a save only here is DELETE /v1/edits/{id}?keep=.
const (
	ChoiceMine   EditChoice = "mine"   // send the copy, over what is there now
	ChoiceTheirs EditChoice = "theirs" // open what the server has. Mine can be put back for some days
	ChoiceBoth   EditChoice = "both"   // send the copy under another name, with which the edit goes on
	ChoiceAgain  EditChoice = "again"  // fetch the file once more
	ChoiceRetry  EditChoice = "retry"  // send it once more
	ChoiceKeep   EditChoice = "keep"   // see above
	ChoiceStop   EditChoice = "stop"   // DELETE without keep
)

// EditAnswer is the body of POST /v1/edits/{id}/answer. Seen is Theirs as the person has seen it.
type EditAnswer struct {
	Question EditQuestion `json:"question"`
	Choice   EditChoice   `json:"choice"`
	Seen     *Entry       `json:"seen,omitempty"`
}

// OpenEdit is the body of POST /v1/edits/{id}/open.
type OpenEdit struct {
	Folder bool `json:"folder,omitempty"` // show the folder of the copy instead
	// Here only says that the one who asks opens the copy, as a command does on its own desktop. Without that, the copy could go while it is open.
	Here bool `json:"here,omitempty"`
}

// Edits answers GET /v1/edits.
type Edits struct {
	Edits  []Edit   `json:"edits"`  // the newest first
	Strays []string `json:"strays"` // folders with copies that no edit names, as after a lost database. Nobody deletes them
	// Left are files that programs have put beside copies that are not open any more, such as a backup. They can have what the server only has encrypted.
	// Nobody deletes them, and an edit that has ended by itself had nobody to tell of them. A copy that nobody could delete yet is one of them too.
	Left []string `json:"left"`
	// HasDesktop says that whoever asks sits in front of the desktop of this engine, which can show a folder there, see ShowLeft.
	HasDesktop bool `json:"has_desktop"`
}

// ShowLeft is the body of POST /v1/edits/show: one of Edits.Left or Edits.Strays, whose folder the file manager shows.
type ShowLeft struct {
	File string `json:"file"`
}

// EndedEdit answers DELETE /v1/edits/{id}.
type EndedEdit struct {
	File  string   `json:"file"`  // where the copy was kept, or ""
	Copy  string   `json:"copy"`  // the copy itself if nobody could delete it now, or "". It goes later, or is open again if a program has saved it
	Stays []string `json:"stays"` // other files in the folder of the copy, such as one of a "save as". Nobody deletes them
}

// RemovedEdit is the data of EventEditRemoved.
type RemovedEdit struct {
	ID string `json:"id"`
}

// The names of the events about edits. The data of EventEdit is an Edit.
const (
	EventEdit        = "edit"
	EventEditRemoved = "edit_removed"
)
