package tray

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/dogukanveziroglu/filebridge/internal/usersession"
)

// This file shows the icon over the bus of the session, in the way of KDE that most desktops have:
// https://www.freedesktop.org/wiki/Specifications/StatusNotifierItem/. The menu is a second object, which the desktop reads and draws by itself:
// https://github.com/AyatanaIndicators/libdbusmenu/blob/master/libdbusmenu-glib/dbus-menu.xml

const (
	watcherName = "org.kde.StatusNotifierWatcher"
	watcherPath = dbus.ObjectPath("/StatusNotifierWatcher")
	itemName    = "org.kde.StatusNotifierItem"
	itemPath    = dbus.ObjectPath("/StatusNotifierItem")
	menuName    = "com.canonical.dbusmenu"
	menuPath    = dbus.ObjectPath("/MenuBar")
	properties  = "org.freedesktop.DBus.Properties"
	// tellEvery is how often a desktop hears that only a number in a line is another one, while the menu is closed. It reads the lines anew when it opens
	// the menu, but perhaps not each one does.
	tellEvery = 10 * time.Second
)

// Tests have shorter ones.
var (
	busCall = 5 * time.Second // for one answer of the bus, or of the desktop
	// screenEvery is how often an icon without a panel looks whether its screen is still there.
	screenEvery = 5 * time.Second
)

var pictureSizes = []int{16, 22, 24, 32, 48, 64}

// noPlace is what people hear on a desktop without a tray.
var noPlace = &NoPlaceError{"This desktop shows no icons of programs in its panel, so filebridge has none there. Everything else works. " +
	"GNOME shows them with the extension “AppIndicator and KStatusNotifierItem Support”.", true}

// pixmap is a picture as the bus has it: red, green, blue and alpha, with alpha first.
type pixmap struct {
	Width, Height int32
	Data          []byte
}

type toolTip struct { // an icon in it, a title and a text
	Icon        string
	Pixmaps     []pixmap
	Title, Text string
}

// layout is a line of the menu with everything under it.
type layout struct {
	ID         int32
	Properties map[string]dbus.Variant
	Children   []dbus.Variant
}

type lineProperties struct {
	ID         int32
	Properties map[string]dbus.Variant
}

type goneProperties struct {
	ID    int32
	Names []string
}

type menuEvent struct {
	ID   int32
	Name string
	Data dbus.Variant
	Time uint32
}

type item struct {
	Options
	news    chan struct{}
	notices chan Notice // has room for one

	mu       sync.Mutex
	view     View
	told     View   // what the desktop has heard of
	revision uint32 // of the lines in view: whoever has read them once knows by it whether they are still the same
	toldRev  uint32
	isOpen   bool
	toldAt   time.Time
}

// NewIcon makes the icon of this system.
func NewIcon(o Options) (Icon, error) {
	return &item{Options: o, news: make(chan struct{}, 1), notices: make(chan Notice, 1), revision: 1, toldRev: 1}, nil
}

// CanShow returns a NoPlaceError if nobody could see the icon here.
func CanShow(ctx context.Context) error {
	conn, err := connect(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if !hasWatcher(ctx, conn) {
		return noPlace
	}
	return nil
}

func connect(ctx context.Context) (*dbus.Conn, error) {
	address, err := usersession.Bus()
	if err != nil {
		return nil, &NoPlaceError{Text: "No desktop of this user is signed in here, so nobody could see the icon."}
	}
	// The end of this one closes the connection, which is the only way to end a sign-in at a bus that does not answer.
	open, end := context.WithCancel(ctx)
	isLate := time.AfterFunc(busCall, end)
	conn, err := dbus.Connect(address, dbus.WithContext(open))
	if !isLate.Stop() && err == nil {
		err = context.DeadlineExceeded
	}
	if err != nil {
		end()
		return nil, &NoPlaceError{Text: fmt.Sprintf("The desktop cannot be reached, so nobody could see the icon: %s.", err)}
	}
	context.AfterFunc(conn.Context(), end)
	return conn, nil
}

func hasWatcher(ctx context.Context, conn *dbus.Conn) (is bool) {
	ctx, cancel := context.WithTimeout(ctx, busCall)
	defer cancel()
	_ = conn.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.NameHasOwner", 0, watcherName).Store(&is)
	return is
}

// Show implements Icon.
func (i *item) Show(v View) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if !haveSameLines(i.view.Lines, v.Lines) {
		i.revision++
	}
	i.view = v
	select {
	case i.news <- struct{}{}:
	default:
	}
}

// Run implements Icon.
func (i *item) Run(end <-chan struct{}) error {
	conn, err := connect(context.Background())
	if err != nil {
		return err
	}
	defer conn.Close()
	name := fmt.Sprintf("%s-%d-1", itemName, os.Getpid())
	for _, o := range []struct {
		object any
		path   dbus.ObjectPath
		name   string
	}{
		{itemMethods{i}, itemPath, itemName}, {itemProperties{i}, itemPath, properties},
		{menuMethods{i}, menuPath, menuName}, {menuProperties{i}, menuPath, properties},
	} {
		if err := conn.Export(o.object, o.path, o.name); err != nil {
			return err
		}
	}
	if reply, err := conn.RequestName(name, dbus.NameFlagDoNotQueue); err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		return errors.Join(fmt.Errorf("the bus does not give us the name %s", name), err)
	}
	signals := make(chan *dbus.Signal, 16)
	conn.Signal(signals)
	if err := conn.AddMatchSignal(dbus.WithMatchInterface("org.freedesktop.DBus"), dbus.WithMatchMember("NameOwnerChanged"), dbus.WithMatchArg(0, watcherName)); err != nil {
		return err
	}
	i.mu.Lock()
	i.told, i.toldRev, i.toldAt = i.view, i.revision, time.Now()
	i.mu.Unlock()
	register := func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), busCall)
		defer cancel()
		if conn.Object(watcherName, watcherPath).CallWithContext(ctx, watcherName+".RegisterStatusNotifierItem", 0, name).Err != nil {
			return false
		}
		i.Asks.Shown()
		return true
	}
	telling, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		i.tellAll(telling, conn)
	}()
	defer func() { stop(); <-stopped }()
	screen := screenOf()
	var tired <-chan time.Time
	if !hasWatcher(context.Background(), conn) || !register() {
		if i.Patience == 0 {
			return noPlace
		}
		tired = time.After(i.Patience)
	}
	var later, look <-chan time.Time
	for {
		select {
		case <-end:
			return nil
		case <-conn.Context().Done(): // the session has ended
			return nil
		case <-tired:
			return noPlace
		case <-i.news:
			later = i.tell(conn)
		case <-later:
			later = i.tell(conn)
		case <-look:
			if screenOf() != screen { // the user has signed out, and nobody will tell us
				return nil
			}
			look = time.After(screenEvery)
		case s, isOpen := <-signals:
			if !isOpen {
				return nil
			}
			var changed, before, now string
			if s.Name != "org.freedesktop.DBus.NameOwnerChanged" || dbus.Store(s.Body, &changed, &before, &now) != nil || changed != watcherName {
				continue
			}
			i.mu.Lock()
			i.isOpen = false // whoever had it open is gone
			i.mu.Unlock()
			if look = nil; now == "" {
				look = time.After(screenEvery)
			}
			if now != "" && screenOf() != screen {
				return nil // the user has signed out and in again. What the menu opens would go to a screen that is gone, and the new session has its own icon
			}
			if now != "" && register() {
				tired = nil
			}
		}
	}
}

// screenOf returns something that is different for each run of the program behind the screen, which makes its socket anew. The bus of a user can go on
// when he signs out, and so can programs without a window.
func screenOf() string {
	var all []string
	if name := os.Getenv("WAYLAND_DISPLAY"); name != "" {
		if !filepath.IsAbs(name) {
			name = filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), name)
		}
		all = append(all, name)
	}
	if number, _, _ := strings.Cut(strings.TrimPrefix(os.Getenv("DISPLAY"), ":"), "."); number != "" {
		all = append(all, "/tmp/.X11-unix/X"+number)
	}
	for n, path := range all {
		if info, err := os.Stat(path); err == nil {
			all[n] = info.ModTime().String()
		}
	}
	return strings.Join(all, " ")
}

// tell says to the desktop what is different. Only that a number is another one can wait, and then tell wants to be called again.
func (i *item) tell(conn *dbus.Conn) (later <-chan time.Time) {
	i.mu.Lock()
	before, now := i.told, i.view
	isSame := i.revision == i.toldRev // and not that the lines are as they were: somebody can have read others in between
	var updated []lineProperties
	if isSame {
		if updated = changed(before.Lines, now.Lines); len(updated) > 0 && !i.isOpen && time.Since(i.toldAt) < tellEvery {
			later = time.After(tellEvery - time.Since(i.toldAt))
			now.Lines, updated = before.Lines, nil
		}
	}
	if !isSame || len(updated) > 0 {
		i.toldAt = time.Now()
	}
	i.told, i.toldRev = now, i.revision
	revision := i.revision
	i.mu.Unlock()

	if before.Mark != now.Mark {
		_ = conn.Emit(itemPath, itemName+".NewIcon")
		_ = conn.Emit(itemPath, itemName+".NewAttentionIcon")
		_ = conn.Emit(itemPath, itemName+".NewStatus", status(now.Mark))
	}
	if before.Tip != now.Tip {
		_ = conn.Emit(itemPath, itemName+".NewToolTip")
	}
	if !isSame {
		_ = conn.Emit(menuPath, menuName+".LayoutUpdated", revision, int32(0))
	} else if len(updated) > 0 {
		_ = conn.Emit(menuPath, menuName+".ItemsPropertiesUpdated", updated, []goneProperties{})
	}
	return later
}

func changed(before, now []Line) (all []lineProperties) {
	for n, l := range now {
		if old := before[n]; old.Text != l.Text || old.IsChecked != l.IsChecked {
			all = append(all, lineProperties{l.ID, propertiesOf(l, nil)})
		}
		all = append(all, changed(before[n].Under, l.Under)...)
	}
	return all
}

func status(m Mark) string {
	if m == MarkNeedsYou {
		return "NeedsAttention"
	}
	return "Active"
}

func pixmaps(m Mark) (all []pixmap) {
	for _, size := range pictureSizes {
		data := OnAny(m, size)
		for at := 0; at < len(data); at += 4 { // from RGBA to ARGB
			colour := binary.BigEndian.Uint32(data[at:])
			binary.BigEndian.PutUint32(data[at:], colour<<24|colour>>8)
		}
		all = append(all, pixmap{int32(size), int32(size), data})
	}
	return all
}

// itemMethods are what a desktop calls for a click on the icon itself. Most open the menu by themselves, because ItemIsMenu says so.
type itemMethods struct{ i *item }

func (m itemMethods) Activate(int32, int32) *dbus.Error { m.i.Asks.Press(); return nil }

func (m itemMethods) SecondaryActivate(int32, int32) *dbus.Error { m.i.Asks.Press(); return nil }

func (itemMethods) ContextMenu(int32, int32) *dbus.Error { return nil }

func (itemMethods) Scroll(int32, string) *dbus.Error { return nil }

type itemProperties struct{ i *item }

func (p itemProperties) all() map[string]dbus.Variant {
	p.i.mu.Lock()
	v := p.i.view
	p.i.mu.Unlock()
	picture := pixmaps(v.Mark)
	title, text, _ := strings.Cut(v.Tip, ": ")
	return map[string]dbus.Variant{
		"Category":                dbus.MakeVariant("ApplicationStatus"),
		"Id":                      dbus.MakeVariant("filebridge"),
		"Title":                   dbus.MakeVariant("filebridge"),
		"Status":                  dbus.MakeVariant(status(v.Mark)),
		"WindowId":                dbus.MakeVariant(int32(0)),
		"IconName":                dbus.MakeVariant(""),
		"IconPixmap":              dbus.MakeVariant(picture),
		"IconAccessibleDesc":      dbus.MakeVariant(v.Tip),
		"OverlayIconName":         dbus.MakeVariant(""),
		"OverlayIconPixmap":       dbus.MakeVariant([]pixmap{}),
		"AttentionIconName":       dbus.MakeVariant(""),
		"AttentionIconPixmap":     dbus.MakeVariant(picture),
		"AttentionAccessibleDesc": dbus.MakeVariant(v.Tip),
		"AttentionMovieName":      dbus.MakeVariant(""),
		"ToolTip":                 dbus.MakeVariant(toolTip{Pixmaps: []pixmap{}, Title: title, Text: text}),
		"ItemIsMenu":              dbus.MakeVariant(true),
		"Menu":                    dbus.MakeVariant(menuPath),
	}
}

func (p itemProperties) Get(iface, name string) (dbus.Variant, *dbus.Error) {
	return get(p.all(), iface, itemName, name)
}

func (p itemProperties) GetAll(string) (map[string]dbus.Variant, *dbus.Error) { return p.all(), nil }

func (itemProperties) Set(string, string, dbus.Variant) *dbus.Error { return readOnly }

type menuProperties struct{ i *item }

func (menuProperties) all() map[string]dbus.Variant {
	return map[string]dbus.Variant{
		"Version":       dbus.MakeVariant(uint32(3)),
		"Status":        dbus.MakeVariant("normal"),
		"TextDirection": dbus.MakeVariant("ltr"),
		"IconThemePath": dbus.MakeVariant([]string{}),
	}
}

func (p menuProperties) Get(iface, name string) (dbus.Variant, *dbus.Error) {
	return get(p.all(), iface, menuName, name)
}

func (p menuProperties) GetAll(string) (map[string]dbus.Variant, *dbus.Error) { return p.all(), nil }

func (menuProperties) Set(string, string, dbus.Variant) *dbus.Error { return readOnly }

var readOnly = dbus.NewError("org.freedesktop.DBus.Error.PropertyReadOnly", []any{"nobody can change this"})

func get(all map[string]dbus.Variant, iface, ours, name string) (dbus.Variant, *dbus.Error) {
	if v, ok := all[name]; ok && (iface == ours || iface == "") {
		return v, nil
	}
	return dbus.Variant{}, dbus.NewError("org.freedesktop.DBus.Error.UnknownProperty", []any{"there is no property " + name})
}

type menuMethods struct{ i *item }

var noLine = dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs", []any{"there is no such line any more"})

// lines returns those of now, as one line with all of them under it.
func (m menuMethods) lines() (all Line, revision uint32) {
	m.i.mu.Lock()
	defer m.i.mu.Unlock()
	return Line{Under: m.i.view.Lines}, m.i.revision
}

func find(l Line, id int32) (Line, bool) {
	if l.ID == id {
		return l, true
	}
	for _, below := range l.Under {
		if found, ok := find(below, id); ok {
			return found, true
		}
	}
	return Line{}, false
}

func (m menuMethods) GetLayout(parent, depth int32, names []string) (uint32, layout, *dbus.Error) {
	all, revision := m.lines()
	line, ok := find(all, parent)
	if !ok {
		return 0, layout{}, noLine
	}
	return revision, layoutOf(line, depth, names), nil
}

func layoutOf(l Line, depth int32, names []string) layout {
	out := layout{ID: l.ID, Properties: propertiesOf(l, names), Children: []dbus.Variant{}}
	if depth == 0 {
		return out
	}
	for _, below := range l.Under {
		out.Children = append(out.Children, dbus.MakeVariant(layoutOf(below, depth-1, names)))
	}
	return out
}

// propertiesOf returns those with one of the names, or all. What is as usual is left out, as the interface wants it.
func propertiesOf(l Line, names []string) map[string]dbus.Variant {
	all := map[string]dbus.Variant{}
	if l.IsRule {
		all["type"] = dbus.MakeVariant("separator")
	} else if l.ID != 0 {
		all["label"] = dbus.MakeVariant(strings.ReplaceAll(l.Text, "_", "__")) // one alone marks the letter behind it as a key
	}
	if l.IsOff {
		all["enabled"] = dbus.MakeVariant(false)
	}
	if l.HasCheck {
		all["toggle-type"] = dbus.MakeVariant("checkmark")
		all["toggle-state"] = dbus.MakeVariant(map[bool]int32{true: 1}[l.IsChecked])
	}
	if l.Under != nil {
		all["children-display"] = dbus.MakeVariant("submenu")
	}
	for name := range all {
		if len(names) > 0 && !slices.Contains(names, name) {
			delete(all, name)
		}
	}
	return all
}

func (m menuMethods) GetGroupProperties(ids []int32, names []string) ([]lineProperties, *dbus.Error) {
	all, _ := m.lines()
	out := []lineProperties{}
	var look func(l Line)
	look = func(l Line) {
		if len(ids) == 0 || slices.Contains(ids, l.ID) {
			out = append(out, lineProperties{l.ID, propertiesOf(l, names)})
		}
		for _, below := range l.Under {
			look(below)
		}
	}
	look(all)
	return out, nil
}

func (m menuMethods) GetProperty(id int32, name string) (dbus.Variant, *dbus.Error) {
	all, _ := m.lines()
	if l, ok := find(all, id); ok {
		if v, ok := propertiesOf(l, nil)[name]; ok {
			return v, nil
		}
	}
	return dbus.Variant{}, noLine
}

func (m menuMethods) Event(id int32, name string, _ dbus.Variant, _ uint32) *dbus.Error {
	all, _ := m.lines()
	if _, ok := find(all, id); !ok {
		return noLine
	}
	switch {
	case name == "clicked":
		m.i.Asks.Click(id)
	case id == 0 && (name == "opened" || name == "closed"):
		m.i.mu.Lock()
		m.i.isOpen = name == "opened"
		m.i.mu.Unlock()
	}
	return nil
}

func (m menuMethods) EventGroup(events []menuEvent) ([]int32, *dbus.Error) {
	missing := []int32{}
	for _, e := range events {
		if m.Event(e.ID, e.Name, e.Data, e.Time) != nil {
			missing = append(missing, e.ID)
		}
	}
	if len(missing) == len(events) && len(events) > 0 {
		return nil, noLine
	}
	return missing, nil
}

// AboutToShow says that a menu is about to open, and gets back whether the desktop has to read it anew.
func (m menuMethods) AboutToShow(id int32) (bool, *dbus.Error) {
	if id == 0 {
		m.i.Asks.Opens()
	}
	m.i.mu.Lock()
	defer m.i.mu.Unlock()
	return m.i.revision != m.i.toldRev || len(changed(m.i.told.Lines, m.i.view.Lines)) > 0, nil
}

func (m menuMethods) AboutToShowGroup(ids []int32) (updates, missing []int32, _ *dbus.Error) {
	updates, missing = []int32{}, []int32{}
	all, _ := m.lines()
	for _, id := range ids {
		if _, ok := find(all, id); !ok {
			missing = append(missing, id)
		} else if anew, _ := m.AboutToShow(id); anew {
			updates = append(updates, id)
		}
	}
	return updates, missing, nil
}
