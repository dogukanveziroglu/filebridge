package vault

import (
	"slices"
	"strings"
	"testing"
)

const (
	me       = "S-1-5-21-1-2-3-1001"
	somebody = "S-1-5-21-1-2-3-1002"
	everyone = "S-1-1-0"
	users    = "S-1-5-32-545"
	full     = 0x1F01FF
	reads    = 0x120089 // what icacls calls R
)

func TestAccessList(t *testing.T) {
	line := func(who string, mask uint32) accessLine { return accessLine{who: who, mask: mask} }
	usual := []accessLine{line(sidSystem, full), line(sidAdministrators, full), line(me, full)}
	with := func(more ...accessLine) []accessLine { return append(slices.Clone(usual), more...) }
	for name, test := range map[string]struct {
		list accessList
		text string // empty: it is private
	}{
		"in a home folder":            {accessList{owner: me, lines: usual}, ""},
		"made by an administrator":    {accessList{owner: sidAdministrators, lines: usual}, ""},
		"only this user":              {accessList{owner: me, lines: []accessLine{line(me, full)}}, ""},
		"nobody at all":               {accessList{owner: me}, ""}, // which its owner can change
		"the owner, whoever that is":  {accessList{owner: me, lines: with(line(sidOwner, full))}, ""},
		"what is made in a folder":    {accessList{owner: me, lines: with(accessLine{who: everyone, mask: full, isForNew: true})}, ""},
		"others may see its size":     {accessList{owner: me, lines: with(line(everyone, 0x120088))}, ""},
		"somebody is shut out":        {accessList{owner: me, lines: with(accessLine{who: everyone, mask: full, denies: true})}, ""},
		"programs from the store":     {accessList{owner: me, lines: with(line("S-1-15-2-1", reads), line("S-1-15-3-65536-1", reads))}, ""},
		"everyone reads":              {accessList{owner: me, lines: with(line(everyone, reads))}, "open to other users (<S-1-1-0>)"},
		"a drive for everybody":       {accessList{owner: me, lines: with(line("S-1-5-11", 0x1301BF), line(users, reads))}, "open to other users (<S-1-5-11>, <S-1-5-32-545>)"},
		"one line counts once":        {accessList{owner: me, lines: with(line(users, reads), line(users, 2))}, "open to other users (<S-1-5-32-545>)"},
		"another user writes":         {accessList{owner: me, lines: with(line(somebody, 0x2))}, somebody},
		"another user appends":        {accessList{owner: me, lines: with(line(somebody, 0x4))}, somebody},
		"another user deletes":        {accessList{owner: me, lines: with(line(somebody, 0x10000))}, somebody},
		"another user gives rights":   {accessList{owner: me, lines: with(line(somebody, 0x40000))}, somebody},
		"another user takes it over":  {accessList{owner: me, lines: with(line(somebody, 0x80000))}, somebody},
		"a general right to read":     {accessList{owner: me, lines: with(line(somebody, 0x80000000))}, somebody},
		"a general right to all":      {accessList{owner: me, lines: with(line(somebody, 0x10000000))}, somebody},
		"shut out and let in":         {accessList{owner: me, lines: append([]accessLine{{who: everyone, mask: full, denies: true}}, line(everyone, reads))}, everyone},
		"a line of an unknown kind":   {accessList{owner: me, lines: with(accessLine{isUnknown: true})}, "does not know"},
		"of another user":             {accessList{owner: somebody, lines: usual}, "belongs to another user (<" + somebody + ">)"},
		"without an owner":            {accessList{lines: usual}, "belongs to another user"},
		"a disk that keeps no rights": {accessList{owner: everyone, isOpen: true}, "open to all users"},
	} {
		err := test.list.check(`C:\key`, me, func(sid string) string { return "<" + sid + ">" })
		switch {
		case test.text == "" && err != nil:
			t.Errorf("%s: %v, want it to be private", name, err)
		case test.text != "" && (err == nil || !strings.Contains(err.Error(), test.text) || !strings.Contains(err.Error(), `C:\key`)):
			t.Errorf("%s: %v, want a refusal with %q", name, err, test.text)
		}
	}
}

// What is made in a folder later gets the lines that only count for that. A folder with one for others is as open as one that they can read now.
func TestAccessListOfAFolder(t *testing.T) {
	forNew := func(who string) accessLine { return accessLine{who: who, mask: full, isForNew: true} }
	for who, want := range map[string]bool{everyone: true, somebody: true, me: false, sidSystem: false, sidMaker: false} {
		list := accessList{owner: me, lines: []accessLine{{who: me, mask: full}, forNew(who)}}
		if others := list.ofFolder().others(me); (len(others) > 0) != want {
			t.Errorf("%s: %q", who, others)
		}
		if others := list.others(me); len(others) > 0 {
			t.Errorf("%s, for the folder itself: %q", who, others)
		}
	}
}

// Whoever can move a folder, or something in it, can put one of his in its place. The lists are those that Windows gives.
func TestWhoCanMoveAFolder(t *testing.T) {
	const signedIn, changes = "S-1-5-11", 0x1301BF // what icacls calls M, which has DELETE and not FILE_DELETE_CHILD
	line := func(who string, mask uint32) accessLine { return accessLine{who: who, mask: mask} }
	forNew := func(who string) accessLine { return accessLine{who: who, mask: changes, isForNew: true} }
	list := func(owner string, more ...accessLine) accessList {
		return accessList{owner: owner, lines: append([]accessLine{line(sidSystem, full), line(sidAdministrators, full), line(users, 0x1200A9)}, more...)}
	}
	for name, test := range map[string]struct {
		list           accessList
		isRoot, isLink bool
		want           string
	}{
		"the disk of Windows":            {list: list(sidInstaller, line(signedIn, 0x4), forNew(signedIn), line(sidInstaller, full)), isRoot: true},
		"another disk":                   {list: list(sidAdministrators, line(signedIn, changes), forNew(signedIn)), isRoot: true},
		"a disk for everybody":           {list: list(sidSystem, line(everyone, full)), isRoot: true, want: everyone},
		"a disk without lists":           {list: accessList{owner: everyone, isOpen: true}, isRoot: true, want: everyone},
		"a new folder on another disk":   {list: list(me, line(signedIn, changes)), want: signedIn},
		"a folder of the user":           {list: list(me, line(me, full))},
		"others can add something":       {list: list(me, line(users, 0x6))},
		"others can delete what is in":   {list: list(me, line(users, 0x40)), want: users},
		"others can take it over":        {list: list(me, line(users, 0x80000)), want: users},
		"another user has made it":       {list: list(somebody, line(me, full)), want: somebody},
		"the owner, whoever that is":     {list: list(me, line(sidOwner, full), line(sidMaker, full))},
		"a link of the user":             {list: list(me, line(me, full)), isLink: true},
		"others can turn a link":         {list: list(me, line(users, 0x100)), isLink: true, want: users},
		"others can mark a folder":       {list: list(me, line(users, 0x100))},
		"a link that others have made":   {list: list(somebody), isLink: true, want: somebody},
		"one who has it and may do more": {list: list(somebody, line(somebody, full)), want: somebody},
	} {
		if got := strings.Join(test.list.movers(me, test.isRoot, test.isLink), " "); got != test.want {
			t.Errorf("%s: %q, want %q", name, got, test.want)
		}
	}
}
