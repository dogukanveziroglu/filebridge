package rcl

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// waysOfContent are all calls below internal/rcl with which content of a file can go over a network, by the function that makes them. Each says how it
// keeps the limits for the speed, and the tests of internal/rcl/transfer/limits_test.go count the bytes. Whoever adds another one has to
// decide the same, and docs/design/engine.md, "A limit for the speed", has the list for people.
var waysOfContent = map[string]string{
	"dav_delete.go callDAV sendDAV":                 "a question",
	"dav_versions.go OpenDAVVersion sendDAV":        "Comes",
	"half.go putOnSMB ReadFrom":                     "counted while the source is read",
	"half.go ReadAt ReadAt":                         "takeTurn",
	"hostkeys.go readKey Open":                      "the way to a server",
	"listing.go besideMounts Open":                  "only the names in the local parent directory of a mount",
	"newfile.go isEndOf ReadAt":                     "a few bytes at the end",
	"newfile.go OpenBack Open":                      "Paced: a copy that is read back",
	"newfile.go putOnSFTP ReadFrom":                 "counted while the source is read",
	"newfile.go writeRest ReadAt":                   "a marker with a line of text",
	"pace.go Open Open":                             "it is the limit itself",
	"parts.go readSMBFolder Open":                   "a list",
	"rcltest/rcltest.go Put Put":                    "only for tests",
	"reading.go Open RetrFrom":                      "Comes",
	"reading.go OpenAlone Open":                     "Paced, or a lens, below which underLens calls OpenAlone",
	"reading.go OpenAlone openFTPObject":            "FTPFile.Open",
	"reading.go OpenAlone openSFTPObject":           "SFTPFile",
	"reading.go openFTPObject Open":                 "FTPFile.Open",
	"reading.go openSFTPObject openOnSFTP":          "SFTPFile",
	"reading.go openSFTPObject WriteTo":             "SFTPFile.WriteTo",
	"rights.go open Open":                           "the rights of a file, and not its content",
	"search.go read Open":                           "bytes that are here",
	"search.go read OpenAlone":                      "as in OpenAlone",
	"sftp.go openOnSFTP Open":                       "SFTPFile, whose ReadAt and WriteTo wait",
	"sftp.go OpenOnSFTP openOnSFTP":                 "SFTPFile",
	"sftp.go ReadAt ReadAt":                         "takeTurn",
	"sftp.go WriteTo WriteTo":                       "withoutGaps",
	"small.go SmallFiles Open":                      "the small files of a vault, which are a part of its list",
	"small.go readSmallOnSFTP ReadAt":               "the small files of a vault, which are a part of its list",
	"small.go SmallFiles sendDAV":                   "the small files of a vault, which are a part of its list",
	"transfer/erase_smb.go list Open":               "a list",
	"transfer/ftp_upload.go Put Update":             "counted while the source is read",
	"transfer/mark.go finishMarker OpenBack":        "a marker with a line of text",
	"transfer/mark.go finishMarker Put":             "a marker with a line of text",
	"transfer/mark.go Mark Put":                     "a marker with a line of text",
	"transfer/newfiles.go Put Put":                  "counted while the source is read",
	"transfer/open.go ask Open":                     "FTPFile.Open",
	"transfer/open.go alone OpenAlone":              "as in OpenAlone",
	"transfer/open.go findFile OpenOnFTP":           "FTPFile.Open",
	"transfer/open.go isDescribed ReadAt":           "SFTPFile.ReadAt",
	"transfer/open.go Open OpenAlone":               "as in OpenAlone",
	"transfer/open.go openFile OpenOnSFTP":          "SFTPFile",
	"transfer/open.go part ReadAt":                  "SFTPFile.ReadAt",
	"transfer/open.go read ReadAt":                  "SFTPFile.ReadAt",
	"transfer/open.go rest WriteTo":                 "SFTPFile.WriteTo",
	"transfer/open.go whole Open":                   "FTPFile.Open",
	"transfer/resume.go compareSamples OpenAlone":   "as in OpenAlone",
	"transfer/resume.go readAt ReadAt":              "bytes that are here, or ReadAt in half.go",
	"transfer/resume.go sealAgain Open":             "bytes that are here",
	"transfer/source.go change Open":                "bytes that are here",
	"transfer/source.go Open Open":                  "Paced",
	"transfer/store_s3.go put PutObject":            "an empty object",
	"transfer/store_s3.go readBoth GetObject":       "Comes",
	"transfer/upload.go beginOf Open":               "Paced",
	"transfer/upload.go discardHidden Put":          "an empty file",
	"transfer/upload.go put Copy":                   "Sending",
	"transfer/upload.go takeUp Open":                "source.Open",
	"transfer/verify.go Open OpenBack":              "Paced",
	"transfer/verify.go readOnce Open":              "OpenBack",
	"transfer/versions.go openOnDAV OpenDAVVersion": "Comes",
	"transfer/versions.go openVersion GetObject":    "Comes",
	"vaults/erase.go inside Open":                   "decrypt a listed name in memory",
	"vaults/erase_folders.go treesOf Open":          "decrypt a listed name in memory",
	"vaults/list.go askTogether Open":               "a name",
	"vaults/list.go shown Open":                     "a name",
	"vaults/list.go named Open":                     "a name",
	"way/way.go Check Open":                         "the way to a server",
	"way/way.go signIn Open":                        "the way to a server",
}

func TestEveryWayOfContentIsKnown(t *testing.T) {
	calls := []string{"Open", "OpenAlone", "OpenBack", "OpenOnFTP", "OpenOnSFTP", "openOnSFTP", "openFTPObject", "openSFTPObject", "OpenDAVVersion", "GetObject", "PutObject", "UploadPart",
		"Put", "PutStream", "PutUnchecked", "Update", "OpenWriterAt", "OpenChunkWriter", "Rcat", "Retr", "RetrFrom", "Stor", "StorFrom", "Append", "ReadAt", "WriteTo", "ReadFrom", "Copy", "sendDAV"}
	inValues := []string{"GetObject", "PutObject", "UploadPart"} // also if somebody else calls them
	notNetwork := []string{"os", "io", "unix", "syscall", "windows", "maps", "slices", "ourNames", "configmap"}
	found := map[string]bool{}
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		for _, d := range file.Decls {
			f, isFunc := d.(*ast.FuncDecl)
			if !isFunc {
				continue
			}
			ast.Inspect(f, func(n ast.Node) bool {
				if value, isValue := n.(*ast.SelectorExpr); isValue && slices.Contains(inValues, value.Sel.Name) {
					found[filepath.ToSlash(path)+" "+f.Name.Name+" "+value.Sel.Name] = true
				}
				call, isCall := n.(*ast.CallExpr)
				if !isCall {
					return true
				}
				name := ""
				switch called := call.Fun.(type) {
				case *ast.Ident:
					name = called.Name
				case *ast.SelectorExpr:
					if on, isName := called.X.(*ast.Ident); isName && slices.Contains(notNetwork, on.Name) {
						return true
					}
					if name = called.Sel.Name; name == "Copy" && !isOperations(called.X) {
						return true
					}
				}
				if slices.Contains(calls, name) {
					found[filepath.ToSlash(path)+" "+f.Name.Name+" "+name] = true
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for way := range found {
		if waysOfContent[way] == "" {
			t.Errorf("%q: does this bring content over a network? Then it has to keep the limits for the speed; say here how", way)
		}
	}
	for way := range waysOfContent {
		if !found[way] {
			t.Errorf("%q is not in the code any more", way)
		}
	}
}

func isOperations(x ast.Expr) bool {
	on, isName := x.(*ast.Ident)
	return isName && on.Name == "operations"
}
