//go:build unix

package main

import (
	"os"
	"os/signal"
	"syscall"
	"time"
)

// goOn is how long the terminal has to tell all programs of this command, after it has told the engine.
const goOn = 100 * time.Millisecond

// neverPause keeps this program at work when somebody types Ctrl+Z, and calls refused then. A program that waits for a folder of an engine
// that is stopped cannot be ended, not even with KILL.
func neverPause(refused func()) {
	typed := make(chan os.Signal, 1)
	signal.Notify(typed, syscall.SIGTSTP) // not Ignore, because each program that the engine starts would do that too
	go func() {
		for range typed {
			refused()
			time.Sleep(goOn)
			// The terminal has also stopped the programs that the engine has started, such as an ssh through which it reaches a server.
			_ = syscall.Kill(0, syscall.SIGCONT)
		}
	}()
	// The other two come when a program in the background uses the terminal. The system then does it again after each one that is caught, for
	// ever. The engine only writes there, and that works if it ignores them.
	signal.Ignore(syscall.SIGTTIN, syscall.SIGTTOU)
}
