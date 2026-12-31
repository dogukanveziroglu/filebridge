package wire

// AtSignIn answers GET and PUT /v1/at-sign-in: whether the system starts this engine when the user signs in.
type AtSignIn struct {
	On bool `json:"on"`
	// File is where that is written: a file, or a value in the registry of Windows. It is empty if there is nothing.
	File string `json:"file"`
	// Program is what the system starts, if it is another program than this one.
	Program string `json:"program,omitempty"`
	// Problem says why no engine will start although it is on, or why it cannot be switched.
	Problem string `json:"problem,omitempty"`
	// CanRepair is whether to switch it on once more ends the problem.
	CanRepair bool `json:"can_repair,omitempty"`
	// Notes have what else a person should know.
	Notes []string `json:"notes"`
}

// AtSignInChange is the body of PUT /v1/at-sign-in.
type AtSignInChange struct {
	On *bool `json:"on"`
}
