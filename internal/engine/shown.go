package engine

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// mostShown is how long the file can be. A path with the longest names that a disk can have is a few kilobytes.
const mostShown = 64 << 10

// lastShown keeps what the screens have shown last in a file of its own. Nothing depends on it, so it is no table of the database, and a file that
// cannot be read is as good as none.
type lastShown struct {
	path string

	mu  sync.Mutex
	now wire.Shown
}

func openShown(stateDir string) *lastShown {
	s := &lastShown{path: filepath.Join(stateDir, "shown.json"), now: wire.Shown{Active: "left"}}
	if data, err := os.ReadFile(s.path); err == nil {
		var saved wire.Shown
		if json.Unmarshal(data, &saved) == nil && checkShown(saved) == nil {
			s.now = saved
		}
	}
	return s
}

// Shown implements api.Shown.
func (s *lastShown) Shown() wire.Shown {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.now
}

// SetShown implements api.Shown.
func (s *lastShown) SetShown(shown wire.Shown) error {
	if err := checkShown(shown); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	shown.DoubleClick = cmp.Or(shown.DoubleClick, s.now.DoubleClick)
	data, err := json.Marshal(shown)
	if err != nil {
		return err
	}
	if len(data) > mostShown {
		return wire.Errorf(wire.CodeBadRequest, "these paths are too long to be kept")
	}
	if old, err := json.Marshal(s.now); err == nil && bytes.Equal(old, data) {
		return nil
	}
	// The names of folders are in it, so nobody else may read it, and a crash must not leave half of it.
	next := s.path + ".new"
	if err := errors.Join(os.WriteFile(next, data, 0o600), os.Rename(next, s.path)); err != nil {
		return wire.Errorf(wire.CodeInternal, "cannot keep what the screens show: %w", err)
	}
	s.now = shown
	return nil
}

func checkShown(s wire.Shown) error {
	for _, at := range []*wire.Location{s.Left, s.Right} {
		if at != nil && at.Connection == "" {
			return wire.Errorf(wire.CodeBadRequest, "a folder needs its connection").WithField("connection")
		}
	}
	if s.Active != "left" && s.Active != "right" {
		return wire.Errorf(wire.CodeBadRequest, "active must be left or right").WithField("active")
	}
	if !slices.Contains([]string{"", "preview", "details", "edit", "read"}, s.DoubleClick) {
		return wire.Errorf(wire.CodeBadRequest, "double_click must be preview, details, edit or read").WithField("double_click")
	}
	return nil
}
