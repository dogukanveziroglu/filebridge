package engine

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/api"
	"github.com/dogukanveziroglu/filebridge/internal/connection"
	"github.com/dogukanveziroglu/filebridge/internal/jobs"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file joins the comparison of folders to the rest of the engine. See docs/design/sync.md.

// openJobs goes on with the runs that the last engine has left. It comes after the queue, and nothing of a run is at work before.
func (c *realCore) openJobs(logger *slog.Logger) (err error) {
	files := compared{through: c.files, connections: c.Service, table: &mountTable{}}
	c.jobs, err = jobs.Open(context.Background(), jobs.Config{DB: c.db, Files: files, Queue: c.queue, Logger: logger, Now: time.Now})
	return err
}

// Jobs returns the jobs for the API.
func (c *realCore) Jobs() api.Jobs { return comparisons{c.jobs, c} }

// comparisons are the jobs for the API. The service itself does not know who deletes a connection.
type comparisons struct {
	*jobs.Service
	core *realCore
}

// Add implements api.Jobs. No connection is deleted while a job begins to use it. It asks a server, and has at most some seconds for that.
func (c comparisons) Add(ctx context.Context, n wire.NewJob) (wire.Job, error) {
	c.core.using.RLock()
	defer c.core.using.RUnlock()
	return c.Service.Add(ctx, n)
}

// Compare implements api.Jobs, like Add: nobody waits with the deletion of a connection for a comparison that nobody has saved, until it has a run.
func (c comparisons) Compare(ctx context.Context, job string, unseen bool) (wire.Run, error) {
	c.core.using.RLock()
	defer c.core.using.RUnlock()
	run, err := c.Service.Compare(ctx, job, unseen)
	if err != nil {
		return run, err
	}
	if of, err := c.Job(ctx, run.Job); err == nil {
		c.core.uses.now(of.A.Connection, of.B.Connection)
	}
	return run, nil
}

// compared implements connection.Service.Compared.
func (c *realCore) compared(ctx context.Context, id string) (ids []string, run string, err error) {
	saved, others, runs, err := c.jobs.Uses(ctx, id)
	if len(runs) > 0 {
		run = runs[0]
	}
	return append(saved, others...), run, err
}

// notCompared returns in_use as long as a saved job has a side in a connection, or a run is open that has one. Comparisons that nobody has saved are in
// nobody's way.
func (c *realCore) notCompared(ctx context.Context, id string) error {
	saved, _, runs, err := c.jobs.Uses(ctx, id)
	if err != nil || len(saved)+len(runs) == 0 {
		return err
	}
	details := &wire.Details{Jobs: saved}
	if len(runs) > 0 {
		details.Run = runs[0]
	}
	inUse := wire.Errorf(wire.CodeInUse, "folders of this connection are being compared, or a comparison of them waits for an answer; end that first")
	if len(saved) > 0 {
		const most = 3
		var called []string
		for _, id := range saved[:min(len(saved), most)] {
			if job, err := c.jobs.Job(ctx, id); err == nil {
				called = append(called, "“"+job.Name+"”")
			}
		}
		text, more := strings.Join(called, ", "), ""
		if len(saved) > most {
			more = " and others"
		}
		inUse = wire.Errorf(wire.CodeInUse, "this connection has a side of the job %s%s; delete that first", text, more)
		if len(saved) > 1 {
			inUse = wire.Errorf(wire.CodeInUse, "this connection has a side of the jobs %s%s; delete them first", text, more)
		}
	}
	inUse.Details = details
	return inUse
}

// isNoPart refuses a part of a run. The run itself makes them, takes their results and ends them, and nobody else may come between.
func (t *transfers) isNoPart(ctx context.Context, id string) error {
	one, err := t.behind.Get(ctx, id)
	if err != nil {
		return err
	}
	run, isPart := strings.CutPrefix(one.Origin, wire.RunOrigin)
	if !isPart {
		return nil
	}
	refused := wire.Errorf(wire.CodeInUse, "this is a part of the run %s, which compares two folders and works by itself. Pause or cancel the run in its place", run)
	refused.Details = &wire.Details{Run: run}
	return refused
}

// ofRun names the run if a part of it is in the way of something that somebody wants. Nobody finds the part in the list of the transfers, or can cancel it.
func (t *transfers) ofRun(ctx context.Context, err error) error {
	e, isWire := errors.AsType[*wire.Error](err)
	if !isWire || e.Code != wire.CodeInUse || e.Details == nil || e.Details.Transfer == "" {
		return err
	}
	one, getErr := t.behind.Get(ctx, e.Details.Transfer)
	run, isPart := strings.CutPrefix(one.Origin, wire.RunOrigin)
	if getErr != nil || !isPart {
		return err
	}
	what, _, _ := strings.Cut(e.Message, "; wait until")
	named := wire.Errorf(wire.CodeInUse, "%s; that is a part of the run %s, which compares two folders. Wait until the run has ended, or pause or cancel it", what, run)
	details := *e.Details
	details.Transfer, details.Run = "", run
	named.Details = &details
	return named
}

// SetSpeed implements api.Transfers. A limit for one part would be over with that, and the next part goes as fast as it can.
func (t *transfers) SetSpeed(ctx context.Context, id string, limit int64) (wire.Transfer, error) {
	err := t.isNoPart(ctx, id)
	if e, isWire := errors.AsType[*wire.Error](err); isWire && e.Code == wire.CodeInUse {
		refused := wire.Errorf(wire.CodeInUse, "this is a part of the run %s, which compares two folders and works by itself. Set the limits for all transfers in its place", e.Details.Run)
		refused.Details, err = e.Details, refused
	}
	if err != nil {
		return wire.Transfer{}, err
	}
	return t.Service.SetSpeed(ctx, id, limit)
}

// Pause implements api.Transfers.
func (t *transfers) Pause(ctx context.Context, id string) (wire.Transfer, error) {
	if err := t.isNoPart(ctx, id); err != nil {
		return wire.Transfer{}, err
	}
	return t.Service.Pause(ctx, id)
}

// Resume implements api.Transfers.
func (t *transfers) Resume(ctx context.Context, id string) (wire.Transfer, error) {
	if err := t.isNoPart(ctx, id); err != nil {
		return wire.Transfer{}, err
	}
	return t.Service.Resume(ctx, id)
}

// Cancel implements api.Transfers.
func (t *transfers) Cancel(ctx context.Context, id string) (wire.Transfer, error) {
	if err := t.isNoPart(ctx, id); err != nil {
		return wire.Transfer{}, err
	}
	return t.Service.Cancel(ctx, id)
}

// Remove implements api.Transfers.
func (t *transfers) Remove(ctx context.Context, id string) error {
	if err := t.isNoPart(ctx, id); err != nil {
		return err
	}
	return t.Service.Remove(ctx, id)
}

var _ jobs.Files = compared{}

// compared are the files as a run sees them.
type compared struct {
	*through
	connections *connection.Service
	table       *mountTable
}

// Lists implements jobs.Files. If an option allows only so many connections, one list at a time leaves the others for the transfers and the volumes.
func (c compared) Lists(at wire.Location) (server string, most int) {
	room := c.Room(at)
	if room.IsLimited {
		return room.Connection, 1
	}
	return room.Connection, max(1, room.Lists)
}

// Paths implements queue.Places. A side is a folder, so if the last name of its path is a link, it is what that leads to. For the queue, such a thing goes
// as a link.
func (c compared) Paths(things ...wire.Location) map[wire.Location][]wire.Location {
	all := c.through.Paths(things...)
	for _, at := range things {
		all[at] = append(all[at], c.Real(at)...)
	}
	return all
}

// MayBeSide implements jobs.Files. A path can lead to one place in many ways: through links, through connections that are built on others, with the short
// names of Windows, and to a disk that is mounted twice. So it is looked at as each of the servers has it, and on this computer without links.
func (c compared) MayBeSide(ctx context.Context, at wire.Location, isChanged bool) error {
	refuse := func(format string, args ...any) error { return wire.Errorf(wire.CodeBadRequest, format, args...) }
	if err := checkPath("path", at.Path); err != nil {
		return err
	}
	known, err := c.connections.Get(at.Connection)
	if err == nil {
		err = checkFiles("path", known)
	}
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*c.own.patience) // a disk can have to wake up, and a dead mount never answers
	defer cancel()

	found, err := c.findShown(ctx, at.Connection, at.Path)
	if off, ok := errors.AsType[inVolume](err); ok {
		return off.err
	} else if err != nil {
		return err
	}
	if one, ok := found[at.Path]; ok {
		label := one.volume.Name
		if server, err := c.connections.Get(one.volume.Connection); err == nil {
			label = server.Label
		}
		return refuse("This %s shows “%s”. Choose a folder of the connection “%s” in its place, so that filebridge asks the server itself.", thingAt(one.volume), one.volume.Name, label)
	}

	p, err := c.Below(ctx, at, wire.Folder)
	switch {
	case err != nil:
		return err
	case p.Parts != nil:
		return refuse("this connection shows several folders side by side, and nothing can be beside them; choose one of them")
	}
	place, err := c.own.runtime.OnDrive(p.Location)
	switch {
	case err != nil:
		return p.Error(err)
	case place.IsList():
		return refuse("only drives can be there; choose a folder on one of them")
	case isChanged && c.isListOfShares(p.Location):
		return refuse("this is the list of all shares or buckets of a server, and nothing can be made or deleted there; choose one of them")
	}
	// The root of a connection can be in a trash, too, and on this computer a link can lead there.
	seen := append(c.Covers(at, wire.Folder), at)
	for _, one := range slices.Concat(seen, c.Paths(at)[at]) {
		whole := one.Path
		if server, err := c.own.store.Connection(one.Connection); err == nil && one.Connection != wire.LocalID {
			whole = server.Root + "/" + whole
		}
		if isReserved(filepath.ToSlash(whole)) {
			return refuse("%q is in a trash of filebridge, or in a copy that is not complete, so nothing is compared there", at.Path)
		}
	}
	if err := c.own.mayBeSide(ctx, c.table.get(), p.Location, isChanged); err != nil {
		return p.Error(err)
	}
	if isChanged {
		return c.past("", at, wire.Folder)
	}
	return nil
}

// isListOfShares reports whether a place is the root of a server that has shares or buckets there. Only the server makes and deletes these.
func (c compared) isListOfShares(at wire.Location) bool {
	server, err := c.own.store.Connection(at.Connection)
	return err == nil && (server.Type == "smb" || slices.Contains(chargingStores, server.Type)) && strings.Trim(server.Root+"/"+at.Path, "/") == ""
}

// mayBeSide is MayBeSide for a place on this computer, and says nothing about any other.
func (o *ownFiles) mayBeSide(ctx context.Context, disks []mount, at wire.Location, isChanged bool) error {
	return o.onDisk(ctx, at.Connection, []string{at.Path}, func(_ context.Context, now *places, names []string) error {
		if err := now.mayUse(names[0]); err != nil {
			return err
		}
		here, rest := follow(names[0], func(fs.FileInfo) {})
		switch {
		case isOfSystem(disks, here):
			return wire.Errorf(wire.CodeBadRequest, "%q only shows what the system does, and has no files, so nothing is compared there", asWritten(names[0]))
		case o.isIncoming(names[0]):
			return wire.Errorf(wire.CodeBadRequest, "%q is the folder for files that a page hands over, or in it, and what is there is deleted afterwards; choose another folder", asWritten(names[0]))
		case !isChanged || rest != "":
			return nil
		}
		around := func(what string) error {
			return wire.Errorf(wire.CodeBadRequest, "a job cannot change %q, because it has, or leads to, %s. Choose another folder, or one in it", asWritten(names[0]), what)
		}
		for _, way := range now.ways { // the beginning of a disk is no step of any
			if real, rest := follow(way.path, func(fs.FileInfo) {}); way.to != homeFolder && isWithin(filepath.Join(real, rest), here) {
				return around(way.to)
			}
		}
		info, err := os.Lstat(here)
		if err != nil {
			return err
		}
		for _, step := range now.needed() {
			if step.to != homeFolder && os.SameFile(info, step.info) {
				return around(step.to)
			}
		}
		return nil
	})
}

// KeepsOut implements jobs.Files. A folder can have 300,000 names, and there are only a few things that no run reads. So it finds these, and then looks
// which of them have one of the names.
func (c compared) KeepsOut(ctx context.Context, folder wire.Location, all []string) (map[string]string, error) {
	p, err := c.Below(ctx, folder, wire.Folder)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	if p.Parts != nil { // each can be somewhere else
		for _, name := range all {
			part := wire.Location{Connection: folder.Connection, Path: below(folder.Path, name)}
			err := c.MayBeSide(ctx, part, false)
			if e, ok := errors.AsType[*wire.Error](err); ok && e.Code == wire.CodeBadRequest {
				out[name] = e.Message
			} else if err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	places, isRead := c.own.readBelow(p.Connection, p.Path)
	if !isRead {
		places = []wire.Location{p.Location}
	}
	for _, at := range places {
		if !c.own.IsLocal(at) {
			continue
		}
		kept, everything, err := c.own.keepsOut(ctx, c.table.get(), at)
		if err != nil {
			return nil, p.Error(err)
		}
		if everything != "" {
			for _, name := range all {
				out[name] = p.Text(everything)
			}
			return out, nil
		}
		for name, why := range kept {
			shown := name
			if !isRead {
				shown = p.Entry(wire.Entry{Name: name, Path: below(p.Path, name), Kind: wire.Folder}).Name
			}
			if slices.Contains(all, shown) {
				out[shown] = why
				continue
			}
			// The disk can write it in another way than the settings of the engine: with other cases, or the other form of a letter with an accent.
			for _, one := range all {
				if names.Key(one, true) == names.Key(shown, true) {
					out[one] = why
				}
			}
		}
	}
	return out, nil
}

// keepsOut returns what is in a folder of this computer and is read by no run, by its name in the lists, or a reason that holds for everything there.
func (o *ownFiles) keepsOut(ctx context.Context, disks []mount, folder wire.Location) (kept map[string]string, everything string, err error) {
	type answer struct {
		kept       map[string]string
		everything string
	}
	found := make(chan answer, 1) // after an error, the function can still be running
	err = o.named(ctx, folder.Connection, []string{folder.Path}, func(_ context.Context, names []string) error {
		if refused, ok := errors.AsType[inVolume](o.shown.has(names)); ok { // somebody has mounted it since the list was made
			found <- answer{everything: refused.err.Message}
			return nil
		}
		here, rest := follow(names[0], func(fs.FileInfo) {})
		if rest != "" {
			return nil // it has gone meanwhile
		}
		if isOfSystem(disks, here) {
			found <- answer{everything: "it only shows what the system does"}
			return nil
		}
		now, err := o.look()
		if err != nil {
			return err
		}
		kept, err := o.keptIn(now, disks, here)
		if err == nil {
			found <- answer{kept: kept}
		}
		return err
	})
	select {
	case a := <-found:
		return a.kept, a.everything, nil
	default:
		return nil, "", err
	}
}

// keptIn is keepsOut for the full path of a folder without links.
func (o *ownFiles) keptIn(now *places, disks []mount, here string) (map[string]string, error) {
	info, err := os.Stat(here)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	kept := map[string]string{}
	keep := func(path, why string) { // only if it is right in this folder, whatever way leads there
		around := filepath.Dir(path)
		other, err := os.Stat(around)
		if around == here || err == nil && os.SameFile(info, other) {
			kept[rcl.NameFromDisk(filepath.Base(path))] = why
		}
	}
	const ofEngine = "it belongs to the engine of filebridge itself"
	hasMoved := false
	for _, p := range now.own {
		real, rest := follow(p.path, func(fs.FileInfo) {})
		keep(p.path, ofEngine)
		keep(filepath.Join(real, rest), ofEngine)
		if rest == "" {
			for _, other := range otherPaths(disks, real) {
				keep(other, ofEngine)
			}
		}
		hasMoved = hasMoved || p.first != nil && (p.now == nil || !os.SameFile(p.now, p.first))
	}
	if hasMoved { // another program can have given one of them another name while the engine runs
		all, err := os.ReadDir(here)
		if err != nil {
			return nil, err
		}
		for _, entry := range all {
			if is, err := entry.Info(); err == nil && slices.ContainsFunc(now.own, func(p place) bool { return p.is(is) }) {
				kept[rcl.NameFromDisk(entry.Name())] = ofEngine
			}
		}
	}
	if o.incoming != "" {
		keep(o.incoming, "it is for files that a page hands over, and they are deleted afterwards")
	}
	for _, m := range disks {
		if filepath.Dir(m.at) == here && m.at != here && isOfSystem(disks, m.at) {
			kept[rcl.NameFromDisk(filepath.Base(m.at))] = "it only shows what the system does"
		}
	}
	volumes, behind := o.shown.all(), o.shown.behind()
	if volumes == nil || behind == nil {
		return kept, nil
	}
	all, err := volumes.List(context.Background()) // asks nobody
	for _, one := range all {
		name := filepath.Base(one.Place)
		if v, _, ok := behind(filepath.Join(here, name)); ok {
			kept[rcl.NameFromDisk(name)] = "“" + v.Name + "” is a server that filebridge shows there, so its files are compared only through its connection"
		}
	}
	return kept, err
}

// Disks implements queue.Files. What a volume shows is at a server, so it is no disk that could be missing. On Linux, the table of mounts says that by
// itself, see rcl.
func (c compared) Disks(ctx context.Context, at wire.Location) ([]queue.Disk, error) {
	disks, err := c.through.Disks(ctx, at)
	if err != nil || len(disks) < 2 {
		return disks, err
	}
	var paths []string
	for _, disk := range disks {
		if disk.Inside != "" {
			paths = append(paths, below(at.Path, disk.Inside))
		}
	}
	found, err := c.findShown(ctx, at.Connection, paths...)
	if isInVolume(err) { // one is off, and another one can be on all the same
		found, err = map[string]turned{}, nil
		for _, path := range paths {
			one, oneErr := c.findShown(ctx, at.Connection, path)
			if shown, ok := one[path]; ok || isInVolume(oneErr) {
				found[path] = shown
			} else if oneErr != nil {
				return nil, oneErr
			}
		}
	}
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(disks, func(disk queue.Disk) bool {
		_, isVolume := found[below(at.Path, disk.Inside)]
		return disk.Inside != "" && isVolume
	}), nil
}

// User implements jobs.Files. It goes by the connections whose files these are, and not by a server that is only on the way there.
func (c compared) User(at wire.Location) (string, error) {
	ids, err := c.Passes(context.Background(), at)
	if err != nil {
		return "", err
	}
	for _, place := range c.Covers(at, wire.Folder) { // of a union, for example, whose folders can be on several servers
		ids = append(ids, place.Connection)
	}
	slices.Sort(ids)
	var users []string
	for _, id := range slices.Compact(ids) {
		if id == wire.LocalID {
			continue
		}
		one, err := c.own.store.Connection(id)
		if err != nil {
			return "", err
		}
		if user := c.connections.User(one); user != "" {
			users = append(users, user)
		}
	}
	return strings.Join(users, ", "), nil
}
