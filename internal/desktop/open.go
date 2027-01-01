package desktop

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// patience is how long somebody waits for a program that only opens another one. It can also be that other one, which goes on for hours.
const patience = 5 * time.Second

// Open opens a file in the usual program of the user, or in the text editor. cannot_open: nothing was started, and the error says why. No part of the
// name gets into a shell: it is one argument of a program.
func Open(on Session, file string) error {
	if on == nil {
		return wire.Errorf(wire.CodeCannotOpen, "there is no desktop on which a program could appear")
	}
	if !filepath.IsAbs(file) {
		return errors.New("only a file with its whole path can be opened")
	}
	k, err := look(file)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return wire.Errorf(wire.CodeCannotOpen, "the file is not there any more")
	case err != nil:
		return wire.Errorf(wire.CodeCannotOpen, "the file cannot be read: %w", err)
	case k == program:
		return errProgram(filepath.Base(file))
	case k == text:
		if runtime.GOOS == "darwin" && slices.Contains(shown, ending(filepath.Base(file))) {
			return errTextEdit()
		}
		return openText(on, file)
	}
	return openUsual(on, file)
}

// Show shows the folder of a file in the file manager. That opens no file.
func Show(on Session, file string) error {
	if on == nil {
		return wire.Errorf(wire.CodeCannotOpen, "there is no desktop on which a folder could appear")
	}
	return showFolder(on, file)
}

// start starts a program and waits a moment, whether it says that it could not do it.
func start(c *exec.Cmd, what string) error {
	// What a program of the user writes for hours is nobody's business here, so its output goes nowhere.
	if c.Dir = filepath.Dir(c.Path); !filepath.IsAbs(c.Dir) {
		return wire.Errorf(wire.CodeCannotOpen, "%s cannot be opened", what)
	}
	if err := c.Start(); err != nil {
		return wire.Errorf(wire.CodeCannotOpen, "%s cannot be opened: %w", what, err)
	}
	ended := make(chan error, 1)
	go func() { ended <- c.Wait() }()
	select {
	case err := <-ended:
		if err != nil {
			return wire.Errorf(wire.CodeCannotOpen, "%s cannot be opened. Perhaps no program is there for this kind of file. Choose one in the settings of this computer. (%w)", what, err)
		}
	case <-time.After(patience):
	}
	return nil
}

// notForOthers are variables that say something about the process of the engine: systemd would take what a program sends there for news of the engine, and
// internal/rcenv has set the first one for this program only.
var notForOthers = regexp.MustCompile(`^(RCLONE_CONFIG|INVOCATION_ID|JOURNAL_STREAM|SYSTEMD_EXEC_PID|MANAGERPID|MANAGERPIDFDID|NOTIFY_SOCKET|LISTEN_.*|WATCHDOG_.*|MEMORY_PRESSURE_.*|FDSTORE|MAINPID)$`)

// environment is that of the engine, with the variables of a desktop.
func environment(on Session) []string {
	all := slices.DeleteFunc(os.Environ(), func(v string) bool {
		name, _, _ := strings.Cut(v, "=")
		_, isOf := on[name]
		return isOf || notForOthers.MatchString(name)
	})
	for name, value := range on {
		if name != here {
			all = append(all, name+"="+value)
		}
	}
	return all
}
