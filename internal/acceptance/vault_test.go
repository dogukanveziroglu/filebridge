//go:build unix

package acceptance

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/testvault"
)

// If the tests run through an encrypted folder, see lensVariable, they look at the disk through its key. plain has the functions of the
// package os for that: each takes a path as the user knows it, and works with what is at its place on the disk. For every path that is in no
// encrypted folder they are those of os.
var plain plainDisk

type plainDisk struct{}

// vault is an encrypted folder of the disk.
type vault struct {
	root string
	key  *testvault.Key
}

var vaults struct {
	sync.RWMutex
	all []vault // the longest path first
}

// vaultOf returns the encrypted folder in which a path is, and the names behind it.
func vaultOf(full string) (v vault, inside string, ok bool) {
	vaults.RLock()
	defer vaults.RUnlock()
	for _, v := range vaults.all {
		if inside, ok := strings.CutPrefix(full, v.root+"/"); ok {
			return v, inside, true
		}
	}
	return vault{}, "", false
}

// vaultPassword is that of each encrypted folder which throughLens makes.
const vaultPassword = "open the folder of the tests"

const (
	scriptMounts = "a script mounts disks in it by the names that the user knows, and what a mounted disk means is the same without a key"
	vaultsInIt   = "it makes encrypted folders of its own"
	engineInIt   = "the folder of the engine itself is in this place, and would be encrypted too"
)

// notEncrypted are the tests that cannot pass through an encrypted folder, with the reason. A name also stands for everything below it.
var notEncrypted = map[string]string{
	"TestEncryptedFolder":                        vaultsInIt,
	"TestEncryptedFolderOnRealServers":           vaultsInIt,
	"TestEncryptedFolderWithAWrongPassword":      vaultsInIt,
	"TestKilledInAnEncryptedFolder":              vaultsInIt,
	"TestMoveIntoAnEncryptedFolder":              vaultsInIt,
	"TestPasswordOfAnEncryptedFolderStays":       vaultsInIt,
	"TestUpdateReplacesADamagedFile":             vaultsInIt,
	"TestDiskInTheTrashStays":                    scriptMounts,
	"TestDiskThatIsMountedMeanwhile":             scriptMounts,
	"TestDiskThatWasInTheTrash":                  scriptMounts,
	"TestFolderWithAMountedDiskStays":            scriptMounts,
	"TestMoveBetweenConnectionsWithAMountedDisk": scriptMounts,
	"TestMoveToADiskThatIsNotMounted":            scriptMounts,
	"TestTrashOnADiskThatCannotBeWritten":        scriptMounts,
	"TestTrashOnADiskThatIsNotMounted":           scriptMounts,
	"TestPlacesOfTheEngineAreNotDeletedForGood":  engineInIt,
	"TestPlacesOfTheEngineAreNotReplaced":        engineInIt,
	"TestPlacesThatStay":                         engineInIt,
}

func init() {
	if os.Getenv(lensVariable) == "readable" { // no file can have these there, see check in internal/rcl/lens/crypt.go
		strangeNames = slices.DeleteFunc(strangeNames, func(name string) bool { return name == "．" || name == "．．" })
	}
}

// longestName returns how many bytes a name can have on the disk of a place, if disks take 255.
func longestName() int {
	switch os.Getenv(lensVariable) {
	case "crypt":
		return 143
	case "readable":
		return 255 - len(".bin")
	}
	return 255
}

// hidesNames reports whether nobody at the disk of a place can read a name. Then two that differ only in case are two for everybody.
func hidesNames() bool { return os.Getenv(lensVariable) == "crypt" }

// A test that has another name by now would be missing in the runs with a key, or would fail there for a reason that is known.
func TestListOfTestsThatAreNotEncrypted(t *testing.T) {
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	var all []byte
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, data...)
	}
	for name := range notEncrypted {
		if test, _, _ := strings.Cut(name, "/"); !bytes.Contains(all, []byte("\nfunc "+test+"(t *testing.T)")) {
			t.Errorf("there is no test %s", test)
		}
	}
}

// skipIfNotEncrypted skips a test of that list.
func skipIfNotEncrypted(t *testing.T) {
	t.Helper()
	for name := t.Name(); name != "."; name = path.Dir(name) {
		if why := notEncrypted[name]; why != "" {
			t.Skip("not through an encrypted folder: " + why)
		}
	}
}

// encryptFolder makes an encrypted folder of one on the disk, with everything that is in it. The things keep their times and rights.
func encryptFolder(t *testing.T, root, password string, settings map[string]string) {
	t.Helper()
	// It writes over every file in the folder. With another root, such as "/", these would be the files of whoever runs the tests.
	isTemporary := func(folder string) bool {
		below, err := filepath.Rel(folder, root)
		return err == nil && below != "." && filepath.IsLocal(below)
	}
	if real, err := filepath.EvalSymlinks(os.TempDir()); err != nil || !isTemporary(os.TempDir()) && !isTemporary(real) {
		t.Fatalf("%s is no folder of this test, so nothing in it is encrypted", root)
	}
	if _, _, ok := vaultOf(filepath.Clean(root) + "/x"); ok {
		return // it is one already, or in one
	}
	key, err := testvault.New(password, "", settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := (vault{filepath.Clean(root), key}).encrypt("", filepath.Clean(root)); err != nil {
		t.Fatal(err)
	}
	openVault(t, root, key)
}

// openVault lets plain look through a key into a folder on the disk, until the test ends.
func openVault(t *testing.T, root string, key *testvault.Key) {
	v := vault{filepath.Clean(root), key}
	vaults.Lock()
	defer vaults.Unlock()
	vaults.all = append(vaults.all, v)
	slices.SortStableFunc(vaults.all, func(a, b vault) int { return len(b.root) - len(a.root) })
	t.Cleanup(func() {
		vaults.Lock()
		defer vaults.Unlock()
		vaults.all = slices.DeleteFunc(vaults.all, func(other vault) bool { return other.root == v.root })
	})
}

// encrypt does it for what is in one folder. above is the path of that folder as the user knows it.
func (v vault) encrypt(above, folder string) error {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return err
	}
	before, err := os.Stat(folder)
	if err != nil {
		return err
	}
	for _, e := range entries {
		full, info := filepath.Join(folder, e.Name()), fs.FileInfo(nil)
		if info, err = e.Info(); err != nil {
			return err
		}
		switch {
		case e.IsDir():
			err = v.encrypt(path.Join(above, e.Name()), full)
		case e.Type().IsRegular():
			var content []byte
			if content, err = os.ReadFile(full); err == nil {
				content, err = v.key.Seal(content)
			}
			err = errors.Join(err, os.Chmod(full, 0o600), os.WriteFile(full, content, 0o600), os.Chmod(full, info.Mode().Perm()), os.Chtimes(full, info.ModTime(), info.ModTime()))
		case e.Type()&fs.ModeSymlink != 0:
			var target string
			if target, err = os.Readlink(full); err == nil {
				err = errors.Join(os.Remove(full), os.Symlink(v.storedTarget(folder, target), full))
			}
		}
		if name := v.name(above, e.Name(), e.IsDir()); err == nil && name != e.Name() {
			err = os.Rename(full, filepath.Join(folder, name))
		}
		if err != nil {
			return err
		}
	}
	return os.Chtimes(folder, before.ModTime(), before.ModTime())
}

// emptyFolder is the name of a folder, with another one in it, with which the engine finds out what an FTP server deletes. Both are in the folder of an
// operation for a moment, also after the end of a transfer, when that folder is to go.
const emptyFolder = "fb-empty.partial"

// isOurs reports whether the engine writes a name as it is: its trash, the folder of an operation in it, emptyFolder, and unfinished copies.
func isOurs(above, name string, isFolder bool) bool {
	isOperation := func(place string) bool {
		// A Cryptomator vault stages incomplete entries under the reserved "steps" directory of its trash.
		return names.IsTrash(path.Base(path.Dir(place))) && (path.Base(place) == "steps" || operationFolder.MatchString(path.Base(place)))
	}
	return names.IsTemporary(name) || isFolder && (names.IsTrash(name) || isOperation(above+"/"+name) ||
		name == emptyFolder && isOperation(strings.TrimSuffix(above, "/"+emptyFolder)))
}

func (v vault) name(above, name string, isFolder bool) string {
	if stored, ok := strings.CutPrefix(name, notOpen); ok {
		return stored
	}
	if isOurs(above, name, isFolder) {
		return name
	}
	return v.key.Name(name, isFolder)
}

// stored returns the place on the disk. With readable names, that of a file is another one than that of a folder with the same name, so it
// looks which of them is there. Nothing is there for a new thing, which is a folder if isFolder says so.
func (v vault) stored(inside string, isFolder bool) string {
	at, above := v.root, ""
	parts := strings.Split(inside, "/")
	for i, name := range parts {
		folder, file := filepath.Join(at, v.name(above, name, true)), filepath.Join(at, v.name(above, name, false))
		if at = folder; i == len(parts)-1 && !isFolder && folder != file {
			info, err := os.Lstat(folder)
			_, fileErr := os.Lstat(file)
			if err != nil || !info.IsDir() && fileErr == nil {
				at = file
			}
		}
		above = path.Join(above, name)
	}
	return at
}

// notOpen marks a name that the key does not open, so that no test takes it for one of ours. An erase gives such names to what goes.
const notOpen = "NOT ENCRYPTED: "

// shown returns what the user knows of a path below the root.
func (v vault) shown(inside string, isFolder bool) string {
	above := ""
	parts := strings.Split(inside, "/")
	for i, name := range parts {
		isFolder := isFolder || i < len(parts)-1
		if isOurs(above, name, isFolder) {
			above = path.Join(above, name)
			continue
		}
		if plain, err := v.key.Shown(name, isFolder); err == nil {
			parts[i] = plain
		} else {
			parts[i] = notOpen + name
		}
		above = path.Join(above, parts[i])
	}
	return strings.Join(parts, "/")
}

// storedTarget returns what a link leads to that somebody makes in a folder. With readable names, a file that is there has another name than a
// folder. A path that is not in the encrypted folder stays as it is.
func (v vault) storedTarget(folder, target string) string {
	parts, full := strings.Split(target, "/"), target
	if !filepath.IsAbs(target) {
		full = filepath.Join(folder, target)
	}
	inside, ok := strings.CutPrefix(full, v.root+"/")
	if !ok {
		return target
	}
	if filepath.IsAbs(target) {
		return v.stored(inside, false)
	}
	stored := strings.Split(v.stored(inside, isFolderOnDisk(placeOnDisk(full, true))), "/")
	for i := 1; i <= len(parts) && parts[len(parts)-i] != ".." && parts[len(parts)-i] != "."; i++ {
		parts[len(parts)-i] = stored[len(stored)-i]
	}
	return strings.Join(parts, "/")
}

// shownTarget is the way back, for a link at a place on the disk.
func (v vault) shownTarget(at, target string) string {
	before := ""
	if filepath.IsAbs(target) {
		inside, ok := strings.CutPrefix(target, v.root+"/")
		if !ok {
			return target
		}
		before, target = v.root+"/", inside
	}
	parts, isFolder := strings.Split(target, "/"), isFolderOnDisk(at)
	for i, name := range parts {
		if plain, err := v.key.Shown(name, isFolder || i < len(parts)-1); err == nil && name != "." && name != ".." {
			parts[i] = plain
		}
	}
	return before + strings.Join(parts, "/")
}

// isFolderOnDisk reports whether something is a folder, also through links.
func isFolderOnDisk(at string) bool {
	info, err := os.Stat(at)
	return err == nil && info.IsDir()
}

// at returns the place on the disk of a path, and of a new folder.
func (plainDisk) at(full string) string       { return placeOnDisk(full, false) }
func (plainDisk) atFolder(full string) string { return placeOnDisk(full, true) }

func placeOnDisk(full string, isFolder bool) string {
	full = filepath.Clean(full)
	if v, inside, ok := vaultOf(full); ok {
		return v.stored(inside, isFolder)
	}
	return full
}

// shownOnServer turns the paths of a request to a server, which are relative to its root.
func shownOnServer(root, at string, isFolder bool) string {
	if v, inside, ok := vaultOf(filepath.Join(root, at)); ok && !filepath.IsAbs(at) {
		if above, ok := strings.CutPrefix(v.root+"/", root+"/"); ok {
			return above + v.shown(inside, isFolder)
		}
	}
	return at
}

// info is what the user knows of something on the disk.
type info struct {
	fs.FileInfo
	name string
	size int64
}

func (i info) Name() string { return i.name }
func (i info) Size() int64  { return i.size }

func infoOf(full string, of fs.FileInfo, err error) (fs.FileInfo, error) {
	v, _, ok := vaultOf(filepath.Clean(full))
	if err != nil || !ok {
		return of, err
	}
	i := info{of, filepath.Base(full), of.Size()}
	if of.Mode().IsRegular() && !names.IsTemporary(i.name) {
		if i.size, err = v.key.Size(of.Size()); err != nil {
			i.size = -1
		}
	}
	return i, nil
}

func (d plainDisk) Lstat(full string) (fs.FileInfo, error) {
	found, err := os.Lstat(d.at(full))
	return infoOf(full, found, err)
}

func (d plainDisk) Stat(full string) (fs.FileInfo, error) {
	found, err := os.Stat(d.at(full))
	return infoOf(full, found, err)
}

// opened is a file that is read through the key.
type opened struct {
	io.ReadCloser
	full string
	file *os.File
}

func (o opened) Stat() (fs.FileInfo, error) {
	found, err := o.file.Stat()
	return infoOf(o.full, found, err)
}

// Open opens an unfinished copy as it is: half of one says nothing through a key, and the marker of a transfer is not encrypted.
func (d plainDisk) Open(full string) (fs.File, error) {
	f, err := os.Open(d.at(full))
	v, _, ok := vaultOf(filepath.Clean(full))
	if err != nil || !ok || names.IsTemporary(filepath.Base(full)) {
		return f, err
	}
	content, err := v.key.Open(f)
	if err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return opened{content, full, f}, nil
}

func (d plainDisk) ReadFile(full string) ([]byte, error) {
	f, err := d.Open(full)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// WriteFile does not write into a file that is there: with a key that would be another program than any that exists.
func (d plainDisk) WriteFile(full string, content []byte, mode fs.FileMode) error {
	v, _, ok := vaultOf(filepath.Clean(full))
	if ok {
		var err error
		if content, err = v.key.Seal(content); err != nil {
			return err
		}
	}
	return os.WriteFile(d.at(full), content, mode)
}

// sealedFile is a file that is written through the key. It has its content once it is closed.
type sealedFile struct {
	bytes.Buffer
	file *os.File
	key  *testvault.Key
}

func (s *sealedFile) Close() error {
	content, err := s.key.Seal(s.Bytes())
	if err == nil {
		_, err = s.file.Write(content)
	}
	return errors.Join(err, s.file.Close())
}

func (s *sealedFile) Sync() error { return s.file.Sync() }

// writing is what a test needs of a file that it writes.
type writing interface {
	io.WriteCloser
	io.StringWriter
	Sync() error
}

// Create makes a new file.
func (d plainDisk) Create(full string, mode fs.FileMode) (writing, error) {
	f, err := os.OpenFile(d.at(full), os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	v, _, ok := vaultOf(filepath.Clean(full))
	if err != nil || !ok {
		return f, err
	}
	return &sealedFile{file: f, key: v.key}, nil
}

// Readdirnames returns the names in a folder in the order in which the disk has them.
func (d plainDisk) Readdirnames(full string) ([]string, error) {
	folder, err := os.Open(d.at(full))
	if err != nil {
		return nil, err
	}
	defer folder.Close()
	stored, err := folder.Readdirnames(-1)
	entries, listErr := d.ReadDir(full)
	all := make([]string, len(stored))
	for i, name := range stored {
		for _, e := range entries {
			if storedName(e) == name {
				all[i] = e.Name()
			}
		}
	}
	return all, errors.Join(err, listErr)
}

func storedName(e fs.DirEntry) string {
	if shown, ok := e.(shownEntry); ok {
		return shown.DirEntry.Name()
	}
	return e.Name()
}

// fileInUse is a file that a program has open. What it writes goes into the file, wherever that is meanwhile. With a key it writes all of it
// anew, because there are no lines and no places in noise.
type fileInUse struct {
	*os.File
	key *testvault.Key // or nil
}

func (d plainDisk) OpenToWrite(full string) (*fileInUse, error) {
	f, err := os.OpenFile(d.at(full), os.O_RDWR, 0)
	v, _, _ := vaultOf(filepath.Clean(full))
	return &fileInUse{f, v.key}, err
}

// WriteString writes behind the end.
func (f *fileInUse) WriteString(text string) (int, error) {
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	size := info.Size()
	if f.key != nil {
		if size, err = f.key.Size(size); err != nil {
			return 0, err
		}
	}
	return f.WriteAt([]byte(text), size)
}

func (f *fileInUse) WriteAt(text []byte, at int64) (int, error) {
	if f.key == nil {
		return f.File.WriteAt(text, at)
	}
	r, err := f.key.Open(io.NopCloser(io.NewSectionReader(f.File, 0, 1<<40)))
	if err != nil {
		return 0, err
	}
	content, err := io.ReadAll(r)
	if err != nil {
		return 0, err
	}
	content = append(content[:at], append(text, content[min(int(at)+len(text), len(content)):]...)...)
	sealed, err := f.key.Seal(content)
	if err == nil {
		_, err = f.File.WriteAt(sealed, 0)
	}
	return len(text), err
}

func (d plainDisk) ReadDir(full string) ([]fs.DirEntry, error) {
	entries, err := os.ReadDir(d.at(full))
	// The root is the only folder whose path has nothing behind that of the vault.
	v, inside, ok := vaultOf(filepath.Clean(full) + "/x")
	if !ok {
		return entries, err
	}
	above := path.Dir(inside)
	for i, e := range entries {
		name := e.Name()
		if !isOurs(above, name, !e.Type().IsRegular()) { // a link can stand where a trash was
			isFolder, isLink := isFolderOnDisk(filepath.Join(d.at(full), name)), e.Type()&fs.ModeSymlink != 0
			plain, err := v.key.Shown(name, isFolder)
			if err != nil && isLink { // to something that is not there any more
				plain, err = v.key.Shown(name, !isFolder)
			}
			if err == nil {
				name = plain
			} else {
				name = notOpen + name
			}
		}
		entries[i] = shownEntry{e, filepath.Join(full, name)}
	}
	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return entries, err
}

type shownEntry struct {
	fs.DirEntry
	full string
}

func (e shownEntry) Name() string { return filepath.Base(e.full) }

func (e shownEntry) Info() (fs.FileInfo, error) {
	found, err := e.DirEntry.Info()
	return infoOf(e.full, found, err)
}

// WalkDir is filepath.WalkDir.
func (d plainDisk) WalkDir(root string, fn fs.WalkDirFunc) error {
	found, err := d.Lstat(root)
	if err != nil {
		err = fn(root, nil, err)
	} else {
		err = d.walk(root, fs.FileInfoToDirEntry(found), fn)
	}
	if err == fs.SkipDir || err == fs.SkipAll {
		return nil
	}
	return err
}

func (d plainDisk) walk(full string, e fs.DirEntry, fn fs.WalkDirFunc) error {
	if err := fn(full, e, nil); err != nil || !e.IsDir() {
		if err == fs.SkipDir && e.IsDir() {
			err = nil
		}
		return err
	}
	entries, err := d.ReadDir(full)
	if err != nil {
		if err = fn(full, e, err); err != nil {
			if err == fs.SkipDir {
				err = nil
			}
			return err
		}
	}
	for _, e := range entries {
		if err := d.walk(filepath.Join(full, e.Name()), e, fn); err != nil {
			if err == fs.SkipDir {
				break
			}
			return err
		}
	}
	return nil
}

func (d plainDisk) Mkdir(full string, mode fs.FileMode) error {
	return os.Mkdir(d.atFolder(full), mode)
}
func (d plainDisk) MkdirAll(full string, mode fs.FileMode) error {
	return os.MkdirAll(d.atFolder(full), mode)
}
func (d plainDisk) Remove(full string) error { return os.Remove(d.at(full)) }
func (d plainDisk) RemoveAll(full string) error {
	return os.RemoveAll(d.at(full))
}
func (d plainDisk) Chmod(full string, mode fs.FileMode) error { return os.Chmod(d.at(full), mode) }
func (d plainDisk) Chtimes(full string, accessed, changed time.Time) error {
	return os.Chtimes(d.at(full), accessed, changed)
}
func (d plainDisk) Mkfifo(full string, mode uint32) error { return syscall.Mkfifo(d.at(full), mode) }

// target returns the new place of something, which is a folder there if it is one.
func (d plainDisk) target(from, to string) string { return placeOnDisk(to, isFolderOnDisk(d.at(from))) }

// Rename is that of the system, which takes the place of an empty folder too.
func (d plainDisk) Rename(from, to string) error {
	from, to = d.at(from), d.target(from, to)
	if err := syscall.Rename(from, to); err != nil {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: err}
	}
	return nil
}
func (d plainDisk) Link(from, to string) error { return os.Link(d.at(from), d.target(from, to)) }

func (d plainDisk) Symlink(target, full string) error {
	v, inside, ok := vaultOf(filepath.Clean(full))
	if !ok {
		return os.Symlink(target, full)
	}
	leadsTo := target
	if !filepath.IsAbs(target) {
		leadsTo = filepath.Join(filepath.Dir(full), target)
	}
	isFolder := isFolderOnDisk(placeOnDisk(leadsTo, true)) || isOurs(path.Dir(inside), path.Base(inside), true)
	return os.Symlink(v.storedTarget(filepath.Dir(full), target), v.stored(inside, isFolder))
}

func (d plainDisk) Readlink(full string) (string, error) {
	target, err := os.Readlink(d.at(full))
	if v, _, ok := vaultOf(filepath.Clean(full)); ok && err == nil {
		target = v.shownTarget(d.at(full), target)
	}
	return target, err
}
