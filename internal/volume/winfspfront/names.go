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
	n := &names{by: make(map[string]volume.Named, len(list)), err: err, till: now.Add(knownFor)}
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
		ending := path.Ext(item.Name)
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
}

func newTree(v volume.View) *tree { return &tree{view: v, known: map[string]*names{}} }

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

// look finds something by a path such as \DOCS\a.txt. real is the same path as the folders have it, and isBelow says that a folder on the way is
// missing, and not the thing itself.
func (t *tree) look(ctx context.Context, at string) (n volume.Node, real string, isBelow bool, err error) {
	n = t.view.Root()
	rest := strings.Trim(at, `\`)
	for rest != "" {
		var name string
		name, rest, _ = strings.Cut(rest, `\`)
		if n.Kind != wire.Folder {
			return n, "", true, wire.Errorf(wire.CodePathNotFound, "%s is not a folder", n.Path)
		}
		listed := t.list(ctx, n)
		item, isListed := listed.by[folded(name)]
		if isListed && listed.err != nil && item.Name != name {
			// Something is missing in the list. If that is what a program has seen under exactly this name before, the one that differs from it in case
			// is another file.
			exact, err := t.view.Look(ctx, n, name)
			switch {
			case err == nil:
				item = volume.Named{Name: name, Node: exact}
			case wire.CodeOf(err) != wire.CodePathNotFound:
				return n, "", rest != "", err
			}
		}
		if !isListed {
			// The core knows more than its list says: whether somebody may see the name although nobody may list the folder, and whether it is really
			// gone or only out of reach.
			item.Name = name
			if item.Node, err = t.view.Look(ctx, n, name); err != nil {
				return n, "", rest != "", err
			}
		}
		n, real = item.Node, real+`\`+item.Name
	}
	return n, cmp.Or(real, `\`), false, nil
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
