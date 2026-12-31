package autostart

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// Begun is an engine that the system starts in the background.
type Begun struct {
	// Ended reports whether it is over already, because the engine has failed. The system can try it again all the same.
	Ended func(ctx context.Context) bool
	// Log is where to read what the engine says: a command or a file.
	Log string
}

// Start starts an engine that goes on when this process and its terminal have ended. It returns before that engine is ready. Its state folder has
// to be there. What it asks the system with stays open until this process ends, because Ended needs it.
func Start(ctx context.Context, e Engine) (*Begun, error) { return start(ctx, this(), e) }

func start(ctx context.Context, c *computer, e Engine) (*Begun, error) {
	if b, isBegun, err := c.begin(ctx, e); err != nil || isBegun {
		return b, err
	}
	return c.spawn(e)
}

// Spawn starts an engine as a process of its own, whatever else the system can do.
func Spawn(e Engine) (*Begun, error) { return this().spawn(e) }

func (c *computer) spawn(e Engine) (*Begun, error) {
	path := c.log(e)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	log, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	defer log.Close()
	line := e.line("engine", "run")
	command := exec.Command(line[0], line[1:]...)
	command.Dir = filepath.Dir(path) // it must not keep the folder of the terminal in use
	command.Stdout, command.Stderr = log, log
	// Set by internal/rcenv for this program only.
	command.Env = slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "RCLONE_CONFIG=") })
	if err := startAlone(command); err != nil {
		return nil, err
	}
	ended := make(chan struct{})
	go func() {
		_ = command.Wait()
		close(ended)
	}()
	return &Begun{Log: path, Ended: func(context.Context) bool {
		select {
		case <-ended:
			return true
		default:
			return false
		}
	}}, nil
}

// maxLog is how much an engine without a terminal keeps of what the ones before it have said.
const maxLog = 1 << 20

// ShortenLog keeps the log of an engine from growing without an end. The one before the last cut stays beside it.
func ShortenLog(e Engine) error { return shorten(this().log(e)) }

func shorten(path string) error {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= maxLog {
		if errors.Is(err, os.ErrNotExist) {
			err = nil
		}
		return err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path+".old", data, 0o600); err != nil {
		return err
	}
	return os.Truncate(path, 0) // and no rename: whoever has started this engine has opened the file for it already
}
