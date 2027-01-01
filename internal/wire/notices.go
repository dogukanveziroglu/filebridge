package wire

// NoticeLevel says what the icon tells with notifications.
type NoticeLevel string

// The levels.
const (
	NoticesAll   NoticeLevel = "all"
	NoticesNeeds NoticeLevel = "needs" // only what needs somebody
	NoticesOff   NoticeLevel = "off"
)

// Notices is what the user has chosen about notifications. They come from the icon, see docs/design/tray.md. It is what GET /v1/notices returns, and
// the data of the event "notices".
type Notices struct {
	Show NoticeLevel `json:"show"`
	// Names says that they can have the names of connections and jobs. Those of files and folders are in none of them.
	Names bool `json:"names"`
	// Problem is a sentence about why this computer shows none, or "".
	Problem string `json:"problem"`
}

// NewNotices is the body of PUT /v1/notices.
type NewNotices struct {
	Show  NoticeLevel `json:"show"`
	Names bool        `json:"names"`
}

// PageInFront is the body of PUT /v1/front: whether somebody looks at a page of the screens now. The page says it again at least every 30 seconds.
type PageInFront struct {
	Page  string `json:"page"` // a random name, other for each window
	Front bool   `json:"front"`
}

// Front is what GET /v1/front returns: whether any page is in front. Then the icon tells nothing, because the page does.
type Front struct {
	Front bool `json:"front"`
}

// EventNotices is the server-sent event for other settings.
const EventNotices = "notices"
