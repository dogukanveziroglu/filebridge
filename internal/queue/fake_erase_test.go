package queue

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// deleting is what a server does when it is asked to delete something for good.
type deleting struct {
	cannotErase bool
	// cannotYet says the same until somebody changes something on the server.
	cannotYet bool
	// hides says the same after a request that has only hidden the thing, like a bucket of which nobody may see the old versions. So
	// it is not there any more, and only the queue knows about it.
	hides bool
	// byItself says that one request deletes a whole thing, and that the server goes on with it when nobody
	// waits for the answer any more, also after a crash of the engine. Otherwise the engine deletes one
	// file after the other.
	byItself bool
	// together says that it can only delete a whole folder of the trash.
	together bool
	// tells says that a call that has ended early names the things that it has not begun with.
	tells bool
	// scatters says that a folder gets a name of the engine before anything in it is deleted.
	scatters bool
	keeps    error         // why a thing has to stay, although somebody has begun with it
	isWhole  bool          // whether it says of everything that is still there that nothing of it is gone
	takes    time.Duration // for each file and folder
	// stuck are files that nobody can delete, and disks the folders in which one is mounted.
	stuck, disks map[string]bool
	// busy are the folders of the trash in which the server is at work.
	busy map[string]bool
}

// inside returns a thing and everything in it, the deepest first. It does not follow links.
func (v *server) inside(path string) (all []string) {
	for _, paths := range []func(func(string) bool){keys(v.files), keys(v.folders), keys(v.others), keys(v.links)} {
		for other := range paths {
			if other == path || strings.HasPrefix(other, path+"/") {
				all = append(all, other)
			}
		}
	}
	slices.Sort(all)
	slices.Reverse(all)
	return slices.Compact(all)
}

// unlink deletes one file, link or empty folder. The caller holds the lock.
func (f *fakeFiles) unlink(v *server, path string) {
	if d := v.files[path]; d != nil {
		if f.wished != nil && !f.wished[d] {
			f.broken = append(f.broken, fmt.Sprintf("nobody wanted %q to be deleted, which was at %s", d.text, path))
		}
		if f.mayGo != nil {
			if why := f.mayGo(v, path); why != "" {
				f.broken = append(f.broken, fmt.Sprintf("%q was deleted, which was at %s: %s", d.text, path, why))
			}
		}
		if f.erased == nil {
			f.erased = map[*data]bool{}
		}
		f.erased[d] = true
	}
	delete(v.files, path)
	delete(v.folders, path)
	delete(v.others, path)
	delete(v.links, path)
	delete(v.stamps, path)
}

// Erase implements Files.
func (f *fakeFiles) Erase(ctx context.Context, e Erase, on Erasing) error {
	at := f.real(e.Folder)
	name := "erase"
	if e.Ask {
		name = "ask"
	}
	leave, err := f.alone(ctx, "erase "+at.Connection+":"+key(at.Path, true))
	if err != nil {
		return err
	}
	defer leave()
	v, err := f.begin(ctx, name, at)
	if err != nil {
		return err
	}
	f.checkErase(e)
	folder := v.actual(at.Path)
	switch {
	case v.busy[folder]: // since the last start of the engine, or before
		err = wire.Errorf(wire.CodeRemoteTimeout, "%w", ErrAtWork)
	case !v.folders[folder] && v.storing.way == "" && !v.hides: // object stores have names and no folders
		err = missing(folder)
	case v.cannotErase:
		err = wire.Errorf(wire.CodeCannotErase, "not over this connection")
	case v.cannotYet:
		err = wire.Errorf(wire.CodeCannotErase, "%w", AfterAChange{errors.New("not with these rights")})
	}
	f.mu.Unlock()
	if err != nil {
		return cmp.Or(f.pass(ctx, "after "+name+" "+at.Connection+":"+plainPath(at.Path)), err)
	}
	var gone int64
	for i, thing := range e.Things {
		path := folder + "/" + thing.Name
		if thing.Hidden != nil {
			if err := f.eraseHidden(ctx, at.Connection, e, thing, on, &gone); err != nil {
				return err
			}
			continue
		}
		if err := f.eraseThing(ctx, v, wire.Location{Connection: at.Connection, Path: folder}, path, e, thing, on, &gone); err != nil {
			if v.tells {
				for _, other := range e.Things[i+1:] {
					on.Ended(other.Name, false, err)
				}
			}
			return err
		}
	}
	return f.pass(ctx, "after "+name+" "+at.Connection+":"+plainPath(at.Path))
}

// checkErase notes what the queue must not ask for. The caller holds the lock.
func (f *fakeFiles) checkErase(e Erase) {
	seen := map[string]bool{}
	for _, thing := range e.Things {
		if seen[thing.Name] || thing.Name == "" || strings.Contains(thing.Name, "/") || thing.ID == "" {
			f.broken = append(f.broken, fmt.Sprintf("%+v cannot be deleted", thing))
		}
		seen[thing.Name] = true
	}
	if !isOperation(e.Folder.Path) || !strings.HasSuffix(e.Folder.Path, e.Operation) || !operation.MatchString(e.Operation) {
		f.broken = append(f.broken, fmt.Sprintf("%s is not the folder of %q", e.Folder.Path, e.Operation))
	}
	if len(e.Things) == 0 && !e.Ask {
		f.broken = append(f.broken, "nothing is to be deleted in "+e.Folder.Path)
	}
}

func (f *fakeFiles) eraseThing(ctx context.Context, v *server, at wire.Location, path string, e Erase, thing Erased, on Erasing, gone *int64) error {
	call := at.Connection + ":" + plainPath(path)
	if _, err := f.goOn(ctx, "lstat "+call, at); err != nil {
		return err
	}
	if partial := partialOf(at.Path+"/"+thing.Name, thing.ID); v.scatters && v.folders[partial] {
		if _, isBoth := v.entry(path); isBoth {
			f.broken = append(f.broken, "something new is at "+path)
		}
		path = partial
	}
	found, isThere := v.entry(path)
	isLink := found.Kind == wire.Link || v.links[path] != ""
	links := map[string]bool{}
	for _, holds := range thing.Holds {
		if !isOperation(holds) {
			f.broken = append(f.broken, "nothing can be in the trash at "+holds)
		}
		for ; holds != "" && !e.Ask; holds, _ = split(holds) {
			links[holds] = v.links[path+"/"+holds] != ""
		}
		links[""] = isLink && !e.Ask
	}
	f.mu.Unlock()
	for link, isOne := range links {
		if !isOne {
			continue
		}
		if err := on.Link(thing.Name, link); err != nil {
			return err
		}
	}
	f.mu.Lock()
	all := v.inside(path)
	var refused error
	isHidden := v.hides && (isThere || thing.CanBeHidden)
	switch {
	case isHidden && !e.Ask:
		for _, path := range all {
			f.unlink(v, path)
		}
		refused = wire.Errorf(wire.CodeCannotErase, "%w", AfterAChange{errors.New("nobody can see whether it is gone")})
	case !isThere || e.Ask:
	case isLink && !v.names.ListsLinks:
	case thing.Kind != "" && thing.Kind != found.Kind,
		found.Kind == wire.File && thing.Size != nil && *thing.Size != *found.Size,
		found.Kind == wire.File && thing.MTime != nil && !isSameTime(*thing.MTime, *found.MTime):
		refused = wire.Errorf(wire.CodeChanged, "something else is there")
	case v.keeps != nil:
		refused = v.keeps
	case slices.ContainsFunc(all, func(path string) bool { return v.disks[path] }):
		refused = wire.Errorf(wire.CodeInUse, "a disk is mounted in it")
	case v.together && !(e.Whole && v.hasOnly(at.Path, e.Things)):
		refused = wire.Errorf(wire.CodeCannotErase, "only together with everything beside it")
	}
	takes, byItself := v.takes, v.byItself
	if refused == nil && !e.Ask {
		switch {
		case v.together:
			all = slices.DeleteFunc(v.inside(at.Path), func(path string) bool { return path == at.Path })
		case v.scatters && v.folders[path] && path == at.Path+"/"+thing.Name:
			v.rename(path, partialOf(path, thing.ID))
			path = partialOf(path, thing.ID)
			all = v.inside(path)
		}
	}
	f.mu.Unlock()
	switch {
	case refused != nil:
		var err error
		if isHidden { // somebody can stop the transfer while the engine tries to show the thing again, and hears of it all the same
			err = f.pass(ctx, "show "+call)
		}
		on.Ended(thing.Name, isHidden, refused)
		return err
	case e.Ask && (isThere || isHidden):
		if v.isWhole {
			on.Ended(thing.Name, false, Whole{errors.New("nothing was done with it")})
		}
		return nil
	}

	var stuck int64
	var err error
	if byItself && len(all) > 0 {
		err = f.deleteByItself(ctx, v, at.Path, all, takes)
		*gone++
		on.Gone(*gone)
	} else {
		stuck, err = f.deleteAll(ctx, v, at, all, takes, on, gone)
	}
	if err != nil {
		return err
	}
	if stuck > 0 {
		on.Ended(thing.Name, int(stuck) < len(all), wire.Errorf(wire.CodeRemoteDenied, "%d of its files and folders could not be deleted", stuck))
		return nil
	}
	// The look at the folder comes last: without its disk, everything seems to be gone.
	if _, err := f.goOn(ctx, "proof "+call, at); err != nil {
		return err
	}
	_, isStillThere := v.entry(path)
	hasFolder := v.folders[at.Path] || v.storing.way != ""
	f.mu.Unlock()
	switch {
	case !hasFolder && !v.hides:
		return missing(at.Path)
	case isStillThere:
		return wire.Errorf(wire.CodeRemoteError, "it is still there")
	}
	on.Ended(thing.Name, false, nil)
	return nil
}

// partialOf is the name that the engine gives a folder in the trash before it deletes anything in it.
func partialOf(place, id string) string {
	folder, _ := split(place)
	return join(folder, "fb-"+id+".partial")
}

// hasOnly reports whether nothing but these things is in a folder.
func (v *server) hasOnly(folder string, things []Erased) bool {
	return !slices.ContainsFunc(v.inside(folder), func(path string) bool {
		name, _, _ := strings.Cut(strings.TrimPrefix(path, folder+"/"), "/")
		return path != folder && !slices.ContainsFunc(things, func(thing Erased) bool { return thing.Name == name })
	})
}

// deleteAll deletes one file after the other, and leaves those alone that nobody can delete.
func (f *fakeFiles) deleteAll(ctx context.Context, v *server, at wire.Location, all []string, takes time.Duration, on Erasing, gone *int64) (stuck int64, err error) {
	for _, path := range all {
		if takes > 0 {
			select {
			case <-time.After(takes):
			case <-ctx.Done():
				return 0, wire.Errorf(wire.CodeRemoteTimeout, "%w", ctx.Err())
			}
		}
		call := fmt.Sprintf("unlink %s:%s", at.Connection, plainPath(path))
		if _, err := f.goOn(ctx, call, at); err != nil {
			return 0, err
		}
		isStuck := v.stuck[path] || len(v.inside(path)) > 1
		if !isStuck {
			f.unlink(v, path)
		}
		f.mu.Unlock()
		if isStuck {
			stuck++
			continue
		}
		if err := f.pass(ctx, "after "+call); err != nil {
			return 0, err
		}
		*gone++
		on.Gone(*gone)
	}
	return stuck, nil
}

// deleteByItself is one request. Whatever becomes of the engine, the server does it.
func (f *fakeFiles) deleteByItself(ctx context.Context, v *server, folder string, all []string, takes time.Duration) error {
	ended := make(chan struct{})
	// The server has opened the folder, and goes on in it also if that gets another place.
	open := map[*data]bool{}
	f.set(func() {
		if v.busy == nil {
			v.busy = map[string]bool{}
		}
		v.busy[folder] = true
		for _, path := range all {
			if d := v.files[path]; d != nil {
				open[d] = true
			}
		}
	})
	go func() {
		defer close(ended)
		for _, path := range all {
			time.Sleep(takes)
			f.set(func() {
				for other, d := range v.files {
					if open[d] {
						delete(open, d)
						f.unlink(v, other)
						return
					}
				}
				f.unlink(v, path)
			})
		}
		f.set(func() {
			for _, path := range all {
				f.unlink(v, path)
			}
			delete(v.busy, folder)
		})
	}()
	select {
	case <-ended:
		return nil
	case <-ctx.Done():
		return wire.Errorf(wire.CodeRemoteTimeout, "%w", ctx.Err())
	}
}

// checkMove notes a move of something that a server is just deleting. The caller holds the lock.
func (f *fakeFiles) checkMove(v *server, places ...string) {
	for _, path := range places {
		for folder := range v.busy {
			if within(path, folder, true) || within(folder, path, true) {
				f.broken = append(f.broken, fmt.Sprintf("%s is moved while the server deletes in %s", path, folder))
			}
		}
	}
}

func execute(statement string) func(*sql.Tx) error {
	return func(tx *sql.Tx) error { return exec(tx, sqlf(statement)) }
}
