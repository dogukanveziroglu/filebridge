//go:build unix

package transfer

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A link stays, and so does what it leads to. Its owner can set the time of a file that he may not read.
func TestSetTimeOfWhatNobodyMayRead(t *testing.T) {
	withRights(t, func(t *testing.T, to *target) {
		files := New(runtime)
		to.write("real", "text")
		to.write("shut", "text")
		link(t, to.root, "link", "real")
		was := to.timeOn(t, "real")
		if _, _, err := files.SetTime(t.Context(), to.at("link"), wire.Entry{Kind: wire.File}, aTime); wire.CodeOf(err) != wire.CodeRemoteDenied {
			t.Errorf("a link: %v", err)
		} else if !to.timeOn(t, "real").Equal(was) {
			t.Errorf("what a link leads to has another time: %v", err)
		}
		seen := to.seen(t, files, "shut")
		if err := os.Chmod(filepath.Join(to.root, "shut"), 0); err != nil {
			t.Fatal(err)
		}
		if _, _, err := files.SetTime(t.Context(), to.at("shut"), seen, aTime); err != nil || !to.timeOn(t, "shut").Equal(aTime) {
			t.Errorf("a file that nobody may read: %v", err)
		}
		// Over SFTP, a time is a number of seconds since 1970, and the next one would be another year.
		early := time.Date(1950, 1, 1, 0, 0, 0, 0, time.UTC)
		was = to.timeOn(t, "real")
		_, _, err := files.SetTime(t.Context(), to.at("real"), to.seen(t, files, "real"), early)
		if now := to.timeOn(t, "real"); !(err == nil && now.Equal(early)) && !(errors.Is(err, errors.ErrUnsupported) && now.Equal(was)) {
			t.Errorf("a time before 1970: %v, and it has %v", err, now)
		}
		if err := files.SetsTimes(t.Context(), to.at("real")); err != nil {
			t.Errorf("after that, no other time can be set: %v", err)
		}
	})
}
