package engine

import (
	"crypto/rand"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/testvault"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// In an encrypted folder with readable names, a file has another name on the disk than people see. The guards for the names of devices and for
// short ones go by that on the disk, and what they say has the one that people know.
func TestNamesOfWindowsInEncryptedFolders(t *testing.T) {
	d := newOnTwoDrives(t)
	d.mkdir(t, 0, "readable")
	d.mkdir(t, 0, "hidden")
	for id, options := range map[string]map[string]string{"c_readable": {"filename_encryption": "off", "directory_name_encryption": "false"}, "c_hidden": {}} {
		options["password"] = testvault.Hidden("a good password")
		if err := d.core.(*realCore).files.own.store.Add(store.Connection{ID: id, Label: id, Type: "crypt", Options: options, BuildsOn: []wire.Reference{d.on(0, strings.TrimPrefix(id, "c_"))}}); err != nil {
			t.Fatal(err)
		}
	}
	bucket := rand.Text()
	for _, name := range []string{"aux", "nul.txt", "con/a.txt", "fine.txt", "LONGFO~1"} {
		if err := d.put("c_objects", bucket+"/"+name, name); err != nil {
			t.Fatal(err)
		}
	}
	all := wire.Sources(wire.Location{Connection: "c_objects", Path: bucket})
	d.do(t, wire.NewTransfer{Sources: all, Target: &wire.Location{Connection: "c_hidden"}}) // nothing on the disk has one of these names
	d.shows(t, "with hidden names", "c_hidden", bucket, bucket+"/LONGFO~1", bucket+"/aux", bucket+"/con", bucket+"/fine.txt", bucket+"/nul.txt")
	d.content(t, wire.Location{Connection: "c_hidden", Path: bucket + "/con/a.txt"}, "con/a.txt")

	if _, err := d.NewFolder(t.Context(), "c_readable", wire.NewFolder{Path: bucket + "/long folder", Parents: true}); err != nil {
		t.Fatal(err)
	}
	made, err := d.Transfers().Create(t.Context(), wire.NewTransfer{Sources: all, Target: &wire.Location{Connection: "c_readable"}, OnConflict: wire.Replace})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range d.items(t, made.ID) {
		isDevice := !strings.HasSuffix(item.Source.Path, "fine.txt") && !strings.HasSuffix(item.Source.Path, "LONGFO~1") && item.Source.Path != bucket
		if isDevice != (item.Error != nil) || item.Error != nil && (!strings.Contains(item.Error.Message, "keeps that name for a device") || strings.Contains(item.Error.Message, ".bin") || strings.Contains(item.Error.Message, "readable")) {
			t.Errorf("%s: %+v", item.Source.Path, item.Error)
		}
	}
	entries, err := os.ReadDir(filepath.Join(d.disk[0], "readable", bucket))
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if want := []string{"LONGFO~1.bin", "fine.txt.bin", "long folder"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("the disk has %q, %v; want %q", got, err, want)
	}
}

// A folder on the way can have a second name for old programs, and the variable TEMP often has one of these in it. Whoever comes by the other
// name is in the same encrypted folder.
func TestEncryptedFolderBehindAShortName(t *testing.T) {
	for _, isShort := range []bool{true, false} { // the name with which the encrypted folder was made
		t.Run(fmt.Sprint("made by its short name ", isShort), func(t *testing.T) { behindAShortName(t, isShort) })
	}
}

func behindAShortName(t *testing.T, isShort bool) {
	d := newOnTwoDrives(t)
	d.mkdir(t, 0, "a folder with a long name/vault")
	d.write(t, 1, "a.txt", "a")
	if _, err := os.Stat(filepath.Join(d.disk[0], "AFOLDE~1", "vault")); err != nil {
		t.Skip("this disk makes no short names")
	}
	made, other := "a folder with a long name/vault", "AFOLDE~1/vault"
	if one, _ := follow(filepath.Join(d.disk[0], made), func(fs.FileInfo) {}); !strings.HasSuffix(one, `\a folder with a long name\vault`) {
		t.Errorf("the way to %s ends at %s", made, one)
	}
	if one, _ := follow(filepath.Join(d.disk[0], other), func(fs.FileInfo) {}); !strings.HasSuffix(one, `\AFOLDE~1\vault`) {
		t.Errorf("a look at each folder on the way to %s has found out its own name: %s", other, one)
	}
	if isShort {
		made, other = other, made
	}
	d.make(t, "Vault", "crypt", d.on(0, made))
	for _, folder := range []string{made, other} {
		to := wire.Location{Connection: wire.LocalID, Path: d.folder[0] + "/" + folder}
		_, err := d.Transfers().Create(t.Context(), wire.NewTransfer{Sources: wire.Sources(d.here(1, "a.txt")), Target: &to})
		if wire.CodeOf(err) != wire.CodeBadRequest || !strings.Contains(err.Error(), "This folder is encrypted") {
			t.Errorf("made as %s: a plain copy into %s: %v", made, folder, err)
		}
		_, err = d.Transfers().Create(t.Context(), wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(to)})
		if err == nil || !strings.Contains(err.Error(), "Vault") {
			t.Errorf("made as %s: the deletion of %s: %v", made, folder, err)
		}
	}
}

// A drive can stand for a folder of another one, or for a shared folder. The system knows the first as what it is. Of the second it says where
// something is at the server, and that is on no drive. Whoever comes that way is in the same encrypted folder, also by a short name.
func TestEncryptedFolderOnADriveThatStandsForAFolder(t *testing.T) {
	for what, test := range map[string]struct {
		add, remove []string
		isShared    bool
	}{
		"a folder of another drive": {[]string{"subst", "DRIVE", "FOLDER"}, []string{"subst", "DRIVE", "/D"}, false},
		"a shared folder":           {[]string{"net", "use", "DRIVE", "SHARE"}, []string{"net", "use", "DRIVE", "/delete", "/y"}, true},
	} {
		t.Run(what, func(t *testing.T) {
			d := newOnTwoDrives(t)
			d.mkdir(t, 0, "a folder with a long name/vault")
			d.write(t, 0, "engine/store", "all passwords")
			d.write(t, 1, "a.txt", "a")
			if _, err := os.Stat(filepath.Join(d.disk[0], "AFOLDE~1", "vault")); err != nil {
				t.Skip("this disk makes no short names")
			}
			drive := ""
			for letter := 'Z'; letter > 'G' && drive == ""; letter-- {
				if _, err := os.Stat(string(letter) + `:\`); err != nil {
					drive = string(letter) + ":"
				}
			}
			run := func(words []string) error {
				words = slices.Clone(words)
				for i, word := range words {
					switch word {
					case "DRIVE":
						words[i] = drive
					case "FOLDER":
						words[i] = d.disk[0]
					case "SHARE": // that of a whole drive, which every Windows has
						words[i] = `\\localhost\` + d.disk[0][:1] + "$" + d.disk[0][2:]
					}
				}
				if out, err := exec.Command(words[0], words[1:]...).CombinedOutput(); err != nil {
					return fmt.Errorf("%q: %w: %s", words, err, out)
				}
				return nil
			}
			if err := run(test.add); err != nil {
				t.Skipf("only an administrator can use the shared folder of a whole drive: %v", err)
			}
			t.Cleanup(func() {
				if err := run(test.remove); err != nil {
					t.Error(err)
				}
			})
			real, err := names.RealPath(drive + `\AFOLDE~1\vault`)
			if at, isOnDrive := d.core.(*realCore).runtime.FromDisk(real); err != nil || isOnDrive == test.isShared || !strings.HasSuffix(real, `\a folder with a long name\vault`) {
				t.Errorf("the system says that it is at %s, %v, which is %+v", real, err, at)
			}
			at := func(path string) wire.Location {
				return wire.Location{Connection: wire.LocalID, Path: drive + "/" + path}
			}
			made := d.on(0, "a folder with a long name/vault")
			if test.isShared { // nobody can see that this is the same one
				made.Path = at("a folder with a long name/vault").Path
			}
			d.make(t, "Vault", "crypt", made)
			for _, folder := range []string{"a folder with a long name/vault", "AFOLDE~1/vault"} {
				to := at(folder)
				_, err = d.Transfers().Create(t.Context(), wire.NewTransfer{Sources: wire.Sources(d.here(1, "a.txt")), Target: &to})
				if wire.CodeOf(err) != wire.CodeBadRequest || !strings.Contains(err.Error(), "This folder is encrypted") {
					t.Errorf("a plain copy into %s: %v", folder, err)
				}
				_, err = d.NewFile(t.Context(), wire.LocalID, wire.NewFile{Path: to.Path + "/plain"})
				if wire.CodeOf(err) != wire.CodeBadRequest || !strings.Contains(err.Error(), "This folder is encrypted") {
					t.Errorf("a plain file in %s: %v", folder, err)
				}
			}
			for _, path := range []string{"engine", "engine/store"} {
				_, err = d.Transfers().Create(t.Context(), wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(at(path))})
				wantField(t, "the deletion of "+path, err, wire.CodeBadRequest, "sources", "belongs to the engine")
			}
			d.want(t, "at the end", 0, map[string]string{"engine/store": "all passwords"})
		})
	}
}
