package autostart

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	runKey = `Software\Microsoft\Windows\CurrentVersion\Run`
	// approvedKey is where Windows writes down what the user has switched off in its settings or in the Task Manager.
	approvedKey = `Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run`
	// These have the variables with which every program of a session begins: those of the user, and those of the computer.
	userVariables     = `Environment`
	computerVariables = `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`
)

func (c *computer) system() {
	c.ways = func(context.Context) ([]way, error) {
		folder, err := windows.GetSystemDirectory()
		return []way{runValue{filepath.Join(folder, "conhost.exe")}}, err
	}
	c.sessionHas = func(_ context.Context, name string) bool {
		return hasText(registry.CURRENT_USER, userVariables, name) || hasText(registry.LOCAL_MACHINE, computerVariables, name)
	}
}

// hasText reports whether a key has a value with this name, in small or in capital letters, that is not empty.
func hasText(root registry.Key, path, name string) bool {
	key, err := registry.OpenKey(root, path, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer key.Close()
	text, _, err := key.GetStringValue(name)
	return err == nil && text != ""
}

// runValue is the way of Windows: what the key Run of the user has is started when he signs in at the desktop.
type runValue struct{ conhost string }

func (runValue) place(e Engine) string {
	return `the value "` + e.name() + `" in HKEY_CURRENT_USER\` + runKey
}

// read returns the line that is there, and the program in it if filebridge has made it.
func (r runValue) read(e Engine) (line, program string, err error) {
	key, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	defer key.Close()
	line, _, err = key.GetStringValue(e.name())
	switch {
	case errors.Is(err, registry.ErrNotExist):
		return "", "", nil
	case errors.Is(err, registry.ErrUnexpectedType):
		return "", "", &NotOursError{Place: r.place(e)}
	case err != nil:
		return "", "", err
	}
	words, err := windows.DecomposeCommandLine(line)
	if err == nil && len(words) > 2 && slices.Equal(words, r.words(Engine{Program: words[2], Home: e.Home})) {
		return line, words[2], nil
	}
	return line, "", &NotOursError{Place: r.place(e)}
}

// words are the program and its arguments. A program for a terminal gets a window from Windows if it has none. conhost gives this one a terminal
// that nobody sees, and ends with it. That one starts the engine and ends too.
func (r runValue) words(e Engine) []string {
	return append([]string{r.conhost, "--headless"}, e.line("engine", "start")...)
}

func (r runValue) look(_ context.Context, e Engine) (State, error) {
	line, program, err := r.read(e)
	if _, isOthers := errors.AsType[*NotOursError](err); isOthers {
		return State{On: true, File: r.place(e)}, err
	}
	if err != nil || line == "" {
		return State{}, err
	}
	s := State{On: true, File: r.place(e), Program: program}
	if isSwitchedOff(e) {
		s.Problem = "Windows does not start it, because it was switched off in the settings of Windows, among the apps that start with it. Switch it on again."
	}
	return s, nil
}

func isSwitchedOff(e Engine) bool {
	key, err := registry.OpenKey(registry.CURRENT_USER, approvedKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer key.Close()
	data, _, err := key.GetBinaryValue(e.name())
	return err == nil && len(data) > 0 && data[0]&1 == 1 // not documented; 2 and 6 are on, 3 and 7 are off
}

func (r runValue) on(_ context.Context, e Engine) error {
	line := windows.ComposeCommandLine(r.words(e))
	if err := checkLength(line); err != nil {
		return err
	}
	if expanded, err := registry.ExpandString(line); err != nil || expanded != line { // conhost does that, and knows no way to write a % that is none
		return fmt.Errorf("a path in the line that starts the engine has the name of a variable of Windows in it: %s. Windows would put its value there. Rename the folder and try again", line)
	}
	key, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	if err := key.SetStringValue(e.name(), line); err != nil {
		return err
	}
	return deleteValue(approvedKey, e.name())
}

func (r runValue) off(_ context.Context, e Engine) error {
	return errors.Join(deleteValue(runKey, e.name()), deleteValue(approvedKey, e.name()))
}

func deleteValue(path, name string) error {
	key, err := registry.OpenKey(registry.CURRENT_USER, path, registry.SET_VALUE)
	if err == nil {
		defer key.Close()
		err = key.DeleteValue(name)
	}
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	return err
}

// startAlone starts a program without a window, which hears nothing of this terminal and goes on after its end.
func startAlone(command *exec.Cmd) error {
	const flags = windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP
	command.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: flags | windows.CREATE_BREAKAWAY_FROM_JOB}
	err := command.Start()
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		// What has started this terminal does not let anything out, as SSH does, and ends all of it with the terminal.
		again := exec.Command(command.Path, command.Args[1:]...)
		again.Dir, again.Env, again.Stdout, again.Stderr = command.Dir, command.Env, command.Stdout, command.Stderr
		again.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: flags}
		if err = again.Start(); err == nil {
			*command = *again
		}
	}
	return err
}
