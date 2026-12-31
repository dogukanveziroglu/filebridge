// Command release does the parts of scripts/release.sh that have to give the same bytes on every computer. The program itself does not contain it.
//
//	go run ./internal/release licences SYSTEM VERSION OUT   the licences of all that is linked for a system, for the program and as a text
//	go run ./internal/release pack OUT FOLDER               an archive of a folder, .tar.gz or .zip
//	go run ./internal/release gzip FILE                     FILE.gz in the place of a file
//
// All times are that of SOURCE_DATE_EPOCH.
package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/licences"
	"github.com/dogukanveziroglu/filebridge/internal/licences/linked"
)

const wrongUse = "use: release licences SYSTEM VERSION OUT | pack OUT FOLDER | gzip FILE, in the folder with go.mod"

func main() {
	log.SetFlags(0)
	log.SetPrefix("release: ")
	args := os.Args[1:]
	seconds, err := strconv.ParseInt(os.Getenv("SOURCE_DATE_EPOCH"), 10, 64)
	switch {
	case err != nil:
		err = errors.New("SOURCE_DATE_EPOCH is not set to the time of the commit")
	case len(args) == 4 && args[0] == "licences":
		err = writeLicences(args[1], args[2], args[3])
	case len(args) == 3 && args[0] == "pack":
		err = pack(args[1], args[2], time.Unix(seconds, 0).UTC())
	case len(args) == 2 && args[0] == "gzip":
		err = squeeze(args[1])
	default:
		err = errors.New(wrongUse)
	}
	if err != nil {
		log.Fatal(err)
	}
}

// writeLicences writes the text for the next "go build", and to out. It fails if something is linked that nobody has reviewed.
func writeLicences(system, version, out string) error {
	list, err := os.ReadFile("internal/licences/reviewed.txt")
	if err != nil {
		return err
	}
	reviewed, err := linked.Parse(list)
	if err != nil {
		return fmt.Errorf("reviewed.txt: %w", err)
	}
	modules, err := linked.Modules([]string{system}, false)
	if err != nil {
		return err
	}
	if problems := linked.Compare(modules, reviewed, false); len(problems) > 0 {
		return errors.New(strings.Join(problems, "\n"))
	}
	var packages []linked.Package
	data, err := os.ReadFile("internal/webui/dist/licences.json")
	if err == nil {
		err = json.Unmarshal(data, &packages)
	}
	if err != nil || len(packages) == 0 {
		return fmt.Errorf("the screens are not built, or do not say what is in them: %w", err)
	}
	ours, err := ourLicence("packaging/licence", "LICENSE")
	if err != nil {
		return err
	}
	theirs, err := linked.Text(system, modules, reviewed, packages)
	if err != nil {
		return err
	}
	text := []byte("filebridge " + version + "\n\n" + ours + "\n" + theirs)
	packed, err := gzipped(text)
	if err != nil {
		return err
	}
	return errors.Join(os.WriteFile(filepath.Join("internal/licences/built", licences.Built), packed, 0o644), os.WriteFile(out, text, 0o644))
}

// ourLicence is what the packages say about filebridge itself. name is the file with the SPDX name of its licence, or the word "none", and text the one
// with its terms. Both are there or neither is, or a release would say something wrong.
func ourLicence(name, text string) (string, error) {
	word, err := os.ReadFile(name)
	if err != nil {
		return "", err
	}
	terms, err := os.ReadFile(text)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	licence := strings.TrimSpace(string(word))
	switch isThere := err == nil; {
	case licence == "none" && !isThere:
		return "filebridge itself has no licence yet. Until its author has chosen one, all rights are his.\n", nil
	case licence == "none" || licence == "" || strings.ContainsAny(licence, " \t\n"):
		return "", fmt.Errorf("%s has to have the name of the licence in %s from https://spdx.org/licenses/, such as MIT, or the word none as long as there is no such file", name, text)
	case !isThere:
		return "", fmt.Errorf("%s says %s, and there is no file %s with its text", name, licence, text)
	}
	return "filebridge itself has the licence " + licence + ":\n\n" + strings.TrimSpace(string(terms)) + "\n", nil
}

// gzipped has neither a name nor a time in it.
func gzipped(data []byte) ([]byte, error) {
	var out bytes.Buffer
	w, err := gzip.NewWriterLevel(&out, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	_, err = w.Write(data)
	err = errors.Join(err, w.Close()) // before anybody looks at out
	return out.Bytes(), err
}

func squeeze(name string) error {
	data, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	packed, err := gzipped(data)
	if err != nil {
		return err
	}
	return errors.Join(os.WriteFile(name+".gz", packed, 0o644), os.Remove(name))
}

// pack writes a folder with its name into an archive. Only the names and the contents of the files count: the order is that of the names, and every
// file has the same time, and one of two modes.
func pack(out, folder string, at time.Time) (err error) {
	file, err := os.Create(out)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	add, closeAll, err := archive(file, out, at)
	if err != nil {
		return err
	}
	top := filepath.Dir(filepath.Clean(folder))
	err = filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name, err := filepath.Rel(top, path)
		if err != nil {
			return err
		}
		name = filepath.ToSlash(name)
		if d.IsDir() {
			return add(name+"/", 0o755, nil)
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() {
			return errors.Join(err, fmt.Errorf("%s is no file", path))
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		mode := fs.FileMode(0o644)
		if info.Mode()&0o100 != 0 {
			mode = 0o755
		}
		return add(name, mode, data)
	})
	return errors.Join(err, closeAll())
}

func archive(file io.Writer, name string, at time.Time) (add func(name string, mode fs.FileMode, data []byte) error, closeAll func() error, err error) {
	switch {
	case strings.HasSuffix(name, ".zip"):
		w := zip.NewWriter(file)
		return func(name string, mode fs.FileMode, data []byte) error {
			h := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: at}
			h.SetMode(mode)
			if strings.HasSuffix(name, "/") {
				h.Method = zip.Store
				h.SetMode(mode | fs.ModeDir)
			}
			entry, err := w.CreateHeader(h)
			if err == nil {
				_, err = entry.Write(data)
			}
			return err
		}, w.Close, nil
	case strings.HasSuffix(name, ".tar.gz"):
		packed, err := gzip.NewWriterLevel(file, gzip.BestCompression)
		if err != nil {
			return nil, nil, err
		}
		w := tar.NewWriter(packed)
		return func(name string, mode fs.FileMode, data []byte) error {
			h := &tar.Header{Name: name, Mode: int64(mode), Size: int64(len(data)), ModTime: at, Typeflag: tar.TypeReg}
			if strings.HasSuffix(name, "/") {
				h.Typeflag = tar.TypeDir
			}
			err := w.WriteHeader(h)
			if err == nil {
				_, err = w.Write(data)
			}
			return err
		}, func() error { return errors.Join(w.Close(), packed.Close()) }, nil
	}
	return nil, nil, fmt.Errorf("%s: the name of an archive ends with .tar.gz or .zip", name)
}
