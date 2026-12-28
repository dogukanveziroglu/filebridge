package volume

import (
	"context"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// toppedBench is a volume of the folder disk, with what a service puts in front of the files.
func toppedBench(t *testing.T) *coreBench {
	b := newCoreBench(t, "disk")
	service := &Service{tops: map[wire.Location]int{{Connection: "c_1", Path: "disk"}: 1}}
	b.common.files = topped{b.coreServer, service}
	return b
}

// Whatever the core asks about a file, it hears that this does not exist only if a folder above it is certainly there.
func TestToppedCallsAreSure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := toppedBench(t)
		size := int64(1)
		at := wire.Location{Connection: "c_1", Path: "disk/docs/deep/a"}
		files := b.common.files
		calls := map[string]func() error{
			"list":  func() error { _, err := files.List(t.Context(), at); return err },
			"look":  func() error { _, err := files.Look(t.Context(), at); return err },
			"open":  func() error { _, _, err := files.Open(t.Context(), at, wire.Entry{Size: &size}, 0); return err },
			"whole": func() error { _, _, err := files.Whole(t.Context(), at, 10); return err },
		}
		for _, test := range []struct {
			what   string
			gone   string
			isLink bool
			fails  error // of the folder above what is gone
			want   wire.Code
		}{
			{"the file was deleted", "disk/docs/deep/a", false, nil, wire.CodePathNotFound},
			{"its folder was deleted", "disk/docs/deep", false, nil, wire.CodePathNotFound},
			{"the folder is a link that leads nowhere", "disk/docs", true, nil, wire.CodeRemoteError},
			{"the file is a link that leads nowhere", "disk/docs/deep/a", true, nil, wire.CodeRemoteError},
			{"the disk of the volume is missing", "disk", false, nil, wire.CodeRemoteError},
			{"the volume is a link that leads nowhere", "disk", true, nil, wire.CodeRemoteError},
			{"nobody may see the folder above", "disk/docs/deep", false, wire.Errorf(wire.CodeRemoteDenied, "no"), wire.CodeRemoteDenied},
			{"the folder above is broken", "disk/docs/deep", false, wire.Errorf(wire.CodeRemoteError, "broken"), wire.CodeRemoteError},
		} {
			b.put("disk/docs/deep/a", "a")
			b.goes("disk/docs/deep/a", false) // it is never there in this test, or a list would be about a file
			back := b.goes(test.gone, test.isLink)
			above, _ := split(test.gone)
			b.set(func() { b.fails[above] = test.fails })
			for what, call := range calls {
				if test.isLink && test.gone == at.Path && (what == "open" || what == "look") {
					continue // the server says itself that this is a link
				}
				if err := call(); !isCode(err, test.want) {
					t.Errorf("%s: a %s is %v", test.what, what, err)
				}
			}
			b.set(func() { delete(b.fails, above) })
			back()
		}
		// To look for a folder, some servers need a list of the one above it, and this user may read only the folder itself.
		narrow := files.(topped)
		narrow.Files = coreNoLook{b.coreServer, "disk/docs/deep"}
		if _, _, err := narrow.Open(t.Context(), at, wire.Entry{Size: &size}, 0); !isCode(err, wire.CodePathNotFound) {
			t.Errorf("a file that was deleted there is %v", err)
		}
		// It is there again when the engine looks once more.
		b.put("disk/docs/deep/a", "a")
		late := files.(topped)
		late.Files = coreLateNothing{b.coreServer}
		if _, _, err := late.Whole(t.Context(), at, 10); !isCode(err, wire.CodeChanged) {
			t.Errorf("a file that is there again is %v", err)
		}
	})
}

// Of several folders side by side, one is at a disk that is missing. Nobody asks a server whether the folder itself is there, so a look at it
// says nothing about the disk.
func TestToppedPartWithoutItsDisk(t *testing.T) {
	for _, top := range []string{"", "off"} {
		synctest.Test(t, func(t *testing.T) {
			b := newCoreBench(t, top)
			files := topped{toppedParts{joinedServer{b.coreServer}}, &Service{tops: map[wire.Location]int{{Connection: "c_1", Path: top}: 1}}}
			b.put("off/docs/deep/a", "a")
			b.put("on/a", "a")
			list := func(path string) error {
				_, err := files.List(t.Context(), wire.Location{Connection: "c_1", Path: path})
				return err
			}
			look := func(path string) error {
				_, err := files.Look(t.Context(), wire.Location{Connection: "c_1", Path: path})
				return err
			}
			back := b.goes("off", false)
			for _, path := range []string{"off/docs/deep/a", "off/docs/deep", "off/docs"} {
				if listErr, lookErr := list(path), look(path); !isCode(listErr, wire.CodeRemoteError) || !isCode(lookErr, wire.CodeRemoteError) {
					t.Errorf("in %q, %s: a list is %v, a look is %v", top, path, listErr, lookErr)
				}
			}
			if err := list("off"); !isCode(err, wire.CodeRemoteError) {
				t.Errorf("in %q, a list of the part is %v", top, err)
			}
			back()
			b.goes("off/docs/deep", false)
			for _, path := range []string{"off/docs/deep/a", "off/docs/deep", "off/new"} {
				if listErr, lookErr := list(path), look(path); !isCode(listErr, wire.CodePathNotFound) || !isCode(lookErr, wire.CodePathNotFound) {
					t.Errorf("in %q, %s was deleted: a list is %v, a look is %v", top, path, listErr, lookErr)
				}
			}
			if top != "" {
				return
			}
			if err := look("on/b"); !isCode(err, wire.CodePathNotFound) {
				t.Errorf("a file that is not in the other part is %v", err)
			}
			if err := look("other/b"); !isCode(err, wire.CodePathNotFound) {
				t.Errorf("a file in a part that nobody has made is %v", err)
			}
		})
	}
}

// toppedParts has two folders side by side that are there without a question.
type toppedParts struct{ joinedServer }

func (p toppedParts) Look(ctx context.Context, at wire.Location) (wire.Entry, error) {
	if at.Path == "off" || at.Path == "on" {
		return wire.Entry{Name: at.Path, Path: at.Path, Kind: wire.Folder}, nil
	}
	return p.joinedServer.Look(ctx, at)
}

func (p toppedParts) Room(at wire.Location) Room {
	if first, _, _ := strings.Cut(at.Path, "/"); first != "off" && first != "on" {
		return p.coreServer.Room(at)
	}
	return p.joinedServer.Room(at)
}

// coreNoLook may list a folder, and not look for it.
type coreNoLook struct {
	*coreServer
	path string
}

func (l coreNoLook) Look(ctx context.Context, at wire.Location) (wire.Entry, error) {
	if at.Path == l.path {
		return wire.Entry{}, wire.Errorf(wire.CodeRemoteDenied, "nobody may read the folder above")
	}
	return l.coreServer.Look(ctx, at)
}

// coreLateNothing says of each file that it does not exist, because it was asked a moment too early.
type coreLateNothing struct{ *coreServer }

func (l coreLateNothing) Whole(_ context.Context, at wire.Location, _ int64) ([]byte, wire.Entry, error) {
	return nil, wire.Entry{}, missing(at.Path)
}

// A disk is missing at the server, and programs open files that they have seen. A program that mirrors the volume must not find a folder
// without them.
func TestToppedDiskGoesWhileFilesAreOpened(t *testing.T) {
	for _, test := range []struct {
		what, disk string
		isLink     bool
	}{{"all of the volume", "disk", false}, {"a folder that is a link", "disk/docs", true}} {
		synctest.Test(t, func(t *testing.T) {
			b := toppedBench(t)
			for _, name := range []string{"a", "b", "c"} {
				b.put("disk/docs/"+name, name)
			}
			b.put("disk/docs/page", "text").noSize = true
			want := []string{"a", "b", "c", "page"}
			if got, err := b.names("docs"); err != nil || !slices.Equal(got, want) {
				t.Fatal(got, err)
			}
			back := b.goes(test.disk, test.isLink)
			for range 100 {
				for _, name := range []string{"a", "b", "page"} {
					if _, err := b.content("docs/" + name); !isCode(err, wire.CodeRemoteError) {
						t.Fatalf("%s: %s is %v", test.what, name, err)
					}
				}
				if got, err := b.names("docs"); !isCode(err, wire.CodeRemoteError) && !(err == nil && slices.Equal(got, want)) {
					t.Fatalf("%s: the folder has %q, %v", test.what, got, err)
				}
				time.Sleep(time.Second)
			}
			back()
			time.Sleep(3 * time.Second)
			if got, err := b.names("docs"); err != nil || !slices.Equal(got, want) {
				t.Errorf("%s is back: %q, %v", test.what, got, err)
			}
			b.reads("docs/a", "a")
			// And what was deleted is gone, for everybody and at once.
			b.goes("disk/docs/b", false)
			if _, err := b.content("docs/b"); !isCode(err, wire.CodePathNotFound) {
				t.Errorf("a file that was deleted is %v", err)
			}
			if got, err := b.names("docs"); err != nil || !slices.Equal(got, []string{"a", "c", "page"}) {
				t.Errorf("after that the folder has %q, %v", got, err)
			}
		})
	}
}

// In a folder that nobody may list, each name is a question of its own.
func TestToppedNameInAFolderThatNobodyMayList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := toppedBench(t)
		b.put("disk/home/ada/a", "a")
		b.fails["disk/home"] = wire.Errorf(wire.CodeRemoteDenied, "no")
		b.reads("home/ada/a", "a")
		back := b.goes("disk/home/ada", true)
		time.Sleep(time.Minute)
		if _, err := b.find("home/ada"); !isCode(err, wire.CodeRemoteError) {
			t.Errorf("a link that leads nowhere is %v", err)
		}
		back()
		time.Sleep(3 * time.Second)
		b.reads("home/ada/a", "a")
	})
}
