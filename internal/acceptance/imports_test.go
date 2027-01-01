package acceptance

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const root = "../.."

// The import rule of section 3. It reads the files, not the packages, so that files for
// other systems and tests count too. The licence list, also a part of criterion 2, is
// checked in internal/licences.
func TestCriterion2OnlyRclImportsRclone(t *testing.T) {
	seen := false
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !strings.HasSuffix(path, ".go") {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, spec := range f.Imports {
			imported, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			if !strings.HasPrefix(imported, "github.com/rclone/") {
				continue
			}
			if strings.HasPrefix(path, filepath.Join(root, "internal", "rcl")+string(filepath.Separator)) {
				seen = true
			} else {
				t.Errorf("%s imports %s", path, imported)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !seen {
		t.Error("nobody imports rclone, so this test looks at the wrong files")
	}
}

// Many functions of rclone replace or delete files by themselves, such as operations.Move and
// operations.Purge. So the engine uses only those that somebody has read. Before one is added here, look
// at what it does if the target exists, if it fails in the middle, and if there are symbolic links.
func TestOnlyKnownFunctionsOfRclone(t *testing.T) {
	known := []string{"Copy", "Mkdir", "Open"}
	const module = "github.com/rclone/rclone/fs/"
	seen := map[string]bool{}
	err := filepath.WalkDir(filepath.Join(root, "internal", "rcl"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		files := token.NewFileSet()
		f, err := parser.ParseFile(files, path, nil, 0)
		if err != nil {
			return err
		}
		for _, spec := range f.Imports {
			imported, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			switch imported {
			case module + "sync":
				t.Errorf("%s imports the sync of rclone, which moves and deletes files", path)
			case module + "operations":
				if spec.Name != nil {
					t.Errorf("%s gives the package operations another name, so nobody can see here what it uses", path)
				}
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if used, ok := n.(*ast.SelectorExpr); ok {
				if pkg, ok := used.X.(*ast.Ident); ok && pkg.Name == "operations" {
					seen[used.Sel.Name] = true
					if !slices.Contains(known, used.Sel.Name) {
						t.Errorf("%s uses operations.%s of rclone", files.Position(used.Pos()), used.Sel.Name)
					}
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) == 0 {
		t.Error("nobody uses the operations of rclone, so this test looks at the wrong files")
	}
}

// deleting are the names of functions that delete something or give it another place: of rclone, of the
// libraries of its backends, of Go, and of internal/rcl itself.
var deleting = []string{
	"CleanUp", "Delete", "DeleteObject", "DeleteObjects", "DirMove", "Move", "PosixRename", "Purge", "Remove", "RemoveAll", "RemoveDirectory", "Rename",
	"RenamexNp", "Renameat", "Renameat2", "MoveFileEx", "NtSetInformationFile", "SetFileInformationByHandle", "Rmdir", "Unlink", "Unlinkat",
	"DeleteOnDAV", "MethodDelete", "RemoveOnSFTP", "RenameOnFTP", "RenameOnSFTP", "RenameOnSMB", "remove", "removeFile", "removeIf", "removeMany", "removeOnce", "removeTouched", "setInfo", "unlinkAt",
}

// deletingFTP are the commands of FTP that do the same. They are sent as texts.
var deletingFTP = []string{"DELE ", "RMD ", "RNTO "}

// whereItIsSafe has every function in internal/rcl that uses one of them, and why nothing of the user can be
// lost there. Some follow links, go into mounted disks, delete a folder with what is in it, or replace what has
// the new name, and a server can do any of that although the function says otherwise.
var whereItIsSafe = map[string]string{
	// The steps of a vault ask the connection below for each rename, and that replaces nothing. What they delete is in the trash by then.
	"vaults/erase_folders.go deletes":        "the places that were proven get the name with which a part of them can be gone",
	"vaults/erase_folders.go gathers":        "the place of a folder goes into the trash, once it is written down what is in it and nothing else leads there",
	"vaults/erase_folders.go placeBack":      "the place of a folder that stays goes back to where the entry leads",
	"vaults/erase_folders.go takes":          "the folder with the places of a thing that stays gets a name that nobody else knows",
	"vaults/move.go exchange":                "one rename, for which the queue has a row",
	"vaults/move.go goesBack":                "what was just moved goes back, because somebody else has taken the name, or has changed the thing or the way to it",
	"vaults/move.go prepare":                 "an entry with only a name, which was made for this step",
	"vaults/move.go rename":                  "one rename, for which the queue has a row",
	"vaults/steps.go away":                   "what a step has left goes into the trash, and clears looks at what is in it",
	"vaults/steps.go bring":                  "a small file that was just made in the shop, into an entry without one",
	"vaults/steps.go clears":                 "what somebody else has put into something that went into the trash goes back",
	"vaults/steps.go folder":                 "a new folder that nobody knows yet",
	"vaults/steps.go longFile":               "a new file that nobody knows yet",
	"vaults/steps.go named":                  "the long name that an entry had before, which goes with the shop",
	"vaults/steps.go outside of a function":  "the description of the calls",
	"vaults/upload.go Commit":                "the folder around a copy that was proven",
	"vaults/upload.go Discard":               "only a question",
	"vaults/upload.go givesWay":              "a new version goes back, because somebody else has taken the name",
	"vaults/upload.go brings":                "the temporary file of an upload, which keeps its name",
	"access_windows.go makeAgain":            "the open file that it has just made itself, and in which nothing was written yet",
	"dav_delete.go DeleteOnDAV":              "one DELETE without a slash at the end, for a file of which the server has said right before that it has it itself",
	"dav_once.go RoundTrip":                  "sends no request of its own; it only looks at the answer to each DELETE",
	"lost.go RoundTrip":                      "blocks the DELETE that would remove a temporary file after a refused WebDAV upload",
	"door.go IsDirect":                       "only asks whether the backend can rename",
	"door.go renameWith":                     "replaces nothing: where the system has no such call, it looks before",
	"erase_unix.go leave":                    "a folder that the walk has emptied, after a look that its name still leads to it",
	"erase_unix.go unlinkAt":                 "one name in an open folder; the system never follows a link for it",
	"erase_unix.go visit":                    "a name in an open folder that the walk has come to from the trash, on the same disk",
	"erase_windows.go leave":                 "the open folder that the walk has emptied, and which nobody else can move or delete meanwhile",
	"erase_windows.go mark":                  "deletes nothing: on a disk such as FAT it takes the mark \"read-only\" away from what goes, if that has no second name",
	"erase_windows.go remove":                "what is open, after a look at it: a file, a link itself or an empty folder; the system refuses a full one",
	"erase_windows.go visit":                 "what is open and was looked at, in an open folder that the walk has come to from the trash",
	"half.go putOnSMB":                       "the file of an upload that has failed, which it has made itself",
	"infolder.go RenameOnFTP":                "one rename as rclone sends it; see rename, send and discardHidden in transfer for the look before",
	"kept_parts.go Again":                    "only takes an id out of a list in memory",
	"kept_parts.go begin":                    "the same",
	"kept_parts.go Done":                     "the same",
	"kept_parts.go RoundTrip":                "only keeps rclone from ending an upload whose parts are still needed",
	"lens/crypt.go LooksWritten":             "takes a version off the end of a name, and asks nobody",
	"newfile.go leave":                       "moves the complete file of an upload out of the folder that was made for it, and removes that one",
	"newfile.go putOnDisk":                   "the file of an upload that has failed, which it has made itself",
	"newfile.go putOnSFTP":                   "the file of an upload that has failed, which it has made itself",
	"newfile.go removeNew":                   "the empty file that an upload has just made itself, and in which nothing was written yet",
	"open.go newFs":                          "forgets an opening in a map of this process",
	"person.go setAsks":                      "forgets a note in a map of this process",
	"rename_darwin.go renameNoReplace":       "the system refuses it if something has the name",
	"rename_linux.go renameNoReplace":        "the system refuses it if something has the name",
	"rename_windows.go renameNoReplace":      "the system refuses it if something has the name",
	"replace.go RenameOnSFTP":                "one request, which a server refuses by the protocol if something has the new name; see send for the others",
	"rights.go RemoveApart":                  "the folder of makeApart, and the unfinished file in it: only this file gives such names",
	"rights.go makeApart":                    "the folder that it has just made, if others can enter it; moves an empty file that the server lets nobody delete into it",
	"rights_unix.go makeOnDisk":              "the empty file that it has just made itself, and in which nothing was written yet",
	"sessions.go forgetICloudServers":        "one small file in the cache folder of the engine, which only rclone writes; it asks iCloud for the content again",
	"sftp.go RemoveOnSFTP":                   "one request, for which no server that somebody has read follows a link",
	"sftp.go cutIfSilent":                    "only takes a connection out of a list in memory",
	"smb_rename.go CheckLink":                "a question that goes the way of a rename from a name to the same name; keepWhatLinksLeadTo ends it before anything is sent",
	"smb_rename.go RenameOnSMB":              "one request, which the server refuses if something has the new name, after it has said that it moves the thing itself",
	"smb_rename.go keepWhatLinksLeadTo":      "gives the backend below a wrapper a DirMove that asks first whether the server follows a link",
	"smb_share.go Remove":                    "one request; see erase_smb.go, which has asked before whether the name is a link",
	"transfer/erase_dav.go send":             "only hands the path of one file in the trash on to DeleteOnDAV",
	"transfer/erase_ftp.go askForReal":       "the folders of the trash while something is in them, once the server has refused RMD for such a folder of its own",
	"transfer/erase_ftp.go clear":            "asks for the work folder of a thing with a rename that gives it the name that it has",
	"transfer/erase_ftp.go clearHidden":      "asks for the work folder of a thing that is gone, on a server that refuses it if something is in there",
	"transfer/erase_ftp.go clearTry":         "folders with the name of those of tryRMD in which the lists show nothing else",
	"transfer/erase_ftp.go empty":            "what has the name of the work folder of a thing and is no link: only this file gives such names, and remove lets the server prove first that it is in the trash",
	"transfer/erase_ftp.go erase":            "asks for the work folder of a thing that is at its place, on a server that refuses it if something is in there",
	"transfer/erase_ftp.go isLink":           "asks about a folder of a thing in the trash in which a list has just shown something, on a server that takes only empty ones",
	"transfer/erase_ftp.go moveUp":           "moves folders of a thing to names in the work folder that nothing has",
	"transfer/erase_ftp.go remove":           "the work folder, or a folder that the server has moved there, on a server that refuses RMD if something is in it, see tryRMD; the files in the work folder only after a new proof",
	"transfer/erase_ftp.go settle":           "renames that give something the name that it has",
	"transfer/erase_ftp.go take":             "DELE and RMD for names in the trash, on a server for which DELE takes away a link itself and RMD an empty folder",
	"transfer/erase_ftp.go tidyFTPOnce":      "the folders of the trash, on a server that has just refused RMD for a full folder",
	"transfer/erase_ftp.go tryRMD":           "folders that the server has just made for it; on ProFTPD and Pure-FTPd a list has shown before that nothing had the name",
	"transfer/erase_ftp.go whole":            "moves a folder of the trash to a name in the work folder that nothing has, and removes that one if it is empty",
	"transfer/erase_sftp.go empty":           "removes a folder in work, on a server that refuses that if something is in it, see testRmdir",
	"transfer/erase_sftp.go goOn":            "gives a thing its place back that makeRoom has taken from there",
	"transfer/erase_sftp.go makeRoom":        "moves a thing in the trash to the name of work, which is free, and back, and removes it if it is empty; only with OpenSSH, which refuses it otherwise",
	"transfer/erase_sftp.go moveToWork":      "moves a folder in the trash to a name in work that nobody else has",
	"transfer/erase_sftp.go putAway":         "the link of testLinks in work, by its name, after a look that nothing else has ever got there",
	"transfer/erase_sftp.go removeTest":      "folders that testRmdir has made in work, with nothing of the user in them",
	"transfer/erase_sftp.go removeWork":      "removes work after a look, on a server that refuses that if something is in it; before testRmdir knows that, it only has what that has made",
	"transfer/erase_sftp.go takeFile":        "one file or link in the trash or in work",
	"transfer/erase_sftp.go takeFolder":      "a folder after a look that it is no link, on a server that shows links and refuses it if something is in it",
	"transfer/erase_sftp.go testLinks":       "a link that it has made in work",
	"transfer/erase_sftp.go testRmdir":       "a folder that it has made in work, with nothing of the user in it",
	"transfer/erase_smb.go askAbout":         "the empty file that it has made for the question",
	"transfer/erase_smb.go askFull":          "a file and a folder that it has made itself",
	"transfer/erase_smb.go inside":           "the empty file that it has made for the question",
	"transfer/erase_smb.go removeEnd":        "a link that the question has just found, by its own name",
	"transfer/erase_smb.go removeFile":       "a name that the lists of this call have shown, and that led nowhere else then or is shown as a link; a chosen file is looked at once more",
	"transfer/erase_smb.go removeFolder":     "names in a folder that it has just looked at again",
	"transfer/erase_smb.go removeThings":     "only hands the chosen names on, which the questions have been about",
	"transfer/erase_smb.go rename":           "one rename; its callers know that the new name is one of ours, that of what is to go, or free after a look",
	"transfer/erase_smb.go replace":          "a file of ours that has got the name of what was to go, after a look at that",
	"transfer/erase_smb.go run":              "the empty file and folder of this call, and those of an earlier one that have the name of a thing",
	"transfer/erase_store.go remove":         "versions right below our markers and what has a place in the trash, each by its id or its ETag, after a list has just shown them there",
	"transfer/erase_store.go run":            "only hands on what the last list has shown of the chosen things",
	"transfer/erase_store.go takeAway":       "markers that the request before has just set, by their ids",
	"transfer/hide.go outside of a function": "only describes what a bucket can do",
	"transfer/hide.go remove":                "what send gives it, and before a second try it asks once more whether the bucket still keeps versions",
	"transfer/hide.go send":                  "sets markers, and asks right before that whether the bucket still keeps versions",
	"transfer/hide.go show":                  "the markers of a deletion, by their ids, so that what is below them can be seen again",
	"transfer/mark.go keepMarker":            "what has the name of a marker, which an earlier try has left",
	"transfer/move.go CanMove":               "only describes a rename that is never sent",
	"transfer/move.go Move":                  "only hands a queue.Move on",
	"transfer/move.go checkRequest":          "only asks whether the storage can rename",
	"transfer/move.go elsewhere":             "one rename, only of backends that do not replace what has the name",
	"transfer/move.go onSMB":                 "only hands one rename on to RenameOnSMB",
	"transfer/move.go send":                  "one rename, after a look at both places and at links that the server follows",
	"transfer/newfiles.go Put":               "a file with the temporary name of the upload, which an earlier try has left",
	"transfer/over.go dropTwin":              "the old name of a file that has two, after both were read and have the same content, and a last look at the one that goes",
	"transfer/over.go mayRename":             "only describes a rename that is never sent",
	"transfer/relocate.go removeOrLose":      "originals whose twin a list has just shown at the new place, or copies of our own, each by its id or its ETag",
	"transfer/replace.go canReplace":         "only asks whether the storage can rename",
	"transfer/replace.go send":               "one rename after a look at both places: the old version into the trash, the copy to the name that is free then, or the old version back",
	"transfer/store_order.go inOrder":        "only takes a name out of a list in memory",
	"transfer/store_s3.go compared":          "one copy that this call has just made, by its ETag or its version, because it has another content than its original",
	"transfer/store_s3.go remove":            "objects by an id or an ETag, and none without both; its callers know what these are",
	"transfer/store_s3.go removeIf":          "one request; only the try-out sends it without an id or an ETag, or removeOne to a server that knows no condition, after a look",
	"transfer/store_s3.go removeMany":        "one request with an id or an ETag for each object; only the try-out sends it without both",
	"transfer/store_s3.go removeOne":         "one request by an id or an ETag; its callers know what it is, and look before if the server ignores the ETag",
	"transfer/store_s3.go removeTouched":     "only hands objects on, each with its id or its ETag, and none without both",
	"transfer/store_trial.go clear":          "the empty files of the try-out, without a condition, because nobody else knows their random names",
	"transfer/store_trial.go end":            "the empty files that the try-out has just written, by their ids or ETags",
	"transfer/store_trial.go keeps":          "a random name that nobody has, or an empty file that the try-out has just written",
	"transfer/store_trial.go marks":          "an empty file that the try-out has just written, and then the marker that hides it, by its id",
	"transfer/store_trial.go mayShow":        "a random name that nobody has, only to find out whether the key may do it",
	"transfer/trash.go Tidy":                 "only folders of the trash, and only where the server refuses that if something is in them",
	"transfer/trash.go makeTrash":            "only folders that this call has made, and only where the server refuses that if something is in them",
	"transfer/upload.go discardDirect":       "only a file of which this process knows that it was written by the upload",
	"transfer/upload.go discardHidden":       "only the temporary names of the upload, of which the server shows one",
	"transfer/upload.go discardPartial":      "only the temporary name of the upload, which has its id",
	"transfer/upload.go remove":              "one file; its callers know that an upload has written it",
	"transfer/upload.go rename":              "gives a proven copy its name after a look whether it is free",
	"transfer/versions.go removeHalf":        "the temporary file of a saved version on this computer, whose name has an id of this version; a link with that name goes itself, and no other call works on it",
}

// Whoever deletes in internal/rcl has to say here why it is safe. The functions are looked for by their names
// alone, so that nobody can store one in a variable without being seen.
func TestDeletingIsExplained(t *testing.T) {
	folder := filepath.Join(root, "internal", "rcl")
	found := map[string]bool{}
	err := filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		files := token.NewFileSet()
		f, err := parser.ParseFile(files, path, nil, 0)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			name := "outside of a function"
			var declared *ast.Ident
			if fn, ok := decl.(*ast.FuncDecl); ok {
				name, declared = fn.Name.Name, fn.Name
			}
			place := filepath.ToSlash(strings.TrimPrefix(path, folder+string(filepath.Separator))) + " " + name
			ast.Inspect(decl, func(n ast.Node) bool {
				if used, ok := n.(*ast.SelectorExpr); ok {
					if pkg, ok := used.X.(*ast.Ident); ok && pkg.Name == "queue" {
						return false // queue.Move only describes a rename
					}
				}
				uses := ""
				switch n := n.(type) {
				case *ast.Ident:
					if n != declared && slices.Contains(deleting, n.Name) {
						uses = n.Name
					}
				case *ast.BasicLit:
					if slices.ContainsFunc(deletingFTP, func(command string) bool { return strings.HasPrefix(n.Value, `"`+command) }) {
						uses = n.Value
					}
				}
				if uses == "" {
					return true
				}
				if found[place] = true; whereItIsSafe[place] == "" {
					t.Errorf("%s: %q is not in the table of this test, and uses %s", files.Position(n.Pos()), place, uses)
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for place := range whereItIsSafe {
		if !found[place] {
			t.Errorf("%q deletes nothing any more; take it out of the table", place)
		}
	}
}

// Clients of the engine must not carry rclone with them, not even through another package.
func TestCriterion2ClientsAreFreeOfRclone(t *testing.T) {
	const module = "github.com/dogukanveziroglu/filebridge/internal/"
	cmd := exec.Command("go", "list", "-deps", module+"wire", module+"home", module+"rcenv", module+"policy", module+"api", module+"client")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	for pkg := range strings.Lines(string(out)) {
		if strings.HasPrefix(pkg, "github.com/rclone/") {
			t.Errorf("a client imports %s", strings.TrimSpace(pkg))
		}
	}
}
