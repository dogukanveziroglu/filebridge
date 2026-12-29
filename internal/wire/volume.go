package wire

// Space is how much room there is at a server, in bytes. What nobody knows is null.
type Space struct {
	Total *int64 `json:"total"`
	Free  *int64 `json:"free"`
}
