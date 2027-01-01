package tray

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"reflect"
	"runtime"
	"sync"
	"time"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

// This file shows the icon with AppKit, which is written in Objective-C and is called without cgo. Everything of AppKit happens on the first thread of
// the program: the methods of the class below, and all functions that say so.

const (
	iconPoints = 18 // an icon in the menu bar is that large, and has twice as many dots on most screens

	policyAccessory  = 1    // no icon in the Dock, and no menu of its own
	squareItem       = -2.0 // NSSquareStatusItemLength
	stateOn          = 1
	applicationEvent = 15 // NSEventTypeApplicationDefined
	// freshWait is how long the menu waits for the names of new servers before it opens.
	freshWait = 120 * time.Millisecond
	// endWait is how long AppKit may need for its end.
	endWait = 3 * time.Second
)

type nsSize struct{ Width, Height float64 }

type nsPoint struct{ X, Y float64 }

// sel is the name of a method. They are looked up once.
var sel = func() func(string) objc.SEL {
	var known sync.Map
	return func(name string) objc.SEL {
		if s, ok := known.Load(name); ok {
			return s.(objc.SEL)
		}
		s := objc.RegisterName(name)
		known.Store(name, s)
		return s
	}
}()

func class(name string) objc.ID { return objc.ID(objc.GetClass(name)) }

func text(s string) objc.ID { return class("NSString").Send(sel("stringWithUTF8String:"), s) }

type barIcon struct {
	Options
	news chan struct{} // for a menu that waits for a new view

	mu      sync.Mutex
	view    View
	handler objc.ID

	// The rest belongs to the first thread.
	item, menu objc.ID
	shown      View // what the menu has
	mark       Mark
	hasMark    bool
	isOpen     bool
	app        objc.ID
}

var noPlace = &NoPlaceError{Text: "Nobody is signed in at the screen of this Mac, so nobody could see the icon."}

// NewIcon makes the icon of this system.
func NewIcon(o Options) (Icon, error) { return &barIcon{Options: o, news: make(chan struct{}, 1)}, nil }

// CanShow returns a NoPlaceError if nobody could see the icon here. AppKit would end the program then.
func CanShow(context.Context) error {
	graphics, err := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
	if err != nil {
		return err
	}
	foundation, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
	if err != nil {
		return err
	}
	var session func() uintptr
	var release func(uintptr)
	purego.RegisterLibFunc(&session, graphics, "CGSessionCopyCurrentDictionary")
	purego.RegisterLibFunc(&release, foundation, "CFRelease")
	s := session()
	if s == 0 {
		return noPlace
	}
	release(s)
	return nil
}

// IsPackage reports whether macOS takes a folder for one thing and not for a folder, such as "x.app", which it would start. If nobody can say it, it is one.
func IsPackage(folder string) bool {
	if _, err := purego.Dlopen("/System/Library/Frameworks/AppKit.framework/AppKit", purego.RTLD_LAZY|purego.RTLD_GLOBAL); err != nil {
		return true
	}
	runtime.LockOSThread() // a pool belongs to its thread
	defer runtime.UnlockOSThread()
	pool := class("NSAutoreleasePool").Send(sel("new"))
	defer pool.Send(sel("drain"))
	return objc.Send[bool](class("NSWorkspace").Send(sel("sharedWorkspace")), sel("isFilePackageAtPath:"), text(folder))
}

// Show implements Icon.
func (b *barIcon) Show(v View) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.view = v
	select {
	case b.news <- struct{}{}:
	default:
	}
	if b.handler != 0 {
		b.onFirstThread("news:")
	}
}

// Tell implements Icon. macOS takes notifications only from an app with a bundle and a signature, see wire.Notices.Problem.
func (b *barIcon) Tell(Notice) {}

// onFirstThread calls a method of ours there, also while the menu is open. It does not wait for it.
func (b *barIcon) onFirstThread(method string) {
	b.handler.Send(sel("performSelectorOnMainThread:withObject:waitUntilDone:"), sel(method), objc.ID(0), false)
}

func (b *barIcon) now() View {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.view
}

// Run implements Icon.
func (b *barIcon) Run(end <-chan struct{}) error {
	if err := CanShow(context.Background()); err != nil {
		return err
	}
	if _, err := purego.Dlopen("/System/Library/Frameworks/AppKit.framework/AppKit", purego.RTLD_LAZY|purego.RTLD_GLOBAL); err != nil {
		return err
	}
	if !objc.Send[bool](class("NSThread"), sel("isMainThread")) {
		return errors.New("the icon has to be shown by the first thread of the program")
	}
	pool := class("NSAutoreleasePool").Send(sel("new"))
	defer pool.Send(sel("drain"))
	ours, err := objc.RegisterClass("FilebridgeIcon", objc.GetClass("NSObject"), nil, nil, []objc.MethodDef{
		{Cmd: sel("news:"), Fn: func(objc.ID, objc.SEL, objc.ID) { b.update() }},
		{Cmd: sel("end:"), Fn: func(objc.ID, objc.SEL, objc.ID) { b.stop() }},
		{Cmd: sel("clicked:"), Fn: func(_ objc.ID, _ objc.SEL, line objc.ID) { b.Asks.Click(int32(objc.Send[int](line, sel("tag")))) }},
		{Cmd: sel("menuNeedsUpdate:"), Fn: func(objc.ID, objc.SEL, objc.ID) { b.prepare() }},
		{Cmd: sel("menuWillOpen:"), Fn: func(objc.ID, objc.SEL, objc.ID) { b.isOpen = true; b.Asks.Opens() }},
		{Cmd: sel("menuDidClose:"), Fn: func(objc.ID, objc.SEL, objc.ID) { b.isOpen = false }},
	})
	if err != nil {
		return fmt.Errorf("cannot make a class for AppKit: %w", err)
	}
	b.app = class("NSApplication").Send(sel("sharedApplication"))
	b.app.Send(sel("setActivationPolicy:"), policyAccessory)
	handler := objc.ID(ours).Send(sel("new"))
	bar := class("NSStatusBar").Send(sel("systemStatusBar"))
	b.item = bar.Send(sel("statusItemWithLength:"), squareItem).Send(sel("retain"))
	b.menu = class("NSMenu").Send(sel("new"))
	b.menu.Send(sel("setAutoenablesItems:"), false)
	b.menu.Send(sel("setDelegate:"), handler)
	b.item.Send(sel("setMenu:"), b.menu)
	b.mu.Lock()
	b.handler = handler
	b.mu.Unlock()
	b.update()
	b.Asks.Shown()

	over := make(chan struct{})
	go func() {
		<-end
		b.onFirstThread("end:")
		select {
		case <-over:
		case <-time.After(endWait): // nothing of ours needs a better end
			os.Exit(0)
		}
	}()
	b.app.Send(sel("run"))
	close(over)
	bar.Send(sel("removeStatusItem:"), b.item)
	return nil
}

// stop ends run. AppKit looks for that only after the next event, so there is one.
func (b *barIcon) stop() {
	b.menu.Send(sel("cancelTracking"))
	b.app.Send(sel("stop:"), objc.ID(0))
	event := class("NSEvent").Send(sel("otherEventWithType:location:modifierFlags:timestamp:windowNumber:context:subtype:data1:data2:"),
		uint(applicationEvent), nsPoint{}, uint(0), float64(0), 0, objc.ID(0), int16(0), 0, 0)
	b.app.Send(sel("postEvent:atStart:"), event, true)
}

// AppKit asks for updates also when System Events reads the menu. Only menuWillOpen means that a person can see a note.
func (b *barIcon) prepare() {
	if b.isOpen {
		return
	}
	select {
	case <-b.news:
	default:
	}
	b.Asks.Refresh()
	select {
	case <-b.news:
	case <-time.After(freshWait):
	}
	b.build(b.now())
}

// update shows the picture and the tip of now. A menu that is open keeps its lines, so that nobody clicks on another one than he has aimed at. Only their
// texts change.
func (b *barIcon) update() {
	v := b.now()
	button := b.item.Send(sel("button"))
	if !b.hasMark || b.mark != v.Mark {
		b.mark, b.hasMark = v.Mark, true
		button.Send(sel("setImage:"), pictureOf(v.Mark))
	}
	if tip := text(v.Tip); tip != 0 {
		button.Send(sel("setToolTip:"), tip)
		button.Send(sel("setAccessibilityLabel:"), tip)
	}
	switch {
	case !b.isOpen:
		b.build(v)
	case haveSameLines(b.shown.Lines, v.Lines):
		b.rename(b.menu, b.shown.Lines, v.Lines)
		b.shown = v
	}
}

// pictureOf makes a template: macOS gives it the colour that the menu bar needs.
func pictureOf(m Mark) objc.ID {
	picture := class("NSImage").Send(sel("alloc")).Send(sel("initWithSize:"), nsSize{iconPoints, iconPoints}).Send(sel("autorelease"))
	for _, size := range []int{iconPoints, 2 * iconPoints} {
		drawn := image.NewNRGBA(image.Rect(0, 0, size, size))
		for i, alpha := range Draw(m, size) {
			drawn.Pix[4*i+3] = alpha
		}
		var data bytes.Buffer
		if png.Encode(&data, drawn) != nil {
			continue
		}
		dots := class("NSBitmapImageRep").Send(sel("imageRepWithData:"), class("NSData").Send(sel("dataWithBytes:length:"), &data.Bytes()[0], uint(data.Len())))
		if dots != 0 {
			dots.Send(sel("setSize:"), nsSize{iconPoints, iconPoints})
			picture.Send(sel("addRepresentation:"), dots)
		}
	}
	picture.Send(sel("setTemplate:"), true)
	return picture
}

func (b *barIcon) build(v View) {
	if reflect.DeepEqual(b.shown.Lines, v.Lines) {
		return // keep the items that an accessibility client may be reading or clicking
	}
	b.shown = v
	b.menu.Send(sel("removeAllItems"))
	b.fill(b.menu, v.Lines)
}

func (b *barIcon) fill(menu objc.ID, lines []Line) {
	for _, l := range lines {
		if l.IsRule {
			menu.Send(sel("addItem:"), class("NSMenuItem").Send(sel("separatorItem")))
			continue
		}
		line := class("NSMenuItem").Send(sel("alloc")).Send(sel("initWithTitle:action:keyEquivalent:"), text(l.Text), sel("clicked:"), text("")).Send(sel("autorelease"))
		line.Send(sel("setTag:"), int(l.ID))
		line.Send(sel("setTarget:"), b.handler)
		line.Send(sel("setEnabled:"), !l.IsOff)
		if l.IsChecked {
			line.Send(sel("setState:"), stateOn)
		}
		if l.Under != nil {
			under := class("NSMenu").Send(sel("new")).Send(sel("autorelease"))
			under.Send(sel("setAutoenablesItems:"), false)
			b.fill(under, l.Under)
			line.Send(sel("setAction:"), objc.SEL(0))
			line.Send(sel("setSubmenu:"), under)
		}
		menu.Send(sel("addItem:"), line)
	}
}

func (b *barIcon) rename(menu objc.ID, before, now []Line) {
	for i, l := range now {
		line := menu.Send(sel("itemAtIndex:"), i)
		if line == 0 {
			return
		}
		if l.Text != before[i].Text {
			line.Send(sel("setTitle:"), text(l.Text))
		}
		if l.IsChecked != before[i].IsChecked {
			line.Send(sel("setState:"), map[bool]int{true: stateOn}[l.IsChecked])
		}
		if l.Under != nil {
			b.rename(line.Send(sel("submenu")), before[i].Under, l.Under)
		}
	}
}
