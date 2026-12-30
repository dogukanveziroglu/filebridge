package transfer

import (
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	system "runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The folder of an operation in the tests with FTP servers.
const (
	ftpOperation = "2026-12-25_101112_k3v9qx2m7abc"
	ftpTrash     = "docs/filebridge-trash/" + ftpOperation
)

// ftpKinds are the servers that give a proof about folders.
var ftpKinds = map[string]ftpConfig{
	"vsftpd": {hidesDots: true, hasSizes: true}, "proftpd": {facts: "proftpd"}, "pure-ftpd": {facts: "pure-ftpd"},
}

// ftpWithoutLinks are the servers of these kinds with settings that show a link as what it leads to, and lead
// through one without a word.
var ftpWithoutLinks = map[string]func(t *testing.T) *target{
	"proftpd":        func(t *testing.T) *target { return ftpServer(t, ftpConfig{facts: "proftpd", followsLinks: true}) },
	"pure-ftpd":      func(t *testing.T) *target { return ftpServer(t, ftpConfig{facts: "pure-ftpd", followsLinks: true}) },
	"real proftpd":   func(t *testing.T) *target { return realFTP(t, "proftpd", "ShowSymlinks off") },
	"real pure-ftpd": func(t *testing.T) *target { return realFTP(t, "pure-ftpd", "-b") },
}

// ftpNews is what a call of Erase has said.
type ftpNews struct {
	gone   int64
	ended  map[string]error
	partly map[string]bool
	links  map[string]int // how often the call has told of each, by the name of the thing and the path from it
}

// eraseOnFTP calls Erase for things in ftpTrash.
func eraseOnFTP(ctx context.Context, t testing.TB, files *Files, to *target, ask bool, names ...string) (ftpNews, error) {
	t.Helper()
	staysInside(t, to.root)
	e := queue.Erase{Folder: to.at(ftpTrash), Operation: ftpOperation, Ask: ask}
	for _, name := range names {
		thing := queue.Erased{ID: idOnFTP(name), Name: name}
		if entry, err := files.Look(t.Context(), to.at(ftpTrash+"/"+name)); err == nil { // as the queue does before
			thing.Kind, thing.Size, thing.MTime = entry.Kind, entry.Size, entry.MTime
		}
		e.Things = append(e.Things, thing)
	}
	return eraseThings(ctx, t, files, to, e)
}

func eraseThings(ctx context.Context, t testing.TB, files *Files, to *target, e queue.Erase) (ftpNews, error) {
	t.Helper()
	root := filepath.Join(to.root, filepath.FromSlash(e.Folder.Path))
	before := inFolder(root)
	var mu sync.Mutex
	isOver := false
	news := ftpNews{ended: map[string]error{}, partly: map[string]bool{}, links: map[string]int{}}
	err := files.Erase(ctx, e, queue.Erasing{
		Gone: func(things int64) {
			mu.Lock()
			defer mu.Unlock()
			if isOver || things <= news.gone {
				t.Errorf("%d things after %d, or after the end", things, news.gone)
			}
			news.gone = things
		},
		Ended: func(name string, partly bool, err error) {
			mu.Lock()
			defer mu.Unlock()
			if _, hasEnded := news.ended[name]; hasEnded || isOver {
				t.Errorf("%q has ended twice, or after the end", name)
			}
			news.ended[name], news.partly[name] = err, partly
		},
		Link: func(name, path string) error {
			mu.Lock()
			defer mu.Unlock()
			news.links[name+":"+path]++
			return nil
		},
	})
	mu.Lock()
	defer mu.Unlock()
	isOver = true
	takeUntouched(t, root, before, news.ended, err)
	return news, err
}

func idOnFTP(name string) string { return fmt.Sprintf("id%08x", crc32.ChecksumIEEE([]byte(name))) }

// staysInside fails unless everything that a test could delete by mistake is in its own folder.
func staysInside(t testing.TB, root string) {
	t.Helper()
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	temporary, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil || !strings.HasPrefix(real, temporary+string(filepath.Separator)) {
		t.Fatalf("%s is not in the folder for temporary files %s: %v", real, temporary, err)
	}
	err = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.Type()&os.ModeSymlink == 0 {
			return nil // a folder that nobody may read
		}
		if to, err := filepath.EvalSymlinks(path); err == nil && to != real && !strings.HasPrefix(to, real+string(filepath.Separator)) {
			t.Fatalf("%s leads out of the folder of the test, to %s", path, to)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// opensFolders lets everybody into the folders again after a test, or they would stay behind.
func opensFolders(t testing.TB, to *target) {
	t.Cleanup(func() {
		_ = filepath.WalkDir(to.root, func(path string, entry os.DirEntry, _ error) error {
			if entry != nil && entry.IsDir() {
				_ = os.Chmod(path, 0o700)
			}
			return nil
		})
	})
}

// fillFTPTrash makes things with everything that is difficult, and things that have to stay.
func fillFTPTrash(t testing.TB, to *target) {
	t.Helper()
	for _, name := range []string{
		"docs/keep.txt", "precious/a", "precious/deep/b", "docs/filebridge-trash/2026-12-24_090000_aaaabbbbcccc/x",
		ftpTrash + "/file.txt", ftpTrash + "/v1/a", ftpTrash + "/v2/a", ftpTrash + "/other.txt",
	} {
		to.write(name, "content of "+name)
	}
	thing := ftpTrash + "/thing [1]/"
	for _, name := range []string{
		"a.txt", ".hidden", "sub/b.txt", "sub/deeper/c.txt", "sub/deeper/.d", "-rf/x", "~/y", "[s]/z", "s", " two  spaces/ x",
		"a -> b", "*", "a;b=c; d", `"quoted"/"`,
	} {
		to.write(thing+name, "x")
	}
	for _, name := range []string{"empty", "sub/empty 2", ".dots/.more"} {
		folder(t, to.root, thing+name)
	}
	at := func(name string) string { return filepath.Join(to.root, filepath.FromSlash(name)) }
	for name, leadsTo := range map[string]string{
		thing + "link to a folder": at("precious"), thing + "link to a file": at("precious/a"), thing + "nowhere": "gone",
		thing + "sub/up": "../../../../../precious", thing + "sub/deeper/round": "../..", thing + "sub/odd; one": at("precious/deep"),
		thing + "sub/link to  spaces": "../ two  spaces", thing + "sub/x -> y": "nowhere", ftpTrash + "/link -> 2": "nowhere",
		ftpTrash + "/link": at("precious"), ftpTrash + "/dead link": "../../nothing here", ftpTrash + "/current": "v1",
		ftpTrash + "/current 2": at(ftpTrash + "/v2"),
	} {
		link(t, to.root, name, leadsTo)
	}
}

// withoutThings returns what is left of a tree without these things in ftpTrash, and how many files and folders
// they are.
func withoutThings(before map[string]string, things ...string) (after map[string]string, gone int64) {
	after = maps.Clone(before)
	for path := range before {
		for _, name := range things {
			if name = ftpTrash + "/" + name; path == name || strings.HasPrefix(path, name+"/") {
				delete(after, path)
				gone++
			}
		}
	}
	return after, gone
}

func (n ftpNews) want(t testing.TB, gone int64, names ...string) {
	t.Helper()
	if n.gone != gone {
		t.Errorf("%d files and folders are gone, want %d", n.gone, gone)
	}
	for _, name := range names {
		if err, hasEnded := n.ended[name]; !hasEnded || err != nil {
			t.Errorf("%q has ended: %v, with error %v", name, hasEnded, err)
		}
	}
	if len(n.ended) != len(names) {
		t.Errorf("these have ended: %v, want %q", n.ended, names)
	}
}

func TestEraseOnFTP(t *testing.T) {
	needsDiskOfUnix(t)
	t.Parallel()
	everyFTP(t, func(t *testing.T, to *target, _ string) {
		files := New(runtime)
		fillFTPTrash(t, to)
		before := tree(t, to.root)
		for _, things := range [][]string{
			{"thing [1]", "file.txt", "link", "dead link", "link -> 2", "current", "current 2"}, {"v1"}, {"other.txt", "v2"},
		} {
			after, gone := withoutThings(before, things...)
			news, err := eraseOnFTP(t.Context(), t, files, to, false, things...)
			if err != nil {
				t.Fatal(err)
			}
			news.want(t, gone, things...)
			wantTree(t, to.root, after)
			before = after
		}
		// The folder of the other operation is not empty.
		files.Tidy(t.Context(), to.at(ftpTrash))
		delete(before, ftpTrash+"/")
		wantTree(t, to.root, before)
	})
}

// Some servers show a link as what it leads to. What they say when they are asked to delete it tells the
// difference all the same, also if it leads to something else that is beside it in the trash.
func TestEraseOnFTPWhereLinksLookLikeFolders(t *testing.T) {
	t.Parallel()
	for name, start := range ftpWithoutLinks {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := New(runtime)
			to := start(t)
			at := func(name string) string { return filepath.Join(to.root, filepath.FromSlash(name)) }
			to.write("precious/a", "A")
			to.write(ftpTrash+"/v1/a", "A")
			to.write(ftpTrash+"/thing/sub/file", "x")
			link(t, to.root, ftpTrash+"/thing/sub/link", at("precious"))
			link(t, to.root, ftpTrash+"/thing/file link", at("precious/a"))
			link(t, to.root, ftpTrash+"/current", at(ftpTrash+"/v1"))
			// As soon as what these lead to has another place, no list of ProFTPD has them.
			link(t, to.root, ftpTrash+"/v2", "thing")
			link(t, to.root, ftpTrash+"/thing/latest", "sub")
			link(t, to.root, ftpTrash+"/thing/first", "file link")
			before := tree(t, to.root)
			after, gone := withoutThings(before, "thing", "current", "v2")
			news, err := eraseOnFTP(t.Context(), t, files, to, false, "thing", "current", "v2")
			if err != nil {
				t.Fatal(err)
			}
			news.want(t, gone, "thing", "current", "v2")
			wantTree(t, to.root, after)

			// Pure-FTPd shows a link that leads nowhere as one, but no list of ProFTPD has it. The user has to hear
			// why something stays. An empty work folder of an earlier call is no proof that the link is gone.
			to.write(ftpTrash+"/other/file", "x")
			link(t, to.root, ftpTrash+"/other/dead", "nowhere")
			link(t, to.root, ftpTrash+"/dead", "nowhere")
			folder(t, to.root, ftpTrash+"/fb-"+idOnFTP("dead")+".partial")
			news, err = eraseOnFTP(t.Context(), t, files, to, false, "other", "dead")
			if err != nil {
				t.Fatal(err)
			}
			if strings.HasSuffix(name, "pure-ftpd") {
				news.want(t, 4, "other", "dead")
			} else {
				for thing, text := range map[string]string{"other": "shows nothing in it", "dead": "is still there, but"} {
					wantCode(t, news.ended[thing], wire.CodeRemoteError)
					if news.partly[thing] != (thing == "other") || !strings.Contains(news.ended[thing].Error(), text) {
						t.Errorf("%+v", news)
					}
				}
			}
			to.wantFile(t, "precious/a", "A")
		})
	}
}

// Without a proof that the folders of the trash are real ones, and that RMD deletes only an empty folder,
// everything stays, also files.
func TestEraseKeepsEverythingOnOtherFTPServers(t *testing.T) {
	t.Parallel()
	for name, config := range map[string]ftpConfig{
		"no facts": {isUnknown: true}, "links look like folders": {isUnknown: true, followsLinks: true},
		"facts without numbers": {isUnknown: true, facts: "proftpd"}, "RMD deletes everything": {takesAll: true},
		"RMD deletes everything, with numbers": {takesAll: true, facts: "pure-ftpd"},
		"always the same words":                {facts: "pure-ftpd", followsLinks: true, keepsLinks: true, vague: true},
		"MKD is not allowed":                   {before: refusesMKD("550 not allowed", 0)},
		// The folder to try RMD with is not there, so that RMD is refused for it proves nothing.
		"RMD deletes everything, MKD is not allowed":       {takesAll: true, facts: "pure-ftpd", before: refusesMKD("550 not allowed", 0)},
		"RMD deletes everything, MKD is allowed only once": {takesAll: true, facts: "pure-ftpd", before: refusesMKD("550 not allowed", 1)},
		"RMD deletes everything but an empty folder": {takesAll: true, facts: "pure-ftpd", before: func(command, argument string) string {
			if strings.HasPrefix(argument, "/"+ftpTrash+"/fb-empty.partial") && (command == "RMD" || command == "MKD" && strings.Count(argument, "fb-empty") == 2) {
				return "550 not allowed"
			}
			return ""
		}},
		"RMD is not allowed": {facts: "pure-ftpd", before: func(command, _ string) string {
			if command == "RMD" {
				return "550 not allowed"
			}
			return ""
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := New(runtime)
			to := ftpServer(t, config)
			to.write("precious/a", "A")
			to.write(ftpTrash+"/folder/file", "x")
			to.write(ftpTrash+"/file", "x")
			link(t, to.root, ftpTrash+"/link", filepath.Join(to.root, "precious/a"))
			link(t, to.root, ftpTrash+"/folder/link", filepath.Join(to.root, "precious"))
			folder(t, to.root, ftpTrash+"/empty")
			before := tree(t, to.root)
			switch name { // what is left of the attempt
			case "RMD is not allowed":
				before[ftpTrash+"/fb-empty.partial/fb-empty.partial/"] = ""
				fallthrough
			case "RMD deletes everything but an empty folder":
				before[ftpTrash+"/fb-empty.partial/"] = ""
			}
			for _, ask := range []bool{false, true} {
				news, err := eraseOnFTP(t.Context(), t, files, to, ask, "folder", "file", "link", "empty", "nothing")
				if ask && err != nil {
					t.Errorf("Ask: %v", err)
				} else if !ask {
					// The rights of the account can be others tomorrow, and the server is the same.
					wantCode(t, err, wire.CodeCannotErase)
					if can, want := errors.As(err, new(queue.AfterAChange)), config.before != nil; can != want {
						t.Errorf("another try can help: %v, want %v: %v", can, want, err)
					}
				}
				news.want(t, 0)
				files.Tidy(t.Context(), to.at(ftpTrash))
				wantTree(t, to.root, before)
			}
		})
	}
}

// refusesMKD makes a server refuse to make more than some folders on a connection of an erase.
func refusesMKD(answer string, most int32) func(command, argument string) string {
	var made atomic.Int32
	return func(command, _ string) string {
		switch command {
		case "STAT": // the first thing that is asked on such a connection
			made.Store(0)
		case "MKD":
			if made.Add(1) > most {
				return answer
			}
		}
		return ""
	}
}

// Another account has put a link where the engine makes the folder to try RMD with, and it leads to one that is not
// empty. That RMD does not delete the link says nothing about folders, and a server that deletes everything can follow the
// link. So it is not even asked.
func TestEraseOnFTPTriesRMDWithAFolderOfItsOwn(t *testing.T) {
	t.Parallel()
	for name, config := range map[string]ftpConfig{
		"vsftpd": {}, "proftpd": {facts: "proftpd"}, "pure-ftpd": {facts: "pure-ftpd"},
		"links look like folders": {facts: "pure-ftpd", followsLinks: true}, "always the same words": {facts: "pure-ftpd", followsLinks: true, vague: true},
	} {
		for _, isThere := range []bool{false, true} { // where the link leads to
			for _, takesAll := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, there %t, RMD deletes everything %t", name, isThere, takesAll), func(t *testing.T) {
					t.Parallel()
					config := config // of this test alone
					config.takesAll = takesAll
					files, to := New(runtime), ftpServer(t, config)
					to.write(ftpTrash+"/folder/file", "x")
					to.write("docs/filebridge-trash/2026-12-24_090000_aaaabbbbcccc/x", "x")
					to.write("precious/a", "A")
					if isThere {
						folder(t, to.root, "precious/fb-empty.partial")
					}
					link(t, to.root, ftpTrash+"/fb-empty.partial", filepath.Join(to.root, "precious"))
					before := tree(t, to.root)
					for _, ask := range []bool{false, true} {
						news, err := eraseOnFTP(t.Context(), t, files, to, ask, "folder")
						if ask && err != nil {
							t.Errorf("Ask: %v", err)
						} else if !ask {
							wantCode(t, err, wire.CodeCannotErase)
						}
						news.want(t, 0)
						files.Tidy(t.Context(), to.at(ftpTrash))
						wantTree(t, to.root, before)
					}
				})
			}
		}
	}
}

// The link leads to a folder that looks like one of the engine. Where the server shows the link, that one stays too.
func TestEraseOnFTPKeepsAFolderLikeThatOfATry(t *testing.T) {
	t.Parallel()
	everyFTP(t, func(t *testing.T, to *target, _ string) {
		to.write(ftpTrash+"/file", "x")
		folder(t, to.root, "precious/fb-empty.partial")
		link(t, to.root, ftpTrash+"/fb-empty.partial", filepath.Join(to.root, "precious"))
		before := tree(t, to.root)
		news, err := eraseOnFTP(t.Context(), t, New(runtime), to, false, "file")
		wantCode(t, err, wire.CodeCannotErase)
		news.want(t, 0)
		New(runtime).Tidy(t.Context(), to.at(ftpTrash))
		wantTree(t, to.root, before)
	})
}

// What has the name of this folder is no link, but it is not that of an earlier call either.
func TestEraseOnFTPKeepsWhatHasTheNameOfATry(t *testing.T) {
	t.Parallel()
	for name, config := range ftpKinds {
		for _, inside := range []string{"/x", "/x/fb-empty.partial", "/fb-empty.partial", "/fb-empty.partial/x", "", "/x and an empty one"} {
			t.Run(name+inside, func(t *testing.T) {
				t.Parallel()
				config := config // of this test alone
				config.takesAll = true
				to := ftpServer(t, config)
				to.write(ftpTrash+"/file", "x")
				to.write(ftpTrash+"/fb-empty.partial"+inside, "somebody else's")
				if inside == "/x and an empty one" {
					folder(t, to.root, ftpTrash+"/fb-empty.partial/fb-empty.partial")
				}
				before := tree(t, to.root)
				for _, ask := range []bool{false, true} {
					news, err := eraseOnFTP(t.Context(), t, New(runtime), to, ask, "file")
					if !ask {
						if wantCode(t, err, wire.CodeCannotErase); !errors.As(err, new(queue.AfterAChange)) {
							t.Errorf("when somebody has deleted it, another try helps: %v", err)
						}
					} else if err != nil {
						t.Errorf("Ask: %v", err)
					}
					news.want(t, 0)
					New(runtime).Tidy(t.Context(), to.at(ftpTrash))
					wantTree(t, to.root, before)
				}
			})
		}
	}
}

// The connection was lost while an earlier call has removed these folders again. Any part of them can be left.
func TestEraseOnFTPAfterAnInterruptedTry(t *testing.T) {
	t.Parallel()
	for _, left := range []string{"/fb-empty.partial", "/fb-empty.partial/fb-empty.partial"} {
		everyFTP(t, func(t *testing.T, to *target, _ string) {
			to.write(ftpTrash+"/a", "A")
			folder(t, to.root, ftpTrash+left)
			news, err := eraseOnFTP(t.Context(), t, New(runtime), to, false, "a")
			if err != nil {
				t.Fatal(err)
			}
			news.want(t, 1, "a")
			wantTree(t, to.root, map[string]string{"docs/": "", "docs/filebridge-trash/": "", ftpTrash + "/": ""})
		})
	}
}

// There is no room for the folder at the moment.
func TestEraseOnFTPWithoutRoomForAFolder(t *testing.T) {
	t.Parallel()
	for name, config := range ftpKinds {
		for _, most := range []int32{0, 1} {
			t.Run(fmt.Sprintf("%s after %d", name, most), func(t *testing.T) {
				t.Parallel()
				config := config // of this test alone
				config.before = refusesMKD("452 No space left", most)
				to := ftpServer(t, config)
				to.write(ftpTrash+"/file", "x")
				before := tree(t, to.root)
				news, err := eraseOnFTP(t.Context(), t, New(runtime), to, false, "file")
				if wantCode(t, err, wire.CodeRemoteUnreachable); !strings.Contains(err.Error(), "No space left") {
					t.Errorf("the user cannot know why: %v", err)
				}
				news.want(t, 0)
				wantTree(t, to.root, before)
			})
		}
	}
}

// A server that is busy has not said that it leaves a full folder alone.
func TestEraseOnFTPWhereRMDIsBusy(t *testing.T) {
	t.Parallel()
	for name, config := range ftpKinds {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			config.takesAll = true
			config.before = func(command, argument string) string {
				if command == "RMD" && strings.HasSuffix(argument, ftpOperation+"/fb-empty.partial") {
					return "450 Busy"
				}
				return ""
			}
			to := ftpServer(t, config)
			to.write(ftpTrash+"/folder/file", "x")
			for _, ask := range []bool{false, true} {
				news, err := eraseOnFTP(t.Context(), t, New(runtime), to, ask, "folder")
				wantCode(t, err, wire.CodeRemoteUnreachable)
				news.want(t, 0)
				New(runtime).Tidy(t.Context(), to.at(ftpTrash))
				to.wantFile(t, ftpTrash+"/folder/file", "x")
			}
		})
	}
}

// The server is busy when it is asked about the folder of the operation, at the beginning or before a folder is moved.
func TestEraseOnFTPWhereTheTrashIsBusy(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"proftpd", "pure-ftpd"} { // vsftpd is asked in another way
		for busy := int32(1); busy <= 2; busy++ {
			t.Run(fmt.Sprintf("%s, question %d", kind, busy), func(t *testing.T) {
				t.Parallel()
				config := ftpKinds[kind]
				var asked atomic.Int32
				config.before = func(command, argument string) string {
					if command == "RMD" && strings.HasSuffix(argument, "/"+ftpOperation) && asked.Add(1) == busy {
						return "450 Busy"
					}
					return ""
				}
				to := ftpServer(t, config)
				to.write(ftpTrash+"/folder/file", "x")
				before := tree(t, to.root)
				news, err := eraseOnFTP(t.Context(), t, New(runtime), to, false, "folder")
				wantCode(t, err, wire.CodeRemoteUnreachable)
				news.want(t, 0)
				wantTree(t, to.root, before)
				if news, err = eraseOnFTP(t.Context(), t, New(runtime), to, false, "folder"); err != nil {
					t.Fatal(err)
				}
				news.want(t, 2, "folder")
			})
		}
	}
}

// The user can do something about this.
func TestEraseOnFTPWithoutMLSD(t *testing.T) {
	t.Parallel()
	server := ftpServer(t, ftpKinds["proftpd"])
	c, err := connections.Connection(server.id)
	if err != nil {
		t.Fatal(err)
	}
	options := maps.Clone(c.Options)
	options["disable_mlsd"] = "true"
	to := onDisk(t, connect(t, "ftp", "", options), server.root)
	hasLabel(t, to.id, "The office") // through an encrypted folder there, nobody finds the option
	to.write(ftpTrash+"/file", "x")
	_, err = eraseOnFTP(t.Context(), t, New(runtime), to, false, "file")
	if wantCode(t, err, wire.CodeCannotErase); !strings.Contains(err.Error(), "“The office” has the option disable_mlsd on") || !errors.As(err, new(queue.AfterAChange)) {
		t.Errorf("the user cannot know why, or that it can change: %v", err)
	}
	to.wantFile(t, ftpTrash+"/file", "x")
}

// In a folder that several accounts share, another one can put a link in the place of a folder of the trash. It can
// lead anywhere, also to a folder beside it, where some servers give the same numbers.
func TestEraseOnFTPFollowsNoLinkToTheTrash(t *testing.T) {
	t.Parallel()
	test := func(t *testing.T, to *target, place, leadsTo string) {
		files := New(runtime)
		folder(t, to.root, folderOf(place))
		inside := leadsTo + strings.TrimPrefix(ftpTrash, place)
		to.write(inside+"/thing/a", "A")
		to.write(inside+"/file", "x")
		link(t, to.root, place, filepath.Join(to.root, leadsTo))
		before := tree(t, to.root)
		for _, things := range [][]string{{"thing", "file"}, {"file"}, {"nothing"}} {
			for _, ask := range []bool{false, true} {
				news, err := eraseOnFTP(t.Context(), t, files, to, ask, things...)
				wantCode(t, err, wire.CodeChanged)
				news.want(t, 0)
				files.Tidy(t.Context(), to.at(ftpTrash))
				wantTree(t, to.root, before)
			}
		}
	}
	for _, place := range []string{"docs/filebridge-trash", ftpTrash} {
		for _, leadsTo := range []string{"elsewhere/x", folderOf(place) + "/x"} {
			t.Run(nameOf(place)+" to "+folderOf(leadsTo), func(t *testing.T) {
				everyFTP(t, func(t *testing.T, to *target, _ string) { test(t, to, place, leadsTo) })
				for name, start := range ftpWithoutLinks {
					t.Run(name+" without links", func(t *testing.T) {
						t.Parallel()
						test(t, start(t), place, leadsTo)
					})
				}
			})
		}
	}
	// Where a list or the path shows the link, nothing is made in the other folder either.
	for name, config := range ftpKinds {
		t.Run("nothing is made on "+name, func(t *testing.T) {
			t.Parallel()
			config.before = func(command, argument string) string {
				if command == "MKD" {
					t.Errorf("MKD %s", argument)
				}
				return ""
			}
			test(t, ftpServer(t, config), ftpTrash, "elsewhere/x")
		})
	}
}

// The user can work in a folder that a link leads to. Only what is below the trash has to be real.
func TestEraseOnFTPBelowALink(t *testing.T) {
	t.Parallel()
	test := func(t *testing.T, to *target) {
		files := New(runtime)
		to.write("real/docs/keep", "K")
		link(t, to.root, "docs", "real/docs")
		after := tree(t, to.root)
		to.write(ftpTrash+"/thing/sub/a", "x")
		to.write(ftpTrash+"/file", "x")
		staysInside(t, to.root)
		news, err := eraseOnFTP(t.Context(), t, files, to, false, "thing", "file")
		if err != nil {
			t.Fatal(err)
		}
		news.want(t, 4, "thing", "file")
		files.Tidy(t.Context(), to.at(ftpTrash))
		wantTree(t, to.root, after)
	}
	everyFTP(t, func(t *testing.T, to *target, _ string) { test(t, to) })
	for name, start := range ftpWithoutLinks {
		t.Run(name+" without links", func(t *testing.T) {
			t.Parallel()
			test(t, start(t))
		})
	}
}

// Entries of the list can seem to be inside of a thing although the way to them leads through a link. What is
// behind that stays, so the caller hears of each link before anything of the thing is gone.
func TestEraseOnFTPTellsOfLinks(t *testing.T) {
	needsDiskOfUnix(t)
	t.Parallel()
	const trash = ".filebridge-trash/2026-12-24_100000_a"
	test := func(t *testing.T, to *target, areAbsolute bool) {
		files := New(runtime)
		to.write("far/"+trash+"/x", "X")
		to.write("far/sub/"+trash+"/y", "Y")
		to.write("docs/beside/"+trash+"/x", "B")
		to.write(ftpTrash+"/home/real/"+trash+"/z", "Z")
		to.write(ftpTrash+"/home/a", "A")
		for name, leadsTo := range map[string]string{"home/far": "far", "home/real/far": "far/sub", "home/other": "far", "link": "far"} {
			name = ftpTrash + "/" + name
			if leadsTo = strings.Repeat("../", strings.Count(name, "/")) + leadsTo; areAbsolute {
				leadsTo = filepath.Join(to.root, filepath.Dir(name), leadsTo)
			}
			link(t, to.root, name, leadsTo)
		}
		link(t, to.root, ftpTrash+"/near", "other")
		to.write(ftpTrash+"/other/"+trash+"/x", "O")
		staysInside(t, to.root)
		e := queue.Erase{Folder: to.at(ftpTrash), Operation: ftpOperation}
		for name, holds := range map[string][]string{
			"home": {"far/" + trash, "far/sub/" + trash, "gone/" + trash, "real/" + trash, "real/far/" + trash},
			"link": {trash, "sub/" + trash}, "near": {trash},
		} {
			e.Things = append(e.Things, queue.Erased{ID: idOnFTP(name), Name: name, Holds: holds})
		}
		before, full := tree(t, to.root), errors.New("the disk with the list is full")
		err := files.Erase(t.Context(), e, queue.Erasing{
			Gone: func(int64) {}, Ended: func(name string, _ bool, err error) { t.Errorf("%s has ended: %v", name, err) },
			Link: func(string, string) error { return full },
		})
		if !errors.Is(err, full) {
			t.Errorf("without the list: %v", err)
		}
		wantTree(t, to.root, before)

		news, err := eraseThings(t.Context(), t, files, to, e)
		if err != nil {
			t.Fatal(err)
		}
		news.want(t, news.gone, "home", "link", "near")
		if want := map[string]int{"home:far": 1, "home:real/far": 1, "link:": 1, "near:": 1}; !maps.Equal(news.links, want) {
			t.Errorf("links: %v, want %v", news.links, want)
		}
		for name := range before {
			if strings.HasPrefix(name, ftpTrash+"/") && name != ftpTrash+"/" && !strings.HasPrefix(name, ftpTrash+"/other/") {
				delete(before, name)
			}
		}
		wantTree(t, to.root, before)
	}
	everyFTP(t, func(t *testing.T, to *target, _ string) { test(t, to, false) })
	for name, start := range ftpWithoutLinks {
		t.Run(name+" without links", func(t *testing.T) {
			t.Parallel()
			test(t, start(t), true) // the others lead nowhere as soon as the folder is moved, and stay
		})
	}
}

// rclone shows a space at the end of a name that has another character on the server. So the place in Holds has to be
// translated too, and the user hears the name that the list has.
func TestEraseOnFTPTellsOfLinksBehindOddNames(t *testing.T) {
	needsDiskOfUnix(t)
	t.Parallel()
	const trash = ".filebridge-trash/2026-12-24_100000_a"
	everyFTP(t, func(t *testing.T, to *target, _ string) {
		to.write("far/"+trash+"/x", "X")
		to.write(ftpTrash+"/home/space␠/a", "x")
		to.write(ftpTrash+"/other", "x")
		link(t, to.root, ftpTrash+"/home/space␠/link", filepath.Join(to.root, "far"))
		staysInside(t, to.root)
		news, err := eraseThings(t.Context(), t, New(runtime), to, queue.Erase{
			Folder: to.at(ftpTrash), Operation: ftpOperation, Things: []queue.Erased{
				{ID: idOnFTP("home"), Name: "home", Holds: []string{"space /link/" + trash}}, {ID: idOnFTP("other"), Name: "other", Holds: []string{"space /Ha\xff"}},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if stays := news.ended["other"]; stays == nil || !strings.Contains(stays.Error(), `/other/space /Ha\xff"`) {
			t.Errorf("the user cannot know what stays: %v", stays)
		}
		delete(news.ended, "other")
		news.want(t, 4, "home")
		if want := map[string]int{"home:space /link": 1}; !maps.Equal(news.links, want) {
			t.Errorf("links: %v, want %v", news.links, want)
		}
		to.wantFile(t, "far/"+trash+"/x", "X")
	})
}

// The disk to which a link leads is not mounted now, or nobody may open the folder. What is behind the link stays all the
// same, so the caller has to hear of it.
func TestEraseOnFTPTellsOfLinksThatCannotBeOpened(t *testing.T) {
	t.Parallel()
	const trash = ".filebridge-trash/2026-12-24_100000_a"
	test := func(t *testing.T, to *target, leadsTo string) {
		opensFolders(t, to)
		to.write("closed/"+trash+"/x", "X")
		to.write(ftpTrash+"/home/in/a", "x")
		for _, name := range []string{"home/in/link", "link"} {
			link(t, to.root, ftpTrash+"/"+name, filepath.Join(to.root, leadsTo))
		}
		staysInside(t, to.root)
		if err := os.Chmod(filepath.Join(to.root, "closed"), 0); err != nil {
			t.Fatal(err)
		}
		news, err := eraseThings(t.Context(), t, New(runtime), to, queue.Erase{
			Folder: to.at(ftpTrash), Operation: ftpOperation, Things: []queue.Erased{
				{ID: idOnFTP("home"), Name: "home", Holds: []string{"gone/" + trash, "in/link/" + trash, "gone/" + trash + "2"}}, {ID: idOnFTP("link"), Name: "link", Holds: []string{trash}},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		news.want(t, 5, "home", "link")
		if want := map[string]int{"home:in/link": 1, "link:": 1}; !maps.Equal(news.links, want) {
			t.Errorf("links: %v, want %v", news.links, want)
		}
	}
	for _, leadsTo := range []string{"not mounted", "closed"} {
		if leadsTo == "closed" && (os.Geteuid() == 0 || system.GOOS == "windows") {
			continue // no folder is
		}
		t.Run(leadsTo, func(t *testing.T) {
			everyFTP(t, func(t *testing.T, to *target, _ string) { test(t, to, leadsTo) })
			for name, start := range ftpWithoutLinks {
				if leadsTo == "closed" { // no list shows the others, so they stay
					t.Run(name+" without links", func(t *testing.T) {
						t.Parallel()
						test(t, start(t), leadsTo)
					})
				}
			}
		})
	}
}

// The server does not open a folder on the way, but a list shows it. So a link can be in it, and nobody may say that there is
// none.
func TestEraseOnFTPWithAClosedFolderOnTheWay(t *testing.T) {
	needsDiskOfUnix(t)
	t.Parallel()
	const trash = ".filebridge-trash/2026-12-24_100000_a"
	fill := func(t *testing.T, to *target) queue.Erase {
		to.write("far/"+trash+"/x", "X")
		to.write(ftpTrash+"/home/in/a", "x")
		to.write(ftpTrash+"/file", "x")
		link(t, to.root, ftpTrash+"/home/in/link", filepath.Join(to.root, "far"))
		staysInside(t, to.root)
		return queue.Erase{Folder: to.at(ftpTrash), Operation: ftpOperation, Things: []queue.Erased{
			{ID: idOnFTP("home"), Name: "home", Holds: []string{"in/link/" + trash}}, {ID: idOnFTP("file"), Name: "file"},
		}}
	}
	for name, config := range ftpKindsWithoutLinks() {
		t.Run("for a moment, "+name, func(t *testing.T) {
			t.Parallel()
			var isDone atomic.Bool
			config.before = func(command, argument string) string {
				if command == "CWD" && strings.HasSuffix(argument, "/home/in") && !isDone.Swap(true) {
					return "550 Too many open files"
				}
				return ""
			}
			to := ftpServer(t, config)
			news, err := eraseThings(t.Context(), t, New(runtime), to, fill(t, to))
			if err != nil {
				t.Fatal(err)
			}
			if news.want(t, 5, "home", "file"); news.links["home:in/link"] != 1 {
				t.Errorf("links: %v", news.links)
			}
		})
	}
	t.Run("for ever", func(t *testing.T) {
		if os.Geteuid() == 0 || system.GOOS == "windows" {
			t.Skip("no folder is closed")
		}
		everyFTP(t, func(t *testing.T, to *target, _ string) {
			e := fill(t, to)
			opensFolders(t, to)
			if err := os.Chmod(filepath.Join(to.root, ftpTrash, "home/in"), 0); err != nil {
				t.Fatal(err)
			}
			news, err := eraseThings(t.Context(), t, New(runtime), to, e)
			if err != nil {
				t.Fatal(err)
			}
			if stays := news.ended["home"]; wire.CodeOf(stays) != wire.CodeRemoteDenied || news.partly["home"] || !strings.Contains(stays.Error(), `/home/in"`) {
				t.Errorf("the user cannot know what stays: %v", stays)
			}
			delete(news.ended, "home")
			news.want(t, 1, "file")
		})
	})
}

// The server ends the connection when it is asked about a folder on the way. After that, an answer could be that to an older
// question, so nothing more is sent, and everything stays.
func TestEraseOnFTPEndsWithTheConnection(t *testing.T) {
	t.Parallel()
	for name, config := range ftpKinds {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			isOver, after := false, []string{}
			config.before = func(command, argument string) string {
				mu.Lock()
				defer mu.Unlock()
				if isOver {
					after = append(after, command+" "+argument)
				}
				if command == "CWD" && strings.HasSuffix(argument, "/home/in") {
					isOver = true
					return "421 Timeout" // and it still reads what comes, unlike a real one
				}
				return ""
			}
			to := ftpServer(t, config)
			for _, name := range []string{"a", "home/in/x", "z/y"} {
				to.write(ftpTrash+"/"+name, "x")
			}
			staysInside(t, to.root)
			before := tree(t, to.root)
			said := map[string]error{}
			err := New(runtime).Erase(t.Context(), queue.Erase{Folder: to.at(ftpTrash), Operation: ftpOperation, Things: []queue.Erased{
				{ID: idOnFTP("a"), Name: "a"}, {ID: idOnFTP("home"), Name: "home", Holds: []string{"in/other"}}, {ID: idOnFTP("z"), Name: "z", Holds: []string{"other"}},
			}}, queue.Erasing{Gone: func(int64) {}, Ended: func(name string, _ bool, err error) { said[name] = err }, Link: func(string, string) error { return nil }})
			if wantCode(t, err, wire.CodeRemoteUnreachable); len(said) != 3 {
				t.Errorf("the call does not say of all things that it has not touched them: %v", said)
			}
			wantTree(t, to.root, before)
			mu.Lock()
			defer mu.Unlock()
			after = slices.DeleteFunc(after, func(command string) bool { return command == "PWD " || command == "QUIT " }) // the first came with the question
			if len(after) > 0 {
				t.Errorf("%q was sent after the end", after)
			}
		})
	}
}

// The server is busy with a folder on the way to other entries. Only that thing waits, and the call says so.
func TestEraseOnFTPWithABusyFolderOnTheWay(t *testing.T) {
	t.Parallel()
	for kind, config := range ftpKinds {
		for _, busy := range []string{"CWD", "MLSD", "RMD"} {
			if kind == "vsftpd" && busy != "CWD" {
				continue // it is not asked for these
			}
			t.Run(kind+", "+busy, func(t *testing.T) {
				t.Parallel()
				config := config // of this test alone
				var isFree atomic.Bool
				config.before = func(command, argument string) string {
					if command == busy && strings.HasSuffix(argument, "/home/in") && !isFree.Load() {
						return "450 Input/output error"
					}
					return ""
				}
				to := ftpServer(t, config)
				for _, name := range []string{"a", "b/c", "home/in/x", "z"} {
					to.write(ftpTrash+"/"+name, "x")
				}
				staysInside(t, to.root)
				e := queue.Erase{Folder: to.at(ftpTrash), Operation: ftpOperation, Things: []queue.Erased{
					{ID: idOnFTP("a"), Name: "a"}, {ID: idOnFTP("b"), Name: "b"}, {ID: idOnFTP("home"), Name: "home", Holds: []string{"in/other"}}, {ID: idOnFTP("z"), Name: "z"},
				}}
				for range 2 {
					news, err := eraseThings(t.Context(), t, New(runtime), to, e)
					if wantCode(t, err, wire.CodeRemoteUnreachable); !strings.Contains(err.Error(), "Input/output error") {
						t.Errorf("the user cannot know why: %v", err)
					}
					news.want(t, news.gone, "a", "b", "z")
					to.wantFile(t, ftpTrash+"/home/in/x", "x")
				}
				isFree.Store(true)
				news, err := eraseThings(t.Context(), t, New(runtime), to, e)
				if err != nil {
					t.Fatal(err)
				}
				news.want(t, 3, "a", "b", "home", "z")
			})
		}
	}
}

// The server has no time to delete one thing. That is no reason for ever, so the code says that it can be tried again.
func TestEraseOnFTPWithABusyThing(t *testing.T) {
	t.Parallel()
	for name, config := range ftpKinds {
		for _, c := range []struct{ busy, thing string }{
			{"DELE file", "file"}, {"RMD empty", "empty"}, {"DELE x", "folder"}, {"MKD fb-" + idOnFTP("folder") + ".partial", "folder"},
			{"RMD fb-" + idOnFTP("folder") + ".partial", "folder"},
		} {
			t.Run(name+", "+c.busy, func(t *testing.T) {
				t.Parallel()
				config := config // of this test alone
				var isFree atomic.Bool
				config.before = func(command, argument string) string {
					if command+" "+nameOf(argument) == c.busy && !isFree.Load() {
						return "450 Busy"
					}
					return ""
				}
				to := ftpServer(t, config)
				to.write(ftpTrash+"/file", "x")
				to.write(ftpTrash+"/folder/x", "x")
				folder(t, to.root, ftpTrash+"/empty")
				open := []string{"file", "folder", "empty"}
				news, err := eraseOnFTP(t.Context(), t, New(runtime), to, false, open...)
				if err != nil {
					t.Fatal(err)
				}
				for _, name := range open {
					if err := news.ended[name]; name == c.thing {
						if wantCode(t, err, wire.CodeRemoteUnreachable); !strings.Contains(err.Error(), "450 Busy") {
							t.Errorf("the user cannot know why: %v", err)
						}
					} else if err != nil {
						t.Errorf("%s: %v", name, err)
					}
				}
				isFree.Store(true)
				if news, err = eraseOnFTP(t.Context(), t, New(runtime), to, false, c.thing); err != nil || news.ended[c.thing] != nil {
					t.Errorf("%v, %v", err, news.ended)
				}
				wantTree(t, to.root, map[string]string{"docs/": "", "docs/filebridge-trash/": "", ftpTrash + "/": ""})
			})
		}
	}
}

// Such a name is on the way to another entry of the trash. Only that thing stays, and the others go.
func TestEraseOnFTPWithNamesInAThingThatCannotBeSent(t *testing.T) {
	if system.GOOS == "darwin" {
		t.Skip("the disks of a Mac take only names in UTF-8")
	}
	t.Parallel()
	everyFTP(t, func(t *testing.T, to *target, _ string) {
		for _, name := range []string{"a/in/Ha\xff/x", "a/y", "z"} {
			to.write(ftpTrash+"/"+name, "x")
		}
		staysInside(t, to.root)
		before := tree(t, filepath.Join(to.root, ftpTrash, "a"))
		for call := range 2 {
			news, err := eraseThings(t.Context(), t, New(runtime), to, queue.Erase{
				Folder: to.at(ftpTrash), Operation: ftpOperation, Things: []queue.Erased{
					{ID: idOnFTP("a"), Name: "a", Kind: wire.Folder, Holds: []string{"in/Ha\xff"}}, {ID: idOnFTP("z"), Name: "z", Kind: wire.File},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if stays := news.ended["a"]; stays == nil || !strings.Contains(stays.Error(), `/a/in/Ha\xff"`) || news.partly["a"] {
				t.Errorf("%v, partly %t", stays, news.partly["a"])
			}
			delete(news.ended, "a")
			news.want(t, []int64{1, 0}[call], "z")
		}
		wantTree(t, filepath.Join(to.root, ftpTrash, "a"), before)
	})
}

// Somebody empties a folder on the way to other entries after the list, so the question whether it is a link deletes it.
// If nobody waits any more, the call must not say that it has not touched the thing.
func TestEraseOnFTPSaysNothingOfAFolderThatAQuestionMayHaveDeleted(t *testing.T) {
	t.Parallel()
	const trash = "filebridge-trash/2026-12-24_090000_aaaabbbbcccc"
	for _, kind := range []string{"proftpd", "pure-ftpd"} { // vsftpd shows where a folder is
		for _, c := range []struct {
			emptied     string // when the engine asks about it
			endsAt      string // a command
			isUntouched bool   // the call says so
		}{
			{"thing", "RMD thing", false}, {"thing/inner", "RMD thing/inner", false},
			{"nothing", "CWD thing/inner/filebridge-trash", true}, // what the server has refused is over
			{"thing/inner", "SITE", false},                        // when it has refused two more
		} {
			isEnd := func(command string) bool {
				return command == c.endsAt || c.endsAt == "SITE" && strings.HasPrefix(command, "SITE ")
			}
			t.Run(kind+", "+c.emptied+", the answer is lost at "+c.endsAt, func(t *testing.T) {
				t.Parallel()
				config := ftpKinds[kind]
				var isLost atomic.Bool
				config.after = func(command, argument string) bool {
					return isEnd(command+" "+strings.TrimPrefix(argument, "/"+ftpTrash+"/")) && !isLost.Swap(true)
				}
				to, e := emptiesOnQuestion(t, config, c.emptied, func(string) string { return "" }, trash)
				said := map[string]error{}
				err := New(runtime).Erase(t.Context(), e, queue.Erasing{
					Gone: func(int64) {}, Ended: func(name string, _ bool, err error) { said[name] = err }, Link: func(string, string) error { return nil },
				})
				wantCode(t, err, wire.CodeRemoteUnreachable)
				if end, isSaid := said["thing"]; isSaid != c.isUntouched || end != nil && end != err {
					t.Errorf("the call says that it has not touched the thing: %t, %v", isSaid, end)
				}
				news, err := eraseThings(t.Context(), t, New(runtime), to, e)
				if err != nil {
					t.Fatal(err)
				}
				news.want(t, news.gone, "thing")
			})
			t.Run(kind+", "+c.emptied+", cancelled at "+c.endsAt, func(t *testing.T) {
				t.Parallel()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				to, e := emptiesOnQuestion(t, ftpKinds[kind], c.emptied, func(command string) string {
					if isEnd(command) {
						cancel()
					}
					return ""
				}, trash)
				said := map[string]error{}
				err := New(runtime).Erase(ctx, e, queue.Erasing{
					Gone: func(int64) {}, Ended: func(name string, _ bool, err error) { said[name] = err }, Link: func(string, string) error { return nil },
				})
				if !errors.Is(err, context.Canceled) {
					t.Errorf("the call was not cancelled: %v", err)
				}
				if _, isSaid := said["thing"]; isSaid != c.isUntouched {
					t.Errorf("the call says that it has not touched the thing: %t", isSaid)
				}
				news, err := eraseThings(t.Context(), t, New(runtime), to, e)
				if err != nil {
					t.Fatal(err)
				}
				news.want(t, news.gone, "thing")
			})
		}
		for _, c := range []struct {
			emptied  string
			noRename bool
			odd      string // the answer to the last question
			gone     int64
			code     wire.Code
		}{
			{"nothing", false, "", 7, ""}, {"thing", false, "", 1, ""}, {"thing/inner", false, "", 4, ""},
			{"thing", true, "", 1, ""}, // it is gone, although nobody can ask for the name
			// The rest stays.
			{"thing/inner", true, "", 1, wire.CodeInUse}, {"thing/inner", false, "550 Something odd", 1, wire.CodeInUse},
			{"nothing", false, "450 Busy", 0, wire.CodeRemoteUnreachable}, // so does everything, until the next try
		} {
			t.Run(fmt.Sprintf("%s, %s, without renames %t, %s", kind, c.emptied, c.noRename, c.odd), func(t *testing.T) {
				t.Parallel()
				to, e := emptiesOnQuestion(t, ftpKinds[kind], c.emptied, func(command string) string {
					switch {
					case c.noRename && strings.HasPrefix(command, "RNFR "):
						return "550 Rename/move failure"
					case command == "RMD thing/other":
						return c.odd
					}
					return ""
				}, trash)
				news, err := eraseThings(t.Context(), t, New(runtime), to, e)
				if c.code == wire.CodeRemoteUnreachable {
					wantCode(t, err, c.code)
					news.want(t, 0)
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if c.code == "" {
					news.want(t, c.gone, "thing")
				} else if wantCode(t, news.ended["thing"], c.code); news.gone != c.gone || !news.partly["thing"] {
					t.Errorf("%+v", news)
				}
			})
		}
	}
}

// A question has deleted a folder of a thing, and then somebody takes the rest away. Without renames, nobody can tell what
// has become of that.
func TestEraseOnFTPOfAThingThatDisappearsAfterAQuestion(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"proftpd", "pure-ftpd"} {
		for emptied, partly := range map[string]bool{"thing/inner": true, "nothing": false} {
			t.Run(kind+", "+emptied, func(t *testing.T) {
				t.Parallel()
				var to *target
				var e queue.Erase
				to, e = emptiesOnQuestion(t, ftpKinds[kind], emptied, func(command string) string {
					if command == "DELE thing" {
						if err := os.Rename(filepath.Join(to.root, ftpTrash, "thing"), filepath.Join(to.root, "taken away")); err != nil {
							t.Error(err)
						}
					}
					if strings.HasPrefix(command, "RNFR ") {
						return "550 Rename/move failure"
					}
					return ""
				}, "filebridge-trash/2026-12-24_090000_aaaabbbbcccc")
				news, err := eraseThings(t.Context(), t, New(runtime), to, e)
				if err != nil {
					t.Fatal(err)
				}
				if news.ended["thing"] == nil || news.partly["thing"] != partly {
					t.Errorf("the thing has ended with %v, partly %t, want %t", news.ended["thing"], news.partly["thing"], partly)
				}
			})
		}
	}
}

// A folder can go between two questions of the engine about it. A request of a call that was cancelled can do that too, because the
// server has it already.
func TestEraseOnFTPWithAFolderThatGoesDuringAQuestion(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"proftpd", "pure-ftpd"} { // vsftpd shows where a folder is
		for _, name := range []string{"thing/inner", "thing"} {
			t.Run(kind+", "+name, func(t *testing.T) {
				t.Parallel()
				var to *target
				var isDone atomic.Bool
				to, e := emptiesOnQuestion(t, ftpKinds[kind], "nothing", func(command string) string {
					if command == rcl.FTPFacts+" "+name && !isDone.Swap(true) {
						if err := os.RemoveAll(filepath.Join(to.root, ftpTrash, filepath.FromSlash(name))); err != nil {
							t.Error(err)
						}
					}
					return ""
				}, "filebridge-trash/2026-12-24_090000_aaaabbbbcccc")
				news, err := eraseThings(t.Context(), t, New(runtime), to, e)
				if err != nil {
					t.Fatal(err)
				}
				news.want(t, news.gone, "thing")
				if !isDone.Load() {
					t.Error("nobody has asked for the folder")
				}
			})
		}
	}
}

// emptiesOnQuestion starts a server with a thing. Right before the server is asked with RMD about the one folder, this is
// emptied. before sees each command with the path from the folder of the operation.
func emptiesOnQuestion(t *testing.T, config ftpConfig, emptied string, before func(command string) string, trash string) (*target, queue.Erase) {
	t.Helper()
	var to *target
	var isDone atomic.Bool
	config.before = func(command, argument string) string {
		command += " " + strings.TrimPrefix(argument, "/"+ftpTrash+"/")
		if command == "RMD "+emptied && !isDone.Swap(true) {
			for _, entry := range namesIn(filepath.Join(to.root, ftpTrash, emptied)) {
				if err := os.RemoveAll(filepath.Join(to.root, ftpTrash, emptied, entry.Name())); err != nil {
					t.Error(err)
				}
			}
		}
		return before(command)
	}
	to = ftpServer(t, config)
	to.write(ftpTrash+"/thing/inner/"+trash+"/x", "x")
	to.write(ftpTrash+"/thing/other/y", "y")
	staysInside(t, to.root)
	return to, queue.Erase{Folder: to.at(ftpTrash), Operation: ftpOperation, Things: []queue.Erased{
		{ID: idOnFTP("thing"), Name: "thing", Kind: wire.Folder, Holds: []string{"inner/" + trash, "other"}},
	}}
}

func TestEraseOnFTPChecksTheThing(t *testing.T) {
	t.Parallel()
	everyFTP(t, func(t *testing.T, to *target, _ string) {
		files := New(runtime)
		to.write(ftpTrash+"/file", "12345")
		to.write(ftpTrash+"/folder/a", "A")
		before := tree(t, to.root)
		five, six, long := int64(5), int64(6), time.Now().Add(-time.Hour)
		things := []queue.Erased{
			{Name: "file", Kind: wire.File, Size: &six}, {Name: "file", Kind: wire.Folder}, {Name: "folder", Kind: wire.File, Size: &five},
			{Name: "file", Kind: wire.File, Size: &five, MTime: &long},
		}
		for _, thing := range things {
			staysInside(t, to.root)
			thing.ID = idOnFTP(thing.Name)
			news, err := eraseThings(t.Context(), t, files, to, queue.Erase{Folder: to.at(ftpTrash), Operation: ftpOperation, Things: []queue.Erased{thing}})
			if err != nil {
				t.Fatal(err)
			}
			wantCode(t, news.ended[thing.Name], wire.CodeChanged)
			wantTree(t, to.root, before)
		}

		// The ID is a part of a name on the server.
		staysInside(t, to.root)
		news, err := eraseThings(t.Context(), t, files, to, queue.Erase{Folder: to.at(ftpTrash), Operation: ftpOperation, Things: []queue.Erased{{ID: "../x", Name: "folder"}}})
		if err != nil {
			t.Fatal(err)
		}
		wantCode(t, news.ended["folder"], wire.CodeInternal)
		wantTree(t, to.root, before)

		// Names that lead somewhere else, or that would be a second command.
		for _, name := range []string{"../" + ftpOperation + "/file", "..", "", "folder/a", "x\r\nDELE " + ftpTrash + "/file"} {
			staysInside(t, to.root)
			news, err := eraseThings(t.Context(), t, files, to, queue.Erase{Folder: to.at(ftpTrash), Operation: ftpOperation, Things: []queue.Erased{{ID: "id1", Name: name}}})
			if err != nil || news.ended[name] == nil {
				t.Errorf("%q is no name of a thing: %v, %v", name, news.ended, err)
			}
			wantTree(t, to.root, before)
		}

		// What is not there is gone, but only if its folder is there.
		news, err = eraseOnFTP(t.Context(), t, files, to, false, "nothing")
		if err != nil {
			t.Fatal(err)
		}
		news.want(t, 0, "nothing")
		if err := os.Rename(filepath.Join(to.root, "docs"), filepath.Join(to.root, "other")); err != nil {
			t.Fatal(err)
		}
		for _, ask := range []bool{false, true} {
			news, err = eraseOnFTP(t.Context(), t, files, to, ask, "nothing", "file")
			wantCode(t, err, wire.CodePathNotFound)
			news.want(t, 0)
		}
	})
}

// The lists of vsftpd have no exact time, so the server is asked for that of each file that is to go.
func TestEraseOnFTPAsksForTheTime(t *testing.T) {
	t.Parallel()
	const refused, notNow = "550 Could not get file modification time.", "450 Busy"
	for name, c := range map[string]struct {
		answer    string // to the question about one of them
		disappear bool   // right before that
		noCommand bool
		want      wire.Code // for this one
	}{
		"another file":               {want: wire.CodeChanged},
		"no time any more":           {answer: refused, want: wire.CodeChanged},
		"an answer without a time":   {answer: "213 yesterday", want: wire.CodeChanged},
		"gone since the list":        {answer: refused, disappear: true},
		"not now":                    {answer: notNow, want: wire.CodeRemoteUnreachable},
		"a server without a command": {noCommand: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			config := ftpKinds["vsftpd"]
			config.hasSizes = !c.noCommand
			var root string
			config.before = func(command, argument string) string {
				if command != "MDTM" || nameOf(argument) != "other" || c.answer == "" {
					return ""
				}
				if c.disappear {
					if err := os.Remove(filepath.Join(root, filepath.FromSlash(argument))); err != nil {
						t.Error(err)
					}
				}
				return c.answer
			}
			to := ftpServer(t, config)
			root = to.root
			staysInside(t, to.root)
			old := time.Date(2021, 3, 4, 5, 6, 7, 0, time.UTC)
			e := queue.Erase{Folder: to.at(ftpTrash), Operation: ftpOperation}
			var others []string
			for i := range commandsAtOnce + 10 { // more than one question can have
				others = append(others, fmt.Sprintf("file %d", i))
			}
			for _, name := range append([]string{"other", "without a time"}, others...) {
				to.write(ftpTrash+"/"+name, "12345")
				if err := os.Chtimes(filepath.Join(to.root, filepath.FromSlash(ftpTrash), name), old, old); err != nil {
					t.Fatal(err)
				}
				thing := queue.Erased{ID: idOnFTP(name), Name: name, Kind: wire.File, Size: new(int64(5)), MTime: &old}
				if name == "without a time" { // the list of the trash has none either
					thing.MTime = nil
				}
				e.Things = append(e.Things, thing)
			}
			if later := old.Add(time.Minute); name == "another file" || c.noCommand {
				if err := os.Chtimes(filepath.Join(to.root, filepath.FromSlash(ftpTrash), "other"), later, later); err != nil {
					t.Fatal(err)
				}
			}
			news, err := eraseThings(t.Context(), t, New(runtime), to, e)
			why := news.ended["other"]
			if c.want == wire.CodeRemoteUnreachable { // the whole call is tried again, but the others went before that
				why = err
			} else if err != nil {
				t.Fatal(err)
			}
			if _, isThere := to.read(ftpTrash + "/other"); isThere != (c.want != "") {
				t.Errorf("it is there: %t", isThere)
			}
			if c.want != "" {
				wantCode(t, why, c.want)
				delete(news.ended, "other")
			}
			gone := int64(len(others) + 1)
			if c.noCommand {
				gone++
			}
			names := append(others, "without a time")
			if c.want == "" {
				names = append(names, "other")
			}
			news.want(t, gone, names...)
		})
	}
}

// The folder goes away while the server is asked, as if its disk was unmounted. Then nothing is gone.
func TestEraseOnFTPLooksForTheFolderLast(t *testing.T) {
	t.Parallel()
	for name, config := range ftpKinds {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := New(runtime)
			var to *target
			var isTried atomic.Bool
			var lists atomic.Int32
			config.after = func(command, argument string) bool {
				if command == "RMD" {
					isTried.Store(true)
				}
				// vsftpd is not asked for the name. It says two things to each list.
				if command == "RNFR" && strings.HasSuffix(argument, "/thing") || name == "vsftpd" && command == "LIST" && isTried.Load() && lists.Add(1) == 2 {
					if err := os.Rename(filepath.Join(to.root, "docs"), filepath.Join(to.root, "away")); err != nil {
						t.Error(err)
					}
				}
				return false
			}
			to = ftpServer(t, config)
			folder(t, to.root, ftpTrash)
			news, err := eraseOnFTP(t.Context(), t, files, to, false, "thing")
			wantCode(t, err, wire.CodeRemoteError)
			news.want(t, 0)
		})
	}
}

// Ask deletes nothing, and says only what is gone.
func TestAskAboutAnEraseOnFTP(t *testing.T) {
	needsDiskOfUnix(t)
	t.Parallel()
	everyFTP(t, func(t *testing.T, to *target, _ string) {
		files := New(runtime)
		fillFTPTrash(t, to)
		to.write(ftpTrash+"/fb-"+idOnFTP("begun")+".partial/x-1/a", "A") // an earlier call was at work with this one
		before := tree(t, to.root)
		news, err := eraseOnFTP(t.Context(), t, files, to, true, "gone", "thing [1]", "dead link", "link -> 2", "begun", "gone 2")
		if err != nil {
			t.Fatal(err)
		}
		news.want(t, 0, "gone", "gone 2")
		wantTree(t, to.root, before)
	})
}

// The connection is lost at each answer, after the server has done what it was asked for. The next calls go
// on, and in the end exactly what was chosen is gone.
func TestEraseOnFTPGoesOn(t *testing.T) {
	t.Parallel()
	for name, config := range ftpKinds {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			wasLost := true
			for at := int32(1); wasLost && !t.Failed(); at += 5 {
				files := New(runtime)
				var isOn atomic.Bool
				var answers atomic.Int32
				config.after = func(string, string) bool { return isOn.Load() && answers.Add(1) == at }
				to := ftpServer(t, config)
				to.write("precious/a", "A")
				to.write(ftpTrash+"/other", "O")
				to.write(ftpTrash+"/file", "x")
				to.write(ftpTrash+"/thing/a", "x")
				to.write(ftpTrash+"/thing/sub/b", "x")
				folder(t, to.root, ftpTrash+"/thing/sub/deeper/empty")
				link(t, to.root, ftpTrash+"/thing/sub/link", "../../../../../precious")
				after, _ := withoutThings(tree(t, to.root), "file", "thing")
				open := []string{"file", "thing"}
				isOn.Store(true)
				for call := 0; len(open) > 0; call++ {
					if call == 4 {
						t.Fatalf("lost at answer %d: %q are not gone after %d calls", at, open, call)
					}
					news, err := eraseOnFTP(t.Context(), t, files, to, call%2 == 1, open...)
					if err != nil && wire.CodeOf(err) != wire.CodeRemoteUnreachable {
						t.Errorf("lost at answer %d: %v", at, err)
					}
					for name, err := range news.ended {
						if err != nil {
							t.Errorf("lost at answer %d: %q: %v", at, name, err)
						}
						open = slices.DeleteFunc(open, func(other string) bool { return other == name })
					}
				}
				wantTree(t, to.root, after)
				wasLost = answers.Load() >= at
			}
		})
	}
}

// Nothing stays behind, also if the connection is lost at any answer. What the server has got with that command, it does
// before the connection ends, or never, or when the next try has just made its first folder. What belongs to another
// operation stays.
func TestTidyOnFTPGoesOn(t *testing.T) {
	t.Parallel()
	const before, never, later = "before", "never", "later"
	for name, config := range ftpKinds {
		for _, c := range []struct {
			rest     string
			hasOther bool
		}{{before, false}, {never, false}, {never, true}, {later, false}} {
			t.Run(fmt.Sprintf("%s, the rest %s, beside another %t", name, c.rest, c.hasOther), func(t *testing.T) {
				t.Parallel()
				config := config // of this test alone
				wasLost := true
				for at := int32(1); wasLost && !t.Failed(); at++ {
					var answers atomic.Int32
					var isWaiting atomic.Bool
					goOn, done := make(chan struct{}), make(chan struct{})
					doRest := func() {
						if isWaiting.Swap(false) {
							close(goOn)
							<-done
						}
					}
					config.after = func(command, _ string) bool {
						if answers.Add(1) == at {
							isWaiting.Store(c.rest == later)
							return true
						}
						if command == "MKD" {
							doRest()
						}
						return false
					}
					switch c.rest {
					case never:
						config.rest = func() func() { return nil }
					case later:
						config.rest = func() func() { <-goOn; return func() { close(done) } }
					}
					to := ftpServer(t, config)
					folder(t, to.root, ftpTrash)
					want := map[string]string{"docs/": ""}
					if c.hasOther {
						other := folderOf(ftpTrash) + "/other"
						to.write(other+"/x", "X")
						want[folderOf(ftpTrash)+"/"], want[other+"/"], want[other+"/x"] = "", "", "X"
					}
					New(runtime).Tidy(t.Context(), to.at(ftpTrash))
					doRest()
					wasLost = answers.Load() >= at
					if wantTree(t, to.root, want); t.Failed() {
						t.Logf("the connection was lost at answer %d", at)
					}
				}
			})
		}
	}
}

// The server has removed the folder, and its answer is lost. By the second try, something new has the name.
func TestTidyOnFTPLooksAgain(t *testing.T) {
	t.Parallel()
	for name, config := range ftpKinds {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var to *target
			var tries atomic.Int32
			config.after = func(command, argument string) bool {
				if command != "RMD" || !strings.HasSuffix(argument, "/"+ftpOperation) || to.isThere(ftpTrash) {
					return false
				}
				tries.Add(1)
				to.write(ftpTrash+"/new", "N")
				return true
			}
			to = ftpServer(t, config)
			folder(t, to.root, ftpTrash)
			New(runtime).Tidy(t.Context(), to.at(ftpTrash))
			to.wantFile(t, ftpTrash+"/new", "N")
			if tries.Load() != 1 {
				t.Errorf("the folder was removed %d times", tries.Load())
			}
		})
	}
}

// After a pause nothing more is sent. The next call waits until the server has done what it was asked for
// before, and tells what is gone.
func TestEraseOnFTPStops(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	reached, release := make(chan struct{}), make(chan struct{})
	var isFirst atomic.Bool
	isFirst.Store(true)
	to := ftpServer(t, ftpConfig{before: func(command, _ string) string {
		if command == "DELE" && isFirst.Swap(false) {
			close(reached)
			<-release
		}
		return ""
	}})
	names := []string{"first", "second"}
	to.write(ftpTrash+"/first", "x")
	for i := range 3 * commandsAtOnce {
		to.write(fmt.Sprintf("%s/second/%d", ftpTrash, i), "x")
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		news, err := eraseOnFTP(ctx, t, files, to, false, names...)
		if len(news.ended) > 0 {
			t.Errorf("%v", news.ended)
		}
		done <- err
	}()
	<-reached
	cancel()
	if err := <-done; err == nil { // although the server has not answered
		t.Error("there is no error after a pause")
	}
	err := shortly(t, isStillAtIt, func(ctx context.Context) error {
		_, err := eraseOnFTP(ctx, t, files, to, true, names...)
		return err
	})
	if !isStillAtIt(err) {
		t.Errorf("got error %v, want ErrAtWork", err)
	}
	close(release)
	news, err := eraseOnFTP(t.Context(), t, files, to, true, names...)
	if err != nil {
		t.Fatal(err)
	}
	news.want(t, 0, "first")
	if entries, err := os.ReadDir(filepath.Join(to.root, ftpTrash, "second")); err != nil || len(entries) != 3*commandsAtOnce {
		t.Errorf("%d files are left, %v", len(entries), err)
	}
	if news, err = eraseOnFTP(t.Context(), t, files, to, false, "second"); err != nil {
		t.Fatal(err)
	}
	news.want(t, 3*commandsAtOnce+1, "second")
}

// What cannot be deleted stays, the rest goes, and the reason names it. The next try goes on.
func TestEraseOnFTPNamesWhatStays(t *testing.T) {
	needsDiskOfUnix(t)
	t.Parallel()
	for name, config := range ftpKinds {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := New(runtime)
			var isLocked atomic.Bool
			isLocked.Store(true)
			moved := ""
			config.before = func(command, argument string) string {
				switch {
				case !isLocked.Load():
				case command == "DELE" && strings.HasSuffix(argument, "/locked"):
					return "550 Permission denied"
				case command == "RNFR":
					moved = argument
				case command == "RNTO" && strings.HasSuffix(moved, "/usb"): // as if a disk was mounted there
					return "550 Device or resource busy"
				}
				return ""
			}
			to := ftpServer(t, config)
			for _, name := range []string{"files/a/b/locked", "files/a/b/other", "files/x", "folder/a/usb/precious", "folder/x", "usb/precious", "locked"} {
				to.write(ftpTrash+"/"+name, "x")
			}
			link(t, to.root, ftpTrash+"/files/a/one -> two", "nowhere") // some lists have two names for it
			news, err := eraseOnFTP(t.Context(), t, files, to, false, "files", "folder", "usb", "locked")
			if err != nil {
				t.Fatal(err)
			}
			for name, want := range map[string]struct {
				code   wire.Code
				partly bool
				text   string
			}{
				"files": {wire.CodeRemoteDenied, true, "/locked"}, "folder": {wire.CodeInUse, true, "/usb"},
				"usb": {wire.CodeInUse, false, ftpTrash + "/usb"}, "locked": {wire.CodeRemoteDenied, false, ftpTrash + "/locked"},
			} {
				err := news.ended[name]
				wantCode(t, err, want.code)
				if text := err.Error(); news.partly[name] != want.partly || !strings.Contains(text, want.text) || strings.Contains(text, "files and folders") {
					t.Errorf("%s: partly %v, %v, want one reason about %s", name, news.partly[name], err, want.text)
				}
			}
			to.wantFile(t, ftpTrash+"/usb/precious", "x")
			left := 0
			for path := range tree(t, to.root) {
				switch nameOf(path) {
				case "precious":
					left++
				case "other", "x":
					t.Errorf("%s is still there", path)
				}
			}
			if left != 2 {
				t.Errorf("%d of 2 files are left on the disk", left)
			}
			isLocked.Store(false)
			if news, err = eraseOnFTP(t.Context(), t, files, to, false, "files", "folder", "usb", "locked"); err != nil {
				t.Fatal(err)
			}
			for name, err := range news.ended {
				if err != nil {
					t.Errorf("%s: %v", name, err)
				}
			}
			wantTree(t, to.root, map[string]string{"docs/": "", "docs/filebridge-trash/": "", ftpTrash + "/": ""})
		})
	}
}

// A folder that nobody may change stays, with a link in it that the server refuses to delete as well.
func TestEraseOnFTPKeepsLockedFolders(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 || system.GOOS == "windows" {
		t.Skip("no folder is closed")
	}
	everyFTP(t, func(t *testing.T, to *target, _ string) {
		files := New(runtime)
		to.write("precious/a", "A")
		to.write(ftpTrash+"/thing/b", "x")
		to.write(ftpTrash+"/thing/sub/locked/a", "x")
		link(t, to.root, ftpTrash+"/thing/sub/locked/link", filepath.Join(to.root, "precious"))
		opensFolders(t, to)
		if err := os.Chmod(filepath.Join(to.root, ftpTrash, "thing/sub/locked"), 0o500); err != nil {
			t.Fatal(err)
		}
		news, err := eraseOnFTP(t.Context(), t, files, to, false, "thing")
		if err != nil {
			t.Fatal(err)
		}
		wantCode(t, news.ended["thing"], wire.CodeInUse)
		var locked string
		for path := range tree(t, to.root) {
			if strings.HasSuffix(path, "/locked/") {
				locked = strings.TrimSuffix(path, "/")
			}
		}
		if text := news.ended["thing"].Error(); locked == "" || !strings.Contains(text, locked) {
			t.Fatalf("the user cannot find %q: %s", locked, text)
		}
		if err := os.Chmod(filepath.Join(to.root, locked), 0o700); err != nil {
			t.Fatal(err)
		}
		if news, err = eraseOnFTP(t.Context(), t, files, to, false, "thing"); err != nil {
			t.Fatal(err)
		}
		news.want(t, 4, "thing")
		wantTree(t, to.root, map[string]string{
			"docs/": "", "docs/filebridge-trash/": "", ftpTrash + "/": "", "precious/": "", "precious/a": "A",
		})
	})
}

// Links are in the place of the folder in which a thing is deleted, or somebody makes one there right before
// the engine does. What they lead to stays as it is, also its rights.
func TestEraseOnFTPWorksInNoOtherFolder(t *testing.T) {
	needsDiskOfUnix(t)
	t.Parallel()
	test := func(t *testing.T, to *target, prepare func(work string)) {
		files := New(runtime)
		to.write("precious/a", "A")
		if err := os.Chmod(filepath.Join(to.root, "precious"), 0o755); err != nil {
			t.Fatal(err)
		}
		for i := range 20 { // more than some lists show
			to.write(fmt.Sprintf("%s/a%02d", ftpTrash, i), "x")
		}
		after := tree(t, to.root)
		to.write(ftpTrash+"/a thing/sub/x", "X")
		prepare(ftpTrash + "/fb-" + idOnFTP("a thing") + ".partial")
		news, err := eraseOnFTP(t.Context(), t, files, to, false, "a thing")
		if err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(filepath.Join(to.root, "precious"))
		if err != nil || info.Mode().Perm() != 0o755 {
			t.Errorf("%v, %v", info, err)
		}
		news.want(t, 3, "a thing")
		wantTree(t, to.root, after)
	}
	for name, start := range map[string]func(t *testing.T) *target{
		"pure-ftpd":      func(t *testing.T) *target { return ftpServer(t, ftpConfig{facts: "pure-ftpd", atMost: 7}) },
		"real pure-ftpd": func(t *testing.T) *target { return realFTP(t, "pure-ftpd", "-L 9:5") },
	} {
		t.Run("a list without the link, "+name, func(t *testing.T) {
			t.Parallel()
			to := start(t)
			test(t, to, func(work string) { link(t, to.root, work, filepath.Join(to.root, "precious")) })
		})
	}
	for name, config := range ftpKinds {
		t.Run("a link at the last moment, "+name, func(t *testing.T) {
			t.Parallel()
			var to *target
			work, isMade := "", false
			config.before = func(command, argument string) string {
				if command == "SITE" && strings.HasSuffix(argument, "/"+ftpOperation) && !isMade { // afterwards nobody else can
					isMade = true
					if err := os.Symlink(filepath.Join(to.root, "precious"), filepath.Join(to.root, ftpTrash, work)); err != nil {
						t.Error(err)
					}
				}
				return ""
			}
			to = ftpServer(t, config)
			test(t, to, func(path string) { work = nameOf(path) })
		})
	}
}

// ProFTPD 1.3.9 says that it has made a folder also if a link has the name, and here no list shows the link.
func TestEraseOnRealProFTPDWithAHiddenLink(t *testing.T) {
	t.Parallel()
	to := realFTP(t, "proftpd", "<Directory />\nHideFiles ^fb-id\n</Directory>")
	to.write("precious/a", "A")
	to.write("precious/deep/b", "B")
	want := tree(t, filepath.Join(to.root, "precious"))
	to.write(ftpTrash+"/thing/x", "x")
	link(t, to.root, ftpTrash+"/fb-"+idOnFTP("thing")+".partial", filepath.Join(to.root, "precious"))
	news, err := eraseOnFTP(t.Context(), t, New(runtime), to, false, "thing")
	if _, hasEnded := news.ended["thing"]; err != nil || !hasEnded {
		t.Errorf("%v, %v", err, news.ended)
	}
	wantTree(t, filepath.Join(to.root, "precious"), want)
}

// Nobody else can put a link into the folder in which a thing is deleted.
func TestEraseOnFTPInAFolderOfItsOwn(t *testing.T) {
	needsDiskOfUnix(t)
	t.Parallel()
	for name, config := range ftpKinds {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var to *target
			work, looks := "fb-"+idOnFTP("thing")+".partial", 0
			config.before = func(command, argument string) string {
				at := filepath.Join(to.root, ftpTrash, work)
				switch {
				case command == "MKD" && strings.HasSuffix(argument, "/"+work): // as if the server gave everybody the right to write
					if err := os.Mkdir(at, 0o700); err != nil {
						t.Error(err)
					}
					if err := os.Chmod(at, 0o777); err != nil {
						t.Error(err)
					}
					return "257 done"
				case command == "RNTO" && strings.Contains(argument, "/"+work+"/"):
					looks++
					if info, err := os.Stat(at); err != nil || info.Mode().Perm() != 0o700 {
						t.Errorf("%v, %v", info, err)
					}
				}
				return ""
			}
			to = ftpServer(t, config)
			to.write(ftpTrash+"/thing/a", "A")
			news, err := eraseOnFTP(t.Context(), t, New(runtime), to, false, "thing")
			if err != nil {
				t.Fatal(err)
			}
			if news.want(t, 2, "thing"); looks != 1 {
				t.Errorf("something was moved into the folder %d times", looks)
			}
		})
	}
}

// exchanges is another account of the server, which has only the rights that the permissions give to everybody. It puts
// links to a folder of the user in the place of the work folder of a thing, or of something in it.
func exchanges(t testing.TB, to *target, thing string) (hasDone bool) {
	t.Helper()
	at := func(path string) string { return filepath.Join(to.root, filepath.FromSlash(path)) }
	work, precious := ftpTrash+"/fb-"+idOnFTP(thing)+".partial", at("precious")
	for _, path := range []string{"docs", folderOf(ftpTrash), ftpTrash} {
		if permissionsOf(at(path))&1 == 0 {
			return false
		}
	}
	exchange := func(path string) bool {
		info, err := os.Lstat(at(path))
		if err != nil || !info.IsDir() || permissionsOf(at(folderOf(path)))&3 != 3 {
			return false
		}
		if err := errors.Join(os.Rename(at(path), at(folderOf(path)+"/his")), os.Symlink(precious, at(path))); err != nil {
			t.Error(err)
		}
		return true
	}
	if exchange(work) {
		return true
	}
	return slices.ContainsFunc(namesIn(at(work)), func(entry os.DirEntry) bool { return exchange(work + "/" + entry.Name()) })
}

// The server gives everybody the right to write in the folders that it makes, and perhaps lets nobody change that. Another
// account uses this after every request. A folder is deleted only if that cannot do any harm.
func TestEraseOnFTPBesideAnotherAccount(t *testing.T) {
	t.Parallel()
	if system.GOOS == "windows" {
		t.Skip("there are no such permissions")
	}
	for name, config := range ftpKinds {
		for _, c := range []struct{ base, work os.FileMode }{{0o777, 0o777}, {0o777, 0o755}, {0o755, 0o777}} {
			for _, noChmod := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, %o, %o, without CHMOD %t", name, c.base, c.work, noChmod), func(t *testing.T) {
					t.Parallel()
					config := config // of this test alone
					config.newMode, config.noChmod = c.work, noChmod
					var to *target
					var isOn, hasDone atomic.Bool
					config.after = func(string, string) bool {
						if isOn.Load() && !hasDone.Load() {
							hasDone.Store(exchanges(t, to, "thing"))
						}
						return false
					}
					to = ftpServer(t, config)
					for _, path := range []string{"precious/a", "precious/deep/b", ftpTrash + "/thing/a", ftpTrash + "/thing/sub/b", ftpTrash + "/file"} {
						to.write(path, "content of "+path)
					}
					// The root is above precious, so a link there shows its permissions.
					for path, mode := range map[string]os.FileMode{"": 0o755, "docs": 0o755, folderOf(ftpTrash): 0o755, ftpTrash: c.base} {
						if err := os.Chmod(filepath.Join(to.root, path), mode); err != nil {
							t.Fatal(err)
						}
					}
					isOn.Store(true)
					news, err := eraseOnFTP(t.Context(), t, New(runtime), to, false, "thing", "file")
					if err != nil {
						t.Fatal(err)
					}
					to.wantFile(t, "precious/a", "content of precious/a")
					to.wantFile(t, "precious/deep/b", "content of precious/deep/b")
					if !noChmod {
						news.want(t, 5, "thing", "file")
						if hasDone.Load() {
							t.Error("another account could still change something")
						}
						return
					}
					to.wantFile(t, ftpTrash+"/thing/a", "content of "+ftpTrash+"/thing/a")
					if news.ended["thing"] == nil || news.ended["thing"].Error() != errOpen.Error() {
						t.Errorf("the thing has ended with %v", news.ended["thing"])
					}
					delete(news.ended, "thing")
					news.want(t, 1, "file")
				})
			}
		}
	}
}

// During the call, another account puts a link in the place of the folder of the operation. It leads to a folder that has
// something with the name of the thing.
func TestEraseOnFTPInAFolderThatBecomesALink(t *testing.T) {
	t.Parallel()
	kinds := maps.Clone(ftpKinds)
	for _, kind := range []string{"proftpd", "pure-ftpd"} {
		kinds[kind+" without links"] = ftpConfig{facts: kind, followsLinks: true}
	}
	for name, config := range kinds {
		for _, place := range []string{ftpTrash, folderOf(ftpTrash)} {
			for _, begun := range []string{"thing", "fb-" + idOnFTP("thing") + ".partial"} { // the second one by an earlier call
				t.Run(name+", "+nameOf(place)+", "+begun, func(t *testing.T) {
					t.Parallel()
					config := config // of this test alone
					var to *target
					var isDone atomic.Bool
					config.after = func(command, argument string) bool {
						if command == "DELE" && strings.HasSuffix(argument, "/"+begun) && !isDone.Swap(true) {
							at := filepath.Join(to.root, place)
							if err := errors.Join(os.Rename(at, at+"-away"), os.Symlink(filepath.Join(to.root, "precious"), at)); err != nil {
								t.Error(err)
							}
						}
						return false
					}
					to = ftpServer(t, config)
					to.write(ftpTrash+"/"+begun+"/a", "x")
					his := "precious" + strings.TrimPrefix(ftpTrash, place)
					to.write(his+"/"+begun+"/a", "A")
					if err := os.Chmod(filepath.Join(to.root, his), 0o755); err != nil {
						t.Fatal(err)
					}
					mode, want := permissionsOf(filepath.Join(to.root, his)), tree(t, filepath.Join(to.root, "precious"))
					news, err := eraseOnFTP(t.Context(), t, New(runtime), to, false, "thing")
					wantCode(t, err, wire.CodeRemoteError)
					news.want(t, 0)
					wantTree(t, filepath.Join(to.root, "precious"), want)
					if is := permissionsOf(filepath.Join(to.root, his)); is != mode {
						t.Errorf("the other folder has the mode %o now", is)
					}
					if !isDone.Load() {
						t.Error("nothing was exchanged")
					}
				})
			}
		}
	}
}

// The server lets nobody change permissions. Whether a folder can be deleted follows from those that it shows, of the
// folders around the thing too.
func TestEraseOnFTPWithoutCHMOD(t *testing.T) {
	t.Parallel()
	if system.GOOS == "windows" {
		t.Skip("there are no such permissions")
	}
	servers := map[string]func(t *testing.T, work os.FileMode) *target{
		"real vsftpd": func(t *testing.T, work os.FileMode) *target {
			return realFTP(t, "vsftpd", fmt.Sprintf("chmod_enable=NO\nanon_umask=%03o", 0o777&^work))
		},
		"real proftpd": func(t *testing.T, work os.FileMode) *target {
			return realFTP(t, "proftpd", fmt.Sprintf("Umask %03o\n<Limit SITE_CHMOD>\nDenyAll\n</Limit>", 0o777&^work))
		},
		"real pure-ftpd": func(t *testing.T, work os.FileMode) *target {
			return realFTP(t, "pure-ftpd", fmt.Sprintf("-R -U 077:%03o", 0o777&^work))
		},
	}
	for name, config := range ftpKinds {
		servers[name] = func(t *testing.T, work os.FileMode) *target {
			config := config
			config.newMode, config.noChmod = work, true
			return ftpServer(t, config)
		}
	}
	for name, start := range servers {
		for _, c := range []struct {
			docs, trash, base, work os.FileMode
			isShut                  bool
		}{
			{0o755, 0o755, 0o755, 0o755, true}, {0o750, 0o750, 0o750, 0o750, true},
			{0o755, 0o755, 0o755, 0o777, false}, {0o755, 0o755, 0o755, 0o775, false}, {0o755, 0o755, 0o775, 0o755, false},
			// Whoever may write around them sees the names in there, and can make others of the same names.
			{0o777, 0o755, 0o755, 0o755, false}, {0o755, 0o777, 0o755, 0o755, false}, {0o777, 0o755, 0o755, 0o700, false},
			// Here he does not.
			{0o777, 0o700, 0o755, 0o755, true}, {0o777, 0o777, 0o700, 0o755, true},
		} {
			t.Run(fmt.Sprintf("%s, %o, %o, %o, %o", name, c.docs, c.trash, c.base, c.work), func(t *testing.T) {
				t.Parallel()
				to := start(t, c.work)
				work := ftpTrash + "/fb-" + idOnFTP("rest") + ".partial" // of an earlier call
				for _, path := range []string{ftpTrash + "/thing/sub/a", work + "/x-1/a", ftpTrash + "/file"} {
					to.write(path, "x")
				}
				folder(t, to.root, ftpTrash+"/empty")
				for path, mode := range map[string]os.FileMode{"docs": c.docs, folderOf(ftpTrash): c.trash, ftpTrash: c.base, work: c.work} {
					if err := os.Chmod(filepath.Join(to.root, path), mode); err != nil {
						t.Fatal(err)
					}
				}
				after, _ := withoutThings(tree(t, to.root), "file", "empty")
				news, err := eraseOnFTP(t.Context(), t, New(runtime), to, false, "thing", "rest", "file", "empty")
				if err != nil {
					t.Fatal(err)
				}
				if c.isShut {
					news.want(t, 7, "thing", "rest", "file", "empty")
					return
				}
				for thing, isPartly := range map[string]bool{"thing": false, "rest": true} {
					if err := news.ended[thing]; err == nil || err.Error() != errOpen.Error() || news.partly[thing] != isPartly {
						t.Errorf("%s has ended with %v, partly %t", thing, err, news.partly[thing])
					}
					delete(news.ended, thing)
				}
				news.want(t, 2, "file", "empty")
				wantTree(t, to.root, after)
			})
		}
	}
}

// The folder of the operation stays as it is if no folder has to be deleted, and otherwise it is closed once.
func TestEraseOnFTPClosesTheTrashOnlyForFolders(t *testing.T) {
	t.Parallel()
	if system.GOOS == "windows" {
		t.Skip("there are no such permissions")
	}
	for name, config := range ftpKinds {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var closed atomic.Int32
			config.before = func(command, argument string) string {
				if command == "SITE" && strings.HasSuffix(argument, "/"+ftpOperation) {
					closed.Add(1)
				}
				return ""
			}
			to := ftpServer(t, config)
			for _, name := range []string{"file", "thing/a", "one/a", "two/a", "fb-" + idOnFTP("begun") + ".partial/x-1/a"} {
				to.write(ftpTrash+"/"+name, "x")
			}
			folder(t, to.root, ftpTrash+"/empty")
			at := filepath.Join(to.root, ftpTrash)
			if err := os.Chmod(at, 0o775); err != nil {
				t.Fatal(err)
			}
			for _, c := range []struct {
				thing string
				mode  os.FileMode
			}{{"file", 0o775}, {"empty", 0o775}, {"thing", 0o700}} {
				news, err := eraseOnFTP(t.Context(), t, New(runtime), to, false, c.thing)
				if err != nil || news.ended[c.thing] != nil {
					t.Fatal(err, news.ended)
				}
				if mode := permissionsOf(at); mode != c.mode {
					t.Errorf("after %s, the folder of the operation has the mode %o", c.thing, mode)
				}
			}
			closed.Store(0)
			if news, err := eraseOnFTP(t.Context(), t, New(runtime), to, false, "one", "two", "begun"); err != nil || len(news.ended) != 3 || closed.Load() != 1 {
				t.Errorf("%v, %v; the folder was closed %d times", err, news.ended, closed.Load())
			}
		})
	}
}

// Somebody has put something else in the place of a folder that an earlier call has begun to delete.
func TestEraseOnFTPKeepsWhatIsNew(t *testing.T) {
	t.Parallel()
	everyFTP(t, func(t *testing.T, to *target, _ string) {
		files := New(runtime)
		work := ftpTrash + "/fb-" + idOnFTP("thing") + ".partial"
		to.write(ftpTrash+"/thing/new", "N")
		after := tree(t, to.root)
		to.write(work+"/x-1/old", "O")
		news, err := eraseOnFTP(t.Context(), t, files, to, false, "thing")
		if err != nil {
			t.Fatal(err)
		}
		wantCode(t, news.ended["thing"], wire.CodeChanged)
		wantTree(t, to.root, after)

		// A link in the place of the folder in which things are deleted.
		to.write("precious/a", "A")
		link(t, to.root, work, filepath.Join(to.root, "precious"))
		if news, err = eraseOnFTP(t.Context(), t, files, to, false, "thing"); err != nil {
			t.Fatal(err)
		}
		news.want(t, 2, "thing")
		wantTree(t, to.root, map[string]string{
			"docs/": "", "docs/filebridge-trash/": "", ftpTrash + "/": "", "precious/": "", "precious/a": "A",
		})
	})
}

// The same, and no list shows the folder with the rest. ProFTPD says that it has made that folder although it is there.
func TestEraseOnFTPKeepsWhatIsNewBesideAHiddenBeginning(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"proftpd", "pure-ftpd"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			to := ftpServer(t, ftpConfig{facts: kind, atMost: 7})
			to.write(ftpTrash+"/a thing/new", "N")
			for i := range 20 { // in front of the work folder
				to.write(fmt.Sprintf("%s/c%02d", ftpTrash, i), "x")
			}
			after := tree(t, to.root)
			to.write(ftpTrash+"/fb-"+idOnFTP("a thing")+".partial/x-1/old", "O")
			news, err := eraseOnFTP(t.Context(), t, New(runtime), to, false, "a thing")
			if err != nil {
				t.Fatal(err)
			}
			wantCode(t, news.ended["a thing"], wire.CodeChanged)
			wantTree(t, to.root, after)
		})
	}
}

// A server shows a link as a folder and refuses to delete it with DELE. Then what it says to RMD tells the
// difference, or in which folder the list of the link says that it is.
func TestEraseOnFTPThatKeepsLinks(t *testing.T) {
	t.Parallel()
	for name, config := range map[string]ftpConfig{
		"words": {facts: "pure-ftpd", followsLinks: true, keepsLinks: true}, "numbers": {facts: "proftpd", followsLinks: true, keepsLinks: true, sameWords: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := New(runtime)
			to := ftpServer(t, config)
			to.write("precious/a", "A")
			to.write(ftpTrash+"/thing/sub/file", "x")
			link(t, to.root, ftpTrash+"/thing/link", filepath.Join(to.root, "precious"))
			news, err := eraseOnFTP(t.Context(), t, files, to, false, "thing")
			if err != nil {
				t.Fatal(err)
			}
			if err := news.ended["thing"]; err == nil || !strings.Contains(err.Error(), "it is a link") {
				t.Errorf("the user cannot know why: %v", err)
			}
			to.wantFile(t, "precious/a", "A")
			if news.gone < 2 {
				t.Errorf("%d files and folders are gone, want sub and the file in it", news.gone)
			}
		})
	}
}

// Pure-FTPd ends a list after 10,000 names, and says that all is well.
func TestEraseOnFTPWithShortLists(t *testing.T) {
	t.Parallel()
	test := func(t *testing.T, to *target) {
		files := New(runtime)
		work := ftpTrash + "/fb-" + idOnFTP("begun") + ".partial"
		var names []string
		for i := range 25 {
			names = append(names, fmt.Sprintf("a thing %02d", i)) // before the others, if the list is in order
			to.write(ftpTrash+"/"+names[i], "x")
			to.write(fmt.Sprintf("%s/folder/%d", ftpTrash, i), "x")
			if i == 12 { // some disks begin with the newest name
				to.write(work+"/x-1/a", "x")
			}
		}
		for {
			if len(names) == 0 {
				t.Fatal("the lists show everything, so the test tests nothing")
			}
			news, err := eraseOnFTP(t.Context(), t, files, to, true, "begun")
			if err != nil {
				t.Fatal(err)
			}
			news.want(t, 0) // an earlier call has begun with it, and perhaps no list shows that either
			i := len(names) / 2
			name := names[i]
			news, err = eraseOnFTP(t.Context(), t, files, to, false, name)
			if err != nil {
				t.Fatal(err)
			}
			if news.ended[name] != nil { // no list shows it, but it is there
				wantCode(t, news.ended[name], wire.CodeRemoteError)
				to.wantFile(t, ftpTrash+"/"+name, "x")
				break
			}
			names = slices.Delete(names, i, i+1)
		}
		names = append(names, "folder", "begun")
		news, err := eraseOnFTP(t.Context(), t, files, to, false, names...)
		if err != nil {
			t.Fatal(err)
		}
		news.want(t, int64(len(names)+26), names...)
		wantTree(t, to.root, map[string]string{"docs/": "", "docs/filebridge-trash/": "", ftpTrash + "/": ""})
	}
	t.Run("pure-ftpd", func(t *testing.T) { test(t, ftpServer(t, ftpConfig{facts: "pure-ftpd", atMost: 7})) })
	t.Run("real pure-ftpd", func(t *testing.T) { test(t, realFTP(t, "pure-ftpd", "-L 9:5")) })
}

// An earlier call has made the folder for a thing, and was interrupted before it has moved the thing there. This
// list shows the one and not the other.
func TestEraseOnFTPAfterAnEmptyBeginning(t *testing.T) {
	t.Parallel()
	test := func(t *testing.T, to *target) {
		files := New(runtime)
		to.write(ftpTrash+"/zz/file", "x")
		for i := range 30 {
			to.write(fmt.Sprintf("%s/z%02d", ftpTrash, i), "x")
		}
		folder(t, to.root, ftpTrash+"/fb-"+idOnFTP("zz")+".partial")
		for _, ask := range []bool{true, false} {
			news, err := eraseOnFTP(t.Context(), t, files, to, ask, "zz")
			if err != nil {
				t.Fatal(err)
			}
			if err := news.ended["zz"]; len(news.ended) > 0 && err == nil {
				t.Error("the folder is there, but is said to be gone")
			} else if !ask && (news.partly["zz"] || !strings.Contains(err.Error(), "is still there, but")) {
				t.Errorf("%+v", news)
			}
			to.wantFile(t, ftpTrash+"/zz/file", "x")
		}
	}
	t.Run("pure-ftpd", func(t *testing.T) { test(t, ftpServer(t, ftpConfig{facts: "pure-ftpd", atMost: 7})) })
	t.Run("real pure-ftpd", func(t *testing.T) { test(t, realFTP(t, "pure-ftpd", "-L 9:5")) })
}

// An earlier call has moved a thing into its work folder, which no list shows, and by now something empty has its place.
// That this can be deleted does not mean that the thing is gone.
func TestEraseOnFTPWithAHiddenBeginning(t *testing.T) {
	t.Parallel()
	for name, config := range map[string]ftpConfig{
		"pure-ftpd": {facts: "pure-ftpd"}, "proftpd": {facts: "proftpd"}, "without renames": {facts: "pure-ftpd", noRename: true},
	} {
		for _, isKept := range []bool{false, true} {
			for _, isLink := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, kept %t, link %t", name, isKept, isLink), func(t *testing.T) {
					t.Parallel()
					config := config // of this test alone
					files := New(runtime)
					config.atMost = 7
					config.before = func(command, argument string) string {
						if isKept && command == "DELE" && strings.HasSuffix(argument, "/x-1/a") {
							return "550 Operation not permitted"
						}
						return ""
					}
					to := ftpServer(t, config)
					work := ftpTrash + "/fb-" + idOnFTP("a thing") + ".partial"
					to.write(work+"/x-1/a", "x")
					to.write("precious/a", "A")
					for i := range 20 { // in front of the work folder
						to.write(fmt.Sprintf("%s/c%02d", ftpTrash, i), "x")
					}
					if folder(t, to.root, ftpTrash+"/a thing"); isLink {
						if err := os.Remove(filepath.Join(to.root, ftpTrash, "a thing")); err != nil {
							t.Fatal(err)
						}
						link(t, to.root, ftpTrash+"/a thing", filepath.Join(to.root, "precious"))
					}
					staysInside(t, to.root)
					thing := queue.Erased{ID: idOnFTP("a thing"), Name: "a thing", Kind: wire.Folder}
					news, err := eraseThings(t.Context(), t, files, to, queue.Erase{Folder: to.at(ftpTrash), Operation: ftpOperation, Things: []queue.Erased{thing}})
					if err != nil {
						t.Fatal(err)
					}
					_, isThere := to.read(work + "/x-1/a")
					if hasEnded, isGone := len(news.ended) == 1, news.ended["a thing"] == nil; !hasEnded || isGone == isThere || isThere && !news.partly["a thing"] {
						t.Errorf("the rest is there: %t; %+v", isThere, news)
					}
					if isThere != isKept && !config.noRename {
						t.Errorf("the rest is there: %t", isThere)
					}
					to.wantFile(t, "precious/a", "A")
				})
			}
		}
	}
}

// The lists end too early, and the server refuses renames for another reason than a missing name. So nobody can ask
// for a name, and nothing is gone.
func TestEraseOnFTPWithoutRenames(t *testing.T) {
	t.Parallel()
	refuses := func(answer, names string) func(t *testing.T) *target {
		return func(t *testing.T) *target {
			return ftpServer(t, ftpConfig{facts: "pure-ftpd", atMost: 7, before: func(command, argument string) string {
				if command == "RNFR" && regexp.MustCompile(names).MatchString(argument) {
					return answer
				}
				return ""
			}})
		}
	}
	for kind, start := range map[string]func(t *testing.T) *target{
		"all":                                   refuses("550 Rename/move failure", ""),
		"some names":                            refuses("550 Forbidden filename", "/file "),
		"not now":                               refuses("450 Busy", ftpOperation+"/"),
		"not now, about a name that nobody has": refuses("450 Busy", `/fb-\w{8}\.partial$`),
		"real pure-ftpd":                        func(t *testing.T) *target { return realFTP(t, "pure-ftpd", "-L 9:5 -G") },
	} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			files := New(runtime)
			to := start(t)
			var names []string
			for i := range 25 {
				names = append(names, fmt.Sprint("file ", i))
				to.write(ftpTrash+"/"+names[i], "x")
			}
			news, err := eraseOnFTP(t.Context(), t, files, to, true, names...)
			if err != nil {
				t.Fatal(err)
			}
			news.want(t, 0)
			for _, name := range names { // one by one, or the lists would show them all in the end
				news, err := eraseOnFTP(t.Context(), t, files, to, false, name)
				if err != nil {
					t.Fatal(err)
				}
				if _, isThere := to.read(ftpTrash + "/" + name); isThere == (news.ended[name] == nil) {
					t.Errorf("%q is there: %v, and has ended with %v", name, isThere, news.ended[name])
				}
			}
			news, err = eraseOnFTP(t.Context(), t, files, to, false, "nothing")
			if end := news.ended["nothing"]; err != nil || wire.CodeOf(end).Retryable() != strings.HasPrefix(kind, "not now") {
				t.Errorf("a name that is not there has ended with %v, %v", end, err)
			}
		})
	}
}

// Nobody may read the folder. Some servers send an empty list then, and say that all is well.
func TestEraseOnFTPInAFolderThatNobodyMayRead(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 || system.GOOS == "windows" {
		t.Skip("no folder is closed")
	}
	everyFTP(t, func(t *testing.T, to *target, _ string) {
		files := New(runtime)
		to.write(ftpTrash+"/file", "x")
		link(t, to.root, ftpTrash+"/current", "nowhere")
		to.write(ftpTrash+"/thing/closed/a", "x")
		before := tree(t, to.root)
		opensFolders(t, to)
		change := func(path string, mode os.FileMode) {
			if err := os.Chmod(filepath.Join(to.root, path), mode); err != nil {
				t.Fatal(err)
			}
		}
		change(ftpTrash, 0o300)
		for _, ask := range []bool{true, false} {
			news, err := eraseOnFTP(t.Context(), t, files, to, ask, "current", "file", "nothing")
			wantCode(t, err, wire.CodeRemoteDenied)
			news.want(t, 0)
		}
		change(ftpTrash, 0o700)
		wantTree(t, to.root, before)

		// The same inside of a thing, or nobody may even enter. The user hears where, and not that something is missing.
		to.write(ftpTrash+"/other/shut/a", "x")
		change(ftpTrash+"/thing/closed", 0o300)
		change(ftpTrash+"/other/shut", 0o200)
		news, err := eraseOnFTP(t.Context(), t, files, to, false, "thing", "other", "file")
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"thing", "other"} {
			wantCode(t, news.ended[name], wire.CodeRemoteDenied)
			if text := news.ended[name].Error(); !strings.Contains(text, ftpTrash+"/fb-"+idOnFTP(name)) {
				t.Errorf("the user cannot know where: %s", text)
			}
			delete(news.ended, name)
		}
		news.want(t, 3, "file")
	})
}

// A server has no time, or no port left for a list. That says nothing about what is there, and the same call works
// later.
func TestEraseOnFTPNotNow(t *testing.T) {
	t.Parallel()
	for name, config := range ftpKinds {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			answers := []string{"425 Can't open data connection", "426 Transfer aborted", "450 Busy", "451 Local error"}
			wasRefused := true
			for at := int32(1); wasRefused && !t.Failed(); at++ {
				answer := answers[at%4]
				files := New(runtime)
				var isOn atomic.Bool
				var asked atomic.Int32
				config.before = func(command, _ string) string {
					if (command == "MLSD" || command == "LIST" || command == "CWD") && isOn.Load() && asked.Add(1) == at {
						return answer
					}
					return ""
				}
				to := ftpServer(t, config)
				to.write(ftpTrash+"/file", "x")
				to.write(ftpTrash+"/thing/sub/a", "x")
				staysInside(t, to.root)
				e := queue.Erase{Folder: to.at(ftpTrash), Operation: ftpOperation, Things: []queue.Erased{{ID: "id1", Name: "file"}, {ID: "id2", Name: "thing"}}}
				isOn.Store(true)
				news, err := eraseThings(t.Context(), t, files, to, e)
				if wasRefused = asked.Load() >= at; wasRefused && err != nil {
					if wantCode(t, err, wire.CodeRemoteUnreachable); !strings.Contains(err.Error(), answer) {
						t.Errorf("the user cannot know why: %v", err)
					}
					var open []queue.Erased
					for _, thing := range e.Things {
						if _, hasEnded := news.ended[thing.Name]; !hasEnded {
							open = append(open, thing)
						}
					}
					e.Things = open
					_, err = eraseThings(t.Context(), t, files, to, e)
				}
				if err != nil {
					t.Errorf("%s to list %d, and then: %v", answer, at, err)
				}
				wantTree(t, to.root, map[string]string{"docs/": "", "docs/filebridge-trash/": "", ftpTrash + "/": ""})
			}
		})
	}
}

// The byte 0xff cannot be sent, and is a letter in names from old computers. Only what has it stays.
func TestEraseOnFTPWithNamesThatCannotBeSent(t *testing.T) {
	needsDiskOfUnix(t)
	if system.GOOS == "darwin" {
		t.Skip("the disks of a Mac take only names in UTF-8")
	}
	t.Parallel()
	everyFTP(t, func(t *testing.T, to *target, _ string) {
		files := New(runtime)
		for _, name := range []string{"a/sub/Ha\xff", "a/sub/other", "b/x", "Ha\xff", "z"} {
			to.write(ftpTrash+"/"+name, "x")
		}
		for call := range 2 {
			news, err := eraseOnFTP(t.Context(), t, files, to, false, "a", "b", "Ha\xff", "z")
			if err != nil {
				t.Fatal(err)
			}
			for name, path := range map[string]string{"a": `/Ha\xff"`, "Ha\xff": ftpTrash + `/Ha\xff"`} {
				if err := news.ended[name]; err == nil || !strings.Contains(err.Error(), path) {
					t.Errorf("the user cannot know what stays: %v", err)
				}
				delete(news.ended, name)
			}
			news.want(t, []int64{5, 0}[call], "b", "z")
		}
		to.wantFile(t, ftpTrash+"/Ha\xff", "x")
	})
}

// A part of a thing is gone, and no list shows the folder with the rest.
func TestEraseOnFTPNamesWhatStaysHidden(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	to := ftpServer(t, ftpConfig{facts: "pure-ftpd", atMost: 7, before: func(command, argument string) string {
		if command == "DELE" && strings.HasSuffix(argument, "/locked") {
			return "550 Permission denied"
		}
		return ""
	}})
	to.write(ftpTrash+"/0 thing/locked", "x")
	to.write(ftpTrash+"/0 thing/other", "x")
	for i := range 20 {
		to.write(fmt.Sprintf("%s/a%02d", ftpTrash, i), "x")
	}
	for range 2 { // the second call does not find the thing
		news, err := eraseOnFTP(t.Context(), t, files, to, false, "0 thing")
		if err != nil {
			t.Fatal(err)
		}
		if err := news.ended["0 thing"]; err == nil || !news.partly["0 thing"] {
			t.Errorf("%+v", news)
		} else if news.gone == 1 && !strings.Contains(err.Error(), "/locked") {
			t.Errorf("the user cannot know why: %v", err)
		}
	}
}

// The arrow in the list of a link can be a part of its name. The one that is chosen goes, the other one stays.
func TestEraseOnFTPWithArrows(t *testing.T) {
	needsDiskOfUnix(t)
	t.Parallel()
	everyFTP(t, func(t *testing.T, to *target, _ string) {
		files := New(runtime)
		folder(t, to.root, ftpTrash)
		link(t, to.root, ftpTrash+"/link", "nowhere")
		link(t, to.root, ftpTrash+"/link -> 2", "nowhere -> 3")
		for call := range 2 {
			news, err := eraseOnFTP(t.Context(), t, files, to, false, "link")
			if err != nil {
				t.Fatal(err)
			}
			news.want(t, []int64{1, 0}[call], "link")
		}
		// The link "!" leads to "b -> c", and is no reason to take the file for a link.
		link(t, to.root, ftpTrash+"/!", "b -> c")
		to.write(ftpTrash+"/! -> b", "something else")
		staysInside(t, to.root)
		size := int64(3)
		news, err := eraseThings(t.Context(), t, files, to, queue.Erase{Folder: to.at(ftpTrash), Operation: ftpOperation, Things: []queue.Erased{{ID: "id1", Name: "! -> b", Kind: wire.File, Size: &size}}})
		if err != nil {
			t.Fatal(err)
		}
		wantCode(t, news.ended["! -> b"], wire.CodeChanged)
		wantTree(t, to.root, map[string]string{
			"docs/": "", "docs/filebridge-trash/": "", ftpTrash + "/": "", ftpTrash + "/link -> 2": "-> nowhere -> 3",
			ftpTrash + "/!": "-> b -> c", ftpTrash + "/! -> b": "something else",
		})
	})
}

// An empty folder that nobody may write into can be deleted, but not moved.
func TestEraseOnFTPDeletesClosedEmptyFolders(t *testing.T) {
	needsDiskOfUnix(t)
	t.Parallel()
	everyFTP(t, func(t *testing.T, to *target, _ string) {
		opensFolders(t, to)
		for _, name := range []string{"thing/sub/closed", "closed"} {
			folder(t, to.root, ftpTrash+"/"+name)
			if err := os.Chmod(filepath.Join(to.root, ftpTrash, name), 0o500); err != nil {
				t.Fatal(err)
			}
		}
		news, err := eraseOnFTP(t.Context(), t, New(runtime), to, false, "thing", "closed")
		if err != nil {
			t.Fatal(err)
		}
		news.want(t, 4, "thing", "closed")
	})
}

// The connection is lost after each command. If the call says that it has not touched the thing, then after the
// question that follows every such call, nothing is there but the thing as it was: no folder of the engine either.
func TestAskPutsTheToolsOfAnEraseOnFTPAway(t *testing.T) {
	t.Parallel()
	for name, config := range ftpKinds {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			untouched, madeWork := 0, 0
			for at, wasLost := int32(1), true; wasLost; at += 4 { // each round needs many ports
				var isOn atomic.Bool
				var asked atomic.Int32
				config.after = func(string, string) bool { return isOn.Load() && asked.Add(1) == at }
				to, files := ftpServer(t, config), New(runtime)
				to.write(ftpTrash+"/thing/sub/a", "A")
				before := tree(t, to.root)
				staysInside(t, to.root)
				said := map[string]error{}
				e := queue.Erase{Folder: to.at(ftpTrash), Operation: ftpOperation, Things: []queue.Erased{{ID: "id1", Name: "thing"}}}
				isOn.Store(true)
				err := files.Erase(t.Context(), e, queue.Erasing{Gone: func(int64) {}, Ended: func(name string, _ bool, err error) { said[name] = err }})
				wasLost = asked.Load() >= at
				isOn.Store(false)
				if err == nil || said["thing"] != err {
					continue
				}
				if untouched++; len(inFolder(to.root)) > len(before)+1 { // the server can still be at the last commands
					madeWork++
				}
				e.Ask = true
				if _, err := eraseThings(t.Context(), t, files, to, e); err != nil {
					t.Fatalf("answer %d: %v", at, err)
				}
				wantTree(t, to.root, before)
			}
			if untouched < 3 || madeWork == 0 {
				t.Errorf("the thing was untouched %d times, and %d times with a folder of the engine, so the test tests something else", untouched, madeWork)
			}
		})
	}
}

// If there are many things, the caller hears of them bit by bit, so that an interruption costs little.
func TestEraseOnFTPTellsWhatIsGone(t *testing.T) {
	t.Parallel()
	for name, config := range ftpKinds {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var deleted atomic.Int32
			config.after = func(command, _ string) bool { return command == "DELE" && deleted.Add(1) == 2*thingsPerLook+50 }
			to := ftpServer(t, config)
			var names []string
			for i := range 3 * thingsPerLook {
				names = append(names, fmt.Sprint(i))
				to.write(ftpTrash+"/"+names[i], "x")
			}
			staysInside(t, to.root)
			e := queue.Erase{Folder: to.at(ftpTrash), Operation: ftpOperation}
			for _, name := range names {
				e.Things = append(e.Things, queue.Erased{ID: idOnFTP(name), Name: name})
			}
			news, err := eraseThings(t.Context(), t, New(runtime), to, e)
			wantCode(t, err, wire.CodeRemoteUnreachable)
			if len(news.ended) != 2*thingsPerLook {
				t.Errorf("%d things have ended before the connection was lost", len(news.ended))
			}
			if news, err = eraseThings(t.Context(), t, New(runtime), to, e); err != nil {
				t.Fatal(err)
			}
			news.want(t, news.gone, names...)
			wantTree(t, to.root, map[string]string{"docs/": "", "docs/filebridge-trash/": "", ftpTrash + "/": ""})
		})
	}
}

// A server says that it has deleted something and has not. The call has to end all the same.
func TestEraseOnFTPThatLies(t *testing.T) {
	t.Parallel()
	for name, config := range ftpKinds {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := New(runtime)
			config.before = func(command, _ string) string {
				if command == "DELE" {
					return "250 done"
				}
				return ""
			}
			to := ftpServer(t, config)
			to.write(ftpTrash+"/file", "x")
			to.write(ftpTrash+"/folder/a", "x")
			to.write(ftpTrash+"/fb-"+idOnFTP("begun")+".partial/x-1/a", "x") // of an earlier call
			news, err := eraseOnFTP(t.Context(), t, files, to, false, "file", "folder", "begun")
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"file", "folder", "begun"} {
				wantCode(t, news.ended[name], wire.CodeRemoteError)
			}
		})
	}
}

// The server still carries out what a call has sent whose connection was lost, or somebody else deletes too. What is
// gone is gone, whoever has done it.
func TestEraseOnFTPBesideSomebodyElse(t *testing.T) {
	t.Parallel()
	for name, config := range ftpKinds {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var to *target
			config.before = func(command, argument string) string {
				if command == "DELE" && strings.HasSuffix(argument, "/x") {
					if err := os.Remove(filepath.Join(to.root, argument)); err != nil {
						t.Error(err)
					}
				}
				if command == "DELE" && strings.HasSuffix(argument, "/locked") {
					return "550 Permission denied"
				}
				return ""
			}
			to = ftpServer(t, config)
			to.write(ftpTrash+"/x", "x")
			to.write(ftpTrash+"/thing/sub/x", "x")
			to.write(ftpTrash+"/other/x", "x")
			to.write(ftpTrash+"/other/sub/locked", "x")
			news, err := eraseOnFTP(t.Context(), t, New(runtime), to, false, "x", "thing", "other")
			if err != nil {
				t.Fatal(err)
			}
			if err := news.ended["other"]; err == nil || !strings.Contains(err.Error(), `/locked": 550 Permission denied`) || strings.Contains(err.Error(), "files and folders") {
				t.Errorf("the user cannot know what stays: %v", err)
			}
			delete(news.ended, "other")
			news.want(t, 3, "x", "thing")
		})
	}
}

// Copies have left many connections open, and the server has been restarted since then. If it closes all the new ones
// too, that can be better later.
func TestEraseOnFTPAfterARestartOfTheServer(t *testing.T) {
	t.Parallel()
	const open = 12
	var dead, asked atomic.Int32
	var lists sync.WaitGroup
	lists.Add(open)
	var isFull atomic.Bool
	to := ftpServer(t, ftpConfig{
		before: func(command, _ string) string {
			if command == "LIST" && !isFull.Load() { // until all of them are open at the same time
				lists.Done()
				lists.Wait()
			}
			return ""
		},
		after: func(command, _ string) bool { return command == "NOOP" && asked.Add(1) <= dead.Load() },
	})
	to.write(ftpTrash+"/file", "x")
	withBackend(t, to.id, func(b *rcl.Backend) error {
		var all sync.WaitGroup
		for range open {
			all.Go(func() {
				if _, err := b.Fs.List(t.Context(), ""); err != nil {
					t.Error(err)
				}
			})
		}
		all.Wait()
		return nil
	})
	isFull.Store(true)
	files := New(runtime)
	staysInside(t, to.root)
	e := queue.Erase{Folder: to.at(ftpTrash), Operation: ftpOperation, Things: []queue.Erased{{ID: "id1", Name: "file"}}}
	dead.Store(open)
	news, err := eraseThings(t.Context(), t, files, to, e)
	if err != nil {
		t.Fatal(err)
	}
	if news.want(t, 1, "file"); asked.Load() <= open {
		t.Errorf("only %d connections were tried", asked.Load())
	}
	dead.Store(1000)
	_, err = eraseThings(t.Context(), t, files, to, e)
	wantCode(t, err, wire.CodeRemoteUnreachable)
}

// The path of the trash has everything that a server could take for something else, and only one connection
// is allowed.
func TestEraseOnFTPInAnOddFolder(t *testing.T) {
	needsDiskOfUnix(t)
	t.Parallel()
	for name, config := range ftpKinds {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := New(runtime)
			server := ftpServer(t, config)
			c, err := connections.Connection(server.id)
			if err != nil {
				t.Fatal(err)
			}
			c.Options["concurrency"] = "1"
			for _, root := range []string{"", "/", `an "odd" [1] name`, `/an "odd" [1] name`} {
				folder(t, server.root, root)
				to := onDisk(t, connect(t, "ftp", root, c.Options), filepath.Join(server.root, root))
				for _, above := range []string{"", "~", `docs "2" ; x=y`} {
					folder(t, to.root, above)
					trash, err := files.TrashFolder(t.Context(), to.at(above), ftpOperation)
					if err != nil {
						t.Fatal(err)
					}
					to.write(trash+"/thing/a/b", "x")
					staysInside(t, to.root)
					news, err := eraseThings(t.Context(), t, files, to, queue.Erase{
						Folder: to.at(trash), Operation: ftpOperation, Things: []queue.Erased{{ID: "id1", Name: "thing", Kind: wire.Folder}},
					})
					if err != nil {
						t.Fatalf("%q, %q: %v", root, above, err)
					}
					news.want(t, 3, "thing")
					files.Tidy(t.Context(), to.at(trash))
				}
			}
			wantTree(t, server.root, map[string]string{
				"~/": "", `docs "2" ; x=y/`: "", `an "odd" [1] name/`: "", `an "odd" [1] name/~/`: "", `an "odd" [1] name/docs "2" ; x=y/`: "",
			})
		})
	}
}

func TestReadFTPList(t *testing.T) {
	t.Parallel()
	for line, want := range map[string]string{
		"drwxr-xr-x    2 0        0            4096 Dec 25 10:31 a folder":         "folder a folder",
		"-rw-r--r--   1 user     domain users   512 Jan  5  2024 5 Dec 25 10:31 x": "file 5 Dec 25 10:31 x 512",
		"lrwxrwxrwx    1 0        0              12 Dec 25 10:31 link -> to a":     "link link",
		"srwxr-xr-x    1 0        0               0 Dec 25 10:31 socket":           "file socket",
		"crw-rw-rw-   1 root     root       1,   3 Dec 25 10:31 null":              "file null",
		"-rw-r--r--    1 0        0               1 Dec 25 10:31  space in front":  "file  space in front 1",
		"-rw-r--r--    1 0        0               1 25 Dec  2024 day first":        "file day first 1",
		"-rw-r--r--    1 0        0               1 Dec 25 10:31 ../x":             "",
		"-rw-r--r--    1 0        0               1 Dec 25 10:31 a=1;type=dir; b":  "file a=1;type=dir; b 1",
		"total 12": "",
		// The size is the length of what a link leads to, if the server tells it.
		"lrwxrwxrwx    1 0        0               1 Dec 25 10:31 a -> b -> c":            "link a -> b",
		"lrwxrwxrwx    1 0        0               6 Dec 25 10:31 a -> b -> c":            "link a",
		"lrwxrwxrwx    1 0        0               0 Dec 25 10:31 a -> b":                 "link a",
		"lrwxrwxrwx    1 0        0             999 Dec 25 10:31 a -> b":                 "link a",
		"lrwxrwxrwx    1 0        0               1 Dec 25 10:31 without arrow":          "",
		"modify=20261225101112;perm=flcdmpe;type=dir;unique=803U1A;UNIX.mode=0755; a; b": "folder a; b",
		"type=file;size=5;modify=20261225101112.123;  space":                             "file  space 5 10:11:12",
		"Type=OS.unix=slink:/a b;Modify=20261225101112; x":                               "link x",
		"type=OS.unix=symlink; x": "link x",
		"type=dir; ..":            "", "type=file; a/b": "", "type=file;": "",
	} {
		list := readFTPList([]string{line})
		got := ""
		for _, e := range list.entries {
			got = string(e.kind) + " " + e.name
			if e.size != nil {
				got += fmt.Sprint(" ", *e.size)
			}
			if e.mtime != nil && e.kind == wire.File {
				got += e.mtime.Format(" 15:04:05")
			}
		}
		if got != want {
			t.Errorf("%q: got %q, want %q", line, got, want)
		}
	}
	list := readFTPList([]string{"type=cdir;unique=1g2; .", "type=pdir;unique=1g3; ..", "type=dir;unique=1g4; x"})
	if list.number != "1g2" || list.above != "1g3" || !list.hasItself || len(list.entries) != 1 {
		t.Errorf("%+v", list)
	}
	list = readFTPList([]string{"drwx------    2 1000     users        4096 Dec 25 10:31 .", "drwxr-xr-x    9 0        0            4096 Dec 25 10:31 .."})
	if list.number != "1000 users" || list.above != "0 0" {
		t.Errorf("%+v", list)
	}
	for text, want := range map[string][2]os.FileMode{
		"type=cdir;UNIX.mode=0750; .\ntype=pdir;UNIX.mode=02775; ..":                                             {0o750, 0o775},
		"type=cdir;UNIX.mode=01777; .":                                                                           {0o777, 0o777},
		"type=cdir;UNIX.mode=0700; .\ntype=OS.unix=slink:;UNIX.mode=0700; ..\ntype=dir;UNIX.mode=0711; x":        {0o700, 0o777},
		"type=cdir;unique=1g2; .\ntype=pdir;UNIX.mode=rwx; ..":                                                   {0o777, 0o777},
		"drwxr-x---   2 0  0  4096 Dec 25 10:31 .\ndrwx------+  2 0  0  4096 Dec 25 10:31 ..":                    {0o750, 0o700},
		"drwxrwsr-x   2 0  0  4096 Dec 25 10:31 .\ndrwxr-x--T   2 0  0  4096 Dec 25 10:31 ..\ntotal 1":           {0o775, 0o751},
		"drwx------   2 0  0  4096 Dec 25 10:31 x\nlrwxrwxrwx  1 0  0  1 Dec 25 10:31 . -> /\nd--------- 2 0 ..": {0o777, 0o777},
	} {
		if list := readFTPList(strings.Split(text, "\n")); list.mode != want[0] || list.modeAbove != want[1] {
			t.Errorf("%s: %o, %o", text, list.mode, list.modeAbove)
		}
	}
	for line, want := range map[string]bool{
		"drwxr-xr-x    2 0        0            4096 Dec 25 10:31 .": true, "drwxr-xr-x    2 0        0            4096 Dec 25 10:31 ..": false,
	} {
		if list := readFTPList([]string{line}); list.hasItself != want || len(list.entries) > 0 {
			t.Errorf("%s: %+v", line, list)
		}
	}
}
