package transfer

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Another account may write around the folder of the operation, and exchanges that during the call. In a folder that
// several accounts share, nobody can keep it from that.

// ftpKindsWithoutLinks are ftpKinds, and those of them that can show a link as what it leads to.
func ftpKindsWithoutLinks() map[string]ftpConfig {
	kinds := maps.Clone(ftpKinds)
	for _, kind := range []string{"proftpd", "pure-ftpd"} {
		kinds[kind+" without links"] = ftpConfig{facts: kind, followsLinks: true}
	}
	return kinds
}

// putsLink puts a link to the folder precious in the place of a folder.
func putsLink(t testing.TB, to *target, place string) {
	t.Helper()
	at := filepath.Join(to.root, filepath.FromSlash(place))
	if err := errors.Join(os.Rename(at, at+"-away"), os.Symlink(filepath.Join(to.root, "precious"), at)); err != nil {
		t.Error(err)
	}
}

// The folder of the operation, or the trash around it, becomes a link right before the first command of the call, in the
// next call before the second one, and so on. The link leads to a folder of the user in which everything has the same names,
// also the work folders.
func TestEraseOnFTPWhileTheTrashBecomesALink(t *testing.T) {
	t.Parallel()
	for name, config := range ftpKindsWithoutLinks() {
		for _, place := range []string{ftpTrash, folderOf(ftpTrash)} {
			t.Run(name+", "+nameOf(place), func(t *testing.T) {
				t.Parallel()
				for at := 1; eraseWhileALinkComes(t, config, place, at) && !t.Failed(); at++ {
				}
			})
		}
	}
}

// eraseWhileALinkComes is one of these calls. It returns false if the call has sent fewer commands.
func eraseWhileALinkComes(t *testing.T, config ftpConfig, place string, at int) (hasCome bool) {
	t.Helper()
	var to *target
	var mu sync.Mutex
	isOn, count := false, 0
	var sent []string // since the exchange
	config.before = func(command, argument string) string {
		mu.Lock()
		defer mu.Unlock()
		// A real server stays in the folder that it has entered, whatever has its name by then. This one does not, so nothing
		// happens between CWD and the list. After QUIT, the test can be over.
		if isOn && !slices.Contains([]string{"PWD", "EPSV", "LIST", "QUIT"}, command) {
			if count++; count == at {
				putsLink(t, to, place)
			}
		}
		if count >= at {
			sent = append(sent, command+" "+strings.TrimPrefix(argument, "/"+ftpTrash+"/"))
		}
		return ""
	}
	to = ftpServer(t, config)
	his := "precious" + strings.TrimPrefix(ftpTrash, place)
	work := func(name string) string { return "fb-" + idOnFTP(name) + ".partial" }
	for _, name := range []string{"file", "thing/a", "thing/sub/b", work("begun") + "/x-1/c"} { // an earlier call has begun
		to.write(ftpTrash+"/"+name, "ours: "+name)
	}
	// The file has another size, so whoever looks sees that it is another one.
	for _, name := range []string{"file", "thing/a", "thing/sub/b", work("thing") + "/d", work("thing") + "/e/f", work("begun") + "/d", work("begun") + "/e/f"} {
		to.write(his+"/"+name, "of the user: "+name)
	}
	if err := os.Chmod(filepath.Join(to.root, his), 0o755); err != nil {
		t.Fatal(err)
	}
	mode, before := permissionsOf(filepath.Join(to.root, his)), tree(t, filepath.Join(to.root, "precious"))
	size := int64(len("ours: file"))
	staysInside(t, to.root)
	mu.Lock()
	isOn = true
	mu.Unlock()
	news, err := eraseThings(t.Context(), t, New(runtime), to, queue.Erase{Folder: to.at(ftpTrash), Operation: ftpOperation, Things: []queue.Erased{
		{ID: idOnFTP("begun"), Name: "begun", Kind: wire.Folder}, {ID: idOnFTP("file"), Name: "file", Kind: wire.File, Size: &size},
		{ID: idOnFTP("thing"), Name: "thing", Kind: wire.Folder},
	}})
	mu.Lock()
	defer mu.Unlock()
	if count < at {
		if err != nil {
			t.Error(err)
		}
		return false
	}
	where := fmt.Sprintf("a link before command %d, %q: ", at, sent[0])

	// Between a look or a proof and the next commands, nobody notices it. That can hit a file with the name of a chosen one, but
	// not after the work on a folder. A folder can get another place, with everything in it, and the permissions can change.
	since := func(command string) int {
		return max(0, slices.IndexFunc(sent, func(is string) bool { return strings.HasPrefix(is, command) }))
	}
	now := tree(t, filepath.Join(to.root, "precious"))
	left := slices.Collect(maps.Values(now))
	for path, content := range before {
		switch _, isThere := now[path]; {
		case isThere:
		case slices.Contains(left, content):
			if since("RNFR thing") > 2 {
				t.Errorf("%s%s has another place", where, path)
			}
		case path != strings.TrimPrefix(his+"/file", "precious/"),
			slices.ContainsFunc(sent[:since("DELE file")], func(command string) bool { return strings.Contains(command, work("begun")) }):
			t.Errorf("%s%s is lost", where, path)
		}
	}
	if is := permissionsOf(filepath.Join(to.root, his)); is != mode && since("SITE CHMOD") > 1 {
		t.Errorf("%sthe folder of the user has the mode %o", where, is)
	}
	all := slices.Collect(maps.Values(tree(t, to.root)))
	for name, end := range news.ended {
		for _, content := range all {
			if name == "begun" {
				name = work(name)
			}
			if inside, isOurs := strings.CutPrefix(content, "ours: "); end == nil && isOurs && (inside == name || strings.HasPrefix(inside, name+"/")) {
				t.Errorf("%s%s is said to be gone, and %s is there", where, name, inside)
			}
		}
	}
	return true
}

// The folder becomes a link when the first hundred things are gone. The link leads to a copy, so every file looks like the
// one that was chosen, and only the folder itself tells the difference.
func TestEraseOnFTPNoticesAnotherFolder(t *testing.T) {
	t.Parallel()
	for name, config := range ftpKindsWithoutLinks() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var to *target
			deleted := 0
			config.after = func(command, _ string) bool {
				if command == "DELE" {
					if deleted++; deleted == thingsPerLook {
						putsLink(t, to, ftpTrash)
					}
				}
				return false
			}
			to = ftpServer(t, config)
			e := queue.Erase{Folder: to.at(ftpTrash), Operation: ftpOperation}
			for i := range thingsPerLook + 10 {
				name := fmt.Sprintf("file %03d", i)
				to.write(ftpTrash+"/"+name, "x")
				to.write("precious/"+name, "x")
				e.Things = append(e.Things, queue.Erased{ID: idOnFTP(name), Name: name, Kind: wire.File})
			}
			staysInside(t, to.root)
			before := tree(t, filepath.Join(to.root, "precious"))
			news, err := eraseThings(t.Context(), t, New(runtime), to, e)
			wantCode(t, err, wire.CodeRemoteError)
			news.want(t, thingsPerLook)
			wantTree(t, filepath.Join(to.root, "precious"), before)
		})
	}
}

// Another account puts a folder of its own in the place of that of the operation, when that is closed already. In its own
// folder it can exchange everything, also the work folder. vsftpd has no numbers, but says whose a folder is.
func TestEraseOnFTPInAFolderOfAnotherAccount(t *testing.T) {
	needsDiskOfUnix(t)
	t.Parallel()
	for name, config := range ftpKindsWithoutLinks() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var to *target
			base, work := "/"+ftpTrash, "/fb-"+idOnFTP("second")+".partial"
			isHis := false
			config.owner = func(path string) int {
				if isHis && path == base {
					return 1001
				}
				return 1000
			}
			config.before = func(command, argument string) string {
				at := filepath.Join(to.root, ftpTrash)
				switch {
				case command == "RNFR" && strings.HasSuffix(argument, work) && !isHis:
					isHis = true
					if err := errors.Join(os.Rename(at, at+"-away"), os.Rename(filepath.Join(to.root, "his"), at)); err != nil {
						t.Error(err)
					}
				case command == "DELE" && strings.HasSuffix(argument, "/photo"):
					moved := filepath.Join(to.root, folderOf(argument))
					if err := errors.Join(os.Rename(at+work, at+"/his work"), os.Mkdir(at+work, 0o755), os.Symlink(filepath.Join(to.root, "precious"), moved)); err != nil {
						t.Error(err)
					}
				}
				return ""
			}
			to = ftpServer(t, config)
			for _, name := range []string{ftpTrash + "/first/a", ftpTrash + "/second/a", "his/second/photo", "precious/photo"} {
				to.write(name, "content of "+name)
			}
			news, err := eraseOnFTP(t.Context(), t, New(runtime), to, false, "first", "second")
			wantCode(t, err, wire.CodeRemoteError)
			news.want(t, 2)
			to.wantFile(t, "precious/photo", "content of precious/photo")
			if !isHis {
				t.Error("nothing was exchanged")
			}
		})
	}
}
