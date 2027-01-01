// Package tray is the icon of filebridge in the tray or in the menu bar: what it says, what is in its menu, and how each system shows that. It
// talks to an engine as a client and does not import rclone. See docs/design/tray.md.
package tray

import (
	"slices"
	"time"
)

// Mark is what the icon says without a word. Each one has a shape of its own.
type Mark int

// The marks.
const (
	MarkNoEngine Mark = iota
	MarkWell
	MarkAtWork
	MarkPaused
	MarkNeedsYou
)

// View is everything that somebody can see: the icon, the text beside it, and the lines of its menu.
type View struct {
	Mark Mark
	// Tip has no names, because everybody who looks at the screen can read it.
	Tip   string
	Lines []Line
}

// Line is one line of the menu.
type Line struct {
	// ID is the number that a system gives back when somebody clicks the line. It always means the same, and is never 0.
	ID   int32
	Text string // plain: each system takes care of its own signs for keys
	// IsRule is a line that only separates others.
	IsRule bool
	// IsOff is a line that nobody can click: it only says something.
	IsOff bool
	// HasCheck is a line that is on or off.
	HasCheck, IsChecked bool
	// Under are the lines of a menu that this one opens.
	Under []Line
}

// haveSameLines reports whether only the texts and the marks of the lines can be different.
func haveSameLines(a, b []Line) bool {
	return slices.EqualFunc(a, b, func(a, b Line) bool {
		return a.ID == b.ID && a.IsRule == b.IsRule && a.IsOff == b.IsOff && a.HasCheck == b.HasCheck && haveSameLines(a.Under, b.Under)
	})
}

// Do is what a click on a line does.
type Do string

// What the lines do.
const (
	DoOpen      Do = "open"      // the folder of the volume Action.About
	DoMount     Do = "mount"     // the volume Action.About
	DoShow      Do = "show"      // the connection Action.About as a folder
	DoUnmount   Do = "unmount"   // the volume Action.About
	DoScreen    Do = "screen"    // opens the screens at Action.About, such as "unsent"
	DoStart     Do = "start"     // an engine
	DoPause     Do = "pause"     // everything: for Action.About such as "1h", until a time such as "08:00", or until DoResume
	DoResume    Do = "resume"    // everything
	DoSignInOn  Do = "sign-in"   // starts filebridge at each sign-in from now on
	DoSignInOff Do = "sign-in 0" // or no more
	DoQuit      Do = "quit"      // ends the engine and the icon
	DoHide      Do = "hide"      // ends the icon until somebody asks for it
	DoLeave     Do = "leave"     // ends the icon
	nothing     Do = ""          // for lines that nobody can click
)

// Action is what a line is for. The number of a line belongs to its action.
type Action struct {
	Do    Do
	About string
}

// Asks are what a system tells the core. It can call them from any thread, and none of them waits for anything.
type Asks struct {
	// Click is for a line with this number.
	Click func(id int32)
	// Refresh asks for the latest lines before the menu opens, also for accessibility.
	Refresh func()
	// Opens says that somebody is opening the menu.
	Opens func()
	// Press is a click on the icon itself, on a desktop that opens no menu for that.
	Press func()
	// Shown says that the icon is there.
	Shown func()
	// Told is a click on the last notification.
	Told func()
}

// Options are what an icon is made with.
type Options struct {
	Asks Asks
	// Patience is how long the icon waits for a desktop that has a place for it, if there is none yet. 0 is not at all.
	Patience time.Duration
}

// Icon is the icon of one system. NewIcon makes it.
type Icon interface {
	// Show changes what can be seen. Any thread can call it, also before Run, and it waits for nobody.
	Show(v View)
	// Tell shows a notification in place of the last one, or none if the system has no place for it. It waits for nobody either.
	Tell(n Notice)
	// Run shows the icon until end is closed or the session ends, which is no error. On a Mac, the first thread of the program has to call it.
	Run(end <-chan struct{}) error
}

// NoPlaceError says why nobody could see the icon here.
type NoPlaceError struct {
	Text string // a sentence for people
	// HasDesktop is true if somebody is there, and his desktop shows no icons.
	HasDesktop bool
}

func (e *NoPlaceError) Error() string { return e.Text }
