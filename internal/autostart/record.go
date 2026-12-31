package autostart

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// Attempts are the starts of an engine that no person watches. launchd and some others start one again as often as it crashes, so an engine that
// crashes at each start has to end this by itself.
type Attempts struct {
	// Begun are the starts of the last minutes after which the engine has not ended in good order.
	Begun []time.Time `json:"begun"`
	// Problem is why the last one has failed, or "" if nobody could say it.
	Problem string `json:"problem"`

	path string
}

const (
	attemptsName = "starts.json"
	maxAttempts  = 5
	attemptsTime = 10 * time.Minute
)

// ReadAttempts reads them from a state folder. A file that is missing or damaged says nothing.
func ReadAttempts(state string) *Attempts {
	a := &Attempts{path: filepath.Join(state, attemptsName)}
	if data, err := os.ReadFile(a.path); err == nil && json.Unmarshal(data, a) != nil {
		a.Begun, a.Problem = nil, ""
	}
	return a
}

// Begin counts one more start. It returns false if there were too many: then the engine is not to start, and the next sign-in begins anew.
func (a *Attempts) Begin(now time.Time) (bool, error) {
	a.Begun = slices.DeleteFunc(a.Begun, func(t time.Time) bool { return t.After(now) || now.Sub(t) > attemptsTime })
	if len(a.Begun) >= maxAttempts {
		a.Begun = nil
		if a.Problem == "" {
			a.Problem = "it has ended five times within a few minutes, and could not say why"
		}
		return false, a.save()
	}
	a.Begun = append(a.Begun, now)
	return true, a.save()
}

// IsReady says that the engine works. If it crashes now, that still counts.
func (a *Attempts) IsReady() error {
	a.Problem = ""
	return a.save()
}

// Failed says why the engine has ended.
func (a *Attempts) Failed(why string) error {
	a.Problem = why
	return a.save()
}

// Forget is for an engine that has ended in good order, and for a person who starts one.
func (a *Attempts) Forget() error {
	a.Begun, a.Problem = nil, ""
	if err := os.Remove(a.path); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (a *Attempts) save() error {
	data, err := json.Marshal(a)
	if err != nil {
		return err
	}
	if err := os.WriteFile(a.path+".tmp", data, 0o600); err != nil {
		return err
	}
	return os.Rename(a.path+".tmp", a.path)
}
