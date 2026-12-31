package imports

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/connection"
	"github.com/dogukanveziroglu/filebridge/internal/imports/cyberduck"
	"github.com/dogukanveziroglu/filebridge/internal/imports/exported"
	"github.com/dogukanveziroglu/filebridge/internal/imports/filezilla"
	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
	"github.com/dogukanveziroglu/filebridge/internal/imports/rcloneconf"
	"github.com/dogukanveziroglu/filebridge/internal/imports/winscp"
	"github.com/dogukanveziroglu/filebridge/internal/units"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file knows which programs there are: where their files are, and how to tell one from another.

// programs are their names for texts.
var programs = map[string]string{
	wire.ImportRclone: "rclone", wire.ImportSSH: "ssh", wire.ImportFileZilla: "FileZilla", wire.ImportCyberduck: "Cyberduck", wire.ImportWinSCP: "WinSCP",
	wire.ImportFilebridge: "filebridge",
}

// hasSites reports whether a source is one of the programs for file transfers, or filebridge itself. rclone and ssh have rules of their
// own for keys: their settings say exactly what they do with one.
func hasSites(source string) bool { return source != wire.ImportRclone && source != wire.ImportSSH }

// maxTogetherSent is how much all files of one request can have.
const maxTogetherSent = 4 << 20

// file is one that was read. A file of rclone, FileZilla or WinSCP is alone, and the bookmarks of Cyberduck are many.
type file struct {
	name string // for messages
	data []byte
	bad  string // why it is left out, for one in a folder
}

// checkSource finds out whether a request says enough.
func checkSource(n wire.NewImport) error {
	isSent := n.Data != nil || len(n.Files) > 0
	switch {
	case n.Data != nil && len(n.Files) > 0:
		return wire.Errorf(wire.CodeBadRequest, "send either data or files").WithField("files")
	case n.Source == "" && !isSent:
		return wire.Errorf(wire.CodeBadRequest, "the source is missing").WithField("source")
	case n.Source != "" && programs[n.Source] == "":
		return wire.Errorf(wire.CodeBadRequest, "there is no source %q", n.Source).WithField("source")
	case n.Source == wire.ImportFilebridge && !isSent:
		return wire.Errorf(wire.CodeBadRequest, "a file of filebridge has no usual place; send it").WithField("data")
	case len(n.Files) > 1 && n.Source != "" && n.Source != wire.ImportCyberduck:
		return wire.Errorf(wire.CodeBadRequest, "only the bookmarks of Cyberduck and Mountain Duck are in several files").WithField("files")
	}
	return nil
}

// content returns the files: what the client has sent, or what is at the usual place, with its path.
func (s *Service) content(ctx context.Context, n wire.NewImport) (files []file, path string, err error) {
	sent, field := n.Files, "files"
	if n.Data != nil {
		sent, field = []wire.ImportFile{{Data: *n.Data}}, "data"
	}
	if len(sent) == 0 {
		places, err := s.computer.places(n.Source)
		if err != nil {
			return nil, "", err
		}
		if len(places) == 0 {
			return nil, "", wire.Errorf(wire.CodePathNotFound, "%s does not keep its sites in a file on this computer; choose one", programs[n.Source])
		}
		return s.usual(ctx, n.Source, places)
	}
	together := 0
	for _, one := range sent {
		data, err := base64.StdEncoding.DecodeString(one.Data)
		if err != nil {
			return nil, "", wire.Errorf(wire.CodeBadRequest, "the content of the file is not in base64").WithField(field)
		}
		if together += len(data); len(data) > maxFile {
			return nil, "", tooLarge("the file")
		} else if together > maxTogetherSent {
			return nil, "", wire.Errorf(wire.CodeFileInvalid, "the files are larger than %s together; choose fewer of them", units.Size(maxTogetherSent))
		}
		files = append(files, file{name: found.Shown(one.Name), data: data})
	}
	return files, "", nil
}

// usual reads the files at the first of some places that has any.
func (s *Service) usual(ctx context.Context, source string, places []string) ([]file, string, error) {
	if source != wire.ImportCyberduck {
		data, path, err := s.computer.readFirst(ctx, places)
		return []file{{data: data}}, path, err
	}
	folder := s.computer.firstWithBookmarks(places)
	if folder == "" {
		return nil, "", wire.Errorf(wire.CodePathNotFound, "there are no bookmarks; filebridge has looked at %s", strings.Join(places, " and "))
	}
	names, err := s.computer.bookmarksIn(folder)
	if err != nil {
		return nil, "", wire.Errorf(wire.CodeFileInvalid, "cannot read the folder with the bookmarks: %w", err)
	}
	if len(names) == 0 { // the last one was deleted since firstWithBookmarks has looked
		return nil, "", wire.Errorf(wire.CodePathNotFound, "there are no bookmarks any more in %s", folder)
	}
	files, together := []file{}, 0
	for i, name := range names {
		if err := ctx.Err(); err != nil {
			return nil, "", err
		}
		one := file{name: name}
		if i < found.MaxConnections && together <= maxTogether { // the reader says that there are more
			var err error
			if one.data, err = s.computer.readSettings(filepath.Join(folder, name)); err != nil {
				one.bad, _ = asError(err)
			}
			together += len(one.data)
		} else {
			one.bad = "there are too many"
		}
		files = append(files, one)
	}
	return files, folder, nil
}

// readBookmarks gives those files to the reader that could be read.
func readBookmarks(files []file) (all []found.Connection, warnings []string, err error) {
	var good []cyberduck.File
	bad, more := 0, 0
	const mostWarnings = 20
	for _, f := range files {
		switch {
		case f.bad == "":
			good = append(good, cyberduck.File{Name: f.name, Data: f.data})
		case len(good)+bad >= found.MaxConnections:
			more++
		default:
			if bad++; bad <= mostWarnings {
				warnings = append(warnings, fmt.Sprintf("The bookmark %s was left out: %s.", found.Shown(f.name), f.bad))
			}
		}
	}
	if more > 0 {
		warnings = append(warnings, fmt.Sprintf("There are %d bookmarks. Only the first %d were read.", len(files), len(files)-more))
	}
	if len(good) == 0 {
		return nil, warnings, nil
	}
	all, others, err := cyberduck.Read(good, len(files) == 1)
	return all, append(warnings, others...), err
}

// sumOfFiles stands for everything that was read.
func sumOfFiles(files []file) [sha256.Size]byte {
	h := sha256.New()
	for _, f := range files {
		fmt.Fprintf(h, "%q %q %d\n", f.name, f.bad, len(f.data))
		h.Write(f.data)
	}
	return [sha256.Size]byte(h.Sum(nil))
}

var (
	rcloneType = regexp.MustCompile(`(?m)^[ \t]*type[ \t]*[=:]`)
	anySection = regexp.MustCompile(`(?m)^[ \t]*\[[^\]\r\n]+\]`)
	blockOfSSH = regexp.MustCompile(`(?mi)^[ \t]*"?(host|match|include)"?[ \t=]`)
)

// sourceOf finds out from which program some files are.
func sourceOf(files []file) (string, error) {
	if len(files) > 1 {
		if i := slices.IndexFunc(files, func(f file) bool { return !cyberduck.Is(f.data) }); i >= 0 {
			return "", wire.Errorf(wire.CodeFileInvalid, "%s is no bookmark of Cyberduck or Mountain Duck, and only these can be read several at a time", files[i].name)
		}
		return wire.ImportCyberduck, nil
	}
	data := files[0].data
	switch {
	case exported.Is(data):
		return wire.ImportFilebridge, nil
	case filezilla.Is(data):
		return wire.ImportFileZilla, nil
	case cyberduck.Is(data):
		return wire.ImportCyberduck, nil
	case winscp.Is(data):
		return wire.ImportWinSCP, nil
	case rcloneconf.IsEncrypted(data), anySection.Match(data) && rcloneType.Match(data):
		return wire.ImportRclone, nil
	case blockOfSSH.Match(data) && !anySection.Match(data):
		return wire.ImportSSH, nil
	case bytes.HasPrefix(data, []byte("RCLONE_ENCRYPT_V")):
		return wire.ImportRclone, nil // which says that it is too new
	}
	return "", wire.Errorf(wire.CodeFileInvalid, "filebridge does not know from which program this file is; it reads those of rclone, SSH, FileZilla, Cyberduck, Mountain Duck, WinSCP and filebridge")
}

// placesOfPrograms returns where the programs for file transfers have their files, in their order. There is none if a program does not
// run on this system, or keeps everything in the registry.
func (c computer) placesOfPrograms(source string) (places []string) {
	add := func(folder string, rest ...string) {
		if filepath.IsAbs(folder) {
			places = append(places, filepath.Join(append([]string{folder}, rest...)...))
		}
	}
	appData, isWindows := c.getenv("APPDATA"), c.system == "windows"
	switch source {
	case wire.ImportFileZilla:
		if isWindows {
			add(appData, "FileZilla", "sitemanager.xml")
			break
		}
		add(c.getenv("XDG_CONFIG_HOME"), "filezilla", "sitemanager.xml")
		add(c.home, ".config", "filezilla", "sitemanager.xml")
		if c.system == "linux" { // as a Flatpak
			add(c.home, ".var", "app", "org.filezillaproject.Filezilla", "config", "filezilla", "sitemanager.xml")
		}
		add(c.home, ".filezilla", "sitemanager.xml")
	case wire.ImportCyberduck: // docs.cyberduck.io/cyberduck/faq
		switch c.system {
		case "windows":
			add(appData, "Cyberduck", "Bookmarks")
			add(c.getenv("LOCALAPPDATA"), "Packages", "iterate.37637C3DE32E5_gr99yradmgg3r", "LocalCache", "Roaming", "Cyberduck", "Bookmarks")
		case "darwin":
			add(c.home, "Library", "Group Containers", "G69SCX94XU.duck", "Library", "Application Support", "duck", "Bookmarks")
			add(c.home, "Library", "Application Support", "Cyberduck", "Bookmarks")
		default: // the command line of Cyberduck
			add(c.home, ".duck", "Bookmarks")
		}
	case wire.ImportWinSCP: // winscp.net/eng/docs/config
		if isWindows {
			add(appData, "WinSCP.ini")
		}
	}
	return slices.Compact(places)
}

const ofBookmarks = ".duck"

// bookmarksIn returns the names of the bookmarks in a folder.
func (c computer) bookmarksIn(folder string) (names []string, err error) {
	if c.elsewhere(folder) {
		return nil, connection.ErrUnusual
	}
	var entries []fs.DirEntry
	if !inTime(filepath.Join(folder, ofBookmarks), func() { entries, err = readDir(folder) }) {
		return nil, errSilent
	}
	for _, e := range entries {
		if name := e.Name(); strings.EqualFold(filepath.Ext(name), ofBookmarks) && !strings.HasPrefix(name, ".") {
			names = append(names, name)
		}
	}
	return names, err
}

// container is what comes in front of the name of a folder that belongs to other programs on a Mac.
const container = "/Library/Group Containers/"

// whereBookmarksMayBe is firstWithBookmarks for somebody who has not asked for them yet. On a Mac, the system asks the user before a program
// looks into the folder of another one, and that would come out of nowhere for whoever only opens the page. So there it is enough that the
// folder of the program exists.
func (c computer) whereBookmarksMayBe(folders []string) string {
	for _, folder := range folders {
		slashed := filepath.ToSlash(folder)
		if at := strings.Index(slashed, container); c.system == "darwin" && at >= 0 {
			name, _, _ := strings.Cut(slashed[at+len(container):], "/")
			if _, err := stat(filepath.FromSlash(slashed[:at+len(container)] + name)); err == nil {
				return folder
			}
			continue
		}
		if found := c.firstWithBookmarks([]string{folder}); found != "" {
			return found
		}
	}
	return ""
}

// firstWithBookmarks returns the first folder that has bookmarks, or that nobody can read: the user has to hear about it.
func (c computer) firstWithBookmarks(folders []string) string {
	for _, folder := range folders {
		if names, err := c.bookmarksIn(folder); len(names) > 0 || err != nil && !errors.Is(err, fs.ErrNotExist) {
			return folder
		}
	}
	return ""
}

// fromHome returns the path of a folder that begins with ~ as it is on this computer.
func (c computer) fromHome(folder string) string {
	if folder == "~" || strings.HasPrefix(folder, "~/") {
		return c.home + folder[1:]
	}
	return folder
}
