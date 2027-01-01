package wire

// Shown is what the web screens have shown last: the two folders side by side, and which of them was in use. The next window begins there. The
// browser cannot keep that itself: for it, each start of the engine is another page, because the port is another one. A folder that nobody has
// opened yet is null.
type Shown struct {
	Left  *Location `json:"left"`
	Right *Location `json:"right"`
	// Active is left or right.
	Active string `json:"active"`
	// DoubleClick is what a double-click on a file does: preview, details, edit or read. Whoever leaves it out changes nothing about it. Empty: nobody has
	// chosen anything, and then it is preview.
	DoubleClick string `json:"double_click,omitempty"`
}
