package wire

// NewExport is the body of POST /v1/exports: which connections go into a file for another person or another computer.
type NewExport struct {
	Connections []string `json:"connections"` // ids
	Users       bool     `json:"users"`       // with the names of the users
	Notes       bool     `json:"notes"`       // with the notes, in which people write secrets
}

// Export is the answer. No secret is in it.
type Export struct {
	// File is the text of the file, which the client writes.
	File string `json:"file"`
	// Names are the labels of the connections in it. Added are those among them that nobody has chosen: another one leads nowhere
	// without them.
	Names []string `json:"names"`
	Added []string `json:"added"`
	// LeftOut says what else is not in the file, beside passwords. StillNamed are the connections whose folder or address has the name of
	// the user in it, although nobody wanted the names in the file.
	LeftOut    []ExportNote `json:"left_out"`
	StillNamed []string     `json:"still_named"`
}

// ExportNote says what is not in the file.
type ExportNote struct {
	Connection string `json:"connection"` // the label
	Field      string `json:"field"`      // the option, or ""
	Message    string `json:"message"`
}
