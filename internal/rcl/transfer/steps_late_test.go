package transfer

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The same as in TestEraseWhileALateRequestHappens for what takes one or two requests: the caller tries again until somebody knows how it
// has ended, and that stays so when the late request has happened. OpenSSH has the most of these, because it refuses to make what is there.
func TestStepsWhileALateRequestHappens(t *testing.T) {
	// again makes a call until its end is known, and returns the last answer.
	again := func(isAgain bool, call func(files *Files) error) (err error) {
		files := New(runtime)
		for range 8 {
			if err = call(files); err == nil || !wire.CodeOf(err).Retryable() && !errors.Is(err, queue.ErrAtWork) {
				return err
			}
			if isAgain {
				files = New(runtime)
			}
		}
		return err
	}
	onlyFolder := func(at, path string) map[string]string {
		path = strings.TrimPrefix(path, at+"/")
		want := map[string]string{path + "/": ""}
		if above := folderOf(path); above != "" { // or it has another name, because the late request has just taken the trash away
			want[above+"/"] = ""
		}
		return want
	}
	for name, step := range map[string]func(t testing.TB, to *target, f *faults, isAgain bool, at string) (want map[string]string, err error){
		"make a folder": func(t testing.TB, to *target, _ *faults, isAgain bool, at string) (map[string]string, error) {
			err := again(isAgain, func(files *Files) error { return files.MakeFolder(t.Context(), to.at(at+"/new")) })
			return map[string]string{"new/": ""}, err
		},
		"make the trash": func(t testing.TB, to *target, _ *faults, isAgain bool, at string) (map[string]string, error) {
			path := ""
			err := again(isAgain, func(files *Files) (err error) {
				path, err = files.TrashFolder(t.Context(), to.at(at), "op1")
				return err
			})
			return onlyFolder(at, path), err
		},
		"make the trash while another one goes": func(t testing.TB, to *target, f *faults, isAgain bool, at string) (map[string]string, error) {
			first, path := "", ""
			f.pause(func() { first, _ = New(runtime).TrashFolder(t.Context(), to.at(at), "op1") })
			New(runtime).Tidy(t.Context(), to.at(first))
			err := again(isAgain, func(files *Files) (err error) {
				path, err = files.TrashFolder(t.Context(), to.at(at), "op2")
				return err
			})
			f.release()
			f.pause(func() { New(runtime).Tidy(t.Context(), to.at(first)) })
			return onlyFolder(at, path), err
		},
		"make a file": func(t testing.TB, to *target, _ *faults, isAgain bool, at string) (map[string]string, error) {
			err := again(isAgain, func(files *Files) error { return second(files.NewFile(t.Context(), to.at(at+"/new"), nil)) })
			if errors.Is(err, queue.ErrExists) { // what the late request has made
				err = nil
			}
			return map[string]string{"new": ""}, err
		},
		"make a file, and somebody else does": func(t testing.TB, to *target, f *faults, isAgain bool, at string) (map[string]string, error) {
			content := ""
			if err := second(New(runtime).NewFile(t.Context(), to.at(at+"/new"), nil)); err != nil && !to.isThere(at+"/new") {
				content = theirText
				to.write(at+"/new", content)
			}
			err := again(isAgain, func(files *Files) error { return second(files.NewFile(t.Context(), to.at(at+"/new"), nil)) })
			if errors.Is(err, queue.ErrExists) {
				err = nil
			} else if err == nil {
				err = errors.New("the file of somebody else is said to be new")
			}
			return map[string]string{"new": content}, err
		},
		// It gets its name only when all of it is there. An upload that comes when nobody asks for it any more leaves an empty file, as
		// for every copy.
		"make an encrypted file": func(t testing.TB, to *target, f *faults, isAgain bool, at string) (map[string]string, error) {
			head := string(password(1).seal(nil, make([]byte, 24)))
			err := again(isAgain, func(files *Files) error { return second(files.NewFile(t.Context(), to.at(at+"/new"), []byte(head))) })
			if errors.Is(err, queue.ErrExists) {
				err = nil
			}
			f.release()
			want := map[string]string{"new": head}
			for name, content := range tree(t, filepath.Join(to.root, at)) {
				if names.IsTemporary(name) && content == "" && f.requests()[f.lateOne()-1] == "OPEN" {
					want[name] = ""
				}
			}
			return want, err
		},
		"mark a folder": func(t testing.TB, to *target, _ *faults, isAgain bool, at string) (map[string]string, error) {
			item := fmt.Sprintf("mark%d", number.Add(1))
			u := queue.Upload{Item: item, Target: to.at(at + "/fb-" + item + ".partial")}
			err := again(isAgain, func(files *Files) error { return files.Mark(t.Context(), u) })
			return map[string]string{strings.TrimPrefix(partial(u), at+"/"): markText}, err
		},
		"change the mode": func(t testing.TB, to *target, f *faults, isAgain bool, at string) (map[string]string, error) {
			to.write(at+"/file", "F")
			err := again(isAgain, func(files *Files) error {
				return second(files.SetMode(t.Context(), to.at(at+"/file"), changes.Mode{Bits: 0o640, From: changes.ModeSet}))
			})
			f.release()
			if info, statErr := os.Stat(filepath.Join(to.root, at, "file")); err == nil && (statErr != nil || info.Mode().Perm() != 0o640) {
				err = fmt.Errorf("the mode is %v, %w", info.Mode(), statErr)
			}
			return map[string]string{"file": "F"}, err
		},
		"change the time": func(t testing.TB, to *target, f *faults, isAgain bool, at string) (map[string]string, error) {
			to.write(at+"/file", "F")
			var seen wire.Entry
			f.pause(func() { seen = to.seen(t, New(runtime), at+"/file") })
			err := again(isAgain, func(files *Files) error {
				_, _, err := files.SetTime(t.Context(), to.at(at+"/file"), seen, aTime)
				return err
			})
			f.release()
			if now := to.timeOn(t, at+"/file"); err == nil && !now.Equal(aTime) {
				err = fmt.Errorf("the time is %v", now)
			}
			return map[string]string{"file": "F"}, err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eachLate(t, faultyServers["openssh"], 0, 1, func(to *target, f *faults, isAgain bool) string {
				at := fmt.Sprintf("docs%d", number.Add(1))
				folder(t, to.root, at)
				want, err := step(t, to, f, isAgain, at)
				f.release()
				if got := tree(t, filepath.Join(to.root, at)); err != nil || !maps.Equal(got, want) {
					return fmt.Sprintf("%v; on the disk: %q, want %q", err, got, want)
				}
				return ""
			})
		})
	}
}
