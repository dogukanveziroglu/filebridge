package tray

import (
	"context"
	"slices"
	"strings"

	"github.com/godbus/dbus/v5"
)

// This file shows notifications over the bus that the icon has: https://specifications.freedesktop.org/notification-spec/latest/. Each desktop has a
// server of its own for that, and says what it can. Without one, or if it does not answer, nobody hears anything, and that is all.

const (
	noticeName = "org.freedesktop.Notifications"
	noticePath = dbus.ObjectPath("/org/freedesktop/Notifications")
	// clicked is the action of a click on the notification itself.
	clicked = "default"
)

// noticeServer is what is known of the server and of our last notification. Only tellAll uses it.
type noticeServer struct {
	owner string // its own name on the bus
	can   []string
	id    uint32 // 0 is none
}

// Tell implements Icon.
func (i *item) Tell(n Notice) {
	for { // the last one counts
		select {
		case i.notices <- n:
			return
		default:
		}
		select {
		case <-i.notices:
		default:
		}
	}
}

// tellAll shows notifications until the bus is gone or ctx ends. A server that does not answer holds up nothing but this.
func (i *item) tellAll(ctx context.Context, conn *dbus.Conn) {
	signals := make(chan *dbus.Signal, 16)
	conn.Signal(signals)
	defer conn.RemoveSignal(signals)
	_ = conn.AddMatchSignal(dbus.WithMatchSender(noticeName), dbus.WithMatchObjectPath(noticePath), dbus.WithMatchInterface(noticeName))
	var server noticeServer
	for {
		select {
		case <-ctx.Done():
			return
		case <-conn.Context().Done():
			return
		case n := <-i.notices:
			server.show(ctx, conn, n)
		case s, isOpen := <-signals:
			if !isOpen {
				return
			}
			// Every program on the bus can send such a signal to us alone.
			if s.Sender != server.owner || server.id == 0 || !strings.HasPrefix(s.Name, noticeName+".") || len(s.Body) < 2 {
				continue
			}
			if id, _ := s.Body[0].(uint32); id != server.id {
				continue
			}
			switch action, _ := s.Body[1].(string); {
			case s.Name == noticeName+".NotificationClosed":
				server.id = 0
			case s.Name == noticeName+".ActionInvoked" && action == clicked:
				i.Asks.Told()
			}
		}
	}
}

// show shows a notification in place of the last one.
func (s *noticeServer) show(ctx context.Context, conn *dbus.Conn, n Notice) {
	ctx, cancel := context.WithTimeout(ctx, busCall)
	defer cancel()
	object := conn.Object(noticeName, noticePath)
	var can []string
	if object.CallWithContext(ctx, noticeName+".GetCapabilities", 0).Store(&can) != nil { // which also starts a server that is not there yet
		*s = noticeServer{}
		return
	}
	owner := ""
	if conn.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.GetNameOwner", 0, noticeName).Store(&owner) != nil {
		*s = noticeServer{}
		return
	}
	if owner != s.owner { // another one, and the number would be that of somebody else there
		*s = noticeServer{owner: owner}
	}
	title, text, actions := n.Title, n.Text, []string{}
	switch {
	case !slices.Contains(can, "body"):
		title, text = title+": "+strings.ReplaceAll(text, "\n", ", "), ""
	case slices.Contains(can, "body-markup"):
		text = asMarkup.Replace(text)
	}
	if slices.Contains(can, "actions") {
		actions = []string{clicked, "Open filebridge"}
	}
	hints := map[string]dbus.Variant{"image-data": dbus.MakeVariant(noticePicture()), "suppress-sound": dbus.MakeVariant(true)}
	var id uint32
	if object.CallWithContext(ctx, noticeName+".Notify", 0, "filebridge", s.id, "", title, text, actions, hints, int32(-1)).Store(&id) == nil {
		s.id = id
	}
}

// asMarkup writes a text for a server that reads the text as HTML. One that does not would show these words.
var asMarkup = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// imageData is a picture as these servers want it.
type imageData struct {
	Width, Height, RowStride int32
	HasAlpha                 bool
	Bits, Channels           int32
	Data                     []byte
}

func noticePicture() imageData {
	const size = 48
	return imageData{size, size, 4 * size, true, 8, 4, OnAny(MarkWell, size)}
}
