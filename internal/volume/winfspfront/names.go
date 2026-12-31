package winfspfront

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// knownFor is how long the names of a folder count, as with the kernel of Linux.
const knownFor = time.Second

const (
	// longest is how many letters a name can have, in UTF-16.
	longest = 255
	// longestEnding is how many of them count as the kind of a file, such as .txt.
	longestEnding = 20
)

// names are those of one folder. For Windows, two names that differ only in case are one, and a program that asks for the second one would
// get the first. So the second one is shown with a number behind it, and so is one that is too long, as far as there is room for it.
type names struct {
	all  []volume.Named          // in the order of keys
	keys []string                // the folded names. To fold them again for each comparison took a quarter of a second for 50,000 of them.
	by   map[string]volume.Named // by the folded name that programs see
	own  map[string]string       // the name that the core gives those with a number, by the folded one that programs see
	err  error                   // of the list: something in it is missing, or everything
	till time.Time
}

// isPossible reports whether Windows can have a name that is not too long. The core has changed all others, so this is only for the case that a
// name has got past that.
func isPossible(name string) bool {
	return name != "" && name != "." && name != ".." &&
		!strings.ContainsFunc(name, func(r rune) bool { return r < ' ' || strings.ContainsRune(`\/:*?"<>|`, r) })
}

func namesOf(list []volume.Named, err error, now time.Time) *names {
	some := slices.DeleteFunc(slices.Clone(list), func(item volume.Named) bool { return !isPossible(item.Name) })
	if len(some) < len(list) && err == nil { // a program that mirrors the folder must not take them for deleted
		err = wire.Errorf(wire.CodeRemoteError, "%d names in the folder cannot be shown on Windows", len(list)-len(some))
	}
	list = some
	n := &names{by: make(map[string]volume.Named, len(list)), own: map[string]string{}, err: err, till: now.Add(knownFor)}
	slices.SortFunc(list, func(a, b volume.Named) int { return cmp.Compare(a.Name, b.Name) })
	var again []volume.Named
	for _, item := range list { // all that keep their name come first, so that a number never takes one of these
		key := folded(item.Name)
		if _, isTaken := n.by[key]; isTaken || lettersOf(item.Name) > longest {
			again = append(again, item)
			continue
		}
		n.by[key] = item
	}
	for _, item := range again {
		own, ending := item.Name, path.Ext(item.Name)
		if item.Kind == wire.Folder || ending == item.Name || lettersOf(ending) > longestEnding {
			ending = ""
		}
		stem := strings.TrimSuffix(item.Name, ending)
		for k := 2; ; k++ {
			ending := fmt.Sprintf(" (%d)%s", k, ending)
			for lettersOf(stem)+lettersOf(ending) > longest {
				_, size := utf8.DecodeLastRuneInString(stem)
				stem = stem[:len(stem)-size]
			}
			item.Name = stem + ending
			if _, isTaken := n.by[folded(item.Name)]; !isTaken {
				break
			}
		}
		n.by[folded(item.Name)] = item
		n.own[folded(item.Name)] = own
	}
	n.keys = slices.Sorted(maps.Keys(n.by))
	n.all = make([]volume.Named, len(n.keys))
	for i, key := range n.keys {
		n.all[i] = n.by[key]
	}
	return n
}

// sharesOf returns the names that a volume can have in \\filebridge\, the best one first. Two volumes never have the same name, but what Windows can
// have of it can be that of another one. Then the number comes behind it always, and not only if the other one was there first: a script that mirrors
// \\filebridge\NAS would find another server there after a restart, and delete its copy of this one.
func sharesOf(name string, number uint32) []string {
	numbered := fmt.Sprintf("%s %08x", shareOf(name), number)
	if shareOf(name) != name {
		return []string{numbered}
	}
	return []string{name, numbered} // somebody else can have the first one, such as another user, and lets nobody in there
}

// shareOf is the name of a volume as Windows can have it in \\filebridge\NAS. Windows takes dots and spaces away from the end of such a name, so with
// them programs would not get there, and the engine would not know its own drive by this path.
func shareOf(name string) string {
	all := []rune(name)
	share := strings.TrimRight(strings.Map(func(r rune) rune {
		if r < ' ' || strings.ContainsRune(`\/:*?"<>|`, r) {
			return '-'
		}
		return r
	}, string(all[:min(len(all), 60)])), ". ")
	return cmp.Or(share, "-")
}

func lettersOf(name string) int { return len(utf16.Encode([]rune(name))) }

// Again returns the names in the list of a folder that programs see in another way than all others, by the name that shown gives them.
func Again(entries []wire.Entry, shown func(name string) string) map[string]string {
	list := make([]volume.Named, len(entries))
	for i, e := range entries {
		list[i] = volume.Named{Name: shown(e.Name), Node: volume.Node{Path: e.Name, Kind: e.Kind}}
	}
	others := map[string]string{}
	for _, item := range namesOf(list, nil, time.Time{}).all {
		if item.Name != shown(item.Path) {
			others[item.Path] = item.Name
		}
	}
	return others
}

// after returns the names behind one of them, where a list goes on.
func (n *names) after(marker string) []volume.Named {
	if marker == "" {
		return n.all
	}
	i, isFound := slices.BinarySearch(n.keys, folded(marker))
	if isFound {
		i++
	}
	return n.all[i:]
}

// tree finds things in a view by the paths of Windows.
type tree struct {
	view volume.View

	mu    sync.Mutex
	known map[string]*names // by the path of the folder
	// since is what programs have done in a folder since its list was made, by the folded name. To make the list of a large folder anew after each new file
	// would take most of the time.
	since map[string]map[string]doneThere
}

// doneThere is the last thing that a program has done with a name: it has given it to something, in just this spelling, or taken it away.
type doneThere struct {
	name string // or "", if it was taken away
	at   time.Time
}

func newTree(v volume.View) *tree {
	return &tree{view: v, known: map[string]*names{}, since: map[string]map[string]doneThere{}}
}

// list returns the names of a folder. The error of the list is in them.
func (t *tree) list(ctx context.Context, folder volume.Node) *names {
	now := time.Now()
	t.mu.Lock()
	n := t.known[folder.Path]
	t.mu.Unlock()
	if n != nil && now.Before(n.till) {
		return n
	}
	all, err := t.view.List(ctx, folder)
	n = namesOf(all, err, time.Now())
	if err != nil { // the core knows best for how long that holds
		return n
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	maps.DeleteFunc(t.since[folder.Path], func(_ string, is doneThere) bool { return is.at.Before(now) })
	if len(t.since[folder.Path]) == 0 {
		delete(t.since, folder.Path)
	}
	maps.DeleteFunc(t.known, func(_ string, old *names) bool { return !now.Before(old.till) })
	t.known[folder.Path] = n
	return n
}

// forgets is for an open that has found another file than the list has.
func (t *tree) forgets(folder string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.known, folder)
}

// forgetsAll is for a folder that has got another name, with everything in it.
func (t *tree) forgetsAll() {
	t.mu.Lock()
	defer t.mu.Unlock()
	clear(t.known)
	clear(t.since)
}

// has notes that a program has given a name in a folder to something, or with "" for is that it has taken it away.
func (t *tree) has(folder, name, is string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.since[folder] == nil {
		t.since[folder] = map[string]doneThere{}
	}
	t.since[folder][folded(name)] = doneThere{is, time.Now()}
}

// now is list for whoever shows the names to a program: it has just what is there after everything that programs have done.
func (t *tree) now(ctx context.Context, folder volume.Node) *names {
	t.mu.Lock()
	if len(t.since[folder.Path]) > 0 {
		delete(t.known, folder.Path)
	}
	t.mu.Unlock()
	return t.list(ctx, folder)
}

// place is where something is, or where something new would be.
type place struct {
	folder  volume.Node // the one that it is in
	name    string      // in it, as the core has it
	real    string      // the path as the folders have it
	node    volume.Node // of what is there
	isThere bool
}

// look finds something by a path such as \DOCS\a.txt. real is the same path as the folders have it, and isBelow says that a folder on the way is
// missing, and not the thing itself.
func (t *tree) look(ctx context.Context, at string) (n volume.Node, real string, isBelow bool, err error) {
	is, isBelow, err := t.find(ctx, at)
	if err == nil && !is.isThere {
		err = wire.Errorf(wire.CodePathNotFound, "%s is not there", at)
	}
	if err != nil {
		return is.node, "", isBelow, err
	}
	return is.node, is.real, false, nil
}

// find is look for a path at which nothing has to be. Then the place says how a new thing there would be called. isBelow is only true with an error.
func (t *tree) find(ctx context.Context, at string) (is place, isBelow bool, err error) {
	is = place{node: t.view.Root(), real: `\`, isThere: true}
	rest := strings.Trim(at, `\`)
	for rest != "" {
		name := ""
		name, rest, _ = strings.Cut(rest, `\`)
		if !is.isThere || is.node.Kind != wire.Folder {
			return is, true, wire.Errorf(wire.CodePathNotFound, "%s is not a folder", is.real)
		}
		above := strings.TrimSuffix(is.real, `\`)
		is, err = t.step(ctx, is.node, name)
		is.real = above + `\` + is.real
		if err != nil {
			return is, rest != "", err
		}
	}
	return is, false, nil
}

// step finds something in a folder by the name that programs give it. The real path is only the name.
func (t *tree) step(ctx context.Context, folder volume.Node, name string) (is place, err error) {
	name = tidied(name)
	is = place{folder: folder, name: name, real: name}
	key, listed := folded(name), t.list(ctx, folder)
	t.mu.Lock()
	since, isChanged := t.since[folder.Path][key]
	t.mu.Unlock()
	switch {
	case isChanged && since.name == "": // or it could not be taken away after all, and only the list knows how it is written
		listed = t.now(ctx, folder)
	case isChanged:
		is.name = since.name
		if is.node, err = t.view.Look(ctx, folder, is.name); err == nil {
			is.real, is.isThere = is.name, true
			return is, nil
		} else if wire.CodeOf(err) != wire.CodePathNotFound {
			return is, err
		}
		is.name = name
		return is, nil
	}
	item, isListed := listed.by[key]
	if isListed && listed.err != nil && item.Name != name {
		// Something is missing in the list. If that is what a program has seen under exactly this name before, the one that differs from it in case
		// is another file.
		exact, err := t.view.Look(ctx, folder, name)
		switch {
		case err == nil:
			is.node, is.isThere = exact, true
			return is, nil
		case wire.CodeOf(err) != wire.CodePathNotFound:
			return is, err
		}
	}
	if isListed {
		is.node, is.real, is.isThere = item.Node, item.Name, true
		is.name = cmp.Or(listed.own[key], item.Name)
		return is, nil
	}
	// The core knows more than its list says: whether somebody may see the name although nobody may list the folder, and whether it is really
	// gone or only out of reach.
	is.node, err = t.view.Look(ctx, folder, name)
	if is.isThere = err == nil; err != nil && wire.CodeOf(err) == wire.CodePathNotFound {
		err = nil
	}
	return is, err
}

// tidied is a name as programs see it. Windows takes a dot or a space away from its end, unless a program says that it means it (\\?\). Such a name is shown with
// another letter there, and both are the same.
func tidied(name string) string {
	if rest, isIt := strings.CutSuffix(name, "."); isIt {
		return rest + "．"
	}
	if rest, isIt := strings.CutSuffix(name, " "); isIt {
		return rest + "␠"
	}
	return name
}

// folderOf is the path of the folder in which something is.
func folderOf(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[:i]
	}
	return ""
}

// ticks is a time as Windows has it: steps of 100 nanoseconds since 1601. A server can have any time, also one that does not fit into the nanoseconds
// of Go, which end in 2262.
func ticks(t time.Time) uint64 {
	const until1970, last = 11644473600, 900_000_000_000 // in seconds, and the last one is far behind the year 9999
	return uint64((min(max(t.Unix(), -until1970), last)+until1970)*1e7 + int64(t.Nanosecond()/100))
}

// timeOf is the opposite of ticks.
func timeOf(ticks uint64) time.Time {
	const until1970 = 11644473600
	return time.Unix(int64(ticks/1e7)-until1970, int64(ticks%1e7)*100)
}
