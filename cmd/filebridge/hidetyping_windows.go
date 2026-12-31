package main

import "golang.org/x/sys/windows"

// hideTyping turns off that the terminal shows what somebody types, and forgets what was typed before.
func hideTyping(fd int) (restore func(), err error) {
	terminal := windows.Handle(fd)
	var before uint32
	if err := windows.GetConsoleMode(terminal, &before); err != nil {
		return nil, err
	}
	hidden := before&^windows.ENABLE_ECHO_INPUT | windows.ENABLE_PROCESSED_INPUT | windows.ENABLE_LINE_INPUT
	if err := windows.SetConsoleMode(terminal, hidden); err != nil {
		return nil, err
	}
	_ = windows.FlushConsoleInputBuffer(terminal)
	return func() { _ = windows.SetConsoleMode(terminal, before) }, nil
}
