package rcl

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	ourNames "github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"golang.org/x/sys/windows"
)

// here is a folder of this computer in the built-in connection.
func here(full string) string { return filepath.ToSlash(ourNames.Usual(full)) }

func TestDrivesOfWindows(t *testing.T) {
	drives, err := drivesOfSystem().Names()
	if err != nil || !slices.IsSorted(drives) || !slices.Contains(drives, drivesOfSystem().System()) || !slices.Contains(drives, os.Getenv("SystemDrive")) {
		t.Errorf("got %q, %v, and the system is on %q", drives, err, drivesOfSystem().System())
	}
	r, _ := runtimeWithLog(t, t.Output(), nil)
	listing, err := r.List(t.Context(), wire.LocalID, "")
	if err != nil || len(listing.Entries) != len(drives) || !listing.Complete {
		t.Errorf("the list of the drives: %+v, %v", listing, err)
	}
	windowsFolder, err := windows.GetWindowsDirectory()
	if err != nil {
		t.Fatal(err)
	}
	listing, err = r.List(t.Context(), wire.LocalID, here(windowsFolder))
	if err != nil || !slices.ContainsFunc(listing.Entries, func(e wire.Entry) bool {
		return strings.EqualFold(e.Path, here(windowsFolder)+"/System32") && e.Kind == wire.Folder
	}) {
		t.Errorf("the list of %s: %+v, %v", windowsFolder, listing, err)
	}
	// Whole drives have folders that nobody may open, junctions, and files that are always in use.
	if listing, err := r.List(t.Context(), wire.LocalID, drivesOfSystem().System()); err != nil || len(listing.Entries) == 0 {
		t.Errorf("the list of the drive of the system: %+v, %v", listing, err)
	}
	if err := r.Use(t.Context(), []string{wire.LocalID}, func(context.Context, []*Backend) error { return nil }); err == nil {
		t.Error("the built-in connection was opened without a drive")
	}
	// People write a drive without its slash, and mean all of it.
	if err := r.store.Add(store.Connection{ID: "c_drive", Type: "local", Root: drivesOfSystem().System()}); err != nil {
		t.Fatal(err)
	}
	whole, err := r.List(t.Context(), "c_drive", "")
	if err != nil || !slices.ContainsFunc(whole.Entries, func(e wire.Entry) bool { return strings.EqualFold(e.Name, filepath.Base(windowsFolder)) }) {
		t.Errorf("a connection that begins at a drive: %+v, %v", whole, err)
	}
	unused := ""
	for letter := 'Z'; letter > 'C' && unused == ""; letter-- {
		if drive := string(letter) + ":"; !slices.Contains(drives, drive) {
			unused = drive
		}
	}
	for _, path := range []string{unused, unused + "/folder"} {
		// Never path_not_found: it can be a disk that is not connected.
		if _, err := r.List(t.Context(), wire.LocalID, path); wire.CodeOf(err) != wire.CodeRemoteError || !strings.Contains(err.Error(), `"`+unused+`/" was not found`) {
			t.Errorf("the list of %s, which is no drive: %v, want remote_error", path, err)
		}
		if _, err := r.Stat(t.Context(), wire.LocalID, path); wire.CodeOf(err) != wire.CodeRemoteError || !strings.Contains(err.Error(), `"`+unused+`/" was not found`) {
			t.Errorf("a look at %s, which is no drive: %v, want remote_error", path, err)
		}
	}
}

// A path of more than 260 characters needs \\?\ in front, which rclone writes.
func TestLongPathsOfWindows(t *testing.T) {
	r, _ := runtimeWithLog(t, t.Output(), nil)
	folder := t.TempDir()
	deep := filepath.Join(folder, strings.Repeat("a", 200), strings.Repeat("b", 200), strings.Repeat("c", 200))
	if err := errors.Join(os.MkdirAll(`\\?\`+deep, 0o700), os.WriteFile(`\\?\`+filepath.Join(deep, "file.txt"), []byte("x"), 0o600)); err != nil {
		t.Fatal(err)
	}
	listing, err := r.List(t.Context(), wire.LocalID, here(deep))
	if err != nil || len(listing.Entries) != 1 || listing.Entries[0].Path != here(deep)+"/file.txt" {
		t.Errorf("got %+v, %v", listing, err)
	}
	place, err := r.OnDrive(wire.Location{Connection: wire.LocalID, Path: here(deep)})
	if err != nil {
		t.Fatal(err)
	}
	err = r.UseSoon(t.Context(), place.Connection, func(ctx context.Context, b *Backend) error {
		name, err := b.OnDisk(place.Path + "/file.txt")
		if err == nil {
			_, err = os.Lstat(name)
		}
		if err == nil {
			_, err = b.Look(ctx, place.Path+"/file.txt")
		}
		if err == nil {
			err = b.MakeEmpty(ctx, place.Path+"/new.txt")
		}
		if err == nil {
			err = b.RenameOnDisk(place.Path+"/new.txt", place.Path+"/renamed.txt")
		}
		if err == nil {
			err = b.Flush(place.Path + "/renamed.txt")
		}
		if err != nil {
			return err
		}
		// No name can have so many characters, so nothing has it.
		tooLong := place.Path + "/" + strings.Repeat("d", 300)
		if _, err := b.Look(ctx, tooLong); wire.CodeOf(err) != wire.CodePathNotFound {
			t.Errorf("a name of 300 characters: %v, want path_not_found", err)
		}
		if mount, err := b.Mount(place.Path + "/not/there"); err != nil || !strings.EqualFold(mount, filepath.VolumeName(folder)+`\`) {
			t.Errorf("the disk of the folder is at %q, %v", mount, err)
		}
		return nil
	})
	if err != nil {
		t.Error(err)
	}
}

// A junction is no folder of its own. Whoever deletes or lists it as one would do that to what it leads to.
func TestJunctions(t *testing.T) {
	r, _ := runtimeWithLog(t, t.Output(), nil)
	folder := t.TempDir()
	target := filepath.Join(folder, "target")
	if err := errors.Join(os.Mkdir(target, 0o700), os.WriteFile(filepath.Join(target, "file.txt"), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(folder, "junction"), target).CombinedOutput(); err != nil {
		t.Skipf("%v: %s", err, out)
	}
	listing, err := r.List(t.Context(), wire.LocalID, here(folder))
	if err != nil || len(listing.Entries) != 2 {
		t.Fatalf("got %+v, %v", listing, err)
	}
	place, err := r.OnDrive(wire.Location{Connection: wire.LocalID, Path: here(folder) + "/junction"})
	if err != nil {
		t.Fatal(err)
	}
	err = r.UseSoon(t.Context(), place.Connection, func(ctx context.Context, b *Backend) error {
		entry, err := b.Look(ctx, place.Path)
		if err != nil {
			return err
		}
		isLink, err := b.IsLink(ctx, place.Path, "")
		if err != nil {
			return err
		}
		if shown := listing.Entries[0]; shown.Name != "junction" || shown.Kind == wire.Folder || entry.Kind != shown.Kind || !isLink {
			t.Errorf("the list has %+v, a look says %+v, and link: %v", shown, entry, isLink)
		}
		if isFolder, err := b.IsFolder(ctx, place.Path); err != nil || isFolder {
			t.Errorf("a folder: %v, %v", isFolder, err)
		}
		// The way to a target can lead through one.
		if mount, err := b.Mount(place.Path + "/file.txt"); err != nil || !strings.EqualFold(mount, filepath.VolumeName(folder)+`\`) {
			t.Errorf("the disk behind the junction is at %q, %v", mount, err)
		}
		if _, err := b.MountIn(place.Path + "/file.txt"); err != nil {
			t.Errorf("a disk below the junction: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Error(err)
	}
}

// The new version of a file is for the same people as the old one, before anything is in it.
func TestAccessOfAReplacedFile(t *testing.T) {
	icacls := func(path string, args ...string) {
		t.Helper()
		if out, err := exec.Command("icacls", append([]string{path}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("icacls %s %q: %v\n%s", path, args, err, out)
		}
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	me := "*" + user.User.Sid.String()
	accessOf := func(name string) string {
		t.Helper()
		file, list, err := accessTo(name, 0)
		if err != nil {
			t.Fatal(err)
		}
		_ = windows.CloseHandle(file)
		return list.String()
	}
	for name, change := range map[string]func(old string){
		"as every file there":         func(string) {},
		"closed for the others":       func(old string) { icacls(old, "/inheritance:r", "/grant:r", me+":F") },
		"open for one more":           func(old string) { icacls(old, "/grant", "*S-1-5-11:R") },
		"without what the folder has": func(old string) { icacls(old, "/inheritance:d"); icacls(old, "/remove", "*S-1-5-32-545") },
	} {
		folder := t.TempDir()
		icacls(folder, "/grant", me+":(OI)(CI)F", "*S-1-5-32-545:(OI)(CI)R")
		old, made := filepath.Join(folder, "old"), filepath.Join(folder, "new")
		if err := errors.Join(os.WriteFile(old, nil, 0o600), os.WriteFile(made, nil, 0o600)); err != nil {
			t.Fatal(err)
		}
		change(old)
		want := accessOf(old)
		if err := takeAccess(`\\?\`+made, `\\?\`+old); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if got := accessOf(made); !sameAccess(got, want) {
			t.Errorf("%s: the new file has %s, want %s", name, got, want)
		}
		if err := os.WriteFile(made, []byte("x"), 0o600); err != nil {
			t.Errorf("%s: nobody can write it: %v", name, err)
		}
	}
	if err := takeAccess(filepath.Join(t.TempDir(), "new"), filepath.Join(t.TempDir(), "gone")); err != nil {
		t.Errorf("without an old file: %v", err)
	}
}

// Windows looks up the number of a file only when somebody asks for it.
func TestFolderThatIsExchangedWhileItIsRead(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "folder")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(folder)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.SameFile(before, before) // as readFolder does
	if err := errors.Join(os.Rename(folder, folder+" 2"), os.Mkdir(folder, 0o700)); err != nil {
		t.Fatal(err)
	}
	if after, err := os.Stat(folder); err != nil || os.SameFile(before, after) {
		t.Errorf("another folder counts as the same one: %v", err)
	}
}
