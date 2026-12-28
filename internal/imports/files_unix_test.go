//go:build unix

package imports

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Reading a pipe would wait for ever.
func TestPipesAreNotRead(t *testing.T) {
	w := newWorld(t)
	path := filepath.Join(w.computer.home, ".ssh", "config")
	if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := w.NewImport(t.Context(), wire.NewImport{Source: wire.ImportSSH})
	wantError(t, err, wire.CodeFileInvalid, wire.Details{})
	wantState(t, "as a key", w.entryOf(one("sftp", nas, map[string]string{"key_file": path})), wire.ImportBlocked)
}

// ownedBy is a file of another user, which a test cannot make.
type ownedBy struct {
	fs.FileInfo
	uid, gid uint32
	mode     fs.FileMode
}

func (o ownedBy) Sys() any          { return &syscall.Stat_t{Uid: o.uid, Gid: o.gid} }
func (o ownedBy) Mode() fs.FileMode { return o.mode }

func TestFilesOfOtherUsers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	me := uint32(os.Getuid())
	for uid, want := range map[uint32]bool{me: false, 0: false, me + 1: true} {
		if foreign, who := othersCanChange(ownedBy{info, uid, 0, 0o600}); foreign != want || who != "" {
			t.Errorf("user %d: foreign %v, %q can change it", uid, foreign, who)
		}
	}
}

// Many systems give each user a group of their own, and an editor there makes files that this group can change.
func TestGroupOfOneUser(t *testing.T) {
	defer func(usual string) { accounts = usual }(accounts)
	const gid = 4_200_042 // no computer has it, so it has no name
	me := os.Getuid()
	users := fmt.Sprintf("# a list\n\nother:x:%d:%d::/home/other:/bin/sh\nme:x:%d:%d::/home/me:/bin/sh\n", me+1, gid+1, me, gid)
	const root, nobodyElse = "root:x:0:\n", "me:x:4200042:\n"
	for name, tt := range map[string]struct {
		users, groups string
		mode          fs.FileMode
		own           bool
	}{
		"nobody else is in it":            {users, root + nobodyElse, 0o664, true},
		"the user is named as a member":   {users, root + "me:x:4200042:me\n", 0o664, true},
		"another member":                  {users, root + "me:x:4200042:me,other\n", 0o664, false},
		"only another member":             {users, root + "me:x:4200042:other\n", 0o664, false},
		"the first group of another user": {fmt.Sprintf("she:x:%d:%d::/:/bin/sh\n", me+2, gid) + users, root + nobodyElse, 0o664, false},
		"a group for all users":           {users, root + "users:x:4200042:\n", 0o664, false},
		"the same number has two names":   {users, root + nobodyElse + "all:x:4200042:other\n", 0o664, false},
		"not the first group":             {strings.ReplaceAll(users, ":4200042:", ":100:"), root + nobodyElse, 0o664, false},
		"more users on a server":          {users + "+::::::\n", root + nobodyElse, 0o664, false},
		"more groups on a server":         {users, root + nobodyElse + "+:::\n", 0o664, false},
		"the user is on a server":         {"root:x:0:0:root:/root:/bin/sh\n", root + nobodyElse, 0o664, false},
		"the group is on a server":        {users, root, 0o664, false},
		"no list of users":                {"", nobodyElse, 0o664, false},
		"no list of groups":               {users, "", 0o664, false},
		"everybody else too":              {users, root + nobodyElse, 0o666, false},
	} {
		accounts = t.TempDir()
		for list, content := range map[string]string{"passwd": tt.users, "group": tt.groups} {
			if content == "" {
				continue
			}
			if err := os.WriteFile(filepath.Join(accounts, list), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		foreign, who := othersCanChange(ownedBy{uid: uint32(me), gid: gid, mode: tt.mode})
		if foreign || (who == "") != tt.own {
			t.Errorf("%s: foreign %v, %q can change it", name, foreign, who)
		}
		if !tt.own && (who == `the group "4200042"`) != (tt.mode == 0o664) {
			t.Errorf("%s: %q", name, who)
		}
	}
}

// People hear who can change a file, also one that another file includes, and what helps.
func TestWhoCanChangeAFile(t *testing.T) {
	w := withSSH(t)
	included := w.write(".ssh/config.d/home's.conf", "Host nas\n")
	known := w.write(".ssh/known_hosts", "")
	config := w.write(".ssh/config", "")
	info, err := os.Stat(config)
	if err != nil {
		t.Fatal(err)
	}
	gid := int(info.Sys().(*syscall.Stat_t).Gid)
	open := func(mode fs.FileMode, paths ...string) {
		t.Helper()
		for _, path := range paths {
			if err := os.Chmod(path, mode); err != nil {
				t.Fatal(err)
			}
		}
	}
	const settings = "Include config.d/*\nHost web\n"
	for _, tt := range []struct {
		mode fs.FileMode
		who  string
	}{{0o664, "the group \""}, {0o666, "every user of this computer can change "}} {
		open(tt.mode, included, known)
		i := w.fromSSH(settings)
		if len(i.Entries) != 1 || len(i.Warnings) != 2 {
			t.Fatalf("got %+v", i)
		}
		for n, end := range []string{"run: chmod go-w '" + strings.ReplaceAll(included, "'", `'\''`) + "'", "run: chmod go-w '" + known + "'"} {
			if got := i.Warnings[n]; !strings.Contains(got, tt.who) || !strings.HasSuffix(got, end) {
				t.Errorf("%v: %q", tt.mode, got)
			}
		}
		open(tt.mode, config)
		_, err := w.NewImport(t.Context(), wire.NewImport{Source: wire.ImportSSH})
		wantError(t, err, wire.CodeFileInvalid, wire.Details{})
		if !strings.Contains(err.Error(), tt.who) {
			t.Errorf("%v: %v", tt.mode, err)
		}
		open(0o600, config)
	}
	// All of these files are in order if the group has only this user.
	w.write("etc/passwd", fmt.Sprintf("me:x:%d:%d::/:/bin/sh\n", os.Getuid(), gid))
	w.write("etc/group", fmt.Sprintf("me:x:%d:\n", gid))
	open(0o664, included, known, config)
	i, err := w.NewImport(t.Context(), wire.NewImport{Source: wire.ImportSSH})
	if err != nil || len(i.Entries) != 2 || len(i.Warnings) > 0 {
		t.Errorf("got %+v, %v", i, err)
	}
}
