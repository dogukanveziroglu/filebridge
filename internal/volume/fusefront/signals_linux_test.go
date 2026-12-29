package fusefront

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestSignalsThatEndAProgram(t *testing.T) {
	const second = time.Second
	of := func(all ...syscall.Signal) string { return fmt.Sprintf("%016x", uint64(signals(all...))) }
	none := of()
	for _, test := range []struct {
		name                                   string
		thread, program, blocks, ignores, gets string
		waited                                 time.Duration
		want                                   bool
	}{
		{"nothing", none, none, none, none, none, second, false},
		{"KILL", of(syscall.SIGKILL), none, none, none, none, 0, true},
		{"TERM for the whole program", none, of(syscall.SIGTERM), none, none, none, 0, true},
		{"a signal of real time", none, "0000000200000000", none, none, none, 0, true},
		{"one that it ignores", none, of(syscall.SIGTERM), none, of(syscall.SIGTERM), none, second, false},
		{"one that it blocks", of(syscall.SIGTERM), none, of(syscall.SIGTERM), none, none, second, false},
		{"one that it catches", none, of(syscall.SIGALRM), none, none, of(syscall.SIGALRM), time.Hour, false},
		{"TERM that it catches, at first", none, of(syscall.SIGTERM), none, none, of(syscall.SIGTERM), second - 1, false},
		{"TERM that it catches", none, of(syscall.SIGTERM), none, none, of(syscall.SIGTERM), second, true},
		{"INT that it catches", of(syscall.SIGINT), none, none, none, of(syscall.SIGINT), second, true},
		{"QUIT that it catches", of(syscall.SIGQUIT), none, none, none, of(syscall.SIGQUIT), second, true},
		{"signals that do nothing", of(syscall.SIGSTOP, syscall.SIGTSTP, syscall.SIGTTIN, syscall.SIGTTOU), of(syscall.SIGCONT, syscall.SIGCHLD, syscall.SIGURG, syscall.SIGWINCH), none, none, none, second, false},
		{"one of these and KILL", of(syscall.SIGSTOP, syscall.SIGKILL), none, none, none, none, 0, true},
	} {
		status := fmt.Sprintf("Name:\tcat\nState:\tD (disk sleep)\nSigQ:\t0/1\nSigPnd:\t%s\nShdPnd:\t%s\nSigBlk:\t%s\nSigIgn:\t%s\nSigCgt:\t%s\nCapInh:\t0\n",
			test.thread, test.program, test.blocks, test.ignores, test.gets)
		if endsWith(status, test.waited) != test.want {
			t.Errorf("%s: got %v", test.name, !test.want)
		}
	}
	if !isEnding(0, 0) {
		t.Error("a program that nobody can see hangs")
	}
}

// An engine without room for another open file cannot look at the program, and that is no reason to give up.
func TestNobodyCanLookAtTheProgram(t *testing.T) {
	var limit unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &limit); err != nil {
		t.Fatal(err)
	}
	if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &unix.Rlimit{Cur: 3, Max: limit.Max}); err != nil {
		t.Fatal(err)
	}
	isOver := isEnding(uint32(os.Getpid()), time.Hour)
	if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &limit); err != nil {
		t.Fatal(err)
	}
	if isOver {
		t.Error("a program that goes on counts as one that ends")
	}
}

// ends returns when the program is gone.
func ends(t *testing.T, c *exec.Cmd) {
	t.Helper()
	gone := make(chan struct{})
	go func() { c.Wait(); close(gone) }()
	soon(t, "the program is gone", func() bool { return isClosed(gone) })
}

// Whatever a program waits for: if it is ended, it is gone, also with a server that never answers.
func TestEndedProgramIsGone(t *testing.T) {
	for _, question := range []string{"look x", "list x", "open x", "read x"} {
		for _, signal := range []syscall.Signal{syscall.SIGKILL, syscall.SIGTERM, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGHUP} {
			for _, isStopped := range []bool{false, true} {
				t.Run(fmt.Sprint(question, " ", signal, " ", isStopped), func(t *testing.T) {
					t.Parallel()
					m := newMemory("x")
					how := "cat"
					if question == "list x" {
						m, how = newMemory("x/a"), "ls"
					}
					s := mountView(t, m)
					defer m.hold(question)()
					c := s.command(how, s.at("x"))
					if err := c.Start(); err != nil {
						t.Fatal(err)
					}
					<-m.waiting
					signal := signal
					if isStopped {
						c.Process.Signal(syscall.SIGSTOP)
						time.Sleep(2 * lookAgain)
						if m.isBroken(question) {
							t.Error("the front has given up because the program was stopped")
						}
						if signal != syscall.SIGKILL {
							c.Process.Signal(signal)
							signal = syscall.SIGCONT
						}
					}
					c.Process.Signal(signal)
					ends(t, c)
					if !m.isBroken(question) {
						t.Error("nobody has told the server part")
					}
				})
			}
		}
	}
}

// A signal that ends nothing must not become an error out of nothing.
func TestProgramThatIsOnlyDisturbed(t *testing.T) {
	m := newMemory("x")
	s := mountView(t, m)
	for _, test := range []struct {
		name    string
		signals []syscall.Signal
		program []string
	}{
		{"stopped and continued", []syscall.Signal{syscall.SIGSTOP, syscall.SIGCONT}, []string{"cat", s.at("x")}},
		{"stopped from the terminal", []syscall.Signal{syscall.SIGTSTP, syscall.SIGCONT}, []string{"cat", s.at("x")}},
		{"a new size of the window", []syscall.Signal{syscall.SIGWINCH, syscall.SIGCHLD, syscall.SIGURG}, []string{"cat", s.at("x")}},
		{"a timer", nil, []string{"python3", "-c", `
import ctypes, os, signal, sys
signal.signal(signal.SIGALRM, lambda *a: None)
signal.setitimer(signal.ITIMER_REAL, 0.05, 0.05)
libc = ctypes.CDLL(None, use_errno=True)
fd = os.open(sys.argv[1], os.O_RDONLY)
to = ctypes.create_string_buffer(100)
n = libc.read(fd, to, 100)
print(to.value.decode() if n > 0 else os.strerror(ctypes.get_errno()), end='')`, s.at("x")}},
		{"told to end, and it does not want to", []syscall.Signal{syscall.SIGTERM}, []string{"python3", "-c", `
import signal, sys
signal.signal(signal.SIGTERM, signal.SIG_IGN)
print(open(sys.argv[1]).read(), end='')`, s.at("x")}},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Each time it is another file for the kernel, or it would not ask.
			m.put("x", "content of x, "+test.name)
			time.Sleep(remembered)
			release := m.hold("read x")
			defer release()
			var out strings.Builder
			c := s.command(test.program[0], test.program[1:]...)
			c.Stdout, c.Stderr = &out, &out
			if err := c.Start(); err != nil {
				t.Fatal(err)
			}
			<-m.waiting
			for _, signal := range test.signals {
				c.Process.Signal(signal)
				time.Sleep(2 * lookAgain)
			}
			time.Sleep(patience)
			if m.isBroken("read x") {
				t.Error("the front has given up")
			}
			release()
			ends(t, c)
			if out.String() != "content of x, "+test.name {
				t.Errorf("the program has read %q", out.String())
			}
		})
	}
}

// Python, rsync and shells have a handler for these signals, which can only run when the call has returned.
func TestProgramsThatCatchTheSignal(t *testing.T) {
	m := newMemory("x", "dir/a")
	s := mountView(t, m)
	for _, question := range []string{"open x", "read x", "list dir"} {
		defer m.hold(question)()
	}
	for _, test := range []struct {
		signal   syscall.Signal
		question string
		program  []string
	}{
		{syscall.SIGINT, "open x", []string{"python3", "-c", "import sys; open(sys.argv[1])", s.at("x")}},
		{syscall.SIGINT, "list dir", []string{"python3", "-c", "import os, sys; os.listdir(sys.argv[1])", s.at("dir")}},
		{syscall.SIGTERM, "list dir", []string{"rsync", "-a", s.at("dir") + "/", "copy"}},
		{syscall.SIGINT, "list dir", []string{"rsync", "-a", s.at("dir") + "/", "copy"}},
		{syscall.SIGTERM, "open x", []string{"sh", "-c", `trap 'exit 3' TERM; read line <"$M/x"`}},
	} {
		begun := time.Now()
		c := s.command(test.program[0], test.program[1:]...)
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		if got := <-m.waiting; got != test.question {
			t.Fatalf("%v: it waits for %q", test.program, got)
		}
		c.Process.Signal(test.signal)
		ends(t, c)
		if waited := time.Since(begun); waited < patience {
			t.Errorf("%v: it was over after %v, so a program that catches a signal for something else gets an error", test.program, waited)
		}
	}
}

// Programs that wait for something for which another one has asked.
func TestSecondProgramThatWaits(t *testing.T) {
	m := newMemory("x", "y", "dir/a")
	s := mountView(t, m)
	start := func(name string, args ...string) *exec.Cmd {
		c := s.command(name, args...)
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		return c
	}
	release := m.hold("read x")
	first := start("cat", s.at("x"))
	<-m.waiting
	// They wait for the same page of the cache, and only an open that keeps the cache does not wait for it.
	var others []*exec.Cmd
	for range 5 {
		others = append(others, start("cat", s.at("x")), start("head", "-c", "3", s.at("x")))
	}
	soon(t, "all have it open", func() bool { return m.count("open x") == 11 })
	time.Sleep(2 * lookAgain)
	for _, c := range others {
		c.Process.Kill()
		ends(t, c)
	}
	s.want("cat $M/y; ls $M/dir", "content of ya") // everything else goes on
	release()
	if err := first.Wait(); err != nil {
		t.Error(err)
	}
}
