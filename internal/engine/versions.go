package engine

import (
	"cmp"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/transfer"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file joins the old versions that a service has kept with what filebridge itself has replaced. See docs/design/services.md, "Old
// versions".

// mostVersions is how many a list has.
const mostVersions = 1000

// Versions implements api.Services.
func (s services) Versions(ctx context.Context, at wire.Location) (wire.FileVersions, error) {
	p, c, err := s.withVersions(ctx, at)
	if err != nil {
		return wire.FileVersions{}, err
	}
	at = p.Asked
	ours, err := s.core.queue.OldVersions(ctx, at, mostVersions+1)
	if err != nil {
		return wire.FileVersions{}, err
	}
	found := wire.FileVersions{Complete: true, Refused: refusal(transfer.ErrNoList)}
	if canList(c) {
		found, err = s.core.versions.Versions(ctx, p.Location)
		err = s.core.files.errorAt(ctx, err, p)
		if len(ours) > 0 && wire.CodeOf(err) == wire.CodePathNotFound { // somebody has deleted the file since it was replaced
			found, err = wire.FileVersions{Complete: true, Refused: refusal(err)}, nil
		}
		if err != nil {
			return wire.FileVersions{}, err
		}
	}
	if len(ours) == 0 {
		return found, nil
	}
	now := slices.IndexFunc(found.Versions, func(v wire.FileVersion) bool { return !v.Current })
	if now < 0 {
		now = len(found.Versions)
	}
	old, isMixed := found.Versions[now:], now < len(found.Versions)
	for _, v := range ours {
		old = append(old, v.FileVersion)
	}
	if isMixed { // otherwise the order in which they were replaced is known
		slices.SortStableFunc(old, func(a, b wire.FileVersion) int {
			switch {
			case a.Time != nil && b.Time != nil:
				return b.Time.Compare(*a.Time)
			case a.Time != nil:
				return -1
			case b.Time != nil:
				return 1
			}
			return 0
		})
	}
	if found.Versions = append(found.Versions[:now:now], old...); len(found.Versions) > mostVersions {
		found.Versions, found.Complete = found.Versions[:mostVersions], false
	}
	return found, nil
}

// canList reports whether the service can have a list of old versions. All others are not asked, so they need not even answer.
func canList(c wire.Connection) bool {
	return c.Type == "s3" || c.Type == "webdav" && rcl.MayBeNextcloud(c.Options["url"].Value)
}

// withVersions returns where a file is, and the connection whose server has it. If a volume shows the file, Asked is the place in the
// connection of that. It refuses what is no file, as far as that is known without a question to the server.
func (s services) withVersions(ctx context.Context, at wire.Location) (p lens.Place, c wire.Connection, err error) {
	c, err = s.core.Get(at.Connection)
	if err == nil {
		err = checkFiles("path", c)
	}
	if err == nil { // what filebridge has replaced is found only by the path as it is in a list
		err = checkFolder("path", at.Path)
	}
	if err == nil {
		var found map[string]turned
		found, err = s.core.findSoon(ctx, at.Connection, at.Path)
		if one, ok := found[at.Path]; ok {
			at, err = s.core.exact(ctx, one)
			err = wire.AboutField(err, "path")
		}
	}
	if err == nil && at.Path == "" {
		err = wire.Errorf(wire.CodeBadRequest, "only files have old versions; choose one").WithField("path")
	}
	if err == nil {
		p, err = s.core.files.Below(ctx, at, wire.File)
	}
	if err == nil {
		c, err = s.core.Get(p.Connection)
	}
	if err == nil && p.IsSealed() {
		err = wire.Errorf(wire.CodeNotSupported, "so far, filebridge cannot open old versions in an encrypted folder; what it has replaced itself is in the trash, and can be put back from there")
	}
	return p, c, err
}

// SaveVersion implements api.Services. It can take as long as the copy of a large file, so nobody who deletes a connection waits for it.
func (s services) SaveVersion(ctx context.Context, connection string, v wire.SaveVersion) (wire.SavedVersion, error) {
	p, c, err := s.withVersions(ctx, wire.Location{Connection: connection, Path: v.Path})
	if err != nil {
		return wire.SavedVersion{}, err
	}
	asked, err := s.core.Get(connection) // its folder is the one that the screens name, also for a file in a volume
	if err != nil {
		return wire.SavedVersion{}, err
	}
	switch {
	case v.Version == "":
		err = wire.Errorf(wire.CodeBadRequest, "the version is missing").WithField("version")
	case v.Name != "" && (rcl.HasSlash(v.Name) || rcl.CheckPath(v.Name) != nil):
		err = wire.Errorf(wire.CodeBadRequest, "%q cannot be the name of a file", v.Name).WithField("name")
	case isReserved(v.Name):
		err = wire.Errorf(wire.CodeBadRequest, "%s", reservedText(v.Name)).WithField("name")
	}
	if err != nil {
		return wire.SavedVersion{}, err
	}
	to := transfer.Saving{At: p.Location, Version: v.Version, Name: v.Name}
	if to.Folder, err = s.folderFor(ctx, cmp.Or(v.Folder, asked.DownloadTo)); err != nil {
		return wire.SavedVersion{}, err
	}
	if err := s.core.files.past("folder", wire.Location{Connection: wire.LocalID, Path: to.Folder}, wire.Folder); err != nil {
		return wire.SavedVersion{}, err
	}
	if v.Name != "" { // the engine can have a place there that is gone now, and the next one would take this file for it
		if err := s.core.files.check(ctx, wire.Location{Connection: wire.LocalID, Path: strings.TrimPrefix(to.Folder+"/"+v.Name, "/")}); err != nil {
			return wire.SavedVersion{}, wire.AboutField(err, "name")
		}
	}
	ours, err := s.core.queue.OldVersions(ctx, p.Asked, mostVersions+1) // as many as Versions reads
	if err != nil {
		return wire.SavedVersion{}, err
	}
	if n := slices.IndexFunc(ours, func(o queue.OldVersion) bool { return o.ID == v.Version }); n >= 0 {
		old, err := s.core.files.Below(ctx, wire.Location{Connection: p.Asked.Connection, Path: ours[n].Place}, wire.File)
		if err == nil {
			err = s.core.files.check(ctx, old.Asked)
		}
		if err != nil {
			return wire.SavedVersion{}, err
		}
		to.Was, to.Place, to.IsUnclear = ours[n].FileVersion, old.Path, ours[n].IsUnclear
	} else if !canList(c) {
		return wire.SavedVersion{}, rcl.ErrVersionGone
	}
	file, err := s.core.versions.SaveVersion(ctx, to)
	if err != nil {
		return wire.SavedVersion{}, s.core.files.errorAt(ctx, err, p)
	}
	return wire.SavedVersion{File: "/" + file}, nil
}

// folderFor checks a folder for downloads, and returns it as the built-in connection has it. An empty one stands for that of this
// computer.
func (s services) folderFor(ctx context.Context, folder string) (string, error) {
	refuse := func(code wire.Code, format string, args ...any) (string, error) {
		return "", wire.Errorf(code, format, args...).WithField("folder")
	}
	if _, err := s.core.Get(wire.LocalID); err != nil {
		return refuse(wire.CodeNotSupported, "filebridge cannot save anything on this system yet")
	}
	if folder == "" {
		var err error
		if folder, err = downloads(); err != nil {
			return refuse(wire.CodePathNotFound, "nobody knows the folder for downloads of this computer (%v); choose a folder", err)
		}
	}
	path, isWhole := names.InBuiltIn(folder, s.core.HasDrives)
	if !isWhole {
		begin := "/"
		if s.core.HasDrives {
			begin = "a drive, such as C:/Users"
		}
		return refuse(wire.CodeBadRequest, "the folder must be a whole path on this computer, which begins with %s", begin)
	}
	folder = names.OnThisComputer(path)
	if err := checkFolder("folder", path); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, newLimit) // a network drive can be silent
	defer cancel()
	at := wire.Location{Connection: wire.LocalID, Path: path}
	err := s.core.files.check(ctx, at)
	if err == nil {
		_, err = s.core.files.Folder(ctx, at)
	}
	switch code := wire.CodeOf(err); {
	case err == nil:
		return path, nil
	case isInVolume(err):
		return refuse(code, "the folder %q shows the files of a server, and versions only go into folders of this computer itself; choose another one", folder)
	case code == wire.CodePathNotFound:
		return refuse(code, "the folder %q does not exist on this computer; make it, or choose another one", folder)
	case code == wire.CodeNotAFolder:
		return refuse(code, "%q is no folder; choose another one", folder)
	}
	return "", wire.AboutField(err, "folder")
}

// downloads returns the folder for downloads of this computer, written as in the built-in connection. On Linux, a file of the desktop
// says where it is, because each language has another name for it.
func downloads() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	folder := filepath.Join(home, "Downloads")
	if runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		text, _ := os.ReadFile(filepath.Join(cmp.Or(os.Getenv("XDG_CONFIG_HOME"), filepath.Join(home, ".config")), "user-dirs.dirs"))
		for line := range strings.Lines(string(text)) {
			value, isIt := strings.CutPrefix(strings.TrimSpace(line), `XDG_DOWNLOAD_DIR="`)
			if value = strings.TrimSuffix(value, `"`); !isIt {
				continue
			}
			below, isInHome := strings.CutPrefix(value, "$HOME")
			below = strings.NewReplacer(`\\`, `\`, `\"`, `"`, `\$`, `$`, "\\`", "`").Replace(below)
			if isInHome {
				below = filepath.Join(home, below)
			}
			if filepath.IsAbs(below) {
				folder = filepath.Clean(below)
			}
		}
	}
	return rcl.PathFromDisk(filepath.ToSlash(folder)), nil
}
