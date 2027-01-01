package queue

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// storing is a server that is an object store, if way is not empty. Its objects are the files of the server, and it has no
// folders. The ETag of an object is its text.
type storing struct {
	way  wire.Way
	days *int
	date time.Time
	// refuses is the answer of Store.
	refuses error
	// kept are the objects that nobody may delete, not even behind a marker.
	kept map[string]bool
	// lies says that the service names copies and markers which it has not made.
	lies bool
	// ignores says that a marker also hides what somebody has written since the last look.
	ignores bool
	// masked is what markers hide, the newest first, and earlier has the versions before.
	masked  map[string][]hiddenObject
	earlier map[string]wire.Versions
	markers int
	calls   map[string]*relocated // by the id
	sent    map[string]string     // the places in the trash to which something was copied, with the id
	// mostHeld is how many objects were in the hands of all calls together at one time.
	mostHeld int
}

type hiddenObject struct {
	marker string
	*data
}

// relocated is what the fake knows about all calls for one id.
type relocated struct {
	atWork, sealed, ended bool
	counted               string // the new name that was free when it was counted
	// era is that of the last call, see fakeFiles, and quiet when the first one of its engine was. Until two minutes after
	// that, a deletion of the engine before can still arrive.
	era   int
	quiet time.Time
	// read is how many objects it had found when it was counted, or when that had to end, and holds how many it works with.
	read, holds int
}

// works notes with how many objects a call works, and how many that are for all of them.
func (c *relocation) works(objects int) {
	c.set(func() {
		c.known.holds = objects
		v, all := c.servers[c.Connection], 0
		for _, k := range v.storing.calls {
			all += k.holds
		}
		v.mostHeld = max(v.mostHeld, all)
	})
}

// behind returns which one of the hidden versions of a name an object is, or -1. The id of a version is its text.
func (o Object) behind(all []hiddenObject) int {
	return slices.IndexFunc(all, func(h hiddenObject) bool {
		return h.marker == o.Marker || o.Marker == "" && o.Version != "" && h.text == o.Version
	})
}

// bucketed makes an object store of a server.
func (b *bench) bucketed(way wire.Way) *server {
	v := b.files.servers[there]
	v.names.VirtualFolders = true
	v.storing = storing{way: way, kept: map[string]bool{}, masked: map[string][]hiddenObject{}, earlier: map[string]wire.Versions{}, calls: map[string]*relocated{}, sent: map[string]string{}}
	return v
}

// partObjects is how many objects the fake writes down at once.
const partObjects = 2

// Store implements Files.
func (f *fakeFiles) Store(ctx context.Context, at wire.Location) (Store, error) {
	at = f.real(at)
	if v := f.servers[at.Connection]; v == nil || !f.is(func() bool { return v.storing.way != "" }) {
		return Store{}, errors.ErrUnsupported
	}
	v, err := f.begin(ctx, "store", at)
	if err != nil {
		return Store{}, err
	}
	defer f.mu.Unlock()
	return Store{Way: v.storing.way, Days: v.days, Date: v.date}, v.refuses
}

// objects returns what a name has: the names of the objects after it. If kind is empty, that is both a file and a folder.
func (v *server) objects(path string, kind wire.EntryKind) (names []string) {
	if v.files[path] != nil && kind != wire.Folder {
		names = append(names, "")
	}
	for other := range v.files {
		if strings.HasPrefix(other, path+"/") && kind != wire.File {
			names = append(names, strings.TrimPrefix(other, path))
		}
	}
	slices.Sort(names)
	return names
}

// relocation is one call of Relocate.
type relocation struct {
	*fakeFiles
	Relocation
	on    Relocating
	ctx   context.Context
	known *relocated
	parts [][]Object
}

// Relocate implements Files.
func (f *fakeFiles) Relocate(ctx context.Context, m Relocation, on Relocating) error {
	c := relocation{fakeFiles: f, Relocation: m, on: on, ctx: ctx}
	f.set(func() { c.known = c.check() })
	if c.known == nil {
		return errors.ErrUnsupported
	}
	defer f.set(func() { c.known.atWork, c.known.holds = false, 0 })
	if m.Begun && m.Phase != PhaseCopy && time.Since(c.known.quiet) < 2*time.Minute {
		return wire.Errorf(wire.CodeRemoteTimeout, "%w", ErrAtWork)
	}
	if m.Begun || m.Way == wire.WayVersions && m.To != "" {
		for objects := 0; ; {
			list, err := on.Known(len(c.parts))
			if err != nil {
				return err
			}
			if list == nil {
				break
			}
			c.parts, objects = append(c.parts, list), objects+len(list)
			c.works(objects)
		}
	}
	var err error
	switch {
	case m.Way == wire.WayVersions && m.To == "":
		err = c.hide()
	case m.Way == wire.WayVersions:
		err = c.show()
	case m.Phase == PhaseUndo:
		err = c.undo()
	default:
		err = c.copyAll()
	}
	if err == nil && m.Phase == PhaseUndo {
		f.set(func() { c.known.ended = true })
	}
	return err
}

// check notes what the queue must not ask for. The caller holds the lock.
func (c *relocation) check() *relocated {
	v := c.servers[c.Connection]
	if v == nil || v.storing.way == "" {
		return nil
	}
	k := v.storing.calls[c.ID]
	if k == nil {
		k = &relocated{era: c.era}
		v.storing.calls[c.ID] = k
		if c.Phase == PhaseUndo {
			c.breaks("the copies of a relocation are taken back that has never begun")
		}
	}
	switch {
	case k.atWork:
		c.breaks("two calls for one id")
	case k.ended:
		c.breaks("a relocation goes on after its copies were taken back")
	case k.sealed && c.Phase != PhaseRemove:
		c.breaks("a relocation goes back after its originals could go")
	case c.Way == wire.WayCopy && c.Begun && k.counted != c.To:
		c.breaks("nobody has looked whether the new name is free")
	case c.Way == wire.WayCopy && c.Phase == PhaseRemove && !k.sealed:
		c.breaks("originals are to go before all copies are proven")
	case c.Way == wire.WayCopy && (c.From == "" || c.To == "" || !c.Begun && c.Phase != PhaseCopy), c.Way == wire.WayVersions && ((c.From == "") == (c.To == "") || c.Phase != PhaseRemove):
		c.breaks("this makes no sense")
	}
	k.atWork = true
	if k.era != c.era {
		k.era, k.quiet = c.era, time.Now()
	}
	return k
}

func (c *relocation) breaks(what string) {
	c.broken = append(c.broken, fmt.Sprintf("%s: %+v", what, c.Relocation))
}

// request is one request to the server. It returns with the lock held.
func (c *relocation) request(name, path string) (*server, error) {
	if c.ctx.Err() == nil && c.on.Stop != nil {
		select {
		case <-c.on.Stop:
			return nil, context.Canceled
		default:
		}
	}
	return c.begin(c.ctx, name, at(c.Connection, path))
}

// tell calls one of the functions of the queue, and lets the engine crash before and after that.
func (c *relocation) tell(name string, do func() error) error {
	name += " " + c.Connection + ":" + plainPath(cmp.Or(c.From, c.To))
	if err := c.pass(c.ctx, name); err != nil {
		return err
	}
	if err := do(); err != nil {
		return err
	}
	return c.pass(c.ctx, "after "+name)
}

func (c *relocation) save(part int) error {
	return c.tell("save", func() error { return c.on.Save(part, slices.Clone(c.parts[part])) })
}

func (c *relocation) moved(phase wire.ObjectPhase, done, total int) {
	c.on.Moved(wire.ObjectProgress{Phase: phase, Total: int64(total), Done: int64(done)})
}

// look finds the objects of the thing, or says why nothing can be done with it.
func (c *relocation) look() ([]string, map[string]string, error) {
	v, err := c.request("look for", c.From)
	if err != nil {
		return nil, nil, err
	}
	defer c.mu.Unlock()
	names := v.objects(c.From, c.Kind)
	if c.Kind == "" && len(names) > 1 && names[0] == "" {
		return nil, nil, &Refused{Err: wire.Errorf(wire.CodeChanged, "there is a file and a folder"), Lasting: true}
	}
	texts := map[string]string{}
	for _, name := range names {
		texts[name] = v.files[c.From+name].text
	}
	switch {
	case c.Begun:
	case len(names) == 0:
		return nil, nil, missing(c.From)
	case names[0] == "" && c.Size != nil && *c.Size != int64(len(texts[""])):
		return nil, nil, &Refused{Err: wire.Errorf(wire.CodeChanged, "it has another size"), Lasting: true}
	}
	return names, texts, nil
}

func (c *relocation) count(texts map[string]string, earlier wire.Versions) error {
	n := Counted{Kind: wire.Folder, Objects: int64(len(texts)), Earlier: earlier.Count, EarlierBytes: earlier.Bytes}
	if _, isFile := texts[""]; isFile {
		n.Kind = wire.File
	}
	for _, text := range texts {
		n.Bytes += int64(len(text))
	}
	for found := min(partObjects, len(texts)); ; found = min(found+partObjects, len(texts)) {
		c.set(func() { c.known.read = found })
		c.moved(wire.ObjectsCounting, found, found)
		select {
		case <-c.on.Stop:
			return context.Canceled
		default:
		}
		if found == len(texts) {
			return c.begins(n)
		}
	}
}

// begins says what the call is about. From here on, somebody else can have the names.
func (c *relocation) begins(n Counted) error {
	return c.tell("counted", func() error {
		err := c.on.Counted(n)
		if c.Begun, c.Kind = err == nil, cmp.Or(n.Kind, c.Kind); err == nil {
			c.set(func() { c.known.counted = c.To })
			c.works(int(n.Objects))
		}
		return err
	})
}

// find returns the place of an object in the parts, or -1.
func (c *relocation) find(name string) (part, i int) {
	for part, list := range c.parts {
		if i := slices.IndexFunc(list, func(o Object) bool { return o.Name == name }); i >= 0 {
			return part, i
		}
	}
	return -1, -1
}

// note makes sure that all these objects are in some part, as they are now, and returns the parts that have one of them.
func (c *relocation) note(names []string, texts map[string]string) (parts []int) {
	first := len(c.parts)
	for _, name := range names {
		part, i := c.find(name)
		o := Object{Name: name, Size: int64(len(texts[name])), ETag: texts[name]}
		if part >= 0 {
			c.parts[part][i] = o
		} else {
			if part = len(c.parts) - 1; part < first || len(c.parts[part]) == partObjects {
				c.parts, part = append(c.parts, nil), part+1
			}
			c.parts[part] = append(c.parts[part], o)
		}
		if !slices.Contains(parts, part) {
			parts = append(parts, part)
		}
	}
	return parts
}

func (c *relocation) copyAll() error {
	if !c.Begun {
		v, err := c.request("look for", c.To)
		if err != nil {
			return err
		}
		isTaken := len(v.objects(c.To, "")) > 0
		c.mu.Unlock()
		if isTaken {
			return ErrExists
		}
		_, texts, err := c.look()
		if err != nil {
			return err
		}
		switch list, err := c.on.Known(0); {
		case err != nil: // such as a crash that has come just now
			return err
		case list != nil:
			c.set(func() { c.breaks("something is known before anything has begun") })
		}
		if err := c.count(texts, wire.Versions{}); err != nil {
			return err
		}
	}
	for round := 0; c.Phase == PhaseCopy; round++ {
		if round > 5 {
			return wire.Errorf(wire.CodeChanged, "it was changed again and again")
		}
		names, texts, err := c.look()
		if err != nil {
			return err
		}
		v, err := c.request("look for", c.To)
		if err != nil {
			return err
		}
		var todo []string
		for _, name := range names {
			part, i := c.find(name)
			switch d := v.files[c.To+name]; {
			case d == nil:
				todo = append(todo, name)
			case part < 0:
				err = errPutThere(name)
			case d.text != texts[name] && !isInTrash(c.To) && d.text != c.parts[part][i].Copy:
				err = wire.Errorf(wire.CodeChanged, "somebody else has put something there")
			case d.text != texts[name]: // a copy of ours, from before the original was changed
				delete(v.files, c.To+name)
				todo = append(todo, name)
			default:
				c.parts[part][i].Copy = d.text
			}
		}
		c.mu.Unlock()
		if err != nil {
			return err
		}
		if len(todo) == 0 {
			for part := range c.parts { // what an earlier call has copied, and nobody has written down
				if err := c.save(part); err != nil {
					return err
				}
			}
			if err := c.tell("seal", func() error {
				err := c.on.Seal()
				c.set(func() { c.known.sealed = c.known.sealed || err == nil })
				return err
			}); err != nil {
				return err
			}
			c.Phase = PhaseRemove
		}
		parts := c.note(todo, texts)
		if len(todo) > 0 && c.is(func() bool { return v.lies }) {
			return c.believe(wire.ObjectsCopying, func(o *Object, id string) { o.Copy = id })
		}
		for _, part := range parts {
			if err := c.copyPart(part, todo, texts, len(names)); err != nil {
				return err
			}
		}
	}
	return c.removeAll()
}

// believe is what comes of a service that lies. The next look finds nothing of it, and the call begins anew until it gives up.
func (c *relocation) believe(phase wire.ObjectPhase, note func(o *Object, id string)) error {
	for _, id := range []string{"", "a lie"} {
		for part, list := range c.parts {
			for i := range list {
				note(&list[i], id)
			}
			if err := c.save(part); err != nil {
				return err
			}
			c.moved(phase, part+1, len(c.parts))
		}
	}
	return wire.Errorf(wire.CodeRemoteError, "the service says again and again that it has done it")
}

// errPutThere is for a name that somebody else has used meanwhile. A single file can get another one.
func errPutThere(name string) error {
	if name == "" {
		return ErrExists
	}
	return wire.Errorf(wire.CodeChanged, "somebody else has put something there")
}

func (c *relocation) copyPart(part int, todo []string, texts map[string]string, total int) (err error) {
	if err := c.save(part); err != nil {
		return err
	}
	for i := range c.parts[part] {
		o := &c.parts[part][i]
		if !slices.Contains(todo, o.Name) {
			continue
		}
		var v *server
		if v, err = c.request("copy", c.From+o.Name); err != nil {
			break
		}
		switch d := v.files[c.From+o.Name]; {
		case v.files[c.To+o.Name] != nil:
			err = errPutThere(o.Name)
		case d == nil || d.text != texts[o.Name]: // the next round finds that
		default:
			if other := v.sent[c.To]; other != "" && other != c.ID && isInTrash(c.To) {
				c.breaks("another relocation has used that name in the trash: " + other)
			}
			v.sent[c.To] = c.ID
			v.files[c.To+o.Name] = &data{text: d.text, mtime: d.mtime, upload: c.ID}
			o.ETag, o.Copy = d.text, d.text
		}
		c.mu.Unlock()
		if err == nil {
			err = c.pass(c.ctx, "after copy "+c.Connection+":"+plainPath(c.From+o.Name)) // the answer
		}
		if err != nil {
			break
		}
		c.moved(wire.ObjectsCopying, part*partObjects+i+1, total)
	}
	if c.ctx.Err() != nil {
		return err
	}
	return cmp.Or(c.save(part), err)
}

func (c *relocation) removeAll() error {
	names, texts, err := c.look()
	if err != nil {
		return err
	}
	refused, isThere := 0, false
	for i, name := range names {
		v, err := c.request("remove", c.From+name)
		if err != nil {
			return err
		}
		twin, original := v.files[c.To+name], v.files[c.From+name]
		isThere = isThere || twin != nil
		switch {
		case original == nil || twin == nil || twin.text != texts[name] || original.text != texts[name]:
		case v.kept[c.From+name]:
			refused++
		default:
			delete(v.files, c.From+name)
		}
		c.mu.Unlock()
		if err := c.pass(c.ctx, "after remove "+c.Connection+":"+plainPath(c.From+name)); err != nil {
			return err
		}
		c.moved(wire.ObjectsRemoving, i+1, len(names))
	}
	if names, _, err = c.look(); err != nil {
		return err
	}
	switch {
	case refused > 0:
		return wire.Errorf(wire.CodeRemoteDenied, "all of %q is at %q, but %d files are still at the old place too", c.From, c.To, refused)
	case len(names) > 0 && !isThere:
		return wire.Errorf(wire.CodeChanged, "the copies of %q are not at %q any more", c.From, c.To)
	case len(names) > 0:
		return c.warn(fmt.Sprintf("%q was moved, but %d files are still at the old place.", c.From, len(names)))
	}
	return nil
}

func (c *relocation) undo() error {
	refused, left := 0, 0
	for part, list := range c.parts {
		for _, o := range list {
			v, err := c.request("take back", c.To+o.Name)
			if err != nil {
				return err
			}
			d, original := v.files[c.To+o.Name], v.files[c.From+o.Name]
			switch {
			case d == nil:
			case !isInTrash(c.To) && (o.Copy != d.text || original == nil):
				left++
			case v.kept[c.To+o.Name]:
				refused++
			default:
				delete(v.files, c.To+o.Name)
			}
			c.mu.Unlock()
			if err := c.pass(c.ctx, "after take back "+c.Connection+":"+plainPath(c.To+o.Name)); err != nil {
				return err
			}
			c.moved(wire.ObjectsUndoing, part*partObjects, len(c.parts)*partObjects)
		}
	}
	if left > 0 {
		if err := c.warn(fmt.Sprintf("%q still has %d files that can be copies of %q or belong to somebody else.", c.To, left, c.From)); err != nil {
			return err
		}
	}
	if refused > 0 {
		return wire.Errorf(wire.CodeRemoteDenied, "%d copies of %q are still at %q", refused, c.From, c.To)
	}
	return nil
}

func (c *relocation) warn(text string) error {
	return c.tell("warn", func() error {
		c.on.Warn(text)
		return nil
	})
}

// hide is a deletion in a bucket that keeps versions.
func (c *relocation) hide() error {
	names, texts, err := c.look()
	if err != nil {
		return err
	}
	if !c.Begun {
		if slices.ContainsFunc(names, isInTrash) {
			return &Refused{Err: wire.Errorf(wire.CodeCannotMove, "it holds things that were deleted before this bucket kept versions"), Lasting: true}
		}
		for _, part := range c.note(names, texts) {
			for i, o := range c.parts[part] {
				c.parts[part][i].Version = o.ETag
			}
			if err := c.save(part); err != nil {
				return err
			}
		}
		var earlier wire.Versions
		c.set(func() {
			for _, name := range names {
				one := c.servers[c.Connection].earlier[c.From+name]
				earlier.Count, earlier.Bytes = earlier.Count+one.Count, earlier.Bytes+one.Bytes
			}
		})
		if err := c.count(texts, earlier); err != nil {
			return err
		}
	}
	if c.is(func() bool { return c.servers[c.Connection].lies }) {
		return c.believe(wire.ObjectsRemoving, func(o *Object, id string) { o.Marker = id })
	}
	refused := 0
	for part := range c.parts {
		ends := func(err error) error {
			if c.ctx.Err() != nil {
				return err
			}
			return cmp.Or(c.save(part), err)
		}
		for i := range c.parts[part] {
			o := &c.parts[part][i]
			v, err := c.request("hide", c.From+o.Name)
			if err != nil {
				return ends(err)
			}
			o.Parts = "" // the look says what has become of the last request
			isKnown := o.Marker != ""
			d := v.files[c.From+o.Name]
			hidden := slices.IndexFunc(v.masked[c.From+o.Name], func(h hiddenObject) bool { return h.text == o.ETag })
			switch {
			case v.storing.way != wire.WayVersions:
				c.mu.Unlock()
				return c.endsWith(wire.Errorf(wire.CodeChanged, "the bucket does not keep versions any more"))
			case o.Marker != "":
			case hidden >= 0: // by an earlier call
				o.Marker, o.Version = v.masked[c.From+o.Name][hidden].marker, o.ETag
			case d == nil:
			case d.text != o.ETag && !v.ignores: // nobody has asked for something newer
				o.Version = ""
			case v.kept[c.From+o.Name]:
				refused++
			default:
				v.markers++
				o.Marker, o.ETag, o.Size = "m"+strconv.Itoa(v.markers), d.text, int64(len(d.text))
				o.Version = d.text // which another try has forgotten if it was refused
				v.masked[c.From+o.Name] = append([]hiddenObject{{o.Marker, d}}, v.masked[c.From+o.Name]...)
				delete(v.files, c.From+o.Name)
			}
			c.mu.Unlock()
			if err = c.pass(c.ctx, "after hide "+c.Connection+":"+plainPath(c.From+o.Name)); err != nil { // the answer
				if !isKnown {
					o.Marker, o.Parts = "", "open"
				}
				return ends(err)
			}
			c.moved(wire.ObjectsRemoving, part*partObjects+i+1, len(c.parts)*partObjects)
		}
		if err := c.save(part); err != nil {
			return err
		}
	}
	if refused > 0 {
		return c.endsWith(wire.Errorf(wire.CodeRemoteDenied, "%d files of %q are not in the trash", refused, c.From))
	}
	return nil
}

// endsWith is for a deletion that cannot hide the rest. The next one is another one, so this one has only what it has hidden.
func (c *relocation) endsWith(err error) error {
	for part, list := range c.parts {
		c.set(func() {
			for i := range list {
				o := &c.parts[part][i]
				all := c.servers[c.Connection].masked[c.From+o.Name]
				if n := o.behind(all); n >= 0 {
					o.Marker = all[n].marker
				} else {
					o.Version = ""
				}
			}
		})
		if saved := c.save(part); saved != nil {
			return saved
		}
	}
	for _, list := range c.parts { // if nothing was hidden, nothing is left of the deletion
		if handled(list) > 0 {
			return err
		}
	}
	return &Refused{Err: err, Lasting: true}
}

// show takes the markers of a deletion away.
func (c *relocation) show() error {
	var isThere bool
	total := 0
	c.set(func() {
		for _, list := range c.parts {
			for _, o := range list {
				total++
				isThere = isThere || o.behind(c.servers[c.Connection].masked[c.To+o.Name]) >= 0
			}
		}
	})
	if !c.Begun {
		if !isThere {
			return missing(c.To)
		}
		if err := c.begins(Counted{Objects: int64(total)}); err != nil {
			return err
		}
	}
	refused := 0
	for part, list := range c.parts {
		for i, o := range list {
			key := c.To + o.Name
			v, err := c.request("show", key)
			if err != nil {
				return err
			}
			all := v.masked[key]
			switch n := o.behind(all); {
			case n < 0:
			case v.kept[key]:
				refused++
			case v.files[key] != nil || n > 0:
				free := key
				for i := 2; len(v.objects(free, "")) > 0; i++ {
					free = fmt.Sprintf("%s (%d)", key, i)
				}
				v.files[free] = all[n].data
				v.masked[key] = slices.Delete(all, n, n+1)
			default:
				v.files[key] = all[0].data
				v.masked[key] = all[1:]
			}
			c.mu.Unlock()
			if err := c.pass(c.ctx, "after show "+c.Connection+":"+plainPath(key)); err != nil {
				return err
			}
			c.moved(wire.ObjectsRemoving, part*partObjects+i+1, total)
		}
	}
	if refused > 0 {
		return wire.Errorf(wire.CodeRemoteDenied, "the bucket does not let this key bring %q back", c.To)
	}
	return nil
}

// eraseHidden deletes for good what the markers of an entry hide.
func (f *fakeFiles) eraseHidden(ctx context.Context, connection string, e Erase, thing Erased, on Erasing, gone *int64) error {
	left, touched := 0, false
	for part := 0; ; part++ {
		list, err := thing.Hidden.Known(part)
		if err != nil {
			return err
		}
		if list == nil {
			break
		}
		for _, o := range list {
			key := thing.Hidden.Path + o.Name
			v, err := f.begin(ctx, "unlink", at(connection, key))
			if err != nil {
				return err
			}
			n := o.behind(v.masked[key])
			switch {
			case n < 0:
			case e.Ask || v.kept[key]:
				left++
			default:
				v.files[key+" hidden"] = v.masked[key][n].data // only for the checks in unlink
				f.unlink(v, key+" hidden")
				v.masked[key] = slices.Delete(v.masked[key], n, n+1)
				touched = true
				*gone++
			}
			f.mu.Unlock()
			on.Gone(*gone)
			if err := f.pass(ctx, "after unlink "+connection+":"+plainPath(key)); err != nil {
				return err
			}
		}
	}
	switch {
	case left == 0:
		on.Ended(thing.Name, false, nil)
	case !e.Ask:
		on.Ended(thing.Name, touched, wire.Errorf(wire.CodeCannotErase, "%d of them are locked", left))
	}
	return nil
}
