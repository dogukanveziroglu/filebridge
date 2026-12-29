package wire

// Way is how a connection deletes things, so that they can be put back. See docs/design/objects.md.
type Way string

// The ways.
const (
	WayFolder   Way = "folder"   // the server renames them into a folder of filebridge
	WayVersions Way = "versions" // the bucket keeps versions, and hides them behind a marker
	WayCopy     Way = "copy"     // each object is copied into a folder of filebridge, and then the original goes
	WayNone     Way = "none"     // nothing can be deleted or get another name there
)

// Versions are earlier versions of files.
type Versions struct {
	Count int64 `json:"count"`
	Bytes int64 `json:"bytes"`
}

// ObjectProgress is how far a transfer is with the objects of what it works on now.
type ObjectProgress struct {
	Phase      ObjectPhase `json:"phase"`
	Total      int64       `json:"total"` // while counting, those that were found so far
	Done       int64       `json:"done"`
	BytesTotal int64       `json:"bytes_total"`
	BytesDone  int64       `json:"bytes_done"`
}

// ObjectPhase is what happens to the objects.
type ObjectPhase string

// The phases, in this order. Where nothing is copied, there is only counting and removing, and checking when it goes on
// after a break.
const (
	ObjectsCounting ObjectPhase = "counting"
	ObjectsCopying  ObjectPhase = "copying"
	ObjectsChecking ObjectPhase = "checking"
	ObjectsRemoving ObjectPhase = "removing"
	ObjectsUndoing  ObjectPhase = "undoing" // the copies are taken away again
)

// Size answers GET /v1/connections/{id}/size?path=&kind=&for=, before somebody deletes or moves something.
type Size struct {
	Way Way `json:"way"` // how that would happen; nothing was counted unless it is WayCopy
	// Objects and Bytes are what is at the path, or at least that if Complete is false: counting ends after ten seconds.
	Objects  int64         `json:"objects"`
	Bytes    int64         `json:"bytes"`
	Complete bool          `json:"complete"`
	Requests int64         `json:"requests"` // about how many the service gets for it; it can charge for them
	Refused  *ErrorPayload `json:"refused"`  // why it certainly cannot be done, or null
}
