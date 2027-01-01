package transfer

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	system "runtime"
	"slices"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The disk of a server goes away together with the folder of an upload, in the moment before the file is sent and in the one before it gets its name. If the
// folder was made again then, it would be on the disk below, and the next time the disk could not come back to its place.
func TestUploadWhoseFolderGoes(t *testing.T) {
	t.Parallel()
	servers := map[string]func(t *testing.T) *target{
		"ftp":    func(t *testing.T) *target { return ftpServer(t, ftpConfig{}) },
		"webdav": func(t *testing.T) *target { return webDAV(t, nil) },
		"a folder of a dav": func(t *testing.T) *target {
			root := t.TempDir()
			must(t, os.Mkdir(filepath.Join(root, "usb"), 0o700))
			return webDAVIn(t, root, "usb", nil)
		},
	}
	if system.GOOS != "windows" { // the server of the tests knows no paths of Windows
		servers["sftp"] = func(t *testing.T) *target { to, _ := sftpOn(t, testssh.Config{}); return to }
	}
	for name, server := range servers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			source, files, to := localDisk(t), New(runtime), server(t)
			source.write("a.txt", "content")
			folder := filepath.Join(to.root, "backup")
			must(t, os.Mkdir(folder, 0o700))
			isBack := func(when string) {
				t.Helper()
				if left, err := os.ReadDir(folder); err == nil {
					t.Errorf("%s, the folder was made again, with %v in it", when, left)
				}
			}

			u := newUpload(t, files, source.at("a.txt"), to.at("backup/a.txt"))
			_, err := files.Upload(t.Context(), u, func(p queue.Progress) {
				if _, err := os.Stat(folder); err == nil && p.State == wire.ItemCopying { // after the look at the folder
					must(t, os.Rename(folder, folder+" away"))
				}
			})
			if err == nil {
				t.Error("an upload has worked without its folder")
			}
			isBack(fmt.Sprintf("before the file was sent (%v)", err))
			must(t, os.Rename(folder+" away", folder))

			r, err := files.Upload(t.Context(), u, ignore)
			if err != nil {
				t.Fatal(err)
			}
			err = runtime.Use(t.Context(), []string{to.id}, func(ctx context.Context, b []*rcl.Backend) error {
				o, err := lookAt(ctx, b[0], partial(u))
				if err != nil || o == nil {
					return fmt.Errorf("the file that was sent is not there: %v", err)
				}
				if err := os.Rename(folder, folder+" away"); err != nil {
					return err
				}
				if rename(ctx, b[0], o, partial(u), u.Target.Path) == nil {
					return errors.New("a file has got its name in a folder that is not there")
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			isBack("before the file has got its name")
			must(t, os.Rename(folder+" away", folder))
			if err := files.Commit(t.Context(), u, r); err != nil {
				t.Errorf("after the folder is back: %v", err)
			}
			to.wantFile(t, "backup/a.txt", "content")
		})
	}
}

// goesAt takes a folder away right before a request to its server, as if its disk had gone. back is for when the work is over: nothing may have made the folder
// again, and it comes back to its place.
func (f *faults) goesAt(t testing.TB, at int, folder string) (back func()) {
	t.Helper()
	hasGone := false
	f.before = func(n int) {
		if n != at {
			return
		}
		if err := os.Rename(folder, folder+" away"); err == nil {
			hasGone = true
		} else if system.GOOS != "windows" { // which refuses it as long as the server has a file open there
			t.Error(err)
		}
	}
	f.arm(t, nil)
	return func() {
		t.Helper()
		if f.disarm(); !hasGone {
			return
		}
		if _, err := os.Stat(folder); err == nil {
			t.Fatalf("without its disk, the folder was made again, with %q in it; %q", tree(t, folder), f.requests())
		}
		must(t, os.Rename(folder+" away", folder))
	}
}

// The same while an upload takes the place of a file, before each request: no rename makes the folder or the trash in it again, and once the disk is back, both
// files get to their places.
func TestReplaceWhoseFolderGoes(t *testing.T) {
	eachFault(t, func(t *testing.T, make func(t testing.TB, f *faults) *target, at int, _ []string) {
		f := &faults{}
		s := newScene(t, make(t, f))
		back := f.goesAt(t, at, s.onDisk(""))
		_, _ = s.files.Replace(t.Context(), s.u, s.r, s.old)
		back()
		kept, err := s.replace(t, nil)
		s.wantReplaced(t, kept, err)
	})
}

// And in all other steps that send a file or give something a name.
func TestStepWhoseFolderGoes(t *testing.T) {
	type step struct {
		make  func(t testing.TB, f *faults) *target
		begin map[string]string // what is there
		run   func(t *testing.T, files *Files, to *target) error
		end   []map[string]string // what can be there in the end, or nil
	}
	keepsAll := func(t testing.TB, f *faults) *target { // and lets nobody delete a file
		return webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool {
			if f.ask(r.Method); r.Method == http.MethodDelete {
				w.WriteHeader(http.StatusForbidden)
			}
			return r.Method == http.MethodDelete
		})
	}
	moves := func(kind wire.EntryKind) func(t *testing.T, files *Files, to *target) error {
		return func(t *testing.T, files *Files, to *target) error {
			return files.Move(t.Context(), newMove(to, "a", "usb/a", kind))
		}
	}
	mark := func(t *testing.T, files *Files, to *target) error {
		return files.Mark(t.Context(), queue.Upload{Item: "m", Target: to.at("usb/fb-m.partial")})
	}
	discard := func(t *testing.T, files *Files, to *target) error {
		return files.Discard(t.Context(), queue.Upload{Item: "i", Target: to.at("usb/.env")})
	}
	half := map[string]string{"usb/fb-m.partial": markText[:7]}
	steps := map[string]step{
		"a marker on webdav": {keepsAll, half, mark, nil},
		"a marker on ftp":    {func(t testing.TB, f *faults) *target { return ftpServer(t, ftpConfig{faults: f, keeps: true}) }, half, mark, nil},
		"a hidden file": {func(t testing.TB, f *faults) *target { return ftpServer(t, ftpConfig{faults: f, hidesDots: true}) },
			map[string]string{"usb/" + partial(queue.Upload{Item: "i", Target: wire.Location{Path: ".env"}}): "half"}, discard, nil},
	}
	for name, make := range faultyServers {
		steps["a file on "+name] = step{make, map[string]string{"a": "A", "usb/b": "B"}, moves(wire.File),
			[]map[string]string{{"a": "A", "usb/": "", "usb/b": "B"}, {"usb/": "", "usb/a": "A", "usb/b": "B"}}}
		steps["a folder on "+name] = step{make, map[string]string{"a/c": "C", "usb/b": "B"}, moves(wire.Folder),
			[]map[string]string{{"a/": "", "a/c": "C", "usb/": "", "usb/b": "B"}, {"usb/": "", "usb/a/": "", "usb/a/c": "C", "usb/b": "B"}}}
	}
	for name, step := range steps {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for at, isOver := 1, false; !isOver; at++ {
				f := &faults{}
				to := step.make(t, f)
				for path, content := range step.begin {
					to.write(path, content)
				}
				back := f.goesAt(t, at, filepath.Join(to.root, "usb"))
				err := step.run(t, New(runtime), to)
				if isOver = len(f.requests()) < at; isOver && err != nil {
					t.Errorf("with its disk: %v", err)
				}
				back()
				if end := tree(t, to.root); step.end != nil && !slices.ContainsFunc(step.end, func(want map[string]string) bool { return maps.Equal(end, want) }) {
					t.Errorf("before request %d: %v; %q; %q", at, err, end, f.requests())
				}
			}
		})
	}
}

// A disk of the server is slow to give an upload its name. The server answers all others, and they do not wait for that.
func TestCommitHoldsUpNobodyElse(t *testing.T) {
	t.Parallel()
	started, wait := make(chan bool), make(chan bool)
	to, _ := sftpServer(t, testssh.Config{OnCommand: func(method, _, _ string, do func() error) error {
		if method == "Rename" {
			started <- true
			<-wait
		}
		return do()
	}})
	source, files := localDisk(t), New(runtime)
	source.write("a", "A")
	u := newUpload(t, files, source.at("a"), to.at("a"))
	r, err := files.Upload(t.Context(), u, ignore)
	if err != nil {
		t.Fatal(err)
	}
	named := make(chan error, 1)
	go func() { named <- files.Commit(t.Context(), u, r) }()
	<-started
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for range 2 {
		if _, err := files.Look(ctx, to.at(partial(u))); err != nil {
			t.Errorf("while the server gives a file its name: %v", err)
		}
	}
	close(wait)
	if err := <-named; err != nil {
		t.Error(err)
	}
	to.wantFile(t, "a", "A")
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
