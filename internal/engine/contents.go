package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/api"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/preview"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/transfer"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file shows what is in a file and what is known about it. See docs/design/browser.md, section 3, "Details and preview". It changes nothing,
// and what it reads is kept only until the client has it.

const (
	// mostPictures is how many whole pictures are in memory at the same time, each with preview.MostPicture bytes at most.
	mostPictures = 2
	// placeWithin is how long a preview waits until neither a transfer nor a program needs the connection.
	placeWithin = 30 * time.Second
	// placePause is how often it looks for that, and as long as it reads, whether somebody needs the connection now.
	placePause = 200 * time.Millisecond
)

// contents implements api.Contents.
type contents struct {
	core *realCore
	*glances
}

// glances has the turns of those who only look into a file.
type glances struct {
	pictures chan struct{}

	mu    sync.Mutex
	turns map[string]chan struct{} // by the connection that has the files: one looks at a time, and beside it one reads a whole file for its checksum
}

func newGlances() *glances {
	return &glances{pictures: make(chan struct{}, mostPictures), turns: map[string]chan struct{}{}}
}

// Contents implements core.
func (c *realCore) Contents() api.Contents { return contents{c, c.glances} }

// take waits for a turn, and returns how to give it back.
func take(ctx context.Context, turns chan struct{}) (leave func(), err error) {
	select {
	case turns <- struct{}{}:
		return func() { <-turns }, nil
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

func (g *glances) at(connection string) chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.turns[connection] == nil {
		g.turns[connection] = make(chan struct{}, 1)
	}
	return g.turns[connection]
}

// errAgain is about a file that nobody has read on for so long that its connection went to somebody else.
var errAgain = wire.Errorf(wire.CodeInUse, "the file was not read in time, because other previews were still on their way to the page; try again")

// asGuest calls do when nobody else needs the connection to a place, and once more if somebody did meanwhile. leave is closed then, and do has
// to give its connection back and to return an error.
func (c contents) asGuest(ctx context.Context, at wire.Location, what string, do func(leave <-chan struct{}) error) error {
	room := c.core.files.Room(at)
	done, err := take(ctx, c.at(what+" "+room.Connection))
	if err != nil {
		return err
	}
	defer done()
	for until := time.Now().Add(placeWithin); ; {
		if guest := c.core.guestAt(at); guest != nil {
			staying, stop := context.WithCancel(ctx)
			go c.core.watches(staying, at, guest, stop)
			err := do(staying.Done())
			isSentAway := staying.Err() != nil && ctx.Err() == nil
			stop()
			guest.Ends()
			isAgain := errors.Is(err, errAgain)
			if err == nil || !isSentAway && !isAgain || isAgain && !time.Now().Before(until) {
				return err
			}
		}
		if !time.Now().Before(until) {
			return wire.Errorf(wire.CodeInUse, "transfers or programs use all connections to %s now, and they go first; try again when they are done", c.core.runtime.Named(room.Connection))
		}
		select {
		case <-time.After(placePause):
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
}

// guestAt returns a place at the connection, or nil if somebody else needs it.
func (c *realCore) guestAt(at wire.Location) *volume.Guest {
	if c.isFull(at, 1) {
		return nil
	}
	return c.volumes.Guest(at)
}

// isFull reports whether more calls want to go to a server than an option of its connection allows, with some more.
func (c *realCore) isFull(at wire.Location, more int) bool {
	room := c.files.Room(at)
	return room.IsLimited && c.volumes.Used(at)+c.queue.Busy(room.Connection)+more > room.Most
}

// watches calls stop when somebody else needs the place of a guest.
func (c *realCore) watches(ctx context.Context, at wire.Location, guest *volume.Guest, stop func()) {
	ticker := time.NewTicker(placePause)
	defer ticker.Stop()
	for !c.isFull(at, 0) {
		select {
		case <-ticker.C:
			continue
		case <-guest.Leave():
		case <-ctx.Done():
		}
		break
	}
	stop()
}

// endsWith returns a context that ends with ctx, or as soon as one of two others does.
func endsWith(ctx context.Context, leave, gone <-chan struct{}) (context.Context, context.CancelFunc) {
	ctx, stop := context.WithCancel(ctx)
	go func() {
		select {
		case <-leave:
			stop()
		case <-gone:
			stop()
		case <-ctx.Done():
		}
	}()
	return ctx, stop
}

// placeOf returns the place at a server of what a client names. In a volume, that is the one in its connection.
func (c contents) placeOf(ctx context.Context, asked wire.Location) (wire.Location, error) {
	known, err := c.core.Get(asked.Connection)
	if err == nil {
		err = checkFiles("path", known)
	}
	if err == nil {
		err = checkFolder("path", asked.Path)
	}
	if err != nil {
		return asked, err
	}
	found, err := c.core.findSoon(ctx, asked.Connection, asked.Path)
	if one, ok := found[asked.Path]; ok {
		asked, err = c.core.exact(ctx, one)
	}
	return asked, wire.AboutField(err, "path")
}

// file returns the place of a file, and its version as the client has seen it. Without one, the server is asked for that of now.
func (c contents) file(ctx context.Context, asked wire.Location, seen wire.Seen) (wire.Location, wire.Entry, error) {
	at, err := c.placeOf(ctx, asked)
	if err == nil && at.Path == "" {
		err = wire.Errorf(wire.CodeBadRequest, "this is a whole connection; choose a file in it").WithField("path")
	}
	if err != nil {
		return at, wire.Entry{}, err
	}
	if seen.Size != nil {
		return at, wire.Entry{Name: lastName(at.Path), Path: at.Path, Kind: wire.File, Size: seen.Size, MTime: seen.MTime}, nil
	}
	info, err := c.ask(ctx, at, "")
	if err == nil && info.Kind != wire.File {
		err = wire.Errorf(wire.CodeBadRequest, "%q is no file that anybody can read", asked.Path).WithField("path")
	}
	return at, info.Entry, err
}

// ask is through.Info behind the gate of the server. In an object store, a list of the folder can be long, so something without a kind is first
// taken for a file there.
func (c contents) ask(ctx context.Context, at wire.Location, kind wire.EntryKind) (wire.Info, error) {
	var mu sync.Mutex
	var info wire.Info
	err := c.core.queue.Ask(ctx, at, func(ctx context.Context) error {
		found, err := wire.Info{}, error(nil)
		if server, _, serverErr := c.core.serverOf(ctx, at); kind == "" && at.Path != "" && serverErr == nil && server.Counts {
			if found, err = c.core.files.Info(ctx, at, wire.File); wire.CodeOf(err) == wire.CodePathNotFound || wire.CodeOf(err) == wire.CodeRemoteError {
				found, err = c.core.files.Info(ctx, at, wire.Folder)
			}
		} else {
			found, err = c.core.files.Info(ctx, at, kind)
		}
		mu.Lock()
		defer mu.Unlock()
		info = found
		return err
	})
	mu.Lock()
	defer mu.Unlock()
	return info, err
}

// inHand is a file from which somebody reads.
type inHand struct {
	volume.Stream
	now wire.Entry
}

// open is through.Open behind the gate of the server. The call can go on when nobody waits for it any more, and then nobody gets the stream.
func (c contents) open(ctx context.Context, at wire.Location, seen wire.Entry, from int64) (*inHand, error) {
	var mu sync.Mutex
	var found *inHand
	isOver, gone := false, ctx.Done()
	err := c.core.queue.Ask(ctx, at, func(ctx context.Context) error {
		ctx, stop := endsWith(ctx, gone, nil)
		defer stop() // the stream lives on without it
		s, now, err := c.core.files.Open(ctx, at, seen, from)
		if err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		if isOver || found != nil {
			_ = s.Close()
		} else {
			found = &inHand{s, now}
		}
		return nil
	})
	mu.Lock()
	defer mu.Unlock()
	if isOver = true; err != nil && found != nil {
		_ = found.Close()
	}
	return found, err
}

// read calls take with a file that is open at a position, and with a context that ends when take has to stop: when the client has gone, or when
// somebody else needs the connection. That is free again when read returns.
func (c contents) read(ctx context.Context, at wire.Location, seen wire.Entry, from int64, take func(ctx context.Context, f *inHand) error) error {
	return c.asGuest(ctx, at, "look", func(leave <-chan struct{}) error {
		opening, stop := endsWith(ctx, leave, nil)
		defer stop()
		f, err := c.open(opening, at, seen, from)
		if err != nil {
			return err
		}
		defer func() {
			_ = f.Close()
			<-f.Rests()
		}()
		defer context.AfterFunc(opening, func() { _ = f.Close() })()
		if err = take(opening, f); err != nil && ctx.Err() != nil {
			err = context.Cause(ctx)
		} else if errors.Is(err, volume.ErrRests) {
			err = errAgain
		}
		return err
	})
}

// Preview implements api.Contents.
func (c contents) Preview(ctx context.Context, asked wire.Location, seen wire.Seen, version string, send func(wire.Preview, []byte)) error {
	room := &pictureRoom{turns: c.pictures}
	defer room.ends() // after the client has it
	var shown wire.Preview
	var content []byte
	var err error
	if version != "" {
		shown, content, err = c.previewVersion(ctx, asked, version, room)
	} else {
		var at wire.Location
		var file wire.Entry
		if at, file, err = c.file(ctx, asked, seen); err == nil {
			shown, content, err = c.previewFile(ctx, at, file, room)
		}
	}
	if err != nil {
		return err
	}
	shown.Bytes = int64(len(content))
	send(shown, content)
	return nil
}

// pictureRoom is the room for one whole picture in memory. It is taken only when a server has begun to send one, so nobody waits for a silent one.
type pictureRoom struct {
	turns chan struct{}
	leave func()
}

func (r *pictureRoom) take(ctx context.Context) (err error) {
	if r.leave == nil {
		r.leave, err = take(ctx, r.turns)
	}
	return err
}

func (r *pictureRoom) ends() {
	if r.leave != nil {
		r.leave()
	}
}

func (c contents) previewFile(ctx context.Context, at wire.Location, seen wire.Entry, room *pictureRoom) (shown wire.Preview, content []byte, err error) {
	if seen.Size == nil {
		return c.previewUnmeasured(ctx, at)
	}
	first := c.core.files.firstPart(ctx, at)
	err = c.read(ctx, at, seen, 0, func(ctx context.Context, f *inHand) error {
		size := *f.now.Size
		if content = make([]byte, first); size <= preview.First {
			content = make([]byte, size)
		}
		if _, err := io.ReadFull(f, content); err != nil {
			return notWhole(err)
		}
		var goesOn bool
		if shown, content, goesOn = judge(content, &size); goesOn {
			if err := room.take(ctx); err != nil {
				return err
			}
			head := content
			content = make([]byte, size)
			if _, err := io.ReadFull(f, content[copy(content, head):]); err != nil {
				return notWhole(err)
			}
			shown, content, _ = judge(content, &size)
		}
		shown.Size, shown.MTime = &size, f.now.MTime
		return nil
	})
	return shown, content, err
}

// previewUnmeasured is for a file whose size the server does not say, such as an online document. Nobody loads all of it for a glance.
func (c contents) previewUnmeasured(ctx context.Context, at wire.Location) (shown wire.Preview, content []byte, err error) {
	var now wire.Entry
	err = c.whole(ctx, at, preview.First, func(all []byte, is wire.Entry) { content, now = all, is })
	if errors.Is(err, volume.ErrTooLarge) {
		return refused("the service does not say how large this file is, and it is too large to be loaded for a preview"), nil, nil
	}
	if err != nil {
		return shown, nil, err
	}
	size := int64(len(content))
	shown, content, _ = judge(content, &size)
	shown.Size, shown.MTime = &size, now.MTime
	return shown, content, nil
}

// whole reads a file without a size, up to a number of bytes.
func (c contents) whole(ctx context.Context, at wire.Location, most int64, take func(content []byte, now wire.Entry)) error {
	return c.asGuest(ctx, at, "look", func(leave <-chan struct{}) error {
		var mu sync.Mutex
		isOver, gone := false, ctx.Done()
		err := c.core.queue.Ask(ctx, at, func(ctx context.Context) error {
			ctx, stop := endsWith(ctx, leave, gone)
			defer stop()
			content, now, err := c.core.files.Whole(ctx, at, most)
			mu.Lock()
			defer mu.Unlock()
			if err == nil && !isOver {
				take(content, now)
			}
			return err
		})
		mu.Lock()
		defer mu.Unlock()
		isOver = true
		return err
	})
}

func (c contents) previewVersion(ctx context.Context, asked wire.Location, version string, room *pictureRoom) (shown wire.Preview, content []byte, err error) {
	s := services{c.core, c.core.links}
	p, known, err := s.withVersions(ctx, asked)
	if err != nil {
		return shown, nil, err
	}
	ours, err := c.core.queue.OldVersions(ctx, p.Asked, mostVersions+1) // as many as Versions reads
	if err != nil {
		return shown, nil, err
	}
	for _, old := range ours {
		if old.ID != version {
			continue
		}
		if old.IsUnclear {
			return shown, nil, wire.Errorf(wire.CodePathNotFound, "nobody knows yet where this version is; look at the list again")
		}
		at := wire.Location{Connection: p.Asked.Connection, Path: old.Place}
		seen := wire.Entry{Name: lastName(at.Path), Path: at.Path, Kind: wire.File, Size: old.Size, MTime: old.Time}
		if old.Size == nil {
			info, err := c.ask(ctx, at, wire.File)
			if err != nil {
				return shown, nil, err
			}
			seen = info.Entry
		}
		return c.previewFile(ctx, at, seen, room)
	}
	if !canList(known) {
		return shown, nil, rcl.ErrVersionGone
	}
	return c.previewKept(ctx, p, version, room)
}

// previewKept is about a version that the service has.
func (c contents) previewKept(ctx context.Context, p lens.Place, version string, room *pictureRoom) (shown wire.Preview, content []byte, err error) {
	if err := room.take(ctx); err != nil { // the service is asked by a call that says no more until its end
		return shown, nil, err
	}
	var mu sync.Mutex
	gone := ctx.Done()
	err = c.asGuest(ctx, p.Asked, "look", func(leave <-chan struct{}) error {
		return c.core.queue.Ask(ctx, p.Asked, func(ctx context.Context) error {
			ctx, stop := endsWith(ctx, leave, gone)
			defer stop()
			found, err := c.core.versions.GlanceAt(ctx, transfer.Saving{At: p.Location, Version: version}, preview.First, func(g transfer.Glance) int64 {
				if _, _, goesOn := judge(g.Content, g.Size); goesOn {
					return preview.MostPicture
				}
				return 0
			})
			if err != nil {
				return err
			}
			mu.Lock()
			defer mu.Unlock()
			shown, content, _ = judge(found.Content, found.Size)
			shown.Size, shown.MTime = found.Size, found.Time
			return nil
		})
	})
	mu.Lock()
	defer mu.Unlock()
	if errors.Is(err, volume.ErrTooLarge) {
		return refused("the service does not say how large this version is, or it is too large to be loaded for a preview"), nil, nil
	}
	return shown, content, c.core.files.errorAt(ctx, err, p)
}

// notWhole is about a file that ends before its size.
func notWhole(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return wire.Errorf(wire.CodeChanged, "the file is shorter by now than the list has said")
	}
	return err
}

// refused is a preview without anything to see.
func refused(format string, args ...any) wire.Preview {
	return wire.Preview{Kind: wire.PreviewNothing, Whole: true, Refused: &wire.ErrorPayload{Code: wire.CodeNotSupported, Message: fmt.Sprintf(format, args...)}}
}

// judge says what can be shown of a file that begins with content, and returns the bytes for that. size is nil if nobody knows it. goesOn says that
// it is a picture that needs the rest too.
func judge(content []byte, size *int64) (shown wire.Preview, sent []byte, goesOn bool) {
	isWhole := size != nil && *size <= int64(len(content))
	found := preview.Look(content, isWhole)
	shown = wire.Preview{Kind: string(found.Kind), Format: found.Format, Width: found.Width, Height: found.Height, Moves: found.Moves, Whole: isWhole}
	refuse := func(format string, args ...any) (wire.Preview, []byte, bool) {
		none := refused(format, args...)
		none.Format, none.Width, none.Height = shown.Format, shown.Width, shown.Height
		return none, nil, false
	}
	switch {
	case len(content) == 0:
		shown.Format = ""
		return refuse("this file is empty")
	case found.Kind == preview.Text:
		text, _, _ := preview.Decode(content, isWhole)
		return shown, text, false
	case found.Kind == preview.Nothing:
		if found.Format != "" {
			return refuse("this is %s, and filebridge shows only pictures and texts", found.Format)
		}
		return refuse("filebridge does not know what this is; it is neither a PNG, JPEG, GIF or WebP picture nor a text in UTF-8 or UTF-16")
	}
	switch {
	case found.IsTooLarge():
		return refuse("this picture has %s × %s pixels, and a browser would need too much memory for it", queue.Grouped(found.Width), queue.Grouped(found.Height))
	case found.IsTooSlow():
		return refuse("this picture has so many parts that a browser would be busy with it for minutes")
	case size != nil && *size > preview.MostPicture:
		return refuse("this picture is larger than %d MB, so it was not loaded for a preview", preview.MostPicture>>20)
	case !isWhole:
		return shown, content, true
	case found.Width == 0 || found.Height == 0:
		return refuse("this file begins like a picture, but nobody can read the rest of it")
	}
	return shown, content, false
}

// mostContent is how much of a file one answer has, in bytes.
const mostContent = 4 << 20

// Content implements api.Contents.
func (c contents) Content(ctx context.Context, asked wire.Location, seen wire.Seen, from, to int64) (part wire.Content, content []byte, err error) {
	if from < 0 || to < from || to-from > mostContent {
		return part, nil, wire.Errorf(wire.CodeBadRequest, "one answer has at most %d bytes", mostContent).WithField("to")
	}
	at, file, err := c.file(ctx, asked, seen)
	if err != nil {
		return part, nil, err
	}
	if file.Size == nil {
		if from > 0 {
			return part, nil, wire.Errorf(wire.CodeBadRequest, "nobody knows the size of this file, so it is only sent from its start").WithField("from")
		}
		err = c.whole(ctx, at, mostContent, func(all []byte, now wire.Entry) {
			content, part = all, wire.Content{Size: int64(len(all)), MTime: now.MTime, To: int64(len(all))}
		})
		if errors.Is(err, volume.ErrTooLarge) {
			err = wire.Errorf(wire.CodeNotSupported, "the service does not say how large this file is; copy it to this computer first")
		}
		return part, content, err
	}
	if from > *file.Size {
		return part, nil, wire.Errorf(wire.CodeBadRequest, "the file ends before that").WithField("from")
	}
	err = c.read(ctx, at, file, from, func(_ context.Context, f *inHand) error {
		content = make([]byte, min(to, *f.now.Size)-from)
		if _, err := io.ReadFull(f, content); err != nil {
			return notWhole(err)
		}
		part = wire.Content{Size: *f.now.Size, MTime: f.now.MTime, From: from, To: from + int64(len(content))}
		return nil
	})
	return part, content, err
}

// Info implements api.Contents.
func (c contents) Info(ctx context.Context, asked wire.Location, kind wire.EntryKind) (wire.Info, error) {
	at, err := c.placeOf(ctx, asked)
	if err != nil {
		return wire.Info{}, err
	}
	known, err := c.core.Get(asked.Connection)
	if err != nil {
		return wire.Info{}, err
	}
	var info wire.Info
	if at.Path == "" {
		info.Kind = wire.Folder
	} else if info, err = c.ask(ctx, at, kind); err != nil {
		return wire.Info{}, err
	}
	info.Entry = rcl.WithPath(info.Entry, asked.Path)
	if info.Name = lastName(asked.Path); info.Name == "" {
		info.Name = known.Label
	}
	switch {
	case asked.Connection == wire.LocalID:
		info.Shown = names.OnThisComputer(asked.Path)
	case info.Shown == "":
		info.Shown = rcl.ShownPath(known.Root, asked.Path)
	}
	return info, nil
}

// Checksum implements api.Contents. It reads the whole file, so it ends if somebody else needs the connection meanwhile.
func (c contents) Checksum(ctx context.Context, asked wire.Location, seen wire.Seen) (wire.Checksum, error) {
	at, file, err := c.file(ctx, asked, seen)
	if err != nil {
		return wire.Checksum{}, err
	}
	if file.Size == nil {
		return wire.Checksum{}, wire.Errorf(wire.CodeNotSupported, "the service makes this file anew each time, so a checksum says nothing about it")
	}
	if reason := c.core.queue.Shut(at); reason != nil {
		return wire.Checksum{}, reason.AsError()
	}
	sum := ""
	err = c.asGuest(ctx, at, "sum", func(leave <-chan struct{}) error {
		staying, stop := endsWith(ctx, leave, nil)
		defer stop()
		found, err := c.core.files.SHA256(staying, at, file)
		if err == nil {
			sum = found
		}
		return err
	})
	if unreadable, ok := errors.AsType[queue.Unreadable](err); ok {
		err = unreadable.Err
	}
	return wire.Checksum{SHA256: sum}, err
}
